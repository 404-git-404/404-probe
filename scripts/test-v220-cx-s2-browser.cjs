'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {after, before, test} = require('node:test');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

const primary = '默认出口';
const secondary = '视频';
const shared = '直连 · 一条很长的出口名称用于验证抽屉截短显示';
const west = '香港中转';
const east = '东京中转';
const child = '自动选择';
const auto = '新加坡自动 1';
const tourKey = 'probe.outboundCanvas.tourDone.v2';
const layoutKey = 'probe.outboundCanvas.layout.' + ID(0);
const stage = p => p.locator('.ob-stage');
const node = (p, name) => stage(p).locator(`[data-node-name="${name}"]`);
const head = (p, name) => node(p, name).locator('.ob-node-head');
const port = (p, name) => node(p, name).locator('.ob-out-port');
const drawer = p => p.locator('.ob-exit-drawer');
const list = p => p.locator('.ob-exit-list');
const row = (p, name) => list(p).locator(`[data-exit-name="${name}"]`);
const toggle = p => drawer(p).locator('.ob-exit-toggle');
const zoomLabel = p => p.locator('.ob-zoom-label');
const ghosts = p => p.locator('.ob-pointer-ghost,.ob-drop-outline,.ob-edge-drag');
const scrollTop = p => list(p).evaluate(el => el.scrollTop);
const scrollTo = (p, y) => list(p).evaluate((el, y) => { el.scrollTop = y; }, y);
const refresh = p => p.evaluate(() => window.canvasFixture.refresh());
const frame = p => p.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function graphFor(extraCount) {
  const extras = Array.from({length: extraCount}, (_, index) => '备用出口 ' + (index + 1));
  return {
    configured: true, available: true, status: 'connected', stale: false, graph_state: 'ok',
    order_source: 'config', updated_at: Date.now(),
    graph: {nodes: [
      {name: primary, type: 'selector', current: shared, choices: [shared, west, east, child, ...extras]},
      {name: secondary, type: 'selector', current: shared, choices: [shared, east]},
      {name: child, type: 'urltest', current: auto, choices: [auto]},
      ...[shared, west, east, auto, ...extras].map((name, i) => ({name, type: 'vless', delay_ms: 2 + i * 24})),
    ]},
  };
}

async function scenario(t, {width = 820, height = 1180, theme = 'dark', hasTouch = true, saved = [], extraCount = 32} = {}) {
  const graph = graphFor(extraCount);
  const jobs = [];
  const f = await open(browser, {width, height, theme, hasTouch, n: 2, handle({req, url, body, json}) {
    if (url.pathname.endsWith('/outbound-graph')) { json(graph); return true; }
    if (url.pathname.endsWith('/outbound-traffic')) {
      json({state: 'ok', edges: [{from: primary, to: shared, up_bps: 120000, down_bps: 240000}]});
      return true;
    }
    if (req.method === 'POST' && url.pathname.endsWith('/outbounds/switch')) {
      jobs.push({group: body.selector, name: body.choice});
      json({job_id: String(jobs.length)}, 201);
      return true;
    }
    const result = url.pathname.match(/\/web\/jobs\/(\d+)$/);
    if (!result) return false;
    const job = jobs[Number(result[1]) - 1];
    graph.graph.nodes.find(item => item.name === job.group).current = job.name;
    json({operation_status: 'success', result: {success: true, measurement: {selector_switch: {current: job.name}}}});
    return true;
  }});
  t.after(async () => {
    try { assert.deepEqual(f.errors, []); }
    finally { await f.close(); }
  });
  const {page, context} = f;
  page.setDefaultTimeout(6000);
  await page.addInitScript(({tourKey, layoutKey, saved}) => {
    localStorage.setItem(tourKey, '1');
    if (saved.length && !localStorage.getItem(layoutKey)) localStorage.setItem(layoutKey, JSON.stringify({v: 3, positions: saved}));
    let canvas;
    Object.defineProperty(window, 'OutboundCanvas', {
      get: () => canvas,
      set(api) {
        const create = api.create;
        api.create = options => (window.canvasFixture = create(options));
        canvas = api;
      },
    });
  }, {tourKey, layoutKey, saved});
  await page.goto(f.f.base + '/#outbounds/' + ID(0), {waitUntil: 'domcontentloaded'});
  await page.reload({waitUntil: 'domcontentloaded'});
  await node(page, primary).waitFor();
  await frame(page);
  const session = await context.newCDPSession(page);
  const touch = async (type, ...points) => session.send('Input.dispatchTouchEvent', {
    type: 'touch' + type,
    touchPoints: points.map(({x, y, id = 1}) => ({x, y, id})),
  });
  return {page, jobs, graph, touch, session};
}

