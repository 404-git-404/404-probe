/* "Add Agent" dialog flow: choose one-click or manual install; for one-click, create a single-use
   30-minute registration token, show the install command with a copy button and a countdown, and
   allow revoking it. The full command lives only in controller memory; the DOM receives a token-masked view. It is
   dropped when the dialog closes or resets, and it is never stored in the page or the browser. */
(function(root){
  'use strict';
  const Copy=root.PublicEgressCheck||(typeof require==='function'?require('./public-egress-check.js'):null);

  const pad=n=>String(n).padStart(2,'0');
  function countdownText(ms){
    const total=Math.max(0,Math.ceil(ms/1000));
    return `⏱ 有效期 ${pad(Math.floor(total/60))}:${pad(total%60)}`;
  }

  async function readError(response){
    try{const body=await response.json();return body&&body.error?body.error:{};}catch(error){return {};}
  }

  // One specific reason per error code; only a truly unknown failure gets the generic text.
  function createErrorText(status,error){
    switch(error&&error.code){
      case 'enrollment_pending_limit':return '已有 10 条未使用的安装命令，请先使用或作废其中一条，或等它们过期（30 分钟）。';
      case 'install_unavailable':return error.message||'此 Server 构建无法使用一键安装，请使用手动安装。';
      case 'invalid_request':case 'request_too_large':return '名称无效：需要 1–128 个字符，不能包含控制字符，开头和结尾不能是空格。';
      case 'unauthorized':return '未登录或登录已过期，请刷新页面并重新登录。';
      case 'forbidden':case 'invalid_content_type':case 'invalid_query':return '请求被拒绝（页面可能已过期），请刷新页面后重试。';
      case 'panel_upstream_lost':case 'outcome_unknown':case 'request_expired':return error.message||'操作未能完成，请稍后重试。';
      case 'internal_error':return 'Server 内部错误，请稍后重试。';
    }
    if(error&&error.message&&status>=500)return error.message;
    if(status===401)return '未登录或登录已过期，请刷新页面并重新登录。';
    if(status===403)return '请求被拒绝（页面可能已过期），请刷新页面后重试。';
    if(status===413)return '名称无效：需要 1–128 个字符，不能包含控制字符，开头和结尾不能是空格。';
    if(status===429)return '请求过于频繁，请稍后重试。';
    if(status>=500)return 'Server 内部错误，请稍后重试。';
    return '生成失败，请重试。';
  }

  function createController({els,csrf=()=>'',fetcher=(...a)=>root.fetch(...a),now=()=>Date.now(),
    setTimer=(f,ms)=>root.setInterval(f,ms),clearTimer=id=>root.clearInterval(id),
    clipboard=()=>root.navigator&&root.navigator.clipboard,available=()=>true,unavailableReason=()=>'',unauthorized=()=>{},onManual=()=>{}}){
    const panes=['choice','manual','manualResult','oneclick','oneclickResult'];
    let state=null,timer=null,submitting=false,revoking=false,copyReset=null,method='oneclick',generation=0;

    function show(name){
      const step=name==='choice'?1:2;
      for(const n of root.document?.querySelectorAll('.enrollment-steps [data-step]')||[]){const number=Number(n.dataset.step);n.dataset.complete=String(number<step);const circle=n.querySelector?.('.step-circle');if(circle)circle.textContent=number<step?'✓':String(number);if(number===step)n.setAttribute('aria-current','step');else n.removeAttribute('aria-current');}
      for(const pane of panes)els[pane].classList.toggle('hidden',pane!==name);
    }
    function displayCommand(command){
      const masked=command.replace(/(PROBE_404_ENROLL_TOKEN=)(?:'[^']*'|"[^"]*"|[^\s]+)/g,'$1••••••••••••••••••••••••');
      const formatted=masked.replace(/ \| /g,' \\\n  | ').replace(/ (PROBE_404_[A-Z_]+=)/g,' \\\n    $1');
      els.command.textContent=formatted;
      const doc=els.command.ownerDocument;
      if(doc){const nodes=formatted.split(/(PROBE_404_[A-Z_]+=)/g).map(text=>{const n=doc.createElement(/^PROBE_404_[A-Z_]+=$/.test(text)?'strong':'span');n.textContent=text;return n;});els.command.replaceChildren(...nodes);}
    }
    function stopTimer(){if(timer!==null){clearTimer(timer);timer=null;}if(copyReset!==null){clearTimer(copyReset);copyReset=null;}}
    function status(text){els.status.textContent=text||'';}
    function clearSecret(){
      els.command.textContent='';
      state=null;
    }
    function render(){
      if(!state){els.copy.disabled=true;els.revoke.disabled=true;return;}
      const remaining=state.expiresAt-now();
      if(els.regenerate)els.regenerate.hidden=!state.ended;
      if(state.ended){
        els.countdown.textContent=state.ended;
        els.copy.disabled=true;els.revoke.disabled=true;
        return;
      }
      if(remaining<=0){
        // Expired: the command is useless, so it is removed rather than left to be copied.
        els.command.textContent='';
        els.countdown.textContent='已过期，请重新生成';
        state.ended='已过期，请重新生成';state.command='';
        if(els.regenerate)els.regenerate.hidden=false;
        els.copy.disabled=true;els.revoke.disabled=true;
        stopTimer();
        return;
      }
      els.countdown.textContent=countdownText(remaining);
      els.copy.disabled=false;
      els.revoke.disabled=revoking;
    }

    function reset(){
      generation++;stopTimer();clearSecret();
      submitting=false;revoking=false;
      els.command.textContent='';
      els.countdown.textContent='';
      status('运行后新机器会出现在首页');
      if(els.regenerate)els.regenerate.hidden=true;
      els.error.classList.add('hidden');
      els.name.value='';
      els.submit.disabled=false;
      els.copy.disabled=true;els.revoke.disabled=true;
      show('choice');
      if(els.choiceName)els.choiceName.value='';
      const ok=Boolean(available());
      els.chooseOneClick.disabled=!ok;
      if(els.rootCollector)els.rootCollector.checked=false;
      if(els.rootOption)els.rootOption.hidden=!ok;
      if(els.next){method=ok?'oneclick':'manual';els.chooseOneClick.setAttribute('aria-checked',String(ok));els.chooseManual.setAttribute('aria-checked',String(!ok));}
      els.reason.textContent=ok?'':(unavailableReason()||'当前 Server 不能一键安装');
      els.reason.classList.toggle('hidden',ok);
    }

    function chooseOneClick(){
      if(els.chooseOneClick.disabled)return;
      els.name.value='';els.error.classList.add('hidden');els.submit.disabled=false;
      if(els.choiceName)els.name.value=els.choiceName.value;
      show('oneclick');
    }
    function chooseManual(){show('manual');}
    function back(){reset();}

    async function submit(){
      if(submitting)return false;
      if(!csrf()){
        els.error.textContent='未登录或登录已过期，请刷新页面并重新登录。';
        els.error.classList.remove('hidden');
        return false;
      }
      const name=els.name.value,serial=generation;
      const request=els.rootCollector?.checked?{name,root_collector:true}:{name};
      submitting=true;els.submit.disabled=true;els.error.classList.add('hidden');
      try{
        const response=await fetcher('/api/v1/web/agent-enrollments',{
          method:'POST',cache:'no-store',
          headers:{'Content-Type':'application/json','X-CSRF-Token':csrf()},
          body:JSON.stringify(request),
        });
        if(response.status===401){unauthorized();return false;}
        if(!response.ok){
          const error=await readError(response);
          els.error.textContent=createErrorText(response.status,error);
          els.error.classList.remove('hidden');
          els.submit.disabled=false;
          return false;
        }
        const view=await response.json();
        if(serial!==generation)return false;
        state={id:view.enrollment_id,expiresAt:view.expires_at,ended:'',command:view.command};
        displayCommand(view.command);
        status('运行后新机器会出现在首页');
        show('oneclickResult');
        els.dialog?._shell?.markSaved();
        render();
        timer=setTimer(render,1000);
        return true;
      }catch(error){
        els.error.textContent=error&&error.name==='TypeError'?'无法连接到 Server，请检查网络后重试。':'生成失败，请重试。';
        els.error.classList.remove('hidden');
        els.submit.disabled=false;
        return false;
      }finally{if(serial===generation)submitting=false;}
    }

    async function copy(){
      if(!state||state.ended)return false;
      const label='复制命令';
      try{
        render();if(state.ended)return false;await clipboard().writeText(state.command);
        Copy.copyFeedback(els.copy,true,{setTimer,clearTimer});
      }catch(error){Copy.copyFeedback(els.copy,false,{setTimer,clearTimer});}

      return true;
    }

    async function revoke(){
      if(!state||state.ended||revoking||!csrf())return false;
      revoking=true;render();status('');
      const id=state.id;
      try{
        const response=await fetcher(`/api/v1/web/agent-enrollments/${encodeURIComponent(id)}/revoke`,{
          method:'POST',cache:'no-store',
          headers:{'Content-Type':'application/json','X-CSRF-Token':csrf()},
          body:'{}',
        });
        if(response.status===401){unauthorized();return false;}
        if(!state||state.id!==id)return false;
        if(response.ok){
          els.command.textContent='';
          state.ended='已作废';state.command='';
          status('已作废');
          return true;
        }
        const error=await readError(response);
        status(error.code==='enrollment_used'?'已被使用，不能作废':(error.message||'作废失败，请重试。'));
        if(error.code==='enrollment_used'){els.command.textContent='';state.ended='已使用';state.command='';}
        return false;
      }catch(error){
        status('作废失败，请重试。');
        return false;
      }finally{revoking=false;if(state)render();else els.revoke.disabled=true;}
    }

    function close(){reset();}

    if(els.next){
      const select=value=>{method=value;els.chooseOneClick.setAttribute('aria-checked',String(value==='oneclick'));els.chooseManual.setAttribute('aria-checked',String(value==='manual'));if(els.rootOption)els.rootOption.hidden=value!=='oneclick';};
      els.chooseOneClick.addEventListener('click',()=>select('oneclick'));els.chooseManual.addEventListener('click',()=>select('manual'));
      els.next.addEventListener('click',()=>{
        if(!els.choiceName.reportValidity())return;
        if(method==='oneclick'&&!els.chooseOneClick.disabled){chooseOneClick();return submit();}
        chooseManual();
        onManual(els.choiceName.value);
      });
    }else{els.chooseOneClick.addEventListener('click',chooseOneClick);els.chooseManual.addEventListener('click',chooseManual);}
    els.regenerate?.addEventListener('click',()=>{stopTimer();clearSecret();show('oneclick');submit();});
    els.oneclickBack.addEventListener('click',back);
    els.form.addEventListener('submit',event=>{if(event&&event.preventDefault)event.preventDefault();return submit();});
    els.copy.addEventListener('click',copy);
    els.revoke.addEventListener('click',revoke);
    reset();
    return {reset,close,chooseOneClick,chooseManual,submit,copy,revoke,back,tick:render,get busy(){return submitting||revoking;},get hasCommand(){return Boolean(state&&!state.ended);}};
  }

  const api={createController,countdownText,createErrorText};
  if(typeof module!=='undefined'&&module.exports)module.exports=api;else root.AgentEnrollment=api;
})(globalThis);
