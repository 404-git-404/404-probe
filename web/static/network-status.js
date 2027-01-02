(function(root){
  'use strict';
  const charts=root.NetworkStatusCharts;
  const HOUR=3600000, DAY=24*HOUR, BEIJING=8*HOUR, TRAFFIC_FRESH_MS=60000;
  const windows={'1h':HOUR,'24h':DAY,'7d':7*DAY,'30d':30*DAY};
  // The traffic chart's top in bytes per second; one choice for every device, kept in this browser.
  const SCALE_KEY='404-probe.traffic-scale.v1';
  const trafficScales={'1':1e6,'10':1e7,'100':1e8,auto:null};
  const MODE_KEY='404-probe.traffic-mode.v1', VOLUME_KEY='404-probe.traffic-volume-scale.v1';
  const trafficModes=[['volume','流量'],['rate','网速']];
  const rateOptions=[['1','1 MB/s'],['10','10 MB/s'],['100','100 MB/s'],['auto','自动']];
  const volumeTops={
    300000:[100e6,500e6,2e9],
    3600000:[1e9,5e9,20e9],
    86400000:[10e9,50e9,200e9]
  };
  function savedChoice(key,choices,fallback){
    try{const value=root.localStorage.getItem(key);if(choices.includes(value))return value;}catch{/* Storage may be disabled. */}
    return fallback;
  }
  const labels={normal:'正常',slow:'偏慢或失败多',alert:'告警',no_data:'没数据',disabled:'未启用',offline:'离线',paused:'暂停'};
  const escape=value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const number=value=>Number.isFinite(value)?(Math.abs(value)>=100?value.toFixed(0):Number(value.toFixed(1)).toString()):'—';
  const intNum=value=>Number.isFinite(value)?String(Math.round(value)):'—';
  const ms=value=>value==null?'—':number(value)+' ms';
  const msInt=value=>value==null?'—':Math.round(value)+' ms';
  const percent=value=>value==null?'—':number(value)+'%';
  const dateTime=at=>new Date(at+BEIJING).toISOString().slice(5,16).replace('T',' ');
  const clockTime=at=>new Date(at+BEIJING).toISOString().slice(11,16);
  const inputTime=at=>new Date(at+BEIJING).toISOString().slice(0,16);
  const parseInput=value=>Date.parse(value+'Z')-BEIJING;
  const symbol=status=>'<i class="net-dot" data-tone="'+status+'" aria-hidden="true"></i>';
  const badge=machine=>machine.server_local?'<small class="net-badge">Server</small>':'';
  const pill=(status,text)=>'<span class="net-pill" data-tone="'+status+'">'+escape(text||labels[status])+'</span>';
  const cell=(value,cls='net-number')=>'<td class="'+cls+'">'+value+'</td>';
  const title=(text,aside='')=>'<header class="net-heading"><h2>'+text+'</h2>'+(aside?'<span class="net-muted">'+aside+'</span>':'')+'</header>';
  const columns=headers=>'<thead><tr>'+headers.map(head=>'<th scope="col">'+escape(head)+'</th>').join('')+'</tr></thead>';
  const table=(headers,rows,extra='')=>'<div class="net-table-scroll"><table class="net-table '+extra+'">'+columns(headers)+'<tbody>'+rows+'</tbody></table></div>';
  const endpoint=(id,suffix)=>'/api/v1/web/agents/'+encodeURIComponent(id)+'/network-quality/'+suffix;
  const lossKey=()=>'packet_loss_percent';
  const lossName=()=>'丢包率';
  const lossText=stats=>stats?.old_tcp&&stats.packet_loss_percent==null?'旧口径':percent(stats?.packet_loss_percent);
  const qualityTone={gray:'no_data',green:'normal',yellow:'slow',red:'alert'};
  const targetLabel=(object,i)=>object.region||object.isp?root.NetworkQualityCore.cardLabel({slots:[object]},object.slot):object.host||'对象 '+(i+1);
  const tone=status=>Object.hasOwn(labels,status)?status:'no_data';
  const machineTone=m=>m.status==='online'?(m.current_alerts?'alert':'normal'):tone(m.status);
  const seriesNum=i=>(i%8)+1;
  function alertReasonLabel(alert){
    if(alert?.first_reason==='latency_failure'&&alert?.reason==='loss')return '延迟 / 失败 → 丢包';
    return alert?.reason==='loss'?'丢包':'延迟 / 失败';
  }

  function duration(value){
    const minutes=Math.max(0,Math.floor(value/60000));
    const days=Math.floor(minutes/1440),hours=Math.floor(minutes%1440/60);
    if(days)return days+' 天'+(hours?' '+hours+' 小时':'');
    if(hours)return hours+' 小时'+(minutes%60?' '+minutes%60+' 分':'');
    return minutes?minutes+' 分钟':Math.floor(Math.max(0,value)/1000)+' 秒';
  }
  function segment(key,label,options,selected){
    return '<div class="net-segment" role="group" aria-label="'+label+'">'+options.map(([k,v])=>
      '<button type="button" data-net-control="'+key+'" data-net-value="'+k+'" aria-pressed="'+(k===selected)+'">'+v+'</button>').join('')+'</div>';
  }
  function targetAddrRaw(object,protocol){
    if(!object.host)return '';
    if(protocol==='icmp'||!object.port)return String(object.host);
    return (object.host.includes(':')?'['+object.host+']':object.host)+':'+object.port;
  }

  function create({host,nav,read,select}){
    const tablet=()=>host.ownerDocument.documentElement.dataset.layout==='tablet';
    const phoneMedia=root.matchMedia?.('(max-width:44rem)');
    const phone=()=>Boolean(phoneMedia?.matches&&host.ownerDocument.getElementById('phone-net-tools'));
    const touch=()=>tablet()||phone();
    const phoneEvent=(name,detail)=>host.ownerDocument.dispatchEvent(new CustomEvent('phone:'+name,{detail}));
    let phoneOptions=null;
    const dispatch=(name,detail)=>host.ownerDocument.dispatchEvent(new CustomEvent('tablet:'+name,{detail}));
    let tabletFocus=null, tabletTime=null, tabletOptions=false, tabletAlerts=false;
    const state={agent:null,window:'24h',family:'ipv4',protocol:'tcp',metric:'p50_ms',chart:'latency',smooth:false,
      customOpen:false,custom:null,zoom:null,hidden:new Set(),heatSlot:null,heatMetric:'p50_ms',
      alertTarget:'all',alertLimit:20,trafficScale:savedChoice(SCALE_KEY,Object.keys(trafficScales),'10'),
      trafficMode:savedChoice(MODE_KEY,['volume','rate'],'volume'),volumeScale:savedChoice(VOLUME_KEY,['0','1','2','auto'],'1')};
    const fleetURL='/api/v1/web/network-quality/fleet';
    const events=new AbortController();
    const fleetGuard=root.MobileUI?.createPressGuard?.(host,{document:host?.ownerDocument||root.document})||{defer:()=>false,close(){}};
    const viewed=new Map();
    let pageRead,heatRead,chartView,lastResult,heatResult,heatError='',loadError='',customError='';
    let trafficRead=null,paintedAgent=null,heldHeight=0,lastFleetHTML='';
    let summaries=[],agents=[],filterView=null,navKey='',fleetViewKey='',clockOffset=0,loading=false;
    const now=()=>Date.now()+clockOffset;
    const heatDays=()=>state.window==='30d'&&!state.custom?30:7;
    const currentRange=()=>state.zoom||state.custom;
    const baseParams=()=>({family:state.family,protocol:state.protocol});
    const objectTone=(object,line)=>object.slot_enabled&&object[state.family+'_'+state.protocol]?tone(line?.status):'disabled';
    function timeParams(){
      const range=currentRange();
      return range?{start:range[0],end:range[1]}:{window:state.window};
    }
    const query=params=>new URLSearchParams(params).toString();

    function renderNav(){
      if(!nav)return;
      const fallback=new Map(summaries.map(m=>[m.agent_id,m]));
      const byId=new Map(agents.map(m=>[m.agent_id,m]));
      const toNavItem=a=>{
        const base=byId.get(a.agent_id)||a;
        const sum=fallback.get(a.agent_id);
        return {...sum,...base,name:base.name||sum?.name||a.agent_id};
      };
      const single=Boolean(filterView?.single);
      const segmented=Boolean(filterView?.segmented);
      let sections;
      if(filterView){
        sections=filterView.sections.map(s=>({id:s.id,name:s.name,items:s.items.map(toNavItem)}));
      }else{
        const list=agents.length?agents.map(m=>({...fallback.get(m.agent_id),...m})):[...summaries];
        list.sort((a,b)=>a.name.localeCompare(b.name,'zh-CN'));
        sections=[{id:'__all',name:'全部设备',items:list}];
      }
      const key=JSON.stringify([state.agent,single,segmented,
        sections.map(s=>[s.id,s.name,s.items.map(m=>[m.agent_id,m.name,m.status,m.server_local,m.current_alerts])])]);
      if(key===navKey)return;
      navKey=key;
      const parts=[];
      const renderRow=m=>'<button type="button" class="panel-item net-machine-nav" data-net-agent="'+escape(m.agent_id)+'"'+
        (state.agent===m.agent_id?' aria-current="page"':'')+'>'+symbol(machineTone(m))+'<span>'+escape(m.name)+'</span>'+badge(m)+'</button>';
      if(segmented){
        for(const sec of sections){
          parts.push('<div class="panel-group-header" data-group-id="'+escape(sec.id)+'"><span>'+escape(sec.name)+'</span><small>'+sec.items.length+'</small></div>');
          for(const m of sec.items)parts.push(renderRow(m));
          if(!sec.items.length)parts.push('<div class="panel-drawer-empty">这个分组还没有设备</div>');
        }
      }else{
        for(const m of sections[0]?.items||[])parts.push(renderRow(m));
      }
      nav.innerHTML=parts.join('');
    }

    function updateAgents(map,view=null){
      agents=[...map.values()].filter(a=>!a.revoked).map(a=>({agent_id:a.agent_id,name:a.name||a.agent_id,server_local:!!a.server_local,status:root.DashboardModel.lifecycle(a)}));
      filterView=view||null;
      renderNav();
      const nextFleetKey=filterView?JSON.stringify([filterView.quick,filterView.segmented,filterView.single,filterView.sections.map(s=>[s.id,s.name,s.items.map(a=>a.agent_id)])]):'';
      if(nextFleetKey!==fleetViewKey){
        fleetViewKey=nextFleetKey;
        if(state.agent===''&&lastResult&&!loading&&!loadError)repaint();
      }
    }

    function show(id){
      if(id===state.agent)return;
      state.agent=id;
      tabletFocus=null;tabletTime=null;tabletOptions=false;tabletAlerts=false;
      state.zoom=null;state.custom=null;state.customOpen=false;state.hidden.clear();
      state.heatSlot=null;state.alertTarget='all';state.alertLimit=20;lastResult=null;
      renderNav();
      if(id==null){pageRead?.abort();heatRead?.abort();cancelTraffic();chartView?.dispose();chartView=null;phoneOptions=null;return;}
      void load(true);
    }

    function tabletFlag(code){
      return /^[a-z]{2}$/i.test(code||'')?'<img class="tablet-net-flag" src="/vendor/flag-icons/4x3/'+code.toLowerCase()+'.svg" alt="">':'';
    }
    function showsVolume(data){
      return state.trafficMode==='volume'&&Array.isArray(data?.volume_buckets);
    }
    function trafficControls(){
      return '<div class="net-traffic-controls" data-net-traffic-controls>'+
        segment('trafficMode','图表类型',trafficModes,state.trafficMode)+'<div class="net-traffic-scale"></div></div>';
    }
    function trafficControlsState(data){
      const hasVolume=Array.isArray(data?.volume_buckets);
      const volume=showsVolume(data);
      const resolution=data?.volume_resolution_ms;
      const tops=volumeTops[resolution]||volumeTops[HOUR];
      const options=tops.map((top,i)=>[String(i),charts.formatTraffic(top)]).concat([['auto','自动']]);
      const key=volume?'volumeScale':'trafficScale';
      const buttonMode=hasVolume?state.trafficMode:'rate';
      const panels=[...host.querySelectorAll('[data-net-traffic-controls]'),...(phoneOptions?.querySelectorAll('[data-net-traffic-controls]')||[])];
      for(const controls of panels){
        const signature=key+':'+resolution;
        if(controls.dataset.signature!==signature){
          controls.querySelector('.net-traffic-scale').innerHTML=segment(
            key,volume?'流量刻度':'网速刻度',volume?options:rateOptions,state[key]);
          controls.dataset.signature=signature;
        }
        controls.querySelector('[data-net-value="volume"]').disabled=!hasVolume;
        for(const button of controls.querySelectorAll('button')){
          const selected=button.dataset.netControl==='trafficMode'?buttonMode:state[key];
          button.setAttribute('aria-pressed',String(button.dataset.netValue===selected));
        }
      }
    }
    function tabletToolbar(machine){
      const wins=[['1h','1 小时'],['24h','24 小时'],['7d','7 天'],['30d','30 天'],['custom','自定义…']];
      const options=(key,values)=>values.map(([value,label])=>'<option value="'+value+'"'+(state[key]===value?' selected':'')+'>'+label+'</option>').join('');
      const window='<select data-tablet-window aria-label="时间段">'+options('window',wins)+'</select>';
      const family=segment('family','地址族',[['ipv4','IPv4'],['ipv6','IPv6']],state.family);
      const protocol=segment('protocol','协议',[['tcp','TCP'],['icmp','ICMP']],state.protocol);
      const metric=segment('metric','延迟统计',[['p50_ms','p50'],['p95_ms','p95'],['mean_ms','平均']],state.metric);
      const selected=state.chart==='jitter'?'抖动':state.metric==='p95_ms'?'p95':state.metric==='mean_ms'?'平均':'p50';
      const label=state.family.toUpperCase()+' · '+state.protocol.toUpperCase()+'<span class="tablet-net-stat"> · '+selected+'</span>';
      const settings='<details class="tablet-net-options"'+(tabletOptions?' open':'')+'><summary>'+label+'</summary><div class="tablet-net-menu">'+
        segment('chart','上图指标',[['latency','延迟'],['jitter','抖动']],state.chart)+family+protocol+metric+
        (state.agent?'<label class="net-smooth"><input type="checkbox" data-net-smooth'+(state.smooth?' checked':'')+'> 平滑</label>'+
          trafficControls():'')+
        '<button type="button" data-net-control="window" data-net-value="custom">自定义时间…</button></div></details>';
      const heading=state.agent?
        '<strong class="tablet-net-machine" title="'+escape(machine?.name||'')+'">'+tabletFlag(machine?.country_code)+escape(machine?.name||agents.find(a=>a.agent_id===state.agent)?.name||'网络')+'</strong>':
        ['all','network'].map(id=>'<button type="button" class="tablet-chip" data-tablet-net-quick="'+id+'" aria-pressed="'+((filterView?.quick||'all')===id)+'">'+(id==='all'?'全部':'告警中')+'</button>').join('');
      return '<div class="tablet-net-toolbar'+(state.agent?' is-device':'')+'">'+heading+window+settings+
        '<button type="button" class="tablet-button" data-tablet-net-filter>筛选</button></div>'+(state.customOpen?customRange():'');
    }
    function customRange(){
      const at=now(),range=state.custom||[lastResult?.start??at-windows[state.window],lastResult?.end??at];
      return '<form class="net-custom"><label>从 <input name="start" type="datetime-local" required value="'+inputTime(range[0])+'"></label>'+
        '<label>到 <input name="end" type="datetime-local" required value="'+inputTime(range[1])+'"></label><button type="submit">应用</button>'+
        '<small class="net-muted">北京时间，最多 30 天前</small><span role="alert" class="net-custom-error">'+escape(customError)+'</span></form>';
    }
    function controls(){
      if(phone())return '';
      if(tablet())return tabletToolbar(lastResult?.machines?.[0]);
      const win=segment('window','时间范围',[['1h','1 小时'],['24h','24 小时'],['7d','7 天'],['30d','30 天'],['custom','自定义…']],state.customOpen?'custom':state.window);
      const family=segment('family','地址族',[['ipv4','IPv4'],['ipv6','IPv6']],state.family);
      const proto=segment('protocol','协议',[['tcp','TCP'],['icmp','ICMP']],state.protocol);
      const detail=state.agent?segment('metric','延迟统计',[['p50_ms','p50'],['p95_ms','p95'],['mean_ms','平均']],state.metric)+
        '<label class="net-smooth"><input type="checkbox" data-net-smooth'+(state.smooth?' checked':'')+'> 平滑</label>':'';
      const custom=state.customOpen?customRange():'';
      // Only a device page pins this row while scrolling (network-status.css).
      return '<div class="net-controls'+(state.agent?' is-device':'')+'">'+win+family+proto+detail+'</div>'+custom;
    }
    const phoneWindows=[['1h','1 小时'],['24h','24 小时'],['7d','7 天'],['30d','30 天']];
    function paintPhoneTools(){
      if(!phone()||state.agent==null)return;
      const dock=host.ownerDocument.getElementById('phone-net-tools');
      const interval=state.custom?'自定义时间':phoneWindows.find(([key])=>key===state.window)?.[1]||state.window;
      const label=state.family==='ipv6'?'IPv6':'IPv4';
      const protocol=state.protocol.toUpperCase();
      const key=JSON.stringify([interval,label,protocol,state.agent]);
      if(dock.dataset.key===key)return;
      dock.dataset.key=key;
      dock.innerHTML='<button type="button" class="phone-button" data-phone-net-menu="window" aria-label="时间段">'+escape(interval)+'</button>'+
        '<button type="button" class="phone-button" data-phone-net-menu="settings">'+label+' · '+protocol+'</button>';
    }
    function showPhoneOptions(kind){
      const doc=host.ownerDocument;
      phoneOptions=doc.createElement('div');
      phoneOptions.className='phone-network-options';
      if(kind==='window'){
        phoneOptions.innerHTML='<h2>时间段</h2>'+segment('window','时间范围',phoneWindows,state.window);
      }else{
        phoneOptions.innerHTML='<h2>网络显示</h2>'+(state.agent?trafficControls():'')+
          segment('chart','延迟图',[['latency','延迟'],['jitter','抖动']],state.chart)+
          segment('family','地址族',[['ipv4','IPv4'],['ipv6','IPv6']],state.family)+
          segment('protocol','协议',[['tcp','TCP'],['icmp','ICMP']],state.protocol)+
          segment('metric','延迟统计',[['p50_ms','p50'],['p95_ms','p95'],['mean_ms','平均']],state.metric)+
          (state.agent?'<label class="net-smooth"><input type="checkbox" data-net-smooth'+(state.smooth?' checked':'')+'> 平滑</label>':'')+
          '<button type="button" data-net-control="window" data-net-value="custom">自定义时间…</button>';
      }
      phoneEvent('open-network-options',{label:kind==='window'?'时间段':'网络显示',content:[phoneOptions]});
      trafficControlsState(trafficRead?.data);
    }
    function renderPhoneFleet(result){
      const machines=new Map((result.machines||[]).map(m=>[m.agent_id,m]));
      const ordered=filterView?.sections.flatMap(s=>s.items).map(a=>machines.get(a.agent_id)).filter(Boolean)||[...machines.values()];
      ordered.sort((a,b)=>Number(Boolean(b.current_alerts))-Number(Boolean(a.current_alerts)));
      const cards=ordered.map(m=>{
        const metric=state.chart==='jitter'?'jitter_ms':state.metric;
        const targets=root.TouchDashboard.cardQuality(m,metric).map(item=>{
          const cells=root.TouchDashboard.qualityCells(item).outerHTML;
          return '<span class="phone-net-target"><small>'+escape(item.names.join(' '))+'</small><b data-tone="'+item.tone+'">'+
            escape(item.value)+'</b>'+cells+'</span>';
        }).join('');
        const status=m.current_alerts?'告警中':m.status==='offline'?'离线':m.status==='paused'?'已暂停':'';
        return '<button type="button" class="phone-net-card" data-net-agent="'+escape(m.agent_id)+'"><span class="phone-row-title">'+
          tabletFlag(m.country_code)+'<strong class="phone-name">'+escape(m.name)+'</strong><small>'+status+'</small></span>'+
          '<span class="phone-net-targets">'+targets+'</span></button>';
      });
      return '<div class="phone-net-fleet">'+(cards.join('')||'<p class="net-empty">没有符合筛选的设备</p>')+'</div>';
    }

    function renderFleetTable(result,machines){
      const count=Math.max(0,...machines.map(m=>m.objects.length));
      const objects=Array.from({length:count},(_,i)=>{
        const names=new Set(machines.map(m=>m.objects[i]).filter(Boolean).map(o=>targetLabel(o,i)));
        return names.size===1?[...names][0]:null;
      });
      const loss=lossName(state.protocol);
      const rows=machines.map(machine=>{
        const lines=new Map(machine.lines.map(line=>[line.slot,line]));
        const quality=objects.map((name,i)=>{
          const object=machine.objects[i];
          if(!object)return '<td class="net-number m-net-empty-slot">—</td>';
          const line=lines.get(object.slot),status=objectTone(object,line);
          const emptyLabel=status==='disabled'||status==='no_data'?labels[status]:'';
          const showStats=line&&(!emptyLabel||line.stats.samples>0);
          const objLabel=targetLabel(object,i);
          const lossVal=showStats?line.stats.packet_loss_percent:null;
          const mobileLoss=lossVal!=null&&lossVal>0?'丢包 '+number(lossVal)+'%':'';
          return '<td class="m-net-target"><div class="net-cell" data-tone="'+(status==='disabled'?status:qualityTone[line?.stats?.state]||status)+'"><div>'+
            '<span class="m-isp">'+escape(objLabel)+'</span>'+
            (name?'':'<small class="net-object-name">'+escape(objLabel)+'</small>')+
            (showStats?(emptyLabel?'<small>'+emptyLabel+'</small>':'')+
              '<strong>'+ms(line.stats.p50_ms)+'</strong><small class="net-cell-meta">抖动 '+number(line.stats.jitter_ms)+' · '+loss+' '+lossText(line.stats)+'</small>'+
              (mobileLoss?'<small class="m-loss">'+escape(mobileLoss)+'</small>':''):
              '<strong>'+emptyLabel+'</strong>')+'</div>'+(showStats?charts.spark(line.spark):'')+'</div></td>';
        }).join('');
        const alert=machine.lines.find(line=>line.alert);
        const object=alert&&machine.objects.find(o=>o.slot===alert.slot);
        const status=machineTone(machine);
        const pillHTML=status==='alert'&&alert
          ?'<span class="net-pill" data-tone="alert"><span>告警 · '+escape(targetLabel(object,machine.objects.indexOf(object)))+'<span class="m-pill-detail"> · 已持续 '+escape(duration(alert.alert.duration_ms))+'</span></span></span>'
          :pill(status,status==='alert'?'告警 · '+machine.current_alerts+' 条':status==='offline'&&machine.offline_since?'离线 '+duration(result.now-machine.offline_since):labels[status]);
        const id=escape(machine.agent_id);
        return '<tr data-net-agent="'+id+'"><th scope="row"><button type="button" class="net-machine-link" data-net-agent="'+id+'">'+
          symbol(status)+escape(machine.name)+badge(machine)+'</button></th>'+quality+cell(pillHTML,'m-state')+cell(machine.alerts_30d||'—')+'</tr>';
      }).join('');
      return table(['机器',...objects.map((name,i)=>name||'位置 '+(i+1)),'状态','30 天告警'],rows,'net-fleet');
    }

    function fleetGroupStatus(machines){
      const counts={online:0,offline:0,paused:0,unknown:0};
      for(const m of machines)counts[Object.hasOwn(counts,m.status)?m.status:'unknown']++;
      const allOnline=counts.online===machines.length;
      const statusText=allOnline?'全部在线':Object.entries(counts).filter(([,n])=>n).map(([key,n])=>({online:'在线',offline:'离线',paused:'暂停',unknown:'状态未知'}[key]+' '+n)).join(' · ');
      return {allOnline,statusText};
    }

    function renderTabletFleet(result){
      const machines=new Map((result.machines||[]).map(m=>[m.agent_id,m]));
      const sections=filterView?.sections||[{id:'__all',name:'全部设备',items:result.machines||[]}];
      const content=sections.map(section=>{
        const available=section.items.map(a=>machines.get(a.agent_id)).filter(Boolean);
        if(!available.length)return '';
        const cards=available.map(m=>{
          const targets=m.objects.filter(o=>o.show_on_card!==false).map((obj,i)=>{
            const line=m.lines.find(l=>l.slot===obj.slot);
            const value=state.chart==='jitter'?line?.stats?.jitter_ms:state.metric==='p50_ms'?line?.latest_p50_ms??line?.stats?.p50_ms:line?.stats?.[state.metric];
            return '<span class="tablet-net-target" data-tone="'+(qualityTone[line?.stats?.state]||'no_data')+'"><span>'+escape(targetLabel(obj,i))+'</span>'+
              '<span class="tablet-net-spark">'+(line?.spark||[]).map(point=>'<i data-bucket="'+(point.p50_ms==null?'empty':point.p50_ms>=2*m.slow_threshold_ms?'alert':point.p50_ms>=m.slow_threshold_ms?'slow':'normal')+'"></i>').join('')+
              '</span><b>'+msInt(value)+'</b></span>';
          }).join('');
          const status=m.status==='offline'?'离线':m.status==='paused'?'已暂停':m.current_alerts?'告警中':'';
          return '<button type="button" class="tablet-card" data-net-agent="'+escape(m.agent_id)+'"><span class="tablet-card-heading">'+
            tabletFlag(m.country_code)+'<strong>'+escape(m.name)+'</strong><small class="tablet-net-status">'+status+'</small></span>'+
            (targets||'<span class="tablet-description">还没有卡片监测目标</span>')+'</button>';
        }).join('');
        return '<section class="tablet-group">'+(section.id==='__all'?'':'<h3 class="tablet-group-title">'+escape(section.name)+' · '+available.length+' 台</h3>')+
          '<div class="tablet-group-items">'+cards+'</div></section>';
      }).join('');
      return controls()+'<div class="tablet-net-fleet">'+(content||'<p class="net-empty">没有符合筛选的设备</p>')+'</div>';
    }
    function renderFleet(result){
      if(phone())return renderPhoneFleet(result);
      if(tablet())return renderTabletFleet(result);
      const allMachines=result.machines||[];
      if(!filterView){
        return title('网络状态','全部 '+allMachines.length+' 台')+controls()+
          (allMachines.length?renderFleetTable(result,allMachines):'<p class="net-empty">还没有设备</p>');
      }
      const byId=new Map(allMachines.map(m=>[m.agent_id,m]));
      const sections=filterView.sections.map(s=>({
        id:s.id,
        name:s.name,
        machines:s.items.map(a=>byId.get(a.agent_id)).filter(Boolean),
      })).filter(s=>s.machines.length>0);
      const visibleCount=sections.reduce((n,s)=>n+s.machines.length,0);
      const aside=filterView.single?visibleCount+' / '+allMachines.length+' 台':'全部 '+allMachines.length+' 台';
      if(visibleCount===0){
        const empty=filterView.single&&allMachines.length?'这个分组还没有设备':'还没有设备';
        return title('网络状态',aside)+controls()+'<p class="net-empty">'+empty+'</p>';
      }
      if(!filterView.segmented){
        return title('网络状态',aside)+controls()+renderFleetTable(result,sections.flatMap(s=>s.machines));
      }
      const body=sections.map(sec=>{
        const {allOnline,statusText}=fleetGroupStatus(sec.machines);
        return '<section class="dashboard-group net-fleet-group" data-group-id="'+escape(sec.id)+'">'+
          '<div class="dashboard-group-header net-group-header"><span>'+escape(sec.name)+' · '+sec.machines.length+' 台</span>'+
          '<small'+(allOnline?' class="all-online"':'')+'>'+escape(statusText)+'</small></div>'+
          renderFleetTable(result,sec.machines)+'</section>';
      }).join('');
      return title('网络状态',aside)+controls()+'<div class="dashboard-groups">'+body+'</div>';
    }

    function objectLines(result){
      const machine=result.machines[0],histories=result.histories;
      return machine.objects.map((object,i)=>({
        object,seriesIndex:i,name:targetLabel(object,i),
        color:charts.color?charts.color(i):charts.colors[i],
        hidden:state.hidden.has(object.slot),
        line:machine.lines.find(line=>line.slot===object.slot),
        history:histories[i],points:histories[i]?.points||[],
        changes:histories[i]?.target_changes||[],semanticsChange:histories[i]?.semantics_change_at,
        alerts:result.alerts.filter(alert=>alert.slot===object.slot&&alert.family===state.family&&alert.protocol===state.protocol)
      }));
    }

    function renderMachineHeader(machine){
      const lastData=machine.last_seen??Math.max(0,...machine.lines.map(line=>line.latest_bucket_at??0));
      const updated=lastData?clockTime(lastData):'—';
      const items=[
        '<span>'+escape(machine.country_code||'—')+'</span>',
        '<span class="net-head-score">网络评分 <button type="button" class="score-network-badge">数据不足</button></span>',
        '<span>门槛 '+machine.slow_threshold_ms+' / '+(2*machine.slow_threshold_ms)+' ms</span>',
        '<span>30 天告警 '+machine.alerts_30d+'</span>',
        '<span>更新于 '+updated+(machine.status==='paused'?'（已暂停）':'')+'</span>'
      ];
      if(machine.quality_clock_skewed){
        items.push('<span class="net-warn">Agent 时钟偏差超过 1 分钟</span>');
      }
      return '<header class="net-heading"><h2>'+escape(machine.name)+badge(machine)+'</h2>'+
        '<div class="net-head-summary" aria-label="机器网络总览">'+items.join('<span class="net-head-sep" aria-hidden="true">·</span>')+'</div></header>'+
        '<div class="m-sumline" aria-label="机器网络摘要"><span>网络评分 <b data-m-net-score>数据不足</b></span><span>门槛 <b>'+machine.slow_threshold_ms+' / '+(2*machine.slow_threshold_ms)+' ms</b></span><span>30 天告警 <b>'+machine.alerts_30d+'</b></span></div>';
    }

    function renderRailItem(item,machine){
      const {object,seriesIndex,name,hidden,line,history}=item;
      const changed=history?.last_target_change_at,days=changed==null?null:Math.floor((lastResult.now-changed)/DAY);
      const changedNote=days==null?'':'（'+(days<1?'今天':days+' 天前')+'换过目标）';
      const stats=line?.stats||{};
      const laneStatus=objectTone(object,line);
      const effectiveStatus=machine.status==='paused'&&laneStatus!=='disabled'?'paused':laneStatus;
      const isAlerting=Boolean(line?.alert);
      const addr=targetAddrRaw(object,state.protocol);

      const primaryLabel=state.metric==='p95_ms'?'p95':state.metric==='mean_ms'?'平均':'p50';
      const primaryVal=stats[state.metric];
      const secondaryLabel=state.metric==='p95_ms'?'p50':'p95';
      const secondaryVal=state.metric==='p95_ms'?stats.p50_ms:stats.p95_ms;

      const lossVal=stats.packet_loss_percent;
      const lossStr=lossText(stats);
      const lossCls=lossVal!=null&&lossVal>=20?' net-rail-loss-red':'';

      const evening=line?.evening_p50_ms;
      const evDelta=evening!=null&&stats.p50_ms>0?Math.round((evening/stats.p50_ms-1)*100):0;

      const row2Parts=[
        '<span>最近 '+intNum(line?.latest_p50_ms)+'</span>',
        '<span>'+secondaryLabel+' '+intNum(secondaryVal)+'</span>',
        '<span>抖动 '+intNum(stats.jitter_ms)+'</span>',
        '<span class="net-rail-loss'+lossCls+'">丢包 '+lossStr+'</span>'
      ];

      const row3Parts=[];
      if(effectiveStatus==='disabled'||((effectiveStatus==='no_data'||effectiveStatus==='paused')&&!stats.samples&&!isAlerting)){
        row3Parts.push('<span class="net-rail-status">'+labels[effectiveStatus]+'</span>');
      }else{
        const errorTitle=stats.error_attempts?' title="失败比例 '+percent(stats.error_percent)+'"':'';
        row3Parts.push('<span'+errorTitle+'>错误 '+(stats.error_count??0)+'</span>');
        if(evDelta>0){
          row3Parts.push('<span class="net-rail-ev">晚高峰 '+Math.round(evening)+' (+'+evDelta+'%)</span>');
        }
        if(isAlerting){
          row3Parts.push('<span class="net-rail-alert-txt">告警 '+duration(line.alert.duration_ms||0)+'</span>');
        }else if(effectiveStatus!=='normal'&&effectiveStatus!=='alert'){
          row3Parts.push('<span class="net-rail-status" data-tone="'+effectiveStatus+'">'+labels[effectiveStatus]+'</span>');
        }
      }

      const cls='net-rail-item'+(hidden?' is-hidden':'');
      return '<button type="button" class="'+cls+'" data-net-legend="'+escape(object.slot)+'" data-series="'+seriesNum(seriesIndex)+'" aria-pressed="'+(!hidden)+'">'+
        '<div class="net-rail-row1">'+
          '<span class="net-rail-left">'+
            '<i class="net-rail-dot" aria-hidden="true"></i>'+
            '<span class="net-rail-name" title="'+escape(name+changedNote)+'">'+escape(name)+'</span>'+
            (isAlerting?'<i class="net-rail-alert-pip" title="告警中" aria-hidden="true"></i>':'')+
            (addr?'<span class="net-rail-addr" title="'+escape(addr)+'">'+escape(addr)+'</span>':'')+
          '</span>'+
          '<span class="net-rail-stat"><small>'+primaryLabel+'</small>'+msInt(primaryVal)+'</span>'+
        '</div>'+
        '<div class="net-rail-row2">'+row2Parts.join('<span class="net-rail-sep" aria-hidden="true">·</span>')+'</div>'+
        '<div class="net-rail-row3">'+row3Parts.join('<span class="net-rail-sep" aria-hidden="true">·</span>')+'</div>'+
      '</button>';
    }

    function chartSection(result,lines,loss){
      const machine=result.machines[0];
      const resolution=lines.find(line=>line.history)?.history.resolution_ms;
      const resLabel=charts.resolutionLabel(resolution);
      const isPhone=Boolean(root.matchMedia?.('(max-width:44rem)')?.matches);
      const rangeMeta=isPhone
        ?'手指在图上滑动，看每一刻的数值'
        :(state.zoom
          ?dateTime(result.start)+' – '+dateTime(result.end)+' · 分辨率 '+resLabel
          :'分辨率 '+resLabel+' · 拖动放大');
      const railHTML=lines.map(item=>renderRailItem(item,machine)).join('');
      return '<section class="net-panel net-charts" aria-label="延迟抖动与丢包率趋势图">'+
        '<header class="net-panel-head net-charts-head">'+
          segment('chart','上图指标',[['latency','延迟'],['jitter','抖动']],state.chart)+
          '<div class="net-toolbar-right">'+
            (state.zoom?'<button type="button" class="net-reset-btn" data-net-reset>重置</button>':'')+
            '<span class="net-range-meta">'+escape(rangeMeta)+'</span>'+
          '</div>'+
        '</header>'+
        '<div class="net-chart-body">'+
          '<div class="net-charts-col">'+
            '<div class="net-plot-wrap">'+
              '<div class="net-chart net-chart-main" tabindex="0" role="group" aria-label="延迟或抖动图，方向键查看数据"></div>'+
              '<div class="net-tooltip" hidden></div>'+
            '</div>'+
            '<div class="net-loss-section">'+
              '<div class="net-subchart-head"><h3>'+loss+'</h3></div>'+
              '<div class="net-chart net-chart-loss" tabindex="0" role="group" aria-label="'+loss+'图，方向键查看数据"></div>'+
            '</div>'+
          '</div>'+
          '<div class="net-rail-wrap">'+
            '<aside class="net-legend-rail" aria-label="监测目标图例">'+railHTML+'</aside>'+
          '</div>'+
        '</div>'+
        '<div class="net-chart-legend" aria-label="图例说明">'+
          '<span class="net-lg-item"><i class="net-lg-dash" aria-hidden="true"></i><span>延迟门槛 '+machine.slow_threshold_ms+' ms</span></span>'+
          '<span class="net-lg-item"><i class="net-lg-alert" aria-hidden="true"></i><span>告警时段</span></span>'+
          '<span class="net-lg-item"><i class="net-lg-ev" aria-hidden="true"></i><span>晚高峰 20:00–23:00</span></span>'+
          '<span class="net-lg-item"><i class="net-lg-chg" aria-hidden="true"></i><span>换目标 / 口径变更</span></span>'+
          '<span class="net-lg-item"><i class="net-lg-gap" aria-hidden="true"></i><span>无数据</span></span>'+
        '</div>'+
      '</section>';
    }

    function heatChips(lines){
      return '<div class="net-chips">'+lines.map(line=>{
        const pressed=state.heatSlot===line.object.slot;
        return '<button type="button" class="net-chip" data-series="'+seriesNum(line.seriesIndex)+'" aria-pressed="'+pressed+'" data-net-heat="'+escape(line.object.slot)+'">'+
          '<i class="net-chip-dot" aria-hidden="true"></i><span>'+escape(line.name)+'</span></button>';
      }).join('')+'</div>';
    }

    function heatSection(lines){
      return '<section class="net-panel net-heat-panel" aria-label="晚高峰热力图">'+
        '<header class="net-panel-head"><h3>晚高峰 · 时段 × 日期</h3>'+
          heatChips(lines)+
          segment('heatMetric','热力图指标',[['p50_ms','延迟 p50'],[lossKey(state.protocol),lossName(state.protocol)]],state.heatMetric)+
          '<div class="net-toolbar-right"><span>最近 '+heatDays()+' 天 · 北京时间</span></div>'+
        '</header>'+
        '<div class="net-heat-content">'+heatBody()+'</div>'+
        '<div class="net-heat-legend" aria-label="热力图图例">'+
          '<span class="net-lg-item"><i class="net-hm-swatch" data-tone="normal" aria-hidden="true"></i><span>正常</span></span>'+
          '<span class="net-lg-item"><i class="net-hm-swatch" data-tone="slow" aria-hidden="true"></i><span>偏慢或有丢包、错误</span></span>'+
          '<span class="net-lg-item"><i class="net-hm-swatch" data-tone="alert" aria-hidden="true"></i><span>异常</span></span>'+
          '<span class="net-lg-item"><i class="net-hm-swatch" data-tone="no_data" aria-hidden="true"></i><span>无数据</span></span>'+
          '<span class="net-lg-item"><i class="net-hm-swatch" data-tone="has_alert" aria-hidden="true"></i><span>有告警</span></span>'+
        '</div>'+
      '</section>';
    }

    function heatBody(){
      if(heatError)return '<p class="net-empty" role="status">热力图读取失败 <button type="button" data-net-heat-retry>重试</button></p>';
      if(!heatResult)return '<p class="net-empty" role="status">正在读取热力图…</p>';
      const key=state.heatMetric,fmt=key==='p50_ms'?ms:percent;
      const slotAlerts=(lastResult?.alerts||[]).filter(a=>a.slot===state.heatSlot&&a.family===state.family&&a.protocol===state.protocol);
      const alertNow=lastResult?.now??now();
      const evening=hour=>hour>=20&&hour<23?' net-heat-evening':'';
      const hours=Array.from({length:24},(_,i)=>'<span class="net-heat-hour'+evening(i)+'">'+(i%3===0||(i>=20&&i<23)?i:'')+'</span>').join('');
      const days=heatResult.days.map((day,i)=>'<span class="net-heat-day">'+escape(day.date.slice(5))+'</span>'+
        day.hours.map((hour,j)=>{
          const value=hour[key];
          let cellTone=qualityTone[hour.state]||'no_data';
          if(key===lossKey()){
            const hasLossData=hour.samples>0&&hour.packet_loss_percent!=null;
            cellTone=hasLossData?(hour.packet_loss_percent>=20?'alert':hour.packet_loss_percent>0?'slow':'normal'):'no_data';
          }
          const metric=value==null?(key===lossKey()&&hour.old_tcp?'旧口径':'—'):fmt(value);
          const overlapMS=hour.start!=null?root.NetworkQualityCore.alertOverlapMS(hour.start,hour.start+HOUR,slotAlerts,alertNow):0;
          const hasData=hour.samples>0||hour.p50_ms!=null||hour.packet_loss_percent!=null;
          const range=day.date+' '+String(j).padStart(2,'0')+':00–'+String((j+1)%24).padStart(2,'0')+':00';
          const hint=hasData?root.NetworkQualityCore.blockMetricsSummary(range,hour,overlapMS):day.date+' '+String(j).padStart(2,'0')+':00 · '+metric+' · '+root.NetworkQualityCore.cellDetails(hour);
          const evEdge=j===20?' is-ev-start':j===22?' is-ev-end':'';
          return '<span class="net-heat-cell'+evening(j)+evEdge+(i===heatResult.days.length-1?' net-heat-last':'')+'" title="'+escape(hint)+'"'+
            ' data-tone="'+cellTone+'">'+(overlapMS>0?'<span class="nq7-alert-run net-heat-alert"></span>':'')+'</span>';
        }).join('')).join('');
      return '<div class="net-heat"><span></span>'+hours+days+'</div>';
    }

    function filteredAlerts(result){
      return (result.alerts||[]).filter(a=>
        a.family===state.family&&(state.alertTarget==='all'||a.slot===state.alertTarget)
      );
    }

    function alertSectionInner(result,lines){
      const bySlot=new Map(lines.map(line=>[line.object.slot,line]));
      const list=filteredAlerts(result);
      const shown=list.slice(0,state.alertLimit);
      const remaining=list.length-shown.length;
      const famLabel=state.family==='ipv6'?'IPv6':'IPv4';

      const targetOptions=['<option value="all"'+(state.alertTarget==='all'?' selected':'')+'>全部目标</option>']
        .concat(lines.map(l=>'<option value="'+escape(l.object.slot)+'"'+(state.alertTarget===l.object.slot?' selected':'')+'>'+escape(l.name)+'</option>'));

      const rows=shown.map(alert=>{
        const line=bySlot.get(alert.slot);
        const name=line?.name||({telecom:'电信',unicom:'联通',mobile:'移动'}[alert.slot]||'已删除的对象');
        const dot=line?'<i class="net-t-dot" data-series="'+seriesNum(line.seriesIndex)+'" aria-hidden="true"></i>':'<i class="net-t-dot" aria-hidden="true"></i>';
        const worst=[
          alert.worst_p95_ms==null?'':'p95 '+ms(alert.worst_p95_ms),
          alert.worst_failure_percent==null?'':'失败 '+percent(alert.worst_failure_percent),
          alert.worst_packet_loss_percent==null?'':'丢包 '+percent(alert.worst_packet_loss_percent)
        ].filter(Boolean).join(' · ');
        return '<tr><th scope="row">'+dot+escape(name)+'<span class="net-al-proto">'+alert.family.toUpperCase().replace('IPV','IPv')+' · '+alert.protocol.toUpperCase()+'</span></th>'+
          cell(dateTime(alert.start))+
          cell(alert.end==null?pill('alert','进行中'):dateTime(alert.end))+
          cell(duration(alert.duration_ms))+
          cell(alertReasonLabel(alert))+
          cell(worst||'—','net-muted')+'</tr>';
      }).join('');

      const tableHTML=rows
        ?table(['线路','开始','结束','持续','原因','峰值'],rows)
        :'<p class="net-empty">最近 30 天没有匹配的告警记录。</p>';

      const moreBar=remaining>0
        ?'<div class="net-alert-more-bar"><button type="button" class="net-alert-more-btn" data-net-alerts-more>再显示 50 条（还有 '+remaining+' 条）</button></div>'
        :'';

      return '<header class="net-panel-head"><h3>告警记录 · 最近 30 天</h3>'+
        '<div class="net-toolbar-right">'+
          '<select class="net-alert-filter" data-net-alert-filter aria-label="按目标筛选告警">'+targetOptions.join('')+'</select>'+
          '<span class="net-muted">'+list.length+' 次 · '+famLabel+' · 北京时间</span>'+
        '</div></header>'+tableHTML+moreBar;
    }

    function alertSection(result,lines){
      return '<section class="net-panel net-alerts" aria-label="告警记录">'+alertSectionInner(result,lines)+'</section>';
    }

    function paintAlerts(){
      if(!lastResult||!state.agent)return;
      const el=host.querySelector('.net-alerts');
      if(!el)return;
      const active=el.ownerDocument.activeElement;
      const again=!el.contains(active)?null:active.matches('[data-net-alert-filter]')?'[data-net-alert-filter]':'[data-net-alerts-more]';
      el.innerHTML=alertSectionInner(lastResult,objectLines(lastResult));
      if(again)el.querySelector(again)?.focus({preventScroll:true});
    }

    function tabletLegend(lines,at=null){
      const key=state.chart==='jitter'?'jitter_ms':state.metric;
      return lines.map(item=>{
        const reading=at==null?item.line?.stats:item.points.find(p=>p.start<=at&&p.end>at);
        const value=at==null&&key==='p50_ms'?item.line?.latest_p50_ms??reading?.[key]:reading?.[key];
        const selected=item.object.slot===tabletFocus;
        return '<button type="button" class="tablet-net-legend-item'+(tabletFocus&&!selected?' is-dimmed':'')+'" data-net-legend="'+escape(item.object.slot)+'" data-series="'+seriesNum(item.seriesIndex)+'" aria-pressed="'+selected+'"><b>'+
          escape(item.name)+'</b><span data-tablet-legend-value>'+msInt(value)+'</span><small data-tablet-legend-loss>丢包 '+lossText(reading)+'</small></button>';
      }).join('');
    }
    function paintTabletCursor(at,lines){
      tabletTime=at;
      const rail=host.querySelector('.tablet-net-legend');
      const stamp=host.querySelector('.tablet-net-timestamp');
      if(stamp){stamp.hidden=at==null;stamp.textContent=at==null?'':dateTime(at);}
      if(!rail)return;
      const key=state.chart==='jitter'?'jitter_ms':state.metric;
      for(const [index,c]of [...rail.children].entries()){
        const item=lines[index];
        const reading=at==null?item.line?.stats:item.points.find(p=>p.start<=at&&p.end>at);
        const value=at==null&&key==='p50_ms'?item.line?.latest_p50_ms??reading?.[key]:reading?.[key];
        c.querySelector('[data-tablet-legend-value]').textContent=msInt(value);
        c.querySelector('[data-tablet-legend-loss]').textContent='丢包 '+lossText(reading);
      }
    }
    function tabletFocusLine(lines){
      const item=lines.find(i=>i.object.slot===tabletFocus);
      if(!item)return '';
      const stat=item.line?.stats, other=state.metric==='p95_ms'?'p50_ms':'p95_ms';
      return '<div class="tablet-net-focus">'+escape(item.name)+' · 最近 '+msInt(item.line?.latest_p50_ms)+' · '+other.slice(0,3)+' '+msInt(stat?.[other])+
        ' · 抖动 '+msInt(stat?.jitter_ms)+' · 错误 '+percent(stat?.error_percent)+' · 晚高峰 '+msInt(item.line?.evening_p50_ms)+' · '+escape(targetAddrRaw(item.object,state.protocol)||'—')+'</div>';
    }
    function renderTabletMachine(result,machine,lines,loss){
      const focus=tabletFocusLine(lines);
      const charts=lines.length?'<section class="tablet-net-charts'+(phone()&&lines.length>3?' phone-net-many':'')+'"><div class="tablet-net-legend" role="group" aria-label="监测目标图例">'+
        tabletLegend(lines,tabletTime)+'</div>'+focus+'<div class="tablet-net-plots"><output class="tablet-net-timestamp" hidden></output>'+
        '<div class="net-chart net-chart-main" tabindex="0" aria-label="延迟或抖动图"></div>'+
        '<div class="net-chart net-chart-loss" tabindex="0" aria-label="'+loss+'图"></div>'+trafficSection(false)+'</div></section>':
        '<p class="net-empty">还没有监测目标</p>'+trafficSection(true);
      const updated=machine.last_seen??Math.max(0,...machine.lines.map(line=>line.latest_bucket_at??0));
      const summary='<div class="tablet-net-summary"><span>网络评分 <b data-m-net-score>数据不足</b></span><span>门槛 '+machine.slow_threshold_ms+
        ' / '+(2*machine.slow_threshold_ms)+' ms</span><span>30 天告警 '+machine.alerts_30d+'</span><span>更新于 '+(updated?clockTime(updated):'—')+'</span></div>';
      return controls()+charts+summary+(lines.length?heatSection(lines):'')+
        '<details class="tablet-net-alerts"'+(tabletAlerts?' open':'')+'><summary>告警记录</summary>'+alertSection(result,lines)+'</details>';
    }
    function renderMachine(result){
      const machine=result.machines[0], loss=lossName(state.protocol), lines=objectLines(result);
      if(touch())return renderTabletMachine(result,machine,lines,loss);
      return renderMachineHeader(machine)+controls()+
        (lines.length?chartSection(result,lines,loss)+trafficSection(false)+heatSection(lines):
          '<p class="net-empty">还没有监测目标</p>'+trafficSection(true))+
        alertSection(result,lines);
    }

    function trafficSection(showReset){
      return '<section class="net-panel net-traffic-panel" aria-label="流量">'+
        '<header class="net-panel-head net-traffic-head"><h3><span class="net-traffic-title">流量</span><span class="net-traffic-unit"></span></h3>'+
          (touch()?'':trafficControls())+
          '<span class="net-traffic-over" role="status" hidden>有超出刻度的时段</span>'+
          '<div class="net-toolbar-right">'+
            (showReset&&state.zoom?'<button type="button" class="net-reset-btn" data-net-reset>重置</button>':'')+
            '<span class="net-traffic-down">↓ 下载</span><span class="net-traffic-up">↑ 上传</span>'+
            '<span class="net-range-meta net-traffic-resolution"></span>'+
          '</div><span class="net-traffic-reading" hidden></span></header>'+
        '<div class="net-chart-body">'+
          '<div class="net-charts-col"><div class="net-plot-wrap" data-net-traffic-plot hidden>'+
            '<div class="net-chart net-chart-traffic" tabindex="0" role="group" aria-label="流量图，方向键查看数据"></div>'+
            '<div class="net-traffic-tip" hidden></div></div>'+
            '<div class="net-traffic-message"></div></div>'+
          '<dl class="net-traffic-stats" aria-label="流量总量和峰值" hidden></dl>'+
        '</div></section>';
    }

    function paintTraffic(){
      const panel=host.querySelector('.net-traffic-panel');
      if(!panel)return;
      const data=trafficRead?.data;
      const volume=showsVolume(data);
      const hasPlot=volume?Boolean(data.volume_buckets.length):Boolean(data?.points?.some(Boolean));
      const resolution=data?.resolution_ms;
      panel.querySelector('.net-traffic-title').textContent=(volume||!data&&state.trafficMode==='volume')?'流量':'网速';
      panel.querySelector('.net-traffic-resolution').textContent=!volume&&resolution?'分辨率 '+charts.resolutionLabel(resolution):'';
      panel.querySelector('.net-chart-traffic').setAttribute('aria-label',(volume?'流量':'网速')+'图，方向键查看数据');
      trafficControlsState(data);
      if(!hasPlot){
        panel.querySelector('.net-traffic-unit').textContent='';
        panel.querySelector('.net-traffic-over').hidden=true;
      }
      panel.querySelector('[data-net-traffic-plot]').hidden=!hasPlot;
      const message=panel.querySelector('.net-traffic-message');
      if(trafficRead?.error){
        message.innerHTML='<p class="net-empty" role="alert">流量读取失败 <button type="button" data-net-traffic-retry>重试</button></p>';
      }else if(!data){
        message.innerHTML='<p class="net-empty" role="status">正在读取流量…</p>';
      }else{
        message.innerHTML=hasPlot?'':'<p class="net-empty" role="status">这段时间没有流量数据</p>';
      }
      const stats=panel.querySelector('.net-traffic-stats');
      stats.hidden=!data;
      if(data){
        const total=(label,value)=>'<div><dt>'+label+'</dt><dd>'+charts.formatTraffic(value)+'</dd></div>';
        const peak=(label,value,cls)=>'<div'+(value&&resolution>60000?' title="最高的一分钟"':'')+
          '><dt>'+label+'</dt><dd class="'+cls+'">'+charts.formatTraffic(value?.rate,true)+
          (value?'<small>'+dateTime(value.at)+'</small>':'')+'</dd></div>';
        stats.innerHTML=total('下载总量',data.rx_total)+total('上传总量',data.tx_total)+
          peak('下行峰值',data.rx_peak,'net-traffic-down')+peak('上行峰值',data.tx_peak,'net-traffic-up');
      }
      if(chartView)chartView.setTraffic(hasPlot?data:null);
      else attachCharts(hasPlot?data:null);
    }

    function cancelTraffic(){
      trafficRead?.controller?.abort();
      trafficRead=null;
    }

    async function loadTraffic(id,range,force=false){
      const search=query(range);
      if(!id){cancelTraffic();return;}
      const same=Boolean(trafficRead&&trafficRead.id===id&&trafficRead.search===search);
      if(!force&&same){
        if(!Object.hasOwn(range,'window'))return;
        if(trafficRead.controller&&!trafficRead.controller.signal.aborted)return;
        if(!trafficRead.error&&trafficRead.loadedAt!=null&&Date.now()-trafficRead.loadedAt<TRAFFIC_FRESH_MS)return;
      }
      const keepData=same&&!trafficRead.error?trafficRead.data:null;
      cancelTraffic();
      const controller=new AbortController();
      const request=trafficRead={id,search,controller,data:keepData,error:false,loadedAt:null};
      const {signal}=controller;
      if(force&&!keepData)paintTraffic();
      try{
        const data=await read('/api/v1/web/agents/'+encodeURIComponent(id)+'/traffic/range?'+search,signal);
        if(trafficRead!==request||signal.aborted)return;
        request.controller=null;
        request.data=data;
        request.loadedAt=Date.now();
      }catch{
        if(trafficRead!==request||signal.aborted)return;
        request.controller=null;
        request.data=null;
        request.error=true;
      }
      paintTraffic();
    }

    function tooltip(lines,at,marks,focusedSlot){
      const key=state.chart==='jitter'?'jitter_ms':state.metric;
      const threshold=lastResult?.machines[0]?.slow_threshold_ms||0;
      const tagsHTML=marks.map(m=>'<span class="net-tip-tag" data-kind="'+m.kind+'">'+escape(m.label)+'</span>').join('');
      const rowsHTML=lines.map(line=>{
        const slot=line.object.slot;
        const p=line.points.find(pt=>pt.start<=at&&pt.end>at);
        const isFoc=focusedSlot===slot;
        const isDim=focusedSlot!=null&&focusedSlot!==slot;
        const inAlert=(line.alerts||[]).some(a=>at>=a.start&&at<=(a.end??Infinity));
        const entryCls='net-tip-entry'+(isFoc?' is-focused':isDim?' is-dimmed':'');
        const sAttr=' data-series="'+seriesNum(line.seriesIndex)+'"';

        if(!p||!p.samples){
          return '<div class="'+entryCls+'"'+sAttr+'>'+
            '<div class="net-tip-row">'+
              '<span class="net-tip-dot"></span>'+
              '<span class="net-tip-name">'+escape(line.name)+'</span>'+
              '<span class="net-tip-num is-muted">无数据</span>'+
              '<span class="net-tip-loss">—</span>'+
            '</div></div>';
        }
        const val=p[key];
        const isSlow=state.chart==='latency'&&threshold>0&&val!=null&&val>threshold;
        const lossVal=p.packet_loss_percent;
        const lossStr=lossText(p);
        const lossRed=lossVal!=null&&lossVal>=20;
        const lossFrac=p.old_tcp&&lossVal==null?'旧口径':(p.loss_attempts>0?p.loss_count+'/'+p.loss_attempts:'—');
        const subLine=isFoc
          ?'<div class="net-tip-sub">p95 '+ms(p.p95_ms)+' · 抖动 '+ms(p.jitter_ms)+' · 样本 '+p.samples+' · 丢包 '+lossFrac+'</div>'
          :'';
        return '<div class="'+entryCls+'"'+sAttr+'>'+
          '<div class="net-tip-row">'+
            '<span class="net-tip-dot"></span>'+
            '<span class="net-tip-name">'+escape(line.name)+(inAlert?'<i class="net-tip-alert-dot" aria-hidden="true"></i>':'')+'</span>'+
            '<span class="net-tip-num'+(isSlow?' is-slow':'')+'">'+(val==null?'—':msInt(val))+'</span>'+
            '<span class="net-tip-loss'+(lossRed?' has-loss':'')+'">'+lossStr+'</span>'+
          '</div>'+subLine+'</div>';
      }).join('');
      return '<div class="net-tip-head"><span class="net-tip-time">'+dateTime(at)+'</span><span class="net-tip-tags">'+tagsHTML+'</span></div>'+
        '<div class="net-tip-rows">'+rowsHTML+'</div>';
    }

    function updateScore(){
      const model=lastResult?.machines[0]&&root.DeviceScores?root.DeviceScores.forAgent(lastResult.machines[0]):null;
      const badgeEl=host.querySelector('.score-network-badge');
      if(badgeEl&&model)root.DeviceScores.networkBadge(badgeEl,model);
      const mobileScore=host.querySelector('[data-m-net-score]');
      if(mobileScore){
        const score=model?.network;
        const shown=typeof score?.score==='number'&&['SSS','SS','S','A','B','C','D'].includes(score.grade);
        mobileScore.textContent=shown?String(Math.round(score.score)):'数据不足';
      }
    }

    function attachCharts(traffic){
      const boxes=[...host.querySelectorAll('.net-chart-main, .net-chart-loss')];
      const trafficBox=host.querySelector('.net-chart-traffic');
      if(!boxes.length&&!traffic)return;
      const result=lastResult;
      const range=result||traffic;
      if(!range)return;
      const lines=boxes.length?objectLines(result):[];
      chartView=charts.attach(boxes,{
        start:range.start,end:range.end,lines,
        metric:state.chart==='jitter'?'jitter_ms':state.metric,lossKey:lossKey(state.protocol),smooth:state.smooth,
        threshold:result?.machines[0].slow_threshold_ms,
        tablet:touch(),
        pinnedFocus:tabletFocus,
        initialCursor:tabletTime,
        onCursor:touch()?at=>paintTabletCursor(at,lines):null,
        onZoom:([start,end])=>{const lo=Math.max(start,Math.floor(now()-30*DAY+3000));if(lo>=end)return;state.zoom=[lo,end];void load(true);},
        tooltip,
        rail:host.querySelector('.net-legend-rail'),
        tooltipEl:host.querySelector('.net-tooltip'),
        trafficBox,
        trafficTip:host.querySelector('.net-traffic-tip'),
        trafficReading:host.querySelector('.net-traffic-reading'),
        trafficLimit:()=>trafficScales[state.trafficScale],
        volumeMode:showsVolume,
        volumeLimit:data=>volumeTops[data.volume_resolution_ms]?.[state.volumeScale]??null
      });
      chartView.setTraffic(traffic);
    }

    function repaint(){
      if(state.agent==null){chartView?.dispose();chartView=null;lastFleetHTML='';return;}
      paintPhoneTools();
      if(tablet()){
        tabletOptions=Boolean(host.querySelector('.tablet-net-options')?.open);
        tabletAlerts=Boolean(host.querySelector('.tablet-net-alerts')?.open);
      }
      const scroller=touch()?host.closest('.tablet-body,.phone-body'):null, savedScroll=scroller?.scrollTop;
      if(state.agent===''){
        const nextHTML=!lastResult
          ?(title('网络状态','')+controls()+
            (loadError?'<p class="net-empty" role="alert">读取网络状态失败 <button type="button" data-net-retry>重试</button></p>':'<p class="net-empty" role="status">正在读取网络状态…</p>'))
          :renderFleet(lastResult);
        if(nextHTML===lastFleetHTML)return;
        if(fleetGuard.defer(()=>repaint()))return;
        chartView?.dispose();chartView=null;
        paintedAgent=state.agent;
        lastFleetHTML=nextHTML;
        host.innerHTML=nextHTML;
        if(scroller)scroller.scrollTop=savedScroll;
        return;
      }
      chartView?.dispose();chartView=null;
      lastFleetHTML='';
      paintedAgent=state.agent;
      if(!lastResult){
        const name=agents.find(m=>m.agent_id===state.agent)?.name||summaries.find(m=>m.agent_id===state.agent)?.name;
        host.innerHTML=title(escape(name||'网络状态'),name?'网络状态':'')+controls()+
          (loadError?'<p class="net-empty" role="alert">读取网络状态失败 <button type="button" data-net-retry>重试</button></p>':'<p class="net-empty" role="status">正在读取网络状态…</p>')+
          trafficSection(true)+
          // Keeps the page as tall as it was, so reading the same device again does not throw
          // someone who is scrolled down back to the top. An attribute, not an inline style (CSP).
          (loading&&heldHeight?'<svg class="net-hold" width="1" height="'+heldHeight+'" aria-hidden="true"></svg>':'');
        paintTraffic();
        return;
      }
      host.innerHTML=renderMachine(lastResult);
      if(scroller)scroller.scrollTop=savedScroll;
      updateScore();
      paintTraffic();
    }

    async function load(refreshTraffic=false){
      pageRead?.abort();heatRead?.abort();
      const request=pageRead=new AbortController(),signal=request.signal,id=state.agent,range=timeParams(),params={...baseParams(),...range};
      const location=fleetURL+'?'+query({...params,...(id?{agent_id:id}:{view:'card'})});
      void loadTraffic(id,range,refreshTraffic);
      heldHeight=id&&id===paintedAgent?host.offsetHeight:0;
      const cached=viewed.get(location)||null;
      lastResult=cached;
      loading=true;loadError='';heatResult=null;heatError='';repaint();
      try{
        const result=await read(location,signal);
        if(request!==pageRead||signal.aborted)return;
        clockOffset=result.now-Date.now();
        if(id){
          const machine=result.machines[0];
          if(!machine)throw Error('找不到这台机器');
          const objects=machine.objects;
          for(const slot of state.hidden)if(!objects.some(o=>o.slot===slot))state.hidden.delete(slot);
          if(state.hidden.size>=objects.length)state.hidden.clear();
          if(!objects.some(o=>o.slot===state.heatSlot))state.heatSlot=objects[0]?.slot||null;
          if(state.alertTarget!=='all'&&!objects.some(o=>o.slot===state.alertTarget))state.alertTarget='all';
          void loadHeat();
          const lines=objects.map(o=>read(endpoint(id,'range')+'?'+query({...baseParams(),...range,slot:o.slot}),signal));
          const [alerts,...histories]=await Promise.all([read(endpoint(id,'alerts'),signal),...lines]);
          result.alerts=alerts;result.histories=histories;
        }else{
          summaries=result.machines;renderNav();
        }
        if(request!==pageRead||signal.aborted)return;
        lastResult=result;loading=false;repaint();
        viewed.delete(location);
        viewed.set(location,result);
        if(viewed.size>12)viewed.delete(viewed.keys().next().value);
      }catch(error){
        if(request!==pageRead||signal.aborted)return;
        lastResult=cached;
        loading=false;loadError=error.message||'请求失败';repaint();
      }
    }

    function paintHeat(){
      const heat=host.querySelector('.net-heat-content');
      if(heat)heat.innerHTML=heatBody();
    }

    async function loadHeat(){
      heatRead?.abort();
      if(!state.heatSlot)return;
      const request=heatRead=new AbortController(),signal=request.signal;
      heatResult=null;heatError='';paintHeat();
      try{
        const data=await read(endpoint(state.agent,'heatmap')+'?'+query({...baseParams(),slot:state.heatSlot,days:heatDays()}),signal);
        if(signal.aborted||request!==heatRead)return;
        heatResult=data;paintHeat();
      }catch(error){
        if(signal.aborted||request!==heatRead)return;
        heatError=error.message||'请求失败';paintHeat();
      }
    }

    function handleClick(e){
      const destination=e.target.closest('[data-net-agent]');
      if(destination){if(tablet())dispatch('select-device');if(phone())phoneEvent('select-device');select(destination.dataset.netAgent);return;}
      const filter=e.target.closest('[data-tablet-net-filter]');
      if(filter){dispatch('network-filter',filter);return;}
      const quick=e.target.closest('[data-tablet-net-quick]');
      if(quick){dispatch('network-quick',quick.dataset.tabletNetQuick);return;}
      const control=e.target.closest('[data-net-control]');
      if(control){
        const key=control.dataset.netControl,value=control.dataset.netValue;
        const inPhoneOptions=Boolean(phoneOptions?.contains(control));
        if(inPhoneOptions){
          for(const peer of control.parentNode.querySelectorAll('[data-net-control]')){
            if(peer.dataset.netControl===key)peer.setAttribute('aria-pressed',String(peer===control));
          }
        }
        const preferenceKey={trafficScale:SCALE_KEY,volumeScale:VOLUME_KEY,trafficMode:MODE_KEY}[key];
        if(preferenceKey){
          state[key]=value;
          try{root.localStorage.setItem(preferenceKey,value);}catch{/* The choice still holds for this page. */}
          paintTraffic();return;
        }
        if(key==='window'){
          customError='';
          if(value==='custom'){
            state.customOpen=true;
            if(inPhoneOptions){
              phoneOptions.querySelector('.net-custom')?.remove();
              phoneOptions.insertAdjacentHTML('beforeend',customRange());
              phoneOptions.querySelector('.net-custom input')?.focus();
            }else{repaint();host.querySelector('.net-custom input')?.focus();}
            return;
          }
          state.customOpen=false;state.custom=null;state.zoom=null;
          if(inPhoneOptions)phoneEvent('close-network-options');
        }
        if(key==='family'){state.alertLimit=20;}
        state[key]=value;
        if(key==='protocol'&&state.heatMetric!=='p50_ms')state.heatMetric=lossKey(state.protocol);
        if(['metric','chart','heatMetric'].includes(key)){repaint();return;}
        void load(key==='window');return;
      }
      const legend=e.target.closest('[data-net-legend]');
      if(legend){
        const slot=legend.dataset.netLegend;
        if(touch()){
          tabletFocus=tabletFocus===slot?null:slot;
          repaint();return;
        }
        if(state.hidden.has(slot))state.hidden.delete(slot);
        else if(state.hidden.size+1<lastResult.machines[0].objects.length)state.hidden.add(slot);
        else return;
        repaint();host.querySelector('[data-net-legend="'+slot+'"]')?.focus();return;
      }
      const heat=e.target.closest('[data-net-heat]');
      if(heat){
        state.heatSlot=heat.dataset.netHeat;
        for(const button of host.querySelectorAll('[data-net-heat]'))button.setAttribute('aria-pressed',String(button===heat));
        void loadHeat();return;
      }
      if(e.target.closest('[data-net-alerts-more]')){
        state.alertLimit+=50;
        paintAlerts();
        return;
      }
      if(e.target.closest('[data-net-heat-retry]')){void loadHeat();return;}
      if(e.target.closest('[data-net-traffic-retry]')){void loadTraffic(state.agent,timeParams(),true);return;}
      if(e.target.closest('[data-net-reset]')){state.zoom=null;void load(true);return;}
      if(e.target.closest('[data-net-retry]'))void load(true);
    }

    host.addEventListener('click',handleClick,{signal:events.signal});
    host.ownerDocument.addEventListener('click',e=>{
      if(!phone()||state.agent==null)return;
      const menu=e.target.closest?.('#phone-net-tools [data-phone-net-menu]');
      if(menu)showPhoneOptions(menu.dataset.phoneNetMenu);
      else if(phoneOptions?.contains(e.target))handleClick(e);
    },{signal:events.signal});
    host.ownerDocument.addEventListener('change',e=>{
      if(phoneOptions?.contains(e.target)&&e.target.matches('[data-net-smooth]')){
        state.smooth=e.target.checked;repaint();
      }
    },{signal:events.signal});
    host.ownerDocument.addEventListener('device-scores-changed',updateScore,{signal:events.signal});
    const paletteChanged=()=>{if(state.agent!=null&&lastResult&&!loading&&!loadError)repaint();};
    root.addEventListener?.('404-probe:themechange',paletteChanged,{signal:events.signal});
    root.addEventListener?.('404-probe:skinchange',paletteChanged,{signal:events.signal});
    nav?.addEventListener('click',handleClick,{signal:events.signal});
    host.addEventListener('change',e=>{
      if(e.target.matches('[data-tablet-window]')){
        if(e.target.value==='custom'){state.customOpen=true;repaint();host.querySelector('.net-custom input')?.focus();return;}
        state.window=e.target.value;state.customOpen=false;state.custom=null;state.zoom=null;tabletTime=null;
        void load(true);return;
      }
      if(e.target.matches('[data-net-smooth]')){
        state.smooth=e.target.checked;
        repaint();
        host.querySelector('[data-net-smooth]')?.focus();
        return;
      }
      if(e.target.matches('[data-net-alert-filter]')){
        state.alertTarget=e.target.value||'all';
        state.alertLimit=20;
        paintAlerts();
      }
    },{signal:events.signal});
    host.ownerDocument.addEventListener('submit',e=>{
      const inPhoneOptions=phoneOptions?.contains(e.target);
      if(!e.target.matches('.net-custom')||!host.contains(e.target)&&!inPhoneOptions)return;
      e.preventDefault();
      const at=now(),start=parseInput(e.target.elements.start.value),end=parseInput(e.target.elements.end.value);
      if(!Number.isFinite(start)||!Number.isFinite(end)||start>=end||end>at||start<at-30*DAY-60000){
        customError='请选择最近 30 天中有效的起止时间。';
        e.target.querySelector('.net-custom-error').textContent=customError;
        return;
      }
      customError='';state.custom=[Math.max(start,at-30*DAY+3000),end];state.zoom=null;
      if(inPhoneOptions)phoneEvent('close-network-options');
      void load(true);
    },{signal:events.signal});
    return {show,updateAgents,close(){show(null);fleetGuard.close();events.abort();}};
  }
  const api={create,alertReasonLabel};
  if(typeof module==='object'&&module.exports)module.exports=api;
  else root.NetworkStatus=api;
})(globalThis);