async function point(locator, fx = .5, fy = .5) {
  const r = await locator.boundingBox();
  assert.ok(r, 'expected a visible element');
  return {x: r.x + r.width * fx, y: r.y + r.height * fy};
}

function offset(p, x, y, id = p.id) {
  return {x: p.x + x, y: p.y + y, id};
}

async function move(touch, a, b, steps = 8) {
  for (let i = 1; i <= steps; i++) await touch('Move', offset(a, (b.x - a.x) * i / steps, (b.y - a.y) * i / steps));
}

async function dragFromDrawer(p, touch, name, target) {
  const source = await point(row(p, name), .15);
  const left = offset(source, -35, 0);
  await touch('Start', source);
  await move(touch, source, left, 4);
  await move(touch, left, target);
}

async function tap(touch, p) {
  await touch('Start', p);
  await touch('End');
}

async function view(p) {
  return stage(p).locator('.ob-world').evaluate(el => {
    const m = new DOMMatrix(getComputedStyle(el).transform);
    return {zoom: m.a, x: m.e, y: m.f};
  });
}

const localPos = n => n.evaluate(el => [el.offsetLeft, el.offsetTop]);
const closeTo = (actual, expected, tolerance = .05) =>
  assert.ok(Math.abs(actual - expected) <= tolerance, `${actual} did not match ${expected} ± ${tolerance}`);

async function waitCurrent(page, group, name) {
  await page.waitForFunction(({group, name}) => Array.from(document.querySelectorAll('.ob-node')).some(
    el => el.dataset.nodeName === group && el.querySelector('.ob-selector-current-val')?.textContent === name
  ), {group, name});
}

async function clean(page) {
  await frame(page);
  assert.equal(await ghosts(page).count(), 0);
  assert.equal(await page.locator('.is-drop-hover,.is-drop-target,.is-drag-dimmed,.is-dragging-exit,.is-panning,.ob-node.is-dragging').count(), 0);
}

async function screenshot(page, name) {
  if (!process.env.BT_OUT) return;
  const dir = path.join(process.env.BT_OUT, 'v220-cx-s2-screens');
  fs.mkdirSync(dir, {recursive: true});
  await frame(page);
  await page.screenshot({path: path.join(dir, name + '.png')});
}

test('touch drawer native scroll, left drag, empty placement and confirmed switching', {timeout: 35000}, async t => {
  const {page, touch, jobs} = await scenario(t);
  const start = await point(list(page), .55, .75);
  await touch('Start', start);
  await move(touch, start, offset(start, 0, -225));
  await touch('End');
  await page.waitForFunction(() => document.querySelector('.ob-exit-list').scrollTop > 60);
  await clean(page);
  assert.deepEqual(jobs, []);

  await list(page).evaluate(async el => {
    let prior = el.scrollTop, steadyFrames = 0;
    while (steadyFrames < 8) {
      await new Promise(requestAnimationFrame);
      steadyFrames = el.scrollTop === prior ? steadyFrames + 1 : 0;
      prior = el.scrollTop;
    }
  });
  await scrollTo(page, 0);
  const empty = await point(stage(page), .62, .56);
  const source = await point(row(page, west), .15);
  const left = offset(source, -35, 0);
  await touch('Start', source);
  await move(touch, source, left, 4);
  const beforeVertical = await scrollTop(page);
  await move(touch, left, empty);
  const ghost = page.locator('.ob-pointer-exit');
  const ghostBox = await ghost.boundingBox();
  assert.ok(ghostBox.y + ghostBox.height + 10 <= empty.y, JSON.stringify(ghostBox));
  assert.ok(await page.locator('.ob-drop-outline').isVisible());
  assert.equal(await scrollTop(page), beforeVertical);
  await screenshot(page, '820-dark-drag');
  await touch('End');
  await node(page, west).waitFor();
  assert.ok(await row(page, west).locator('.ob-exit-on-canvas').isVisible());
  assert.deepEqual(jobs, []);
  await clean(page);

  await dragFromDrawer(page, touch, east, await point(head(page, primary), .25));
  assert.ok(await node(page, primary).evaluate(el => el.classList.contains('is-drop-hover')));
  await touch('End');
  await waitCurrent(page, primary, east);
  assert.deepEqual(jobs, [{group: primary, name: east}]);
  await clean(page);

  await dragFromDrawer(page, touch, east, await point(stage(page), .62, .56));
  await touch('End');
  assert.ok(await node(page, east).evaluate(el => el.getAnimations().some(a => a.effect.getTiming().iterations === 2)));
  assert.equal(jobs.length, 1);
  await clean(page);
});

