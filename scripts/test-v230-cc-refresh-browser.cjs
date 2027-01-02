'use strict';
// v2.3.0 refresh: every number stays on screen, and a return visit draws the stored ones.

const assert=require('node:assert/strict');
const {createHash}=require('node:crypto');
const {execFileSync}=require('node:child_process');
const fs=require('node:fs');
const http=require('node:http');
const https=require('node:https');
const os=require('node:os');
const path=require('node:path');
const {before,after,test}=require('node:test');
const playwright=require(process.env.M02_PLAYWRIGHT||'playwright-core');
const {start,ID}=require('./lib/v110-dashboard-fixture.cjs');
const {load,v5Card}=require('./lib/r07-harness.cjs');
const {listen}=require('./lib/browser-safe-port.cjs');

// V230_ENGINE=webkit runs the same cases in WebKit.
const engine=process.env.V230_ENGINE||'chromium';
const source=path.resolve(__dirname,'../web/static');
const hosts=['first-target.example.test','198.51.100.23','third-target.example.test'];
const sizes=[[1440,900],[390,844]];
const ids=Array.from({length:28},(_,i)=>ID(i));
const digest=value=>createHash('sha256').update(value).digest('hex');
const mime={'.js':'text/javascript','.css':'text/css','.svg':'image/svg+xml','.html':'text/html'};
let browser,tls,directory;

before(async()=>{
  directory=fs.mkdtempSync(path.join(os.tmpdir(),'v230-tls-'));
  const key=path.join(directory,'key.pem'),cert=path.join(directory,'cert.pem');
  execFileSync('openssl',['req','-x509','-newkey','rsa:2048','-nodes','-keyout',key,'-out',cert,
    '-days','1','-subj','/CN=localhost','-addext','subjectAltName=IP:127.0.0.1'],{stdio:'ignore'});
  tls={key:fs.readFileSync(key),cert:fs.readFileSync(cert)};
  const pem=execFileSync('openssl',['x509','-in',cert,'-pubkey','-noout']);
  const spki=createHash('sha256').update(execFileSync('openssl',['pkey','-pubin','-outform','der'],{input:pem})).digest('base64');
  browser=await playwright[engine].launch(engine==='chromium'?{executablePath:process.env.M02_CHROMIUM,
    args:[`--ignore-certificate-errors-spki-list=${spki}`]}:undefined);
});
after(async()=>{
  await browser?.close();
  if(directory)fs.rmSync(directory,{recursive:true,force:true});
});

// Every device watches three targets, none of them unset.
function configFor(edit){
  const raw=load('v4-running');
  raw.slots.forEach((slot,i)=>Object.assign(slot,{kind:'custom',region:['上海','广州','北京'][i],isp:['电信','联通','移动'][i],
    host:hosts[i],port:443,slot_enabled:true,show_on_card:true,ipv4_tcp:true,ipv4_icmp:true,ipv6_tcp:true,ipv6_icmp:true}));
  for(const lane of raw.lanes)if(lane.slot==='mobile')Object.assign(lane,{status:'active',slot_revision:'2',
    target_id:createHash('md5').update(lane.family+lane.protocol).digest('hex')});
  edit?.(raw);
  return raw;
}
function machineFor(id,raw,now){
  return {agent_id:id,name:id,status:'online',slow_threshold_ms:500,
    objects:raw.slots.map((slot,i)=>({slot:slot.slot,slot_number:i+1,show_on_card:slot.show_on_card,kind:slot.kind,region:slot.region,isp:slot.isp,host:slot.host,port:slot.port})),
    lines:raw.slots.map((slot,i)=>({slot:slot.slot,family:'ipv4',protocol:'tcp',status:'active',target:{host:slot.host,port:slot.port},
      stats:{state:'green',packet_loss_percent:0,p50_ms:30+i},latest_p50_ms:30+i,
      spark:Array.from({length:60},(_,m)=>({start:now-(60-m)*60000,p50_ms:30+i}))}))};
}

