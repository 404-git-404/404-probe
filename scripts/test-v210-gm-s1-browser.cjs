'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {launch, open, ID} = require('./lib/v11-panel-fixture.cjs');

const screensDir = process.env.V210_GM_S1_SCREENS || '';
let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

const settle = page => page.waitForFunction(() => !renderFrame);
const compactCard = (page, i) => page.locator(`.compact-card[data-agent-id="${ID(i)}"]`);
const compactIDs = page => page.locator('#agent-compact .compact-card').evaluateAll(ns => ns.map(n => n.dataset.agentId));
const bannerIDs = page => page.locator('#agent-list .banner-row').evaluateAll(ns => ns.map(n => n.dataset.agentId));
const fullCardIDs = page => page.locator('#agents .agent-card').evaluateAll(ns => ns.map(n => n.dataset.agentId));

async function capture(page, name, locator = null) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.mouse.move(0, 0);
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(screensDir, `${name}.png`);
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled'});
  else await page.screenshot({path: outPath, animations: 'disabled'});
}

async function ui(run, options = {}) {
  const f = await open(browser, {width: 1440, height: 960, ...options});
  try {
    await run(f);
    assert.deepEqual(f.errors, []);
  } finally {
    await f.close();
  }
}

test('three-view switch persists across reload, collapsed toggle cycles 3 views, and phone supports compact', async () => {
  await ui(async ({page}) => {
    const btns = page.locator('.panel-view-switch .dashboard-views button');
    assert.deepEqual(await btns.evaluateAll(ns => ns.map(n => [n.dataset.view, n.textContent])), [
      ['cards', '卡片'],
      ['compact', '简洁'],
      ['list', '列表'],
    ]);

    // Switch to compact and verify persistence after reload.
    await page.locator('[data-view=compact]').click();
    await settle(page);
    assert.equal(await page.locator('#agent-compact').isVisible(), true);
    assert.equal(await page.locator('#agents').isHidden(), true);
    assert.equal(await page.locator('.compact-card').count(), 28);
    assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem('404-probe.dashboard.v1')).viewMode), 'compact');

    await page.reload({waitUntil: 'domcontentloaded'});
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && !renderFrame);
    assert.equal(await page.locator('#agent-compact').isVisible(), true);
    assert.equal(await page.locator('[data-view=compact]').getAttribute('aria-pressed'), 'true');

    // Switch to list and back to cards.
    await page.locator('[data-view=list]').click();
    await page.locator('#agent-list').waitFor({state:'visible'});
    await settle(page);
    assert.equal(await page.locator('#agent-list').isVisible(), true);
    assert.equal(await page.locator('#agent-compact').isHidden(), true);
    await page.locator('[data-view=cards]').click();
    await settle(page);
    assert.equal(await page.locator('#agents').isVisible(), true);

    // Collapsed panel toggle cycles cards -> compact -> list -> cards with accurate icons and titles.
    await page.locator('#panel-collapse').click();
    const toggle = page.locator('#panel-view-toggle');
    const cycleSteps = [
      ['cards', '切换到简洁', '.view-icon-cards'],
      ['compact', '切换到列表', '.view-icon-compact'],
      ['list', '切换到卡片', '.view-icon-list'],
      ['cards', '切换到简洁', '.view-icon-cards'],
    ];
    for (let i = 0; i < cycleSteps.length; i++) {
      const [view, nextTip, iconClass] = cycleSteps[i];
      assert.equal(await toggle.getAttribute('data-current-view'), view);
      assert.equal(await toggle.getAttribute('title'), nextTip);
      assert.equal(await toggle.getAttribute('aria-label'), nextTip);
      assert.equal(await toggle.locator(iconClass).isVisible(), true);
      if (i < cycleSteps.length - 1) {
        await toggle.click();
        await settle(page);
      }
    }

    // Mobile 390px: compact view works with no overflow; saved list falls back to compact.
    await page.locator('#panel-collapse').click();
    await page.locator('[data-view=compact]').click();
    await settle(page);
    await page.setViewportSize({width: 390, height: 844});
    await settle(page);
    assert.equal(await page.locator('#agent-compact').isVisible(), true);
    assert.equal(await page.locator('#agent-compact .compact-card').count(), 28);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);

    await page.locator('.m-top [aria-label="筛选和排序"]').click();
    const sheet = page.locator('#m-sheet-filter');
    await sheet.waitFor();
    assert.equal(await sheet.locator('[data-m-view=cards]').isVisible(), true);
    assert.equal(await sheet.locator('[data-m-view=compact]').isVisible(), true);
    assert.equal(await sheet.locator('[data-m-view=list]').count(), 0);
    await capture(page, 'mobile-view-switch', sheet);
    await sheet.locator('[data-m-view=cards]').click();
    await settle(page);
    assert.equal(await page.locator('#agents').isVisible(), true);
    await sheet.locator('[data-m-view=compact]').click();
    await settle(page);
    assert.equal(await page.locator('#agent-compact').isVisible(), true);
    await page.keyboard.press('Escape');

    await page.evaluate(() => {
      dashboardUI.preferences.value.viewMode = 'list';
      dashboardUI.preferences.save();
      render();
    });
    await settle(page);
    assert.equal(await page.locator('#agent-compact').isVisible(), true);
    assert.equal(await page.locator('#agent-list').isHidden(), true);
  });
});

