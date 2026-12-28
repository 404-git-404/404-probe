'use strict';
const {test} = require('node:test');
const assert = require('node:assert/strict');
const M = require('../web/static/dashboard-model.js');
const Compact = require('../web/static/compact-view.js');

function memoryStorage(initial = null) {
  const map = new Map();
  if (initial !== null) map.set(M.KEY, typeof initial === 'string' ? initial : JSON.stringify(initial));
  return () => ({
    getItem: k => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: k => map.delete(k),
  });
}

test('SORTS list, labels, default directions and direction tooltips match specification', () => {
  assert.deepEqual(Object.entries(M.SORTS), [
    ['name', '名称'],
    ['performance', '性能分'],
    ['score', '综合评分'],
    ['cpu', 'CPU 使用率'],
    ['memory', '内存使用率'],
    ['disk', '磁盘使用率'],
    ['rate', '实时网速'],
    ['traffic', '套餐流量已用 %'],
    ['latency', '延迟'],
    ['price', '每月价格'],
    ['renewal', '续费日期'],
    ['upgrade', '待升级'],
  ]);
  assert.equal(Object.hasOwn(M.SORTS, 'system'), false);

  const expectedDefaults = {
    name: ['asc', '现在正序，点一下改成倒序', '现在倒序，点一下改成正序'],
    performance: ['desc', '现在高的在前，点一下改成低的在前', '现在低的在前，点一下改成高的在前'],
    score: ['desc', '现在高的在前，点一下改成低的在前', '现在低的在前，点一下改成高的在前'],
    cpu: ['desc', '现在高的在前，点一下改成低的在前', '现在低的在前，点一下改成高的在前'],
    memory: ['desc', '现在高的在前，点一下改成低的在前', '现在低的在前，点一下改成高的在前'],
    disk: ['desc', '现在高的在前，点一下改成低的在前', '现在低的在前，点一下改成高的在前'],
    rate: ['desc', '现在快的在前，点一下改成慢的在前', '现在慢的在前，点一下改成快的在前'],
    traffic: ['desc', '现在多的在前，点一下改成少的在前', '现在少的在前，点一下改成多的在前'],
    latency: ['asc', '现在低的在前，点一下改成高的在前', '现在高的在前，点一下改成低的在前'],
    price: ['asc', '现在便宜的在前，点一下改成贵的在前', '现在贵的在前，点一下改成便宜的在前'],
    renewal: ['asc', '现在快到期的在前，点一下改成晚到期的在前', '现在晚到期的在前，点一下改成快到期的在前'],
    upgrade: ['desc', '现在待升级的在前，点一下改成待升级的在后', '现在待升级的在后，点一下改成待升级的在前'],
  };
  for (const [key, [dir, defTip, revTip]] of Object.entries(expectedDefaults)) {
    assert.equal(M.defaultSortDir(key), dir, `defaultDir for ${key}`);
    assert.equal(M.sortDirectionHint(key, dir), defTip, `default tip for ${key}`);
    assert.equal(M.sortDirectionHint(key, dir === 'desc' ? 'asc' : 'desc'), revTip, `reversed tip for ${key}`);
  }
});