// The page as the Server ships it: fingerprinted assets and a service worker, over HTTPS.
function shell(){
  const files=new Map();let html=fs.readFileSync(path.join(source,'index.html'),'utf8'),database='';
  html=html.replace(/((?:src|href)=")\/([^"\s]+\.(?:js|css))"/g,(_,attr,name)=>{
    const value=name==='skin.css'?Buffer.alloc(0):fs.readFileSync(path.join(source,name));
    const url=name==='skin.css'?'/skin.css':`/assets/${digest(value)}/${name}`;
    files.set(url,value);if(name==='dashboard-snapshot-db.js')database=url;
    return `${attr}${url}"`;
  });
  html=html.replace('<meta name="dashboard-shell" content="">',`<meta name="dashboard-shell" content="${digest(html)}">`);
  const worker=fs.readFileSync(path.join(source,'sw.js'),'utf8').replace('/dashboard-snapshot-db.js',database);
  return {html,files,worker};
}

async function fixture(t){
  const built=shell();
  const state={authenticated:true,down:false,fail:false,failCard:false,edits:new Map(),reads:[],expires:Date.now()+3600000};
  const raw=id=>configFor(state.edits.get(id));
  const mock=await start({n:28,async handle({res,url,json}){
    const name=url.pathname;
    if(name==='/'||name==='/index.html'){
      if(!state.authenticated){res.writeHead(303,{Location:'/login','Cache-Control':'no-store'});res.end();return true;}
      res.writeHead(200,{'Content-Type':'text/html; charset=utf-8','Cache-Control':'no-store'});res.end(built.html);return true;
    }
    if(name==='/login'){res.writeHead(200,{'Content-Type':'text/html','Cache-Control':'no-store'});res.end('<!doctype html><title>登录</title><h1 id="login-page">登录</h1>');return true;}
    if(name==='/logout'){state.authenticated=false;res.writeHead(303,{Location:'/login','Cache-Control':'no-store'});res.end();return true;}
    if(name==='/sw.js'){res.writeHead(200,{'Content-Type':'text/javascript','Cache-Control':'private, no-cache'});res.end(built.worker);return true;}
    const file=built.files.get(name);
    if(file){res.writeHead(200,{'Content-Type':mime[path.extname(name)],'Cache-Control':name==='/skin.css'?'private, no-cache':'public, max-age=31536000, immutable'});res.end(file);return true;}
    if(name.startsWith('/api/')&&!state.authenticated){json({error:{code:'unauthorized'}},401);return true;}
    if(name==='/api/v1/web/session'){json({csrf_token:'synthetic-csrf',expires_at:state.expires,principal:'admin'});return true;}
    if(name==='/api/v1/web/panel'){json({enabled:false});return true;}
    if(name==='/api/v1/web/clock'){json({cities:[]});return true;}
    if(name==='/api/v1/web/scores'){json({computed_at:1000,server_now:1000,items:{}});return true;}
    if(name==='/api/v1/web/jobs'){json({items:[]});return true;}
    const device=/^\/api\/v1\/web\/agents\/([a-f0-9]{32})\/network-quality\/(v4\/config|v5\/card)$/.exec(name);
    if(device){
      const [,id,kind]=device,card=kind==='v5/card';
      state.reads.push({id,kind});
      if(state.fail||card&&state.failCard){json({error:{code:'retryable'}},503);return true;}
      json(card?v5Card(raw(id),url.searchParams.get('family'),Date.now()):raw(id));return true;
    }
    if(name==='/api/v1/web/network-quality/fleet'){
      state.reads.push({id:'*',kind:'fleet'});
      if(state.fail){json({error:{code:'retryable'}},503);return true;}
      const now=Date.now();
      json({start:now-3600000,end:now,now,machines:ids.map(id=>machineFor(id,raw(id),now))});return true;
    }
    return false;
  }});
  const proxy=https.createServer(tls,(req,res)=>{
    if(state.down){req.socket.destroy();return;}
    const forwarded=http.request(mock.base+req.url,{method:req.method,headers:req.headers},result=>{res.writeHead(result.statusCode,result.headers);result.pipe(res);});
    forwarded.on('error',()=>res.destroy());
    req.pipe(forwarded);res.on('close',()=>forwarded.destroy());
  });
  const port=await listen(proxy);
  t.after(()=>{proxy.closeAllConnections();proxy.close();mock.close();});
  return {mock,state,base:`https://127.0.0.1:${port}`};
}

