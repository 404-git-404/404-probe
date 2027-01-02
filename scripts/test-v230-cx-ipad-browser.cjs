'use strict';

const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const {start,ID}=require('./lib/v110-dashboard-fixture.cjs');
const {volumeFixture}=require('./lib/traffic-volume-fixture.cjs');
const {chromium,webkit}=require(process.env.M02_PLAYWRIGHT||'playwright-core');

const HOUR=3600000, NOW=Date.UTC(2027,0,1,12), allSizes=[[1194,715],[834,1075],[744,1000],[1366,905]];
const targetNames=['东京','法兰克福','洛杉矶','新加坡','香港','赫尔辛基','台北','马赛'];
const group='默认出口', firstExit='直连', secondExit='备用出口';

function stats(i=0){
  return {samples:12,p50_ms:20+i,p95_ms:35+i,mean_ms:26+i,jitter_ms:6+i,packet_loss_percent:i%4,error_percent:0,state:'green'};
}
function graph(current=firstExit){
  return {configured:true,available:true,status:'connected',stale:false,graph_state:'ok',order_source:'config',updated_at:NOW,
    graph:{nodes:[{name:group,type:'selector',current,choices:[firstExit,secondExit]},
      {name:firstExit,type:'direct',delay_ms:10},{name:secondExit,type:'vless',delay_ms:20}]}};
}
function transport({slots=4,events=[],trafficMatrix=false,phoneFixture=false}={}){
  function range(q){
    const window=q.get('window');
    const hours=trafficMatrix?({'1h':1,'24h':24,'7d':168,'30d':720}[window]??24):1;
    const end=q.has('end')?Number(q.get('end')):NOW;
    const start=q.has('start')?Number(q.get('start')):NOW-hours*HOUR;
    const step=end-start<=HOUR?150000:end-start<=24*HOUR?HOUR:4*HOUR;
    return {start,end,step,count:Math.ceil((end-start)/step)};
  }
  const objects=targetNames.slice(0,slots).map((host,i)=>({slot:'slot'+i,host,slot_enabled:true,show_on_card:i<3,ipv4_tcp:true,ipv4_icmp:true,ipv6_tcp:true,ipv6_icmp:true}));
  const targets=a=>phoneFixture
    ?a.agent_id===ID(1)?[]:objects.map((obj,i)=>({...obj,slot_number:i+1,region:i===0?a.country_code+' 地区':'',isp:i===0?'运行商 '+a.agent_id.slice(-2):i===2?'网络':'',show_on_card:i!==1}))
    :trafficMatrix&&a.agent_id===ID(1)?[]:objects;
  const fleetItem=a=>({
    agent_id:a.agent_id,name:a.name,country_code:a.country_code,status:a.disabled_at?'paused':a.online?'online':'offline',
    current_alerts:a.network?.active?1:0,alerts_30d:a.network?.active?1:0,slow_threshold_ms:200,last_seen:NOW-1000,
    objects:targets(a),lines:targets(a).map((obj,i)=>({slot:obj.slot,stats:phoneFixture&&i===0?{...stats(i),packet_loss_percent:22}:stats(i),status:'normal',latest_p50_ms:phoneFixture&&i===2?null:35+i,evening_p50_ms:44+i,
      spark:Array.from({length:24},(_,k)=>({start:NOW-HOUR+k*150000,p50_ms:22+i+k}))})).filter((_,i)=>!phoneFixture||i!==2),
  });
  const fixture={items:[],trafficCalls:[],legacyTraffic:false,switchState:'success',exit:firstExit,switches:0,handle({req,url,json,fail}){
    const {pathname}=url;
    const match=pathname.match(/^\/api\/v1\/web\/agents\/([a-f0-9]{32})(.*)$/);
    if(pathname.endsWith('/network-quality/fleet')){
      const wanted=url.searchParams.get('agent_id');
      const {start,end}=range(url.searchParams);
      json({start,end,now:NOW,machines:fixture.items.filter(a=>!wanted||a.agent_id===wanted).map(fleetItem)});
      return true;
    }
    if(pathname.endsWith('/network-quality/range')){
      const offset=objects.findIndex(o=>o.slot===url.searchParams.get('slot'));
      const {start,end,step,count}=range(url.searchParams);
      json({start,end,resolution_ms:step,points:Array.from({length:count},(_,i)=>({start:start+i*step,end:Math.min(end,start+(i+1)*step),...stats(offset+i)}))});return true;
    }
    if(pathname.endsWith('/outages')){json({details:[]});return true;}
    if(trafficMatrix&&pathname.endsWith('/resources/history')){
      const start=NOW-HOUR;
      const points=Array.from({length:53},(_,i)=>({
        timestamp:start+i*60000,cpu:Math.round(40+Math.sin(i*.3)*22),ram_percent:35+i%4,
        swap_percent:0,disk_percent:60,load1:1.2,load5:1,load15:.8,rx_rate:3e6+i%11*1e6,tx_rate:1e6+i%8*2e5
      }));
      json({agent_id:match[1],server_now:NOW,from:start,to:NOW,bucket_from:start,bucket_to:NOW,points,
        oldest_timestamp:points[0].timestamp,last_timestamp:points.at(-1).timestamp,point_limit:1441,
        interval_ms:60000,source:'minute_metrics',aggregation:'arithmetic_mean',coverage:'partial',retention_days:30});return true;
    }
    if(pathname.endsWith('/upgrade-targets')){json({targets:[]});return true;}
    if(pathname.endsWith('/upgrade')&&req.method==='GET'){json({});return true;}
    if(pathname.endsWith('/network-quality/alerts')){json([]);return true;}
    if(pathname.endsWith('/network-quality/heatmap')){json({days:[]});return true;}
    if(pathname.endsWith('/traffic/range')){
      const {start,end,step,count}=range(url.searchParams);
      const agent=fixture.items.findIndex(a=>a.agent_id===match[1]);
      fixture.trafficCalls.push({agent,start,end});
      json({start,end,first:start,resolution_ms:step,
        points:Array.from({length:count},(_,i)=>[10000+i*400,28000-i*300,28000+i*400,48000-i*150]),
        rx_total:80000,tx_total:150000,...(fixture.legacyTraffic?{}:volumeFixture(start,end,agent))});return true;
    }
    if(pathname.endsWith('/outbound-graph')){json(graph(fixture.exit));return true;}
    if(pathname.endsWith('/outbound-traffic')){json({state:'ok',edges:[]});return true;}
    if(pathname.endsWith('/outbounds/switch')&&req.method==='POST'){
      fixture.switches++;events.push(fixture.switchState);
      if(fixture.switchState==='unknown'){fail('outcome_unknown',503);return true;}
      json({job_id:'1'},201);return true;
    }
    if(pathname.endsWith('/web/jobs')){json({items:[]});return true;}
    if(pathname.endsWith('/web/jobs/1')){
      if(fixture.switchState==='failure')json({operation_status:'failed',result:{success:false}});
      else{
        fixture.exit=secondExit;
        for(const a of fixture.items)if(a.outbounds?.selectors?.length)a.outbounds.selectors[0].current=fixture.exit;
        json({operation_status:'success',result:{success:true,measurement:{selector_switch:{current:fixture.exit}}}});
      }
      return true;
    }
    if(pathname.endsWith('/web/clock')){json({cities:[{name:'东京',timezone:'Asia/Tokyo'}]});return true;}
    if(pathname.endsWith('/web/version')){json({version:'v2.2.0',schema_version:59,upgrade_eligible:true,update:{enabled:true,newer:true,latest:'v2.3.0'}});return true;}
    if(match&&match[2]===''&&req.method==='GET'){
      const agent=fixture.items.find(a=>a.agent_id===match[1]);
      if(agent){json(agent);return true;}
    }
    return false;
  }};
  return fixture;
}

