// v1.8.3 CC-S2 acceptance suite (frontend only, synthetic fixtures): per-drawer grouping, device filters
// staying on the devices page, reboot reason, restored-login polling, canvas test buttons, system update
// auto refresh, score stamp overflow and "✓ 全部正常".
// Set V183_CC_S2_SCREENS to a folder to also write screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');

const screensDir = process.env.V183_CC_S2_SCREENS || '';
const NOW = Date.now();
const DAY = 86400000;
const STATIC = path.resolve(__dirname, '../web/static');

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function capture(page, name) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.mouse.move(0, 0);
  await page.waitForTimeout(400);
  await page.screenshot({path: path.join(screensDir, `${name}.png`), animations: 'disabled'});
}

// Names are chosen so that the flat by-name order differs from the grouped order.
const SPECS = [
  ['Zebra', 0], ['Beta', 0], ['Alpha', 1], ['Delta', 1], ['Gamma', null], ['Echo', null],
];
const FLAT = ['Alpha', 'Beta', 'Delta', 'Echo', 'Gamma', 'Zebra'];
const GROUPED = ['Beta', 'Zebra', 'Alpha', 'Delta', 'Echo', 'Gamma'];
const GROUP_NAMES = ['常用', '备用', '未分组'];

function makeGraph() {
  return {
    configured: true, available: true, status: 'connected', stale: false, graph_state: 'ok', updated_at: NOW - 15000,
    graph: {nodes: [
      {name: 'Proxy', type: 'selector', current: 'HK', choices: ['HK', 'JP']},
      {name: 'HK', type: 'vmess', delay_ms: 42},
      {name: 'JP', type: 'vmess', delay_ms: 68},
    ]},
  };
}

function fleetMachine(item) {
  return {
    agent_id: item.agent_id, name: item.name, status: 'online', server_local: false, current_alerts: 0, alerts_30d: 0,
    last_seen: item.last_seen, slow_threshold_ms: 150,
    objects: [{slot: 'telecom', region: '上海', isp: '电信', host: '192.0.2.1', port: 443, slot_enabled: true, ipv4_tcp: true}],
    lines: [{slot: 'telecom', status: 'normal', stats: {samples: 10, state: 'green', p50_ms: 28.5, p95_ms: 35.2, jitter_ms: 1.4, packet_loss_percent: 0}, spark: [28, 29, 27, 28]}],
  };
}

async function openPanel(t, {width = 1440, height = 900, theme = 'dark', clock = false, handle = null, prepare = null, n = SPECS.length} = {}) {
  let fixture;
  fixture = await start({
    n,
    handle(ctx) {
      const {url, json} = ctx;
      if (handle && handle(ctx, fixture)) return true;
      if (url.pathname === '/api/v1/web/version') { json({version: 'v1.8.3', upgrade_eligible: false, one_click_install: false}); return true; }
      if (url.pathname === '/api/v1/web/scores') { json({computed_at: NOW, server_now: NOW, items: {}}); return true; }
      if (url.pathname === '/api/v1/web/deletions') { json({deletions: [], manual_uninstall: []}); return true; }
      if (url.pathname === '/api/v1/web/upgrade-all') { json({state: 'idle'}); return true; }
      if (url.pathname.endsWith('/clock')) { json({cities: []}); return true; }
      if (url.pathname === '/api/v1/web/network-quality/fleet') {
        const list = fixture.state.items.map(fleetMachine);
        json({now: NOW, start: NOW - DAY, end: NOW, machines: list});
        return true;
      }
      if (url.pathname.endsWith('/outbound-graph')) { json(makeGraph()); return true; }
      if (url.pathname.endsWith('/outbound-traffic')) { json({state: 'ok', edges: []}); return true; }
      return false;
    },
  });
  t.after(() => fixture.close());
  for (let i = 0; i < Math.min(n, SPECS.length); i++) {
    const [name, group] = SPECS[i];
    Object.assign(fixture.state.items[i], {name, group_id: group === null ? null : ID(100 + group), search_fields: [name]});
  }
  for (const item of fixture.state.items) {
    Object.assign(item, {online: true, disabled_at: null, version: 'v1.8.3'});
    item.resources.stale = false;
  }
  prepare?.(fixture);

  const context = await browser.newContext({viewport: {width, height}, locale: 'zh-CN'});
  t.after(() => context.close());
  await context.route('**/*', route => (new URL(route.request().url()).origin === fixture.base ? route.continue() : route.abort()));
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.addInitScript(value => {
    localStorage.setItem('404-probe.theme.v1', value);
    localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
  }, theme);
  if (clock) await page.clock.install();
  await page.goto(fixture.base, {waitUntil: 'domcontentloaded'});
  const ready = async () => {
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  };
  await ready();
  return {page, errors, fixture, ready, context};
}