test('compact view: groups, collapse, filter, empty state, offline/paused/unknown/stale, equal height, details focus, flags loaded, no card history', async () => {
  await ui(async ({page, f}) => {
    const now = Date.now();
    // Seed diverse states on items 0..6
    const [a0, a1, a2, a3, a4, a5, a6] = f.state.items;
    a0.name = 'BERO-DE-9950';
    a0.country_code = 'DE';
    a0.resources = {...a0.resources, cpu_percent: 28, ram_percent: 45, disk_percent: 94, disk_usage_alert: {mount: '/', percent: 94, text: '/ 94%'}};
    a0.state = {...a0.state, cpu_percent: 28, ram_percent: 45, disk_percent: 94, rx_rate: 1250000, tx_rate: 480000};
    a0.renewal = {type: 'due_soon', days: 5};

    a1.name = 'Tokyo-Edge-1';
    a1.country_code = 'JP';
    a1.resources = {...a1.resources, cpu_percent: 92, ram_percent: 55, disk_percent: 40};
    a1.state = {...a1.state, cpu_percent: 92, ram_percent: 55, disk_percent: 40};
    a1.plan = {...a1.plan, quota_bytes: 1000, usage_bytes: 910};
    a1.network = {known: true, active: true, monitored: true, expires_at: now + 600000};

    a2.name = 'HK-Stale-Node';
    a2.country_code = 'HK';
    a2.online = true;
    a2.resources = {...a2.resources, stale: true};
    a2.network = {known: true, active: false, monitored: true, expires_at: now + 600000};

    a3.name = 'Seattle-Offline';
    a3.country_code = 'US';
    a3.online = false;
    a3.disabled_at = null;
    a3.last_seen = now - 12 * 60000;
    a3.resources = {...a3.resources, stale: true};

    a4.agent_id = ID(900);
    a4.name = 'Waiting-First-Report';
    a4.country_code = 'SG';
    a4.online = false;
    a4.disabled_at = null;
    a4.state = null;
    a4.last_seen = null;
    a4.resources = {known: false};

    a5.name = 'Paused-Node';
    a5.country_code = 'NL';
    a5.online = false;
    a5.disabled_at = now - 60000;
    a5.resources = {...a5.resources, stale: true};

    a6.name = 'Amsterdam-Proxy-Long-Name-Very-Long-Hostname';
    a6.country_code = 'NL';
    a6.system_update = {reboot_required: true};
    a6.network = {known: true, active: false, monitored: true, expires_at: now + 600000};

    f.requests.length = 0;
    await page.evaluate(() => dashboardData.reload());
    await settle(page);

    // Compact view does NOT mount full cards and issues NO latency/traffic card history requests.
    assert.equal(await page.locator('#agents .agent-card').count(), 0);
    assert.equal(f.requests.some(r => /\/(network-quality|resources\/history)|\/api\/v1\/web\/batch/.test(r.path)), false);

    // Flags really loaded as <img> from /vendor/flag-icons/4x3/*.svg.
    const flagStats = await page.locator('#agent-compact img.country-flag').evaluateAll(imgs =>
      imgs.map(img => ({src: img.getAttribute('src'), complete: img.complete, w: img.naturalWidth}))
    );
    assert(flagStats.length >= 20);
    for (const st of flagStats) {
      assert.match(st.src || '', /^\/vendor\/flag-icons\/4x3\/[a-z]{2}\.svg$/);
      assert.equal(st.complete, true);
      assert(st.w > 0, `flag image must load: ${st.src}`);
    }

    // Stale online card displays "—" for CPU/RAM/Disk and rates.
    assert.deepEqual(
      await compactCard(page, 2).locator('.compact-meter-val').allTextContents(),
      ['—', '—', '—']
    );
    assert.equal(await compactCard(page, 2).locator('.compact-rx').textContent(), '↓ —');
    assert.equal(await compactCard(page, 2).locator('.compact-tx').textContent(), '↑ —');

    // Offline, paused, unknown: row 2 hidden, row 3 shows status text, reminder stays full opacity.
    assert.equal(await compactCard(page, 3).locator('.compact-meters').isVisible(), false);
    assert.match(await compactCard(page, 3).locator('.compact-last').textContent(), /^最后上报 12 分钟前$/);
    assert.equal(await compactCard(page, 3).locator('.compact-alert').textContent(), '离线');
    assert.equal(await compactCard(page, 3).locator('.compact-alert').evaluate(n => getComputedStyle(n).opacity), '1');
    assert(Number(await compactCard(page, 3).locator('.compact-head-main').evaluate(n => getComputedStyle(n).opacity)) < 1);

    assert.equal(await compactCard(page, 5).locator('.compact-meters').isVisible(), false);
    assert.equal(await compactCard(page, 5).locator('.compact-last').textContent(), '已暂停');
    assert.equal(await compactCard(page, 5).locator('.compact-alert').textContent(), '暂停');
    assert.equal(await compactCard(page, 5).locator('.compact-alert').evaluate(n => getComputedStyle(n).opacity), '1');

    assert.equal(await compactCard(page, 900).getAttribute('data-lifecycle'), 'unknown');
    assert.equal(await compactCard(page, 900).locator('.compact-meters').isVisible(), false);
    assert.equal(await compactCard(page, 900).locator('.compact-alert').isVisible(), false);
    assert.equal(await compactCard(page, 900).locator('.compact-last').textContent(), '等待首次上报');

    // Hovering reminder lists ALL alerts line by line.
    assert.equal(await compactCard(page, 1).locator('.compact-alert').textContent(), '网络异常');
    await compactCard(page, 1).locator('.compact-alert').hover();
    const tipLines = await page.locator('.compact-alert-tip .compact-alert-tip-line').allTextContents();
    assert.deepEqual(tipLines.slice(0, 3), ['网络异常', 'CPU 吃紧', '流量 91%']);
    await page.mouse.move(0, 0);

    // Every card has identical height, and toggling online <-> offline <-> paused keeps height unchanged!
    const heights = await page.locator('#agent-compact .compact-card').evaluateAll(ns => ns.map(n => n.getBoundingClientRect().height));
    const baseH = heights[0];
    for (const h of heights) assert(Math.abs(h - baseH) < 0.5, `card heights must match (${h} vs ${baseH})`);

    await page.evaluate(id => {
      const a = agents.get(id);
      a.online = false;
      a.last_seen = Date.now() - 180000;
      render(new Set([id]));
    }, ID(0));
    await settle(page);
    const offlineH = (await compactCard(page, 0).boundingBox()).height;
    assert(Math.abs(offlineH - baseH) < 0.5, `height changed on offline (${offlineH} vs ${baseH})`);

    await page.evaluate(id => {
      const a = agents.get(id);
      a.disabled_at = Date.now();
      render(new Set([id]));
    }, ID(0));
    await settle(page);
    const pausedH = (await compactCard(page, 0).boundingBox()).height;
    assert(Math.abs(pausedH - baseH) < 0.5, `height changed on paused (${pausedH} vs ${baseH})`);

    // Restore online for a0.
    await page.evaluate(id => {
      const a = agents.get(id);
      a.online = true;
      a.disabled_at = null;
      render(new Set([id]));
    }, ID(0));
    await settle(page);

    // Accessible name contains name, status, and alert; click & keyboard open details overview and restore focus.
    const label0 = await compactCard(page, 0).getAttribute('aria-label');
    assert.match(label0, /BERO-DE-9950/);
    assert.match(label0, /在线/);
    assert.match(label0, /磁盘将满/);

    await compactCard(page, 0).click();
    await page.locator('#device-details[open]').waitFor();
    assert.equal(await page.locator('#details-tab-overview').getAttribute('aria-selected'), 'true');
    await page.keyboard.press('Escape');
    await page.locator('#device-details[open]').waitFor({state: 'detached'});
    assert.equal(await compactCard(page, 0).evaluate(n => n === document.activeElement), true);

    // Keyboard Enter opens details and Escape returns focus.
    await compactCard(page, 1).focus();
    await page.keyboard.press('Enter');
    await page.locator('#device-details[open]').waitFor();
    assert.equal(await page.locator('#details-tab-overview').getAttribute('aria-selected'), 'true');
    await page.keyboard.press('Escape');
    await page.locator('#device-details[open]').waitFor({state: 'detached'});
    assert.equal(await compactCard(page, 1).evaluate(n => n === document.activeElement), true);

    // Grouping, collapsing, filtering, and empty state.
    await page.locator('#dashboard-all-groups').click();
    await settle(page);
    assert.equal(await page.locator('#agent-compact .dashboard-group-header:visible').count(), 3);
    await page.locator('#agent-compact .dashboard-group-header').first().click();
    await settle(page);
    assert.equal(await compactCard(page, 0).count(), 0);
    await page.locator('#agent-compact .dashboard-group-header').first().click();
    await settle(page);
    assert.equal(await compactCard(page, 0).count(), 1);

    await page.locator('#dashboard-search').fill('no-such-host-xyz');
    await settle(page);
    assert.equal(await page.locator('#agent-compact .compact-card').count(), 0);
    assert.equal(await page.locator('#empty').isVisible(), true);
    assert.equal(await page.locator('#empty').textContent(), '没有符合筛选的设备');
    await page.locator('#dashboard-search').clear();
    await settle(page);
  }, {preferences: {viewMode: 'compact'}});
});

