'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

const minute = 60000;
const day = 1440 * minute;
const now = Date.UTC(2026, 11, 29, 8, 43);
const records = [
  [0.5, 17, 'shutdown'],
  [8, 92, 'power_loss'],
  [10, 2, 'panel_reboot'],
  [14, 3, 'network'],
  [18, 6, 'agent_stopped'],
  [26, 4, ''],
].map(([days, minutes, reason]) => ({
  started_at: now - days * day,
  ended_at: now - days * day + minutes * minute,
  duration_ms: minutes * minute,
  reason,
}));
const history = {
  count: records.length, total_ms: records.reduce((sum, item) => sum + item.duration_ms, 0),
  short_count: 4, panel_count: 2, offline: false, details: records,
};
const ongoing = {
  ...history, count: history.count + 1, total_ms: history.total_ms + 12 * minute, offline: true,
  details: [{started_at: now - 12 * minute, ended_at: null, duration_ms: 12 * minute, reason: ''}, ...records],
};
const empty = {count: 0, total_ms: 0, short_count: 0, panel_count: 0, offline: false, details: []};
const pathFor = n => '/api/v1/web/agents/' + ID(n) + '/outages';
const outageBox = page => page.getByRole('region', {name: '离线记录', exact: true});
const outageRows = page => outageBox(page).locator('.details-outage-row');
const screenshotDir = process.env.BT_OUT && path.join(process.env.BT_OUT, 'v210-cx-s4-screens');
let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function scenario(t, {theme = 'dark', width = 1440, answer} = {}) {
  const fixture = await open(browser, {
    n: 4, theme, width, height: 900,
    handle: async ({url, json, fail}) => {
      if (!url.pathname.endsWith('/outages')) return false;
      if (answer && await answer({url, json, fail})) return true;
      json(url.pathname === pathFor(0) ? history : url.pathname === pathFor(3) ? ongoing : empty);
      return true;
    },
  });
  t.after(async () => {
    try { assert.deepEqual(fixture.errors, []); }
    finally { await fixture.close(); }
  });
  fixture.page.setDefaultTimeout(10000);
  return fixture;
}

async function show(page, id, tab = 'overview') {
  await page.evaluate(({id, tab}) => deviceDetails.open(id, tab), {id: ID(id), tab});
}

async function screenshot(page, filename, mobile = false) {
  const box = outageBox(page);
  await box.scrollIntoViewIfNeeded();
  if (!screenshotDir) return;
  fs.mkdirSync(screenshotDir, {recursive: true});
  const target = mobile ? page : page.locator('#device-details');
  await target.screenshot({path: path.join(screenshotDir, filename + '.png'), animations: 'disabled'});
}

for (const theme of ['dark', 'light']) {
  test(theme + ' overview renders and captures all three outage states', async t => {
    const {page, f} = await scenario(t, {theme});
    assert.equal(await page.locator('html').getAttribute('data-theme'), theme);
    assert.equal(f.requests.filter(r => r.path.endsWith('/outages')).length, 0);
    await show(page, 0, 'hardware');
    await page.getByRole('tab', {name: '硬件', exact: true}).waitFor();
    assert.equal(f.requests.filter(r => r.path.endsWith('/outages')).length, 0);
    await page.getByRole('tab', {name: '概览', exact: true}).click();
    await outageBox(page).getByText('正常关机', {exact: true}).waitFor();
    assert.match(await outageBox(page).locator('.details-outage-summary').innerText(), /离线 6 次，共 2 小时 4 分钟/);
    assert.equal(await outageRows(page).count(), 5);
    assert.match(await outageBox(page).locator('.details-outage-footer').innerText(), /4 次不到 1 分钟.*面板自己停过 2 次/s);
    assert.ok(await outageBox(page).evaluate(box => {
      const overview = box.parentElement.querySelector('.details-overview');
      return box === box.parentElement.lastElementChild && box.offsetWidth === overview.offsetWidth;
    }));
    await screenshot(page, theme + '-history');
    await outageBox(page).getByRole('button', {name: '查看全部'}).click();
    assert.equal(await outageRows(page).count(), 6);
    assert.equal(await outageBox(page).getByRole('button', {name: '收起'}).getAttribute('aria-expanded'), 'true');
    assert.ok(await outageBox(page).getByText('升级到新版以前的记录', {exact: true}).isVisible());
    await outageBox(page).getByRole('button', {name: '收起'}).click();
    assert.equal(await outageRows(page).count(), 5);

    await show(page, 3);
    await outageBox(page).getByText('还没恢复', {exact: true}).waitFor();
    assert.match(await outageRows(page).first().innerText(), /08:31 — 现在.*已 12 分钟.*还没恢复.*恢复后才能判断原因/s);
    await screenshot(page, theme + '-ongoing');

    await show(page, 1);
    await outageBox(page).getByText('没有离线过', {exact: true}).waitFor();
    assert.equal(await outageRows(page).count(), 0);
    assert.equal(await outageBox(page).locator('.details-outage-footer').isVisible(), false);
    await screenshot(page, theme + '-empty');
  });
}

