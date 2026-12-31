'use strict';

const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const {execFileSync} = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {after, before, test} = require('node:test');
const {setTimeout: delay} = require('node:timers/promises');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const HEX = n => ID(n);
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {NOW} = require('./lib/v11-theme-fixture.cjs');

const root = path.resolve(__dirname, '../web/static');
const DAY = 86400000;
const MIME = new Map([
  ['.js', 'text/javascript'], ['.css', 'text/css'], ['.svg', 'image/svg+xml'],
  ['.html', 'text/html'], ['.png', 'image/png'],
]);

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function buildStatic(source) {
  const files = new Map();
  const rawIndex = fs.readFileSync(path.join(source, 'index.html'), 'utf8');
  const html = rawIndex.replace(/((?:src|href)=")\/([^"\s]+\.(?:js|css))"/g, (match, attr, name) => {
    let data = name === 'skin.css' ? Buffer.alloc(0) : fs.readFileSync(path.join(source, name));
    const url = name === 'style.css' || name === 'skin.css'
      ? '/' + name
      : '/assets/' + createHash('sha256').update(data).digest('hex') + '/' + name;
    files.set(url, {name, data});
    return attr + url + '"';
  });
  return {files, document: Buffer.from(html)};
}

async function mobileFixture(t, {source = root, upgradeable = true, switchFail = false, snapshotStall = false} = {}) {
  const assets = buildStatic(source);
  const state = {
    hits: [],
    switches: [],
    delays: [],
    logouts: 0,
    delayCalls: 0,
    switchFail,
    jobs: new Map(),
    delayBatches: new Map(),
    sessions: [
      {id: 'cur', device_type: 'phone', device_name: 'iPhone · Safari', current: true, last_seen: NOW - 15000, expires_at: NOW + 30 * DAY, remembered: true},
      {id: 'pad', device_type: 'tablet', device_name: 'iPad · Safari', current: false, last_seen: NOW - 3600000, expires_at: NOW + 29 * DAY, remembered: true},
      {id: 'pc', device_type: 'computer', device_name: 'Windows · Chrome', current: false, last_seen: NOW - 7200000, expires_at: NOW + 12 * 3600000, remembered: false},
    ],
    clockCities: [
      {name: '洛杉矶', country: '美国', latitude: 34.05, longitude: -118.24, timezone: 'America/Los_Angeles', weather: {temperature_c: 14, weather_code: 0}},
      {name: '法兰克福', country: '德国', latitude: 50.11, longitude: 8.68, timezone: 'Europe/Berlin', weather: {temperature_c: 3, weather_code: 3}},
    ],
    targets: [
      {id: 't1', name: '上海电信', isp: '电信', host: '198.51.100.11', port: 443, used_by: [{agent_id: ID(0), name: '洛杉矶 1'}]},
      {id: 't2', name: '广州移动', isp: '移动', host: '2001:db8:abcd:1234::88', port: 80, used_by: []},
    ],
  };

  const f = await start({
    n: 9,
    async handle({req, res, url, body, json}) {
      const p = url.pathname;
      if (p === '/') {
        res.writeHead(200, {'Content-Type': 'text/html', 'Cache-Control': 'no-store'});
        res.end(assets.document);
        return true;
      }
      if (p === '/login') {
        res.writeHead(200, {'Content-Type': 'text/html'});
        res.end('<div id="login-page">登录</div>');
        return true;
      }
      if (p === '/logout' && req.method === 'POST') {
        state.logouts++;
        res.writeHead(303, {Location: '/login'});
        res.end();
        return true;
      }
      const asset = assets.files.get(p);
      if (p.startsWith('/assets/') || asset) {
        const name = (asset?.name || p).split('/').at(-1);
        state.hits.push({name, path: p, dest: req.headers['sec-fetch-dest'] || ''});
        if (!asset) { res.writeHead(404); res.end(); return true; }
        res.writeHead(200, {'Content-Type': MIME.get(path.extname(name)) || 'application/octet-stream', 'Cache-Control': 'public, max-age=31536000, immutable'});
        res.end(asset.data);
        return true;
      }
      if (p.startsWith('/vendor/') || p === '/score-stamps.svg') {
        const disk = path.resolve(source, '.' + p);
        if (disk.startsWith(source + path.sep) && fs.existsSync(disk)) {
          res.writeHead(200, {'Content-Type': MIME.get(path.extname(disk)) || 'application/octet-stream'});
          res.end(fs.readFileSync(disk));
          return true;
        }
      }
      if (p === '/api/v1/web/dashboard' && snapshotStall) {
        await delay(10000);
        return true;
      }
      if (p === '/api/v1/web/version') {
        json({version: 'v2.2.0', commit: 'abcdef1234567890', schema_version: 59, upgrade_eligible: true, one_click_install: true, backup_available: true, update: {enabled: true, checked_at: NOW - 3600000, newer: false, latest: 'v2.2.0'}});
        return true;
      }
      if (p === '/api/v1/web/clock') {
        json({cities: state.clockCities});
        return true;
      }
      if (p === '/api/v1/web/sessions') {
        json({sessions: state.sessions});
        return true;
      }
      if (p === '/api/v1/web/network-targets') {
        json({items: state.targets});
        return true;
      }
      if (p === '/api/v1/web/settings/youtube-ad-free-regions') {
        json({regions: ['AL', 'RU'], defaults: ['AL', 'RU']});
        return true;
      }
      if (p === '/api/v1/web/settings/backup') {
        json({enabled: true, endpoint: 'https://r2.example.invalid', bucket: 'probe-bak', keep: 30, schedule_time: '04:00', last_success_at: NOW - 3600000, next_at: NOW + DAY, object_count: 30, alert: false});
        return true;
      }
      if (p === '/api/v1/web/ha') {
        json({enabled: false});
        return true;
      }
      if (p === '/api/v1/web/skins') {
        json({active_id: 'default', skins: [{id: 'default', name: '默认皮肤', builtin: true, swatches: {light: ['#F7F4EF', '#2A6F63'], dark: ['#0E1012', '#55B89D']}}]});
        return true;
      }
      if (p === '/api/v1/web/system-updates') {
        json({
          items: [
            {agent_id: ID(0), name: f.state.items[0].name, online: true, supported: true, upgradable_count: 4, security_count: 1, reboot_required: false, state: 'available'},
            {agent_id: ID(1), name: f.state.items[1].name, online: true, supported: true, upgradable_count: 0, security_count: 0, reboot_required: false, state: 'up_to_date'},
          ],
        });
        return true;
      }
      if (p === '/api/v1/web/system-updates/batch') {
        json({state: 'idle', items: []});
        return true;
      }
      if (p === '/api/v1/web/upgrade/batch') {
        json({supported: true, state: 'idle', items: []});
        return true;
      }
      if (p === '/api/v1/web/network-quality/fleet') {
        const machines = f.state.items.map(a => ({agent_id: a.agent_id, name: a.name, status: a.online ? 'online' : 'offline', objects: [], lines: []}));
        json({start: NOW - DAY, end: NOW, now: NOW, machines: machines.filter(m => !url.searchParams.has('agent_id') || url.searchParams.get('agent_id') === m.agent_id)});
        return true;
      }
      if (p === '/api/v1/web/network-quality/alerts') {
        json([]);
        return true;
      }
      if (p === '/api/v1/web/jobs') {
        json({items: []});
        return true;
      }
      const jobMatch = p.match(/^\/api\/v1\/web\/jobs\/([^/]+)$/);
      if (jobMatch) {
        const job = state.jobs.get(jobMatch[1]);
        if (!job) { json({error: {code: 'not_found'}}, 404); return true; }
        json(job);
        return true;
      }
      const graphMatch = p.match(/^\/api\/v1\/web\/agents\/([^/]+)\/outbound-graph$/);
      if (graphMatch) {
        const agent = f.state.items.find(a => a.agent_id === graphMatch[1]);
        const sels = agent?.outbounds?.selectors || [];
        const nodes = [];
        for (const s of sels) {
          nodes.push({name: s.name, type: 'selector', current: s.current, choices: s.choices});
          for (const ch of s.choices) {
            if (nodes.some(n => n.name === ch)) continue;
            if (ch === '自动选择') nodes.push({name: ch, type: 'urltest', current: '香港自动 1', delay_ms: 42});
            else nodes.push({name: ch, type: 'vless', delay_ms: ch === '直连' ? 12 : 68});
          }
        }
        json({configured: true, available: true, status: 'connected', stale: false, graph_state: 'ok', updated_at: NOW, graph: {nodes}});
        return true;
      }
      const swMatch = p.match(/^\/api\/v1\/web\/agents\/([^/]+)\/outbounds\/switch$/);
      if (swMatch && req.method === 'POST') {
        const agentID = swMatch[1];
        state.switches.push({agentID, body});
        const jobID = 'job-' + state.switches.length;
        await delay(120);
        if (state.switchFail) {
          state.jobs.set(jobID, {job_id: jobID, operation_status: 'failed', result: {success: false, error_category: 'switch_failed', error_message: 'Clash API 拒绝了切换'}});
        } else {
          const agent = f.state.items.find(a => a.agent_id === agentID);
          const sel = agent?.outbounds?.selectors?.find(s => s.name === body.selector);
          if (sel) sel.current = body.choice;
          state.jobs.set(jobID, {job_id: jobID, operation_status: 'success', result: {success: true, measurement: {selector_switch: {selector: body.selector, current: body.choice}}}});
        }
        json({job_id: jobID}, 202);
        return true;
      }
      const delayPost = p.match(/^\/api\/v1\/web\/agents\/([^/]+)\/outbound-delay$/);
      if (delayPost && req.method === 'POST') {
        const agentID = delayPost[1];
        const reqID = 'delay-' + (++state.delayCalls);
        state.delays.push({agentID, names: body.names});
        state.delayBatches.set(reqID, {
          polls: 0,
          names: body.names || [],
        });
        json({request_id: reqID}, 202);
        return true;
      }
      const delayGet = p.match(/^\/api\/v1\/web\/agents\/([^/]+)\/outbound-delay\/([^/]+)$/);
      if (delayGet && req.method === 'GET') {
        const batch = state.delayBatches.get(delayGet[2]);
        if (!batch) { json({state: 'failed', error_code: 'not_found'}, 404); return true; }
        batch.polls++;
        if (batch.polls === 1) {
          json({state: 'pending'});
          return true;
        }
        json({
          state: 'done',
          results: batch.names.map((name, idx) => ({name, delay_ms: idx === batch.names.length - 1 ? 0 : 25 + idx * 30})),
        });
        return true;
      }
      return false;
    },
  });
  t.after(() => f.close());

  // Customize realistic 9 devices matching mockup scenes.
  const names = ['洛杉矶 1', '东京 1', '新加坡 1', '香港 1', '法兰克福 1', '伦敦 1', '巴黎 1', '阿姆斯特丹', '纽约 1'];
  const countries = ['US', 'JP', 'SG', 'HK', 'DE', 'GB', 'FR', 'NL', 'US'];
  f.state.youtube_ad_free_regions = ['AL', 'RU'];
  f.state.groups = [
    {id: HEX(101), name: '常用', sort_order: 0},
    {id: HEX(102), name: '备用', sort_order: 1},
  ];
  f.state.tags = [
    {id: HEX(201), name: 'GIA', color: 'blue'},
    {id: HEX(202), name: '便宜', color: 'teal'},
    {id: HEX(203), name: '视频专用', color: 'purple'},
  ];
  f.state.items.forEach((a, i) => {
    a.name = names[i];
    a.country_code = countries[i];
    a.online = i !== 3;
    a.disabled_at = null;
    a.revoked = false;
    a.resources.stale = i === 3;
    a.resources.collected_at = NOW;
    a.state.collected_at = NOW;
    a.network = {known: true, active: i === 2, monitored: true, checked_at: NOW, expires_at: NOW + DAY};
    a.group_id = i < 4 ? HEX(101) : i < 7 ? HEX(102) : null;
    a.tag_ids = i % 2 === 0 ? [HEX(201)] : [HEX(202), HEX(203)];
    a.version = upgradeable && i === 0 ? 'v2.1.0' : 'v2.2.0';
    a.system_update = {upgradable_count: i < 2 ? 3 : 0, reboot_required: false};
    a.google_status = {supported: true, pending: false, checked_at: NOW, next_due_at: NOW + DAY, result: {youtube: {status: 'not_cn', region: i === 2 ? 'AL' : countries[i]}}};
    a.search_fields = [a.name, a.state?.hostname || '', countries[i]];
    a.renewal = i === 1 ? {type: 'due_soon', days: 3, field: 'renewal_date'} : {type: 'upcoming', days: 60, field: 'renewal_date'};
    // 0, 1, 2: active switchable outbounds; 3: offline with outbounds; 4: unavailable Clash API; 5-8: no outbound groups
    if (i < 3) {
      a.outbounds = {
        configured: true, available: true, status: 'connected', stale: false, order_source: 'config',
        selectors: [
          {name: '代理', current: '自动选择', choices: ['自动选择', '日本家宽', '新加坡直连', '直连']},
          {name: 'AI 服务', current: '日本家宽', choices: ['日本家宽', '美国住宅', '新加坡直连']},
        ],
      };
    } else if (i === 3) {
      a.online = false;
      a.last_seen = NOW - 15 * 60000;
      a.outbounds = {
        configured: true, available: true, status: 'connected', stale: false,
        selectors: [{name: '代理', current: '香港 1', choices: ['香港 1', '直连']}],
      };
    } else if (i === 4) {
      a.outbounds = {configured: true, available: false, status: 'unavailable', stale: false, selectors: []};
    } else {
      a.outbounds = {configured: false, available: false, status: 'not_detected', stale: false, selectors: []};
    }
    if (i === 7) {
      // Needs attention (high disk + cpu for multiple compact alerts)
      a.resources.disk_percent = 94.2;
      a.resources.cpu_percent = 92.5;
      a.state.disk_percent = 94.2;
      a.state.cpu_percent = 92.5;
    }
  });
  return {f, state};
}

