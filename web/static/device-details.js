/* Persistent overview/management nodes. Server fields retain their original meanings. */
(function(root){
 'use strict';
 const upgradeFailureReasons={
  stage_failed:'安装新版本文件失败',install_failed:'安装新版本文件失败',
  restart_failed:'新版本启动后没有恢复正常',health_timeout:'新版本启动后没有恢复正常',
  rollback_failed:'回滚未能确认，请检查机器',updater_restarted:'升级过程中升级服务重启',
  unsupported_platform:'当前系统不支持',
 };
 function upgradeFailureReason(code){
  if(typeof code!=='string'||!code)return '升级失败';
  if(code.startsWith('download_'))return '下载失败或太慢';
  if(/^(checksum|release_metadata|candidate)_/.test(code))return '新版本文件校验不通过';
  if(Object.hasOwn(upgradeFailureReasons,code))return upgradeFailureReasons[code];
  return `升级失败（原因代码：${Array.from(code).slice(0,64).join('')}）`;
 }
 function create({document:doc=root.document,actions,egress,country,edit,renew,saveCountry,canWrite,organization=()=>{},organizationText=()=>'',youtubeRegions=()=>[],saveYouTubeRegion=()=>'',canSaveYouTubeRegion=()=>false,youtubeError=()=>'',serverNow=()=>null,setDetailCheck=()=>'',canEditAgentControl=()=>false,acknowledgeDiskFault=()=>{},diskAckError=()=>'',deleteAgent=()=>{},canDeleteAgent=()=>false,reattachAgent=()=>{},canReattachAgent=()=>false,deleteOnlineMessage=''}){
  const el=(t,c='',text)=>{const n=doc.createElement(t);n.className=c;if(text!=null)n.textContent=text;return n;};
  const overview=el('div','details-overview'),management=el('div','details-management'),metrics=el('div','details-metrics'),grid=el('div','details-grid');
  overview.append(metrics,grid);
  const values={};let current=null;
  const value=(key,parent)=>{const n=el('span');values[key]=n;parent.append(n);return n;};
  const button=(label,action,key)=>{const n=el('button','',label);n.type='button';if(key)n.dataset.focusKey=key;n.addEventListener('click',()=>action(n));return n;};
  function section(title,parent=grid){const n=el('section','details-box'),h=el('div','details-box-head');h.append(el('h2','',title));n.append(h);parent.append(n);return {n,h};}
  function fact(box,label,key){const row=el('div','details-fact');row.append(el('span','details-label',label));value(key,row);box.n.append(row);}
  const tiles=['CPU','内存','磁盘','下行','上行'].map((label,i)=>{const n=el('div','details-box details-metric');n.append(el('span','details-label',label));const main=value('metric'+i,n),sub=value('sub'+i,n);main.className='metric-value';sub.className='details-note';metrics.append(n);return n;});
  const plan=section('套餐与续费');plan.n.dataset.tabletOverview='plan';
  const editButton=button('编辑',n=>edit(current,n),'detail-plan');plan.h.append(editButton);
  fact(plan,'价格','price');values.price.className='details-price';fact(plan,'带宽','bandwidth');fact(plan,'下次续费','renewal');const renewal=button('续费…',n=>renew(current,n),'detail-renewal');values.renewal.parentNode.append(renewal);fact(plan,'到期日','expiry');
  fact(plan,'续费网址','renewalURL');values.renewalURL.className='details-renewal-url';values.renewalURL.parentNode.hidden=true;
  const traffic=section('流量');traffic.n.dataset.tabletOverview='traffic';
  const quota=button('编辑配额',n=>edit(current,n,'quota'),'detail-quota');traffic.h.append(quota);value('usage',traffic.n);
  const track=el('div','details-progress'),fill=el('span');track.append(fill);traffic.n.append(track);value('cycle',traffic.n).className='details-note';fact(traffic,'设备累计','total');value('coverage',traffic.n).className='details-note';
  const network=section('网络地址');network.n.append(egress.addresses);fact(network,'出口地区','country');
  const system=section('系统');fact(system,'磁盘检测','diskHealth');fact(system,'系统名','os');fact(system,'主机名','hostname');fact(system,'配置','config');values.config.className='details-config';fact(system,'Agent','version');fact(system,'最近上报','seen');
  const diskStatus=el('span','details-disk-status'),diskMeta=el('span','details-note');
  const diskAck=button('知道了',()=>acknowledgeDiskFault(current),'detail-disk-ack');diskAck.className='disk-fault-ack';
  const diskFeedback=el('span','details-note');diskFeedback.setAttribute('aria-live','polite');
  const diskLine=el('span','details-disk-line');diskLine.append(diskStatus,diskAck);
  values.diskHealth.className='details-disk-health';values.diskHealth.append(diskLine,diskMeta,diskFeedback);
  const osName=el('span'),osFailure=el('span','disk-os-failed');values.os.append(osName,osFailure);
  // Management is a settings list: Agent, checks, system checks, danger, then the folded "more".
  const agentGroup=section('Agent',management),checks=section('检测',management);
  const systemSlot=el('div','details-system-slot');management.append(systemSlot);
  const danger=section('危险操作',management);danger.n.classList.add('details-danger');
  const reattachButton=button('重新接入',n=>reattachAgent(current,n),'detail-reattach-agent');
  reattachButton.className='reattach-agent-btn';
  function row(box,title,key,control){const n=el('div','details-action-row'),left=el('div');left.append(el('strong','',title));value(key,left).className='details-note';n.append(left);if(control)n.append(control);box.n.append(n);return n;}
  function checkSwitch(row,title,check,field,group,options={}){
   const head=row.firstElementChild,label=el('label','pe-switch'),input=el('input'),feedback=el('span','details-note');
   input.type='checkbox';input.dataset.focusKey='detail-'+check+'-switch';
   feedback.setAttribute('aria-live','polite');
   label.append(input,el('span','',title));head.firstElementChild.replaceWith(label);head.append(feedback);row.classList.add('has-switch');
   let saving=false;
   function update(a){
    const checked=options.read?options.read(a):a[field]!==false;
    const extraDisabled=options.disabled?options.disabled(a):false;
    input.checked=Boolean(checked);
    input.disabled=saving||extraDisabled||!canEditAgentControl(a,group);
   }
   input.addEventListener('change',async()=>{
    const agent=current;
    const wasFocused=doc.activeElement===input;
    saving=true;input.disabled=true;text(feedback,'');
    try{text(feedback,await setDetailCheck(agent,check,input.checked));}
    finally{saving=false;update(current);if(wasFocused&&!input.disabled&&doc.activeElement===doc.body)input.focus({preventScroll:true});}
   });
   return update;
  }
  row(agentGroup,'升级','upgrade',actions.upgrade).dataset.upgradeRegion='';
  const sampleRow=row(agentGroup,'系统信息','sample');sampleRow.hidden=true;
  const organizationButton=button('编辑',n=>organization(current,n),'detail-organization');organizationButton.setAttribute?.('aria-label','编辑分组和标签');row(agentGroup,'分组和标签','organization',organizationButton);
  const reattachRow=row(agentGroup,'重新接入（保留历史）','reattach',reattachButton);reattachRow.classList.add('details-reattach');
  const region=el('div','details-region'),select=el('select');select.setAttribute('aria-label','出口地区手动覆盖');select.dataset.focusKey='detail-country';
  const catalog=root.Management.countries();select.append(Object.assign(el('option','','使用自动识别'),{value:''}));for(const c of catalog)select.append(Object.assign(el('option','',c.zh+' '+c.code),{value:c.code}));
  select.addEventListener('change',()=>saveCountry(current,select.value));region.append(select,country);
  const iprow=row(checks,'公网 IP 检测','egress',egress.controls),switchLabel=egress.controls.querySelector('.pe-switch');if(switchLabel){switchLabel.querySelector('span').textContent=' 公网 IP 检测';iprow.children[0].querySelector('strong').hidden=true;iprow.children[0].prepend(switchLabel);iprow.classList.add('has-switch');}
  const updateCountrySwitch=checkSwitch(row(checks,'出口地区','countryManage',region),'出口地区','country','country_lookup_enabled','country');
  const youtubeControls=el('div','details-region');
  const youtubeSelect=el('select');youtubeSelect.setAttribute('aria-label','YouTube 手动地区');youtubeSelect.dataset.focusKey='detail-youtube-region';
  youtubeSelect.append(Object.assign(el('option','','自动'),{value:''}));
  for(const c of catalog)youtubeSelect.append(Object.assign(el('option','',c.zh+' '+c.code),{value:c.code}));
  const youtubeFeedback=el('span','details-note details-youtube-feedback');youtubeFeedback.setAttribute('aria-live','polite');
  let savingYouTube=false;
  youtubeSelect.addEventListener('change',async()=>{
   savingYouTube=true;
   youtubeSelect.disabled=true;
   youtubeFeedback.textContent='正在保存…';
   youtubeSelect.value=await saveYouTubeRegion(current,youtubeSelect.value);
   savingYouTube=false;
  });
  youtubeSelect.addEventListener('blur',()=>{
   if(!savingYouTube)youtubeSelect.value=current?.google_status?.manual_region||'';
  });
  youtubeControls.append(youtubeSelect,actions.google,youtubeFeedback);
  const youtubeRow=row(checks,'YouTube 检测','google',youtubeControls);
  const updateYouTubeSwitch=checkSwitch(youtubeRow,'YouTube 检测','youtube','youtube_check_enabled','google');
  actions.googleFeedback.classList?.add('details-row-feedback');youtubeRow.firstElementChild.append(actions.googleFeedback);
  const benchmarkRow=row(checks,'性能测试','benchmark');benchmarkRow.classList.add('details-switch-only');benchmarkRow.dataset.checkRow='benchmark';
  const updateBenchmarkSwitch=checkSwitch(benchmarkRow,'性能测试','benchmark','benchmark_enabled','management',{
   read:a=>(a?.management?.benchmark_enabled??a?.hardware?.benchmark?.enabled)!==false,
  });
  const sysUpdateRow=row(checks,'允许面板安装系统更新和重启','systemUpdate');sysUpdateRow.classList.add('details-switch-only');sysUpdateRow.dataset.checkRow='system-update';
  const updateSystemUpdateSwitch=checkSwitch(sysUpdateRow,'允许面板安装系统更新和重启','system-update','system_update_allowed','system_update',{
   read:a=>Boolean(a?.system_update?.capability==='available'&&a?.system_update?.allowed===true),
   disabled:a=>a?.system_update?.capability!=='available',
  });
  const sinceRow=row(checks,'设备累计流量','since',actions.reset);
  actions.resetFeedback.classList?.add('details-row-feedback');sinceRow.firstElementChild.append(actions.resetFeedback);
  const deleteControl=el('span','details-delete-control');
  const deleteButton=button('彻底删除',n=>deleteAgent(current,n),'detail-delete-agent');
  deleteButton.className='delete-agent';
  const deleteLocalNote=el('span','details-note details-server-local-note','Server 本机，不能删除');
  deleteLocalNote.hidden=true;
  deleteControl.append(deleteButton,deleteLocalNote);
  row(danger,'暂停监控','pause',actions.pause);
  row(danger,'撤销 Agent','revoke',actions.remove);
  const deleteRow=row(danger,'删除设备','delete',deleteControl);
  deleteRow.dataset.deleteRow='';
  const more=el('details','details-more'),summary=el('summary','','更多');more.append(summary,actions.history);management.append(more);
  const time=(v,dateOnly=false)=>{if(!v)return '未知';const d=new Date(v),pad=n=>String(n).padStart(2,'0');return (d.getFullYear()!==new Date().getFullYear()?d.getFullYear()+'-':'')+pad(d.getMonth()+1)+'-'+pad(d.getDate())+(dateOnly?'':' '+pad(d.getHours())+':'+pad(d.getMinutes()));};
  const bytes=(v,binary=false)=>v==null?'—':root.CardMetrics?.size?.(v,binary)||format(v,binary);
  function format(v,binary){let n=Number(v),i=0;const units=binary?['B','KiB','MiB','GiB','TiB']:['B','KB','MB','GB','TB'],base=binary?1024:1000;while(n>=base&&i<4){n/=base;i++;}return Number(n.toFixed(i&&n<10?2:i&&n<100?1:0))+' '+units[i];}
  const countryName=(code)=>catalog.find(c=>c.code===code)?.zh||code||'未知';
  const set=(key,text)=>{if(values[key].textContent!==text)values[key].textContent=text;};
  const text=(node,value)=>{if(node.textContent!==value)node.textContent=value;};
  function updateDisk(a){
   const model=root.DashboardModel,s=a.state||{},now=Date.now(),h=model?.diskReport(a,now),d=h?.disk;
   const alertState=model?.diskAlertState?model.diskAlertState(a,now):{active:[],last:null,iconTone:model?.diskTone(a,now)||''};
   const tone=alertState.iconTone||'';
   const faults=tone==='crit'?model.diskFaults(d,{now}):[];
   const hints=(d?.reasons||[]).filter(r=>r!=='unwritable'||tone!=='crit').map(r=>model.diskHints[r]).filter(Boolean);
   let status=s.host_health?'检测数据已过期':s.hostname?'需升级 Agent':'尚未检测',meta=[];
   if(alertState.active.length&&model?.diskEventHeadline){
    status=alertState.active.map(ev=>model.diskEventBadgeLabel(ev,a,now)).join(' · ');
    meta.push(model.diskEventHeadline(alertState.active[0],a,{active:true,now}));
   }else if(alertState.last&&model?.diskEventHeadline){
    status=model.diskEventHeadline(alertState.last,a,{active:false,now});
   }else if(d){
    status=tone==='crit'?['异常',...faults].join(' · '):tone==='warn'?`曾出错 · ${model.diskTime(h.last_fault_at)}`:d.container?'部分支持（容器）':d.status==='ok'?`正常 · ${root.Card.agoText(d.checked_at)}检查`:hints.length?'检测受限':'等待检测';
    if(tone==='crit'&&h.first_fault_at){
     const minutes=Math.max(0,Math.floor((now-h.first_fault_at)/60000));
     meta.push(`${model.diskTime(h.first_fault_at).slice(-5)} 起，已持续 ${minutes<1?'不到 1 分钟':minutes+' 分钟'}`);
    }
   }
   if(d){
    for(const fs of d.filesystems||[]){
     if(fs.ext4_errors!=null)meta.push(`${fs.scope==='data'?'数据分区':'根分区'} ext4 错误记录 ${fs.ext4_errors} 次`);
     if(fs.scsi_errors!=null)meta.push(`SCSI 错误记录 ${fs.scsi_errors} 次${fs.scsi_state?'（'+fs.scsi_state+'）':''}`);
    }
    meta.push(...hints);
   }
   diskStatus.dataset.tone=tone;text(diskStatus,status);text(diskMeta,meta.join(' · '));
   const hasNewAlert=Boolean(a.disk_alert&&typeof a.disk_alert==='object');
   diskAck.hidden=hasNewAlert||tone!=='warn';diskAck.disabled=!canEditAgentControl(a,'disk');
   text(diskFeedback,!hasNewAlert&&tone==='warn'?diskAckError(a):'');
   text(osName,s.os||'—');osFailure.hidden=!s.host_health?.os_read_failed;
   text(osFailure,s.os?'读取失败，显示上次的值':'读取失败');
   tiles[2].className='details-box details-metric'+(tone==='crit'?' disk-health-critical':'');
   values.sub2.className='details-note'+(tone==='crit'?' disk-fault-text':'');
   if(tone==='crit')set('sub2',alertState.active.length&&model?.diskEventBadgeLabel?alertState.active.map(ev=>model.diskEventBadgeLabel(ev,a,now)).join(' · '):`⚠ ${faults.join(' · ')}`);
  }
  function update(a,target=null,serverBuild=null){current=a;const s=a.state||{},p=a.plan||{},old=!a.online||a.disabled_at||s.stale,valid=v=>!old&&v!=null;
   set('organization',organizationText(a));organizationButton.disabled=!canWrite(a);
   const percent=v=>v==null?'—':Number(v).toFixed(Number(v)>=10?0:1)+'%';
   [s.cpu_percent,s.ram_percent,s.disk_percent].forEach((v,i)=>set('metric'+i,valid(v)?percent(v):'—'));
   set('sub0',old?'暂无数据':`负载 ${s.load1==null?'—':s.load1.toFixed(2)} · steal ${percent(s.cpu_steal_percent)}`);
   set('sub1',old?'暂无数据':`${s.ram_used==null?'—':format(s.ram_used,true)} / ${s.ram_total?format(s.ram_total,true):'—'}`);set('sub2',old?'暂无数据':`${s.disk_used==null?'—':format(s.disk_used,true).replace(/ [A-Za-z]+$/,'')} / ${s.disk_total?format(s.disk_total,true):'—'}`);
   updateDisk(a);
   [s.rx_rate,s.tx_rate].forEach((v,i)=>{set('metric'+(i+3),valid(v)?format(v,false)+'/s':'—');set('sub'+(i+3),old?'暂无数据':'');values['sub'+(i+3)].hidden=!old;});
   set('price',p.renewal_price?`${p.currency||''} ${p.currency==='USD'?'$':''}${p.renewal_price} / ${{monthly:'月',quarterly:'季',semiannual:'半年',yearly:'年',once:'一次性'}[p.renewal_price_period]||'未设周期'}`:'未设置');
   set('bandwidth',p.bandwidth_value?`${p.bandwidth_value} ${p.bandwidth_unit}`:'未设置');
   let relative='';if(p.renewal_date){try{const today=new Intl.DateTimeFormat('en-CA',{timeZone:p.timezone||'UTC',year:'numeric',month:'2-digit',day:'2-digit'}).format(new Date());const days=Math.round((Date.parse(p.renewal_date)-Date.parse(today))/86400000);if(Number.isFinite(days))relative=days===0?'今天':days>0?`${days} 天后`:`已过 ${-days} 天`;}catch{}}
   values.renewal.replaceChildren(el('strong','',p.renewal_date||'未设置'),el('span','details-note',relative));set('expiry',p.expiry_date||'未设置');
   values.renewalURL.parentNode.hidden=!p.renewal_url;
   set('renewalURL',p.renewal_url||'');values.renewalURL.title=p.renewal_url||'';
   const view=root.Card.trafficView(a,{old:Boolean(old)}),days=root.Card.cycleDays(p,Date.now());
   values.usage.className='details-usage';values.usage.replaceChildren();const usageLeft=el('span');usageLeft.append(el('strong','',format(p.usage_bytes||0,false)),el('span','',` / ${p.quota_bytes==null?'不限流量':format(p.quota_bytes,false)} 本周期`));values.usage.append(usageLeft);
   if(p.quota_bytes)values.usage.append(el('span','details-note',(Number(p.usage_bytes||0)/p.quota_bytes*100).toFixed(1)+'%'));if(!p.traffic_mode)values.usage.textContent='未开启流量统计';
   track.hidden=!p.traffic_mode||p.quota_bytes==null;fill.style.width=p.quota_bytes?Math.max(0,Math.min(100,Number(p.usage_bytes||0)/p.quota_bytes*100))+'%':'0%';
   set('cycle',`${root.Card.resetText(p)}${days?` · 第 ${days.day}/${days.total} 天`:''}${p.traffic_mode?' · '+({sum:'计下行 + 上行',rx:'只计下行',tx:'只计上行'}[p.traffic_mode]||''):''}`);
   values.total.replaceChildren();if(a.traffic)values.total.append(el('span','details-down','↓ '+format(a.traffic.rx_total,false)),el('span','details-up','↑ '+format(a.traffic.tx_total,false)),el('span','details-note',a.traffic.started_at?'自 '+time(a.traffic.started_at,true):'自接入起'));else set('total','—');
   set('coverage','');if(p.usage_status==='calibrated')values.usage.title='已按服务商校准';else{values.usage.title='';values.usage.removeAttribute?.('title');}
   const regionText=p.country_code_override?`${countryName(p.country_code_override)} ${p.country_code_override} · 手动设置`:(a.country_code?`${countryName(a.country_code)} ${a.country_code}`:'未知');
   region.hidden=a.country_lookup_enabled===false;
   set('country',region.hidden?'检测已关闭':regionText);set('countryManage',region.hidden?'检测已关闭':regionText+(!p.country_code_override&&a.country_code?' · 自动识别':''));
   if(select!==doc.activeElement)select.value=p.country_code_override||'';select.disabled=region.hidden||!canWrite(a);
   updateCountrySwitch(a);
   set('hostname',s.hostname||'—');set('config',`${s.cpu_cores?s.cpu_cores+' 核':'核心数未知'} · ${s.ram_total?format(s.ram_total,true):'—'} 内存 · ${s.disk_total?format(s.disk_total,true):'—'} 磁盘 · ${s.swap_total==null?'—':format(s.swap_total,true)} Swap`);
   if(a.server_local){
    actions.upgrade.disabled=true;
    actions.upgrade.title='随 Server 一起升级';
    values.version.replaceChildren(el('span','',a.version||'—'));
    set('upgrade',(a.version||'—')+' · 随 Server 一起升级');
   }else{
    actions.upgrade.disabled=actions.upgrade.disabled||!target?.supported;
    const healthCode=root.AgentState?.updaterHealthReason(a.updater_health);
    const targetReason=root.AgentState?.upgradeReasonDisplay(target,a)||target?.reason||'暂时不能升级';
    const noteCode=healthCode||(targetReason.includes('升级服务排查文档')?target?.reason_code:'');
    const upgrade=target?.supported?`可升级到 ${target.version}`:'';values.version.replaceChildren(el('span','',a.version||'—'));if(upgrade)values.version.append(el('span','details-upgrade-badge',upgrade));
    let upgradeText=healthCode==='updater_unsupported'?'':(a.version||'—')+(target?' → '+target.version+(target.supported?'':target.reason_code===noteCode?'':' · '+targetReason):' · '+(a.online?'读取中…':'机器离线'));
    if(a.upgrade?.status==='downloading'){
     upgradeText+=(upgradeText?' · ':'')+'正在下载新版本';
    }
    set('upgrade',upgradeText);
    if(noteCode){const note=el('span','details-note');note.style.display='block';root.AgentState.appendUpgradeReason(note,{reason_code:noteCode},serverBuild,a);values.upgrade.append(note);}
    const failure=a.upgrade;
    if(failure?.status==='succeeded'&&typeof failure.failure_message==='string'&&failure.failure_message.startsWith('管理脚本未更新：')){
     values.upgrade.append(el('span','details-note details-upgrade-failure',failure.failure_message));
    }
    if(failure?.status==='failed'||failure?.status==='rolled_back'){
     const prefix=failure.status==='rolled_back'?'上次升级失败，已恢复原版本：':'上次升级失败：';
     const note=el('span','details-note details-upgrade-failure',prefix+upgradeFailureReason(failure.failure_code));
     if(failure.failure_code==='rollback_failed'){
      const link=el('a','','升级服务排查文档');
      link.href=root.AgentState.updaterTroubleshootingURL(serverBuild);link.target='_blank';link.rel='noopener noreferrer';
      note.append(el('span','',' · '),link);
     }
     values.upgrade.append(note);
    }
   }
   set('seen',a.last_seen?time(a.last_seen)+':'+String(new Date(a.last_seen).getSeconds()).padStart(2,'0'):'未知');values.config.title=values.config.textContent;values.sample.title='';values.since.title=a.traffic?.started_at?new Date(a.traffic.started_at).toLocaleString():'';values.seen.title=a.last_seen?new Date(a.last_seen).toLocaleString():'';set('sample','');const egressNext=a.public_egress_check?.next_check_at?'下次 '+time(a.public_egress_check.next_check_at):'';set('egress',egressNext);values.egress.hidden=!egressNext;
   const hasBenchmark=Boolean(a.hardware||(a.management&&Object.hasOwn(a.management,'benchmark_enabled')));
   benchmarkRow.hidden=!hasBenchmark;
   if(hasBenchmark){
    set('benchmark','');values.benchmark.hidden=true;
    updateBenchmarkSwitch(a);
   }
   const suCap=a.system_update?.capability;
   const showSysUpdate=Boolean(a.system_update&&suCap&&suCap!=='unsupported');
   sysUpdateRow.hidden=!showSysUpdate;
   if(showSysUpdate){
    const suNote=suCap==='needs_setup'?'需先在机器上以 root 运行 404-probe-install setup-root-collector':'';
    set('systemUpdate',suNote);values.systemUpdate.hidden=!suNote;
    updateSystemUpdateSwitch(a);
   }
   const sinceText=a.traffic?.started_at?'从 '+time(a.traffic.started_at,true)+' 起':(a.traffic?'自接入起':'');
   set('since',sinceText);values.since.hidden=!sinceText;set('pause','');values.pause.hidden=true;set('revoke','面板不再接收数据，历史保留');values.revoke.title='';values.revoke.removeAttribute?.('title');
   reattachRow.hidden=Boolean(a.revoked);
   set('reattach','重装系统或换机器后用');
   reattachButton.disabled=!canReattachAgent(a);
   const isServerLocal=Boolean(a.server_local);
   const remoteUninstall=a.delete_mode==='remote_uninstall';
   deleteRow.hidden=Boolean(a.revoked);
   if(isServerLocal){
    set('delete','');
    deleteButton.hidden=true;
    deleteLocalNote.hidden=false;
    deleteControl.title=deleteButton.title='';
   }else{
    deleteLocalNote.hidden=true;
    deleteButton.hidden=false;
    text(deleteButton,remoteUninstall?'卸载并删除':'彻底删除');
    set('delete',remoteUninstall?'Agent 自动卸载，并删除面板数据':'只删除面板数据');
    deleteButton.disabled=!canDeleteAgent(a);
    deleteControl.title=deleteButton.title='';
   }
   const youtubeName=code=>code==='EU'?'欧盟 EU':countryName(code)+' '+code;
   set('google',root.YouTubeStatus.summary(a,youtubeRegions(),youtubeName,time));
   youtubeControls.hidden=actions.googleFeedback.hidden=a.youtube_check_enabled===false;
   updateYouTubeSwitch(a);
   if(!savingYouTube&&youtubeSelect!==doc.activeElement)youtubeSelect.value=a.google_status?.manual_region||'';
   youtubeSelect.disabled=savingYouTube||!canSaveYouTubeRegion(a);
   text(youtubeFeedback,savingYouTube?'正在保存…':youtubeError(a));
   [editButton,quota,renewal].forEach(n=>{n.disabled=!canWrite(a);});
  }
  return {overview,management,systemSlot,update};
 }
 const api={create};if(typeof module!=='object'||!module.exports)root.DetailSummary=api;
})(globalThis);

