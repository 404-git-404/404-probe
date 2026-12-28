'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

const tourKey = 'probe.outboundCanvas.tourDone.v2';
const layoutKey = 'probe.outboundCanvas.layout.' + ID(0);
const screenshots = process.env.BT_OUT && path.join(process.env.BT_OUT, 'v210-cx-s1-screens');
const stage = page => page.locator('.ob-stage');
const drawer = page => page.locator('.ob-exit-drawer');
const row = (page, name) => drawer(page).locator('[data-exit-name="' + name + '"]');
const list = page => drawer(page).locator('.ob-exit-list');
const node = (page, name) => stage(page).locator('[data-node-name="' + name + '"]');
const head = (page, name) => node(page, name).locator('.ob-node-head');
const wire = (page, name) => node(page, name).locator('.ob-out-port');
const sub = (page, group, choice) => node(page, group).locator('[data-sub-choice="' + choice + '"]');
const caption = (page, name) => node(page, name).locator('.ob-selector-current-val');
const preview = page => page.locator('.ob-drop-outline');
const canvasExits = page => stage(page).locator('.ob-node:has(.ob-exit-number)').evaluateAll(els => els.map(el => el.dataset.nodeName));
const drawerNames = page => list(page).locator('[data-exit-name]').evaluateAll(els => els.map(el => el.dataset.exitName));
const refresh = page => page.evaluate(() => window.canvasFixture.refresh());

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function makeGraph(extraCount = 0) {
  const extra = Array.from({length: extraCount}, (_, index) => 'edge-' + String(index).padStart(3, '0'));
  const exits = [
    ['West', 210], ['East', 35], ['Shared', 150], ['Idle', null],
    ['Offline', 0], ['Auto-1', 47], ['Auto-2', 126], ['Child-only', 72], ['Deep-only', 75],
    ...extra.map((name, index) => [name, 50 + index]),
  ];
  return {
    configured: true, available: true, status: 'connected', stale: false,
    graph_state: 'ok', order_source: 'config', updated_at: Date.now(),
    graph: {nodes: [
      {name: 'Primary', type: 'selector', current: 'Shared', choices: ['West', 'East', 'Shared', 'Idle', 'Offline', 'Child', ...extra]},
      {name: 'Secondary', type: 'selector', current: 'Shared', choices: ['Shared', 'Auto']},
      {name: 'Monitor', type: 'selector', current: 'Auto', choices: ['Auto']},
      {name: 'Auto', type: 'urltest', current: 'Auto-1', choices: ['Auto-1', 'Auto-2']},
      {name: 'Child', type: 'selector', current: 'Child-only', choices: ['Child-only', 'Shared', 'Deep']},
      {name: 'Deep', type: 'selector', current: 'Deep-only', choices: ['Deep-only']},
      ...exits.map(([name, ms]) => ({name, type: 'vless', ...(ms === null ? {} : {delay_ms: ms})})),
    ]},
  };
}

