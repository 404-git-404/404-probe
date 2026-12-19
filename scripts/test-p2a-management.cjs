const test = require('node:test'), assert = require('node:assert/strict');
global.AgentState = require('../web/static/agent-state.js');
const Management = require('../web/static/management.js');
test('P2a production ISO catalog exactly matches protocol and code fallback retains missing current', () => {
  const source = require('node:fs').readFileSync(require('node:path').join(__dirname,'../internal/protocol/country.go'),'utf8');
  const codes = source.match(/isoAlpha2CountryCodes = " ([A-Z ]+) "/)[1].split(' ');
  assert.deepEqual(Management.countries({}).map(item=>item.code),codes);
  assert.equal(Management.matches('no match','ZZ',[])[0].code,'ZZ');
  assert.equal(Management.countries({})[0].zh,'AD');
});
test('P2a production write bounds hung success/error bodies and aborts without retry',async()=>{
  for(const ok of [true,false]) {
    let calls=0,signal;
    await assert.rejects(Management.write('/local',{payload:{},timeoutMs:15,fetcher:async(_,options)=>{
      calls++;signal=options.signal;return {ok,status:ok?200:500,json:()=>new Promise(()=>{})};
    }}),{name:'TimeoutError'});
    assert.equal(calls,1);assert.equal(signal.aborted,true);
  }
  const controller=new AbortController();controller.abort();let calls=0;
  await assert.rejects(Management.write('/local',{payload:{},signal:controller.signal,fetcher:()=>{calls++;}}),{name:'AbortError'});
  assert.equal(calls,0);
});

test('R09 country-only full plan payload preserves every hidden configuration and excludes operation calibration',()=>{
 const M=require('../web/static/management.js'),plan={traffic_mode:'rx',cycle_kind:'days',cycle_count:45,cycle_anchor:'2026-09-01',timezone:'Europe/Berlin',quota_value:'1.234',quota_unit:'TiB',purchase_price_period:'once',renewal_price_period:'once',currency:'USD',usage_bytes:123,calibration_value:'10',country_code_override:'US'};
 const p=M.planPayload(plan,{country_code_override:'JP'});for(const key of ['traffic_mode','cycle_kind','cycle_count','cycle_anchor','timezone','quota_value','quota_unit','purchase_price_period','renewal_price_period','currency'])assert.equal(p[key],plan[key]);assert.equal(p.country_code_override,'JP');assert.equal(p.calibration_value,undefined);assert.equal(p.usage_bytes,undefined);
});


test('revoke device name confirmation preserves case and interior whitespace, permits paste and trim',()=>{
 assert.equal(require('../web/static/management.js').matchesDeviceName(' Synthetic-LAX-1 ','Synthetic-LAX-1'),true);
 for(const value of ['', 'synthetic-lax-1','Synthetic-LAX-2'])assert.equal(require('../web/static/management.js').matchesDeviceName(value,'Synthetic-LAX-1'),false);
 assert.equal(require('../web/static/management.js').matchesDeviceName('A B','A  B'),false);assert.equal(require('../web/static/management.js').matchesDeviceName('   ',' '),false);
});

test('split plan presentations preserve hidden fields, clear scope, unlimited and exact binary quota',()=>{
 const M=require('../web/static/management.js'),U=require('../web/static/plan-units.js');
 const old={traffic_mode:'tx',quota_value:'1.123',quota_unit:'TiB',cycle_kind:'days',cycle_count:37,cycle_anchor:'2026-01-31',timezone:'Pacific/Kiritimati',purchase_price:'19.95',purchase_price_period:'once',renewal_price:'2.9',renewal_price_period:'once',country_code_override:'JP'};
 const price=M.planSectionPayload(old,'plan',{...old,renewal_price:'6.85'});for(const key of ['traffic_mode','quota_value','quota_unit','cycle_kind','cycle_count','cycle_anchor','country_code_override','purchase_price_period'])assert.equal(price[key],old[key],key);
 const session=U.open(old),fields={...old,quota_value:session.shown.value,quota_unit:session.shown.unit};const quota=M.planSectionPayload(old,'quota',fields,{enabled:true,limited:true,quotaSession:session});for(const key of ['quota_value','quota_unit','purchase_price','purchase_price_period','renewal_price_period','timezone','country_code_override'])assert.equal(quota[key],old[key],key);
 const unlimited=M.planSectionPayload(old,'quota',fields,{enabled:true,limited:false,quotaSession:session});assert.equal(unlimited.quota_value,'');assert.equal(unlimited.quota_unit,'');assert.equal(unlimited.traffic_mode,'tx');assert.equal(unlimited.cycle_count,37);
 const cleared=M.planSectionPayload(old,'clear');for(const key of ['quota_value','quota_unit','cycle_kind','cycle_count','traffic_mode','timezone','country_code_override'])assert.equal(cleared[key],old[key],key);assert.equal(cleared.purchase_price,'');assert.equal(cleared.renewal_price,'');assert.ok(!('calibration_value' in cleared));
 const off=M.planSectionPayload(old,'quota',fields,{enabled:false});assert.equal(off.traffic_mode,'');assert.equal(off.cycle_count,0);assert.equal(off.purchase_price,'19.95');
});