/* One native dialog, independent of card remounts. History never follows SSE. */
(function(root) {
  'use strict';
  const colorToken=name=>globalThis.getComputedStyle?.(globalThis.document?.documentElement)?.getPropertyValue('--color-'+name).trim()||'';

  const H=root.ResourceHistory||(typeof require==='function'?require('./resource-history.js'):null);
  const C=root.NetworkQualityCore||(typeof require==='function'?require('./network-quality-core.js'):null);
  const outageReasons = {
    panel_reboot: ['面板里点的重启', '', 'plain'],
    shutdown: ['正常关机', '关机前有正常停止的记录', 'plain'],
    power_loss: ['突然断电或死机', '没有正常关机的记录', 'danger'],
    host_reboot: ['机器重启过', '升级 Agent 后才能看出是关机还是断电', 'plain'],
    agent_stopped: ['Agent 停过', '机器没有重启', 'warning'],
    network: ['断网', '机器一直在运行', 'warning'],
    reattached: ['没有原因', '重新接入前的运行信息不可用', 'muted'],
    paused_before_recovery: ['没有原因', '暂停监控前没有恢复', 'muted'],
  };

  function outageDuration(ms) {
    const minutes = Math.floor(ms / 60000);
    if (!minutes) return ms ? '不到 1 分钟' : '0 分钟';
    const parts = [[Math.floor(minutes / 1440), '天'], [Math.floor(minutes / 60) % 24, '小时'], [minutes % 60, '分钟']];
    return parts.filter(([value]) => value).map(([value, unit]) => value + ' ' + unit).join(' ');
  }

  function createOutageHistory({el, button, read, cached, shortTime}) {
    const node = el('section', 'details-box details-outages');
    const heading = el('div', 'details-box-head');
    const title = el('h2', '', '离线记录');
    title.id = 'details-outages-title';
    node.setAttribute('aria-labelledby', title.id);
    heading.append(title, el('small', 'details-note', '近 30 天'));
    const summary = el('div', 'details-outage-summary');
    const feedback = el('span');
    feedback.setAttribute('role', 'status');
    const retry = button('重试', () => load(), 'details-outage-link');
    const list = el('div');
    list.id = 'details-outage-list';
    const footer = el('div', 'details-outage-footer');
    const toggle = button('查看全部', () => { expanded = !expanded; render(); }, 'details-outage-link');
    toggle.setAttribute('aria-controls', list.id);
    const brief = el('span'), panel = el('span');
    footer.append(toggle, brief, panel);
    node.append(heading, summary, list, footer);

    let id = null, lifecycle = '', request = null, nextUpdate, value = null, expanded = false;
    function row(outage) {
      const {started_at: start, ended_at: end, duration_ms: duration, reason} = outage;
      const ongoing = end === null;
      const endText = ongoing ? '现在' : new Date(end).toDateString() === new Date(start).toDateString() ?
        shortTime(end).slice(-5) : shortTime(end);
      const [label, note, tone] = ongoing ? ['还没恢复', '恢复后才能判断原因', 'danger'] :
        outageReasons[reason] || ['没有原因', '升级到新版以前的记录', 'muted'];
      const element = el('div', 'details-outage-row');
      const cause = el('span', 'details-outage-cause');
      cause.append(el('span', 'details-outage-' + tone, label));
      if (note) cause.append(el('small', 'details-note', note));
      const elapsed = ongoing ? (duration < 60000 ? '已持续不到 1 分钟' : '已 ' + outageDuration(duration)) : outageDuration(duration);
      element.append(el('span', '', shortTime(start) + ' — ' + endText), el('span', '', elapsed), cause);
      return element;
    }
    function render() {
      const {count, total_ms: total, details, short_count: short, panel_count: panelCount} = value;
      const empty = !details.length && !short && !panelCount;
      summary.replaceChildren();
      if (empty) summary.textContent = '没有离线过';
      else summary.append('离线 ', el('strong', '', count), ' 次，共 ', el('strong', '', outageDuration(total)));
      list.replaceChildren(...(expanded ? details : details.slice(0, 5)).map(row));
      toggle.hidden = details.length <= 5;
      toggle.textContent = expanded ? '收起' : '查看全部';
      toggle.setAttribute('aria-expanded', String(expanded));
      brief.textContent = short ? '另有 ' + short + ' 次不到 1 分钟' : '';
      brief.hidden = !short;
      panel.textContent = panelCount ? '面板自己停过 ' + panelCount + ' 次，没算在内' : '';
      panel.hidden = !panelCount;
      footer.hidden = toggle.hidden && brief.hidden && panel.hidden;
    }
    function status(text, failed = false) {
      summary.replaceChildren(feedback, retry);
      feedback.textContent = text;
      retry.hidden = !failed;
      list.replaceChildren();
      footer.hidden = true;
    }
    async function load() {
      clearTimeout(nextUpdate);
      request?.abort();
      const controller = new AbortController();
      request = controller;
      if (!value) status('正在读取…');
      try {
        const data = await read(id, controller.signal);
        if (request !== controller) return;
        if (!Array.isArray(data?.details)) throw new Error('invalid outage response');
        value = data;
        render();
        if (data.offline) nextUpdate = setTimeout(load, 60000);
      } catch {
        if (request !== controller) return;
        if(value)return;
        value = null;
        status('读取失败', true);
      } finally {
        if (request === controller) request = null;
      }
    }
    return {
      node,
      show(agent) {
        if (!agent) return;
        const next = agent.revoked ? 'revoked' : agent.disabled_at ? 'paused' : agent.online ? 'online' : 'offline';
        if (id === agent.agent_id && lifecycle === next) return;
        if (id !== agent.agent_id) {
          value = cached(agent.agent_id)||null;
          expanded = false;
        }
        id = agent.agent_id;
        lifecycle = next;
        if(value)render();
        void load();
      },
      clear() {
        clearTimeout(nextUpdate);
        request?.abort();
        request = null;
        id = null;
        value = null;
      },
    };
  }

  function create({document:doc=root.document,state=root.AgentState,agents,coordinator,fetcher=(...args)=>root.fetch(...args),
    unauthorized=()=>root.location.assign('/login'),Plot,Resize=root.ResizeObserver,
    management=()=>null,overview=()=>null,serverNow=()=>null,upgradeTargets=()=>{},resourceFacts=()=>[],identity=()=>null,hydrate=()=>{},conceal=()=>{},
    acknowledgeSecurityBaseline=null,securityBaselineFeedback=()=>'',readSecurityBaseline=null,
    acknowledgeDiskFault=null,diskAckError=()=>'',readDiskEvents=null,readOutages=null,cachedOutages=()=>null,canEditDisk=null,
    requestBenchmark=null,openSystemUpdate=null,openReboot=null,onTabChange=()=>{},canWrite=()=>false,
    attentionReasons=()=>[],tabletOverview=null,backLabel=()=>'设备',isTargetCurrent=null,onNavigateNetwork=null,onNavigateOutbounds=null}={}) {
    const dialog=doc.querySelector('#device-details'),owner={},panes={},tabs={},shell=root.DialogShell?.attach(dialog,{decorate:false,read:()=>[from.value,to.value],requestClose:()=>close()});
    let current=null,tab='overview',origin=null,scroll=null,overflow='',serial=0,loading=false,pending=false,dead=false,opened=false;
    let embedded=false;
    let pushedHistory=false,historySerial=0,activeHistoryToken='';
    const nextHistoryToken=()=>typeof root.crypto?.randomUUID==='function'?root.crypto.randomUUID():`${Date.now()}-${Math.random().toString(36).slice(2)}-${++historySerial}`;
    const readMobileDetails=()=>{const md=root.history?.state?.mobileDetails;return md&&typeof md==='object'&&md.id&&md.token?md:null;};
    let query={hours:1},data=null,error='',metric='traffic',plot=null,resize=null,tap=null,plots=[],selected=0,savedCustom=['',''];
    const el=(tag,cls,text)=>{const n=doc.createElement(tag);if(cls)n.className=cls;if(text!=null)n.textContent=text;return n;};
    const button=(text,action,cls='')=>{const n=el('button',cls,text);n.type='button';n.addEventListener('click',action);return n;};
    const mobileBack=el('button','m-back');mobileBack.type='button';mobileBack.setAttribute('aria-label','返回');
    const backArrow=el('span','m-back-arrow');backArrow.setAttribute('aria-hidden','true');
    const mobileBackText=el('span','','设备');
    mobileBack.append(backArrow,mobileBackText);
    mobileBack.addEventListener('click',()=>close());
    const mobileWhy=el('div','m-why');mobileWhy.hidden=true;
    const mobileGo=el('div','m-go');
    const tabletSections=['network','outbounds'].map((key,i)=>{
      const section=el('section','details-box'), head=el('header','details-box-head'), content=el('div');
      section.dataset.tabletOverview=key;
      head.append(el('h2','',i?'出站':'网络'),button(i?'打开画布':'看曲线',()=>{
        const id=current;
        if(i)onNavigateOutbounds?.(id);else onNavigateNetwork?.(id);
      }));
      section.append(head,content);
      return {section,content};
    });
    const goNetBtn=button('网络状态',()=>{const id=current;if(!id)return;if(isTargetCurrent?.('network',id)){close({restoreFocus:false});return;}close({restoreFocus:false,replaceHistory:true});onNavigateNetwork?.(id);},'m-btn');
    goNetBtn.dataset.mGo='network';
    const goObBtn=button('切换出站',()=>{const id=current;if(!id)return;if(isTargetCurrent?.('outbounds',id)){close({restoreFocus:false});return;}close({restoreFocus:false,replaceHistory:true});onNavigateOutbounds?.(id);},'m-btn');
    goObBtn.dataset.mGo='outbounds';
    mobileGo.append(goNetBtn,goObBtn);
    const header=el('header','details-header'),title=el('h2','','设备详情'),machine=el('div','details-machine');title.id='device-details-title';
    const heading=el('div','details-heading');header.append(heading);heading.append(title,machine);
    const tablist=el('div','details-tabs');tablist.setAttribute('role','tablist');tablist.setAttribute('aria-label','设备详情类别');
    const body=el('div','details-body');
    for(const [key,label]of [['overview','概览'],['resources','资源'],['system','系统'],['hardware','硬件'],['security','安全'],['management','管理']]){
      const b=button(label,()=>activate(key));b.id='details-tab-'+key;b.setAttribute('role','tab');b.setAttribute('aria-controls','details-pane-'+key);tabs[key]=b;tablist.append(b);
      const pane=el('section','details-pane');pane.id='details-pane-'+key;pane.setAttribute('role','tabpanel');pane.setAttribute('aria-labelledby',b.id);panes[key]=pane;body.append(pane);
      b.addEventListener('keydown',e=>{if(!['ArrowLeft','ArrowRight','Home','End'].includes(e.key))return;e.preventDefault();const keys=Object.keys(tabs),i=keys.indexOf(key),next=e.key==='Home'?0:e.key==='End'?keys.length-1:(i+(e.key==='ArrowRight'?1:keys.length-1))%keys.length;activate(keys[next]);tabs[keys[next]].focus();});
    }
    dialog.replaceChildren(mobileBack,header,tablist,body);
    const controls=el('div','details-history-controls'),status=el('p','details-history-status'),note=el('p','details-note','按每分钟平均值统计；缺数据处断开，边缘分钟可能不完整。'),chart=el('div','details-resource-plot'),output=el('output','details-point');
    const hoursButtons=new Map();for(const hours of [1,6,24,168]){const b=button(hours===168?'7 天':hours+' 小时',()=>apply({hours}));hoursButtons.set(hours,b);controls.append(b);}

    const metricSelect=el('select');metricSelect.setAttribute('aria-label','历史指标');for(const [key,spec]of Object.entries(H.metrics)){const option=el('option','',spec.label);option.value=key;metricSelect.append(option);}metricSelect.value=metric;metricSelect.addEventListener('change',()=>{metric=metricSelect.value;renderPlot();});metricSelect.hidden=true;
    const custom=el('form','details-custom'),from=el('input'),to=el('input'),rangeError=el('span','details-range-error');
    from.type=to.type='datetime-local';from.step=to.step='1';from.setAttribute('aria-label','自定义开始时间');to.setAttribute('aria-label','自定义结束时间');
    const label=(text,input)=>{const n=el('label','',text);n.append(input);return n;};const applyButton=el('button','','应用自定义范围');applyButton.type='submit';custom.append(label('开始',from),label('结束',to),applyButton,rangeError);
    custom.addEventListener('submit',e=>{e.preventDefault();try{apply(H.range(from.value,to.value));savedCustom=[from.value,to.value];shell?.markSaved();rangeError.textContent='';}catch(err){rangeError.textContent=err.message;}});
    output.tabIndex=0;output.setAttribute('aria-label','分钟观测详情，左右方向键浏览');output.setAttribute('aria-live','polite');
    output.addEventListener('keydown',e=>{if(!['ArrowLeft','ArrowRight','Home','End'].includes(e.key))return;e.preventDefault();select(e.key==='Home'?0:e.key==='End'?(data?.points.length||1)-1:selected+(e.key==='ArrowLeft'?-1:1));});
    const resourceInfo=el('div','details-resource-facts');panes.resources.append(controls,custom,chart,resourceInfo,output);note.hidden=true;custom.hidden=true;controls.append(button('自定义时间…',()=>{custom.hidden=!custom.hidden;if(!custom.hidden)from.focus();}));controls.append(status);
    function renderResourceFacts(){const a=agents.get(current),s=a?.state||{},size=n=>n==null?'—':Number((n/2**30).toFixed(2))+' GiB',rate=n=>n==null?'—':n===0?'0 B/s':Number((n/1024).toFixed(1))+' KiB/s';const rows=s.disk_total?[["磁盘",`已用 ${size(s.disk_used)} / ${size(s.disk_total)}（${Number(s.disk_percent||0).toFixed(0)}%）　　读 ${rate(s.disk_read_rate)} · 写 ${rate(s.disk_write_rate)} · 最忙 ${Number(s.disk_busy_percent||0).toFixed(1)}%`]]:resourceFacts(a);resourceInfo.hidden=!rows.length;for(let i=0;i<rows.length;i++){let row=resourceInfo.children[i];if(!row){row=el('div');row.append(el('strong'),el('span'));resourceInfo.append(row);}if(row.children[0].textContent!==rows[i][0])row.children[0].textContent=rows[i][0];if(row.children[1].textContent!==rows[i][1])row.children[1].textContent=rows[i][1];}while(resourceInfo.children.length>rows.length)resourceInfo.lastElementChild.remove();}
    function active(key,id=current){return !dead&&dialog.open&&!doc.hidden&&tab===key&&current===id&&agents.has(id);}
    function destroyPlot(){resize?.disconnect();resize=null;for(const p of plots)p.destroy();plots=[];plot=null;chart.replaceChildren();output.textContent='';}
    function release(){serial++;loading=false;coordinator.release(owner);destroyPlot();}
    const hardwarePanel=root.HardwarePanel?.create({
      document:doc,
      serverNow,
      onOpenManagement:()=>activate('management'),
      onRequestBenchmark:id=>requestBenchmark?requestBenchmark(id):Promise.resolve({ok:false}),
      onAcknowledgeDiskFault:a=>acknowledgeDiskFault?acknowledgeDiskFault(a):Promise.resolve({ok:false}),
      diskAckError,
      readDiskEvents,
      canWrite,
      canEditDisk,
    });
    if(hardwarePanel)panes.hardware.append(hardwarePanel.node);
    const baselineCache=new Map(),inventoryOpenState=new Set();
    let pendingScrollTo='';
    body.addEventListener('wheel',()=>{pendingScrollTo='';},{passive:true});
    body.addEventListener('pointerdown',()=>{pendingScrollTo='';});
    function leave(){if(tab==='overview')outageHistory?.clear();if(tab==='resources'){pending=loading;release();}if(tab==='system'){root.SystemChecks?.clearSystemTimers?.();systemIdentity=null;}if(tab==='hardware')hardwarePanel?.destroy();pendingScrollTo='';}
    let titleIdentity = null, securityIdentity = null, systemIdentity = null;
    function updateTitle(){const agent=agents.get(current),s=agent?.state||{};machine.replaceChildren();const mark=identity(agent);if(mark)machine.append(mark);
      const group=el('div','details-identity'),line=el('div','details-title-line'),name=el('strong','',agent?.name||s.hostname||'未命名设备');
      const reason=embedded&&attentionReasons(agent)[0];
      const lifecycle=agent?.revoked?'已撤销':agent?.disabled_at?'已暂停':agent?.online?'在线':'离线';
      name.title=name.textContent;line.append(name,el('span','details-status status-'+(agent?.revoked?'revoked':agent?.disabled_at?'paused':agent?.online?'online':'offline'),embedded?(reason||lifecycle):'● '+lifecycle+(agent?.last_seen?' · '+Math.max(0,Math.floor((Date.now()-agent.last_seen)/1000))+' 秒前上报':'')));
      if(agent?.server_local){const badge=el('span','system-pill','Server');badge.dataset.tone='server';line.append(badge);}
      const virt=agent?.system_checks?.virtualization;
      const nameText=s.os||'系统未知',rest=' · '+[...(virt?[root.SystemChecks?.virtualization(virt)||virt]:[]),s.arch||'架构未知','Agent '+(agent?.version||'未知'),s.uptime==null?'运行时长未知':`运行 ${Math.floor(s.uptime/86400)} 天${!agent?.online?'（旧数据）':''}`].join(' · ');
      const info=el('span','details-note',s.host_health?.os_read_failed?null:nameText+rest);
      if(s.host_health?.os_read_failed)info.append(el('span','',nameText),el('span','disk-os-failed','读取失败'),el('span','',rest));
      group.append(line,info);machine.append(group);title.hidden=true;
    }
    function renderOverview(){
      const agent=agents.get(current), node=overview(agent), pane=panes.overview;
      const reasons=agent?attentionReasons(agent):[];
      mobileWhy.hidden=!reasons.length;
      if(reasons.length){
        const whyKey=JSON.stringify(reasons);
        if(mobileWhy.dataset.whyKey!==whyKey){
          mobileWhy.dataset.whyKey=whyKey;
          mobileWhy.replaceChildren(...reasons.map(text=>el('span','',text)));
        }
      }else{
        mobileWhy.dataset.whyKey='';
      }
      if(node&&node.parentNode!==pane){
        pane.replaceChildren(mobileWhy,mobileGo,node);
      }else if(node&&mobileWhy.parentNode!==pane){
        pane.prepend(mobileWhy,mobileGo);
      }
      if(embedded&&node&&tabletOverview){
        const {network,exits}=tabletOverview(agent)||{};
        for(const [index,{section,content}]of tabletSections.entries()){
          if(section.parentNode!==node)node.append(section);
          const fresh=index?exits:network;
          if(content.textContent!==fresh.textContent)content.replaceChildren(fresh);
        }
      }else for(const {section}of tabletSections)section.remove();
      if(outageHistory){
        if(outageHistory.node.parentNode!==pane)pane.append(outageHistory.node);
        outageHistory.show(agent);
      }
    }
    function renderHardware(){hardwarePanel?.update(agents.get(current));}
    function update(agent){if(!dialog.open||agent?.agent_id!==current)return;updateTitle();if(tab==='overview')renderOverview();if(tab==='management')renderManagement();if(tab==='resources')renderResourceFacts();if(tab==='security')renderSecurity();if(tab==='system')renderSystem();if(tab==='hardware')renderHardware();}
    function renderManagement(){const pane=panes.management,focused=pane.contains(doc.activeElement)?doc.activeElement?.dataset?.focusKey:null;
      const node=management(agents.get(current));if(node){node.hidden=false;if(node.parentNode!==pane)pane.replaceChildren(node);if(focused)pane.querySelector(`[data-focus-key="${focused}"]`)?.focus({preventScroll:true});}}
    const shortTime=(v,seconds=false)=>{if(!v)return '未知';const d=new Date(v),p=n=>String(n).padStart(2,'0');return (d.getFullYear()!==new Date().getFullYear()?d.getFullYear()+'-':'')+p(d.getMonth()+1)+'-'+p(d.getDate())+' '+p(d.getHours())+':'+p(d.getMinutes())+(seconds?':'+p(d.getSeconds()):'');};
    const outageHistory = readOutages && createOutageHistory({el, button, read: readOutages, cached:cachedOutages, shortTime});
    function renderSystem(){const agent=agents.get(current),feedback=securityBaselineFeedback(current),signature=JSON.stringify([current,agent?.online,agent?.disabled_at,agent?.system_checks,agent?.system_attention,agent?.security_baseline,agent?.system_update,feedback,agent?.debian_stable_major,Math.floor((agent?.state?.uptime||0)/3600)]);
      if(signature===systemIdentity||!root.SystemChecks)return;systemIdentity=signature;
      panes.system.replaceChildren(root.SystemChecks.systemPane(doc,agent,serverNow()??Date.now(),hydrate,{
        acknowledgeSecurityBaseline,baselineFeedback:feedback,readSecurityBaseline,baselineCache,inventoryOpenState,
        serverNow,onOpenManagement:()=>activate('management'),onOpenSystemUpdate:(a,trigger)=>openSystemUpdate?.(a,trigger),
        onOpenReboot:(a,trigger)=>openReboot?.(a,trigger),
      }));
      if(pendingScrollTo){const target=pendingScrollTo;root.requestAnimationFrame?.(()=>{if(dialog.open&&tab==='system')panes.system.querySelector(target)?.scrollIntoView({block:'start'});});}}
    function renderSecurity(){const agent=agents.get(current),security=agent?.security,pane=panes.security,signature=JSON.stringify([current,security,agent?.online,agent?.system_checks?.fail2ban]);if(signature===securityIdentity)return;securityIdentity=signature;pane.replaceChildren();if(root.SystemChecks)pane.append(root.SystemChecks.fail2banPane(doc,agent));
      const date=shortTime,batch=security?.current,box=el('section','details-security-conclusion'),copy=el('div','security-conclusion-copy');box.append(copy);pane.append(box);
      const reasons={setup_required:'需要配置',sandbox_unavailable:'当前环境无法运行安全观察',collector_start_failed:'本地安全采集服务启动失败',platform_unsupported:'此平台暂不支持安全观察',no_sing_box_logs:'未发现 sing-box 日志'};
      if(!security||!security.supported||!batch){copy.append(el('strong','',!security?'安全资料尚未加载':!security.supported?'当前 Agent 不支持安全观察':security.status==='failed'?'采集失败':reasons[security.reason]||'等待首次本地审计'),el('p','','暂无数据'));if(!security)pane.append(button('读取设备资料',()=>hydrate(current)));return;}
      const sources=[...(batch.sources||[])].sort((a,b)=>b.count-a.count).slice(0,100),valid=batch.status!=='failed'&&Number.isFinite(batch.total_events)&&Number.isFinite(batch.tracked_sources);
      const conclusion=el('strong','',valid?`${date(batch.window_start)}–${date(batch.window_end)}：${batch.tracked_sources} 个来源，共 ${batch.total_events} 次无效连接`:'本次检查失败，无法形成完整统计结论');copy.append(conclusion);
      if(valid){for(const [count,label]of [[batch.total_events,'尝试次数'],[batch.tracked_sources,'来源']]){const n=el('div','security-count');n.append(el('strong','',count),el('span','',label));box.append(n);}}
      const heading=el('div','details-security-heading'),info=el('span','details-note',`检查于 ${date(batch.collected_at)}`);heading.append(el('h2','details-section-title','尝试最多的来源'),info);pane.append(heading);
      const warnings=[];if(batch.tracked_sources>100||batch.dropped_sources)warnings.push('只显示前 100 个来源');else if(batch.status==='partial')warnings.push('本次记录不完整');if(security.stale)warnings.push('旧数据');if(security.delivery_gap)warnings.push('部分时段无记录');if(warnings.length){const warning=el('p','details-security-warning',warnings.join(' · '));pane.append(warning);}
      const table=el('div','details-security-table'),head=el('div','details-security-row details-security-head');for(const text of ['来源 IP','次数','占比','时间段'])head.append(el('span','',text));table.append(head);
      const rows=[];for(const [index,source]of sources.entries()){const row=el('div','details-security-row'),proportion=valid&&batch.total_events>0?source.count/batch.total_events*100:null,bar=el('div','security-share'),track=el('span','security-track'),fill=el('span');fill.style.width=proportion==null?'0%':Math.min(100,proportion)+'%';track.append(fill);bar.append(track,el('span','',proportion==null?'未知':proportion.toFixed(1)+'%'));
        row.append(el('code','',source.ip),el('strong','',source.count+' 次'),bar,el('span','details-note',`${date(source.first_seen)} – ${date(source.last_seen)}`));row.hidden=index>=8;rows.push(row);table.append(row);
      }
      pane.append(table);if(sources.length>8){let expanded=false;const toggle=button(`显示全部已记录来源（${sources.length} 个）`,()=>{expanded=!expanded;rows.forEach((n,i)=>{n.hidden=!expanded&&i>=8;});toggle.textContent=expanded?'收起来源':`显示全部已记录来源（${sources.length} 个）`;toggle.setAttribute('aria-expanded',String(expanded));});toggle.setAttribute('aria-expanded','false');pane.append(toggle);}
      if(!sources.length)pane.append(el('p','',valid&&batch.status==='complete'?'没有记录':'暂无完整数据'));
    }
    function activate(key,scrollTo=''){if(!Object.hasOwn(panes,key))return;if(tab!==key){leave();body.scrollTop=0;}pendingScrollTo=scrollTo;tab=key;
      for(const [name,pane]of Object.entries(panes)){pane.hidden=name!==tab;tabs[name].setAttribute('aria-selected',String(name===tab));tabs[name].tabIndex=name===tab?0:-1;}
      if(!dialog.open)return;
      if(pushedHistory&&activeHistoryToken&&root.history?.replaceState){
        const md=readMobileDetails();
        if(md&&md.token===activeHistoryToken&&(md.tab!==tab||md.id!==current)){
          root.history.replaceState({...root.history.state,mobileDetails:{token:activeHistoryToken,id:current,tab}},'',root.location.href);
        }
      }
      if(embedded&&root.history?.replaceState){
        const state=root.history.state;
        if(state?.panelPage==='device/'+encodeURIComponent(current)&&(state.tabletDetail?.id!==current||state.tabletDetail?.tab!==tab)){
          root.history.replaceState({...state,tabletDetail:{id:current,tab}},'',root.location.href);
        }
      }
      onTabChange(tab);
      if(tab==='overview'){renderOverview();upgradeTargets(current);if(!agents.get(current)?.detail_loaded)hydrate(current);}else if(tab==='management'){renderManagement();upgradeTargets(current);if(!agents.get(current)?.detail_loaded)hydrate(current);}else if(tab==='security'){renderSecurity();hydrate(current);}else if(tab==='system'){renderSystem();hydrate(current);}else if(tab==='hardware'){renderHardware();hydrate(current);}
      else if(tab==='resources'){pending=false;renderResourceFacts();renderPlot();request();}

    }
    function open(id,key='overview',trigger=null,options=null){if(dead||!agents.has(id))return;
      if(current!==id){if(embedded)body.scrollTop=0;conceal();leave();release();inventoryOpenState.clear();data=null;error='';query={hours:1};metric='traffic';metricSelect.value=metric;from.value=to.value='';savedCustom=['',''];rangeError.textContent='';current=id;}
      const scrollTo=options?.scrollTo||'';
      if(trigger||current!==origin?.id)origin={node:trigger,id,key:trigger?.dataset?.focusKey||'manage'};
      const opening=!dialog.open;if(opening){opened=true;embedded=Boolean(options?.embedded);dialog.classList.toggle('tablet-embedded',embedded);if(mobileBackText)mobileBackText.textContent=backLabel()||'设备';if(!embedded&&root.matchMedia?.('(max-width:44rem)')?.matches&&root.history?.pushState&&!pushedHistory){if(options?.historyToken){activeHistoryToken=options.historyToken;pushedHistory=true;}else{activeHistoryToken=nextHistoryToken();const baseState=root.history.state&&typeof root.history.state==='object'?root.history.state:{};root.history.pushState({...baseState,mobileDetails:{token:activeHistoryToken,id,tab:key}},'',root.location.href);pushedHistory=true;}}if(embedded)dialog.show();else if(shell)shell.open(trigger);else{scroll=[root.scrollX||0,root.scrollY||0];overflow=doc.body.style.overflow;doc.body.style.overflow='hidden';dialog.showModal();}}
      updateTitle();
      if(embedded)tabletSections[1].section.querySelector('button').textContent=root.matchMedia?.('(max-width:44rem)')?.matches?'查看出站':'打开画布';
      activate(key,scrollTo);
      if(scrollTo){root.requestAnimationFrame?.(()=>{if(dialog.open&&tab===key)panes[key]?.querySelector(scrollTo)?.scrollIntoView({block:'start'});});}
      if(opening&&!embedded||opening&&!root.matchMedia?.('(max-width:44rem)')?.matches)tabs[tab].focus({preventScroll:true});
    }
    function close({restoreFocus=true,fromPopstate=false,replaceHistory=false}={}){if(!opened)return;opened=false;const hadHistory=pushedHistory;pushedHistory=false;activeHistoryToken='';conceal();leave();release();hardwarePanel?.destroy();root.SystemChecks?.clearSystemTimers?.();systemIdentity=null;inventoryOpenState.clear();pendingScrollTo='';pending=false;data=null;error='';[from.value,to.value]=savedCustom;if(dialog.open)dialog.close();if(!shell&&!embedded)doc.body.style.overflow=overflow;
      if(!shell&&!embedded&&restoreFocus&&origin&&agents.has(origin.id)){const trigger=origin.node?.isConnected?origin.node:doc.querySelector(`.agent-card[data-agent-id="${origin.id}"] [data-focus-key="${origin.key}"]`);trigger?.focus({preventScroll:true});}
      if(!shell&&!embedded&&scroll)root.scrollTo?.(...scroll);
      if(hadHistory&&!fromPopstate&&!replaceHistory){root.history?.back?.();}}
    function apply(next){release();query=next;data=null;error='';pending=false;renderPlot();request();}
    function statusText(){for(const [hours,b]of hoursButtons)b.setAttribute('aria-pressed',String(query.hours===hours));
      if(!data){status.textContent=error|| (loading?'正在读取…':'暂无历史数据');return;}
      status.textContent=`${shortTime(data.from)} – ${shortTime(data.to)}`;
      status.title='';status.removeAttribute?.('title');}
    async function request(){if(!active('resources')||loading)return;loading=true;pending=false;const generation=serial,id=current,wanted={...query};statusText();
      try{const value=await H.load(wanted,async part=>{
        if(generation!==serial||!active('resources',id))throw Object.assign(new Error('cancelled'),{name:'AbortError'});
        const params=new URLSearchParams(Object.hasOwn(part,'hours')?{hours:String(part.hours)}:{from:String(part.from),to:String(part.to)});
        const path=`/api/v1/web/agents/${encodeURIComponent(id)}/resources/history?${params}`;
        const raw=await coordinator.request(JSON.stringify(['resources',id,part]),owner,signal=>C.transportLease(tracked=>state.fetchJSON(path,{signal,fetcher:tracked,timeoutMs:10000,unauthorized}),H.boundedFetcher(fetcher)),path);
        return H.validate(raw,id,part);
      });
        if(generation!==serial||!active('resources',id))return;data=value;error='';selected=Math.max(0,data.points.length-1);renderPlot();
      }catch(err){if(generation===serial&&active('resources',id)&&err.name!=='AbortError'){error='读取失败，保留上次结果';statusText();}}
      finally{if(generation===serial){loading=false;statusText();}}
    }
    function select(index){selected=Math.max(0,Math.min((data?.points.length||1)-1,index));const point=data?.points[selected];output.textContent=point?`${shortTime(point.timestamp,true)} · CPU ${point.cpu.toFixed(2)}% · 内存 ${point.ram_percent.toFixed(2)}% · ↓ ${root.TrafficChart?.bytes?.(point.rx_rate)||(point.rx_rate==null?'—':point.rx_rate+' B/s')} · ↑ ${root.TrafficChart?.bytes?.(point.tx_rate)||(point.tx_rate==null?'—':point.tx_rate+' B/s')}`:'';}
    function renderPlot(){destroyPlot();statusText();if(!active('resources')||!data)return;
      if(!data.points.length){chart.append(el('p','','暂无历史数据'));return;}
      const Chart = Plot === undefined ? root.uPlot : Plot;
      if(!Chart || (root.PanelAssets && Plot === undefined && !root.PanelAssets.ready('plot'))){
        const id=current, result=data;
        if(root.PanelAssets && Plot === undefined) root.PanelAssets.run('plot',renderPlot,{
          host:chart,valid:()=>active('resources',id)&&data===result,
          restore:{type:'details',id,tab:'resources'},
        });
        else chart.append(el('p','','本地图表库未加载'));
        return;
      }
      const stats=H.statistics(data),peak=v=>{const parts=(root.TrafficChart?.bytes?.(v)||v+' B/s').replace(/\/s$/,'').split(' ');return v==null?'—':Number(parts[0])+' '+parts.slice(1).join(' ');},fmt=v=>v==null?'—':root.TrafficChart?.bytes?.(v)?.replace(/\/s$/,'')||v+' B',percent=v=>v?`平均 ${v.mean.toFixed(v.mean>=10?0:1)}% · 最高 ${v.max.toFixed(v.max>=10?0:1)}%`:'暂无数据';
      for(const key of ['cpu','memory','traffic']){
        const box=el('section','details-box resource-chart'),heading=el('div','details-box-head'),summary=el('span','details-note'),canvas=el('div','resource-canvas');
        heading.append(el('h2','',key==='cpu'?'CPU':key==='memory'?'内存':'网速'));heading.append(summary);box.append(heading,canvas);chart.append(box);
        summary.textContent=key==='cpu'?percent(stats.cpu):key==='memory'?percent(stats.memory)+(agents.get(current)?.state?.ram_total?'（'+Number((agents.get(current).state.ram_total/2**30).toFixed(2))+' GiB）':''):`↓ ${fmt(stats.rx_total)}　↑ ${fmt(stats.tx_total)}　峰值 ↓ ${peak(stats.rx?.max)}/s · ↑ ${peak(stats.tx?.max)}/s`;
        if(key==='traffic'){box.classList.add('resource-wide');summary.replaceChildren(el('span','details-down','↓ '+fmt(stats.rx_total)),el('span','details-up','↑ '+fmt(stats.tx_total)),el('span','',`峰值 ↓ ${peak(stats.rx?.max)}/s · ↑ ${peak(stats.tx?.max)}/s`));}
        const adapted=H.columns(data,key);if(key==='memory'){adapted.data=adapted.data.slice(0,2);adapted.spec={...adapted.spec,names:['内存']};}const spec=adapted.spec,width=()=>Math.max(210,Math.floor(canvas.getBoundingClientRect().width));
        const p=new Chart({width:width(),height:key==='traffic'?150:110,legend:{show:false},cursor:{drag:{x:false,y:false}},padding:[0,0,0,0],scales:{x:{time:true},y:{range:(_u,min,max)=>[0,key==='cpu'?Math.max(20,max*1.1):key==='memory'?Math.max(50,max*1.1):Math.max(1,max*1.05)]}},
          axes:[{show:false},{show:true,size:0,grid:{stroke:colorToken('chart-grid'),width:.8},ticks:{show:false},splits:(_u,_i,min,max)=>key==='traffic'?[0,max/2,max*.75]:[0,max/2],values:()=>[]}],
          series:[{},...spec.names.map((label,i)=>({label,stroke:key==='memory'?colorToken('chart-memory'):[colorToken('chart-down'),colorToken('chart-up')][i],fill:key==='memory'?colorToken('text-68'):i?colorToken('text-69'):colorToken('text-70'),width:1.5,spanGaps:false,points:{show:false}}))],
          hooks:{setCursor:[u=>{const point=adapted.points[u.cursor.idx];if(point&&active('resources'))select(data.points.indexOf(point));}]}},adapted.data,canvas);
        p.over?.addEventListener('pointerdown',e=>{if(!active('resources')||e.isPrimary===false)return;const r=p.over.getBoundingClientRect(),point=adapted.points[p.posToIdx(e.clientX-r.left)];if(point)select(data.points.indexOf(point));});
        const labels=el('div','resource-axis-labels');for(let i=0;i<5;i++){const v=data.from+(data.to-data.from)*i/4,d=new Date(query.hours===24?Math.round(v/3600000)*3600000:v),pad=n=>String(n).padStart(2,'0');labels.append(el('span','',i===4?'现在':query.hours===168?pad(d.getMonth()+1)+'-'+pad(d.getDate()):(i===0&&query.hours===24?'昨天 ':'')+pad(d.getHours())+':'+pad(d.getMinutes())));}box.append(labels);plots.push(p);if(!plot)plot=p;
        if(Resize){if(!resize)resize=new Resize(()=>{if(active('resources'))plots.forEach(u=>{const n=u.root?.parentNode;if(n)u.setSize({width:Math.max(210,Math.floor(n.getBoundingClientRect().width)),height:u===plots.at(-1)?150:110});});});resize.observe(canvas);}
      }
      select(selected);
    }
    function visibility(){if(doc.hidden){if(tab==='resources'){pending=loading;release();}}else if(active('resources')&&pending){pending=false;request();}else if(active('resources'))renderPlot();}
    // Native close events are queued: an older event must not close a reopened modal.
    const themeChanged=()=>{if(active('resources'))renderPlot();};
    root.addEventListener?.('404-probe:themechange',themeChanged);
    root.addEventListener?.('404-probe:skinchange',themeChanged);
    const cancel=e=>{e.preventDefault();close();},closed=()=>{if(!dialog.open)close();};
    let backdropPress=false;
    const outside=e=>{const r=dialog.getBoundingClientRect();return e.target===dialog&&(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom);};
    const pointerDown=e=>{backdropPress=e.button===0&&e.isPrimary!==false&&outside(e);};
    const pointerCancel=()=>{backdropPress=false;};
    const backdropClick=e=>{if(shell)return;const dismiss=backdropPress&&outside(e);backdropPress=false;if(dismiss)close();};
    const onPopState=()=>{
      const md=readMobileDetails();
      if(pushedHistory&&dialog.open&&(!md||md.token!==activeHistoryToken)){close({fromPopstate:true,restoreFocus:true});}
      if(md&&root.matchMedia?.('(max-width:44rem)')?.matches&&(!dialog.open||activeHistoryToken!==md.token)&&agents.has(md.id)){
        open(md.id,md.tab||'overview',null,{historyToken:md.token});
      }
    };
    root.addEventListener?.('popstate',onPopState);
    dialog.addEventListener('pointerdown',pointerDown);dialog.addEventListener('pointercancel',pointerCancel);dialog.addEventListener('click',backdropClick);
    if(!shell)dialog.addEventListener('cancel',cancel);dialog.addEventListener('close',closed);doc.addEventListener('visibilitychange',visibility);
    return {open,close,update,active,
      sync(){if(current&&!agents.has(current)){close({restoreFocus:false});current=null;data=null;}},
      shutdown(){close({restoreFocus:false,fromPopstate:true});dead=true;release();root.removeEventListener?.('popstate',onPopState);root.removeEventListener?.('404-probe:themechange',themeChanged);root.removeEventListener?.('404-probe:skinchange',themeChanged);doc.removeEventListener('visibilitychange',visibility);dialog.removeEventListener('cancel',cancel);dialog.removeEventListener('close',closed);dialog.removeEventListener('pointerdown',pointerDown);dialog.removeEventListener('pointercancel',pointerCancel);dialog.removeEventListener('click',backdropClick);current=null;data=null;},
      snapshot:()=>({id:current,tab,open:dialog.open,loading,points:data?.points.length||0,plot:!!plot,query:{...query},draft:{from:from.value,to:to.value}})};
  }
  const api={create};if(typeof module==='object'&&module.exports)module.exports=api;else root.DeviceDetails=api;
})(globalThis);