async function open(t,browser,{size=[1194,715],theme='dark',hasTouch=true,n=28,slots=4,baseAssets,groups,preferences,sameItems,trafficMatrix,phoneFixture=false}={}){
  const fixture=transport({slots,trafficMatrix,phoneFixture});
  let assets=baseAssets||path.resolve(__dirname,'../web/static');
  const f=await start({n,handle:fixture.handle,staticRoot:()=>assets});
  fixture.items=f.state.items;
  for(const [i,a]of fixture.items.entries()){
    a.created_at=NOW-200*HOUR;a.last_seen=NOW-1000;a.state.collected_at=NOW-1000;
    a.resources.collected_at=NOW-1000;a.resources.max_age_ms=24*HOUR;a.network.expires_at=NOW+HOUR;
    a.disabled_at=i===5?NOW-1000:null;a.version=i<2?'v2.1.0':'v2.2.0';
    if(phoneFixture&&i===0)a.system_update={upgradable_count:6};
    a.outbounds.selectors=[{name:group,current:firstExit,choices:[firstExit,secondExit]}];
  }
  if(fixture.items.length){
    fixture.items[0].name='西雅图的设备名称很长'.repeat(7);
    fixture.items.at(-1).outbounds={configured:false,status:'not_detected',selectors:[]};
  }
  if(groups){
    f.state.groups=Array.from({length:groups},(_,i)=>({id:ID(100+i),name:'分组 '+(i+1),sort_order:i}));
    fixture.items.forEach((a,i)=>a.group_id=f.state.groups[i%groups].id);
  }
  if(sameItems)fixture.items.splice(0,fixture.items.length,...structuredClone(sameItems));
  const context=await browser.newContext({viewport:{width:size[0],height:size[1]},hasTouch,isMobile:phoneFixture&&size[0]<=704,locale:'zh-CN',colorScheme:theme,reducedMotion:'reduce'});
  t.after(async()=>{await context.close();f.close();});
  const page=await context.newPage(), errors=[], requests=new Set();
  const background=req=>req.resourceType()==='eventsource'||new URL(req.url()).pathname==='/api/v1/web/events';
  page.on('request',request=>{if(!background(request))requests.add(request);});
  page.on('requestfinished',request=>requests.delete(request));
  page.on('requestfailed',request=>requests.delete(request));
  async function idle(){
    for(let attempts=0;attempts<80;attempts++){
      await new Promise(r=>setTimeout(r,20));
      if(!requests.size)return;
    }
  }
  page.on('pageerror',error=>errors.push(error.message.replaceAll(f.base,'[回环夹具]')));
  page.setDefaultTimeout(7000);
  await page.clock.setFixedTime(new Date(NOW));
  await page.addInitScript(({theme,preferences,phoneFixture})=>{
    if(phoneFixture)Object.defineProperty(navigator,'connection',{value:{saveData:true}});
    localStorage.setItem('404-probe.theme.v1',theme);
    localStorage.setItem('probe.outboundCanvas.tourDone.v2','1');
    if(preferences)localStorage.setItem('404-probe.dashboard.v1',JSON.stringify({version:1,...preferences}));
  },{theme,preferences,phoneFixture});
  await context.route(url=>url.origin!==f.base,route=>route.abort());
  await page.goto(f.base);
  await page.waitForFunction(n=>typeof dashboardData!=='undefined'&&dashboardData.ready()&&agents.size===n&&!renderFrame,n);
  return {page,context,errors,f,fixture,idle,setAssets(root){assets=root;}};
}