test('touch wire port edge, 24px snap, sub-group, node move and tap help', {timeout: 35000}, async t => {
  const {page, touch, jobs} = await scenario(t, {width: 1180, height: 820});
  assert.ok((await view(page)).zoom > 0 && (await view(page)).zoom <= 1);
  const line = stage(page).locator(`.ob-edge-hit[data-from="${primary}"][data-to="${shared}"]`);
  const edgePoint = await line.evaluate(el => {
    const p = el.getPointAtLength(el.getTotalLength() / 2).matrixTransform(el.getScreenCTM());
    return {x: p.x, y: p.y};
  });
  await tap(touch, edgePoint);
  await stage(page).locator('.ob-edge-tip').waitFor();
  const empty = await point(stage(page), .47, .63);
  await tap(touch, empty);
  assert.equal(await stage(page).locator('.ob-edge-tip').isVisible(), false);

  await dragFromDrawer(page, touch, west, empty);
  await touch('End');
  const outlet = await node(page, west).boundingBox();
  const lower = {x: outlet.x + outlet.width / 2, y: outlet.y + outlet.height + 70};
  await dragFromDrawer(page, touch, east, lower);
  await touch('End');
  const other = await node(page, east).boundingBox();
  const gap = other.y - outlet.y - outlet.height;
  assert.ok(gap > 8 && gap < 46, `unexpected spacing between the two snap targets: ${gap}`);
  const portCenter = await point(port(page, primary));
  const start = offset(portCenter, 20, 19);
  assert.equal(await page.evaluate(({x, y}) => document.elementFromPoint(x, y)?.matches('.ob-out-port'), start), true);
  const visual = await port(page, primary).evaluate(el => [
    el.getBoundingClientRect().width, el.getBoundingClientRect().height, getComputedStyle(el, '::before').width,
  ]);
  assert.deepEqual(visual, [44, 44, '22px']);

  const target = {x: outlet.x + outlet.width / 2, y: outlet.y - 24};
  await touch('Start', start);
  assert.ok(await stage(page).locator('.ob-edge-drag').count(), 'the corner must start a wire drag');
  const closer = {x: lower.x, y: other.y - gap / 2 - 3};
  await move(touch, start, closer);
  await frame(page);
  assert.deepEqual(await page.locator('.is-drop-hover').evaluateAll(els => els.map(el => el.dataset.nodeName)), [west]);
  await move(touch, closer, offset(target, 0, -2));
  await frame(page);
  assert.equal(await page.locator('.is-drop-hover').count(), 0);
  await touch('End');
  assert.deepEqual(jobs, []);
  await clean(page);

  await touch('Start', start);
  assert.ok(await stage(page).locator('.ob-edge-drag').count(), 'a second drag must also start at the corner');
  await move(touch, start, {...target, y: Math.ceil(target.y)});
  await frame(page);
  assert.equal(await node(page, west).evaluate(el => el.classList.contains('is-drop-hover')), true);
  await touch('End');
  await waitCurrent(page, primary, west);
  assert.deepEqual(jobs, [{group: primary, name: west}]);
  await clean(page);

  const oldPosition = await localPos(node(page, secondary));
  const secondHead = await point(head(page, secondary), .23);
  await touch('Start', secondHead);
  await move(touch, secondHead, await point(stage(page), .25, .72));
  await touch('End');
  assert.notDeepEqual(await localPos(node(page, secondary)), oldPosition);
  assert.equal(jobs.length, 1);

  await tap(touch, await point(node(page, primary).locator('.ob-drawer-toggle')));
  const sub = node(page, primary).locator(`[data-sub-choice="${child}"]`);
  await sub.waitFor();
  assert.ok((await sub.boundingBox()).height >= 44);
  const subStart = await point(sub, .25);
  await touch('Start', subStart);
  await move(touch, subStart, await point(stage(page), .48, .49));
  assert.ok(await page.locator('.ob-pointer-sub').isVisible());
  assert.ok(await page.locator('.ob-drop-outline').isVisible());
  await touch('End');
  await waitCurrent(page, primary, child);
  await node(page, child).waitFor();
  assert.deepEqual(jobs, [{group: primary, name: west}, {group: primary, name: child}]);
  await clean(page);
});