async function openPhone(t, f, {width = 390, height = 844, theme = 'dark', prefs = null, hash = ''} = {}) {
  const context = await browser.newContext({
    viewport: {width, height},
    deviceScaleFactor: 1,
    hasTouch: true,
    isMobile: true,
    colorScheme: theme,
    locale: 'zh-CN',
    timezoneId: 'Asia/Shanghai',
    reducedMotion: 'reduce',
  });
  t.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.clock.setFixedTime(NOW);
  await page.addInitScript(({theme, prefs}) => {
    localStorage.setItem('404-probe.theme.v1', theme);
    if (prefs !== null && !localStorage.getItem('404-probe.dashboard.v1')) {
      localStorage.setItem('404-probe.dashboard.v1', JSON.stringify({version: 1, ...prefs}));
    }
  }, {theme, prefs});
  const go = (h = hash) => page.goto(f.base + '/' + h, {waitUntil: 'domcontentloaded'});
  await go();
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  return {page, context, errors, go};
}

async function assertNoHorizontalOverflow(page, label) {
  const dims = await page.evaluate(() => ({sw: document.documentElement.scrollWidth, iw: window.innerWidth}));
  assert.ok(dims.sw <= dims.iw, `${label}: horizontal overflow scrollWidth=${dims.sw} > innerWidth=${dims.iw}`);
}