const tap=(page,selector)=>page.locator(selector).tap();
const tab=(page,label)=>page.locator('.tablet-tabs').getByRole('button',{name:label,exact:true}).tap();
async function cardMode(page,key){
  await tap(page,'.tablet-controls [data-card-mode='+key+']');
  await page.waitForFunction(key=>document.querySelector('.tablet-frame').dataset.cardMode===key&&!renderFrame,key);
}
const detail=(page,id)=>page.waitForURL(url=>url.hash==='#device/'+id);
const visible=async node=>{await node.waitFor({state:'visible'});assert.equal(await node.isVisible(),true);};
async function validateViewport(page,{oneScreen=false}={}){
  const geometry=await page.evaluate(()=>{
    const scroller=document.querySelector('.tablet-body'), rect=scroller.getBoundingClientRect();
    const buttons=[...document.querySelectorAll('.tablet-frame button')].filter(b=>b.getClientRects().length&&b.checkVisibility?.()!==false)
      .filter(b=>{const r=b.getBoundingClientRect();return r.width<43.75||r.height<43.75;}).map(b=>b.getAttribute('aria-label')||b.textContent.trim()).slice(0,20);
    const overflow=[...scroller.querySelectorAll('*')].filter(e=>e.getClientRects().length&&e.getBoundingClientRect().right>rect.right+1).slice(0,8).map(e=>e.tagName+'.'+e.className);
    return {horizontal:document.documentElement.scrollWidth-innerWidth,local:scroller.scrollWidth-scroller.clientWidth,overflow,
      vertical:scroller.scrollHeight-scroller.clientHeight,buttons,bottom:rect.bottom};
  });
  assert.ok(geometry.horizontal<=1,JSON.stringify(geometry));
  assert.ok(geometry.local<=1,JSON.stringify(geometry));
  assert.deepEqual(geometry.buttons,[]);
  if(oneScreen)assert.ok(geometry.vertical<=1,JSON.stringify(geometry));
}

async function touchSwipe(context,page,chart){
  const box=await chart.boundingBox(), y=Math.round(box.y+box.height/2);
  const left=Math.round(box.x+box.width*.25),right=Math.round(box.x+box.width*.8);
  if(page.context().browser().browserType().name()==='chromium'){
    const cdp=await context.newCDPSession(page);
    await cdp.send('Input.dispatchTouchEvent',{type:'touchStart',touchPoints:[{x:left,y}]});
    for(let i=1;i<=10;i++)await cdp.send('Input.dispatchTouchEvent',{type:'touchMove',touchPoints:[{x:left+(right-left)*i/10,y}]});
    await cdp.send('Input.dispatchTouchEvent',{type:'touchEnd',touchPoints:[]});
    await cdp.detach();
  }else{
    await chart.dispatchEvent('pointerdown',{pointerId:12,pointerType:'touch',clientX:left,clientY:y,button:0});
    await chart.dispatchEvent('pointermove',{pointerId:12,pointerType:'touch',clientX:right,clientY:y,button:0});
    await chart.dispatchEvent('pointerup',{pointerId:12,pointerType:'touch',clientX:right,clientY:y,button:0});
  }
}

