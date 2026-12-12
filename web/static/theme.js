/* Synchronous head script: resolve and persist the three-state theme before paint. */
(function(root){
  'use strict';
  const key='404-probe.theme.v1';
  const media=root.matchMedia('(prefers-color-scheme: dark)');
  const order=['light','dark','system'];
  const normalize=value=>value==='light'||value==='dark'||value==='system'?value:'system';
  const resolve=value=>value==='light'||value==='dark'?value:(media.matches?'dark':'light');
  let preference;
  try{preference=normalize(root.localStorage.getItem(key));}catch{preference='system';}
  function apply(){
    const theme=resolve(preference);
    root.document.documentElement.dataset.theme=theme;
    const meta=root.document.querySelector('meta[name="color-scheme"]');if(meta)meta.content=theme;
    root.document.documentElement.style.colorScheme=theme;
    root.dispatchEvent(new CustomEvent('404-probe:themechange',{detail:{theme,preference}}));
  }
  function persist(){try{root.localStorage.setItem(key,preference);}catch{/* Storage may be disabled. */}}
  function set(value){preference=normalize(value);persist();apply();}
  function cycle(){set(order[(order.indexOf(preference)+1)%order.length]);}
  media.addEventListener('change',()=>{if(preference==='system')apply();});
  root.ProbeTheme=Object.freeze({get:()=>resolve(preference),preference:()=>preference,set,cycle});
  root.addEventListener('storage',event=>{if(event.key===key||event.key===null){preference=normalize(event.newValue);apply();}});
  apply();
  const restoredNotices={
    succeeded:{text:'已恢复，请用备份里的密码登录',failed:false},
    failed:{text:'恢复失败，原数据在 Server 的 /var/lib/404-probe-backup-recovery/',failed:true},
  };
  async function showRestoredLoginNotice(){
    try{
      if(new URLSearchParams(root.location.search).get('restored')!=='1')return;
    }catch{return;}
    const form=root.document.querySelector('.login-card form');
    if(!form||root.document.querySelector('.login-notice')||typeof root.fetch!=='function')return;
    let state='none';
    try{
      const response=await root.fetch('/api/v1/web/backup/restore/outcome',{cache:'no-store',credentials:'same-origin'});
      if(!response.ok)return;
      state=(await response.json())?.state;
    }catch{return;}
    const info=Object.hasOwn(restoredNotices,state)?restoredNotices[state]:null;
    if(!info||!form.isConnected||root.document.querySelector('.login-notice'))return;
    const notice=root.document.createElement('div');
    notice.className=info.failed?'login-notice is-error':'login-notice';
    notice.setAttribute('role','status');
    notice.textContent=info.text;
    form.parentNode.insertBefore(notice,form);
  }
  if(root.document.readyState==='loading')root.document.addEventListener('DOMContentLoaded',()=>{void showRestoredLoginNotice();},{once:true});
  else void showRestoredLoginNotice();
})(window);
