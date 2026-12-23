// Real Server + isolated SQLite + executable Agent protocol simulator.
// Simulator uses a local Clash-compatible target. It does not validate Linux Agent runtime or real Internet routing.
const fs=require('node:fs'),path=require('node:path'),cp=require('node:child_process'),http=require('node:http'),crypto=require('node:crypto'),assert=require('node:assert/strict');
const {chromium}=require(process.env.M02_PLAYWRIGHT||(()=>{throw Error('Set M02_PLAYWRIGHT to the required local dependency or artifact path');})());
const root=process.env.M02_ROOT||(()=>{throw Error('Set M02_ROOT to the required local dependency or artifact path');})(),variant=process.argv[2]||'before-real',out=path.join(root,variant);fs.mkdirSync(out,{recursive:true});
const exe=process.env.M02_SERVER||path.join(root,'../m02-server-before.exe'),db=path.join(out,'isolated.sqlite'),hash=path.join(root,'password.hash');
assert(!fs.existsSync(db),'use a new variant; never overwrite a previous database');
fs.writeFileSync(path.join(out,'update-check.json'),JSON.stringify({enabled:false,latest:'',checked_at:0}),{mode:0o600});
const trace=[],checks=[],errors=[];let server,browser,context,clash,current='A',reject=false,sequence=0,origin,agent,port;
const record=(kind,value)=>trace.push({time:Date.now(),kind,...value});
const json=async(url,method='GET',body,token)=>{const r=await fetch(url,{method,headers:{...(body?{'Content-Type':'application/json'}:{}),...(token?{Authorization:'Bearer '+token}:{})},body:body?JSON.stringify(body):undefined});const text=await r.text();let data;try{data=JSON.parse(text)}catch{data=text}record('protocol',{method,url,status:r.status,data});return {status:r.status,data};};
const wait=ms=>new Promise(r=>setTimeout(r,ms));
async function start(){server=cp.spawn(exe,['serve','--listen','127.0.0.1:'+port,'--db',db,'--offline-timeout','120s','--web-password-hash-file',hash,'--web-public-origin',origin,'--web-allow-insecure-http'],{windowsHide:true});server.stdout.on('data',b=>fs.appendFileSync(path.join(out,'server.log'),b));server.stderr.on('data',b=>fs.appendFileSync(path.join(out,'server.log'),b));for(let i=0;i<100;i++){if(server.exitCode!==null)throw Error('Server exited '+server.exitCode+': '+fs.readFileSync(path.join(out,'server.log'),'utf8').slice(-8000));try{await fetch(origin+'/login');return;}catch{await wait(50)}}throw Error('Server startup timeout');}
async function stop(){if(server&&server.exitCode===null){server.kill();await new Promise(r=>server.once('exit',r));}}
async function report(a=agent){sequence++;const body={agent_id:a.id,epoch:1,session_id:'isolated-m02',sequence,collected_at:Date.now(),hostname:a.name,os:'Debian 12',arch:'amd64',agent_version:'v1.0.0',network_quality:true,boot_id:'isolated-boot',uptime:sequence,cpu_percent:sequence%70,cpu_cores:4,load1:0,load5:0,load15:0,ram_used:4e9,ram_total:8e9,ram_percent:50,swap_used:0,swap_total:0,swap_percent:0,disk_used:3e9,disk_total:10e9,disk_percent:30,rx_bytes:sequence*1000,tx_bytes:sequence*500};const r=await json(origin+'/api/v1/report','POST',body,a.token);assert.equal(r.status,200);assert.equal(r.data.accepted,true);}
async function snapshot(a=agent){const r=await json(origin+'/api/v1/agent/outbounds','POST',{available:true,status:'connected',order_source:'config',selectors:[{name:'Proxy',current,choices:['A','B']}]},a.token);assert.equal(r.status,200);}
async function execute(){let job;for(let i=0;i<80;i++){const r=await json(origin+'/api/v1/agent/jobs/claim','POST',{protocol_version:1,agent_epoch:1,session_id:'isolated-m02',supported_probe_types:['singbox_selector_switch']},agent.token);if(r.status===200){job=r.data;break}assert.equal(r.status,204);await wait(100)}assert(job,'real queued job must be claimed');const started=Date.now();const before=await json(clash.url+'/proxies');assert(before.data.proxies.Proxy.all.includes(job.config.choice));const put=await json(clash.url+'/proxies/Proxy','PUT',{name:job.config.choice});const after=await json(clash.url+'/proxies');const success=put.status===204&&after.data.proxies.Proxy.now===job.config.choice;await snapshot();const r=await json(origin+'/api/v1/agent/jobs/'+job.job_id+'/result','POST',{protocol_version:1,lease_token:job.lease_token,attempt:job.attempt,agent_epoch:1,session_id:'isolated-m02',started_at:started,finished_at:Date.now(),duration_ms:Date.now()-started,success,...(!success?{error_category:'target_rejected',error_message:'controlled target rejection'}:{}),result:{current:after.data.proxies.Proxy.now,changed:before.data.proxies.Proxy.now!==after.data.proxies.Proxy.now}},agent.token);assert.equal(r.status,200);return {job,success};}
async function login(page){for(let attempt=0;attempt<3;attempt++){if(attempt>0||new URL(page.url()).pathname!=='/login'){try{await page.goto(origin+'/login',{waitUntil:'load'});}catch(e){if(!/ERR_ABORTED|interrupted by another navigation/i.test(String(e)))throw e;}}await page.waitForURL(u=>u.origin===origin&&u.pathname==='/login',{waitUntil:'load'});await page.waitForLoadState('networkidle');await page.locator('#password').waitFor({state:'visible'});await page.locator('#password').fill('isolated-m02-password');try{await Promise.all([page.waitForURL(u=>u.origin===origin&&u.pathname!=='/login',{timeout:10000,waitUntil:'domcontentloaded'}),page.locator('button[type="submit"]').click()]);break;}catch(e){if(attempt===2)throw e;}}await page.locator('.agent-card').first().waitFor();await page.waitForFunction(()=>typeof agents!=='undefined'&&agents.size===8);}
const check=async(name,fn)=>{try{const value=await fn();assert(value);checks.push({name,pass:true});}catch(e){checks.push({name,pass:false,error:e.stack});if(context){const page=context.pages()[0];await page.keyboard.press('Escape').catch(()=>{});}}fs.writeFileSync(path.join(out,'progress.json'),JSON.stringify({checks,trace,errors},null,2));};
(async()=>{
const entries=[];for(let i=0;i<8;i++){const name='Isolated '+String(i).padStart(2,'0');const text=cp.execFileSync(exe,['agent','add',name,'--db',db],{windowsHide:true,encoding:'utf8'});entries.push({name,id:text.match(/Agent ID: (\w+)/)[1],token:text.match(/Token: (\S+)/)[1]});}agent=entries.at(-1);
const portServer=http.createServer();await require('./lib/browser-safe-port.cjs').listen(portServer);port=portServer.address().port;await new Promise(r=>portServer.close(r));origin='http://127.0.0.1:'+port;await start();
for(const a of entries){await report(a);await snapshot(a)}
clash=http.createServer((req,res)=>{record('clash-request',{method:req.method,url:req.url});if(req.method==='GET'){res.setHeader('Content-Type','application/json');return res.end(JSON.stringify({proxies:{Proxy:{type:'Selector',now:current,all:['A','B']}}}))}let b='';req.on('data',v=>b+=v);req.on('end',()=>{if(reject){res.writeHead(503);return res.end('controlled rejection')}current=JSON.parse(b).name;res.writeHead(204);res.end()})});await new Promise(r=>clash.listen(0,'127.0.0.1',r));clash.url='http://127.0.0.1:'+clash.address().port;
browser=await chromium.launch({headless:true,executablePath:process.env.M02_CHROMIUM||(()=>{throw Error('Set M02_CHROMIUM to the required local dependency or artifact path');})()});context=await browser.newContext({viewport:{width:1440,height:1000},...(process.env.M02_RECORD_VIDEO==='0'?{}:{recordVideo:{dir:out}})});const page=await context.newPage();page.on('pageerror',e=>errors.push(e.message));page.on('request',r=>{if(r.url().includes('/api/'))record('browser-request',{method:r.method(),url:r.url(),payload:r.postData()})});page.on('response',r=>{if(r.url().includes('/api/'))record('browser-response',{url:r.url(),status:r.status()})});
await page.addInitScript(()=>{window.m02Events=[];const log=(kind,detail)=>m02Events.push({time:performance.now(),kind,y:scrollY,active:document.activeElement?.outerHTML?.slice(0,180),...detail});for(const name of ['focus','scroll','wheel'])addEventListener(name,e=>log(name,{target:e.target?.id||e.target?.tagName}),true);const focus=HTMLElement.prototype.focus;HTMLElement.prototype.focus=function(...args){log('focus-call',{target:this.outerHTML.slice(0,180),args,stack:new Error().stack});return focus.apply(this,args)};const scroll=window.scrollTo;window.scrollTo=function(...args){log('scrollTo',{args,stack:new Error().stack});return scroll.apply(this,args)};});
await login(page);const card=page.locator('[data-agent-id="'+agent.id+'"]'),trigger=card.locator('.selector-trigger');await trigger.waitFor();
const snap=()=>page.evaluate(()=>{
 const dialog=document.querySelector('dialog.selector-dialog');
 const rect=dialog?.getBoundingClientRect();
 return {
  y:scrollY,open:Boolean(dialog?.open),
  centerOffset:rect?rect.top+(rect.height-innerHeight)/2:null,
  focusInside:Boolean(dialog?.contains(document.activeElement)),
  triggerFocused:document.activeElement?.classList.contains('selector-trigger'),
  active:document.activeElement?.dataset.selectorKind||document.activeElement?.tagName,
  overflow:document.body.style.overflow,
 };
});
await check('R33 dialog stays centered and focused through wheel/SSE; Esc restores trigger and keyboard page scroll (30 rounds)',async()=>{
 const rounds=[];
 for(let i=0;i<30;i++){
  // Keep the simulated Agent's outbound snapshot fresh on slow browser hosts.
  if(i%5===0)await snapshot();
  await page.keyboard.press('Control+Home');
  await page.waitForFunction(()=>scrollY===0);
  await trigger.scrollIntoViewIfNeeded();
  const before=await snap();
  await trigger.click();
  await page.locator('dialog.selector-dialog[open]').waitFor();
  const opened=await snap();
  await report();
  await page.waitForFunction(n=>agents.get(n.id)?.state.uptime===n.sequence,{id:agent.id,sequence});
  await page.evaluate(()=>refresh());
  const refreshed=await snap();
  await page.locator('dialog.selector-dialog').hover();
  await page.mouse.wheel(0,-250);
  await wait(100);
  const wheel=await snap();
  await report();
  await page.waitForFunction(n=>agents.get(n.id)?.state.uptime===n.sequence,{id:agent.id,sequence});
  const after=await snap();
  await page.keyboard.press('Escape');
  const closed=await snap();
  await page.keyboard.press('Control+Home');
  await page.waitForFunction(()=>scrollY===0);
  const keyboard=await snap();
  // The async pending-switch check can temporarily add a status row.
  // Measure the modal's center so a height change still has to stay centered.
  const centeredAndFocused=[opened,refreshed,wheel,after].every(state=>
   state.open&&state.focusInside&&Math.abs(state.centerOffset)<2);
  const pass=before.y>0&&centeredAndFocused&&Math.abs(opened.y-before.y)<2&&
    Math.abs(refreshed.y-opened.y)<2&&Math.abs(after.y-wheel.y)<2&&
    !closed.open&&closed.triggerFocused&&keyboard.y===0;
  rounds.push({before,opened,refreshed,wheel,after,closed,keyboard,pass});
 }
 fs.writeFileSync(path.join(out,'scroll.json'),JSON.stringify(rounds,null,2));
 return rounds.every(r=>r.pass);
});
await page.screenshot({path:path.join(out,'before-switch.png'),fullPage:true});
await report();await snapshot();
await check('real switch A→B: select draft→explicit switch→Server→SQLite→Agent claim→target PUT→snapshot→result',async()=>{await trigger.click();const before=trace.filter(e=>e.kind==='browser-request'&&e.method==='POST'&&e.url.endsWith('/outbounds/switch')).length;await page.locator('select[data-selector-kind="choice"]').selectOption('B');assert.equal(trace.filter(e=>e.kind==='browser-request'&&e.method==='POST'&&e.url.endsWith('/outbounds/switch')).length,before,'select only updates draft');await page.locator('[data-selector-kind="submit"]').waitFor({state:'visible'});for(let i=0;i<60&&!await page.locator('[data-selector-kind="submit"]').isEnabled();i++)await wait(100);await page.locator('[data-selector-kind="submit"]').click();const result=await execute();await page.waitForFunction(id=>agents.get(id)?.outbounds?.selectors?.[0]?.current==='B',agent.id);await page.waitForFunction(id=>!selectorController.model(id).active,agent.id);const job=await page.evaluate(async id=>fetch('/api/v1/web/jobs/'+id).then(r=>r.json()),result.job.job_id);record('verified-job',job);return result.success&&job.operation_status==='success'&&current==='B'});
await page.screenshot({path:path.join(out,'after-switch.png'),fullPage:true});await page.keyboard.press('Escape');
await check('page refresh reads persisted B',async()=>{await page.reload();await page.waitForFunction(id=>agents.get(id)?.outbounds?.selectors?.[0]?.current==='B',agent.id);return true});
await check('Server restart with same SQLite reads persisted B without new snapshot',async()=>{await stop();await start();await login(page);await page.waitForFunction(id=>agents.get(id)?.outbounds?.selectors?.[0]?.current==='B',agent.id);return true});
await check('controlled target rejects B→A; actual failed job does not change B',async()=>{reject=true;await trigger.click();await page.locator('select[data-selector-kind="choice"]').selectOption('A');for(let i=0;i<60&&!await page.locator('[data-selector-kind="submit"]').isEnabled();i++)await wait(100);await page.locator('[data-selector-kind="submit"]').click();const result=await execute();const job=await page.evaluate(async id=>fetch('/api/v1/web/jobs/'+id).then(r=>r.json()),result.job.job_id);record('verified-failed-job',job);return !result.success&&job.operation_status==='failed'&&current==='B'});await page.waitForFunction(id=>!selectorController.model(id).active,agent.id);await page.keyboard.press('Escape');await page.locator('#action-confirm[open]').waitFor();await page.getByRole('button',{name:'放弃修改',exact:true}).click();await page.waitForFunction(()=>!document.querySelector('#selector-popover').open);
await check('real Server rejects invalid choice / CSRF and preserves idempotent job with no duplicate execution',async()=>{await report();const endpoint='/api/v1/web/agents/'+agent.id+'/outbounds/switch';const send=(payload,bad=false)=>page.evaluate(async({endpoint,payload,bad})=>{const session=await fetch('/api/v1/web/session').then(r=>r.json());const r=await fetch(endpoint,{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':bad?'invalid':session.csrf_token},body:JSON.stringify(payload)});return {status:r.status,data:await r.json()}},{endpoint,payload,bad});const invalid=await send({request_id:crypto.randomUUID().replaceAll('-',''),selector:'Proxy',choice:'removed'});assert.equal(invalid.status,409);const csrf=await send({request_id:crypto.randomUUID().replaceAll('-',''),selector:'Proxy',choice:'A'},true);assert.equal(csrf.status,403);const payload={request_id:crypto.randomUUID().replaceAll('-',''),selector:'Proxy',choice:'B'};const first=await send(payload),replay=await send(payload);assert.equal(first.status,201);assert.equal(replay.status,200);assert.equal(first.data.job_id,replay.data.job_id);assert.equal(replay.data.created,false);const pending=await send({...payload,request_id:crypto.randomUUID().replaceAll('-','')});assert.equal(pending.status,409);reject=false;const result=await execute();assert.equal(result.job.job_id,first.data.job_id);assert(result.success);const finished=await send(payload);assert.equal(finished.status,200);assert.equal(finished.data.job_id,first.data.job_id);record('verified-server-rejections',{invalid,csrf,first,replay,pending,finished});return true});
await check('compact list trigger completes real switch B→A and restores focus',async()=>{
 await page.locator('[data-view=list]').click();const compact=page.locator('.banner-row[data-agent-id="'+agent.id+'"] .selector-compact');await compact.waitFor();await report();await snapshot();await compact.click();assert.equal(await compact.getAttribute('aria-expanded'),'true');
 const before=trace.filter(e=>e.kind==='browser-request'&&e.method==='POST'&&e.url.endsWith('/outbounds/switch')).length;await page.locator('select[data-selector-kind="choice"]').selectOption('A');assert.equal(trace.filter(e=>e.kind==='browser-request'&&e.method==='POST'&&e.url.endsWith('/outbounds/switch')).length,before);
 await page.waitForFunction(()=>!document.querySelector('[data-selector-kind="submit"]').disabled);await page.locator('[data-selector-kind="submit"]').click();const result=await execute();await page.waitForFunction(id=>agents.get(id)?.outbounds?.selectors?.[0]?.current==='A'&&!selectorController.model(id).active,agent.id);assert(result.success&&current==='A');await page.keyboard.press('Escape');assert(await compact.evaluate(n=>n===document.activeElement));assert.equal(await compact.getAttribute('aria-expanded'),'false');return true;
});
// The region checks that stood here belong to the catalog-era dialog, which R07 replaced; the real-chain checks of the new dialog are part of stage E.
fs.writeFileSync(path.join(out,'scroll-focus-events.json'),JSON.stringify(await page.evaluate(()=>m02Events),null,2));
const sqlite=cp.execFileSync(process.env.R31_PYTHON||(process.platform==='win32'?'python':'python3'),['-c',"import sqlite3,json,sys;c=sqlite3.connect('file:'+sys.argv[1]+'?mode=ro',uri=True);c.row_factory=sqlite3.Row;print(json.dumps({t:[dict(r) for r in c.execute(q)] for t,q in [('jobs','select id,agent_id,probe_type,status,attempt,config_json from probe_jobs'),('results','select job_id,success,payload_json from probe_results'),('snapshots','select agent_id,payload_json from agent_outbound_snapshots')]}))",db],{encoding:'utf8',windowsHide:true});fs.writeFileSync(path.join(out,'sqlite-proof.json'),sqlite);
const reportFile={variant,origin,db,serverSHA256:crypto.createHash('sha256').update(fs.readFileSync(exe)).digest('hex'),browser:browser.version(),boundary:'Real Server routes/storage/auth. Controlled Agent protocol simulator with local Clash target; no real Internet traffic or Linux Agent Runner.',checks,errors,trace};fs.writeFileSync(path.join(out,'results.json'),JSON.stringify(reportFile,null,2));console.log(JSON.stringify({variant,checks,errors}));if(checks.some(c=>!c.pass)||errors.length)process.exitCode=1;
})().catch(e=>{fs.writeFileSync(path.join(out,'failure.txt'),e.stack);console.error(e);process.exitCode=1}).finally(async()=>{if(context)await context.close();if(browser)await browser.close();if(clash){clash.closeAllConnections();clash.close()}await stop()});