async function scenario(t, {width = 1440, theme = 'dark', graph = makeGraph(), legacy = null} = {}) {
  const jobs = [];
  let responseMode = 'success';
  let hold = false;
  const fixture = await open(browser, {n: 2, width, height: 920, theme, handle({req, url, body, json}) {
    if (url.pathname.endsWith('/outbound-graph')) { json(graph); return true; }
    if (url.pathname.endsWith('/outbound-traffic')) { json({state: 'ok', edges: []}); return true; }
    if (req.method === 'POST' && url.pathname.endsWith('/outbounds/switch')) {
      jobs.push({group: body.selector, name: body.choice, mode: responseMode});
      json({job_id: String(jobs.length)}, 201);
      return true;
    }
    const jobID = url.pathname.match(/\/web\/jobs\/(\d+)$/)?.[1];
    if (jobID) {
      const job = jobs[Number(jobID) - 1];
      if (hold) json({operation_status: 'pending'});
      else if (job.mode === 'failed') json({operation_status: 'failed', result: {success: false, error_category: 'switch_failed'}});
      else if (job.mode === 'unknown') json({error: {code: 'outcome_unknown', message: '没有确认成功，请刷新看一下'}}, 502);
      else {
        graph.graph.nodes.find(item => item.name === job.group).current = job.name;
        json({operation_status: 'success', result: {success: true, measurement: {selector_switch: {current: job.name}}}});
      }
      return true;
    }
    return false;
  }});
  t.after(async () => {
    try { assert.deepEqual(fixture.errors, []); }
    finally { await fixture.close(); }
  });
  const {page} = fixture;
  page.setDefaultTimeout(7000);
  await page.evaluate(({tourKey, layoutKey, legacy}) => {
    localStorage.setItem(tourKey, '1');
    if (legacy) localStorage.setItem(layoutKey, JSON.stringify(legacy));
  }, {tourKey, layoutKey, legacy});
  await page.addInitScript(() => {
    let canvasAPI;
    window.canvasTestSession = true;
    Object.defineProperty(window, 'OutboundCanvas', {
      get: () => canvasAPI,
      set(api) {
        const create = api.create;
        api.create = options => {
          window.canvasFixture = create({
            ...options,
            csrf: () => window.canvasTestSession ? options.csrf() : '',
          });
          return window.canvasFixture;
        };
        canvasAPI = api;
      },
    });
  });
  await page.goto(fixture.f.base + '/#outbounds/' + ID(0));
  await page.reload({waitUntil: 'domcontentloaded'});
  await node(page, 'Primary').waitFor({state: 'visible'});
  return {
    page, graph, jobs,
    select(group, name) { graph.graph.nodes.find(item => item.name === group).current = name; },
    switchMode(mode) { responseMode = mode; },
    hold(value) { hold = value; },
  };
}

async function point(locator, x = .5, y = .5) {
  await locator.scrollIntoViewIfNeeded();
  const bounds = await locator.boundingBox();
  assert.ok(bounds, 'drag source and target must have a bounding box');
  return {x: bounds.x + bounds.width * x, y: bounds.y + bounds.height * y};
}

async function begin(page, source, end, x = .5, y = .5) {
  const start = await point(source, x, y);
  await page.mouse.move(start.x, start.y);
  await page.mouse.down();
  await page.mouse.move(end.x, end.y, {steps: 9});
}

async function pull(page, name, x = .78, y = .7) {
  await begin(page, row(page, name), await point(stage(page), x, y), .12);
  await page.mouse.up();
  await node(page, name).waitFor({state: 'visible'});
}

async function dragSub(page, group, choice, x = .5, y = .55) {
  const toggle = node(page, group).locator('.ob-drawer-toggle');
  if (await toggle.getAttribute('aria-expanded') === 'false') await toggle.click();
  await begin(page, sub(page, group, choice), await point(stage(page), x, y), .3);
  await page.mouse.up();
  await page.waitForFunction(({group, choice}) => [...document.querySelectorAll('.ob-node')]
    .find(el => el.dataset.nodeName === group)?.querySelector('.ob-selector-current-val').textContent === choice, {group, choice});
}

async function rect(locator) {
  return locator.evaluate(el => ({x: parseFloat(el.style.left), y: parseFloat(el.style.top),
    w: parseFloat(el.style.width), h: el.offsetHeight}));
}

function clearance(a, b) {
  return Math.max(b.x - a.x - a.w, a.x - b.x - b.w, b.y - a.y - a.h, a.y - b.y - b.h);
}

async function switched(page, group, name) {
  await page.waitForFunction(({group, name}) => [...document.querySelectorAll('.ob-node')]
    .find(el => el.dataset.nodeName === group)?.querySelector('.ob-selector-current-val').textContent === name, {group, name});
}

async function screenshot(page, name) {
  if (!screenshots) return;
  fs.mkdirSync(screenshots, {recursive: true});
  await page.evaluate(async () => { await document.fonts.ready; await new Promise(resolve => requestAnimationFrame(resolve)); });
  await page.screenshot({path: path.join(screenshots, name + '.png'), fullPage: name === 'dark-900'});
}

