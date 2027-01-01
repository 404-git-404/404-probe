'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const {setTimeout: delay} = require('node:timers/promises');
const fs = require('node:fs');
const path = require('node:path');
const {chromium} = require(process.env.M02_PLAYWRIGHT);
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');

const MINUTE = 60000, HOUR = 60 * MINUTE, DAY = 24 * HOUR;
const NOW = Date.UTC(2026, 11, 26, 15, 25, 15);
const windows = {'1h': HOUR, '24h': DAY, '7d': 7 * DAY, '30d': 30 * DAY};
const charts = ['main', 'loss', 'traffic'];
const chart = (page, name) => page.locator('.net-chart-' + name);
const control = (page, key, value) => page.locator(`[data-net-control="${key}"][data-net-value="${value}"]`);
const traffic = page => page.locator('.net-traffic-panel');
const cross = page => page.locator('.net-cross[visibility="visible"]');
const brush = page => page.locator('.net-brush[visibility="visible"]');
const screenshotDir = process.env.V210_CX_S2_SCREENS;
const index = fs.readFileSync(path.join(__dirname, '../web/static/index.html'));
const csp = "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";
let browser;
before(async () => {
  browser = await chromium.launch({headless: true, executablePath: process.env.M02_CHROMIUM});
});
after(async () => { await browser?.close(); });

function range(query) {
  const end = query.has('end') ? Number(query.get('end')) : NOW;
  const start = query.has('start') ? Number(query.get('start')) : end - windows[query.get('window')];
  const resolution = NOW - start <= DAY ? MINUTE : NOW - start <= 7 * DAY ? 5 * MINUTE : HOUR;
  const first = Math.floor(start / resolution) * resolution;
  const count = Math.ceil((end - first) / resolution);
  return {start, end, first, resolution, count};
}

const objects = [
  {slot: 'telecom', isp: '电信', region: '上海', host: 'telecom.example', port: 443},
  {slot: 'unicom', isp: '联通', region: '广州', host: 'unicom.example', port: 443},
  {slot: 'mobile', isp: '移动', region: '北京', host: 'mobile.example', port: 443},
].map(o => ({...o, slot_enabled: true, ipv4_tcp: true, ipv6_tcp: true, ipv4_icmp: true, ipv6_icmp: true}));
const names = ['合成节点 · 有监测目标', '合成容器 · 无监测目标', '合成节点 · 流量空白'];

function quality(i, at) {
  const wave = Math.sin(at / 1900000) + Math.cos(at / 870000);
  const hour = (at + 8 * HOUR) / HOUR % 24;
  const evening = Math.max(0, 1 - Math.abs(hour - 21) / 3);
  const p50 = 24 + i * 30 + wave * 3 + (50 + i * 10) * evening;
  const loss = Math.max(0, (wave + evening * 3 - 1) * 4);
  return {samples: 12, p50_ms: p50, p95_ms: p50 + 12, mean_ms: p50 + 4, jitter_ms: 4 + wave,
    packet_loss_percent: loss, loss_count: Math.round(loss / 5), loss_attempts: 20,
    completeness: 'complete', state: 'green', reason: 'normal'};
}

function trafficData(id, r) {
  const i = Number.parseInt(id, 16) - 1;
  const empty = i === 2;
  const points = Array.from({length: r.count}, (_, n) => {
    const ratio = n / r.count;
    if (empty || ratio > .46 && ratio < .52) return null;
    const dayPhase = (r.first + n * r.resolution) % DAY / DAY;
    const burst = Math.exp(-((dayPhase - .56) ** 2) / .017);
    const daily = 1 + Math.sin(n / 57) * .25;
    const rx = Math.round(daily * (220000 + 11500000 * burst) + 950000 * (1 + Math.cos(n * .31)));
    const tx = Math.round(130000 + burst * 2450000 + 310000 * (1 + Math.sin(n * .38)));
    const peakFactor = r.resolution > MINUTE ? 2 : 1;
    return [rx, tx, rx * peakFactor, tx * peakFactor];
  });
  function peak(index) {
    let highest = null;
    for (const [n, point] of points.entries()) {
      const at = r.first + n * r.resolution;
      if (point && at >= r.start && (!highest || point[index] > highest.rate)) {
        highest = {rate: point[index], at};
      }
    }
    return highest;
  }
  return {start: r.start, end: r.end, first: r.first, resolution_ms: r.resolution, points,
    rx_total: empty ? null : i === 1 ? 222e9 : r.end - r.start > DAY ? 8.24e12 : 482.36e9,
    tx_total: empty ? null : i === 1 ? 34e9 : r.end - r.start > DAY ? 912.16e9 : 57.92e9,
    rx_peak: peak(2), tx_peak: peak(3)};
}

