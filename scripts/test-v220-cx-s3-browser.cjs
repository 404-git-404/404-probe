'use strict';

const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const {execFileSync} = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {after, before, test} = require('node:test');
const {setTimeout: delay} = require('node:timers/promises');
const {gzipSync} = require('node:zlib');
const {start, ID} = require('./lib/v110-dashboard-fixture.cjs');
const {launch} = require('./lib/v11-panel-fixture.cjs');
const {resources, NOW} = require('./lib/v11-theme-fixture.cjs');

const root = path.resolve(__dirname, '../web/static');
const device = ID(0);
const fileGroups = {
  network: 'network-status.js',
  outbounds: 'outbound-canvas.js',
  details: 'device-details.js',
  settings: 'settings.js',
  list: 'banner-view.js',
  organization: 'organization-dialogs.js',
  expense: 'expense-dialog.js',
  enrollment: 'agent-enrollment.js',
  plans: 'plan-editor.js',
  plot: 'uPlot.iife.min.js',
};
const type = new Map([['.js', 'text/javascript'], ['.css', 'text/css'],
  ['.svg', 'image/svg+xml'], ['.html', 'text/html'], ['.png', 'image/png']]);
const cache = 'public, max-age=31536000, immutable';
const csp = "default-src 'self'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'";
let browser;
before(async () => { browser = await launch(); });
after(async () => { await browser?.close(); });

function staticFiles(source, revision) {
  const files = new Map(), index = fs.readFileSync(path.join(source, 'index.html'), 'utf8');
  const html = index.replace(/((?:src|href)=")\/([^"\s]+\.(?:js|css))"/g, (match, attr, name) => {
    let raw = fs.readFileSync(path.join(source, name === 'skin.css' ? 'style.css' : name));
    if (name === 'skin.css') raw = Buffer.alloc(0);
    if (revision && name === 'network-status.js') raw = Buffer.concat([raw, Buffer.from('\n// updated asset\n')]);
    const url = name === 'style.css' || name === 'skin.css' ? '/' + name
      : '/assets/' + createHash('sha256').update(raw).digest('hex') + '/' + name;
    files.set(url, {name, body: gzipSync(raw)});
    return attr + url + '"';
  });
  return {files, document: Buffer.from(html)};
}