test('all 12 sorts: default order, reversed order, and no-data always last sorted by name', () => {
  const now = 100000;
  const server = {version: 'v2.1.0'};
  const catalog = {
    groups: [],
    tags: [],
    exchange_rates: [
      {currency: 'USD', units_per_usd: '1'},
      {currency: 'CNY', units_per_usd: '7'},
    ],
  };
  const baseOnline = (id, name, extra = {}) => ({
    agent_id: id,
    name,
    online: true,
    disabled_at: null,
    revoked: false,
    version: 'v2.1.0',
    resources: {known: true, stale: false, collected_at: now, max_age_ms: 60000, cpu_percent: 10, ram_percent: 20, disk_percent: 30},
    state: {collected_at: now, cpu_percent: 10, ram_percent: 20, disk_percent: 30, rx_rate: 100, tx_rate: 50},
    dashboard_traffic: {known: true, stale: false, quota_state: 'current'},
    plan: {currency: 'USD', renewal_price: '5', renewal_price_period: 'monthly', quota_bytes: 1000, usage_bytes: 200},
    renewal: {type: 'upcoming', days: 10},
    network_slots: [{slot: 1, state: 'ok', latest_ms: 50}],
    ...extra,
  });

  const idsOf = (items, sort, sortDir, scores = null) =>
    [...items].sort(M.comparator({...M.defaults(), sort, sortDir}, server, catalog, now, scores)).map(a => a.agent_id);

  // 1. name
  {
    const items = [baseOnline('b', 'Bravo'), baseOnline('a', 'Alpha'), baseOnline('c', 'Charlie')];
    assert.deepEqual(idsOf(items, 'name', 'asc'), ['a', 'b', 'c']);
    assert.deepEqual(idsOf(items, 'name', 'desc'), ['c', 'b', 'a']);
  }

  // 2. performance & 3. score
  {
    const items = [
      baseOnline('high', 'Z-High'),
      baseOnline('low', 'A-Low'),
      baseOnline('nobench', 'B-NoBench'),
      baseOnline('paused', 'A-Paused', {disabled_at: now - 1000}),
      baseOnline('scoring', 'C-Scoring'),
    ];
    const scores = {
      high: {overall: {score: 92, grade: 'SS', parts: [{key: 'resources', score: 90, performance: 2400}]}},
      low: {overall: {score: 65, grade: 'B', parts: [{key: 'resources', score: 60, performance: 800}]}},
      nobench: {overall: {score: 78, grade: 'A', parts: [{key: 'resources', score: 80, performance_state: 'disabled'}]}},
      paused: {overall: {score: 99, grade: 'SSS', parts: [{key: 'resources', score: 99, performance: 9999}]}},
      scoring: {overall: {reason: 'no_history'}},
    };
    assert.deepEqual(idsOf(items, 'performance', 'desc', scores), ['high', 'low', 'paused', 'nobench', 'scoring']);
    assert.deepEqual(idsOf(items, 'performance', 'asc', scores), ['low', 'high', 'paused', 'nobench', 'scoring']);
    assert.deepEqual(idsOf(items, 'score', 'desc', scores), ['high', 'nobench', 'low', 'paused', 'scoring']);
    assert.deepEqual(idsOf(items, 'score', 'asc', scores), ['low', 'nobench', 'high', 'paused', 'scoring']);
  }

  // 4. cpu, 5. memory, 6. disk, 7. rate
  for (const [sort, patchHigh, patchLow] of [
    ['cpu', {state: {collected_at: now, cpu_percent: 85}, resources: {known: true, stale: false, collected_at: now, cpu_percent: 85}}, {state: {collected_at: now, cpu_percent: 12}, resources: {known: true, stale: false, collected_at: now, cpu_percent: 12}}],
    ['memory', {state: {collected_at: now, ram_percent: 88}, resources: {known: true, stale: false, collected_at: now, ram_percent: 88}}, {state: {collected_at: now, ram_percent: 15}, resources: {known: true, stale: false, collected_at: now, ram_percent: 15}}],
    ['disk', {state: {collected_at: now, disk_percent: 91}, resources: {known: true, stale: false, collected_at: now, disk_percent: 91}}, {state: {collected_at: now, disk_percent: 22}, resources: {known: true, stale: false, collected_at: now, disk_percent: 22}}],
    ['rate', {state: {collected_at: now, rx_rate: 5000, tx_rate: 3000}}, {state: {collected_at: now, rx_rate: 100, tx_rate: 50}}],
  ]) {
    const items = [
      baseOnline('low', 'Z-Low', patchLow),
      baseOnline('high', 'Y-High', patchHigh),
      baseOnline('offline', 'B-Offline', {online: false, last_seen: now - 5000}),
      baseOnline('paused', 'A-Paused', {disabled_at: now - 5000}),
    ];
    assert.deepEqual(idsOf(items, sort, 'desc'), ['high', 'low', 'paused', 'offline'], `${sort} default desc`);
    assert.deepEqual(idsOf(items, sort, 'asc'), ['low', 'high', 'paused', 'offline'], `${sort} reversed asc`);
  }

  // 8. traffic
  {
    const items = [
      baseOnline('low', 'Z-Low', {plan: {quota_bytes: 1000, usage_bytes: 100}}),
      baseOnline('high', 'Y-High', {plan: {quota_bytes: 1000, usage_bytes: 900}}),
      baseOnline('noplan', 'B-NoPlan', {plan: null}),
      baseOnline('stale', 'A-Stale', {dashboard_traffic: {known: true, stale: true, quota_state: 'current'}}),
    ];
    assert.deepEqual(idsOf(items, 'traffic', 'desc'), ['high', 'low', 'stale', 'noplan']);
    assert.deepEqual(idsOf(items, 'traffic', 'asc'), ['low', 'high', 'stale', 'noplan']);
  }

  // 9. latency
  {
    const items = [
      baseOnline('slow', 'Z-Slow', {network_slots: [{slot: 1, state: 'ok', latest_ms: 180}]}),
      baseOnline('fast', 'Y-Fast', {network_slots: [{slot: 1, state: 'ok', latest_ms: 25}]}),
      baseOnline('stale', 'B-Stale', {network_slots: [{slot: 1, state: 'stale', latest_ms: 5}]}),
      baseOnline('none', 'A-NoData', {network_slots: [{slot: 1, state: 'no_data', latest_ms: null}]}),
    ];
    assert.deepEqual(idsOf(items, 'latency', 'asc'), ['fast', 'slow', 'none', 'stale']);
    assert.deepEqual(idsOf(items, 'latency', 'desc'), ['slow', 'fast', 'none', 'stale']);
  }

  // 10. price
  {
    const items = [
      baseOnline('expensive', 'Z-Exp', {plan: {currency: 'USD', renewal_price: '10', renewal_price_period: 'monthly'}}),
      baseOnline('cheap', 'Y-Cheap', {plan: {currency: 'CNY', renewal_price: '14', renewal_price_period: 'monthly'}}),
      baseOnline('purchase', 'X-Purchase', {plan: {currency: 'CNY', renewal_price: '', purchase_price: '420', purchase_price_period: 'yearly'}}),
      baseOnline('free', 'W-Free', {plan: {currency: 'USD', renewal_price: '0', renewal_price_period: 'quarterly', purchase_price: '9', purchase_price_period: 'monthly'}}),
      baseOnline('once', 'B-Once', {plan: {currency: 'USD', renewal_price: '1', renewal_price_period: 'once'}}),
      baseOnline('noplan', 'A-NoPlan', {plan: null}),
      baseOnline('norate', 'C-NoRate', {plan: {currency: 'NZD', renewal_price: '1', renewal_price_period: 'monthly'}}),
    ];
    assert.deepEqual(idsOf(items, 'price', 'asc'), ['free', 'cheap', 'purchase', 'expensive', 'noplan', 'once', 'norate']);
    assert.deepEqual(idsOf(items, 'price', 'desc'), ['expensive', 'purchase', 'cheap', 'free', 'noplan', 'once', 'norate']);
  }

  // 11. renewal
  {
    const items = [
      baseOnline('later', 'Z-Later', {renewal: {type: 'upcoming', days: 40}}),
      baseOnline('soon', 'Y-Soon', {renewal: {type: 'due_soon', days: 3}}),
      baseOnline('overdue', 'X-Overdue', {renewal: {type: 'overdue', days: -2}}),
      baseOnline('none', 'A-None', {renewal: {type: 'missing'}}),
      baseOnline('invalid', 'B-Invalid', {renewal: {type: 'invalid'}}),
    ];
    assert.deepEqual(idsOf(items, 'renewal', 'asc'), ['overdue', 'soon', 'later', 'none', 'invalid']);
    assert.deepEqual(idsOf(items, 'renewal', 'desc'), ['later', 'soon', 'overdue', 'none', 'invalid']);
  }

  // 12. upgrade
  {
    const items = [
      baseOnline('latest', 'A-Latest', {version: 'v2.1.0'}),
      baseOnline('old', 'Z-Old', {version: 'v2.0.0'}),
    ];
    assert.deepEqual(idsOf(items, 'upgrade', 'desc'), ['old', 'latest']);
    assert.deepEqual(idsOf(items, 'upgrade', 'asc'), ['latest', 'old']);
  }
});

