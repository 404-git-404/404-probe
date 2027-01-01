// v1.8.5 GM-S1 unit & browser acceptance suite (synthetic fixtures, production CSP enabled):
// Covers:
// 1. Management.planPayload & planSectionPayload null / non-object safety.
// 2. Null-plan safety across PlanUnits, Card, PlanRenewal, DashboardModel, CardMetrics, BannerView.
// 3. No-plan agent (plan === null) browser flows:
//    - Details -> Management -> Country override select 'CH' (PUT 200) -> '瑞士 CH · 手动设置' (overview + management + card flag).
//    - Clear override '' -> PUT returns 204 No Content (exact server contract) -> no null error, returns to automatic '德国 DE · 自动识别'.
//    - YouTube manual region select & clear on no-plan agent.
//    - Country re-identify button on no-plan agent.
//    - Edit plan dialog & Renewal dialog on no-plan agent.
// Set V185_GM_S1_SCREENS to a folder to also write screenshots.
'use strict';
const {test, before, after} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');

global.AgentState = require('../web/static/agent-state.js');
const Management = require('../web/static/management.js');
const PlanUnits = require('../web/static/plan-units.js');
const Card = require('../web/static/card.js');
const CardMetrics = require('../web/static/card-metrics.js');
const PlanRenewal = require('../web/static/plan-renewal.js');
const DashboardModel = require('../web/static/dashboard-model.js');

const screensDir = process.env.V185_GM_S1_SCREENS || '';
const PROD_CSP = "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";

let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

async function capture(page, name, locator = null) {
  if (!screensDir) return;
  fs.mkdirSync(screensDir, {recursive: true});
  await page.evaluate(() => document.fonts.ready);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const outPath = path.join(screensDir, `${name}.png`);
  if (locator) await locator.screenshot({path: outPath, animations: 'disabled'});
  else await page.screenshot({path: outPath, animations: 'disabled'});
}

function isEmptyPlanBody(body) {
  if (!body || typeof body !== 'object') return true;
  return Object.entries(body).every(([k, v]) => (k === 'cycle_count' ? !v : v === '' || v == null));
}

// ============================================================================
// Unit tests
// ============================================================================
test('v1.8.5 GM-S1 unit: planPayload, planSectionPayload, PlanUnits, Card, and models tolerate null plan', () => {
  const p = Management.planPayload(null, {country_code_override: 'CH'});
  assert.equal(p.country_code_override, 'CH');
  assert.equal(p.traffic_mode, '');
  assert.equal(p.cycle_count, 0);
  assert.equal(Object.keys(p).length, 19);

  const secPlan = Management.planSectionPayload(null, 'plan', {currency: 'eur', renewal_price: '4.5', renewal_price_period: 'monthly'});
  assert.equal(secPlan.currency, 'EUR');
  assert.equal(secPlan.renewal_price, '4.5');
  assert.equal(secPlan.cycle_count, 0);

  const secQuotaOff = Management.planSectionPayload(null, 'quota', {}, {enabled: false});
  assert.equal(secQuotaOff.traffic_mode, '');
  assert.equal(secQuotaOff.timezone, 'UTC');

  assert.deepEqual(PlanUnits.open(null), {shown: {value: '', unit: 'GB'}, legacy: false, wire: {value: '', unit: ''}});
  assert.deepEqual(PlanUnits.payload(null, {quota_value: '1', quota_unit: 'TB'}, true), {quota_value: '1', quota_unit: 'TB'});

  assert.equal(Card.hasCycle(null), false);
  assert.equal(Card.cycleDays(null, Date.now()), null);
  assert.equal(Card.cycleDays(undefined, Date.now()), null);
  assert.equal(Card.resetText(null), '未设置周期');
  assert.deepEqual(Card.basisMark(null), {mark: '', title: ''});
  assert.deepEqual(Card.basisMark(undefined), {mark: '', title: ''});

  assert.equal(CardMetrics.price(null), '未设价格');
  assert.equal(PlanRenewal.facts(null), 'null');

  const noPlanAgent = {
    agent_id: ID(0),
    name: 'No-Plan-Node',
    online: true,
    revoked: false,
    disabled_at: null,
    version: 'v1.8.5',
    country_code: 'DE',
    country_source: 'automatic',
    plan: null,
    renewal: null,
    state: {cpu_percent: 10, ram_percent: 20, disk_percent: 30, rx_rate: 100, tx_rate: 200, collected_at: Date.now()},
    traffic: {rx_total: 1000, tx_total: 2000, started_at: Date.now() - 86400000},
    dashboard_traffic: {known: false, stale: false, quota_state: 'none'},
    resources: {known: true, stale: false, cpu_percent: 10, ram_percent: 20, disk_percent: 30, collected_at: Date.now(), max_age_ms: 600000},
    network: {known: true, active: false, monitored: true},
  };
  assert.equal(Card.trafficView(noPlanAgent).bar.kind, 'none');
  assert.equal(Card.trafficDetail(noPlanAgent).reset, '未设置周期');
  const fl = DashboardModel.flags(noPlanAgent, {version: 'v1.8.5'});
  assert.equal(fl.traffic, false);
  assert.equal(fl.renewal, false);
});