test('pinch midpoint, continuous scale, limits and single-finger recovery', {timeout: 35000}, async t => {
  const {page, touch, jobs} = await scenario(t, {width: 1366, height: 1024});
  await tap(touch, await point(head(page, primary), .24));
  const selection = await drawer(page).locator('.ob-exit-title').textContent();
  assert.match(selection, /默认出口 可以连/);
  const center = await point(stage(page), .5, .55);
  const rect = await stage(page).boundingBox();
  const initial=await view(page);
  const a = offset(center, -55, 0, 1), b = offset(center, 55, 0, 2);
  await touch('Start', a, b);
  await touch('Move', offset(a, -10, 31), offset(b, 26, 31));
  const pinched = await view(page);
  closeTo(pinched.zoom, initial.zoom * 146 / 110, .00001);
  closeTo((center.x - rect.x - 1 - initial.x) * pinched.zoom / initial.zoom + pinched.x, center.x + 8 - rect.x - 1);
  closeTo((center.y - rect.y - 1 - initial.y) * pinched.zoom / initial.zoom + pinched.y, center.y + 31 - rect.y - 1);
  assert.equal(await page.evaluate(() => visualViewport.scale), 1);
  await touch('Move', offset(center, -180, 0, 1), offset(center, 180, 0, 2));
  assert.equal((await view(page)).zoom, 2);
  await touch('Move', offset(center, -12, 0, 1), offset(center, 12, 0, 2));
  const minimum = await view(page);
  assert.equal(minimum.zoom, .5);
  await touch('End', offset(center, -12, 0, 1));
  await touch('Move', offset(center, -105, 80, 1));
  assert.deepEqual(await view(page), minimum);
  await touch('End');
  assert.deepEqual(jobs, []);
  assert.equal(await drawer(page).locator('.ob-exit-title').textContent(), selection);
  await clean(page);

  const pan = await point(stage(page), .66, .65);
  await touch('Start', pan);
  await move(touch, pan, offset(pan, -54, -46));
  await touch('End');
  assert.notDeepEqual(await view(page), minimum);
  assert.deepEqual(jobs, []);
  await zoomLabel(page).click();
  assert.ok((await view(page)).zoom > 0 && (await view(page)).zoom <= 1);
});

test('second finger aborts a pending switch and cancellation clears the gesture', {timeout: 35000}, async t => {
  const {page, touch, jobs} = await scenario(t,{width:1194,height:715});
  const box = await point(head(page, primary), .25);
  const second = await point(stage(page), .64, .45);
  await dragFromDrawer(page, touch, west, box);
  assert.ok(await page.locator('.ob-pointer-exit').isVisible());
  await touch('Start', {...box, id: 1}, {...second, id: 2});
  await clean(page);
  const before = await view(page);
  await touch('Move', offset(box, 0, 0, 1), offset(second, 45, 0, 2));
  assert.ok((await view(page)).zoom > before.zoom);
  await touch('End');
  assert.deepEqual(jobs, []);

  await page.getByRole('button',{name:'重置布局'}).click();
  await dragFromDrawer(page, touch, west, await point(stage(page), .63, .63));
  await touch('End');
  await node(page, west).waitFor();
  const source = await point(port(page, primary));
  const to = await point(head(page, west), .5);
  await touch('Start', source);
  await move(touch, source, to);
  await node(page, west).and(page.locator('.is-drop-hover')).waitFor();
  await touch('Cancel');
  await clean(page);
  assert.deepEqual(jobs, []);

  const target = await point(head(page, primary), .25);
  await dragFromDrawer(page, touch, east, target);
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await touch('End');
  await clean(page);
  assert.deepEqual(jobs, []);
  await waitCurrent(page, primary, shared);
});