test('drawer membership, child deduplication and flash, shared current exits and urltest refresh', {timeout: 35000}, async t => {
  const {page, jobs, select} = await scenario(t);
  const initial = ['West', 'East', 'Shared', 'Idle', 'Offline', 'Auto-1', 'Auto-2'];
  assert.deepEqual(await canvasExits(page), ['Shared', 'Auto-1']);
  assert.deepEqual(await drawerNames(page), initial);
  assert.equal(await drawer(page).locator('h3').textContent(), '最终出口 7');
  assert.equal(await row(page, 'Shared').locator('.ob-exit-owners').textContent(), ' · Primary、Secondary');
  await pull(page, 'Idle');
  assert.equal(jobs.length, 0);
  assert.equal(await row(page, 'Idle').locator('.ob-exit-owners').textContent(), ' · 已拉出');
  const idlePosition = await rect(node(page, 'Idle'));

  await dragSub(page, 'Primary', 'Child', .72, .46);
  assert.deepEqual(await drawerNames(page), [...initial, 'Child-only']);
  assert.equal(await row(page, 'Shared').evaluate(el => el.getAnimations().some(animation => animation.effect.getTiming().iterations === 2)), true);
  assert.equal(await row(page, 'Deep-only').count(), 0);
  assert.equal(await node(page, 'Child-only').count(), 1);
  await node(page, 'Primary').locator('.ob-drawer-toggle').click();
  await pull(page, 'East', .72, .32);
  await begin(page, wire(page, 'Primary'), await point(head(page, 'East')));
  await page.mouse.up();
  await switched(page, 'Primary', 'East');
  assert.equal(await node(page, 'Child').count(), 0);
  assert.equal(await row(page, 'Child-only').count(), 0);
  assert.equal(await node(page, 'Child-only').count(), 0);
  assert.equal(await node(page, 'Shared').count(), 1);
  assert.equal(await node(page, 'East').locator('[data-return-exit]').isHidden(), true);
  assert.equal(await row(page, 'Shared').locator('.ob-exit-owners').textContent(), ' · Secondary');

  const autoInitial = await rect(node(page, 'Auto-1'));
  select('Auto', 'Auto-2');
  await refresh(page);
  assert.equal(await node(page, 'Auto-1').count(), 0);
  assert.deepEqual(await rect(node(page, 'Auto-2')), autoInitial);
  assert.deepEqual(await rect(node(page, 'Idle')), idlePosition);
  await node(page, 'Idle').locator('[data-return-exit]').click();
  assert.equal(await node(page, 'Idle').count(), 0);
  assert.equal(await row(page, 'Idle').count(), 1);
});

