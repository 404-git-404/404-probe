/* A previous display is read-only until the server supplies the current dashboard. */
(function(root){
  'use strict';
  const doc=root.document;
  const database=root.DashboardSnapshotDB;
  const worker=location.protocol==='https:'?navigator.serviceWorker:null;
  if(!worker||!database)return;

  const dashboardPath='/api/v1/web/';
  const sensitive=/^(?:password|.*_password|csrf(?:_token)?|cookies?|.*_token|authorization|credential|secret|private_key)$/i;
  const ipv4=/\b(?:\d{1,3}\.){3}\d{1,3}\b/g;
  const ipV6Candidate=/[a-f0-9:.]*:[a-f0-9:.]*:[a-f0-9:.]*/gi;
  function safeString(value){
    return value.replace(ipV6Candidate,part=>{
      try {
        const host=new URL('http://['+part+']').hostname.slice(1,-1);
        return host.split(':').slice(0,2).map(field=>field||'0').join(':')+':…';
      }catch{return part;}
    }).replace(ipv4,part=>{
      const fields=part.split('.');
      return fields.every(field=>Number(field)<=255)?fields.slice(0,2).join('.')+'.*.*':part;
    });
  }
  function privateCopy(value){
    return JSON.parse(JSON.stringify(value,(key,item)=>{
      if(sensitive.test(key))return undefined;
      if(typeof item==='string')return safeString(item);
      return item;
    }));
  }

  let blocked=false,interacted=false,expiresAt=0,sessionReadAt=0,sessionAttemptAt=0,lastWrite=0,disabled=false;
  let dashboard,scores,clock=[],version='',snapshotTime=0,noticeTimer,noticeReset,saveTimer,registration,fleet;
  let resolveFresh;
  const fresh=new Promise(resolve=>{resolveFresh=resolve;});
  let freshDashboard=false;
  const nativeFetch=root.fetch.bind(root);
  const shell=doc.querySelector('meta[name="dashboard-shell"]')?.content;
  const currentURL=new URL(location.href);
  if(currentURL.searchParams.has('_panel_shell')){
    currentURL.searchParams.delete('_panel_shell');
    history.replaceState(history.state,'',currentURL.href);
  }
  const storageTime=database.readForDashboard().catch(()=>null);
  const get=(id)=>doc.getElementById(id);
  const browserVersionKey='dashboard-shell-swap';
  let swapped=false;
  try{
    swapped=sessionStorage.getItem(browserVersionKey)==='pending';
    sessionStorage.removeItem(browserVersionKey);
  }catch{swapped=true;}

  function status(text){
    const node=get('snapshot-stream');
    if(node){node.textContent=text;node.hidden=!text;}
  }
  // Numbers under two minutes old are shown without a word; older ones say their age, which keeps counting.
  function notice(){
    clearTimeout(noticeTimer);
    if(!snapshotTime)return;
    const old=Date.now()-snapshotTime;
    status(old>120000?'数据是 '+Math.floor(old/60000)+' 分钟前的':'');
    noticeTimer=setTimeout(notice,old>120000?60000-old%60000:120001-Math.max(0,old));
  }
  // The network numbers of all devices travel in the same record, with the same expiry and the same clearing.
  async function restoreFleet(){
    const basis=await storageTime;
    if(blocked||database.pendingSessionClear()||!basis?.expiresAt||basis.expiresAt<=Date.now())return null;
    return basis.data?.fleet||null;
  }
  function onFresh(){
    revealShell();
    freshDashboard=true;
    snapshotTime=0;
    clearTimeout(noticeTimer);clearTimeout(noticeReset);
    const stream=get('stream');
    stream?.removeAttribute('data-snapshot');
    status('');
    resolveFresh(true);
  }
  async function restore(){
    if(!worker.controller||database.pendingSessionClear())return null;
    const pending=new Promise(resolve=>setTimeout(resolve,200));
    const basis=await Promise.race([storageTime,pending]);
    if(basis?.expiresAt&&basis.expiresAt<=Date.now()){
      void database.clear({expiredOnly:true}).catch(()=>{});
      return null;
    }
    const data=basis?.data;
    if(blocked||freshDashboard||database.pendingSessionClear()||!basis?.expiresAt||!data?.dashboard||!Number.isFinite(data.savedAt))return null;
    return data;
  }
  function show(data){
    revealShell();
    snapshotTime=data.savedAt;
    const stream=get('stream');
    stream?.setAttribute('data-snapshot','');
    noticeTimer=setTimeout(notice,2000);
  }
  function revealShell(){doc.documentElement.removeAttribute('data-snapshot-shell');}
  function onSession(session){
    const deadline=Number(session?.expires_at);
    if(!(deadline>0))return;
    expiresAt=deadline;
    sessionReadAt=Date.now();
    sessionAttemptAt=sessionReadAt;
    if(dashboard&&!saveTimer&&!lastWrite)scheduleSave();
  }
  function receive(data,full){
    if(full){dashboard=data;onFresh();}
    else if(dashboard){
      const rows=new Map(dashboard.items.map(row=>[row.agent_id,row]));
      for(const row of data.items)rows.set(row.agent_id,row);
      dashboard={...dashboard,...data,partial:false,items:[...rows.values()]};
    }
    scheduleSave();
  }
  // Until the network numbers have been stored once, do not sit out the half-minute between writes.
  let storedNumbers=false;
  function scheduleSave(){
    if(!dashboard||blocked||disabled||saveTimer||!sessionReadAt)return;
    const wait=lastWrite+30000-Date.now();
    saveTimer=setTimeout(()=>{saveTimer=undefined;void save();},Math.max(0,storedNumbers||!fleet?wait:Math.min(wait,2000)));
  }
  async function save(leaving=false){
    if(!dashboard||blocked||disabled)return;
    lastWrite=Date.now();
    try{
      const basis=await storageTime;
      if(!basis||blocked)return;
      if(!leaving&&lastWrite-sessionAttemptAt>=300000){
        sessionAttemptAt=lastWrite;
        const response=await fetch(dashboardPath+'session',{cache:'no-store'});
        if(!response.ok)return;
        onSession(await response.json());
      }
      if(blocked||expiresAt<=Date.now())return;
      const numbers=fleet?.()||undefined;
      await database.write(basis.epoch,expiresAt,privateCopy({dashboard,scores,clock,version,fleet:numbers,savedAt:Date.now()}));
      if(Object.values(numbers?.cards||{}).some(card=>Object.keys(card.families).length))storedNumbers=true;
    }catch{disabled=true;}
  }
  function clear(){
    blocked=true;
    dashboard=null;scores=null;clock=[];
    clearTimeout(saveTimer);
    return database.clear();
  }
  function leaveForLogin(url='/login'){
    void database.clearSession().then(()=>location.assign(url));
  }
  function waitFresh(){
    if(!snapshotTime)return Promise.resolve(!blocked||freshDashboard);
    return new Promise(resolve=>{
      const timer=setTimeout(()=>{
        status('还没连上，请稍后再试');
        clearTimeout(noticeReset);
        noticeReset=setTimeout(()=>{if(snapshotTime)notice();},2500);
        resolve(false);
      },5000);
      void fresh.then(ready=>{clearTimeout(timer);resolve(ready&&!blocked);});
    });
  }
  function guard(action){
    if(!snapshotTime)return action();
    return waitFresh().then(ready=>ready?action():undefined);
  }

  // The UI waits before opening a write flow. This also covers keyboard submits
  // and other callers that send a write without going through those controls.
  root.fetch=async function(input,options){
    const href=typeof input==='string'||input instanceof URL?input:input.url;
    const requestURL=new URL(href,location.href);
    const path=requestURL.pathname;
    if(requestURL.origin!==location.origin||!path.startsWith('/api/'))return nativeFetch(input,options);
    const method=(options?.method||input?.method||'GET').toUpperCase();
    if(snapshotTime&&method!=='GET'&&method!=='HEAD'){
      await waitFresh();
      throw new Error('还没连上，请稍后再试');
    }
    const response=await nativeFetch(input,options);
    if(response.status===401||(response.ok&&method==='POST'&&
      (path===dashboardPath+'settings/password'||path===dashboardPath+'backup/restore')))await database.clearSession();
    return response;
  };

  for(const event of ['pointerdown','keydown','wheel','input','click']){
    doc.addEventListener(event,e=>{if(e.isTrusted)interacted=true;},{capture:true,passive:true});
  }
  const writeControls=[
    '[aria-controls="selector-popover"]','[data-switch-exit]','#overview-upgrade-all',
    '.agent-name-edit','.agent-state-action','.upgrade-agent','.danger-action',
    '[data-focus-key="plan"]','[data-focus-key="renewal"]','[data-focus-key="remove"]',
    '[data-focus-key="state"]','[data-focus-key="traffic-reset"]',
    '#device-details button[type="submit"]','#device-details .details-action-row button',
    '#dashboard-main form button[type="submit"]',
  ].join(',');
  const waitingControls=new WeakSet();
  doc.addEventListener('click',event=>{
    const button=event.target.closest?.(writeControls);
    if(!snapshotTime||!button||button.closest('#logout,[data-dashboard-logout]'))return;
    event.preventDefault();
    event.stopImmediatePropagation();
    if(waitingControls.has(button))return;
    waitingControls.add(button);
    const route=location.href;
    void guard(()=>{
      if(button.isConnected&&location.href===route)button.click();
    }).finally(()=>waitingControls.delete(button));
  },true);
  worker.addEventListener('message',event=>{
    if(event.source!==worker.controller)return;
    const message=event.data;
    if(message?.type==='dashboard-login'){
      const login=new URL(message.url,location.origin);
      if(login.origin===location.origin&&login.pathname==='/login')leaveForLogin(login.pathname+login.search);
      return;
    }
    if(message?.type==='dashboard-picture'){
      const url=new URL(message.path,location.origin);
      if(url.origin!==location.origin)return;
      url.searchParams.set('panel',Date.now());
      if(url.pathname==='/skin.css'){
        const style=doc.querySelector('link[data-snapshot-skin],link[href="/skin.css"],link[href^="/skin.css?"]');
        if(style){
          const next=style.cloneNode();
          next.dataset.snapshotSkin='';
          next.addEventListener('load',()=>{
            style.remove();
            root.dispatchEvent(new CustomEvent('404-probe:skinchange',{detail:{href:next.href}}));
          },{once:true});
          next.addEventListener('error',()=>next.remove(),{once:true});
          next.href=url.href;
          style.after(next);
        }
      }else{
        for(const image of doc.images){
          if(image.src&&new URL(image.src).pathname===url.pathname)image.src=url.href;
        }
        for(const use of doc.querySelectorAll('svg use[href]')){
          const old=new URL(use.getAttribute('href'),location.href);
          if(old.origin!==location.origin||old.pathname!==url.pathname)continue;
          url.hash=old.hash;
          use.setAttribute('href',url.href);
        }
      }
      return;
    }
    if(message?.type!=='dashboard-shell'||message.version===shell||swapped||interacted||
       doc.querySelector('dialog[open]')||root.PanelAssets?.hasDraft())return;
    try{
      sessionStorage.setItem(browserVersionKey,'pending');
      swapped=true;
      location.reload();
    }catch{}
  });
  const hadController=Boolean(worker.controller);
  registration=worker.register('/sw.js',{updateViaCache:'none'}).then(async()=>{
    const ready=await worker.ready;
    (worker.controller||ready.active)?.postMessage({type:'dashboard-ready',version:shell,prime:!hadController});
    return ready;
  }).catch(()=>null);
  function preparePictures(){
    if(hadController)return;
    void registration.then(reg=>{
      const urls=Array.from(doc.images,image=>image.currentSrc||image.src);
      (worker.controller||reg?.active)?.postMessage({type:'dashboard-pictures',urls});
    });
  }
  function recoverShell(){
    if(!worker.controller)return false;
    const url=new URL(location.href);
    url.searchParams.set('_panel_shell','network');
    sessionStorage.setItem(browserVersionKey,'pending');
    swapped=true;
    location.replace(url.href);
    return true;
  }
  addEventListener('pagehide',()=>{clearTimeout(saveTimer);void save(true);});
  // A phone puts the page away without a pagehide and may end it there.
  doc.addEventListener('visibilitychange',()=>{
    if(doc.visibilityState!=='hidden')return;
    clearTimeout(saveTimer);saveTimer=undefined;
    void save(true);
  });
  root.DashboardSnapshot={restore,restoreFleet,setFleet:value=>{fleet=value;},changed:scheduleSave,show,receive,onSession,clear,guard,preparePictures,recoverShell,revealShell,swapped:()=>swapped,
    time:()=>snapshotTime||Date.now(),stale:()=>Boolean(snapshotTime),wantsFresh:()=>Boolean(worker.controller)&&!freshDashboard,
    setScores:value=>{scores=value;},setClock:value=>{clock=value;},setVersion:value=>{version=value;}};
})(globalThis);