if(require.main===module){
for(const [engine,type]of [['chromium',chromium],['webkit',webkit]]){
  test(engine+' iPad touch matrix',async t=>{
    const browser=await type.launch(engine==='chromium'?{executablePath:process.env.M02_CHROMIUM}:undefined);
    t.after(()=>browser.close());
    for(const theme of ['dark','light'])for(const size of allSizes){
      await t.test(size.join('x')+' '+theme,async t=>{
        const {page,context,errors,idle}=await open(t,browser,{size,theme});
        await visible(page.locator('.tablet-frame'));
        assert.equal(await page.locator('html').getAttribute('data-layout'),'tablet');
        const sky=await page.evaluate(async theme=>{
          const expected=theme==='dark'?'/sky/night.webp':'/sky/day.webp';
          const background=getComputedStyle(document.documentElement).backgroundImage;
          const image=new Image();image.src=expected;await image.decode();
          return background.includes(expected)&&image.naturalWidth>0&&getComputedStyle(document.body).backgroundColor==='rgba(0, 0, 0, 0)';
        },theme);
        assert.equal(sky,true);
        assert.equal(await page.locator('.tablet-cards .tablet-card').count(),28);
        if(process.env.BT_OUT&&[1194,834].includes(size[0])){
          await page.screenshot({path:path.join(process.env.BT_OUT,engine+'-'+size[0]+'-'+theme+'.png'),animations:'disabled'});
        }
        await validateViewport(page);
        await cardMode(page,'mini');
        assert.equal(await page.locator('.tablet-cards .tablet-card').count(),28);
        await validateViewport(page,{oneScreen:size[0]===1194||size[0]===834});
        await page.locator('.tablet-cards [data-agent-id="'+ID(0)+'"]').tap();
        await detail(page,ID(0));await visible(page.locator('#device-details.tablet-embedded[open]'));
        await page.locator('.tablet-sidebar [data-agent-id="'+ID(1)+'"]').tap();
        await detail(page,ID(1));
        await idle();
        try{await page.reload({waitUntil:'domcontentloaded'});}
        catch(error){
          if(engine!=='webkit'||!error.message.includes('WebKit encountered an internal error'))throw error;
          t.diagnostic('WebKit refused the first reload request; reopening the same address once');
          await page.goto(page.url(),{waitUntil:'domcontentloaded'});
        }
        await visible(page.locator('#device-details.tablet-embedded[open]'));
        assert.match(await page.locator('.details-title-line').textContent(),/Synthetic-HKG/);
        await idle();
        await tab(page,'网络');
        await visible(page.locator('.tablet-net-fleet .tablet-card').first());
        await tap(page,'.tablet-net-fleet [data-net-agent="'+ID(0)+'"]');
        await visible(page.locator('.tablet-net-plots .net-chart-traffic svg'));
        assert.match(await page.locator('.net-traffic-head h3').textContent(),/流量.*每 5 分钟/);
        const charts=await page.locator('.tablet-net-plots').boundingBox();
        assert.ok(charts.y+charts.height<=size[1]+1,JSON.stringify(charts));
        const values=page.locator('[data-tablet-legend-value]');
        const latest=await values.allTextContents();
        await touchSwipe(context,page,page.locator('.net-chart-main'));
        await visible(page.locator('.tablet-net-timestamp'));
        await visible(page.locator('.net-traffic-reading'));
        assert.notDeepEqual(await values.allTextContents(),latest);
        await page.locator('.tablet-net-machine').tap();
        assert.deepEqual(await values.allTextContents(),latest);
        await page.locator('.tablet-net-legend-item').first().tap();
        await visible(page.locator('.tablet-net-focus'));
        assert.equal(await page.locator('.tablet-net-legend-item.is-dimmed').count(),3);
        assert.equal(await page.locator('.tablet-net-toolbar').evaluate(e=>e.scrollWidth<=e.clientWidth+1),true);
        await page.goBack();
        await visible(page.locator('.tablet-net-fleet'));
        await page.goBack();
        await visible(page.locator('#device-details.tablet-embedded[open]'));
        await page.goBack();
        await visible(page.locator('.tablet-cards'));
        assert.deepEqual(errors,[]);
      });
    }
    await t.test('independent filters, 8 targets, resize, settings and empty',async t=>{
      const {page,errors}=await open(t,browser,{slots:8,groups:6});
      await page.locator('.tablet-controls').getByRole('button',{name:'筛选',exact:true}).tap();
      await page.locator('.tablet-popover').getByRole('button',{name:'分组 1',exact:true}).tap();
      await page.locator('.tablet-popover').getByRole('button',{name:'完成',exact:true}).tap();
      assert.equal(await page.locator('.tablet-cards .tablet-card').count(),5);
      await tab(page,'网络');
      await visible(page.locator('.tablet-net-fleet .tablet-card').first());
      assert.equal(await page.locator('.tablet-net-fleet .tablet-card').count(),28);
      await tap(page,'.tablet-net-fleet [data-net-agent="'+ID(0)+'"]');
      await visible(page.locator('.tablet-net-plots .net-chart-traffic svg'));
      assert.equal(await page.locator('.tablet-net-legend-item').count(),8);
      await page.setViewportSize({width:834,height:1075});
      await validateViewport(page);
      await tab(page,'出站');
      await visible(page.locator('#m-outbounds-page').getByText('1 台没有出站分组'));
      await tab(page,'设置');
      await visible(page.locator('#appearance'));
      for(const key of ['system-updates','clock','targets','regions','sessions','password','backup','ha','update','about']){
        const label={ 'system-updates':'系统更新',clock:'时钟',targets:'网络目标',regions:'YouTube 无广告地区',
          sessions:'已登录的设备',password:'修改密码',backup:'备份',ha:'主备',update:'检查新版本',about:'关于'}[key];
        await page.locator('.tablet-sidebar').getByRole('button',{name:new RegExp('^'+label)}).tap();
        await visible(page.locator('#'+key));
      }
      await page.locator('.tablet-top').getByRole('button',{name:'搜索设备'}).tap();
      await page.locator('.tablet-search-input').fill('NRT');
      await page.locator('.tablet-search-results button').tap();
      await detail(page,ID(2));
      await page.setViewportSize({width:600,height:900});
      await page.waitForFunction(()=>!document.documentElement.dataset.layout&&!location.hash);
      await visible(page.locator('#m-chrome-top'));
      assert.deepEqual(errors,[]);
      const empty=await open(t,browser,{n:0});
      assert.equal(await empty.page.locator('.tablet-empty').textContent(),'还没有设备');
    });
    await t.test('live updates preserve scroll, taps, and the exit picker',async t=>{
      const {page,fixture:fleet,f,errors}=await open(t,browser,{groups:6});
      await visible(page.locator('.tablet-cards .tablet-card').first());
      const scroll=page.locator('.tablet-body');
      await scroll.evaluate(node=>{node.scrollTop=240;});
      const position=await scroll.evaluate(node=>node.scrollTop);
      const refresh=()=>{
        fleet.items[0].resources.cpu_percent++;
        f.publish('agent',{agent_id:ID(0),resources:fleet.items[0].resources});
        return page.evaluate(()=>{dashboardData.notify(agents.keys().next().value);});
      };
      for(let i=0;i<5;i++)await refresh();
      assert.equal(await scroll.evaluate(node=>node.scrollTop),position);
      await tab(page,'出站');
      const card=page.locator('#m-outbounds-page [data-agent-id="'+ID(0)+'"]');
      const choice=card.locator('[data-m-ob-group]');
      await choice.tap();
      const picker=page.locator('.tablet-picker[open]');
      await visible(picker);
      const proposed=picker.locator('[data-m-choice="'+secondExit+'"]');
      await proposed.tap();
      for(let i=0;i<5;i++)await refresh();
      await visible(picker);
      assert.equal(await proposed.getAttribute('aria-checked'),'true');
      for(const [state,tone]of [['failure','error'],['unknown','warn'],['success',null]]){
        fleet.switchState=state;
        const confirm=picker.locator('[data-m-ob-switch]');
        await confirm.tap();
        if(tone){
          const feedback=picker.locator('.m-ob-msg[data-tone="'+tone+'"]');
          await visible(feedback);
          assert.match(await feedback.textContent(),tone==='warn'?/请求/:/切换失败/);
          assert.equal(await picker.isVisible(),true);
          await page.keyboard.press('Escape');
          await picker.waitFor({state:'hidden'});
          await choice.tap();
          await proposed.tap();
        }else{
          await picker.waitFor({state:'hidden'});
          await visible(choice.locator('b',{hasText:secondExit}));
        }
      }
      assert.equal(fleet.switches,3);
      await card.locator('button.m-box-h').tap();
      await visible(page.locator('.ob-stage'));
      await visible(page.locator('.ob-node[data-node-name="'+group+'"]'));
      assert.ok((await page.locator('.ob-exit-drawer').boundingBox()).x>(await page.locator('.ob-stage').boundingBox()).x);
      assert.deepEqual(errors,[]);
    });
  });
}

async function openNetworkDevice(page,id=ID(0)){
  await page.evaluate(id=>{location.hash='network/'+id;},id);
  await visible(page.locator('.net-chart-traffic svg'));
}

const trafficControl=(page,key,value)=>page.locator('[data-net-control="'+key+'"][data-net-value="'+value+'"]');
const volumePairs=page=>page.locator('.net-chart-traffic .net-volume-pair');
const trafficTitle=page=>page.locator('.net-traffic-head h3');
const crossPositions=page=>page.locator('.net-chart svg > .net-cross').evaluateAll(lines=>
  lines.map(line=>[line.getAttribute('visibility'),line.getAttribute('x1')]));

for(const [engine,type]of [['chromium',chromium],['webkit',webkit]]){
  test(engine+' traffic volume matrix',async t=>{
    const browser=await type.launch(engine==='chromium'?{executablePath:process.env.M02_CHROMIUM}:undefined);
    t.after(()=>browser.close());
    for(const theme of ['dark','light'])for(const size of [[1440,900],[1194,715],[834,1075]]){
      await t.test(size.join('x')+' '+theme,async t=>{
        const isTablet=size[0]===1194||size[0]===834, phone=size[0]===390;
        const {page,context,fixture,errors,idle}=await open(t,browser,{n:3,size,theme,hasTouch:isTablet||phone,trafficMatrix:true});
        await openNetworkDevice(page);
        await visible(volumePairs(page).first());
        const plot=page.locator('.net-chart-traffic'), notice=page.locator('.net-traffic-over');
        const settings=page.locator('.tablet-net-options summary');
        const control=(key,value)=>trafficControl(page,key,value);
        const setWindow=async value=>{
          if(isTablet)await page.locator('[data-tablet-window]').selectOption(value);
          else await control('window',value).click();
        };
        const screenshot=async filename=>{
          if(engine!=='chromium'||theme!=='dark'||!process.env.BT_OUT)return;
          await page.mouse.move(0,0);await idle();
          if(!isTablet)await plot.scrollIntoViewIfNeeded();
          await page.evaluate(async()=>{document.activeElement?.blur();await document.fonts.ready;});
          await page.screenshot({path:path.join(process.env.BT_OUT,filename+'.png'),animations:'disabled'});
        };
        assert.match(await trafficTitle(page).textContent(),/流量 · GB · 每小时/);
        assert.equal(await volumePairs(page).count(),24);
        assert.equal(await plot.locator('.net-gap').count(),1);
        assert.ok(await plot.locator('.net-evening').count()>0);
        await visible(notice);
        assert.equal(await plot.locator('.net-y-tick').count(),6);
        assert.ok(await plot.locator('.net-over').count()>0);
        assert.equal(await plot.locator('.net-traffic-line').count(),0);
        assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));
        if(isTablet){
          const charts=await page.locator('.tablet-net-plots').boundingBox();
          assert.ok(charts.y+charts.height<=size[1]+1,JSON.stringify(charts));
          assert.ok(await page.locator('.tablet-net-toolbar').evaluate(e=>e.scrollWidth<=e.clientWidth+1));
          if(size[0]===1194)await screenshot('ipad-landscape');
          await touchSwipe(context,page,plot);
          await visible(page.locator('.net-traffic-reading'));
          assert.match(await page.locator('.net-traffic-reading').textContent(),/↓ [\d,]+ B.*↑ [\d,]+ B/);
          assert.equal(await page.locator('.net-traffic-tip').isVisible(),false);
          await page.locator('.tablet-net-machine').tap();
          await settings.tap();
        }else{
          if(!phone)await screenshot('desktop-24h');
          const hover=async (chart,fraction)=>{
            const svg=page.locator('.net-chart-'+chart+' svg');
            await svg.scrollIntoViewIfNeeded();
            const {x,y,width,height}=await svg.boundingBox();
            await page.mouse.move(x+50+(width-60)*fraction,y+height*.55);
          };
          await hover('main',.19);
          assert.equal(await plot.locator('.is-highlighted').getAttribute('data-bucket'),'4');
          await hover('loss',.19);
          assert.equal(await plot.locator('.is-highlighted').getAttribute('data-bucket'),'4');
          await hover('traffic',.19);
          const hint=page.locator('.net-traffic-tip');
          await visible(hint);
          assert.match(await hint.textContent(),/↓ 5,250,000,000 B.*↑ 2,850,000,000 B/);
          assert.match(await hint.textContent(),/含断开期间的流量/);
          const crosses=await crossPositions(page);
          assert.equal(crosses.length,3);
          assert.ok(crosses.every(([visibility,x])=>visibility==='visible'&&x===crosses[0][1]),JSON.stringify(crosses));
          await plot.press('ArrowRight');
          assert.equal(await plot.locator('.is-highlighted').getAttribute('data-bucket'),'5');
          await plot.press('Escape');
        }

        const reads=fixture.trafficCalls.length;
        const before=await plot.locator('.net-grid-v').evaluateAll(lines=>lines.map(line=>line.getAttribute('x1')));
        await control('volumeScale','2').click();
        assert.equal(await control('volumeScale','2').getAttribute('aria-pressed'),'true');
        assert.equal(await plot.locator('.net-y-tick').last().textContent(),'20');
        assert.equal(await notice.isVisible(),false);
        await control('volumeScale','auto').click();
        assert.equal(await plot.locator('.net-over').count(),0);
        assert.equal(await plot.locator('.net-y-tick').count(),6);
        await control('volumeScale','2').click();
        await control('trafficMode','rate').click();
        assert.match(await trafficTitle(page).textContent(),/^网速 · MB\/s$/);
        assert.equal(await plot.locator('.net-traffic-line').count(),2);
        assert.equal(await control('trafficScale','10').getAttribute('aria-pressed'),'true');
        await control('trafficScale','100').click();
        await control('trafficMode','volume').click();
        assert.equal(await control('volumeScale','2').getAttribute('aria-pressed'),'true');
        assert.deepEqual(await plot.locator('.net-grid-v').evaluateAll(lines=>lines.map(line=>line.getAttribute('x1'))),before);
        assert.equal(fixture.trafficCalls.length,reads,'mode and scale must use the current response');
        if(isTablet)await settings.tap();

        await setWindow('30d');
        await trafficTitle(page).filter({hasText:'每天'}).waitFor();
        assert.ok(await volumePairs(page).count()>=30);
        assert.equal(await plot.locator('.net-evening').count(),0);
        assert.equal(await plot.locator('.net-y-tick').last().textContent(),'200');
        await idle();
        await plot.evaluate(el=>el.scrollIntoView({block:'center',behavior:'instant'}));
        await visible(plot.locator('.net-volume-bar').first());
        const spacing=await volumePairs(page).evaluateAll(pairs=>pairs.slice(5,10).map(pair=>
          [...pair.querySelectorAll('.net-volume-bar')].map(bar=>Number(bar.getAttribute('width')))));
        assert.ok(spacing.flat().length===10&&spacing.flat().every(width=>width>=1.8),JSON.stringify(spacing));
        if(!isTablet)await screenshot(phone?'iphone-30d':'desktop-30d');
        assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1));

        if(!isTablet&&!phone){
          const svg=plot.locator('svg');
          await svg.scrollIntoViewIfNeeded();
          const box=await svg.boundingBox(), y=box.y+box.height*.52;
          await page.mouse.move(box.x+80,y);
          await page.mouse.down();
          await page.mouse.move(box.x+95,y,{steps:5});
          await page.mouse.up();
          const reset=page.locator('[data-net-reset]');
          await visible(reset);
          await trafficTitle(page).filter({hasText:'每小时'}).waitFor();
          const zoom=fixture.trafficCalls.at(-1), zoomReads=fixture.trafficCalls.length;
          assert.ok(zoom.end-zoom.start<48*HOUR&&zoom.end-zoom.start>2*HOUR);
          await control('trafficMode','rate').click();
          assert.equal(await control('trafficScale','100').getAttribute('aria-pressed'),'true');
          await control('trafficMode','volume').click();
          assert.equal(fixture.trafficCalls.length,zoomReads);
          await reset.click();
          await trafficTitle(page).filter({hasText:'每天'}).waitFor();
        }

        await setWindow('1h');
        await trafficTitle(page).filter({hasText:'每 5 分钟'}).waitFor();
        assert.equal(await volumePairs(page).count(),12);
        assert.equal(await plot.locator('.net-y-tick').last().textContent(),'2');
        await openNetworkDevice(page,ID(1));
        await visible(page.locator('.net-empty').filter({hasText:'还没有监测目标'}));
        assert.equal(await page.locator('.net-chart-main').count(),0);
        assert.equal(await plot.locator('.net-y-tick').last().textContent(),'2');
        await idle();
        fixture.legacyTraffic=true;
        await openNetworkDevice(page,ID(2));
        await trafficTitle(page).filter({hasText:'网速'}).waitFor();
        await plot.locator('.net-traffic-line').first().waitFor({state:'attached'});
        if(isTablet)await settings.tap();
        assert.ok(await control('trafficMode','volume').isDisabled());
        assert.equal(await control('trafficScale','100').getAttribute('aria-pressed'),'true');
        if(isTablet)await settings.tap();
        fixture.legacyTraffic=false;
        await openNetworkDevice(page);
        await trafficTitle(page).filter({hasText:'流量'}).waitFor();
        await visible(volumePairs(page).first());
        assert.deepEqual(await page.evaluate(()=>[
          localStorage.getItem('404-probe.traffic-mode.v1'),
          localStorage.getItem('404-probe.traffic-volume-scale.v1'),
          localStorage.getItem('404-probe.traffic-scale.v1')
        ]),['volume','2','100']);
        assert.deepEqual(errors,[]);
      });
    }
  });
}

