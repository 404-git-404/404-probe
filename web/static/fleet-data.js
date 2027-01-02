/* One shared copy of every device's network quality for the desktop, iPad and iPhone layouts.
   It reads all devices wherever the page is scrolled, keeps what it has read on screen until
   something newer arrives, and hands the dashboard snapshot a copy without target addresses. */
(function(root){
  'use strict';
  const C=root.NetworkQualityCore||(typeof require==='function'?require('./network-quality-core.js'):null);
  const FAMILIES=['ipv4','ipv6'];
  const VISIBLE_MS=30000,ALL_MS=60000,LATENCY_MS=30000,TICK_MS=5000,SLACK_MS=500;
  const OLD_MS=120000,GRACE_MS=2000,LIMIT_BYTES=2*1024*1024;
  // A device the Server's last fleet answer does not list: read, and nothing to show.
  const NO_MACHINE=Object.freeze({objects:Object.freeze([]),lines:Object.freeze([])});
  const quiet=error=>error?.name==='AbortError'||error?.name==='BackoffError';
  const configError=error=>error?.status===410?'页面已过期，请刷新':error?.message?.startsWith('v4 配置契约')?'配置读取失败：响应不符合契约，保留上次可信状态':'配置读取失败，保留上次可信状态';
  const cardError=error=>error?.status===410?'页面已过期，请刷新':error?.message?.startsWith('v5 卡片契约')?'读取失败：响应不符合契约，显示上次结果（非当前）':'读取失败，显示上次结果（非当前）';
  const measurement=config=>JSON.stringify([config.revision,config.targets.map(t=>[t.id,t.slot,t.family,t.protocol,t.slot_revision,t.status,t.lane_status,t.condition])]);
  // What is kept in the browser: names, states, numbers and blocks. Never a target's address or port.
  const label=s=>({slot:s.slot,show_on_card:s.show_on_card,kind:s.kind,region:s.region,isp:s.isp});
  const storedConfig=raw=>({...raw,slots:raw.slots.map(s=>({...label(s),library_id:'',host:'',port:0,slot_enabled:s.slot_enabled,
    ipv4_tcp:s.ipv4_tcp,ipv4_icmp:s.ipv4_icmp,ipv6_tcp:s.ipv6_tcp,ipv6_icmp:s.ipv6_icmp}))});
  const storedMachine=m=>({agent_id:m.agent_id,slow_threshold_ms:m.slow_threshold_ms,
    objects:(m.objects||[]).map(o=>({...label(o),slot_number:o.slot_number})),
    lines:(m.lines||[]).map(l=>({slot:l.slot,family:l.family,protocol:l.protocol,status:l.status,stats:l.stats,latest_p50_ms:l.latest_p50_ms,spark:l.spark}))});

  function create({fetcher=(...args)=>root.fetch(...args),state=root.AgentState,family=()=>'ipv4',
    unauthorized=()=>{void Promise.resolve(root.DashboardSnapshotDB?.clearSession()).then(()=>root.location.assign('/login'));},
    document:doc=root.document,interval=root.setInterval,clear=root.clearInterval,now=()=>Date.now(),snapshot=root.DashboardSnapshot}={}){
    const entries=new Map(),latency=new Map(),listeners=new Set(),latencyListeners=new Set();
    let queue=C.coordinator({batch:true,now}),timer=null,closed=false,cache=null,noticeShown=false,oldSince=0,wasHidden=doc.hidden;
    const emit=id=>{for(const fn of listeners)fn(id);};
    const emitLatency=()=>{for(const fn of latencyListeners)fn();};
    const path=id=>`/api/v1/web/agents/${encodeURIComponent(id)}/network-quality/`;
    const active=entry=>!entry.agent.revoked&&!entry.agent.removal;
    const read=(key,owner,url)=>queue.request(key,owner,signal=>C.transportLease(tracked=>state.fetchJSON(url,{signal,fetcher:tracked,unauthorized,timeoutMs:10000}),fetcher),url);
    const current=(entry,serial)=>!closed&&entries.get(entry.id)===entry&&entry.serial===serial;
    function release(entry){queue.release(entry.owner);queue.release(entry.cardOwner);}

    function applyConfig(entry,raw){
      const config=C.adapt(raw),text=JSON.stringify(raw),recovered=Boolean(entry.error);
      entry.error='';
      if(!entry.restored&&entry.text===text){if(recovered)emit(entry.id);return false;}
      const old=entry.config;
      let again=Boolean(old)&&measurement(old)!==measurement(config);
      for(const value of FAMILIES){
        const card=entry.cards[value];
        if(!card?.value||!old)continue;
        const kept=C.keptSummary(card.value,old,config,value);
        if(kept!==card.value)entry.cards[value]={...card,value:kept};
        if(card.value.settings_revision!==config.settings_revision)again=true;
      }
      entry.raw=raw;entry.text=text;entry.config=config;entry.restored=false;
      emit(entry.id);changed();
      return again;
    }
    function readConfig(entry){
      const serial=entry.serial;
      read(JSON.stringify(['fleet-config',entry.id]),entry.owner,path(entry.id)+'v4/config').then(raw=>{
        if(!current(entry,serial)||!applyConfig(entry,raw))return;
        // The card read of the same round may still describe the old targets.
        queue.release(entry.cardOwner);readCard(entry);
      }).catch(error=>{
        if(!current(entry,serial)||quiet(error))return;
        entry.error=configError(error);emit(entry.id);
      });
    }
    function readCard(entry){
      const serial=entry.serial,value=family(entry.id);
      read(JSON.stringify(['fleet-card',entry.id,value]),entry.cardOwner,`${path(entry.id)}v5/card?family=${value}`).then(raw=>{
        if(!current(entry,serial))return;
        entry.cards[value]={value:C.mergeCard(entry.cards[value]?.value,C.normalizeCard(raw,value)),at:now(),error:''};
        emit(entry.id);changed();
      }).catch(error=>{
        if(!current(entry,serial)||quiet(error))return;
        entry.cards[value]={value:entry.cards[value]?.value||null,at:entry.cards[value]?.at||0,error:cardError(error)};
        emit(entry.id);
      });
    }
    function refreshEntry(entry){
      if(closed||doc.hidden||!active(entry))return;
      entry.triedAt=now();readConfig(entry);readCard(entry);
    }

    // The overview list of the touch layouts: one read per family for all devices.
    function latencyState(value){
      let item=latency.get(value);
      if(!item){item={machines:null,at:0,triedAt:0,wanted:false,owner:{}};latency.set(value,item);}
      return item;
    }
    function readLatency(value){
      const item=latencyState(value);
      if(closed||doc.hidden)return;
      item.triedAt=now();
      read(JSON.stringify(['fleet-latency',value]),item.owner,'/api/v1/web/network-quality/fleet?family='+value+'&protocol=tcp&window=1h&view=card').then(answer=>{
        if(closed)return;
        item.machines=new Map((answer.machines||[]).map(m=>[m.agent_id,m]));item.at=now();
        emitLatency();changed();
      }).catch(()=>{});
    }
    function rereadLatency(){
      for(const [value,item]of latency)if(item.wanted){queue.release(item.owner);readLatency(value);}
    }

    function fill(entry){
      const saved=cache?.cards?.[entry.id];
      if(!saved)return;
      if(!entry.raw&&saved.config){
        try{entry.config=C.adapt(saved.config);entry.raw=saved.config;entry.restored=true;}catch{/* written by another version */}
      }
      for(const value of FAMILIES){
        const card=saved.families?.[value];
        if(!entry.cards[value]&&Array.isArray(card?.value?.lanes))entry.cards[value]={value:card.value,at:card.at,error:''};
      }
    }
    // What the last visit left behind. It only fills places nothing has been read into yet.
    function restore(record){
      if(closed||record?.version!==1)return;
      cache=record;
      for(const entry of entries.values()){fill(entry);emit(entry.id);}
      for(const value of FAMILIES){
        const saved=record.latency?.[value],item=latencyState(value);
        if(item.machines||!Array.isArray(saved?.machines))continue;
        item.machines=new Map(saved.machines.map(m=>[m.agent_id,m]));item.at=saved.at;
      }
      emitLatency();notice();
    }
    function build(families){
      const cards={},out={};
      for(const entry of entries.values()){
        if(!active(entry))continue;
        const saved={};
        for(const value of families(entry.id)){const card=entry.cards[value];if(card?.value)saved[value]={value:card.value,at:card.at};}
        if(entry.raw||Object.keys(saved).length)cards[entry.id]={config:entry.raw?storedConfig(entry.raw):null,families:saved};
      }
      const used=new Set([...entries.keys()].flatMap(families));
      for(const [value,item]of latency)if(item.machines&&used.has(value))out[value]={at:item.at,machines:[...item.machines.values()].map(storedMachine)};
      return {version:1,cards,latency:out};
    }
    function record(){
      if(!entries.size)return cache;
      const all=build(()=>FAMILIES);
      // Too big to keep everything: only the address family each device is showing.
      return new TextEncoder().encode(JSON.stringify(all)).length>LIMIT_BYTES?build(id=>[family(id)]):all;
    }

    // Age of the oldest numbers on the page; 0 while there are none.
    function age(){
      const all=[...entries.values()].filter(active),visible=all.filter(e=>e.visible);
      const times=(visible.length?visible:all).map(e=>e.cards[family(e.id)]?.at).filter(Boolean);
      for(const item of latency.values())if(item.wanted&&item.at)times.push(item.at);
      return times.length?now()-Math.min(...times):0;
    }
    // Nothing is said about numbers under two minutes old. While the page shows a stored dashboard the snapshot owns the bar.
    function notice(){
      const node=doc.getElementById?.('snapshot-stream');
      if(!node)return;
      if(snapshot?.stale?.()){noticeShown=false;oldSince=0;return;}
      const old=age();
      if(old<=OLD_MS){oldSince=0;if(noticeShown){noticeShown=false;node.textContent='';node.hidden=true;}return;}
      oldSince=oldSince||now();
      if(now()-oldSince<GRACE_MS)return;
      noticeShown=true;node.hidden=false;
      const text=`数据是 ${Math.floor(old/60000)} 分钟前的`;
      if(node.textContent!==text)node.textContent=text;
    }
    function changed(){notice();snapshot?.changed?.();}

    function tick(){
      if(closed||doc.hidden)return;
      queue.pump();
      for(const entry of entries.values())if(now()-entry.triedAt>=(entry.visible?VISIBLE_MS:ALL_MS)-SLACK_MS)refreshEntry(entry);
      for(const [value,item]of latency)if(item.wanted&&now()-item.triedAt>=LATENCY_MS-SLACK_MS)readLatency(value);
      notice();
    }
    // Back from the background, back online, or the targets changed: forget waits and backoff, keep the numbers.
    function resume(){
      if(closed||doc.hidden)return;
      queue.close();queue=C.coordinator({batch:true,now});
      // Devices on screen first: they travel in the first batch.
      for(const entry of [...entries.values()].sort((a,b)=>b.visible-a.visible))refreshEntry(entry);
      rereadLatency();
    }
    function visibility(){
      if(wasHidden===doc.hidden)return;
      wasHidden=doc.hidden;
      if(doc.hidden){
        for(const entry of entries.values())release(entry);
        for(const item of latency.values())queue.release(item.owner);
        if(timer!==null){clear(timer);timer=null;}
      }else{
        if(timer===null)timer=interval(tick,TICK_MS);
        oldSince=0;resume();notice();
      }
    }
    doc.addEventListener?.('visibilitychange',visibility);
    root.addEventListener?.('online',resume);
    root.addEventListener?.('404-probe:network-targets-changed',resume);
    if(!doc.hidden)timer=interval(tick,TICK_MS);

    return {
      subscribe(fn){listeners.add(fn);return()=>listeners.delete(fn);},
      onLatency(fn){latencyListeners.add(fn);return()=>latencyListeners.delete(fn);},
      // The devices of the dashboard. New ones are read at once, removed ones are forgotten.
      sync(agents){
        if(closed)return;
        const fresh=[];let listChanged=false;
        for(const [id,agent]of agents){
          let entry=entries.get(id);
          if(!entry){
            entry={id,agent,visible:false,serial:0,raw:null,text:'',config:null,restored:false,error:'',triedAt:0,owner:{},cardOwner:{},cards:{ipv4:null,ipv6:null}};
            entries.set(id,entry);fill(entry);fresh.push(entry);listChanged=true;
            continue;
          }
          const was=active(entry);entry.agent=agent;
          if(was&&!active(entry))release(entry);else if(!was&&active(entry))fresh.push(entry);
        }
        for(const [id,entry]of entries)if(!agents.has(id)){release(entry);entries.delete(id);listChanged=true;}
        for(const entry of fresh){refreshEntry(entry);emit(entry.id);}
        if(listChanged)rereadLatency();
      },
      setVisible(id,value){
        const entry=entries.get(id);
        if(!entry||entry.visible===value)return;
        entry.visible=value;
        if(value&&now()-entry.triedAt>=VISIBLE_MS)refreshEntry(entry);
      },
      // This device again, now: its address family or settings changed.
      refresh(id){
        const entry=entries.get(id);
        if(!entry)return;
        release(entry);refreshEntry(entry);rereadLatency();
      },
      // A configuration the page has just read or written itself. Reads started before it are dropped.
      adopt(id,raw){
        const entry=entries.get(id);
        if(!entry)return;
        const same=!entry.restored&&entry.text===JSON.stringify(raw);
        entry.serial++;release(entry);
        applyConfig(entry,raw);
        entry.triedAt=now();readCard(entry);
        if(!same)rereadLatency();
      },
      get:id=>entries.get(id),
      wantLatency(families){
        for(const value of families){
          const item=latencyState(value);
          if(!item.wanted){item.wanted=true;readLatency(value);}
        }
      },
      // undefined until the fleet has been read or restored at all.
      machine(id){
        const item=latency.get(family(id));
        return item?.machines?item.machines.get(id)||NO_MACHINE:undefined;
      },
      restore,record,tick,resume,
      close(){
        closed=true;if(timer!==null)clear(timer);timer=null;queue.close();listeners.clear();latencyListeners.clear();
        doc.removeEventListener?.('visibilitychange',visibility);
        root.removeEventListener?.('online',resume);
        root.removeEventListener?.('404-probe:network-targets-changed',resume);
      },
    };
  }
  if(typeof module==='object'&&module.exports)module.exports={create};else root.FleetData={create};
})(globalThis);