test('preferences continue to work when storage access is denied', () => {
  const prefs = M.preferences(() => { throw Error('storage blocked'); });
  assert.equal(prefs.value.viewMode, 'cards');
  prefs.value.viewMode = 'compact';
  prefs.value.sort = 'memory';
  prefs.value.sortDir = 'asc';
  assert.doesNotThrow(() => prefs.save());
  assert.equal(prefs.value.viewMode, 'compact');
  assert.equal(prefs.value.sortDir, 'asc');
});

test('resource alerts follow the dashboard summary at equal timestamps and newer runtime thereafter', () => {
  const now = 100000;
  const agent = {
    online: true, version: 'v2.1.0',
    resources: {known: true, collected_at: now, cpu_percent: 95},
    state: {collected_at: now, cpu_percent: 10},
  };
  const server = {version: 'v2.1.0'};
  assert.equal(M.flags(agent, server, now).health, true);
  assert.deepEqual(Compact.alerts(agent, {server, now}), [{text: 'CPU 吃紧', tone: 'warning'}]);
  agent.state.collected_at++;
  assert.equal(M.flags(agent, server, now+1).health, false);
  assert.deepEqual(Compact.alerts(agent, {server, now: now+1}), []);
});

test('preference migration: system -> name, old sortDir reset to default once only, viewMode compact preserved', () => {
  // Old saved cpu + asc (no sortDirVersion): migrates once to desc and persists.
  const store1 = memoryStorage({version: 1, sort: 'cpu', sortDir: 'asc', viewMode: 'compact'});
  const p1 = M.preferences(store1);
  assert.equal(p1.value.sort, 'cpu');
  assert.equal(p1.value.sortDir, 'desc');
  assert.equal(p1.value.viewMode, 'compact');
  assert.equal(p1.value.sortDirVersion, M.SORT_DIR_VERSION);

  // User manually flips back to asc and saves; next load does NOT re-migrate.
  p1.value.sortDir = 'asc';
  p1.save();
  const p1Reload = M.preferences(store1);
  assert.equal(p1Reload.value.sort, 'cpu');
  assert.equal(p1Reload.value.sortDir, 'asc');
  assert.equal(p1Reload.value.viewMode, 'compact');

  // Old saved system + desc -> falls back to name + asc.
  const store2 = memoryStorage({version: 1, sort: 'system', sortDir: 'desc', viewMode: 'list'});
  const p2 = M.preferences(store2);
  assert.equal(p2.value.sort, 'name');
  assert.equal(p2.value.sortDir, 'asc');
  assert.equal(p2.value.viewMode, 'list');
  const saved2 = JSON.parse(store2().getItem(M.KEY));
  assert.equal(saved2.sort, 'name');
  assert.equal(saved2.sortDir, 'asc');
  assert.equal(saved2.sortDirVersion, M.SORT_DIR_VERSION);

  // Old saved latency + desc -> migrates once to latency + asc.
  const store3 = memoryStorage({version: 1, sort: 'latency', sortDir: 'desc'});
  const p3 = M.preferences(store3);
  assert.equal(p3.value.sort, 'latency');
  assert.equal(p3.value.sortDir, 'asc');
});