test('sorting UI, system header plain text, late score resort, and resort preserves scroll, focus, and card face', async () => {
  let scoreReady = false;
  const scoreItems = {};
  for (let i = 0; i < 40; i++) {
    scoreItems[ID(i)] = {
      overall: {score: 50 + i, grade: i >= 30 ? 'S' : 'B', parts: [{key: 'resources', score: 70, performance: 500 + i * 50}]},
      network: {score: 80, grade: 'A', parts: []},
    };
  }
  await ui(async ({page}) => {
    // Dropdown options match exact order & labels; no system.
    const opts = await page.locator('#dashboard-sort option').evaluateAll(ns => ns.map(n => [n.value, n.textContent]));
    assert.deepEqual(opts, [
      ['name', '排序：名称'],
      ['performance', '排序：性能分'],
      ['score', '排序：综合评分'],
      ['cpu', '排序：CPU 使用率'],
      ['memory', '排序：内存使用率'],
      ['disk', '排序：磁盘使用率'],
      ['rate', '排序：实时网速'],
      ['traffic', '排序：套餐流量已用 %'],
      ['latency', '排序：延迟'],
      ['price', '排序：每月价格'],
      ['renewal', '排序：续费日期'],
      ['upgrade', '排序：待升级'],
    ]);

    // Direction tooltip reflects current and next order.
    await page.locator('#dashboard-sort').selectOption('cpu');
    await settle(page);
    assert.equal(await page.locator('#dashboard-direction').textContent(), '↓');
    assert.equal(await page.locator('#dashboard-direction').getAttribute('title'), '现在高的在前，点一下改成低的在前');
    await page.locator('#dashboard-direction').click();
    await settle(page);
    assert.equal(await page.locator('#dashboard-direction').textContent(), '↑');
    assert.equal(await page.locator('#dashboard-direction').getAttribute('title'), '现在低的在前，点一下改成高的在前');

    // List view: system header is plain text (no sort button).
    await page.locator('[data-view=list]').click();
    await settle(page);
    assert.equal(await page.locator('.banner-header [data-column=system] button').count(), 0);
    assert.equal((await page.locator('.banner-header [data-column=system]').textContent()).trim(), '系统');

    // Late score arrival immediately resorts performance & score sorts.
    await page.locator('[data-view=compact]').click();
    await page.locator('#dashboard-sort').selectOption('performance');
    await settle(page);
    const beforeScores = await compactIDs(page);
    scoreReady = true;
    await page.evaluate(async () => {
      // Trigger DeviceScores refresh immediately by resetting nextRead via reload call after score endpoint becomes ready.
      await fetch('/api/v1/web/scores');
    });
    // Call DeviceScores.refresh directly with a fresh clock if throttled:
    await page.evaluate(async () => {
      const origNow = performance.now.bind(performance);
      performance.now = () => origNow() + 60000;
      try {
        await DeviceScores.refresh(readJSON, () => {
          document.dispatchEvent(new Event('device-scores-changed'));
          render();
        });
      } finally {
        performance.now = origNow;
      }
    });
    await settle(page);
    const afterScores = await compactIDs(page);
    assert.notDeepEqual(afterScores, beforeScores);
    assert.equal(afterScores[0], ID(39));

    // Resort preserves scroll position and keyboard focus in compact view.
    await page.locator('#dashboard-sort').selectOption('cpu');
    await settle(page);
    await page.evaluate(() => window.scrollTo(0, 320));
    await page.waitForFunction(() => Math.abs(window.scrollY - 320) < 2);
    await compactCard(page, 10).evaluate(n => n.focus({preventScroll: true}));
    const compactScrollBefore = await page.evaluate(() => window.scrollY);
    assert(Math.abs(compactScrollBefore - 320) < 2, `compact pre-resort scrollY: ${compactScrollBefore}`);
    const compactOrderBefore = await compactIDs(page);
    await page.evaluate(() => {
      const realNow = Date.now;
      let i = 0;
      for (const a of agents.values()) {
        if (a.online) {
          const v = (i++ % 2 === 0) ? 95 - i : 10 + i;
          a.state.cpu_percent = v;
          a.resources.cpu_percent = v;
        }
      }
      Date.now = () => realNow() + 65000;
      try {
        renderDashboard(null);
      } finally {
        Date.now = realNow;
      }
    });
    const compactOrderAfter = await compactIDs(page);
    assert.notDeepEqual(compactOrderAfter, compactOrderBefore, 'compact order must actually change on resort');
    const compactAfter = await page.evaluate(() => ({
      scrollY: window.scrollY,
      focusedId: document.activeElement?.dataset?.agentId || '',
    }));
    assert(Math.abs(compactAfter.scrollY - 320) < 2, `compact scrollY drifted: ${compactAfter.scrollY}`);
    assert.equal(compactAfter.focusedId, ID(10));

    // Resort in full cards view preserves scroll position, focus, AND card expanded face B!
    await page.locator('[data-view=cards]').click();
    await page.waitForFunction(() => document.querySelectorAll('#agents .agent-card').length === 40 && !renderFrame);
    await page.locator(`.agent-card[data-agent-id="${ID(10)}"] .c7-flip`).click();
    assert.equal(await page.locator(`.agent-card[data-agent-id="${ID(10)}"] .c7-mod[data-module=machine]`).getAttribute('data-face'), 'B');
    await page.evaluate(() => window.scrollTo(0, 600));
    await page.waitForFunction(() => Math.abs(window.scrollY - 600) < 2);
    await page.locator(`.agent-card[data-agent-id="${ID(10)}"] .c7-flip`).evaluate(n => n.focus({preventScroll: true}));
    const cardsOrderBefore = await fullCardIDs(page);
    await page.evaluate(() => {
      const realNow = Date.now;
      let i = 0;
      for (const a of agents.values()) {
        if (a.online) {
          const v = 5 + ((i++ * 7) % 80);
          a.state.cpu_percent = v;
          a.resources.cpu_percent = v;
        }
      }
      Date.now = () => realNow() + 130000;
      try {
        renderDashboard(null);
      } finally {
        Date.now = realNow;
      }
    });
    assert.notDeepEqual(await fullCardIDs(page), cardsOrderBefore, 'cards order must actually change on resort');
    const cardsAfter = await page.evaluate(id => ({
      scrollY: window.scrollY,
      focusedCard: document.activeElement?.closest('.agent-card')?.dataset?.agentId || '',
      face: document.querySelector(`.agent-card[data-agent-id="${id}"] .c7-mod[data-module=machine]`)?.dataset?.face,
    }), ID(10));
    assert(Math.abs(cardsAfter.scrollY - 600) < 2, `cards scrollY drifted: ${cardsAfter.scrollY}`);
    assert.equal(cardsAfter.focusedCard, ID(10));
    assert.equal(cardsAfter.face, 'B');

    // View switch (cards -> compact) immediately resorts when values changed during freeze.
    await page.evaluate(id => {
      const a = agents.get(id);
      a.state.cpu_percent = 99.9;
      a.resources.cpu_percent = 99.9;
      render(new Set([id]));
    }, ID(25));
    await settle(page);
    assert.notEqual((await fullCardIDs(page))[0], ID(25));
    await page.locator('[data-view=compact]').click();
    await settle(page);
    assert.equal((await compactIDs(page))[0], ID(25));

    // Non-intrusive gate: recent interaction (<30s) blocks periodic resort, then idle (>=30s) allows it.
    await page.evaluate(id => {
      const a = agents.get(id);
      a.state.cpu_percent = 100;
      a.resources.cpu_percent = 100;
    }, ID(26));
    await page.mouse.move(200, 200);
    await page.evaluate(() => {
      const realNow = Date.now;
      // 65s since resort, but interaction happened right now -> wait: advance only 10s after interaction
      Date.now = () => realNow() + 10000;
      try {
        renderDashboard(null);
      } finally {
        Date.now = realNow;
      }
    });
    assert.equal((await compactIDs(page))[0], ID(25), 'must not resort within 60s/30s window');
    await page.evaluate(() => {
      const realNow = Date.now;
      Date.now = () => realNow() + 65000;
      try {
        renderDashboard(null);
      } finally {
        Date.now = realNow;
      }
    });
    assert.equal((await compactIDs(page))[0], ID(26), 'resorts once >=60s elapsed and >=30s idle');

    // List view periodic resort preserves scrollY and focus.
    await page.locator('[data-view=list]').click();
    await settle(page);
    await page.evaluate(() => window.scrollTo(0, 280));
    await page.waitForFunction(() => Math.abs(window.scrollY - 280) < 2);
    await page.locator(`.banner-row[data-agent-id="${ID(10)}"] .banner-name`).evaluate(n => n.focus({preventScroll: true}));
    const listOrderBefore = await bannerIDs(page);
    await page.evaluate(() => {
      const realNow = Date.now;
      let i = 0;
      for (const a of agents.values()) {
        if (a.online) {
          const v = 90 - ((i++ * 3) % 70);
          a.state.cpu_percent = v;
          a.resources.cpu_percent = v;
        }
      }
      Date.now = () => realNow() + 135000;
      try {
        renderDashboard(null);
      } finally {
        Date.now = realNow;
      }
    });
    assert.notDeepEqual(await bannerIDs(page), listOrderBefore, 'list order must actually change on resort');
    const listAfter = await page.evaluate(() => ({
      scrollY: window.scrollY,
      focusedRow: document.activeElement?.closest('.banner-row')?.dataset?.agentId || '',
    }));
    assert(Math.abs(listAfter.scrollY - 280) < 2, `list scrollY drifted: ${listAfter.scrollY}`);
    assert.equal(listAfter.focusedRow, ID(10));
  }, {
    n: 40,
    handle({url, json}) {
      if (url.pathname === '/api/v1/web/scores') {
        json(scoreReady ? {computed_at: 1700000000, server_now: 1700000000, items: scoreItems} : {computed_at: 0, items: {}});
        return true;
      }
      return false;
    },
  });
});

