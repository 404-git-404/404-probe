const {test,before,after}=require('node:test'),assert=require('node:assert/strict');
const {launch,open,ID}=require('./lib/v11-panel-fixture.cjs');
let browser;before(async()=>browser=await launch());after(async()=>browser?.close());
const row=(p,i)=>p.locator(`.banner-row[data-agent-id="${ID(i)}"]`),settle=p=>p.waitForFunction(()=>!renderFrame);
async function ui(run,options={}){const f=await open(browser,{height:1200,preferences:{viewMode:'list'},...options});try{await f.page.waitForFunction(()=>document.querySelectorAll('.banner-row').length===agents.size&&!renderFrame);await run(f);assert.deepEqual(f.errors,[]);}finally{await f.close();}}
const order=p=>p.locator('.banner-row').evaluateAll(nodes=>nodes.map(n=>n.dataset.agentId));
test('startup disk failure stays red offline in the list and card until recovery',()=>ui(async({page:p,f})=>{
 const label='磁盘故障 · Agent 无法启动',agent=f.state.items[0],id=agent.agent_id;
 const healthy={...agent,state:{...agent.state,stale:false},resources:{...agent.resources,cpu_percent:5,ram_percent:5,disk_percent:5},network:{known:true,active:false}};
 Object.assign(agent,healthy);
 await p.evaluate(()=>dashboardData.reload());
 const overview=p.locator('#overview-health-count'),before=await overview.textContent();
 const count=text=>Number(text.match(/(\d+)\s*台/)?.[1]||0);
 const publish=()=>f.publish('dashboard',{agent_id:id,kind:'startup-disk-failure'});
 Object.assign(agent,{online:false,state:null,startup_disk_failure:true});
 publish();
 const disk=row(p,0).locator('[data-column=disk]'),badge=row(p,0).getByText(label,{exact:true});
 await badge.waitFor();
 assert.equal(await disk.evaluate(n=>getComputedStyle(n).opacity),'1');
 assert.equal(await disk.locator('.banner-disk-alert-icon').getAttribute('data-tone'),'crit');
 const danger=n=>{
  const sample=document.createElement('span');
  sample.style.color='var(--color-danger-text)';n.parentElement.append(sample);
  const matches=getComputedStyle(n).color===getComputedStyle(sample).color;sample.remove();
  return matches;
 };
 assert.ok(await badge.evaluate(danger));
 assert.equal(count(await overview.textContent()),count(before)+1);
 // The phone overview shows the reason in the device row.
 await p.setViewportSize({width:390,height:844});
 const compactBadge=p.locator(`.phone-device-row[data-agent-id="${id}"] .phone-row-sub`);
 await compactBadge.waitFor();
 assert.ok((await compactBadge.textContent()).startsWith(label));
 assert.equal(await compactBadge.getAttribute('data-tone'),'danger');
 await p.setViewportSize({width:1920,height:1200});
 await p.locator('[data-view=cards]').click();
 const card=p.locator(`.agent-card[data-agent-id="${id}"]`),cardBadge=card.getByText(label,{exact:true});
 await cardBadge.waitFor();
 assert.ok(await cardBadge.evaluate(danger));
 Object.assign(agent,healthy,{startup_disk_failure:false});
 publish();
 await cardBadge.waitFor({state:'hidden'});
 await p.locator('[data-view=list]').click();
 await row(p,0).waitFor();
 assert.equal(await badge.count(),0);
 assert.equal(await overview.textContent(),before);
},{n:1}));
test('all columns, resource tones, batch-only data and 200 rows',()=>ui(async({page:p,f})=>{
 assert.equal(await p.locator('.banner-row').count(),200);assert.equal(await p.locator('.banner-header .banner-cell').count(),12);assert.equal(await p.locator('#agent-list table').count(),0);
 assert.match(await row(p,0).textContent(),/↑.*↓/);assert.match(await row(p,0).textContent(),/21 ms/);
 assert.equal(f.requests.some(r=>/^\/api\/v1\/web\/agents\//.test(r.path)),false);
 await p.evaluate(id=>{const a=agents.get(id);a.resources.cpu_percent=80;a.state.cpu_percent=80;a.resources.ram_percent=90;a.state.ram_percent=90;render(new Set([id]));},ID(0));await settle(p);
 assert.equal(await row(p,0).locator('[data-column=cpu] .banner-metric').getAttribute('data-tone'),'warn');assert.equal(await row(p,0).locator('[data-column=memory] .banner-metric').getAttribute('data-tone'),'warn');
 assert.equal(await row(p,3).locator('[data-column=cpu] small').textContent(),'—');
},{n:200}));
test('five latency states, target title and persisted global slot choice',()=>ui(async({page:p,f})=>{
 const states=['ok','stale','no_target','unsupported','no_data'];for(let i=0;i<5;i++){f.state.items[i].network_slots[0].state=states[i];f.state.items[i].network_slots[0].latest_ms=i<2?12.5:null;}await p.evaluate(()=>dashboardData.reload());await settle(p);
 for(const [i,text]of ['12.5 ms','12.5 ms · 过期','未设目标','不支持','暂无数据'].entries())assert.equal(await row(p,i).locator('[data-column=latency] > span').textContent(),text);
 assert.equal(await row(p,0).locator('[data-column=latency]').getAttribute('title'),'合成目标 1');await p.locator('.banner-slot').click();await p.locator('[data-slot="3"]').click();await p.waitForFunction(()=>document.querySelector('.banner-row [data-column=latency]').title==='合成目标 3');await p.reload();await p.waitForFunction(()=>document.querySelector('.banner-slot')?.textContent==='槽 3 ▾'&&!renderFrame);assert.equal(await row(p,0).locator('[data-column=latency] > span').textContent(),'23 ms');
}));
test('groups collapse without extra reads and retain preference',()=>ui(async({page:p,f})=>{
 await p.locator('#dashboard-all-groups').click();await settle(p);
 assert.equal(await p.locator('.banner-group').count(),3);await p.locator('.banner-group-header').first().click();await settle(p);assert.equal(await row(p,0).count(),0);assert.equal(await p.locator('.banner-group-header').first().getAttribute('aria-expanded'),'false');await p.reload();await p.waitForFunction(()=>dashboardData.ready()&&!renderFrame);assert.equal(await row(p,0).count(),0);await p.locator('.banner-group-header').first().click();await row(p,0).waitFor();assert.equal(await row(p,0).count(),1);
}));
test('header sort is global outside group mode and toggles direction',()=>ui(async({page:p})=>{
 await p.locator('[data-sort=cpu]').click();await settle(p);assert.deepEqual((await order(p)).slice(0,2),[ID(12),ID(1)]);assert.equal(await p.locator('.banner-group').count(),1);assert.equal(await p.locator('.banner-group-header:visible').count(),0);await p.locator('[data-sort=cpu]').click();await settle(p);assert.equal((await order(p))[0],ID(0));await p.reload();await p.waitForFunction(()=>dashboardData.ready()&&!renderFrame);assert.equal(await p.locator('[data-sort=cpu]').getAttribute('data-direction'),'asc');
}));
test('explicit resource resort uses the same newer runtime value displayed in the row',()=>ui(async({page:p,f})=>{
 f.publish('agent',{agent_id:ID(0),state:{...f.state.items[0].state,cpu_percent:99,collected_at:Date.now()}});
 await p.waitForFunction(()=>document.querySelector('.banner-row[data-agent-id="00000000000000000000000000000001"] [data-column=cpu] small').textContent==='99%');
 await p.locator('[data-sort=cpu]').click();await settle(p);assert((await order(p)).indexOf(ID(0))<(await order(p)).indexOf(ID(1)));
}));
test('SSE, actual 15-second calibration and EventSource reconnect preserve order and nodes',()=>ui(async({page:p,f})=>{
 await p.locator('[data-sort=cpu]').click();await settle(p);const before=await order(p);await p.evaluate(()=>{window.__rowNodes=[...document.querySelectorAll('.banner-row')];window.__rowMutations=0;window.__watch=new MutationObserver(ms=>{__rowMutations+=ms.filter(m=>m.type==='childList'&&[...m.addedNodes,...m.removedNodes].some(n=>n.classList?.contains('banner-row'))).length;});__watch.observe(document.querySelector('#agent-list'),{childList:true,subtree:true});});
 f.state.items[0].state.cpu_percent=99;f.state.items[0].state.collected_at=Date.now();f.state.items[0].resources.cpu_percent=99;f.publish('agent',{agent_id:ID(0),state:f.state.items[0].state});await p.waitForFunction(()=>document.querySelector('.banner-row[data-agent-id=\"00000000000000000000000000000001\"] [data-column=cpu] small').textContent==='99%');assert.deepEqual(await order(p),before);
 const reads=f.requests.filter(r=>r.path==='/api/v1/web/dashboard'&&!r.query).length;await p.waitForFunction(()=>document.querySelector('#stream.live'));await p.waitForTimeout(15500);assert(f.requests.filter(r=>r.path==='/api/v1/web/dashboard'&&!r.query).length>reads);assert.deepEqual(await order(p),before);
 f.disconnect();await p.waitForTimeout(4000);assert.deepEqual(await order(p),before);assert.equal(await p.evaluate(()=>__rowNodes.every(n=>n===document.querySelector(`.banner-row[data-agent-id="${n.dataset.agentId}"]`))),true);assert.equal(await p.evaluate(()=>__rowMutations),0);
}));
test('new devices append to the frozen order; grouping reprojects the sorted baseline',()=>ui(async({page:p,f})=>{
 await p.locator('[data-sort=name]').click();await settle(p);const before=await order(p),a=structuredClone(f.state.items[0]);a.agent_id=ID(999);a.name='AAA new';a.search_fields=[a.name];f.state.items.push(a);await p.evaluate(()=>dashboardData.reload());await settle(p);assert.deepEqual(await order(p),[...before,ID(999)]);
 f.state.items=f.state.items.filter(a=>a.agent_id!==ID(0));await p.evaluate(()=>dashboardData.reload());await settle(p);assert.equal(await row(p,0).count(),0);
 f.state.groups.push({id:ID(1000),name:'新分组',sort_order:2});a.group_id=ID(1000);f.state.revision++;
 await p.evaluate(()=>dashboardData.reload());await settle(p);
 await p.locator('#dashboard-all-groups').click();await settle(p);
 assert.equal(await p.locator('.banner-group-header').filter({hasText:'新分组'}).count(),1);
 assert.equal(await row(p,999).count(),1);
}));
test('row key contains display fields; dirty coalescing and untouched rows stay untouched',()=>ui(async({page:p,f})=>{
 await p.evaluate(()=>new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(()=>requestAnimationFrame(r)))));
 await p.evaluate(()=>{window.__changes=[];const original=BannerView.projection;window.__untouched=document.querySelector('.banner-row[data-agent-id="00000000000000000000000000000002"]');window.__w=new MutationObserver(m=>__changes.push(...m.map(x=>x.target.nodeName)));__w.observe(__untouched,{attributes:true,childList:true,subtree:true,characterData:true});});
 f.publish('agent',{agent_id:ID(0),state:{...f.state.items[0].state,tx_rate:9999}});await p.waitForFunction(()=>document.querySelector('.banner-row[data-agent-id="00000000000000000000000000000001"] [data-column=rate]').textContent.includes('10.0 KB/s'));assert.deepEqual(await p.evaluate(()=>__changes),[]);
 await p.evaluate(id=>{agents.get(id).security={irrelevant:true};render(new Set([id]));},ID(1));await settle(p);assert.deepEqual(await p.evaluate(()=>__changes),[]);
}));
test('compact selector +N title disabled reasons and existing modal; card retains own trigger',()=>ui(async({page:p,f})=>{
 f.state.items[0].outbounds.selectors.push({name:'Proxy',current:'Fallback',choices:['Fallback','Direct']});await p.evaluate(()=>dashboardData.reload());await settle(p);const b=row(p,0).locator('.selector-compact');assert.match(await b.textContent(),/直连 \+1/);assert.match(await b.getAttribute('title'),/Proxy：Fallback/);
 await b.click();assert.equal(await p.locator('#selector-popover').evaluate(n=>n.open&&n.matches(':modal')),true);assert.equal(await p.locator('#device-details').isVisible(),false);assert.equal(await p.locator('.selector-dialog select').count(),2);assert(await p.locator('.selector-dialog').locator('[data-selector-kind=submit]').first().isDisabled());await p.keyboard.press('Escape');assert.equal(await b.evaluate(n=>n===document.activeElement),true);
 for(const patch of [{online:false},{disabled_at:1},{outbounds:{...f.state.items[0].outbounds,stale:true}},{outbounds:{configured:false}}]){await p.evaluate(({id,patch})=>{Object.assign(agents.get(id),patch);render(new Set([id]));},{id:ID(0),patch});await settle(p);assert(await b.isDisabled());await p.evaluate(a=>{Object.assign(agents.get(a.agent_id),a);render(new Set([a.agent_id]));}, {...f.state.items[0],dashboard_traffic:f.state.items[0].traffic});await settle(p);}
 await p.locator('[data-view=cards]').click();
 // Cards mount across frames when the browser has exhausted its render budget.
 await p.waitForFunction(()=>document.querySelectorAll('.agent-card').length===28&&!renderFrame,null,{timeout:180000});
 assert.equal(await p.locator('.agent-card .selector-trigger').count(),28);await p.locator('[data-view=list]').click();await settle(p);assert.equal(await b.count(),1);assert.equal(await p.evaluate(()=>document.querySelector('.selector-compact')===document.querySelector('.selector-trigger')),false);
}));
test('YouTube region uses the Server list for CN and MO and keeps EU green',()=>ui(async({page:p,f})=>{
 f.state.youtube_ad_free_regions=['CN','MO'];
 await p.evaluate(()=>dashboardData.reload());await settle(p);
 for(const [youtube,code,tone]of [[{status:'not_cn',region:'US'},'US','ok'],[{status:'cn'},'CN','crit'],[{status:'unknown',error:{category:'consent_page'}},'EU','ok'],[{status:'not_cn',region:'MO'},'MO','crit']]){await p.evaluate(({id,youtube})=>{const a=agents.get(id);a.google_status={supported:true,result:{youtube},checked_at:Date.now(),next_due_at:Date.now()+86400000};render(new Set([id]));},{id:ID(0),youtube});await settle(p);assert.equal(await row(p,0).locator('.banner-youtube').textContent(),code);assert.equal(await row(p,0).locator('.banner-youtube').getAttribute('data-tone'),tone);assert.equal(await p.evaluate(id=>YouTubeStatus.view(agents.get(id)).code,ID(0)),code);}
}));
test('traffic modes and independent price/renewal formatter',()=>ui(async({page:p})=>{
 const values=await p.evaluate(id=>{const a=agents.get(id),base={...a,plan:null};return [BannerView.projection(base).traffic.text,BannerView.price({currency:'CNY',renewal_price:'88.48',renewal_price_period:'yearly'}),BannerView.price({renewal_price:'0'}),BannerView.renewal({...a,plan:{},renewal:null}),BannerView.projection({...a,plan:{traffic_mode:'sum',usage_bytes:100,quota_bytes:null},dashboard_traffic:{known:true}}).traffic.text,BannerView.projection({...a,dashboard_traffic:{known:true,stale:true}}).traffic.text];},ID(0));assert.deepEqual(values,['无流量套餐','¥88.48 / 年','免费','长期','100 B · 无限','数据陈旧']);assert(await row(p,1).locator('[data-due=due_soon]').count());
}));
test('row opens unified details; width fits names then caps; all columns survive narrow sticky scroll',()=>ui(async({page:p,f})=>{
 await row(p,0).locator('.banner-name').click();await p.locator('#device-details[open]').waitFor();await p.keyboard.press('Escape');
 const cell=row(p,0).locator('[data-column=name]');
 const name=row(p,0).locator('.banner-name');
 async function rename(items,value){
  for(const agent of items)agent.name=value;
  f.state.revision++;
  await p.evaluate(()=>dashboardData.reload());
  await name.and(p.getByRole('button',{name:'查看 '+value+' 详情',exact:true})).waitFor();
  await settle(p);
 }
 await rename(f.state.items,'Synthetic fixture name wide enough for the name column');
 const original=await cell.evaluate(n=>n.getBoundingClientRect().width);
 await rename(f.state.items,'a');
 await p.waitForFunction(({id,original})=>document.querySelector('.banner-row[data-agent-id="'+id+'"] [data-column=name]').getBoundingClientRect().width<original,{id:ID(0),original});
 await rename(f.state.items.slice(0,1),'long-name-'.repeat(40));
 const capped=await cell.evaluate(n=>n.getBoundingClientRect().width);
 assert(capped<=183);
 assert(await name.evaluate(n=>n.scrollWidth>n.clientWidth&&n.title.length>100));
 await p.locator('#dashboard-all-groups').click();await settle(p);
 for(const width of [1440,1100,390]){await p.setViewportSize({width,height:1000});await p.locator('#agent-list').evaluate(n=>n.scrollLeft=250);assert(await row(p,0).locator('[data-column=name]').evaluate(n=>Math.abs(n.getBoundingClientRect().left-document.querySelector('#agent-list').getBoundingClientRect().left)<2));assert(await p.locator('.banner-group-header>span').first().evaluate(n=>n.getBoundingClientRect().left>=document.querySelector('#agent-list').getBoundingClientRect().left));assert.equal(await row(p,0).locator('.banner-cell').count(),12);assert(await p.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));}
}));
test('navigation shows grouped and flat rows, keeps the rail aligned and uses one toolbar',()=>ui(async({page:p})=>{
 assert.equal(await p.locator('#dashboard-devices summary svg,#dashboard-network svg,#dashboard-settings summary svg').count(),3);
 assert.equal(await p.locator('#dashboard-groups input,#dashboard-tags input').count(),0);
 assert(await p.locator('#manage-tags').isVisible());
 assert(await p.locator('#manage-groups').isVisible());
 await p.locator('#dashboard-groups .dashboard-option').first().click();await settle(p);
 assert.equal(await p.locator('#dashboard-devices-count').textContent(),'3 / 28');
 assert.equal(await p.locator('.banner-group-header:visible').count(),1);
 await p.locator('#dashboard-devices > summary').click();await settle(p);
 assert.equal(await p.locator('.banner-group-header:visible').count(),0);
 await p.locator('#dashboard-network').click();await p.locator('#network-placeholder').waitFor();
 assert.equal(await p.locator('#dashboard-toolbar').isVisible(),false);
 await p.reload();await p.waitForFunction(()=>dashboardData.ready()&&!renderFrame);
 await p.locator('#network-placeholder').waitFor();
 await p.locator('#panel-collapse').click();
 assert(await p.locator('#dashboard-network svg').isVisible());
 assert.equal(await p.locator('#dashboard-network span').isVisible(),false);
 await p.keyboard.press('Control+k');await p.locator('#dashboard-search').fill('synthetic');
 // v1.8.3: the search is a device filter, so typing there returns to the devices page.
 await settle(p);assert.equal(await p.locator('#network-placeholder').isVisible(),false);
 await p.locator('#add-agent').click();assert.equal(await p.locator('[data-step="1"] .step-circle').textContent(),'1');
 await p.locator('#add-agent-choice-name').fill('Synthetic');await p.locator('#add-agent-next').click();
 await p.waitForSelector('#oneclick-result:not(.hidden)');
 assert.equal(await p.locator('[data-step="1"] .step-circle').textContent(),'✓');
 assert.equal(await p.locator('[data-step="2"]').getAttribute('aria-current'),'step');
 assert.equal(await p.locator('[data-step="3"]').getAttribute('aria-current'),null);
}));
test('network_slots summary reply survives interleaved runtime telemetry barrier',()=>{
 const State=require('../web/static/agent-state.js'),state=State.create(),id=ID(0),context=state.beginRefresh();state.commitList(context,[{agent_id:id,name:'a',online:true,state:{cpu_percent:1}}]);state.endRefresh(context);const ticket=state.read(id,null,['summary','runtime']);state.event({agent_id:id,state:{cpu_percent:99}});assert(state.commitRead(ticket,{network_slots:[{slot:1,state:'ok',latest_ms:3}],state:{cpu_percent:1}}));assert.equal(state.agents.get(id).network_slots[0].latest_ms,3);assert.equal(state.agents.get(id).state.cpu_percent,99);
});