test('periodic resort: 60s interval, 30s idle gate, busy gate, name never resorts, score arrival resorts immediately', () => {
  const order = M.createOrder();
  const catalog = {groups: []};
  const makeModel = items => ({list: items, sections: [{id: '__all', items: [...items]}]});
  const ids = model => model.sections[0].items.map(a => a.agent_id);
  const a = {agent_id: 'a'}, b = {agent_id: 'b'};

  // Initial cpu sort at t=100000: [a, b]
  const pCpu = {...M.defaults(), sort: 'cpu', sortDir: 'desc'};
  assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pCpu, {now: 100000})), ['a', 'b']);

  // At t=159999 (<60s): order stays frozen [a, b] even though input is [b, a].
  assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pCpu, {now: 159999})), ['a', 'b']);

  // At t=160000 (>=60s) but user interacted at t=135000 (25s ago < 30s): blocked!
  assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pCpu, {now: 160000, lastInteractionAt: 135000})), ['a', 'b']);

  // At t=165000 (>=60s) and idle 30s, but busy (dialog/menu/tooltip/renaming): blocked!
  assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pCpu, {now: 165000, lastInteractionAt: 135000, busy: true})), ['a', 'b']);

  // At t=165000 (>=60s), idle 30s, not busy: resorts to [b, a]!
  assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pCpu, {now: 165000, lastInteractionAt: 135000, busy: false})), ['b', 'a']);

  // Next update at t=220000 (only 55s after last resort at 165000): stays [b, a].
  assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pCpu, {now: 220000, lastInteractionAt: 135000})), ['b', 'a']);

  // Next update at t=225000 (60s after 165000): resorts to [a, b].
  assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pCpu, {now: 225000, lastInteractionAt: 135000})), ['a', 'b']);

  // Name sort never periodically resorts even after 120s idle.
  const pName = {...M.defaults(), sort: 'name', sortDir: 'asc'};
  assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pName, {now: 300000})), ['a', 'b']);
  assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pName, {now: 420000})), ['a', 'b']);

  // Only the first score snapshot bypasses the periodic gates.
  for (const scoreSort of ['performance', 'score']) {
    const pScore = {...M.defaults(), sort: scoreSort, sortDir: 'desc'};
    assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pScore, {now: 500000, scoreVersion: 0})), ['a', 'b']);
    // Same scoreVersion within 60s stays frozen.
    assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pScore, {now: 505000, scoreVersion: 0})), ['a', 'b']);
    assert.deepEqual(ids(order.apply(makeModel([b, a]), catalog, pScore, {now: 506000, scoreVersion: 1700000001, busy: true})), ['b', 'a']);
    assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pScore, {now: 508000, scoreVersion: 1700000002})), ['b', 'a'], scoreSort+' uses the 60s gate after arrival');
    assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pScore, {now: 566000, scoreVersion: 1700000003, busy: true})), ['b', 'a']);
    assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pScore, {now: 567000, scoreVersion: 1700000004, lastInteractionAt: 540000})), ['b', 'a']);
    assert.deepEqual(ids(order.apply(makeModel([a, b]), catalog, pScore, {now: 570000, scoreVersion: 1700000004, lastInteractionAt: 540000})), ['a', 'b']);
  }
});

