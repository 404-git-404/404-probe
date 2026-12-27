const {test}=require('node:test'),assert=require('node:assert/strict');
const State=require('../web/static/agent-state.js'),Data=require('../web/static/dashboard-data.js');
const A='a'.repeat(32),B='b'.repeat(32),tick=()=>new Promise(setImmediate);
const row=id=>({agent_id:id,name:id,online:true,revoked:false,group_id:null,tag_ids:[],state:{cpu_percent:1},traffic:{quota_state:'current'},accumulated_traffic:{rx_total:12},plan:{renewal_price:'1'}});
const response=items=>({items,revision:1,groups:[],tags:[],exchange_rates:[],expenses:{monthly_usd:'1.00',yearly_usd:'12.00'}});
test('R69: a dashboard summary cannot block fresh public IP in a reopened detail', () => {
 const state=State.create();
 const detail=(ip, checked_at)=>({agent_id:A,public_egress_check:{enabled:true},state:{public_egress:{ipv4:{ip,checked_at,status:'available'}}}});
 state.commitDetail(state.read(A),detail('8.8.8.8',1000));
 const reopened=state.read(A);
 const summary=state.read(A,null,['runtime','summary']);
 state.commitRead(summary,{version:'v1.4.0',state:{public_egress:{}}});
 state.commitDetail(reopened,detail('9.9.9.9',2000));
 assert.equal(state.agents.get(A).version,'v1.4.0');
 assert.equal(state.agents.get(A).detail_public_egress.ipv4.ip,'9.9.9.9');
});
test('R69: an open detail follows a newer telemetry observation and rejects older data', () => {
 const state=State.create();
 const patch=(ip, checked_at)=>({agent_id:A,state:{public_egress:{ipv4:{ip,checked_at,status:'available'}}}});
 state.commitDetail(state.read(A),{...patch('8.8.8.8',1000),public_egress_check:{enabled:true}});
 const inFlight=state.read(A);
 state.event(patch('9.9.9.9',3000));
 state.commitDetail(inFlight,patch('1.1.1.1',2000));
 state.event(patch('8.8.8.8',1000));
 assert.equal(state.agents.get(A).detail_public_egress.ipv4.ip,'9.9.9.9');
});
test('full calibration keeps the 200-device network union fresh',async()=>{
 const {simulate}=require('./lib/v110-dashboard-clock.cjs');const run=await simulate({source:process.env.V110_TEST_SOURCE,partialLatency:1500});
 for(const s of run.samples)assert.deepEqual([s.network,s.insufficient,s.health],[200,0,200],JSON.stringify(s));
});
test('continuous read failure eventually expires the network snapshot',async()=>{
 const {simulate}=require('./lib/v110-dashboard-clock.cjs');const run=await simulate({failReads:true});
 assert.equal(run.samples.find(s=>s.at===29950).network,200);assert.equal(run.samples.find(s=>s.at===30100).network,0);assert.equal(run.samples.at(-1).insufficient,200);
});
function fixture(){const state=State.create(),frames=[],calls=[],pending=[];let next=response([row(A),row(B)]);const api=Data.create({state,frame:f=>frames.push(f),read:async url=>{calls.push(url);if(next)return next;return new Promise((resolve,reject)=>pending.push({resolve,reject}));}});return {state,api,frames,calls,pending,set(v){next=v;},async frame(){frames.shift()?.();await tick();}};}
test('dashboard starts with one batch and same-frame identities share one ids request',async()=>{
 const f=fixture();await f.api.refresh();assert.deepEqual(f.calls,['/api/v1/web/dashboard']);assert.equal(f.state.agents.get(A).traffic.rx_total,12);
 f.set(null);for(let i=0;i<600;i++)f.api.notify(i%2?A:B);assert.equal(f.frames.length,1);await f.frame();assert.equal(f.calls.length,2);assert.ok(f.calls[1].includes(A)&&f.calls[1].includes(B));f.pending.shift().resolve(response([row(A),row(B)]));await tick();f.api.close();
});
test('an older dashboard answer cannot cross a plan mutation or newer accepted runtime event',async()=>{
 const f=fixture();await f.api.refresh();f.set(null);f.api.notify(A);await f.frame();
 const mutation=f.state.beginMutation(A,['plan']);f.state.finishMutation(mutation,{plan:{renewal_price:'9'}});f.state.event({agent_id:A,state:{cpu_percent:88}});
 f.pending.shift().resolve(response([row(A)]));await tick();assert.equal(f.state.agents.get(A).plan.renewal_price,'9');assert.equal(f.state.agents.get(A).state.cpu_percent,88);f.api.close();
});
test('404 falls back once to a full read; absent devices retire while unrelated devices remain',async()=>{
 const f=fixture();await f.api.refresh();f.set(null);f.api.notify(A);await f.frame();f.pending.shift().reject(Object.assign(Error(),{status:404}));await tick();f.set(response([row(B)]));await f.frame();await tick();assert.equal(f.calls.at(-1),'/api/v1/web/dashboard');assert.equal(f.state.agents.has(A),false);assert.equal(f.state.agents.has(B),true);f.api.close();
});
test('failed partial waits for calibration instead of retrying in an animation loop',async()=>{
 const f=fixture();await f.api.refresh();f.set(null);f.api.notify(A);await f.frame();f.pending.shift().reject(Error('unavailable'));await tick();assert.equal(f.frames.length,0);assert.equal(f.calls.length,2);f.api.close();
});
test('metadata revoke uses the lifetime barrier and cannot be resurrected by an old response',async()=>{
 const f=fixture();await f.api.refresh();f.set(null);f.api.notify(A);await f.frame();f.api.metadata({agent_id:A,revoked:true,kind:'revoke'});f.pending.shift().resolve(response([row(A)]));await tick();assert.equal(f.state.agents.has(A),false);f.api.close();
});

