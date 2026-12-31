/* Shared by the dashboard and its worker. Metadata can be read without cloning the data. */
(function(root){
  'use strict';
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
  function clearSession(){
    // Block writes from this dashboard before waiting for the stored epoch to advance.
    return sessionClear ||= (async()=>{
      try{
        if(root.DashboardSnapshot)await root.DashboardSnapshot.clear();
        else await clear();
      }catch{ /* Storage failure must not prevent signing out. */ }
    })().finally(()=>{sessionClear=null;});
  }
  root.DashboardSnapshotDB={read,write,clear,clearSession};
})(globalThis);
