(function(root){
  'use strict';
  const charts=root.NetworkStatusCharts;
  const HOUR=3600000, DAY=24*HOUR, BEIJING=8*HOUR;
  const windows={'1h':HOUR,'24h':DAY,'7d':7*DAY,'30d':30*DAY};
  const labels={normal:'正常',slow:'偏慢或失败多',alert:'告警',no_data:'没数据',disabled:'未启用',offline:'离线',paused:'暂停'};
  const scopeNote='告警只按 TCP 判定。TCP 丢包率按连接超时计算，旧口径仍显示延迟。';
  const reasonLabels={dns_error:'DNS',dns_timeout:'DNS 超时',not_found:'域名不存在',no_address:'无解析地址',unsafe_address:'非公网地址',icmp_error:'ICMP 错误',timeout:'超时',refused:'拒绝',network_error:'网络错误',
    connect_timeout:'连接超时',connect_refused:'连接被拒绝',icmp_timeout:'回包超时',no_route:'无路由',
    unsupported:'不支持',internal_error:'内部错误',target_abnormal:'目标异常',local_error:'本机错误'};
  const escape=value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const number=value=>Number.isFinite(value)?(Math.abs(value)>=100?value.toFixed(0):Number(value.toFixed(1)).toString()):'—';
  const ms=value=>value==null?'—':number(value)+' ms';
  const percent=value=>value==null?'—':number(value)+'%';
  const dateTime=at=>new Date(at+BEIJING).toISOString().slice(5,16).replace('T',' ');
  const inputTime=at=>new Date(at+BEIJING).toISOString().slice(0,16);
  const parseInput=value=>Date.parse(value+'Z')-BEIJING;
  const symbol=status=>'<i class="net-dot" data-tone="'+status+'" aria-hidden="true"></i>';
  const badge=machine=>machine.server_local?'<small class="net-badge">Server</small>':'';
  const pill=(status,text)=>'<span class="net-pill" data-tone="'+status+'">'+escape(text||labels[status])+'</span>';
  const cell=(value,cls='net-number')=>'<td class="'+cls+'">'+value+'</td>';
  const title=(text,aside='')=>'<header class="net-heading"><h2>'+text+'</h2><span class="net-muted">'+aside+'</span></header>';
  const swatch=color=>'<i class="net-swatch" style="--net-line:'+color+'" aria-hidden="true"></i>';
  const columns=headers=>'<thead><tr>'+headers.map(head=>'<th scope="col">'+escape(head)+'</th>').join('')+'</tr></thead>';
  const table=(headers,rows,extra='')=>'<div class="net-table-scroll"><table class="net-table '+extra+'">'+columns(headers)+'<tbody>'+rows+'</tbody></table></div>';
  const endpoint=(id,suffix)=>'/api/v1/web/agents/'+encodeURIComponent(id)+'/network-quality/'+suffix;
  const lossKey=()=>'packet_loss_percent';
  const lossName=()=>'丢包率';
  const lossText=stats=>stats?.old_tcp&&stats.packet_loss_percent==null?'旧口径':percent(stats?.packet_loss_percent);
  const qualityTone={gray:'no_data',green:'normal',yellow:'slow',red:'alert'};
  const targetLabel=(object,i)=>object.region||object.isp?root.NetworkQualityCore.cardLabel({slots:[object]},object.slot):object.host||'对象 '+(i+1);
  const tone=(status)=>Object.hasOwn(labels,status)?status:'no_data';
  const machineTone=m=>m.status==='online'?(m.current_alerts?'alert':'normal'):tone(m.status);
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
  function targetText(object,protocol){
    if(!object.host)return '—';
    if(protocol==='icmp'||!object.port)return escape(object.host);
    return escape((object.host.includes(':')?'['+object.host+']':object.host)+':'+object.port);
  }
  function info(label,value){
    return '<div><span>'+label+'</span><strong>'+value+'</strong></div>';
  }
  function create({host,nav,read,select,onClearFilter=()=>{}}){
    const state={agent:null,window:'24h',family:'ipv4',protocol:'tcp',metric:'p50_ms',chart:'latency',smooth:false,
      customOpen:false,custom:null,zoom:null,hidden:new Set(),heatSlot:null,heatMetric:'p50_ms'};
    const fleetURL='/api/v1/web/network-quality/fleet';
    const events=new AbortController();
    let pageRead,heatRead,disposeCharts,lastResult,heatResult,heatError='',loadError='',customError='';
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
      const filterLabel=filterView?.filterLabel||'';
      const segmented=Boolean(filterView?.segmented);
      let sections;
      if(filterView){
        sections=filterView.sections.map(s=>({id:s.id,name:s.name,items:s.items.map(toNavItem)}));
      }else{
        const list=agents.length?agents.map(m=>({...fallback.get(m.agent_id),...m})):[...summaries];
        list.sort((a,b)=>a.name.localeCompare(b.name,'zh-CN'));
        sections=[{id:'__all',name:'全部设备',items:list}];
      }
      const key=JSON.stringify([state.agent,filterLabel,segmented,filterView?.totalCount||0,
        sections.map(s=>[s.id,s.name,s.items.map(m=>[m.agent_id,m.name,m.status,m.server_local,m.current_alerts])])]);
      if(key===navKey)return;
      navKey=key;
      const parts=[];
      if(filterLabel){
        parts.push('<div class="panel-filter-bar" data-filter-bar><span class="panel-filter-label" title="筛选：'+escape(filterLabel)+'">筛选：'+escape(filterLabel)+'</span>'+
          '<button type="button" class="panel-filter-clear" data-clear-filter aria-label="清除筛选" title="清除筛选">×</button></div>');
      }
      const renderRow=m=>'<button type="button" class="panel-item net-machine-nav" data-net-agent="'+escape(m.agent_id)+'"'+
        (state.agent===m.agent_id?' aria-current="page"':'')+'>'+symbol(machineTone(m))+'<span>'+escape(m.name)+'</span>'+badge(m)+'</button>';
      const totalShown=sections.reduce((n,s)=>n+s.items.length,0);
      if(totalShown===0&&filterView&&filterView.totalCount>0){
        parts.push('<div class="panel-drawer-empty">没有符合筛选的设备</div>');
      }else if(segmented){
        for(const sec of sections){
          if(!sec.items.length)continue;
          parts.push('<div class="panel-group-header" data-group-id="'+escape(sec.id)+'"><span>'+escape(sec.name)+'</span><small>'+sec.items.length+'</small></div>');
          for(const m of sec.items)parts.push(renderRow(m));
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
      const nextFleetKey=filterView?JSON.stringify([filterView.segmented,filterView.filterLabel,filterView.sections.map(s=>[s.id,s.name,s.items.map(a=>a.agent_id)])]):'';
      if(nextFleetKey!==fleetViewKey){
        fleetViewKey=nextFleetKey;
        if(state.agent===''&&lastResult&&!loading&&!loadError)repaint();
      }
    }
    function show(id){
      if(id===state.agent)return;
      state.agent=id;
      state.zoom=null;state.custom=null;state.customOpen=false;state.hidden.clear();state.heatSlot=null;lastResult=null;
      renderNav();
      if(id==null){pageRead?.abort();heatRead?.abort();disposeCharts?.();disposeCharts=null;return;}
      void load();
    }
    function controls(){
      const win=segment('window','时间范围',[['1h','1 小时'],['24h','24 小时'],['7d','7 天'],['30d','30 天'],['custom','自定义…']],state.customOpen?'custom':state.window);
      const family=segment('family','地址族',[['ipv4','IPv4'],['ipv6','IPv6']],state.family);
      const proto=segment('protocol','协议',[['tcp','TCP'],['icmp','ICMP']],state.protocol);
      const detail=state.agent?segment('metric','延迟统计',[['p50_ms','p50'],['p95_ms','p95'],['mean_ms','平均']],state.metric)+
        '<label class="net-smooth"><input type="checkbox" data-net-smooth'+(state.smooth?' checked':'')+'> 平滑</label>':'';
      let custom='';
      if(state.customOpen){
        const at=now(),range=state.custom||[lastResult?.start??at-windows[state.window],lastResult?.end??at];
        custom='<form class="net-custom"><label>从 <input name="start" type="datetime-local" required value="'+inputTime(range[0])+'"></label>'+
          '<label>到 <input name="end" type="datetime-local" required value="'+inputTime(range[1])+'"></label><button type="submit">应用</button>'+
          '<small class="net-muted">北京时间，最多 30 天前</small><span role="alert" class="net-custom-error">'+escape(customError)+'</span></form>';
      }
      return '<div class="net-controls">'+win+family+proto+detail+'</div>'+custom;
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
          if(!object)return cell('—');
          const line=lines.get(object.slot),status=objectTone(object,line);
          const emptyLabel=status==='disabled'||status==='no_data'?labels[status]:'';
          const showStats=line&&(!emptyLabel||line.stats.samples>0);
          return '<td><div class="net-cell" data-tone="'+(status==='disabled'?status:qualityTone[line?.stats?.state]||status)+'"><div>'+
            (name?'':'<small class="net-object-name">'+escape(targetLabel(object,i))+'</small>')+
            (showStats?(emptyLabel?'<small>'+emptyLabel+'</small>':'')+
              '<strong>'+ms(line.stats.p50_ms)+'</strong><small>抖动 '+number(line.stats.jitter_ms)+' · ' +loss+' '+lossText(line.stats)+'</small>':
              '<strong>'+emptyLabel+'</strong>')+'</div>'+(showStats?charts.spark(line.spark):'')+'</div></td>';
        }).join('');
        const alert=machine.lines.find(line=>line.alert);
        const object=alert&&machine.objects.find(o=>o.slot===alert.slot);
        const status=machineTone(machine);
        const description=status==='alert'?(alert?'告警 · '+targetLabel(object,machine.objects.indexOf(object))+' · 已持续 '+duration(alert.alert.duration_ms):'告警 · '+machine.current_alerts+' 条'):
          status==='offline'&&machine.offline_since?'离线 '+duration(result.now-machine.offline_since):labels[status];
        const id=escape(machine.agent_id);
        return '<tr data-net-agent="'+id+'"><th scope="row"><button type="button" class="net-machine-link" data-net-agent="'+id+'">'+
          symbol(status)+escape(machine.name)+badge(machine)+'</button></th>'+quality+cell(pill(status,description),'')+cell(machine.alerts_30d||'—')+'</tr>';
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
    function renderFleet(result){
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
      const aside=filterView.filterLabel?visibleCount+' / '+allMachines.length+' 台':'全部 '+allMachines.length+' 台';
      if(visibleCount===0){
        return title('网络状态',aside)+controls()+'<p class="net-empty">'+(allMachines.length?'没有符合筛选的设备':'还没有设备')+'</p>';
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
      return machine.objects.map((object,i)=>({object,name:targetLabel(object,i),color:charts.color?charts.color(i):charts.colors[i],hidden:state.hidden.has(object.slot),
        line:machine.lines.find(line=>line.slot===object.slot),history:histories[i],points:histories[i]?.points||[],
        changes:histories[i]?.target_changes||[],semanticsChange:histories[i]?.semantics_change_at,
        alerts:result.alerts.filter(alert=>alert.slot===object.slot&&alert.family===state.family&&alert.protocol===state.protocol)}));
    }
    function renderMachine(result){
      const machine=result.machines[0], loss=lossName(state.protocol),key=lossKey(state.protocol),lines=objectLines(result);
      const lastData=machine.last_seen??Math.max(0,...machine.lines.map(line=>line.latest_bucket_at??0));
      const seen=lastData?dateTime(lastData)+'（北京时间）':'—';
      const skew=machine.quality_clock_skewed?' <small class="net-warn">Agent 时钟偏差超过 1 分钟</small>':'';
      const strip='<div class="net-strip">'+info('出口地区',escape(machine.country_code||'—'))+
        info('监测对象',lines.length+' 个 · '+(state.family==='ipv6'?'IPv6':'IPv4')+' · '+state.protocol.toUpperCase())+
        info('当前告警',machine.current_alerts?'<span class="net-danger">'+machine.current_alerts+'</span>':'0')+
        info('30 天告警',machine.alerts_30d+' 次')+info('延迟门槛',machine.slow_threshold_ms+' ms（黄）/ '+2*machine.slow_threshold_ms+' ms（红）')+
        info('最近数据',seen+(machine.status==='paused'?'（已暂停）':'')+skew)+
        info('网络评分','<button type="button" class="score-network-badge">数据不足</button>')+'</div>';
      const rows=lines.map(({object,name,color,line,history})=>{
        const stats=line?.stats||{},evening=line?.evening_p50_ms,delta=evening!=null&&stats.p50_ms>0?(evening/stats.p50_ms-1)*100:null;
        const comparison=delta==null?'':' <small'+(delta>25?' class="net-warn"':'')+'>'+(delta>=0?'+':'')+Math.round(delta)+'%</small>';
        const changed=history?.last_target_change_at,days=changed==null?null:Math.floor((result.now-changed)/DAY);
        const laneStatus=objectTone(object,line);
        const status=machine.status==='paused'&&laneStatus!=='disabled'?'paused':laneStatus;
        const text=status==='alert'?'告警 · 已持续 '+duration(line.alert?.duration_ms||0):labels[status];
        return '<tr><th scope="row">'+swatch(color)+escape(name)+(days==null?'':'<small class="net-changed">'+(days<1?'今天':days+' 天前')+'换过目标</small>')+
          '</th>'+cell(targetText(object,state.protocol),'net-address')+cell(number(line?.latest_p50_ms))+cell(number(stats.p50_ms))+
          cell(number(stats.p95_ms))+cell(number(stats.jitter_ms))+cell('<strong>'+number(evening)+'</strong>'+comparison)+
          cell(lossText(stats))+(state.protocol==='tcp'?cell(stats.error_attempts?stats.error_count+'（'+percent(stats.error_percent)+'）':'—'):'')+cell(pill(status,text),'')+'</tr>';
      }).join('');
      const tableHTML=lines.length?table(['名称','目标','最近','p50','p95','抖动','晚高峰 p50',loss,...(state.protocol==='tcp'?['错误']:[]),'状态'],rows):'<p class="net-empty">还没有监测目标</p>';
      const note='<p class="net-note">单位 ms，晚高峰 = 北京时间 20:00–23:00</p>';
      return title(escape(machine.name)+badge(machine),'网络状态')+controls()+strip+tableHTML+note+
        (lines.length?chartSection(lines,loss)+heatSection(lines):'')+alertSection(result,lines);
    }
    function chips(lines,heat){
      return '<div class="net-chips">'+lines.map(line=>{
        const pressed=heat?state.heatSlot===line.object.slot:!line.hidden;
        return '<button type="button" class="net-chip" aria-pressed="'+pressed+'" data-net-'+(heat?'heat':'legend')+'="'+escape(line.object.slot)+'">'+
          swatch(line.color)+escape(line.name)+'</button>';
      }).join('')+'</div>';
    }
    function chartSection(lines,loss){
      const resolution=lines.find(line=>line.history)?.history.resolution_ms;
      return '<section class="net-panel net-charts"><header class="net-panel-head">'+segment('chart','上图指标',[['latency','延迟'],['jitter','抖动']],state.chart)+chips(lines,false)+
        '<span class="net-spacer"></span><small class="net-muted">拖动放大</small>'+
        (state.zoom?'<button type="button" data-net-reset>重置</button>':'')+'</header>'+
        '<div class="net-chart" tabindex="0" role="group" aria-label="延迟或抖动图，方向键查看数据"></div>'+
        '<header class="net-panel-head"><h3>'+loss+'</h3></header><div class="net-chart" tabindex="0" role="group" aria-label="'+loss+'图，方向键查看数据"></div>'+
        '</section>';
    }
    function heatSection(lines){
      return '<section class="net-panel" aria-label="晚高峰热力图"><header class="net-panel-head"><h3>晚高峰 · 时段 × 日期</h3>'+
        chips(lines,true)+segment('heatMetric','热力图指标',[['p50_ms','延迟 p50'],[lossKey(state.protocol),lossName(state.protocol)]],state.heatMetric)+
        '<span class="net-spacer"></span><small class="net-muted">最近 '+heatDays()+' 天 · 北京时间</small></header><div class="net-heat-content">'+heatBody()+'</div></section>';
    }
    function heatBody(){
      if(heatError)return '<p class="net-empty" role="status">热力图读取失败 <button type="button" data-net-heat-retry>重试</button></p>';
      if(!heatResult)return '<p class="net-empty" role="status">正在读取热力图…</p>';
      const key=state.heatMetric,fmt=key==='p50_ms'?ms:percent;
      const slotAlerts=(lastResult?.alerts||[]).filter(a=>a.slot===state.heatSlot&&a.family===state.family&&a.protocol===state.protocol);
      const alertNow=lastResult?.now??now();
      const evening=hour=>hour>=20&&hour<23?' net-heat-evening':'';
      const hours=Array.from({length:24},(_,i)=>'<span class="net-heat-hour'+evening(i)+'">'+(i%3===0||i===20||i===22?i:'')+'</span>').join('');
      const days=heatResult.days.map((day,i)=>'<span class="net-heat-day">'+escape(day.date.slice(5))+'</span>'+
        day.hours.map((hour,j)=>{
          const value=hour[key],tone=qualityTone[hour.state]||'no_data';
          const metric=value==null?(key===lossKey()&&hour.old_tcp?'旧口径':'—'):fmt(value);
          const overlapMS=hour.start!=null?root.NetworkQualityCore.alertOverlapMS(hour.start,hour.start+HOUR,slotAlerts,alertNow):0;
          const hasData=hour.samples>0||hour.p50_ms!=null||hour.packet_loss_percent!=null;
          const range=day.date+' '+String(j).padStart(2,'0')+':00–'+String((j+1)%24).padStart(2,'0')+':00';
          const hint=hasData?root.NetworkQualityCore.blockMetricsSummary(range,hour,overlapMS):day.date+' '+String(j).padStart(2,'0')+':00 · '+metric+' · '+root.NetworkQualityCore.cellDetails(hour);
          return '<span class="net-heat-cell'+evening(j)+(i===heatResult.days.length-1?' net-heat-last':'')+'" title="'+escape(hint)+'"'+
            ' data-tone="'+tone+'">'+(overlapMS>0?'<span class="nq7-alert-run net-heat-alert"></span>':'')+'</span>';
        }).join('')).join('');
      return '<div class="net-heat-scroll"><div class="net-heat"><span></span>'+hours+days+'</div></div>';
    }
    function alertSection(result,lines){
      const bySlot=new Map(lines.map(line=>[line.object.slot,line])),alerts=result.alerts;
      const rows=alerts.map(alert=>{
        const line=bySlot.get(alert.slot),name=line?.name||({telecom:'电信',unicom:'联通',mobile:'移动'}[alert.slot]||'已删除的对象');
        const worst=[alert.worst_p95_ms==null?'':'p95 '+ms(alert.worst_p95_ms),alert.worst_failure_percent==null?'':'失败 '+percent(alert.worst_failure_percent),
          alert.worst_packet_loss_percent==null?'':'丢包 '+percent(alert.worst_packet_loss_percent)].filter(Boolean).join(' · ');
        return '<tr><th scope="row">'+(line?swatch(line.color):'')+escape(name)+' <small class="net-muted">'+alert.family.toUpperCase().replace('IPV','IPv')+' · '+alert.protocol.toUpperCase()+'</small></th>'+
          cell(dateTime(alert.start))+cell(alert.end==null?pill('alert','进行中'):dateTime(alert.end))+cell(duration(alert.duration_ms))+cell(alert.reason==='loss'?'丢包':'延迟 / 失败')+cell(worst||'—','net-muted')+'</tr>';
      }).join('');
      return '<section class="net-panel net-alerts"><header class="net-panel-head"><h3>告警记录 · 最近 30 天</h3><span class="net-spacer"></span><small class="net-muted">'+
        alerts.length+' 次 · 北京时间</small></header>'+(rows?table(['线路','开始','结束','持续','原因','最差时'],rows):'<p class="net-empty">最近 30 天没有告警。</p>')+'</section>';
    }
    function tooltip(lines,at,marks){
      const key=lossKey(state.protocol),loss=lossName(state.protocol);
      return '<strong>'+dateTime(at)+'（北京时间）</strong>'+(marks.length?'<small class="net-warn">'+marks.map(escape).join('、')+'</small>':'')+
        lines.map(line=>{
          const p=line.points.find(p=>p.start<=at&&p.end>at);
          const heading='<b>'+swatch(line.color)+escape(line.name)+'</b>';
          if(!p?.samples)return '<div>'+heading+' <small>无数据</small></div>';
          const reasons=Object.entries(p.categories||{}).filter(([k,n])=>n>0&&!['success','ok'].includes(k))
            .map(([k,n])=>escape(reasonLabels[k]||k)+' '+n).join(' · ');
          return '<div>'+heading+'<small>'+escape(root.NetworkQualityCore.cellDetails(p))+'</small><small>p95 '+ms(p.p95_ms)+' · 抖动 '+ms(p.jitter_ms)+'</small>'+
            (reasons?'<small>'+reasons+'</small>':'')+'</div>';
        }).join('');
    }
    function updateScore(){
      const badge=host.querySelector('.score-network-badge');
      if(badge && lastResult?.machines[0] && root.DeviceScores){
        root.DeviceScores.networkBadge(badge,root.DeviceScores.forAgent(lastResult.machines[0]));
      }
    }
    function repaint(){
      disposeCharts?.();disposeCharts=null;
      if(state.agent==null)return;
      if(loading||loadError||!lastResult){
        const name=agents.find(m=>m.agent_id===state.agent)?.name||summaries.find(m=>m.agent_id===state.agent)?.name;
        host.innerHTML=title(escape(name||'网络状态'),name?'网络状态':'')+controls()+
          (loadError?'<p class="net-empty" role="alert">读取网络状态失败 <button type="button" data-net-retry>重试</button></p>':'<p class="net-empty" role="status">正在读取网络状态…</p>');
        return;
      }
      host.innerHTML=state.agent?renderMachine(lastResult):renderFleet(lastResult);
      if(state.agent)updateScore();
      const boxes=[...host.querySelectorAll('.net-chart')];
      if(boxes.length)disposeCharts=charts.attach(boxes,{start:lastResult.start,end:lastResult.end,lines:objectLines(lastResult),
        metric:state.chart==='jitter'?'jitter_ms':state.metric,lossKey:lossKey(state.protocol),smooth:state.smooth,
        threshold:lastResult.machines[0].slow_threshold_ms,onZoom:range=>{state.zoom=range;void load();},tooltip});
    }
    async function load(){
      pageRead?.abort();heatRead?.abort();
      const request=pageRead=new AbortController(),signal=request.signal,id=state.agent,params={...baseParams(),...timeParams()};
      loading=true;loadError='';heatResult=null;heatError='';repaint();
      try{
        const result=await read(fleetURL+'?'+query({...params,...(id?{agent_id:id}:{view:'card'})}),signal);
        if(request!==pageRead||signal.aborted)return;
        clockOffset=result.now-Date.now();
        if(id){
          const machine=result.machines[0];
          if(!machine)throw Error('找不到这台机器');
          const objects=machine.objects;
          for(const slot of state.hidden)if(!objects.some(o=>o.slot===slot))state.hidden.delete(slot);
          if(state.hidden.size>=objects.length)state.hidden.clear();
          if(!objects.some(o=>o.slot===state.heatSlot))state.heatSlot=objects[0]?.slot||null;
          void loadHeat();
          const range=timeParams();
          const lines=objects.map(o=>read(endpoint(id,'range')+'?'+query({...baseParams(),...range,slot:o.slot}),signal));
          const [alerts,...histories]=await Promise.all([read(endpoint(id,'alerts'),signal),...lines]);
          result.alerts=alerts;result.histories=histories;
        }else{
          summaries=result.machines;renderNav();
        }
        if(request!==pageRead||signal.aborted)return;
        lastResult=result;loading=false;repaint();
      }catch(error){
        if(request!==pageRead||signal.aborted)return;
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
      if(e.target.closest('[data-clear-filter]')){onClearFilter();return;}
      const destination=e.target.closest('[data-net-agent]');
      if(destination){select(destination.dataset.netAgent);return;}
      const control=e.target.closest('[data-net-control]');
      if(control){
        const key=control.dataset.netControl,value=control.dataset.netValue;
        if(key==='window'){
          customError='';
          if(value==='custom'){state.customOpen=true;repaint();host.querySelector('.net-custom input')?.focus();return;}
          state.customOpen=false;state.custom=null;state.zoom=null;
        }
        state[key]=value;
        if(key==='protocol'&&state.heatMetric!=='p50_ms')state.heatMetric=lossKey(state.protocol);
        if(['metric','chart','heatMetric'].includes(key)){repaint();return;}
        void load();return;
      }
      const legend=e.target.closest('[data-net-legend]');
      if(legend){
        const slot=legend.dataset.netLegend;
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
      if(e.target.closest('[data-net-heat-retry]')){void loadHeat();return;}
      if(e.target.closest('[data-net-reset]')){state.zoom=null;void load();return;}
      if(e.target.closest('[data-net-retry]'))void load();
    }
    host.addEventListener('click',handleClick,{signal:events.signal});
    host.ownerDocument.addEventListener('device-scores-changed',updateScore,{signal:events.signal});
    const paletteChanged=()=>{if(state.agent!=null&&lastResult&&!loading&&!loadError)repaint();};
    root.addEventListener?.('404-probe:themechange',paletteChanged,{signal:events.signal});
    root.addEventListener?.('404-probe:skinchange',paletteChanged,{signal:events.signal});
    nav?.addEventListener('click',handleClick,{signal:events.signal});
    host.addEventListener('change',e=>{
      if(e.target.matches('[data-net-smooth]')){state.smooth=e.target.checked;repaint();host.querySelector('[data-net-smooth]')?.focus();}
    },{signal:events.signal});
    host.addEventListener('submit',e=>{
      if(!e.target.matches('.net-custom'))return;
      e.preventDefault();
      const at=now(),start=parseInput(e.target.elements.start.value),end=parseInput(e.target.elements.end.value);
      if(!Number.isFinite(start)||!Number.isFinite(end)||start>=end||end>at||start<at-30*DAY-60000){
        customError='请选择最近 30 天中有效的起止时间。';
        e.target.querySelector('.net-custom-error').textContent=customError;
        return;
      }
      customError='';state.custom=[Math.max(start,at-30*DAY+3000),end];state.zoom=null;void load();
    },{signal:events.signal});
    return {show,updateAgents,close(){show(null);events.abort();}};
  }
  root.NetworkStatus={create};
})(globalThis);
