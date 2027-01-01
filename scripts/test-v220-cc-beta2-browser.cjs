'use strict';
// v2.2.0 beta.2: the tablet side panel, the quiet connection line and fault popovers across refreshes.
// Runs in Chromium, or in WebKit when M02_PLAYWRIGHT points at a WebKit launcher.
const assert = require('node:assert/strict');
const path = require('node:path');
const {after, before, test} = require('node:test');
const {setTimeout: delay} = require('node:timers/promises');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

const SHOTS = process.env.V220_BETA2_SHOTS || '';
const CITIES = ['东京', '洛杉矶', '上海'].map((name, i) => ({
  name, timezone: ['Asia/Tokyo', 'America/Los_Angeles', 'Asia/Shanghai'][i],
  weather: {temperature_c: [13, 15, 0][i], weather_code: [0, 3, 3][i]},
}));

const ready = page => page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
// Below 80rem the side panel starts as a narrow rail; the button in its header opens it.
async function openPanel(page) {
  if (await page.locator('.dashboard-app.panel-collapsed').count()) await page.locator('#panel-collapse').tap();
}

// server is a stand-in for the parts of the dashboard the tests steer: clock, panel identity,
// the event stream and failing reads.
async function scene(t, options = {}, server = {}) {
  const streams = new Set();
  const control = {down: false, hang: false, failReads: false, panel: null, ...server};
  const opened = await open(browser, {
    ...options,
    handle: async ({req, res, url, json}) => {
      if (url.pathname === '/api/v1/web/clock') { json({cities: CITIES}); return true; }
      if (url.pathname === '/api/v1/web/panel' && control.panel) { json(control.panel); return true; }
      if (url.pathname === '/api/v1/web/events') {
        if (control.down) { req.socket.destroy(); return true; }
        res.writeHead(200, {'Content-Type': 'text/event-stream'});
        if (!control.hang) res.write('retry: 400\n\n');
        streams.add(res);
        req.on('close', () => streams.delete(res));
        return true;
      }
      if (control.failReads && url.pathname === '/api/v1/web/dashboard') {
        res.statusCode = 500; res.end(); return true;
      }
      return false;
    },
  });
  t.after(() => opened.close());
  opened.page.setDefaultTimeout(15000);
  // The shared fixture announces a newer version, which is a line of its own in the status row.
  await opened.page.route('**/api/v1/web/version', route => route.fulfill({json: {
    version: 'v1.0.10', commit: '1'.repeat(40), schema_version: 38, upgrade_eligible: true, one_click_install: true,
    update: {enabled: true, newer: false, checked_at: 1},
  }}));
  await opened.page.reload();
  await ready(opened.page);
  opened.control = control;
  opened.drop = () => { control.down = true; for (const res of streams) res.destroy(); streams.clear(); };
  opened.restore = () => { control.down = false; };
  return opened;
}

// ---- 1. tablet side panel ----

const ENTRIES = ['#dashboard-devices > summary', '#dashboard-network', '#dashboard-outbounds', '#dashboard-settings > summary'];

async function assertEntriesVisible(page, label) {
  const result = await page.evaluate(selectors => {
    const scroll = document.querySelector('.panel-scroll').getBoundingClientRect();
    const bottom = document.querySelector('.panel-bottom').getBoundingClientRect();
    return selectors.map(selector => {
      const node = document.querySelector(selector), r = node.getBoundingClientRect();
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return {selector, inside: r.height > 0 && r.top >= scroll.top - .5 && r.bottom <= scroll.bottom + .5,
        clear: r.bottom <= bottom.top + .5, hit: node.contains(hit)};
    });
  }, ENTRIES);
  for (const entry of result) {
    assert.deepEqual(entry, {selector: entry.selector, inside: true, clear: true, hit: true}, `${label}: ${entry.selector}`);
  }
}

