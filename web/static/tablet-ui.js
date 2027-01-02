/* The tablet shell mounts the dashboard's existing feature panes. */
(function(root){
  'use strict';
  const doc=root.document, M=root.DashboardModel;
  const active=()=>doc.documentElement.dataset.layout==='tablet';
  const tabs=[['devices','设备'],['network','网络'],['outbounds','出站'],['settings','设置']];
  const modes=[['mini','一览'],['compact','简洁'],['cards','完整']];
  const quick=[['all','全部'],['health','需要关注'],['renewal','7 天内续费'],['upgrade','待升级'],['offline','离线'],['paused','暂停']];
  const settings=[
    ['常用',[['add','添加 Agent'],['expense','支出明细'],['system-updates','系统更新']]],
    ['这台 iPad',[['appearance','外观'],['clock','时钟']]],
    ['检测',[['targets','网络目标'],['regions','YouTube 无广告地区']]],
    ['登录',[['sessions','已登录的设备'],['password','修改密码']]],
    ['维护',[['backup','备份'],['ha','主备'],['update','检查新版本'],['about','关于']]],
  ];
  const tabIcons=['M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z',
    'M1 12h5l3-8 5 16 3-8h6','M3 5h7m-3-3 3 3-3 3m7 11h7m-3-3 3 3-3 3M3 10v5m18-5v5',
    'M3 6h18M3 12h18M3 18h18M8 4v4m8 2v4m-6 2v4'];
  const resourceFields=[['CPU','cpu_percent'],['内存','ram_percent'],['磁盘','disk_percent']];
  const get=id=>doc.getElementById(id);
  const name=a=>a.name||a.state?.hostname||'未命名设备';
  function getSaved(key,fallback){
    try{return JSON.parse(root.localStorage.getItem('404-probe.tablet.'+key))??fallback;}catch{return fallback;}
  }
  function save(key,value){
    try{root.localStorage.setItem('404-probe.tablet.'+key,JSON.stringify(value));}catch{}
  }
  function el(tag,cls,text){
    const node=doc.createElement(tag);
    if(cls)node.className=cls;
    if(text!=null)node.textContent=text;
    return node;
  }
  function button(label,action,cls='tablet-button'){
    const node=el('button',cls,label);
    node.type='button';node.addEventListener('click',action);
    return node;
  }
  function text(node,value){if(node.textContent!==value)node.textContent=value;}
  function pressed(node,on){node.setAttribute('aria-pressed',String(on));}
  function current(node,on){if(on)node.setAttribute('aria-current','page');else node.removeAttribute('aria-current');}
  function defaults(){return {...M.defaults(),groups:[M.ALL_GROUPS],sort:'attention'};}
  function chip(label,on,fn){const b=button(label,fn,'tablet-chip');pressed(b,on);return b;}
  function icon(label,path,action){
    const ns='http://www.w3.org/2000/svg', svg=doc.createElementNS(ns,'svg'), line=doc.createElementNS(ns,'path');
    svg.setAttribute('viewBox','0 0 24 24');svg.setAttribute('aria-hidden','true');line.setAttribute('d',path);svg.append(line);
    const b=button('',action,'tablet-icon');b.setAttribute('aria-label',label);b.append(svg);return b;
  }
  function createCardProbes({read,family,onChange}){
    const fleet=new Map(), lastRead=new Map();
    function refresh(visible){
      for(const value of new Set(visible.map(a=>family(a.agent_id)))){
        if(Date.now()-(lastRead.get(value)||0)<60000)continue;
        lastRead.set(value,Date.now());
        void read('/api/v1/web/network-quality/fleet?family='+value+'&protocol=tcp&window=1h&view=card').then(answer=>{
          fleet.set(value,new Map((answer.machines||[]).map(m=>[m.agent_id,m])));
          onChange();
        }).catch(()=>{});
      }
    }
    return {refresh, machine:id=>fleet.get(family(id))?.get(id)};
  }
  function targetNames(obj,index){
    const labels=[obj.region,obj.isp].filter(Boolean);
    return labels.length?labels:['卡槽 '+(index+1)];
  }
  function cardQuality(machine,metric='p50_ms'){
    if(!machine)return [];
    const threshold=machine.slow_threshold_ms;
    return machine.objects.filter(obj=>obj.show_on_card!==false).slice(0,3).map(obj=>{
      const index=machine.objects.indexOf(obj);
      const line=machine.lines.find(item=>item.slot===obj.slot);
      const loss=line?.stats?.packet_loss_percent;
      const value=metric==='p50_ms'?line?.latest_p50_ms??line?.stats?.p50_ms:line?.stats?.[metric];
      const spark=line?.spark||[];
      const buckets=Array.from({length:8},(_,i)=>{
        const start=Math.floor(i*spark.length/8),end=Math.floor((i+1)*spark.length/8);
        const points=spark.slice(start,end);
        if(points.some(point=>point.p50_ms>=threshold*2||point.packet_loss_percent>=3))return 'alert';
        if(points.some(point=>point.p50_ms>=threshold))return 'slow';
        return points.some(point=>point.p50_ms!=null)?'normal':'empty';
      });
      return {names:targetNames(obj,index),value:loss>=3?Math.round(loss)+'%':value==null?'—':String(Math.round(value)),
        tone:loss>=3||line?.stats?.state==='red'?'danger':line?.stats?.state==='yellow'?'warn':'',buckets};
    });
  }
  function qualityCells(quality){
    const cells=el('span','touch-quality-cells');
    cells.setAttribute('aria-hidden','true');
    for(const bucket of quality.buckets){const cell=el('i');cell.dataset.bucket=bucket;cells.append(cell);}
    return cells;
  }
  function description(a,{server,now,reasons}){
    const f=M.flags(a,server,now()), status=M.lifecycle(a), first=reasons(a)[0]||(status==='paused'?'已暂停':'');
    const severe=status==='offline'||f.disk&&/磁盘|硬盘/.test(first)||first==='网络质量告警';
    const uptime=a.state?.uptime;
    const system=[a.state?.os,uptime==null?'':'运行 '+Math.floor(uptime/86400)+' 天'].filter(Boolean).join(' · ');
    return [first||system||'系统未知',severe?'danger':first&&status!=='paused'?'warn':'',Boolean(first)];
  }
  function readings(machine){
    if(!machine)return [];
    return machine.objects.filter(obj=>obj.show_on_card!==false).slice(0,3).map(obj=>{
      const line=machine.lines.find(line=>line.slot===obj.slot);
      const label=obj.region||obj.isp?root.NetworkQualityCore.cardLabel({slots:[obj]},obj.slot):line?.target?.host||obj.host||obj.slot;
      return [label,line?.latest_p50_ms,line?.stats?.state];
    });
  }
  function detailSummary(agent,machine){
    const network=el('div','tablet-detail-network');
    for(const [label,value,status]of readings(machine)){
      const row=el('div','tablet-detail-probe');
      row.dataset.tone=status==='red'?'danger':status==='yellow'?'warn':'';
      row.append(el('span','',label),el('b','',value==null?'—':Math.round(value)+' ms'));network.append(row);
    }
    const exits=el('div','tablet-detail-outbound');
    for(const selector of agent.outbounds?.selectors||[]){
      const row=el('div','tablet-detail-probe');
      row.append(el('span','',selector.name),el('b','',selector.current||'—'));exits.append(row);
    }
    if(!network.childElementCount)network.append(el('span','tablet-description','暂无卡片监测目标数据'));
    if(!exits.childElementCount)exits.append(el('span','tablet-description','没有出站分组'));
    return {network,exits};
  }
  function anchorDialog(dialog,anchor,side=false){
    const rect=anchor.getBoundingClientRect(), box=dialog.getBoundingClientRect(), gap=8, margin=12;
    const clamp=(v,max)=>Math.min(Math.max(v,margin),Math.max(max,margin));
    const right=rect.right+gap, left=rect.left-box.width-gap, below=rect.bottom+gap;
    const sideX=right+box.width<=innerWidth-margin?right:left>=margin?left:null;
    const beside=side&&sideX!==null;
    dialog.style.left=clamp(beside?sideX:rect.left+(rect.width-box.width)/2,innerWidth-box.width-margin)+'px';
    dialog.style.top=clamp(beside?rect.top:below+box.height<=innerHeight-margin?below:rect.top-box.height-gap,innerHeight-box.height-margin)+'px';
  }
  function create({dashboardUI:ui,countryMark,reasons,now,clock,read,family,onChange,onManage,onAddAgent,onExpense,onDetails,onCloseDetails,currentDetails}){
    const prefs=Object.fromEntries(tabs.slice(0,3).map(([key])=>[key,{...defaults(),...getSaved(key,{})}]));
    const orders=Object.fromEntries(Object.keys(prefs).map(key=>[key,M.createOrder()]));
    let mode=getSaved('mode','compact'), miniMetric=getSaved('mini-metric','latency');
    if(!modes.some(([key])=>key===mode))mode='compact';
    let agents=new Map(), catalog={groups:[],tags:[]}, server={}, summary={}, models={};
    let currentPage='', requestedDetail='', nextTab='overview', nextOptions, mounted=false, solo=false;
    let city=getSaved('city',''), yearly=getSaved('year',false);
    const offsets=new Map(), events=new AbortController(), options={signal:events.signal};
    const section=()=>{
      const page=ui.page();
      if(page.startsWith('network'))return 'network';
      if(page.startsWith('outbounds'))return 'outbounds';
      return page==='devices'||page.startsWith('device/')?'devices':'settings';
    };
    const id=()=>ui.page().split('/')[1]||'';
    const frame=el('div','tablet-frame'), top=el('header','tablet-top'), nav=el('nav','tablet-tabs');
    frame.hidden=true;nav.setAttribute('aria-label','面板入口');
    const online=button('',e=>overview(e.currentTarget),'tablet-online');
    const count=el('strong'), onlineLabel=el('small','','在线');online.append(count,onlineLabel);
    const tabButtons=new Map(tabs.map(([key,label],i)=>{
      const node=icon(label,tabIcons[i],()=>openTab(key));
      node.className='tablet-button';node.append(el('span','',label));return [key,node];
    }));
    nav.append(...tabButtons.values());
    const topTools=el('div','tablet-top-tools'), clockButton=button('',e=>showClock(e.currentTarget),'tablet-clock');
    const cityLabel=el('span'), clockTime=el('b');clockButton.append(cityLabel,clockTime);
    topTools.append(clockButton,icon('搜索设备','M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0m-1 5 5 5',e=>search(e.currentTarget)));
    top.append(online,nav,topTools);
    const banners=el('div','tablet-banners'), workspace=el('div','tablet-work');
    const side=el('aside','tablet-sidebar'), sideHead=el('div','tablet-side-head'), rows=el('div','tablet-side-list');
    const filterIcon=where=>icon('筛选和排序','M3 4h18l-7 8v6l-4 2v-8z',e=>filters(e.currentTarget,where));
    sideHead.append(button('‹ 全部设备',goAll),filterIcon());
    side.append(sideHead,rows);
    const main=el('div','tablet-main'), bar=el('div','tablet-controls'), quickBar=el('div','tablet-quick');
    const modeGroup=()=>{const group=el('div','tablet-segment');for(const [key,label]of modes){
      const b=button(label,()=>{mode=key;save('mode',key);onChange();});b.dataset.cardMode=key;group.append(b);
    }return group;};
    const modeBar=modeGroup(), filterButton=button('筛选',e=>filters(e.currentTarget));
    const quickButtons=quick.map(([key,label])=>{
      const b=chip(label,key==='all',()=>setQuick(section(),key));b.dataset.quick=key;b.append(el('b'));return b;
    });
    quickBar.append(...quickButtons);bar.append(quickBar,modeBar,filterButton);
    const detailHead=el('div','tablet-detail-head'), sideToggle=icon('收起或展开设备列表','M3 4h18v16H3z m6 0v16',()=>{
      solo=!solo;side.hidden=solo;sideToggle.setAttribute('aria-expanded',String(!solo));root.dispatchEvent(new Event('resize'));
    });
    const detailTitle=el('strong'), detailReason=el('span','tablet-description');detailHead.append(sideToggle,detailTitle,detailReason);
    const body=el('div','tablet-body'), cards=el('div','tablet-cards');body.append(cards);
    main.append(bar,detailHead,body);workspace.append(side,main);frame.append(top,banners,workspace);
    get('dashboard-main').prepend(frame);
    const modeSettings=el('div','tablet-card-mode'), settingModes=modeGroup();
    modeSettings.hidden=true;
    modeSettings.append(el('span','','打开时的卡片'),settingModes);get('appearance').append(modeSettings);
    const pop=el('dialog','tablet-popover'), picker=el('dialog','tablet-popover tablet-picker');
    doc.body.append(pop,picker);
    const placements=[
      ...['stale-bar','snapshot-stream'].map(id=>[id,banners]),
      ...['empty','agents','network-placeholder','m-outbounds-page','outbound-canvas-page','dashboard-settings-content','device-details'].map(id=>[id,body]),
    ].map(([id,host])=>({node:get(id),host,marker:doc.createComment('tablet position')}));
    const guard=root.MobileUI.createPressGuard(frame,{document:doc});
    let anchor=null,sheetHome=null,sheetDone=null;
    function mount(){
      if(mounted===active())return;
      mounted=active();frame.hidden=modeSettings.hidden=!mounted;
      if(mounted){
        if(currentDetails().open)onCloseDetails();
        for(const {node,host,marker}of placements){node.before(marker);host.append(node);}
      }else{
        closePop();closeSheets();
        if(currentDetails().open&&get('device-details').classList.contains('tablet-embedded'))onCloseDetails();
        for(const {node,marker}of placements)marker.replaceWith(node);
        currentPage='';requestedDetail='';
      }
    }
    function openTab(key){
      if(section()===key)return;
      closePop();
      if(key==='devices')ui.openDevices();
      else if(key==='network')ui.openNetwork();
      else if(key==='outbounds')ui.openOutbounds();
      else ui.openSettings('appearance');
    }
    function retainPosition(){if(!id())offsets.set(section(),body.scrollTop);}
    function goAll(){
      const key=section();
      if(root.history.state?.panelPrev===key)root.history.back();
      else if(key==='devices')ui.openDevices({replace:true});
      else if(key==='network')ui.openNetwork(null,{replace:true});
      else ui.openOutbounds(null,{replace:true});
    }
    function openDevice(device,tab='overview',trigger,detailOptions){
      retainPosition();nextTab=tab;nextOptions=detailOptions;requestedDetail='';
      if(section()==='devices'&&id()===device)onChange();
      else ui.openTabletDevice(device,{replace:section()==='devices'&&Boolean(id())});
    }
    function select(device){
      retainPosition();
      if(section()==='network')ui.openNetwork(device,{replace:Boolean(id())});
      else if(section()==='outbounds')ui.openOutbounds(device,{replace:Boolean(id())});
      else openDevice(device);
    }
    function closePop(){if(pop.open)pop.close();anchor=null;}
    function showPop(where,label,children){
      anchor=where;pop.setAttribute('aria-label',label);
      pop.replaceChildren(...children);
      if(!pop.open)pop.showModal();
      anchorDialog(pop,where);
    }
    function openSheet(sheet,done,where){
      closeSheets();sheetHome=doc.createComment('exit picker position');sheet.before(sheetHome);sheetDone=done;
      sheet.hidden=false;picker.append(sheet);picker.setAttribute('aria-label','切换出口');
      picker.showModal();anchorDialog(picker,where||filterButton,true);
    }
    function closeSheets(){
      if(picker.open)picker.close();
      if(!sheetHome)return;
      const sheet=get('m-sheet-ob');sheet.hidden=true;sheetHome.replaceWith(sheet);sheetHome=null;
      const done=sheetDone;sheetDone=null;done?.();
    }
    picker.addEventListener('close',()=>{if(!picker.open)closeSheets();});
    for(const dialog of [pop,picker]){
      dialog.addEventListener('click',e=>{
        if(e.target!==dialog)return;
        const r=dialog.getBoundingClientRect();
        if(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom)dialog.close();
      });
    }
    root.addEventListener('resize',()=>{if(pop.open&&anchor?.isConnected)anchorDialog(pop,anchor);},options);
    function change(key){save(key,prefs[key]);onChange();}
    function setQuick(key,value){
      const p=prefs[key];
      p.statuses=value==='offline'||value==='paused'?[value]:[];
      p.quick=value==='all'||p.statuses.length?[]:[value];
      change(key);
    }
    function filters(where,key=section()){
      const p=prefs[key];if(!p)return;
      const children=[], add=(label,group,manage)=>{
        const title=el('h3','',label), content=el('div','tablet-filter-options');
        if(manage)title.append(button('管理'+label,()=>{closePop();onManage(manage,where);}));
        content.append(...group);children.push(title,content);return content;
      };
      const choices=(field,items,single=false)=>items.map(([value,label])=>{
        const checked=p[field].includes(value);
        return chip(label,checked,()=>{
          p[field]=single?[value]:checked?p[field].filter(item=>item!==value):[...p[field],value];
          if(field==='statuses')p.quick=[];
          change(key);filters(where,key);
        });
      });
      const sorts=[['attention','有事的在前'],...Object.keys(M.SORTS).map(k=>[k,M.SORTS[k]])];
      add('排序',sorts.map(([sort,label])=>{
        const same=p.sort===sort;
        return chip(label+(same?(p.sortDir==='desc'?' ↓':' ↑'):''),same,()=>{
          p.sortDir=same?(p.sortDir==='asc'?'desc':'asc'):M.defaultSortDir(sort);
          p.sort=sort;change(key);filters(where,key);
        });
      }));
      add('状态',choices('statuses',Object.entries(M.STATUS)));
      add('分组',choices('groups',[[M.ALL_GROUPS,'全部分组'],...catalog.groups.map(g=>[g.id,g.name]),[M.UNGROUPED,'未分组']],true),'groups');
      add('标签',choices('tags',catalog.tags.map(t=>[t.id,t.name])),'tags');
      const countries=[...new Set([...agents.values()].filter(a=>!a.revoked).map(a=>a.country_code||'unknown'))].sort();
      add('国家 / 地区',choices('countries',countries.map(code=>[code,ui.countryName(code)]))).append(
        chip('YouTube 无广告地区',p.youtubeRegions.includes(M.AD_FREE),()=>{
          p.youtubeRegions=p.youtubeRegions.length?[]:[M.AD_FREE];change(key);filters(where,key);
        })
      );
      if(key==='devices'&&mode==='mini')add('一览右边显示',[['latency','延迟'],['load','负载']].map(([value,label])=>
        chip(label,miniMetric===value,()=>{miniMetric=value;save('mini-metric',value);onChange();filters(where,key);})));
      const actions=el('div','tablet-pop-actions');
      actions.append(button('清除',()=>{Object.assign(p,defaults());change(key);filters(where,key);}),button('完成',closePop,'tablet-button tablet-primary'));
      showPop(where,'筛选和排序',[...children,actions]);
    }
    function overview(where){
      const children=[el('h3','',summary.online+' / '+summary.registered+' 在线')];
      for(const [key,label]of quick.slice(1)){
        if(key==='paused'&&!summary.paused)continue;
        const row=button(label,()=>{closePop();setQuick('devices',key);ui.openDevices();},'tablet-menu-row');
        row.append(el('b','',(summary[key]||0)+' 台'));children.push(row);
        if(key==='upgrade'&&summary.upgrade)children.push(button('全部升级',()=>{closePop();get('overview-upgrade-all').click();},'tablet-menu-row'));
      }
      const spending=el('div','tablet-spending'), account=catalog.expenses;
      const total=account?.included_count?(yearly?account.yearly_usd:account.monthly_usd):null;
      spending.append(el('b','','支出 '+(total==null?'—':'$'+total)),
        ...[['月',false],['年',true]].map(([label,value])=>chip(label,yearly===value,()=>{yearly=value;save('year',value);overview(where);})));
      children.push(spending,button('支出明细',()=>{closePop();onExpense(where);},'tablet-menu-row'),
        button('添加 Agent',()=>{closePop();onAddAgent();},'tablet-button tablet-primary'));
      showPop(where,'总览',children);
    }
    const cityKey=c=>c.id||c.timezone+' '+cityName(c);
    const cityName=c=>c.name||c.label||c.timezone;
    const localTime=c=>root.ClockWidget.formatCityTime(new Date(now()),c.timezone).slice(0,5);
    function paintClock(){
      if(!mounted)return;
      const cities=clock?.cities()||[], selected=cities.find(c=>cityKey(c)===city)||cities[0];
      clockButton.hidden=!selected;
      if(selected){text(cityLabel,cityName(selected));text(clockTime,localTime(selected));}
    }
    function showClock(where){
      const choices=(clock?.cities()||[]).map(c=>{
        const row=button(cityName(c),()=>{city=cityKey(c);save('city',city);paintClock();closePop();},'tablet-menu-row');
        row.append(el('b','',localTime(c)));return row;
      });
      const appearance=el('div','tablet-segment');
      appearance.append(...[['light','浅色'],['dark','深色'],['system','跟随系统']].map(([key,label])=>
        chip(label,root.ProbeTheme.preference()===key,()=>{root.ProbeTheme.set(key);showClock(where);})));
      showPop(where,'时钟和颜色模式',[...choices,el('h3','','颜色模式'),appearance]);
    }
    function search(where){
      const input=el('input','tablet-search-input'), list=el('div','tablet-search-results');
      input.type='search';input.placeholder='搜索设备';input.setAttribute('aria-label','搜索设备');
      const update=()=>{
        const query=input.value.trim().toLocaleLowerCase();
        const found=[...agents.values()].filter(a=>!a.revoked&&[name(a),a.state?.hostname,ui.countryName(a.country_code||'unknown')]
          .some(value=>value?.toLocaleLowerCase().includes(query)));
        list.replaceChildren(...found.slice(0,30).map(a=>button(name(a),()=>{closePop();openDevice(a.agent_id);},'tablet-menu-row')));
        if(!found.length)list.append(el('p','','没有找到设备'));
      };
      input.addEventListener('input',update);update();showPop(where,'搜索设备',[input,list]);input.focus();
    }

    const probes=createCardProbes({read,family,onChange:()=>{if(mounted)onChange();}});
    const refreshLatency=probes.refresh;
    const latency=agent=>readings(probes.machine(agent.agent_id));
    function detailPane(agent){
      refreshLatency([agent]);
      return detailSummary(agent,probes.machine(agent.agent_id));
    }
    const describe=a=>description(a,{server,now,reasons});
    function heading(a,grade){
      const title=el('span','tablet-card-heading');
      const mark=countryMark(a.country_code,a.country_source,a.country_lookup_enabled);
      if(mark)title.append(mark);
      const label=el('strong','',name(a));label.title=name(a);title.append(label);
      if(grade!=null)title.append(el('span','tablet-stamp',grade));
      return title;
    }
    function meterGroup(values,mini){
      const group=el('span',mini?'tablet-mini-meters':'tablet-rings');
      for(const [label,value]of values){
        const meter=el('span','tablet-meter');
        meter.dataset.tone=value>=95?'danger':value>=80?'warn':'';
        meter.style.setProperty('--tablet-progress',(value??0)+'%');
        meter.append(el('b','',value==null?'—':Math.round(value)+(mini?'':'%')),el('small','',label));
        group.append(meter);
      }
      return group;
    }
    function paintItem(row,a,isCard){
      const [label,tone,issue]=describe(a), mini=mode==='mini';
      const values=isCard?resourceFields.map(([field,key])=>[field,M.resourcePercent(a,key)]):[];
      const speeds=isCard&&!mini?[a.state?.rx_rate,a.state?.tx_rate]:[];
      const latest=isCard&&!mini?latency(a):[];
      const quality=isCard&&mini&&!issue&&miniMetric==='latency'?cardQuality(probes.machine(a.agent_id)):[];
      const grade=isCard?root.DeviceScores?.forAgent?.(a)?.overall?.grade||'–':null;
      const key=JSON.stringify([name(a),a.country_code,a.country_lookup_enabled,a.country_source,label,tone,mode,miniMetric,values,speeds,latest,quality,grade]);
      if(row.dataset.signature===key)return;
      row.dataset.signature=key;
      const sub=el('span','tablet-description',label);sub.dataset.tone=tone;
      row.replaceChildren(heading(a,grade));
      if(!isCard||!mini||issue)row.append(sub);
      if(isCard&&(!mini||!issue)){
        if(mini&&miniMetric==='latency'){
          const group=el('span','tablet-mini-quality');
          for(const item of quality){
            const slot=el('span');slot.dataset.tone=item.tone;
            slot.append(el('small','',item.names.join(' ')),el('b','',item.value),qualityCells(item));
            group.append(slot);
          }
          row.append(group);
        }else row.append(meterGroup(values,mini));
      }
      if(isCard&&!mini){
        const traffic=el('span','tablet-speeds');
        traffic.append(...speeds.map((value,i)=>el('span','',(i?'↑ ':'↓ ')+(value==null?'—':root.TrafficChart.bytes(value)))));
        row.append(traffic);
        if(latest.length){
          const latency=el('span','tablet-card-latency');
          for(const [label,value,status]of latest){
            const cell=el('span');cell.dataset.tone=status==='red'?'danger':status==='yellow'?'warn':'';
            cell.append(el('small','',label),el('b','',value==null?'—':Math.round(value)+' ms'));latency.append(cell);
          }
          row.append(latency);
        }
      }
    }
    function paintList(host,sections,isCard){
      const oldScroll=(isCard?body:host).scrollTop;
      const stale=new Map([...host.children].map(node=>[node.dataset.group,node]));
      let head=host.firstElementChild;
      for(const group of sections){
        if(!group.items.length)continue;
        let section=stale.get(group.id);
        if(!section){
          section=el('section','tablet-group');section.dataset.group=group.id;
          section.append(el('h3','tablet-group-title'),el('div','tablet-group-items'));
        }
        stale.delete(group.id);
        text(section.firstChild,group.name+' · '+group.items.length+' 台');section.firstChild.hidden=group.id==='__all';
        const items=section.lastChild, staleRows=new Map([...items.children].map(item=>[item.dataset.agentId,item]));
        let position=items.firstElementChild;
        for(const a of group.items){
          const agentId=a.agent_id;
          let node=staleRows.get(agentId);
          if(!node){node=button('',()=>select(agentId),isCard?'tablet-card':'tablet-row');node.dataset.agentId=agentId;}
          staleRows.delete(agentId);
          paintItem(node,a,isCard);
          if(!isCard)current(node,agentId===id());
          if(node!==position)items.insertBefore(node,position);
          position=node.nextElementSibling;
        }
        for(const node of staleRows.values())node.remove();
        if(section!==head)host.insertBefore(section,head);
        head=section.nextElementSibling;
      }
      if(!sections.some(group=>group.items.length)){
        let empty=stale.get('empty');
        if(!empty){empty=el('p','tablet-empty');empty.dataset.group='empty';host.append(empty);}
        stale.delete('empty');text(empty,agents.size?'没有符合筛选的设备':'还没有设备');
      }
      for(const node of stale.values())node.remove();
      const scroller=isCard?body:host;
      if(scroller.scrollTop!==oldScroll)scroller.scrollTop=oldScroll;
    }

    const alerts={backup:get('panel-backup-failure'),ha:get('panel-ha-alert'),update:get('panel-update')};
    function paintSettings(page){
      const key=JSON.stringify([page,...Object.values(alerts).map(a=>a.hidden?'':a.textContent),get('logout').disabled]);
      if(rows.dataset.settingsKey===key)return;
      rows.dataset.settingsKey=key;
      const scroll=rows.scrollTop;
      const groups=settings.map(([label,choices])=>{
        const group=el('section','tablet-settings-group');group.append(el('h3','tablet-group-title',label));
        for(const [key,label]of choices){
          const node=button(label,e=>{
            if(key==='add')onAddAgent();
            else if(key==='expense')onExpense(e.currentTarget);
            else ui.openSettings(key);
          },'tablet-row');
          current(node,key===page);
          if(alerts[key]&&!alerts[key].hidden)node.append(el('small','tablet-description',alerts[key].textContent.trim()));
          group.append(node);
        }
        return group;
      });
      const logout=button('退出登录',()=>get('logout').click(),'tablet-row tablet-logout');
      logout.disabled=get('logout').disabled;rows.replaceChildren(...groups,logout);rows.scrollTop=scroll;
    }
    function paintStatus(){
      if(!mounted)return;
      const reconnect=get('stream').textContent==='连接断开，正在重连';
      text(count,reconnect?'连接断开，正在重连':summary.online+' / '+summary.registered);
      onlineLabel.hidden=reconnect;online.classList.toggle('is-reconnecting',reconnect);
      tabButtons.get('settings').classList.toggle('has-alert',Object.values(alerts).some(node=>!node.hidden));
      if(section()==='settings')paintSettings(ui.page());
    }
    const watch=new MutationObserver(paintStatus);
    for(const node of [get('stream'),get('logout'),...Object.values(alerts)]){
      watch.observe(node,{attributes:true,childList:true,subtree:true,characterData:true});
    }
    const timer=root.setInterval(paintClock,10000);
    root.addEventListener('404-probe:layoutchange',onChange,options);
    doc.addEventListener('404-probe:clock-updated',paintClock,options);
    doc.addEventListener('tablet:network-filter',e=>filters(e.detail,'network'),options);
    doc.addEventListener('tablet:network-quick',e=>setQuick('network',e.detail),options);
    doc.addEventListener('tablet:select-device',retainPosition,options);

    function update(nextAgents,nextCatalog,nextServer){
      mount();if(!mounted)return null;
      agents=nextAgents;catalog=nextCatalog;server=nextServer;
      const page=ui.page(), key=section(), agentId=id(), detail=Boolean(agentId), changed=page!==currentPage;
      summary=M.aggregate(agents,server,now());
      for(const lens of Object.keys(prefs)){
        const p=prefs[lens], model=M.select(agents,catalog,p,server,now());
        ui.tabletOrder(model,catalog,p,orders[lens]);
        model.items=model.sections.flatMap(g=>g.items);
        model.cardSections=model.sections;
        if(lens==='outbounds')model.sections=model.sections.map(g=>({...g,items:g.items.filter(a=>a.outbounds?.selectors?.length)}));
        model.single=M.active(p);model.totalCount=summary.registered;model.quick=p.quick[0]||p.statuses[0]||'all';
        models[lens]=model;
      }
      if(changed){
        if(!currentPage.includes('/'))solo=false;
        currentPage=page;rows.dataset.settingsKey='';
        body.scrollTop=0;
        if(!detail||key!=='devices'){
          requestedDetail='';onCloseDetails();
        }
        if(!detail&&offsets.has(key))root.requestAnimationFrame(()=>{if(ui.page()===page)body.scrollTop=offsets.get(key);});
      }
      frame.dataset.tab=key;frame.dataset.cardMode=mode;frame.dataset.detail=String(detail);
      side.hidden=key!=='settings'&&(!detail||solo);sideHead.hidden=key==='settings';
      bar.hidden=detail||key==='settings'||key==='network';quickBar.hidden=modeBar.hidden=key!=='devices';
      detailHead.hidden=!detail;detailTitle.hidden=detailReason.hidden=key!=='outbounds';
      sideToggle.setAttribute('aria-expanded',String(!solo));
      if(detail&&agents.has(agentId)){
        const a=agents.get(agentId), [label,tone,issue]=describe(a);
        text(detailTitle,name(a));text(detailReason,issue?label:M.STATUS[M.lifecycle(a)]||label);
        detailReason.dataset.tone=tone;
        if(key==='devices'&&requestedDetail!==agentId){
          requestedDetail=agentId;
          const tab=nextTab==='overview'&&history.state?.tabletDetail?.id===agentId?history.state.tabletDetail.tab:nextTab;
          onDetails(agentId,tab,null,{...nextOptions,embedded:true});
          nextTab='overview';nextOptions=undefined;
        }
      }
      for(const [tab,node]of tabButtons)current(node,tab===key);
      for(const node of quickButtons){
        const value=node.dataset.quick;
        pressed(node,models.devices.quick===value);text(node.lastChild,String(value==='all'?summary.registered:summary[value]||0));
        node.hidden=value==='paused'&&!summary.paused;
      }
      for(const node of [...modeBar.children,...settingModes.children])pressed(node,node.dataset.cardMode===mode);
      cards.hidden=key!=='devices'||detail||mode==='cards';
      if(!guard.defer(onChange)){
        if(detail&&key!=='settings')paintList(rows,models[key].sections,false);
        if(!cards.hidden)paintList(cards,models.devices.sections,true);
      }
      if(!cards.hidden&&(mode==='compact'||mode==='mini'&&miniMetric==='latency'))refreshLatency(models.devices.items);
      paintStatus();paintClock();
      return {...models,prefs:{...prefs.devices,viewMode:mode}};
    }
    return {active,update,openDevice,openSheet,closeSheets,detailPane,close(){
      events.abort();watch.disconnect();guard.close();clearInterval(timer);closePop();closeSheets();
    }};
  }
  root.TabletUI={create};
  root.TouchDashboard={el,button,pressed,current,name,tabs,tabIcons,icon,modes,quick,resourceFields,
    createCardProbes,cardQuality,qualityCells,description,detailSummary};
})(window);