test('compact view with 200 devices: updating 1 device mutates only that card', async () => {
  await ui(async ({page, f}) => {
    await page.waitForFunction(() => document.querySelectorAll('#agent-compact .compact-card').length === 200 && !renderFrame);
    await page.evaluate(id => {
      window.__otherMutations = [];
      const sibling = document.querySelector(`.compact-card[data-agent-id="${id}"]`);
      window.__obs = new MutationObserver(ms => {
        window.__otherMutations.push(...ms.map(m => m.type));
      });
      window.__obs.observe(sibling, {attributes: true, childList: true, subtree: true, characterData: true});
    }, ID(1));

    f.publish('agent', {agent_id: ID(0), state: {...f.state.items[0].state, cpu_percent: 77, collected_at: Date.now()}});
    await page.waitForFunction(id => document.querySelector(`.compact-card[data-agent-id="${id}"] .compact-meter-val`)?.textContent === '77%', ID(0));
    await settle(page);
    assert.deepEqual(await page.evaluate(() => window.__otherMutations), []);
  }, {n: 200, preferences: {viewMode: 'compact'}});
});

async function updateAt(page, elapsed, flip = false) {
  await page.evaluate(({elapsed, flip}) => {
    if (flip) {
      const rows = [...document.querySelectorAll('#agent-compact .compact-card')];
      rows.forEach((row, i) => {
        const a = agents.get(row.dataset.agentId);
        a.resources.cpu_percent = a.state.cpu_percent = i;
      });
    }
    const realNow = Date.now;
    Date.now = () => realNow() + elapsed;
    try {
      renderDashboard();
    } finally {
      Date.now = realNow;
    }
  }, {elapsed, flip});
  await settle(page);
}