test('drawer switches keep the old path until confirmation and restore failed or unknown choices', {timeout: 35000}, async t => {
  const s = await scenario(t);
  const {page, jobs} = s;
  await pull(page, 'West');
  const original = await rect(node(page, 'West'));
  const shared = await rect(node(page, 'Shared'));

  s.switchMode('failed');
  s.hold(true);
  await begin(page, row(page, 'West'), await point(head(page, 'Primary')), .1);
  assert.equal(await node(page, 'Primary').evaluate(el => el.classList.contains('is-drop-hover')), true);
  assert.equal(await node(page, 'Auto').evaluate(el => el.classList.contains('is-drag-dimmed')), true);
  await page.mouse.up();
  await page.locator('.ob-ghost.is-switching').waitFor();
  assert.match(await page.locator('.ob-ghost.is-switching').textContent(), /West · 切换中/);
  assert.equal(await stage(page).locator('.ob-edge-switching[data-to="West"]').count(), 1);
  assert.deepEqual(await rect(node(page, 'Shared')), shared);
  assert.deepEqual(await rect(node(page, 'West')), original);
  s.hold(false);
  await page.locator('.ob-toast[data-tone="error"]').waitFor();
  assert.deepEqual(await rect(node(page, 'West')), original);
  assert.equal(await caption(page, 'Primary').textContent(), 'Shared');

  s.switchMode('unknown');
  s.hold(true);
  await begin(page, row(page, 'East'), await point(head(page, 'Primary')), .1);
  await page.mouse.up();
  await page.locator('.ob-ghost.is-switching').waitFor();
  assert.equal(await node(page, 'East').count(), 0);
  s.hold(false);
  await page.waitForFunction(() => !document.querySelector('.ob-ghost.is-switching'));
  assert.equal(await caption(page, 'Primary').textContent(), 'Shared');
  assert.equal(await node(page, 'East').count(), 0);
  assert.equal(await row(page, 'East').count(), 1);

  s.switchMode('success');
  s.hold(true);
  // The selector button uses exactly the same pending and confirmation flow.
  await head(page, 'Primary').click({position: {x: 24, y: 12}});
  await row(page, 'West').locator('button').click();
  await page.locator('.ob-ghost.is-switching').waitFor();
  assert.equal(await row(page, 'East').locator('button').isDisabled(), true);
  s.hold(false);
  await switched(page, 'Primary', 'West');
  const settled = await rect(node(page, 'West'));
  const group = await rect(node(page, 'Primary'));
  const desired = {x: group.x + group.w + 80, y: group.y};
  const blockers = await stage(page).locator('.ob-node:not([data-node-name="West"])').evaluateAll(els => els.map(el => ({
    x: parseFloat(el.style.left), y: parseFloat(el.style.top), w: el.offsetWidth, h: el.offsetHeight,
  })));
  const distance = (settled.x - desired.x) ** 2 + (settled.y - desired.y) ** 2;
  const radius = Math.ceil(Math.sqrt(distance));
  assert.ok(blockers.every(other => clearance(settled, other) >= 12));
  for (let x = Math.max(8, desired.x - radius); x <= desired.x + radius; x++) {
    for (let y = Math.max(8, desired.y - radius); y <= desired.y + radius; y++) {
      if ((x - desired.x) ** 2 + (y - desired.y) ** 2 >= distance) continue;
      assert.ok(blockers.some(other => clearance({...settled, x, y}, other) < 12),
        'automatic placement must be the closest open position to the selector');
    }
  }
  assert.notDeepEqual(settled, original);
  assert.equal(await node(page, 'Shared').count(), 1);
  await drawer(page).locator('.ob-exit-clear').click();
  await begin(page, row(page, 'West'), await point(head(page, 'Primary')), .1);
  await page.mouse.up();
  assert.equal(jobs.length, 3);
  assert.equal(await node(page, 'West').evaluate(el => el.getAnimations().some(animation => animation.effect.getTiming().iterations === 2)), true);

  await begin(page, row(page, 'East'), await point(head(page, 'Primary')), .1);
  s.graph.stale = true;
  await refresh(page);
  assert.equal(await page.locator('.ob-stale-banner').isHidden(), true);
  await page.mouse.up();
  assert.equal(jobs.length, 3);
  assert.equal(await page.locator('.ob-stale-banner').isVisible(), true);
  await head(page, 'Primary').click({position: {x: 25, y: 12}});
  assert.equal(await row(page, 'East').locator('button').isDisabled(), true);
  await pull(page, 'East', .8, .52);
  assert.equal(jobs.length, 3);
  s.graph.stale = false;
  await page.evaluate(() => { window.canvasTestSession = false; });
  await refresh(page);
  assert.equal(await row(page, 'East').locator('button').isDisabled(), true);
});

