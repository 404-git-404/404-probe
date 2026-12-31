'use strict';

const assert=require('node:assert/strict');
const {createHash}=require('node:crypto');
const {execFileSync}=require('node:child_process');
const fs=require('node:fs');
const http=require('node:http');
const https=require('node:https');
const os=require('node:os');
const path=require('node:path');
const {before,after,test}=require('node:test');
const {setTimeout:delay}=require('node:timers/promises');
const {chromium}=require(process.env.M02_PLAYWRIGHT);
const {start,ID}=require('./lib/v110-dashboard-fixture.cjs');
const {listen}=require('./lib/browser-safe-port.cjs');

const source=path.resolve(__dirname,'../web/static');
const device=ID(0);
const originPolicy="default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";
const digest=value=>createHash('sha256').update(value).digest('hex');
const mime={'.js':'text/javascript','.css':'text/css','.svg':'image/svg+xml','.html':'text/html'};
const cards='.agent-card';
const firstCard=`.agent-card[data-agent-id="${device}"]`;
const pendingClearKey='404-probe.dashboard.pending-clear';
let browser,tls,directory;
const browserCase=(name,run)=>test(name,{timeout:60000},run);

before(async()=>{
  directory=fs.mkdtempSync(path.join(os.tmpdir(),'cx4-tls-'));
  const key=path.join(directory,'key.pem'),cert=path.join(directory,'cert.pem');
  execFileSync('openssl',['req','-x509','-newkey','rsa:2048','-nodes','-keyout',key,'-out',cert,
    '-days','1','-subj','/CN=localhost','-addext','subjectAltName=IP:127.0.0.1'],{stdio:'ignore'});
  const pem=execFileSync('openssl',['x509','-in',cert,'-pubkey','-noout']);
  const der=execFileSync('openssl',['pkey','-pubin','-outform','der'],{input:pem});
  const spki=createHash('sha256').update(der).digest('base64');
  tls={key:fs.readFileSync(key),cert:fs.readFileSync(cert)};
  browser=await chromium.launch({headless:true,executablePath:process.env.M02_CHROMIUM,
    ignoreDefaultArgs:['--hide-scrollbars'],args:[`--ignore-certificate-errors-spki-list=${spki}`]});
});
after(async()=>{
  await browser?.close();
  if(directory)fs.rmSync(directory,{recursive:true,force:true});
});

function shell(root,revision){
  const files=new Map();
  const pathFor=new Map();
  let html=fs.readFileSync(path.join(root,'index.html'),'utf8');
  const hasSnapshot=html.includes('name="dashboard-shell"');
  html=html.replace(/((?:src|href)=")\/([^"\s]+\.(?:js|css))"/g,(_,attr,name)=>{
    const raw=name==='skin.css'?Buffer.alloc(0):fs.readFileSync(path.join(root,name));
    const value=revision&&name==='app.js'?Buffer.concat([raw,Buffer.from('\n// next synthetic shell\n')]):raw;
    const legacy=name==='skin.css'||(name==='style.css'&&!hasSnapshot);
    const url=legacy?'/'+name:`/assets/${digest(value)}/${name}`;
    files.set(url,value);
    pathFor.set(name,url);
    return `${attr}${url}"`;
  });
  const version=digest(html);
  html=html.replace('<meta name="dashboard-shell" content="">',`<meta name="dashboard-shell" content="${version}">`);
  const sw=path.join(root,'sw.js');
  const worker=fs.existsSync(sw)?fs.readFileSync(sw,'utf8').replace('/dashboard-snapshot-db.js',pathFor.get('dashboard-snapshot-db.js')):null;
  return {version,worker,html,files};
}