test('failure is local, retry works, and a delayed former Agent cannot overwrite a switch', async t => {
  let attempts = 0;
  let releaseLate, markWaiting;
  const holdLate = new Promise(resolve => { releaseLate = resolve; });
  const waiting = new Promise(resolve => { markWaiting = resolve; });
  t.after(releaseLate);
  const {page} = await scenario(t, {answer: async ({url, json, fail}) => {
    if (url.pathname === pathFor(0) && ++attempts === 1) {
      fail('unavailable', 503);
      return true;
    }
    if (url.pathname === pathFor(2)) {
      markWaiting();
      await holdLate;
      json(ongoing);
      return true;
    }
    return false;
  }});
  // Deliver the older response even after the UI cancels the previous read.
  await page.evaluate(() => {
    const networkFetch = window.fetch;
    window.fetch = (url, options) => networkFetch(url, String(url).endsWith('/outages') ?
      {...options, signal: undefined} : options);
  });
  await show(page, 0);
  await outageBox(page).getByText('读取失败', {exact: true}).waitFor();
  assert.ok(await page.locator('#details-pane-overview .details-metrics').isVisible());
  await outageBox(page).getByRole('button', {name: '重试', exact: true}).click();
  await outageBox(page).getByText('正常关机', {exact: true}).waitFor();
  assert.equal(attempts, 2);

  await show(page, 2);
  await waiting;
  await show(page, 1);
  await outageBox(page).getByText('没有离线过', {exact: true}).waitFor();
  const late = page.waitForResponse(response => response.url().endsWith(pathFor(2)));
  releaseLate();
  await late;
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.ok(await outageBox(page).getByText('没有离线过', {exact: true}).isVisible());
  assert.equal(await outageRows(page).count(), 0);
});

test('the open overview refreshes after offline and online updates', async t => {
  let body = history;
  const {page, f} = await scenario(t, {answer: ({url, json}) => {
    if (url.pathname !== pathFor(0)) return false;
    json(body);
    return true;
  }});
  await show(page, 0);
  await outageBox(page).getByText('正常关机', {exact: true}).waitFor();
  body = ongoing;
  Object.assign(f.state.items[0], {online: false, last_seen: Date.now() - 13 * minute});
  await page.evaluate(() => refresh());
  await outageBox(page).getByText('还没恢复', {exact: true}).waitFor();
  body = history;
  Object.assign(f.state.items[0], {online: true, last_seen: Date.now() + 1000});
  f.publish('agent', {agent_id: ID(0), online: true, last_seen: f.state.items[0].last_seen});
  await outageBox(page).getByText('还没恢复', {exact: true}).waitFor({state: 'detached'});
  assert.equal(f.requests.filter(r => r.path === pathFor(0)).length, 3);
});

test('390px overview puts the reason below the timestamp and duration', async t => {
  const {page} = await scenario(t, {width: 390});
  await show(page, 3);
  await outageBox(page).getByText('还没恢复', {exact: true}).waitFor();
  const layout = await outageRows(page).first().evaluate(row => {
    const [time, duration, reason] = [...row.children].map(el => el.getBoundingClientRect());
    return {wrapped: reason.top > time.top && reason.top > duration.top, overflow: row.scrollWidth > row.clientWidth};
  });
  assert.deepEqual(layout, {wrapped: true, overflow: false});
  await screenshot(page, 'dark-390-ongoing', true);
});