test('placement at 50% and 150%, nearest clearance and drop-only movement, cancellation and refresh buffering', {timeout: 45000}, async t => {
  const s = await scenario(t);
  const {page, jobs, select} = s;
  const afterPan = async (zoomButton, repeat) => {
    for (let i = 0; i < repeat; i++) await page.getByRole('button', {name: zoomButton, exact: true}).click();
    const panAt = await point(stage(page), .65, .6);
    await page.mouse.move(panAt.x, panAt.y);
    const pan = await page.locator('.ob-world').evaluate(el => {
      const {m41, m42} = new DOMMatrix(el.style.transform);
      return {x: m41, y: m42};
    });
    await page.keyboard.down('Shift');
    await page.mouse.wheel(0, Math.round(pan.x - 38));
    await page.keyboard.up('Shift');
    await page.mouse.wheel(0, Math.round(pan.y - 25));
    await page.waitForFunction(() => {
      const {m41, m42} = new DOMMatrix(document.querySelector('.ob-world').style.transform);
      return Math.abs(m41 - 38) < 1 && Math.abs(m42 - 25) < 1;
    });
  };
  await afterPan('缩小', 5);
  assert.equal(await page.locator('.ob-zoom-label').textContent(), '50%');
  const end = await point(stage(page), .66, .66);
  await begin(page, row(page, 'Idle'), end, .1);
  const target = await preview(page).boundingBox();
  assert.ok(Math.abs(target.x + target.width / 2 - end.x) <= 1);
  assert.ok(Math.abs(target.y + target.height / 2 - end.y) <= 1);
  const planned = await rect(preview(page));
  await page.mouse.up();
  const idle = await rect(node(page, 'Idle'));
  assert.deepEqual({x: idle.x, y: idle.y}, {x: planned.x, y: planned.y});
  assert.equal(jobs.length, 0);

  await page.getByRole('button', {name: '重置缩放到 100%'}).click();
  await afterPan('放大', 5);
  assert.equal(await page.locator('.ob-zoom-label').textContent(), '150%');
  const source = await rect(node(page, 'Primary'));
  const neighbor = await rect(node(page, 'Secondary'));
  await begin(page, head(page, 'Primary'), await point(head(page, 'Secondary'), .2, .4), .22, .4);
  const relocated = await rect(preview(page));
  assert.ok(clearance(relocated, neighbor) >= 12);
  assert.deepEqual(await rect(node(page, 'Primary')), source);
  await page.keyboard.press('Escape');
  await page.mouse.up();
  assert.deepEqual(await rect(node(page, 'Primary')), source);
  assert.equal(await preview(page).count(), 0);
  await begin(page, head(page, 'Primary'), await point(head(page, 'Secondary'), .2, .4), .22, .4);
  const plannedMove = await rect(preview(page));
  await page.mouse.up();
  assert.deepEqual(await rect(node(page, 'Primary')), plannedMove);
  assert.deepEqual(await rect(node(page, 'Secondary')), neighbor);

  await page.getByRole('button', {name: '重置布局'}).click();
  await pull(page, 'Idle', .7, .64);
  assert.equal(await node(page, 'Idle').count(), 1);
  const oldAuto = await rect(node(page, 'Auto-1'));
  for (const cancel of ['blur', 'pointercancel']) {
    await begin(page, head(page, 'Auto-1'), await point(stage(page), .71, .8), .3);
    await page.evaluate(type => {
      if (type === 'blur') window.dispatchEvent(new Event(type));
      else window.dispatchEvent(new PointerEvent(type, {pointerId: 1}));
    }, cancel);
    await page.mouse.up();
    assert.deepEqual(await rect(node(page, 'Auto-1')), oldAuto);
  }
  await begin(page, head(page, 'Auto-1'), await point(stage(page), .66, .79), .3);
  select('Auto', 'Auto-2');
  await refresh(page);
  assert.equal(await node(page, 'Auto-1').count(), 1);
  assert.equal(await node(page, 'Auto-2').count(), 0);
  assert.equal(await preview(page).count(), 1);
  await page.mouse.up();
  assert.equal(await node(page, 'Auto-2').count(), 1);
  assert.equal(await node(page, 'Auto-1').count(), 0);
  assert.equal(await node(page, 'Idle').count(), 1);
});