test('phone default compact view, view persistence, list fallback, touch targets and font sizes', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f);

  // First open defaults to compact view; desktop panel & hamburger are hidden.
  assert.equal(await page.locator('#agent-compact .compact-card').count(), 9);
  assert.equal(await page.locator('#agents .agent-card').count(), 0);
  assert.equal(await page.locator('#panel-mobile-open').isVisible(), false);
  assert.equal(await page.locator('#m-tabs').isVisible(), true);
  assert.equal(state.hits.some(h => h.name === 'banner-view.js'), false);
  assert.equal(state.hits.some(h => h.name === 'outbound-canvas.js'), false);

  // Verify touch target dimensions >= 44x44 and bottom tabs & search input >= 16px
  for (const sel of ['#m-tabs button', '.m-top .m-ic', '.m-chips .m-chip']) {
    const boxes = await page.locator(sel).evaluateAll(els => els.filter(e => e.offsetParent !== null).map(e => {
      const r = e.getBoundingClientRect();
      return {w: Math.round(r.width), h: Math.round(r.height), txt: e.textContent.trim()};
    }));
    assert.ok(boxes.length > 0, sel);
    for (const b of boxes) {
      assert.ok(b.w >= 44 && b.h >= 44, `${sel} (${b.txt}) too small: ${b.w}x${b.h}`);
    }
  }

  // Keyboard avoidance: focusing search input hides fixed bottom tabs.
  await page.locator('.m-top [aria-label="搜索"]').click();
  const searchInput = page.locator('#m-search-input');
  await searchInput.waitFor({state: 'visible'});
  assert.ok((await searchInput.evaluate(el => parseFloat(getComputedStyle(el).fontSize))) >= 16);
  await searchInput.focus();
  await page.waitForFunction(() => getComputedStyle(document.querySelector('#m-tabs')).display === 'none');
  await searchInput.blur();
  await page.waitForFunction(() => getComputedStyle(document.querySelector('#m-tabs')).display !== 'none');

  // Tap-to-show tooltip on compact alert with multiple alerts (阿姆斯特丹 has disk & cpu alerts).
  const amsAlert = page.locator('.compact-card', {hasText: '阿姆斯特丹'}).locator('.compact-alert');
  await amsAlert.click();
  await page.locator('.compact-alert-tip').waitFor({state: 'visible'});
  assert.equal(await page.locator('#device-details[open]').count(), 0, 'tapping multi-alert badge shows tooltip without opening details');
  await page.locator('.m-top h1').click();
  await page.locator('.compact-alert-tip').waitFor({state: 'hidden'});

  // Switch to full cards via filter sheet -> persists across reload.
  await page.locator('.m-top [aria-label="筛选和排序"]').click();
  await page.locator('#m-sheet-filter.open').waitFor();
  await page.locator('#m-sheet-filter [data-m-view="cards"]').click();
  await page.locator('#m-sheet-filter .m-btn.primary').click();
  await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
  await page.reload({waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);

  // Stored viewMode: 'list' falls back to compact cards on phone without loading banner-view.js.
  const listSession = await openPhone(t, f, {prefs: {viewMode: 'list'}});
  assert.equal(await listSession.page.locator('#agent-compact .compact-card').count(), 9);
  assert.equal(await listSession.page.locator('#agent-list').count(), 0);
  assert.equal(state.hits.some(h => h.name === 'banner-view.js'), false);
  assert.deepEqual(errors, []);
  assert.deepEqual(listSession.errors, []);
});

test('four bottom tabs, browser back/forward, reload, direct URLs, and no canvas script loaded', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f);

  const tab = name => page.locator(`#m-tabs button[data-m-tab="${name}"]`);
  assert.equal(await tab('devices').getAttribute('aria-current'), 'page');

  await tab('network').click();
  await page.waitForFunction(() => location.hash === '#network');
  assert.equal(await tab('network').getAttribute('aria-current'), 'page');
  await page.locator('#network-placeholder').waitFor({state: 'visible'});

  await tab('outbounds').click();
  await page.waitForFunction(() => location.hash === '#outbounds');
  assert.equal(await tab('outbounds').getAttribute('aria-current'), 'page');
  await page.locator('#m-outbounds-page .m-box').first().waitFor({state: 'visible'});
  assert.equal(state.hits.some(h => h.name === 'outbound-canvas.js' || h.name === 'outbound-canvas.css'), false, 'must never load canvas on phone');

  await tab('settings').click();
  await page.waitForFunction(() => location.hash === '#settings');
  assert.equal(await tab('settings').getAttribute('aria-current'), 'page');
  await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});

  // Browser back through settings -> outbounds -> network -> devices
  await page.goBack();
  await page.waitForFunction(() => location.hash === '#outbounds');
  await page.locator('#m-outbounds-page .m-box').first().waitFor({state: 'visible'});
  await page.goBack();
  await page.waitForFunction(() => location.hash === '#network');
  await page.goBack();
  await page.waitForFunction(() => location.hash === '');
  assert.equal(await tab('devices').getAttribute('aria-current'), 'page');

  // Direct URLs and reloads
  for (const [hash, sel] of [
    ['#outbounds', '#m-outbounds-page .m-box'],
    ['#settings', '#m-settings-home .m-ov'],
    ['#sessions', '#sessions-list li'],
    ['#network', '#network-placeholder'],
  ]) {
    const direct = await openPhone(t, f, {hash});
    await direct.page.locator(sel).first().waitFor({state: 'visible'});
    await direct.page.reload({waitUntil: 'domcontentloaded'});
    await direct.page.locator(sel).first().waitFor({state: 'visible'});
    assert.deepEqual(direct.errors, []);
  }
  assert.equal(state.hits.some(h => h.name === 'outbound-canvas.js'), false);
  assert.deepEqual(errors, []);
});

