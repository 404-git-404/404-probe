'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const M = require('../web/static/dashboard-model.js');
const {PanelStatus} = require('../web/static/dashboard-view.js');
const AgentEnrollment = require('../web/static/agent-enrollment.js');
const AgentState = require('../web/static/agent-state.js');

globalThis.AgentState = AgentState;
const Management = require('../web/static/management.js');
require('../web/static/organization-api.js');
const OrganizationAPI = globalThis.OrganizationAPI;

function makeFakePanelDOM() {
  const mkClassList = () => {
    const set = new Set();
    return {
      add: c => set.add(c),
      remove: c => set.delete(c),
      contains: c => set.has(c),
      toggle: (c, v) => (v === undefined ? (set.has(c) ? set.delete(c) : set.add(c)) : (v ? set.add(c) : set.delete(c))),
    };
  };
  const mkNode = (tag = 'span') => ({
    tagName: tag.toUpperCase(),
    textContent: '',
    hidden: false,
    children: [],
    classList: mkClassList(),
    replaceChildren(...items) {
      this.children = items;
      this.textContent = items.map(i => (typeof i === 'string' ? i : i.textContent || '')).join('');
    },
  });
  const nodes = {
    stream: mkNode('span'),
    'served-by': Object.assign(mkNode('span'), {hidden: true}),
    'stale-bar': Object.assign(mkNode('div'), {hidden: true}),
    'stale-bar-text': mkNode('span'),
  };
  const doc = {
    getElementById: id => nodes[id] || null,
    createElement: tag => mkNode(tag),
    createTextNode: text => ({textContent: String(text)}),
  };
  return {doc, nodes};
}

test('preferences: old saved state with both upper and lower filters keeps only lower and preserves tags/search', () => {
  const saved = JSON.stringify({
    version: 1,
    groups: ['g1'],
    countries: ['JP', 'US'],
    statuses: ['online'],
    youtubeRegions: [M.AD_FREE],
    quick: ['health'],
    tags: ['t1', 't2'],
    search: 'tokyo',
  });
  const pref = M.preferences(() => ({getItem: () => saved, setItem() {}}));
  assert.deepEqual(pref.value.quick, ['health']);
  assert.deepEqual(pref.value.groups, []);
  assert.deepEqual(pref.value.countries, []);
  assert.deepEqual(pref.value.statuses, []);
  assert.deepEqual(pref.value.youtubeRegions, []);
  assert.deepEqual(pref.value.tags, ['t1', 't2']);
  assert.equal(pref.value.search, 'tokyo');
});

test('preferences: old panelSectionsClosed format migrates cleanly without error', () => {
  const oldSettingsOpen = JSON.stringify({
    version: 1,
    panelSectionsClosed: ['devices', 'groups', 'statuses'],
  });
  const p1 = M.preferences(() => ({getItem: () => oldSettingsOpen, setItem() {}}));
  assert.equal(p1.value.panelOpenMain, 'settings');
  assert.equal(p1.value.panelOpenSub, 'countries');

  const oldAllClosed = JSON.stringify({
    version: 1,
    panelSectionsClosed: ['devices', 'settings', 'groups', 'countries', 'statuses'],
  });
  const p2 = M.preferences(() => ({getItem: () => oldAllClosed, setItem() {}}));
  assert.equal(p2.value.panelOpenMain, '');
  assert.equal(p2.value.panelOpenSub, '');

  const corruptFields = JSON.stringify({
    version: 1,
    panelOpenMain: 'invalid-drawer',
    panelOpenSub: 42,
    panelSectionsClosed: ['countries', 'statuses', 'settings'],
  });
  const p3 = M.preferences(() => ({getItem: () => corruptFields, setItem() {}}));
  assert.equal(p3.value.panelOpenMain, 'devices');
  assert.equal(p3.value.panelOpenSub, 'groups');
});

test('PanelStatus: 404 and enabled:false keep UI unchanged', async () => {
  const {doc, nodes} = makeFakePanelDOM();
  const ps = PanelStatus.create({
    doc,
    fetcher: async () => ({ok: false, status: 404, json: async () => ({})}),
  });
  ps.setStreamState('live');
  await ps.load();
  assert.equal(nodes['served-by'].hidden, true);
  assert.equal(nodes['stale-bar'].hidden, true);
  assert.equal(nodes.stream.textContent, '');
  assert.equal(nodes.stream.hidden, true);
  assert.equal(nodes.stream.classList.contains('live'), true);
  assert.equal(nodes.stream.classList.contains('lost'), false);

  ps.onPanelEvent({enabled: false});
  assert.equal(nodes['served-by'].hidden, true);
  assert.equal(nodes['stale-bar'].hidden, true);
});