async function fixture(t,{root=source,rollbackRoot=root,nearby=false,latency=0}={}){
  const builds=[shell(root,0),shell(root,1),shell(rollbackRoot,0)];
  const state={revision:0,authenticated:true,expires:Date.now()+600000,hits:[],pages:0,dashboardDelay:0,pause:false,
    workerError:false,assetError:false,authDelay:0,latency,requests:[],skin:0};
  const mock=await start({n:28,async handle({req,res,url,body,json}){
    const name=url.pathname;
    const version=builds[state.revision];
    state.hits.push({path:name,method:req.method,query:url.search,headers:req.headers});
    if(name==='/'||name==='/index.html'){
      state.pages++;
      if(!state.authenticated) {
        if(state.authDelay)await delay(state.authDelay);
        res.writeHead(303,{Location:'/login','Cache-Control':'no-store'});res.end();return true;
      }
      res.writeHead(200,{'Content-Type':'text/html; charset=utf-8','Cache-Control':'no-store',ETag:'"'+version.version+'"','Content-Security-Policy':originPolicy});
      res.end(version.html);return true;
    }
    if(name==='/login'){
      if(req.method==='POST'){
        state.authenticated=true;
        res.writeHead(303,{Location:'/','Cache-Control':'no-store'});res.end();return true;
      }
      res.writeHead(200,{'Content-Type':'text/html','Cache-Control':'no-store','X-Content-Type-Options':'nosniff'});
      res.end('<!doctype html><title>登录</title><h1 id="login-page">登录</h1><form method="post"><button>登录</button></form>');return true;
    }
    if(name==='/logout'){
      state.authenticated=false;
      res.writeHead(303,{Location:'/login','Cache-Control':'no-store'});res.end();return true;
    }
    if(name==='/sw.js'){
      const worker=state.workerError?'throw new Error("fixture worker failure");':version.worker;
      const active=state.revision!==2&&worker;
      res.writeHead(active?200:404,{'Content-Type':'text/javascript','Cache-Control':'private, no-cache'});
      res.end(active?worker:'');return true;
    }
    if(name==='/skin.css'){
      res.writeHead(200,{'Content-Type':'text/css','Cache-Control':'private, no-cache',ETag:`"skin-${state.skin}"`});
      res.end(`:root{--cx4-skin:${state.skin}}`);return true;
    }
    if(name.startsWith('/assets/')||name==='/style.css'){
      if(state.loginAsset&&name.endsWith('/'+state.loginAsset)){
        res.writeHead(303,{Location:'/login','Cache-Control':'no-store'});res.end();return true;
      }
      const file=version.files.get(name);
      if(file&&!(state.assetError&&name.endsWith('/app.js'))){
        res.writeHead(200,{'Content-Type':mime[path.extname(name)],'Cache-Control':name==='/style.css'?'private, no-cache':'public, max-age=31536000, immutable'});
        res.end(file);
      }else{res.writeHead(404,{'Cache-Control':'no-store'});res.end();}
      return true;
    }
    if(name.startsWith('/api/')&&(!state.authenticated||state.unauthorizedPath===name)){
      if(state.authDelay)await delay(state.authDelay);
      json({error:{code:'unauthorized'}},401);return true;
    }
    if(name==='/api/v1/web/session'){
      json({csrf_token:'snapshot-must-not-contain-this',expires_at:state.expires,principal:'admin'});return true;
    }
    if(name==='/api/v1/web/dashboard'){
      if(state.holdDashboard){
        const hold=state.holdDashboard;
        state.holdDashboard=null;
        hold.started();
        await hold.response;
      }
      if(state.dashboardDelay)await delay(state.dashboardDelay);
      if(state.pause)return true;
      if(nearby&&req.headers['x-404-probe-dashboard-fresh']==='1')res.setHeader('X-404-Probe-Node','synthetic-nearby');
    }
    if(name==='/api/v1/web/panel'){
      json(nearby?{enabled:true,node:'synthetic-nearby',label:'就近面板',upstream:'ok',writable:true}:{enabled:false});return true;
    }
    if(name==='/api/v1/web/clock'){
      json({cities:[{name:'伦敦',timezone:'Europe/London',weather:{weather_code:0,temperature_c:12}}]});return true;
    }
    if(name==='/api/v1/web/scores'){
      json({computed_at:1000,server_now:1000,items:{[device]:{overall:{grade:'A',score:85}}}});return true;
    }
    if(name==='/api/v1/web/agents') {json({items:mock.state.items});return true;}
    if(name==='/api/v1/web/jobs') {json({items:[]});return true;}
    if(name==='/api/v1/web/jobs/switch-result') {json({operation_status:'success',result:{current:'新出口'}});return true;}
    if(name.endsWith('/outbounds/switch')) {json({job_id:'switch-result'},202);return true;}
    if(name==='/api/v1/web/settings/password'&&req.method==='POST'){
      state.authenticated=false;json({});return true;
    }
    if(name==='/api/v1/web/backup/restore'&&req.method==='POST'){json({},202);return true;}
    if(name==='/api/v1/web/sessions'){json({sessions:state.sessions||[]});return true;}
    if(name==='/api/v1/web/sessions/revoke'&&req.method==='POST'){
      const current=Boolean(body.all||state.sessions.some(row=>row.id===body.id&&row.current));
      state.sessions=body.all?[]:state.sessions.filter(row=>row.id!==body.id);
      if(current)state.authenticated=false;
      json({current_ended:current});return true;
    }
    if(name.endsWith('/outages')){json({details:[],offline:false}); return true;}
    if(name.endsWith('/network-quality/fleet')){
      if(state.networkDelay)await delay(state.networkDelay);
      const machines=mock.state.items.filter(a=>!url.searchParams.has('agent_id')||a.agent_id===url.searchParams.get('agent_id'))
        .map(a=>({agent_id:a.agent_id,name:a.name,status:'online',objects:[],lines:[]}));
      json({start:1,end:86400000,now:Date.now(),machines});return true;
    }
    if(name.endsWith('/network-quality/alerts')){json([]);return true;}
    return false;
  }});
  const proxy=https.createServer(tls,async(req,res)=>{
    state.requests.push(req.url);
    if(state.latency)await delay(state.latency);
    if(req.destroyed||state.stall)return;
    const forwarded=http.request(mock.base+req.url,{method:req.method,headers:req.headers},result=>{
      res.writeHead(result.statusCode,result.headers);result.pipe(res);
    });
    forwarded.on('error',()=>{if(!res.destroyed)res.destroy();});
    req.pipe(forwarded);
    res.on('close',()=>forwarded.destroy());
  });
  const port=await listen(proxy);
  t.after(()=>{proxy.closeAllConnections();proxy.close();mock.close();});
  return {mock,state,base:`https://127.0.0.1:${port}`,builds};
}