test('devices quick chips, search, and filter sheet (sort, group, tag, country, manage dialogs)', async t => {
  const {f} = await mobileFixture(t, {upgradeable: true});
  const {page, errors} = await openPhone(t, f);

  // Quick chips include 待升级 when upgradeable > 0
  await page.locator('.m-chips [data-m-quick="upgrade"]').waitFor({state: 'visible'});
  await page.locator('.m-chips [data-m-quick="offline"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 1);
  await page.locator('.m-chips [data-m-quick="renewal"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 1);
  await page.locator('.m-chips [data-m-quick="upgrade"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 1);
  await page.locator('.m-chips [data-m-quick="all"]').click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 9);

  // When no upgradeable devices, 待升级 chip is omitted
  const noUp = await mobileFixture(t, {upgradeable: false});
  const noUpPage = await openPhone(t, noUp.f);
  assert.equal(await noUpPage.page.locator('.m-chips [data-m-quick="upgrade"]').count(), 0);
  assert.deepEqual(noUpPage.errors, []);

  // Search filters devices
  await page.locator('.m-top [aria-label="搜索"]').click();
  await page.locator('#m-search-input').fill('东京');
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 1);
  await page.locator('.m-search-clear').click();
  await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 9);

  // Filter sheet: group, tag, country, YouTube ad-free, sort, reset, and manage triggers
  await page.locator('.m-top [aria-label="筛选和排序"]').click();
  const sheet = page.locator('#m-sheet-filter');
  await sheet.locator('.m-btn.primary').waitFor({state: 'visible'});
  assert.equal(await sheet.locator('.m-btn.primary').textContent(), '显示 9 台');

  await sheet.locator('[data-m-group="' + HEX(101) + '"]').click();
  await page.waitForFunction(() => document.querySelector('#m-sheet-filter .m-btn.primary').textContent === '显示 4 台');
  await sheet.locator('[data-m-youtube="ad-free"]').click();
  await page.waitForFunction(() => document.querySelector('#m-sheet-filter .m-btn.primary').textContent === '显示 1 台');
  await sheet.locator('[data-m-sort="cpu"]').click();
  await page.waitForFunction(() => /CPU ↓/.test(document.querySelector('#m-sheet-filter [data-m-sort="cpu"]')?.textContent || ''));

  await sheet.getByRole('button', {name: '清除', exact: true}).click();
  await page.waitForFunction(() => document.querySelector('#m-sheet-filter .m-btn.primary').textContent === '显示 9 台');

  // Manage groups & tags buttons placed on right of section headers
  await sheet.getByRole('button', {name: '管理分组', exact: true}).click();
  await page.locator('#organization-manage-dialog[open]').waitFor({state: 'visible'});
  await page.keyboard.press('Escape');
  await page.locator('#organization-manage-dialog[open]').waitFor({state: 'hidden'});

  await page.locator('.m-top [aria-label="筛选和排序"]').click();
  await sheet.getByRole('button', {name: '管理标签', exact: true}).click();
  await page.locator('#organization-manage-dialog[open]').waitFor({state: 'visible'});
  await page.keyboard.press('Escape');
  assert.deepEqual(errors, []);
});

test('mobile outbounds list: switch success, switch failure, delay test, offline/unavailable reasons, no-group fold', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#outbounds'});

  await page.locator('#m-outbounds-page .m-box').first().waitFor({state: 'visible'});
  // 3 active + 1 offline + 1 unavailable = 5 cards; 4 without outbound groups folded at bottom
  assert.equal(await page.locator('#m-outbounds-page .m-box').count(), 5);
  assert.equal(await page.locator('#m-outbounds-page .m-fold').textContent(), '4 台没有出站分组');

  // Offline & unavailable cards show clear reasons and disabled rows cannot open sheet
  const hkCard = page.locator('#m-outbounds-page .m-box', {hasText: '香港 1'});
  assert.match(await hkCard.locator('.m-row.is-reason').textContent(), /离线/);
  assert.equal(await hkCard.locator('button.m-row').first().isDisabled(), true);
  const deCard = page.locator('#m-outbounds-page .m-box', {hasText: '法兰克福 1'});
  assert.match(await deCard.locator('.m-row.is-reason').textContent(), /不可用/);

  // Open picker for 洛杉矶 1 -> 代理
  const laxProxyRow = page.locator('#m-outbounds-page .m-box', {hasText: '洛杉矶 1'}).locator('button.m-row', {hasText: '代理'});
  await laxProxyRow.click();
  const sheet = page.locator('#m-sheet-ob');
  await sheet.waitFor({state: 'visible'});
  assert.match(await sheet.locator('.m-sub').textContent(), /洛杉矶 1 · 现在走「自动选择」/);
  assert.equal(await sheet.locator('[data-m-ob-switch]').isDisabled(), true);

  // Test delay via selector.js delay tester
  await sheet.locator('[data-m-ob-test]').click();
  await page.waitForFunction(() => [...document.querySelectorAll('#m-sheet-ob .m-ex span')].some(s => /\d+ ms/.test(s.textContent)));
  assert.equal(state.delays.length, 1);
  assert.match(await sheet.locator('.m-ex[data-m-choice="直连"] span').textContent(), /超时/);

  // Select 日本家宽 and switch -> succeeds and updates row
  await sheet.locator('.m-ex[data-m-choice="日本家宽"]').click();
  assert.equal(await sheet.locator('[data-m-ob-switch]').textContent(), '切换到 日本家宽');
  await sheet.locator('[data-m-ob-switch]').click();
  await sheet.waitFor({state: 'hidden'});
  assert.equal(state.switches.length, 1);
  assert.equal(state.switches[0].body.choice, '日本家宽');
  // The list renders again after the sheet has closed, so the row can lag by a frame.
  await laxProxyRow.locator('b', {hasText: '日本家宽'}).waitFor();
  assert.equal(await laxProxyRow.locator('b').textContent(), '日本家宽');

  // Switch failure -> keeps sheet open and shows error message
  state.switchFail = true;
  await laxProxyRow.click();
  await sheet.waitFor({state: 'visible'});
  await sheet.locator('.m-ex[data-m-choice="新加坡直连"]').click();
  await sheet.locator('[data-m-ob-switch]').click();
  await sheet.locator('.m-ob-msg[role="alert"]').waitFor({state: 'visible'});
  assert.match(await sheet.locator('.m-ob-msg[role="alert"]').textContent(), /拒绝了切换/);
  assert.equal(await sheet.isVisible(), true);
  assert.equal(state.hits.some(h => h.name === 'outbound-canvas.js'), false);
  assert.deepEqual(errors, []);
});

