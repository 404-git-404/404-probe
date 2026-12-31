/* Mobile outbounds list and exit picker sheet (<= 44rem). Reuses Selector switch & delay logic. */
(function (root) {
  'use strict';
  const Selector = root.Selector;
  const M = root.DashboardModel;
  const CHEVRON_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m9 5 7 7-7 7"/></svg>';
  const collator = new Intl.Collator('zh-CN');

  function create({
    document: doc = root.document,
    host = doc.getElementById('m-outbounds-page'),
    sheet = doc.getElementById('m-sheet-ob'),
    selectorController,
    agentState,
    mobileUI,
    read,
    fetcher = (...args) => root.fetch(...args),
    csrf = () => '',
    unauthorized = () => {},
    snapshot = null,
    onSwitched = () => {},
    countryMark = null,
  } = {}) {
    if (!host || !sheet || !selectorController || !Selector) {
      return {show() {}, update() {}, refresh() {}, count: () => 0, close() {}};
    }

    const delayTester = Selector.createDelayTester({fetcher, csrf, unauthorized});
    let visible = false;
    let focusAgentID = '';
    let lastAgents = new Map();
    let lastModelList = null;
    let activeCardCount = 0;
    let lastListKey = '';
    let activePick = null; // {agentID, groupName}
    let delayResults = new Map(); // choiceName -> {state, ms?, text}
    let delayError = null; // {tone, text}
    let graphNodes = new Map(); // choiceName -> {type, current, delay_ms}
    let graphController = null;
    let switching = false;

    const el = (tag, cls, text) => {
      const node = doc.createElement(tag);
      if (cls) node.className = cls;
      if (text != null) node.textContent = text;
      return node;
    };
    const chevron = () => {
      const wrap = doc.createElement('span');
      wrap.innerHTML = CHEVRON_SVG;
      return wrap.firstElementChild;
    };

    function activeSnapshot() {
      return snapshot || root.DashboardSnapshot || null;
    }
    function isStaleSnapshot() {
      return Boolean(activeSnapshot()?.stale?.());
    }

    function classifyAgent(agent) {
      const out = agent?.outbounds;
      const selectors = Array.isArray(out?.selectors) ? out.selectors : [];
      const lc = M.lifecycle(agent);
      if (lc === 'revoked') return {kind: 'skip'};
      const configured = Boolean(out?.configured || selectors.length > 0 || out?.status === 'auth_required' || out?.status === 'error');
      if (!configured || out?.status === 'not_detected') {
        return {kind: 'none'};
      }
      // Check blocking reasons without failing on missing CSRF during initial render.
      const reason = Selector.reason(agent, '1');
      if (reason) {
        let tone = 'muted';
        if (lc === 'offline') tone = 'danger';
        else if (out?.status === 'auth_required' || out?.stale || out?.available === false) tone = 'warn';
        return {kind: 'blocked', reason, tone, selectors};
      }
      if (!selectors.length) {
        return {kind: 'none'};
      }
      return {kind: 'active', selectors};
    }

    function orderedAgents() {
      const source = Array.isArray(lastModelList) ? lastModelList : [...lastAgents.values()];
      return source
        .filter(a => a && !a.revoked)
        .slice()
        .sort((a, b) => collator.compare(a.name || '', b.name || '') || a.agent_id.localeCompare(b.agent_id));
    }

    function closeSheet() {
      delayTester.stop();
      graphController?.abort();
      graphController = null;
      if (activePick) {
        selectorController.close(activePick.agentID);
        activePick = null;
      }
      delayResults = new Map();
      delayError = null;
      graphNodes = new Map();
      switching = false;
    }

    async function loadGraphHints(agentID) {
      if (!read || isStaleSnapshot()) return;
      graphController?.abort();
      const controller = new AbortController();
      graphController = controller;
      try {
        const res = await read(`/api/v1/web/agents/${encodeURIComponent(agentID)}/outbound-graph`, controller.signal);
        if (controller.signal.aborted || activePick?.agentID !== agentID) return;
        const nodes = new Map();
        for (const n of Array.isArray(res?.graph?.nodes) ? res.graph.nodes : []) {
          if (n && typeof n.name === 'string') nodes.set(n.name, n);
        }
        graphNodes = nodes;
        paintSheet();
      } catch {
        // Fallback cleanly to agent.outbounds.selectors when graph API is unavailable.
      }
    }

    function openPicker(agentID, groupName) {
      const agent = lastAgents.get(agentID);
      if (!agent) return;
      const cls = classifyAgent(agent);
      if (cls.kind !== 'active') return;
      closeSheet();
      activePick = {agentID, groupName};
      delayResults = new Map();
      delayError = null;
      graphNodes = new Map();
      const groupState = selectorController.group(agentID, groupName);
      groupState.draft = null;
      selectorController.open(agentID);
      if (!isStaleSnapshot()) {
        void selectorController.recover(agentID, read);
        void loadGraphHints(agentID);
      }
      paintSheet();
      mobileUI?.openSheet(sheet, () => closeSheet());
    }

    function formatChoiceDelay(choiceName) {
      const tested = delayResults.get(choiceName);
      if (tested) {
        return {text: tested.text, tone: tested.state === 'error' || tested.state === 'failed' ? 'bad' : ''};
      }
      const node = graphNodes.get(choiceName);
      if (node && typeof node.delay_ms === 'number' && Number.isFinite(node.delay_ms)) {
        return node.delay_ms === 0 ? {text: '超时', tone: 'bad'} : {text: `${Math.round(node.delay_ms)} ms`, tone: ''};
      }
      return {text: '', tone: ''};
    }

    function paintSheet() {
      if (!activePick) return;
      const {agentID, groupName} = activePick;
      const agent = lastAgents.get(agentID);
      const selector = agent?.outbounds?.selectors?.find(s => s.name === groupName);
      if (!agent || !selector) {
        mobileUI?.closeSheets();
        return;
      }

      const m = selectorController.model(agentID);
      const g = selectorController.group(agentID, groupName);
      const stale = isStaleSnapshot();
      const blockedReason = Selector.reason(agent, csrf()) || (agentState?.blocked(agentID) ? '设备操作中' : '');
      const choices = Array.isArray(selector.choices) ? selector.choices : [];
      const pick = g.draft ?? selector.current;
      const busySwitch = Boolean(m.active || switching);
      const testing = delayTester.active();
      const status = g.feedback || g.recovered;

      const bodyEl = sheet.querySelector('.m-sheet-body');
      const savedScroll = bodyEl ? bodyEl.scrollTop : 0;

      const h3 = el('h3', '', groupName);
      const sub = el('div', 'm-sub', `${agent.name || agent.state?.hostname || '未命名设备'} · 现在走「${selector.current || '—'}」`);

      const msgNodes = [];
      const pushMsg = (text, tone) => {
        if (!text) return;
        const box = el('div', 'm-ob-msg', text);
        box.dataset.tone = tone;
        if (tone === 'error') box.setAttribute('role', 'alert');
        else box.setAttribute('role', 'status');
        msgNodes.push(box);
      };
      if (stale) pushMsg('正在获取最新状态，连上后可切换', 'warn');
      else if (blockedReason) pushMsg(blockedReason, 'error');
      else if (status && !status.pending) {
        pushMsg(status.message, status.error ? 'error' : status.uncertain ? 'warn' : 'ok');
      } else if (m.recoveryMessage) {
        pushMsg(m.recoveryMessage, 'warn');
      }
      if (delayError) pushMsg(delayError.text, delayError.tone);

      const listBody = el('div', 'm-sheet-body');
      listBody.setAttribute('role', 'radiogroup');
      listBody.setAttribute('aria-label', `${groupName} 出口列表`);
      for (const choice of choices) {
        const row = el('button', 'm-ex');
        row.type = 'button';
        row.setAttribute('role', 'radio');
        row.setAttribute('aria-checked', String(choice === pick));
        row.dataset.mChoice = choice;
        row.disabled = busySwitch;

        const radio = el('i');
        radio.setAttribute('aria-hidden', 'true');
        const labelB = el('b', '', choice);
        const node = graphNodes.get(choice);
        if (node && node.type === 'urltest' && node.current) {
          labelB.append(el('small', '', `现在是 ${node.current}`));
        }
        const delayInfo = formatChoiceDelay(choice);
        const delaySpan = el('span', '', delayInfo.text);
        if (delayInfo.tone) delaySpan.dataset.tone = delayInfo.tone;

        row.append(radio, labelB, delaySpan);
        row.addEventListener('click', () => {
          if (busySwitch) return;
          delayError = null;
          selectorController.draft(agentID, groupName, choice);
        });
        listBody.append(row);
      }

      const foot = el('div', 'm-sheet-foot');
      const testBtn = el('button', 'm-btn', testing ? '测试中…' : '测试延迟');
      testBtn.type = 'button';
      testBtn.dataset.mObTest = '1';
      testBtn.disabled = Boolean(testing || busySwitch || stale || blockedReason || !choices.length);
      testBtn.addEventListener('click', () => {
        if (isStaleSnapshot()) {
          activeSnapshot()?.guard?.(() => testBtn.click());
          return;
        }
        delayError = null;
        delayTester.start(agentID, choices, {
          onResult(name, result) {
            if (result) delayResults.set(name, result);
            else delayResults.delete(name);
            paintSheet();
          },
          onError(code, message) {
            delayError = {tone: code === 'delay_running' || code === 'unsupported' ? 'warn' : 'error', text: message};
            paintSheet();
          },
          onDone() {
            paintSheet();
          },
        });
        paintSheet();
      });

      const canSwitch = Boolean(
        !busySwitch && !stale && !blockedReason && !m.inspection && !m.recoveryIncomplete && !g.remotePending &&
        choices.includes(pick) && pick !== selector.current
      );
      const swLabel = busySwitch ? '正在切换…'
        : m.inspection ? '正在核对…'
        : pick === selector.current ? '选择一个出口'
        : `切换到 ${pick}`;
      const swBtn = el('button', 'm-btn primary', swLabel);
      swBtn.type = 'button';
      swBtn.dataset.mObSwitch = '1';
      swBtn.dataset.switchExit = '1';
      swBtn.disabled = !canSwitch;
      swBtn.addEventListener('click', async () => {
        if (isStaleSnapshot()) {
          activeSnapshot()?.guard?.(() => swBtn.click());
          return;
        }
        if (!canSwitch) return;
        delayError = null;
        switching = true;
        paintSheet();
        const ok = await selectorController.submit(agentID, groupName, pick);
        switching = false;
        if (ok) {
          onSwitched(agentID);
          if (activePick?.agentID === agentID && activePick?.groupName === groupName) {
            mobileUI?.closeSheets();
          }
          paintList(true);
        } else {
          paintSheet();
        }
      });

      foot.append(testBtn, swBtn);
      sheet.replaceChildren(h3, sub, ...msgNodes, listBody, foot);
      if (savedScroll) listBody.scrollTop = savedScroll;
    }

    function paintList(force = false) {
      const items = orderedAgents();
      const cards = [];
      let noGroupCount = 0;
      for (const agent of items) {
        const cls = classifyAgent(agent);
        if (cls.kind === 'skip') continue;
        if (cls.kind === 'none') {
          noGroupCount++;
          continue;
        }
        cards.push({agent, cls});
      }
      activeCardCount = cards.length;
      if (!visible) return activeCardCount;

      const key = JSON.stringify([
        cards.map(({agent, cls}) => [
          agent.agent_id, agent.name, agent.country_code, agent.country_source, agent.country_lookup_enabled,
          M.lifecycle(agent), cls.kind, cls.reason || '', cls.tone || '',
          (cls.selectors || []).map(s => [s.name, s.current]),
        ]),
        noGroupCount,
        focusAgentID,
      ]);
      if (!force && key === lastListKey) return activeCardCount;
      lastListKey = key;

      const list = el('div', 'm-list');
      for (const {agent, cls} of cards) {
        const box = el('section', 'm-box');
        box.dataset.agentId = agent.agent_id;
        const head = el('div', 'm-box-h');
        const dot = el('i', 'compact-dot');
        dot.dataset.state = M.lifecycle(agent);
        dot.setAttribute('aria-hidden', 'true');
        head.append(dot);
        if (agent.country_lookup_enabled !== false && typeof countryMark === 'function') {
          head.append(countryMark(agent.country_code, agent.country_source, true));
        }
        head.append(el('span', 'm-box-title', agent.name || agent.state?.hostname || '未命名设备'));
        box.append(head);

        if (cls.kind === 'active') {
          for (const sel of cls.selectors) {
            const row = el('button', 'm-row');
            row.type = 'button';
            row.dataset.mObAgent = agent.agent_id;
            row.dataset.mObGroup = sel.name;
            const left = el('span');
            left.append(el('i', '', sel.name));
            row.append(left, el('b', '', sel.current || '—'), chevron());
            row.addEventListener('click', () => openPicker(agent.agent_id, sel.name));
            box.append(row);
          }
        } else {
          const reasonRow = el('div', 'm-row is-reason', cls.reason);
          reasonRow.dataset.tone = cls.tone;
          box.append(reasonRow);
          for (const sel of cls.selectors || []) {
            const row = el('button', 'm-row is-disabled');
            row.type = 'button';
            row.disabled = true;
            const left = el('span');
            left.append(el('i', '', sel.name));
            row.append(left, el('b', '', sel.current || '—'));
            box.append(row);
          }
        }
        list.append(box);
      }

      if (!cards.length && !noGroupCount) {
        list.append(el('div', 'empty', lastAgents.size ? '没有符合筛选的设备' : '还没有设备'));
      }
      if (noGroupCount > 0) {
        list.append(el('div', 'm-fold', `${noGroupCount} 台没有出站分组`));
      }

      host.replaceChildren(list);

      if (focusAgentID) {
        const target = host.querySelector(`[data-agent-id="${CSS.escape(focusAgentID)}"]`);
        if (target) {
          focusAgentID = '';
          target.scrollIntoView?.({block: 'nearest'});
        }
      }
      return activeCardCount;
    }

    function show(agentID) {
      const nextVisible = agentID !== null && agentID !== undefined;
      if (!nextVisible) {
        visible = false;
        focusAgentID = '';
        if (activePick) mobileUI?.closeSheets();
        return;
      }
      visible = true;
      focusAgentID = agentID || '';
      paintList(true);
    }

    function update(agents, modelList = null) {
      lastAgents = agents || new Map();
      lastModelList = modelList;
      const count = paintList(false);
      if (activePick) paintSheet();
      return count;
    }

    function refresh(agentID) {
      if (activePick?.agentID === agentID) paintSheet();
      if (visible) paintList(false);
    }

    return {
      show,
      update,
      refresh,
      count: () => activeCardCount,
      close() {
        visible = false;
        closeSheet();
      },
    };
  }

  root.MobileOutbounds = {create};
})(globalThis);