const settle = page => page.waitForFunction(() => !renderFrame);
const hash = page => new URL(page.url()).hash;
const drawer = {
  network: {button: '#dashboard-network', select: '#dashboard-network-scope', list: '#dashboard-network-machines', names: '.net-machine-nav > span'},
  outbounds: {button: '#dashboard-outbounds', select: '#dashboard-outbounds-scope', list: '#dashboard-outbounds-machines', names: '.ob-machine-nav .ob-nav-name'},
};
const drawerNames = (page, key) => page.locator(`${drawer[key].list} ${drawer[key].names}`).allTextContents();
const drawerHeaders = (page, key) => page.locator(`${drawer[key].list} .panel-group-header > span`).allTextContents();
const fleetNames = page => page.locator('#network-placeholder button.net-machine-link').allTextContents();
const fleetHeaders = async page => (await page.locator('#network-placeholder .net-group-header > span').allTextContents()).map(s => s.split(' · ')[0]);
const overviewNames = page => page.locator('.ob-ov-card .ob-ov-card-name').allTextContents();
const overviewHeaders = async page => (await page.locator('.ob-ov-group .dashboard-group-header > span').allTextContents()).map(s => s.split(' · ')[0]);

async function openDrawer(page, key) {
  if (await page.locator(drawer[key].button).getAttribute('aria-expanded') !== 'true' || !hash(page).startsWith('#' + key)) {
    await page.locator(drawer[key].button).click();
  }
  await page.locator(drawer[key].select).waitFor({state: 'visible'});
  await settle(page);
}