for (const sort of ['upgrade', 'performance', 'score', 'latency', 'traffic']) test(sort+' sorts unusable values last both ways', () => {
  const server = {version: 'v2.1.0'};
  const catalog = {groups: []};
  const make = (agent_id, name, value, fields) => ({
    agent_id, name, online: true,
    network_slots: [{slot: 1, state: 'ok', latest_ms: value}],
    dashboard_traffic: {known: true, stale: false, quota_state: 'current'},
    plan: {quota_bytes: 1000, usage_bytes: value},
    ...fields,
  });
  const agents = [
    make('offline', 'A', 1, {online: false, last_seen: 50000}),
    make('paused', 'B', 2, {online: false, disabled_at: 50000}),
    make('older', 'Z', 8, {version: 'v2.0.0'}),
    make('current', 'Y', 7, {version: 'v2.1.0'}),
  ];
  const scores = Object.fromEntries(agents.map((a, i) => [a.agent_id, {
    overall: {score: i+75, parts: [{key: 'resources', performance: i+1000}]},
  }]));
  for (const sortDir of ['asc', 'desc']) {
    const sorted = [...agents].sort(M.comparator({...M.defaults(), sort, sortDir}, server, catalog, 100000, scores));
    assert.deepEqual(sorted.slice(2).map(a => a.agent_id), ['offline', 'paused'], sort+' '+sortDir);
  }
});