async function harness(t, {width = 1440, theme = 'dark', skin = '', trafficResponse, lateResponses = false, now = NOW} = {}) {
  const midnight = Math.floor((now + 8 * HOUR) / DAY) * DAY - 8 * HOUR;
  const fixture = await start({n: names.length, async handle({url, res, json}) {
    const q = url.searchParams;
    const r = range(q);
    if (url.pathname === '/' || url.pathname === '/index.html') {
      res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': csp});
      res.end(index);
      return true;
    }
    if (url.pathname === '/skin.css') {
      res.writeHead(200, {'Content-Type': 'text/css'});
      res.end(skin);
      return true;
    }
    if (url.pathname === '/api/v1/web/network-quality/fleet') {
      const machines = names.map((name, i) => {
        const targets = i === 0 ? objects : [];
        return {agent_id: ID(i), name, server_local: i === 0, status: 'online', last_seen: now,
          slow_threshold_ms: 200, alerts_30d: 0, current_alerts: 0, objects: targets,
          lines: targets.map((o, j) => ({slot: o.slot, status: 'normal', stats: quality(j, now),
            latest_p50_ms: quality(j, now).p50_ms, evening_p50_ms: quality(j, now).p50_ms * 1.28, latest_bucket_at: now - MINUTE}))};
      });
      json({start: r.start, end: r.end, now, machines: machines.filter(m => !q.has('agent_id') || q.get('agent_id') === m.agent_id)});
      return true;
    }
    const match = /^\/api\/v1\/web\/agents\/([0-9a-f]{32})\/(traffic\/range|network-quality\/(?:range|heatmap|alerts))$/.exec(url.pathname);
    if (!match) return false;
    const [, id, suffix] = match;
    if (suffix === 'traffic/range') {
      const data = trafficData(id, r);
      const override = await trafficResponse?.({id, q, data});
      json(override?.body ?? data, override?.status ?? 200);
    } else if (suffix === 'network-quality/range') {
      const i = objects.findIndex(o => o.slot === q.get('slot'));
      const points = Array.from({length: r.count}, (_, n) => {
        const start = r.first + n * r.resolution;
        return {...quality(i, start), start, end: start + r.resolution};
      });
      json({start: r.start, end: r.end, resolution_ms: r.resolution, points, target_changes: [], gaps: []});
    } else if (suffix === 'network-quality/heatmap') {
      const days = Number(q.get('days'));
      json({days: Array.from({length: days}, (_, d) => {
        const day = midnight + (d + 1 - days) * DAY;
        return {date: new Date(day + 8 * HOUR).toISOString().slice(0, 10),
          hours: Array.from({length: 24}, (_, hour) => ({hour, start: day + hour * HOUR, ...quality(d, day + hour * HOUR)}))};
      })});
    } else {
      json([]);
    }
    return true;
  }});
  const context = await browser.newContext({viewport: {width, height: 960}, locale: 'zh-CN'});
  t.after(async () => { try { await context.close(); } finally { fixture.close(); } });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  t.after(() => assert.deepEqual(errors, []));
  await context.route('**/*', route => new URL(route.request().url()).origin === fixture.base ? route.continue() : route.abort());
  await page.addInitScript(({theme, lateResponses}) => {
    localStorage.setItem('404-probe.theme.v1', theme);
    let clockShift = 0;
    const realDateNow = Date.now.bind(Date);
    Date.now = () => realDateNow() + clockShift;
    window.__advanceClock = ms => { clockShift += ms; };
    window.trafficCalls = [];
    const fetchOriginal = window.fetch.bind(window);
    window.fetch = (url, options) => {
      if (!String(url).includes('/traffic/range?')) return fetchOriginal(url, options);
      const call = {url, aborted: false, completed: false};
      window.trafficCalls.push(call);
      options?.signal?.addEventListener('abort', () => { call.aborted = true; });
      // Simulate a transport that delivers a response despite cancellation.
      return fetchOriginal(url, lateResponses ? {...options, signal: undefined} : options).then(response => {
        call.completed = true;
        return response;
      });
    };
  }, {theme, lateResponses});
  await page.goto(fixture.base, {waitUntil: 'domcontentloaded'});
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && agents.size === 3);
  await page.locator(width <= 700 ? '#m-tabs [data-m-tab=network]' : '#dashboard-network').click();
  await page.locator('.net-fleet tbody tr').first().waitFor();
  return {page, fixture};
}

async function selectMachine(page, index) {
  const row = page.locator('.net-fleet tbody tr').filter({hasText: names[index]});
  if (await row.isVisible()) {
    await row.click();
  } else {
    const nav = page.locator(`#dashboard-network-machines [data-net-agent="${ID(index)}"]`);
    if (await page.locator('#m-tabs').isVisible()) {
      await page.locator('#m-tabs [data-m-tab=network]').click();
      await row.click();
    } else await nav.click();
  }
}

async function ready(page, label = '1 分钟') {
  await chart(page, 'main').locator('svg').waitFor();
  await chart(page, 'loss').locator('svg').waitFor();
  await chart(page, 'traffic').locator('svg').waitFor();
  await waitText(traffic(page).locator('.net-traffic-resolution'), '分辨率 ' + label);
}

async function waitText(locator, text) {
  await locator.filter({hasText: text}).waitFor();
}