async function session(t,f,{width=1440,worker='allow',saveData=true,makeIDBFail=false}={}){
  const context=await browser.newContext({viewport:{width,height:width===390?844:1000},locale:'zh-CN',timezoneId:'UTC',
    colorScheme:'dark',reducedMotion:'reduce',serviceWorkers:worker});
  t.after(()=>context.close());
  await context.addInitScript(({saveData,makeIDBFail})=>{
    if(navigator.connection)Object.defineProperty(navigator.connection,'saveData',{value:saveData});
    if(makeIDBFail)Object.defineProperty(window,'indexedDB',{get(){throw new Error('fixture IndexedDB unavailable');}});
    localStorage.setItem('404-probe.theme.v1','dark');
  },{saveData,makeIDBFail});
  const page=await context.newPage(),errors=[];
  page.setDefaultTimeout(10000);
  page.on('pageerror',error=>errors.push(error.message));
  const go=(suffix='')=>page.goto(f.base+'/'+suffix,{waitUntil:'commit'});
  return {page,context,go,errors};
}
function visible(page,selector){return page.locator(selector).first().waitFor({state:'visible'});}
async function home(page,count=28){
  await page.waitForFunction(({cards,count})=>document.querySelectorAll(cards).length===count,{cards,count});
  await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
}
async function prime(s){
  await s.go();await home(s.page);
  await s.page.waitForFunction(async()=>Boolean(navigator.serviceWorker.controller&&
    (await DashboardSnapshotDB.read(true)).data?.dashboard?.items?.length===28&&
    (await (await caches.open('404-probe-shell-v1')).match('/'))&&
    (await (await caches.open('404-probe-pictures-v1')).match('/skin.css'))));
}

const dashboardDB=page=>page.evaluate(()=>DashboardSnapshotDB.read(true));
const loginDB=page=>page.evaluate(()=>new Promise((resolve,reject)=>{
  const open=indexedDB.open('404-probe-dashboard',1);
  open.onerror=()=>reject(open.error);
  open.onsuccess=()=>{
    const db=open.result,tx=db.transaction('panel');
    const get=tx.objectStore('panel').get('data');
    get.onsuccess=()=>resolve(get.result||null);
    tx.oncomplete=()=>db.close();
  };
}));

browserCase('reopen draws cached cards, holds the notice for two seconds, and updates the mounted cards',async t=>{
  const f=await fixture(t,{nearby:true});
  const s=await session(t,f);
  f.mock.state.items[0].state.public_egress={ipv4:{ip:'203.0.113.237'},ipv6:{ip:'2001:db8:85a3::77'}};
  await prime(s);
  const raw=JSON.stringify(await dashboardDB(s.page));
  for(const value of ['snapshot-must-not-contain-this','203.0.113.237','2001:db8:85a3::77'])assert(!raw.includes(value));
  assert(raw.includes('203.0.*.*'));
  f.state.dashboardDelay=3300;
  f.mock.state.items[0].name='Synthetic changed in place';
  await s.go();await home(s.page);
  await s.page.evaluate(()=>{
    window.previousCard=document.querySelector('.agent-card[data-agent-id="00000000000000000000000000000001"]');
    document.querySelector('#dashboard-search').value='Synthetic';
    document.querySelector('#dashboard-search').dispatchEvent(new Event('input',{bubbles:true}));
    window.scrollTo(0,350);
  });
  assert.equal(await s.page.locator('#snapshot-stream').isVisible(),false);
  assert(await s.page.locator(firstCard).getAttribute('aria-label').then(text=>text.includes('Synthetic-LAX-1')));
  await visible(s.page,'#snapshot-stream');
  assert.match(await s.page.locator('#snapshot-stream').textContent(),/^\d\d:\d\d 的数据$/);
  const y=await s.page.evaluate(()=>scrollY);
  await s.page.waitForFunction(()=>window.previousCard.getAttribute('aria-label').includes('changed in place'));
  assert(await s.page.evaluate(()=>window.previousCard.isConnected));
  assert.equal(await s.page.locator('#dashboard-search').inputValue(),'Synthetic');
  assert.equal(await s.page.evaluate(()=>scrollY),y);
  await s.page.locator('#snapshot-stream').waitFor({state:'hidden'});
  assert(f.state.hits.some(hit=>hit.path==='/api/v1/web/dashboard'&&hit.headers['x-404-probe-dashboard-fresh']==='1'));
  await s.go('#network/'+device);
  await s.page.reload({waitUntil:'commit'});
  await visible(s.page,'#dashboard-panel');
  await visible(s.page,'#dashboard-network-machines [aria-current="page"]');
  assert.deepEqual(s.errors,[]);
});