async function fixture({source = root, nearby = false} = {}) {
  const revisions = [staticFiles(source, 0), staticFiles(source, 1)];
  const control = {revision: 0, hits: [], pages: 0, failure: null, delays: new Map()};
  const f = await start({n: 28, async handle({req, res, url, json}) {
    if (nearby) res.setHeader('X-Probe-Panel-Node', 'synthetic-nearby');
    if (url.pathname === '/') {
      control.pages++;
      res.writeHead(200, {'Content-Type': 'text/html', 'Cache-Control': 'no-store', 'Content-Security-Policy': csp});
      res.end(revisions[control.revision].document);
      return true;
    }
    if (url.pathname === '/login') {
      res.writeHead(200, {'Content-Type': 'text/html'});
      res.end('<title>登录</title>');
      return true;
    }
    if (url.pathname === '/api/v1/web/dashboard' && control.dashboardDelay) await delay(control.dashboardDelay);
    const file = revisions[control.revision].files.get(url.pathname);
    if (url.pathname.startsWith('/assets/') || file) {
      const name = (file?.name || url.pathname).split('/').at(-1);
      control.hits.push({name, method: req.method, path: url.pathname, destination: req.headers['sec-fetch-dest']});
      const wait = control.delays.get(name);
      if (wait) await delay(wait);
      const failure = control.failure?.(name);
      if (failure || !file) {
        res.writeHead(failure || 404, {'Cache-Control': 'no-store'});
        res.end();
      } else {
        res.writeHead(200, {'Content-Type': type.get(path.extname(name)), 'Content-Encoding': 'gzip',
          'Cache-Control': url.pathname.startsWith('/assets/') ? cache : 'no-cache'});
        res.end(req.method === 'HEAD' ? undefined : file.body);
      }
      return true;
    }
    if (url.pathname.startsWith('/vendor/') || url.pathname === '/score-stamps.svg') {
      const name = path.resolve(source, '.' + url.pathname);
      if (name.startsWith(source + path.sep) && fs.existsSync(name)) {
        res.writeHead(200, {'Content-Type': type.get(path.extname(name))});
        res.end(fs.readFileSync(name));
        return true;
      }
    }
    if (url.pathname === '/api/v1/web/version') {
      json({version:'v2.1.0', upgrade_eligible:true, one_click_install:true, backup_available:true});
      return true;
    }
    if (url.pathname === '/api/v1/web/settings/backup') {
      json({alert:true});
      return true;
    }
    if (url.pathname === '/api/v1/web/ha') {
      json({enabled:true, alert:'standby_lost'});
      return true;
    }
    if (url.pathname === '/api/v1/web/sessions') {
      json({sessions:[]});
      return true;
    }
    if (url.pathname.endsWith('/outbound-graph')) {
      json({configured:true, available:true, status:'connected', stale:false, graph_state:'ok', order_source:'config', updated_at:NOW,
        graph:{nodes:[{name:'YouTube',type:'selector',current:'直连',choices:['直连','备用出口']},
          {name:'直连',type:'direct',delay_ms:15},{name:'备用出口',type:'vless',delay_ms:75}]}});
      return true;
    }
    if (url.pathname.endsWith('/resources/history')) {
      json(resources(device, Number(url.searchParams.get('hours') || 24)));
      return true;
    }
    if (url.pathname.endsWith('/network-quality/fleet')) {
      const machines=f.state.items.map(a=>({agent_id:a.agent_id,name:a.name,status:'online',objects:[],lines:[]}));
      json({start:NOW-86400000,end:NOW,now:NOW,machines:machines.filter(a=>!url.searchParams.has('agent_id')||url.searchParams.get('agent_id')===a.agent_id)});
      return true;
    }
    if (url.pathname.endsWith('/network-quality/alerts')) {
      json([]);
      return true;
    }
    return false;
  }});
  return {f, control};
}

async function pageFor(t, f, {saveData = true, prefs, cpu, fixedTime = false} = {}) {
  const context = await browser.newContext({viewport:{width:1440,height:1000}, deviceScaleFactor:1,
    colorScheme:'dark', locale:'zh-CN', timezoneId:'UTC', reducedMotion:'reduce'});
  t.after(() => context.close());
  const page = await context.newPage(), errors = [];
  page.setDefaultTimeout(cpu ? 45000 : 12000);
  page.on('pageerror', error => errors.push(error.message));
  await page.addInitScript(({saveData,prefs})=>{
    if (navigator.connection) Object.defineProperty(navigator.connection,'saveData',{value:saveData});
    localStorage.setItem('404-probe.theme.v1','dark');
    localStorage.setItem('probe.outboundCanvas.tourDone.v2','1');
    if (prefs && !localStorage.getItem('404-probe.dashboard.v1')) {
      localStorage.setItem('404-probe.dashboard.v1',JSON.stringify({version:1,...prefs}));
    }
  },{saveData,prefs});
  if (fixedTime) await page.clock.setFixedTime(NOW);
  if (cpu) {
    const cdp = await context.newCDPSession(page);
    await cdp.send('Emulation.setCPUThrottlingRate',{rate:cpu});
  }
  return {page, context, errors, go: (hash = '') => page.goto(f.base+'/'+hash,{waitUntil:'domcontentloaded'})};
}

const card = '[data-agent-id="'+device+'"].agent-card';
const visible = (page, selector) => page.locator(selector).first().waitFor();
const home = async page => {
  await page.waitForFunction(() => typeof dashboardData !== 'undefined' && dashboardData.ready() &&
    agentCards.size === 28 && !renderFrame && !document.querySelector('#add-agent').disabled);
  await visible(page, card+' .detail-toggle');
};
const openDetails = page => page.locator(card+' .detail-toggle').click();
const pageNav = (page, name) => page.locator('#dashboard-'+name).click();
const hashRoutes = [
  ['network','#network/'+device,'#network-placeholder .net-heading'],
  ['outbounds','#outbounds/'+device,'#outbound-canvas-page .ob-stage'],
  ['settings','#sessions','#sessions h2'],
];

