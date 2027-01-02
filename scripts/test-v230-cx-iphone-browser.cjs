'use strict';

const {test}=require('node:test');
const assert=require('node:assert/strict');
const path=require('node:path');
const {open,ID,touchSwipe,NOW}=require('./test-v230-cx-ipad-browser.cjs');
const {chromium,webkit}=require(process.env.M02_PLAYWRIGHT||'playwright-core');

const sizes=[[390,844],[390,664],[430,780],[375,553],[360,640]];
const baseline=process.env.V230_IPHONE_BASELINE;
const row=(page,i)=>page.locator('.phone-device-row[data-agent-id="'+ID(i)+'"]');
const latency=(page,i)=>row(page,i).locator('.phone-latency');
const select=(page,name)=>page.locator('.phone-tabs').getByRole('button',{name,exact:true}).tap();
const sheet=page=>page.locator('.phone-sheet[open]');
const section=(page,key)=>page.waitForFunction(key=>document.querySelector('.phone-frame').dataset.lens===key,key);
const hash=(page,value)=>page.waitForURL(url=>url.hash===value);
const close=async page=>{
  await sheet(page).locator('.phone-sheet-foot .phone-primary').tap();
  await sheet(page).waitFor({state:'hidden'});
};
const filter=async page=>{
  await page.locator('.phone-filter').tap();
  await sheet(page).waitFor();
};
async function noOverflow(page){
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth-innerWidth),0);
  assert.ok(await page.locator('.phone-body').evaluate(node=>node.scrollWidth<=node.clientWidth+1));
}
async function position(page,target){
  const box=await target.boundingBox(), dock=await page.locator('.phone-dock').boundingBox();
  assert.ok(box.y+box.height<=dock.y+1,JSON.stringify({box,dock}));
}
async function swipe(page,x,y,dx,dy){
  const context=page.context();
  if(context.browser().browserType().name()==='chromium'){
    const cdp=await context.newCDPSession(page);
    await cdp.send('Input.dispatchTouchEvent',{type:'touchStart',touchPoints:[{x,y}]});
    for(let i=1;i<=8;i++)await cdp.send('Input.dispatchTouchEvent',{type:'touchMove',touchPoints:[{x:x+dx*i/8,y:y+dy*i/8}]});
    await cdp.send('Input.dispatchTouchEvent',{type:'touchEnd',touchPoints:[]});
    await cdp.detach();
  }else{
    await page.evaluate(({x,y,dx,dy})=>{
      const target=document.elementFromPoint(x,y);
      const dispatch=(type,properties)=>{
        const event=new Event(type,{bubbles:true});
        Object.assign(event,properties);
        target.dispatchEvent(event);
      };
      dispatch('touchstart',{touches:[{clientX:x,clientY:y}]});
      dispatch('touchend',{changedTouches:[{clientX:x+dx,clientY:y+dy}]});
    },{x,y,dx,dy});
  }
}
async function shot(page,name){
  if(!process.env.BT_OUT)return;
  await page.evaluate(async()=>{document.activeElement?.blur();await document.fonts.ready;});
  await page.screenshot({path:path.join(process.env.BT_OUT,name+'.png'),animations:'disabled'});
}