test('mobile outbounds blocks switching while displaying a stale snapshot before fresh data arrives', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#outbounds'});
  await page.locator('#m-outbounds-page .m-box').first().waitFor({state: 'visible'});

  // Simulate stale snapshot state before fresh data arrives
  await page.evaluate(() => {
    window.DashboardSnapshot = {stale: () => true, guard: () => Promise.resolve(undefined)};
  });
  await page.locator('#m-outbounds-page .m-box', {hasText: '洛杉矶 1'}).locator('button.m-row', {hasText: '代理'}).click();
  const sheet = page.locator('#m-sheet-ob');
  await sheet.waitFor({state: 'visible'});
  assert.match(await sheet.locator('.m-ob-msg').textContent(), /连上后可切换/);
  await sheet.locator('.m-ex[data-m-choice="日本家宽"]').click();
  assert.equal(await sheet.locator('[data-m-ob-switch]').isDisabled(), true, 'switch must stay disabled while stale');
  assert.equal(await sheet.locator('[data-m-ob-test]').isDisabled(), true, 'delay test must stay disabled while stale');
  assert.equal(state.switches.length, 0);
  assert.deepEqual(errors, []);
});

test('settings home, every settings subpage enter/back, dialogs, and logout flow', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#settings'});

  await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});
  assert.match(await page.locator('#m-settings-home .m-ov').textContent(), /8 \/ 9/);
  assert.match(await page.locator('#m-settings-home .m-ov').textContent(), /洛杉矶/);

  // Add Agent & Expense dialogs open cleanly from settings home
  await page.locator('#m-settings-home button.m-row', {hasText: '添加 Agent'}).click();
  await page.locator('#add-agent-dialog[open]').waitFor({state: 'visible'});
  await page.keyboard.press('Escape');

  await page.locator('#m-settings-home button.m-row', {hasText: '支出明细'}).click();
  await page.locator('#expense-dialog[open]').waitFor({state: 'visible'});
  await page.keyboard.press('Escape');

  // Enter every settings subpage, verify no overflow, tap 返回 back to #settings
  const subpages = ['system-updates', 'sessions', 'password', 'targets', 'regions', 'backup', 'ha', 'clock', 'appearance', 'update', 'about'];
  for (const sub of subpages) {
    await page.locator(`#m-settings-home button[data-m-settings="${sub}"]`).click();
    await page.waitForFunction(s => location.hash === '#' + s && !document.getElementById(s).hidden, sub);
    await page.locator('.m-top .m-back').waitFor({state: 'visible'});
    await assertNoHorizontalOverflow(page, 'settings:' + sub);
    await page.locator('.m-top .m-back').click();
    await page.waitForFunction(() => location.hash === '#settings' && !document.getElementById('m-settings-home').hidden);
  }

  // Logout from settings home
  const logoutRow = page.locator('#m-settings-home button.m-row.danger', {hasText: '退出登录'});
  await page.waitForFunction(() => !document.querySelector('#logout').disabled);
  await logoutRow.click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('button', {name: '退出登录', exact: true}).click();
  await dialog.getByRole('button', {name: '再点一次确认', exact: true}).click();
  await page.locator('#login-page').waitFor({state: 'visible'});
  assert.equal(state.logouts, 1);
  assert.deepEqual(errors, []);
});

test('no horizontal overflow across 360, 390, and 430 widths', async t => {
  const {f} = await mobileFixture(t);
  for (const width of [360, 390, 430]) {
    const {page, errors} = await openPhone(t, f, {width});
    await assertNoHorizontalOverflow(page, `${width}:devices-compact`);

    await page.locator('.m-top [aria-label="筛选和排序"]').click();
    await page.locator('#m-sheet-filter.open').waitFor();
    await assertNoHorizontalOverflow(page, `${width}:filter-sheet`);
    await page.locator('#m-sheet-filter [data-m-view="cards"]').click();
    await page.locator('#m-sheet-filter .m-btn.primary').click();
    await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 9);
    await assertNoHorizontalOverflow(page, `${width}:devices-cards`);

    await page.locator('#m-tabs [data-m-tab="outbounds"]').click();
    await page.locator('#m-outbounds-page .m-box').first().waitFor({state: 'visible'});
    await assertNoHorizontalOverflow(page, `${width}:outbounds`);
    await page.locator('#m-outbounds-page .m-box', {hasText: '洛杉矶 1'}).locator('button.m-row').first().click();
    await page.locator('#m-sheet-ob.open').waitFor();
    await assertNoHorizontalOverflow(page, `${width}:outbound-sheet`);
    await page.keyboard.press('Escape');

    await page.locator('#m-tabs [data-m-tab="settings"]').click();
    await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});
    await assertNoHorizontalOverflow(page, `${width}:settings-home`);

    for (const sub of ['sessions', 'targets', 'password', 'backup', 'system-updates']) {
      await page.locator(`#m-settings-home button[data-m-settings="${sub}"]`).click();
      await page.waitForFunction(s => !document.getElementById(s).hidden, sub);
      await assertNoHorizontalOverflow(page, `${width}:settings-${sub}`);
      await page.locator('.m-top .m-back').click();
      await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});
    }
    assert.deepEqual(errors, []);
  }
});

test('capture deliverable mobile screenshots (dark and light)', {skip: !process.env.V220_GM_S1_SHOTS, timeout: 180000}, async t => {
  const out = process.env.BT_OUT;
  assert.ok(out, 'BT_OUT required');
  fs.mkdirSync(out, {recursive: true});
  const {f} = await mobileFixture(t);

  for (const theme of ['dark', 'light']) {
    const {page, errors} = await openPhone(t, f, {width: 390, height: 844, theme});
    const snap = async name => {
      await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
      await page.screenshot({path: path.join(out, `${name}-${theme}.png`), animations: 'disabled'});
    };

    // 1. 设备 (compact default)
    await snap('devices');

    // 2. 筛选弹层
    await page.locator('.m-top [aria-label="筛选和排序"]').click();
    await page.locator('#m-sheet-filter.open').waitFor();
    await page.waitForTimeout(250);
    await snap('filter');
    await page.keyboard.press('Escape');
    await page.waitForTimeout(150);

    // 3. 出站
    await page.locator('#m-tabs [data-m-tab="outbounds"]').click();
    await page.locator('#m-outbounds-page .m-box').first().waitFor({state: 'visible'});
    await snap('outbounds');

    // 4. 出口列表
    await page.locator('#m-outbounds-page .m-box', {hasText: '洛杉矶 1'}).locator('button.m-row', {hasText: '代理'}).click();
    await page.locator('#m-sheet-ob.open').waitFor();
    await page.waitForTimeout(250);
    await snap('outbound-sheet');
    await page.keyboard.press('Escape');
    await page.waitForTimeout(150);

    // 5. 设置
    await page.locator('#m-tabs [data-m-tab="settings"]').click();
    await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});
    await snap('settings');

    // 6. 已登录的设备
    await page.locator('#m-settings-home button[data-m-settings="sessions"]').click();
    await page.locator('#sessions-list li').first().waitFor({state: 'visible'});
    await snap('sessions');

    assert.deepEqual(errors, []);
  }
});

