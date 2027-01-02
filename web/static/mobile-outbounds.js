/* Mobile outbounds list and exit picker sheet (<= 44rem). Reuses Selector switch & delay logic. */
(function (root) {
'use strict';
const Selector = root.Selector;
const M = root.DashboardModel;
const CHEVRON_SVG = '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m9 5 7 7-7 7"/></svg>';
const collator = new Intl.Collator('zh-CN');
const RECOVERY_RETRY_MS = 5000;
const RECOVERY_RETRY_MSG = '暂时查不到切换状态，稍后自动重试';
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
tablet = () => false,
phone = () => false,
onOpenCanvas = () => {},
} = {}) {
if (!host || !sheet || !selectorController || !Selector) {
return {show() {}, update() {}, refresh() {}, count: () => 0, close() {}};
}
const delayTester = Selector.createDelayTester({fetcher, csrf, unauthorized});
const detailTester = Selector.createDelayTester({fetcher, csrf, unauthorized});
let detailID = '', detailRead, detailGraph, detailError = '', detailResults = new Map(), detailRunning = false;
const listGuard = root.MobileUI?.createPressGuard?.(host, {document: doc}) || {defer: () => false, close() {}};
const sheetGuard = root.MobileUI?.createPressGuard?.(sheet, {document: doc}) || {defer: () => false, close() {}};
let visible = false;
let focusAgentID = '';
let lastAgents = new Map();
let lastModelList = null;
let lastSections = null;
let activeCardCount = 0;
let lastListKey = '';
let activePick = null; // {agentID, groupName, session, recoveredLive}
let sheetSession = 0;
let activeSession = 0;
let switchingSession = 0;
let sheetView = null; // persistent DOM refs for open sheet to avoid swallowing clicks on live updates
let delayResults = new Map(); // choiceName -> {state, ms?, text}
let delayError = null; // {tone, text}
let graphNodes = new Map(); // choiceName -> {type, current, delay_ms}
let graphController = null;
let recoveryRetryTimer = 0;
const isCurrentSession = session => activePick !== null && activeSession === session;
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
const setText = (node, value) => {
const next = value == null ? '' : String(value);
if (node.textContent !== next) node.textContent = next;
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
if (Array.isArray(lastModelList)) {
return lastModelList.filter(a => a && !a.revoked);
}
return [...lastAgents.values()]
.filter(a => a && !a.revoked)
.sort((a, b) => collator.compare(a.name || '', b.name || '') || a.agent_id.localeCompare(b.agent_id));
}
function stopRecoveryRetry() {
if (recoveryRetryTimer) {
clearTimeout(recoveryRetryTimer);
recoveryRetryTimer = 0;
}
}
function canRetryRecovery() {
if (!activePick || isStaleSnapshot() || doc.hidden) return false;
const {agentID} = activePick;
if (!lastAgents.has(agentID) || agentState?.blocked(agentID)) return false;
const m = selectorController.model(agentID);
return Boolean(m.recoveryIncomplete && !m.inspection);
}
async function runRecovery(agentID, session) {
if (!isCurrentSession(session) || isStaleSnapshot() || doc.hidden || agentState?.blocked(agentID)) return;
const m = selectorController.model(agentID);
if (m.inspection) return;
stopRecoveryRetry();
await selectorController.recover(agentID, read);
if (!isCurrentSession(session)) return;
if (!selectorController.model(agentID).recoveryIncomplete && !graphNodes.size) {
void loadGraphHints(agentID, session);
}
paintSheet();
}
function syncRecoveryRetry() {
if (!canRetryRecovery()) {
stopRecoveryRetry();
return;
}
if (recoveryRetryTimer) return;
const session = activeSession;
const agentID = activePick.agentID;
recoveryRetryTimer = setTimeout(() => {
recoveryRetryTimer = 0;
if (!isCurrentSession(session) || !canRetryRecovery()) return;
void runRecovery(agentID, session);
}, RECOVERY_RETRY_MS);
}
function onVisibilityChange() {
if (doc.hidden) stopRecoveryRetry();
else if (activePick) paintSheet();
}
doc.addEventListener('visibilitychange', onVisibilityChange);
function closeSheet() {
stopRecoveryRetry();
delayTester.stop();
graphController?.abort();
graphController = null;
activeSession = 0;
switchingSession = 0;
if (activePick) {
selectorController.close(activePick.agentID);
activePick = null;
}
sheetView = null;
delayResults = new Map();
delayError = null;
graphNodes = new Map();
}
async function loadGraphHints(agentID, session) {
if (!read || isStaleSnapshot() || !isCurrentSession(session)) return;
graphController?.abort();
const controller = new AbortController();
graphController = controller;
try {
const res = await read(`/api/v1/web/agents/${encodeURIComponent(agentID)}/outbound-graph`, controller.signal);
if (controller.signal.aborted || !isCurrentSession(session)) return;
const nodes = new Map();
for (const n of Array.isArray(res?.graph?.nodes) ? res.graph.nodes : []) {
if (n && typeof n.name === 'string') nodes.set(n.name, n);
}
graphNodes = nodes;
paintSheet();
} catch {
}
}
function ensureLiveReconciled() {
if (!activePick || activePick.recoveredLive || isStaleSnapshot() || doc.hidden) return;
if (agentState?.blocked(activePick.agentID)) return;
activePick.recoveredLive = true;
const {agentID, session} = activePick;
void runRecovery(agentID, session);
void loadGraphHints(agentID, session);
}
function openPicker(agentID, groupName, anchor) {
const agent = lastAgents.get(agentID);
if (!agent) return;
const cls = classifyAgent(agent);
if (cls.kind !== 'active') return;
closeSheet();
const session = ++sheetSession;
activeSession = session;
activePick = {agentID, groupName, session, recoveredLive: false};
delayResults = new Map();
delayError = null;
graphNodes = new Map();
const groupState = selectorController.group(agentID, groupName);
groupState.draft = null;
selectorController.open(agentID);
ensureLiveReconciled();
paintSheet();
mobileUI?.openSheet(sheet, () => closeSheet(), anchor);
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
function buildSheetView(agentID, groupName, choices) {
const h3 = el('h3', '', groupName);
const sub = el('div', 'm-sub', '');
const msgWrap = el('div', 'm-ob-msgs');
msgWrap.hidden = true;
const listBody = el('div', 'm-sheet-body');
listBody.setAttribute('role', 'radiogroup');
listBody.setAttribute('aria-label', `${groupName} 出口列表`);
const rows = new Map();
const view = {
key: JSON.stringify([agentID, groupName, choices]),
agentID,
groupName,
choices: choices.slice(),
h3,
sub,
msgWrap,
msgKey: '',
listBody,
rows,
testBtn: null,
swBtn: null,
busySwitch: false,
canSwitch: false,
pick: '',
};
for (const choice of choices) {
const row = el('button', 'm-ex');
row.type = 'button';
row.setAttribute('role', 'radio');
row.setAttribute('aria-checked', 'false');
row.dataset.mChoice = choice;
const radio = el('i');
radio.setAttribute('aria-hidden', 'true');
const labelB = el('b');
const nameText = doc.createTextNode(choice);
const subSmall = el('small', '', '');
subSmall.hidden = true;
labelB.append(nameText, subSmall);
const delaySpan = el('span', '', '');
row.append(radio, labelB, delaySpan);
row.addEventListener('click', () => {
if (view.busySwitch) return;
delayError = null;
selectorController.draft(view.agentID, view.groupName, choice);
});
listBody.append(row);
rows.set(choice, {row, subSmall, delaySpan});
}
const foot = el('div', 'm-sheet-foot');
const testBtn = el('button', 'm-btn', '测试延迟');
testBtn.type = 'button';
testBtn.dataset.mObTest = '1';
testBtn.addEventListener('click', () => {
if (isStaleSnapshot()) {
activeSnapshot()?.guard?.(() => testBtn.click());
return;
}
if (testBtn.disabled) return;
const session = activeSession;
delayError = null;
delayTester.start(view.agentID, view.choices, {
onResult(name, result) {
if (!isCurrentSession(session)) return;
if (result) delayResults.set(name, result);
else delayResults.delete(name);
paintSheet();
},
onError(code, message) {
if (!isCurrentSession(session)) return;
delayError = {tone: code === 'delay_running' || code === 'unsupported' ? 'warn' : 'error', text: message};
paintSheet();
},
onDone() {
if (!isCurrentSession(session)) return;
paintSheet();
},
});
paintSheet();
});
const swBtn = el('button', 'm-btn primary', '选择一个出口');
swBtn.type = 'button';
swBtn.dataset.mObSwitch = '1';
swBtn.dataset.switchExit = '1';
swBtn.addEventListener('click', async () => {
if (isStaleSnapshot()) {
activeSnapshot()?.guard?.(() => swBtn.click());
return;
}
if (!view.canSwitch) return;
const session = activeSession;
const targetPick = view.pick;
const targetAgent = view.agentID;
const targetGroup = view.groupName;
delayError = null;
switchingSession = session;
paintSheet();
const ok = await selectorController.submit(targetAgent, targetGroup, targetPick);
if (switchingSession === session) switchingSession = 0;
if (ok) {
onSwitched(targetAgent);
paintList(true);
if (isCurrentSession(session)) {
mobileUI?.closeSheets();
}
} else if (isCurrentSession(session)) {
paintSheet();
}
});
view.testBtn = testBtn;
view.swBtn = swBtn;
foot.append(testBtn, swBtn);
sheet.replaceChildren(h3, sub, msgWrap, listBody, foot);
return view;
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
const stale = isStaleSnapshot();
if (!stale && !activePick.recoveredLive) ensureLiveReconciled();
const m = selectorController.model(agentID);
const g = selectorController.group(agentID, groupName);
const blockedReason = Selector.reason(agent, csrf()) || (agentState?.blocked(agentID) ? '设备操作中' : '');
const choices = Array.isArray(selector.choices) ? selector.choices : [];
const pick = g.draft ?? selector.current;
const busySwitch = Boolean(m.active || (switchingSession !== 0 && switchingSession === activeSession));
const testing = delayTester.active();
const structKey = JSON.stringify([agentID, groupName, choices]);
if (!sheetView || sheetView.key !== structKey) {
if (sheetView && sheetGuard.defer(() => paintSheet())) return;
const prevScroll = sheetView?.listBody ? sheetView.listBody.scrollTop : 0;
sheetView = buildSheetView(agentID, groupName, choices);
if (prevScroll) sheetView.listBody.scrollTop = prevScroll;
}
sheetView.busySwitch = busySwitch;
sheetView.pick = pick;
setText(sheetView.sub, `${agent.name || agent.state?.hostname || '未命名设备'} · 现在走「${selector.current || '—'}」`);
const msgs = [];
if (stale) msgs.push(['正在获取最新状态，连上后可切换', 'warn']);
else if (blockedReason) msgs.push([blockedReason, 'error']);
else if (g.feedback && !g.feedback.pending && g.feedback.message) {
const text = g.feedback.detail ? `${g.feedback.message}（${g.feedback.detail}）` : g.feedback.message;
msgs.push([text, g.feedback.error ? 'error' : g.feedback.uncertain ? 'warn' : 'ok']);
} else if (g.recovered?.message) {
msgs.push([g.recovered.message, 'warn']);
} else if (m.recoveryIncomplete) {
msgs.push([RECOVERY_RETRY_MSG, 'warn']);
} else if (m.recoveryMessage) {
msgs.push([m.recoveryMessage, 'warn']);
}
if (delayError?.text) msgs.push([delayError.text, delayError.tone || 'error']);
const nextMsgKey = JSON.stringify(msgs);
if (nextMsgKey !== sheetView.msgKey) {
sheetView.msgKey = nextMsgKey;
sheetView.msgWrap.hidden = !msgs.length;
sheetView.msgWrap.replaceChildren(...msgs.map(([text, tone]) => {
const box = el('div', 'm-ob-msg', text);
box.dataset.tone = tone;
if (tone === 'error') box.setAttribute('role', 'alert');
else box.setAttribute('role', 'status');
return box;
}));
}
for (const choice of choices) {
const refs = sheetView.rows.get(choice);
if (!refs) continue;
const checked = String(choice === pick);
if (refs.row.getAttribute('aria-checked') !== checked) refs.row.setAttribute('aria-checked', checked);
if (refs.row.disabled !== busySwitch) refs.row.disabled = busySwitch;
const node = graphNodes.get(choice);
const subText = node && node.type === 'urltest' && node.current ? `现在是 ${node.current}` : '';
refs.subSmall.hidden = !subText;
if (subText) setText(refs.subSmall, subText);
const delayInfo = formatChoiceDelay(choice);
setText(refs.delaySpan, delayInfo.text);
if (delayInfo.tone) {
if (refs.delaySpan.dataset.tone !== delayInfo.tone) refs.delaySpan.dataset.tone = delayInfo.tone;
} else if (refs.delaySpan.dataset.tone) {
delete refs.delaySpan.dataset.tone;
}
}
setText(sheetView.testBtn, testing ? '测试中…' : '测试延迟');
sheetView.testBtn.disabled = Boolean(testing || busySwitch || stale || blockedReason || !choices.length);
const canSwitch = Boolean(
!busySwitch && !stale && !blockedReason && !m.inspection && !m.recoveryIncomplete && !g.remotePending &&
choices.includes(pick) && pick !== selector.current
);
sheetView.canSwitch = canSwitch;
const swLabel = busySwitch ? '正在切换…'
: m.inspection ? '正在核对…'
: pick === selector.current ? '选择一个出口'
: `切换到 ${pick}`;
setText(sheetView.swBtn, swLabel);
sheetView.swBtn.disabled = !canSwitch;
syncRecoveryRetry();
}
function syncDetail(id) {
detailRead?.abort();
detailTester.stop();
detailID = id;
detailGraph = null;
detailError = '';
detailResults = new Map();
detailRunning = false;
if (!id || !read || isStaleSnapshot()) return;
const controller = new AbortController();
detailRead = controller;
void read('/api/v1/web/agents/'+encodeURIComponent(id)+'/outbound-graph', controller.signal).then(data => {
if (controller.signal.aborted) return;
detailGraph = data;
paintList(true);
}).catch(() => {
if (controller.signal.aborted) return;
detailError = '读取出口失败';
paintList(true);
});
}
function renderDetail(agent, cls, box) {
const nodes = Array.isArray(detailGraph?.graph?.nodes) ? detailGraph.graph.nodes : [];
const groups = nodes.filter(node => node.type === 'selector' || node.type === 'urltest');
const targets = nodes.filter(node => !groups.includes(node) && !['direct','block','dns'].includes(node.type));
const section = el('section', 'm-box phone-exits');
const heading = el('div', 'm-box-h');
heading.append(el('strong', 'm-box-title', '全部出口'));
const test = el('button', 'phone-button', detailRunning ? '测试中…' : '测试全部');
test.type = 'button';
test.disabled = detailRunning || !targets.length || cls?.kind !== 'active';
test.addEventListener('click', () => {
detailRunning = true;
detailError = '';
detailTester.start(agent.agent_id, targets.map(node => node.name), {
onResult(name, result) {if (result) detailResults.set(name, result);paintList(true);},
onError(code, message) {detailError = message;},
onDone() {detailRunning = false;paintList(true);},
});
paintList(true);
});
heading.append(test);
section.append(heading);
if (detailError) {
const message = el('p', 'm-ob-msg', detailError);
message.setAttribute('role', 'status');
section.append(message);
}
for (const node of nodes.filter(node => !groups.includes(node))) {
const row = el('div', 'm-row'), label = el('span', '', node.name);
const used = groups.filter(group => (agent.outbounds?.selectors?.find(s => s.name === group.name)?.current || group.current) === node.name);
if (used.length) label.append(el('small', '', used.map(group => group.name).join(' · ')));
const value = detailResults.get(node.name)?.text || (node.delay_ms == null ? '—' : node.delay_ms+' ms');
row.append(label, el('b', '', value));
section.append(row);
}
if (!nodes.length && !detailError) section.append(el('p', 'm-fold',
detailGraph ? '暂无出口' : (isStaleSnapshot() ? '数据已过期' : '正在读取出口…')));
if (box) return [box, section];
return [el('p', 'm-fold', '没有出站分组'), section];
}
function paintList(force = false) {
const detail = phone() && detailID;
const detailAgent = detail ? lastAgents.get(detail) : null;
const items = detail ? (detailAgent ? [detailAgent] : []) : orderedAgents();
const cards = [];
let noGroupCount = 0;
for (const agent of items) {
const cls = classifyAgent(agent);
if (cls.kind === 'skip') continue;
if (cls.kind === 'none' || tablet() && !cls.selectors?.length) {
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
tablet(),
Boolean(detail), detailRunning, detailError, detailResults.size,
lastSections?.map(g => [g.id, g.name, g.items.map(a => a.agent_id)]),
]);
if (!force && key === lastListKey) return activeCardCount;
if (listGuard.defer(() => paintList(force))) return activeCardCount;
lastListKey = key;
const list = el('div', 'm-list');
const boxes = new Map();
for (const {agent, cls} of cards) {
const box = el('section', 'm-box');
box.dataset.agentId = agent.agent_id;
const head = el(tablet() || phone() && !detail ? 'button' : 'div', 'm-box-h');
if (head.tagName === 'BUTTON') {
head.type = 'button';
head.addEventListener('click', () => {
doc.dispatchEvent(new Event(tablet()?'tablet:select-device':'phone:select-device'));
onOpenCanvas(agent.agent_id);
});
}
const dot = el('i', 'compact-dot');
dot.dataset.state = M.lifecycle(agent);
dot.setAttribute('aria-hidden', 'true');
head.append(dot);
if (agent.country_lookup_enabled !== false && typeof countryMark === 'function') {
head.append(countryMark(agent.country_code, agent.country_source, true));
}
head.append(el('span', 'm-box-title', agent.name || agent.state?.hostname || '未命名设备'));
if (tablet()) head.append(el('small', 'tablet-outbound-link', '画布 ›'));
if (detail) head.replaceChildren(el('span', 'm-box-title', '出站分组'));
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
row.addEventListener('click', () => openPicker(agent.agent_id, sel.name, row));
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
boxes.set(agent.agent_id, box);
}
if (detail && detailAgent) {
list.append(...renderDetail(detailAgent, classifyAgent(detailAgent), boxes.get(detail)));
} else if (tablet() && lastSections) {
for (const group of lastSections) {
const items = group.items.map(a => boxes.get(a.agent_id)).filter(Boolean);
if (!items.length) continue;
const section = el('section', 'tablet-group');
const groupHead = el('h3', 'tablet-group-title', group.name + ' · ' + items.length + ' 台');
groupHead.hidden = group.id === '__all';
const grid = el('div', 'tablet-group-items');
grid.append(...items);section.append(groupHead, grid);list.append(section);
}
} else list.append(...boxes.values());
if (!cards.length && !noGroupCount) {
list.append(el('div', 'empty', lastAgents.size ? '没有符合筛选的设备' : '还没有设备'));
}
if (noGroupCount > 0 && !detail) {
list.append(el('div', 'm-fold', `${noGroupCount} 台没有出站分组`));
}
const scroll = host.closest('.tablet-body,.phone-body');
const offset = scroll?.scrollTop;
host.replaceChildren(list);
if (scroll) scroll.scrollTop = offset;
if (focusAgentID) {
const wantID = focusAgentID;
focusAgentID = '';
const scrollToTarget = () => {
if (!visible) return;
const target = host.querySelector(`[data-agent-id="${CSS.escape(wantID)}"]`) || host.querySelector('.m-fold');
if (target) {
target.scrollIntoView?.({block: 'start'});
}
};
if (typeof root.requestAnimationFrame === 'function') {
root.requestAnimationFrame(() => root.requestAnimationFrame(scrollToTarget));
} else {
scrollToTarget();
}
}
return activeCardCount;
}
function show(agentID) {
const nextVisible = agentID !== null && agentID !== undefined;
if (!nextVisible) {
visible = false;
focusAgentID = '';
if (detailID) syncDetail('');
if (activePick) mobileUI?.closeSheets();
return;
}
visible = true;
if (phone()) {
if (agentID !== detailID) syncDetail(agentID);
} else if (detailID) syncDetail('');
focusAgentID = phone() ? '' : agentID || '';
paintList(true);
}
function update(agents, modelList = null, sections = null) {
lastAgents = agents || new Map();
lastModelList = modelList;
lastSections = sections;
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
syncDetail('');
doc.removeEventListener('visibilitychange', onVisibilityChange);
listGuard.close();
sheetGuard.close();
closeSheet();
},
};
}
root.MobileOutbounds = {create};
})(globalThis);