test('only a visible popup holds a due resort in real Chromium', async () => {
  await ui(async ({page}) => {
    const before = await compactIDs(page);
    await page.evaluate(() => {
      const tip = document.createElement('div');
      tip.id = 'review-tip';
      tip.setAttribute('role', 'tooltip');
      tip.textContent = '雷达图';
      const dialog = document.createElement('dialog');
      dialog.id = 'review-dialog';
      dialog.append(tip);
      document.body.append(dialog);
      dialog.showModal();
    });
    await updateAt(page, 61000, true);
    assert.deepEqual(await compactIDs(page), before, 'open detail holds the order');
    await page.evaluate(() => document.querySelector('#review-dialog').close());
    await updateAt(page, 62000);
    assert.notDeepEqual(await compactIDs(page), before, 'mounted tooltip inside a closed dialog must not block');
  }, {n: 12, preferences: {viewMode: 'compact', sort: 'cpu'}});
});

test('a held mouse selection and a touch long press defer a due resort until release and idle', async () => {
  await ui(async ({page, context}) => {
    const before = await compactIDs(page);
    await page.evaluate(() => {
      const text = document.createElement('p');
      text.id = 'review-select';
      text.textContent = '请选择这一行文字以检查自动排序';
      text.style.cssText = 'position:fixed;top:70px;left:30px;z-index:99999;background:white';
      document.body.append(text);
    });
    const target = await page.locator('#review-select').boundingBox();
    await page.mouse.move(target.x+3, target.y+target.height/2);
    await page.mouse.down();
    await page.mouse.move(target.x+80, target.y+target.height/2, {steps: 4});
    assert.equal(await page.evaluate(() => getSelection().isCollapsed), false);
    await updateAt(page, 61000, true);
    const duringSelection = await compactIDs(page);
    await page.mouse.up();
    assert.deepEqual(duringSelection, before, 'pointer is still selecting text after the idle threshold');
    await updateAt(page, 62000);
    const afterSelection = await compactIDs(page);
    assert.notDeepEqual(afterSelection, before, 'a completed selection can remain on screen');

    const cdp = await context.newCDPSession(page);
    await page.locator('#review-select').evaluate(node => { node.style.touchAction = 'none'; });
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [{x: target.x+10, y: target.y+5}]});
    await updateAt(page, 125000, true);
    const duringTouch = await compactIDs(page);
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchEnd', touchPoints: []});
    assert.deepEqual(duringTouch, afterSelection, 'touch stays active with no movement');
    await updateAt(page, 126000);
    assert.notDeepEqual(await compactIDs(page), afterSelection);
  }, {n: 12, preferences: {viewMode: 'compact', sort: 'cpu'}});
});