async function alignment(page) {
  const geometry = await page.locator('.net-chart > svg').evaluateAll(svgs => svgs.map(svg => {
    const toScreen = svg.getScreenCTM();
    const base = svg.querySelector('.net-grid-base');
    const x = v => new DOMPoint(Number(v), 0).matrixTransform(toScreen).x;
    return [x(base.getAttribute('x1')), x(base.getAttribute('x2')),
      ...Array.from(svg.querySelectorAll('.net-grid-v'), tick => x(tick.getAttribute('x1')))];
  }));
  assert.equal(geometry.length, 3);
  for (const row of geometry.slice(1)) {
    assert.equal(row.length, geometry[0].length);
    for (const [i, x] of row.entries()) assert(Math.abs(x - geometry[0][i]) < .1, `plot x mismatch: ${JSON.stringify(geometry)}`);
  }
  const columns = await page.locator('.net-legend-rail, .net-traffic-stats').evaluateAll(nodes => nodes.map(node => {
    const rail = node.getBoundingClientRect(), plot = node.closest('.net-chart-body').querySelector('.net-charts-col').getBoundingClientRect();
    return {below: rail.top >= plot.bottom, width: rail.width};
  }));
  assert.equal(columns[0].below, columns[1].below);
  assert(Math.abs(columns[0].width - columns[1].width) < .1);
  const {clientWidth, scrollWidth} = await page.evaluate(() => {
    const {clientWidth, scrollWidth} = document.documentElement;
    return {clientWidth, scrollWidth};
  });
  assert(scrollWidth <= clientWidth, 'document has no horizontal overflow alongside the vertical scrollbar');
}

async function hover(page, name, fraction = .35) {
  const plot = chart(page, name);
  await plot.scrollIntoViewIfNeeded();
  const box = await plot.boundingBox();
  await plot.hover({position: {x: Math.round(50 + (box.width - 60) * fraction), y: 44}});
}

async function allCrosses(page) {
  assert.equal(await cross(page).count(), 3);
  const xs = await cross(page).evaluateAll(els => els.map(el => el.getAttribute('x1')));
  assert.equal(new Set(xs).size, 1, `crosshair x values ${xs}`);
  return xs[0];
}

async function startDrag(page, name) {
  const plot = chart(page, name);
  await plot.scrollIntoViewIfNeeded();
  const box = await plot.boundingBox();
  await page.mouse.move(box.x + 50 + (box.width - 60) * .18, box.y + 44);
  await page.mouse.down();
  await page.mouse.move(box.x + 50 + (box.width - 60) * .67, box.y + 48, {steps: 5});
}

