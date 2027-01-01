// Loopback-only synthetic UI fixture. Every credential below is a test sentinel.
const {start,ID}=require('./v110-dashboard-fixture.cjs');
const {chromium}=require(process.env.M02_PLAYWRIGHT||(()=>{throw Error('Set M02_PLAYWRIGHT to the required local dependency or artifact path');})());
const launch=()=>chromium.launch({headless:true,ignoreDefaultArgs:['--hide-scrollbars'],executablePath:process.env.M02_CHROMIUM||(()=>{throw Error('Set M02_CHROMIUM to the required local dependency or artifact path');})()});
async function open(browser,{width=1920,height=1080,theme='light',n=28,preferences=null,deviceScaleFactor=1,hasTouch=false,handle=null,_navigationAttempts=0}={}){
 let settingsState;const f=await start({n,handle:async({req,res,url,body,json,fail})=>{if(handle&&await handle({req,res,url,body,json,fail}))return true;if(url.pathname!=='/api/v1/web/settings/update-check')return false;settingsState.writes.push({headers:req.headers,body});if(settingsState.failSettings||req.headers['x-csrf-token']!=='synthetic-csrf'||req.headers['sec-fetch-site']!=='same-origin'||req.headers.origin!==f.base)fail('forbidden',403);else{settingsState.update={...settingsState.update,enabled:body.enabled,newer:body.enabled};json(settingsState.update);}return true;}}),context=await browser.newContext({viewport:{width,height},deviceScaleFactor,hasTouch,locale:'zh-CN',permissions:['clipboard-read','clipboard-write']}),page=await context.newPage(),errors=[];
 const state={update:{enabled:true,newer:true,latest:'v1.1.1',checked_at:1},failSettings:false,enrollments:0,revokes:0,writes:[],token:'S'.repeat(43),manual:'synthetic-manual-credential'};
 settingsState=state;page.setDefaultTimeout(180000);page.on('pageerror',e=>errors.push(e.message));
 await page.addInitScript(({theme,preferences})=>{localStorage.setItem('404-probe.theme.v1',theme);if(preferences&&!localStorage.getItem('404-probe.dashboard.v1'))localStorage.setItem('404-probe.dashboard.v1',JSON.stringify({version:1,...preferences}));},{theme,preferences});
 await context.route('**/*',async r=>{
  const u=new URL(r.request().url()),method=r.request().method();if(u.origin!==f.base)return r.abort();
  if(u.pathname==='/api/v1/web/version')return r.fulfill({json:{version:'v1.0.10',commit:'1'.repeat(40),schema_version:38,upgrade_eligible:true,one_click_install:true,update:state.update}});
  if(u.pathname==='/api/v1/web/agent-enrollments'){
   state.enrollments++;state.name=r.request().postDataJSON().name;
   state.command=`curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.0.10/install.sh | PROBE_404_ROLE=agent PROBE_404_SERVER='${f.base}' PROBE_404_ENROLL_TOKEN='${state.token}' PROBE_404_AGENT_NAME='${state.name}' bash`;
   return r.fulfill({json:{enrollment_id:'e'.repeat(32),command:state.command,expires_at:(await page.evaluate(()=>Date.now()))+30*60000}});
  }
  if(u.pathname.endsWith('/revoke')){state.revokes++;return r.fulfill({json:{revoked:true}});}
  if(u.pathname==='/api/v1/web/agents'&&method==='POST')return r.fulfill({json:{agent_id:ID(999),enrollment_value:state.manual,install_available:true,install_command:`curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.0.10/install.sh | bash`}});
  return r.continue();
 });
 try{
  await page.goto(f.base,{waitUntil:'domcontentloaded'});await page.waitForFunction(n=>typeof dashboardData!=='undefined'&&dashboardData.ready()&&agents.size===n&&!renderFrame&&document.querySelector('#dashboard-devices-count').textContent.includes(String(n)),n,{timeout:240000});
  await page.waitForFunction(()=>!document.querySelector('#add-agent').disabled);
 }catch(error){
  await context.close();f.close();
  // OS-assigned port 0 can land on a browser-blocked port (observed: 6697).
  // Rebind only for that transport setup failure; never retry app assertions.
  if(error.message.includes('ERR_UNSAFE_PORT')&&_navigationAttempts<4){console.log('FIXTURE_UNSAFE_PORT_RETRY '+f.base);return open(browser,{width,height,theme,n,preferences,deviceScaleFactor,hasTouch,handle,_navigationAttempts:_navigationAttempts+1});}
  throw error;
 }
 return {page,context,f,state,errors,async close(){await context.close();f.close();}};
}
module.exports={launch,open,ID};