test('pen uses the direct drag path and touches outside the stage leave page gestures alone', {timeout: 25000}, async t => {
  const {page, touch, session, jobs} = await scenario(t, {width: 744, height: 1133});
  const src = await point(row(page, west), .15), left = offset(src, -35, 0);
  const dest = await point(stage(page), .64, .58);
  const pen = (type, point, buttons) => session.send('Input.dispatchMouseEvent', {
    type, x: point.x, y: point.y, pointerType: 'pen', button: type === 'mouseMoved' ? 'none' : 'left',
    buttons, clickCount: type === 'mouseMoved' ? 0 : 1,
  });
  await pen('mousePressed', src, 1);
  await pen('mouseMoved', left, 1);
  await pen('mouseMoved', dest, 1);
  assert.ok(await page.locator('.ob-pointer-exit').isVisible());
  await pen('mouseReleased', dest, 0);
  await node(page, west).waitFor();
  await clean(page);
  assert.deepEqual(jobs, []);

  const before = await view(page);
  const a = {...await point(list(page), .5, .3), id: 1}, b = offset(a, 0, 50, 2);
  await page.evaluate(() => {
    window.outsideTouchMoves = [];
    window.addEventListener('touchmove', e => window.outsideTouchMoves.push(e.defaultPrevented), {passive: true});
  });
  await touch('Start', a, b);
  await touch('Move', offset(a, 0, -36), offset(b, 0, 36));
  await touch('End');
  assert.deepEqual(await view(page), before);
  assert.equal(await page.evaluate(() => window.outsideTouchMoves.length > 0 && window.outsideTouchMoves.every(prevented => !prevented)), true);
  assert.deepEqual(jobs, []);
  await clean(page);
});

test('fit on open and reset, refresh, rotation and drawer preference', {timeout: 35000}, async t => {
  const {page, touch, jobs, graph} = await scenario(t, {width: 744, height: 1133, saved: [[shared, 390, 80]]});
  const fit = await view(page);
  assert.ok(fit.zoom > 0 && fit.zoom < 1, JSON.stringify(fit));
  const viewport = await stage(page).boundingBox();
  const group = await head(page, primary).boundingBox();
  closeTo(group.x - viewport.x, 14, 2);
  closeTo(group.y - viewport.y, 14, 2);
  await zoomLabel(page).click();
  const p = await point(stage(page), .66, .6);
  await touch('Start', p);
  await move(touch, p, offset(p, -54, -40));
  await touch('End');
  const manual = await view(page);
  graph.graph.nodes.find(n => n.name === shared).delay_ms = 70;
  await refresh(page);
  assert.deepEqual(await view(page), manual);
  assert.equal(await toggle(page).getAttribute('aria-expanded'), 'true');
  await toggle(page).click();
  await page.reload({waitUntil: 'domcontentloaded'});
  await node(page, primary).waitFor();
  assert.equal(await toggle(page).getAttribute('aria-expanded'), 'false');
  await toggle(page).click();

  await tap(touch, await point(head(page, primary), .22));
  const selected = await drawer(page).locator('.ob-exit-title').textContent();
  assert.match(selected, /默认出口 可以连/);
  await scrollTo(page, 95);
  const oldScroll = await scrollTop(page);
  const saved = await localPos(node(page, shared));
  await dragFromDrawer(page, touch, '备用出口 5', await point(stage(page), .64, .5));
  assert.ok(await page.locator('.ob-pointer-exit').isVisible());
  await page.setViewportSize({width: 1180, height: 820});
  await clean(page);
  await touch('End');
  assert.deepEqual(await localPos(node(page, shared)), saved);
  assert.equal(await node(page, '备用出口 5').count(), 0);
  assert.equal(await drawer(page).locator('.ob-exit-title').textContent(), selected);
  assert.equal(await scrollTop(page), oldScroll);
  assert.deepEqual(jobs, []);
  await page.getByRole('button', {name: '重置布局'}).click();
  assert.ok((await view(page)).zoom > 0 && (await view(page)).zoom <= 1);
  assert.notDeepEqual(await localPos(node(page, shared)), saved);
  await page.setViewportSize({width: 744, height: 1133});
  await page.getByRole('button', {name: '重置布局'}).click();
  assert.ok((await view(page)).zoom > 0 && (await view(page)).zoom < 1);
});

