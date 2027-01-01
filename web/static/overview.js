(function(root){
  'use strict';
  const M=root.DashboardModel||(typeof require==='function'?require('./dashboard-model.js'):null);
  const C=root.CardMetrics||(typeof require==='function'?require('./card-metrics.js'):null);
  const COLLAPSED_KEY='probe.panelOverview.collapsed';
  // Touch tablets remember their own choice and start with one line, so the menu keeps its room.
  const TABLET_KEY=COLLAPSED_KEY+'.tablet';
  const TABLET_QUERY='(min-width:44.01rem) and (pointer:coarse)';
  function readCollapsed(storage,tablet){
    let value=null;
    try{value=storage?storage.getItem(tablet?TABLET_KEY:COLLAPSED_KEY):null;}catch{}
    return tablet?value!=='0':value==='1';
  }
  function writeCollapsed(storage,val,tablet){try{if(storage)storage.setItem(tablet?TABLET_KEY:COLLAPSED_KEY,val?'1':'0');}catch{}}
  function create({doc=root.document,preferences,onfilter=()=>{},onexpense=()=>{},storage=null}={}){
    const get=id=>doc.getElementById('overview-'+id),p=preferences?.value||M.defaults();
    const getStorage=()=>{if(storage!==null)return storage;try{return root.localStorage;}catch{return null;}};
    const filters=['upgrade','health','renewal'];
    for(const id of filters) get(id).addEventListener('click',()=>onfilter(id));
    get('expense').addEventListener('click',event=>onexpense(event.currentTarget));
    const periods=[...get('period').querySelectorAll('button')];
    const section=doc.getElementById('panel-overview');
    const headEl=section?.querySelector?.('.overview-head')||null;
    const expandedEl=get('expanded');
    const compactEl=get('compact');
    const collapseBtn=get('collapse');
    const expandBtn=get('expand');
    const compactOnlineEl=get('compact-online');
    const compactHealthBtn=get('compact-health');
    const compactHealthNum=get('compact-health-num');
    const compactRenewalBtn=get('compact-renewal');
    const compactRenewalNum=get('compact-renewal-num');
    const tabletMedia=root.matchMedia?.(TABLET_QUERY);
    const onTablet=()=>Boolean(tabletMedia?.matches);
    let collapsed=readCollapsed(getStorage(),onTablet());
    function syncCollapse(){
      if(section?.dataset) section.dataset.collapsed=String(collapsed);
      if(headEl) headEl.hidden=collapsed;
      if(expandedEl) expandedEl.hidden=collapsed;
      if(compactEl) compactEl.hidden=!collapsed;
      collapseBtn?.setAttribute?.('aria-expanded',String(!collapsed));
      expandBtn?.setAttribute?.('aria-expanded',String(!collapsed));
    }
    function setCollapsed(next){
      collapsed=Boolean(next);
      writeCollapsed(getStorage(),collapsed,onTablet());
      syncCollapse();
    }
    collapseBtn?.addEventListener?.('click',()=>setCollapsed(true));
    expandBtn?.addEventListener?.('click',()=>setCollapsed(false));
    compactHealthBtn?.addEventListener?.('click',()=>onfilter('health'));
    compactRenewalBtn?.addEventListener?.('click',()=>onfilter('renewal'));
    syncCollapse();
    tabletMedia?.addEventListener?.('change',()=>{collapsed=readCollapsed(getStorage(),onTablet());syncCollapse();});
    let expenses=null, painted='';
    function money(){
      get('money').textContent=expenses&&expenses.included_count!==0
        ?'$'+(p.expensePeriod==='yearly'?expenses.yearly_usd+' / 年':expenses.monthly_usd+' / 月'):'—';
      for(const button of periods) button.setAttribute('aria-pressed',String(button.dataset.period===p.expensePeriod));
    }
    for(const button of periods) button.addEventListener('click',()=>{
      p.expensePeriod=button.dataset.period;
      preferences?.save();
      money();
    });
    money();
    function update(agents,ready,{summary=null,catalog={},server={}}={}){
      if(!ready) return;
      const s=summary||M.aggregate(agents,server);
      const signature=JSON.stringify([s.registered,s.online,s.offline,s.paused,s.upgrade,s.health,s.insufficient,s.renewal,p.quick,catalog.expenses]);
      if(signature===painted) return;
      painted=signature;
      get('scope').textContent='全部 '+s.registered+' 台';
      get('online').textContent=s.online+' / '+s.registered;
      get('offline').textContent='离线 '+s.offline+' · 暂停 '+s.paused;
      for(const id of filters){
        const btn=get(id);
        const countEl=get(id+'-count')||btn?.querySelector?.('small');
        if(countEl) countEl.textContent=s[id]+' 台';
        const dot=btn?.querySelector?.('.dot');
        if(dot) dot.classList?.toggle?.('warn',id==='health'&&s.health>0);
        if(btn){
          btn.disabled=!s[id];
          btn.setAttribute('aria-pressed',String(p.quick.includes(id)));
        }
      }
      if(compactOnlineEl) compactOnlineEl.textContent=s.online+'/'+s.registered;
      if(compactHealthNum){
        compactHealthNum.textContent=String(s.health);
        compactHealthNum.classList.toggle('is-attention',s.health>0);
      }
      if(compactHealthBtn){
        compactHealthBtn.disabled=!s.health;
        compactHealthBtn.setAttribute('aria-pressed',String(p.quick.includes('health')));
      }
      if(compactRenewalNum){
        compactRenewalNum.textContent=String(s.renewal);
        compactRenewalNum.classList.toggle('is-attention',s.renewal>0);
      }
      if(compactRenewalBtn){
        compactRenewalBtn.disabled=!s.renewal;
        compactRenewalBtn.setAttribute('aria-pressed',String(p.quick.includes('renewal')));
      }
      expenses=catalog.expenses||null;
      money();
    }
    return {update,setCollapsed,collapsed:()=>collapsed};
  }
  const api={create,aggregate:M.aggregate,KEY:M.KEY,COLLAPSED_KEY};
  if(typeof module==='object'&&module.exports) module.exports=api;
  else root.Overview=api;
})(globalThis);
