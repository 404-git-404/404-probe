(function(root){
  'use strict';
  const M = root.DashboardModel;
  const settings = ['update', 'system-updates', 'password', 'targets', 'regions', 'backup', 'ha', 'clock', 'appearance', 'about'];

  function create({document:doc=root.document,onchange=()=>{},onManage=()=>{},read=url=>root.fetch(url).then(r=>r.json()),csrf=()=>'',unauthorized=()=>{},serverNow=()=>Date.now(),onSwitched=()=>{}}={}){
    const preferences = M.preferences(), p = preferences.value, get = id => doc.getElementById(id);
    const search = get('dashboard-search'), sort = get('dashboard-sort'), direction = get('dashboard-direction');
    const devicesDrawer = get('dashboard-devices'), devicesSummary = devicesDrawer.querySelector('summary');
    const devicesCount = get('dashboard-devices-count'), allGroups = get('dashboard-all-groups');
    const viewToggle = get('panel-view-toggle');
    const tagAll = get('dashboard-tags-clear'), tagMore = get('dashboard-tags-more');
    const tagMenu = tagMore.querySelector('.dashboard-tag-overflow');
    const panel = get('dashboard-panel'), app = doc.querySelector('.dashboard-app'), mobile = get('panel-mobile-dialog');
    const mobileOpen = get('panel-mobile-open'), collapseButton = get('panel-collapse');
    const phone = root.matchMedia('(max-width:44rem)'), narrow = root.matchMedia('(max-width:80rem)');
    const order = M.createOrder();
    const text = (node,value) => { if(node.textContent!==String(value)) node.textContent = value; };
    const pressed = (node,value) => node.setAttribute('aria-pressed',String(value));
    const element = (tag,className) => {
      const node = doc.createElement(tag);
      if(className) node.className = className;
      return node;
    };
    const drawer = key => get('dashboard-'+key);
    const options = Object.fromEntries(['groups','countries','statuses','tags'].map(key=>[
      key,{list:drawer(key).querySelector('.dashboard-options'),nodes:new Map()}
    ]));
    let page = 'devices', controlsKey = '', tagLayoutKey = '', tagFrame = 0, lastSummary;
    let touchStart = null, manualExpanded = false;
    // Each of the two drawers remembers its own scope; storage may be unavailable.
    const scopes=Object.fromEntries(['network','outbounds'].map(name=>{
      const node=get('dashboard-'+name+'-scope'), key='404-probe.drawerScope.'+name;
      let value=M.SCOPE_ALL;
      try{value=root.localStorage.getItem(key)||value;}catch{}
      const scope={node,value,key,signature:''};
      node.addEventListener('change',()=>{setScope(scope,node.value);onchange();});
      return [name,scope];
    }));
    function setScope(scope,value){
      scope.value=value;
      try{root.localStorage.setItem(scope.key,value);}catch{}
    }
    // Rebuild the options only when the groups change, so live updates do not close an open list.
    function paintScope(scope,catalog,ready){
      const groups=[...catalog.groups].sort((a,b)=>a.sort_order-b.sort_order||a.id.localeCompare(b.id));
      if(ready&&scope.value!==M.SCOPE_ALL&&scope.value!==M.SCOPE_GROUPS&&!groups.some(g=>g.id===scope.value))
        setScope(scope,M.SCOPE_ALL);
      const rows=[[M.SCOPE_ALL,'全部设备（按名称）'],[M.SCOPE_GROUPS,'按分组'],...groups.map(g=>[g.id,g.name])];
      const signature=JSON.stringify(rows);
      if(signature!==scope.signature){
        scope.signature=signature;
        scope.node.replaceChildren(...rows.map(([value,label])=>{
          const option=element('option');
          option.value=value;
          option.textContent=label;
          return option;
        }));
      }
      // Before the catalog arrives a stored group has no option yet; it is kept.
      if(scope.node.value!==scope.value) scope.node.value=scope.value;
    }
    const networkButton=get('dashboard-network'), networkMachines=get('dashboard-network-machines');
    const network=root.NetworkStatus?.create({
      host:get('network-placeholder'), nav:networkMachines, read,
      select:id=>{setNetworkExpanded(true);navigate('network/'+encodeURIComponent(id),{closeMobile:true});onchange();},
    });
    const networkPage=()=>page==='network'||page.startsWith('network/');
    function setNetworkExpanded(expanded){
      networkButton.setAttribute('aria-expanded',String(expanded));
      if(networkMachines)networkMachines.hidden=!expanded;
      scopes.network.node.hidden=!expanded;
    }
    const outboundsButton=get('dashboard-outbounds'), outboundsMachines=get('dashboard-outbounds-machines'), outboundsHost=get('outbound-canvas-page');
    const outbounds=outboundsHost&&root.OutboundCanvas?.create({
      host:outboundsHost, nav:outboundsMachines, read, csrf, unauthorized, serverNow, onSwitched,
      select:id=>{setOutboundsExpanded(true);navigate('outbounds/'+encodeURIComponent(id),{closeMobile:true});onchange();},
    });
    const outboundsOverviewPage=()=>page==='outbounds';
    const outboundsDetailPage=()=>page.startsWith('outbounds/')&&page.length>10;
    const outboundsPage=()=>outboundsOverviewPage()||outboundsDetailPage();
    function setOutboundsExpanded(expanded){
      outboundsButton?.setAttribute('aria-expanded',String(expanded));
      if(outboundsMachines)outboundsMachines.hidden=!expanded;
      scopes.outbounds.node.hidden=!expanded;
    }
    const mobileShell = root.DialogShell.attach(mobile,{decorate:false,guard:false,onclose:()=>app.prepend(panel)});

    function paintDevicesActive(){
      pressed(devicesSummary, page==='devices' && !M.active(p));
    }

    function paintPage(){
      const devices = page==='devices';
      get('dashboard-toolbar').hidden = !devices;
      get('network-placeholder').hidden = !networkPage();
      network?.show(networkPage()?page.slice(8):null);
      if(outboundsHost) outboundsHost.hidden = !outboundsPage();
      outbounds?.show(outboundsDetailPage()?decodeURIComponent(page.slice(10)):outboundsOverviewPage()?'':null);
      get('dashboard-settings-content').hidden = !settings.includes(page);
      paintDevicesActive();
      pressed(networkButton,page==='network');
      if(outboundsButton) pressed(outboundsButton,page==='outbounds');
      for(const item of doc.querySelectorAll('[data-settings]')){
        const active = item.dataset.settings===page;
        get(item.dataset.settings).hidden = !active;
        if(active) item.setAttribute('aria-current','page');
        else item.removeAttribute('aria-current');
      }
      if(settings.includes(page)){
        drawer('settings').open = true;
        doc.dispatchEvent(new CustomEvent('dashboard:settings',{detail:page}));
      }
      doc.dispatchEvent(new CustomEvent('dashboard:page',{detail:page}));
      if(devices) scheduleTags();
    }

    function navigate(next,{history=true,closeMobile=false}={}){
      if(closeMobile) mobileShell.close();
      if(next===page) return;
      page = next;
      if(history) root.history.pushState(null,'',next==='devices'?root.location.pathname+root.location.search:'#'+next);
      paintPage();
      root.scrollTo(0,0);
    }

    function fromHash(){
      const hash = root.location.hash.slice(1);
      if(hash.startsWith('network/'))setNetworkExpanded(true);
      if(hash==='outbounds'||hash.startsWith('outbounds/'))setOutboundsExpanded(true);
      navigate(settings.includes(hash)||/^network(?:\/[a-zA-Z0-9_-]+)?$/.test(hash)||/^outbounds(?:\/[a-zA-Z0-9_-]+)?$/.test(hash)?hash:'devices',{history:false});
      onchange();
    }
    root.addEventListener('popstate',fromHash);
    root.addEventListener('hashchange',fromHash);

    function change(){ preferences.save(); onchange(); }
    function showDirection(){
      const descending = p.sortDir==='desc';
      text(direction,descending?'↓':'↑');
      direction.setAttribute('aria-label',descending?'降序，点击切换升序':'升序，点击切换降序');
    }
    for(const [key,label] of Object.entries(M.SORTS)){
      if(key==='name') continue;
      const option = element('option');
      option.value = key;
      option.textContent = '排序：'+label;
      sort.append(option);
    }
    direction.addEventListener('click',()=>{p.sortDir=p.sortDir==='desc'?'asc':'desc';showDirection();change();});
    showDirection();
    search.value = p.search;
    sort.value = p.sort;
    function sortBy(key){
      p.sortDir = p.sort===key&&p.sortDir!=='desc'?'desc':'asc';
      p.sort = sort.value = key;
      showDirection();
      change();
    }
    sort.addEventListener('change',()=>{p.sort=sort.value;change();});
    search.addEventListener('input',()=>{p.search=search.value;navigate('devices');change();});
    const views = [...doc.querySelectorAll('[data-view]')];
    function paintView(){
      for(const button of views) pressed(button,button.dataset.view===p.viewMode);
      if(viewToggle){
        const cards = p.viewMode==='cards';
        const tip = cards ? '切换到列表' : '切换到卡片';
        viewToggle.title = tip;
        viewToggle.setAttribute('aria-label', tip);
        viewToggle.dataset.currentView = p.viewMode;
      }
    }
    function setView(next){
      if(p.viewMode!==next&&next==='list') order.reset();
      p.viewMode=next;
      paintView();
      change();
    }
    for(const button of views) button.addEventListener('click',()=>setView(button.dataset.view));
    viewToggle?.addEventListener('click',()=>setView(p.viewMode==='cards'?'list':'cards'));
    paintView();

    function clear(){
      for(const key of ['groups','countries','statuses','youtubeRegions','quick','tags']) p[key]=[];
      p.search = search.value = '';
      order.reset();
      navigate('devices');
      change();
    }
    function selectGroup(id){
      p.groups=page==='devices'&&p.groups.includes(id)?[]:[id];
      navigate('devices');
      change();
    }
    allGroups.addEventListener('click',()=>selectGroup(M.ALL_GROUPS));
    function toggle(key,id,checked){
      p[key]=p[key].filter(item=>item!==id);
      if(checked) p[key].push(id);
      navigate('devices');
      change();
    }
    tagAll.addEventListener('click',()=>{p.tags=[];change();});
    const youtube = get('dashboard-youtube-free');
    youtube.addEventListener('change',()=>toggle('youtubeRegions',M.AD_FREE,youtube.checked));
    function apply(key){
      if(!lastSummary?.[key]) return;
      p.quick=page==='devices'&&p.quick.includes(key)?[]:[key];
      navigate('devices');
      change();
    }

    for(const key of ['devices','groups','countries','statuses','settings']){
      const host = drawer(key);
      host.open = !p.panelSectionsClosed.includes(key);
      if(key==='devices'){
        devicesSummary.addEventListener('click',event=>{
          event.preventDefault();
          if(phone.matches){
            host.open=true;
            clear();
            mobileShell.close();
            return;
          }
          if(app.classList.contains('panel-collapsed')){
            setCollapsed(false);
            host.open=true;
            clear();
            return;
          }
          if(page!=='devices'){
            host.open=true;
            clear();
            return;
          }
          if(M.active(p)){
            host.open=true;
            clear();
            return;
          }
          host.open=!host.open;
        });
      }else if(key==='settings'){
        host.querySelector('summary').addEventListener('click',event=>{
          if(!app.classList.contains('panel-collapsed')) return;
          event.preventDefault();
          setCollapsed(false);
          host.open=true;
        });
      }
      host.addEventListener('toggle',()=>{
        p.panelSectionsClosed = p.panelSectionsClosed.filter(item=>item!==key);
        if(!host.open) p.panelSectionsClosed.push(key);
        preferences.save();
      });
    }

    networkButton.addEventListener('click',()=>{
      const expanded=networkButton.getAttribute('aria-expanded')==='true';
      if(app.classList.contains('panel-collapsed'))setCollapsed(false);
      setNetworkExpanded(page!=='network'||!expanded);
      navigate('network');onchange();
    });
    outboundsButton?.addEventListener('click',()=>{
      const expanded=outboundsButton.getAttribute('aria-expanded')==='true';
      if(app.classList.contains('panel-collapsed'))setCollapsed(false);
      setOutboundsExpanded(page!=='outbounds'||!expanded);
      navigate('outbounds',{closeMobile:true});onchange();
    });
    for(const button of doc.querySelectorAll('[data-settings]')) button.addEventListener('click',()=>{
      navigate(button.dataset.settings,{closeMobile:true});onchange();
    });
    get('panel-backup-failure').addEventListener('click',event=>{
      if(event.ctrlKey||event.metaKey||event.shiftKey||event.altKey) return;
      event.preventDefault();navigate('backup',{closeMobile:true});onchange();
    });
    get('panel-ha-alert')?.addEventListener('click',event=>{
      if(event.ctrlKey||event.metaKey||event.shiftKey||event.altKey) return;
      event.preventDefault();navigate('ha',{closeMobile:true});onchange();
    });

    function layout(){
      if(!phone.matches&&mobile.open) mobileShell.close();
      const collapsed = !phone.matches&&(narrow.matches?!manualExpanded:p.panelCollapsed);
      app.classList.toggle('panel-collapsed',collapsed);
      text(collapseButton,collapsed?'»':'«');
      collapseButton.title=collapsed?'展开面板':'收起面板';
      collapseButton.setAttribute('aria-label',collapseButton.title);
    }
    function setCollapsed(value){
      if(narrow.matches) manualExpanded=!value;
      else {p.panelCollapsed=value;preferences.save();}
      layout();
    }
    collapseButton.addEventListener('click',()=>setCollapsed(!app.classList.contains('panel-collapsed')));
    function breakpoint(){manualExpanded=false;layout();onchange();}
    phone.addEventListener('change',breakpoint);
    narrow.addEventListener('change',breakpoint);
    function openMobile(focusSearch=false){
      if(!mobile.open){get('panel-mobile-body').append(panel);mobileShell.open(mobileOpen);}
      if(focusSearch) search.focus();
    }
    mobileOpen.addEventListener('click',()=>openMobile());
    function focusSearch(){
      if(phone.matches) openMobile(true);
      else {if(app.classList.contains('panel-collapsed')) setCollapsed(false);search.focus();}
    }
    get('panel-search-open').addEventListener('click',focusSearch);
    doc.addEventListener('keydown',event=>{
      if(event.ctrlKey&&event.key.toLowerCase()==='k'){event.preventDefault();focusSearch();}
    });
    mobile.addEventListener('touchstart',event=>{
      touchStart=event.touches.length===1?[event.touches[0].clientX,event.touches[0].clientY]:null;
    },{passive:true});
    mobile.addEventListener('touchcancel',()=>{touchStart=null;},{passive:true});
    mobile.addEventListener('touchend',event=>{
      const touch=event.changedTouches[0];
      if(touchStart&&touchStart[0]-touch.clientX>55&&Math.abs(touch.clientY-touchStart[1])<45) mobileShell.close();
      touchStart=null;
    },{passive:true});
    get('manage-groups').addEventListener('click',event=>{
      const trigger=mobile.open?mobileOpen:event.currentTarget;
      mobileShell.close();
      onManage('groups',trigger);
    });
    get('manage-tags').addEventListener('click',event=>onManage('tags',event.currentTarget));
    get('overview-expense').addEventListener('click',()=>mobileShell.close(),{capture:true});
    get('add-agent')?.addEventListener('click',()=>mobileShell.close(),{capture:true});
    layout();

    function fitTags(){
      tagFrame = 0;
      const {list,nodes}=options.tags;
      if(!list.getClientRects().length) return;
      const buttons=[...nodes.values()].map(entry=>entry.node);
      for(const button of buttons) if(button.parentNode!==list) list.append(button);
      tagMore.hidden=true;
      const gap=parseFloat(root.getComputedStyle(list).gap)||0;
      const widths=buttons.map(button=>button.getBoundingClientRect().width+gap);
      if(widths.reduce((sum,width)=>sum+width,0)-gap<=list.clientWidth){tagMore.open=false;return;}
      tagMore.hidden=false;
      const available=list.clientWidth;
      let used=0, extra=0;
      for(let i=0;i<buttons.length;i++){
        used+=widths[i];
        if(used-gap>available){tagMenu.append(buttons[i]);extra++;}
      }
      const summary=tagMore.querySelector('summary');
      text(summary,'+'+extra);
      summary.setAttribute('aria-label','更多标签，'+extra+' 个');
    }
    function scheduleTags(){if(!tagFrame) tagFrame=root.requestAnimationFrame(fitTags);}
    // Observe the row rather than the tag list, whose width changes while fitting.
    const tagResize = new root.ResizeObserver(scheduleTags);
    tagResize.observe(get('dashboard-toolbar'));
    const toolbarActions = doc.querySelector('.dashboard-toolbar-actions');
    if(toolbarActions) tagResize.observe(toolbarActions);
    const initialPage=root.location.hash.slice(1);
    if(settings.includes(initialPage)||/^network(?:\/[a-zA-Z0-9_-]+)?$/.test(initialPage)||/^outbounds(?:\/[a-zA-Z0-9_-]+)?$/.test(initialPage)){
      page=initialPage;
      if(initialPage.startsWith('network/'))setNetworkExpanded(true);
      if(initialPage==='outbounds'||initialPage.startsWith('outbounds/'))setOutboundsExpanded(true);
    }
    paintPage();

    const countryNames = typeof Intl.DisplayNames==='function'?new Intl.DisplayNames(['zh-CN'],{type:'region'}):null;
    function country(code){
      if(code==='unknown') return '未知';
      try{return countryNames?.of(code)||code;}catch{return code;}
    }
    const validTagColor = c => typeof c === 'string' && /^(blue|sky|cyan|teal|indigo|purple|pink|gray)$/.test(c) ? c : '';
    function optionRows(key,rows){
      const {list,nodes}=options[key], live=new Set(), checkbox=key==='countries'||key==='statuses';
      let next=list.firstElementChild;
      for(const [id,label,total,color] of rows){
        live.add(id);
        let entry=nodes.get(id);
        if(!entry){
          const node=element(checkbox?'label':'button','dashboard-option'+(key==='tags'?'':' panel-item'));
          const input=checkbox?element('input'):null, name=element('span'), number=element('small');
          if(input){
            input.type='checkbox';
            input.addEventListener('change',()=>toggle(key,id,input.checked));
            node.append(input);
          }else{
            node.type='button';
            node.addEventListener('click',()=>key==='groups'?selectGroup(id):toggle(key,id,!p[key].includes(id)));
          }
          node.append(name,number);
          entry={node,input,name,number};
          nodes.set(id,entry);
        }
        if(entry.input) entry.input.checked=p[key].includes(id);
        else pressed(entry.node,p[key].includes(id));
        if(key==='tags'){
          const c=validTagColor(color);
          if(c) entry.node.dataset.tagColor=c;
          else delete entry.node.dataset.tagColor;
        }
        text(entry.name,label);
        text(entry.number,total);
        if(key!=='tags'||!entry.node.parentNode){
          if(entry.node!==next) list.insertBefore(entry.node,next);
          next=entry.node.nextElementSibling;
        }
      }
      for(const [id,entry] of nodes) if(!live.has(id)){entry.node.remove();nodes.delete(id);}
    }

    function update(agents,catalog,server,ready){
      if(ready) preferences.validate(catalog);
      const model=M.select(agents,catalog,p,server);
      for(const scope of Object.values(scopes)) paintScope(scope,catalog,ready);
      network?.updateAgents(agents,M.drawerScope(agents,catalog,scopes.network.value));
      outbounds?.updateAgents(agents,M.drawerScope(agents,catalog,scopes.outbounds.value));
      lastSummary=model.summary;
      order.apply(model,catalog,p);
      if(ready&&p.quick.length&&!lastSummary[p.quick[0]]){
        p.quick=[];
        preferences.save();
        return update(agents,catalog,server,ready);
      }
      const nextControls=JSON.stringify([ready,p,catalog.revision,model.list.length,model.youtubeFreeCount,
        catalog.tags.map(t=>[t.id,t.name,t.color||'']),
        [...agents.values()].map(a=>[a.agent_id,a.revoked,a.group_id,a.tag_ids,a.country_code,M.lifecycle(a)])]);
      if(nextControls===controlsKey) return model;
      controlsKey=nextControls;
      const totals={groups:new Map(),tags:new Map(),countries:new Map(),statuses:new Map()};
      const groupNames=new Map(catalog.groups.map(group=>[group.id,group.name]));
      groupNames.set(M.UNGROUPED,'未分组');
      const bump=(key,id)=>totals[key].set(id,(totals[key].get(id)||0)+1);
      for(const a of agents.values()){
        if(a.revoked) continue;
        bump('groups',groupNames.has(a.group_id)?a.group_id:M.UNGROUPED);
        for(const tag of a.tag_ids||[]) bump('tags',tag);
        bump('countries',a.country_code||'unknown');
        bump('statuses',M.lifecycle(a));
      }
      const groupRows=[...groupNames].map(([id,name])=>[id,name,totals.groups.get(id)||0]);
      const tagRows=catalog.tags.map(tag=>[tag.id,tag.name,totals.tags.get(tag.id)||0,tag.color||'']);
      optionRows('groups',groupRows);
      optionRows('tags',tagRows);
      optionRows('countries',[...totals.countries].sort(([a],[b])=>a.localeCompare(b)).map(([id,n])=>[id,country(id),n]));
      optionRows('statuses',Object.entries(M.STATUS).map(([id,label])=>[id,label,totals.statuses.get(id)||0]));
      const nextTags=JSON.stringify(tagRows.map(([id,name,total])=>[id,name,total]));
      if(nextTags!==tagLayoutKey){tagLayoutKey=nextTags;scheduleTags();}
      pressed(tagAll,!p.tags.length);
      const total=lastSummary.registered;
      const filtered=M.active(p);
      text(devicesCount,filtered?model.list.length+' / '+total:String(total));
      text(allGroups.querySelector('small'),total);
      paintDevicesActive();
      pressed(allGroups,p.groups.includes(M.ALL_GROUPS));
      youtube.checked=p.youtubeRegions.includes(M.AD_FREE);
      text(get('dashboard-youtube-count'),model.youtubeFreeCount);
      return model;
    }

    let versionReadAt=0,versionBusy=false,closed=false,backupAvailable=false,serverVersion='';
    function updateVersion(view){
      if(typeof view?.version==='string'&&view.version&&view.version!==serverVersion){
        serverVersion=view.version;
        doc.dispatchEvent(new CustomEvent('dashboard:version',{detail:serverVersion}));
      }
      if(view?.backup_available&&!backupAvailable){
        backupAvailable=true;
        doc.dispatchEvent(new Event('dashboard:backup-available'));
      }
      const versionData=view?.update||{}, latest=versionData.latest;
      const valid=typeof latest==='string'&&root.AgentState.compareStableVersions(latest,latest)===0;
      const link=get('panel-update');
      link.hidden=!(versionData.newer===true&&valid);
      if(link.hidden) link.removeAttribute('href');
      else {
        link.href='https://github.com/404-git-404/404-probe/releases/tag/'+latest;
        text(link.querySelector('span'),'有新版本 '+latest+' · 说明');
      }
    }
    async function refreshVersion(force=false){
      if(versionBusy||closed||(!force&&Date.now()-versionReadAt<30*60*1000)) return;
      versionBusy=true;
      versionReadAt=Date.now();
      try{const view=await read('/api/v1/web/version');if(!closed) updateVersion(view);}catch{}finally{versionBusy=false;}
    }
    return {
      preferences, page:()=>page, effectiveView:()=>p.viewMode==='list'&&phone.matches?'cards':p.viewMode,
      update,apply,clear,sortBy,updateVersion,refreshVersion,backupAvailable:()=>backupAvailable,version:()=>serverVersion,
      openNetwork(id){setNetworkExpanded(true);navigate(id?'network/'+encodeURIComponent(id):'network',{closeMobile:true});onchange();},
      openOutbounds(id){setOutboundsExpanded(true);navigate(id?'outbounds/'+encodeURIComponent(id):'outbounds',{closeMobile:true});onchange();},
      openSettings(section){if(!settings.includes(section))return;drawer('settings').open=true;navigate(section,{closeMobile:true});onchange();},
      setSlot(slot){p.latencySlot=slot;change();},
      collapse(id){p.collapsed=p.collapsed.includes(id)?p.collapsed.filter(value=>value!==id):[...p.collapsed,id];change();},
      close(){
        closed=true;
        network?.close();
        outbounds?.close();
        tagResize.disconnect();
        if(tagFrame) root.cancelAnimationFrame(tagFrame);
        phone.removeEventListener('change',breakpoint);
        narrow.removeEventListener('change',breakpoint);
        mobileShell.close();
      },
      snapshot:()=>({state:{...p}})
    };
  }
  root.DashboardView={create};
})(globalThis);
