(function(root){
  'use strict';
  const gradeNames = new Set(['SSS','SS','S','A','B','C','D']);
  const partNames = {
    network:'网络', uptime:'在线率', resources:'资源',
    availability:'可用性', latency:'延迟', stability:'稳定性', evening:'晚高峰', alerts:'告警',
  };
  const reasons = {
    paused:'监控已暂停', no_history:'暂无足够历史数据',
    no_card_lines:'没有启用并在卡片显示的线路', network_coverage:'近 7 天没有达到覆盖要求的线路',
    line_coverage:'有数据的时长不到 1 小时', no_probe_results:'没有可计分的探测结果',
    no_evening_data:'还没有晚高峰数据', no_tcp_results:'没有 TCP 探测结果',
    no_presence:'暂无在线或离线记录', no_resources:'暂无资源使用记录',
    once:'一次性付费', fewer_than_two:'可比较的计费设备少于 2 台', missing_rate:'没有设置该币种的汇率',
    missing_price:'未设置价格', invalid_price:'价格无效', missing_currency:'未设置币种', invalid_currency:'币种无效',
    missing_period:'未设置付费周期', invalid_period:'付费周期无效',
  };
  const paused = {overall:{reason:'paused'},network:{reason:'paused'}};
  const refreshInterval = 10 * 60 * 1000;
  const HIDE_DELAY_MS = 200;
  let items = {}, computedAt = 0, nextRead = 0, request;
  const attached = new WeakMap();
  let active, popup, hideTimer = null;
  let pointerOnTrigger = false, pointerOnPopup = false;
  let suppressFocusShow = null;
  let shownAt = 0;
  let scrollIdle;
  const overflowObserver = root.IntersectionObserver && new root.IntersectionObserver(entries=>{
    for(const entry of entries){
      if(entry.target.dataset.scoreLarge==='true') entry.target.dataset.scoreOverflow=entry.isIntersecting;
    }
  },{rootMargin:'140px 40px'});

  const shown = score => typeof score?.score === 'number' && gradeNames.has(score.grade);
  const isHighValue = model => model?.high_value === true && shown(model?.overall);
  function valueMedalTip(model){
    if(model?.value_rank > 0 && model?.value_count > 0){
      return '高性价比 · 第 ' + model.value_rank + ' / ' + model.value_count + ' 名';
    }
    return '高性价比';
  }
  const formatPoints = value => new Intl.NumberFormat('en-US',{maximumFractionDigits:0}).format(Math.round(value));
  const format = value => new Intl.NumberFormat('zh-CN',{maximumFractionDigits:1}).format(Math.floor(value*10+1e-8)/10);
  const reason = code => reasons[code] || '数据不足';
  const element = (doc, tag, className, text) => {
    const node = doc.createElement(tag);
    if(className) node.className = className;
    if(text != null) node.textContent = text;
    return node;
  };

  function art(doc, grade){
    const node = element(doc,'span','score-art');
    node.dataset.tier = grade || 'none';
    node.setAttribute('aria-hidden','true');
    if(!grade){
      node.textContent = '—';
      return node;
    }
    const ns = 'http://www.w3.org/2000/svg';
    const svg = doc.createElementNS(ns,'svg');
    svg.setAttribute('viewBox','0 0 32 32');
    const use = doc.createElementNS(ns,'use');
    use.setAttribute('href','/score-stamps.svg#grade-'+grade);
    svg.append(use);
    node.append(svg);
    if(grade === 'SSS'){
      for(let i=0;i<6;i++){
        const star = element(doc,'i','score-star');
        star.style.setProperty('--star',i);
        node.append(star);
      }
    }
    return node;
  }

  function breakdown(doc, model, type, layout){
    const network = type === 'network';
    const score = model?.[type];
    const box = element(doc,layout==='detail'?'section':'div','score-breakdown');
    box.dataset.layout = layout;
    const figure = art(doc, shown(score) ? score.grade : '');
    const content = element(doc,'div','score-breakdown-body');
    const header = element(doc,layout==='detail'?'h3':'div','score-breakdown-heading');
    const heading = (network?'网络评分':'综合评分')+(shown(score)?' '+score.grade:'');
    const headingTitle = element(doc,'strong','',heading);
    if(layout==='tip') headingTitle.id = 'device-score-tooltip-title';
    header.append(headingTitle,
      element(doc,'span','score-total',shown(score)?format(score.score)+' / 100':'数据不足'));
    content.append(header);
    if(!shown(score)){
      content.append(element(doc,'div','score-note',reason(score?.reason)));
    }
    const icmpLoss = model?.network?.icmp_loss_percent;
    const addICMP = () => {
      if(Number.isFinite(icmpLoss)) content.append(element(doc,'div','score-note','ICMP 丢包 '+format(icmpLoss)+'%（不计分）'));
    };
    if(network) addICMP();
    for(const part of score?.parts || []){
      if(!shown(score) && part.reason===score.reason) continue;
      const row = element(doc,'div','score-part');
      row.append(element(doc,'span','score-part-label',partNames[part.key]));
      if(typeof part.score === 'number'){
        const meter = element(doc,'span','score-meter');
        meter.setAttribute('aria-hidden','true');
        const bar = element(doc,'i');
        bar.style.width = Math.max(0, Math.min(100,part.score))+'%';
        meter.append(bar);
        row.append(meter, element(doc,'span','score-part-value',format(part.score)));
      }else{
        row.append(element(doc,'span','score-part-skip','未计入 · '+reason(part.reason)));
      }
      content.append(row);
      if(part.key==='network' && shown(model?.network)){
        const sub = element(doc,'div','score-subparts');
        for(const item of model.network.parts || []){
          const text = typeof item.score === 'number' ? format(item.score) : '未计入 · '+reason(item.reason);
          sub.append(element(doc,'span','',partNames[item.key]+' '+text));
        }
        content.append(sub);
        addICMP();
      }
      if(part.key==='uptime' && model.online_percent!=null){
        content.append(element(doc,'div','score-note','近 7 天在线率 '+format(model.online_percent)+'%'));
      }
      if(part.key==='resources' && typeof part.score==='number' && typeof part.headroom==='number'){
        let resNote = '';
        if(typeof part.performance==='number'){
          resNote = '性能 '+formatPoints(part.performance)+' · 余量 '+format(part.headroom);
        }else if(part.performance_state==='disabled'){
          resNote = '性能未测 · 余量 '+format(part.headroom);
        }else if(part.performance_state==='pending'){
          resNote = '性能评分中 · 余量 '+format(part.headroom);
        }
        if(resNote){
          content.append(element(doc,'div','score-note score-resource-note',resNote));
        }
      }
    }
    if(!network){
      const text = model?.value_rank>0
        ? '性价比 第 '+model.value_rank+' / '+model.value_count+' 名'
        : '性价比 不参与排名（'+reason(model?.value_reason || score?.reason)+'）';
      content.append(element(doc,'div','score-note',text));
    }
    if(layout==='tip' && !network){
      const actionRow = element(doc, 'div', 'score-tip-action');
      const link = element(doc, 'button', 'score-tip-link', '点击查看详情');
      link.type = 'button';
      link.addEventListener('click', () => {
        const trigger = active;
        const handler = attached.get(trigger)?.open;
        hide();
        if (trigger && typeof handler === 'function') {
          handler(trigger);
        }
      });
      actionRow.append(link);
      content.append(actionRow);
    }
    box.append(figure,content);
    return box;
  }

  function cancelHide() {
    if (hideTimer != null) {
      clearTimeout(hideTimer);
      hideTimer = null;
    }
  }

  function isFocusWithinActive() {
    if (!active) return false;
    const doc = active.ownerDocument;
    const focused = doc.activeElement;
    if (focused === active && active.matches(':focus-visible')) return true;
    if (popup && !popup.hidden && popup.contains(focused)) return true;
    return false;
  }

  function hide() {
    cancelHide();
    pointerOnTrigger = false;
    pointerOnPopup = false;
    if (active) {
      active.removeAttribute('aria-controls');
      active.setAttribute('aria-expanded', 'false');
      active = null;
    }
    if (popup) popup.hidden = true;
  }

  function hideInactivePopup() {
    if (active && (!active.isConnected || active.closest('[hidden]'))) hide();
  }

  function scheduleHide(node = active) {
    if (!active || node !== active) return;
    cancelHide();
    hideTimer = setTimeout(() => {
      hideTimer = null;
      if (active !== node) return;
      if (pointerOnTrigger || pointerOnPopup || isFocusWithinActive()) return;
      hide();
    }, HIDE_DELAY_MS);
  }

  function closeAndRestoreFocus() {
    const trigger = active;
    hide();
    if (trigger && trigger.isConnected) {
      suppressFocusShow = trigger;
      trigger.focus();
      suppressFocusShow = null;
    }
  }

  function findNextTabbable(trigger) {
    const doc = trigger.ownerDocument;
    const selector = 'a[href],button:not([disabled]),input:not([disabled]):not([type="hidden"]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';
    const candidates = [...doc.querySelectorAll(selector)].filter(el => {
      if (el === trigger) return true;
      if (popup && popup.contains(el)) return false;
      if (el.closest('[hidden],[inert]')) return false;
      const style = root.getComputedStyle?.(el);
      if (style && (style.visibility === 'hidden' || style.display === 'none')) return false;
      return el.getClientRects().length > 0;
    });
    const index = candidates.indexOf(trigger);
    if (index < 0 || index + 1 >= candidates.length) return null;
    return candidates[index + 1];
  }

  function ensurePopup(doc) {
    if (popup && popup.ownerDocument === doc) return;
    popup = element(doc, 'div', 'score-popup');
    popup.id = 'device-score-tooltip';
    popup.setAttribute('role', 'dialog');
    popup.setAttribute('aria-labelledby', 'device-score-tooltip-title');
    popup.hidden = true;
    popup.addEventListener('pointerenter', event => {
      if (event.pointerType === 'touch') return;
      pointerOnPopup = true;
      cancelHide();
    });
    popup.addEventListener('pointerleave', event => {
      if (event.pointerType === 'touch') return;
      pointerOnPopup = false;
      if (!pointerOnTrigger && !isFocusWithinActive()) {
        scheduleHide();
      }
    });
    popup.addEventListener('focusin', () => {
      cancelHide();
    });
    popup.addEventListener('focusout', event => {
      const next = event.relatedTarget;
      if (next && (next === active || popup.contains(next))) return;
      if (!pointerOnTrigger && !pointerOnPopup) {
        hide();
      }
    });
    popup.addEventListener('keydown', event => {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        closeAndRestoreFocus();
        return;
      }
      if (event.key === 'Tab' && !event.altKey && !event.ctrlKey && !event.metaKey) {
        if (event.shiftKey) {
          if (active && active.isConnected) {
            event.preventDefault();
            active.focus();
          }
          return;
        }
        const trigger = active;
        hide();
        if (trigger && trigger.isConnected) {
          const next = findNextTabbable(trigger);
          if (next) {
            event.preventDefault();
            next.focus();
          } else {
            suppressFocusShow = trigger;
            trigger.focus();
            suppressFocusShow = null;
          }
        }
      }
    });
    doc.body.append(popup);
  }

  function positionPopup(node) {
    if (!popup || popup.hidden || !node || !node.isConnected) return;
    const anchor = node.getBoundingClientRect();
    const { width } = popup.getBoundingClientRect();
    const openToLeft = node.classList.contains('score-stamp-list') && anchor.left >= width + 16;
    popup.classList.toggle('score-popup-list-side', openToLeft);
    const { height } = popup.getBoundingClientRect();
    if (openToLeft) {
      const centeredTop = anchor.top + (anchor.height - height) / 2;
      const top = Math.max(8, Math.min(centeredTop, root.innerHeight - height - 8));
      popup.style.left = anchor.left - width - 6 + 'px';
      popup.style.top = top + 'px';
      return;
    }
    const left = Math.max(8, Math.min(anchor.right - width, root.innerWidth - width - 8));
    const top = anchor.bottom + height + 8 <= root.innerHeight
      ? anchor.bottom + 6
      : Math.max(8, anchor.top - height - 6);
    popup.style.left = left + 'px';
    popup.style.top = top + 'px';
  }

  function show(node) {
    if (!node.isConnected) return;
    const doc = node.ownerDocument;
    const current = attached.get(node);
    if (!current) return;
    const refreshing = active === node && popup && !popup.hidden;
    const wasFocusInPopup = refreshing && popup.contains(doc.activeElement);
    const prevOnTrigger = refreshing ? pointerOnTrigger : false;
    const prevOnPopup = refreshing ? pointerOnPopup : false;
    if (!refreshing) {
      hide();
    }
    ensurePopup(doc);
    popup.replaceChildren(breakdown(doc, current.model, current.type, 'tip'));
    popup.hidden = false;
    positionPopup(node);
    active = node;
    shownAt = root.performance ? root.performance.now() : Date.now();
    pointerOnTrigger = prevOnTrigger;
    pointerOnPopup = prevOnPopup;
    node.setAttribute('aria-controls', popup.id);
    node.setAttribute('aria-expanded', 'true');
    if (wasFocusInPopup) {
      popup.querySelector('.score-tip-link')?.focus();
    }
  }

  function attachTip(node) {
    node.setAttribute('aria-haspopup', 'dialog');
    node.setAttribute('aria-expanded', 'false');
    node.addEventListener('pointerenter', event => {
      if (event.pointerType === 'touch' || !root.matchMedia('(hover:hover)').matches) return;
      cancelHide();
      if (active === node && popup && !popup.hidden) {
        pointerOnTrigger = true;
        return;
      }
      show(node);
      pointerOnTrigger = true;
    });
    node.addEventListener('pointerleave', event => {
      if (event.pointerType === 'touch') return;
      if (active !== node) return;
      pointerOnTrigger = false;
      if (!pointerOnPopup && !isFocusWithinActive()) {
        scheduleHide(node);
      }
    });
    node.addEventListener('focus', () => {
      if (suppressFocusShow === node) {
        suppressFocusShow = null;
        return;
      }
      if (active === node && popup && !popup.hidden) {
        cancelHide();
        return;
      }
      if (node.matches(':focus-visible')) show(node);
    });
    node.addEventListener('blur', event => {
      if (active !== node) return;
      const next = event.relatedTarget;
      if (next && popup && popup.contains(next)) return;
      if (!pointerOnTrigger && !pointerOnPopup) {
        hide();
      }
    });
    node.addEventListener('keydown', event => {
      if (active !== node || !popup || popup.hidden) return;
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        closeAndRestoreFocus();
        return;
      }
      if (event.key === 'Tab' && !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey) {
        const actionBtn = popup.querySelector('.score-tip-link');
        if (actionBtn) {
          event.preventDefault();
          actionBtn.focus();
        }
      }
    });
    node.addEventListener('click', hide);
  }

  function stamp(doc, size, open){
    const slot = element(doc,'span','score-slot score-slot-'+size);
    const button = element(doc,'button','score-stamp score-stamp-'+size);
    button.type = 'button';
    attachTip(button);
    button.addEventListener('click',()=>open(button));
    slot.append(button);
    return {slot,button,update(model){
      if(attached.get(button)?.model===model && button.firstChild) return;
      attached.set(button,{model,type:'overall',open});
      const score = model?.overall;
      const tier = shown(score)?score.grade:'';
      if(button.dataset.tier !== (tier||'none')){
        button.dataset.tier = tier || 'none';
        button.replaceChildren(art(doc,tier));
      }
      button.setAttribute('aria-label','综合评分 '+(tier?tier+' '+format(score.score)+' 分':'数据不足')+'，点击查看详情');
      if(active===button) show(button);
    }};
  }

  function networkBadge(node, model){
    if(attached.get(node)?.model===model && node.firstChild) return;
    if(!attached.has(node)) attachTip(node);
    attached.set(node,{model,type:'network',open:null});
    const score = model?.network;
    const doc = node.ownerDocument;
    if(shown(score)){
      const tier = element(doc,'span','score-inline-tier',score.grade);
      tier.dataset.tier = score.grade;
      const val = element(doc,'span','score-inline-val',format(score.score));
      node.replaceChildren(tier, val);
      node.dataset.tier = score.grade;
      node.setAttribute('aria-label','网络评分 '+score.grade+' · '+format(score.score)+' 分');
    }else{
      node.textContent = '数据不足';
      delete node.dataset.tier;
      node.setAttribute('aria-label','网络评分 数据不足');
    }
    if(active===node) show(node);
  }

  function forAgent(agent){
    if(agent?.disabled_at || agent?.status==='paused') return paused;
    return items[agent?.agent_id];
  }

  function setOverflow(node, model){
    const large = ['S','SS','SSS'].includes(model?.overall?.grade);
    if(node.dataset.scoreLarge===String(large)) return;
    node.dataset.scoreLarge = large;
    if(large && overflowObserver){
      overflowObserver.observe(node);
    }else{
      overflowObserver?.unobserve(node);
      node.dataset.scoreOverflow = large;
    }
  }

  function restore(snapshot){
    if(!snapshot?.computed_at||computedAt>=snapshot.computed_at)return false;
    items=snapshot.items||{};
    computedAt=snapshot.computed_at;
    return true;
  }
  async function refresh(read, changed, onData){
    if(request || performance.now()<nextRead) return;
    request = new AbortController();
    nextRead = performance.now()+30000;
    try{
      const snapshot = await read('/api/v1/web/scores',request.signal);
      if(!snapshot.computed_at) return;
      const untilRefresh = snapshot.computed_at+refreshInterval-(snapshot.server_now||Date.now());
      nextRead = performance.now()+Math.max(30000,Math.min(refreshInterval,untilRefresh+1000));
      onData?.(snapshot);
      if(restore(snapshot)) changed();
    }catch{
      // Retry after the same delay if the panel is still open.
    }finally{
      request = null;
    }
  }

  root.addEventListener?.('scroll',event=>{
    if (event.target === popup) return;
    const now = root.performance ? root.performance.now() : Date.now();
    if (active && popup && !popup.hidden && isFocusWithinActive() && now - shownAt < 120) {
      positionPopup(active);
    } else {
      hide();
    }
    const page=root.document.documentElement;
    if(!page.classList.contains('score-scrolling')) page.classList.add('score-scrolling');
    clearTimeout(scrollIdle);
    scrollIdle=setTimeout(()=>page.classList.remove('score-scrolling'),120);
  },{capture:true,passive:true});
  root.addEventListener?.('keydown', event => {
    if (event.key !== 'Escape' || !active || !popup || popup.hidden) return;
    const doc = active.ownerDocument;
    if (doc.activeElement === active || popup.contains(doc.activeElement)) {
      event.preventDefault();
      event.stopPropagation();
      closeAndRestoreFocus();
    } else {
      hide();
    }
  });
  root.addEventListener?.('resize',hide);
  root.addEventListener?.('pagehide',()=>{request?.abort();hide();});
  root.DeviceScores = {stamp,isHighValue,valueMedalTip,networkBadge,forAgent,refresh,restore,setOverflow,hideInactivePopup,unobserve:node=>overflowObserver?.unobserve(node),version:()=>computedAt,
    details:(doc,model)=>breakdown(doc,model,'overall','detail')};
})(globalThis);