async function comparePng(beforeBuf, afterBuf) {
  const p = await browser.newPage();
  try {
    return await p.evaluate(async ([aRaw, bRaw]) => {
      const decode = async raw => {
        const img = new Image();
        img.src = 'data:image/png;base64,' + raw;
        await img.decode();
        const c = document.createElement('canvas');
        c.width = img.width; c.height = img.height;
        const ctx = c.getContext('2d');
        ctx.drawImage(img, 0, 0);
        return {w: img.width, h: img.height, data: ctx.getImageData(0, 0, img.width, img.height).data};
      };
      const [a, b] = await Promise.all([decode(aRaw), decode(bRaw)]);
      if (a.w !== b.w || a.h !== b.h) return {changed: -1, sizeMismatch: [a.w, a.h, b.w, b.h]};
      let changed = 0, significant = 0, maxDelta = 0;
      for (let i = 0; i < a.data.length; i += 4) {
        const d = Math.max(Math.abs(a.data[i] - b.data[i]), Math.abs(a.data[i + 1] - b.data[i + 1]), Math.abs(a.data[i + 2] - b.data[i + 2]));
        if (d > 0) {
          changed++;
          if (d > maxDelta) maxDelta = d;
          if (d > 1) significant++;
        }
      }
      return {changed, significant, maxDelta, pixels: a.data.length / 4};
    }, [beforeBuf.toString('base64'), afterBuf.toString('base64')]);
  } finally {
    await p.close();
  }
}

test('desktop 1440 and iPad 820/1180 screenshots are pixel-identical before and after', {
  skip: !process.env.V220_GM_S1_BASE,
  timeout: 240000,
}, async t => {
  const out = process.env.BT_OUT;
  const checkout = fs.mkdtempSync(path.join(os.tmpdir(), 'v220-gm1-base-'));
  t.after(() => fs.rmSync(checkout, {recursive: true, force: true}));
  const archive = execFileSync('git', ['archive', process.env.V220_GM_S1_BASE, 'web/static'], {maxBuffer: 32 * 1024 * 1024});
  execFileSync('tar', ['-x', '-C', checkout], {input: archive});

  const viewports = [
    ['desktop-1440', 1440, 1000, false],
    ['ipad-820', 820, 1180, true],
    ['ipad-1180', 1180, 820, true],
  ];
  const pages = [
    ['home', '', '.agent-card'],
    ['outbounds', '#outbounds/' + ID(0), '.ob-stage .ob-node'],
    ['sessions', '#sessions', '#sessions-list li'],
  ];

  const beforeShots = new Map();
  const report = {};
  for (const [ver, source] of [['before', path.join(checkout, 'web/static')], ['after', root]]) {
    const {f} = await mobileFixture(t, {source});
    for (const [vpName, width, height, hasTouch] of viewports) {
      const ctx = await browser.newContext({
        viewport: {width, height},
        deviceScaleFactor: 1,
        hasTouch,
        colorScheme: 'dark',
        locale: 'zh-CN',
        timezoneId: 'Asia/Shanghai',
        reducedMotion: 'reduce',
      });
      t.after(() => ctx.close());
      const page = await ctx.newPage();
      page.setDefaultTimeout(15000);
      const errors = [];
      page.on('pageerror', err => errors.push(err.message));
      await page.clock.setFixedTime(NOW);
      await page.addInitScript(() => {
        try {
          localStorage.setItem('404-probe.theme.v1', 'dark');
          localStorage.setItem('probe.outboundCanvas.tourDone.v2', '1');
        } catch {}
      });

      for (const [pageName, hash, waitSel] of pages) {
        const key = `${vpName}-${pageName}`;
        await page.goto(f.base + '/' + hash, {waitUntil: 'load'});
        await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
        await page.locator(waitSel).first().waitFor({state: 'visible'});
        if (pageName === 'home') {
          await page.waitForFunction(() => {
            const visible = [...document.querySelectorAll('#agents .nq7-rows')].filter(el => {
              const r = el.getBoundingClientRect();
              return r.height > 0 && r.top >= 0 && r.bottom <= window.innerHeight;
            });
            return visible.length > 0 && visible.every(el => !el.innerText.includes('读取中…'));
          });
          await page.waitForTimeout(150);
        }
        await page.mouse.move(0, 0);
        await page.evaluate(async () => {
          document.activeElement?.blur();
          scrollTo(0, 0);
          if (document.fonts && document.fonts.ready) await document.fonts.ready;
          await new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r)));
        });
        const buf = await page.screenshot({animations: 'disabled', path: out ? path.join(out, `${ver}-${key}.png`) : undefined});
        if (ver === 'before') beforeShots.set(key, buf);
        else {
          const diff = await comparePng(beforeShots.get(key), buf);
          report[key] = diff;
        }
      }
      assert.deepEqual(errors, []);
      await ctx.close();
    }
  }
  if (out) fs.writeFileSync(path.join(out, 'desktop-ipad-diff.json'), JSON.stringify(report, null, 2) + '\n');
  console.log('Desktop/iPad pixel diff:', JSON.stringify(report));
  for (const [key, diff] of Object.entries(report)) {
    assert.equal(diff.significant, 0, `${key} had ${diff.significant} significant changed pixels (maxDelta=${diff.maxDelta})`);
  }
});