for(const [engine,type]of [['chromium',chromium],['webkit',webkit]]){
  test(engine+' iPhone touch matrix',async t=>{
    const browser=await type.launch(engine==='chromium'?{executablePath:process.env.M02_CHROMIUM}:undefined);
    t.after(()=>browser.close());
    for(const size of sizes)for(const theme of ['dark','light']){
      await t.test(size.join('×')+' '+theme,async t=>{
        const {page,errors,context}=await open(t,browser,{size,theme,slots:3,groups:8,phoneFixture:true,trafficMatrix:true});
        await latency(page,0).waitFor();
        assert.equal(await page.locator('.phone-device-row').count(),28);
        assert.deepEqual(await page.locator('.phone-top button:visible').evaluateAll(nodes=>nodes.map(e=>e.getAttribute('aria-label'))),['切换时钟城市']);
        assert.equal(await page.locator('.phone-filter').evaluate(e=>e.getBoundingClientRect().height),44);
        await noOverflow(page);
        if(engine==='chromium')await shot(page,'iphone-'+size.join('x')+'-'+theme+'-devices');
        await page.locator('.phone-chips').getByRole('button',{name:'分组 1',exact:true}).tap();
        await page.waitForFunction(()=>document.querySelectorAll('.phone-device-row').length===4);
        await page.locator('.phone-chips').getByRole('button',{name:'分组 1',exact:true}).tap();
        await page.waitForFunction(()=>document.querySelectorAll('.phone-device-row').length===28);
        const attention=page.locator('.phone-chips [data-quick=health]');
        await attention.tap();
        await page.waitForFunction(()=>document.querySelectorAll('.phone-device-row').length<28);
        assert.equal(await page.locator('.phone-chips [aria-pressed=true]').count(),1);
        await attention.tap();
        await page.waitForFunction(()=>document.querySelectorAll('.phone-device-row').length===28);
        await filter(page);
        assert.match(await sheet(page).locator('.phone-sheet-foot').textContent(),/清除搜索显示 28 台/);
        if(engine==='chromium'&&size[1]===664)await shot(page,'iphone-'+size.join('x')+'-'+theme+'-filter');
        await sheet(page).getByRole('button',{name:'负载',exact:true}).tap();
        await close(page);
        await row(page,0).locator('.phone-ring').first().waitFor();
        await filter(page);
        await sheet(page).locator('.phone-filter-group').filter({hasText:'一览右边显示'}).getByRole('button',{name:'延迟',exact:true}).tap();
        await close(page);
        await latency(page,0).waitFor();
        assert.match(await latency(page,0).locator('.phone-slot-value').first().textContent(),/22%/);
        assert.equal(await latency(page,0).locator('.touch-quality-cells i').count(),16);
        assert.match(await latency(page,0).locator('.phone-slot-value').last().textContent(),/—/);
        assert.equal(await latency(page,1).count(),0);
        await latency(page,0).tap();
        assert.equal(new URL(page.url()).hash,'');
        assert.equal(await latency(page,0).getAttribute('aria-pressed'),'true');
        await latency(page,0).tap();
        assert.equal(await latency(page,0).getAttribute('aria-pressed'),'false');
        await filter(page);
        await sheet(page).getByRole('button',{name:'搜索',exact:true}).tap();
        await sheet(page).getByRole('searchbox').fill('西雅图');
        assert.equal(await page.locator('.phone-dock').isVisible(),false);
        await sheet(page).locator('.phone-search-results button').first().tap();
        await hash(page,'#device/'+ID(0));
        await page.locator('.phone-detail-tools [role=tab]').last().waitFor();
        assert.equal(await page.locator('.phone-top button:visible').count(),0);
        assert.equal(await page.locator('.phone-detail-tools [role=tab]').count(),6);
        if(engine==='chromium'&&size[1]===844)await shot(page,'iphone-'+size.join('x')+'-'+theme+'-detail');
        await select(page,'网络');
        await hash(page,'#network/'+ID(0));
        const upload=page.locator('.net-chart-traffic'), plot=page.locator('.net-chart-main');
        await upload.locator('svg').waitFor();
        await position(page,plot);
        await position(page,page.locator('.net-chart-loss'));
        await position(page,upload);
        await page.locator('#phone-net-tools').getByRole('button',{name:'IPv4 · TCP'}).tap();
        await sheet(page).getByRole('button',{name:'网速',exact:true}).tap();
        await close(page);
        await page.waitForFunction(()=>document.querySelector('.net-traffic-title')?.textContent.includes('网速'));
        await noOverflow(page);
        if(engine==='chromium')await shot(page,'iphone-'+size.join('x')+'-'+theme+'-network');
        await select(page,'换一台');
        await sheet(page).getByRole('button',{name:/Synthetic/}).first().tap();
        await page.waitForURL(url=>url.hash.startsWith('#network/')&&url.hash!=='#network/'+ID(0));
        const url=page.url();
        await page.reload();
        await section(page,'network');
        assert.equal(page.url(),url);
        await select(page,'全部');
        await hash(page,'#network');
        await page.locator('.phone-net-card').first().waitFor();
        await noOverflow(page);
        await page.locator('.phone-net-card[data-net-agent="'+ID(0)+'"]').tap();
        await hash(page,'#network/'+ID(0));
        await plot.locator('svg').waitFor();
        await touchSwipe(context,page,plot);
        const cursor=page.locator('.tablet-net-timestamp');
        await cursor.waitFor();
        const reading=await cursor.textContent();
        await page.waitForTimeout(150);
        assert.equal(await cursor.textContent(),reading);
        assert.equal(new URL(page.url()).hash,'#network/'+ID(0));
        assert.deepEqual(errors,[]);
      });
    }

    await t.test('eight targets, history and live updates',async t=>{
      const {page,f,errors,fixture}=await open(t,browser,{size:[390,664],slots:8,phoneFixture:true,trafficMatrix:true,groups:8});
      await latency(page,0).waitFor();
      await latency(page,0).tap();
      for(const i of [0,2,0,2,0,2]){
        const agent=fixture.items[i];
        f.publish('agent',{agent_id:agent.agent_id,resources:{...agent.resources,cpu_percent:10+i}});
      }
      await page.waitForFunction(()=>document.querySelector('.phone-latency[aria-pressed=true]'));
      await latency(page,2).tap();
      assert.equal(await latency(page,0).getAttribute('aria-pressed'),'false');
      await page.waitForFunction(()=>!document.querySelector('.phone-latency[aria-pressed=true]'),null,{timeout:4500});
      await filter(page);
      await page.goBack();
      await sheet(page).waitFor({state:'hidden'});
      await row(page,0).locator('.phone-device-open').tap();
      await hash(page,'#device/'+ID(0));
      await swipe(page,190,370,12,-100);
      assert.equal(new URL(page.url()).hash,'#device/'+ID(0));
      await swipe(page,260,87,-150,5);
      await page.waitForURL(url=>url.hash.startsWith('#device/')&&url.hash!=='#device/'+ID(0));
      await page.locator('.phone-identity .phone-name').filter({hasText:'Synthetic'}).waitFor();
      await swipe(page,130,87,150,5);
      await hash(page,'#device/'+ID(0));
      await page.waitForTimeout(550);
      await select(page,'网络');
      await hash(page,'#network/'+ID(0));
      await page.locator('.phone-net-many').waitFor();
      assert.equal(await page.locator('.tablet-net-legend button').count(),8);
      await noOverflow(page);
      await swipe(page,12,100,120,4);
      await hash(page,'#device/'+ID(0));
      await page.waitForTimeout(550);
      await select(page,'出站');
      await page.locator('.phone-exits').waitFor();
      assert.match(await page.locator('.phone-exits').textContent(),/全部出口/);
      assert.equal(await page.evaluate(()=>performance.getEntriesByType('resource').some(r=>r.name.includes('outbound-canvas'))),false);
      await select(page,'全部');
      await hash(page,'#outbounds');
      for(const outcome of ['failure','unknown','success']){
        fixture.switchState=outcome;
        await page.locator('[data-m-ob-group]').first().tap();
        const picker=sheet(page).locator('#m-sheet-ob');
        await picker.getByRole('radio',{name:/备用出口/}).tap();
        await picker.locator('[data-m-ob-switch]').tap();
        if(outcome==='success')await picker.waitFor({state:'hidden'});
        else{
          await picker.locator('.m-ob-msg:visible').first().waitFor();
          await page.goBack();
          await picker.waitFor({state:'hidden'});
        }
      }
      await select(page,'设置');
      const systemUpdates=page.locator('.phone-settings-card').filter({hasText:'系统更新'});
      await systemUpdates.getByText('1 台可更新',{exact:true}).waitFor();
      await page.locator('[data-m-settings=backup]').tap();
      await hash(page,'#backup');
      await select(page,'返回');
      await hash(page,'#settings');
      assert.deepEqual(errors,[]);
    });
    await t.test('empty dashboard without groups',async t=>{
      const {page,errors}=await open(t,browser,{size:[360,640],n:0,phoneFixture:true});
      assert.match(await page.locator('.phone-empty').textContent(),/还没有设备/);
      assert.equal(await page.locator('.phone-chips').getByText('未分组').count(),0);
      await noOverflow(page);
      assert.deepEqual(errors,[]);
    });
    await t.test('iPad mini cards share the probe data and can show load',async t=>{
      const {page,errors}=await open(t,browser,{size:[834,1075],phoneFixture:true,slots:4});
      await page.locator('.tablet-controls [data-card-mode=mini]').tap();
      await page.locator('.tablet-mini-quality .touch-quality-cells').first().waitFor();
      assert.match(await page.locator('.tablet-mini-quality').first().textContent(),/地区/);
      await page.locator('.tablet-controls').getByText('筛选',{exact:true}).tap();
      await page.locator('.tablet-popover[open]').getByText('负载',{exact:true}).tap();
      await page.locator('.tablet-popover[open]').getByText('完成',{exact:true}).tap();
      await page.locator('.tablet-mini-meters').first().waitFor();
      assert.deepEqual(errors,[]);
    });
  });
}