test('PanelStatus: enabled ok, upstream lost banner with data_at, and automatic recovery', async () => {
  const {doc, nodes} = makeFakePanelDOM();
  const dataAt = new Date(2026, 11, 25, 21, 4, 0).getTime();
  const ps = PanelStatus.create({
    doc,
    fetcher: async () => ({
      ok: true,
      status: 200,
      json: async () => ({enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: dataAt, writable: true}),
    }),
  });
  ps.setStreamState('live');
  await ps.load();
  assert.equal(nodes['served-by'].hidden, true);
  assert.equal(nodes['served-by'].textContent, '· 由 洛杉矶 提供');
  assert.equal(nodes['stale-bar'].hidden, true);
  assert.equal(nodes.stream.textContent, '');
  assert.equal(nodes.stream.classList.contains('live'), true);

  // Upstream lost via SSE panel event
  ps.onPanelEvent({enabled: true, node: 'la', label: '洛杉矶', upstream: 'lost', data_at: dataAt, writable: false});
  assert.equal(nodes.stream.textContent, '当班机失联');
  assert.equal(nodes['served-by'].hidden, false);
  assert.equal(nodes.stream.classList.contains('lost'), true);
  assert.equal(nodes.stream.classList.contains('live'), false);
  assert.equal(nodes['stale-bar'].hidden, false);
  assert.equal(nodes['stale-bar-text'].textContent, '显示的是 21:04 的数据，暂时不能修改');

  // Even if stream reports live/success while still lost, lost status stays shown
  ps.setStreamState('live');
  assert.equal(nodes.stream.textContent, '当班机失联');
  assert.equal(nodes['stale-bar'].hidden, false);

  // Recovery via SSE panel event
  ps.onPanelEvent({enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: dataAt + 60000, writable: true});
  assert.equal(nodes['stale-bar'].hidden, true);
  assert.equal(nodes.stream.textContent, '');
  assert.equal(nodes.stream.classList.contains('live'), true);
  assert.equal(nodes.stream.classList.contains('lost'), false);
});

test('PanelStatus: the connection line waits three seconds and clears at once', () => {
  const {doc, nodes} = makeFakePanelDOM();
  const timers = new Map();
  let next = 0;
  const ps = PanelStatus.create({
    doc,
    schedule: (fn, ms) => { timers.set(++next, {fn, ms}); return next; },
    cancel: id => timers.delete(id),
  });
  const fire = () => { for (const [id, timer] of [...timers]) { timers.delete(id); timer.fn(); } };

  assert.deepEqual([...timers.values()].map(timer => timer.ms), [3000]);
  fire();
  assert.equal(nodes.stream.textContent, '正在连接');
  ps.setStreamState('live');
  assert.equal(nodes.stream.hidden, true);

  ps.setStreamState('reconnecting');
  assert.equal(nodes.stream.hidden, true);
  ps.setStreamState('live');
  assert.equal(timers.size, 0, 'a quick recovery drops the notice');

  ps.setStreamState('reconnecting');
  ps.setStreamState('error');
  assert.equal(nodes.stream.hidden, true, 'reads that fail during a drop wait with it');
  ps.setStreamState('reconnecting');
  assert.equal(timers.size, 1, 'repeated errors do not restart the wait');
  fire();
  assert.equal(nodes.stream.textContent, '连接断开，正在重连');
  ps.setStreamState('live');
  assert.equal(nodes.stream.hidden, true);
  ps.setStreamState('error');
  assert.equal(nodes.stream.textContent, '部分资料读取失败');
  ps.close();
});

test('PanelStatus keeps a received SSE state when the startup read returns late', async () => {
  const {doc, nodes} = makeFakePanelDOM();
  let finishJSON;
  const json = new Promise(resolve => { finishJSON = resolve; });
  const ps = PanelStatus.create({doc, fetcher: async () => ({ok: true, json: () => json})});
  const loading = ps.load();
  await Promise.resolve();
  ps.onPanelEvent({enabled: true, node: 'la', upstream: 'lost'});
  finishJSON({enabled: false});
  await loading;
  assert.equal(nodes['stale-bar'].hidden, false);
  assert.equal(ps.snapshot().streamNode, 'la');
});