test('switching the saved list to its phone compact fallback immediately resorts', async () => {
  await ui(async ({page}) => {
    assert.notEqual((await bannerIDs(page))[0], ID(0));
    await page.evaluate(id => {
      const a = agents.get(id);
      a.resources.cpu_percent = a.state.cpu_percent = 100;
      render(new Set([id]));
    }, ID(0));
    await settle(page);
    assert.notEqual((await bannerIDs(page))[0], ID(0), 'order remains frozen before the resize');
    await page.setViewportSize({width: 390, height: 844});
    await page.locator('#agent-compact .compact-card').first().waitFor();
    await settle(page);
    assert.equal(await page.locator('#agent-compact .compact-card').first().getAttribute('data-agent-id'), ID(0));
  }, {n: 12, preferences: {viewMode: 'list', sort: 'cpu'}});
});

test('compact CPU and memory alerts and attention count use the same latest sample as meters', async () => {
  await ui(async ({page}) => {
    async function sample(cpu, ram) {
      await page.evaluate(({id, cpu, ram}) => {
        const a = agents.get(id);
        Object.assign(a, {
          online: true, disabled_at: null, startup_disk_failure: false, system_attention: null,
          system_update: null, system_checks: null, disk_alert: null,
          version: serverBuild.version, security_baseline: null, lost_contact_days: null,
          network: {known: true, active: false},
          dashboard_traffic: {}, plan: null, renewal: {},
        });
        const now = Date.now();
        a.resources = {known: true, collected_at: now-1000, cpu_percent: 30, ram_percent: 30, disk_percent: 30};
        a.state = {...a.state, collected_at: now, cpu_percent: cpu, ram_percent: ram, disk_percent: 30, host_health: null};
        render(new Set([id]));
      }, {id: ID(0), cpu, ram});
      await settle(page);
    }
    const card = compactCard(page, 0);
    const count = async () => Number(await page.locator('#overview-compact-health-num').textContent());
    await sample(89, 89);
    const initial = await count();
    assert.equal(await card.locator('.compact-alert').textContent(), '');

    await sample(91, 89);
    assert.equal(await card.locator('.compact-meter-val').first().textContent(), '91%');
    assert.equal(await card.locator('.compact-alert').textContent(), 'CPU 吃紧');
    assert.equal(await count(), initial+1);
    await capture(page, 'compact-live-cpu-alert');
    await sample(89, 91);
    assert.equal(await card.locator('.compact-meter-val').nth(1).textContent(), '91%');
    assert.equal(await card.locator('.compact-alert').textContent(), '内存吃紧');
    assert.equal(await count(), initial+1);
    await sample(89, 89);
    assert.equal(await card.locator('.compact-alert').isVisible(), false);
    assert.equal(await count(), initial);
  }, {n: 3, preferences: {viewMode: 'compact'}});
});

for (const [viewMode, group, row, control] of [
  ['cards', '#agents .dashboard-group', '.agent-card', '.c7-flip'],
  ['compact', '#agent-compact .compact-group', '.compact-card', null],
  ['list', '#agent-list .banner-group', '.banner-row', '.banner-name'],
]) {
  test(viewMode+' grouped resort preserves focus, nodes and scroll without moveBefore', async () => {
    await ui(async ({page}) => {
      const firstGroup = page.locator(group).first();
      await firstGroup.locator(row).nth(2).waitFor({state: 'attached'});
      const before = await page.evaluate(({group, row, control}) => {
        Element.prototype.moveBefore = undefined;
        const rows = [...document.querySelector(group).querySelectorAll(row)];
        const moved = rows.at(-1);
        const focused = control ? moved.querySelector(control) : moved;
        focused.focus({preventScroll: true});
        const a = agents.get(moved.dataset.agentId);
        a.resources.cpu_percent = a.state.cpu_percent = 100;
        const scroll = document.querySelector('#agent-list');
        if (scroll) scroll.scrollLeft = 150;
        window.scrollTo(0, 260);
        window.reviewGroup = {rows, focused};
        return {expected: a.agent_id, y: window.scrollY, left: scroll?.scrollLeft || 0};
      }, {group, row, control});
      assert.equal(before.y, 260);
      if (viewMode === 'list') assert.equal(before.left, 150);
      await updateAt(page, 65000);
      assert.deepEqual(await page.evaluate(({group, row}) => {
        const rows = [...document.querySelector(group).querySelectorAll(row)];
        return {
          first: rows[0].dataset.agentId,
          y: window.scrollY,
          left: document.querySelector('#agent-list')?.scrollLeft || 0,
          sameNodes: rows.length === reviewGroup.rows.length && rows.every(node => reviewGroup.rows.includes(node)),
          sameFocus: document.activeElement === reviewGroup.focused,
        };
      }, {group, row}), {first: before.expected, y: before.y, left: before.left, sameNodes: true, sameFocus: true});
    }, {width: 1050, height: 650, n: 48, preferences: {viewMode, sort: 'cpu', groups: ['__all_groups']}});
  });
}