test('desktop and iPad match 61c0a6311 outside the two requested iPad changes',{skip:!baseline},async t=>{
  const browser=await chromium.launch({executablePath:process.env.M02_CHROMIUM,
    args:['--disable-lcd-text','--disable-gpu','--force-color-profile=srgb','--disable-partial-raster','--disable-font-subpixel-positioning','--disable-skia-runtime-opts']});
  t.after(()=>browser.close());
  const candidate=path.resolve(__dirname,'../web/static');
  const common=[
    ['network','.net-chart-main svg','#network/'+ID(2)],
    ['outbound-device','#outbound-canvas-page .ob-stage','#outbounds/'+ID(2)],
    ...['appearance','backup','ha','clock','sessions','password','targets','regions','update','about'].map(key=>[key,'#'+key,'#'+key]),
  ];
  const views={
    desktop:[['cards','.agent-card',''],['compact','.compact-card',''],['list','#agent-list',''],
      ['network-list','.net-fleet','#network'],['outbound-list','.ob-overview','#outbounds'],...common],
    ipad:[['compact','.tablet-cards .tablet-card',''],['full','.agent-card',''],
      ['network-list','.tablet-net-fleet','#network'],['outbound-list','#m-outbounds-page .m-box','#outbounds'],
      ['details','#device-details[open] .details-overview','#device/'+ID(2)],...common],
  };
  for(const platform of ['desktop','ipad'])for(const [view,selector,route]of views[platform]){
    if(process.env.V230_IPHONE_PIXELS_VIEW&&process.env.V230_IPHONE_PIXELS_VIEW!==view)continue;
    await t.test(platform+' '+view,async t=>{
      const hasTouch=platform==='ipad', size=hasTouch?[1194,715]:[1440,900];
      const preferences={viewMode:['compact','list'].includes(view)?view:'cards',viewModeSet:true};
      const op=await open(t,browser,{size,hasTouch,baseAssets:baseline,trafficMatrix:true,n:4,preferences});
      const {page,errors,idle}=op;
      async function capture(root,index){
        op.setAssets(root);
        await page.goto(op.f.base+'?capture='+index+route,{waitUntil:'domcontentloaded'});
        await page.waitForFunction(()=>typeof dashboardData!=='undefined'&&dashboardData.ready()&&!renderFrame);
        if(hasTouch&&view==='full')await page.locator('.tablet-controls [data-card-mode=cards]').tap();
        if(hasTouch&&view==='compact')await page.locator('.tablet-controls [data-card-mode=compact]').tap();
        await page.locator(selector).first().waitFor({state:'visible'});
        await idle();
        await page.mouse.move(0,0);
        await page.evaluate(async()=>{
          document.activeElement?.blur();await document.fonts.ready;
          await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
        });
        return (await page.screenshot({animations:'disabled',scale:'css'})).toString('base64');
      }
      const before=[],after=[];
      let delta=Infinity;
      for(let attempt=0;attempt<3&&delta;attempt++){
        before.push(await capture(baseline,'base'+attempt));
        after.push(await capture(candidate,'current'+attempt));
        delta=await page.evaluate(async ({before,after})=>{
          const canvas=document.createElement('canvas'), ctx=canvas.getContext('2d',{willReadFrequently:true});
          async function decode(value){
            const bitmap=await createImageBitmap(await (await fetch('data:image/png;base64,'+value)).blob());
            canvas.width=bitmap.width;canvas.height=bitmap.height;ctx.drawImage(bitmap,0,0);
            return new Uint32Array(ctx.getImageData(0,0,bitmap.width,bitmap.height).data.buffer);
          }
          const old=await Promise.all(before.map(decode)), current=await Promise.all(after.map(decode));
          let best=Infinity;
          for(const a of old)for(const b of current){
            let count=0;
            for(let i=0;i<a.length;i++)if(a[i]!==b[i])count++;
            best=Math.min(best,count);
          }
          return best;
        },{before,after});
      }
      assert.deepEqual(errors,[]);
      assert.equal(delta,0);
    });
  }
});