browserCase('an offline reopen keeps the last screen and times out a queued mutating action',async t=>{
  const f=await fixture(t);
  const s=await session(t,f);
  await prime(s);
  f.state.pause=true;
  await s.context.setOffline(true);
  await s.go();await home(s.page);
  await s.page.evaluate(()=>{void openPlanDialog(agents.get('00000000000000000000000000000001'));});
  await visible(s.page,'#snapshot-stream');
  await s.page.waitForFunction(()=>document.getElementById('snapshot-stream').textContent==='还没连上，请稍后再试');
  assert.equal(await s.page.locator('#plan-dialog').isVisible(),false);
  assert.equal(f.state.hits.filter(hit=>hit.method==='PUT').length,0);
});

browserCase('a switch clicked on a snapshot opens against the fresh selector and posts just once',async t=>{
  const f=await fixture(t);
  const s=await session(t,f);
  await prime(s);
  f.state.dashboardDelay=2600;
  f.mock.state.items[0].outbounds.selectors[0].choices=['直连','新出口'];
  await s.go();await home(s.page);
  const trigger=s.page.locator(firstCard+' [aria-controls="selector-popover"]');
  await trigger.evaluate(button=>{button.click();button.click();});
  assert.equal(await s.page.locator('#selector-popover').isVisible(),false);
  await visible(s.page,'#selector-popover');
  const select=s.page.locator('#selector-popover select').first();
  assert((await select.locator('option').allTextContents()).includes('新出口'));
  await select.selectOption('新出口');
  await Promise.all([
    s.page.waitForResponse(response=>response.url().endsWith('/outbounds/switch')),
    s.page.getByRole('button',{name:'切换 YouTube'}).click(),
  ]);
  assert.deepEqual(f.mock.requests.filter(request=>request.path.endsWith('/outbounds/switch')).map(request=>request.body.choice),['新出口']);
});

browserCase('session expiry, remote logout, logout, new password and restore invalidate the snapshot',async t=>{
  for(const mode of ['expired','remote','logout','password','restore']){
    const f=await fixture(t);
    const s=await session(t,f);
    if(mode==='expired')f.state.expires=Date.now()+3000;
    await prime(s);
    if(mode==='expired'){
      await delay(Math.max(0,f.state.expires-Date.now()+50));
    }
    if(mode==='expired'||mode==='remote'){
      f.state.authenticated=false;f.state.authDelay=1000;
      await s.go();
      if(mode==='remote')await home(s.page);
      else assert.equal(await s.page.locator(cards).count(),0);
    }else if(mode==='logout'){
      f.state.dashboardDelay=6500;
      await s.go();await home(s.page);
      await (await logoutConfirmation(s.page)).click();
    }else if(mode==='password'){
      await s.page.evaluate(()=>location.hash='password');
      await visible(s.page,'#pw-current');
      await s.page.locator('#pw-current').fill('fixture-old-password');
      await s.page.locator('#pw-new').fill('fixture-new-password');
      await s.page.locator('#pw-confirm').fill('fixture-new-password');
      await s.page.locator('#pw-save').click();
    }else{
      await s.page.evaluate(()=>fetch('/api/v1/web/backup/restore',{method:'POST'}));
      assert.equal((await dashboardDB(s.page)).data,undefined);
      continue;
    }
    await visible(s.page,'#login-page').catch(error=>{throw new Error(`Login did not appear for ${mode}: ${error.message}`);});
    assert.equal(await loginDB(s.page),null,mode);
    assert.equal(await s.page.locator(cards).count(),0);
  }
});

function seedSessions(f){
  const seen=Date.now();
  f.state.sessions=[
    {id:ID(80),current:true,device_type:'computer',device_name:'本机浏览器',last_seen:seen,expires_at:f.state.expires},
    {id:ID(81),current:false,device_type:'phone',device_name:'另一台手机',last_seen:seen,expires_at:f.state.expires},
  ];
}