const overviewState = page => page.evaluate(() => ({
  expanded: !document.getElementById('overview-expanded').hidden,
  compact: !document.getElementById('overview-compact').hidden,
  tablet: localStorage.getItem('probe.panelOverview.collapsed.tablet'),
  desktop: localStorage.getItem('probe.panelOverview.collapsed'),
}));

for (const [width, height] of [[1194, 715], [1133, 625], [1366, 905], [834, 1075]]) {
  test(`tablet ${width}x${height}: menu stays whole, overview starts as one line and remembers`, async t => {
    const {page, errors} = await scene(t, {width, height, hasTouch: true, theme: 'dark'});
    assert.equal(await page.evaluate(() => matchMedia('(pointer:coarse)').matches), true, 'touch emulation');
    await openPanel(page);
    await page.locator('#panel-clock').waitFor({state: 'visible'});
    assert.deepEqual(await overviewState(page), {expanded: false, compact: true, tablet: null, desktop: null});
    await assertEntriesVisible(page, 'collapsed');

    const row = await page.evaluate(() => {
      const compact = document.getElementById('overview-compact'), line = compact.querySelector('.overview-compact-line');
      const size = node => { const r = node.getBoundingClientRect(); return [Math.round(r.width), Math.round(r.height)]; };
      return {height: Math.round(compact.getBoundingClientRect().height), font: getComputedStyle(compact).fontSize,
        cut: line.scrollWidth > line.clientWidth, widths: [line.scrollWidth, line.clientWidth, compact.clientWidth, line.textContent.replace(/\s+/g, ' ').trim()], lines: Math.round(line.getBoundingClientRect().height),
        clock: size(document.getElementById('clock-toggle')), overview: size(document.getElementById('overview-expand')),
        clockCollapsed: document.getElementById('panel-clock').dataset.collapsed};
    });
    assert.equal(row.height, 44);
    assert.equal(row.font, '11.5px');
    assert.equal(row.cut, false, `the one-line summary is not truncated ${JSON.stringify(row.widths)}`);
    assert.deepEqual(row.clock, [44, 44]);
    assert.deepEqual(row.overview, [44, 44]);
    assert.equal(row.clockCollapsed, 'false');
    if (SHOTS) await page.locator('.dashboard-panel').screenshot({path: path.join(SHOTS, `ipad-${width}x${height}-collapsed.png`)});

    await page.locator('#overview-expand').tap();
    assert.deepEqual(await overviewState(page), {expanded: true, compact: false, tablet: '0', desktop: null});
    await assertEntriesVisible(page, 'expanded');
    // Every drawer that can grow below the entries leaves them where they can be tapped.
    for (const [open, label] of [['#dashboard-settings > summary', 'settings open'], ['#dashboard-network', 'network open'],
      ['#dashboard-outbounds', 'outbounds open'], ['#dashboard-devices > summary', 'devices open again']]) {
      await page.locator(open).tap();
      await page.waitForFunction(() => !renderFrame);
      await openPanel(page);
      await assertEntriesVisible(page, label);
    }
    const bottom = await page.evaluate(() => {
      const node = document.querySelector('.panel-bottom');
      node.scrollTop = node.scrollHeight;
      const add = document.getElementById('add-agent').getBoundingClientRect(), box = node.getBoundingClientRect();
      const reached = add.bottom <= box.bottom + .5 && add.top >= box.top - .5;
      node.scrollTop = 0;
      return {overflow: getComputedStyle(node).overflowY, reached};
    });
    assert.deepEqual(bottom, {overflow: 'auto', reached: true}, 'the block below scrolls to its last control');
    if (SHOTS) await page.locator('.dashboard-panel').screenshot({path: path.join(SHOTS, `ipad-${width}x${height}-expanded.png`)});

    await page.reload();
    await ready(page);
    await openPanel(page);
    assert.deepEqual(await overviewState(page), {expanded: true, compact: false, tablet: '0', desktop: null});
    await page.locator('#overview-collapse').tap();
    await page.reload();
    await ready(page);
    await openPanel(page);
    assert.deepEqual(await overviewState(page), {expanded: false, compact: true, tablet: '1', desktop: null});
    assert.deepEqual(errors, []);
  });
}