async function session(t,f,[width,height]){
  const context=await browser.newContext({viewport:{width,height},locale:'zh-CN',timezoneId:'UTC',colorScheme:'dark',
    reducedMotion:'reduce',ignoreHTTPSErrors:true,hasTouch:width<700});
  t.after(()=>context.close());
  await context.addInitScript(()=>{
    window.testHidden=false;
    Object.defineProperty(document,'hidden',{get:()=>window.testHidden});
    Object.defineProperty(document,'visibilityState',{get:()=>window.testHidden?'hidden':'visible'});
    localStorage.setItem('404-probe.theme.v1','dark');
  });
  const errors=[];
  // The clock belongs to the context: installed once, every later page gets it.
  let clocked=false;
  async function open(){
    // The old page goes last: WebKit stops the worker with its last page and restarts it too slowly for an offline visit.
    const old=context.pages(),page=await context.newPage();
    page.setDefaultTimeout(15000);
    page.on('pageerror',error=>errors.push(error.message));
    if(!clocked){await page.clock.install();clocked=true;}
    await page.goto(f.base+'/',{waitUntil:'commit'});
    for(const other of old)await other.close();
    return page;
  }
  return {context,open,errors};
}

const phone=size=>size[0]<700;
// One line per device: what its quality area says right now.
const read=(page,mobile)=>page.evaluate(mobile=>{
  const text=node=>node?.textContent.trim()||'';
  if(mobile)return [...document.querySelectorAll('.phone-latency')].map(area=>({
    id:area.parentNode.dataset.agentId,
    rows:[...area.querySelectorAll('.phone-slot')].map(slot=>({label:text(slot.querySelector('.phone-slot-names')),
      value:text(slot.querySelector('.phone-slot-value b')),cells:slot.querySelectorAll('[data-bucket]:not([data-bucket="empty"])').length}))}));
  return [...document.querySelectorAll('.agent-card')].map(card=>({
    id:card.dataset.agentId,
    rows:[...card.querySelectorAll('.nq7-row')].filter(row=>!row.hidden).map(row=>({label:text(row.querySelector('.nq7-label')),
      value:text(row.querySelector('.nq7-right')),cells:row.querySelectorAll('.nq7-b:not(.nq7-b-gray)').length,
      note:row.querySelector('.nq7-text:not([hidden])')?.textContent||''}))}));
},mobile);
const bad=/读取中|未配置目标|卡槽|未标注/;
async function complete(page,mobile,when){
  const devices=await read(page,mobile),words=await page.locator('body').innerText();
  // The phone list leaves the quality area off a device that is offline.
  assert(devices.length>=(mobile?26:28),`${when}: ${devices.length} devices`);
  assert(!bad.test(words),`${when}: ${words.match(bad)}`);
  for(const device of devices){
    assert(device.rows.length>=2,`${when}: ${device.id} has ${device.rows.length} rows`);
    for(const row of device.rows)assert(row.label&&row.value&&(row.cells>0||row.note),`${when}: ${device.id} ${JSON.stringify(row)}`);
  }
}
async function ready(page,mobile){
  await page.waitForFunction(({mobile})=>{
    const areas=[...document.querySelectorAll(mobile?'.phone-latency':'.agent-card')];
    return areas.length>=(mobile?26:28)&&areas.every(area=>area.querySelectorAll(mobile?'[data-bucket="normal"]':'.nq7-b:not(.nq7-b-gray)').length>0);
  },{mobile});
}
async function scrollThrough(page,mobile,when){
  for(let step=0;step<40;step++){
    await complete(page,mobile,`${when}, screen ${step}`);
    const end=await page.evaluate(()=>{
      const scroller=[...document.querySelectorAll('*')].find(node=>node.scrollHeight>node.clientHeight+50&&/(auto|scroll)/.test(getComputedStyle(node).overflowY))||document.scrollingElement;
      const before=scroller.scrollTop;scroller.scrollTop+=innerHeight*.9;
      return scroller.scrollTop===before;
    });
    if(end)return;
  }
}
const stored=page=>page.evaluate(()=>new Promise((resolve,reject)=>{
  const open=indexedDB.open('404-probe-dashboard',1);
  open.onerror=()=>reject(open.error);
  open.onsuccess=()=>{
    const db=open.result,tx=db.transaction('panel'),get=tx.objectStore('panel').get('data');
    get.onsuccess=()=>resolve(get.result||null);tx.oncomplete=()=>db.close();
  };
}));
// Offline needs the service worker to hold the page and every file it loads.
const primed=page=>page.waitForFunction(async()=>{
  if(!navigator.serviceWorker.controller)return false;
  const files=[...document.querySelectorAll('script[src],link[rel="stylesheet"]')].map(node=>node.src||node.href).filter(url=>url.includes('/assets/'));
  return Boolean(await (await caches.open('404-probe-shell-v1')).match('/'))&&(await Promise.all(files.map(url=>caches.match(url)))).every(Boolean);
},undefined,{timeout:30000});
// Waits in real time; the page's own clock is moved so that its timers run.
async function until(page,check,what){
  for(let i=0;i<100;i++){
    if(await check())return;
    await page.clock.runFor(1000);
    await new Promise(resolve=>setTimeout(resolve,50));
  }
  assert.fail('timed out: '+what);
}
const saved=page=>until(page,async()=>{
  const data=(await stored(page))?.fleet;
  return Object.values(data?.cards||{}).filter(card=>card.families.ipv4).length===28;
},'stored network numbers');
const setHidden=(page,hidden)=>page.evaluate(hidden=>{window.testHidden=hidden;document.dispatchEvent(new Event('visibilitychange'));},hidden);
const notice=page=>page.evaluate(()=>{const node=document.getElementById('snapshot-stream');return node.hidden?'':node.textContent;});