test('each drawer keeps its own grouping; overviews follow it; the select never folds the drawer', {timeout: 180000}, async t => {
  const {page, errors, fixture, ready} = await openPanel(t);
  await openDrawer(page, 'network');
  const options = await page.locator(`${drawer.network.select} option`).allTextContents();
  assert.deepEqual(options, ['全部设备（按名称）', '按分组', '常用', '备用']);
  assert.equal(await page.locator(drawer.network.select).inputValue(), 'all');
  assert.deepEqual(await drawerNames(page, 'network'), FLAT);
  assert.deepEqual(await drawerHeaders(page, 'network'), []);
  await page.locator('#network-placeholder button.net-machine-link').first().waitFor();
  assert.deepEqual(await fleetNames(page), FLAT);

  await page.locator(drawer.network.select).click();
  await page.keyboard.press('Escape');
  await page.locator(drawer.network.select).selectOption('groups');
  await settle(page);
  assert.equal(await page.locator(drawer.network.button).getAttribute('aria-expanded'), 'true', 'drawer stays open');
  assert.equal(await page.locator(drawer.network.list).isVisible(), true);
  assert.equal(hash(page), '#network');
  assert.deepEqual(await drawerNames(page, 'network'), GROUPED);
  assert.deepEqual(await drawerHeaders(page, 'network'), GROUP_NAMES);
  assert.deepEqual(await fleetNames(page), GROUPED);
  assert.deepEqual(await fleetHeaders(page), GROUP_NAMES);
  await capture(page, 'network-drawer-groups-dark');

  // The other drawer still has its own choice.
  await openDrawer(page, 'outbounds');
  assert.equal(await page.locator(drawer.outbounds.select).inputValue(), 'all');
  assert.deepEqual(await drawerNames(page, 'outbounds'), FLAT);
  await page.locator('.ob-ov-card').first().waitFor();
  assert.deepEqual(await overviewNames(page), FLAT);
  assert.deepEqual(await overviewHeaders(page), []);
  await page.locator(drawer.outbounds.select).selectOption(ID(101));
  await settle(page);
  assert.equal(await page.locator(drawer.outbounds.button).getAttribute('aria-expanded'), 'true');
  assert.deepEqual(await drawerHeaders(page, 'outbounds'), ['备用']);
  assert.deepEqual(await drawerNames(page, 'outbounds'), ['Alpha', 'Delta']);
  assert.deepEqual(await overviewNames(page), ['Alpha', 'Delta']);
  await page.locator(drawer.outbounds.select).selectOption('groups');
  await settle(page);
  assert.deepEqual(await overviewNames(page), GROUPED);
  assert.deepEqual(await overviewHeaders(page), GROUP_NAMES);
  await capture(page, 'outbounds-drawer-groups-dark');
  assert.equal(await page.locator('[data-filter-bar], [data-clear-filter]').count(), 0);
  assert.doesNotMatch(await page.locator('body').textContent(), /筛选：/);

  // Previous / next follow the drawer order.
  await page.locator(`${drawer.outbounds.list} .ob-machine-nav`).first().click();
  await page.locator('#outbound-canvas-page .ob-node').first().waitFor();
  const ids = await page.locator(`${drawer.outbounds.list} [data-ob-agent]`).evaluateAll(els => els.map(e => e.dataset.obAgent));
  for (let step = 1; step <= ids.length; step++) {
    await page.locator('#outbound-canvas-page [data-ob-nav="next"]').click();
    await page.waitForFunction(want => location.hash === '#outbounds/' + want, ids[step % ids.length]);
  }
  await page.locator('#outbound-canvas-page [data-ob-nav="prev"]').click();
  await page.waitForFunction(want => location.hash === '#outbounds/' + want, ids.at(-1));

  // Each choice is remembered in the browser; a removed group falls back to the default.
  const stored = () => page.evaluate(() => [localStorage.getItem('404-probe.drawerScope.network'), localStorage.getItem('404-probe.drawerScope.outbounds')]);
  await openDrawer(page, 'network');
  await page.locator(drawer.network.select).selectOption(ID(100));
  await settle(page);
  assert.deepEqual(await stored(), [ID(100), 'groups']);
  await page.reload({waitUntil: 'domcontentloaded'});
  await ready();
  await openDrawer(page, 'network');
  assert.equal(await page.locator(drawer.network.select).inputValue(), ID(100));
  assert.deepEqual(await drawerNames(page, 'network'), ['Beta', 'Zebra']);
  await openDrawer(page, 'outbounds');
  assert.equal(await page.locator(drawer.outbounds.select).inputValue(), 'groups');

  fixture.state.groups = fixture.state.groups.filter(g => g.id !== ID(100));
  for (const item of fixture.state.items) if (item.group_id === ID(100)) item.group_id = null;
  await page.reload({waitUntil: 'domcontentloaded'});
  await ready();
  await openDrawer(page, 'network');
  assert.equal(await page.locator(drawer.network.select).inputValue(), 'all', 'stored group is gone');
  await page.locator(`${drawer.network.list} ${drawer.network.names}`).first().waitFor();
  assert.deepEqual(await drawerNames(page, 'network'), FLAT);
  assert.deepEqual(errors, []);
});