test('desktop keeps the expanded overview and its own key', async t => {
  const {page} = await scene(t, {width: 1440, height: 900});
  assert.deepEqual(await overviewState(page), {expanded: true, compact: false, tablet: null, desktop: null});
  await page.locator('#overview-collapse').click();
  assert.deepEqual(await overviewState(page), {expanded: false, compact: true, tablet: null, desktop: '1'});
});

// ---- 2. connection line ----

const line = page => page.evaluate(() => {
  const shown = id => { const n = document.getElementById(id); return n.getClientRects().length ? n.textContent : ''; };
  return {stream: shown('stream'), served: shown('served-by'),
    height: Math.round(document.querySelector('.panel-status').getBoundingClientRect().height)};
});
const QUIET = {stream: '', served: '', height: 0};
// Everything the line ever showed, so a brief flash cannot slip between two looks.
const record = page => page.evaluate(() => {
  window.__seen = [];
  const note = () => { const n = document.getElementById('stream'); if (!n.hidden && n.textContent) window.__seen.push(n.textContent); };
  new MutationObserver(note).observe(document.getElementById('stream'), {attributes: true, childList: true, characterData: true, subtree: true});
});

test('connected: no line, no "served by", no room taken', async t => {
  const {page} = await scene(t, {width: 1440, height: 900});
  await page.locator('#stream.live').waitFor({state: 'attached'});
  assert.deepEqual(await line(page), QUIET);
  if (SHOTS) await page.screenshot({path: path.join(SHOTS, 'desktop-bottom-left.png'), clip: {x: 0, y: 500, width: 360, height: 400}});
});

test('a drop that recovers within two seconds is never mentioned', async t => {
  const s = await scene(t, {width: 1440, height: 900});
  await s.page.locator('#stream.live').waitFor({state: 'attached'});
  await record(s.page);
  s.drop();
  await delay(2000);
  s.restore();
  await s.page.locator('#stream.live').waitFor({state: 'attached'});
  await delay(1500);
  assert.deepEqual(await s.page.evaluate(() => window.__seen), []);
  assert.deepEqual(await line(s.page), QUIET);
});

test('a five second drop says so after three seconds and clears on reconnect', async t => {
  const s = await scene(t, {width: 1440, height: 900}, {panel: {enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: Date.now(), writable: true}});
  await s.page.locator('#stream.live').waitFor({state: 'attached'});
  assert.deepEqual(await line(s.page), QUIET, 'nearby access, connected');
  s.drop();
  const started = Date.now();
  await delay(2000);
  assert.deepEqual(await line(s.page), QUIET);
  await s.page.locator('#stream', {hasText: '连接断开，正在重连'}).waitFor();
  assert.ok(Date.now() - started >= 2900, 'not before three seconds');
  assert.equal((await line(s.page)).served, '');
  await delay(Math.max(0, 5000 - (Date.now() - started)));
  s.restore();
  await s.page.locator('#stream.live').waitFor({state: 'attached'});
  assert.deepEqual(await line(s.page), QUIET);
});

test('a first connection that hangs is mentioned only after three seconds', async t => {
  const s = await scene(t, {width: 1440, height: 900}, {hang: true});
  assert.equal((await line(s.page)).stream, '');
  await s.page.locator('#stream', {hasText: '正在连接'}).waitFor();
});