async function screenshot(page, file) {
  if (!screenshotDir) return;
  fs.mkdirSync(screenshotDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  const viewport = page.viewportSize();
  const height = await page.evaluate(() => document.documentElement.scrollHeight);
  const grow = height > viewport.height;
  if (grow) await page.setViewportSize({width: viewport.width, height});
  try {
    await page.screenshot({path: path.join(screenshotDir, file + '.png'), animations: 'disabled'});
  } finally {
    if (grow) await page.setViewportSize(viewport);
  }
}

for (const [width, theme] of [[1440, 'dark'], [1440, 'light'], [900, 'dark'], [390, 'light']]) {
  test(`aligned plots and ${theme} traffic styles at ${width}px`, async t => {
    const {page} = await harness(t, {width, theme});
    await selectMachine(page, 0);
    await ready(page);
    await alignment(page);
    if (width === 1440) {
      const heights = await traffic(page).evaluate(panel => {
        const plot = panel.querySelector('.net-chart-traffic').getBoundingClientRect();
        const stats = panel.querySelector('.net-traffic-stats').getBoundingClientRect();
        const head = panel.querySelector('.net-traffic-head').getBoundingClientRect();
        const firstDt = panel.querySelector('.net-traffic-stats dt').getBoundingClientRect();
        return {plotH: plot.height, statsH: stats.height, headGap: firstDt.top - head.bottom};
      });
      assert(heights.statsH <= heights.plotH + 0.5, `right stats taller than chart: ${JSON.stringify(heights)}`);
      assert(heights.headGap >= 6, `right stats too close to header: ${JSON.stringify(heights)}`);
    }
    assert.equal(await traffic(page).locator('h3').textContent(), '网速 · MB/s');
    assert(await control(page, 'trafficMode', 'volume').isDisabled(), 'older Server falls back to speed');
    await waitText(traffic(page).locator('dl'), '482.36 GB');
    assert(await traffic(page).locator('.net-traffic-line').first().evaluate(el =>
      getComputedStyle(el).stroke === getComputedStyle(el).color &&
      getComputedStyle(el).getPropertyValue('--color-net-traffic-down').trim() === getComputedStyle(el).getPropertyValue('--color-chart-down').trim()));
    assert.equal(await chart(page, 'traffic').locator('.net-gap').count(), 1);
    for (const line of await chart(page, 'traffic').locator('.net-traffic-line').all()) {
      assert.equal((await line.getAttribute('d')).match(/M/g).length, 2, 'each series breaks at the missing interval');
    }
    await page.locator('.net-heat-cell').first().waitFor();
    await screenshot(page, `${theme}-${width}-24h`);
    if (width === 1440) {
      await control(page, 'window', '30d').click();
      await ready(page, '1 小时');
      await alignment(page);
      await page.locator('.net-heat-cell').first().waitFor();
      assert.equal(await traffic(page).locator('[title="最高的一分钟"]').count(), 2);
      await screenshot(page, `${theme}-${width}-30d`);
      if (theme === 'dark') {
        if (screenshotDir) {
          const height = await page.evaluate(() => document.documentElement.scrollHeight);
          await page.setViewportSize({width, height});
        }
        await hover(page, 'traffic');
        await waitText(page.locator('.net-traffic-tip'), '最高一分钟');
        await screenshot(page, 'dark-1440-30d-hover');
      }
    }
  });
}

test('all three plots drive hover, keyboard and range selection', async t => {
  const {page} = await harness(t);
  await selectMachine(page, 0);
  await ready(page);
  for (const name of charts) {
    await hover(page, name);
    const initial = await allCrosses(page);
    if (name === 'traffic') {
      const tip = page.locator('.net-traffic-tip');
      await waitText(tip, /↓ .*↑ /);
      assert.doesNotMatch(await tip.textContent(), /最高一分钟/);
    } else {
      await waitText(page.locator('.net-tooltip'), 'ms');
      assert.equal(await page.locator('.net-tooltip').evaluate(tip => tip.style.top), '10px');
    }
    await chart(page, name).focus();
    await page.keyboard.press('ArrowRight');
    const afterKey = await allCrosses(page);
    assert.notEqual(afterKey, initial);
    await page.keyboard.press('ArrowLeft');
    assert.equal(await allCrosses(page), initial);
    await page.keyboard.press('Escape');
    assert.equal(await cross(page).count(), 0);
    await startDrag(page, name);
    assert.equal(await brush(page).count(), 3);
    const selections = await brush(page).evaluateAll(els => els.map(el => el.getAttribute('x') + '/' + el.getAttribute('width')));
    assert.equal(new Set(selections).size, 1);
    await page.mouse.up();
    const reset = page.locator('[data-net-reset]');
    await reset.waitFor();
    await ready(page);
    assert(new URL(await page.evaluate(() => trafficCalls.at(-1).url), page.url()).searchParams.has('start'));
    await reset.click();
    await ready(page);
    assert.equal(await reset.count(), 0);
    assert.match(await page.evaluate(() => trafficCalls.at(-1).url), /window=24h$/);
  }
});

test('quality controls and target isolation leave the traffic series and request alone', async t => {
  const skin = ':root[data-theme=dark]{--color-chart-down:#117755;--color-chart-up:#8844bb}'+
    ':root:not([data-theme=dark]){--color-chart-down:#225577;--color-chart-up:#994477}';
  const {page, fixture} = await harness(t, {skin});
  await selectMachine(page, 0);
  await ready(page);
  const getPath = () => chart(page, 'traffic').locator('.net-traffic-line').first().getAttribute('d');
  const original = await getPath();
  await control(page, 'metric', 'p95_ms').click();
  await page.locator('[data-net-smooth]').check();
  const target = page.locator('[data-net-legend]').first();
  await target.hover();
  assert.equal(await getPath(), original);
  const stroke = side => chart(page, 'traffic').locator('.net-traffic-line.net-traffic-' + side)
    .evaluate(el => getComputedStyle(el).stroke);
  assert.equal(await stroke('down'), 'rgb(17, 119, 85)');
  assert.equal(await stroke('up'), 'rgb(136, 68, 187)');
  await page.evaluate(() => ProbeTheme.set('light'));
  await ready(page);
  assert.equal(await stroke('down'), 'rgb(34, 85, 119)');
  assert.equal(await stroke('up'), 'rgb(153, 68, 119)');
  await target.click();
  assert.equal(await target.getAttribute('aria-pressed'), 'false');
  await control(page, 'protocol', 'icmp').click();
  await ready(page);
  await control(page, 'family', 'ipv6').click();
  await ready(page);
  assert.equal(await getPath(), original);
  const reads = fixture.requests.filter(r => r.path.endsWith('/traffic/range'));
  assert.equal(reads.length, 1);
  assert.equal(reads[0].query, '?window=24h');
});

test('traffic loads independently, fails, retries and handles no samples', async t => {
  let release;
  const first = new Promise(resolve => { release = resolve; });
  let attempts = 0;
  const {page} = await harness(t, {trafficResponse: async ({id}) => {
    if (id === ID(0) && attempts++ === 0) return first;
  }});
  await selectMachine(page, 0);
  await waitText(traffic(page), '正在读取流量…');
  await chart(page, 'main').locator('svg').waitFor();
  await page.locator('.net-heat-cell').first().waitFor();
  await page.locator('.net-alerts').waitFor();
  const upperPlot = await chart(page, 'main').locator('svg').elementHandle();
  release({status: 503, body: {error: {code: 'unavailable'}}});
  await waitText(traffic(page), '流量读取失败');
  await traffic(page).getByRole('button', {name: '重试'}).click();
  await ready(page);
  assert(await upperPlot.evaluate(el => el.isConnected), 'traffic retry leaves the upper chart mounted');
  await selectMachine(page, 2);
  await waitText(traffic(page), '这段时间没有流量数据');
  await chart(page, 'traffic').waitFor({state: 'hidden'});
});

test('late results are ignored on machine, range and page changes', async t => {
  const release = new Map();
  const {page} = await harness(t, {lateResponses: true, trafficResponse: ({id, q, data}) => {
    const key = id + '/' + q.get('window');
    if ((id === ID(0) && q.get('window') === '24h') || q.get('window') === '7d' || q.get('window') === '1h') {
      return new Promise(resolve => release.set(key, () => resolve({body: {...data, rx_total: 999e9}})));
    }
  }});
  async function waitCall(index) {
    await page.waitForFunction(index => trafficCalls.length > index, index);
  }
  async function ignored(index, name) {
    await page.waitForFunction(index => trafficCalls[index].aborted, index);
    for (let i = 0; !release.has(name) && i < 80; i++) await delay(25);
    assert(release.has(name), 'old request reached the server');
    release.get(name)();
    await page.waitForFunction(index => trafficCalls[index].completed, index);
    await page.evaluate(() => new Promise(requestAnimationFrame));
    if (await traffic(page).count()) assert.doesNotMatch(await traffic(page).textContent(), /999 GB/);
  }
  await selectMachine(page, 0);
  await waitText(traffic(page), '正在读取流量…');
  await chart(page, 'main').locator('svg').waitFor();
  await waitCall(0);
  await selectMachine(page, 1);
  await waitText(traffic(page), '222 GB');
  await ignored(0, ID(0) + '/24h');
  await control(page, 'window', '7d').click();
  await waitCall(2);
  await control(page, 'window', '30d').click();
  await waitText(traffic(page).locator('.net-traffic-resolution'), '分辨率 1 小时');
  await ignored(2, ID(1) + '/7d');
  await control(page, 'window', '1h').click();
  await waitCall(4);
  await page.locator('#dashboard-network').click();
  await page.locator('.net-fleet tbody tr').first().waitFor();
  await ignored(4, ID(1) + '/1h');
  assert.equal(await traffic(page).count(), 0);
});

test('traffic can be hovered, zoomed and reset without monitoring targets', async t => {
  const {page} = await harness(t);
  await selectMachine(page, 1);
  await waitText(page.locator('#network-placeholder'), '还没有监测目标');
  assert.equal(await page.locator('.net-charts').count(), 0);
  await chart(page, 'traffic').locator('svg').waitFor();
  await hover(page, 'traffic');
  assert.equal(await cross(page).count(), 1);
  await page.locator('.net-traffic-tip').waitFor();
  await startDrag(page, 'traffic');
  assert.equal(await brush(page).count(), 1);
  await page.mouse.up();
  const reset = traffic(page).locator('[data-net-reset]');
  await reset.waitFor();
  await chart(page, 'traffic').locator('svg').waitFor();
  await reset.click();
  await chart(page, 'traffic').locator('svg').waitFor();
  assert.equal(await reset.count(), 0);
});

test('traffic refreshes on range actions and after one minute on relative windows without flashing', async t => {
  let callIndex = 0;
  let pending = null;
  let nextOverride = null;
  const holdNext = (override) => {
    let release;
    const promise = new Promise(resolve => { release = resolve; });
    nextOverride = {promise, override};
    return () => release(override);
  };
  const {page} = await harness(t, {trafficResponse: async ({data}) => {
    callIndex++;
    if (nextOverride) {
      const current = nextOverride;
      nextOverride = null;
      pending = current;
      const result = await current.promise;
      pending = null;
      return typeof result === 'function' ? result(data) : result;
    }
    return {body: data};
  }});
  const waitCalls = count => page.waitForFunction(n => trafficCalls.length === n, count);
  await selectMachine(page, 0);
  await ready(page);
  await waitCalls(1);
  await waitText(traffic(page).locator('dl'), '482.36 GB');

  // Within 1 minute on relative 24h window: switching protocol does not re-read traffic.
  await control(page, 'protocol', 'icmp').click();
  await ready(page);
  assert.equal(await page.evaluate(() => trafficCalls.length), 1);

  // After 1 minute on relative 24h window: switching family re-reads silently without flashing loading text.
  await page.evaluate(() => window.__advanceClock(61000));
  const releaseStale = holdNext(data => ({body: {...data, rx_total: 610e9}}));
  await control(page, 'family', 'ipv6').click();
  await waitCalls(2);
  await chart(page, 'main').locator('svg').waitFor();
  assert.doesNotMatch(await traffic(page).textContent(), /正在读取流量/);
  await waitText(traffic(page).locator('dl'), '482.36 GB');
  releaseStale();
  await waitText(traffic(page).locator('dl'), '610 GB');

  // Re-clicking the active 24h button within 1 minute MUST still re-read silently.
  const releaseWindow = holdNext(data => ({body: {...data, rx_total: 720e9}}));
  await control(page, 'window', '24h').click();
  await waitCalls(3);
  await chart(page, 'main').locator('svg').waitFor();
  assert.doesNotMatch(await traffic(page).textContent(), /正在读取流量/);
  await waitText(traffic(page).locator('dl'), '610 GB');
  releaseWindow();
  await waitText(traffic(page).locator('dl'), '720 GB');

  // Silent re-read failure clears the stale chart/unit and shows failure + retry.
  const releaseFail = holdNext({status: 503, body: {error: {code: 'unavailable'}}});
  await control(page, 'window', '24h').click();
  await waitCalls(4);
  assert.doesNotMatch(await traffic(page).textContent(), /正在读取流量/);
  releaseFail();
  await waitText(traffic(page), '流量读取失败');
  assert.equal(await traffic(page).locator('h3').textContent(), '流量');
  await chart(page, 'traffic').waitFor({state: 'hidden'});
  await traffic(page).getByRole('button', {name: '重试'}).click();
  await waitCalls(5);
  await ready(page);

  // Applying a fixed custom range re-reads; switching protocol after > 1 minute does NOT re-read;
  // clicking Apply again on the same custom range DOES re-read silently.
  await control(page, 'window', 'custom').click();
  const apply = page.locator('.net-custom button[type="submit"]');
  await apply.click();
  await waitCalls(6);
  await ready(page, '5 分钟');
  await page.evaluate(() => window.__advanceClock(120000));
  await control(page, 'protocol', 'tcp').click();
  await ready(page, '5 分钟');
  assert.equal(await page.evaluate(() => trafficCalls.length), 6);
  const releaseApply = holdNext(data => ({body: {...data, rx_total: 800e9}}));
  await apply.click();
  await waitCalls(7);
  await chart(page, 'main').locator('svg').waitFor();
  assert.doesNotMatch(await traffic(page).textContent(), /正在读取流量/);
  releaseApply();
  await waitText(traffic(page).locator('dl'), '800 GB');

  // Zooming and resetting both re-read and show loading on range change.
  const releaseZoom = holdNext(data => ({body: {...data, rx_total: 333e9}}));
  await startDrag(page, 'main');
  await page.mouse.up();
  await waitCalls(8);
  await waitText(traffic(page), '正在读取流量…');
  releaseZoom();
  await waitText(traffic(page).locator('dl'), '333 GB');
  const releaseReset = holdNext(data => ({body: {...data, rx_total: 444e9}}));
  await page.locator('[data-net-reset]').click();
  await waitCalls(9);
  await waitText(traffic(page), '正在读取流量…');
  releaseReset();
  await waitText(traffic(page).locator('dl'), '444 GB');
});

test('alignment holds across all resolutions, zoom, custom range, sidebar toggle and window resize', async t => {
  const {page} = await harness(t, {width: 1440, theme: 'dark'});
  await selectMachine(page, 0);
  await ready(page, '1 分钟');
  await alignment(page);

  await control(page, 'window', '7d').click();
  await ready(page, '5 分钟');
  await alignment(page);

  await control(page, 'window', '30d').click();
  await ready(page, '1 小时');
  await alignment(page);

  // Zoomed range alignment
  await startDrag(page, 'main');
  await page.mouse.up();
  await page.locator('[data-net-reset]').waitFor();
  await chart(page, 'main').locator('svg').waitFor();
  await chart(page, 'loss').locator('svg').waitFor();
  await chart(page, 'traffic').locator('svg').waitFor();
  await alignment(page);

  // Custom range alignment
  await control(page, 'window', 'custom').click();
  await page.locator('.net-custom button[type="submit"]').click();
  await chart(page, 'main').locator('svg').waitFor();
  await chart(page, 'loss').locator('svg').waitFor();
  await chart(page, 'traffic').locator('svg').waitFor();
  await alignment(page);

  // Sidebar collapse and expand
  const collapseBtn = page.locator('#panel-collapse');
  if (await collapseBtn.isVisible()) {
    await collapseBtn.click();
    await page.waitForTimeout(150);
    await alignment(page);
    await collapseBtn.click();
    await page.waitForTimeout(150);
    await alignment(page);
  }

  // Window resize across narrow and wide breakpoints
  for (const w of [1120, 860, 1440]) {
    await page.setViewportSize({width: w, height: 960});
    await page.waitForTimeout(150);
    await alignment(page);
  }
});

test('freshly installed and paused/offline machines render partial traffic safely', async t => {
  const {page} = await harness(t, {trafficResponse: ({id, data}) => {
    if (id === ID(1)) {
      // Newly installed: only last 3 minutes have samples.
      const points = data.points.map((p, i) => i >= data.points.length - 3 ? [120000, 40000, 120000, 40000] : null);
      return {body: {...data, points, rx_total: 14400000, tx_total: 4800000, rx_peak: {rate: 120000, at: data.end - MINUTE}, tx_peak: {rate: 40000, at: data.end - MINUTE}}};
    }
    if (id === ID(0)) {
      // Paused/offline for the trailing third of the window.
      const cut = Math.floor(data.points.length * 0.65);
      const points = data.points.map((p, i) => i >= cut ? null : p);
      return {body: {...data, points}};
    }
    return {body: data};
  }});
  await selectMachine(page, 0);
  await ready(page);
  assert(await chart(page, 'traffic').locator('.net-gap').count() >= 1);
  await selectMachine(page, 1);
  await chart(page, 'traffic').locator('svg').waitFor();
  await waitText(traffic(page).locator('dl'), '14.4 MB');
  assert.equal(await chart(page, 'traffic').locator('.net-gap').count(), 1);
});

// Traffic below the latency panel, choices pinned while scrolling, and one scale for every device.
const scaled = (factor, tx = factor) => ({data}) => ({body: {...data,
  points: data.points.map(p => p && [p[0] * factor, p[1] * tx, p[2] * factor, p[3] * tx].map(Math.round))}});
const panels = page => page.locator('#network-placeholder > .net-panel, #network-placeholder > .net-empty')
  .evaluateAll(nodes => nodes.map(n => ['net-charts', 'net-traffic-panel', 'net-heat-panel', 'net-alerts', 'net-empty'].find(c => n.classList.contains(c))));
const ticks = page => chart(page, 'traffic').locator('.net-y-tick').allTextContents();
const note = page => page.locator('.net-traffic-over');
const overLines = page => chart(page, 'traffic').locator('.net-over');
const controls = page => page.locator('.net-controls');
const scaleIs = async (page, value) => assert.equal(await control(page, 'trafficScale', value).getAttribute('aria-pressed'), 'true');

test('traffic sits below the latency and loss panel and above the heatmap', async t => {
  const {page} = await harness(t);
  await selectMachine(page, 0);
  await ready(page);
  await page.locator('.net-heat-cell').first().waitFor();
  assert.deepEqual(await panels(page), ['net-charts', 'net-traffic-panel', 'net-heat-panel', 'net-alerts']);
  await selectMachine(page, 1);
  await waitText(page.locator('.net-empty'), '还没有监测目标');
  await chart(page, 'traffic').locator('svg').waitFor();
  assert.deepEqual(await panels(page), ['net-empty', 'net-traffic-panel', 'net-alerts']);
});

test('the choices stay at the top of a device page while it scrolls, and nothing focused hides under them', async t => {
  const {page} = await harness(t);
  assert.equal(await controls(page).evaluate(el => getComputedStyle(el).position), 'static', 'the overview is unchanged');
  await selectMachine(page, 0);
  await ready(page);
  await page.locator('.net-heat-cell').first().waitFor();
  await page.setViewportSize({width: 1440, height: 520});
  await page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight));
  const pinned = () => controls(page).evaluate(el => {
    const r = el.getBoundingClientRect(), button = el.querySelector('[data-net-value="7d"]').getBoundingClientRect();
    const hit = document.elementFromPoint(button.x + button.width / 2, button.y + button.height / 2);
    return {top: Math.round(r.top), bottom: r.bottom, clickable: hit?.dataset.netValue === '7d',
      // Nothing below shows through the row.
      opaque: getComputedStyle(el).backgroundColor !== 'rgba(0, 0, 0, 0)'};
  });
  const before = await pinned();
  assert.deepEqual({...before, bottom: 0}, {top: 0, bottom: 0, clickable: true, opaque: true});

  // Walk back up with the keyboard: what has focus is never behind the row.
  await page.locator('.net-alert-filter').focus();
  let checked = 0;
  for (let i = 0; i < 14; i++) {
    await page.keyboard.press('Shift+Tab');
    const state = await page.evaluate(() => {
      const el = document.activeElement, bar = document.querySelector('.net-controls');
      if (!el.closest('#network-placeholder > .net-panel')) return null;
      const r = el.getBoundingClientRect();
      return {name: el.className || el.tagName, top: r.top, bar: bar.getBoundingClientRect().bottom};
    });
    if (!state) continue;
    checked++;
    assert(state.top >= state.bar - .5, `hidden under the row: ${JSON.stringify(state)}`);
  }
  assert(checked >= 4, `only ${checked} controls below the row were reached`);

  // Reading the same device again does not throw the reader back to the top.
  await page.evaluate(() => scrollTo(0, 420));
  const at = await page.evaluate(() => scrollY);
  await control(page, 'window', '7d').click();
  await ready(page, '5 分钟');
  assert.equal(await page.evaluate(() => scrollY), at);
  assert.equal((await pinned()).top, 0);
  assert.equal(await page.locator('.net-hold').count(), 0);
  await control(page, 'metric', 'p95_ms').click();
  assert.equal(await page.evaluate(() => scrollY), at);

  // The custom form scrolls away as before.
  await control(page, 'window', 'custom').click();
  assert.equal(await page.locator('.net-custom').evaluate(el => getComputedStyle(el).position), 'static');
  await page.setViewportSize({width: 390, height: 640});
  assert.equal(await controls(page).evaluate(el => getComputedStyle(el).position), 'static', 'phones are unchanged');
});

