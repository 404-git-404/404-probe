// The quota reset day follows the renewal day until it is saved (v2.0.0).
const {test,before,after}=require('node:test'),assert=require('node:assert/strict'),fs=require('node:fs'),path=require('node:path');
const Management=require('../web/static/management.js');
const {launch}=require('./lib/v11-panel-fixture.cjs'),{open}=require('./lib/v11-quota-browser-fixture.cjs'),{bounds}=require('./lib/v11-quota-cases.cjs');
let browser;before(async()=>browser=await launch());after(async()=>browser?.close());
async function ui(options,run){const f=await open(browser,options);try{await run(f);assert.deepEqual(f.errors,[]);}finally{await f.close();}}
const shot=async(p,name)=>{if(process.env.V200_QUOTA_SCREENS){fs.mkdirSync(process.env.V200_QUOTA_SCREENS,{recursive:true});await p.locator('#plan-dialog').screenshot({path:path.join(process.env.V200_QUOTA_SCREENS,name+'.png')});}};
// The Server leaves out what was never set.
const never={traffic_mode:undefined,quota_value:undefined,quota_unit:undefined,quota_bytes:undefined,cycle_kind:undefined,cycle_count:undefined,cycle_anchor:undefined,usage_bytes:null};
async function openQuota(p){
 await p.locator('.c7-quota:visible,.c7-quota-empty:visible').click();
 await p.locator('#plan-dialog[open]').waitFor();
}
const form=async p=>({kind:await p.locator('#plan-cycle-kind').inputValue(),count:await p.locator('#plan-cycle-count').inputValue(),day:await p.locator('#quota-cycle-day').inputValue(),anchor:await p.locator('#plan-cycle-anchor').inputValue()});
const offer=p=>p.locator('#quota-renewal-day');

test('a quota never set starts monthly on the renewal day, else today',async()=>{
 for(const [renewal,day,anchor] of [['2027-01-14','14','2026-03-14'],['2026-04-20','20','2026-02-20'],['2026-12-31','31','2026-01-31'],['','15','2026-03-15']]){
  await ui({renewal,extra:never},async({page:p,writes})=>{
   await openQuota(p);assert.deepEqual(await form(p),{kind:'monthly',count:'1',day,anchor},renewal);assert(await offer(p).isHidden());
   await p.locator('#plan-traffic-enabled').check();await p.locator('#quota-limit').evaluate(n=>n.value='unlimited');
   await p.locator('#plan-save').click();await p.locator('#plan-error:not(.hidden)').waitFor();assert.equal(writes[0].cycle_anchor,anchor);
  });
  if(renewal){const [period]=bounds([{day:Number(day),now:'2026-03-15T12:00:00Z',timezone:'UTC',anchor}]);assert.equal(period.starts.length,13,'the Server keeps the renewal day');}
 }
 for(const theme of ['light','dark'])await ui({renewal:'2027-01-14',extra:never,theme},async({page:p})=>{
  await openQuota(p);await p.locator('#plan-traffic-enabled').check();assert.equal((await form(p)).day,'14');await shot(p,'quota-default-'+theme);
 });
 // A short month today: the anchor keeps the renewal day and the Server clamps.
 await ui({now:'2026-02-28T12:00:00Z',renewal:'2026-03-30',extra:never},async({page:p})=>{await openQuota(p);assert.deepEqual(await form(p),{kind:'monthly',count:'1',day:'30',anchor:'2026-01-30'});});
});

test('a saved monthly day differing from the renewal day is offered, filled in only on request and saved only by Save',async()=>{
 const period={start:'2026-03-01',end:'2026-04-01'};
 for(const theme of ['light','dark'])await ui({anchor:'2026-03-01',period,renewal:'2027-01-14',theme},async({page:p,writes})=>{
  await openQuota(p);assert.equal(await p.locator('#quota-renewal-day-text').textContent(),'续费日是 14 日');
  assert.equal(await p.locator('#quota-renewal-day-apply').textContent(),'改成一样');assert.equal((await form(p)).day,'1');
  const summary=await p.locator('#quota-cycle-summary').boundingBox(),line=await offer(p).boundingBox();assert(line.y>=summary.y+summary.height-1,'below the current period');
  await shot(p,'quota-differs-'+theme);
  await p.locator('#quota-renewal-day-apply').click();assert.deepEqual(await form(p),{kind:'monthly',count:'1',day:'14',anchor:'2026-03-14'});
  assert(await offer(p).isHidden());assert.equal(writes.length,0,'nothing is saved by filling the form');
  assert(await p.evaluate(()=>planEditor.dirty()),'the change is an unsaved edit');
  await p.locator('#plan-save').click();await p.locator('#plan-error:not(.hidden)').waitFor();assert.equal(writes.length,1);assert.equal(writes[0].cycle_anchor,'2026-03-14');
 });
});

test('no offer for the same day, other cycles or a plan without a renewal day',async()=>{
 for(const [name,options] of [['same day',{anchor:'2026-01-14',renewal:'2027-01-14'}],['every two months',{anchor:'2026-03-01',renewal:'2027-01-14',extra:{cycle_count:2}}],
  ['yearly',{anchor:'2026-03-01',renewal:'2027-01-14',extra:{cycle_kind:'yearly'}}],['no renewal date',{anchor:'2026-03-01'}]]){
  await ui(options,async({page:p})=>{await openQuota(p);assert(await offer(p).isHidden(),name);assert.equal((await form(p)).anchor,options.anchor,name+': the saved anchor stays');});
 }
 // The offer follows the form: another cycle kind has no monthly day to change.
 await ui({anchor:'2026-03-01',renewal:'2027-01-14'},async({page:p})=>{
  await openQuota(p);assert(await offer(p).isVisible());
  await p.locator('#plan-cycle-kind').selectOption('yearly');assert(await offer(p).isHidden());
  await p.locator('#plan-cycle-kind').selectOption('monthly');await p.locator('#quota-cycle-day').fill('14');assert(await offer(p).isHidden());
  await p.locator('#quota-cycle-day').fill('2');assert(await offer(p).isVisible());
 });
});

test('a later change of the renewal date leaves the saved reset day alone',()=>{
 const plan={traffic_mode:'sum',cycle_kind:'monthly',cycle_count:1,cycle_anchor:'2026-03-01',renewal_date:'2026-03-01'};
 const payload=Management.planSectionPayload(plan,'plan',{renewal_date:'2026-04-20'});
 assert.equal(payload.cycle_anchor,'2026-03-01');assert.equal(payload.renewal_date,'2026-04-20');
 assert.equal(Management.renewalDayOffer({...plan,renewal_date:'2026-04-20'},{kind:'monthly',count:'1',anchor:'2026-03-01'}),20);
 assert.equal(Management.quotaAnchorDefault({renewal_date:'2026-02-30'},Date.parse('2026-03-15T12:00:00Z')),'2026-03-15','an invalid date is ignored');
 assert.equal(Management.quotaAnchorDefault({cycle_kind:'days',renewal_date:'2026-04-20'},Date.parse('2026-03-15T12:00:00Z')),'2026-03-15');
});