test('cold cards and compact view keep all home functions, idle only populates the cache', async t => {
  const {f, control} = await fixture();
  t.after(() => f.close());
  const {page, go, errors} = await pageFor(t,f,{saveData:false});
  await go();
  await home(page);
  for (const name of Object.values(fileGroups)) assert(!control.hits.some(hit=>hit.name===name),name);
  assert(control.hits.some(hit=>hit.name==='resource-history.js'),'card traffic needs the shared history reader');
  await visible(page,'#panel-backup-failure');
  await visible(page,'#panel-ha-alert');
  assert.equal(await page.locator(card+' .country-flag').first().evaluate(image=>image.complete&&image.naturalWidth>0),true);
  assert(await page.locator('#dashboard-network svg path').first().evaluate(icon=>icon.getBBox().width>0));
  await page.locator('[data-view=compact]').click();
  await visible(page,'#agent-compact .compact-card');
  await page.waitForFunction(names=>names.every(name=>performance.getEntriesByType('resource').some(entry=>entry.name.endsWith('/'+name)&&entry.responseEnd>0)),Object.values(fileGroups));
  assert.equal(await page.evaluate(()=>[typeof NetworkStatus,typeof OutboundCanvas,typeof BannerView,typeof DeviceDetails,typeof uPlot].join()),'undefined,undefined,undefined,undefined,undefined');
  for (const name of Object.values(fileGroups)) {
    assert.deepEqual(control.hits.filter(hit=>hit.name===name).map(hit=>hit.destination),['empty'],name);
  }
  await page.locator('[data-view=list]').click();
  await visible(page,'.banner-row');
  assert.equal(control.hits.filter(hit=>hit.name===fileGroups.list).length,1,'execution uses HTTP cache');
  assert.deepEqual(errors,[]);
});

test('save-data skips warming and each deferred dialog opens on its original entry point', async t => {
  const {f, control} = await fixture();
  t.after(() => f.close());
  const {page, go, errors} = await pageFor(t,f);
  await go();
  await home(page);
  await page.waitForTimeout(2450);
  for (const name of Object.values(fileGroups)) assert(!control.hits.some(hit=>hit.name===name),name);
  await openDetails(page);
  await visible(page,'#device-details[open]');
  assert(!control.hits.some(hit=>hit.name===fileGroups.plot));
  await page.locator('#details-tab-resources').click();
  await visible(page,'.resource-canvas canvas');
  await page.keyboard.press('Escape');
  await page.locator('#add-agent').click();
  await visible(page,'#add-agent-dialog[open]');
  await page.keyboard.press('Escape');
  await page.locator('#overview-expense').click();
  await visible(page,'#expense-dialog[open]');
  await page.keyboard.press('Escape');
  await page.evaluate(()=>organizationDialogs.openManage('groups'));
  await visible(page,'#organization-manage-dialog[open]');
  await page.keyboard.press('Escape');
  await page.evaluate(id=>openPlanDialog(agents.get(id)),device);
  await visible(page,'#plan-dialog[open]');
  await page.keyboard.press('Escape');
  await page.evaluate(id=>openPlanRenewal(agents.get(id)),device);
  await visible(page,'#renewal-dialog[open]');
  for (const group of ['details','plot','enrollment','expense','organization','plans']) {
    assert.equal(control.hits.filter(hit=>hit.name===fileGroups[group]).length,1,group);
  }
  assert.deepEqual(errors,[]);
});

