/* Shared by the dashboard and its worker. Metadata can be read without cloning the data. */
(function(root){
  'use strict';
  const pendingClearKey='404-probe.dashboard.pending-clear';
  let connection,sessionClear;
  function open(){
    if(connection) return connection;
    connection=new Promise((resolve,reject)=>{
      const request=root.indexedDB.open('404-probe-dashboard',1);
      request.onupgradeneeded=()=>request.result.createObjectStore('panel');
      request.onerror=request.onblocked=()=>reject(request.error||new Error('Dashboard storage is unavailable'));
      request.onsuccess=()=>{
        const database=request.result;
        database.onversionchange=()=>{database.close();connection=null;};
        resolve(database);
      };
    }).catch(error=>{connection=null;throw error;});
    return connection;
  }
  async function transact(mode,work){
    const database=await open();
    return new Promise((resolve,reject)=>{
      const tx=database.transaction('panel',mode);
      let result;
      tx.onabort=()=>reject(tx.error);
      tx.oncomplete=()=>resolve(result);
      work(tx.objectStore('panel'),value=>{result=value;});
    });
  }
  function metadata(store,read){
    const request=store.get('meta');
    request.onsuccess=()=>read(request.result||{epoch:0,expiresAt:0});
  }
  function read(includeData=false){
    return transact('readonly',(store,done)=>metadata(store,meta=>{
      if(!includeData||meta.expiresAt<=Date.now()){done(meta);return;}
      const request=store.get('data');
      request.onsuccess=()=>done({...meta,data:request.result});
    }));
  }
  function write(epoch,expiresAt,data){
    if(pendingSessionClear())return Promise.resolve(false);
    return transact('readwrite',(store,done)=>metadata(store,meta=>{
      if(epoch!==meta.epoch||expiresAt<=Date.now()){done(false);return;}
      store.put({epoch,expiresAt},'meta');
      store.put(data,'data');
      done(true);
    }));
  }
  function clear({expiredOnly=false}={}){
    return transact('readwrite',(store,done)=>metadata(store,meta=>{
      if(expiredOnly&&(!meta.expiresAt||meta.expiresAt>Date.now())){done(meta.epoch);return;}
      const epoch=expiredOnly?meta.epoch:meta.epoch+1;
      store.put({epoch,expiresAt:0},'meta');
      store.delete('data');
      done(epoch);
    }));
  }
  function pendingSessionClear(){
    try{return root.localStorage.getItem(pendingClearKey);}catch{return null;}
  }
  async function finishSessionClear(marker,discard=clear){
    await discard();
    try{
      if(pendingSessionClear()===marker)root.localStorage.removeItem(pendingClearKey);
    }catch{}
  }
  async function readForDashboard(){
    const marker=pendingSessionClear();
    if(!marker)return read(true);
    await finishSessionClear(marker);
    return read();
  }
  function clearSession(){
    if(sessionClear)return sessionClear;
    const marker=Date.now()+'-'+Math.random();
    try{root.localStorage.setItem(pendingClearKey,marker);}catch{}
    // The transaction may still finish after the caller has moved on.
    const discard=root.DashboardSnapshot?()=>root.DashboardSnapshot.clear():clear;
    let timer;
    const timeout=new Promise(resolve=>{timer=setTimeout(resolve,1000);});
    const cleanup=finishSessionClear(marker,discard).catch(()=>{}).finally(()=>{
      sessionClear=null;
    });
    // A second redirect handler should share the elapsed deadline while IndexedDB is still busy.
    sessionClear=Promise.race([timeout,cleanup]).finally(()=>clearTimeout(timer));
    return sessionClear;
  }
  root.DashboardSnapshotDB={read,write,clear,clearSession,readForDashboard,pendingSessionClear};
})(globalThis);