test('every device shares one scale, kept across reloads; a bad stored value gives the default', async t => {
  const {page} = await harness(t, {trafficResponse: args => args.id === ID(1) ? scaled(.01)(args) : scaled(.5)(args)});
  await selectMachine(page, 0);
  await ready(page);
  await scaleIs(page, '10');
  assert.deepEqual(await ticks(page), ['0', '2', '4', '6', '8', '10']);
  await selectMachine(page, 1);
  await waitText(page.locator('.net-empty'), '还没有监测目标');
  await chart(page, 'traffic').locator('svg').waitFor();
  assert.deepEqual(await ticks(page), ['0', '2', '4', '6', '8', '10'], 'a hundred times less traffic, the same scale');
  assert.equal(await traffic(page).locator('h3').textContent(), '网速 · MB/s');
  await control(page, 'trafficScale', '1').click();
  assert.deepEqual(await ticks(page), ['0', '0.2', '0.4', '0.6', '0.8', '1']);
  await control(page, 'trafficScale', '100').click();
  assert.deepEqual(await ticks(page), ['0', '20', '40', '60', '80', '100']);
  await control(page, 'trafficScale', 'auto').click();
  assert.equal(await traffic(page).locator('h3').textContent(), '网速 · KB/s', 'automatic picks its own unit');
  const reopen = async () => {
    await page.reload({waitUntil: 'domcontentloaded'});
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && agents.size === 3);
    await page.locator('#dashboard-network').click();
    await page.locator('.net-fleet tbody tr').first().waitFor();
    await selectMachine(page, 0);
    await ready(page);
  };
  await reopen();
  await scaleIs(page, 'auto');
  await control(page, 'trafficScale', '100').click();
  await reopen();
  await scaleIs(page, '100');
  await page.evaluate(() => localStorage.setItem('404-probe.traffic-scale.v1', '1000'));
  await reopen();
  await scaleIs(page, '10');
});