test('primary lost and failed reads show at once, with "served by"', async t => {
  const lost = await scene(t, {width: 1440, height: 900}, {panel: {enabled: true, node: 'la', label: '洛杉矶', upstream: 'lost', data_at: Date.now(), writable: false}});
  await lost.page.locator('#stream.lost').waitFor({timeout: 2000});
  const shown = await line(lost.page);
  assert.equal(shown.stream, '当班机失联');
  assert.equal(shown.served, '· 由 洛杉矶 提供');

  const failing = await scene(t, {width: 1440, height: 900}, {panel: {enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: Date.now(), writable: true}});
  await failing.page.locator('#stream.live').waitFor({state: 'attached'});
  failing.control.failReads = true;
  await failing.page.evaluate(() => dashboardData.reload().catch(() => {}));
  await failing.page.locator('#stream', {hasText: '部分资料读取失败'}).waitFor({timeout: 2000});
  assert.equal((await line(failing.page)).served, '· 由 洛杉矶 提供');
});

// ---- 3. fault popovers across refreshes ----

const service = (item, detail = item + ' 运行失败') => ({kind: 'service', item, level: 'warning', detail});
async function faultScene(t) {
  const s = await scene(t, {width: 1560, height: 1020, n: 4});
  s.setFaults = items => { s.f.state.items[0].system_attention = items.length ? {service: 'warning', items} : {}; };
  s.setFaults([service('exim4.service')]);
  await s.page.evaluate(() => dashboardData.reload());
  s.card = s.page.locator(`.agent-card[data-agent-id="${ID(0)}"]`);
  s.badge = s.card.locator('.status-fault[data-fault-kind="service"]');
  s.popover = s.page.locator('.status-fault-popover');
  await s.badge.waitFor();
  // Let the first paint settle before opening anything.
  await s.page.waitForFunction(() => !renderFrame);
  return s;
}

test('a refresh that replaces the badge keeps the popover, its focus and "copied"', async t => {
  const s = await faultScene(t);
  await s.badge.click();
  const copy = s.popover.locator('.fault-cmd-copy').first();
  await copy.click();
  await s.page.waitForFunction(() => document.querySelector('.status-fault-popover .fault-cmd-copy').textContent === '已复制');
  // Two passes in one frame: the first redraws the card with new badges, the second runs the
  // popover check before anything has been painted.
  await s.page.evaluate(id => {
    const agent = agents.get(id);
    agent.system_attention = {...agent.system_attention, items: [...agent.system_attention.items, {kind: 'service', item: 'cron.service', level: 'warning', detail: 'cron.service 运行失败'}]};
    window.__badge = document.querySelector(`.agent-card[data-agent-id="${id}"] .status-fault[data-fault-kind="service"]`);
    renderDashboard();
    renderDashboard();
  }, ID(0));
  const after = await s.page.evaluate(() => ({
    replaced: !window.__badge.isConnected,
    open: Boolean(document.querySelector('.status-fault-popover')),
    copy: document.querySelector('.status-fault-popover .fault-cmd-copy')?.textContent,
    focused: document.activeElement === document.querySelector('.status-fault-popover .fault-cmd-copy'),
    expanded: document.querySelector('.status-fault[data-fault-kind="service"]').getAttribute('aria-expanded'),
  }));
  assert.deepEqual(after, {replaced: true, open: true, copy: '已复制', focused: true, expanded: 'true'});
});

for (const [name, act] of [
  ['the fault is gone', async s => { s.setFaults([]); await s.page.evaluate(() => dashboardData.reload()); }],
  ['the device is filtered out', async s => s.page.evaluate(() => {
    const search = document.getElementById('dashboard-search');
    search.value = 'no-such-device';
    search.dispatchEvent(new Event('input', {bubbles: true}));
  })],
  ['Escape is pressed', async s => s.page.keyboard.press('Escape')],
  ['the user clicks outside', async s => s.page.mouse.click(5, 5)],
]) {
  test(`the popover closes when ${name}`, async t => {
    const s = await faultScene(t);
    await s.badge.click();
    await s.popover.waitFor();
    await act(s);
    await s.popover.waitFor({state: 'detached'});
  });
}
