const {test}=require('node:test'),assert=require('node:assert/strict');
const D=require('../web/static/device-details.js'),C=require('../web/static/network-quality-core.js'),S=require('../web/static/agent-state.js');
const N=require('../web/static/network-quality.js');
const id='a'.repeat(32),other='b'.repeat(32),now=1700000040000;
const flush=async()=>{for(let i=0;i<12;i++)await new Promise(r=>setImmediate(r));};
function dom(){
 const doc={hidden:false,activeElement:null,listeners:new Map()};
 class Element {
  constructor(tag){this.tagName=tag;this.children=[];this.dataset={};this.attributes={};this.listeners=new Map();this.style={};this.isConnected=true;this.hidden=false;this.open=false;this.value='';this.textContent='';this.classList={
    add:c=>this.classList.toggle(c,true),
    toggle:(c,force)=>{
     const classes=new Set((this.className||'').split(' ').filter(Boolean));
     const enabled=force??!classes.has(c);
     if(enabled)classes.add(c);else classes.delete(c);
     this.className=[...classes].join(' ');
     return enabled;
    }
   };}
  append(...nodes){for(const node of nodes){if(node.parent)node.parent.children=node.parent.children.filter(n=>n!==node);node.parent=this;this.children.push(node);}}
  get firstElementChild(){return this.children[0]||null;}get lastElementChild(){return this.children.at(-1)||null;}
  get parentNode(){return this.parent||null;}get nextElementSibling(){const a=this.parent?.children||[];return a[a.indexOf(this)+1]||null;}
  insertBefore(node,before){if(node===before)return node;if(node.parent)node.parent.children=node.parent.children.filter(n=>n!==node);node.parent=this;node.isConnected=true;const i=before?this.children.indexOf(before):-1;if(i<0)this.children.push(node);else this.children.splice(i,0,node);return node;}
  replaceChildren(...nodes){for(const c of this.children)c.parent=null;this.children=[];this.append(...nodes);}
  replaceWith(node){
   const parent=this.parent;
   if(!parent||node===this)return;
   parent.insertBefore(node,this);
   this.remove();
   this.parent=null;
  }
  remove(){if(this.parent)this.parent.children=this.parent.children.filter(n=>n!==this);this.isConnected=false;}
  setAttribute(k,v){this.attributes[k]=v;}addEventListener(t,f){const a=this.listeners.get(t)||[];a.push(f);this.listeners.set(t,a);}removeEventListener(t,f){this.listeners.set(t,(this.listeners.get(t)||[]).filter(x=>x!==f));}
  dispatch(t,e={}){for(const f of this.listeners.get(t)||[])f({currentTarget:this,target:this,preventDefault(){},...e});}
  focus(){doc.activeElement=this;}contains(n){return n===this||this.children.some(c=>c.contains(n));}showModal(){this.open=true;}close(){this.open=false;this.dispatch('close');}
  getBoundingClientRect(){return {width:600,left:0,right:600};}all(){return this.children.flatMap(c=>[c,...c.all()]);}
  querySelectorAll(s){return this.all().filter(n=>s==='*'||s[0]==='.'&&n.className?.split(' ').includes(s.slice(1))||n.tagName===s||s.startsWith('[data-')&&(()=>{const m=s.match(/\[data-([^=]+)="([^"]+)"\]/);if(!m)return false;return n.dataset[m[1].replace(/-([a-z])/g,(_,c)=>c.toUpperCase())]===m[2];})()||s[0]==='#'&&n.id===s.slice(1));}
  querySelector(s){return this.querySelectorAll(s)[0];}
 }
 doc.createElement=t=>new Element(t);doc.body=new Element('body');const dialog=new Element('dialog');dialog.id='device-details';doc.body.append(dialog);doc.querySelector=s=>s==='#device-details'?dialog:doc.body.querySelector(s);
 doc.addEventListener=(t,f)=>{const a=doc.listeners.get(t)||[];a.push(f);doc.listeners.set(t,a);};doc.removeEventListener=(t,f)=>doc.listeners.set(t,(doc.listeners.get(t)||[]).filter(x=>x!==f));doc.dispatch=t=>{for(const f of doc.listeners.get(t)||[])f();};return{doc,dialog,Element};
}
function dto(agent=id){const point={timestamp:now-60000,cpu:0,ram_percent:50,swap_percent:0,disk_percent:20,load1:1,load5:2,load15:3,rx_rate:1000,tx_rate:0};return{agent_id:agent,server_now:now,from:now-3600000,to:now,bucket_from:now-3600000,bucket_to:now,interval_ms:60000,source:'minute_metrics',aggregation:'arithmetic_mean',retention_days:30,coverage:'partial',point_limit:1441,oldest_timestamp:point.timestamp,last_timestamp:point.timestamp,points:[point]};}
function fixture(fetch){const {doc,dialog,Element}=dom(),agents=new Map([[id,{agent_id:id,name:'设备',detail_loaded:true}],[other,{agent_id:other,name:'另一个',detail_loaded:true}]]),queue=C.coordinator(),requests=[],plots=[];
 let released=0,restored=0;const pane=new Element('section');pane.className='card-detail-panel';
 class Plot{constructor(opts,data,node){this.options=opts;this.data=data;this.node=node;this.over=new Element('div');plots.push(this);}destroy(){this.destroyed=true;}setSize(){}posToIdx(){return 0;}}
 const details=D.create({document:doc,state:S,agents,coordinator:queue,Plot,Resize:null,management:()=>pane,network:()=>({releaseHistory(){released++;},openHistoryFor(){restored++;}}),fetcher:(url,options)=>{requests.push({url,options});return fetch?fetch(url,options):Promise.resolve(new Response(JSON.stringify(dto(url.includes(other)?other:id))));}});
 return{doc,dialog,Element,agents,queue,details,requests,plots,pane,released:()=>released,restored:()=>restored,close(){details.shutdown();queue.close();}};
}

test('old Agent detail summary gives reinstall guidance in both target and updater-health rows',()=>{
 const {doc,Element}=dom(),vm=require('node:vm'),fs=require('node:fs');
 const context={AgentState:S,YouTubeStatus:require('../web/static/youtube-status.js'),Management:{countries:()=>[]},Card:{trafficView:()=>({}),cycleDays:()=>null,resetText:()=>''},Date,Intl};
 vm.runInNewContext(fs.readFileSync(require.resolve('../web/static/device-details.js'),'utf8'),context);
 const actions=Object.fromEntries(['upgrade','reset','resetFeedback','google','googleFeedback','pause','remove','history'].map(k=>[k,new Element('button')]));
 const summary=context.DetailSummary.create({document:doc,actions,egress:{addresses:new Element('div'),controls:new Element('div')},country:new Element('div'),canWrite:()=>true});
 const agent={version:'v1.0.1',upgrade_v2:false,online:true};
 for(const health of [undefined,{status:'unreachable'}]){
  summary.update({...agent,updater_health:health},{version:'v1.1.0',supported:false,reason_code:'updater_unavailable'},{version:'v1.1.0'});
  const text=summary.management.all().map(n=>n.textContent).join(' ');
  assert.match(text,/版本太旧，请在机器上重装/);assert.doesNotMatch(text,/不用重装/);
 }
});
test('management shows upgrade failure text safely and keeps the rollback help link',()=>{
 const {doc,Element}=dom(),vm=require('node:vm'),fs=require('node:fs');
 const context={AgentState:S,YouTubeStatus:require('../web/static/youtube-status.js'),Management:{countries:()=>[]},Card:{trafficView:()=>({}),cycleDays:()=>null,resetText:()=>''},Date,Intl};
 vm.runInNewContext(fs.readFileSync(require.resolve('../web/static/device-details.js'),'utf8'),context);
 const special='<img src=x onerror=alert(1)>&';
 for(const [status,code,reason] of [
  ['failed','download_stalled','下载失败或太慢'],
  ['rolled_back','checksum_manifest_mismatch','新版本文件校验不通过'],
  ['failed','release_metadata_invalid','新版本文件校验不通过'],
  ['failed','candidate_buildinfo_invalid','新版本文件校验不通过'],
  ['failed','stage_failed','安装新版本文件失败'],
  ['failed','install_failed','安装新版本文件失败'],
  ['failed','restart_failed','新版本启动后没有恢复正常'],
  ['failed','health_timeout','新版本启动后没有恢复正常'],
  ['failed','rollback_failed','回滚未能确认，请检查机器'],
  ['failed','updater_restarted','升级过程中升级服务重启'],
  ['failed','unsupported_platform','当前系统不支持'],
  ['failed','new_code','升级失败（原因代码：new_code）'],
  ['failed','字'.repeat(70),'升级失败（原因代码：'+'字'.repeat(64)+'）'],
  ['failed',special,'升级失败（原因代码：'+special+'）'],
  ['succeeded','health_timeout',null],
 ]){
  const actions=Object.fromEntries(['upgrade','reset','resetFeedback','google','googleFeedback','pause','remove','history'].map(k=>[k,new Element('button')]));
  const summary=context.DetailSummary.create({document:doc,actions,egress:{addresses:new Element('div'),controls:new Element('div')},country:new Element('div'),canWrite:()=>true});
  summary.update({version:'v1.2.0',online:true,upgrade:{status,failure_code:code,failure_message:'untrusted detail'}},{version:'v1.2.0',supported:false,reason_code:'already_latest'},{version:'v1.2.0'});
  const note=summary.management.querySelector('.details-upgrade-failure');
  const prefix=status==='rolled_back'?'上次升级失败，已恢复原版本：':'上次升级失败：';
  assert.equal(note?.textContent,reason===null?undefined:prefix+reason);
  if(code==='rollback_failed')assert.equal(note.querySelector('a').href,S.updaterTroubleshootingURL({version:'v1.2.0'}));
  assert.equal(summary.management.querySelector('img'),undefined);
  const text=summary.management.all().map(n=>n.textContent).join(' ');
  assert.doesNotMatch(text,/untrusted detail/);
  assert.match(text,/已是最新/);
 }
});

test('detail actions reserve accent colors for interactive buttons',()=>{
 const css=require('node:fs').readFileSync(require.resolve('../web/static/device-details.css'),'utf8');
 assert.match(css,/\.upgrade-agent:not\(:disabled\):is\(:hover,:focus-visible\)\{background:var\(--color-accent\)/);
 assert.match(css,/\.remove-agent:not\(:disabled\):is\(:hover,:focus-visible\)\{background:var\(--color-danger\)/);
 assert.match(css,/\.upgrade-agent:disabled,#device-details \.details-danger \.remove-agent:disabled\{background:var\(--color-surface-hover\);color:var\(--muted\);border-color:var\(--line\);cursor:not-allowed/);
});
test('OS1b actual security pane distinguishes platform unavailable from setup and other statuses',()=>{
 const f=fixture();try{for(const [status,reason,label]of [['unavailable','platform_unsupported','此平台暂不支持安全观察'],['unavailable','setup_required','需要配置'],['failed','platform_unsupported','采集失败'],['unavailable','sandbox_unavailable','当前环境无法运行安全观察'],['unavailable','collector_start_failed','本地安全采集服务启动失败'],['no_data','no_sing_box_logs','未发现 sing-box 日志'],['failed','journal_read_failed','采集失败'],['failed','invalid_export','采集失败']]){
  f.agents.get(id).security={supported:true,status,reason};f.details.open(id,'security');f.details.update(f.agents.get(id));
  const text=f.dialog.querySelector('#details-pane-security').all().map(n=>n.textContent).join(' ');assert.ok(text.includes(label),text);
  if(reason==='platform_unsupported'&&status==='unavailable'){assert.ok(!text.includes('需要配置'));assert.ok(!text.includes('0 条'));}
  if(reason==='no_sing_box_logs'){assert.ok(!text.includes('失败')&&!text.includes('no_sing_box_logs')&&!text.includes('等待首次本地审计'),text);}
  if(status==='unavailable'&&/^(sandbox_unavailable|collector_start_failed)$/.test(reason)){assert.ok(!text.includes('需要配置')&&!text.includes('尚未加载')&&!text.includes(reason),text);}
 }assert.equal(f.requests.length,0);}finally{f.close();}
});

test('P5a2 production stable dialog keeps active custom drafts/caret/tab across 20 metadata updates with no history reads',async()=>{
 const f=fixture();f.details.open(id,'resources');await flush();assert.equal(f.requests.length,1);assert.equal(f.plots.length,3);assert.equal(f.plots[0].data[0].length,1);assert.equal(f.plots[0].options.series[1].spanGaps,false);
 const custom=f.dialog.querySelector('.details-custom'),from=custom.all().find(n=>n.attributes['aria-label']==='自定义开始时间');from.value='2026-10-03T12:34';from.selectionStart=5;from.focus();
 for(let i=0;i<20;i++)f.details.update({...f.agents.get(id),name:'SSE'+i});await flush();assert.equal(f.details.snapshot().tab,'resources');assert.equal(f.details.snapshot().draft.from,'2026-10-03T12:34');assert.equal(f.doc.activeElement,from);assert.equal(from.selectionStart,5);assert.equal(f.requests.length,1);
 assert.equal(f.plots[0].data[1][0],0);assert.equal(f.plots[1].data[1][0],50);assert.equal(f.plots[2].data[1][0],1000);f.close();
});
test('R09 CPU, memory and traffic share data and keep percentage/rate axes and keyboard point detail',async()=>{
 const f=fixture();f.details.open(id,'resources');await flush();assert.equal(f.plots.length,3);
 assert.deepEqual(f.plots[0].options.axes[1].values(null,[0,50,100]),[]);assert.deepEqual(f.plots[2].options.axes[1].values(null,[0,250,500]),[]);
 assert.equal(f.plots[1].options.series.length,2,'memory has one visible RAM series');assert.equal(f.plots[1].data.length,2);const point=f.dialog.querySelector('.details-point');point.dispatch('keydown',{key:'Home'});assert.match(point.textContent,/CPU 0.00%/);assert.match(point.textContent,/内存 50.00%/);assert.equal(f.requests.length,1);f.close();
});

test('P5a2 production tab/device/close cancellation destroys plot and fences late real stream data',async()=>{
 let resolve;const f=fixture(()=>new Promise(r=>resolve=r));f.details.open(id,'resources');await flush();assert.equal(f.requests.length,1);
 f.dialog.querySelector('#details-tab-management').dispatch('click');assert.equal(f.requests[0].options.signal.aborted,true);
 resolve(new Response(JSON.stringify(dto())));await flush();assert.equal(f.details.snapshot().tab,'management');assert.equal(f.details.snapshot().points,0);assert.equal(f.plots.length,0);
 f.details.open(other,'resources');await flush();assert.equal(f.requests.length,2);f.details.close();assert.equal(f.requests[1].options.signal.aborted,true);resolve(new Response(JSON.stringify(dto(other))));await flush();assert.equal(f.details.snapshot().open,false);assert.equal(f.details.snapshot().points,0);assert.equal(f.queue.snapshot().active,0);f.close();
});
test('P5a2 production hidden abort retains lease until body settles; visible restores only pending active read',async()=>{
 let cancelCount=0;const f=fixture((_url,options)=>f.requests.length===1?Promise.resolve(new Response(new ReadableStream({pull(){},cancel(){cancelCount++;}}))):Promise.resolve(new Response(JSON.stringify(dto()))));
 f.details.open(id,'resources');await flush();f.doc.hidden=true;f.doc.dispatch('visibilitychange');await flush();assert.equal(cancelCount,1);assert.equal(f.queue.snapshot().active,0);assert.equal(f.plots.length,0);
 f.doc.hidden=false;f.doc.dispatch('visibilitychange');await flush();assert.equal(f.requests.length,2);assert.equal(f.plots.length,3);f.dialog.querySelector('#details-tab-management').dispatch('click');assert.ok(f.plots[0].destroyed);
 f.doc.hidden=true;f.doc.dispatch('visibilitychange');f.doc.hidden=false;f.doc.dispatch('visibilitychange');await flush();assert.equal(f.requests.length,2);f.close();
});
test('P5a2 production native cancel/close cleanup and exact connected focus return without another device borrowing',()=>{
 const f=fixture(),trigger=new f.Element('button');trigger.dataset.focusKey='manage';f.doc.body.append(trigger);
 f.details.open(id,'management',trigger);f.dialog.dispatch('cancel');assert.equal(f.doc.activeElement,trigger);assert.equal(f.doc.body.style.overflow,undefined);
 f.details.open(id,'management',trigger);f.dialog.close();assert.equal(f.details.snapshot().open,false);assert.equal(f.doc.activeElement,trigger);f.close();
});
test('M04 queued close from the previous dialog cannot close an immediately reopened resource view',()=>{
 const f=fixture(),trigger=new f.Element('button');f.doc.body.append(trigger);
 for(let i=0;i<30;i++){f.details.open(id,'resources',trigger);f.dialog.dispatch('cancel');assert.equal(f.doc.activeElement,trigger);f.details.open(id,'resources',trigger);f.dialog.dispatch('close');assert.equal(f.dialog.open,true);assert.equal(f.details.snapshot().tab,'resources');assert.equal(f.doc.body.style.overflow,'hidden');}
 f.dialog.close();assert.equal(f.doc.activeElement,trigger);assert.equal(f.doc.body.style.overflow,undefined);f.close();
});
test('J2 closing the dialog or switching device returns revealed IP addresses to half hidden',()=>{
 const {doc,dialog,Element}=dom(),queue=C.coordinator(),PE=require('../web/static/public-egress-check.js');
 const agents=new Map([[id,{agent_id:id,name:'设备',detail_loaded:true}],[other,{agent_id:other,name:'另一个',detail_loaded:true}]]);
 const panel=PE.createPanel({document:doc,agentId:id,csrf:()=>'t',now:()=>now});
 const pane=new Element('section');pane.append(panel.node);
 const agent=agent_id=>({agent_id,online:true,public_egress_check:{enabled:true,supported:true,pending:false},state:{public_egress:{ipv4:{status:'available',ip:'203.0.113.9',checked_at:now-1000,valid_until:now+1e9},ipv6:{status:'unknown',checked_at:now-1000}}}});
 const details=D.create({document:doc,state:S,agents,coordinator:queue,Plot:class{},Resize:null,management:()=>pane,conceal:()=>panel.conceal(),fetcher:()=>new Promise(()=>{})});
 try{
  panel.update(agent(id));details.open(id,'management');
  const eye=panel.elements.eye,ipv4=()=>panel.elements.rows.ipv4.text.textContent;
  assert.equal(ipv4(),'IPv4：203.0.*.*');eye.dispatch('click');assert.equal(ipv4(),'IPv4：203.0.113.9');
  details.update(agents.get(id));assert.equal(ipv4(),'IPv4：203.0.113.9','a refresh while open keeps the choice');
  details.close();assert.equal(ipv4(),'IPv4：203.0.*.*','closing conceals');
  details.open(id,'management');assert.equal(ipv4(),'IPv4：203.0.*.*','reopening starts half hidden');
  eye.dispatch('click');assert.equal(ipv4(),'IPv4：203.0.113.9');
  details.open(other,'management');assert.equal(ipv4(),'IPv4：203.0.*.*','another device starts half hidden');
 }finally{details.shutdown();queue.close();}
});

test('R09 four tabs exclude network and attempts cannot open its removed host',()=>{
 const f=fixture();f.details.open(id);assert.equal(f.details.snapshot().tab,'overview');assert.equal(f.dialog.querySelector('#details-tab-network'),undefined);f.details.open(id,'network');assert.equal(f.details.snapshot().tab,'overview');f.close();
});
test('R09 security records are bounded, incomplete sources are explicit, and shares use total events',()=>{
 const f=fixture(),sources=Array.from({length:100},(_,i)=>({ip:'198.51.100.'+(i+1),count:100-i,first_seen:now-60000,last_seen:now}));
 f.agents.get(id).security={supported:true,status:'partial',updated_at:now,current:{status:'partial',window_start:now-86400000,window_end:now,collected_at:now,total_events:10000,tracked_sources:154,dropped_sources:54,sources}};
 f.details.open(id,'security');const text=f.dialog.all().map(n=>n.textContent).join(' ');assert.doesNotMatch(text,/近 24 小时/);assert.match(text,/只显示前 100 个来源/);assert.match(text,/1.0%/);const rows=f.dialog.querySelectorAll('.details-security-row').slice(1);assert.equal(rows.filter(n=>!n.hidden).length,8);const toggle=f.dialog.all().find(n=>n.textContent==='显示全部已记录来源（100 个）');toggle.dispatch('click');assert.equal(rows.filter(n=>!n.hidden).length,100);f.close();
});