test('runtime events update state while metadata requests an immediate summary',async()=>{
 const f=fixture();await f.api.refresh();
 for(let i=0;i<200;i++){
  const update={agent_id:A,name:A,online:true,system_checked_at:i,system_attention:{},state:{cpu_percent:i}};
  assert.equal(Data.summaryChanged(f.state.agents.get(A),update),false);
  f.state.event(update);
 }
 assert.equal(f.state.agents.get(A).state.cpu_percent,199);
 assert.equal(f.frames.length,0);
 assert.equal(Data.summaryChanged(f.state.agents.get(A),{online:false}),true);
 assert.equal(Data.summaryChanged(f.state.agents.get(A),{name:'new name'}),true);
 assert.equal(Data.summaryChanged(undefined,{agent_id:B}),true);
 f.api.metadata({agent_id:A,kind:'name'});await f.frame();
 assert.deepEqual(f.calls,['/api/v1/web/dashboard','/api/v1/web/dashboard?ids='+A]);
 f.api.close();
});
test('200 devices reporting continuously use only the 15-second full reads',async()=>{
 const {simulate}=require('./lib/v110-dashboard-clock.cjs');const run=await simulate({partialLatency:30});
 assert(run.calls.every(c=>!c.partial&&c.ids.length===200));
 assert.deepEqual(run.calls.map(c=>c.at),[1,15000,30000,45000,60000,75000,90000]);
});


test('additive network slots survive existing full and partial dashboard reads',async()=>{
 const f=fixture(),slots=[1,2,3].map(slot=>({slot,target_name:'Synthetic '+slot,latest_ms:slot*10,sampled_at:123,state:'ok'}));
 f.set(response([{...row(A),network_slots:slots},row(B)]));await f.api.refresh();assert.deepEqual(f.state.agents.get(A).network_slots,slots);
 const changed=slots.map(s=>({...s,latest_ms:s.latest_ms+1}));f.set(response([{...row(A),network_slots:changed}]));f.api.notify(A);await f.frame();assert.deepEqual(f.state.agents.get(A).network_slots,changed);f.api.close();
});
