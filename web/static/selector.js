/* Shared Selector interaction/operation state. HTTP remains the existing Web API. */
(function (root) {
  'use strict';
  const errors = {
    selector_not_found: '本地 Selector 已不存在，请刷新后重试',
    choice_not_found: '本地选项已不存在，请刷新后重试',
    clash_api_unavailable: 'Agent 无法连接本地 Clash API',
    clash_api_not_detected: '未检测到 sing-box Clash API',
    clash_api_auth_required: '检测到 Clash API 鉴权；请移除 secret，404-probe 不读取密钥',
    switch_failed: 'Clash API 拒绝了切换',
    switch_verification_failed: '切换后的回读结果与目标不一致',
    selector_switch_pending: '该 Selector 已有等待或执行中的切换',
    agent_disabled: 'Agent 已暂停，无法执行切换',
    agent_revoked: 'Agent 已撤销，无法执行切换',
    agent_offline: 'Agent 离线，无法执行切换',
    outbounds_not_configured: 'Agent 未配置出站发现',
    outbounds_unavailable: 'Clash API 当前不可用',
    selector_choice_not_allowed: '目标已不在设备最新状态中，请刷新后重试',
  };
  function translateError(code, fallback = '切换失败') {
    return (code && Object.hasOwn(errors, code)) ? errors[code] : (fallback || '切换失败');
  }
  function statusText(out) {
    if (!out?.configured) return '未配置出站发现';
    if (out.status === 'auth_required') return errors.clash_api_auth_required;
    if (out.status === 'not_detected') return errors.clash_api_not_detected;
    if (!out.available) return 'Clash API 当前不可用';
    return '';
  }
  function reason(agent, csrf) {
    const out = agent?.outbounds;
    if (!agent || agent.revoked) return 'Agent 已撤销或移除';
    if (agent.disabled_at) return 'Agent 已暂停';
    if (!agent.online) return 'Agent 离线';
    const unavailable = statusText(out);
    if (unavailable) return unavailable;
    if (out.stale) return '状态已过期';
    if (!csrf) return '等待安全会话';
    return '';
  }
  function create({state, fetcher, csrf, onchange = () => {}, unauthorized = () => {}, budgetMs = 30000, pollMs = 250}) {
    const entities = new Map();
    let disposed = false;
    const model = id => {
      if (!entities.has(id)) entities.set(id, {open: false, intent: 0, expanded: '', groups: new Map(), active: null, inspection: null, recoveryIncomplete: false});
      return entities.get(id);
    };
    const group = (id, name) => {
      const m = model(id);
      if (!m.groups.has(name)) m.groups.set(name, {draft: null, generation: 0, operationVersion: 0, feedback: null, recovered: null, remotePending: false});
      return m.groups.get(name);
    };
    const changed = id => { if (!disposed) onchange(id); };
    function open(id) { const m = model(id); m.open = true; m.intent++; changed(id); }
    function close(id) { const m = model(id); m.open = false; m.intent++; m.inspection?.controller.abort(); for(const g of m.groups.values()){clearTimeout(g.feedbackTimer);g.feedback=null;g.recovered=null;} changed(id); }
    function expand(id, name) {
      const m = model(id); m.expanded = m.expanded === name ? '' : name; m.intent++; changed(id);
    }
    function draft(id, name, value) {
      const g = group(id, name); g.draft = value; g.generation++; clearTimeout(g.feedbackTimer);g.feedback=null; changed(id);
    }
    function sync(id) {
      const m = entities.get(id), agent = state.agents.get(id);
      if (!m) return;
      if (!agent || state.blocked(id)) { cancel(id); return; }
      for (const [name, g] of m.groups) {
        const selector = agent.outbounds?.selectors?.find(item => item.name === name);
        if(g.feedback?.completed&&selector?.current===g.feedback.target){g.feedback=null;g.draft=null;}
        if (g.draft !== null && !selector?.choices?.includes(g.draft)) {
          // Preserve the invalid draft so the user sees what disappeared. Do not
          // silently replace it with another allowed target or submit it.
          g.feedback = {message: '先前选择已不在最新选项中，请重新选择', error: true};
        }
      }
    }
    function cancel(id) {
      const m = entities.get(id);
      if (!m) return;
      m.open = false; m.intent++; m.inspection?.controller.abort(); m.active?.controller.abort();for(const g of m.groups.values())clearTimeout(g.feedbackTimer);
    }
    function closeAll() { disposed = true; for (const id of entities.keys()) cancel(id); }
    async function recover(id, readJSON, timeoutMs = 10000) {
      const m = model(id);
      if (!m.open || disposed || !state.agents.has(id) || state.blocked(id)) return;
      m.inspection?.controller.abort();
      const controller = new AbortController(), ticket = state.read(id, null, []);
      const inspection = {controller}; m.inspection = inspection;
      const before = new Map((state.agents.get(id).outbounds?.selectors || []).map(s => {
        const g = group(id, s.name); return [s.name, [g.generation, g.operationVersion]];
      }));
      const valid = () => !disposed && m.open && m.inspection === inspection && !controller.signal.aborted
        && state.agents.has(id) && !state.blocked(id) && ticket.entry.lifetime === ticket.lifetime
        && state.read(id, null, []).entry === ticket.entry;
      const timer = setTimeout(() => controller.abort(), timeoutMs);
      let rejectAbort;
      const aborted = new Promise((_, reject) => { rejectAbort = reject; });
      const cancelRead = () => rejectAbort(Object.assign(new Error('pending read cancelled'), {name: 'AbortError'}));
      controller.signal.addEventListener('abort', cancelRead, {once: true});
      const read = path => Promise.race([readJSON(path, controller.signal), aborted]);
      changed(id);
      try {
        const pages = await Promise.all(['queued', 'leased'].map(status => read(
          `/api/v1/web/jobs?agent_id=${encodeURIComponent(id)}&probe_type=singbox_selector_switch&status=${status}&limit=10`)));
        if (!valid()) return;
        const candidates = pages.flatMap(page => (page.items || []).slice(0, 10)).filter(item => ['queued', 'running'].includes(item.operation_status));
        const found = new Map(); let cursor = 0;
        // At most two detail reads in flight and twenty candidates total. The
        // two filtered first pages cannot be hidden by newer completed jobs.
        async function worker() {
          while (cursor < candidates.length && valid()) {
            const summary = candidates[cursor++];
            const job = await read(`/api/v1/web/jobs/${encodeURIComponent(summary.job_id)}`);
            if (['queued', 'running'].includes(job.operation_status) && job.config?.selector && !found.has(job.config.selector)) found.set(job.config.selector, job);
          }
        }
        await Promise.all([worker(), worker()]);
        if (!valid()) return;
        m.recoveryIncomplete = pages.some(page => Boolean(page.next_cursor) || page.items?.length > 10);
        m.recoveryMessage = m.recoveryIncomplete ? '状态未核实，重新打开可核对' : '';
        for (const [name, generations] of before) {
          const g = group(id, name);
          if (g.operationVersion !== generations[1] || m.active) continue;
          const job = found.get(name);
          g.remotePending = Boolean(job);
          // A changed draft keeps its local feedback. The independent remote
          // pending guard still prevents a duplicate write of that new draft.
          if (g.generation !== generations[0]) continue;
          g.recovered = job ? {pending: true, error: false, jobID: job.job_id,
            message: `${job.operation_status === 'queued' ? '等待' : '正在'}切换至 ${job.config.choice || ''}`} : null;
        }
      } catch (error) {
        if (m.inspection === inspection && m.open && !disposed && state.agents.has(id) && !state.blocked(id)) {
          m.recoveryIncomplete = true; m.recoveryMessage = '状态未核实，重新打开可核对';
        }
      } finally {
        clearTimeout(timer); controller.signal.removeEventListener('abort', cancelRead);
        controller.abort();
        if (m.inspection === inspection) m.inspection = null;
        changed(id);
      }
    }
    async function submit(id, name, choice) {
      const m = model(id), g = group(id, name), agent = state.agents.get(id);
      const selector = agent?.outbounds?.selectors?.find(item => item.name === name);
      if (disposed || m.active || m.inspection || m.recoveryIncomplete || g.remotePending || reason(agent, csrf()) || state.blocked(id)
        || !selector?.choices?.includes(choice) || choice === selector.current) return false;
      const mutation = state.beginMutation(id, ['outbounds']);
      if (!mutation) return false;
      g.operationVersion++;
      const controller = new AbortController(), deadline = Date.now() + budgetMs;
      const operation = {controller, requestID: crypto.randomUUID().replaceAll('-', ''), jobID: '', intent: m.intent, generation: g.generation};
      clearTimeout(g.feedbackTimer);
      m.active = operation;
      g.feedback = {message: '正在切换…', pending: true, error: false};
      changed(id);
      let rejectAbort;
      const abortPromise = new Promise((_, reject) => { rejectAbort = reject; });
      const abort = () => rejectAbort(Object.assign(new Error('本地等待已取消'), {name: 'AbortError'}));
      controller.signal.addEventListener('abort', abort, {once: true});
      const timer = setTimeout(() => {
        rejectAbort(Object.assign(new Error('仍在执行／等待核实，请在 Probe Jobs 查看结果'), {name: 'TimeoutError'}));
        controller.abort();
      }, budgetMs);
      const bounded = promise => Promise.race([promise, abortPromise]);
      async function request(path, options = {}) {
        if (controller.signal.aborted) throw Object.assign(new Error('本地等待已取消'), {name: 'AbortError'});
        const response = await bounded(fetcher(path, {cache: 'no-store', ...options, signal: controller.signal}));
        if (response.status === 401) { unauthorized(); throw new Error('authentication required'); }
        const body = await bounded(response.json());
        if (!response.ok) throw Object.assign(new Error(translateError(body.error?.code, body.error?.message || response.statusText)), {code: body.error?.code || '', definitive: options.method === 'POST' && body.error?.code !== 'outcome_unknown'});
        return body;
      }
      const wait = ms => bounded(new Promise(resolve => {
        const t = setTimeout(done, Math.min(ms, Math.max(0, deadline - Date.now())));
        function done() { clearTimeout(t); controller.signal.removeEventListener('abort', done); resolve(); }
        controller.signal.addEventListener('abort', done, {once: true});
      }));
      const base = `/api/v1/web/agents/${encodeURIComponent(id)}`;
      try {
        // Exactly one POST. An uncertain response retains request identity; never
        // automatically repeat a mutation or cancel the accepted remote task.
        const accepted = await request(`${base}/outbounds/switch`, {
          method: 'POST', headers: {'Content-Type': 'application/json', 'X-CSRF-Token': csrf()},
          body: JSON.stringify({request_id: operation.requestID, selector: name, choice}),
        });
        operation.jobID = accepted.job_id;
        if (!operation.jobID) throw new Error('未取得任务编号，等待核实');
        let job;
        do {
          job = await request(`/api/v1/web/jobs/${encodeURIComponent(operation.jobID)}`);
          if (['success', 'failed', 'expired'].includes(job.operation_status)) break;
          await wait(pollMs);
        } while (!controller.signal.aborted);
        if (job.operation_status === 'expired') throw Object.assign(new Error('切换任务已过期（可能因暂停或超时）'), {definitive: true});
        if (job.operation_status !== 'success' || !job.result?.success) {
          throw Object.assign(new Error(translateError(job.result?.error_category, job.result?.error_message || '切换失败')), {definitive: true});
        }
        const target = job.result.measurement?.selector_switch?.current || choice;
        let latest, reflected = false;
        for (let attempt = 0; attempt < 5; attempt++) {
          latest = await request(base);
          reflected = latest.outbounds?.selectors?.find(item => item.name === name)?.current === target;
          if (reflected) break;
          if (attempt < 4) await wait(300);
        }
        if (!state.finishMutation(mutation, {outbounds: latest.outbounds})) return false;
        if (g.generation === operation.generation) {
          g.feedback = m.intent===operation.intent ? {message: reflected ? '✓ 已切换' : '已切换，等待确认', error:false,uncertain:!reflected,completed:!reflected,target} : null;
          if(reflected&&m.open){const feedback=g.feedback;g.feedbackTimer=setTimeout(()=>{if(g.feedback===feedback){g.feedback=null;changed(id);}},3000);}
          if (reflected) {
            g.draft = null;
            if (m.intent === operation.intent && m.expanded === name) m.expanded = '';
          }
        }
        return reflected;
      } catch (error) {
        if (m.intent===operation.intent && g.generation === operation.generation && !disposed && state.agents.has(id) && !state.blocked(id)) {
          const uncertain = !error.definitive && error.name !== 'AbortError';
          g.feedback = {message:error.message, detail:uncertain?`请求 ${operation.requestID}`:'',
            error: !uncertain && error.name !== 'AbortError', uncertain, requestID: operation.requestID, jobID: operation.jobID};
        }
        return false;
      } finally {
        clearTimeout(timer); controller.signal.removeEventListener('abort', abort);
        state.finishMutation(mutation);
        g.operationVersion++;
        if (m.active === operation) m.active = null;
        changed(id);
      }
    }
    return {model, group, open, close, expand, draft, sync, cancel, closeAll, submit, recover};
  }
  // The modal lives outside card re-renders. Native dialog supplies top-layer
  // focus trapping; dismissal hands focus back to the opening button.
  function view({controller, state, csrf, onopen = () => {}, onOpenCanvas = null}) {
    const triggers = new Map();
    const compactTriggers = new Map();
    let activeTrigger=null;
    let panel = null, activeID = '';
    const el = (tag, text, className = '') => {
      const node = document.createElement(tag); node.textContent = text; node.className = className; return node;
    };
    function hide(restoreFocus = true) {
      if (!panel || !activeID) return;
      const id = activeID;
      activeID = '';
      if (panel.open) panel.close();
      controller.close(id);
      (activeTrigger||triggers.get(id))?.setAttribute('aria-expanded', 'false');
      if (restoreFocus) (activeTrigger||triggers.get(id))?.focus({preventScroll: true});
      activeTrigger=null;
    }
    function ensure() {
      if (panel) return;
      panel = el('dialog', '', 'selector-dialog'); panel.id = 'selector-popover';
      if(root.DialogShell)root.DialogShell.attach(panel,{size:'medium',title:'出站选择',requestClose:()=>hide(),dirty:()=>!!activeID&&(state.agents.get(activeID)?.outbounds?.selectors||[]).some(s=>{const g=controller.group(activeID,s.name);return g.draft!==null&&g.draft!==s.current;}),busy:()=>!!activeID&&!!controller.model(activeID).active});
      panel.setAttribute('aria-labelledby', 'selector-dialog-title');
      panel.setAttribute('aria-describedby', 'selector-dialog-device');
      if(!root.DialogShell)panel.addEventListener('cancel', event => { event.preventDefault(); hide(); });
      panel.addEventListener('close',()=>{if(!panel.open)hide();});
      panel.addEventListener('click', event => {
        if(root.DialogShell||event.target!==panel)return;
        const r=panel.getBoundingClientRect();
        if(event.clientX<r.left||event.clientX>r.right||event.clientY<r.top||event.clientY>r.bottom)hide();
      });
      document.body.append(panel);
      panel.addEventListener('click', event => {
        const node=event.target.closest('[data-selector-kind]');if(!node||!panel.contains(node))return;
        const kind=node.dataset.selectorKind;
        if(kind==='close')hide();
        else if(kind==='canvas'){if(event.ctrlKey||event.metaKey||event.shiftKey||event.altKey)return;event.preventDefault();const id=activeID;hide(false);onOpenCanvas?.(id);}
        else if(kind==='submit'){const name=node.dataset.selectorName,g=controller.group(activeID,name);controller.submit(activeID,name,g.draft);}
      });
      panel.addEventListener('change', event => {
        if(event.target.dataset.selectorKind==='choice'){
          controller.draft(activeID,event.target.dataset.selectorName,event.target.value);
        }
      });
    }
    // Delegated events read the live controls. Keyed patching retains the selects,
    // buttons and scroll state even when a new outbound snapshot arrives mid-gesture.
    const nodeKey = node => node.nodeType===1 ? node.dataset.selectorGroup!=null ? `group/${node.dataset.selectorGroup}`
      : node.dataset.selectorKind ? `${node.dataset.selectorKind}/${node.dataset.selectorName||''}/${node.dataset.selectorChoice||''}` : null : null;
    function patchChildren(current,next) {
      const old=[...current.childNodes],used=new Set();let cursor=current.firstChild;
      for(const desired of [...next.childNodes]) {
        const key=nodeKey(desired);
        let node=key ? old.find(n=>!used.has(n)&&nodeKey(n)===key) : old.find(n=>!used.has(n)&&!nodeKey(n)&&n.nodeName===desired.nodeName);
        if(!node){node=desired;current.insertBefore(node,cursor);}
        else {
          if(node!==cursor){if(current.moveBefore)current.moveBefore(node,cursor);else current.insertBefore(node,cursor);}
          if(node.nodeType===3){if(node.data!==desired.data)node.data=desired.data;}
          else {
            for(const a of [...node.attributes])if(!desired.hasAttribute(a.name))node.removeAttribute(a.name);
            for(const a of desired.attributes)if(node.getAttribute(a.name)!==a.value)node.setAttribute(a.name,a.value);
            const selected=desired.value;
            patchChildren(node,desired);
            if(node.tagName==='SELECT'&&node.value!==selected)node.value=selected;
            if(node.tagName==='INPUT')node.checked=desired.checked;
          }
        }
        used.add(node);cursor=node.nextSibling;
      }
      for(const node of old)if(!used.has(node))node.remove();
    }
    let renderedPanel = null;
    function refresh(id) {
      controller.sync(id);
      if (!panel || activeID !== id) return;
      const m = controller.model(id), agent = state.agents.get(id);
      if (!m.open || !agent || state.blocked(id)) { hide(); return; }
      const signature = JSON.stringify([id, agent.name, m.open, m.expanded, [...m.groups], Boolean(m.active), Boolean(m.inspection), m.recoveryIncomplete, m.recoveryMessage, agent.outbounds, reason(agent, csrf())]);
      if (signature === renderedPanel) return;
      renderedPanel = signature;
      const focus = document.activeElement;
      const focusedName = focus?.dataset?.selectorName, focusedKind = focus?.dataset?.selectorKind;
      const content=el('div','');
      const heading=el('h2','出站选择');heading.id='selector-dialog-title';
      const device=el('p',agent.name||agent.state?.hostname||'未命名设备','selector-device dialog-device-name');device.id='selector-dialog-device';device.title=device.textContent;
      const header=el('div','','shell-head'),group=el('div','');group.append(heading,device);header.append(group);content.append(header);
      const body=el('div','','selector-body');body.dataset.selectorKind='body';
      const out=agent.outbounds||{},blocked=reason(agent,csrf());
      let index=0;
      for(const selector of out.selectors||[]){
        const g=controller.group(id,selector.name),section=el('div','','selector-options');section.dataset.selectorGroup=selector.name;
        const row=el('div','','selector-row'),label=el('label',selector.name,'selector-label'),select=el('select','');
        select.id=`selector-choice-${index++}`;label.setAttribute('for',select.id);
        select.dataset.selectorKind='choice';select.dataset.selectorName=selector.name;
        const value=g.draft??selector.current;
        if(value!=null&&!selector.choices?.includes(value)){
          const missing=el('option',`${value}（已失效）`);missing.value=value;missing.disabled=true;select.append(missing);
        }
        for(const choice of selector.choices||[]){
          const option=el('option',choice===selector.current?`${choice}（当前）`:choice);option.value=choice;select.append(option);
        }
        select.value=value??'';select.disabled=Boolean(blocked||m.active);
        const status=g.feedback||g.recovered,success=status?.message==='✓ 已切换';const submit=el('button',m.active&&g.feedback?.pending?'正在切换…':success?'✓ 已切换':'切换',success?'selector-success':'');submit.type='button';
        submit.setAttribute('aria-label',`切换 ${selector.name}`);
        submit.dataset.selectorKind='submit';submit.dataset.selectorName=selector.name;
        submit.disabled=Boolean(success||blocked||m.active||m.inspection||m.recoveryIncomplete||g.remotePending||!selector.choices?.includes(value)||value===selector.current);
        row.append(label,select,submit);section.append(row);
        if(value!==selector.current)section.append(el('p',`切换后：${value||'—'}`,'selector-draft'));
        if(status&&!status.pending&&!success){const feedback=el('p',status.message,status.error?'selector-error':'selector-feedback');feedback.setAttribute('aria-live','polite');feedback.title=status.detail||'';section.append(feedback);}
        body.append(section);
      }
      const message=blocked||(m.inspection?'正在核对待执行切换…':m.recoveryMessage)||(!out.selectors?.length?'没有可切换的分组':'');
      if(message)body.append(el('p',message,'selector-status'));
      content.append(body);
      const actions=el('div','','selector-actions'),cancel=el('button','关闭');
      cancel.type='button';cancel.dataset.selectorKind='close';
      const right=el('div','','selector-actions-right');
      if(typeof onOpenCanvas==='function'){
        const canvasLink=el('a','在出站画布中打开 →','selector-canvas-link');
        canvasLink.href='#outbounds/'+encodeURIComponent(id);
        canvasLink.dataset.selectorKind='canvas';
        right.append(canvasLink);
      }
      right.append(cancel);
      actions.append(right);content.append(actions);
      patchChildren(panel,content);
      if (focus?.isConnected && panel.contains(focus)) return;
      const liveClose = panel.querySelector('[data-selector-kind="close"]');
      const liveJobs = panel.querySelector('[data-selector-kind="jobs"]');
      if (focusedKind === 'close') liveClose?.focus({preventScroll: true});
      else if (focusedKind === 'jobs') liveJobs?.focus({preventScroll: true});
      else if (focusedName) {
        let restored = false, summary;
        for (const node of panel.querySelectorAll('[data-selector-kind]')) {
          if (node.dataset.selectorName === focusedName && node.dataset.selectorKind === 'summary') summary = node;
          if (node.dataset.selectorName === focusedName && node.dataset.selectorKind === focusedKind && !node.disabled) { node.focus({preventScroll: true}); restored = true; break; }
        }
        if (!restored) (summary || liveClose)?.focus({preventScroll: true});
      }
    }
    function trigger(agent) {
      if (!agent.outbounds?.configured) { triggers.delete(agent.agent_id); return null; }
      const hint=(agent.outbounds.selectors||[]).map(s=>`${s.name}：${s.current||'—'}`).join('\n')||'出站选择';
      const existing = triggers.get(agent.agent_id);
      if (existing) { existing.title=hint;existing.setAttribute('aria-expanded', String(controller.model(agent.agent_id).open)); return existing; }
      const id = agent.agent_id, button = el('button', '', 'selector-trigger'); button.type = 'button';button.title=hint;button.setAttribute('aria-label','出站选择');
      const svgNS='http://www.w3.org/2000/svg',icon=document.createElementNS(svgNS,'svg');
      icon.setAttribute('class','selector-icon');icon.setAttribute('viewBox','0 0 24 24');icon.setAttribute('fill','none');icon.setAttribute('stroke','currentColor');icon.setAttribute('stroke-width','1.75');icon.setAttribute('aria-hidden','true');
      for(const [tag,attrs] of [['path',{d:'M6 7v10M18 8a8 8 0 0 1-8 8H6'}],['circle',{cx:'6',cy:'5',r:'2'}],['circle',{cx:'18',cy:'6',r:'2'}],['circle',{cx:'6',cy:'19',r:'2'}]]){
        const shape=document.createElementNS(svgNS,tag);for(const [key,value] of Object.entries(attrs))shape.setAttribute(key,value);icon.append(shape);
      }
      const arrow=el('span',' ⌄');arrow.setAttribute('aria-hidden','true');button.append(icon,el('span','出站选择'),arrow);
      button.dataset.focusKey = 'selector'; button.dataset.agentId = id;
      button.setAttribute('aria-controls', 'selector-popover'); button.setAttribute('aria-expanded', String(controller.model(id).open));
      triggers.set(id, button);
      button.addEventListener('click', () => {
        ensure();
        if (activeID === id) { hide(); return; }
        if (activeID) hide();
        activeTrigger=button;
        activeID = id;
        for(const selector of state.agents.get(id)?.outbounds?.selectors||[])controller.group(id,selector.name).draft=null;
        renderedPanel=null;controller.open(id); refresh(id);
        panel.showModal();
        (panel.querySelector('select:not(:disabled)')||panel.querySelector('[data-selector-kind="close"]'))?.focus({preventScroll: true}); onopen(id);
      });
      return button;
    }
    // Own nodes: a compact row must never steal the card's cached trigger.
    function compactTrigger(agent){
      const id=agent.agent_id;let button=compactTriggers.get(id);
      if(!button){button=el('button','','selector-compact');button.type='button';button.dataset.agentId=id;button.setAttribute('aria-controls','selector-popover');compactTriggers.set(id,button);
        button.addEventListener('click',()=>{
          const current=state.agents.get(id);if(reason(current,csrf())||state.blocked(id))return;
          ensure();if(activeID===id){hide();return;}if(activeID)hide();activeID=id;activeTrigger=button;
          for(const selector of current.outbounds.selectors||[])controller.group(id,selector.name).draft=null;
          renderedPanel=null;controller.open(id);button.setAttribute('aria-expanded','true');refresh(id);panel.showModal();
          (panel.querySelector('select:not(:disabled)')||panel.querySelector('[data-selector-kind="close"]'))?.focus({preventScroll:true});onopen(id);
        });
      }
      const selectors=agent.outbounds?.selectors||[],hint=selectors.map(s=>`${s.name}：${s.current||'—'}`).join('\n'),blocked=reason(agent,csrf())||(state.blocked(id)?'设备操作中':'');
      button.textContent=selectors.length?`${selectors[0].current||'—'}${selectors.length>1?' +'+(selectors.length-1):''} ▾`:'未配置';button.title=[hint,blocked].filter(Boolean).join('\n');button.setAttribute('aria-label','出站选择：'+button.textContent);button.disabled=!!blocked;button.setAttribute('aria-expanded',String(controller.model(id).open));return button;
    }
    return {trigger, compactTrigger, refresh, hide, sync: ids => {const live=new Set(ids);for(const cache of [triggers,compactTriggers])for(const id of cache.keys())if(!live.has(id)){cache.delete(id);if(activeID===id)hide();}}, refreshActive: () => { if (activeID) refresh(activeID); }};
  }
  function translateDelayError(code) {
    switch (code) {
      case 'unsupported': return '需升级 Agent';
      case 'delay_running': return '正在测试，请稍候';
      case 'offline': return '机器离线';
      case 'clash_unavailable': return 'Clash API 不可用';
      case 'invalid_names': return '节点已变化，请刷新后重试';
      default: return '测试失败';
    }
  }
  function createDelayTester({fetcher, csrf, unauthorized = () => {}, pollMs = 1000, maxBatchNames = 64} = {}) {
    let run = null, pollTimer = null, pollController = null;
    function stop() {
      clearTimeout(pollTimer); pollTimer = null;
      pollController?.abort(); pollController = null;
      run?.post?.abort();
      run = null;
    }
    function start(agentID, rawNames, {onResult = () => {}, onError = () => {}, onDone = () => {}} = {}) {
      const names = [...new Set((rawNames || []).filter(n => typeof n === 'string' && n))];
      if (!names.length) return false;
      if (run) { onError('delay_running', translateDelayError('delay_running')); return false; }
      const token = csrf();
      if (!token) { onError('', '测试失败：等待安全会话'); return false; }
      const activeRun = {
        url: `/api/v1/web/agents/${encodeURIComponent(agentID)}/outbound-delay`,
        names, token, post: null, next: 0, batch: null, onResult, onError, onDone,
      };
      run = activeRun;
      const finish = () => {
        if (run !== activeRun) return;
        stop();
        activeRun.onDone();
      };
      const step = () => {
        if (run !== activeRun) return;
        if (activeRun.batch) {
          if (activeRun.batch.requestId && pollTimer === null && !pollController) {
            pollTimer = setTimeout(() => { pollTimer = null; void pollOnce(activeRun.batch); }, pollMs);
          }
        } else if (activeRun.next < activeRun.names.length) {
          void submitBatch();
        } else {
          finish();
        }
      };
      const pollOnce = async batch => {
        if (run !== activeRun) return;
        const controller = new AbortController();
        pollController = controller;
        const current = () => run === activeRun && pollController === controller;
        const failBatch = () => {
          for (const name of batch.names) activeRun.onResult(name, {state: 'failed', text: '测试失败'});
        };
        try {
          const res = await fetcher(`${activeRun.url}/${encodeURIComponent(batch.requestId)}`, {cache: 'no-store', signal: controller.signal});
          if (!current()) return;
          if (res.status === 401) { finish(); unauthorized(); return; }
          const body = await res.json().catch(() => null);
          if (!current()) return;
          if (!res.ok || !['pending', 'done', 'failed'].includes(body?.state)) {
            failBatch(); finish(); return;
          }
          if (body.state === 'pending') return;
          if (body.state === 'done') {
            const results = new Map();
            for (const item of Array.isArray(body.results) ? body.results : []) {
              if (typeof item?.name === 'string') results.set(item.name, item);
            }
            for (const name of batch.names) {
              const item = results.get(name);
              const passed = !item?.error && Number.isFinite(item?.delay_ms);
              activeRun.onResult(name, passed && item.delay_ms === 0
                ? {state: 'error', text: '超时'}
                : passed ? {state: 'ok', ms: item.delay_ms, text: `${Math.round(item.delay_ms)} ms`}
                : {state: 'error', text: '不通'});
            }
          } else if (body.error_code === 'unsupported') {
            for (const name of batch.names) activeRun.onResult(name, null);
            finish();
            activeRun.onError('unsupported', translateDelayError('unsupported'));
            return;
          } else {
            failBatch();
            if (body.error_code && body.error_code !== 'timeout') {
              activeRun.onError(body.error_code, translateDelayError(body.error_code));
            }
          }
          activeRun.batch = null;
        } catch {
          if (current()) { failBatch(); finish(); }
        } finally {
          if (pollController === controller) { pollController = null; step(); }
        }
      };
      const submitBatch = async () => {
        const batchNames = activeRun.names.slice(activeRun.next, activeRun.next + maxBatchNames);
        activeRun.next += batchNames.length;
        const batch = {names: batchNames, requestId: ''};
        const controller = new AbortController();
        activeRun.batch = batch;
        activeRun.post = controller;
        for (const name of batchNames) activeRun.onResult(name, {state: 'testing', text: '测试中…'});
        const rejectBatch = (code, message) => {
          for (const name of batchNames) activeRun.onResult(name, null);
          finish();
          activeRun.onError(code, message);
        };
        try {
          const res = await fetcher(activeRun.url, {
            method: 'POST', cache: 'no-store', signal: controller.signal,
            headers: {'Content-Type': 'application/json', 'X-CSRF-Token': activeRun.token},
            body: JSON.stringify({names: batchNames}),
          });
          if (run !== activeRun) return;
          if (res.status === 401) { finish(); unauthorized(); return; }
          const body = await res.json().catch(() => null);
          if (run !== activeRun) return;
          activeRun.post = null;
          if (!res.ok) {
            const code = body?.error?.code || body?.code || '';
            const panelError = code === 'panel_upstream_lost' || code === 'outcome_unknown';
            rejectBatch(code, (panelError && body?.error?.message) || translateDelayError(code));
            return;
          }
          if (typeof body?.request_id !== 'string' || !body.request_id) {
            rejectBatch('', '测试失败');
            return;
          }
          batch.requestId = body.request_id;
          step();
        } catch {
          if (run === activeRun) { activeRun.post = null; rejectBatch('', '测试失败'); }
        }
      };
      step();
      return true;
    }
    return {start, stop, active: () => Boolean(run)};
  }
  const api = {create, view, reason, errors, translateError, statusText, translateDelayError, createDelayTester};
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.Selector = api;
})(typeof globalThis === 'object' ? globalThis : this);