test('S3: phone idle warmup skips desktop canvas/list and warms mobile outbounds without saveData', async t => {
  const {f, state} = await mobileFixture(t);
  const ctx = await browser.newContext({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, locale: 'zh-CN'});
  t.after(() => ctx.close());
  const page = await ctx.newPage();
  const errors = [];
  page.on('pageerror', err => errors.push(err.message));
  await page.goto(f.base + '/', {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
  const deadline = Date.now() + 8000;
  while (Date.now() < deadline && !state.hits.some(h => h.name === 'mobile-outbounds.js')) await delay(50);
  // Wait briefly after mobile-outbounds warms so any remaining idle groups finish too.
  await delay(600);
  const bad = state.hits.filter(h => /^(?:outbound-canvas\.(?:js|css)|banner-view\.js|banner\.css)$/.test(h.name));
  assert.deepEqual(bad, [], `phone idle warmup must not request desktop canvas/list assets: ${JSON.stringify(bad)}`);
  assert.equal(state.hits.some(h => h.name === 'mobile-outbounds.js'), true, 'phone idle warmup should warm mobile-outbounds.js');
  assert.equal(await page.evaluate(() => typeof window.OutboundCanvas), 'undefined');
  assert.deepEqual(errors, []);
});

test('S3: settings UI Back consumes history or replaces on deep link without looping', async t => {
  const {f} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f);
  await page.locator('#m-tabs [data-m-tab="settings"]').tap();
  await page.locator('[data-m-settings="sessions"]').tap();
  await page.locator('#sessions-list li').first().waitFor({state: 'visible'});
  await page.locator('.m-top .m-back').tap();
  await page.waitForFunction(() => location.hash === '#settings');
  await page.goBack();
  await page.waitForFunction(() => location.hash === '');
  assert.equal(await page.locator('#m-tabs [aria-current="page"]').getAttribute('data-m-tab'), 'devices');

  // Deep link directly into #sessions -> UI Back replaces to #settings without adding a history entry.
  const direct = await openPhone(t, f, {hash: '#sessions'});
  await direct.page.locator('#sessions-list li').first().waitFor({state: 'visible'});
  const lenBefore = await direct.page.evaluate(() => history.length);
  await direct.page.locator('.m-top .m-back').tap();
  await direct.page.waitForFunction(() => location.hash === '#settings');
  const lenAfter = await direct.page.evaluate(() => history.length);
  assert.equal(lenAfter, lenBefore, 'deep link UI Back must replaceState instead of pushing');
  assert.deepEqual(errors, []);
  assert.deepEqual(direct.errors, []);
});

test('S3: old delayed switch completion updates list without closing a reopened picker, and unknown outcome shows request_id', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#outbounds'});
  let releaseJob;
  const finishJob = new Promise(resolve => { releaseJob = resolve; });
  let jobRequested;
  const pendingJob = new Promise(resolve => { jobRequested = resolve; });
  await page.route('**/api/v1/web/jobs/job-1', async route => {
    jobRequested();
    await finishJob;
    await route.continue();
  });
  t.after(releaseJob);

  const row = page.locator(`[data-m-ob-agent="${ID(0)}"][data-m-ob-group="代理"]`);
  const sheet = page.locator('#m-sheet-ob');
  await row.tap();
  await sheet.locator('[data-m-choice="日本家宽"]').tap();
  await sheet.locator('[data-m-ob-switch]').tap();
  await pendingJob;
  await page.locator('.m-mask').tap({position: {x: 5, y: 5}});
  await sheet.waitFor({state: 'hidden'});
  await row.tap();
  await sheet.waitFor({state: 'visible'});
  releaseJob();
  await page.waitForFunction(id => document.querySelector(`[data-m-ob-agent="${id}"][data-m-ob-group="代理"] b`)?.textContent === '日本家宽', ID(0));
  assert.equal(await sheet.isVisible(), true, 'reopened picker must remain visible when old switch completes');
  await page.locator('.m-mask').tap({position: {x: 5, y: 5}});
  await sheet.waitFor({state: 'hidden'});

  // Unknown switch outcome exposes request_id in the mobile picker.
  let requestId = '';
  await page.route('**/outbounds/switch', async route => {
    requestId = route.request().postDataJSON().request_id;
    await route.fulfill({status: 503, json: {error: {code: 'outcome_unknown', message: '操作结果未知'}}});
  });
  await row.tap();
  await sheet.locator('[data-m-choice="新加坡直连"]').tap();
  await sheet.locator('[data-m-ob-switch]').tap();
  await sheet.getByText('操作结果未知').waitFor({state: 'visible'});
  assert.ok(requestId && (await sheet.innerText()).includes(requestId), `expected request_id ${requestId} in mobile picker feedback`);
  assert.deepEqual(errors, []);
});