test('existing routes enter from home, also work on direct navigation and reload', async t => {
  const {f, control} = await fixture({nearby:true});
  t.after(() => f.close());
  for (const [group, hash, selector] of hashRoutes) {
    const {page, go, errors} = await pageFor(t,f);
    await go();
    await home(page);
    if (group === 'settings') {
      await page.locator('#dashboard-settings summary').click();
      await page.locator('[data-settings=sessions]').click();
    } else {
      await pageNav(page,group);
    }
    await visible(page, group==='outbounds' ? '#outbound-canvas-page' : selector);
    const direct = await pageFor(t,f);
    await direct.go(hash);
    await visible(direct.page,selector);
    await direct.page.reload({waitUntil:'domcontentloaded'});
    await visible(direct.page,selector);
    assert.equal(await direct.page.evaluate(g=>PanelAssets.ready(g),group),true);
    assert.deepEqual(errors,[]);
    assert.deepEqual(direct.errors,[]);
    assert(control.hits.some(hit=>hit.name===fileGroups[group] && /^\/assets\/[a-f0-9]{64}\//.test(hit.path)));
  }
  control.dashboardDelay=1100;
  const direct = await pageFor(t,f);
  await direct.go('#sessions');
  await visible(direct.page,'#sessions h2');
  assert.equal(await direct.page.evaluate(()=>dashboardData.ready()),false,'direct route loads concurrently with home data');
  const outbound=await pageFor(t,f);
  await outbound.go('#outbounds/'+device);
  await outbound.page.waitForFunction(()=>{
    const list=document.querySelector('#dashboard-outbounds-machines');
    const row=list.querySelector('[aria-current="page"]');
    if(!row)return false;
    const bounds=list.getBoundingClientRect(), active=row.getBoundingClientRect();
    return active.top>=bounds.top-1&&active.bottom<=bounds.bottom+1;
  });
  control.dashboardDelay=0;
  const list = await pageFor(t,f,{prefs:{viewMode:'list'}});
  await list.go();
  await visible(list.page,'.banner-row');
  await list.page.reload();
  await visible(list.page,'.banner-row');
});

test('style readiness, concurrent requests and fast navigation are isolated', async t => {
  const {f,control} = await fixture();
  t.after(()=>f.close());
  const {page,go,errors} = await pageFor(t,f);
  await go();
  await home(page);
  control.delays.set('network-status.css',800);
  await pageNav(page,'network');
  await visible(page,'[data-asset-status=network]');
  assert.equal(await page.locator('#network-placeholder').isVisible(),false);
  await page.evaluate(id=>{dashboardUI.openNetwork(id);dashboardUI.openOutbounds(id);},device);
  await visible(page,'.ob-stage');
  await page.waitForFunction(()=>PanelAssets.ready('network'));
  assert.equal(await page.locator('#network-placeholder').isVisible(),false);
  assert.equal(await page.locator('[data-asset-status]').count(),0);
  assert.equal(control.hits.filter(hit=>hit.name==='network-status.css').length,1);
  assert.match(page.url(),/#outbounds\//);
  assert.deepEqual(errors,[]);
});

test('transient 503 retries in place, expired session goes to login', async t => {
  const {f,control} = await fixture();
  t.after(()=>f.close());
  const {page,go} = await pageFor(t,f);
  await go();
  await home(page);
  control.failure = name => name===fileGroups.network ? 503 : 0;
  await pageNav(page,'network');
  await visible(page,'[data-asset-status=network] button');
  assert.match(await page.locator('[data-asset-status=network]').textContent(),/加载失败/);
  assert.equal(control.pages,1);
  control.failure=null;
  await page.getByRole('button',{name:'重试',exact:true}).click();
  await visible(page,'#network-placeholder .net-heading');
  control.failure = name => name===fileGroups.outbounds ? 401 : 0;
  await pageNav(page,'outbounds');
  await page.waitForURL('**/login');
});

test('stale assets reload at most once and keep unsaved forms in place', async t => {
  for (const mode of ['upgraded','still missing','unsaved']) {
    const {f,control} = await fixture();
    t.after(()=>f.close());
    const {page,go,errors} = await pageFor(t,f);
    await go();
    await home(page);
    if (mode==='unsaved') {
      await page.evaluate(()=>dashboardUI.openSettings('password'));
      await page.locator('#pw-new').fill('unsaved test input');
    }
    if (mode==='still missing') control.failure=name=>name===fileGroups.network?404:0;
    else control.revision=1;
    await page.evaluate(id=>dashboardUI.openNetwork(id),device);
    if (mode==='upgraded') await visible(page,'#network-placeholder .net-heading');
    else await visible(page,'[data-asset-status=network] button');
    assert.match(page.url(),new RegExp('#network/'+device+'$'));
    assert.equal(control.pages,mode==='unsaved'?1:2,mode);
    if (mode==='unsaved') {
      assert.match(await page.locator('[data-asset-status=network]').textContent(),/先保存修改/);
      assert.equal(await page.locator('#pw-new').inputValue(),'unsaved test input');
    }
    if (mode==='still missing') {
      const before=control.hits.length;
      await page.getByRole('button',{name:'重试',exact:true}).click();
      await visible(page,'[data-asset-status=network] button');
      assert(control.hits.length>before);
      assert.equal(control.pages,2);
    }
    assert.deepEqual(errors,[]);
  }
});

test('a recovered dialog reopens after automatic refresh', async t => {
  const {f,control}=await fixture();
  t.after(()=>f.close());
  const {page,go,errors}=await pageFor(t,f);
  await go();
  await home(page);
  control.failure=name=>name===fileGroups.expense&&control.pages===1?404:0;
  await page.locator('#overview-expense').click();
  await visible(page,'#expense-dialog[open]');
  assert.equal(control.pages,2);
  assert.deepEqual(errors,[]);
});

const median = values => [...values].sort((a,b)=>a-b)[Math.floor(values.length/2)];

async function waitForPaint(page, selector) {
  return page.waitForFunction(selector=>{
    const node=document.querySelector(selector);
    return node?.getClientRects().length && performance.now();
  },selector).then(handle=>handle.jsonValue());
}

const scenes = [
  ['network','#network','#network-placeholder .net-fleet tbody tr'],
  ['outbounds','#outbounds/'+device,'.ob-stage .ob-node'],
  ['details',null,'#device-details[open] #details-pane-overview'],
  ['settings','#sessions','#sessions h2'],
];

async function compareScreenshots(before, after) {
  const page = await browser.newPage();
  try {
    return await page.evaluate(async ([before,after])=>{
      const decode=async raw=>{
        const image=new Image();
        image.src='data:image/png;base64,'+raw;
        await image.decode();
        const canvas=document.createElement('canvas');
        canvas.width=image.width;canvas.height=image.height;
        const context=canvas.getContext('2d');
        context.drawImage(image,0,0);
        return context.getImageData(0,0,image.width,image.height).data;
      };
      const [a,b]=await Promise.all([decode(before),decode(after)]);
      let changed=0;
      for(let i=0;i<a.length;i+=4)if(a[i]!==b[i]||a[i+1]!==b[i+1]||a[i+2]!==b[i+2])changed++;
      return {changed,pixels:a.length/4};
    },[before.toString('base64'),after.toString('base64')]);
  } finally { await page.close(); }
}

test('benchmark and matched 1440px screenshots', {skip:!process.env.V220_CX_S3_BASE,timeout:300000}, async t=>{
  const out = process.env.BT_OUT;
  const checkout=fs.mkdtempSync(path.join(os.tmpdir(),'v220-s3-base-'));
  t.after(()=>fs.rmSync(checkout,{recursive:true,force:true}));
  const archive=execFileSync('git',['archive',process.env.V220_CX_S3_BASE,'web/static'],{maxBuffer:32*1024*1024});
  execFileSync('tar',['-x','-C',checkout],{input:archive});
  const shots=new Map(), result={cold:{},warm:{},screens:{}};
  for(const [version,source] of [['before',path.join(checkout,'web/static')],['after',root]]){
    const {f}=await fixture({source});
    t.after(()=>f.close());
    const repeat=[];
    for(let i=0;i<5;i++){
      const session=await pageFor(t,f,{cpu:6});
      await session.go();
      await home(session.page);
      repeat.push(await session.page.evaluate(()=>{
        const assets=performance.getEntriesByType('resource').filter(entry=>/\.(js|css)$/.test(entry.name));
        return {ms:Math.round(performance.now()),bytes:assets.reduce((sum,entry)=>sum+entry.encodedBodySize,0),files:assets.length};
      }));
      assert.deepEqual(session.errors,[]);
      await session.context.close();
    }
    result.cold[version]={runs:repeat,median:Object.fromEntries(['ms','bytes','files'].map(key=>[key,median(repeat.map(row=>row[key]))]))};

    const session=await pageFor(t,f,{fixedTime:true});
    await session.go();
    await home(session.page);
    const capture=async name=>{
      await session.page.mouse.move(0,0);
      await session.page.evaluate(()=>{document.activeElement?.blur();scrollTo(0,0);});
      await session.page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
      const buffer=await session.page.screenshot({animations:'disabled',path:path.join(out,version+'-'+name+'.png')});
      if(version==='before')shots.set(name,buffer);
      else result.screens[name]=await compareScreenshots(shots.get(name),buffer);
    };
    await capture('home');
    for(const [name,hash,selector] of scenes){
      await session.go(hash||'');
      if(!hash){
        await home(session.page);
        await session.page.evaluate(id=>deviceDetails.open(id),ID(7));
      }
      await visible(session.page,selector);
      // Align the same active row before comparing the two viewports.
      if(name==='outbounds') await session.page.locator('#dashboard-outbounds-machines [aria-current="page"]').scrollIntoViewIfNeeded();
      await capture(name);
      if(name==='details'){
        await session.page.keyboard.press('Escape');
        await session.page.locator('#device-details[open]').waitFor({state:'hidden'});
      }
    }
    assert.deepEqual(session.errors,[]);
    await session.context.close();
  }

  const {f}=await fixture();
  t.after(()=>f.close());
  fs.writeFileSync(path.join(out,'measurements.json'),JSON.stringify(result,null,2)+'\n');
  const warmed=await pageFor(t,f,{saveData:false});
  await warmed.page.bringToFront();
  await warmed.go();
  await home(warmed.page);
  await warmed.page.waitForFunction(names=>names.every(name=>performance.getEntriesByType('resource').some(e=>e.name.endsWith('/'+name)&&e.responseEnd>0)),Object.values(fileGroups));
  const measure=async (group, action, selector)=>{
    const start=await warmed.page.evaluate(({action,id})=>{
      const begin=performance.now();
      switch(action){
        case 'network':dashboardUI.openNetwork();break;
        case 'outbounds':dashboardUI.openOutbounds(id);break;
        case 'details':void deviceDetails.open(id);break;
        case 'settings':dashboardUI.openSettings('sessions');break;
        case 'list':document.querySelector('[data-view=list]').click();break;
        case 'enrollment':document.querySelector('#add-agent').click();break;
        case 'expense':document.querySelector('#overview-expense').click();break;
        case 'organization':void organizationDialogs.openManage('groups');break;
        case 'plans':void openPlanDialog(agents.get(id));break;
        case 'plot':document.querySelector('#details-tab-resources').click();break;
      }
      return begin;
    },{action,id:device});
    result.warm[group]=Math.round((await waitForPaint(warmed.page,selector))-start);
  };
  await measure('network','network','#network-placeholder .net-fleet tbody tr');
  await measure('outbounds','outbounds','.ob-stage .ob-node');
  await measure('settings','settings','#sessions h2');
  await warmed.page.evaluate(()=>document.querySelector('#dashboard-devices summary').click());
  await measure('details','details','#device-details[open] #details-pane-overview');
  await measure('plot','plot','.resource-canvas canvas');
  await warmed.page.keyboard.press('Escape');
  for(const [group,selector] of [['enrollment','#add-agent-dialog[open]'],['expense','#expense-dialog[open]'],
    ['organization','#organization-manage-dialog[open]'],['plans','#plan-dialog[open]']]){
    await measure(group,group,selector);
    await warmed.page.keyboard.press('Escape');
  }
  await measure('list','list','.banner-row');
  assert.deepEqual(warmed.errors,[]);
  fs.writeFileSync(path.join(out,'measurements.json'),JSON.stringify(result,null,2)+'\n');
  console.log(JSON.stringify(result));
});
