const {test,before,after}=require('node:test'),assert=require('node:assert/strict');
const {chromium}=require(process.env.M02_PLAYWRIGHT||(()=>{throw Error('Set M02_PLAYWRIGHT to the required local dependency or artifact path');})());
const {open,scene}=require('./lib/v11-theme-fixture.cjs');
let browser;
before(async()=>{browser=await chromium.launch({headless:true,executablePath:process.env.M02_CHROMIUM||(()=>{throw Error('Set M02_CHROMIUM to the required local dependency or artifact path');})()});});
after(async()=>browser?.close());
async function ui(run,options){const f=await open(browser,{...(process.env.V111_THEME_SOURCE?{source:process.env.V111_THEME_SOURCE}:{}),...options});try{await run(f);assert.deepEqual(f.errors,[]);}finally{await f.close();}}
const theme=p=>p.evaluate(()=>({mode:ProbeTheme.preference(),resolved:document.documentElement.dataset.theme}));
const waitTheme=(p,value)=>p.waitForFunction(v=>document.documentElement.dataset.theme===v,value);
test('three modes cycle with current labels and persist through navigation/reload',()=>ui(async({page:p})=>{
 await scene(p,'Jobs');const button=p.locator('[data-theme-toggle]');
 for(const [mode,resolved,label,icon] of [
  ['light','light','当前：浅色','☀'],
  ['dark','dark','当前：深色','☾'],
  ['system','light','当前：跟随系统','◐'],
  ['light','light','当前：浅色','☀'],
 ]){
  assert.deepEqual(await theme(p),{mode,resolved});assert.equal(await button.getAttribute('aria-label'),label);assert.equal(await button.getAttribute('title'),label);assert.equal(await button.textContent(),icon);await button.click();
 }
 await p.goto(new URL('/',p.url()).href);await p.evaluate(()=>ProbeTheme.set('dark'));await p.reload();await waitTheme(p,'dark');assert.equal(await p.evaluate(()=>localStorage.getItem('404-probe.theme.v1')),'dark');
 await p.locator('#dashboard-settings > summary').click();await p.locator('[data-settings=appearance]').click();
 await p.locator('#appearance').waitFor();
 assert.equal(await p.locator('[data-appearance-mode=dark]').getAttribute('aria-pressed'),'true');
 for(const path of ['/history.html?id='+'1'.padStart(32,'0'),'/jobs.html','/schedules.html']){await p.goto(new URL(path,p.url()).href);assert.equal(await p.locator('[data-theme-toggle]').count(),1);assert.deepEqual(await theme(p),{mode:'dark',resolved:'dark'});assert.equal(await p.locator('[data-theme-toggle]').getAttribute('title'),'当前：深色');assert.equal(await p.evaluate(()=>[...document.styleSheets].filter(s=>s.href?.endsWith('/style.css')).some(s=>[...s.cssRules].some(r=>r.cssText.startsWith('@view-transition')))),false);}
}));
test('absent and system preferences follow OS live; explicit preferences survive either OS appearance',async()=>{
 for(const os of ['light','dark'])for(const saved of [null,'system','light','dark']){
  const expectedMode=saved==='light'||saved==='dark'?saved:'system';
  const expectedResolved=saved==='light'||saved==='dark'?saved:os;
  const flippedOS=os==='dark'?'light':'dark';
  await ui(async({page:p})=>{
   assert.deepEqual(await theme(p),{mode:expectedMode,resolved:expectedResolved});
   const boot=await p.evaluate(()=>__migrationBoot);assert.equal(boot.ready,'loading');assert.equal(boot.theme,expectedResolved);assert.equal(boot.scheme,expectedResolved);assert.equal(boot.background,'');assert(await p.evaluate(()=>__appearanceListeners>=1));
   await p.emulateMedia({colorScheme:flippedOS});
   const afterFlip=expectedMode==='system'?flippedOS:expectedResolved;
   await waitTheme(p,afterFlip);
   assert.deepEqual(await theme(p),{mode:expectedMode,resolved:afterFlip});
   await p.reload();await waitTheme(p,afterFlip);assert.deepEqual(await theme(p),{mode:expectedMode,resolved:afterFlip});
  },{theme:saved,colorScheme:os,prepare:async p=>p.addInitScript(()=>{
   window.__appearanceListeners=0;const match=window.matchMedia.bind(window);window.matchMedia=query=>{const media=match(query);if(query.includes('prefers-color-scheme')){const add=media.addEventListener.bind(media);media.addEventListener=(...args)=>{__appearanceListeners++;return add(...args);};}return media;};
   const observer=new MutationObserver(()=>{if(document.documentElement?.dataset.theme&&!window.__migrationBoot){__migrationBoot={ready:document.readyState,theme:document.documentElement.dataset.theme,saved:localStorage.getItem('404-probe.theme.v1'),scheme:document.documentElement.style.colorScheme,background:document.documentElement.style.backgroundColor};observer.disconnect();}});observer.observe(document,{subtree:true,attributes:true,attributeFilter:['data-theme']});
  })});
 }
});
test('same-origin tabs synchronize themes and storage removal falls back to system preference',()=>ui(async({page:p,context,f})=>{
 const other=await context.newPage();try{await other.goto(f.base);await other.waitForFunction(()=>typeof ProbeTheme!=='undefined');await other.locator('#dashboard-settings > summary').click();await other.locator('[data-settings=appearance]').click();await p.evaluate(()=>ProbeTheme.set('dark'));await waitTheme(other,'dark');assert.equal(await other.locator('[data-appearance-mode=dark]').getAttribute('aria-pressed'),'true');await other.evaluate(()=>ProbeTheme.set('light'));await waitTheme(p,'light');await p.evaluate(()=>localStorage.removeItem('404-probe.theme.v1'));await other.waitForFunction(()=>ProbeTheme.preference()==='system'&&ProbeTheme.get()==='light');await waitTheme(p,'light');}finally{await other.close();}
}));
// Detects explicit white/near-white backgrounds, but cannot detect removal of the
// theme.js inline dark canvas write when the early sample is transparent. True
// first-frame flashes still require compare-v11-theme-pixels.cjs pixel comparison.
test('saved dark resolves while document is loading and the first styled frame is dark on a light OS',()=>ui(async({page:p})=>{
 const first=await p.evaluate(()=>({boot:window.__themeBoot,frame:window.__themeFrame,earliest:window.__themeEarliest,preStyle:window.__themePreStyle||[],oldBodyFrame:window.__themeOldBodyFrame}));
 const nearWhite=color=>{const v=String(color).match(/[\d.]+/g)?.map(Number);return v&&v.length>=3&&(v.length<4||v[3]>0)&&v.slice(0,3).every(n=>n>=235);};
 assert(first.earliest,'earliest actual animation frame sampled');
 for(const sample of [first.earliest,...first.preStyle])for(const key of ['html','body'])assert(!nearWhite(sample[key]),`white or near-white ${key} in earliest/pre-style frame: ${JSON.stringify(sample)}`);
 console.log('THEME_FRAME_EVIDENCE '+JSON.stringify({earliest:first.earliest,preStyleFrames:first.preStyle.length,oldBodyFrame:first.oldBodyFrame,styled:first.frame}));
 assert.equal(first.boot.theme,'dark');assert.equal(first.boot.ready,'loading');assert.equal(first.boot.meta,'dark');assert.equal(first.boot.scheme,'dark');assert.equal(first.frame,'rgb(14, 16, 18)');
 assert.equal(await p.evaluate(()=>getComputedStyle(document.documentElement).colorScheme),'dark');
 await scene(p,'Login');assert.equal(await p.locator('[data-theme-toggle]').count(),0);assert.equal(await p.evaluate(()=>document.documentElement.dataset.theme),'dark');
 assert.equal(await p.evaluate(()=>getComputedStyle(document.body).backgroundColor),'rgb(14, 16, 18)');assert.equal(await p.evaluate(()=>[...document.styleSheets].filter(s=>s.href?.endsWith('/style.css')).some(s=>[...s.cssRules].some(r=>r.cssText.startsWith('@view-transition')))),false);
},{theme:'dark',prepare:async p=>p.addInitScript(()=>{
 const observer=new MutationObserver(()=>{if(document.documentElement?.dataset.theme&&!window.__themeBoot){window.__themeBoot={theme:document.documentElement.dataset.theme,ready:document.readyState,meta:document.querySelector('meta[name="color-scheme"]')?.content,scheme:document.documentElement.style.colorScheme};observer.disconnect();}});observer.observe(document,{subtree:true,attributes:true,attributeFilter:['data-theme']});
 const frame=()=>{
  const html=document.documentElement,body=document.body;
  if(html){
   const sheet=[...document.styleSheets].find(s=>s.href?.endsWith('/style.css'));
   let styled=false;try{styled=!!sheet?.cssRules?.length;}catch{}
   const sample={html:getComputedStyle(html).backgroundColor,body:body?getComputedStyle(body).backgroundColor:'rgba(0, 0, 0, 0)',styled};
   if(!window.__themeEarliest)window.__themeEarliest=sample;
   if(!styled)(window.__themePreStyle||(window.__themePreStyle=[])).push(sample);
   if(body&&!window.__themeOldBodyFrame)window.__themeOldBodyFrame=sample;
   if(body&&styled){window.__themeFrame=sample.body;return;}
  }
  requestAnimationFrame(frame);
 };requestAnimationFrame(frame);
})}));
test('resource uPlots redraw using the new palette without refetching history or losing the active tab',()=>ui(async({page:p})=>{
 await scene(p,'Details-resources');const canvas=p.locator('.resource-canvas canvas').first();const before=await canvas.evaluate(n=>n.toDataURL());
 let reads=0;p.on('request',r=>{if(r.url().includes('/resources/history'))reads++;});await p.evaluate(()=>ProbeTheme.set('dark'));await waitTheme(p,'dark');
 assert.notEqual(await p.locator('.resource-canvas canvas').first().evaluate(n=>n.toDataURL()),before);assert.equal(reads,0);assert.equal(await p.evaluate(()=>deviceDetails.snapshot().tab),'resources');
}));
test('latency SVG, legend and traffic SVG recolor immediately from the same event',()=>ui(async({page:p})=>{
 await scene(p,'Home-B');await p.waitForSelector('.lm-plot svg [data-grid]',{state:'attached'});
 const before=await p.locator('.lm-plot svg [data-grid]').first().getAttribute('stroke');
 const dot=await p.locator('.lm-dot').first().evaluate(n=>getComputedStyle(n).backgroundColor);
 await p.evaluate(()=>ProbeTheme.set('dark'));
 assert.notEqual(await p.locator('.lm-plot svg [data-grid]').first().getAttribute('stroke'),before);
 assert.notEqual(await p.locator('.lm-dot').first().evaluate(n=>getComputedStyle(n).backgroundColor),dot);
 assert.equal(await p.locator('.tc7-rx').first().evaluate(n=>getComputedStyle(n).stroke),'rgb(85, 184, 157)');
}));
test('network history and legacy history canvas redraw on a live theme change',()=>ui(async({page:p})=>{
 await scene(p,'Quality-History');let before=await p.locator('#network-quality-history canvas').first().evaluate(n=>n.toDataURL());await p.evaluate(()=>ProbeTheme.set('dark'));
 assert.notEqual(await p.locator('#network-quality-history canvas').first().evaluate(n=>n.toDataURL()),before);
 await scene(p,'History');await p.waitForTimeout(100);before=await p.locator('#cpu').evaluate(n=>n.toDataURL());await p.evaluate(()=>ProbeTheme.set('light'));
 assert.notEqual(await p.locator('#cpu').evaluate(n=>n.toDataURL()),before);
}));
test('manual light overrides OS dark in quality settings, native controls and backdrop',()=>ui(async({page:p})=>{
 await p.emulateMedia({colorScheme:'dark'});await scene(p,'Quality-Settings');
 assert.equal(await p.locator('.nq-dialog').evaluate(n=>getComputedStyle(n).colorScheme),'light');
 assert.equal(await p.locator('.nq-dialog').evaluate(n=>getComputedStyle(n).backgroundColor),'rgb(255, 253, 250)');
 await p.evaluate(()=>ProbeTheme.set('dark'));assert.equal(await p.locator('.nq-dialog').evaluate(n=>getComputedStyle(n).colorScheme),'dark');
 assert.match(await p.locator('#network-quality-settings').evaluate(n=>getComputedStyle(n,'::backdrop').backgroundColor),/^rgba\(0, 0, 0,/);
}));