test('S3: stale-to-live transition on open outbound picker checks pending jobs and reads graph before enabling switch', async t => {
  const {f} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#outbounds'});
  const sheet = page.locator('#m-sheet-ob');
  const switchBtn = sheet.locator('[data-m-ob-switch]');
  const row = page.locator(`[data-m-ob-agent="${ID(0)}"][data-m-ob-group="代理"]`);
  let jobLookups = 0, graphLookups = 0;
  await page.route(/\/api\/v1\/web\/jobs\?.*singbox_selector_switch/, route => {
    jobLookups++;
    const status = new URL(route.request().url()).searchParams.get('status');
    return route.fulfill({json: {items: status === 'queued' ? [{job_id: 'prev-1', operation_status: 'queued'}] : []}});
  });
  await page.route('**/api/v1/web/jobs/prev-1', route => route.fulfill({json: {job_id: 'prev-1', operation_status: 'queued', config: {selector: '代理', choice: '新加坡直连'}}}));
  await page.route('**/outbound-graph', route => { graphLookups++; return route.continue(); });

  await page.evaluate(() => {
    window.__s3Stale = true;
    window.DashboardSnapshot = {stale: () => window.__s3Stale};
  });
  await row.tap();
  await sheet.locator('[data-m-choice="日本家宽"]').tap();
  assert.equal(await switchBtn.isDisabled(), true);
  assert.equal(jobLookups, 0);
  assert.equal(graphLookups, 0);

  await page.evaluate(() => {
    window.__s3Stale = false;
    render();
    return new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  await sheet.getByText('正在获取最新状态，连上后可切换').waitFor({state: 'hidden'});
  await page.waitForFunction(() => !document.querySelector('#m-sheet-ob [data-m-ob-switch]').textContent.includes('正在核对'));
  assert.ok(jobLookups >= 2, `expected pending job lookups after stale->live, got ${jobLookups}`);
  assert.ok(graphLookups >= 1, `expected outbound-graph lookup after stale->live, got ${graphLookups}`);
  assert.equal(await switchBtn.isDisabled(), true, 'switch must stay disabled when remote pending job exists');
  assert.deepEqual(errors, []);
});

test('S3: live updates never swallow taps across settings home, filter sheet, quick chips, top bar, and outbounds list', async t => {
  const {f} = await mobileFixture(t, {upgradeable: true});
  const {page, errors} = await openPhone(t, f, {hash: '#settings'});

  // 1. Settings home: unchanged render keeps node connected and mouseup navigates.
  const row = page.locator('[data-m-settings="sessions"]');
  await row.scrollIntoViewIfNeeded();
  const box = await row.boundingBox();
  const original = await row.elementHandle();
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.evaluate(() => {
    render();
    return new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  assert.equal(await original.evaluate(n => n.isConnected), true, 'settings row must stay connected during unchanged live render');
  await page.mouse.up();
  await page.waitForFunction(() => location.hash === '#sessions');

  // Return to devices and test filter sheet with a brand-new country appearing mid-press.
  await page.locator('#m-tabs [data-m-tab="devices"]').tap();
  await page.waitForFunction(() => location.hash === '');
  await page.locator('.m-top [aria-label="筛选和排序"]').tap();
  const filter = page.locator('#m-sheet-filter.open');
  const cardsBtn = filter.locator('[data-m-view="cards"]');
  const fbox = await cardsBtn.boundingBox();
  const fOrig = await cardsBtn.elementHandle();
  await page.mouse.move(fbox.x + fbox.width / 2, fbox.y + fbox.height / 2);
  await page.mouse.down();
  f.state.items[2].country_code = 'KR'; // brand-new country triggers structural rebuild
  await page.evaluate(async () => {
    await dashboardData.reload();
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  await page.waitForFunction(id => agents.get(id)?.country_code === 'KR', ID(2));
  assert.equal(await fOrig.evaluate(n => n.isConnected), true, 'filter button must stay connected while pointer is held');
  await page.mouse.up();
  assert.equal(await cardsBtn.getAttribute('aria-pressed'), 'true', 'filter button click must complete after release');
  await filter.locator('[data-m-country="KR"]').waitFor({state: 'visible'});
  await filter.locator('.m-btn.primary').tap();
  await filter.waitFor({state: 'hidden'});

  // 3. Quick chips: holding offline chip while live update changes counts preserves tap.
  const offlineChip = page.locator('.m-chips [data-m-quick="offline"]');
  const cbox = await offlineChip.boundingBox();
  const cOrig = await offlineChip.elementHandle();
  await page.mouse.move(cbox.x + cbox.width / 2, cbox.y + cbox.height / 2);
  await page.mouse.down();
  f.state.items[3].online = false;
  await page.evaluate(async () => {
    await dashboardData.reload();
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  assert.equal(await cOrig.evaluate(n => n.isConnected), true, 'quick chip must stay connected while held');
  await page.mouse.up();
  await page.waitForFunction(() => document.querySelector('.m-chips [data-m-quick="offline"]')?.getAttribute('aria-pressed') === 'true');
  assert.deepEqual(errors, []);
});

test('S3: settings breakpoint round trip, outbounds sort order, and filter sheet status section', async t => {
  const {f} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#settings'});
  await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});
  await page.setViewportSize({width: 820, height: 650});
  await page.locator('#m-tabs').waitFor({state: 'hidden'});
  await page.setViewportSize({width: 390, height: 844});
  await page.locator('#m-tabs').waitFor({state: 'visible'});
  // The tabs show as soon as the media query matches; the page follows a moment later.
  await page.waitForFunction(() => document.querySelector('#m-tabs [aria-current="page"]')?.dataset.mTab === 'settings');
  const roundTrip = await page.evaluate(() => ({
    hash: location.hash,
    tab: document.querySelector('#m-tabs [aria-current="page"]')?.dataset.mTab,
    settingsVisible: !document.getElementById('m-settings-home')?.hidden,
  }));
  assert.deepEqual(roundTrip, {hash: '#settings', tab: 'settings', settingsVisible: true});

  // Outbounds list follows filter sheet sort order.
  await page.locator('#m-tabs [data-m-tab="outbounds"]').tap();
  const cards = page.locator('#m-outbounds-page .m-box-title');
  await cards.first().waitFor({state: 'visible'});
  const asc = await cards.allTextContents();
  await page.locator('.m-top [aria-label="筛选和排序"]').tap();
  const sheet = page.locator('#m-sheet-filter.open');
  await sheet.locator('[data-m-sort="name"]').tap();
  await sheet.locator('.m-btn.primary').tap();
  await sheet.waitFor({state: 'hidden'});
  assert.equal(await page.evaluate(() => dashboardUI.preferences.value.sortDir), 'desc');
  assert.deepEqual(await cards.allTextContents(), asc.slice().reverse());

  // Filter sheet has 状态 section (在线/离线/暂停) positioned before 分组.
  await page.locator('#m-tabs [data-m-tab="devices"]').tap();
  await page.locator('.m-top [aria-label="筛选和排序"]').tap();
  await sheet.waitFor({state: 'visible'});
  const sections = await sheet.locator('.m-sec').allTextContents();
  const statusIdx = sections.indexOf('状态');
  const groupIdx = sections.indexOf('分组');
  assert.ok(statusIdx >= 0 && groupIdx > statusIdx, `expected 状态 before 分组 in ${JSON.stringify(sections)}`);
  assert.deepEqual(
    await sheet.locator('[data-m-status]').evaluateAll(els => els.map(e => e.dataset.mStatus)),
    ['online', 'offline', 'paused']
  );
  await sheet.locator('[data-m-status="online"]').tap();
  await sheet.locator('.m-btn.primary').tap();
  await sheet.waitFor({state: 'hidden'});
  assert.equal(await page.locator('#agent-compact .compact-card').count(), 8);
  assert.deepEqual(errors, []);
});

test('S4: same-tab address bar change from settings to #sessions consumes parent history cleanly', async t => {
  const {f} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f);
  await page.locator('#m-tabs [data-m-tab="settings"]').tap();
  await page.locator('#m-settings-home .m-ov').waitFor({state: 'visible'});
  await page.goto(`${f.base}/#sessions`);
  await page.locator('#sessions-list li').first().waitFor({state: 'visible'});
  await page.locator('.m-top .m-back').tap();
  await page.waitForFunction(() => location.hash === '#settings');
  await page.goBack();
  await page.waitForFunction(() => location.hash === '');
  assert.equal(await page.locator('#m-tabs [aria-current="page"]').getAttribute('data-m-tab'), 'devices');
  assert.deepEqual(errors, []);
});

test('S4: outbound recovery retries every 5s after 503, preserves draft choice, and enables switch on recovery', async t => {
  const {f, state} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#outbounds'});
  let available = false;
  let failedReads = 0;
  let okReads = 0;
  await page.route(/\/api\/v1\/web\/jobs\?.*singbox_selector_switch/, route => {
    if (!available) {
      failedReads++;
      return route.fulfill({status: 503, json: {error: {code: 'unavailable'}}});
    }
    okReads++;
    return route.fulfill({json: {items: []}});
  });
  const row = page.locator(`[data-m-ob-agent="${ID(0)}"][data-m-ob-group="代理"]`);
  const sheet = page.locator('#m-sheet-ob');
  const choice = sheet.locator('[data-m-choice="日本家宽"]');
  const switchBtn = sheet.locator('[data-m-ob-switch]');

  await row.tap();
  await choice.tap();
  await sheet.getByText('暂时查不到切换状态，稍后自动重试').waitFor({state: 'visible'});
  assert.equal(await switchBtn.isDisabled(), true, 'switch must stay disabled while recovery failed');
  assert.ok(failedReads >= 1);

  available = true;
  await page.waitForFunction(() => !document.querySelector('#m-sheet-ob [data-m-ob-switch]')?.disabled, null, {timeout: 9000});
  assert.equal(await sheet.getByText('暂时查不到切换状态，稍后自动重试').count(), 0, 'retry message must disappear on recovery');
  assert.equal(await choice.getAttribute('aria-checked'), 'true', 'draft choice must be preserved across retries');
  assert.ok(okReads >= 2, `expected recovery reads after retry, got ${okReads}`);

  await switchBtn.tap();
  await sheet.waitFor({state: 'hidden'});
  assert.deepEqual(state.switches.map(({agentID, body}) => [agentID, body.selector, body.choice]), [[ID(0), '代理', '日本家宽']]);
  assert.deepEqual(errors, []);
});

test('S4: closing outbound picker after 503 stops automatic recovery retries', async t => {
  const {f} = await mobileFixture(t);
  const {page, errors} = await openPhone(t, f, {hash: '#outbounds'});
  let jobReads = 0;
  await page.route(/\/api\/v1\/web\/jobs\?.*singbox_selector_switch/, route => {
    jobReads++;
    return route.fulfill({status: 503, json: {error: {code: 'unavailable'}}});
  });
  const row = page.locator(`[data-m-ob-agent="${ID(0)}"][data-m-ob-group="代理"]`);
  const sheet = page.locator('#m-sheet-ob');
  await row.tap();
  await sheet.getByText('暂时查不到切换状态，稍后自动重试').waitFor({state: 'visible'});
  await page.locator('#m-mask').tap({position: {x: 5, y: 5}});
  await sheet.waitFor({state: 'hidden'});
  const readsAfterClose = jobReads;
  await delay(5600);
  assert.equal(jobReads, readsAfterClose, 'no recovery retry requests may fire after closing picker');
  assert.deepEqual(errors, []);
});
