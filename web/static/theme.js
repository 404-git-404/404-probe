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
    const chrome=root.document.querySelector('meta[name="theme-color"]');
    if(chrome)chrome.content=theme==='dark'?'#1b1c3c':'#b7c9eb';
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
  const ua=root.navigator.userAgent;
  const tabletWidth=root.matchMedia('(min-width:44.01rem)');
  const coarsePointer=root.matchMedia('(pointer:coarse)');
  function applyLayout(){
    const html=root.document.documentElement;
    const tablet=tabletWidth.matches&&(coarsePointer.matches||
      (/\b(?:iPad|Macintosh)\b/i.test(ua)&&root.navigator.maxTouchPoints>1));
    if(tablet===(html.dataset.layout==='tablet'))return;
    if(tablet)html.dataset.layout='tablet';
    else delete html.dataset.layout;
    root.dispatchEvent(new CustomEvent('404-probe:layoutchange'));
  }
  applyLayout();
  tabletWidth.addEventListener('change',applyLayout);
  coarsePointer.addEventListener('change',applyLayout);
  if(/\bWindows\b/i.test(ua)&&!/\bFirefox\//i.test(ua)&&typeof root.FontFace==='function'&&root.document.fonts){
    const flags=new root.FontFace('Probe Flags','url("/vendor/flag-font/TwemojiCountryFlags.woff2") format("woff2")',{
      display:'swap',
      unicodeRange:'U+1F1E6-1F1FF, U+1F3F4, U+E0062-E0063, U+E0065, U+E0067, U+E006C, U+E006E, U+E0073-E0074, U+E0077, U+E007F',
    });
    root.document.fonts.add(flags);
  }
  const restoredNotices={
    succeeded:{text:'恢复完成，请用备份时的密码登录',failed:false},
    failed:{text:'恢复失败，原数据在 Server 的 /var/lib/404-probe-backup-recovery/',failed:true},
  };
  function showRestoredLoginNotice(){
    try{
      if(new URLSearchParams(root.location.search).get('restored')!=='1')return;
    }catch{return;}
    const form=root.document.querySelector('.login-card form');
    if(!form||root.document.querySelector('.login-notice')||typeof root.fetch!=='function')return;
    // The Server may still be writing the outcome when the page arrives: ask once a second, for 30 seconds.
    const deadline=Date.now()+30000;
    let timer,request;
    function pause(){
      root.clearTimeout(timer);
      request?.abort();
    }
    function stop(){
      pause();
      root.document.removeEventListener('visibilitychange',poll);
      root.removeEventListener('pagehide',stop);
    }
    async function poll(){
      pause();
      if(Date.now()>=deadline||!form.isConnected)return stop();
      if(root.document.hidden)return;
      request=new AbortController();
      const {signal}=request;
      timer=root.setTimeout(stop,deadline-Date.now());
      let info=null;
      try{
        const response=await root.fetch('/api/v1/web/backup/restore/outcome',{cache:'no-store',credentials:'same-origin',signal});
        const state=response.ok?(await response.json())?.state:'none';
        if(Object.hasOwn(restoredNotices,state))info=restoredNotices[state];
      }catch{}
      if(signal.aborted)return;
      root.clearTimeout(timer);
      if(Date.now()>=deadline||!form.isConnected)return stop();
      if(!info){
        timer=root.setTimeout(poll,1000);
        return;
      }
      stop();
      if(root.document.querySelector('.login-notice'))return;
      const notice=root.document.createElement('div');
      notice.className=info.failed?'login-notice is-error':'login-notice';
      notice.setAttribute('role','status');
      notice.textContent=info.text;
      form.parentNode.insertBefore(notice,form);
    }
    root.document.addEventListener('visibilitychange',poll);
    root.addEventListener('pagehide',stop);
    void poll();
  }
  function prepareLogin(){
    const touchHint=root.document.querySelector('.login-card input[name="multi_touch"]');
    if(touchHint)touchHint.value=root.navigator.maxTouchPoints>1?'1':'0';
    showRestoredLoginNotice();
  }
  if(root.document.readyState==='loading')root.document.addEventListener('DOMContentLoaded',prepareLogin,{once:true});
  else prepareLogin();
})(window);