test('traffic over a fixed scale runs along the top, marked and named', async t => {
  let make = scaled(1);
  const {page} = await harness(t, {trafficResponse: args => make(args)});
  await selectMachine(page, 0);
  await ready(page);
  const top = () => chart(page, 'traffic').evaluate(box => {
    const svg = box.querySelector('svg'), grid = [...svg.querySelectorAll('.net-grid, .net-grid-base')].map(l => Number(l.getAttribute('y1')));
    const ys = [...svg.querySelectorAll('.net-traffic-line')].flatMap(p => [...p.getAttribute('d').matchAll(/[ML][\d.]+ ([\d.]+)/g)].map(m => Number(m[1])));
    return {edge: Math.min(...grid), highest: Math.min(...ys), marks: [...svg.querySelectorAll('.net-over')].map(l => Number(l.getAttribute('y1')))};
  });
  await note(page).waitFor();
  assert.equal(await note(page).textContent(), '有超出刻度的时段');
  const over = await top();
  assert.equal(over.highest, over.edge, 'the line reaches the top and goes no further');
  assert(over.marks.length > 0 && over.marks.every(y => y === over.edge));
  assert.notEqual(await overLines(page).first().evaluate(el => getComputedStyle(el).stroke), 'none');
  // Totals and peaks stay exact.
  assert(!(await traffic(page).locator('dl .net-traffic-down').textContent()).startsWith('10 MB/s'));
  await control(page, 'trafficScale', '100').click();
  assert(await note(page).isHidden());
  assert.equal(await overLines(page).count(), 0);
  await control(page, 'trafficScale', 'auto').click();
  assert(await note(page).isHidden());
  await control(page, 'trafficScale', '10').click();
  await note(page).waitFor();

  const again = async factory => {
    make = factory;
    await control(page, 'window', '7d').click();
    await ready(page, '5 分钟');
    await control(page, 'window', '24h').click();
    await ready(page);
  };
  // Upload alone counts.
  await again(scaled(.1, 8));
  await note(page).waitFor();
  assert(await overLines(page).count() > 0);
  // Exactly the top is not over it.
  await again(({data}) => ({body: {...data, points: data.points.map(p => p && [1e7, 1e7, 1e7, 1e7])}}));
  assert(await note(page).isHidden());
  assert.equal(await overLines(page).count(), 0);
});

