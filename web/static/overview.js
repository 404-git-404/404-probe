(function(root){
  'use strict';
  const M=root.DashboardModel||(typeof require==='function'?require('./dashboard-model.js'):null);
  const C=root.CardMetrics||(typeof require==='function'?require('./card-metrics.js'):null);
  const COLLAPSED_KEY='probe.panelOverview.collapsed';
  function readCollapsed(storage){try{return Boolean(storage&&storage.getItem(COLLAPSED_KEY)==='1');}catch{return false;}}
  function writeCollapsed(storage,val){try{if(storage)storage.setItem(COLLAPSED_KEY,val?'1':'0');}catch{}}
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
    let collapsed=readCollapsed(getStorage());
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
      writeCollapsed(getStorage(),collapsed);
      syncCollapse();
    }
    collapseBtn?.addEventListener?.('click',()=>setCollapsed(true));
    expandBtn?.addEventListener?.('click',()=>setCollapsed(false));
    compactHealthBtn?.addEventListener?.('click',()=>onfilter('health'));
    compactRenewalBtn?.addEventListener?.('click',()=>onfilter('renewal'));
    syncCollapse();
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
      // "All normal" needs at least one monitored machine, every one online with current data.
      const watched=[...agents.values()].filter(a=>!a.revoked&&a.disabled_at==null);
      const allNormal=!s.health&&watched.length>0&&watched.every(a=>M.lifecycle(a)==='online'&&!C.dataStale(a));
      const signature=JSON.stringify([s.registered,s.online,s.offline,s.paused,s.upgrade,s.health,s.insufficient,s.renewal,p.quick,catalog.expenses,allNormal]);
      if(signature===painted) return;
      painted=signature;
      get('scope').textContent='全部 '+s.registered+' 台';
      get('online').textContent=s.online+' / '+s.registered;
      get('offline').textContent='离线 '+s.offline+' · 暂停 '+s.paused;
      get('upgrade').textContent='待升级 '+s.upgrade+' 台';
      get('health-stat').textContent=s.health?s.health+' 台需要关注':!s.registered?'尚无设备':allNormal?'✓ 全部正常':'';
      get('renewal-stat').querySelector('strong').textContent=s.renewal;
      for(const id of ['health','renewal']) get(id+'-stat').classList.toggle('attention',s[id]>0);
      for(const id of filters){
        get(id).disabled=!s[id];
        get(id).setAttribute('aria-pressed',String(p.quick.includes(id)));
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