const trafficBaseline=process.env.V230_TRAFFIC_BASELINE_STATIC;
const compareBaseline=trafficBaseline||process.env.V230_BASELINE_STATIC;
if(compareBaseline){
  test('1440×900 desktop is pixel identical outside changed elements',async t=>{
    const browser=await chromium.launch({executablePath:process.env.M02_CHROMIUM,
      args:['--disable-lcd-text','--disable-gpu','--force-color-profile=srgb','--disable-partial-raster','--disable-font-subpixel-positioning','--disable-skia-runtime-opts']});
    t.after(()=>browser.close());
    for(const hasTouch of [false]){
      const size=hasTouch?[390,844]:[1440,900];
      const views=hasTouch?['compact','network','outbounds','settings']:['cards','compact','list','network','outbounds','settings'];
      if(trafficBaseline)views.push('network-device','network-plots','resources');
      for(const view of views){
        if(process.env.V230_TRAFFIC_COMPARE_VIEW&&view!==process.env.V230_TRAFFIC_COMPARE_VIEW)continue;
        await t.test(size.join('x')+' '+view,async t=>{
          const op=await open(t,browser,{size,hasTouch,baseAssets:compareBaseline,trafficMatrix:Boolean(trafficBaseline),
            n:3,preferences:{viewMode:view==='resources'?'compact':view,viewModeSet:true}});
          const {page,errors,idle}=op;
          let moduleHeight,resourceVisit=0;
          const reload=async()=>{
            if(view==='resources')await page.goto(op.f.base+'?plot-comparison='+(++resourceVisit),{waitUntil:'domcontentloaded'});
            else await page.reload({waitUntil:'domcontentloaded'});
          };
          const screenshot=async candidate=>{
            await page.waitForFunction(value=>Boolean(window.TabletUI)===value,Boolean(trafficBaseline)||candidate);
            await page.waitForFunction(()=>typeof dashboardData!=='undefined'&&dashboardData.ready()&&agents.size===3&&!renderFrame);
            const mask=[];
            let anchor;
            const destination=view==='settings'?(hasTouch?'settings':'appearance'):view;
            if(['network','outbounds','settings'].includes(view)){
              await page.evaluate(hash=>{location.hash=hash;},destination);
              const selector=view==='network'?'.net-fleet':view==='outbounds'?
                hasTouch?'#m-outbounds-page .m-box':'.ob-overview':hasTouch?'#m-settings-home':'#appearance';
              await visible(page.locator(selector).first());
            }else if(view.startsWith('network-')){
              await openNetworkDevice(page);
              await visible(page.locator('.net-chart-loss svg'));
              await idle();
              const module=page.locator('.net-traffic-panel');
              mask.push(module);
              // Pin the masked module's height so its controls may wrap without
              // shifting the sections being compared below it.
              moduleHeight??=await module.evaluate(el=>el.getBoundingClientRect().height);
              await module.evaluate((el,height)=>{
                el.style.height=height+'px';
                el.style.overflow='hidden';
              },moduleHeight);
              if(view==='network-plots')anchor=module;
            }else if(view==='resources'){
              await page.locator('#agent-compact .compact-card').filter({hasText:'Synthetic-HKG-2'}).click();
              await page.locator('#details-tab-resources').click();
              const title=page.locator('#device-details .resource-wide h2');
              await visible(title);
              assert.equal(await title.textContent(),candidate?'网速':'流量');
              // The browser's native modal paints above Playwright's page mask.
              await title.evaluate(el=>{el.style.visibility='hidden';});
              anchor=title;
            }else{
              await visible(page.locator(view==='cards'?'.agent-card':view==='compact'?'.compact-card':'#agent-list').first());
            }
            await idle();
            await page.mouse.move(0,0);
            await page.evaluate(async()=>{
              document.activeElement?.blur();scrollTo(0,0);await document.fonts.ready;
              await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
            });
            if(anchor)await anchor.evaluate(el=>el.scrollIntoView({block:'center',behavior:'instant'}));
            assert.deepEqual(errors,[]);
            return page.screenshot({animations:'disabled',scale:'css',mask});
          };
          const baselineRoot=compareBaseline,candidateRoot=path.resolve(__dirname,'../web/static');
          const baselines=[await screenshot(false)], candidates=[];
          let pixels=Infinity;
          // Chromium's software rasterizer can round a few antialiasing pixels
          // differently on fresh paints. The release gate still requires an
          // exact pixel match. Keep the first capture and any repeated paints.
          for(let attempt=0;attempt<4&&pixels;attempt++){
            op.setAssets(candidateRoot);await reload();
            candidates.push(await screenshot(true));
            if(attempt){
              op.setAssets(baselineRoot);await reload();
              baselines.push(await screenshot(false));
            }
            pixels=await page.evaluate(async ({baseline,candidate})=>{
              const decode=async value=>createImageBitmap(await (await fetch('data:image/png;base64,'+value)).blob());
              const all=await Promise.all([...baseline,...candidate].map(decode));
              const canvas=document.createElement('canvas');canvas.width=all[0].width;canvas.height=all[0].height;
              const ctx=canvas.getContext('2d',{willReadFrequently:true});
              const frames=all.map(image=>{
                ctx.clearRect(0,0,canvas.width,canvas.height);ctx.drawImage(image,0,0);
                return new Uint32Array(ctx.getImageData(0,0,canvas.width,canvas.height).data.buffer);
              });
              let best=Infinity;
              for(const old of frames.slice(0,baseline.length))for(const next of frames.slice(baseline.length)){
                let count=0;
                for(let i=0;i<next.length;i++)if(old[i]!==next[i])count++;
                best=Math.min(best,count);
              }
              return best;
            },{baseline:baselines.map(image=>image.toString('base64')),candidate:candidates.map(image=>image.toString('base64'))});
          }
          if(process.env.BT_OUT){
            [baselines[0],candidates[0]].forEach((image,index)=>fs.writeFileSync(path.join(process.env.BT_OUT,'compare-'+size[0]+'-'+view+'-'+index+'.png'),image));
          }
          if(candidates.length>1)t.diagnostic('Identical-pixel check used '+candidates.length+' paints per build');
          assert.equal(pixels,0);
        });
      }
    }
  });
}

}
module.exports={open,ID,touchSwipe,NOW};
