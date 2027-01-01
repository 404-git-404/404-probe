/* Compact card grid view. Reuses DashboardModel.rowProjection, Card.sig3, StatusRow.items and DashboardModel. */
(function(root){
 'use strict';
 const M=root.DashboardModel||(typeof require==='function'?require('./dashboard-model.js'):null);
 const C=root.Card||(typeof require==='function'?require('./card.js'):null);
 const SR=root.StatusRow||(typeof require==='function'?require('./status-row.js'):null);
 const finite=v=>typeof v==='number'&&Number.isFinite(v);
 const OFFLINE_SPECIFIC_KINDS=['lost_contact','reboot_timeout','disk_alert'];

 let activeTip=null;
 function hideAlertTooltip(){
  if(!activeTip)return;
  activeTip.win.removeEventListener('scroll',hideAlertTooltip,true);
  activeTip.node.ownerDocument?.removeEventListener('pointerdown',onOutsideTip,true);
  activeTip.node.remove();
  activeTip=null;
 }
 function showAlertTooltip(doc,target,list){
  if(!doc||!target||!Array.isArray(list)||!list.length)return;
  hideAlertTooltip();
  const win=doc.defaultView||root;
  const tip=doc.createElement('div');
  tip.className='compact-alert-tip';
  tip.setAttribute('role','tooltip');
  for(const item of list){
   const line=doc.createElement('div');
   line.className='compact-alert-tip-line';
   line.dataset.tone=item.tone||'warning';
   line.textContent=item.text;
   tip.append(line);
  }
  doc.body.append(tip);
  const anchor=target.getBoundingClientRect(),box=tip.getBoundingClientRect();
  const margin=8,gap=6;
  const vw=doc.documentElement.clientWidth||win.innerWidth;
  const vh=doc.documentElement.clientHeight||win.innerHeight;
  const left=Math.max(margin,Math.min(anchor.right-box.width,vw-box.width-margin));
  const above=anchor.top-gap-box.height,below=anchor.bottom+gap;
  const top=above>=margin?above:Math.min(below,vh-box.height-margin);
  tip.style.left=left+'px';
  tip.style.top=Math.max(margin,top)+'px';
  activeTip={node:tip,target,win};
  win.addEventListener('scroll',hideAlertTooltip,{capture:true,passive:true});
  doc.addEventListener('pointerdown',onOutsideTip,true);
 }
 function onOutsideTip(event){
  if(!activeTip)return;
  if(activeTip.target.contains(event.target)||activeTip.node.contains(event.target))return;
  hideAlertTooltip();
 }

 function alerts(a,{server,catalog,now=Date.now(),flags=null,statusItems=null,diskTone=null,due=null}={}){
  const list=[],seen=new Set();
  const push=(text,tone)=>{if(!text||seen.has(text))return;seen.add(text);list.push({text,tone});};
  const lc=M.lifecycle(a);
  const f=flags||M.flags(a,server,now);
  const items=statusItems||(SR?SR.items(a,{catalog:catalog||root.dashboardData?.catalog?.(),server,warnings:f,now,score:root.DeviceScores?.forAgent?.(a)}):{faults:[]});
  const faults=Array.isArray(items?.faults)?items.faults:[];
  const promoted=new Set();

  // 1. Offline (red) / Paused (muted); specific offline faults replace generic "离线".
  if(lc==='offline'){
   for(const kind of OFFLINE_SPECIFIC_KINDS){
    for(const fault of faults){
     if(fault.kind===kind){
      promoted.add(fault);
      push(fault.label,'danger');
     }
    }
   }
   if(!promoted.size)push('离线','danger');
  }else if(lc==='paused'){
   push('暂停','muted');
  }

  // 2. Remaining StatusRow.items faults: red first, then yellow, then neutral.
  const rest=faults.filter(fault=>!promoted.has(fault));
  for(const fault of rest)if(fault.tone==='danger')push(fault.label,'danger');
  for(const fault of rest)if(fault.tone==='warning')push(fault.label,'warning');
  for(const fault of rest)if(fault.tone!=='danger'&&fault.tone!=='warning')push(fault.label,'muted');

  // 3. Disk capacity alert ("磁盘将满") and CPU/RAM >= 90% ("CPU 吃紧", "内存吃紧"), gated by DashboardModel.flags.resources.
  if(f.resources){
   if(M.diskUsageAlert(a,now)||M.resourcePercent(a,'disk_percent')>=90)push('磁盘将满','warning');
   if(M.resourcePercent(a,'cpu_percent')>=90)push('CPU 吃紧','warning');
   if(M.resourcePercent(a,'ram_percent')>=90)push('内存吃紧','warning');
  }

  // 4. Traffic threshold ("流量 91%"), gated by DashboardModel.flags.traffic.
  if(f.traffic&&a.plan?.quota_bytes>0&&finite(a.plan?.usage_bytes)){
   push(`流量 ${Math.round(100*a.plan.usage_bytes/a.plan.quota_bytes)}%`,'warning');
  }

  // 5. Past unacknowledged disk fault ("磁盘曾出错").
  const dt=diskTone!=null?diskTone:M.diskTone(a,now);
  if(dt==='warn')push('磁盘曾出错','warning');

  // 6. Renewal: overdue (red), today / N days (yellow).
  const rDue=due||M.renewal(a);
  if(rDue.type==='overdue'){
   push(`逾期 ${Math.abs(rDue.days||0)} 天`,'danger');
  }else if(rDue.type==='due_soon'&&Number.isInteger(rDue.days)){
   push(rDue.days===0?'今天续费':`${rDue.days} 天后续费`,'warning');
  }

  // 7. Pending reboot (yellow), pending upgrade (muted).
  const rebootState=a.system_update?.reboot?.state;
  const rebooting=rebootState==='requested'||rebootState==='rebooting';
  const rebootNeeded=Boolean(
   lc==='online'&&!a.disabled_at&&!rebooting&&
   (a.system_update?.reboot_required||(a.system_checks?.reboot_status==='ok'&&a.system_checks.reboot_required))
  );
  if(rebootNeeded)push('待重启','warning');
  if(f.upgrade)push('待升级','muted');

  return list;
 }

 function inactiveLine(a,lc,now=Date.now()){
  if(lc==='paused')return '已暂停';
  if(lc==='unknown')return '等待首次上报';
  if(lc==='offline')return a.last_seen?`最后上报 ${C.agoText(a.last_seen,now)}`:'等待首次上报';
  return '';
 }

 function create({host,document:doc=root.document,onOpen=()=>{},onCollapse=()=>{},onRestoreScroll=()=>{}}={}){
  const groups=new Map(),cards=new Map();
  let lastLayout='';
  const el=(tag,cls,txt)=>{const n=doc.createElement(tag);if(cls)n.className=cls;if(txt!=null)n.textContent=txt;return n;};
  const text=(n,s)=>{if(n.textContent!==s)n.textContent=s;};
  host.classList.add('compact-view','dashboard-groups');

  function cardNode(a){
   const btn=el('button','compact-card');
   btn.type='button';
   btn.dataset.agentId=a.agent_id;
   btn.addEventListener('click',()=>{hideAlertTooltip();onOpen(a.agent_id,btn);});

   const head=el('div','compact-head');
   const headMain=el('div','compact-head-main');
   const dot=el('i','compact-dot');
   dot.setAttribute('aria-hidden','true');
   const flag=el('span','compact-flag');
   flag.setAttribute('aria-hidden','true');
   const name=el('span','compact-name');
   headMain.append(dot,flag,name);
   const alertEl=el('span','compact-alert');
   alertEl.hidden=true;
   head.append(headMain,alertEl);

   const meters=el('div','compact-meters');
   const meterLabels=['CPU','内存','磁盘'];
   const meterItems=meterLabels.map(label=>{
    const box=el('div','compact-meter');
    const lbl=el('span','compact-meter-label',label);
    const val=el('em','compact-meter-val');
    const track=el('i','compact-meter-bar');
    const fill=el('span','compact-meter-fill');
    track.append(fill);
    box.append(lbl,val,track);
    meters.append(box);
    return {box,lbl,val,fill,baseLabel:label};
   });

   const sp=el('div','compact-sp');
   const rx=el('span','compact-rx');
   const tx=el('span','compact-tx');
   const last=el('span','compact-last');
   last.hidden=true;
   sp.append(rx,tx,last);

   btn.append(head,meters,sp);

   let currentAlerts=[];
   const isTapMode=()=>Boolean(root.matchMedia?.('(max-width:44rem)')?.matches||root.matchMedia?.('(pointer:coarse)')?.matches||root.matchMedia?.('(hover:none)')?.matches);
   alertEl.addEventListener('pointerenter',e=>{if(e.pointerType!=='touch'&&!isTapMode()&&currentAlerts.length)showAlertTooltip(doc,alertEl,currentAlerts);});
   alertEl.addEventListener('pointerleave',e=>{if(e.pointerType!=='touch'&&!isTapMode()&&activeTip?.target===alertEl)hideAlertTooltip();});
   alertEl.addEventListener('click',e=>{
    if(!currentAlerts.length||!isTapMode())return;
    if(currentAlerts.length>1||alertEl.scrollWidth>alertEl.clientWidth){
     e.stopPropagation();
     if(activeTip?.target===alertEl)hideAlertTooltip();
     else showAlertTooltip(doc,alertEl,currentAlerts);
    }
   });

   function update(v,agent,now){
    const lc=v.lifecycle;
    const inactive=lc==='offline'||lc==='paused'||lc==='unknown';
    btn.dataset.lifecycle=lc;
    btn.dataset.inactive=String(inactive);
    dot.dataset.state=lc;
    text(name,v.name);
    if(flag.dataset.code!==v.country||flag.dataset.source!==v.countrySource||flag.dataset.hidden!==String(v.countryHidden)){
     flag.dataset.code=v.country;
     flag.dataset.source=v.countrySource;
     flag.dataset.hidden=String(v.countryHidden);
     flag.replaceChildren(root.countryMark(v.country,v.countrySource,!v.countryHidden));
    }
    flag.hidden=v.countryHidden;

    const alertList=alerts(agent,{now,flags:v.flags,statusItems:v.statusItems,diskTone:v.diskTone,due:v.due});
    currentAlerts=alertList;
    if(alertList.length){
     alertEl.hidden=false;
     alertEl.dataset.tone=alertList[0].tone;
     text(alertEl,alertList[0].text);
     if(activeTip?.target===alertEl)showAlertTooltip(doc,alertEl,currentAlerts);
    }else{
     alertEl.hidden=true;
     delete alertEl.dataset.tone;
     text(alertEl,'');
     if(activeTip?.target===alertEl)hideAlertTooltip();
    }

    // Keep row 2 geometry identical across online/inactive states while hiding stale text from visual & assistive trees.
    meters.dataset.inactive=String(inactive);
    meters.setAttribute('aria-hidden',String(inactive));
    for(let i=0;i<3;i++){
     const item=meterItems[i];
     if(inactive){
      item.box.dataset.tone='unknown';
      item.box.dataset.old='false';
      text(item.lbl,'\u00A0');
      text(item.val,'\u00A0');
      item.fill.style.width='0%';
     }else{
      const m=v.metrics[i];
      const unknown=m.text==='—';
      item.box.dataset.tone=m.tone;
      item.box.dataset.old=String(unknown);
      text(item.lbl,item.baseLabel);
      text(item.val,unknown?'—':`${Math.round(m.fill)}%`);
      item.fill.style.width=unknown?'0%':`${m.fill}%`;
     }
    }

    if(inactive){
     rx.hidden=true;
     tx.hidden=true;
     last.hidden=false;
     text(last,inactiveLine(agent,lc,now));
    }else{
     rx.hidden=false;
     tx.hidden=false;
     last.hidden=true;
     rx.dataset.old=String(v.old);
     tx.dataset.old=String(v.old);
     text(rx,v.rx);
     text(tx,v.tx);
    }

    const statusLabel=lc==='unknown'?'等待首次上报':C.statusHint(agent);
    const alertSummary=alertList.map(item=>item.text).filter(t=>t!==statusLabel).join('、');
    const ariaLabel=[v.name,statusLabel,alertSummary].filter(Boolean).join('，');
    if(btn.getAttribute('aria-label')!==ariaLabel)btn.setAttribute('aria-label',ariaLabel);
   }

   return {node:btn,update,key:''};
  }

  function render(model,prefs,{dirty=null,server,catalog,youtubeRegions,deadline=Infinity,now=Date.now()}={}){
   const deferred=new Set(),visible=new Set(),live=new Set(model.list.map(a=>a.agent_id));
   let updates=0;
   const layout=JSON.stringify([model.segmented,model.sections.map(g=>[g.id,prefs.collapsed.includes(g.id),g.items.map(a=>a.agent_id)])]);
   const changed=layout!==lastLayout;
   const activeEl=changed?doc.activeElement:null;
   const savedScrollX=changed?(root.scrollX||0):0;
   const savedScrollY=changed?(root.scrollY||0):0;

   let groupPos=host.firstElementChild;
   for(const group of model.sections){
    let gv=groups.get(group.id);
    if(!gv){
     const node=el('section','dashboard-group compact-group');
     const header=el('button','dashboard-group-header');
     header.type='button';
     header.addEventListener('click',()=>onCollapse(group.id));
     const body=el('div','compact-grid');
     node.append(header,body);
     gv={node,header,body};
     groups.set(group.id,gv);
    }
    const collapsed=prefs.collapsed.includes(group.id);
    const counts={online:0,offline:0,paused:0,unknown:0};
    for(const a of group.items)counts[M.lifecycle(a)]++;
    const status=counts.online===group.items.length?'全部在线':Object.entries(counts).filter(([,n])=>n).map(([key,n])=>(M.STATUS[key]||'状态未知')+' '+n).join(' · ');
    const title=`${collapsed?'▸':'▾'}  ${group.name} · ${group.items.length} 台`,headerKey=title+status;
    if(gv.header.dataset.key!==headerKey){
     gv.header.dataset.key=headerKey;
     let nameEl=gv.header.querySelector('span'),noteEl=gv.header.querySelector('small');
     if(!nameEl){nameEl=el('span');noteEl=el('small');gv.header.append(nameEl,noteEl);}
     text(nameEl,title);
     text(noteEl,status);
     noteEl.className=counts.online===group.items.length?'all-online':'';
    }
    gv.header.setAttribute('aria-expanded',String(!collapsed));
    gv.header.hidden=!model.segmented;
    gv.body.hidden=collapsed;
    if(changed){
     if(gv.node!==groupPos){
      if(gv.node.parentNode===host&&host.moveBefore)host.moveBefore(gv.node,groupPos);
      else host.insertBefore(gv.node,groupPos);
     }
     groupPos=gv.node.nextElementSibling;
    }
    if(collapsed)continue;

    let cardPos=gv.body.firstElementChild;
    for(const a of group.items){
     const id=a.agent_id;
     visible.add(id);
     let cv=cards.get(id);
     if(!cv||dirty===null||dirty.has(id)){
      if(updates&&performance.now()>=deadline){
       deferred.add(id);
       if(!cv)continue;
      }else{
       const v=M.rowProjection(a,{slot:prefs.latencySlot||1,server,catalog,now,youtubeRegions});
       const offlineMin=v.lifecycle==='offline'&&a.last_seen?Math.floor(Math.max(0,now-a.last_seen)/60000):null;
       const rebootReq=Boolean(a.system_update?.reboot_required||(a.system_checks?.reboot_status==='ok'&&a.system_checks.reboot_required));
       const key=JSON.stringify([v.name,v.lifecycle,v.country,v.countrySource,v.countryHidden,v.old,v.metrics.map(m=>[m.tone,m.text,Math.round(m.fill)]),v.rx,v.tx,v.flags,v.statusItems.faults.map(x=>[x.kind,x.label,x.tone]),v.diskTone,v.due,offlineMin,rebootReq,a.system_update?.reboot?.state||'',a.plan?.usage_bytes,a.plan?.quota_bytes]);
       updates++;
       if(!cv){cv=cardNode(a);cards.set(id,cv);}
       if(key!==cv.key){cv.update(v,a,now);cv.key=key;}
      }
     }
     if(changed||cv.node.parentNode!==gv.body){
      if(cv.node!==cardPos){
       if(cv.node.parentNode===gv.body&&gv.body.moveBefore)gv.body.moveBefore(cv.node,cardPos);
       else gv.body.insertBefore(cv.node,cardPos);
      }
     }
     cardPos=cv.node.nextElementSibling;
    }
   }

   for(const [id,cv]of cards){
    if(!visible.has(id)){
     if(activeTip&&cv.node.contains(activeTip.target))hideAlertTooltip();
     cv.node.remove();
     if(!live.has(id))cards.delete(id);
    }
   }
   for(const [id,gv]of groups){
    if(!model.sections.some(g=>g.id===id)){gv.node.remove();groups.delete(id);}
   }
   if(changed){
    if(activeEl&&activeEl!==doc.body&&activeEl.isConnected&&doc.activeElement!==activeEl){
     activeEl.focus({preventScroll:true});
    }
    if((root.scrollX||0)!==savedScrollX||(root.scrollY||0)!==savedScrollY){
     onRestoreScroll();
     root.scrollTo?.(savedScrollX,savedScrollY);
    }
   }
   if(!deferred.size)lastLayout=layout;
   return deferred;
  }

  return {render,close:hideAlertTooltip};
 }

 const api={create,alerts,inactiveLine,hideAlertTooltip};
 if(typeof module==='object'&&module.exports)module.exports=api;
 else root.CompactView=api;
})(globalThis);
