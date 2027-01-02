/* Single-column touch dashboard and shared press protection. */
(function(root){
  'use strict';
  const M=root.DashboardModel;
  const SETTINGS_TITLES={
    update:'检查新版本','system-updates':'系统更新',sessions:'已登录的设备',password:'修改密码',
    targets:'网络目标',regions:'YouTube 无广告地区',backup:'备份',ha:'主备',clock:'时钟',appearance:'外观',about:'关于',
  };
  const SETTINGS_GROUPS=[
    ['这台 iPhone',['appearance','clock']],
    ['检测',['targets','regions']],
    ['登录',['sessions','password']],
    ['维护',['backup','ha','update','about']],
  ];
  function createPressGuard(container, {document: doc = root.document} = {}) {
  if (!container) return {defer: () => false, close() {}};
  const pointers = new Set();
  let postRelease = false;
  let pending = null;
  let releaseTimer = 0;
  let flushTimer = 0;
  const isHeld = () => pointers.size > 0 || postRelease;
  const flush = () => {
  clearTimeout(flushTimer);
  flushTimer = 0;
  if (isHeld() || !pending) return;
  const fn = pending;
  pending = null;
  fn();
  };
  const onDown = event => {
  clearTimeout(releaseTimer);
  releaseTimer = 0;
  clearTimeout(flushTimer);
  flushTimer = 0;
  postRelease = false;
  pointers.add(event.pointerId);
  };
  const onUp = event => {
  if (!pointers.delete(event.pointerId) || pointers.size > 0) return;
  postRelease = true;
  clearTimeout(releaseTimer);
  releaseTimer = setTimeout(() => {
  releaseTimer = 0;
  postRelease = false;
  flush();
  }, 80);
  };
  const onCancel = event => {
  if (!pointers.delete(event.pointerId) || pointers.size > 0) return;
  clearTimeout(releaseTimer);
  releaseTimer = 0;
  postRelease = false;
  if (!flushTimer) flushTimer = setTimeout(flush, 0);
  };
  const onClickCapture = () => {
  if (!postRelease) return;
  clearTimeout(releaseTimer);
  releaseTimer = 0;
  postRelease = false;
  if (pending && !flushTimer) flushTimer = setTimeout(flush, 0);
  };
  const onBlur = () => {
  if (!pointers.size && !postRelease) return;
  pointers.clear();
  clearTimeout(releaseTimer);
  releaseTimer = 0;
  postRelease = false;
  if (!flushTimer) flushTimer = setTimeout(flush, 0);
  };
  container.addEventListener('pointerdown', onDown, {capture: true, passive: true});
  doc.addEventListener('pointerup', onUp, {capture: true, passive: true});
  doc.addEventListener('pointercancel', onCancel, {capture: true, passive: true});
  doc.addEventListener('click', onClickCapture, {capture: true, passive: true});
  root.addEventListener?.('blur', onBlur);
  return {
  defer(retry) {
  if (isHeld()) {
  pending = retry;
  return true;
  }
  pending = null;
  return false;
  },
  close() {
  clearTimeout(releaseTimer);
  clearTimeout(flushTimer);
  pointers.clear();
  postRelease = false;
  pending = null;
  container.removeEventListener('pointerdown', onDown, {capture: true});
  doc.removeEventListener('pointerup', onUp, {capture: true});
  doc.removeEventListener('pointercancel', onCancel, {capture: true});
  doc.removeEventListener('click', onClickCapture, {capture: true});
  root.removeEventListener?.('blur', onBlur);
  },
  };
  }
  function create({dashboardUI:ui,countryMark,reasons,now,clock,read,fleet,family,onChange,onAddAgent,onExpense,onDetails,onCloseDetails,currentDetails}){
    const doc=root.document, get=id=>doc.getElementById(id);
    const T=root.TouchDashboard;
    const {el,button,pressed,current,name,tabs,tabIcons,icon,modes,quick,resourceFields}=T;
    const phone=root.matchMedia('(max-width:44rem)');
    const coarse=root.matchMedia('(pointer:coarse)'), noHover=root.matchMedia('(hover:none)');
    const isTouchTip=()=>phone.matches||coarse.matches||noHover.matches;
    const events=new AbortController(), listen={signal:events.signal};
    const prefix='404-probe.phone.';
    function saved(key,fallback){
      try{return JSON.parse(root.localStorage.getItem(prefix+key))??fallback;}catch{return fallback;}
    }
    function save(key,value){
      try{root.localStorage.setItem(prefix+key,JSON.stringify(value));}catch{}
    }
    const defaults=()=>({...M.defaults(),sort:'attention'});
    const lenses=tabs.slice(0,3).map(([key])=>key);
    const prefs=Object.fromEntries(lenses.map(key=>[key,{...defaults(),...saved(key,{})}]));
    const orders=Object.fromEntries(lenses.map(key=>[key,M.createOrder()]));
    let mode=saved('mode','mini'), metric=saved('metric','latency'), city=saved('city','');
    if(!modes.some(([key])=>key===mode))mode='mini';
    let agents=new Map(), catalog={groups:[],tags:[]}, server={}, models={}, summary={};
    let mounted=false, page='', detailID='', nextTab='', nextOptions, flipped='', flipTimer;
    let deviceScope='devices', sheetToken=0, closing=false, sheetAction, sheetDone;
    const offsets=new Map(Object.entries(root.history.state?.phoneScroll||{}));
    const section=(value=ui.page())=>value.startsWith('network')?'network':value.startsWith('outbounds')?'outbounds':
      value==='devices'||value.startsWith('device/')?'devices':'settings';
    const id=()=>decodeURIComponent(ui.page().split('/')[1]||'');
    const frame=el('div','phone-frame'), top=el('header','phone-top'), title=el('h1'), identity=el('div','phone-identity');
    const counts=el('span','phone-online'), clockButton=button('',showClock,'phone-clock');
    const clockCity=el('span'), clockValue=el('b');
    clockButton.append(clockCity,clockValue);
    clockButton.setAttribute('aria-label','切换时钟城市');
    const banners=el('div','phone-banners'), body=el('div','phone-body'), rows=el('div','phone-devices');
    const dock=el('div','phone-dock'), tools=el('div','phone-tools'), chips=el('div','phone-chips');
    const nav=el('nav','phone-tabs'), filterButton=icon('筛选','M4 6h16M7 12h10M10 18h4',()=>showFilters());
    const netTools=el('div','phone-net-tools'), detailTools=el('div','phone-detail-tools');
    netTools.id='phone-net-tools';
    filterButton.className='phone-filter';
    nav.id='m-tabs';
    nav.setAttribute('aria-label','面板入口');
    tools.append(filterButton,chips,netTools,detailTools);
    dock.append(tools,nav);
    top.append(title,identity,counts,clockButton);
    body.append(rows);
    frame.append(top,banners,body,dock);
    frame.hidden=true;
    get('dashboard-main').prepend(frame);
    const settingsHome=get('m-settings-home'), picker=get('m-sheet-ob');
    const placements=[
      ...['stale-bar','snapshot-stream'].map(key=>[key,banners]),
      ...['empty','agents','network-placeholder','m-outbounds-page','dashboard-settings-content','device-details','m-settings-home'].map(key=>[key,body]),
    ].map(([key,host])=>({node:get(key),host,marker:doc.createComment('phone position')}));
    const sheet=el('dialog','phone-sheet'), sheetBody=el('div','phone-sheet-body'), sheetFoot=el('div','phone-sheet-foot');
    sheet.id='m-sheet-filter';
    sheet.append(sheetBody,sheetFoot);
    doc.body.append(sheet);
    const guard=createPressGuard(frame,{document:doc});
    const probes=T.createCardProbes({fleet,family,onChange:()=>{if(mounted)onChange();}});
    const connection=get('stream'), logout=get('logout');
    const alerts=['panel-backup-failure','panel-ha-alert','panel-update'].map(get);
    const clockSettingsLink=button('切换首页时钟城市',showClock,'phone-menu-row');
    clockSettingsLink.hidden=true;
    const detailsHome=doc.createComment('detail tabs position');

    function mount(){
      if(mounted===phone.matches)return;
      const selected=currentDetails();
      mounted=phone.matches;
      doc.documentElement.classList.toggle('phone-layout',mounted);
      frame.hidden=clockSettingsLink.hidden=!mounted;
      if(mounted){
        get('clock').append(clockSettingsLink);
        if(selected.open)onCloseDetails();
        for(const {node,host,marker}of placements){node.before(marker);host.append(node);}
        if(selected.open){
          nextTab=selected.tab;
          ui.openTabletDevice(selected.id,{replace:true});
        }
      }else{
        clockSettingsLink.remove();
        closeSheets();
        if(detailsHome.parentNode&&detailTools.firstChild)detailsHome.replaceWith(detailTools.firstChild);
        const restore=selected.open&&get('device-details').classList.contains('tablet-embedded');
        if(restore)onCloseDetails();
        for(const {node,marker}of placements)marker.replaceWith(node);
        page='';detailID='';
        if(restore&&doc.documentElement.dataset.layout!=='tablet'&&ui.page()==='devices')onDetails(selected.id,selected.tab);
      }
    }
    function moveDetailTools(){
      const list=get('device-details').querySelector('.details-tabs');
      if(!list||list.parentNode===detailTools)return;
      list.before(detailsHome);detailTools.append(list);
    }
    function remember(){
      if(!page||page.includes('/')||section(page)==='settings')return;
      offsets.set(section(page),body.scrollTop);
      root.history.replaceState({...root.history.state,phoneScroll:Object.fromEntries(offsets)},'');
    }
    function navigate(key,agent='',replace=false){
      if(key==='devices'){
        if(agent)ui.openTabletDevice(agent,{replace});
        else ui.openDevices({replace});
      }else if(key==='network')ui.openNetwork(agent||null,{replace});
      else if(key==='outbounds')ui.openOutbounds(agent||null,{replace});
      else ui.openSettingsHome();
    }
    function openTab(key){
      if(section()===key)return;
      remember();navigate(key,id());
    }
    function openDevice(agent,tab='overview',trigger,detailOptions){
      remember();
      nextTab=tab;nextOptions=detailOptions;detailID='';
      if(section()==='devices'&&id()===agent)onChange();
      else ui.openTabletDevice(agent,{replace:section()==='devices'&&Boolean(id())});
    }
    function selectDevice(agent,replace=Boolean(id())){
      if(agent===id())return;
      if(replace&&section()==='devices')nextTab=currentDetails().tab||'overview';
      remember();navigate(section(),agent,replace);
    }
    function goAll(){
      const key=section();
      if(root.history.state?.panelPrev===key)root.history.back();
      else navigate(key,'',true);
    }
    function back(){
      if(sheet.open)return closeSheets();
      const other=[...doc.querySelectorAll('dialog[open]')].filter(dialog=>!dialog.classList.contains('tablet-embedded')).at(-1);
      if(other){
        if(other.requestClose)other.requestClose();
        else if(other.dispatchEvent(new Event('cancel',{cancelable:true})))other.close();
        return;
      }
      if(root.history.state?.panelPrev)return root.history.back();
      if(id())return goAll();
      if(section()==='settings'&&ui.page()!=='settings')return ui.navigateBack('settings');
      if(section()!=='devices')ui.openDevices({replace:true});
    }

    function beginSheet(label){
      if(!sheet.open){
        root.history.pushState({...root.history.state,phoneSheet:++sheetToken},'');
        sheet.showModal();
      }
      sheet.setAttribute('aria-label',label);
    }
    function finishSheet(){
      if(!sheet.open)return;
      const action=sheetAction, done=sheetDone;
      closing=false;sheetAction=sheetDone=null;
      sheet.close();
      if(picker.parentNode===sheetBody){doc.body.append(picker);picker.hidden=true;}
      sheetBody.replaceChildren();sheetFoot.replaceChildren();
      done?.();action?.();
    }
    function closeSheets(after){
      if(!sheet.open){after?.();return;}
      if(typeof after==='function')sheetAction=after;
      if(closing)return;
      if(root.history.state?.phoneSheet===sheetToken){
        closing=true;root.history.back();
      }else finishSheet();
    }
    function showPanel(label,content,actions=[],{bottom=false}={}){
      const open=sheet.open, scroll=sheetBody.scrollTop;
      sheetBody.replaceChildren(...content);sheetFoot.replaceChildren(...actions);
      beginSheet(label);
      sheetBody.scrollTop=open?scroll:bottom?sheetBody.scrollHeight:0;
    }
    function openSheet(content,onClose){
      sheetDone=onClose;
      content.hidden=false;
      sheetBody.replaceChildren(content);sheetFoot.replaceChildren();
      beginSheet('切换出口');sheetBody.scrollTop=0;
    }
    sheet.addEventListener('cancel',e=>{e.preventDefault();closeSheets();},listen);
    sheet.addEventListener('click',e=>{
      if(e.target===sheet&&e.clientY<sheet.getBoundingClientRect().top)closeSheets();
    },listen);
    root.addEventListener('popstate',()=>{
      if(sheet.open&&root.history.state?.phoneSheet!==sheetToken)finishSheet();
    },listen);
    doc.addEventListener('dashboard:page',()=>{
      if(sheet.open&&root.history.state?.phoneSheet!==sheetToken)finishSheet();
      hideTapTip();
    },listen);
    const cityName=c=>c.name||c.label||c.timezone;
    const cityKey=c=>c.id||c.timezone+' '+cityName(c);
    const clockTime=c=>root.ClockWidget.formatCityTime(new Date(now()),c.timezone).slice(0,5);
    function paintClock(){
      if(!mounted)return;
      const cities=clock?.cities()||[], selected=cities.find(c=>cityKey(c)===city)||cities[0];
      const label=selected?cityName(selected):'';
      const value=selected?clockTime(selected):new Date(now()).toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit',hour12:false});
      clockCity.hidden=!label;
      if(clockCity.textContent!==label)clockCity.textContent=label;
      if(clockValue.textContent!==value)clockValue.textContent=value;
    }
    function showClock(){
      const choices=(clock?.cities()||[]).map(c=>button(cityName(c)+'　'+clockTime(c),()=>{
        city=cityKey(c);save('city',city);paintClock();closeSheets();
      },'phone-menu-row'));
      if(!choices.length)choices.push(el('p','','还没有添加城市'));
      if(ui.page()!=='clock')choices.push(button('管理城市',()=>closeSheets(()=>ui.openSettings('clock')),'phone-menu-row'));
      showPanel('切换时钟城市',[el('h2','','时钟'),...choices],[button('完成',()=>closeSheets(),'phone-primary')]);
    }
    function showSearch(key){
      const input=el('input','phone-search'), results=el('div','phone-search-results');
      input.type='search';input.placeholder='搜索设备';input.setAttribute('aria-label','搜索设备');
      input.value=prefs[key].search;
      function paint(){
        const query=input.value.trim().toLocaleLowerCase();
        const found=[...agents.values()].filter(a=>!a.revoked&&[name(a),ui.countryName(a.country_code||'unknown'),...(a.search_fields||[])]
          .some(value=>typeof value==='string'&&value.toLocaleLowerCase().includes(query)));
        results.replaceChildren(...found.map(a=>button(name(a),()=>closeSheets(()=>{
          remember();navigate(key,a.agent_id);
        }),'phone-menu-row')));
        if(!found.length)results.append(el('p','','没有找到设备'));
      }
      input.addEventListener('input',paint);
      paint();
      showPanel('搜索设备',[input,results],[button('应用搜索',()=>closeSheets(()=>{
        prefs[key].search=input.value.trim();change(key);
      }),'phone-primary')]);
      sheetBody.scrollTop=0;
      input.focus();
    }

    function change(key){
      save(key,prefs[key]);onChange();
    }
    function quickValue(p){return p.groups[0]||p.quick[0]||p.statuses[0]||'all';}
    const groups=()=>[...(catalog.groups||[])].sort((a,b)=>a.sort_order-b.sort_order||a.id.localeCompare(b.id));
    function setQuick(key,value){
      const p=prefs[key];
      if(quickValue(p)===value)value='all';
      p.quick=[];p.statuses=[];p.groups=[];
      if(value==='offline'||value==='paused')p.statuses=[value];
      else if(value===M.UNGROUPED||groups().some(g=>g.id===value))p.groups=[value];
      else if(value!=='all')p.quick=[value];
      change(key);
    }
    function chip(label,on,action){
      const node=button(label,action,'phone-chip');
      pressed(node,on);return node;
    }
    function showFilters(key=section()){
      const p=prefs[key], children=[];
      const group=(label,items)=>{
        const block=el('section','phone-filter-group'), choices=el('div','phone-filter-options');
        choices.append(...items);
        block.append(el('h3','',label),choices);children.push(block);
      };
      const set=(field,values)=>{p[field]=values;change(key);showFilters(key);};
      const choices=(field,items,single=false)=>items.map(([value,label])=>{
        const on=p[field].includes(value);
        return chip(label,on,()=>{
          if(field==='groups'){p.quick=[];p.statuses=[];}
          set(field,on?p[field].filter(v=>v!==value):single?[value]:[...p[field],value]);
        });
      });
      const countries=[...new Set([...agents.values()].filter(a=>!a.revoked).map(a=>a.country_code||'unknown'))].sort();
      group('国家 / 地区',[...choices('countries',countries.map(code=>[code,ui.countryName(code)])),
        ...choices('youtubeRegions',[[M.AD_FREE,'YouTube 无广告地区']])]);
      group('标签',choices('tags',catalog.tags.map(t=>[t.id,t.name])));
      group('分组',choices('groups',[[M.ALL_GROUPS,'全部分组'],...groups().map(g=>[g.id,g.name]),[M.UNGROUPED,'未分组']],true));
      group('排序',[['attention','有事的在前'],...Object.entries(M.SORTS)].map(([value,label])=>{
        const same=p.sort===value;
        const b=chip(label+(same?(p.sortDir==='desc'?' ↓':' ↑'):''),same,()=>{
          p.sortDir=same?(p.sortDir==='asc'?'desc':'asc'):M.defaultSortDir(value);
          p.sort=value;change(key);showFilters(key);
        });
        b.dataset.mSort=value;return b;
      }));
      if(key==='devices'){
        group('显示',modes.map(([value,label])=>{
          const b=chip(label,mode===value,()=>{mode=value;save('mode',mode);onChange();showFilters(key);});
          b.dataset.mView=value;return b;
        }));
        if(mode==='mini')group('一览右边显示',[['latency','延迟'],['load','负载']].map(([value,label])=>
          chip(label,metric===value,()=>{metric=value;save('metric',metric);onChange();showFilters(key);})));
      }
      const count=M.select(agents,catalog,p,server,now()).list.length;
      showPanel('筛选和排序',children,[
        button('清除',()=>{Object.assign(p,defaults());change(key);showFilters(key);},'phone-button'),
        button('搜索',()=>showSearch(key),'phone-button'),
        Object.assign(button('显示 '+count+' 台',()=>closeSheets(),'phone-primary'),{id:'phone-filter-count'}),
      ],{bottom:true});
    }

    function describe(a){return T.description(a,{server,now,reasons});}
    function repaintHeader(){
      const key=section(), a=agents.get(id());
      title.hidden=Boolean(a);identity.hidden=!a;
      title.textContent=SETTINGS_TITLES[ui.page()]||tabs.find(([lens])=>lens===key)?.[1]||'404-probe';
      const reconnect=connection.textContent==='连接断开，正在重连';
      counts.hidden=Boolean(a)||key!=='devices';
      counts.textContent=reconnect?connection.textContent:summary.online+' / '+summary.registered+' 在线';
      clockButton.hidden=Boolean(a)||key==='settings';
      if(a){
        const [status,tone,issue]=describe(a);
        const signature=JSON.stringify([name(a),a.country_code,a.country_source,a.country_lookup_enabled,status,tone,issue]);
        if(identity.dataset.signature!==signature){
          identity.dataset.signature=signature;
          const label=el('b','phone-name',name(a)), note=el('span','phone-status',issue?status:M.STATUS[M.lifecycle(a)]||status);
          note.dataset.tone=tone;
          identity.replaceChildren(countryMark(a.country_code,a.country_source,a.country_lookup_enabled),label,note);
        }
      }
      paintClock();
      nav.querySelector('[data-m-tab="settings"]')?.classList.toggle('has-alert',alerts.some(a=>!a.hidden));
    }
    const standardTabs=new Map(tabs.map(([key,label],index)=>{
      const b=icon(label,tabIcons[index],()=>openTab(key));
      b.append(el('span','',label));b.dataset.mTab=key;return [key,b];
    }));
    function navButton(label,path,action){
      const b=icon(label,path,action);b.append(el('span','',label));return b;
    }
    const allButton=navButton('全部','m15 5-7 7 7 7',goAll);
    const previousButton=navButton('返回','m15 5-7 7 7 7',()=>ui.navigateBack('settings'));
    const pickButton=navButton('换一台','M3 6h18M3 12h18M3 18h18',showPicker);
    const detailButton=navButton('详情',tabIcons[0],()=>openTab('devices'));
    function candidates(){
      const selected=models[deviceScope]?.items||[];
      if(selected.some(a=>a.agent_id===id()))return selected;
      return models[section()]?.items||[];
    }
    function showPicker(){
      const choices=candidates().map(a=>{
        const b=button(name(a),()=>closeSheets(()=>selectDevice(a.agent_id)), 'phone-menu-row');
        b.prepend(countryMark(a.country_code,a.country_source,a.country_lookup_enabled));current(b,a.agent_id===id());
        return b;
      });
      if(!choices.length)choices.push(el('p','','没有符合筛选的设备'));
      showPanel('换一台',[el('h2','','换一台'),...choices],[button('完成',()=>closeSheets(),'phone-primary')]);
      sheetBody.querySelector('[aria-current]')?.scrollIntoView({block:'center'});
    }
    function paintDock(key,agent){
      const detail=Boolean(agent), sub=key==='settings'&&ui.page()!=='settings';
      const state=detail?'detail':sub?'sub':'list';
      if(nav.dataset.state!==state){
        nav.dataset.state=state;
        nav.replaceChildren(...(detail?[allButton,detailButton,standardTabs.get('network'),standardTabs.get('outbounds'),pickButton]:
          [...(sub?[previousButton]:[]),...standardTabs.values()]));
      }
      for(const [lens,node]of standardTabs)current(node,lens===key);
      current(detailButton,key==='devices');
      const hasFilters=!detail&&key!=='settings';
      filterButton.hidden=!hasFilters;
      chips.hidden=detail||!(key==='devices'||key==='outbounds');
      netTools.hidden=key!=='network';
      detailTools.hidden=!(detail&&key==='devices');
      tools.hidden=key==='settings';
      if(!hasFilters)return;
      const p=prefs[key], value=quickValue(p);
      filterButton.classList.toggle('has-filter',Boolean(p.search||p.tags.length||p.countries.length||p.youtubeRegions.length||
        p.groups[0]===M.ALL_GROUPS||p.sort!=='attention'||p.sortDir!==defaults().sortDir));
      if(chips.hidden)return;
      const availableGroups=groups(), members=new Map();
      let included=0;
      for(const a of agents.values()){
        if(a.revoked||key==='outbounds'&&!a.outbounds?.selectors?.length)continue;
        const group=a.group_id||M.UNGROUPED;
        members.set(group,(members.get(group)||0)+1);included++;
      }
      const options=[['all','全部',included]];
      if(key==='devices')options.push(['health','需要关注',summary.health]);
      if(availableGroups.length)options.push(...availableGroups.map(g=>[g.id,g.name,members.get(g.id)||0]),[M.UNGROUPED,'未分组',members.get(M.UNGROUPED)||0]);
      if(key==='devices')options.push(...quick.slice(2).filter(([id])=>summary[id]).map(([id,label])=>[id,id==='renewal'?'续费':label,summary[id]]));
      const signature=JSON.stringify([key,options,value]);
      if(chips.dataset.signature===signature)return;
      chips.dataset.signature=signature;
      const oldScroll=chips.scrollLeft;
      chips.replaceChildren(...options.map(([id,label,count])=>{
        const b=chip(label,id===value,()=>setQuick(key,id));
        b.setAttribute('aria-label',label);
        b.append(el('b','phone-chip-count',String(count)));
        b.dataset.quick=id;return b;
      }));
      chips.scrollLeft=oldScroll;
      const active=chips.querySelector('[aria-pressed="true"]');
      if(active){
        const container=chips.getBoundingClientRect(), item=active.getBoundingClientRect();
        if(item.left<container.left)chips.scrollLeft+=item.left-container.left;
        else if(item.right>container.right)chips.scrollLeft+=item.right-container.right;
      }
    }
    function rates(agent){
      const block=el('span','phone-rates');
      const values=['rx_rate','tx_rate'].map(field=>root.TrafficChart.bytes(agent.state?.[field]));
      const units=values.map(value=>value.split(' ')[1]);
      for(const [index,arrow]of ['↓','↑'].entries()){
        const pair=el('span','',arrow+' ');
        pair.append(values[index].split(' ')[0]);
        if(units[index]&&(index===1||units[0]!==units[1]))pair.append(el('small','',' '+units[index]));
        block.append(pair);
      }
      return block;
    }
    function rings(a){
      const group=el('span','phone-rings');
      for(const [label,field]of resourceFields){
        const value=M.resourcePercent(a,field), ring=el('span','phone-ring');
        ring.style.setProperty('--phone-progress',(value??0)+'%');
        ring.dataset.tone=value>=95?'danger':value>=80?'warn':'';
        ring.append(el('b','',value==null?'—':String(Math.round(value))),el('small','',label));group.append(ring);
      }
      return group;
    }
    function paintFlip(){
      for(const node of rows.querySelectorAll('.phone-latency'))pressed(node,node.parentNode.dataset.agentId===flipped);
    }
    function flip(agent){
      root.clearTimeout(flipTimer);
      flipped=flipped===agent?'':agent;
      paintFlip();
      if(flipped)flipTimer=root.setTimeout(()=>{flipped='';paintFlip();},3000);
    }
    function paintRow(row,a){
      const agent=a.agent_id, mini=mode==='mini', offline=M.lifecycle(a)==='offline';
      const [reason,tone,issue]=describe(a);
      const quality=!offline&&mini&&metric==='latency'?T.cardQuality(probes.machine(agent)):[];
      const values=metric==='load'||!mini?resourceFields.map(([,field])=>M.resourcePercent(a,field)):[];
      const signature=JSON.stringify([name(a),a.country_code,a.country_source,a.country_lookup_enabled,mode,metric,reason,tone,issue,
        offline,quality,values,a.state?.rx_rate,a.state?.tx_rate]);
      if(row.dataset.signature===signature)return;
      row.dataset.signature=signature;
      const open=row.firstChild, head=el('span','phone-row-title'), sub=el('span','phone-row-sub');
      head.append(countryMark(a.country_code,a.country_source,a.country_lookup_enabled),el('b','phone-name',name(a)));
      sub.dataset.tone=tone;
      if(issue)sub.append(el('i','phone-issue-dot'),reason);
      else sub.append(rates(a));
      open.replaceChildren(head,sub);
      const extras=row.lastChild!==open?row.lastChild:null;
      if(!offline&&mini&&metric==='load'){
        const load=rings(a);
        if(extras)extras.replaceWith(load);else row.append(load);
      }else if(quality.length){
        let latency=extras;
        if(!latency?.classList.contains('phone-latency')){
          latency=button('',()=>flip(agent),'phone-latency');
          latency.setAttribute('aria-label','切换 '+name(a)+' 的监测目标名称');
          if(extras)extras.replaceWith(latency);else row.append(latency);
        }
        const probeKey=JSON.stringify(quality);
        if(latency.dataset.signature!==probeKey){
          latency.dataset.signature=probeKey;
          latency.replaceChildren(...quality.map(item=>{
            const slot=el('span','phone-slot'), front=el('span','phone-slot-value'), reverse=el('span','phone-slot-names');
            front.dataset.tone=item.tone;
            front.append(el('b','',item.value),T.qualityCells(item));
            reverse.append(...item.names.map(value=>el('span','',value)));
            slot.append(front,reverse);return slot;
          }));
        }
        pressed(latency,flipped===agent);
      }else{
        extras?.remove();
        if(!mini)open.append(rings(a));
      }
    }
    function paintRows(sections){
      const scroll=body.scrollTop;
      const old=new Map([...rows.children].map(node=>[node.dataset.group,node]));
      let position=rows.firstElementChild;
      for(const [index,group]of sections.entries()){
        if(!group.items.length)continue;
        let block=old.get(group.id);
        if(!block){
          block=el('section','phone-device-group');block.dataset.group=group.id;
          block.append(el('h2','phone-group-heading'),el('div','phone-group-rows'));
        }
        old.delete(group.id);
        const [heading,list]=block.children;
        const unit=mode==='mini'?(metric==='load'?'CPU　内存　磁盘':index===0?'延迟 ms':''):'';
        heading.hidden=group.id==='__all'&&!unit;
        const headingKey=group.name+'\n'+unit;
        if(heading.dataset.signature!==headingKey){
          heading.dataset.signature=headingKey;
          heading.replaceChildren(el('span','',group.id==='__all'?'':group.name),el('small','',unit));
        }
        const stale=new Map([...list.children].map(node=>[node.dataset.agentId,node]));
        let next=list.firstElementChild;
        for(const a of group.items){
          let row=stale.get(a.agent_id);
          if(!row){
            row=el('div','phone-device-row');row.dataset.agentId=a.agent_id;
            row.append(button('',()=>selectDevice(a.agent_id,false),'phone-device-open'));
          }
          stale.delete(a.agent_id);
          paintRow(row,a);
          if(row!==next)list.insertBefore(row,next);
          next=row.nextElementSibling;
        }
        for(const row of stale.values())row.remove();
        if(block!==position)rows.insertBefore(block,position);
        position=block.nextElementSibling;
      }
      if(!sections.some(group=>group.items.length)){
        let empty=old.get('empty');
        if(!empty){empty=el('p','phone-empty');empty.dataset.group='empty';rows.append(empty);}
        empty.textContent=summary.registered?'没有符合筛选的设备':'还没有设备';
        old.delete('empty');
      }
      for(const node of old.values())node.remove();
      if(body.scrollTop!==scroll)body.scrollTop=scroll;
    }
    function paintSettings(){
      if(ui.page()!=='settings')return;
      const total=catalog.expenses?.included_count?'$'+catalog.expenses.monthly_usd:'—';
      let updates=0;
      for(const agent of agents.values()){
        if(!agent.revoked&&!agent.disabled_at&&Number(agent.system_update?.upgradable_count)>0)updates++;
      }
      const signature=JSON.stringify([updates,total,logout.disabled,alerts.map(node=>node.hidden?'':node.textContent)]);
      if(settingsHome.dataset.signature===signature)return;
      settingsHome.dataset.signature=signature;
      const primary=el('div','phone-settings-primary');
      for(const [label,value,action]of [
        ['添加 Agent','+',onAddAgent],['系统更新',updates+' 台可更新',()=>ui.openSettings('system-updates')],
        ['每月支出',total,e=>onExpense(e.currentTarget)],
      ]){
        const node=button('',action,'phone-settings-card');
        node.append(el('b','',value),el('span','',label));primary.append(node);
      }
      const blocks=SETTINGS_GROUPS.map(([label,items])=>{
        const box=el('section','phone-settings-group');box.append(el('h2','phone-group-heading',label));
        const list=el('div','phone-settings-rows');
        for(const key of items){
          const row=button(SETTINGS_TITLES[key],()=>ui.openSettings(key),'phone-menu-row');
          row.dataset.mSettings=key;
          row.append(el('span','phone-chevron','›'));list.append(row);
        }
        box.append(list);return box;
      });
      const exit=button('退出登录',()=>logout.click(),'phone-menu-row phone-logout');exit.disabled=logout.disabled;
      settingsHome.replaceChildren(primary,...blocks,exit);
    }

    let swipe;
    function scrollsX(target){
      for(let node=target;node&&node!==body;node=node.parentElement){
        if(node.scrollWidth>node.clientWidth+2&&/auto|scroll/.test(root.getComputedStyle(node).overflowX))return true;
      }
      return false;
    }
    doc.addEventListener('touchstart',e=>{
      swipe=null;
      if(!mounted||e.touches.length!==1)return;
      const point=e.touches[0];
      if(point.clientX<28){swipe={x:point.clientX,y:point.clientY,edge:true};return;}
      if(!id()||sheet.open||point.clientX>root.innerWidth-28||!body.contains(e.target)||
        e.target.closest('.net-chart,.details-resource-plot,.uplot,canvas,input,textarea,select,[data-no-device-swipe]')||scrollsX(e.target))return;
      swipe={x:point.clientX,y:point.clientY,edge:false};
    },{...listen,passive:true});
    doc.addEventListener('touchcancel',()=>{swipe=null;},listen);
    doc.addEventListener('touchend',e=>{
      if(!swipe)return;
      const start=swipe;swipe=null;
      const stop=e.changedTouches[0], dx=stop.clientX-start.x, dy=stop.clientY-start.y;
      if(Math.abs(dx)<56||Math.abs(dx)<Math.abs(dy)*1.6)return;
      if(start.edge){if(dx>0)back();return;}
      const items=candidates(), index=items.findIndex(a=>a.agent_id===id());
      const next=items[index+(dx<0?1:-1)];
      if(index>=0&&next)selectDevice(next.agent_id);
    },{...listen,passive:true});

    function selectModel(key){
      const p=prefs[key], model=M.select(agents,catalog,p,server,now());
      ui.tabletOrder(model,catalog,p,orders[key]);
      model.items=model.sections.flatMap(g=>g.items);
      model.cardSections=model.sections;
      model.single=M.active(p);model.totalCount=summary.registered;
      return model;
    }
    function deviceSections(model){
      if(mode!=='mini'||prefs.devices.sort!=='attention'||model.segmented)return model.sections;
      const attention=[], normal=[], paused=[];
      for(const a of model.items){
        if(M.lifecycle(a)==='paused')paused.push(a);
        else if(describe(a)[2]||M.flags(a,server,now()).upgrade)attention.push(a);
        else normal.push(a);
      }
      return [
        {id:'attention',name:'有事的 '+attention.length,items:attention},
        {id:'normal',name:'正常 '+normal.length,items:normal},
        {id:'paused',name:'暂停 '+paused.length,items:paused},
      ].filter(group=>group.items.length);
    }
    function update(nextAgents,nextCatalog,nextServer){
      mount();if(!mounted)return null;
      agents=nextAgents;catalog=nextCatalog;server=nextServer;
      summary=M.aggregate(agents,server,now());
      models=Object.fromEntries(lenses.map(key=>[key,selectModel(key)]));
      const count=get('phone-filter-count');
      if(count&&models[section()]){const label='显示 '+models[section()].list.length+' 台';if(count.textContent!==label)count.textContent=label;}
      const sections=deviceSections(models.devices);
      models.devices.items=sections.flatMap(group=>group.items);
      models.network.items.sort((a,b)=>Number(Boolean(b.network?.active))-Number(Boolean(a.network?.active)));
      const key=section(), agent=id(), next=ui.page(), changed=next!==page;
      if(changed){
        if(page&&!page.includes('/')&&section(page)!=='settings')offsets.set(section(page),body.scrollTop);
        if(!page.includes('/')&&agent){
          const prior=page?section(page):key;
          deviceScope=prior==='settings'?key:prior;
        }
        if(!agent||key!=='devices'){onCloseDetails();detailID='';}
        page=next;
        body.scrollTop=0;
      }
      frame.dataset.lens=key;frame.dataset.detail=String(Boolean(agent));frame.dataset.cardMode=mode;
      paintDock(key,agent);
      settingsHome.hidden=next!=='settings';
      rows.hidden=next!=='devices'||mode==='cards';
      if(!rows.hidden&&!guard.defer(onChange))paintRows(sections);
      if(changed&&!agent&&key!=='settings'&&offsets.has(key)){
        root.requestAnimationFrame(()=>{if(page===next)body.scrollTop=offsets.get(key);});
      }
      if(!rows.hidden&&metric==='latency'&&mode==='mini')probes.refresh(models.devices.items);
      if(key==='devices'&&agent&&agents.has(agent)){
        if(detailID!==agent){
          detailID=agent;
          const savedDetail=root.history.state?.tabletDetail;
          const opening=onDetails(agent,nextTab||(savedDetail?.id===agent?savedDetail.tab:'overview'),null,{...nextOptions,embedded:true});
          opening?.then?.(()=>{if(mounted&&section()==='devices'&&id()===agent)moveDetailTools();});
          nextTab='';nextOptions=undefined;
        }
        moveDetailTools();
      }
      repaintHeader();
      if(!guard.defer(onChange))paintSettings();
      return {...models,prefs:{...prefs.devices,viewMode:mode}};
    }
    function detailPane(agent){
      probes.refresh([agent]);
      return T.detailSummary(agent,probes.machine(agent));
    }
    const watch=new MutationObserver(()=>{if(mounted){repaintHeader();if(!guard.defer(onChange))paintSettings();}});
    for(const node of [connection,logout,...alerts])watch.observe(node,{attributes:true,childList:true,subtree:true,characterData:true});
    const timer=root.setInterval(paintClock,10000);
    doc.addEventListener('404-probe:clock-updated',paintClock,listen);
    phone.addEventListener('change',()=>{syncKeyboard();onChange();},listen);
    doc.addEventListener('phone:open-network-options',e=>showPanel(e.detail.label,e.detail.content,
      [button('完成',()=>closeSheets(),'phone-primary')]),listen);
    doc.addEventListener('phone:close-network-options',()=>closeSheets(),listen);
    doc.addEventListener('phone:select-device',remember,listen);
    function isTextInput(node) {
    if (!node || node.nodeType !== 1) return false;
    const tag = node.tagName;
    if (tag === 'TEXTAREA' || tag === 'SELECT') return true;
    if (tag === 'INPUT') return !['checkbox', 'radio', 'button', 'submit', 'reset', 'range', 'file'].includes(node.type);
    return Boolean(node.isContentEditable);
    }
    let kbBlurTimer = 0;
    function syncKeyboard() {
    if (!phone.matches) {
    doc.documentElement.classList.remove('m-kb-open');
    return;
    }
    const vv = root.visualViewport;
    const viewportShrunk = Boolean(vv && root.innerHeight > 0 && vv.height < root.innerHeight * 0.78);
    const focusedInput = isTextInput(doc.activeElement);
    if(vv){
      sheet.style.setProperty('--phone-keyboard-gap',Math.max(0,root.innerHeight-vv.offsetTop-vv.height)+'px');
      sheet.style.setProperty('--phone-visual-height',vv.height+'px');
    }
    doc.documentElement.classList.toggle('m-kb-open', viewportShrunk || focusedInput);
    }
    const onFocusIn = () => { clearTimeout(kbBlurTimer); syncKeyboard(); };
    const onFocusOut = () => { clearTimeout(kbBlurTimer); kbBlurTimer = setTimeout(syncKeyboard, 260); };
    doc.addEventListener('focusin', onFocusIn, {...listen,capture:true});
    doc.addEventListener('focusout', onFocusOut, {...listen,capture:true});
    root.visualViewport?.addEventListener('resize', syncKeyboard, listen);
    let activeTip=null;
    const TAP_TIP_SELECTOR = '.net-heat-cell[title], .targets-used[title], .su-held-back-text[title], .su-held-back-sub[title], .value-medal[title], .c7-cyc-mark[title], .c7-quota[title], .public-egress [title], #ab-commit[title], .sb-fp[title], .sb-sha[title]';
    function hideTapTip() {
    if (!activeTip) return;
    activeTip.node.remove();
    activeTip = null;
    }
    function showTapTip(target, message) {
    hideTapTip();
    const tip = el('div', 'm-tip', message);
    tip.setAttribute('role', 'tooltip');
    doc.body.append(tip);
    const anchor = target.getBoundingClientRect();
    const box = tip.getBoundingClientRect();
    const margin = 10, gap = 6;
    const vw = doc.documentElement.clientWidth || root.innerWidth;
    const vh = doc.documentElement.clientHeight || root.innerHeight;
    const left = Math.max(margin, Math.min(anchor.left + (anchor.width - box.width) / 2, vw - box.width - margin));
    const above = anchor.top - gap - box.height;
    const below = anchor.bottom + gap;
    const top = above >= margin ? above : Math.min(below, vh - box.height - margin);
    tip.style.left = left + 'px';
    tip.style.top = Math.max(margin, top) + 'px';
    activeTip = {node: tip, target};
    }
    const onDocClickTip = event => {
    if (!isTouchTip()) return;
    const hit = event.target?.closest?.(TAP_TIP_SELECTOR);
    if (hit && hit.title) {
    event.stopPropagation();
    if (activeTip?.target === hit) hideTapTip();
    else showTapTip(hit, hit.title);
    return;
    }
    if (activeTip && !activeTip.node.contains(event.target)) hideTapTip();
    };
    doc.addEventListener('click', onDocClickTip, {...listen,capture:true});
    root.addEventListener('scroll', hideTapTip, {...listen,capture:true,passive:true});
    return {
      active:()=>phone.matches,update,openDevice,openSheet,closeSheets,detailPane,
      isSheetOpen:content=>sheet.open&&content.parentNode===sheetBody,
      close(){
        watch.disconnect();guard.close();events.abort();
        root.clearInterval(timer);root.clearTimeout(flipTimer);root.clearTimeout(kbBlurTimer);
        hideTapTip();finishSheet();
      },
    };
  }

  root.MobileUI={create,createPressGuard,SETTINGS_TITLES};
})(globalThis);
