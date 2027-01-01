(() => {
  'use strict';

  const groups = new Map();
  for (const slot of document.querySelectorAll('template[data-panel-assets]')) {
    const name = slot.dataset.panelAssets;
    if (!groups.has(name)) groups.set(name, {styles: [], scripts: []});
    const source = slot.content.firstElementChild;
    const script = source.tagName === 'SCRIPT';
    const url = new URL(source.getAttribute(script ? 'src' : 'href'), document.baseURI).href;
    groups.get(name)[script ? 'scripts' : 'styles'].push({slot, url, script});
  }

  const recoveryKey = '404-probe.asset-recovery.v1';
  const route = () => location.pathname + location.search + location.hash;
  let recovery;
  try { recovery = JSON.parse(sessionStorage.getItem(recoveryKey)); } catch { /* Storage may be unavailable. */ }
  let resume = recovery?.route === route() ? recovery.resume : null;
  let idleScheduled = false;
  const draftChecks = [];

  function requestAsset(asset) {
    if (asset.pending) return asset.pending;
    asset.pending = new Promise((resolve, reject) => {
      // A script inside a template is inert. Create a fresh element to execute it.
      const node = document.createElement(asset.script ? 'script' : 'link');
      if (asset.script) node.src = asset.url;
      else { node.rel = 'stylesheet'; node.href = asset.url; }
      node.onload = resolve;
      node.onerror = failed;
      asset.slot.after(node);

      function failed() {
        node.remove();
        reject(asset.url);
      }
    }).catch(url => {
      asset.pending = null;
      throw url;
    });
    return asset.pending;
  }

  function load(name) {
    const group = groups.get(name);
    if (group.pending) return group.pending;
    group.pending = Promise.all([
      ...group.styles.map(requestAsset),
      (async () => { for (const asset of group.scripts) await requestAsset(asset); })(),
    ]).then(() => { group.ready = true; }, url => {
      group.pending = null;
      throw url;
    });
    return group.pending;
  }

  async function inspectFailure(url) {
    try {
      const response = await fetch(url, {method: 'HEAD', cache: 'no-store', signal: AbortSignal.timeout(5000)});
      if (response.status === 401 || (response.redirected && new URL(response.url).pathname === '/login')) return 'login';
      if (response.status === 404 && new URL(url).pathname.startsWith('/assets/')) return 'stale';
    } catch { /* A transport error is retriable without navigation. */ }
    return 'error';
  }

  function hasDraft() {
    return [...document.querySelectorAll('dialog[open]')].some(dialog => dialog._shell?.hasDraft?.()) ||
      [...document.querySelectorAll('input[type="password"], input[type="file"]')].some(input => input.value) ||
      draftChecks.some(check => check());
  }

  function run(name, ready, {host = document.querySelector('#dashboard-main'), valid = () => true, restore} = {}) {
    // Keeping the ready path synchronous preserves focus and native dialog handoffs.
    if (groups.get(name).ready) return valid() && ready();
    const requestedRoute = route();
    const status = document.createElement('div');
    status.className = 'empty';
    status.dataset.assetStatus = name;
    status.setAttribute('role', 'status');
    const stillHere = () => host?.isConnected && route() === requestedRoute && valid();
    function retry() { status.remove(); void attempt(false); }
    async function attempt(canReload) {
      const timer = setTimeout(() => {
        if (!stillHere()) return;
        status.textContent = '正在加载';
        host.prepend(status);
      }, 200);
      try {
        await load(name);
      } catch (url) {
        clearTimeout(timer);
        if (!stillHere()) { status.remove(); return; }
        const failure = await inspectFailure(url);
        if (!stillHere()) { status.remove(); return; }
        if (failure === 'login') {
          await globalThis.DashboardSnapshotDB?.clearSession();
          location.assign(globalThis.ProbeBackupSettings?.loginURL?.() || '/login');
          return;
        }
        const stale = failure === 'stale';
        const draft = stale && hasDraft();
        if (stale && canReload && !draft && recovery?.route !== route() && !globalThis.DashboardSnapshot?.swapped()) {
          try {
            recovery = {route: route(), name, resume: restore};
            sessionStorage.setItem(recoveryKey, JSON.stringify(recovery));
            if(!globalThis.DashboardSnapshot?.recoverShell())location.reload();
            return;
          } catch { /* Show the error when the reload guard cannot be persisted. */ }
        }
        status.textContent = draft ? '加载失败。请先保存修改，再手动刷新页面。' : '加载失败';
        const button = document.createElement('button');
        button.type = 'button';
        button.textContent = '重试';
        button.onclick = retry;
        status.append(' ', button);
        host.prepend(status);
        return;
      }
      clearTimeout(timer);
      status.remove();
      if (!stillHere()) return;
      if (recovery?.name === name && recovery.route === route()) {
        try { sessionStorage.removeItem(recoveryKey); } catch { /* Storage may be unavailable. */ }
        recovery = null;
      }
      return ready();
    }
    return attempt(true);
  }

  async function download(asset) {
    if (asset.pending) return;
    try {
      const response = await fetch(asset.url, {priority: 'low', signal: AbortSignal.timeout(10000)});
      if (response.ok) await response.arrayBuffer();
    } catch { /* Idle warming never reports errors or triggers navigation. */ }
  }

  function shouldWarm(name) {
    const isPhone = Boolean(window.matchMedia?.('(max-width:44rem)')?.matches);
    if (isPhone) return name !== 'outbounds' && name !== 'list';
    return name !== 'mobile-outbounds';
  }

  function warm(name) {
    const group = groups.get(name);
    if (!group || navigator.connection?.saveData || group.warming) return;
    group.warming = Promise.all([...group.styles, ...group.scripts].map(download));
  }

  function warmOnIdle() {
    if (idleScheduled || navigator.connection?.saveData) return;
    idleScheduled = true;
    setTimeout(() => {
      const names = groups.keys();
      const next = async () => {
        let value, done;
        do { ({value, done} = names.next()); } while (!done && !shouldWarm(value));
        if (done || navigator.connection?.saveData) return;
        warm(value);
        await groups.get(value).warming;
        schedule();
      };
      const schedule = () => {
        if (window.requestIdleCallback) window.requestIdleCallback(next);
        else setTimeout(next, 0);
      };
      schedule();
    }, 2000);
  }

  globalThis.PanelAssets = {
    run, warmOnIdle,
    ready: name => Boolean(groups.get(name)?.ready),
    protect: check => draftChecks.push(check),
    hasDraft,
    takeResume() { const result = resume; resume = null; return result; },
  };
})();