test('500 exits, sorting, search, preference, and refresh preserve focus and scroll', {timeout: 45000}, async t => {
  const legacy = {v: 2, positions: [['Primary', 42, 27], ['Shared', 610, 230], ['Idle', 810, 330]]};
  const {page, graph} = await scenario(t, {legacy, graph: makeGraph(493)});
  const graphExits = await drawerNames(page);
  assert.equal(graphExits.length, 500);
  assert.equal(await drawer(page).locator('h3').textContent(), '最终出口 500');
  assert.deepEqual(await canvasExits(page), ['Shared', 'Auto-1']);
  const primary = await rect(node(page, 'Primary'));
  assert.deepEqual({x: primary.x, y: primary.y}, {x: 42, y: 27});
  assert.equal((await rect(node(page, 'Shared'))).x, 342);
  assert.deepEqual(await page.evaluate(k => JSON.parse(localStorage.getItem(k)), layoutKey), {v: 3, positions: [['Primary', 42, 27]]});

  const sort = drawer(page).locator('select'), search = drawer(page).locator('input');
  await sort.selectOption('used');
  assert.deepEqual((await drawerNames(page)).slice(0, 2), ['Shared', 'Auto-1']);
  await sort.selectOption('delay');
  assert.deepEqual((await drawerNames(page)).slice(0, 2), ['East', 'Auto-1']);
  assert.deepEqual((await drawerNames(page)).slice(-2), ['Idle', 'Offline']);
  assert.equal(await row(page, 'Offline').locator('.ob-exit-number').getAttribute('data-tone'), 'bad');
  assert.equal(await row(page, 'West').locator('.ob-exit-delay').getAttribute('data-tone'), 'warn');
  await sort.selectOption('name');
  assert.deepEqual((await drawerNames(page)).slice(0, 3), ['Auto-1', 'Auto-2', 'East']);
  await sort.selectOption('pull');
  assert.deepEqual(await drawerNames(page), graphExits);
  const expected = await row(page, 'edge-100').locator('.ob-exit-number').textContent();
  await search.fill('EDGE-1');
  assert.equal((await drawerNames(page)).length, 100);
  assert.equal(await row(page, 'edge-100').locator('.ob-exit-number').textContent(), expected);
  await list(page).evaluate(el => { el.scrollTop = 865; });
  const oldScroll = await list(page).evaluate(el => el.scrollTop);
  assert.ok(oldScroll > 0);
  await refresh(page);
  assert.equal(await search.inputValue(), 'EDGE-1');
  assert.equal(await search.evaluate(el => el === document.activeElement), true);
  assert.equal(await list(page).evaluate(el => el.scrollTop), oldScroll);

  await search.clear();
  await sort.selectOption('delay');
  await search.hover();
  graph.graph.nodes.find(item => item.name === 'West').delay_ms = 9;
  await refresh(page);
  assert.equal((await drawerNames(page))[0], 'East');
  await page.mouse.move(8, 8);
  assert.equal((await drawerNames(page))[0], 'West');
  await head(page, 'Monitor').click({position: {x: 26, y: 14}});
  assert.match(await drawer(page).locator('.ob-exit-empty').textContent(), /这个分组只有子分组/);
  await drawer(page).locator('.ob-exit-clear').click();
  await head(page, 'Auto').click({position: {x: 26, y: 14}});
  assert.deepEqual(await drawerNames(page), ['Auto-1', 'Auto-2']);
  assert.equal(await drawer(page).locator('.ob-exit-switch:not([hidden])').count(), 0);
  await drawer(page).locator('.ob-exit-clear').click();
  const toggle = drawer(page).locator('.ob-exit-toggle');
  await toggle.click();
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
  assert.equal(await row(page, 'West').getAttribute('title'), '1 · West');
  await pull(page, 'West', .74, .75);
  const pulled = await rect(node(page, 'West'));
  const metrics = await page.evaluate(async () => {
    const start = performance.now();
    await window.canvasFixture.refresh();
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    return {refreshMs: Math.round(performance.now() - start), rows: document.querySelectorAll('.ob-exit-row').length};
  });
  assert.equal(metrics.rows, 500);
  assert.ok(metrics.refreshMs < 500, JSON.stringify(metrics));
  console.log('500 出口刷新（含请求与两帧）', metrics.refreshMs, 'ms');
  assert.deepEqual(await rect(node(page, 'West')), pulled);
  await page.evaluate(id => { location.hash = '#outbounds/' + id; }, ID(1));
  await page.waitForFunction(id => window.canvasFixture.activeId() === id, ID(1));
  await node(page, 'Primary').waitFor();
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
  assert.equal(await sort.inputValue(), 'delay');
  assert.equal(await node(page, 'West').count(), 0);
});


test('touch scrolls the drawer vertically and pulls an exit horizontally', {timeout: 30000}, async t => {
  const {page, jobs} = await scenario(t, {graph: makeGraph(25)});
  const session = await page.context().newCDPSession(page);
  await session.send('Emulation.setTouchEmulationEnabled', {enabled: true, maxTouchPoints: 1});
  const gesture = async (start, end) => {
    await session.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [start]});
    for (let i = 1; i <= 12; i++) {
      const step = {x: start.x + (end.x - start.x) * i / 12, y: start.y + (end.y - start.y) * i / 12};
      await session.send('Input.dispatchTouchEvent', {type: 'touchMove', touchPoints: [step]});
    }
    await session.send('Input.dispatchTouchEvent', {type: 'touchEnd', touchPoints: []});
  };
  const scrollStart = await point(list(page), .55, .75);
  await gesture(scrollStart, {x: scrollStart.x, y: scrollStart.y - 170});
  await page.waitForFunction(() => document.querySelector('.ob-exit-list').scrollTop > 0);
  assert.equal(await node(page, 'East').count(), 0);
  const source = await point(row(page, 'East'), .15, .5);
  const bounds = await stage(page).boundingBox();
  await gesture(source, {x: bounds.x + bounds.width * .78, y: source.y});
  await node(page, 'East').waitFor({state: 'visible'});
  assert.equal(await node(page, 'East').locator('[data-return-exit]').isVisible(), true);
  assert.equal(jobs.length, 0);
});

