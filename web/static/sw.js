'use strict';
importScripts('/dashboard-snapshot-db.js');

const shellCache='404-probe-shell-v1';
const assetCache='404-probe-assets-v1';
const changingCache='404-probe-pictures-v1';
const homeURL=new URL('/',self.location.origin).href;
const assetsInHTML=/(?:src|href)="(\/assets\/[a-f0-9]{64}\/[^"\s]+\.(?:js|css))"/g;
const shellVersion=/<meta name="dashboard-shell" content="([a-f0-9]{64})">/;
let checking;

self.addEventListener('install',event=>event.waitUntil(self.skipWaiting()));
self.addEventListener('activate',event=>event.waitUntil(self.clients.claim()));

async function tellPages(message,except){
  const clients=await self.clients.matchAll({type:'window'});
  for(const client of clients)if(client.id!==except)client.postMessage(message);
}

function isHome(path){return path==='/'||path==='/index.html';}
function isPicture(path){
  return path==='/skin.css'||path==='/score-stamps.svg'||path==='/sky/day.webp'||path==='/sky/night.webp'||
    path==='/vendor/flag-font/TwemojiCountryFlags.woff2'||
    /^\/vendor\/(?:flag-icons|card-icons)\/[\w/-]+\.svg$/.test(path);
}
function good(response){return response.status===200&&!response.redirected;}
function assetURLs(html){return [...new Set(Array.from(html.matchAll(assetsInHTML),match=>match[1]))];}
function eagerAssets(html){return assetURLs(html.replace(/<template\b[^>]*>[\s\S]*?<\/template>/gi,''));}

async function keepShell(response){
  if(!good(response)||!/^text\/html(?:;|$)/i.test(response.headers.get('Content-Type')||''))return;
  const html=await response.clone().text();
  const version=shellVersion.exec(html)?.[1]||response.headers.get('ETag');
  const cache=await caches.open(shellCache);
  const previous=await cache.match(homeURL);
  if(previous&&previous.headers.get('X-Dashboard-Shell')===version)return;
  const eager=eagerAssets(html);
  if(!version||!eager.length)return;
  const files=await caches.open(assetCache);
  await Promise.all(eager.map(async path=>{
    if(await files.match(path))return;
    const file=await fetch(path);
    if(!good(file))throw new Error('Dashboard asset is unavailable');
    await files.put(path,file);
  }));
  // Publish only once every required fingerprint can be served offline.
  const headers=new Headers(response.headers);
  headers.delete('Content-Encoding');
  headers.delete('Content-Length');
  headers.set('X-Dashboard-Shell',version);
  const saved=new Response(html.replace('<html ','<html data-snapshot-shell '),{status:200,headers});
  await cache.put(homeURL,saved);
  await tellPages({type:'dashboard-shell',version});
  if(previous){
    const retained=new Set(assetURLs(html));
    await Promise.all(assetURLs(await previous.text()).filter(path=>!retained.has(path)).map(path=>files.delete(path)));
  }
}

function checkShell(url=homeURL){
  // Each caller gets its own readable copy, including cold navigations.
  if(!checking){
    const fetched=fetch(url,{cache:'no-store',signal:AbortSignal.timeout(5000)});
    const update=fetched.then(async response=>{
      if(response.redirected&&new URL(response.url).pathname==='/login'){
        await DashboardSnapshotDB.clear().catch(()=>{});
        await tellPages({type:'dashboard-login',url:new URL(response.url).pathname+new URL(response.url).search});
        return;
      }
      await keepShell(response);
    }).catch(()=>{}).finally(()=>{checking=null;});
    checking={fetched,update};
  }
  const {fetched,update}=checking;
  return {response:fetched.then(response=>response.clone()),update};
}

function navigate(event,url){
  const useNetwork=url.searchParams.get('_panel_shell')==='network';
  const lookup=useNetwork?Promise.resolve():Promise.race([
    DashboardSnapshotDB.read().then(async meta=>{
      if(meta.expiresAt>Date.now())return (await caches.open(shellCache)).match(homeURL);
      if(meta.expiresAt)await DashboardSnapshotDB.clear({expiredOnly:true});
    }),
    new Promise(resolve=>setTimeout(resolve,200)),
  ]).catch(()=>{});
  const request=checkShell(url.href);
  void request.response.catch(()=>{});
  event.waitUntil(request.update);
  return lookup.then(cached=>cached||request.response.then(response=>{
    if(response.redirected)return Response.redirect(response.url,302);
    return response;
  })).catch(()=>fetch(event.request));
}

function picture(event,url){
  const explicitSkin=url.pathname==='/skin.css'&&url.searchParams.has('v');
  url.search='';
  const lookup=caches.open(changingCache).then(async cache=>({cache,previous:await cache.match(url.href)}));
  const updating=lookup.then(async ({cache,previous})=>{
    const response=await fetch(url.href,{cache:'no-cache'});
    if(!good(response))return response;
    const etag=response.headers.get('ETag');
    const before=previous?.headers.get('ETag');
    const changed=etag?etag!==before:!previous||await previous.clone().text()!==await response.clone().text();
    if(changed){
      await cache.put(url.href,response.clone());
      if(previous)await tellPages({type:'dashboard-picture',path:url.pathname},explicitSkin?event.clientId:undefined);
    }
    return response;
  });
  event.waitUntil(updating.catch(()=>{}));
  return lookup.then(({previous})=>{
    if(!explicitSkin&&previous)return previous;
    return updating.catch(error=>{
      if(previous)return previous;
      throw error;
    });
  }).catch(()=>fetch(event.request));
}

async function immutable(request){
  try{
    const cache=await caches.open(assetCache);
    const cached=await cache.match(request);
    if(cached)return cached;
    const response=await fetch(request);
    if(good(response))await cache.put(request,response.clone());
    return response;
  }catch{return fetch(request);}
}

self.addEventListener('fetch',event=>{
  const request=event.request;
  if(request.method!=='GET'||request.headers.has('Range'))return;
  const url=new URL(request.url);
  if(url.origin!==self.location.origin)return;
  if(request.mode==='navigate'&&isHome(url.pathname)) event.respondWith(navigate(event,url));
  else if(request.mode!=='navigate'&&url.pathname.startsWith('/assets/')) event.respondWith(immutable(request));
  else if(request.mode!=='navigate'&&isPicture(url.pathname)) event.respondWith(picture(event,url));
});

self.addEventListener('message',event=>{
  if(!event.source||!['dashboard-ready','dashboard-pictures'].includes(event.data?.type))return;
  const client=event.source;
  if(!isHome(new URL(client.url).pathname))return;
  if(event.data.type==='dashboard-pictures'){
    const urls=new Set(['/skin.css','/score-stamps.svg']);
    for(const value of (event.data.urls||[]).slice(0,300)){
      const url=new URL(value,self.location.origin);
      if(url.origin===self.location.origin&&isPicture(url.pathname))urls.add(url.pathname);
    }
    event.waitUntil(caches.open(changingCache).then(cache=>Promise.allSettled([...urls].map(async path=>{
      if(await cache.match(path))return;
      const response=await fetch(path);
      if(good(response))await cache.put(path,response);
    }))).catch(()=>{}));
    return;
  }
  event.waitUntil((async()=>{
    if(event.data.prime){
      const request=checkShell();
      void request.response.catch(()=>{});
      await request.update;
    }
    const cached=await (await caches.open(shellCache)).match(homeURL);
    const version=cached?.headers.get('X-Dashboard-Shell');
    if(version&&version!==event.data.version)client.postMessage({type:'dashboard-shell',version});
  })().catch(()=>{}));
});