test('compact reconciles a grouped layout across frames after data and direction change', async () => {
  await ui(async ({page}) => {
    const firstFrameCount = await page.evaluate(async id => {
      const now = performance.now.bind(performance);
      let simulatedWork = 0;
      performance.now = () => now()+(simulatedWork+=8);
      try {
        document.querySelector('[data-view=compact]').click();
        await new Promise(requestAnimationFrame);
        const firstCount = document.querySelectorAll('.compact-card').length;
        const fresh = agents.get(id);
        fresh.state.cpu_percent = fresh.resources.cpu_percent = 0;
        document.querySelector('#dashboard-direction').click();
        render(new Set([id]));
        return firstCount;
      } finally {
        performance.now = now;
      }
    }, ID(1));
    assert(firstFrameCount > 0 && firstFrameCount < 80, 'only part of the layout mounted in the first frame');
    await page.waitForFunction(() => !renderFrame && document.querySelectorAll('.compact-card').length === 80);
    const groups = await page.locator('.compact-group').evaluateAll(ns => ns.map(group =>
      [...group.querySelectorAll('.compact-card')].map(row => row.dataset.agentId)));
    assert.equal(groups.length, 3);
    assert.equal(groups[0][0], ID(1));
    assert.equal(new Set(groups.flat()).size, 80);
    assert.deepEqual(groups.map(ids => ids.length), [3, 2, 75]);
  }, {n: 80, preferences: {sort: 'cpu', groups: ['__all_groups']}});
});

test('compact card colors follow the active skin stylesheet', async () => {
  await ui(async ({page, context}) => {
    await context.route('**/skin.css*', route => route.fulfill({
      contentType: 'text/css',
      body: ':root[data-theme=light]{--color-card:#e9f2f6;--color-text:#18324e;--color-danger-text:#9b2820;--color-rate-down-text:#005e51;--color-chart-up:#603794}',
    }));
    await page.reload({waitUntil: 'domcontentloaded'});
    const card = compactCard(page, 1);
    await card.waitFor();
    assert.deepEqual(await card.evaluate(node => {
      const color = selector => getComputedStyle(node.querySelector(selector)).color;
      return [getComputedStyle(node).backgroundColor, color('.compact-name'), color('.compact-alert'), color('.compact-rx'), color('.compact-tx')];
    }), ['rgb(233, 242, 246)', 'rgb(24, 50, 78)', 'rgb(155, 40, 32)', 'rgb(0, 94, 81)', 'rgb(96, 55, 148)']);
    await capture(page, 'compact-custom-skin');
  }, {n: 12, theme: 'light', preferences: {viewMode: 'compact'}});
});

test('stationary Chromium pointer does not restart idle time while cards repaint', async () => {
  await ui(async ({page}) => {
    await page.mouse.move(430, 150);
    const before = await compactIDs(page);
    const lastMove = await page.evaluate(() => {
      window.reviewMoves = [];
      for (const type of ['pointermove', 'mousemove']) {
        document.addEventListener(type, e => reviewMoves.push([type, e.isTrusted, e.screenX, e.screenY]), true);
      }
      return dashboardUI.snapshot().lastInteractionAt;
    });
    for (let i = 0; i < 3; i++) {
      await page.evaluate(i => {
        const card = document.querySelector('.compact-card');
        card.style.pointerEvents = i % 2 ? '' : 'none';
        const a = agents.get(card.dataset.agentId);
        a.resources.cpu_percent = a.state.cpu_percent = 10+i;
        render(new Set([a.agent_id]));
      }, i);
      await settle(page);
      await page.evaluate(() => new Promise(requestAnimationFrame));
    }
    const layoutMoves = await page.evaluate(() => reviewMoves.length);
    await page.mouse.move(430, 150);
    const {moves, lastInteractionAt} = await page.evaluate(() => ({
      moves: reviewMoves, lastInteractionAt: dashboardUI.snapshot().lastInteractionAt,
    }));
    console.log(`stationary pointer in Chromium: ${layoutMoves} layout-only move events, ${moves.length-layoutMoves} events after sending the same coordinates`);
    assert(moves.slice(layoutMoves).some(([, trusted]) => trusted), 'Chromium delivered a trusted move at the same coordinates');
    assert.equal(lastInteractionAt, lastMove);
    await updateAt(page, 62000, true);
    assert.notDeepEqual(await compactIDs(page), before);
    await page.mouse.move(431, 150);
    assert((await page.evaluate(() => dashboardUI.snapshot().lastInteractionAt)) > lastMove);
  }, {n: 12, preferences: {viewMode: 'compact', sort: 'cpu'}});
});

test('a portaled disk tooltip with an unmounted anchor does not keep the order frozen', async () => {
  await ui(async ({page}) => {
    const before = await compactIDs(page);
    await page.evaluate(() => {
      const anchor = document.createElement('button');
      document.body.prepend(anchor);
      Card.showDiskTooltip(document, anchor, {rich: true, headline: '磁盘异常'});
      anchor.remove();
    });
    assert.equal(await page.locator('.disk-alert-tip').count(), 1);
    await updateAt(page, 61000, true);
    assert.equal(await page.locator('.disk-alert-tip').count(), 0);
    assert.notDeepEqual(await compactIDs(page), before);
  }, {n: 12, preferences: {viewMode: 'compact', sort: 'cpu'}});
});

test('leaving compact mode removes its tooltip scroll listener', async () => {
  await ui(async ({page}) => {
    await page.evaluate(() => {
      const add = window.addEventListener.bind(window), remove = window.removeEventListener.bind(window);
      const listeners = window.reviewCompactListeners = new Set();
      window.addEventListener = (name, listener, options) => {
        if (name === 'scroll' && /compact-view\.js/.test(new Error().stack)) listeners.add(listener);
        add(name, listener, options);
      };
      window.removeEventListener = (name, listener, options) => {
        listeners.delete(listener);
        remove(name, listener, options);
      };
    });
    await page.locator('[data-view=compact]').click();
    await compactCard(page, 3).waitFor();
    await compactCard(page, 3).locator('.compact-alert').hover();
    await page.locator('.compact-alert-tip').waitFor();
    assert.equal(await page.evaluate(() => reviewCompactListeners.size), 1);
    await page.locator('[data-view=cards]').evaluate(node => node.click());
    await settle(page);
    assert.equal(await page.locator('.compact-alert-tip').count(), 0);
    assert.equal(await page.evaluate(() => reviewCompactListeners.size), 0);
  }, {n: 12});
});