test('short text dates keep calendar validation before a PUT',()=>{
 const M=require('../web/static/management.js');for(const value of ['2026-02-30','2026-13-01','0000-01-01','2026-2-01'])assert.throws(()=>M.planSectionPayload({},'plan',{renewal_date:value}),/有效日期/);
 assert.equal(M.planSectionPayload({},'plan',{renewal_date:'2024-02-29'}).renewal_date,'2024-02-29');
});
test('renewal URL survives country and quota writes and clears with plan information', () => {
  const management = require('../web/static/management.js');
  const renewal_url = 'https://billing.example.invalid/account';
  const existing = {renewal_url, timezone:'UTC'};
  assert.equal(management.planPayload(existing, {country_code_override:'JP'}).renewal_url, renewal_url);
  assert.equal(management.planSectionPayload(existing, 'quota', {}, {enabled:false}).renewal_url, renewal_url);
  assert.equal(management.planSectionPayload(existing, 'clear').renewal_url, '');
  assert.equal(management.parseRenewalURL('HTTPS://billing.example.invalid/account').url.href, renewal_url);
  for (const bad of ['javascript:alert(1)','https://user:secret@example.invalid','https://@example.invalid','https://example.invalid/a b']) {
    assert.equal(management.parseRenewalURL(bad).url, null);
  }
});

test('v1.8.5 planPayload and planSectionPayload handle null and non-object plan safely', () => {
  const M = require('../web/static/management.js');
  const keys = ['traffic_mode','quota_value','quota_unit','cycle_kind','cycle_count','cycle_anchor','timezone','bandwidth_value','bandwidth_unit','currency','purchase_price','purchase_price_period','renewal_price','renewal_price_period','purchase_date','renewal_date','renewal_url','expiry_date','country_code_override'];
  for (const emptyPlan of [null, undefined, 'bad', 123, ['x']]) {
    const p = M.planPayload(emptyPlan, {country_code_override: 'CH'});
    assert.deepEqual(Object.keys(p).sort(), [...keys].sort());
    assert.equal(p.country_code_override, 'CH');
    assert.equal(p.cycle_count, 0);
    for (const k of keys) {
      if (k !== 'country_code_override' && k !== 'cycle_count') assert.equal(p[k], '', k);
    }
  }
  const cleared = M.planPayload(null, null);
  assert.equal(cleared.country_code_override, '');
  assert.equal(cleared.cycle_count, 0);

  const edited = M.planSectionPayload(null, 'plan', {currency: 'usd', renewal_price: '12.5', renewal_price_period: 'monthly', timezone: 'UTC'});
  assert.equal(edited.currency, 'USD');
  assert.equal(edited.renewal_price, '12.5');
  assert.equal(edited.renewal_price_period, 'monthly');
  assert.equal(edited.cycle_count, 0);
  assert.equal(edited.country_code_override, '');

  const clearedSection = M.planSectionPayload(null, 'clear');
  assert.equal(clearedSection.currency, '');
  assert.equal(clearedSection.cycle_count, 0);

  const quotaDisabled = M.planSectionPayload(null, 'quota', {timezone: 'Asia/Tokyo'}, {enabled: false});
  assert.equal(quotaDisabled.traffic_mode, '');
  assert.equal(quotaDisabled.cycle_count, 0);
  assert.equal(quotaDisabled.timezone, 'Asia/Tokyo');

  const quotaEnabled = M.planSectionPayload(null, 'quota', {
    traffic_mode: 'sum', quota_value: '2', quota_unit: 'TB', cycle_kind: 'monthly', cycle_count: '1', cycle_anchor: '2026-12-01', timezone: 'UTC',
  }, {enabled: true, limited: true, quotaSession: null});
  assert.equal(quotaEnabled.traffic_mode, 'sum');
  assert.equal(quotaEnabled.quota_value, '2');
  assert.equal(quotaEnabled.quota_unit, 'TB');
  assert.equal(quotaEnabled.cycle_count, 1);
  assert.equal(quotaEnabled.timezone, 'UTC');
});
