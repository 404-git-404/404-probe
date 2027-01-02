(function(root){
  'use strict';
  const M = root.DashboardModel;
  const settings = ['update', 'system-updates', 'sessions', 'password', 'targets', 'regions', 'backup', 'ha', 'clock', 'appearance', 'about'];

  function create({document:doc=root.document,onchange=()=>{},onManage=()=>{},read=url=>root.fetch(url).then(r=>r.json()),csrf=()=>'',unauthorized=()=>{},serverNow=()=>Date.now(),displayNow=()=>Date.now(),onSwitched=()=>{},createMobileOutbounds=null}={}){
    const preferences = M.preferences(), p = preferences.value, get = id => doc.getElementById(id);
    const search = get('dashboard-search'), sort = get('dashboard-sort'), direction = get('dashboard-direction');
    const devicesDrawer = get('dashboard-devices'), devicesSummary = devicesDrawer.querySelector('summary');
    const settingsDrawer = get('dashboard-settings'), settingsSummary = settingsDrawer.querySelector('summary');
    const devicesCount = get('dashboard-devices-count'), allGroups = get('dashboard-all-groups');
    const filterBar = get('filter-bar'), filterChips = get('filter-chips'), filterCount = get('filter-count'), filterClear = get('filter-clear');
    const backTop = get('back-top');
    const viewToggle = get('panel-view-toggle');
    const tagAll = get('dashboard-tags-clear'), tagMore = get('dashboard-tags-more');
    const tagMenu = tagMore.querySelector('.dashboard-tag-overflow');
    const panel = get('dashboard-panel'), app = doc.querySelector('.dashboard-app'), mobile = get('panel-mobile-dialog');
    const mobileOpen = get('panel-mobile-open'), collapseButton = get('panel-collapse');
    const phone = root.matchMedia('(max-width:44rem)'), narrow = root.matchMedia('(max-width:80rem)');
    const tablet = () => doc.documentElement?.dataset.layout === 'tablet';
    const tabletCardsForOutbounds = () => tablet() && page === 'outbounds';
    const order = M.createOrder();
    let lastInteractionAt = -Infinity, suppressScrollUntil = 0, pointerX, pointerY;
    const pressedPointers = new Set();
    const markInteraction = () => { lastInteractionAt = Date.now(); };
    const onScrollInteraction = () => { if (Date.now() >= suppressScrollUntil) lastInteractionAt = Date.now(); };
    function onPointerMove(event) {
      // Browsers can deliver move events while layout changes under a stationary mouse.
      if (!event.isTrusted || (event.screenX === pointerX && event.screenY === pointerY)) return;
      pointerX = event.screenX;
      pointerY = event.screenY;
      markInteraction();
    }
    function onPointerDown(event) {
      pressedPointers.add(event.pointerId);
      pointerX = event.screenX;
      pointerY = event.screenY;
      markInteraction();
    }
    function onPointerEnd(event) {
      if (pressedPointers.delete(event.pointerId)) markInteraction();
    }
    function onWindowBlur() {
      if (pressedPointers.size) markInteraction();
      pressedPointers.clear();
    }
    const interactionEvents = {
      pointermove: onPointerMove, pointerdown: onPointerDown, pointerup: onPointerEnd,
      pointercancel: onPointerEnd, click: markInteraction, keydown: markInteraction,
      wheel: markInteraction, contextmenu: markInteraction,
    };
    for (const [type,listener] of Object.entries(interactionEvents)) doc.addEventListener(type, listener, {capture: true, passive: true});
    root.addEventListener?.('blur', onWindowBlur);
    root.addEventListener?.('scroll', onScrollInteraction, {capture: true, passive: true});
    function visiblePopup(node) {
      return Boolean(node?.getClientRects().length && (node.checkVisibility?.({
        visibilityProperty: true, opacityProperty: true, contentVisibilityAuto: true,
      }) ?? root.getComputedStyle(node).visibility === 'visible'));
    }
    // For the anchor of an open popover. content-visibility is left out on purpose: a badge
    // button that a refresh has just put in place reads as skipped until the next paint.
    function anchorShown(node) {
      return Boolean(node?.getClientRects().length && (node.checkVisibility?.({
        visibilityProperty: true, opacityProperty: true,
      }) ?? root.getComputedStyle(node).visibility === 'visible'));
    }
    function isUIInteracting() {
      if (pressedPointers.size) return true;
      const popups = doc.querySelectorAll('dialog[open], #dashboard-tags-more[open], .banner-slot-picker[open], .agent-name-editor, [role="dialog"]:not(dialog), [role="alertdialog"], [role="menu"], [role="tooltip"], :is(select:open, [popover]:popover-open)');
      for (const popup of popups) if (visiblePopup(popup)) return true;
      return false;
    }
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
    let closed=false;
    let page = 'devices', controlsKey = '', tagLayoutKey = '', tagFrame = 0, lastSummary, lastAgents = new Map(), hasFilterChips = false;
    let filterChipsKey = '';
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
    const networkCurrent=networkButton?.querySelector('.row-current')||null;
    let network, outbounds, mobileOutbounds, pageSequence=0, pendingList=false;
    const mobileOutboundsHost=get('m-outbounds-page');
    const settingsHomeHost=get('m-settings-home');
    const createNetwork=()=>root.NetworkStatus?.create({
      host:get('network-placeholder'), nav:networkMachines, read,
      select:id=>{setMainDrawer('network',true);navigate('network/'+encodeURIComponent(id),{closeMobile:true,replace:(tablet()||phone.matches)&&page.startsWith('network/')});onchange();},
    });
    const networkPage=()=>page==='network'||page.startsWith('network/');
    function setNetworkExpanded(expanded){
      networkButton.setAttribute('aria-expanded',String(expanded));
      if(networkMachines)networkMachines.hidden=!expanded;
      scopes.network.node.hidden=!expanded;
    }
    const outboundsButton=get('dashboard-outbounds'), outboundsMachines=get('dashboard-outbounds-machines'), outboundsHost=get('outbound-canvas-page');
    const outboundsCurrent=outboundsButton?.querySelector('.row-current')||null;
    const createOutbounds=()=>outboundsHost&&root.OutboundCanvas?.create({
      host:outboundsHost, nav:outboundsMachines, read, csrf, unauthorized, serverNow, onSwitched,
      select:id=>{setMainDrawer('outbounds',true);navigate('outbounds/'+encodeURIComponent(id),{closeMobile:true});onchange();},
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

    function scrollActiveMachine(list){
      if(!list||list.hidden) return;
      const run=()=>{ if(!list.hidden) list.querySelector('[aria-current="page"]')?.scrollIntoView?.({block:'nearest'}); };
      if(typeof root.requestAnimationFrame==='function') root.requestAnimationFrame(run);
      else run();
    }
    let pendingMachineScroll=null;
    function scrollPendingMachine(){
      const list=pendingMachineScroll;
      if(!list||list.hidden||!list.querySelector('[aria-current="page"]')) return;
      pendingMachineScroll=null;
      scrollActiveMachine(list);
    }
    function isMainOpen(key){
      if(key==='devices') return devicesDrawer.open;
      if(key==='settings') return settingsDrawer.open;
      if(key==='network') return networkButton.getAttribute('aria-expanded')==='true';
      if(key==='outbounds') return outboundsButton?.getAttribute('aria-expanded')==='true';
      return false;
    }
    function syncClosedPref(){
      p.panelSectionsClosed=[
        ...['devices','settings'].filter(k=>p.panelOpenMain!==k),
        ...['groups','countries','statuses'].filter(k=>p.panelOpenSub!==k),
      ];
    }
    function setMainDrawer(key,open,{save=true,scroll=true}={}){
      const activeKey=open?key:'';
      devicesDrawer.open=activeKey==='devices';
      setNetworkExpanded(activeKey==='network');
      setOutboundsExpanded(activeKey==='outbounds');
      settingsDrawer.open=activeKey==='settings';
      p.panelOpenMain=activeKey;
      syncClosedPref();
      if(save) preferences.save();
      if(open&&scroll){
        const head=activeKey==='devices'?devicesSummary:activeKey==='settings'?settingsSummary:activeKey==='network'?networkButton:activeKey==='outbounds'?outboundsButton:null;
        head?.scrollIntoView?.({block:'nearest'});
        if(activeKey==='network') scrollActiveMachine(networkMachines);
        if(activeKey==='outbounds') scrollActiveMachine(outboundsMachines);
      }
    }
    function setSubDrawer(key,open,{save=true,scroll=true}={}){
      const activeKey=open?key:'';
      for(const k of ['groups','countries','statuses']) drawer(k).open=activeKey===k;
      p.panelOpenSub=activeKey;
      syncClosedPref();
      if(save) preferences.save();
      if(open&&scroll) drawer(key)?.querySelector('summary')?.scrollIntoView?.({block:'nearest'});
    }
    function paintCurrentMachine(){
      const netId=page.startsWith('network/')?decodeURIComponent(page.slice(8)):'';
      const obId=outboundsDetailPage()?decodeURIComponent(page.slice(10)):'';
      const labelFor=id=>id?(lastAgents.get(id)?.name||lastAgents.get(id)?.state?.hostname||id):'';
      if(networkCurrent) text(networkCurrent,labelFor(netId));
      if(outboundsCurrent) text(outboundsCurrent,labelFor(obId));
    }
    function updateBackTop(){
      if(!backTop) return;
      const blocked=outboundsDetailPage()||Boolean(doc.querySelector('dialog[open]'));
      const show=!blocked&&(root.scrollY||0)>(root.innerHeight||0)*0.9;
      backTop.classList.toggle('show',show);
    }
    backTop?.addEventListener('click',()=>{
      const reduce=root.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches;
      root.scrollTo?.({top:0,behavior:reduce?'auto':'smooth'});
    });
    root.addEventListener?.('scroll',updateBackTop,{passive:true});
    root.addEventListener?.('resize',updateBackTop,{passive:true});
    let dialogFrame=0;
    function onDialogToggle(event){
      // Native Escape can run a microtask before it removes the open attribute.
      if(event.target.tagName==='DIALOG'&&!dialogFrame){
        dialogFrame=root.requestAnimationFrame(()=>{dialogFrame=0;updateBackTop();});
      }
    }
    doc.addEventListener('beforetoggle',onDialogToggle,true);

    function paintDevicesActive(){
      pressed(devicesSummary, page==='devices' && !M.active(p));
    }

    function loadList(){
      if(page!=='devices'||effectiveView()!=='list'||root.PanelAssets?.ready('list')||pendingList||!root.PanelAssets) return;
      pendingList=true;
      const sequence=pageSequence;
      root.PanelAssets.run('list',onchange,{valid:()=>!closed&&sequence===pageSequence&&effectiveView()==='list'});
    }

    function paintPage(){
      const sequence=++pageSequence;
      doc.querySelectorAll('[data-asset-status]').forEach(node=>node.remove());
      const current=()=>!closed&&sequence===pageSequence;
      pendingList=false;
      const load=(group,ready)=>root.PanelAssets ? root.PanelAssets.run(group,ready,{valid:current}) : ready();
      const devices = page==='devices';
      get('dashboard-toolbar').hidden = !devices;
      if(filterBar) filterBar.hidden = !devices || !hasFilterChips;
      const networkHost=get('network-placeholder'), settingsHost=get('dashboard-settings-content');
      networkHost.hidden=true;
      if(outboundsHost) outboundsHost.hidden=true;
      if(mobileOutboundsHost) mobileOutboundsHost.hidden=true;
      if(settingsHomeHost) settingsHomeHost.hidden=!(page==='settings'&&phone.matches);
      settingsHost.hidden=true;
      if(!networkPage()) network?.show(null);
      if(!outboundsPage()||phone.matches||tabletCardsForOutbounds()) outbounds?.show(null);
      if(!outboundsPage()||(!phone.matches&&!tabletCardsForOutbounds())) mobileOutbounds?.show(null);
      paintDevicesActive();
      pressed(networkButton,page==='network');
      if(outboundsButton) pressed(outboundsButton,page==='outbounds');
      paintCurrentMachine();
      for(const item of doc.querySelectorAll('[data-settings]')){
        const active = item.dataset.settings===page;
        get(item.dataset.settings).hidden = !active;
        if(active) item.setAttribute('aria-current','page');
        else item.removeAttribute('aria-current');
      }
      if(networkPage()) load('network',()=>{
        network ||= createNetwork();
        networkHost.hidden=false;
        network?.show(page.slice(8));
        onchange();
      });
      if(outboundsPage()) {
        if((phone.matches || tabletCardsForOutbounds()) && typeof createMobileOutbounds==='function'){
          load('mobile-outbounds',()=>{
            mobileOutbounds ||= createMobileOutbounds();
            if(mobileOutboundsHost) mobileOutboundsHost.hidden=false;
            mobileOutbounds?.show(outboundsDetailPage()?decodeURIComponent(page.slice(10)):'');
            onchange();
          });
        }else{
          load('outbounds',()=>{
            outbounds ||= createOutbounds();
            if(outboundsHost) outboundsHost.hidden=false;
            outbounds?.show(outboundsDetailPage()?decodeURIComponent(page.slice(10)):'');
            onchange();
          });
        }
      }
      if(settings.includes(page)){
        if(!isMainOpen('settings')) setMainDrawer('settings',true,{save:false,scroll:false});
        load('settings',()=>{
          settingsHost.hidden=false;
          doc.dispatchEvent(new CustomEvent('dashboard:settings',{detail:page}));
          if(settingsAction){const action=settingsAction;settingsAction=null;action();}
        });
      }
      pendingMachineScroll=networkPage()&&isMainOpen('network')?networkMachines:
        outboundsPage()&&isMainOpen('outbounds')?outboundsMachines:null;
      scrollPendingMachine();
      doc.dispatchEvent(new CustomEvent('dashboard:page',{detail:page}));
      updateBackTop();
      if(devices){scheduleTags();loadList();}
    }

    let settingsAction=null;
    function navigate(next,{history=true,replace=false,closeMobile=false}={}){
      if(closeMobile) mobileShell.close();
      if(next===page) return;
      const prevPage = page;
      page = next;
      if(next!=='targets') settingsAction=null;
      if(history){
        const url=next==='devices'?root.location.pathname+root.location.search:'#'+next;
        const curState=root.history.state&&typeof root.history.state==='object'?root.history.state:null;
        const panelPrev=replace&&!curState?.mobileDetails?(curState?.panelPrev??null):prevPage;
        const nextState={panelPage:next,panelPrev};
        if(phone.matches&&curState?.phoneScroll)nextState.phoneScroll=curState.phoneScroll;
        if(replace) root.history.replaceState(nextState,'',url);
        else root.history.pushState(nextState,'',url);
      }
      paintPage();
      root.scrollTo(0,0);
    }

    function navigateBack(parentPage){
      if(root.history?.state?.panelPrev===parentPage){
        root.history.back();
        return;
      }
      if(parentPage==='network') setMainDrawer('network',true);
      else if(parentPage==='outbounds') setMainDrawer('outbounds',true);
      else if(parentPage==='settings') setMainDrawer('settings',true);
      navigate(parentPage,{replace:true,closeMobile:true});
      onchange();
    }

    function fromHash(){
      const hash = root.location.hash.slice(1);
      const validSettingsHome = hash==='settings'&&phone.matches;
      const deviceHash = /^device\/[a-zA-Z0-9_-]+$/.test(hash);
      if(deviceHash&&!tablet()&&!phone.matches)root.history.replaceState({panelPage:'devices'},'',root.location.pathname+root.location.search);
      const next = (deviceHash&&(tablet()||phone.matches))||validSettingsHome||settings.includes(hash)||/^network(?:\/[a-zA-Z0-9_-]+)?$/.test(hash)||/^outbounds(?:\/[a-zA-Z0-9_-]+)?$/.test(hash)?hash:'devices';
      const curState = root.history?.state && typeof root.history.state === 'object' ? root.history.state : null;
      if(root.history?.replaceState && !curState?.panelPage){
        const detailsOpen = Boolean(doc.getElementById('device-details')?.open);
        const panelPrev = detailsOpen ? null : (next!==page ? page : null);
        root.history.replaceState({...(curState||{}),panelPage:next,panelPrev},'',root.location.href);
      }
      if(next==='network'||next.startsWith('network/')) setMainDrawer('network',true,{save:true,scroll:true});
      else if(next==='outbounds'||next.startsWith('outbounds/')) setMainDrawer('outbounds',true,{save:true,scroll:true});
      else if(settings.includes(next)) setMainDrawer('settings',true,{save:true,scroll:true});
      else if(page!=='devices') setMainDrawer('devices',true,{save:true,scroll:false});
      navigate(next,{history:false});
      onchange();
    }
    root.addEventListener('popstate',fromHash);
    root.addEventListener('hashchange',fromHash);
    const layoutChange=()=>{
      if(page.startsWith('device/')&&!tablet()&&!phone.matches) fromHash();
      else {paintPage();onchange();}
    };
    root.addEventListener('404-probe:layoutchange',layoutChange);

    function change(){ preferences.save(); onchange(); }
    function showDirection(){
      const descending = p.sortDir==='desc';
      const hint = M.sortDirectionHint(p.sort, p.sortDir);
      text(direction,descending?'↓':'↑');
      direction.title = hint;
      direction.setAttribute('aria-label', hint);
    }
    for(const [key,label] of Object.entries(M.SORTS)){
      if(key==='name') continue;
      const option = element('option');
      option.value = key;
      option.textContent = '排序：'+label;
      sort.append(option);
    }
    direction.addEventListener('click',()=>{p.sortDir=p.sortDir==='desc'?'asc':'desc';order.reset();showDirection();change();});
    showDirection();
    search.value = p.search;
    sort.value = p.sort;
    function sortBy(key){
      if(!Object.hasOwn(M.SORTS,key)) return;
      p.sortDir = p.sort===key ? (p.sortDir==='desc'?'asc':'desc') : M.defaultSortDir(key);
      p.sort = sort.value = key;
      order.reset();
      showDirection();
      change();
    }
    sort.addEventListener('change',()=>{p.sort=sort.value;p.sortDir=M.defaultSortDir(p.sort);order.reset();showDirection();change();});
    search.addEventListener('input',()=>{p.search=search.value;if(page!=='devices')openDevicesPage();change();});
    const VIEW_ORDER=['cards','compact','list'],VIEW_NAMES={cards:'卡片',compact:'简洁',list:'列表'};
    const views = [...doc.querySelectorAll('[data-view]')];
    const effectiveView = () => {
      if(phone.matches){
        if(p.viewMode==='list'||!p.viewModeSet) return 'compact';
      }
      return p.viewMode;
    };
    let lastView;
    function paintView(){
      const activeView = effectiveView();
      if(lastView!==activeView){order.reset();lastView=activeView;}
      for(const button of views) pressed(button,button.dataset.view===activeView);
      if(viewToggle){
        const idx = VIEW_ORDER.indexOf(p.viewMode);
        const next = VIEW_ORDER[(idx<0?0:idx+1)%VIEW_ORDER.length];
        const tip = '切换到' + VIEW_NAMES[next];
        viewToggle.title = tip;
        viewToggle.setAttribute('aria-label', tip);
        viewToggle.dataset.currentView = p.viewMode;
      }
    }
    function setView(next){
      if(!VIEW_ORDER.includes(next)) return;
      if(p.viewMode!==next){
        pendingList=false;
        doc.querySelector('[data-asset-status="list"]')?.remove();
      }
      p.viewMode=next;
      p.viewModeSet=true;
      paintView();
      loadList();
      change();
    }
    for(const button of views) button.addEventListener('click',()=>setView(button.dataset.view));
    viewToggle?.addEventListener('click',()=>{
      const idx = VIEW_ORDER.indexOf(p.viewMode);
      setView(VIEW_ORDER[(idx<0?0:idx+1)%VIEW_ORDER.length]);
    });
    paintView();

    function clearUpper(){
      p.groups=[];p.countries=[];p.statuses=[];p.youtubeRegions=[];
    }
    function clearQuick(){
      p.quick=[];
    }
    function openDevicesPage(){
      if(!isMainOpen('devices')) setMainDrawer('devices',true);
      navigate('devices');
    }
    function clear(){
      clearUpper();clearQuick();p.tags=[];
      p.search = search.value = '';
      order.reset();
      navigate('devices');
      change();
    }
    filterClear?.addEventListener('click',clear);
    function selectGroup(id){
      const on=page==='devices'&&p.groups.includes(id);
      clearQuick();
      p.groups=on?[]:[id];
      openDevicesPage();
      change();
      root.scrollTo?.(0,0);
    }
    allGroups.addEventListener('click',()=>selectGroup(M.ALL_GROUPS));
    function toggle(key,id,checked){
      const isUpper=key==='countries'||key==='statuses'||key==='youtubeRegions';
      if(isUpper) clearQuick();
      p[key]=p[key].filter(item=>item!==id);
      if(checked) p[key].push(id);
      if(isUpper) openDevicesPage();
      else navigate('devices');
      change();
      if(isUpper) root.scrollTo?.(0,0);
    }
    tagAll.addEventListener('click',()=>{p.tags=[];change();});
    const youtube = get('dashboard-youtube-free');
    youtube.addEventListener('change',()=>toggle('youtubeRegions',M.AD_FREE,youtube.checked));
    function apply(key){
      if(!lastSummary?.[key]) return;
      const on=page==='devices'&&p.quick.includes(key);
      clearUpper();
      p.quick=on?[]:[key];
      openDevicesPage();
      change();
      root.scrollTo?.(0,0);
    }

    devicesSummary.addEventListener('click',event=>{
      event.preventDefault();
      if(phone.matches){
        if(page==='devices'&&!M.active(p)&&isMainOpen('devices')){
          setMainDrawer('devices',false);
          return;
        }
        setMainDrawer('devices',true);
        clear();
        mobileShell.close();
        return;
      }
      if(app.classList.contains('panel-collapsed')){
        setCollapsed(false);
        setMainDrawer('devices',true);
        clear();
        return;
      }
      if(page!=='devices'||M.active(p)){
        setMainDrawer('devices',true);
        clear();
        return;
      }
      setMainDrawer('devices',!isMainOpen('devices'));
    });
    settingsSummary.addEventListener('click',event=>{
      event.preventDefault();
      if(app.classList.contains('panel-collapsed')){
        setCollapsed(false);
        setMainDrawer('settings',true);
        return;
      }
      setMainDrawer('settings',!isMainOpen('settings'));
    });
    for(const key of ['groups','countries','statuses']){
      const host = drawer(key);
      host.querySelector('summary').addEventListener('click',event=>{
        event.preventDefault();
        setSubDrawer(key,!host.open);
      });
    }

    networkButton.addEventListener('click',()=>{
      const expanded=isMainOpen('network');
      if(app.classList.contains('panel-collapsed'))setCollapsed(false);
      setMainDrawer('network',page!=='network'||!expanded);
      navigate('network');onchange();
    });
    outboundsButton?.addEventListener('click',()=>{
      const expanded=isMainOpen('outbounds');
      if(app.classList.contains('panel-collapsed'))setCollapsed(false);
      setMainDrawer('outbounds',page!=='outbounds'||!expanded);
      navigate('outbounds',{closeMobile:true});onchange();
    });
    for(const button of doc.querySelectorAll('[data-settings]')) button.addEventListener('click',()=>{
      setMainDrawer('settings',true);
      navigate(button.dataset.settings,{closeMobile:true});onchange();
    });
    get('panel-backup-failure').addEventListener('click',event=>{
      if(event.ctrlKey||event.metaKey||event.shiftKey||event.altKey) return;
      event.preventDefault();setMainDrawer('settings',true);navigate('backup',{closeMobile:true});onchange();
    });
    get('panel-ha-alert')?.addEventListener('click',event=>{
      if(event.ctrlKey||event.metaKey||event.shiftKey||event.altKey) return;
      event.preventDefault();setMainDrawer('settings',true);navigate('ha',{closeMobile:true});onchange();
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
    function breakpoint(){
      manualExpanded=false;layout();paintView();
      if(effectiveView()!=='list')pendingList=false;
      loadList();
      if(!phone.matches&&page==='settings') navigate('devices',{history:false});
      else if(!phone.matches&&!tablet()&&page.startsWith('device/'))fromHash();
      else if(phone.matches&&page==='devices'&&root.location.hash==='#settings') navigate('settings',{history:false});
      else if(outboundsPage()||networkPage()||page==='settings') paintPage();
      onchange();
    }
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
    const initialDevice=/^device\/[a-zA-Z0-9_-]+$/.test(initialPage);
    if(initialDevice&&!tablet()&&!phone.matches)root.history.replaceState({panelPage:'devices'},'',root.location.pathname+root.location.search);
    setSubDrawer(p.panelOpenSub,Boolean(p.panelOpenSub),{save:false,scroll:false});
    if((initialDevice&&(tablet()||phone.matches))||(initialPage==='settings'&&phone.matches)||settings.includes(initialPage)||/^network(?:\/[a-zA-Z0-9_-]+)?$/.test(initialPage)||/^outbounds(?:\/[a-zA-Z0-9_-]+)?$/.test(initialPage)){
      page=initialPage;
      if(initialPage==='network'||initialPage.startsWith('network/')) setMainDrawer('network',true,{save:false,scroll:false});
      else if(initialPage==='outbounds'||initialPage.startsWith('outbounds/')) setMainDrawer('outbounds',true,{save:false,scroll:false});
      else if(settings.includes(initialPage)) setMainDrawer('settings',true,{save:false,scroll:false});
    }else{
      setMainDrawer(p.panelOpenMain,Boolean(p.panelOpenMain),{save:false,scroll:false});
    }
    const initState = root.history?.state && typeof root.history.state === 'object' ? root.history.state : null;
    if(root.history?.replaceState && !initState?.panelPage){
      root.history.replaceState({...(initState||{}),panelPage:page,panelPrev:null},'',root.location.href);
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

    function setSummary(key,labelText){
      const s=drawer(key)?.querySelector('summary');
      if(!s) return;
      s.dataset.active=String(Boolean(labelText));
      let node=s.querySelector('.panel-summary');
      if(!labelText){
        if(node) node.remove();
        return;
      }
      if(!node){
        node=element('span','panel-summary');
        s.append(node);
      }
      text(node,labelText);
    }
    const formatMany=items=>items.length>1?items[0]+' 等 '+items.length+' 项':items[0]||'';
    function paintSubSummaries(groupNames){
      const gId=p.groups[0];
      setSummary('groups',gId===M.ALL_GROUPS?'全部分组':gId?(groupNames.get(gId)||'未分组'):'');
      const countryLabels=[...p.countries.map(country),...(p.youtubeRegions.includes(M.AD_FREE)?['YouTube 无广告地区']:[])];
      setSummary('countries',formatMany(countryLabels));
      setSummary('statuses',formatMany(p.statuses.map(id=>M.STATUS[id]||id)));
    }
    function paintFilterBar(model,groupNames,tagNames){
      if(!filterBar||!filterChips||!filterCount) return;
      const chips=[];
      if(p.quick.length){
        const id=p.quick[0];
        chips.push(['quick:'+id,M.QUICK[id]||id,()=>{p.quick=[];change();}]);
      }
      if(p.groups.length&&p.groups[0]!==M.ALL_GROUPS){
        const id=p.groups[0];
        chips.push(['group:'+id,'分组：'+(groupNames.get(id)||'未分组'),()=>{p.groups=[];change();}]);
      }
      for(const id of p.countries){
        chips.push(['country:'+id,country(id),()=>{p.countries=p.countries.filter(x=>x!==id);change();}]);
      }
      if(p.youtubeRegions.includes(M.AD_FREE)){
        chips.push(['youtube','YouTube 无广告地区',()=>{p.youtubeRegions=[];change();}]);
      }
      for(const id of p.statuses){
        chips.push(['status:'+id,M.STATUS[id]||id,()=>{p.statuses=p.statuses.filter(x=>x!==id);change();}]);
      }
      for(const id of p.tags){
        chips.push(['tag:'+id,'标签：'+(tagNames.get(id)||id),()=>{p.tags=p.tags.filter(x=>x!==id);change();}]);
      }
      if(p.search.trim()){
        chips.push(['search','搜索：'+p.search.trim(),()=>{p.search=search.value='';change();}]);
      }
      hasFilterChips=chips.length>0;
      const hide=page!=='devices'||!hasFilterChips;
      text(filterCount,model.list.length+' / '+lastSummary.registered+' 台');
      const key=JSON.stringify(chips.map(([id,label])=>[id,label]));
      if(key===filterChipsKey){filterBar.hidden=hide;return;}
      filterChipsKey=key;
      const active=doc.activeElement;
      const focusedIndex=[...filterChips.children].indexOf(active);
      const buttons=chips.map(([id,label,off])=>{
        const btn=element('button','filter-chip');
        btn.type='button';
        btn.dataset.filterId=id;
        btn.setAttribute('aria-label','取消筛选 '+label);
        btn.append(label);
        const icon=element('i');
        icon.setAttribute('aria-hidden','true');
        icon.textContent='×';
        btn.append(icon);
        btn.addEventListener('click',off);
        return btn;
      });
      filterChips.replaceChildren(...buttons);
      filterBar.hidden=hide;
      if(page==='devices'&&focusedIndex>=0){
        const next=buttons.find(button=>button.dataset.filterId===active.dataset.filterId)
          ||buttons[Math.min(focusedIndex,buttons.length-1)];
        if(next) next.focus();
        else {
          const deviceArea=get('agent-list')?.hidden===false?get('agent-list'):get('agent-compact')?.hidden===false?get('agent-compact'):get('agents');
          deviceArea.tabIndex=-1;
          deviceArea.focus();
        }
      }
    }

    function update(agents,catalog,server,ready,tabletView=null){
      if(ready) preferences.validate(catalog);
      lastAgents=agents;
      const model=M.select(agents,catalog,p,server,displayNow());
      for(const scope of Object.values(scopes)) paintScope(scope,catalog,ready);
      const networkScope=tabletView?.network||(phone.matches
        ?{sections:model.sections,segmented:model.segmented,single:M.active(p),totalCount:model.summary.registered}
        :M.drawerScope(agents,catalog,scopes.network.value));
      network?.updateAgents(agents,networkScope);
      outbounds?.updateAgents(agents,M.drawerScope(agents,catalog,scopes.outbounds.value));
      scrollPendingMachine();
      paintCurrentMachine();
      lastSummary=model.summary;
      root.Card?.hideInactiveDiskTooltip?.(visiblePopup);
      root.StatusRow?.hideInactivePopup?.(anchorShown);
      order.apply(model,catalog,p,{now:Date.now(),lastInteractionAt,busy:isUIInteracting});
      mobileOutbounds?.update(agents,tabletView?.outbounds.items||model.sections.flatMap(s=>s.items),tabletView?.outbounds.cardSections);
      if(ready&&p.quick.length&&!lastSummary[p.quick[0]]){
        p.quick=[];
        preferences.save();
        return update(agents,catalog,server,ready);
      }
      const nextControls=JSON.stringify([ready,page,p,catalog.revision,model.list.length,model.youtubeFreeCount,
        catalog.tags.map(t=>[t.id,t.name,t.color||'']),
        [...agents.values()].map(a=>[a.agent_id,a.revoked,a.group_id,a.tag_ids,a.country_code,M.lifecycle(a)])]);
      if(nextControls===controlsKey) return model;
      controlsKey=nextControls;
      const totals={groups:new Map(),tags:new Map(),countries:new Map(),statuses:new Map()};
      const groupNames=new Map(catalog.groups.map(group=>[group.id,group.name]));
      groupNames.set(M.UNGROUPED,'未分组');
      const tagNames=new Map(catalog.tags.map(tag=>[tag.id,tag.name]));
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
      paintSubSummaries(groupNames);
      paintFilterBar(model,groupNames,tagNames);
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

    let versionReadAt=0,versionBusy=false,backupAvailable=false,serverVersion='';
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
      preferences, page:()=>page, effectiveView, isPhone:()=>phone.matches,
      suppressScroll(ms=100){suppressScrollUntil=Math.max(suppressScrollUntil,Date.now()+ms);},
      resetOrder(){order.reset();},
      update,apply,clear,sortBy,setView,updateVersion,refreshVersion,backupAvailable:()=>backupAvailable,version:()=>serverVersion,
      countryName:country,
      tabletOrder(model,catalog,prefs,tabletOrder){
        tabletOrder.apply(model,catalog,prefs,{lastInteractionAt,busy:()=>pressedPointers.size||Boolean(doc.querySelector('dialog[open]:not(.tablet-embedded), .tablet-popover[open]'))});
      },
      openDevices(opts){navigate('devices',{closeMobile:true,replace:Boolean(opts?.replace)});onchange();},
      openTabletDevice(id,opts){if(!tablet()&&!phone.matches)return; navigate('device/'+encodeURIComponent(id),{replace:Boolean(opts?.replace)});onchange();},
      openSettingsHome(){navigate('settings',{closeMobile:true});onchange();},
      navigateBack,
      setSearch(value){p.search=search.value=value;change();},
      selectGroup(id){
        clearQuick();
        p.groups=[id];
        change();
      },
      clearGroup(){p.groups=[];change();},
      toggleTag(id){
        p.tags=p.tags.includes(id)?p.tags.filter(x=>x!==id):[...p.tags,id];
        change();
      },
      toggleCountry(code){
        clearQuick();
        p.countries=p.countries.includes(code)?p.countries.filter(x=>x!==code):[...p.countries,code];
        change();
      },
      toggleYoutubeAdFree(){
        clearQuick();
        p.youtubeRegions=p.youtubeRegions.includes(M.AD_FREE)?[]:[M.AD_FREE];
        change();
      },
      toggleStatus(status){
        if(!Object.hasOwn(M.STATUS,status)) return;
        clearQuick();
        p.statuses=p.statuses.includes(status)?[]:[status];
        change();
      },
      toggleStatusFilter(status){
        if(!Object.hasOwn(M.STATUS,status)) return;
        clearQuick();
        p.statuses=p.statuses.includes(status)?p.statuses.filter(x=>x!==status):[...p.statuses,status];
        change();
      },
      toggleOffline(){
        clearQuick();
        p.statuses=p.statuses.includes('offline')?[]:['offline'];
        change();
      },
      togglePaused(){
        clearQuick();
        p.statuses=p.statuses.includes('paused')?[]:['paused'];
        change();
      },
      clearQuickAndStatus(){
        p.quick=[];p.statuses=[];
        change();
      },
      clearFilters(){
        clearUpper();clearQuick();p.tags=[];
        p.search=search.value='';
        p.sort=sort.value='name';
        p.sortDir=M.defaultSortDir('name');
        order.reset();
        showDirection();
        change();
      },
      refreshMobileOutbounds(id){mobileOutbounds?.refresh(id);},
      mobileOutboundsCount(){return mobileOutbounds?.count() ?? null;},
      openNetwork(id,opts){setMainDrawer('network',true);navigate(id?'network/'+encodeURIComponent(id):'network',{closeMobile:true,replace:Boolean(opts?.replace)});onchange();},
      openOutbounds(id,opts){setMainDrawer('outbounds',true);navigate(id?'outbounds/'+encodeURIComponent(id):'outbounds',{closeMobile:true,replace:Boolean(opts?.replace)});onchange();},
      openSettings(section,after){
        if(!settings.includes(section))return;
        settingsAction=after||null;
        setMainDrawer('settings',true);
        if(page===section&&after&&!get('dashboard-settings-content').hidden){settingsAction=null;after();}
        navigate(section,{closeMobile:true});onchange();
      },
      setSlot(slot){p.latencySlot=slot;change();},
      collapse(id){p.collapsed=p.collapsed.includes(id)?p.collapsed.filter(value=>value!==id):[...p.collapsed,id];change();},
      close(){
        closed=true;
        for (const [type,listener] of Object.entries(interactionEvents)) doc.removeEventListener(type, listener, true);
        root.removeEventListener?.('blur', onWindowBlur);
        root.removeEventListener?.('scroll', onScrollInteraction, {capture: true});
        network?.close();
        outbounds?.close();
        mobileOutbounds?.close();
        tagResize.disconnect();
        doc.removeEventListener('beforetoggle',onDialogToggle,true);
        if(dialogFrame) root.cancelAnimationFrame(dialogFrame);
        root.removeEventListener?.('scroll',updateBackTop);
        root.removeEventListener?.('resize',updateBackTop);
        root.removeEventListener?.('404-probe:layoutchange',layoutChange);
        if(tagFrame) root.cancelAnimationFrame(tagFrame);
        phone.removeEventListener('change',breakpoint);
        narrow.removeEventListener('change',breakpoint);
        mobileShell.close();
      },
      snapshot:()=>({state:{...p},lastInteractionAt,lastResortAt:order.lastResortAt()})
    };
  }
  const RECONNECT_COOLDOWN_MS = 60 * 1000;
  // A stream that is back within this time is never mentioned.
  const STREAM_GRACE_MS = 3000;
  function formatDataTime(ms) {
    if (!Number.isFinite(ms) || ms <= 0) return '';
    const d = new Date(ms);
    const pad = n => String(n).padStart(2, '0');
    return `${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }
  function createPanelStatus({doc = root.document, fetcher = (...args) => root.fetch(...args), onReconnect = () => {}, now = () => Date.now(),
      schedule = (fn, ms) => root.setTimeout(fn, ms), cancel = timer => root.clearTimeout(timer)} = {}) {
    const streamEl = doc?.getElementById('stream') || null;
    const servedByEl = doc?.getElementById('served-by') || null;
    const staleBarEl = doc?.getElementById('stale-bar') || null;
    const staleTextEl = doc?.getElementById('stale-bar-text') || null;
    let state = {enabled: false, node: '', label: '', upstream: 'ok', data_at: 0, writable: true};
    let streamState = 'connecting', streamNode = '', mismatchCount = 0, lastReconnectAt = -Infinity, closed = false;
    let receivedPanelEvent = false;
    // The line stays empty while all is well: connection tracks the stream, readFailed the last read.
    let connection = 'connecting', readFailed = false, overdue = false, graceTimer = 0;
    function wait() {
      if (overdue || graceTimer) return;
      graceTimer = schedule(() => { graceTimer = 0; overdue = true; render(); }, STREAM_GRACE_MS);
    }
    function stopWaiting() {
      if (graceTimer) cancel(graceTimer);
      graceTimer = 0;
      overdue = false;
    }
    function render() {
      const enabled = state.enabled === true;
      const lost = enabled && state.upstream === 'lost';
      // Reads fail too while the stream is down; the delayed reconnect notice covers that.
      const failed = !lost && readFailed && connection !== 'reconnecting';
      if (servedByEl) {
        const displayLabel = state.label || state.node;
        if (enabled && displayLabel) {
          const b = doc.createElement('b');
          b.textContent = displayLabel;
          servedByEl.replaceChildren(doc.createTextNode('· 由 '), b, doc.createTextNode(' 提供'));
        } else {
          servedByEl.replaceChildren();
        }
        servedByEl.hidden = !(enabled && displayLabel && (lost || failed));
      }
      if (staleBarEl) {
        staleBarEl.hidden = !lost;
        if (lost && staleTextEl) {
          const at = formatDataTime(state.data_at);
          staleTextEl.textContent = at ? `显示的是 ${at} 的数据，暂时不能修改` : '暂时不能修改';
        }
      }
      if (streamEl) {
        let text = '';
        if (lost) text = '当班机失联';
        else if (failed) text = '部分资料读取失败';
        else if (connection !== 'live' && overdue) text = connection === 'reconnecting' ? '连接断开，正在重连' : '正在连接';
        if (streamEl.textContent !== text) streamEl.textContent = text;
        streamEl.hidden = !text;
        streamEl.classList.toggle('lost', lost);
        streamEl.classList.toggle('live', !lost && !failed && connection === 'live');
      }
    }
    function applyState(raw, {fromStream = false} = {}) {
      if (!raw || typeof raw !== 'object') return;
      if (raw.enabled !== true) {
        state = {enabled: false, node: '', label: '', upstream: 'ok', data_at: 0, writable: true};
        if (fromStream) { streamNode = ''; mismatchCount = 0; }
        render();
        return;
      }
      const nextNode = typeof raw.node === 'string' ? raw.node.trim() : '';
      const nextLabel = typeof raw.label === 'string' ? raw.label.trim() : '';
      state = {
        enabled: true,
        node: nextNode,
        label: nextLabel,
        upstream: raw.upstream === 'lost' ? 'lost' : 'ok',
        data_at: Number.isFinite(raw.data_at) ? raw.data_at : 0,
        writable: raw.writable !== false,
      };
      if (fromStream && nextNode) { streamNode = nextNode; mismatchCount = 0; }
      render();
    }
    async function load() {
      if (closed) return state;
      try {
        const res = await fetcher('/api/v1/web/panel', {cache: 'no-store'});
        if (closed || receivedPanelEvent) return state;
        if (res.status === 404) { applyState({enabled: false}); return state; }
        if (!res.ok) return state;
        const data = await res.json();
        if (!closed && !receivedPanelEvent) applyState(data);
      } catch {}
      return state;
    }
    function onPanelEvent(data) {
      if (closed || !data || typeof data.enabled !== 'boolean') return;
      receivedPanelEvent = true;
      applyState(data, {fromStream: true});
    }
    function setStreamState(next) {
      streamState = next;
      if (next === 'error') readFailed = true;
      else {
        connection = next;
        readFailed = false;
        if (next === 'live') stopWaiting(); else wait();
      }
      render();
    }
    function observeResponse(response) {
      if (closed || !response?.headers?.get) return false;
      const headerNode = (response.headers.get('X-404-Probe-Node') || '').trim();
      if (!headerNode || !streamNode) return false;
      if (headerNode === streamNode) { mismatchCount = 0; return false; }
      mismatchCount += 1;
      if (mismatchCount < 2) return false;
      const t = now();
      if (t - lastReconnectAt < RECONNECT_COOLDOWN_MS) return false;
      lastReconnectAt = t;
      mismatchCount = 0;
      onReconnect();
      return true;
    }
    wait();
    return {load, onPanelEvent, setStreamState, observeResponse, close() { closed = true; stopWaiting(); }, snapshot: () => ({...state, streamNode, mismatchCount, streamState})};
  }
  const PanelStatus = {create: createPanelStatus, formatDataTime, RECONNECT_COOLDOWN_MS};
    function renderHAAlert(panelAlert,view) {
      if (!panelAlert) return;
      if (!view || view.enabled !== true) {
        panelAlert.hidden = true;
        panelAlert.textContent = '';
        panelAlert.removeAttribute('data-tone');
        return;
      }
      if (view.alert === 'standby_lost') {
        panelAlert.textContent = '备机失联';
        panelAlert.removeAttribute('data-tone');
        panelAlert.hidden = false;
      } else if (view.alert === 'on_standby') {
        panelAlert.textContent = '正在备机上运行';
        panelAlert.dataset.tone = 'warning';
        panelAlert.hidden = false;
      } else {
        panelAlert.hidden = true;
        panelAlert.textContent = '';
        panelAlert.removeAttribute('data-tone');
      }
    }

  function startSettingsAlerts({doc=root.document,read,backupAvailable}){
    const backup=doc.getElementById('panel-backup-failure'), ha=doc.getElementById('panel-ha-alert');
    if(!backup||!ha)return;
    const controller=new AbortController();
    let backupReading=false,haEnabled=true;
    async function refreshBackup(){
      if(backupReading||!backupAvailable()||doc.hidden)return;
      backupReading=true;
      try{
        const result=await read('/api/v1/web/settings/backup',controller.signal);
        if(!controller.signal.aborted)backup.hidden=!result.alert;
      }catch{/* The settings page reports read errors. */}
      finally{backupReading=false;}
    }
    async function refreshHA(){
      if(!haEnabled||doc.hidden)return;
      try{
        const result=await read('/api/v1/web/ha',controller.signal);
        if(!controller.signal.aborted){haEnabled=result.enabled===true;renderHAAlert(ha,result);}
      }catch(error){if(error.status===404)haEnabled=false;}
    }
    const timer=root.setInterval(()=>{void refreshBackup();void refreshHA();},60000);
    function close(){
      controller.abort();
      root.clearInterval(timer);
      doc.removeEventListener('dashboard:backup-available',refreshBackup);
      doc.removeEventListener('dashboard:settings-ready',close);
      root.removeEventListener('pagehide',close);
    }
    doc.addEventListener('dashboard:backup-available',refreshBackup);
    doc.addEventListener('dashboard:settings-ready',close);
    root.addEventListener('pagehide',close);
    void refreshBackup();
    void refreshHA();
  }
  root.DashboardView={create,renderHAAlert,startSettingsAlerts};
  root.PanelStatus=PanelStatus;
  if(typeof module==='object'&&module.exports) module.exports={create,PanelStatus};
})(globalThis);