async function revokeConfirmation(s,mode){
  await s.page.evaluate(()=>{location.hash='sessions';});
  await visible(s.page,'#sessions-list li');
  const button=mode==='all'?s.page.locator('#sessions-revoke-all'):
    s.page.getByRole('button',{name:mode==='self'?'退出 本机浏览器':'退出 另一台手机',exact:true});
  await button.click();
  return s.page.getByText(mode==='all'?'再点一次，全部退出':'确认退出',{exact:true});
}

async function revokeFromSettings(s,mode){
  await (await revokeConfirmation(s,mode)).click();
}

async function logoutConfirmation(page){
  await page.waitForFunction(()=>!document.querySelector('#logout').disabled);
  await page.locator('#logout').evaluate(button=>button.click());
  const dialog=page.getByRole('dialog');
  await dialog.getByRole('button',{name:'退出登录',exact:true}).click();
  return dialog.getByRole('button',{name:'再点一次确认',exact:true});
}

browserCase('revoking this device or all devices clears the snapshot before login and prevents offline replay',async t=>{
  for(const mode of ['self','all','other']){
    const f=await fixture(t);
    seedSessions(f);
    const s=await session(t,f);
    await prime(s);
    const original=await dashboardDB(s.page);
    await revokeFromSettings(s,mode);
    if(mode==='other'){
      await s.page.getByRole('button',{name:'退出 另一台手机'}).waitFor({state:'detached'});
      const kept=await dashboardDB(s.page);
      assert.equal(kept.epoch,original.epoch);
      assert.deepEqual(kept.data.dashboard.items,original.data.dashboard.items);
      assert.equal(f.state.authenticated,true);
      continue;
    }
    await visible(s.page,'#login-page');
    assert.equal(await loginDB(s.page),null,mode);
    await s.context.setOffline(true);
    await assert.rejects(s.go(),/net::ERR_(?:INTERNET_DISCONNECTED|FAILED)/);
    assert.equal(await s.page.locator(cards).count(),0,mode);
  }
});

browserCase('a dashboard response already in flight in another tab cannot restore the cleared snapshot',async t=>{
  const f=await fixture(t);
  seedSessions(f);
  const s=await session(t,f);
  await prime(s);
  const old=await s.context.newPage();
  old.setDefaultTimeout(10000);
  await old.goto(f.base+'/');
  await home(old);
  await old.waitForFunction(()=>dashboardData.ready()&&!dashboardData.snapshot().full&&!DashboardSnapshot.stale());
  await old.evaluate(()=>{
    const write=DashboardSnapshotDB.write;
    DashboardSnapshotDB.write=async (...args)=>(window.lateSnapshotWrite=await write(...args));
  });
  let started,release;
  const pending=new Promise(resolve=>{started=resolve;});
  const response=new Promise(resolve=>{release=resolve;});
  f.state.holdDashboard={started,response};
  try{
    await old.evaluate(()=>{window.lateDashboard=dashboardData.reload();});
    await pending;
    await revokeFromSettings(s,'self');
    await visible(s.page,'#login-page');
    assert.equal(await loginDB(s.page),null);
    release();
    await old.evaluate(()=>window.lateDashboard);
    await old.evaluate(()=>dispatchEvent(new PageTransitionEvent('pagehide')));
    await old.waitForFunction(()=>window.lateSnapshotWrite===false);
    assert.equal(await loginDB(s.page),null);
  }finally{release();}
});

browserCase('storage failure does not prevent reaching login after revoking this device',async t=>{
  const f=await fixture(t);
  seedSessions(f);
  const s=await session(t,f);
  await prime(s);
  await s.page.evaluate(()=>{
    const transact=IDBDatabase.prototype.transaction;
    IDBDatabase.prototype.transaction=function(store,mode,...rest){
      if(store==='panel'&&mode==='readwrite')throw new Error('fixture write failure');
      return transact.call(this,store,mode,...rest);
    };
  });
  await revokeFromSettings(s,'self');
  await visible(s.page,'#login-page');
  assert(await s.page.evaluate(key=>localStorage.getItem(key),pendingClearKey));
  assert((await loginDB(s.page))?.dashboard?.items?.length===28);
  await s.context.setOffline(true);
  await s.go();
  await s.page.waitForFunction(key=>typeof dashboardData!=='undefined'&&!dashboardData.snapshot().full&&
    !localStorage.getItem(key),pendingClearKey);
  assert.equal(await s.page.locator(cards).count(),0);
  assert.equal(await loginDB(s.page),null);
});