for (const theme of ['dark', 'light']) {
  test('1440px ' + theme + ' screenshots', {timeout: 35000}, async t => {
    const {page, jobs} = await scenario(t, {theme, graph: makeGraph(16)});
    assert.equal(await page.locator('.ob-aside-toggle').getAttribute('aria-expanded'), 'false');
    assert.equal(await drawer(page).locator('.ob-exit-toggle').textContent(), '›');
    const dimensions = await page.evaluate(() => {
      const stage = document.querySelector('.ob-stage').getBoundingClientRect();
      const drawer = document.querySelector('.ob-exit-drawer').getBoundingClientRect();
      const legend = document.querySelector('.ob-aside').getBoundingClientRect();
      const icon = document.querySelector('.ob-out-port');
      return {height: stage.height, drawerHeight: drawer.height, stageRight: stage.right, drawerX: drawer.left,
        drawerRight: drawer.right, legendX: legend.left, portSize: icon.offsetWidth, portBackground: getComputedStyle(icon).backgroundColor};
    });
    assert.deepEqual(dimensions.drawerHeight, dimensions.height);
    assert.ok(dimensions.stageRight < dimensions.drawerX && dimensions.drawerRight < dimensions.legendX);
    assert.equal(dimensions.portSize, 16);
    assert.notEqual(dimensions.portBackground, 'rgba(0, 0, 0, 0)');
    await screenshot(page, theme + '-1440-01-open');
    await head(page, 'Primary').click({position: {x: 24, y: 14}});
    await screenshot(page, theme + '-1440-02-selected');
    await drawer(page).locator('.ob-exit-clear').click();
    await begin(page, row(page, 'East'), await point(stage(page), .7, .58), .12);
    assert.equal(await preview(page).count(), 1);
    await screenshot(page, theme + '-1440-03-drag-to-space');
    await page.mouse.up();
    await begin(page, row(page, 'West'), await point(head(page, 'Primary')), .12);
    assert.equal(await preview(page).count(), 1);
    await screenshot(page, theme + '-1440-04-drag-to-selector');
    await page.mouse.up();
    await switched(page, 'Primary', 'West');
    assert.equal(jobs.length, 1);
    await drawer(page).locator('.ob-exit-toggle').click();
    await screenshot(page, theme + '-1440-05-collapsed');
  });
}

for (const width of [1280, 900]) {
  test(width + 'px dark responsive layout and screenshot', {timeout: 30000}, async t => {
    const {page, jobs} = await scenario(t, {width, graph: makeGraph(16)});
    const bounds = await stage(page).boundingBox();
    const panelBounds = await drawer(page).boundingBox();
    const toggle = drawer(page).locator('.ob-exit-toggle');
    assert.ok(bounds.width >= 500, JSON.stringify(bounds));
    if (width === 1280) {
      assert.equal(await toggle.getAttribute('aria-expanded'), 'false');
      assert.ok(panelBounds.x > bounds.x + bounds.width);
      await screenshot(page, 'dark-1280');
      await toggle.click();
      await page.reload({waitUntil: 'domcontentloaded'});
      await node(page, 'Primary').waitFor();
      assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
    } else {
      assert.equal(await toggle.getAttribute('aria-expanded'), 'true');
      assert.ok(panelBounds.y >= bounds.y + bounds.height);
      assert.ok(panelBounds.height <= 384);
      await screenshot(page, 'dark-900');
      await begin(page, row(page, 'East'), await point(stage(page), .7, .62), .12);
      await page.mouse.up();
      assert.equal(await node(page, 'East').count(), 0);
      await head(page, 'Primary').click({position: {x: 24, y: 14}});
      await row(page, 'East').locator('button').click();
      await switched(page, 'Primary', 'East');
      assert.equal(jobs.length, 1);
    }
  });
}