test('device filters switch back to the devices page and leave the other drawers alone', {timeout: 180000}, async t => {
  const {page, errors} = await openPanel(t, {prepare(f) {
    f.state.items[3].online = false;
    f.state.items[0].renewal = {type: 'due_soon', days: 2, date: '2026-12-14', timezone: 'UTC'};
    f.state.items[0].plan.renewal_date = new Date(NOW + 2 * DAY).toISOString().slice(0, 10);
  }});
  const openDevices = async selector => {
    if (!await page.locator('#dashboard-devices').evaluate(d => d.open)) {
      await page.locator('#dashboard-devices > summary').click();
    }
    const details = page.locator(selector);
    if (!await details.evaluate(d => d.open)) await details.locator(':scope > summary').click();
  };
  for (const view of ['list', 'cards']) {
    await page.evaluate(() => { location.hash = '#devices'; });
    await settle(page);
    await page.evaluate(v => document.querySelector(`.dashboard-views [data-view="${v}"]`).click(), view);
    if(view==='list')await page.locator('#agent-list').waitFor({state:'visible'});
    await settle(page);
    const shownView = async () => page.evaluate(() => ({cards: !document.querySelector('#agents')?.hidden, list: !(document.querySelector('#agent-list')?.hidden ?? true)}));
    const before = await shownView();
    for (const [label, act] of [
      ['全部分组', async () => { await openDevices('#dashboard-groups'); await page.locator('#dashboard-all-groups').click(); }],
      ['分组', async () => { await openDevices('#dashboard-groups'); await page.locator('#dashboard-groups .dashboard-option').filter({hasText: '备用'}).click(); }],
      ['状态', async () => { await openDevices('#dashboard-statuses'); await page.locator('#dashboard-statuses label.dashboard-option').filter({hasText: '离线'}).click(); }],
      ['国家', async () => { await openDevices('#dashboard-countries'); await page.locator('#dashboard-countries label.dashboard-option').first().click(); }],
    ]) {
      await openDrawer(page, 'network');
      await act();
      await settle(page);
      assert.ok(!/^#(network|outbounds)/.test(hash(page)), `${view} ${label}: back on devices, got ${hash(page)}`);
      assert.deepEqual(await shownView(), before, `${view} ${label}: same device view as before`);
      assert.equal(await page.locator('#dashboard-devices').evaluate(d => d.open), true, `${label}: devices drawer open`);
      assert.deepEqual(await drawerNames(page, 'network'), FLAT, `${label}: network drawer list untouched`);
    }
  }
  // Bottom overview entries do the same.
  for (const id of ['#overview-health', '#overview-renewal']) {
    const button = page.locator(id);
    if (await button.isDisabled()) continue;
    await openDrawer(page, 'outbounds');
    await button.click();
    await settle(page);
    assert.ok(!/^#(network|outbounds)/.test(hash(page)), `${id}: back on devices`);
    assert.equal(await page.locator('#dashboard-devices').evaluate(d => d.open), true, `${id}: devices drawer open`);
    assert.deepEqual(await drawerNames(page, 'outbounds'), FLAT);
  }
  assert.equal(await page.locator('#overview-renewal').isDisabled(), false, 'the renewal entry was exercised');
  assert.deepEqual(errors, []);
});

test('previous / next visit a machine listed in several groups once, at its first position', {timeout: 60000}, async t => {
  const {page, errors} = await openPanel(t);
  await page.evaluate(()=>globalThis.PanelAssets?.run('outbounds',()=>{}));
  const picked = await page.evaluate(() => {
    const agent = id => ({agent_id: id, name: id, online: true, version: 'v1.8.3'});
    const map = new Map(['a1', 'a2', 'a3'].map(id => [id, agent(id)]));
    const view = {segmented: true, single: false, totalCount: 3, sections: [
      {id: 'g1', name: 'one', items: [map.get('a1'), map.get('a2')]},
      {id: 'g2', name: 'two', items: [map.get('a1'), map.get('a3')]},
    ]};
    const host = document.createElement('div'), nav = document.createElement('div');
    document.body.append(host, nav);
    const calls = [];
    const canvas = OutboundCanvas.create({host, nav, read: () => new Promise(() => {}), fetcher: () => new Promise(() => {}), select: id => calls.push(id)});
    canvas.updateAgents(map, view);
    const out = {listed: nav.querySelectorAll('[data-ob-agent]').length, steps: {}};
    for (const from of ['a1', 'a2', 'a3']) {
      canvas.show(from);
      for (const key of ['prev', 'next']) {
        calls.length = 0;
        host.querySelector(`[data-ob-nav="${key}"]`).click();
        out.steps[`${from} ${key}`] = calls[0];
      }
    }
    canvas.close();
    return out;
  });
  assert.equal(picked.listed, 4, 'the drawer lists it under both groups');
  assert.deepEqual(picked.steps, {'a1 prev': 'a3', 'a1 next': 'a2', 'a2 prev': 'a1', 'a2 next': 'a3', 'a3 prev': 'a2', 'a3 next': 'a1'});
  assert.deepEqual(errors, []);
});

test('reboot reason is listed even when the panel cannot reboot the machine', {timeout: 120000}, async t => {
  const {page, errors} = await openPanel(t, {handle({req, url, json}, fixture) {
    if (req.method !== 'GET' || url.pathname !== `/api/v1/web/agents/${ID(0)}`) return false;
    json({
      ...structuredClone(fixture.state.items[0]),
      system_checks: {supported: true, root_status: 'ok', root_collected_at: NOW, certificates: [], services: [], service_status: 'ok', failed_units: [], service_restarts: [],
        packages: {status: 'ok', upgradable: 0, security: 0}, debian_major: 13, reboot_status: 'ok', reboot_required: true, reboot_packages: ['linux-image-amd64']},
      system_update: {capability: 'available', allowed: true, upgradable: 0, security: 0, running: false, held_back: 0, held_back_names: [], next_allowed_at: null,
        reboot_required: true, reboot_available: false, reboot_blocked: 'agent_unsupported', reboot: null, history: []},
    });
    return true;
  }});
  await page.evaluate(id => deviceDetails.open(id, 'system'), ID(0));
  const card = page.locator('#details-pane-system [data-sys-card="update"]');
  await card.locator('.details-box-head .system-pill').waitFor();
  assert.equal(await card.locator('.details-box-head .system-pill').textContent(), '需要重启');
  assert.deepEqual(await card.locator('.details-fact > .details-label').filter({hasText: '重启原因'}).count(), 1);
  assert.match(await card.textContent(), /linux-image-amd64/);
  assert.equal(await card.locator('.su-reboot-btn').count(), 0, 'no button');
  assert.match(await page.locator('#details-pane-system .sys-tile[data-tile="update"] .sys-tile-value').textContent(), /需要重启/);
  assert.deepEqual(errors, []);
});

async function loginPage(t, answers) {
  const calls = [];
  const fixture = await start({n: 1, handle({res, url, json}) {
    if (url.pathname === '/login') {
      res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
      res.end('<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><script src="/theme.js"></script><link rel="stylesheet" href="/style.css"></head>' +
        '<body><main class="login"><article class="login-card"><h1>404-probe</h1><form method="post" action="/login"><input id="password" type="password"><button type="submit">登录</button></form></article></main></body></html>');
      return true;
    }
    if (url.pathname === '/api/v1/web/backup/restore/outcome') {
      const answer = answers(calls.length);
      calls.push(answer);
      if (answer === 'error') json({error: {code: 'internal_error'}}, 500);
      else json({state: answer});
      return true;
    }
    return false;
  }});
  t.after(() => fixture.close());
  const context = await browser.newContext({locale: 'zh-CN'});
  t.after(() => context.close());
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.clock.install();
  await page.goto(fixture.base + '/login?restored=1', {waitUntil: 'load'});
  const asked = async n => { for (let i = 0; i < 200 && calls.length < n; i++) await new Promise(r => setTimeout(r, 25)); };
  // One faked second, then let the request round trip in real time.
  const tick = async () => {
    const before = calls.length;
    await page.clock.runFor(1000);
    for (let i = 0; i < 40 && calls.length === before; i++) await new Promise(r => setTimeout(r, 25));
    await new Promise(r => setTimeout(r, 50));
  };
  await asked(1);
  return {page, errors, calls, tick, notice: page.locator('.login-notice')};
}

const setHidden = (page, hidden) => page.evaluate(value => {
  Object.defineProperty(document, 'hidden', {configurable: true, get: () => value});
  document.dispatchEvent(new Event('visibilitychange'));
}, hidden);

test('login polling pauses while hidden and keeps the original deadline', async t => {
  const {page, calls, notice} = await loginPage(t, () => 'none');
  await setHidden(page, true);
  await page.clock.runFor(4000);
  await page.waitForTimeout(150);
  assert.equal(calls.length, 1);
  await setHidden(page, false);
  await page.waitForTimeout(200);
  assert.equal(calls.length, 2);
  await setHidden(page, true);
  await page.clock.runFor(30000);
  await setHidden(page, false);
  await page.clock.runFor(2000);
  await page.waitForTimeout(150);
  assert.equal(calls.length, 2);
  assert.equal(await notice.count(), 0);
});

test('restored login page asks again until the outcome is written', {timeout: 120000}, async t => {
  const third = await loginPage(t, i => (i < 2 ? 'none' : 'succeeded'));
  assert.equal(await third.notice.count(), 0);
  for (let i = 0; i < 4 && !await third.notice.count(); i++) await third.tick();
  assert.equal(await third.notice.textContent(), '恢复完成，请用备份时的密码登录');
  assert.equal(third.calls.length, 3);
  await third.tick(); await third.tick();
  assert.equal(third.calls.length, 3, 'stops after the answer');

  const failing = await loginPage(t, i => (i < 1 ? 'error' : 'failed'));
  for (let i = 0; i < 4 && !await failing.notice.count(); i++) await failing.tick();
  assert.match(await failing.notice.textContent(), /^恢复失败/);
  assert.equal(failing.calls.length, 2);

  const never = await loginPage(t, () => 'none');
  for (let i = 0; i < 36; i++) await never.tick();
  const total = never.calls.length;
  assert.ok(total >= 15 && total <= 31, `about once a second for 30 s, got ${total}`);
  for (let i = 0; i < 3; i++) await never.tick();
  assert.equal(never.calls.length, total, 'stops after 30 seconds');
  assert.equal(await never.notice.count(), 0);
  assert.deepEqual([third.errors, failing.errors, never.errors], [[], [], []]);
});

test('canvas test buttons wait for the first traffic answer and stay off for old Agents', {timeout: 120000}, async t => {
  let release = null, state = 'ok';
  const {page, errors} = await openPanel(t, {handle({url, json}) {
    if (!url.pathname.endsWith('/outbound-traffic')) return false;
    const answer = () => json({state, edges: []});
    if (release === null) release = answer;
    else answer();
    return true;
  }});
  const all = page.locator('#outbound-canvas-page [data-ob-test-all]');
  const node = page.locator('#outbound-canvas-page .ob-node button').filter({hasText: '测试'}).first();
  await page.evaluate(id => { location.hash = '#outbounds/' + id; }, ID(0));
  await node.waitFor({state: 'attached'});
  assert.equal(await all.isDisabled(), true, 'before the first answer');
  assert.equal(await node.isDisabled(), true);
  for (let i = 0; i < 100 && !release; i++) await page.waitForTimeout(50);
  release();
  await page.waitForFunction(() => !document.querySelector('#outbound-canvas-page [data-ob-test-all]').disabled);
  assert.equal(await node.isDisabled(), false);

  state = 'unsupported';
  await page.evaluate(id => { location.hash = '#outbounds/' + id; }, ID(1));
  await page.waitForFunction(() => document.querySelector('#outbound-canvas-page [data-ob-test-all]').title === '需升级 Agent');
  assert.equal(await all.isDisabled(), true);
  assert.equal(await node.isDisabled(), true);
  assert.equal(await node.getAttribute('title'), '需升级 Agent');
  assert.deepEqual(errors, []);
});

test('system updates refresh every five seconds while work is in progress, then stop', {timeout: 180000}, async t => {
  let running = true, lists = 0, details = 0, batches = 0, batchRunning = false, queuedID = '';
  const update = () => ({capability: 'available', allowed: true, upgradable: running ? 1 : 0, security: 0, running, held_back: 0, held_back_names: [],
    next_allowed_at: null, reboot_required: false, reboot_available: false, reboot: null});
  const {page, errors} = await openPanel(t, {clock: true, handle({req, url, json}, fixture) {
    if (url.pathname === '/api/v1/web/system-updates') {
      lists++;
      json([0, 1].map(i => ({agent_id: ID(i), name: fixture.state.items[i].name, online: true, paused: false, ...update(), ...(i ? {running: false, upgradable: 1} : {}), packages: [], packages_truncated: false, last: null})));
      return true;
    }
    if (url.pathname === '/api/v1/web/system-updates/batch') {
      batches++;
      json(batchRunning ? {batch_id: 'b1', kind: 'system_update', state: 'running', items: [{agent_id: queuedID, name: 'queued', status: 'queued'}]} : {state: 'idle'});
      return true;
    }
    if (req.method === 'GET' && /^\/api\/v1\/web\/agents\/[a-f0-9]{32}$/.test(url.pathname)) {
      details++;
      const id = url.pathname.split('/').at(-1);
      json({...structuredClone(fixture.state.items.find(a => a.agent_id === id)), system_update: {...update(), history: []}});
      return true;
    }
    return false;
  }});
  // Faked time, then a short real pause for the request round trip.
  const pass = async ms => {
    for (let left = ms; left > 0; left -= 1000) { await page.clock.runFor(Math.min(left, 1000)); await new Promise(r => setTimeout(r, 60)); }
    await new Promise(r => setTimeout(r, 200));
  };

  await page.evaluate(() => { location.hash = '#system-updates'; });
  await page.locator('#system-updates tbody tr').first().waitFor();
  await new Promise(r => setTimeout(r, 300));
  let seen = lists;
  await pass(5200);
  assert.equal(lists, seen + 1, 'refreshed after five seconds');
  await pass(5200);
  assert.equal(lists, seen + 2);

  // Hidden tab: stop; visible again: read at once and carry on.
  const visibility = hidden => setHidden(page, hidden);
  await visibility(true);
  await new Promise(r => setTimeout(r, 200));
  seen = lists;
  await pass(16000);
  assert.equal(lists, seen, 'nothing while hidden');
  await visibility(false);
  await new Promise(r => setTimeout(r, 300));
  assert.equal(lists, seen + 1);

  // Leaving the page stops it; coming back starts it again.
  await page.evaluate(() => { location.hash = '#devices'; });
  await settle(page);
  seen = lists;
  await pass(16000);
  assert.equal(lists, seen, 'nothing after leaving the page');
  await page.evaluate(() => { location.hash = '#system-updates'; });
  await new Promise(r => setTimeout(r, 400));
  seen = lists;
  await pass(5200);
  assert.equal(lists, seen + 1);

  running = false;
  await pass(5200);
  seen = lists;
  await pass(16000);
  assert.equal(lists, seen, 'stops once everything has finished');

  // A queued batch counts as work in progress.
  batchRunning = true; queuedID = ID(1);
  await page.locator('#system-updates button').filter({hasText: '刷新'}).first().click();
  await new Promise(r => setTimeout(r, 400));
  seen = lists;
  await pass(5200);
  assert.equal(lists, seen + 1, 'queued counts');
  await page.locator('.su-batch-status-btn').click();
  await pass(250);
  await visibility(true);
  const hiddenCount = batches;
  await pass(7000);
  assert.equal(batches, hiddenCount, 'batch progress also pauses while hidden');
  await visibility(false);
  await pass(250);
  const resumed = batches;
  await pass(5300);
  assert.equal(batches - resumed, 2, 'only the progress dialog polls batch status while open');
  await page.keyboard.press('Escape');
  batchRunning = false;
  await pass(5200);
  seen = lists;
  await pass(12000);
  assert.equal(lists, seen);

  // Details -> system: the same while this machine installs.
  running = true;
  await page.evaluate(() => { location.hash = '#devices'; });
  await settle(page);
  await page.evaluate(id => deviceDetails.open(id, 'system'), ID(0));
  await page.waitForFunction(id => agents.get(id)?.system_update?.running, ID(0));
  seen = details;
  await pass(10500);
  assert.equal(details - seen, 2, 'one detail refresh every five seconds');
  await page.locator('#details-tab-overview').click();
  seen = details;
  await pass(7000);
  assert.equal(details, seen, 'no update polling on other tabs');
  await page.locator('#details-tab-system').click();
  await pass(500);
  await visibility(true);
  seen = details;
  await pass(7000);
  assert.equal(details, seen, 'no detail polling while hidden');
  await visibility(false);
  running = false;
  await pass(6000);
  seen = details;
  await pass(16000);
  assert.ok(details - seen <= 1, `details stop refreshing: ${details - seen}`);

  // ... and while it only waits in a batch.
  batchRunning = true; queuedID = ID(1);
  await page.evaluate(id => { deviceDetails.close(); deviceDetails.open(id, 'system'); }, ID(1));
  await new Promise(r => setTimeout(r, 400));
  await pass(2500);
  seen = details;
  await pass(14000);
  assert.ok(details >= seen + 2, `queued machine refreshes: ${details - seen}`);
  batchRunning = false;
  await pass(10000);
  seen = details;
  await pass(16000);
  assert.ok(details - seen <= 1, `stops after the batch: ${details - seen}`);
  assert.deepEqual(errors, []);
});

test('a tilted S-grade stamp never makes the page scroll sideways', {timeout: 240000}, async t => {
  const grades = ['SSS', 'SS', 'S', 'SSS', 'A', 'SSS'];
  const {page, errors} = await openPanel(t, {n: 12, handle({url, json}) {
    if (url.pathname !== '/api/v1/web/scores') return false;
    json({computed_at: NOW, server_now: NOW, items: Object.fromEntries(Array.from({length: 12}, (_, i) => [ID(i), {
      overall: {score: 99999, grade: grades[i % grades.length]}, network: {score: 900, grade: 'S'},
    }]))});
    return true;
  }});
  await page.locator('.score-stamp-card[data-tier=SSS]').first().waitFor();
  const overflow = () => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  let hung = 0;
  for (const view of ['cards', 'list']) {
    await page.evaluate(v => document.querySelector(`.dashboard-views [data-view="${v}"]`).click(), view);
    await settle(page);
    await page.locator(view === 'list' ? '.banner-row .score-stamp-list[data-tier=SSS]' : '.agent-card .score-stamp-card[data-tier=SSS]').first().waitFor();
    for (const width of [1280, 1920, 2560]) {
      await page.setViewportSize({width, height: 1000});
      await page.waitForTimeout(300);
      assert.equal(await overflow(), 0, `${view} at ${width}`);
      if (view === 'cards' && width === 2560) await capture(page, 'cards-s-stamps-2560-dark');
      hung = Math.max(hung, await page.evaluate(() => {
        const main = document.querySelector('#dashboard-main');
        main.style.overflowX = 'visible';
        const extra = document.documentElement.scrollWidth - document.documentElement.clientWidth;
        main.style.overflowX = '';
        return extra;
      }));
    }
  }
  t.diagnostic(`largest sideways overhang without the clip: ${hung}px`);
  assert.deepEqual(errors, []);
});

test('"✓ 全部正常" needs a monitored machine, all online with fresh data and nothing to look at', () => {
  const M = require('../web/static/dashboard-model.js');
  const Overview = require('../web/static/overview.js');
  const now = Date.now();
  const agent = (id, patch = {}) => ({agent_id: id, name: id, online: true, version: 'v1.8.3', revoked: false, disabled_at: null, state: {collected_at: now},
    resources: {known: true, stale: false, cpu_percent: 1, ram_percent: 2, disk_percent: 3, collected_at: now, max_age_ms: 30000},
    network: {known: true, active: false, monitored: true, expires_at: now + 60000}, dashboard_traffic: {known: true, stale: false, quota_state: 'current'},
    plan: {}, renewal: {type: 'missing'}, search_fields: [id], tag_ids: [], group_id: null, ...patch});
  const server = {version: 'v1.8.3', upgrade_eligible: false};
  const countText = list => {
    const nodes = new Map();
    const node = () => ({textContent: '', value: '', disabled: false, listeners: {}, classList: {toggle() {}}, setAttribute() {}, querySelector() { return this; }, querySelectorAll: () => [], addEventListener() {}});
    const doc = {getElementById: id => { if (!nodes.has(id)) nodes.set(id, node()); return nodes.get(id); }};
    const view = Overview.create({doc, preferences: {value: M.defaults(), save() {}}, storage: {getItem: () => null, setItem() {}}});
    const map = new Map(list.map(a => [a.agent_id, a]));
    view.update(map, true, {summary: M.aggregate(map, server, now), catalog: {}, server});
    return {count: nodes.get('overview-health-count').textContent, disabled: nodes.get('overview-health').disabled};
  };
  assert.deepEqual(countText([]), {count: '0 台', disabled: true});
  assert.deepEqual(countText([agent('a'), agent('b')]), {count: '0 台', disabled: true});
  assert.deepEqual(countText([agent('a'), agent('b', {online: false})]), {count: '0 台', disabled: true});
  assert.deepEqual(countText([agent('a'), agent('b', {disabled_at: now - 1000, online: false, state: null})]), {count: '0 台', disabled: true});
  assert.deepEqual(countText([agent('a'), agent('b', {revoked: true, online: false, state: null})]), {count: '0 台', disabled: true});
  assert.deepEqual(countText([agent('a'), agent('b', {resources: {known: true, stale: false, cpu_percent: 99, ram_percent: 2, disk_percent: 3, collected_at: now, max_age_ms: 30000}})]), {count: '1 台', disabled: false});
});