// ============================================================================
// Browser tests (production CSP + real 200/204 server contract)
// ============================================================================
test('v1.8.5 GM-S1 browser: country override set and clear (200/204), YouTube region, re-identify, edit plan, renewal', async () => {
  const planPuts = [];
  const youtubeOps = [];
  let countryRefreshes = 0;
  let renewalPreviews = 0;

  let fixture;
  const f = await start({
    n: 4,
    handle: async ({req, res, url, body, json}) => {
      const m = /^\/api\/v1\/web\/agents\/([a-f0-9]{32})(.*)$/.exec(url.pathname);
      if (!m) return false;
      const agent = fixture.state.items.find(a => a.agent_id === m[1]);
      if (!agent) return false;
      const suffix = m[2];

      if (suffix === '/plan' && req.method === 'PUT') {
        planPuts.push(body);
        if (isEmptyPlanBody(body)) {
          agent.plan = null;
          agent.renewal = null;
          agent.country_code = agent._auto_country;
          agent.country_source = 'automatic';
          res.writeHead(204, {'Cache-Control': 'no-store'});
          res.end();
          return true;
        }
        const saved = {agent_id: agent.agent_id, ...body};
        agent.plan = saved;
        if (saved.country_code_override) {
          agent.country_code = saved.country_code_override;
          agent.country_source = 'manual';
        } else {
          agent.country_code = agent._auto_country;
          agent.country_source = 'automatic';
        }
        const renewal = saved.renewal_date ? agent.renewal : {type: 'none'};
        agent.renewal = renewal;
        json({...saved, renewal});
        return true;
      }

      if (suffix === '/youtube-region' && (req.method === 'PUT' || req.method === 'DELETE')) {
        const region = req.method === 'PUT' ? (body?.region || '') : '';
        youtubeOps.push({method: req.method, region});
        agent.google_status = {...(agent.google_status || {}), manual_region: region};
        json({region});
        return true;
      }

      if (suffix === '/country-code/refresh' && req.method === 'POST') {
        countryRefreshes++;
        const op = {operation_id: 'a'.repeat(32), status: 'requested', requested_at: Date.now()};
        agent.country_code_lookup_operation = op;
        json(op, 202);
        return true;
      }

      if (suffix === '/plan/renewal/preview' && req.method === 'POST') {
        renewalPreviews++;
        json({eligible: false, reason: agent.plan ? 'date_missing' : 'plan_missing', edit_plan: true});
        return true;
      }

      return false;
    },
  });
  fixture = f;

  // Configure agent 0 as a clean no-plan agent with automatic country DE.
  const target = f.state.items[0];
  target.name = 'NoPlan-DE-Node';
  target.plan = null;
  target.renewal = null;
  target.traffic = {known: false, stale: false, quota_state: 'none'};
  target.country_code = 'DE';
  target.country_source = 'automatic';
  target._auto_country = 'DE';
  target.country_lookup_enabled = true;
  target.youtube_check_enabled = true;
  target.google_status = {
    supported: true, pending: false, checked_at: Date.now(), next_due_at: Date.now() + 86400000,
    manual_region: '', result: {youtube: {status: 'not_cn', region: 'DE'}},
  };
  const paid = f.state.items[1];
  const paidRenewal = {type: 'upcoming', days: 10};
  Object.assign(paid, {
    plan: Management.planPayload({
      currency: 'USD', renewal_price: '12.50', renewal_price_period: 'monthly',
      renewal_date: '2027-01-01', timezone: 'UTC', country_code_override: 'CH',
    }),
    renewal: paidRenewal,
    country_code: 'CH',
    country_source: 'manual',
    _auto_country: 'DE',
    country_lookup_enabled: true,
  });

  const context = await browser.newContext({viewport: {width: 1440, height: 900}, locale: 'zh-CN'});
  const page = await context.newPage();
  const pageErrors = [];
  const cspViolations = [];
  page.on('pageerror', err => pageErrors.push(err.message));

  await context.route('**/*', async route => {
    const u = new URL(route.request().url());
    if (u.origin !== f.base) return route.abort();
    if (u.pathname === '/' || u.pathname.endsWith('.html')) {
      const resp = await route.fetch();
      const headers = {...resp.headers(), 'content-security-policy': PROD_CSP};
      return route.fulfill({response: resp, headers});
    }
    return route.continue();
  });

  await page.addInitScript(() => {
    localStorage.setItem('404-probe.theme.v1', 'dark');
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', e => window.__csp.push(e.violatedDirective));
  });

  try {
    await page.goto(f.base, {waitUntil: 'domcontentloaded'});
    await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() && agents.size === 4);
    await page.evaluate(() => {
      window.planCommits = {};
      const finishMutation = agentState.finishMutation;
      agentState.finishMutation = (token, patch) => {
        const committed = finishMutation(token, patch);
        if (committed && patch && Object.hasOwn(patch, 'plan')) window.planCommits[token.id] = patch;
        return committed;
      };
    });

    // Confirm initial state on card: plan is null, country is DE automatic
    const initialFlag = await page.locator(`.agent-card[data-agent-id="${target.agent_id}"] .country-mark`).getAttribute('data-country-code');
    assert.equal(initialFlag, 'DE');

    // Open details -> Management tab
    await page.locator(`.agent-card[data-agent-id="${target.agent_id}"] .detail-toggle`).click();
    await page.locator('#details-tab-management').click();
    const countrySelect = page.locator('#device-details select[data-focus-key="detail-country"]');
    await countrySelect.waitFor({state: 'visible'});
    await page.waitForFunction(() => {
      const s = document.querySelector('#device-details select[data-focus-key="detail-country"]');
      return s && !s.disabled;
    });

    // 1. Select 'CH' (Switzerland) on a plan === null agent
    await countrySelect.selectOption('CH');
    await page.waitForFunction(id => {
      const a = agents.get(id);
      return a?.plan?.country_code_override === 'CH' && a?.country_code === 'CH' && a?.country_source === 'manual';
    }, target.agent_id);

    assert.equal(planPuts.length, 1);
    assert.equal(planPuts[0].country_code_override, 'CH');
    assert.equal(planPuts[0].traffic_mode, '');
    assert.equal(planPuts[0].cycle_count, 0);

    const manageTextAfterSet = await page.locator('#device-details #details-pane-management').innerText();
    assert.match(manageTextAfterSet, /瑞士 CH · 手动设置/);
    const statusAfterSet = await page.locator('#device-details .country-lookup-controls [role="status"]').innerText();
    assert.doesNotMatch(statusAfterSet, /Cannot read properties of null/);
    assert.match(statusAfterSet, /已手动设置/);
    assert.equal(await page.locator('#device-details .country-lookup-controls [role="status"]').getAttribute('data-attention'), 'false');

    await capture(page, 'country-manual-ch-management', page.locator('#device-details'));

    // Verify Overview tab also shows '瑞士 CH · 手动设置'
    await page.locator('#details-tab-overview').click();
    const overviewAfterSet = await page.locator('#device-details #details-pane-overview').innerText();
    assert.match(overviewAfterSet, /瑞士 CH · 手动设置/);
    await capture(page, 'country-manual-ch-overview', page.locator('#device-details'));

    // Verify card flag updated to CH (manual)
    const manualFlag = await page.locator(`.agent-card[data-agent-id="${target.agent_id}"] .country-mark`).getAttribute('data-country-code');
    assert.equal(manualFlag, 'CH');

    // 2. Clear country override back to '' (automatic) -> server responds HTTP 204 No Content
    await page.locator('#details-tab-management').click();
    await countrySelect.selectOption('');
    await page.waitForFunction(id => {
      const a = agents.get(id);
      return a?.plan === null && a?.renewal === null && a?.country_code === 'DE' && a?.country_source === 'automatic';
    }, target.agent_id);

    assert.equal(planPuts.length, 2);
    assert.equal(planPuts[1].country_code_override, '');
    assert.equal(planPuts[1].cycle_count, 0);
    assert.deepEqual(await page.evaluate(id => window.planCommits[id], target.agent_id), {
      plan: null, renewal: null, country_code: 'DE', country_source: 'automatic',
    });

    const manageTextAfterClear = await page.locator('#device-details #details-pane-management').innerText();
    assert.match(manageTextAfterClear, /德国 DE · 自动识别/);
    assert.doesNotMatch(manageTextAfterClear, /Cannot read properties of null/);
    const statusAttentionAfterClear = await page.locator('#device-details .country-lookup-controls [role="status"]').getAttribute('data-attention');
    assert.equal(statusAttentionAfterClear, 'false');

    await capture(page, 'country-cleared-auto-management', page.locator('#device-details'));

    await page.locator('#details-tab-overview').click();
    const overviewAfterClear = await page.locator('#device-details #details-pane-overview').innerText();
    assert.match(overviewAfterClear, /德国 DE/);
    assert.doesNotMatch(overviewAfterClear, /手动设置/);

    // Verify card flag restored to DE
    const restoredFlag = await page.locator(`.agent-card[data-agent-id="${target.agent_id}"] .country-mark`).getAttribute('data-country-code');
    assert.equal(restoredFlag, 'DE');

    // 3. YouTube manual region select & clear on plan === null agent
    await page.locator('#details-tab-management').click();
    const ytSelect = page.locator('#device-details select[data-focus-key="detail-youtube-region"]');
    await ytSelect.selectOption('JP');
    await page.waitForFunction(id => agents.get(id)?.google_status?.manual_region === 'JP', target.agent_id);
    assert.deepEqual(youtubeOps[0], {method: 'PUT', region: 'JP'});
    await page.locator('#device-details #details-pane-management').getByText('手动设置：日本 JP',{exact:false}).waitFor();
    const manageAfterYT = await page.locator('#device-details #details-pane-management').innerText();
    assert.match(manageAfterYT, /手动设置：日本 JP/);

    await ytSelect.selectOption('');
    await page.waitForFunction(id => !agents.get(id)?.google_status?.manual_region, target.agent_id);
    assert.deepEqual(youtubeOps[1], {method: 'DELETE', region: ''});

    // 4. Country "重新识别" button on plan === null agent
    await page.locator('#device-details .country-lookup-controls button').click();
    const confirmDialog = page.locator('#action-confirm');
    await confirmDialog.waitFor({state: 'visible'});
    await confirmDialog.locator('button.primary-action').click();
    await page.waitForFunction(() => document.querySelector('#device-details .country-lookup-controls [role="status"]')?.textContent?.includes('排队中'));
    assert.equal(countryRefreshes, 1);

    // 5. Edit plan dialog on plan === null agent
    await page.locator('#details-tab-overview').click();
    await page.locator('#device-details button[data-focus-key="detail-plan"]').click();
    const planDialog = page.locator('#plan-dialog');
    await planDialog.waitFor({state: 'visible'});
    await page.locator('#plan-dismiss').click();
    await planDialog.waitFor({state: 'hidden'});

    // 6. Renewal dialog on plan === null agent
    await page.locator('#device-details button[data-focus-key="detail-renewal"]').click();
    const renewalDialog = page.locator('#renewal-dialog');
    await renewalDialog.waitFor({state: 'visible'});
    await page.waitForFunction(() => document.querySelector('#renewal-detail')?.textContent?.includes('尚未设置套餐'));
    assert.equal(renewalPreviews, 1);
    await capture(page, 'no-plan-renewal-dialog', renewalDialog);
    await page.locator('#renewal-dismiss').click();
    await renewalDialog.waitFor({state: 'hidden'});

    // Clearing only the country override must preserve the paid plan and renewal.
    await page.keyboard.press('Escape');
    await page.locator('#device-details').waitFor({state: 'hidden'});
    await page.locator(`.agent-card[data-agent-id="${paid.agent_id}"] .detail-toggle`).click();
    await page.locator('#details-tab-management').click();
    const paidPlan = {...paid.plan, country_code_override: ''};
    const putResponse = page.waitForResponse(response =>
      new URL(response.url()).pathname === `/api/v1/web/agents/${paid.agent_id}/plan` &&
      response.request().method() === 'PUT');
    await countrySelect.selectOption('');
    const response = await putResponse;
    assert.equal(response.status(), 200);
    assert.deepEqual(await response.json(), {agent_id: paid.agent_id, ...paidPlan, renewal: paidRenewal});
    await page.waitForFunction(id => {
      const a = agents.get(id);
      return a?.plan?.country_code_override === '' && a?.country_code === 'DE' && a?.country_source === 'automatic';
    }, paid.agent_id);
    const paidState = await page.evaluate(id => {
      const {plan, renewal} = agents.get(id);
      return {plan, renewal};
    }, paid.agent_id);
    for (const [key, value] of Object.entries(paidPlan)) assert.equal(paidState.plan[key], value, key);
    assert.deepEqual(paidState.renewal, paidRenewal);
    assert.deepEqual(planPuts[2], paidPlan);
    assert.deepEqual(await page.evaluate(id => window.planCommits[id], paid.agent_id), {
      plan: {agent_id: paid.agent_id, ...paidPlan, renewal: paidRenewal},
      country_code: 'DE', country_source: 'automatic',
    });

    // Close details and check list/banner view with plan === null
    await page.keyboard.press('Escape');
    await page.locator('#device-details').waitFor({state: 'hidden'});
    await page.locator('button[data-view="list"]').click();
    await page.waitForFunction(() => document.querySelector('.banner-row'));
    const listRowText = await page.locator(`.banner-row[data-agent-id="${target.agent_id}"]`).innerText();
    assert.match(listRowText, /未设套餐/);

    const csp = await page.evaluate(() => window.__csp);
    cspViolations.push(...csp);
    assert.deepEqual(pageErrors, [], `unexpected pageerrors: ${pageErrors.join('; ')}`);
    assert.deepEqual(cspViolations, [], `unexpected CSP violations: ${cspViolations.join('; ')}`);
  } finally {
    await context.close();
    f.close();
  }
});
