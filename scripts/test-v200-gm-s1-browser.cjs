'use strict';
const fs = require('node:fs');
const path = require('node:path');
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

const settle = page => page.waitForFunction(() => !renderFrame);

async function openPanel(browserInstance, {width = 1440, height = 960, theme = 'light', n = 28, preferences = null, panelState = {enabled: false}, responseNodeHeader = ''} = {}) {
  const streams = new Set();
  let curPanel = panelState;
  let curNodeHeader = responseNodeHeader;
  let eventsConnections = 0;
  let writeCount = 0;
  let writeResponder = null;
  let f = null;

  const handler = async ({req, res, url, body, json, fail}) => {
    if (curNodeHeader && req.method === 'GET' && url.pathname.startsWith('/api/v1/web/') && url.pathname !== '/api/v1/web/events') {
      res.setHeader('X-404-Probe-Node', curNodeHeader);
    }
    if (url.pathname === '/api/v1/web/version') {
      json({version: 'v1.0.10', commit: '1'.repeat(40), schema_version: 38, upgrade_eligible: true, one_click_install: true, update: {enabled: true, newer: false, checked_at: 1}});
      return true;
    }
    if (url.pathname === '/api/v1/web/settings/update-check') {
      if (req.method === 'GET') { json({enabled: true, newer: false, checked_at: 1}); return true; }
      if (writeResponder) {
        writeCount++;
        const reply = writeResponder({req, url, body});
        if (reply) { json(reply.body, reply.status); return true; }
      }
      json({enabled: Boolean(body?.enabled), newer: false, checked_at: Date.now()});
      return true;
    }
    if (url.pathname === '/api/v1/web/panel') {
      if (curPanel === 404) { fail('not_found', 404); return true; }
      json(curPanel);
      return true;
    }
    if (url.pathname === '/api/v1/web/events') {
      eventsConnections++;
      res.writeHead(200, {'Content-Type': 'text/event-stream', 'Cache-Control': 'no-store'});
      res.write('retry: 3000\n\n');
      if (curPanel && curPanel !== 404 && curPanel.enabled) {
        res.write('event: panel\ndata: ' + JSON.stringify(curPanel) + '\n\n');
      }
      streams.add(res);
      req.on('close', () => streams.delete(res));
      return true;
    }
    if (url.pathname === '/api/v1/web/network-quality/fleet') {
      const machines = f.state.items.map(a => ({
        agent_id: a.agent_id, name: a.name,
        status: a.disabled_at ? 'paused' : a.online ? 'online' : 'offline',
        server_local: !!a.server_local, current_alerts: a.network?.active ? 1 : 0,
        worst_p50_ms: 25, worst_loss_percent: 0, targets_total: 1, targets_ok: 1,
      }));
      json({window: '24h', family: 'ipv4', protocol: 'tcp', server_now: Date.now(), machines, alerts: []});
      return true;
    }
    if (url.pathname === '/api/v1/web/outbounds') {
      const items = f.state.items.map(a => ({
        agent_id: a.agent_id, name: a.name, online: a.online, disabled_at: a.disabled_at,
        status: 'connected', selector_count: 1, node_count: 2,
        selectors: [{name: 'YouTube', current: '直连', choices: ['直连', '备用出口']}],
      }));
      json({items, server_now: Date.now()});
      return true;
    }
    if (/^\/api\/v1\/web\/agents\/[a-f0-9]{32}\/outbounds\/canvas$/.test(url.pathname)) {
      const id = url.pathname.split('/')[5];
      const a = f.state.items.find(x => x.agent_id === id);
      json({
        agent_id: id, name: a?.name || id, online: true, status: 'connected',
        graph: {
          nodes: [
            {name: 'YouTube', kind: 'selector', current: '直连', choices: ['直连', '备用出口']},
            {name: '直连', kind: 'direct'},
            {name: '备用出口', kind: 'outbound'},
          ],
          edges: [
            {from: 'YouTube', to: '直连', active: true},
            {from: 'YouTube', to: '备用出口', active: false},
          ],
        },
      });
      return true;
    }
    if (url.pathname === '/api/v1/web/upgrade-all' && req.method === 'GET') {
      json({supported: true, eligible: f.state.items.filter(a => a.version === 'v1.0.9').map(a => ({agent_id: a.agent_id, name: a.name, current_version: a.version, target_version: 'v1.0.10'})), skipped: [], batch: null});
      return true;
    }
    if (req.method !== 'GET' && writeResponder) {
      writeCount++;
      const reply = writeResponder({req, url, body});
      if (reply) { json(reply.body, reply.status); return true; }
    }
    return false;
  };

  f = await start({n, handle: handler});
  const context = await browserInstance.newContext({viewport: {width, height}, locale: 'zh-CN'});
  const page = await context.newPage();
  const errors = [];
  page.setDefaultTimeout(30000);
  page.on('pageerror', e => errors.push(e.message));
  await page.addInitScript(({theme: t, preferences: p}) => {
    localStorage.setItem('404-probe.theme.v1', t);
    if (p && !localStorage.getItem('404-probe.dashboard.v1')) {
      localStorage.setItem('404-probe.dashboard.v1', JSON.stringify({version: 1, ...p}));
    }
  }, {theme, preferences});
  await page.goto(f.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(count => typeof dashboardData !== 'undefined' && dashboardData.ready() && agents.size === count && !renderFrame, n);
  await page.waitForFunction(() => !document.querySelector('#add-agent').disabled);

  return {
    page, f, errors,
    setPanel(next) { curPanel = next; },
    emitPanel(next) {
      curPanel = next;
      for (const s of streams) s.write('event: panel\ndata: ' + JSON.stringify(next) + '\n\n');
    },
    setNodeHeader(next) { curNodeHeader = next; },
    setWriteResponder(fn) { writeResponder = fn; },
    getEventsConnections: () => eventsConnections,
    getWriteCount: () => writeCount,
    resetWriteCount: () => { writeCount = 0; },
    async close() { await context.close(); f.close(); },
  };
}

test('review regression: live DOM updates do not recalculate back-to-top visibility', async () => {
  const session = await openPanel(browser);
  const {page} = session;
  try {
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await page.waitForFunction(() => document.querySelector('#back-top').classList.contains('show'));
    const reads = await page.evaluate(async () => {
      const descriptor = Object.getOwnPropertyDescriptor(window, 'scrollY');
      let scrollReads = 0;
      Object.defineProperty(window, 'scrollY', {configurable: true, get() {
        scrollReads++;
        return descriptor.get.call(window);
      }});
      const counter = document.querySelector('#dashboard-devices-count');
      const original = counter.textContent;
      try {
        counter.textContent = '29';
        await Promise.resolve();
        return scrollReads;
      } finally {
        Object.defineProperty(window, 'scrollY', descriptor);
        counter.textContent = original;
      }
    });
    assert.equal(reads, 0, 'a live text update must not check the scroll position');

    // Cover a dialog created after the dashboard was initialized.
    await page.evaluate(() => {
      const dialog = document.createElement('dialog');
      dialog.id = 'test-dynamic-dialog';
      document.body.append(dialog);
      dialog.showModal();
    });
    await page.waitForFunction(() => !document.querySelector('#back-top').classList.contains('show'));
    await page.keyboard.press('Escape');
    await page.waitForFunction(() => document.querySelector('#back-top').classList.contains('show'));
    assert.deepEqual(session.errors, []);
  } finally {
    await session.close();
  }
});

test('review regression: cancelling a filter chip moves keyboard focus within the dashboard', async () => {
  const session = await openPanel(browser, {preferences: {countries: ['JP', 'US']}});
  const {page} = session;
  try {
    const chips = page.locator('#filter-chips button');
    assert.equal(await chips.count(), 2);
    const secondLabel = await chips.nth(1).getAttribute('aria-label');
    await chips.first().press('Enter');
    await settle(page);
    assert.equal(await page.evaluate(() => document.activeElement.getAttribute('aria-label')), secondLabel);
    await page.keyboard.press('Enter');
    await settle(page);
    assert.equal(await chips.count(), 0);
    assert.equal(await page.evaluate(() => document.activeElement.id), 'agents');
    assert.deepEqual(session.errors, []);
  } finally {
    await session.close();
  }
});

test('v2.0.0 filtering: upper/lower mutual exclusion, stacking, tags+search preservation, filter bar, summaries, and old storage state', async () => {
  const session = await openPanel(browser, {
    width: 1440,
    height: 960,
    n: 28,
    preferences: {
      groups: [ID(100)],
      countries: ['JP'],
      statuses: ['online'],
      youtubeRegions: ['ad-free'],
      quick: ['health'],
      tags: [ID(200)],
      search: 'Synthetic',
    },
  });
  const {page} = session;
  try {
    await settle(page);

    // 1. Old saved state with BOTH upper and lower kept ONLY lower + tags + search
    const initialPrefs = await page.evaluate(() => ({
      groups: dashboardUI.preferences.value.groups,
      countries: dashboardUI.preferences.value.countries,
      statuses: dashboardUI.preferences.value.statuses,
      youtubeRegions: dashboardUI.preferences.value.youtubeRegions,
      quick: dashboardUI.preferences.value.quick,
      tags: dashboardUI.preferences.value.tags,
      search: dashboardUI.preferences.value.search,
    }));
    assert.deepEqual(initialPrefs.quick, ['health']);
    assert.deepEqual(initialPrefs.groups, []);
    assert.deepEqual(initialPrefs.countries, []);
    assert.deepEqual(initialPrefs.statuses, []);
    assert.deepEqual(initialPrefs.youtubeRegions, []);
    assert.deepEqual(initialPrefs.tags, [ID(200)]);
    assert.equal(initialPrefs.search, 'Synthetic');

    // Top filter bar shows chips for health, tag, search
    const bar = page.locator('#filter-bar');
    assert.equal(await bar.isVisible(), true);
    const chipTexts = await page.locator('#filter-chips .filter-chip').allTextContents();
    assert.ok(chipTexts.some(t => t.includes('需要关注')), 'chip for health');
    assert.ok(chipTexts.some(t => t.includes('标签：GIA')), 'chip for tag');
    assert.ok(chipTexts.some(t => t.includes('搜索：Synthetic')), 'chip for search');
    assert.match(await page.locator('#filter-count').textContent(), /^\d+ \/ 28 台$/);

    // Clear all via filter bar
    await page.locator('#filter-clear').click();
    await settle(page);
    assert.equal(await bar.isVisible(), false);

    // 2. Stack upper filters (group + 2 countries + status) + tag + search
    await page.locator('#dashboard-groups .dashboard-option').filter({hasText: '常用'}).click();
    await page.locator('#dashboard-countries > summary').click();
    await page.locator('#dashboard-countries label.dashboard-option').filter({hasText: '日本'}).locator('input').check();
    await page.locator('#dashboard-countries label.dashboard-option').filter({hasText: '美国'}).locator('input').check();
    await page.locator('#dashboard-statuses > summary').click();
    await page.locator('#dashboard-statuses label.dashboard-option').filter({hasText: '在线'}).locator('input').check();
    await page.locator('#dashboard-tags .dashboard-options .dashboard-option').filter({hasText: 'GIA'}).click();
    await page.locator('#dashboard-search').fill('LAX');
    await settle(page);

    // Collapsed sub-drawer summaries: groups shows '常用', countries shows '... 等 2 项'
    assert.equal(await page.locator('#dashboard-groups').evaluate(d => d.open), false);
    assert.equal(await page.locator('#dashboard-countries').evaluate(d => d.open), false);
    assert.equal(await page.locator('#dashboard-statuses').evaluate(d => d.open), true);
    assert.equal(await page.locator('#dashboard-groups summary .panel-summary').textContent(), '常用');
    assert.match(await page.locator('#dashboard-countries summary .panel-summary').textContent(), /等 2 项$/);

    // Filter bar is visible in BOTH cards and list views
    assert.equal(await bar.isVisible(), true);
    await page.locator('[data-view=list]').click();
    await settle(page);
    assert.equal(await bar.isVisible(), true);
    await page.locator('[data-view=cards]').click();
    await settle(page);

    // 3. Clicking lower quick filter cancels upper (groups/countries/statuses) while keeping tags + search
    await page.locator('#overview-health').click();
    await settle(page);
    const afterQuick = await page.evaluate(() => ({
      groups: dashboardUI.preferences.value.groups,
      countries: dashboardUI.preferences.value.countries,
      statuses: dashboardUI.preferences.value.statuses,
      youtubeRegions: dashboardUI.preferences.value.youtubeRegions,
      quick: dashboardUI.preferences.value.quick,
      tags: dashboardUI.preferences.value.tags,
      search: dashboardUI.preferences.value.search,
    }));
    assert.deepEqual(afterQuick.quick, ['health']);
    assert.deepEqual(afterQuick.groups, []);
    assert.deepEqual(afterQuick.countries, []);
    assert.deepEqual(afterQuick.statuses, []);
    assert.deepEqual(afterQuick.tags, [ID(200)]);
    assert.equal(afterQuick.search, 'LAX');
    assert.equal(await page.locator('#overview-health').getAttribute('aria-pressed'), 'true');

    // 4. Clicking YouTube ad-free (upper) cancels lower quick while keeping tags + search
    await page.locator('#dashboard-countries > summary').click();
    await page.locator('#dashboard-youtube-free').check();
    await settle(page);
    const afterYt = await page.evaluate(() => ({
      quick: dashboardUI.preferences.value.quick,
      youtubeRegions: dashboardUI.preferences.value.youtubeRegions,
      tags: dashboardUI.preferences.value.tags,
      search: dashboardUI.preferences.value.search,
    }));
    assert.deepEqual(afterYt.quick, []);
    assert.deepEqual(afterYt.youtubeRegions, ['ad-free']);
    assert.deepEqual(afterYt.tags, [ID(200)]);
    assert.equal(afterYt.search, 'LAX');

    // 5. Dismiss single chip from filter bar
    await page.locator('#filter-chips .filter-chip').filter({hasText: '搜索：LAX'}).click();
    await settle(page);
    assert.equal(await page.locator('#dashboard-search').inputValue(), '');
    assert.equal(await bar.isVisible(), true);

    // 6. Compact overview quick filter button reflects active selection
    await page.locator('#overview-collapse').click();
    await page.locator('#overview-compact-renewal').click();
    await settle(page);
    assert.equal(await page.locator('#overview-compact-renewal').getAttribute('aria-pressed'), 'true');
    await page.locator('#overview-expand').click();

    assert.deepEqual(session.errors, []);
  } finally {
    await session.close();
  }
});

test('v2.0.0 two-level accordion drawers, page switching, collapsed machine name, persistence, and back-to-top', async () => {
  const session = await openPanel(browser, {
    width: 1440,
    height: 900,
    n: 30,
  });
  const {page} = session;
  try {
    await settle(page);

    // Main level: opening network auto-closes devices
    assert.equal(await page.locator('#dashboard-devices').evaluate(d => d.open), true);
    await page.locator('#dashboard-network').click();
    await settle(page);
    assert.equal(await page.locator('#dashboard-devices').evaluate(d => d.open), false);
    assert.equal(await page.locator('#dashboard-network').getAttribute('aria-expanded'), 'true');
    assert.equal(await page.locator('#dashboard-outbounds').getAttribute('aria-expanded'), 'false');
    assert.equal(await page.locator('#dashboard-settings').evaluate(d => d.open), false);

    // Select a machine in network status, then open settings -> network closes & displays machine name on header
    await page.locator('#dashboard-network-machines .net-machine-nav').first().click();
    await settle(page);
    const firstMachineName = (await page.locator('#dashboard-network-machines .net-machine-nav').first().locator('span').textContent()).trim();
    await page.locator('#dashboard-settings > summary').click();
    await settle(page);
    assert.equal(await page.locator('#dashboard-network').getAttribute('aria-expanded'), 'false');
    assert.equal(await page.locator('#dashboard-settings').evaluate(d => d.open), true);
    assert.equal(await page.locator('#dashboard-network .row-current').textContent(), firstMachineName);
    assert.equal(await page.locator('#dashboard-network .row-current').isVisible(), true);

    // Clicking a quick filter from another page returns to devices page AND opens devices drawer
    await page.locator('#overview-health').click();
    await settle(page);
    assert.equal(await page.evaluate(() => dashboardUI.page()), 'devices');
    assert.equal(await page.locator('#dashboard-devices').evaluate(d => d.open), true);
    assert.equal(await page.locator('#dashboard-settings').evaluate(d => d.open), false);
    await page.locator('#filter-clear').click();
    await settle(page);

    // Sub-drawer persistence across reload
    await page.locator('#dashboard-statuses > summary').click();
    assert.equal(await page.locator('#dashboard-groups').evaluate(d => d.open), false);
    assert.equal(await page.locator('#dashboard-countries').evaluate(d => d.open), false);
    assert.equal(await page.locator('#dashboard-statuses').evaluate(d => d.open), true);

    await page.reload({waitUntil: 'domcontentloaded'});
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
    assert.equal(await page.locator('#dashboard-devices').evaluate(d => d.open), true);
    assert.equal(await page.locator('#dashboard-statuses').evaluate(d => d.open), true);
    assert.equal(await page.locator('#dashboard-groups').evaluate(d => d.open), false);

    // Back-to-top button: hidden at top, shown after scrolling > 1 screen, hidden when dialog opens, hidden on outbound canvas detail
    const backTop = page.locator('#back-top');
    assert.equal(await backTop.evaluate(el => el.classList.contains('show')), false);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await page.waitForFunction(() => document.getElementById('back-top').classList.contains('show'));

    // Open device details on last card (keeps scrollY near bottom) -> back-to-top hides, and header device name is left-aligned with subtitle
    const scoreStamp = page.locator('.agent-card').last().locator('.score-stamp-card');
    await scoreStamp.click();
    const details = page.locator('#device-details');
    await details.waitFor({state: 'visible'});
    await page.waitForFunction(() => !document.getElementById('back-top').classList.contains('show'));
    const align = await details.evaluate(dlg => {
      const nameBox = dlg.querySelector('.details-title-line strong').getBoundingClientRect();
      const noteBox = dlg.querySelector('.details-identity > .details-note').getBoundingClientRect();
      return Math.abs(nameBox.left - noteBox.left);
    });
    assert.ok(align < 2, `Device detail name should left-align with subtitle (delta=${align}px)`);
    await page.keyboard.press('Escape');
    await details.waitFor({state: 'hidden'});
    await page.mouse.move(10, 10);
    // Returning focus from details can reopen the non-modal score dialog.
    const scorePopup = page.locator('#device-score-tooltip');
    await page.keyboard.press('Escape');
    await scorePopup.waitFor({state: 'hidden'});
    await backTop.waitFor({state: 'visible'});
    await backTop.focus();
    await scoreStamp.focus();
    await scorePopup.waitFor({state: 'visible'});
    await backTop.waitFor({state: 'hidden'});
    await page.keyboard.press('Escape');
    await scorePopup.waitFor({state: 'hidden'});
    await backTop.waitFor({state: 'visible'});

    // Click back-to-top -> scrolls to top
    await backTop.click();
    await page.waitForFunction(() => window.scrollY === 0);
    await page.waitForFunction(() => !document.getElementById('back-top').classList.contains('show'));

    // Outbound canvas detail page never shows back-to-top even if scrolled
    await page.locator('#dashboard-outbounds').click();
    await settle(page);
    await page.locator('#dashboard-outbounds-machines .ob-machine-nav').first().click();
    await settle(page);
    await page.evaluate(() => window.scrollTo(0, 2000));
    await page.waitForTimeout(100);
    assert.equal(await backTop.evaluate(el => el.classList.contains('show')), false);

    assert.deepEqual(session.errors, []);
  } finally {
    await session.close();
  }
});

test('v2.0.0 panel node display, upstream lost banner + recovery, write error display, and nearest-node SSE reconnect', async () => {
  const dataAt = new Date(2026, 11, 25, 21, 4, 0).getTime();
  const session = await openPanel(browser, {
    width: 1440,
    height: 900,
    n: 8,
    panelState: {enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: dataAt, writable: true},
    responseNodeHeader: 'la',
  });
  const {page} = session;
  try {
    await page.waitForFunction(() => document.getElementById('served-by').textContent.includes('洛杉矶'));
    await page.locator('#stream.live').waitFor({state: 'attached'});

    assert.equal(await page.locator('#stream').isVisible(), false);
    assert.equal(await page.locator('#served-by').isVisible(), false);
    assert.equal(await page.locator('#stale-bar').isVisible(), false);

    // Emit upstream: lost over SSE
    session.emitPanel({enabled: true, node: 'la', label: '洛杉矶', upstream: 'lost', data_at: dataAt, writable: false});

    await page.waitForFunction(() => document.getElementById('stream').textContent === '当班机失联');
    assert.equal(await page.locator('#served-by').textContent(), '· 由 洛杉矶 提供');
    assert.equal(await page.locator('#served-by').isVisible(), true);
    assert.equal(await page.locator('#stale-bar').isVisible(), true);
    assert.equal(await page.locator('#stale-bar-title').textContent(), '当班机失联');
    assert.equal(await page.locator('#stale-bar-text').textContent(), '显示的是 21:04 的数据，暂时不能修改');

    // Write buttons remain clickable when lost, and backend error text is displayed
    session.setWriteResponder(() => ({
      status: 503,
      body: {error: {code: 'panel_upstream_lost', message: '当班机失联，暂时不能修改'}},
    }));
    await page.locator('#dashboard-settings > summary').click();
    await page.locator('[data-settings="update"]').click();
    await settle(page);
    await page.locator('#update-check-enabled').click();
    await page.waitForFunction(() => document.getElementById('update-check-error').textContent === '当班机失联，暂时不能修改');

    // outcome_unknown shows backend text and does NOT auto-retry
    session.resetWriteCount();
    session.setWriteResponder(() => ({
      status: 504,
      body: {error: {code: 'outcome_unknown', message: '没有确认成功，请刷新看一下'}},
    }));
    await page.locator('#update-check-enabled').click();
    await page.waitForFunction(() => document.getElementById('update-check-error').textContent === '没有确认成功，请刷新看一下');
    await page.waitForTimeout(150);
    assert.equal(session.getWriteCount(), 1, 'outcome_unknown must not auto-retry');

    // Recovery hides banner and restores status line
    session.emitPanel({enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: dataAt + 60000, writable: true});
    await page.waitForFunction(() => document.getElementById('stale-bar').hidden);
    assert.equal(await page.locator('#stream').textContent(), '');

    // Nearest-node SSE reconnect: 2 consecutive GET reads with X-404-Probe-Node: sgp reconnect EventSource
    const beforeConn = session.getEventsConnections();
    session.setPanel({enabled: true, node: 'sgp', label: '新加坡', upstream: 'ok', data_at: dataAt + 120000, writable: true});
    session.setNodeHeader('sgp');
    await page.evaluate(() => readJSON('/api/v1/web/version'));
    assert.equal(session.getEventsConnections(), beforeConn, '1 mismatch must not reconnect');
    await page.evaluate(() => readJSON('/api/v1/web/version'));
    await page.waitForFunction(() => document.getElementById('served-by').textContent.includes('新加坡'));
    assert.equal(session.getEventsConnections(), beforeConn + 1, '2 consecutive mismatches must reconnect SSE');

    // Rate limit: 2 more mismatches within 1 minute must NOT reconnect again
    session.setNodeHeader('fra');
    await page.evaluate(() => readJSON('/api/v1/web/version'));
    await page.evaluate(() => readJSON('/api/v1/web/version'));
    await page.waitForTimeout(150);
    assert.equal(session.getEventsConnections(), beforeConn + 1, 'rate-limited to at most once per minute');

    assert.deepEqual(session.errors, []);
  } finally {
    await session.close();
  }
});
