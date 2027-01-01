/* Batch summaries use the same per-resource request/mutation barriers as detail. */
(function(root){
 'use strict';
 const GROUPS=['runtime','name','lifecycle','country','plan','organization','summary','google','outbounds','traffic','disk','security_baseline','system_update'];
 // A report can carry new check timestamps and attention observations even
 // when the device summary is unchanged. Those observations render from SSE.
 const immediateEventKeys=['name','online','version','upgrade_capable','upgrade_v2'];
 function summaryChanged(previous,update){
  return !previous||immediateEventKeys.some(key=>Object.hasOwn(update,key)&&update[key]!==previous[key]);
 }
 function normalize(row,receivedAt=Date.now()){
  const result={...row,dashboard_traffic:row.traffic,traffic:row.accumulated_traffic,dashboard_loaded:true,dashboard_received_at:receivedAt};
  delete result.accumulated_traffic;
  return result;
 }
 function create({state,read,onchange=()=>{},onerror=()=>{},onsuccess=()=>{},restore,onsnapshot=()=>{},ondata=()=>{},frame=root.requestAnimationFrame||((f)=>setTimeout(f,0))}){
  let catalog={revision:0,groups:[],tags:[],exchange_rates:[],expenses:null,youtube_ad_free_regions:[]},ready=false,closed=false;
  let serverClock=null;
  let full=null,partial=null,scheduled=false,wantFull=false;
  const dirty=new Set();
  function acceptCatalog(data){
   // Advance the Server timestamp with monotonic elapsed time, independent of the local clock.
   if(Number.isFinite(data.server_now)&&data.server_now>0)serverClock={time:data.server_now,receivedAt:root.performance.now()};
   if(data.revision>=catalog.revision)catalog={revision:data.revision,groups:data.groups||[],tags:data.tags||[],exchange_rates:data.exchange_rates||[],expenses:data.expenses,server_now:data.server_now,youtube_ad_free_regions:data.youtube_ad_free_regions||[]};
  }
  function schedule(){if(closed||scheduled)return;scheduled=true;frame(()=>{scheduled=false;flush();});}
  async function refresh(){
   if(closed)return;if(full)return full;
   if(partial){wantFull=true;await partial;wantFull=false;return refresh();}
   const context=state.beginRefresh();
   full=(async()=>{
    try{
     const request=read('/api/v1/web/dashboard',context.controller.signal);
     if(!ready&&restore){
      const saved=restore();
      const snapshot=await Promise.race([saved,request.then(()=>null,()=>saved)]);
      if(snapshot&&state.validCycle(context)&&!closed&&!state.agents.size&&
         state.commitList(context,snapshot.dashboard.items.map(row=>normalize(row,snapshot.savedAt)),{seed:true})){
       acceptCatalog(snapshot.dashboard);
       ready=true;
       onsnapshot(snapshot);
       onchange(new Set(state.agents.keys()),{full:true});
      }
     }
     const data=await request;
     if(!state.validCycle(context)||closed)return;
     const before=new Map(state.agents);
     if(!state.commitList(context,data.items.map(row=>normalize(row))))return;
     acceptCatalog(data);ready=true;ondata(data,true);onsuccess();
     onchange(new Set([...before.keys(),...state.agents.keys()]),{full:true});
    }catch(error){if(!closed&&error.name!=='AbortError')onerror(error);}
    finally{state.endRefresh(context);full=null;if(dirty.size||wantFull)schedule();}
   })();return full;
  }
  async function flush(){
   if(closed)return;
   if(full||partial)return;
   if(wantFull){wantFull=false;await refresh();return;}
   const ids=[...dirty].filter(id=>!state.pending(id)&&!state.blocked(id)).slice(0,200);
   if(!ids.length)return;
   for(const id of ids)dirty.delete(id);
   const tickets=new Map(ids.map(id=>[id,state.read(id,null,GROUPS)]));
   let failed=false;
   partial=(async()=>{
    try{
     const data=await read('/api/v1/web/dashboard?ids='+ids.map(encodeURIComponent).join(','));
     if(closed)return;
     const changed=new Set();
     for(const row of data.items){const ticket=tickets.get(row.agent_id);if(ticket&&state.commitRead(ticket,normalize(row)))changed.add(row.agent_id);}
     acceptCatalog(data);ondata(data,false);onsuccess();onchange(changed,{full:false});
    }catch(error){
     failed=true;
     if(error.status===404){for(const id of ids)dirty.delete(id);wantFull=true;}
     else{for(const id of ids)dirty.add(id);if(!closed)onerror(error);}
    }finally{partial=null;if(wantFull)schedule();}
   })();await partial;
   if(!failed&&dirty.size&&!wantFull&&ids.some(id=>!state.pending(id)))schedule();
  }
  function notify(id){if(!closed&&id&&!state.blocked(id)){dirty.add(id);schedule();}}
  function metadata(value){
   if(value.kind==='youtube-ad-free-regions'){wantFull=true;schedule();return;}
   if(value.kind==='server-local'){for(const id of state.agents.keys())state.invalidate(id,['lifecycle','summary']);wantFull=true;schedule();return;}
   const id=value.agent_id;
   if((value.revoked||value.kind==='delete')&&state.agents.has(id)){const token=state.beginDelete(id);state.finishDelete(token,true);dirty.delete(id);onchange(new Set([id]),{full:false});wantFull=true;schedule();return;}
   if(id){
    const groups={name:['name'], 'country-check':['country'], 'youtube-check':['google'], 'benchmark-check':['management','hardware'], 'system-update-check':['system_update'], 'system-update':['system_update'], 'disk-alert':['disk'], 'disk-fault-acknowledgement':['disk'], 'startup-disk-failure':['disk'], 'reattach':['lifecycle','hardware','disk','security_baseline','runtime'],'system-check-settings':['system_settings'],'security-baseline':['security_baseline']}[value.kind];
    state.invalidate(id,[...(groups||['lifecycle']),'summary']);notify(id);
   }
  }
  return {refresh,async reload(){if(full)await full;if(partial)await partial;wantFull=false;return refresh();},notify,metadata,organization(){for(const id of state.agents.keys())state.invalidate(id,['organization','summary']);wantFull=true;schedule();},retry(){schedule();},
   catalog:()=>catalog,serverNow:()=>serverClock?serverClock.time+root.performance.now()-serverClock.receivedAt:null,ready:()=>ready,close(){closed=true;dirty.clear();state.beginRefresh().controller.abort();},
   snapshot:()=>({ready,pending:[...dirty],full:!!full,partial:!!partial})};
 }
 const api={create,normalize,summaryChanged,GROUPS};if(typeof module==='object'&&module.exports)module.exports=api;else root.DashboardData=api;
})(globalThis);