for(const size of sizes){
  const mobile=phone(size),label=engine+' '+size.join('x');

  test(label+' every device is filled without scrolling, and stays filled',{timeout:180000},async t=>{
    const f=await fixture(t),s=await session(t,f,size),page=await s.open();
    await ready(page,mobile);
    await new Promise(resolve=>setTimeout(resolve,3000));
    await scrollThrough(page,mobile,'after opening');
    assert.equal(new Set(f.state.reads.filter(r=>r.kind==='v5/card').map(r=>r.id)).size,28);
    const before=f.state.reads.length;
    await page.clock.fastForward('05:00');
    await until(page,async()=>f.state.reads.length>before+28,'a new round after five minutes');
    await scrollThrough(page,mobile,'five minutes later');
    assert.deepEqual(s.errors,[]);
  });

  test(label+' a stored visit is drawn without a network, and says its age after two minutes',{timeout:180000},async t=>{
    const f=await fixture(t),s=await session(t,f,size);
    let page=await s.open();
    await ready(page,mobile);
    await saved(page);
    await primed(page);
    const record=JSON.stringify(await stored(page));
    for(const host of hosts)assert(!record.includes(host),'stored target address '+host);
    assert(!/"port":443/.test(record),'stored target port');
    assert(record.includes('上海'));
    f.state.down=true;
    page=await s.open();
    await ready(page,mobile);
    await complete(page,mobile,'offline');
    await page.clock.runFor(5000);
    assert.equal(await notice(page),'','no notice for numbers under two minutes old');
    await page.clock.fastForward('03:00');
    await until(page,async()=>/^数据是 \d+ 分钟前的$/.test(await notice(page)),'the age notice');
    await scrollThrough(page,mobile,'offline, minutes later');
    f.state.down=false;
    await page.evaluate(()=>window.dispatchEvent(new Event('online')));
    // WebKit reports every file it could not fetch while offline.
    assert.deepEqual(s.errors.filter(error=>engine!=='webkit'||!/Load failed|^\/127\.0\.0\.1:/.test(error)),[]);
  });

  test(label+' changed and removed targets, errors, the background and logging out',{timeout:180000},async t=>{
    const f=await fixture(t),s=await session(t,f,size),page=await s.open();
    await ready(page,mobile);
    await saved(page);

    // Server errors: nothing is taken off the screen.
    f.state.fail=true;
    await page.clock.fastForward('02:00');
    await page.clock.runFor(10000);
    await complete(page,mobile,'while the Server fails');
    f.state.fail=false;

    // Background: no reads. Back: the old numbers stay and a round starts at once.
    await setHidden(page,true);
    await page.clock.runFor(2000);
    const quiet=f.state.reads.length;
    await page.clock.fastForward('10:00');
    await page.clock.runFor(70000);
    assert.equal(f.state.reads.length,quiet,'reads while hidden');
    await setHidden(page,false);
    await complete(page,mobile,'back from the background');
    await until(page,async()=>f.state.reads.length>quiet,'a round on return');

    const shown=async()=>(await read(page,mobile)).find(device=>device.id===ID(0));
    const retarget=raw=>{
      raw.config_revision=raw.settings_revision='3';
      raw.slots[1].region='大阪';raw.slots[1].host='moved-target.example.test';
      for(const lane of raw.lanes)if(lane.slot==='unicom'){lane.slot_revision='3';lane.target_id=createHash('md5').update('moved'+lane.family+lane.protocol).digest('hex');}
    };
    const remove=raw=>{retarget(raw);raw.config_revision=raw.settings_revision='4';raw.slots[2].show_on_card=false;};
    // The layouts learn of a change made elsewhere at their next round.
    const round=async()=>{await page.evaluate(()=>window.dispatchEvent(new Event('404-probe:network-targets-changed')));};

    f.state.edits.set(ID(0),retarget);
    if(!mobile)f.state.failCard=true;
    await round();
    await until(page,async()=>(await shown()).rows[1].label.includes('大阪'),'the new target name');
    const after=await shown();
    assert(after.rows[0].value&&after.rows[2].value,'the targets that stayed kept their numbers');
    assert(after.rows[1].value,'the new target is never blank');
    if(!mobile){
      assert.equal(after.rows[1].value,'—');
      assert(after.rows[0].cells>0&&after.rows[2].cells>0,'kept targets keep their blocks');
    }
    f.state.failCard=false;

    f.state.edits.set(ID(0),remove);
    await round();
    await until(page,async()=>(await shown()).rows.length===2,'the removed target leaving');
    await complete(page,mobile,'after removing a target');

    // Logging out clears what was stored.
    await page.waitForFunction(()=>!document.querySelector('#logout').disabled);
    await page.locator('#logout').evaluate(button=>button.click());
    await page.getByRole('dialog').getByRole('button',{name:'退出登录',exact:true}).click();
    await page.getByRole('dialog').getByRole('button',{name:'再点一次确认',exact:true}).click();
    await page.locator('#login-page').waitFor();
    assert.equal(await stored(page),null,'stored numbers survived logging out');
    assert.deepEqual(s.errors,[]);
  });
}