for (const [width, height, theme, hasTouch] of [
  [820, 1180, 'dark', true], [820, 1180, 'light', true],
  [1180, 820, 'dark', true], [1180, 820, 'light', true], [1440, 920, 'dark', false],
]) {
  test(`drawer label and layout at ${width}×${height} ${theme}`, {timeout: 25000}, async t => {
    const {page, jobs, touch} = await scenario(t, {width, height, theme, hasTouch});
    const canvas = await stage(page).boundingBox(), panel = await drawer(page).boundingBox();
    assert.equal(panel.y, canvas.y);
    assert.equal(panel.height, canvas.height);
    assert.ok(panel.x >= canvas.x + canvas.width);
    assert.equal(await toggle(page).getAttribute('aria-expanded'), 'true');
    assert.equal(await page.evaluate(() => document.documentElement.dataset.theme), theme);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    const badge = row(page, shared).locator('.ob-exit-on-canvas');
    const name = row(page, shared).locator('.ob-exit-name');
    const nameBounds = await name.boundingBox(), badgeBounds = await badge.boundingBox();
    assert.ok(nameBounds.x + nameBounds.width <= badgeBounds.x);
    assert.equal(await badge.textContent(), '在画布');
    assert.equal(await row(page, shared).evaluate(el => getComputedStyle(el).opacity), '1');
    assert.match(await row(page, shared).locator('.ob-exit-sub').textContent(), /2 ms · 默认出口、视频/);
    assert.equal(await row(page, west).locator('.ob-exit-on-canvas').isVisible(), false);
    if (hasTouch) {
      assert.ok(panel.width >= 130 && panel.width <= 224);
      assert.equal(await page.locator('.tablet-sidebar').isVisible(), true);
      assert.equal(await page.locator('.ob-aside').isVisible(), false);
      assert.equal(await page.locator('.ob-nav-group').isVisible(), false);
      assert.equal(await drawer(page).locator('select').evaluate(el => getComputedStyle(el).fontSize), '16px');
      assert.equal(await page.locator('.ob-toolbar button:visible').evaluateAll(nodes => nodes.every(el => el.offsetHeight >= 44)), true);
      assert.equal(await name.evaluate(el => el.scrollWidth > el.clientWidth), true);
      if (width === 820 && theme === 'light') {
        // Keep the native pointer sequence while testing click events that lack input metadata.
        await page.evaluate(() => {
          const pointerType = Object.getOwnPropertyDescriptor(PointerEvent.prototype, 'pointerType').get;
          Object.defineProperty(PointerEvent.prototype, 'pointerType', {
            get() { return this.type === 'click' ? '' : pointerType.call(this); },
          });
          Object.defineProperty(MouseEvent.prototype, 'sourceCapabilities', {get() { return null; }});
        });
      }
      await tap(touch, await point(name));
      assert.equal(await page.locator('.ob-name-tip').textContent(), shared);
      assert.ok(await page.locator('.ob-name-tip').isVisible());
      await tap(touch, await point(stage(page), .6, .6));
      assert.equal(await page.locator('.ob-name-tip').isVisible(), false);
    }
    await screenshot(page, `${width}-${theme}`);
    await head(page, primary).click({position: {x: 26, y: 16}});
    assert.ok(await row(page, shared).evaluate(el => el.classList.contains('is-current')));
    assert.ok(await badge.isVisible());
    await toggle(page).click();
    assert.equal(await badge.isVisible(), false);
    assert.equal(await row(page, shared).evaluate(el => getComputedStyle(el).opacity), '1');
    assert.deepEqual(jobs, []);
  });
}
