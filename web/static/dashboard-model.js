(function(root){
 'use strict';
 const State=root.AgentState||(typeof require==='function'?require('./agent-state.js'):null);
 const KEY='404-probe.dashboard.v1',QUICK={offline:'离线',disk:'磁盘异常',network:'网络异常',resources:'资源吃紧',traffic:'流量将满',renewal:'7 天内续费',health:'需要关注',upgrade:'待升级'};
 const STATUS={online:'在线',offline:'离线',paused:'暂停'};
 const STARTUP_DISK_FAILURE_LABEL='磁盘故障 · Agent 无法启动';
 const ALL_GROUPS='__all_groups',UNGROUPED='__ungrouped',AD_FREE='ad-free';
 const OVERVIEW_FILTERS=['health','renewal','upgrade'];
 // Two 15s full-summary refresh cycles tolerate one failed read. The Server's
 // 5s computation TTL and resource max_age_ms remain independent.
 const NETWORK_SUMMARY_FRESH_MS=30000;
 const SORTS={name:'名称',performance:'性能分',score:'综合评分',cpu:'CPU 使用率',memory:'内存使用率',disk:'磁盘使用率',rate:'实时网速',traffic:'套餐流量已用 %',latency:'延迟',price:'每月价格',renewal:'续费日期',upgrade:'待升级'};
 const SORT_META={
  name:{defaultDir:'asc',asc:'正序',desc:'倒序'},
  performance:{defaultDir:'desc',desc:'高的在前',asc:'低的在前'},
  score:{defaultDir:'desc',desc:'高的在前',asc:'低的在前'},
  cpu:{defaultDir:'desc',desc:'高的在前',asc:'低的在前'},
  memory:{defaultDir:'desc',desc:'高的在前',asc:'低的在前'},
  disk:{defaultDir:'desc',desc:'高的在前',asc:'低的在前'},
  rate:{defaultDir:'desc',desc:'快的在前',asc:'慢的在前'},
  traffic:{defaultDir:'desc',desc:'多的在前',asc:'少的在前'},
  latency:{defaultDir:'asc',asc:'低的在前',desc:'高的在前'},
  price:{defaultDir:'asc',asc:'便宜的在前',desc:'贵的在前'},
  renewal:{defaultDir:'asc',asc:'快到期的在前',desc:'晚到期的在前'},
  upgrade:{defaultDir:'desc',desc:'待升级的在前',asc:'待升级的在后'},
 };
 const SORT_DIR_VERSION=2;
 const RESORT_INTERVAL_MS=60000,INTERACTION_IDLE_MS=30000;
 const RESOURCE_FIELDS={cpu:'cpu_percent',memory:'ram_percent',disk:'disk_percent'};
 const LIVE_SORTS=new Set(['performance','score','traffic','latency']);
 function defaultSortDir(key){return SORT_META[key]?.defaultDir||'asc';}
 function sortDirectionHint(key,dir){
  const meta=SORT_META[key]||SORT_META.name;
  const cur=dir==='desc'?'desc':'asc',next=cur==='desc'?'asc':'desc';
  return `现在${meta[cur]}，点一下改成${meta[next]}`;
 }
 const defaults=()=>({version:1,search:'',groups:[],tags:[],countries:[],statuses:[],youtubeRegions:[],quick:[],sort:'name',collapsed:[],panelSectionsClosed:['countries','statuses','settings'],panelOpenMain:'devices',panelOpenSub:'groups',expensePeriod:'monthly',panelCollapsed:false,viewMode:'cards',viewModeSet:false,sortDir:'asc',sortDirVersion:SORT_DIR_VERSION,latencySlot:1});
 const MAIN_DRAWERS=['devices','network','outbounds','settings'],SUB_DRAWERS=['groups','countries','statuses'];
 function preferences(storage=()=>root.localStorage){
  let value=defaults(),migrated=false;
  try {
   const saved=JSON.parse(storage().getItem(KEY));
   if(saved?.version===1){
    for(const key of ['groups','tags','countries','statuses','quick','collapsed','panelSectionsClosed']){
     if(Array.isArray(saved[key])) value[key]=[...new Set(saved[key].filter(item=>typeof item==='string'))];
    }
    // A previously chosen group is the first single selection. The former
    // default group sort becomes the new default flat device view.
    value.groups=value.groups.slice(0,1);
    value.statuses=value.statuses.filter(key=>Object.hasOwn(STATUS,key));
    value.quick=[...new Set(value.quick.map(key=>['disk','network','resources','traffic'].includes(key)?'health':key))]
     .filter(key=>OVERVIEW_FILTERS.includes(key)).slice(0,1);
    if(Array.isArray(saved.youtubeRegions)&&saved.youtubeRegions.includes(AD_FREE)) value.youtubeRegions=[AD_FREE];
    if(value.quick.length){value.groups=[];value.countries=[];value.statuses=[];value.youtubeRegions=[];}
    if(typeof saved.panelOpenMain==='string'&&(saved.panelOpenMain===''||MAIN_DRAWERS.includes(saved.panelOpenMain))){
     value.panelOpenMain=saved.panelOpenMain;
    }else if(Array.isArray(saved.panelSectionsClosed)){
     const openMain=['devices','settings'].find(k=>!value.panelSectionsClosed.includes(k));
     value.panelOpenMain=openMain||'';
    }
    if(typeof saved.panelOpenSub==='string'&&(saved.panelOpenSub===''||SUB_DRAWERS.includes(saved.panelOpenSub))){
     value.panelOpenSub=saved.panelOpenSub;
    }else if(Array.isArray(saved.panelSectionsClosed)){
     const openSub=SUB_DRAWERS.find(k=>!value.panelSectionsClosed.includes(k));
     value.panelOpenSub=openSub||'';
    }
    if(typeof saved.search==='string') value.search=saved.search.slice(0,256);
    const validSort=Object.hasOwn(SORTS,saved.sort);
    if(validSort) value.sort=saved.sort;
    else if(typeof saved.sort==='string'&&saved.sort!==value.sort) migrated=true;
    if(['cards','compact','list'].includes(saved.viewMode)) {
     value.viewMode=saved.viewMode;
     value.viewModeSet=saved.viewModeSet!==false;
    }
    if(saved.sortDirVersion===SORT_DIR_VERSION&&validSort){
     value.sortDir=saved.sortDir==='desc'?'desc':saved.sortDir==='asc'?'asc':defaultSortDir(value.sort);
    }else{
     value.sortDir=defaultSortDir(value.sort);
     migrated=true;
    }
    value.sortDirVersion=SORT_DIR_VERSION;
    if([1,2,3].includes(saved.latencySlot)) value.latencySlot=saved.latencySlot;
    value.panelCollapsed=saved.panelCollapsed===true;
    if(saved.expensePeriod==='yearly') value.expensePeriod='yearly';
   }
  }catch{}
  const save=()=>{try{storage().setItem(KEY,JSON.stringify(value));}catch{}};
  if(migrated) save();
  return {value,save,validate(catalog){
   const groups=[UNGROUPED,...catalog.groups.map(group=>group.id)];
   const allowed={groups:new Set([ALL_GROUPS,...groups]),tags:new Set(catalog.tags.map(tag=>tag.id)),collapsed:new Set(groups)};
   let changed=false;
   for(const [key,ids] of Object.entries(allowed)){
    const filtered=value[key].filter(id=>ids.has(id));
    if(filtered.length!==value[key].length){value[key]=filtered;changed=true;}
   }
   if(changed) save();
  }};
 }
 function lifecycle(a){return a.revoked?'revoked':a.disabled_at!=null?'paused':a.online?'online':a.state||a.last_seen?'offline':'unknown';}
 const diskFaultReasons={write_eio:['写入失败','写入失败（I/O 错误）'],read_eio:['读回失败','读回失败（I/O 错误）'],read_only:['变为只读','文件系统变为只读'],stalled:['I/O 卡住','I/O 卡住'],ext4_errors:['文件系统报错','ext4 记录到新错误']};
 const diskHints={full:'磁盘空间或 inode 已满',scsi_errors:'SCSI 错误计数增加',slow:'探测偏慢',unwritable:'数据目录不可写（配置问题）'};
 function diskReport(a,now=Date.now()){
  const h=a.state?.host_health;
  if(!h?.disk||h.stale||a.state.stale||lifecycle(a)!=='online'||(a.resources&&resourcesOld(a,now)))return null;
  if(h.disk.status==='ok'&&(!(h.disk.checked_at>0)||now-h.disk.checked_at>150000||h.disk.checked_at-now>60000))return null;
  return h;
 }
 function rootDiskDevice(a){
  const disks=a?.hardware?.details?.physical_disks;
  if(Array.isArray(disks)){
   const matched=[];
   for(const d of disks){
    if(!d?.device||!Array.isArray(d.volumes))continue;
    if(d.volumes.some(v=>Array.isArray(v?.mounts)&&v.mounts.includes('/')))matched.push(d.device);
   }
   if(matched.length===1)return matched[0];
  }
  const media=a?.hardware?.disk_media;
  if(Array.isArray(media)){
   const rootMedia=media.find(m=>m?.mount==='/'&&m?.device);
   if(rootMedia)return String(rootMedia.device).replace(/^\/dev\//,'');
  }
  return '';
 }
 function isRootDiskEvent(ev){
  if(!ev||typeof ev!=='object')return true;
  if(typeof ev.root==='boolean')return ev.root;
  return !ev.device;
 }
 function nonRootDiskDevice(ev){
  if(!ev||isRootDiskEvent(ev))return '';
  return typeof ev.device==='string'?ev.device.trim():'';
 }
 function diskAlertState(a,now=Date.now()){
  if(a?.disk_alert&&typeof a.disk_alert==='object'){
   const active=Array.isArray(a.disk_alert.active)?a.disk_alert.active:[];
   const last=a.disk_alert.last&&typeof a.disk_alert.last==='object'?a.disk_alert.last:null;
   const count30d=Number.isFinite(a.disk_alert.count_30d)?a.disk_alert.count_30d:0;
   const needsAttention=Boolean(a.disk_alert.needs_attention);
   return {active,last,count30d,needsAttention,iconTone:active.length?'crit':last?'warn':''};
  }
  const active=[];
  if(a?.startup_disk_failure){
   active.push({kind:'fault',reason:'write_error',device:'',root:false,started_at:a.last_seen||now,ended_at:null,duration_seconds:0,startup_failure:true});
  }
  const h=diskReport(a,now);
  if(h?.disk?.status==='error'){
   const reasons=Array.isArray(h.disk.reasons)?h.disk.reasons:[];
   const started=h.first_fault_at||h.disk.stalled_since||now;
   const dur=Math.max(0,Math.floor((now-started)/1000));
   if(reasons.includes('stalled'))active.push({kind:'stall',reason:'stall',device:'',root:true,started_at:h.disk.stalled_since||started,ended_at:null,duration_seconds:dur});
   if(reasons.includes('read_only'))active.push({kind:'fault',reason:'read_only',device:'',root:true,started_at:started,ended_at:null,duration_seconds:dur});
   if(reasons.includes('write_eio'))active.push({kind:'fault',reason:'write_error',device:'',root:true,started_at:started,ended_at:null,duration_seconds:dur});
   if(reasons.includes('read_eio'))active.push({kind:'fault',reason:'read_error',device:'',root:true,started_at:started,ended_at:null,duration_seconds:dur});
   if(reasons.includes('ext4_errors'))active.push({kind:'fault',reason:'ext4_errors',device:'',root:true,started_at:started,ended_at:null,duration_seconds:dur});
   if(!active.length)active.push({kind:'fault',reason:'write_error',device:'',root:true,started_at:started,ended_at:null,duration_seconds:dur});
  }
  let last=null;
  if(!active.length&&h?.disk?.status==='ok'&&h.last_fault_at>(a.disk_fault_acknowledged_at||0)&&h.last_fault_at<=now&&now-h.last_fault_at<=7*86400000){
   last={kind:'fault',reason:'write_error',device:'',root:true,started_at:h.last_fault_at,ended_at:h.last_fault_at,duration_seconds:0};
  }
  const iconTone=active.length?'crit':last?'warn':'';
  return {active,last,count30d:active.length||(last?1:0),needsAttention:active.length>0,iconTone};
 }
 function diskTone(a,now=Date.now()){
  return diskAlertState(a,now).iconTone;
 }
 function isContainerAgent(a){
  return a?.state?.host_health?.disk?.container===true;
 }
 function effectiveDiskCounts(a){
  const count=Number.isInteger(a?.disk_count)&&a.disk_count>0?a.disk_count:0;
  const unused=Number.isInteger(a?.unused_disk_count)&&a.unused_disk_count>0?a.unused_disk_count:0;
  if(isContainerAgent(a))return {count:Math.max(0,count-unused),unused:0};
  return {count,unused};
 }
 function diskCountLabel(a){
  const {count,unused}=effectiveDiskCounts(a);
  if(unused>0&&count>0)return `${count} 块（${unused} 块未用）`;
  if(count>=2)return `${count} 块`;
  return '';
 }
 function diskMinutes(ev,now=Date.now()){
  let secs=Number.isFinite(ev?.duration_seconds)&&ev.duration_seconds>=0?ev.duration_seconds:0;
  if(ev?.ended_at==null&&Number.isFinite(ev?.started_at)&&ev.started_at>0){
   secs=Math.max(secs,Math.floor(Math.max(0,now-ev.started_at)/1000));
  }
  return Math.max(1,Math.round(secs/60));
 }
 function diskClock(at){
  if(!Number.isFinite(at)||at<=0)return '';
  const d=new Date(at),pad=n=>String(n).padStart(2,'0');
  return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
 }
 function diskEventBadgeLabel(ev,a,now=Date.now()){
  if(!ev)return '磁盘异常';
  if(ev.startup_failure)return STARTUP_DISK_FAILURE_LABEL;
  if(ev.reason==='read_only')return '根分区只读';
  if(ev.reason==='stall'){
   const mins=diskMinutes(ev,now),dev=nonRootDiskDevice(ev);
   return dev?`${dev} 卡住 ${mins} 分钟`:`磁盘卡住 ${mins} 分钟`;
  }
  return '磁盘异常';
 }
 function diskEventReasonText(ev,a,{active=false,now=Date.now()}={}){
  if(!ev)return active?'磁盘异常':'磁盘曾出错';
  if(ev.startup_failure&&active)return STARTUP_DISK_FAILURE_LABEL;
  const otherDev=nonRootDiskDevice(ev);
  const mins=diskMinutes(ev,now);
  const probeSecs=Number.isFinite(ev.probe_ms)&&ev.probe_ms>0?Math.max(1,Math.round(ev.probe_ms/1000)):Math.max(1,Math.round(ev.duration_seconds||0));
  if(active){
   switch(ev.reason){
    case 'slow':return `磁盘响应慢，用时 ${probeSecs} 秒`;
    case 'stall':return otherDev?`${otherDev} 正在卡住`:'磁盘正在卡住';
    case 'write_error':return '磁盘出错（写入出错）';
    case 'read_error':return '磁盘出错（读回出错）';
    case 'read_back_mismatch':return '磁盘出错（读回内容不一致）';
    case 'ext4_errors':return `磁盘出错（文件系统报错 ${ev.ext4_errors||1} 次）`;
    case 'read_only':return '磁盘出错（根分区变只读）';
    default:return '磁盘异常';
   }
  }
  switch(ev.reason){
   case 'slow':return `磁盘曾响应慢，用时 ${probeSecs} 秒`;
   case 'stall':return otherDev?`${otherDev} 曾卡住 ${mins} 分钟`:`磁盘曾卡住 ${mins} 分钟`;
   case 'write_error':return '磁盘曾出错（写入出错）';
   case 'read_error':return '磁盘曾出错（读回出错）';
   case 'read_back_mismatch':return '磁盘曾出错（读回内容不一致）';
   case 'ext4_errors':return `磁盘曾出错（文件系统报错 ${ev.ext4_errors||1} 次）`;
   case 'read_only':return '磁盘曾出错（根分区变只读）';
   default:return '磁盘曾出错';
  }
 }
 function diskEventHeadline(ev,a,{active=false,now=Date.now()}={}){
  const base=diskEventReasonText(ev,a,{active,now});
  if(active){
   const clock=diskClock(ev?.started_at);
   if(ev?.startup_failure)return clock?`${base}（${clock} 开始）`:base;
   const mins=diskMinutes(ev,now);
   return `${base} · 已 ${mins} 分钟${clock?`（${clock} 开始）`:''}`;
  }
  const at=ev?.ended_at||ev?.started_at;
  return at?`${base} · ${diskTime(at)}`:base;
 }
 function diskCapacityAlertLine(a,now=Date.now()){
  if(resourcesOld(a,now))return '';
  const alert=a?.resources?.disk_usage_alert;
  if(!alert)return '';
  const pct=Number.isFinite(alert.percent)?`${Math.round(alert.percent)}%`:'';
  if(alert.mount)return `容量告警：${alert.mount}${pct?' '+pct:''}`;
  return pct?`容量告警：${pct}`:(alert.text||'容量告警');
 }
 function diskTooltipModel(a,{old=false,now=Date.now(),pctText='—',usedText='',totalText=''}={}){
  const alert=diskAlertState(a,now);
  const usage=usedText&&totalText?`DISK ${pctText} · ${usedText} / ${totalText}`:`DISK ${pctText}`;
  const capacity=diskCapacityAlertLine(a,now);
  const countText=alert.count30d>0?`30 天内共 ${alert.count30d} 次`:'';
  let headline='',footer='',tone=alert.iconTone;
  if(alert.active.length){
   const primary=alert.active[0];
   headline=diskEventHeadline(primary,a,{active:true,now});
   footer=[countText,primary.reason==='stall'?'机器在线，磁盘无响应':''].filter(Boolean).join(' · ');
  }else if(alert.last){
   headline=diskEventHeadline(alert.last,a,{active:false,now});
   footer=[countText,'去 详情 → 硬件 点「知道了」'].filter(Boolean).join(' · ');
  }
  const lines=[headline,usage,capacity,footer].filter(Boolean);
  return {tone,headline,usage,capacity,footer,count30d:alert.count30d,rich:Boolean(headline||capacity),plain:lines.join('\n')};
 }
 function diskFaults(disk,{short=false,now=Date.now()}={}){
  const result=[];
  for(const [reason,[brief,full]] of Object.entries(diskFaultReasons)){
   if(!disk?.reasons?.includes(reason))continue;
   if(short)return [brief];
   const seconds=Math.floor(Math.max(now-(disk.stalled_since||now),disk.probe_ms||0,30000)/1000);
   result.push(reason==='stalled'?`I/O 卡住（已超过 ${seconds} 秒无响应）`:full);
  }
  return result;
 }
 function diskTime(at){
  const d=new Date(at),pad=n=>String(n).padStart(2,'0');
  return `${pad(d.getMonth()+1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
 }
 function renewal(agent){return agent.renewal||{};}
 const KNOWN_SYSTEM_KINDS=new Set(['certificate','service','service_restart','time','dns']);
 function securityBaselineChanged(a){return !a?.revoked&&!a?.disabled_at&&a?.security_baseline?.status==='changed';}
 function lostContactDays(a){return !a?.revoked&&!a?.disabled_at&&typeof a?.lost_contact_days==='number'&&Number.isFinite(a.lost_contact_days)&&a.lost_contact_days>=1?Math.floor(a.lost_contact_days):null;}
 function isRebootTimeoutOffline(a){return !a?.revoked&&!a?.disabled_at&&!a?.online&&a?.system_update?.reboot?.state==='timeout';}
 function systemBadges(a, includeServer=true){
  const badges=[];
  if(includeServer&&a.server_local)badges.push(['Server','server']);
  if(a.online&&!a.disabled_at){
   const attention=a.system_attention||{};
   const items=Array.isArray(attention.items)?attention.items:[];
   const hasKind=k=>items.some(i=>i&&i.kind===k);
   const kindLevel=k=>items.some(i=>i&&i.kind===k&&i.level==='danger')?'danger':hasKind(k)?'warning':'';
   const certLevel=attention.certificate||kindLevel('certificate');
   if(certLevel==='danger')badges.push(['证书已过期','danger']);
   if(certLevel==='warning')badges.push(['证书将到期','warning']);
   if(attention.service||hasKind('service'))badges.push(['服务异常','danger']);
   const restartLevel=attention.service_restart||kindLevel('service_restart');
   if(restartLevel==='danger')badges.push(['服务反复重启','danger']);
   if(restartLevel==='warning')badges.push(['服务偶发重启','warning']);
   if(attention.time||hasKind('time'))badges.push(['时间未同步','warning']);
   if(attention.dns||hasKind('dns'))badges.push(['DNS 异常','danger']);
   const unknown=new Map();
   for(const item of items){
    if(!item?.kind||KNOWN_SYSTEM_KINDS.has(item.kind))continue;
    if(unknown.get(item.kind)!=='danger')unknown.set(item.kind,item.level==='danger'?'danger':'warning');
   }
   for(const [kind,tone] of unknown)badges.push([kind+' 异常',tone]);
  }
  if(securityBaselineChanged(a))badges.push(['安全基线变化','danger']);
  if(!a?.revoked&&!a?.disabled_at&&a?.security_baseline?.collection_status==='error')badges.push(['安全基线采集出错','warning']);
  if(isRebootTimeoutOffline(a))badges.push(['重启后未恢复连接','danger']);
  return badges;
 }
 function flags(a,server,now=Date.now()){
  const r=a.resources,t=a.dashboard_traffic||{},p=a.plan,n=a.network;
  const fresh=!!r?.known&&!r.stale&&(!r.max_age_ms||!r.collected_at||now-r.collected_at<=r.max_age_ms);
  const networkFresh=a.dashboard_received_at?now-a.dashboard_received_at<=NETWORK_SUMMARY_FRESH_MS:!n?.expires_at||now<=n.expires_at;
  const networkKnown=!!n?.known&&typeof n.active==='boolean'&&(!n.monitored||networkFresh);
  const resource=!resourcesOld(a,now)&&(!!diskUsageAlert(a,now)||Object.values(RESOURCE_FIELDS).some(field=>resourcePercent(a,field)>=90));
  const traffic=t.quota_state==='current'&&typeof p?.quota_bytes==='number'&&p.quota_bytes>0&&typeof p?.usage_bytes==='number'&&p.usage_bytes/p.quota_bytes>=.8;
  const network=networkKnown&&n.active===true;
  const disk=a?.disk_alert&&typeof a.disk_alert==='object'?Boolean(a.disk_alert.needs_attention):diskTone(a,now)==='crit';
  const lostContact=lostContactDays(a)!=null;
  const order=State.compareStableVersions(a.version,server?.version);
  const nonformal=order===null&&/^v\d+\.\d+\.\d+-(?:beta|rc)\.[1-9]\d*$/.test(a.version||'')&&State.compareReleaseVersions(a.version,a.version)===0;
  return {offline:lifecycle(a)==='offline',disk,network,resources:resource,traffic,lostContact,renewal:renewal(a,now).type==='due_soon',health:disk||network||resource||traffic||lostContact||systemBadges(a,false).length>0,upgrade:order===-1,versionNonformal:nonformal,versionUnknown:order===null&&!nonformal,insufficient:!!(!fresh||!networkKnown||(p?.traffic_mode&&(!t.known||t.stale||t.quota_state==='expired')))};
 }
 function aggregate(agents,server,now=Date.now()){
  const s={registered:0,online:0,offline:0,paused:0,unknown:0,health:0,insufficient:0,upgrade:0,versionUnknown:0,versionNonformal:0,renewal:0,overdue:0,renewalInvalid:0,nearest:null,quick:Object.fromEntries(Object.keys(QUICK).map(k=>[k,0]))};
  for(const a of agents.values()){
   if(a.revoked)continue;s.registered++;s[lifecycle(a)]++;
   const f=flags(a,server,now);for(const k of Object.keys(QUICK))if(f[k])s.quick[k]++;
   for(const k of ['health','insufficient','upgrade','versionUnknown','versionNonformal','renewal'])if(f[k])s[k]++;
   const due=renewal(a,now);if(due.type==='overdue')s.overdue++;if(due.type==='invalid')s.renewalInvalid++;
   const days=due.days;if(Number.isInteger(days)&&days>=0&&(!s.nearest||days<s.nearest.renewal.days||(days===s.nearest.renewal.days&&a.agent_id<s.nearest.agent_id)))s.nearest={...a,renewal:due};
  }return s;
 }
 function active(p){return !!(p.search.trim()||['groups','tags','countries','statuses','youtubeRegions','quick'].some(k=>p[k]?.length));}
 function matches(a,p,server,now,youtubeFree){
  if(a.revoked)return false;
  if(p.search.trim()&&!(a.search_fields||[]).some(text=>typeof text==='string'&&text.toLocaleLowerCase().includes(p.search.trim().toLocaleLowerCase())))return false;
  if(p.groups.length&&p.groups[0]!==ALL_GROUPS&&p.groups[0]!== (a.group_id||UNGROUPED))return false;
  if(p.tags.length&&!p.tags.some(id=>(a.tag_ids||[]).includes(id)))return false;
  const youtubeSelected=p.youtubeRegions?.length>0;
  if((p.countries.length||youtubeSelected)&&!p.countries.includes(a.country_code||'unknown')&&!(youtubeSelected&&youtubeFree))return false;
  if(p.statuses.length&&!p.statuses.includes(lifecycle(a)))return false;
  return !p.quick.length||flags(a,server,now)[p.quick[0]];
 }
 const collator=new Intl.Collator('zh-CN');
 const byName=(a,b)=>collator.compare(a.name||'',b.name||'')||a.agent_id.localeCompare(b.agent_id);
 function resourcesOld(a,now=Date.now()){const r=a.resources;return !r?.known||r.stale||!!(r.max_age_ms&&r.collected_at&&now-r.collected_at>r.max_age_ms)||lifecycle(a)!=='online';}
 function resourcePercent(a,field){
  const state=a.state,resources=a.resources;
  const percent=resources?.[field];
  // A full summary is authoritative for the same collection. Use runtime
  // when it carries a newer sample or supplies a field missing in that summary.
  if(Number.isFinite(state?.[field])&&(state.collected_at>resources?.collected_at||
    (state.collected_at===resources?.collected_at&&!Number.isFinite(percent))))return state[field];
  return Number.isFinite(percent)?percent:null;
 }
 function diskUsageAlert(a,now=Date.now()){
  return resourcesOld(a,now)?null:a.resources.disk_usage_alert?.text||null;
 }
 // Same monthly USD basis as estimateExpenses; keep decimal ordering exact.
 function monthlyUSD(plan,rates=[]){
  if(!plan)return null;
  const renewal=plan.renewal_price!=null&&plan.renewal_price!=='',price=renewal?plan.renewal_price:plan.purchase_price,period=renewal?plan.renewal_price_period:plan.purchase_price_period,months={monthly:1,quarterly:3,semiannual:6,yearly:12}[period];
  const rate=plan.currency==='USD'?'1':rates.find(r=>r.currency===plan.currency)?.units_per_usd;
  if(!months||! /^(0|[1-9][0-9]{0,11})(\.[0-9]{1,3})?$/.test(price??'')||! /^(0|[1-9][0-9]{0,11})(\.[0-9]{1,12})?$/.test(rate??'')||!/[1-9]/.test(rate))return null;
  const decimal=s=>{const [a,b='']=String(s).split('.');return {n:BigInt(a+b),d:10n**BigInt(b.length)};},v=decimal(price),r=decimal(rate);
  return {n:v.n*r.d,d:v.d*r.n*BigInt(months)};
 }
 function scoreForAgent(a,scores){
  if(typeof scores==='function')return scores(a);
  if(scores&&typeof scores==='object'){
   if(a?.disabled_at||a?.status==='paused')return {overall:{reason:'paused'},network:{reason:'paused'}};
   return scores[a?.agent_id]||null;
  }
  return root.DeviceScores?.forAgent?.(a)||null;
 }
 function sortValue(a,key,p,server,catalog,now,scores){
  if(LIVE_SORTS.has(key)&&(lifecycle(a)!=='online'||a.status==='paused'))return null;
  if(key==='performance'||key==='score'){
   const overall=scoreForAgent(a,scores)?.overall;
   const value=key==='score'?overall?.score:overall?.parts?.find(item=>item?.key==='resources')?.performance;
   return Number.isFinite(value)?value:null;
  }
  if(Object.hasOwn(RESOURCE_FIELDS,key))return resourcesOld(a,now)?null:resourcePercent(a,RESOURCE_FIELDS[key]);
  if(key==='rate')return !resourcesOld(a,now)&&typeof a.state?.rx_rate==='number'&&typeof a.state?.tx_rate==='number'?a.state.rx_rate+a.state.tx_rate:null;
  if(key==='traffic')return a.dashboard_traffic?.known&&!a.dashboard_traffic.stale&&a.dashboard_traffic.quota_state==='current'&&a.plan?.quota_bytes>0&&typeof a.plan.usage_bytes==='number'&&Number.isFinite(a.plan.usage_bytes)?100*a.plan.usage_bytes/a.plan.quota_bytes:null;
  if(key==='latency'){const s=a.network_slots?.find(s=>s.slot===(p.latencySlot||1));return s?.state==='ok'?s.latest_ms:null;}
  if(key==='price')return monthlyUSD(a.plan,catalog?.exchange_rates);
  if(key==='renewal')return renewal(a,now).days??null;
  if(key==='upgrade'){
   const versionOrder=State.compareStableVersions(a.version,server?.version);
   return versionOrder===null?null:Number(versionOrder===-1);
  }
  return a.name||'';
 }
 function attentionRank(agent,server,now){
  const state=lifecycle(agent), f=flags(agent,server,now);
  if(state==='paused')return 5;
  if(state==='offline')return 0;
  if(f.network||f.disk)return 1;
  if(f.health)return 2;
  if(f.renewal)return 3;
  return 4;
 }
 function comparator(p,server,catalog,now=Date.now(),scores=null){
  if(p.sort==='attention')return (a,b)=>(attentionRank(a,server,now)-attentionRank(b,server,now))*(p.sortDir==='desc'?-1:1)||byName(a,b);
  return (a,b)=>{const x=sortValue(a,p.sort,p,server,catalog,now,scores),y=sortValue(b,p.sort,p,server,catalog,now,scores),valid=v=>v!=null&&(typeof v!=='number'||Number.isFinite(v));if(!valid(x)||!valid(y))return valid(x)?-1:valid(y)?1:byName(a,b);const delta=p.sort==='price'?x.n*y.d-y.n*x.d:null,c=delta!==null?(delta<0n?-1:delta>0n?1:0):typeof x==='string'?collator.compare(x,y):x-y;return c*(p.sortDir==='desc'?-1:1)||byName(a,b);};}
 // Full reads, SSE and calibration contain no order signal. Keep ids, not DTOs.
 // Non-name sorts may refresh order at most once every 60s when idle (>=30s) and not busy.
 function createOrder(){
  let key='',order=new Map(),lastResortAt=-Infinity;
  return {
   apply(model,catalog,p,{now=Date.now(),lastInteractionAt=-Infinity,busy=false,scoreVersion=null}={}){
    // The first score snapshot fills in an initially unscored view. Later
    // snapshots follow the same periodic resort as other numeric values.
    const scoresReady=(p.sort==='performance'||p.sort==='score')&&Boolean(scoreVersion??root.DeviceScores?.version?.());
    const next=JSON.stringify([p.sort,p.sortDir,p.sort==='latency'?p.latencySlot:null,p.search,p.groups,p.tags,p.countries,p.statuses,p.youtubeRegions,p.quick,catalog.groups.map(g=>[g.id,g.name,g.sort_order]),scoresReady]);
    const keyChanged=next!==key;
    const intervalElapsed=now-lastResortAt>=RESORT_INTERVAL_MS;
    const idle=now-lastInteractionAt>=INTERACTION_IDLE_MS;
    const duePeriodic=!keyChanged&&p.sort!=='name'&&intervalElapsed&&idle&&!(typeof busy==='function'?busy():busy);
    if(keyChanged||duePeriodic){key=next;order=new Map();lastResortAt=now;}
    const liveGroups=new Set();for(const g of model.sections){liveGroups.add(g.id);const ids=order.get(g.id);
     // The common live update already has the frozen ids in the same order.
     // Keep its fresh DTOs without allocating reconciliation maps and arrays.
     if(ids?.length===g.items.length&&g.items.every((a,i)=>a.agent_id===ids[i]))continue;
     const byID=new Map(g.items.map(a=>[a.agent_id,a])),prior=(ids||[]).filter(id=>byID.has(id)),known=new Set(prior);for(const a of g.items)if(!known.has(a.agent_id)){known.add(a.agent_id);prior.push(a.agent_id);}order.set(g.id,prior);g.items=prior.map(id=>byID.get(id));}
    for(const id of order.keys())if(!liveGroups.has(id))order.delete(id);return model;
   },
   reset(){key='';order=new Map();lastResortAt=-Infinity;},
   lastResortAt:()=>lastResortAt,
  };
 }
 function select(agents,catalog,p,server,now=Date.now(),scores=null){
  const groupIDs=new Set(catalog.groups.map(group=>group.id));
  const regions=catalog.youtube_ad_free_regions||[];
  const youtubeStatus=root.YouTubeStatus||(typeof require==='function'?require('./youtube-status.js'):null);
  const list=[];
  let youtubeFreeCount=0;
  for(const agent of agents.values()){
   if(agent.revoked) continue;
   const youtube=youtubeStatus?.display(agent,regions,now);
   const youtubeFree=youtube?.regionTone==='crit';
   if(youtubeFree) youtubeFreeCount++;
   const candidate=agent.group_id&&!groupIDs.has(agent.group_id)?{...agent,group_id:null}:agent;
   if(matches(candidate,p,server,now,youtubeFree)) list.push(candidate);
  }
  list.sort(comparator(p,server,catalog,now,scores));
  const segmented=p.groups.length>0;
  let sections=[{id:'__all',name:'全部设备',items:list}];
  if(segmented){
   const groupItems=new Map();
   for(const agent of list){
    const id=agent.group_id||UNGROUPED;
    if(!groupItems.has(id)) groupItems.set(id,[]);
    groupItems.get(id).push(agent);
   }
   const groups=[...catalog.groups].sort((a,b)=>a.sort_order-b.sort_order||a.id.localeCompare(b.id));
   groups.push({id:UNGROUPED,name:'未分组'});
   sections=groups.filter(g=>groupItems.has(g.id)).map(g=>({id:g.id,name:g.name,items:groupItems.get(g.id)}));
  }
  return {list,sections,segmented,youtubeFreeCount,summary:aggregate(agents,server,now)};
 }
 // What the network-status and outbounds drawers list. Each drawer keeps its own
 // choice: 'all' (by name), 'groups' (sections) or one custom group id. The
 // device-page filters never apply here.
 const SCOPE_ALL='all',SCOPE_GROUPS='groups';
 function drawerScope(agents,catalog,choice){
  const live=[...agents.values()].filter(a=>!a.revoked).sort(byName);
  const groups=[...catalog.groups].sort((a,b)=>a.sort_order-b.sort_order||a.id.localeCompare(b.id));
  const members=id=>live.filter(a=>a.group_id===id);
  const view=(sections,segmented,single=false)=>({sections,segmented,single,totalCount:live.length});
  const group=groups.find(g=>g.id===choice);
  if(group) return view([{id:group.id,name:group.name,items:members(group.id)}],true,true);
  if(choice!==SCOPE_GROUPS) return view([{id:'__all',name:'全部设备',items:live}],false);
  const known=new Set(groups.map(g=>g.id));
  const sections=groups.map(g=>({id:g.id,name:g.name,items:members(g.id)}));
  sections.push({id:UNGROUPED,name:'未分组',items:live.filter(a=>!known.has(a.group_id))});
  return view(sections.filter(s=>s.items.length),true);
 }
 function rowPrice(plan){
  if(!plan)return '未设套餐';
  const renewal=plan.renewal_price!==''&&plan.renewal_price!=null,value=renewal?plan.renewal_price:plan.purchase_price,period=renewal?plan.renewal_price_period:plan.purchase_price_period;
  if(value==null||value==='')return '未设价格';if(Number(value)===0)return '免费';
  const symbol={CNY:'¥',USD:'$',EUR:'€',GBP:'£',JPY:'¥',HKD:'HK$'}[plan.currency]||((plan.currency||'')+' ');
  return symbol+value+({monthly:' / 月',quarterly:' / 季',semiannual:' / 半年',yearly:' / 年',once:' / 一次'}[period]||'');
 }
 function rowRenewal(a,r){if(!a.plan)return '—';if(r?.type==='overdue')return `逾期 ${Math.abs(r.days||0)} 天`;if(Number.isFinite(r?.days))return `余 ${r.days} 天`;if(r?.type==='invalid')return '日期无效';return !a.plan.renewal_date&&!a.plan.expiry_date?'长期':'未设日期';}
 function rowLatency(a,slot){
  const s=a.network_slots?.find(s=>s.slot===slot),state=s?.state||'no_data';
  return {state,title:s?.target_name||'',text:state==='ok'||state==='stale'?`${Number.isFinite(s.latest_ms)?Number(s.latest_ms.toFixed(1))+' ms':'—'}${state==='stale'?' · 过期':''}`:({no_target:'未设目标',unsupported:'不支持',no_data:'暂无数据'}[state]||'暂无数据')};
 }
 function rowProjection(a,{slot=1,server,catalog,now=Date.now(),csrf='',blocked=false,youtubeRegions=[]}={}){
  const M=root.DashboardModel,C=root.Card;
  const finite=v=>typeof v==='number'&&Number.isFinite(v);
  const lifecycle=M.lifecycle(a),old=M.resourcesOld(a,now);
  const name=a.name||a.state?.hostname||'未命名 VPS',uptime=lifecycle==='paused'?'暂停':lifecycle==='offline'?`离线 ${Math.floor(Math.max(0,now-(a.last_seen||now))/60000)} 分钟`:finite(a.state?.uptime)?`${Math.floor(a.state.uptime/86400)} 天 ${Math.floor(a.state.uptime%86400/3600)} 时`:'等待上报';
  const os=a.state?.os||'',system=/debian/i.test(os)?'Deb':/alpine/i.test(os)?'Alp':/ubuntu/i.test(os)?'Ubu':os.split(' ')[0]||'—';
  const metrics=['cpu_percent','ram_percent','disk_percent'].map(k=>{const v=M.resourcePercent(a,k),tone=C.ringTone(v,old);return {tone,fill:tone==='unknown'?0:Math.max(0,Math.min(100,v)),text:tone==='unknown'?'—':Number(v.toFixed(1))+'%'};});
  const flags=M.flags(a,server,now),diskAlert=M.diskAlertState?M.diskAlertState(a,now):{active:[],last:null,count30d:0,iconTone:M.diskTone(a,now)};
  const diskTone=diskAlert.iconTone;
  const capacityAlert=M.diskUsageAlert(a,now);
  for(const [index,metric] of metrics.entries()){
   if(index===2){
    if(diskTone==='crit'||diskTone==='warn') metric.tone=diskTone;
    else if(capacityAlert) metric.tone=(finite(a.resources?.disk_usage_alert?.percent)&&a.resources.disk_usage_alert.percent>=90)?'crit':'warn';
    else if(metric.fill>=90) metric.tone='warn';
   }else if(metric.fill>=90){
    metric.tone='warn';
   }
  }
  const diskCountText=M.diskCountLabel?M.diskCountLabel(a):(Number.isInteger(a.disk_count)&&a.disk_count>=2?`${a.disk_count} 块`:'');
  const effectiveDiskCount=M.effectiveDiskCounts?M.effectiveDiskCounts(a).count:(Number.isInteger(a.disk_count)?a.disk_count:0);
  const CM=root.CardMetrics;
  const diskTooltip=M.diskTooltipModel?M.diskTooltipModel(a,{old,now,pctText:metrics[2].text,usedText:finite(a.state?.disk_used)&&CM?CM.size(a.state.disk_used,false,true):'',totalText:finite(a.state?.disk_total)&&CM?CM.size(a.state.disk_total,false,true):''}):null;
  metrics[2].diskTone=diskTone;
  metrics[2].capacityAlert=capacityAlert;
  metrics[2].startupDiskFailure=!!a.startup_disk_failure;
  metrics[2].diskCount=effectiveDiskCount>=2?effectiveDiskCount:0;
  metrics[2].diskCountText=diskCountText;
  metrics[2].diskTooltip=diskTooltip;
  const p=a.plan,t=a.dashboard_traffic||{},trafficOld=t.stale||t.quota_state==='expired'||(p?.traffic_mode&&!t.known),used=p?.usage_bytes,quota=p?.quota_bytes;
  let traffic={text:'无流量套餐',fill:0,tone:'unknown'};
  if(p?.traffic_mode&&quota==null){
   const scale=C.unlimitedQuota(used),pending=t.quota_state==='pending';
   traffic={...scale,text:`${pending?'周期尚未开始':trafficOld?'数据陈旧':scale.usedText} · 无限`,fill:pending||trafficOld?0:scale.fill,title:pending||trafficOld?'':scale.title};
  }else if(p?.traffic_mode){const percent=finite(used)&&finite(quota)&&quota>0?used/quota*100:null;
   traffic={text:trafficOld?'数据陈旧':t.quota_state==='pending'?'周期尚未开始':!finite(used)?'暂无用量':`${C.sig3(used)} / ${C.sig3(quota)} · ${percent==null?'—':Number(percent.toFixed(1))+'%'}`,fill:trafficOld?0:Math.max(0,Math.min(100,percent||0)),tone:flags.traffic?'warn':trafficOld?'unknown':C.ringTone(percent)};
  }
  const youtube=root.YouTubeStatus.display(a,youtubeRegions,now);
  const due=M.renewal(a),soon=due.type==='due_soon'||due.type==='overdue';
  const renewalLink=soon&&p?.renewal_date&&due.field!=='expiry_date'&&p.renewal_url?root.Management.parseRenewalURL(p.renewal_url).url?.href:'';
  const statusItems=root.StatusRow?root.StatusRow.items(a,{catalog:catalog||root.dashboardData?.catalog?.(),server,warnings:flags,now,score:root.DeviceScores?.forAgent?.(a)}):{medal:null,tags:[],faults:[]};
  return {name,uptime,lifecycle,old,flags,due,diskTone,systemBadges:M.systemBadges(a),statusItems,country:a.country_code||'',countrySource:a.country_source||'',countryHidden:a.country_lookup_enabled===false,system,os,metrics,tx:'↑ '+(old?'—':C.sig3(a.state?.tx_rate,true)),rx:'↓ '+(old?'—':C.sig3(a.state?.rx_rate,true)),traffic,latency:rowLatency(a,slot),networkWarning:flags.network,youtube:{text:youtube.code||'—',tone:youtube.regionTone,hidden:a.youtube_check_enabled===false},price:rowPrice(p),renewal:rowRenewal(a,due),renewalLink,dueType:due.type,upgrade:flags.upgrade,outbounds:(a.outbounds?.selectors||[]).map(s=>[s.name,s.current]),disabled:root.Selector.reason(a,csrf)||blocked};
 }
 const api={rowPrice,rowRenewal,rowLatency,rowProjection,SCOPE_ALL,SCOPE_GROUPS,drawerScope,KEY,QUICK,STATUS,STARTUP_DISK_FAILURE_LABEL,ALL_GROUPS,UNGROUPED,AD_FREE,SORTS,SORT_META,SORT_DIR_VERSION,RESORT_INTERVAL_MS,INTERACTION_IDLE_MS,defaultSortDir,sortDirectionHint,NETWORK_SUMMARY_FRESH_MS,defaults,preferences,lifecycle,resourcesOld,resourcePercent,renewal,diskReport,rootDiskDevice,isRootDiskEvent,nonRootDiskDevice,diskAlertState,diskTone,isContainerAgent,effectiveDiskCounts,diskCountLabel,diskMinutes,diskClock,diskEventBadgeLabel,diskEventReasonText,diskEventHeadline,diskCapacityAlertLine,diskTooltipModel,diskUsageAlert,diskFaults,diskHints,diskTime,lostContactDays,isRebootTimeoutOffline,systemBadges,flags,aggregate,active,matches,select,createOrder,comparator};if(typeof module==='object'&&module.exports)module.exports=api;else root.DashboardModel=api;
})(globalThis);