test('changing the scale draws only the traffic chart again: no request, same zoom', async t => {
  const {page, fixture} = await harness(t);
  await selectMachine(page, 0);
  await ready(page);
  await page.locator('.net-heat-cell').first().waitFor();
  await startDrag(page, 'traffic');
  await page.mouse.up();
  await page.locator('[data-net-reset]').waitFor();
  await ready(page);
  await page.locator('.net-heat-cell').first().waitFor();
  const times = () => chart(page, 'traffic').locator('svg text:not(.net-y-tick)').allTextContents();
  const zoomed = await times();
  const upper = await chart(page, 'main').locator('svg').elementHandle();
  const requests = fixture.requests.length;
  for (const value of ['1', '100', 'auto', '10']) {
    await control(page, 'trafficScale', value).click();
    await scaleIs(page, value);
    assert.deepEqual(await times(), zoomed);
  }
  await delay(200);
  assert.equal(fixture.requests.length, requests);
  assert.equal(await page.locator('[data-net-reset]').count(), 1);
  assert(await upper.evaluate(el => el.isConnected), 'the latency chart was left alone');
});

test('at 390px the scale choices and the note wrap without overflowing', async t => {
  const {page} = await harness(t, {width: 390});
  await selectMachine(page, 0);
  await ready(page);
  await note(page).waitFor();
  const layout = await traffic(page).evaluate(panel => {
    const box = panel.getBoundingClientRect();
    return {overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
      outside: [...panel.querySelectorAll('.net-traffic-head *')].filter(el => {
        const r = el.getBoundingClientRect();
        return r.width && (r.left < box.left - .5 || r.right > box.right + .5);
      }).length};
  });
  assert.deepEqual(layout, {overflow: 0, outside: 0});
});