test('PanelStatus: nearest-node SSE reconnect requires 2 consecutive mismatches, respects 1-minute cooldown, ignores missing header', () => {
  const {doc} = makeFakePanelDOM();
  let clock = 100000;
  let reconnects = 0;
  const ps = PanelStatus.create({
    doc,
    now: () => clock,
    onReconnect: () => { reconnects++; },
  });
  const resWithNode = node => ({headers: {get: k => (k.toLowerCase() === 'x-404-probe-node' ? node : null)}});

  // Before panel event (no streamNode), mismatches do nothing
  assert.equal(ps.observeResponse(resWithNode('sgp')), false);
  assert.equal(ps.observeResponse(resWithNode('sgp')), false);
  assert.equal(reconnects, 0);

  for (let i = 0; i < 5; i++) {
    clock += 60000;
    assert.equal(ps.observeResponse(resWithNode('la')), false);
    assert.equal(ps.observeResponse(resWithNode('sgp')), false);
  }

  // Establish SSE node = 'la'
  ps.onPanelEvent({enabled: true, node: 'la', label: '洛杉矶', upstream: 'ok', data_at: clock, writable: true});

  // Missing header does nothing
  assert.equal(ps.observeResponse(resWithNode('')), false);
  assert.equal(ps.observeResponse(resWithNode(null)), false);
  assert.equal(reconnects, 0);

  // 1 mismatch followed by 1 match resets counter -> no reconnect
  assert.equal(ps.observeResponse(resWithNode('sgp')), false);
  assert.equal(ps.observeResponse(resWithNode('la')), false);
  assert.equal(ps.observeResponse(resWithNode('sgp')), false);
  assert.equal(reconnects, 0);

  // Missing header in between does NOT reset counter; second mismatch triggers reconnect!
  assert.equal(ps.observeResponse(resWithNode('')), false);
  assert.equal(ps.observeResponse(resWithNode('sgp')), true);
  assert.equal(reconnects, 1);

  // Within 1 minute, 2 more consecutive mismatches do NOT reconnect
  clock += 30000;
  assert.equal(ps.observeResponse(resWithNode('fra')), false);
  assert.equal(ps.observeResponse(resWithNode('fra')), false);
  assert.equal(reconnects, 1);

  // After 1 minute passes, next mismatch triggers reconnect
  clock += 30000;
  assert.equal(ps.observeResponse(resWithNode('fra')), true);
  assert.equal(reconnects, 2);
});

test('write error helpers surface backend message and never auto-retry outcome_unknown', async () => {
  let calls = 0;
  const mockOutcomeUnknown = async () => {
    calls++;
    return {
      ok: false,
      status: 504,
      statusText: 'Gateway Timeout',
      json: async () => ({error: {code: 'outcome_unknown', message: '没有确认成功，请刷新看一下'}}),
    };
  };
  await assert.rejects(
    Management.write('/api/v1/web/agents/test/name', {method: 'PUT', payload: {name: 'X'}, csrf: 'tok', fetcher: mockOutcomeUnknown}),
    err => err.code === 'outcome_unknown' && err.message === '没有确认成功，请刷新看一下' && err.serverMessage === '没有确认成功，请刷新看一下'
  );
  assert.equal(calls, 1, 'Management.write must not auto-retry on outcome_unknown');

  let orgCalls = 0;
  const orgApi = OrganizationAPI.create({
    csrf: () => 'tok',
    fetcher: async () => {
      orgCalls++;
      return {
        ok: false,
        status: 503,
        json: async () => ({error: {code: 'panel_upstream_lost', message: '当班机失联，暂时不能修改'}}),
      };
    },
    read: async () => ({}),
  });
  await assert.rejects(
    orgApi.request('POST', 'groups', {name: 'Test'}, 1),
    err => err.code === 'panel_upstream_lost' && err.message === '当班机失联，暂时不能修改'
  );
  assert.equal(orgCalls, 1);

  assert.equal(
    AgentEnrollment.createErrorText(503, {code: 'panel_upstream_lost', message: '当班机失联，暂时不能修改'}),
    '当班机失联，暂时不能修改'
  );
  assert.equal(
    AgentEnrollment.createErrorText(504, {code: 'outcome_unknown', message: '没有确认成功，请刷新看一下'}),
    '没有确认成功，请刷新看一下'
  );
});