if (screensDir) {
  test('capture required v2.1.0 screenshots', async () => {
    const setupScene = async ({page, f}) => {
      const now = Date.now();
      const showcase = [
        {name: 'BERO-DE-9950', cc: 'DE', g: ID(100), cpu: 18, ram: 42, disk: 31, rx: 1450000, tx: 620000},
        {name: 'LAX-Main', cc: 'US', g: ID(100), cpu: 26, ram: 58, disk: 44, rx: 840000, tx: 310000},
        {name: 'LAX-Backup', cc: 'US', g: ID(100), cpu: 9, ram: 33, disk: 27, rx: 120000, tx: 95000, renewal: {type: 'due_soon', days: 5}},
        {name: 'Tokyo-Edge-1', cc: 'JP', g: ID(100), cpu: 93, ram: 64, disk: 49, rx: 2400000, tx: 1850000},
        {name: 'Tokyo-Edge-2', cc: 'JP', g: ID(100), cpu: 14, ram: 51, disk: 38, rx: 350000, tx: 220000, system_update: {reboot_required: true}},
        {name: 'HK-CMI', cc: 'HK', g: ID(100), cpu: 31, ram: 60, disk: 45, rx: 980000, tx: 740000, usage: 0.91},
        {name: 'SG-Relay', cc: 'SG', g: ID(101), cpu: 21, ram: 49, disk: 52, rx: 410000, tx: 280000, networkActive: true},
        {name: 'Nuremberg-Storage', cc: 'DE', g: ID(101), cpu: 12, ram: 37, disk: 94, rx: 520000, tx: 190000, diskAlert: true},
        {name: 'Seattle-Test', cc: 'US', g: ID(101), offline: true, lastSeen: now - 12 * 60000},
        {name: 'Osaka-Paused', cc: 'JP', g: ID(101), paused: true},
        {name: 'London-New', cc: 'GB', g: ID(101), unknown: true},
        {name: 'Amsterdam-Proxy-Long-Name', cc: 'NL', g: null, cpu: 19, ram: 44, disk: 39, rx: 630000, tx: 410000, renewal: {type: 'overdue', days: -2}},
        {name: 'Paris-Web', cc: 'FR', g: null, cpu: 25, ram: 53, disk: 41, rx: 320000, tx: 180000, version: 'v1.0.9'},
        {name: 'Seoul-Relay', cc: 'KR', g: null, cpu: 11, ram: 29, disk: 22, rx: 190000, tx: 140000, diskPastFault: true},
      ];
      f.state.items = f.state.items.slice(0, showcase.length);
      showcase.forEach((s, i) => {
        const a = f.state.items[i];
        a.name = s.name;
        a.country_code = s.cc;
        a.group_id = s.g;
        a.version = s.version || 'v1.0.10';
        a.online = !s.offline && !s.paused && !s.unknown;
        a.disabled_at = s.paused ? now - 3600000 : null;
        a.last_seen = s.unknown ? null : (s.lastSeen || now - 1000);
        a.network = {known: true, active: Boolean(s.networkActive), monitored: true, expires_at: now + 600000};
        a.renewal = s.renewal || {type: 'upcoming', days: 40};
        a.system_update = s.system_update || null;
        a.disk_alert = s.diskPastFault ? {active: [], last: {kind: 'fault', reason: 'write_error', started_at: now - 3600000, ended_at: now - 3500000}, count_30d: 1, needs_attention: false} : null;
        if (s.usage) a.plan = {...a.plan, quota_bytes: 1000, usage_bytes: Math.round(1000 * s.usage)};
        if (s.unknown) {
          a.agent_id = ID(901);
          a.state = null;
          a.resources = {known: false};
        } else if (s.offline || s.paused) {
          a.resources = {...a.resources, stale: true};
        } else {
          a.resources = {
            known: true, stale: false, collected_at: now, max_age_ms: 600000,
            cpu_percent: s.cpu, ram_percent: s.ram, disk_percent: s.disk,
            disk_usage_alert: s.diskAlert ? {mount: '/', percent: s.disk, text: `/ ${s.disk}%`} : null,
          };
          a.state = {...a.state, collected_at: now, cpu_percent: s.cpu, ram_percent: s.ram, disk_percent: s.disk, rx_rate: s.rx, tx_rate: s.tx};
        }
      });
      await page.evaluate(() => dashboardData.reload());
      await settle(page);
    };

    for (const theme of ['dark', 'light']) {
      await ui(async ctx => {
        await setupScene(ctx);
        await capture(ctx.page, `compact-1440-${theme}`);
        if (theme === 'dark') {
          await capture(ctx.page, 'panel-expanded-3views', ctx.page.locator('#dashboard-panel'));
          await ctx.page.locator('#panel-collapse').click();
          await settle(ctx.page);
          await capture(ctx.page, 'panel-collapsed-toggle', ctx.page.locator('#dashboard-panel'));
        }
      }, {width: 1440, height: 900, theme, n: 14, preferences: {viewMode: 'compact', groups: ['__all_groups']}});
    }

    await ui(async ctx => {
      await setupScene(ctx);
      await capture(ctx.page, 'compact-390-dark');
    }, {width: 390, height: 844, theme: 'dark', n: 14, preferences: {viewMode: 'compact', groups: ['__all_groups']}});
  });
}