async function lockSnapshotStore(page){
  await page.evaluate(()=>new Promise((resolve,reject)=>{
    const request=indexedDB.open('404-probe-dashboard',1);
    request.onerror=()=>reject(request.error);
    request.onsuccess=()=>{
      const db=request.result,tx=db.transaction('panel','readwrite'),store=tx.objectStore('panel');
      let holding=true;
      window.unlockSnapshotStore=()=>new Promise((done,failed)=>{
        tx.oncomplete=()=>{db.close();done();};
        tx.onabort=()=>{db.close();failed(tx.error);};
        holding=false;
      });
      function repeat(){
        if(holding)store.get('meta').onsuccess=repeat;
      }
      store.get('meta').onsuccess=()=>{repeat();resolve();};
    };
  }));
}

browserCase('all local sign-outs finish within two seconds while another tab holds IndexedDB',async t=>{
  for(const mode of ['self','all','logout']){
    const f=await fixture(t);
    seedSessions(f);
    const s=await session(t,f);
    await prime(s);
    const other=await s.context.newPage();
    await other.goto(f.base+'/login');
    await lockSnapshotStore(other);
    try{
      await s.page.bringToFront();
      const confirm=mode==='logout'?await logoutConfirmation(s.page):await revokeConfirmation(s,mode);
      await confirm.waitFor({state:'visible'});
      const began=performance.now();
      await Promise.all([
        s.page.locator('#login-page').waitFor({state:'visible',timeout:2000}),
        confirm.click({noWaitAfter:true}),
      ]).catch(error=>{throw new Error(`${mode} did not reach login from ${s.page.url()}: ${error.message}`);});
      assert(performance.now()-began<2000,mode+' sign-out exceeded two seconds');
      assert(await s.page.evaluate(key=>localStorage.getItem(key),pendingClearKey),mode);
      assert.equal(f.state.authenticated,false);
      if(mode==='logout')assert.equal(f.state.hits.filter(hit=>hit.path==='/logout'&&hit.method==='POST').length,1);
    }finally{
      await other.evaluate(()=>window.unlockSnapshotStore());
      await other.close();
    }

    await s.context.setOffline(true);
    try{
      await s.go();
      await s.page.waitForFunction(()=>typeof dashboardData!=='undefined'&&!dashboardData.snapshot().full);
    }catch(error){
      assert.match(error.message,/net::ERR_(?:INTERNET_DISCONNECTED|FAILED)/,mode);
    }
    assert.equal(await s.page.locator(cards).count(),0,mode);

    await s.context.setOffline(false);
    f.mock.state.items[0].name='Synthetic after signing in again';
    await s.page.goto(f.base+'/login');
    await s.page.getByRole('button',{name:'登录',exact:true}).click();
    await home(s.page);
    await s.page.waitForFunction(async key=>!localStorage.getItem(key)&&
      (await DashboardSnapshotDB.read(true)).data?.dashboard?.items[0]?.name==='Synthetic after signing in again',pendingClearKey);
    await s.context.setOffline(true);
    await s.go();await home(s.page);
    assert.match(await s.page.locator(firstCard).getAttribute('aria-label'),/after signing in again/);
  }
});

browserCase('ordinary logout still sends the request when localStorage is unavailable',async t=>{
  const f=await fixture(t);
  const s=await session(t,f);
  await prime(s);
  await s.page.evaluate(()=>{
    Object.defineProperty(window,'localStorage',{get(){throw new Error('fixture storage unavailable');}});
  });
  await (await logoutConfirmation(s.page)).click();
  await visible(s.page,'#login-page');
  assert.equal(f.state.hits.filter(hit=>hit.path==='/logout'&&hit.method==='POST').length,1);
  assert.equal(await loginDB(s.page),null);
});

browserCase('session checks, legacy API 401s and deferred assets clear the snapshot before login',async t=>{
  for(const path of ['/api/v1/web/session','/api/v1/web/jobs','network-status.js']){
    const f=await fixture(t);
    const s=await session(t,f);
    await prime(s);
    if(path.startsWith('/api/')){
      f.state.unauthorizedPath=path;
      await s.page.goto(f.base+'/jobs.html');
    }else{
      f.state.loginAsset=path;
      await Promise.all([
        s.page.waitForRequest(req=>req.method()==='HEAD'&&new URL(req.url()).pathname.endsWith('/'+path)),
        s.page.evaluate(id=>{location.hash='network/'+id;},device),
      ]);
    }
    await visible(s.page,'#login-page').catch(error=>{
      throw new Error(`Expected login after ${path}: ${error.message}`);
    });
    assert.equal(await loginDB(s.page),null,path);
  }
});