test('compact card reminder priority order matches all 7 tiers', () => {
  const now = 1000000;
  const server = {version: 'v2.1.0'};
  const healthy = (extra = {}) => ({
    agent_id: 'a1',
    name: 'Node-1',
    online: true,
    disabled_at: null,
    revoked: false,
    version: 'v2.1.0',
    last_seen: now - 5000,
    resources: {known: true, stale: false, collected_at: now, max_age_ms: 60000, cpu_percent: 20, ram_percent: 30, disk_percent: 40},
    state: {collected_at: now, cpu_percent: 20, ram_percent: 30, disk_percent: 40},
    network: {known: true, active: false, monitored: true, expires_at: now + 60000},
    dashboard_traffic: {known: true, stale: false, quota_state: 'current'},
    plan: {quota_bytes: 1000, usage_bytes: 200},
    renewal: {type: 'upcoming', days: 30},
    ...extra,
  });

  // Healthy: no alerts.
  assert.deepEqual(Compact.alerts(healthy(), {server, now}), []);

  // Tier 1: offline (generic) vs offline (specific) vs paused.
  assert.deepEqual(
    Compact.alerts(healthy({online: false, resources: {known: true, stale: true}}), {server, now}),
    [{text: '离线', tone: 'danger'}]
  );
  assert.deepEqual(
    Compact.alerts(healthy({online: false, lost_contact_days: 4, resources: {known: true, stale: true}}), {server, now}),
    [{text: '失联 4 天', tone: 'danger'}]
  );
  assert.deepEqual(
    Compact.alerts(healthy({online: false, system_update: {reboot: {state: 'timeout'}}, resources: {known: true, stale: true}}), {server, now}),
    [{text: '重启后未恢复连接', tone: 'danger'}]
  );
  assert.deepEqual(
    Compact.alerts(healthy({online: false, startup_disk_failure: true, resources: {known: true, stale: true}}), {server, now}),
    [{text: M.STARTUP_DISK_FAILURE_LABEL, tone: 'danger'}]
  );
  assert.deepEqual(
    Compact.alerts(healthy({online: false, disabled_at: now - 1000, resources: {known: true, stale: true}}), {server, now}),
    [{text: '暂停', tone: 'muted'}]
  );

  // Never reported (unknown): no offline/paused reminder.
  assert.deepEqual(
    Compact.alerts(healthy({online: false, state: null, last_seen: null, resources: {known: false}}), {server, now}),
    []
  );

  // Full priority chain across Tiers 2 -> 7 on an online machine:
  const overloaded = healthy({
    version: 'v2.0.0', // Tier 7: 待升级 (muted)
    system_update: {reboot_required: true}, // Tier 7: 待重启 (warning)
    renewal: {type: 'overdue', days: -2}, // Tier 6: 逾期 2 天 (danger)
    disk_alert: {active: [], last: {kind: 'fault', reason: 'write_error', started_at: now - 60000, ended_at: now - 30000}, count_30d: 1, needs_attention: false}, // Tier 5: 磁盘曾出错 (warning)
    plan: {quota_bytes: 1000, usage_bytes: 910}, // Tier 4: 流量 91% (warning)
    state: {collected_at: now-1000, cpu_percent: 20, ram_percent: 30, disk_percent: 40},
    resources: {known: true, stale: false, collected_at: now, max_age_ms: 60000, cpu_percent: 93, ram_percent: 95, disk_percent: 94, disk_usage_alert: {mount: '/', percent: 94, text: '/ 94%'}}, // Tier 3
    network: {known: true, active: true, monitored: true, expires_at: now + 60000}, // Tier 2 (danger)
    system_attention: {
      time: true, // Tier 2 (warning): 时间未同步
      service: true, // Tier 2 (danger): 服务异常
      items: [
        {kind: 'time', item: 'ntp', level: 'warning', detail: 'NTP 未同步'},
        {kind: 'service', item: 'nginx.service', level: 'danger', detail: 'nginx.service failed'},
      ],
    },
  });
  assert.deepEqual(Compact.alerts(overloaded, {server, now}), [
    {text: '服务异常', tone: 'danger'},
    {text: '网络异常', tone: 'danger'},
    {text: '时间未同步', tone: 'warning'},
    {text: '磁盘将满', tone: 'warning'},
    {text: 'CPU 吃紧', tone: 'warning'},
    {text: '内存吃紧', tone: 'warning'},
    {text: '流量 91%', tone: 'warning'},
    {text: '磁盘曾出错', tone: 'warning'},
    {text: '逾期 2 天', tone: 'danger'},
    {text: '待重启', tone: 'warning'},
    {text: '待升级', tone: 'muted'},
  ]);

  // Renewal due_soon: today vs N days.
  assert.deepEqual(Compact.alerts(healthy({renewal: {type: 'due_soon', days: 0}}), {server, now}), [{text: '今天续费', tone: 'warning'}]);
  assert.deepEqual(Compact.alerts(healthy({renewal: {type: 'due_soon', days: 5}}), {server, now}), [{text: '5 天后续费', tone: 'warning'}]);

  // Stale resources do not trigger Tier 3 alerts.
  assert.deepEqual(
    Compact.alerts(healthy({resources: {known: true, stale: true, collected_at: now, cpu_percent: 99, ram_percent: 99, disk_percent: 99}}), {server, now}),
    []
  );
});
