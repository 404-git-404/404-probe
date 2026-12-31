/* Mobile UI shell (<= 44rem): bottom tabs, sticky top bars, quick chips, filter sheet, settings home, tap tooltips. */
(function (root) {
  'use strict';
  const M = root.DashboardModel;
  const ICONS = {
    dev: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="6" rx="2"/><rect x="3" y="14" width="18" height="6" rx="2"/><path d="M7 7h.01M7 17h.01"/></svg>',
    net: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M2 12h4l3-8 5 16 3-8h5"/></svg>',
    out: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 7v10M18 8a8 8 0 0 1-8 8H6"/><circle cx="6" cy="5" r="2"/><circle cx="18" cy="6" r="2"/><circle cx="6" cy="19" r="2"/></svg>',
    set: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h9M19 7h1M4 17h1M11 17h9"/><circle cx="16" cy="7" r="2.6"/><circle cx="8" cy="17" r="2.6"/></svg>',
    find: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-4-4"/></svg>',
    fil: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6h16M7 12h10M10 18h4"/></svg>',
    r: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m9 5 7 7-7 7"/></svg>',
    l: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m15 5-7 7 7 7"/></svg>',
  };
  const SETTINGS_TITLES = {
    update: '检查新版本',
    'system-updates': '系统更新',
    sessions: '已登录的设备',
    password: '修改密码',
    targets: '网络目标',
    regions: 'YouTube 无广告地区',
    backup: '备份',
    ha: '主备',
    clock: '时钟',
    appearance: '外观',
    about: '关于',
  };
  const SHORT_SORTS = {
    name: '名称',
    score: '综合评分',
    performance: '性能分',
    cpu: 'CPU',
    memory: '内存',
    disk: '磁盘',
    rate: '实时网速',
    traffic: '流量',
    latency: '延迟',
    price: '价格',
    renewal: '续费日期',
    upgrade: '待升级',
  };
  const THEME_LABELS = {dark: '深色', light: '浅色', system: '跟随系统'};
  const VALID_TAG_COLOR = c => typeof c === 'string' && /^(blue|sky|cyan|teal|indigo|purple|pink|gray)$/.test(c) ? c : '';

  // Shared pointer-hold guard: defer DOM rebuilds while a finger/pointer is pressed inside a region,
  // flushing only after pointer release and click dispatch complete so live updates never swallow taps.
  function createPressGuard(container, {document: doc = root.document} = {}) {
    if (!container) return {defer: () => false, close() {}};
    const pointers = new Set();
    let postRelease = false;
    let pending = null;
    let releaseTimer = 0;
    let flushTimer = 0;
    const isHeld = () => pointers.size > 0 || postRelease;
    const flush = () => {
      clearTimeout(flushTimer);
      flushTimer = 0;
      if (isHeld() || !pending) return;
      const fn = pending;
      pending = null;
      fn();
    };
    const onDown = event => {
      clearTimeout(releaseTimer);
      releaseTimer = 0;
      clearTimeout(flushTimer);
      flushTimer = 0;
      postRelease = false;
      pointers.add(event.pointerId);
    };
    const onUp = event => {
      if (!pointers.delete(event.pointerId) || pointers.size > 0) return;
      postRelease = true;
      clearTimeout(releaseTimer);
      releaseTimer = setTimeout(() => {
        releaseTimer = 0;
        postRelease = false;
        flush();
      }, 80);
    };
    const onCancel = event => {
      if (!pointers.delete(event.pointerId) || pointers.size > 0) return;
      clearTimeout(releaseTimer);
      releaseTimer = 0;
      postRelease = false;
      if (!flushTimer) flushTimer = setTimeout(flush, 0);
    };
    const onClickCapture = () => {
      if (!postRelease) return;
      clearTimeout(releaseTimer);
      releaseTimer = 0;
      postRelease = false;
      if (pending && !flushTimer) flushTimer = setTimeout(flush, 0);
    };
    const onBlur = () => {
      if (!pointers.size && !postRelease) return;
      pointers.clear();
      clearTimeout(releaseTimer);
      releaseTimer = 0;
      postRelease = false;
      if (!flushTimer) flushTimer = setTimeout(flush, 0);
    };
    container.addEventListener('pointerdown', onDown, {capture: true, passive: true});
    doc.addEventListener('pointerup', onUp, {capture: true, passive: true});
    doc.addEventListener('pointercancel', onCancel, {capture: true, passive: true});
    doc.addEventListener('click', onClickCapture, {capture: true, passive: true});
    root.addEventListener?.('blur', onBlur);
    return {
      defer(retry) {
        if (isHeld()) {
          pending = retry;
          return true;
        }
        pending = null;
        return false;
      },
      close() {
        clearTimeout(releaseTimer);
        clearTimeout(flushTimer);
        pointers.clear();
        postRelease = false;
        pending = null;
        container.removeEventListener('pointerdown', onDown, {capture: true});
        doc.removeEventListener('pointerup', onUp, {capture: true});
        doc.removeEventListener('pointercancel', onCancel, {capture: true});
        doc.removeEventListener('click', onClickCapture, {capture: true});
        root.removeEventListener?.('blur', onBlur);
      },
    };
  }

  function create({
    document: doc = root.document,
    dashboardUI,
    onManage = () => {},
    onAddAgent = () => {},
    onExpense = () => {},
    onUpgradeAll = () => {},
    onOpenDetails = () => {},
    clock = null,
    displayNow = () => Date.now(),
  } = {}) {
    const get = id => doc.getElementById(id);
    const chromeTop = get('m-chrome-top');
    const settingsHome = get('m-settings-home');
    const tabsHost = get('m-tabs');
    const mask = get('m-mask');
    const filterSheet = get('m-sheet-filter');
    const obSheet = get('m-sheet-ob');
    if (!chromeTop || !settingsHome || !tabsHost || !mask || !filterSheet) {
      return {update() {}, openSheet() {}, closeSheets() {}, close() {}};
    }

    const phone = root.matchMedia('(max-width:44rem)');
    const coarse = root.matchMedia('(pointer:coarse)');
    const noHover = root.matchMedia('(hover:none)');
    const isTouchTip = () => phone.matches || coarse.matches || noHover.matches;
    let closed = false;
    let searchOpen = false;
    let activeSheet = null;
    let lastState = null;
    let lastTopKey = '';
    let lastChipsKey = '';
    let lastSettingsKey = '';
    let filterView = null;
    let clockTimer = null;
    let activeTip = null;

    const el = (tag, cls, text) => {
      const node = doc.createElement(tag);
      if (cls) node.className = cls;
      if (text != null) node.textContent = text;
      return node;
    };
    const svg = key => {
      const wrap = doc.createElement('span');
      wrap.innerHTML = ICONS[key] || '';
      return wrap.firstElementChild;
    };

    // Build bottom tabs once.
    const tabButtons = new Map();
    const TAB_ITEMS = [
      ['devices', 'dev', '设备'],
      ['network', 'net', '网络'],
      ['outbounds', 'out', '出站'],
      ['settings', 'set', '设置'],
    ];
    for (const [id, iconKey, label] of TAB_ITEMS) {
      const btn = el('button');
      btn.type = 'button';
      btn.dataset.mTab = id;
      btn.append(svg(iconKey), doc.createTextNode(label));
      btn.addEventListener('click', () => {
        closeSheets();
        if (id === 'devices') dashboardUI.openDevices();
        else if (id === 'network') dashboardUI.openNetwork();
        else if (id === 'outbounds') dashboardUI.openOutbounds();
        else if (id === 'settings') dashboardUI.openSettingsHome();
      });
      tabButtons.set(id, btn);
      tabsHost.append(btn);
    }

    // Top bar persistent containers to preserve input focus during live renders.
    const topHeader = el('header', 'm-top');
    const searchBar = el('div', 'm-search-bar');
    searchBar.hidden = true;
    const searchInput = el('input', 'm-search-input');
    searchInput.type = 'search';
    searchInput.id = 'm-search-input';
    searchInput.placeholder = '搜索名称、主机名、地址…';
    searchInput.autocomplete = 'off';
    searchInput.setAttribute('aria-label', '搜索设备');
    const searchClear = el('button', 'm-search-clear', '清除');
    searchClear.type = 'button';
    searchBar.append(searchInput, searchClear);

    const snapshotBar = el('div', 'm-snapshot-bar');
    snapshotBar.setAttribute('role', 'status');
    snapshotBar.hidden = true;

    const chipsRow = el('div', 'm-chips');
    chipsRow.setAttribute('role', 'group');
    chipsRow.setAttribute('aria-label', '快捷筛选');
    chipsRow.hidden = true;

    chromeTop.replaceChildren(topHeader, searchBar, snapshotBar, chipsRow);

    const topGuard = createPressGuard(topHeader, {document: doc});
    const chipsGuard = createPressGuard(chipsRow, {document: doc});
    const filterGuard = createPressGuard(filterSheet, {document: doc});
    const settingsGuard = createPressGuard(settingsHome, {document: doc});

    searchInput.addEventListener('input', () => {
      dashboardUI.setSearch(searchInput.value);
    });
    searchClear.addEventListener('click', () => {
      if (searchInput.value) {
        searchInput.value = '';
        dashboardUI.setSearch('');
        searchInput.focus();
      } else {
        searchOpen = false;
        searchBar.hidden = true;
        paintTopBar();
      }
    });

    // Soft keyboard / text input focus detection so fixed bottom nav never covers inputs.
    function isTextInput(node) {
      if (!node || node.nodeType !== 1) return false;
      const tag = node.tagName;
      if (tag === 'TEXTAREA' || tag === 'SELECT') return true;
      if (tag === 'INPUT') return !['checkbox', 'radio', 'button', 'submit', 'reset', 'range', 'file'].includes(node.type);
      return Boolean(node.isContentEditable);
    }
    let kbBlurTimer = 0;
    function syncKeyboard() {
      if (!phone.matches) {
        doc.documentElement.classList.remove('m-kb-open');
        return;
      }
      const vv = root.visualViewport;
      const viewportShrunk = Boolean(vv && root.innerHeight > 0 && vv.height < root.innerHeight * 0.78);
      const focusedInput = isTextInput(doc.activeElement);
      doc.documentElement.classList.toggle('m-kb-open', viewportShrunk || focusedInput);
    }
    const onFocusIn = () => { clearTimeout(kbBlurTimer); syncKeyboard(); };
    const onFocusOut = () => { clearTimeout(kbBlurTimer); kbBlurTimer = setTimeout(syncKeyboard, 260); };
    doc.addEventListener('focusin', onFocusIn, true);
    doc.addEventListener('focusout', onFocusOut, true);
    root.visualViewport?.addEventListener('resize', syncKeyboard);

    // Tap-to-show floating tooltip on phone & touch (iPad) for hover-only [title] explanations.
    const TAP_TIP_SELECTOR = '.net-heat-cell[title], .targets-used[title], .su-held-back-text[title], .su-held-back-sub[title], .value-medal[title], .c7-cyc-mark[title], .c7-quota[title], .public-egress [title], #ab-commit[title], .sb-fp[title], .sb-sha[title]';
    function hideTapTip() {
      if (!activeTip) return;
      activeTip.node.remove();
      activeTip = null;
    }
    function showTapTip(target, message) {
      hideTapTip();
      const tip = el('div', 'm-tip', message);
      tip.setAttribute('role', 'tooltip');
      doc.body.append(tip);
      const anchor = target.getBoundingClientRect();
      const box = tip.getBoundingClientRect();
      const margin = 10, gap = 6;
      const vw = doc.documentElement.clientWidth || root.innerWidth;
      const vh = doc.documentElement.clientHeight || root.innerHeight;
      const left = Math.max(margin, Math.min(anchor.left + (anchor.width - box.width) / 2, vw - box.width - margin));
      const above = anchor.top - gap - box.height;
      const below = anchor.bottom + gap;
      const top = above >= margin ? above : Math.min(below, vh - box.height - margin);
      tip.style.left = left + 'px';
      tip.style.top = Math.max(margin, top) + 'px';
      activeTip = {node: tip, target};
    }
    const onDocClickTip = event => {
      if (!isTouchTip()) return;
      const hit = event.target?.closest?.(TAP_TIP_SELECTOR);
      if (hit && hit.title) {
        event.stopPropagation();
        if (activeTip?.target === hit) hideTapTip();
        else showTapTip(hit, hit.title);
        return;
      }
      if (activeTip && !activeTip.node.contains(event.target)) hideTapTip();
    };
    doc.addEventListener('click', onDocClickTip, true);
    root.addEventListener('scroll', hideTapTip, {capture: true, passive: true});

    // Bottom sheet lifecycle (shared between filter sheet and outbounds choice sheet).
    let sheetOnClose = null;
    function closeSheets({notify = true} = {}) {
      const closing = activeSheet;
      const cb = sheetOnClose;
      activeSheet = null;
      sheetOnClose = null;
      mask.classList.remove('open');
      mask.hidden = true;
      for (const s of [filterSheet, obSheet]) {
        if (!s) continue;
        s.classList.remove('open');
        s.hidden = true;
      }
      if (notify && closing && typeof cb === 'function') cb();
    }
    function openSheet(sheetEl, onClose = null) {
      if (!phone.matches || !sheetEl) return;
      if (activeSheet && activeSheet !== sheetEl) closeSheets();
      activeSheet = sheetEl;
      sheetOnClose = onClose;
      mask.hidden = false;
      sheetEl.hidden = false;
      // Ensure transition triggers on next frame.
      root.requestAnimationFrame(() => {
        if (activeSheet !== sheetEl) return;
        mask.classList.add('open');
        sheetEl.classList.add('open');
      });
    }
    mask.addEventListener('click', () => closeSheets());
    const onKeyDown = event => {
      if (event.key === 'Escape' && activeSheet) {
        event.preventDefault();
        closeSheets();
      }
    };
    doc.addEventListener('keydown', onKeyDown);

    function currentTabKey(page) {
      if (page === 'devices') return 'devices';
      if (page === 'network' || page.startsWith('network/')) return 'network';
      if (page === 'outbounds' || page.startsWith('outbounds/')) return 'outbounds';
      return 'settings';
    }

    function hasActiveFilters(p) {
      return Boolean(
        p.groups.length || p.tags.length || p.countries.length || p.youtubeRegions.length ||
        p.statuses.length || p.quick.length || p.sort !== 'name' || p.sortDir !== 'asc'
      );
    }

    function paintTopBar() {
      if (!phone.matches || !lastState) return;
      const {page, agents, model, prefs, outboundCount} = lastState;
      const summary = model.summary;
      const showSearch = page === 'devices' || page === 'network' || page === 'outbounds' || page.startsWith('outbounds/');
      const searchActive = Boolean(prefs.search.trim());
      const filterActive = hasActiveFilters(prefs);
      if (searchActive) searchOpen = true;
      if (!showSearch) searchOpen = false;
      searchBar.hidden = !searchOpen;
      if (searchInput.value !== prefs.search && doc.activeElement !== searchInput) {
        searchInput.value = prefs.search;
      }
      searchClear.textContent = searchInput.value ? '清除' : '取消';

      // Snapshot status banner
      const snapNode = get('snapshot-stream');
      const snapText = snapNode && !snapNode.hidden ? snapNode.textContent.trim() : '';
      snapshotBar.hidden = !snapText;
      if (snapText && snapshotBar.textContent !== snapText) snapshotBar.textContent = snapText;

      let title = '设备', sub = '', backTo = null, detailAgentID = '';
      if (page === 'devices') {
        title = '设备';
        sub = summary.registered ? `在线 ${summary.online} / ${summary.registered}` : '';
      } else if (page === 'network') {
        title = '网络';
        sub = summary.registered
          ? (model.list.length !== summary.registered ? `${model.list.length} / ${summary.registered} 台` : `${summary.registered} 台`)
          : '';
      } else if (page.startsWith('network/')) {
        detailAgentID = decodeURIComponent(page.slice(8));
        const agent = agents.get(detailAgentID);
        title = agent?.name || agent?.state?.hostname || '网络详情';
        backTo = () => dashboardUI.navigateBack('network');
      } else if (page === 'outbounds' || page.startsWith('outbounds/')) {
        title = '出站';
        sub = typeof outboundCount === 'number' ? `${outboundCount} 台` : '';
      } else if (page === 'settings') {
        title = '设置';
      } else if (Object.hasOwn(SETTINGS_TITLES, page)) {
        title = SETTINGS_TITLES[page];
        backTo = () => dashboardUI.navigateBack('settings');
      }

      const key = JSON.stringify([page, title, sub, Boolean(backTo), detailAgentID, showSearch, searchOpen, searchActive, filterActive]);
      if (key === lastTopKey) return;
      if (topGuard.defer(() => paintTopBar())) return;
      lastTopKey = key;

      const children = [];
      if (backTo) {
        const backBtn = el('button', 'm-back');
        backBtn.type = 'button';
        backBtn.setAttribute('aria-label', '返回');
        backBtn.append(svg('l'), doc.createTextNode('返回'));
        backBtn.addEventListener('click', backTo);
        children.push(backBtn);
      }
      const h1 = el('h1');
      h1.append(doc.createTextNode(title));
      if (sub) h1.append(el('small', '', sub));
      children.push(h1);

      if (detailAgentID) {
        const detailBtn = el('button', 'm-btn', '设备详情');
        detailBtn.type = 'button';
        detailBtn.dataset.mGoDetail = detailAgentID;
        detailBtn.addEventListener('click', () => onOpenDetails(detailAgentID, detailBtn));
        children.push(detailBtn);
      }

      if (showSearch) {
        const findBtn = el('button', 'm-ic');
        findBtn.type = 'button';
        findBtn.setAttribute('aria-label', '搜索');
        findBtn.dataset.on = String(searchOpen || searchActive);
        findBtn.append(svg('find'));
        findBtn.addEventListener('click', () => {
          searchOpen = !searchOpen;
          if (!searchOpen && prefs.search) {
            searchInput.value = '';
            dashboardUI.setSearch('');
          }
          searchBar.hidden = !searchOpen;
          paintTopBar();
          if (searchOpen) searchInput.focus();
        });

        const filBtn = el('button', 'm-ic');
        filBtn.type = 'button';
        filBtn.setAttribute('aria-label', '筛选和排序');
        filBtn.dataset.on = String(filterActive);
        filBtn.append(svg('fil'));
        filBtn.addEventListener('click', () => {
          paintFilterSheet(true);
          openSheet(filterSheet);
        });
        children.push(findBtn, filBtn);
      }
      topHeader.replaceChildren(...children);
    }

    function paintQuickChips() {
      if (!phone.matches || !lastState) return;
      const {page, model, prefs} = lastState;
      const show = page === 'devices';
      chipsRow.hidden = !show;
      if (!show) return;
      const s = model.summary;
      const isAll = !prefs.quick.length && !prefs.statuses.length;
      const items = [
        {id: 'all', label: `全部 ${s.registered}`, tone: '', on: isAll, disabled: false},
        {id: 'health', label: `需要关注 ${s.health}`, tone: s.health > 0 ? 'warn' : '', on: prefs.quick.includes('health'), disabled: !s.health && !prefs.quick.includes('health')},
        {id: 'renewal', label: `7 天内续费 ${s.renewal}`, tone: '', on: prefs.quick.includes('renewal'), disabled: !s.renewal && !prefs.quick.includes('renewal')},
        {id: 'offline', label: `离线 ${s.offline}`, tone: s.offline > 0 ? 'bad' : '', on: prefs.statuses.includes('offline'), disabled: !s.offline && !prefs.statuses.includes('offline')},
      ];
      if (s.paused > 0 || prefs.statuses.includes('paused')) {
        items.push({id: 'paused', label: `暂停 ${s.paused}`, tone: '', on: prefs.statuses.includes('paused'), disabled: !s.paused && !prefs.statuses.includes('paused')});
      }
      if (s.upgrade > 0 || prefs.quick.includes('upgrade')) {
        items.push({id: 'upgrade', label: `待升级 ${s.upgrade}`, tone: '', on: prefs.quick.includes('upgrade'), disabled: !s.upgrade && !prefs.quick.includes('upgrade')});
      }
      const key = JSON.stringify(items);
      if (key === lastChipsKey) return;
      if (chipsGuard.defer(() => paintQuickChips())) return;
      lastChipsKey = key;

      chipsRow.replaceChildren(...items.map(item => {
        const btn = el('button', 'm-chip' + (item.tone ? ' ' + item.tone : ''), item.label);
        btn.type = 'button';
        btn.dataset.mQuick = item.id;
        btn.setAttribute('aria-pressed', String(item.on));
        btn.disabled = item.disabled;
        btn.addEventListener('click', () => {
          if (item.id === 'all') dashboardUI.clearQuickAndStatus();
          else if (item.id === 'offline' || item.id === 'paused') dashboardUI.toggleStatus(item.id);
          else dashboardUI.apply(item.id);
        });
        return btn;
      }));
    }

    function paintFilterSheet(force = false) {
      if (!phone.matches || !lastState) return;
      if (!force && activeSheet !== filterSheet) return;
      const {agents, catalog, model, prefs} = lastState;
      const activeView = dashboardUI.effectiveView();

      const totals = {groups: new Map(), tags: new Map(), countries: new Map(), statuses: new Map()};
      const groupNames = new Map(catalog.groups.map(g => [g.id, g.name]));
      groupNames.set(M.UNGROUPED, '未分组');
      const bump = (k, id) => totals[k].set(id, (totals[k].get(id) || 0) + 1);
      for (const a of agents.values()) {
        if (a.revoked) continue;
        bump('groups', groupNames.has(a.group_id) ? a.group_id : M.UNGROUPED);
        for (const tid of a.tag_ids || []) bump('tags', tid);
        bump('countries', a.country_code || 'unknown');
        bump('statuses', M.lifecycle(a));
      }
      const sortedGroups = [...catalog.groups].sort((a, b) => a.sort_order - b.sort_order || a.id.localeCompare(b.id));
      const ungroupedCount = totals.groups.get(M.UNGROUPED) || 0;
      const showUngrouped = ungroupedCount > 0 && sortedGroups.length > 0;
      const countryRows = [...totals.countries].sort(([a], [b]) => a.localeCompare(b))
        .map(([code, n]) => [code, dashboardUI.countryName(code), n]);
      const tagRows = catalog.tags.map(t => [t.id, t.name, totals.tags.get(t.id) || 0, t.color || '']);

      const structKey = JSON.stringify([
        sortedGroups.map(g => [g.id, g.name]),
        showUngrouped,
        tagRows.map(([id, name, , color]) => [id, name, color]),
        countryRows.map(([code, label]) => [code, label]),
      ]);

      if (!filterView || filterView.structKey !== structKey) {
        if (filterView && filterGuard.defer(() => paintFilterSheet(false))) return;
        const prevBody = filterSheet.querySelector('.m-sheet-body');
        const savedScroll = prevBody ? prevBody.scrollTop : 0;

        const h3 = el('h3', '', '筛选和排序');
        const nextBody = el('div', 'm-sheet-body');
        const viewBtns = new Map();
        const sortBtns = new Map();
        const statusBtns = new Map();
        const groupBtns = new Map();
        const tagBtns = new Map();
        const countryBtns = new Map();

        // 1. 显示 (View Mode)
        nextBody.append(el('div', 'm-sec', '显示'));
        const viewWrap = el('div', 'm-wrap');
        for (const [mode, label] of [['compact', '简洁卡片'], ['cards', '完整卡片']]) {
          const b = el('button', 'm-chip', label);
          b.type = 'button';
          b.dataset.mView = mode;
          b.addEventListener('click', () => dashboardUI.setView(mode));
          viewWrap.append(b);
          viewBtns.set(mode, b);
        }
        nextBody.append(viewWrap);

        // 2. 排序 (Sort)
        nextBody.append(el('div', 'm-sec', '排序'));
        const sortWrap = el('div', 'm-wrap');
        for (const [sKey, fullLabel] of Object.entries(M.SORTS)) {
          const shortLabel = SHORT_SORTS[sKey] || fullLabel;
          const b = el('button', 'm-chip', shortLabel);
          b.type = 'button';
          b.dataset.mSort = sKey;
          b.addEventListener('click', () => dashboardUI.sortBy(sKey));
          sortWrap.append(b);
          sortBtns.set(sKey, {btn: b, shortLabel});
        }
        nextBody.append(sortWrap);

        // 3. 状态 (Status: online, offline, paused)
        nextBody.append(el('div', 'm-sec', '状态'));
        const statusWrap = el('div', 'm-wrap');
        for (const [id, label] of Object.entries(M.STATUS)) {
          const b = el('button', 'm-chip', `${label} ${totals.statuses.get(id) || 0}`);
          b.type = 'button';
          b.dataset.mStatus = id;
          b.addEventListener('click', () => dashboardUI.toggleStatusFilter(id));
          statusWrap.append(b);
          statusBtns.set(id, {btn: b, label});
        }
        nextBody.append(statusWrap);

        // 4. 分组 + 管理分组
        const gHead = el('div', 'm-sec-head');
        gHead.append(el('div', 'm-sec', '分组'));
        const gManage = el('button', 'm-sec-action', '管理分组');
        gManage.type = 'button';
        gManage.addEventListener('click', () => {
          closeSheets();
          onManage('groups', topHeader.querySelector('[aria-label="筛选和排序"]'));
        });
        gHead.append(gManage);
        nextBody.append(gHead);

        const gWrap = el('div', 'm-wrap');
        const addGroupChip = (id, name) => {
          const b = el('button', 'm-chip', name);
          b.type = 'button';
          b.dataset.mGroup = id;
          b.addEventListener('click', () => {
            if (id === '__all_devices') dashboardUI.clearGroup();
            else dashboardUI.selectGroup(id);
          });
          gWrap.append(b);
          groupBtns.set(id, {btn: b, name});
        };
        addGroupChip('__all_devices', '全部设备');
        addGroupChip(M.ALL_GROUPS, '全部分组');
        for (const g of sortedGroups) {
          addGroupChip(g.id, g.name);
        }
        if (showUngrouped) {
          addGroupChip(M.UNGROUPED, '未分组');
        }
        nextBody.append(gWrap);

        // 5. 标签 + 管理标签
        const tHead = el('div', 'm-sec-head');
        tHead.append(el('div', 'm-sec', '标签'));
        const tManage = el('button', 'm-sec-action', '管理标签');
        tManage.type = 'button';
        tManage.addEventListener('click', () => {
          closeSheets();
          onManage('tags', topHeader.querySelector('[aria-label="筛选和排序"]'));
        });
        tHead.append(tManage);
        nextBody.append(tHead);

        const tWrap = el('div', 'm-wrap');
        if (tagRows.length) {
          for (const [id, name, count, color] of tagRows) {
            const b = el('button', 'm-chip', `${name} ${count}`);
            b.type = 'button';
            b.dataset.mTag = id;
            const validColor = VALID_TAG_COLOR(color);
            if (validColor) b.dataset.tagColor = validColor;
            b.addEventListener('click', () => dashboardUI.toggleTag(id));
            tWrap.append(b);
            tagBtns.set(id, {btn: b, name});
          }
        } else {
          tWrap.append(el('span', 'm-sub', '还没有标签'));
        }
        nextBody.append(tWrap);

        // 6. 国家/地区 (incl. YouTube 无广告地区)
        nextBody.append(el('div', 'm-sec', '国家/地区'));
        const cWrap = el('div', 'm-wrap');
        for (const [code, label, count] of countryRows) {
          const b = el('button', 'm-chip', `${label} ${count}`);
          b.type = 'button';
          b.dataset.mCountry = code;
          b.addEventListener('click', () => dashboardUI.toggleCountry(code));
          cWrap.append(b);
          countryBtns.set(code, {btn: b, label});
        }
        const ytBtn = el('button', 'm-chip');
        ytBtn.type = 'button';
        ytBtn.dataset.mYoutube = 'ad-free';
        const ytDot = el('i', 'm-yt-dot');
        ytDot.setAttribute('aria-hidden', 'true');
        const ytText = doc.createTextNode('');
        ytBtn.append(ytDot, ytText);
        ytBtn.addEventListener('click', () => dashboardUI.toggleYoutubeAdFree());
        cWrap.append(ytBtn);
        nextBody.append(cWrap);

        // Footer: 清除 + 显示 N 台
        const foot = el('div', 'm-sheet-foot');
        const resetBtn = el('button', 'm-btn', '清除');
        resetBtn.type = 'button';
        resetBtn.addEventListener('click', () => {
          searchInput.value = '';
          dashboardUI.clearFilters();
        });
        const doneBtn = el('button', 'm-btn primary', '');
        doneBtn.type = 'button';
        doneBtn.addEventListener('click', () => closeSheets());
        foot.append(resetBtn, doneBtn);

        filterSheet.replaceChildren(h3, nextBody, foot);
        if (savedScroll) nextBody.scrollTop = savedScroll;
        filterView = {structKey, viewBtns, sortBtns, statusBtns, groupBtns, tagBtns, countryBtns, ytBtn, ytText, doneBtn};
      }

      // Incremental state & count update in place so live SSE ticks never drop taps or jump scroll.
      const setPressed = (btn, on) => {
        const val = String(Boolean(on));
        if (btn.getAttribute('aria-pressed') !== val) btn.setAttribute('aria-pressed', val);
      };
      const setText = (btn, txt) => { if (btn.textContent !== txt) btn.textContent = txt; };
      for (const [mode, btn] of filterView.viewBtns) setPressed(btn, activeView === mode);
      for (const [sKey, {btn, shortLabel}] of filterView.sortBtns) {
        const active = prefs.sort === sKey;
        setPressed(btn, active);
        setText(btn, shortLabel + (active ? (prefs.sortDir === 'desc' ? ' ↓' : ' ↑') : ''));
      }
      for (const [id, {btn, label}] of filterView.statusBtns) {
        setPressed(btn, prefs.statuses.includes(id));
        setText(btn, `${label} ${totals.statuses.get(id) || 0}`);
      }
      for (const [id, {btn, name}] of filterView.groupBtns) {
        setPressed(btn, id === '__all_devices' ? !prefs.groups.length : prefs.groups.includes(id));
        if (id !== '__all_devices' && id !== M.ALL_GROUPS) {
          setText(btn, `${name} ${totals.groups.get(id) || 0}`);
        }
      }
      for (const [id, {btn, name}] of filterView.tagBtns) {
        setPressed(btn, prefs.tags.includes(id));
        setText(btn, `${name} ${totals.tags.get(id) || 0}`);
      }
      for (const [code, {btn, label}] of filterView.countryBtns) {
        setPressed(btn, prefs.countries.includes(code));
        setText(btn, `${label} ${totals.countries.get(code) || 0}`);
      }
      setPressed(filterView.ytBtn, prefs.youtubeRegions.includes(M.AD_FREE));
      const ytLabel = `YouTube 无广告地区 ${model.youtubeFreeCount}`;
      if (filterView.ytText.nodeValue !== ytLabel) filterView.ytText.nodeValue = ytLabel;
      setText(filterView.doneBtn, `显示 ${model.list.length} 台`);
    }

    function formatShortClockTime(date, timezone) {
      const full = root.ClockWidget?.formatCityTime?.(date, timezone) || '--:--:--';
      return full.slice(0, 5);
    }

    function formatClockSubtitle(city) {
      const parts = [city.name || ''];
      if (city.weather && typeof city.weather === 'object') {
        const temp = root.ClockWidget?.formatTemperature?.(city.weather.temperature_c);
        const info = root.ClockWidget?.describeWeatherCode?.(city.weather.weather_code);
        const weatherStr = [temp ? temp.replace('°C', '°') : '', info?.text && info.text !== '未知' ? info.text : ''].filter(Boolean).join(' ');
        if (weatherStr) parts.push(weatherStr);
      }
      return parts.filter(Boolean).join(' · ');
    }

    function updateSettingsClockTimes() {
      if (!phone.matches || settingsHome.hidden) return;
      const nowDate = new Date(displayNow());
      for (const node of settingsHome.querySelectorAll('[data-m-clock-tz]')) {
        const tz = node.dataset.mClockTz;
        const next = formatShortClockTime(nowDate, tz);
        if (node.textContent !== next) node.textContent = next;
      }
    }

    function syncClockTimer(active) {
      if (clockTimer) { clearInterval(clockTimer); clockTimer = null; }
      if (active && !closed) clockTimer = setInterval(updateSettingsClockTimes, 1000);
    }

    function countSystemUpdates(agents) {
      let count = 0;
      for (const a of agents.values()) {
        if (a.revoked || a.disabled_at) continue;
        const su = a.system_update;
        if (su && Number(su.upgradable_count) > 0) count++;
      }
      return count;
    }

    function paintSettingsHome() {
      if (!phone.matches || !lastState) return;
      const {page, agents, catalog, model, prefs, server} = lastState;
      const show = page === 'settings';
      settingsHome.hidden = !show;
      syncClockTimer(show);
      if (!show) return;

      const s = model.summary;
      const expenses = catalog.expenses || null;
      const expenseValue = expenses && expenses.included_count !== 0
        ? '$' + (prefs.expensePeriod === 'yearly' ? expenses.yearly_usd : expenses.monthly_usd)
        : '—';
      const expenseLabel = prefs.expensePeriod === 'yearly' ? '每年支出' : '每月支出';
      const cities = clock?.cities?.() || [];
      const sysUpdateBtn = doc.querySelector('[data-settings="system-updates"]');
      const showSysUpdates = Boolean(sysUpdateBtn && !sysUpdateBtn.hidden);
      const sysUpdateCount = countSystemUpdates(agents);
      const upgradeAllBtn = get('overview-upgrade-all');
      const showUpgradeAll = Boolean(upgradeAllBtn && !upgradeAllBtn.hidden && s.upgrade > 0);
      const addAgentDisabled = Boolean(get('add-agent')?.disabled);
      const logoutDisabled = Boolean(get('logout')?.disabled);
      const themePref = root.ProbeTheme?.preference?.() || root.ProbeTheme?.get?.() || 'dark';
      const themeLabel = THEME_LABELS[themePref] || themePref;
      const backupAlert = get('panel-backup-failure') && !get('panel-backup-failure').hidden ? '备份失败' : '';
      const haAlertEl = get('panel-ha-alert');
      const haAlert = haAlertEl && !haAlertEl.hidden ? haAlertEl.textContent.trim() : '';
      const haAlertTone = haAlertEl?.dataset.tone === 'warning' ? 'warn' : haAlert ? 'bad' : '';
      const updateEl = get('panel-update');
      const updateNote = updateEl && !updateEl.hidden ? updateEl.textContent.trim() : '';
      const servedEl = get('served-by');
      const servedNote = servedEl && !servedEl.hidden ? servedEl.textContent.trim() : '';
      const versionStr = server?.version && server.version !== 'unknown' ? server.version : (get('server-version')?.textContent?.trim() || '');

      const key = JSON.stringify([
        s.online, s.registered, s.upgrade, expenseValue, expenseLabel,
        cities.map(c => [c.name, c.timezone, c.weather?.temperature_c, c.weather?.weather_code]),
        showSysUpdates, sysUpdateCount, showUpgradeAll, addAgentDisabled, logoutDisabled,
        themeLabel, backupAlert, haAlert, haAlertTone, updateNote, servedNote, versionStr,
      ]);
      if (key === lastSettingsKey) {
        updateSettingsClockTimes();
        return;
      }
      if (settingsGuard.defer(() => paintSettingsHome())) return;
      lastSettingsKey = key;

      const frag = doc.createDocumentFragment();
      const nowDate = new Date(displayNow());

      // Overview + Clock 2-col card
      const ov = el('section', 'm-box m-ov');
      const onlineCell = el('button', 'm-ov-cell');
      onlineCell.type = 'button';
      onlineCell.append(el('b', '', `${s.online} / ${s.registered}`), el('span', '', '在线'));
      onlineCell.addEventListener('click', () => dashboardUI.openDevices());
      ov.append(onlineCell);

      const expCell = el('button', 'm-ov-cell');
      expCell.type = 'button';
      expCell.append(el('b', '', expenseValue), el('span', '', expenseLabel));
      expCell.addEventListener('click', () => onExpense(expCell));
      ov.append(expCell);

      for (const city of cities) {
        const cell = el('button', 'm-ov-cell');
        cell.type = 'button';
        const timeB = el('b', '', formatShortClockTime(nowDate, city.timezone));
        timeB.dataset.mClockTz = city.timezone || '';
        cell.append(timeB, el('span', '', formatClockSubtitle(city)));
        cell.addEventListener('click', () => dashboardUI.openSettings('clock'));
        ov.append(cell);
      }
      frag.append(ov);

      const makeRow = ({label, sub = '', subTone = '', danger = false, disabled = false, section = '', onClick = null}) => {
        const btn = el('button', 'm-row' + (danger ? ' danger' : ''));
        btn.type = 'button';
        if (section) btn.dataset.mSettings = section;
        btn.disabled = disabled;
        btn.append(el('span', '', label));
        if (sub) {
          const i = el('i', subTone === 'bad' ? 'm-alert-bad' : subTone === 'warn' ? 'm-alert-warn' : '', sub);
          btn.append(i);
        }
        if (!danger) btn.append(svg('r'));
        btn.addEventListener('click', () => {
          if (onClick) onClick(btn);
          else if (section) dashboardUI.openSettings(section);
        });
        return btn;
      };

      // Group 1: 添加 Agent, 支出明细, 系统更新, (全部升级 if available)
      const g1 = el('section', 'm-box');
      g1.append(makeRow({label: '添加 Agent', disabled: addAgentDisabled, onClick: () => onAddAgent()}));
      g1.append(makeRow({label: '支出明细', onClick: btn => onExpense(btn)}));
      if (showSysUpdates) {
        g1.append(makeRow({
          label: '系统更新',
          sub: sysUpdateCount > 0 ? `${sysUpdateCount} 台可更新` : '',
          section: 'system-updates',
        }));
      }
      if (showUpgradeAll) {
        g1.append(makeRow({
          label: '全部升级',
          sub: `${s.upgrade} 台待升级`,
          onClick: () => onUpgradeAll(),
        }));
      }
      frag.append(g1, el('div', 'm-gap'));

      // Group 2: 已登录的设备, 修改密码
      const g2 = el('section', 'm-box');
      g2.append(makeRow({label: '已登录的设备', section: 'sessions'}));
      g2.append(makeRow({label: '修改密码', section: 'password'}));
      frag.append(g2, el('div', 'm-gap'));

      // Group 3: Settings items
      const g3 = el('section', 'm-box');
      g3.append(makeRow({label: '网络目标', section: 'targets'}));
      g3.append(makeRow({label: 'YouTube 无广告地区', section: 'regions'}));
      g3.append(makeRow({label: '备份', sub: backupAlert, subTone: backupAlert ? 'bad' : '', section: 'backup'}));
      g3.append(makeRow({label: '主备', sub: haAlert, subTone: haAlertTone, section: 'ha'}));
      g3.append(makeRow({label: '时钟', section: 'clock'}));
      g3.append(makeRow({label: '外观', sub: themeLabel, section: 'appearance'}));
      g3.append(makeRow({label: '检查新版本', sub: updateNote, subTone: updateNote ? 'warn' : '', section: 'update'}));
      g3.append(makeRow({label: '关于', sub: versionStr, section: 'about'}));
      frag.append(g3, el('div', 'm-gap'));

      // Group 4: 退出登录
      const g4 = el('section', 'm-box');
      g4.append(makeRow({
        label: '退出登录',
        danger: true,
        disabled: logoutDisabled,
        onClick: () => get('logout')?.click(),
      }));
      frag.append(g4);

      if (servedNote) {
        frag.append(el('p', 'm-served-note', servedNote.replace(/^·\s*/, '')));
      }

      settingsHome.replaceChildren(frag);
    }

    function paintTabs(page) {
      const current = currentTabKey(page);
      for (const [id, btn] of tabButtons) {
        if (id === current) btn.setAttribute('aria-current', 'page');
        else btn.removeAttribute('aria-current');
      }
    }

    function syncVisibility() {
      const isPhone = phone.matches;
      chromeTop.hidden = !isPhone;
      tabsHost.hidden = !isPhone;
      if (!isPhone) {
        settingsHome.hidden = true;
        closeSheets({notify: false});
        hideTapTip();
        syncClockTimer(false);
        doc.documentElement.classList.remove('m-kb-open');
      }
    }

    function update({page, agents, catalog, model, prefs, server, outboundCount} = {}) {
      lastState = {page, agents, catalog, model, prefs, server, outboundCount};
      syncVisibility();
      if (!phone.matches) return;
      paintTabs(page);
      paintTopBar();
      paintQuickChips();
      paintSettingsHome();
      paintFilterSheet(false);
    }

    const onThemeChange = () => { paintSettingsHome(); };
    const onClockUpdated = () => { paintSettingsHome(); };
    const onBreakpoint = () => {
      syncVisibility();
      if (phone.matches && lastState) {
        update(lastState);
      }
    };
    const onPageChange = () => {
      closeSheets();
      hideTapTip();
      if (phone.matches) paintTabs(dashboardUI.page());
    };

    root.addEventListener('404-probe:themechange', onThemeChange);
    doc.addEventListener('404-probe:clock-updated', onClockUpdated);
    doc.addEventListener('dashboard:page', onPageChange);
    phone.addEventListener('change', onBreakpoint);
    let chromeObserver = null;
    if (typeof root.MutationObserver === 'function') {
      chromeObserver = new root.MutationObserver(() => {
        if (!phone.matches || !lastState) return;
        paintTopBar();
        paintSettingsHome();
      });
      for (const id of ['logout', 'add-agent', 'snapshot-stream', 'panel-backup-failure', 'panel-ha-alert', 'panel-update', 'served-by', 'overview-upgrade-all']) {
        const node = get(id);
        if (node) chromeObserver.observe(node, {attributes: true, attributeFilter: ['disabled', 'hidden'], childList: true, characterData: true, subtree: true});
      }
      const sysUpdateBtn = doc.querySelector('[data-settings="system-updates"]');
      if (sysUpdateBtn) chromeObserver.observe(sysUpdateBtn, {attributes: true, attributeFilter: ['hidden']});
    }
    syncVisibility();

    return {
      update,
      openSheet,
      closeSheets,
      isSheetOpen: sheet => activeSheet === sheet,
      close() {
        closed = true;
        chromeObserver?.disconnect();
        topGuard.close();
        chipsGuard.close();
        filterGuard.close();
        settingsGuard.close();
        syncClockTimer(false);
        hideTapTip();
        closeSheets({notify: false});
        clearTimeout(kbBlurTimer);
        doc.removeEventListener('focusin', onFocusIn, true);
        doc.removeEventListener('focusout', onFocusOut, true);
        doc.removeEventListener('click', onDocClickTip, true);
        doc.removeEventListener('keydown', onKeyDown);
        doc.removeEventListener('404-probe:clock-updated', onClockUpdated);
        doc.removeEventListener('dashboard:page', onPageChange);
        root.removeEventListener('scroll', hideTapTip, {capture: true});
        root.removeEventListener('404-probe:themechange', onThemeChange);
        root.visualViewport?.removeEventListener('resize', syncKeyboard);
        phone.removeEventListener('change', onBreakpoint);
      },
    };
  }

  root.MobileUI = {create, createPressGuard, ICONS, SETTINGS_TITLES};
})(globalThis);