browserCase('an upgrade waits for all new assets, switches once, and respects local edits and rollback',async t=>{
  const f=await fixture(t);
  const s=await session(t,f);
  await prime(s);
  f.state.assetError=true;f.state.revision=1;
  await s.go();await home(s.page);
  assert.equal(await s.page.locator('meta[name="dashboard-shell"]').getAttribute('content'),f.builds[0].version);
  f.state.assetError=false;
  const before=f.state.pages;
  await s.go();
  await s.page.waitForFunction(version=>document.querySelector('meta[name="dashboard-shell"]').content===version,f.builds[1].version);
  await home(s.page);
  await delay(350);
  assert.equal(f.state.pages-before,2);
  f.state.revision=2;
  f.state.latency=450;
  await s.go('#password');
  await s.page.evaluate(()=>{
    const input=document.querySelector('#pw-current');
    input.value='draft-to-keep';
  });
  await delay(1000);
  assert.equal(await s.page.locator('#pw-current').inputValue(),'draft-to-keep');
  await s.go();
  await s.page.waitForFunction(version=>document.querySelector('meta[name="dashboard-shell"]').content===version,f.builds[2].version);
  await home(s.page);
  assert.equal(await s.page.evaluate(async()=>(await fetch('/sw.js')).status),404);
});

browserCase('worker, IndexedDB and unsupported browser failures leave ordinary network rendering available',async t=>{
  for(const failure of ['worker','db','unsupported','http']){
    const f=await fixture(t);
    f.state.workerError=failure==='worker';
    const s=await session(t,f,{worker:failure==='unsupported'?'block':'allow',makeIDBFail:failure==='db'});
    if(failure==='http')await s.page.goto(f.mock.base);
    else await s.go();
    await home(s.page);
    assert.equal(await s.page.locator('#snapshot-stream').isVisible(),false);
    assert(f.state.hits.some(hit=>hit.path==='/api/v1/web/dashboard'));
  }
});

browserCase('explicit skin changes get the new stylesheet and background changes repaint charts',async t=>{
  const f=await fixture(t);
  const s=await session(t,f);
  await prime(s);
  f.state.skin=1;
  const explicit=await s.page.evaluate(async()=>(await fetch('/skin.css?v=1')).text());
  assert.match(explicit,/--cx4-skin:1/);
  await s.page.evaluate(()=>{
    window.skinChanges=0;
    addEventListener('404-probe:skinchange',()=>{window.skinChanges++;});
  });
  f.state.skin=2;
  const fromCache=await s.page.evaluate(async()=>(await fetch('/skin.css')).text());
  assert.match(fromCache,/--cx4-skin:1/);
  await s.page.waitForFunction(()=>window.skinChanges===1&&
    getComputedStyle(document.documentElement).getPropertyValue('--cx4-skin').trim()==='2');
});

browserCase('hover prefetch is delayed and shared, and network history reopens from memory',async t=>{
  const f=await fixture(t);
  const s=await session(t,f,{saveData:false});
  await prime(s);
  const path='/api/v1/web/agents/'+device;
  const count=()=>f.state.hits.filter(hit=>hit.path===path).length;
  const before=count();
  await s.page.locator(firstCard).hover();
  await s.page.mouse.move(0,0);
  await delay(140);
  assert.equal(count(),before);
  await s.page.locator(firstCard).hover();
  await s.page.waitForResponse(response=>response.url()===f.base+path);
  await s.page.locator(firstCard+' .detail-toggle').click();
  await visible(s.page,'#device-details[open]');
  assert.equal(count(),before+1);
  await s.page.keyboard.press('Escape');
  await s.page.evaluate(id=>location.hash='network/'+id,device);
  await visible(s.page,'#network-placeholder .net-heading');
  await s.page.waitForFunction(()=>!document.querySelector('#network-placeholder').textContent.includes('正在读取网络状态'));
  await s.page.evaluate(()=>location.hash='');
  await visible(s.page,firstCard);
  f.state.networkDelay=1500;
  await s.page.evaluate(id=>location.hash='network/'+id,device);
  await visible(s.page,'#network-placeholder .net-heading');
  assert.equal(await s.page.getByText('正在读取网络状态…').count(),0);
});

async function record(context,page,out,action){
  const cdp=await context.newCDPSession(page),frames=[];
  cdp.on('Page.screencastFrame',event=>{
    frames.push({data:event.data,at:event.metadata.timestamp});
    void cdp.send('Page.screencastFrameAck',{sessionId:event.sessionId}).catch(()=>{});
  });
  await cdp.send('Page.startScreencast',{format:'png',everyNthFrame:1});
  await action();
  await delay(1100);
  await cdp.send('Page.stopScreencast');
  await cdp.detach();
  assert(frames.length>=2);
  const clip=await context.newPage();
  try {
    const video=await clip.evaluate(async frames=>{
      const canvas=document.createElement('canvas');document.body.append(canvas);
      const ctx=canvas.getContext('2d');
      const decode=async frame=>{
        const image=new Image();image.src='data:image/png;base64,'+frame.data;await image.decode();return image;
      };
      const first=await decode(frames[0]);canvas.width=first.width;canvas.height=first.height;
      const stream=canvas.captureStream(30),recorder=new MediaRecorder(stream,{mimeType:'video/webm'}),chunks=[];
      recorder.ondataavailable=event=>chunks.push(event.data);
      const done=new Promise(resolve=>{recorder.onstop=resolve;});
      recorder.start();
      ctx.drawImage(first,0,0);
      for(let i=1;i<frames.length;i++){
        const previous=frames[i-1].at||0,at=frames[i].at||previous;
        await new Promise(resolve=>setTimeout(resolve,Math.min(1000,Math.max(34,(at-previous)*1000))));
        ctx.drawImage(await decode(frames[i]),0,0);
      }
      await new Promise(resolve=>setTimeout(resolve,900));
      recorder.stop();await done;
      const blob=new Blob(chunks,{type:'video/webm'});
      const check=document.createElement('video');
      const url=URL.createObjectURL(blob);
      try{
        check.src=url;
        await new Promise((resolve,reject)=>{check.onloadedmetadata=resolve;check.onerror=reject;});
        if(check.videoWidth!==canvas.width||check.videoHeight!==canvas.height)throw new Error('recording dimensions changed');
        return await new Promise(resolve=>{const reader=new FileReader();reader.onload=()=>resolve(reader.result.split(',')[1]);reader.readAsDataURL(blob);});
      }finally{URL.revokeObjectURL(url);}
    },frames);
    fs.writeFileSync(out,Buffer.from(video,'base64'));
  }finally{await clip.close();}
}

test('benchmark repeat open at 300 ms RTT and save desktop and mobile recordings',{
  skip:!process.env.V220_CX_S4_BASE,timeout:240000,
},async t=>{
  const checkout=fs.mkdtempSync(path.join(os.tmpdir(),'v220-cx4-base-'));
  t.after(()=>fs.rmSync(checkout,{recursive:true,force:true}));
  const archive=execFileSync('git',['archive',process.env.V220_CX_S4_BASE,'web/static'],{maxBuffer:32*1024*1024});
  execFileSync('tar',['-x','-C',checkout],{input:archive});
  const baseline=path.join(checkout,'web/static');
  const out=process.env.BT_OUT;
  const results={};
  async function watchPaint(s,width){
    await s.context.addInitScript(({cards,width})=>{
      const visibleCount=width===390?2:6;
      const measured=window.cx4Paint={};
      function update(){
        const count=document.querySelectorAll(cards).length;
        if(count>=visibleCount&&measured.viewport===undefined)measured.viewport=Math.round(performance.now());
        if(count>=28)measured.all=Math.round(performance.now());
        else requestAnimationFrame(update);
      }
      requestAnimationFrame(update);
    },{cards,width});
  }
  async function sample(s){
    await s.go();
    await s.page.waitForFunction(()=>window.cx4Paint?.all!==undefined);
    return s.page.evaluate(()=>{
      const nav=performance.getEntriesByType('navigation')[0];
      return {...cx4Paint,response:Math.round(nav.responseStart),interactive:Math.round(nav.domInteractive),
        contentLoaded:Math.round(nav.domContentLoadedEventEnd)};
    });
  }
  for(const width of [1440,390]){
    const before=await fixture(t,{root:baseline,latency:300});
    const after=await fixture(t,{latency:300});
    const old=await session(t,before,{width});
    const updated=await session(t,after,{width});
    await watchPaint(old,width);await watchPaint(updated,width);
    await old.go();await home(old.page);
    await prime(updated);
    const runs={before:[],after:[],unresponsive:[]};
    for(let i=0;i<5;i++){
      runs.before.push(await sample(old));
      runs.after.push(await sample(updated));
    }
    after.state.stall=true;
    for(let i=0;i<5;i++)runs.unresponsive.push(await sample(updated));
    after.state.stall=false;
    const shown=after.mock.state.items[7];
    shown.state.cpu_percent=22.4;
    shown.resources.cpu_percent=22.4;
    await record(updated.context,updated.page,path.join(out,`repeat-${width}.webm`),()=>sample(updated));
    const median=Object.fromEntries(Object.entries(runs).map(([key,values])=>[key,
      Object.fromEntries(Object.keys(values[0]).map(field=>[field,values.map(value=>value[field]).sort((a,b)=>a-b)[2]])),
    ]));
    results[width]={runs,median};
  }
  fs.writeFileSync(path.join(out,'measurements.json'),JSON.stringify(results,null,2));
  console.log(JSON.stringify(results));
});
