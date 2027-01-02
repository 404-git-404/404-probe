const container = document.querySelector('#agents');
const empty = document.querySelector('#empty');
const stream = document.querySelector('#stream');
const addAgentButton = document.querySelector('#add-agent');
const addAgentDialog = document.querySelector('#add-agent-dialog');
const addAgentCreate = document.querySelector('#add-agent-create');
const addAgentResult = document.querySelector('#add-agent-result');
const addAgentForm = document.querySelector('#add-agent-form');
const addAgentName = document.querySelector('#add-agent-name');
const addAgentSubmit = document.querySelector('#add-agent-submit');
const addAgentError = document.querySelector('#add-agent-error');
const createdInstallCommand = document.querySelector('#created-install-command');
const copyInstallCommand = document.querySelector('#copy-install-command');
const createdEnrollment = document.querySelector('#created-enrollment');
const removeAgentDialog = document.querySelector('#remove-agent-dialog');
const removeAgentForm = document.querySelector('#remove-agent-form');
const removeAgentName = document.querySelector('#remove-agent-name');
const removeAgentConfirm = document.querySelector('#remove-agent-confirm');
const removeAgentError = document.querySelector('#remove-agent-error');
const removeAgentDeleteDesc = document.querySelector('#remove-agent-delete-desc');
const removeAgentDeleteCmdBox = document.querySelector('#remove-agent-delete-cmd-box');
const removeAgentDeleteWarning = document.querySelector('#remove-agent-delete-warning');
const rebootAgentDialog = document.querySelector('#reboot-agent-dialog');
const rebootAgentForm = document.querySelector('#reboot-agent-form');
const rebootAgentConfirm = document.querySelector('#reboot-agent-confirm');
const rebootAgentError = document.querySelector('#reboot-agent-error');
const rebootAgentPVEWarning = document.querySelector('#reboot-agent-pve-warning');
const rebootAgentDesc = document.querySelector('#reboot-agent-desc');
let pendingRemoveAgentName = '';
let removeAgentBusy = false;
let rebootAgentBusy = false;
const reattachAgentDialog = document.querySelector('#reattach-agent-dialog');
const reattachBody = document.querySelector('#reattach-body');
const lifecycleToastsHost = document.querySelector('#lifecycle-toasts');
const deleteAgentOnlineMessage = '设备在线时不能删除。先在机器上卸载 Agent 或等它离线';
let permanentAgentRemoval = false;
let pendingDeleteMode = 'panel_only';
const serverVersion = document.querySelector('#server-version');
const upgradeAgentDialog = document.querySelector('#upgrade-agent-dialog');
const upgradeAgentForm = document.querySelector('#upgrade-agent-form');
const upgradeCurrentVersion = document.querySelector('#upgrade-current-version');
const upgradeTargetVersion = document.querySelector('#upgrade-target-version');
const upgradeAgentConfirm = document.querySelector('#upgrade-agent-confirm');
const upgradeAgentError = document.querySelector('#upgrade-agent-error');
const upgradeReleaseSelect = document.querySelector('#upgrade-release');
const upgradeReleaseReason = document.querySelector('#upgrade-release-reason');
const upgradeBetaLabel = document.querySelector('#upgrade-beta-label');
const upgradeBetaConfirm = document.querySelector('#upgrade-beta-confirm');
let upgradeReleaseTargets = [];
let upgradeCatalogController;
let upgradeCatalogGeneration = 0;
const planDialog = document.querySelector('#plan-dialog');
const planForm = document.querySelector('#plan-form');
const planAgentName = document.querySelector('#plan-agent-name');
const planTrafficEnabled = document.querySelector('#plan-traffic-enabled');
const planTrafficFields = document.querySelector('#plan-traffic-fields');
const planError = document.querySelector('#plan-error');
const addShell = DialogShell.attach(addAgentDialog,{title:'添加 Agent',onclose:clearEnrollmentDialog});
const upgradeShell = DialogShell.attach(upgradeAgentDialog,{size:'small',title:'升级 Agent'});
const removeShell = DialogShell.attach(removeAgentDialog,{size:'small',title:'撤销 Agent'});
const rebootShell = rebootAgentDialog ? DialogShell.attach(rebootAgentDialog,{size:'small',title:'重启设备',guard:false}) : null;
const reattachShell = reattachAgentDialog ? DialogShell.attach(reattachAgentDialog,{size:'medium',title:'重新接入',guard:false,onclose:()=>reattachController?.onClose()}) : null;
const agentState = AgentState.create();
const dashboardSnapshot = globalThis.DashboardSnapshot;
const dashboardTime = () => dashboardSnapshot?.time() ?? Date.now();
const monitorCoordinator = NetworkQualityCore.coordinator({batch: true});
const monitorFetcher = NetworkQualityCore.batchFetcher((...args) => fetch(...args));
// One copy of every device's network quality for all layouts; the cards only draw it.
const fleetData = FleetData.create({fetcher: monitorFetcher, family: id => networkQuality.familyOf(id), snapshot: dashboardSnapshot});
dashboardSnapshot?.setFleet(() => fleetData.record());
void dashboardSnapshot?.restoreFleet().then(record => {if (record) fleetData.restore(record);});
const networkQuality = NetworkQuality.create({csrf: () => mutationCSRFToken, coordinator: monitorCoordinator, fetcher: monitorFetcher, data: fleetData,
  onConfig: (id,config) => {latencyCharts.bindConfig(id,config);},
  onFamily: id => latencyCharts.familyChanged(id),
  onEditLibraryTarget: id => {
    if (deviceDetails?.snapshot?.().open) document.querySelector('#device-details')?.close?.();
    dashboardUI.openSettings('targets', () => {
      document.dispatchEvent(new CustomEvent('404-probe:edit-network-target', {detail: {id}}));
    });
  }});
const latencyCharts = LatencyMini.create({coordinator: monitorCoordinator, fetcher: monitorFetcher,
  family: id => networkQuality.familyOf(id), setFamily: (id,value) => networkQuality.setFamily(id,value), openSettings: (id,trigger) => networkQuality.openSettings(id,trigger)});
const trafficCharts = TrafficChart.create({coordinator: monitorCoordinator, fetcher: monitorFetcher});
const cardFaces = Card.createFaceStore();
const cardObservations = CardMetrics.createObserver();
const agents = agentState.agents;
let overviewReady = false;
let organizationController,expenseController;
let dialogAssetIntent=0;
document.addEventListener('dashboard:page',()=>{dialogAssetIntent++;});

function withPanelAssets(group, ready, restore) {
  if (!globalThis.PanelAssets) return ready();
  const intent=++dialogAssetIntent;
  const owner=[...document.querySelectorAll('dialog[open]')].at(-1);
  const host=owner||document.querySelector('#dashboard-main');
  return PanelAssets.run(group, ready, {host, restore, valid:()=>!suspended&&intent===dialogAssetIntent&&(!owner||owner.open)});
}
let mobileUI=null,tabletUI=null;
const dashboardUI=DashboardView.create({read:readJSON,onchange:()=>render(),onManage:(kind,trigger)=>organizationDialogs.openManage(kind,trigger),csrf:()=>mutationCSRFToken,unauthorized:()=>location.assign('/login'),serverNow:()=>dashboardData.serverNow(),displayNow:dashboardTime,onSwitched:id=>dashboardData.notify(id),
  createMobileOutbounds:()=>globalThis.MobileOutbounds?.create({
    document,selectorController,agentState,mobileUI:{
      openSheet:(...args)=>(tabletUI?.active()?tabletUI:mobileUI)?.openSheet(...args),
      closeSheets:()=>(tabletUI?.active()?tabletUI:mobileUI)?.closeSheets(),
    },read:readJSON,fetcher:(...args)=>fetch(...args),
    csrf:()=>mutationCSRFToken,unauthorized:()=>location.assign('/login'),snapshot:dashboardSnapshot,
    onSwitched:id=>dashboardData.notify(id),countryMark,tablet:()=>tabletUI?.active(),phone:()=>mobileUI?.active(),
    onOpenCanvas:id=>dashboardUI.openOutbounds(id),
  }),
});
const overview = Overview.create({preferences:dashboardUI.preferences,onfilter:key=>dashboardUI.apply(key),onexpense:trigger=>expenseDialog.open(trigger)});
const panelClock = globalThis.ClockWidget?.createPanelClock({doc:document,fetcher:(...args)=>fetch(...args),displayNow:dashboardTime,
  onCities:value=>dashboardSnapshot?.setClock(value),unauthorized:()=>location.assign(globalThis.ProbeBackupSettings?.loginURL?.()||'/login')});
mobileUI = globalThis.MobileUI?.create({
  document, dashboardUI,
  onManage:(kind,trigger)=>organizationDialogs.openManage(kind,trigger),
  onAddAgent:()=>openEnrollment(),
  onExpense:trigger=>expenseDialog.open(trigger),
  onUpgradeAll:()=>document.querySelector('#overview-upgrade-all')?.click(),
  countryMark,reasons:detailAttentionReasons,now:dashboardTime,clock:panelClock,
  read:readJSON,fleet:fleetData,family:id=>networkQuality.familyOf(id),onChange:()=>render(),
  onDetails:(id,tab,trigger,options)=>deviceDetails.open(id,tab,trigger,options),
  onCloseDetails:()=>deviceDetails.close({restoreFocus:false}),
  currentDetails:()=>deviceDetails.snapshot(),
}) || null;
function detailAttentionReasons(agent) {
  if (!agent) return [];
  const now = dashboardTime();
  const list = [], seen = new Set();
  const push = text => { if (text && !seen.has(text)) { seen.add(text); list.push(text); } };
  const f = DashboardModel.flags(agent, serverBuild, now);
  const diskAlert = DashboardModel.diskAlertState(agent, now);
  for (const ev of diskAlert.active) push(DashboardModel.diskEventHeadline(ev, agent, {active: true, now}));
  const capAlert = agent.resources?.disk_usage_alert;
  const capText = DashboardModel.diskUsageAlert(agent, now);
  if (capAlert && !DashboardModel.resourcesOld(agent, now)) {
    const pct = Number.isFinite(capAlert.percent) ? Math.round(capAlert.percent) : null;
    if (pct != null && capAlert.mount) push(`磁盘已用 ${pct}%（${capAlert.mount}）`);
    else if (capText) push(capText);
  } else if (f.resources && DashboardModel.resourcePercent(agent, 'disk_percent') >= 90) {
    push(`磁盘已用 ${Math.round(DashboardModel.resourcePercent(agent, 'disk_percent'))}%`);
  }
  if (f.resources && DashboardModel.resourcePercent(agent, 'cpu_percent') >= 90) {
    push(`CPU 使用率 ${Math.round(DashboardModel.resourcePercent(agent, 'cpu_percent'))}%`);
  }
  if (f.resources && DashboardModel.resourcePercent(agent, 'ram_percent') >= 90) {
    push(`内存使用率 ${Math.round(DashboardModel.resourcePercent(agent, 'ram_percent'))}%`);
  }
  if (f.network) push('网络质量告警');
  if (f.traffic && agent.plan?.quota_bytes > 0 && Number.isFinite(agent.plan?.usage_bytes)) {
    push(`套餐流量已用 ${Math.round(100 * agent.plan.usage_bytes / agent.plan.quota_bytes)}%`);
  }
  for (const [label] of DashboardModel.systemBadges(agent, false)) push(label);
  const lostDays = DashboardModel.lostContactDays(agent);
  if (lostDays != null) push(`已失联 ${lostDays} 天`);
  const lc = DashboardModel.lifecycle(agent);
  if (lc === 'offline' && !lostDays && !diskAlert.active.length) push('设备离线');
  const due = DashboardModel.renewal(agent, now);
  if (due.type === 'overdue') push(`续费已逾期 ${Math.abs(due.days || 0)} 天`);
  else if (due.type === 'due_soon' && Number.isInteger(due.days)) push(due.days === 0 ? '今天需要续费' : `${due.days} 天后续费`);
  return list;
}
function createTabletUI(){return globalThis.TabletUI?.create({
  dashboardUI, countryMark, reasons:detailAttentionReasons, now:dashboardTime, clock:panelClock,
  read:readJSON, fleet:fleetData, family: id => networkQuality.familyOf(id),
  onChange:()=>render(),
  onManage:(kind,trigger)=>organizationDialogs.openManage(kind,trigger),
  onAddAgent:()=>openEnrollment(),
  onExpense:trigger=>expenseDialog.open(trigger),
  onDetails:(id,tab,trigger,options)=>deviceDetails.open(id,tab,trigger,options),
  onCloseDetails:()=>deviceDetails.close({restoreFocus:false}),
  currentDetails:()=>deviceDetails.snapshot(),
});}
function detailBackLabel() {
  const cur = dashboardUI.page();
  if (cur === 'network' || cur.startsWith('network/')) return '网络';
  if (cur === 'outbounds' || cur.startsWith('outbounds/')) return '出站';
  if (cur === 'settings' || Object.hasOwn(globalThis.MobileUI?.SETTINGS_TITLES || {}, cur)) return '设置';
  return '设备';
}
const touchUI=()=>mobileUI?.active()?mobileUI:tabletUI?.active()?tabletUI:null;
let deviceDetailsController;
const createDeviceDetails = () => DeviceDetails.create({agents,coordinator:monitorCoordinator,fetcher:monitorFetcher,
  identity: agent => countryMark(agent?.country_code,agent?.country_source,agent?.country_lookup_enabled),
  management: agent => detailsFor(agent.agent_id)?.management,
  overview: agent => detailsFor(agent.agent_id)?.overview,
  upgradeTargets: id => loadDetailUpgradeTargets(id),
  attentionReasons: detailAttentionReasons,
  tabletOverview: agent=>touchUI()?.detailPane(agent),
  backLabel: detailBackLabel,
  isTargetCurrent: (kind, id) => dashboardUI.page() === `${kind}/${encodeURIComponent(id)}`,
  onNavigateNetwork: id => dashboardUI.openNetwork(id, {replace: !touchUI()}),
  onNavigateOutbounds: id => dashboardUI.openOutbounds(id, {replace: !touchUI()}),
  // Revealed IP addresses never outlive the dialog or a switch to another Agent.
  conceal: () => { resetDetailPoll(); securityBaselineFeedbackMap.clear(); for (const view of detailViews.values()) view.egressPanel?.conceal(); },
  onTabChange: resetDetailPoll,
  resourceFacts: agent => resourceFactsFor(agent).filter(row=>row[0]==='DISK'),
  hydrate: id => hydrateActiveDetail(id,{opening:true}), serverNow: () => dashboardData.serverNow(),
  acknowledgeSecurityBaseline: (id, digest) => acknowledgeSecurityBaseline(id, digest),
  securityBaselineFeedback: id => securityBaselineFeedback(id),
  readSecurityBaseline: id => readJSON(`/api/v1/web/agents/${encodeURIComponent(id)}/security-baseline`),
  acknowledgeDiskFault: agent => acknowledgeDiskFault(agent),
  diskAckError: agent => diskAckError(agent),
  readDiskEvents: id => readJSON(`/api/v1/web/agents/${encodeURIComponent(id)}/disk-events`),
  readOutages: id => readOverviewOutages(id),
  cachedOutages: id => overviewOutages.get(id)?.data,
  canEditDisk: agent => canEditAgentControl(agent, 'disk'),
  requestBenchmark: id => requestAgentBenchmark(id),
  openSystemUpdate: (agent, trigger) => openSingleSystemUpdate(agent, trigger),
  openReboot: (agent, trigger) => openRebootAgentDialog(agent, trigger),
  canWrite: agent => Boolean(mutationCSRFToken && agent && !agent.revoked && !agentState.blocked(agent.agent_id))});
const deviceDetails = {
  open(id,tab='overview',trigger,options) {
    const shell=touchUI();
    if(shell&&!options?.embedded){
      shell.openDevice(id,tab,trigger,options);
      return;
    }
    return withPanelAssets('details',()=>{
      if(!agents.has(id)||(options?.embedded&&(!touchUI()||dashboardUI.page()!=='device/'+encodeURIComponent(id))))return;
      if(options?.historyToken&&history.state?.mobileDetails?.token!==options.historyToken)return;
      deviceDetailsController ||= createDeviceDetails();
      deviceDetailsController.open(id,tab,trigger,options);
      if(tab==='overview'||tab==='management')hydrateActiveDetail(id,{opening:true});
      if(tab==='management'&&trigger?.closest('.banner-row')){
        requestAnimationFrame(()=>document.querySelector('[data-upgrade-region]')?.scrollIntoView({block:'center'}));
      }
    },{type:'details',id,tab,options});
  },
  close(options){deviceDetailsController?.close(options);},
  update(agent){deviceDetailsController?.update(agent);},
  sync(){deviceDetailsController?.sync();},
  shutdown(){deviceDetailsController?.shutdown();},
  snapshot(){return deviceDetailsController?.snapshot()||{open:false};},
};
function restoreMobileDetailsFromHistory() {
  if (suspended || !matchMedia('(max-width:44rem)').matches) return;
  const md = history.state?.mobileDetails;
  if (!md || typeof md !== 'object' || !md.id || !md.token) return;
  if (!agents.has(md.id)) return;
  const snap = deviceDetails.snapshot();
  if (snap.open && snap.id === md.id && snap.tab === (md.tab || 'overview')) return;
  void deviceDetails.open(md.id, md.tab || 'overview', null, {historyToken: md.token});
}
addEventListener('popstate', () => {
  if (!deviceDetailsController) restoreMobileDetailsFromHistory();
});
const revokedAgentIDs = agentState.revokedAgentIDs;
const selectorController = Selector.create({
  state: agentState, fetcher: (...args) => fetch(...args), csrf: () => mutationCSRFToken,
  unauthorized: () => location.assign('/login'), onchange: agentID => { selectorView.refresh(agentID); dashboardUI.refreshMobileOutbounds?.(agentID); },
});
const selectorView = Selector.view({
  controller: selectorController, state: agentState, csrf: () => mutationCSRFToken,
  onopen: agentID => { planRenewal?.close(); reconciliation.notify(agentID); selectorController.recover(agentID, readJSON); },
  onOpenCanvas: agentID => dashboardUI.openOutbounds(agentID),
});
const editingAgentNames = new Set();
const agentNameDrafts = new Map();
const agentNameEditGeneration = new Map();
const agentNameErrors = new Map();
const nameWriteControllers = new Map();
const countryWriteControllers = new Map();
const trafficResetRequests = new Map();
const trafficResetControllers = new Map();
const trafficResetFeedback = new Map();
const uncertainCountryRequests = new Map();
let planCountryPicker;
const planWriteControllers = new Map();
const agentActionErrors = new Map();
let planEditGeneration = 0;
let mutationCSRFToken = '';
let rememberedSession = false;
let removePasswordCheck;
let pendingRemoveAgentID = '';
let pendingRebootAgentID = '';
let pendingRebootAgentName = '';
let pendingUpgradeAgentID = '';
let pendingPlanAgentID = '';
let planQuotaSession;
let serverBuild = {version: 'unknown', upgrade_eligible: false};

const bytes = (value, rate = false, binary = false) => {
  let number = Number(value || 0);
  const units = binary ? ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'] : ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  const base = binary ? 1024 : 1000;
  let index = 0;
  while (number >= base && index < units.length - 1) {
    number /= base;
    index++;
  }
  return `${number.toFixed(index ? 1 : 0)} ${units[index]}${rate ? '/s' : ''}`;
};

const duration = value => {
  const seconds = Number(value || 0);
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor(seconds % 86400 / 3600);
  const minutes = Math.floor(seconds % 3600 / 60);
  return days ? `${days}天 ${hours}小时` : `${hours}小时 ${minutes}分`;
};

const seen = value => value ? new Date(value).toLocaleString() : '从未上报';
const pct = value => `${Number(value || 0).toFixed(1)}%`;
const upgradeHint = agent => AgentState.upgradeButtonHint(agent, serverBuild, agentState.busy(agent.agent_id, 'upgrade'));
function setUpgradeButtonTitle(button, agent) {
  if (agent?.server_local) { button.title = '随 Server 一起升级'; return; }
  const hint = upgradeHint(agent);
  const ineligible = AgentState.upgradeReasonDisplay({reason_code: 'server_build_ineligible'}, agent);
  if (hint && hint === ineligible) button.title = hint;
  else button.removeAttribute('title');
}
function formatManualInstallMessage(message) {
  if (!message) return '当前 Server 不能生成安装命令';
  if (/development or unverifiable build/i.test(message)) return '这个 Server 不是正式版，不能生成安装命令';
  return message;
}

let events = null;
const panelStatus = globalThis.PanelStatus?.create({
  doc: document,
  fetcher: (...args) => fetch(...args),
  onReconnect: () => { if (!suspended) connectEvents(); },
});

function observedFetch(url, options) {
  const method = (options?.method || 'GET').toUpperCase();
  if(url==='/api/v1/web/dashboard'&&dashboardSnapshot?.wantsFresh()){
    options={...options,headers:{...options?.headers,'X-404-Probe-Dashboard-Fresh':'1'}};
  }
  return fetch(url, options).then(response => {
    if (method === 'GET' || method === 'HEAD') panelStatus?.observeResponse(response);
    return response;
  });
}

async function readJSON(path, signal) {
  return AgentState.fetchJSON(path, {fetcher: observedFetch, signal, unauthorized: () => location.assign(globalThis.ProbeBackupSettings?.loginURL?.() || '/login')});
}

async function readOptionalJSON(path, signal) {
  return AgentState.fetchJSON(path, {fetcher: observedFetch, signal, optional: true, unauthorized: () => location.assign(globalThis.ProbeBackupSettings?.loginURL?.() || '/login')});
}

async function loadMutationSession() {
  try {
    const session = await readJSON('/api/v1/web/session');
    dashboardSnapshot?.onSession(session);
    mutationCSRFToken = session.csrf_token || '';
    rememberedSession = session.remembered === true;
    // Opened from the panel address, Agents still connect to the Agent address.
    for(const node of document.querySelectorAll('[data-agent-server]'))node.textContent=session.agent_origin||location.origin;
    serverBuild = await readJSON('/api/v1/web/version');
    serverVersion.textContent = serverBuild.version || 'unknown';
    dashboardSnapshot?.setVersion(serverBuild.version||'unknown');
    dashboardUI.updateVersion(serverBuild);
    addAgentButton.disabled = !mutationCSRFToken;
    render();
  } catch (error) {
    mutationCSRFToken = '';
    addAgentButton.disabled = true;
  }
}

function refreshUpgradeSelection() {
  const target = upgradeReleaseTargets[Number(upgradeReleaseSelect.value)];
  upgradeTargetVersion.textContent = target?.version || '—';
  AgentState.appendUpgradeReason(upgradeReleaseReason, target, serverBuild, agents.get(pendingUpgradeAgentID));
  upgradeBetaLabel.hidden = target?.channel !== 'beta';
  upgradeAgentConfirm.disabled = !target?.supported || (target.channel === 'beta' && !upgradeBetaConfirm.checked);
}
upgradeReleaseSelect.addEventListener('change', () => { upgradeBetaConfirm.checked = false; refreshUpgradeSelection(); });
upgradeBetaConfirm.addEventListener('change', refreshUpgradeSelection);

async function openUpgradeAgentDialog(agent) {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(()=>{const live=agents.get(agent.agent_id);if(live)return openUpgradeAgentDialog(live);});
  if (agent?.server_local) return;
  upgradeShell.heading('升级 Agent',agent.name);
  upgradeCatalogController?.abort();
  const generation = ++upgradeCatalogGeneration;
  const controller = new AbortController();
  upgradeCatalogController = controller;
  pendingUpgradeAgentID = agent.agent_id;
  upgradeCurrentVersion.textContent = agent.version || 'unknown';
  upgradeTargetVersion.textContent = '—';
  upgradeReleaseSelect.replaceChildren();
  upgradeReleaseTargets = [];
  upgradeReleaseReason.textContent = '正在读取升级状态…';
  upgradeReleaseSelect.disabled = true;
  upgradeBetaConfirm.checked = false;
  upgradeBetaLabel.hidden = true;
  upgradeAgentError.classList.add('hidden');
  upgradeAgentConfirm.disabled = true;
  upgradeAgentDialog.showModal();
  try {
    const catalog = await readJSON(`/api/v1/web/agents/${encodeURIComponent(agent.agent_id)}/upgrade-targets`, controller.signal);
    if (generation !== upgradeCatalogGeneration || pendingUpgradeAgentID !== agent.agent_id) return;
    upgradeReleaseTargets = Array.isArray(catalog.targets) ? catalog.targets : [];
    for (const [index, target] of upgradeReleaseTargets.entries()) {
      const option = document.createElement('option');
      option.value = String(index);
      option.textContent = `升级到 ${target.version}（与 Server 相同）`;
      upgradeReleaseSelect.append(option);
    }
    upgradeReleaseSelect.value = upgradeReleaseTargets.length ? '0' : '';
    const soleStable=upgradeReleaseTargets.length===1&&upgradeReleaseTargets[0].channel==='stable';
    upgradeReleaseSelect.hidden=soleStable;
    document.querySelector('#upgrade-release-label').hidden=soleStable;
    upgradeReleaseSelect.disabled=upgradeReleaseTargets.length<2;
    refreshUpgradeSelection();
    upgradeShell.markSaved();
    if (!upgradeReleaseTargets.length) {
      const option = document.createElement('option');
      option.textContent = AgentState.upgradeReasonDisplay({reason_code:catalog.message_code,reason:catalog.message}) || AgentState.upgradeReasonDisplay({reason_code:'server_build_ineligible'});
      upgradeReleaseSelect.append(option);
      upgradeReleaseReason.textContent = option.textContent;
    }
  } catch (error) {
    if (generation === upgradeCatalogGeneration && !controller.signal.aborted) upgradeReleaseReason.textContent = '升级状态读取失败，请重新打开重试';
  }
}

document.querySelector('#upgrade-agent-cancel').addEventListener('click', () => upgradeAgentDialog.close());
upgradeAgentDialog.addEventListener('close', () => { if (upgradeAgentDialog.open) return; pendingUpgradeAgentID = ''; ++upgradeCatalogGeneration; upgradeCatalogController?.abort(); });
upgradeAgentForm.addEventListener('submit', async event => {
  event.preventDefault();
  const agentID = pendingUpgradeAgentID;
  const generation = upgradeCatalogGeneration;
  const target = upgradeReleaseTargets[Number(upgradeReleaseSelect.value)];
  if (!mutationCSRFToken || !agentID || !target?.supported || (target.channel === 'beta' && !upgradeBetaConfirm.checked)) return;
  const body = target.channel === 'stable' && target.version === serverBuild.version ? {} : {channel: target.channel, target_version: target.version};
  if (target.channel === 'beta') body.confirm_beta = true;
  const mutation = agentState.beginMutation(agentID, ['upgrade']);
  if (!mutation) return;
  upgradeAgentConfirm.disabled = true;
  upgradeAgentError.classList.add('hidden');
  try {
    const response = await fetch(`/api/v1/web/agents/${encodeURIComponent(agentID)}/upgrade`, {
      method: 'POST', cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken}, body: JSON.stringify(body),
    });
    if (response.status === 401) { location.assign('/login'); return; }
    if (!response.ok) { const detail = await response.json().catch(() => ({})); throw new Error(detail.error?.message || detail.message || detail.error?.code || response.statusText); }
    const operation = await response.json();
    if (!finishResource(mutation, {upgrade: operation})) return;
    if (pendingUpgradeAgentID === agentID && generation === upgradeCatalogGeneration) upgradeAgentDialog.close();
    render();
  } catch (error) {
    if (pendingUpgradeAgentID === agentID && generation === upgradeCatalogGeneration) {
      upgradeAgentError.textContent = error.message || '升级请求失败，请重试。';
      upgradeAgentError.classList.remove('hidden');
      refreshUpgradeSelection();
    }
  } finally {
    finishResource(mutation);
  }
});

// One-click install: the dialog first asks how to install; the command it shows is never kept after closing.
let enrollmentDialog;
const createEnrollment = () => AgentEnrollment.createController({
  els: {
    dialog: addAgentDialog,
    choice: document.querySelector('#add-agent-choice'), manual: addAgentCreate, manualResult: addAgentResult,
    oneclick: document.querySelector('#oneclick-pane'), oneclickResult: document.querySelector('#oneclick-result'),
    choiceName: document.querySelector('#add-agent-choice-name'), next: document.querySelector('#add-agent-next'),
    chooseOneClick: document.querySelector('#add-agent-choose-oneclick'), chooseManual: document.querySelector('#add-agent-choose-manual'),
    reason: document.querySelector('#add-agent-oneclick-reason'), form: document.querySelector('#oneclick-form'),
    rootOption: document.querySelector('#oneclick-root-option'), rootCollector: document.querySelector('#oneclick-root-collector'),
    name: document.querySelector('#oneclick-name'), error: document.querySelector('#oneclick-error'), submit: document.querySelector('#oneclick-submit'),
    oneclickBack: document.querySelector('#oneclick-back'), command: document.querySelector('#oneclick-command'),
    copy: document.querySelector('#oneclick-copy'), countdown: document.querySelector('#oneclick-countdown'),
    regenerate: document.querySelector('#oneclick-regenerate'), status: document.querySelector('#oneclick-status'), revoke: document.querySelector('#oneclick-revoke'),
  },
  csrf: () => mutationCSRFToken,
  available: () => Boolean(serverBuild.one_click_install),
  unavailableReason: () => '这个 Server 不是正式版，只能手动安装',
  unauthorized: () => location.assign('/login'),
  onManual: name => {
    addAgentName.value = name;
    addAgentForm.requestSubmit();
  },
});

let manualEnrollmentGeneration=0,manualCredential='',manualEnrollmentPending=false;
addShell.setGuard({read:()=>[document.querySelector('#add-agent-choice-name').value,document.querySelector('#add-agent-choose-oneclick').getAttribute('aria-checked'),document.querySelector('#oneclick-root-collector').checked],busy:()=>manualEnrollmentPending||enrollmentDialog?.busy});
upgradeShell.setGuard({busy:()=>!!pendingUpgradeAgentID&&agentState.busy(pendingUpgradeAgentID,'upgrade')});
removeShell.setGuard({busy:()=>removeAgentBusy,guard:false});
rebootShell?.setGuard({busy:()=>rebootAgentBusy,guard:false});
for(const node of document.querySelectorAll('[data-agent-server]'))node.textContent=location.origin;
document.querySelector('#show-enrollment').addEventListener('click',e=>{const show=e.currentTarget.getAttribute('aria-pressed')!=='true';createdEnrollment.textContent=show?manualCredential:'••••••••••••••••••••••••';e.currentTarget.setAttribute('aria-pressed',String(show));e.currentTarget.textContent=show?'隐藏':'显示';});
function clearEnrollmentDialog() {
  manualEnrollmentGeneration++;
  manualEnrollmentPending=false;
  createdInstallCommand.textContent = '';
  createdInstallCommand.dataset.root = 'false';
	copyInstallCommand.disabled = true;
  createdEnrollment.textContent = '';manualCredential='';document.querySelector('#show-enrollment').setAttribute('aria-pressed','false');document.querySelector('#show-enrollment').textContent='显示';
  addAgentForm.reset();
  addAgentError.classList.add('hidden');
  addAgentSubmit.disabled = false;
  if(enrollmentDialog) enrollmentDialog.reset();
}

function openEnrollment() {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(openEnrollment);
  return withPanelAssets('enrollment',()=>{
    enrollmentDialog ||= createEnrollment();
    clearEnrollmentDialog();
    addAgentDialog.showModal();
    document.querySelector('#add-agent-choice-name').focus();
  },{type:'enrollment'});
}
addAgentButton.addEventListener('click', openEnrollment);

document.querySelector('#add-agent-choice-cancel').addEventListener('click', () => addAgentDialog.close());
document.querySelector('#oneclick-done').addEventListener('click', () => addAgentDialog.close());

document.querySelector('#add-agent-cancel').addEventListener('click', () => addAgentDialog.close());
document.querySelector('#add-agent-done').addEventListener('click', () => addAgentDialog.close());


addAgentForm.addEventListener('submit', async event => {
  event.preventDefault();
  if (!mutationCSRFToken || addAgentSubmit.disabled) return;
  const generation=manualEnrollmentGeneration;
  manualEnrollmentPending=true;
  addAgentSubmit.disabled = true;
  addAgentError.classList.add('hidden');
  try {
    const response = await fetch('/api/v1/web/agents', {
      method: 'POST',
      cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
      body: JSON.stringify({name: addAgentName.value}),
    });
    if (response.status === 401) {
      location.assign('/login');
      return;
    }
    if (!response.ok) {
      const detail = await response.json().catch(() => ({}));
      throw new Error(detail?.error?.message || detail?.message || response.statusText || '创建失败，请重试。');
    }
    const enrollment = await response.json();
    if(generation!==manualEnrollmentGeneration||!addAgentDialog.open)return;
    createdInstallCommand.textContent = enrollment.install_available ? enrollment.install_command : formatManualInstallMessage(enrollment.install_message);
    createdInstallCommand.dataset.root = enrollment.install_available ? 'true' : 'false';
	copyInstallCommand.disabled = !enrollment.install_available;
    manualCredential = enrollment.enrollment_value;
    manualEnrollmentPending=false;
    addShell.markSaved();createdEnrollment.textContent='••••••••••••••••••••••••';
    addAgentCreate.classList.add('hidden');
    addAgentResult.classList.remove('hidden');
    await refresh();
  } catch (error) {
    if(generation!==manualEnrollmentGeneration)return;
    addAgentError.textContent = error.message || '创建失败，请重试。';
    addAgentError.classList.remove('hidden');
    addAgentSubmit.disabled = false;
  } finally {
    if(generation===manualEnrollmentGeneration)manualEnrollmentPending=false;
  }
});

function clearRemoveAgentDialog() {
  removePasswordCheck?.abort();
  removePasswordCheck = undefined;
  removeAgentPassword.value = '';
  removeAgentPasswordField.hidden = true;
  removeAgentDialog.classList.remove('action-password-dialog');
  pendingRemoveAgentID = '';
  pendingRemoveAgentName = '';
  permanentAgentRemoval = false;
  pendingDeleteMode = 'panel_only';
  removeAgentBusy = false;
  removeAgentName.textContent = '';
  removeAgentError.classList.add('hidden');
  if (removeAgentDeleteDesc) { removeAgentDeleteDesc.textContent = ''; removeAgentDeleteDesc.hidden = true; }
  if (removeAgentDeleteCmdBox) removeAgentDeleteCmdBox.hidden = true;
  removeAgentDoubleConfirm.reset();
}

function openRemoveAgentDialog(agent, permanent = false, notice = '') {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(()=>{const live=agents.get(agent.agent_id);if(live)return openRemoveAgentDialog(live,permanent,notice);});
  clearRemoveAgentDialog();
  permanentAgentRemoval = permanent;
  const deviceLabel = agent.name || '未命名 Agent';
  const mode = agent.delete_mode === 'remote_uninstall' ? 'remote_uninstall' : 'panel_only';
  pendingDeleteMode = mode;
  for (const id of ['remove-agent-revoke-help', 'remove-agent-revoke-warning', 'remove-agent-identity']) {
    document.getElementById(id).hidden = permanent;
  }
  let actionLabel = '确认撤销';
  if (permanent) {
    const isRemote = mode === 'remote_uninstall';
    removeShell.heading(isRemote ? '卸载并删除' : '彻底删除', deviceLabel);
    if (removeAgentDeleteDesc) {
      removeAgentDeleteDesc.hidden = false;
      if (isRemote) {
        removeAgentDeleteDesc.textContent = 'Agent 会自己卸载，然后删除面板上的全部历史';
      } else if (!agent.online || agent.disabled_at || agent.revoked) {
        removeAgentDeleteDesc.textContent = 'Agent 离线，只能删除面板数据。要清理机器，请在机器上运行：';
      } else {
        removeAgentDeleteDesc.textContent = 'Agent 不支持远程卸载，只能删除面板数据。要清理机器，请在机器上运行：';
      }
    }
    if (removeAgentDeleteCmdBox) removeAgentDeleteCmdBox.hidden = isRemote;
    removeAgentDeleteWarning.hidden = false;
    removeAgentDeleteWarning.textContent = isRemote
      ? '不能恢复。只是重装或换机器，请用「重新接入」'
      : '不能恢复，全部历史会被删除';
    actionLabel = isRemote ? '卸载并删除' : '彻底删除';
  } else {
    removeShell.heading('撤销 Agent', deviceLabel);
    removeAgentDeleteWarning.hidden = true;
    removeAgentDeleteWarning.textContent = '';
    actionLabel = '确认撤销';
  }
  pendingRemoveAgentID = agent.agent_id;
  pendingRemoveAgentName = deviceLabel;
  removeAgentName.textContent = deviceLabel;
  const requiresPassword = permanent && rememberedSession;
  removeAgentPasswordField.hidden = !requiresPassword;
  removeAgentDialog.classList.toggle('action-password-dialog', requiresPassword);
  removeAgentDoubleConfirm.reset(requiresPassword ? '确认删除' : actionLabel);
  removeAgentConfirm.disabled = false;
  if (notice) {
    removeAgentError.textContent = notice;
    removeAgentError.classList.remove('hidden');
  }
  removeAgentDialog.showModal();
  document.querySelector('#remove-agent-cancel')?.focus({preventScroll: true});
}

async function executeRemoveAgent() {
  const agentID = pendingRemoveAgentID;
  const agentName = pendingRemoveAgentName;
  const permanent = permanentAgentRemoval;
  const mode = pendingDeleteMode;
  if (!mutationCSRFToken || !agentID || removeAgentBusy) return;
  let confirmToken;
  if (permanent && rememberedSession) {
    if (!removeAgentPassword.value) {
      removeAgentPassword.focus();
      return;
    }
    const controller = new AbortController();
    removePasswordCheck = controller;
    removeAgentError.classList.add('hidden');
    try {
      confirmToken = await DialogShell.confirmPassword(removeAgentPassword.value, mutationCSRFToken, controller.signal);
    } catch (error) {
      if (!controller.signal.aborted) {
        removeAgentError.textContent = error.message;
        removeAgentError.classList.remove('hidden');
        removeAgentPassword.select();
      }
      return;
    } finally {
      if (removePasswordCheck === controller) {
        removeAgentPassword.value = '';
        removePasswordCheck = undefined;
      }
    }
    if (!removeAgentDialog.open || controller.signal.aborted || pendingRemoveAgentID !== agentID) return;
  }
  const barrier = agentState.beginDelete(agentID);
  if (!barrier) return;
  reconciliation.cancel(agentID);
  nameWriteControllers.get(agentID)?.abort();
  countryWriteControllers.get(agentID)?.abort();
  trafficResetControllers.get(agentID)?.abort();
  planWriteControllers.get(agentID)?.abort();
  selectorController.cancel(agentID);
  pendingTelemetry.delete(agentID);
  let removed = false;
  let reopenWithModeChange = false;
  removeAgentBusy = true;
  removeAgentConfirm.disabled = true;
  removeAgentError.classList.add('hidden');
  try {
    const request = {
      method: 'POST',
      cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
      body: '{}',
    };
    if (permanent) request.body = JSON.stringify({name: agentName, delete_mode: mode});
    if (confirmToken) request.headers['X-Confirm-Token'] = confirmToken;
    const action = permanent ? '/delete' : '/revoke';
    const response = await fetch(`/api/v1/web/agents/${encodeURIComponent(agentID)}${action}`, request);
    if (response.status === 401) {
      location.assign('/login');
      return;
    }
    if (!response.ok) {
      const detail = await response.json().catch(() => null);
      const code = detail?.error?.code || '';
      const message = detail?.error?.message || '';
      if (permanent && response.status === 409 && code === 'delete_mode_changed') {
        reopenWithModeChange = true;
        throw Object.assign(new Error('delete_mode_changed'), {code: 'delete_mode_changed'});
      }
      throw Object.assign(new Error(message || code), {code});
    }
    let deletionRecord = null;
    if (permanent) {
      if (response.status === 202) {
        deletionRecord = await response.json().catch(() => null);
      } else if (response.status !== 204) {
        throw new Error('unexpected removal response');
      }
    } else if (!(await response.json()).agent?.revoked) {
      throw new Error('unexpected removal response');
    }
    removed = true;
    removeAgentBusy = false;
    agentState.finishDelete(barrier, true);
    editingAgentNames.delete(agentID); agentNameDrafts.delete(agentID);
    agentNameErrors.delete(agentID); agentNameEditGeneration.delete(agentID);
    agentActionErrors.delete(`${agentID}/google`); agentActionErrors.delete(`${agentID}/country`);
    if (pendingRemoveAgentID === agentID) removeAgentDialog.close();
    if (deviceDetails.snapshot().open && deviceDetails.snapshot().id === agentID) deviceDetails.close({restoreFocus: false});
    render();
    if (permanent) {
      lifecycleToasts?.onDeletionStarted(deletionRecord);
      void lifecycleToasts?.refreshDeletions();
    }
    await refresh();
  } catch (error) {
    removeAgentBusy = false;
    if (reopenWithModeChange) {
      agentState.finishDelete(barrier, false);
      try {
        const fresh = await readJSON(`/api/v1/web/agents/${encodeURIComponent(agentID)}`);
        if (fresh?.agent_id === agentID) {
          const ticket = agentState.read(agentID);
          agentState.commitDetail(ticket, {...fresh, detail_loaded: true});
          render(new Set([agentID]));
          if (removeAgentDialog.open) removeAgentDialog.close();
          openRemoveAgentDialog(agents.get(agentID) || fresh, true, '设备状态已变化，请确认新的删除方式。');
          return;
        }
      } catch {
        // fall through to standard error below
      }
    }
    if (pendingRemoveAgentID === agentID) {
      const msgMap = {
        agent_online: deleteAgentOnlineMessage,
        agent_server_local: '这是 Server 本机的 Agent，不能删除。',
        agent_name_mismatch: '设备名称已经更改，请刷新后重新确认。',
        password_required: '密码确认已过期，请再输一次密码。',
        delete_mode_changed: '设备状态已变化，请刷新后重新确认。',
        agent_not_found: '设备已不存在。',
      };
      removeAgentError.textContent = msgMap[error.code || error.message] || error.message || '移除失败，请重试。';
      removeAgentError.classList.remove('hidden');
    }
  } finally {
    removeAgentBusy = false;
    if (!removed && !reopenWithModeChange) {
      agentState.finishDelete(barrier, false);
      reconciliation.notify(agentID);
      render();
    }
  }
}

const removeAgentPassword = document.querySelector('#remove-agent-password');
const removeAgentPasswordField = document.querySelector('#remove-agent-password-field');
const removeAgentDoubleConfirm = DialogShell.doubleConfirm(removeAgentConfirm, {
  dialog: removeAgentDialog,
  label: '确认撤销',
  onConfirm: executeRemoveAgent,
  needsSecondClick: () => !(permanentAgentRemoval && rememberedSession),
});
removeAgentForm.addEventListener('submit', event => {
  event.preventDefault();
  if (!removeAgentPasswordField.hidden) removeAgentConfirm.click();
});
removeAgentPassword.addEventListener('keydown', event => {
  if (event.key === 'Enter' && !event.isComposing) {
    event.preventDefault();
    removeAgentConfirm.click();
  }
});
removeAgentDialog.addEventListener('cancel', () => removePasswordCheck?.abort());
document.querySelector('#remove-agent-cancel').addEventListener('click', () => {
  removePasswordCheck?.abort();
  removeAgentDialog.close();
});
removeAgentDialog.addEventListener('close', () => { if (!removeAgentDialog.open) clearRemoveAgentDialog(); });

function clearRebootAgentDialog() {
  pendingRebootAgentID = '';
  pendingRebootAgentName = '';
  rebootAgentBusy = false;
  if (rebootAgentError) {
    rebootAgentError.textContent = '';
    rebootAgentError.classList.add('hidden');
  }
  if (rebootAgentPVEWarning) {
    rebootAgentPVEWarning.classList.add('hidden');
  }
  if (rebootAgentConfirm) {
    rebootAgentConfirm.style.minWidth = '';
  }
  rebootAgentDoubleConfirm?.reset('重启');
}

function openRebootAgentDialog(agent, trigger = null) {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(()=>{const live=agents.get(agent.agent_id);if(live)return openRebootAgentDialog(live,trigger);});
  if (!agent || !rebootAgentDialog || !rebootShell) return;
  clearRebootAgentDialog();
  const deviceLabel = agent.name || '未命名 Agent';
  const isPVE = Boolean(globalThis.SystemChecks?.isPVEHostAgent?.(agent));
  pendingRebootAgentID = agent.agent_id;
  pendingRebootAgentName = deviceLabel;
  rebootShell.heading('重启 ' + deviceLabel, '');
  if (rebootAgentPVEWarning) {
    rebootAgentPVEWarning.classList.toggle('hidden', !isPVE);
  }
  if (rebootAgentDesc) {
    rebootAgentDesc.textContent = isPVE
      ? '宿主机会马上重启，恢复时间比普通机器长'
      : '机器会马上重启，通常 1–3 分钟恢复';
  }
  rebootAgentDoubleConfirm?.reset(isPVE ? '重启宿主机' : '重启');
  if (rebootAgentConfirm) rebootAgentConfirm.disabled = false;
  rebootShell.open(trigger);
  document.querySelector('#reboot-agent-cancel')?.focus({preventScroll: true});
}

async function executeRebootAgent() {
  const agentID = pendingRebootAgentID;
  if (!mutationCSRFToken || !agentID || rebootAgentBusy) return;
  rebootAgentBusy = true;
  if (rebootAgentConfirm) rebootAgentConfirm.disabled = true;
  if (rebootAgentError) {
    rebootAgentError.textContent = '';
    rebootAgentError.classList.add('hidden');
  }
  try {
    const response = await fetch(`/api/v1/web/agents/${encodeURIComponent(agentID)}/reboot`, {
      method: 'POST',
      cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
      body: '{}',
    });
    if (response.status === 401) {
      location.assign('/login');
      return;
    }
    if (response.status === 202 || response.ok) {
      rebootAgentBusy = false;
      if (pendingRebootAgentID === agentID && rebootAgentDialog.open) rebootAgentDialog.close();
      reconciliation.notify(agentID);
      hydrateActiveDetail(agentID);
      window.dispatchEvent(new CustomEvent('404-probe:system-updates-changed'));
      return;
    }
    const detail = await response.json().catch(() => ({}));
    if (pendingRebootAgentID === agentID && rebootAgentError) {
      if (response.status === 409) {
        const code = detail?.error_code || detail?.error?.code || '';
        rebootAgentError.textContent = globalThis.SystemChecks?.rebootConflictText?.(code)
          || (code ? `现在不能重启（${code}）` : '现在不能重启');
        reconciliation.notify(agentID);
        hydrateActiveDetail(agentID);
        window.dispatchEvent(new CustomEvent('404-probe:system-updates-changed'));
      } else {
        rebootAgentError.textContent = detail?.error?.message || '发起重启失败，请重试。';
      }
      rebootAgentError.classList.remove('hidden');
    }
  } catch {
    if (pendingRebootAgentID === agentID && rebootAgentError) {
      rebootAgentError.textContent = '发起重启失败，请重试。';
      rebootAgentError.classList.remove('hidden');
    }
  } finally {
    rebootAgentBusy = false;
  }
}

let rebootAgentDoubleConfirm = null;
if (rebootAgentDialog && rebootAgentForm && rebootAgentConfirm) {
  rebootAgentDoubleConfirm = DialogShell.doubleConfirm(rebootAgentConfirm, {
    dialog: rebootAgentDialog,
    label: '重启',
    onConfirm: executeRebootAgent,
  });
  rebootAgentForm.addEventListener('submit', event => event.preventDefault());
  document.querySelector('#reboot-agent-cancel')?.addEventListener('click', () => rebootAgentDialog.close());
  rebootAgentDialog.addEventListener('close', () => {
    if (!rebootAgentDialog.open) clearRebootAgentDialog();
  });
}

/* ---- Bottom-right Deletion Progress & Reattach Toasts ---- */
const lifecycleToasts = (() => {
  if (!lifecycleToastsHost) return null;
  let deletions = [];
  let manualNotices = [];
  let fetchedAt = 0;
  let pollTimer = null;
  let tickTimer = null;
  let fetchInFlight = false;
  let pendingRefresh = false;
  let pollController = null;
  let closed = false;
  const doneSeenAt = new Map();
  const reattachToasts = [];
  const busyOps = new Set();
  const writeErrors = new Map();

  const fmtMinSec = sec => {
    const s = Math.max(0, Math.floor(sec || 0));
    return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
  };
  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  };
  const warnSVG = () => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('width', '15');
    svg.setAttribute('height', '15');
    svg.setAttribute('viewBox', '0 0 16 16');
    const p1 = document.createElementNS(ns, 'path');
    p1.setAttribute('d', 'M8 1.2 15.2 14.4H.8z');
    p1.setAttribute('fill', 'var(--color-danger)');
    const p2 = document.createElementNS(ns, 'path');
    p2.setAttribute('d', 'M8 6v3.8M8 11.8v.2');
    p2.setAttribute('stroke', 'var(--color-card)');
    p2.setAttribute('stroke-width', '1.7');
    p2.setAttribute('stroke-linecap', 'round');
    svg.append(p1, p2);
    return svg;
  };
  const checkSVG = () => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('width', '16');
    svg.setAttribute('height', '16');
    svg.setAttribute('viewBox', '0 0 20 20');
    const c = document.createElementNS(ns, 'circle');
    c.setAttribute('cx', '10'); c.setAttribute('cy', '10'); c.setAttribute('r', '9');
    c.setAttribute('fill', 'none'); c.setAttribute('stroke', 'var(--color-success)'); c.setAttribute('stroke-width', '1.6');
    const p = document.createElementNS(ns, 'path');
    p.setAttribute('d', 'm6 10.2 2.7 2.7L14 7.6');
    p.setAttribute('fill', 'none'); p.setAttribute('stroke', 'var(--color-success)'); p.setAttribute('stroke-width', '1.8');
    p.setAttribute('stroke-linecap', 'round'); p.setAttribute('stroke-linejoin', 'round');
    svg.append(c, p);
    return svg;
  };

  function hasActiveDeletions() {
    return deletions.some(d => d && (d.stage === 'waiting_agent' || d.stage === 'deleting'));
  }

  function clearPollTimer() {
    if (pollTimer != null) { clearTimeout(pollTimer); pollTimer = null; }
  }

  function syncPollTimer() {
    if (closed) { clearPollTimer(); return; }
    if (!hasActiveDeletions()) {
      clearPollTimer();
      return;
    }
    if (fetchInFlight || pollTimer != null) return;
    pollTimer = setTimeout(() => {
      pollTimer = null;
      void refreshDeletions();
    }, 2000);
  }

  function syncTickTimer(needTick) {
    if (closed || !needTick) {
      if (tickTimer != null) {
        clearInterval(tickTimer);
        tickTimer = null;
      }
      return;
    }
    if (tickTimer == null) {
      tickTimer = setInterval(() => paint(), 1000);
    }
  }

  async function skipWait(opId) {
    if (!mutationCSRFToken || !opId || busyOps.has(opId)) return;
    busyOps.add(opId);
    writeErrors.delete(opId);
    paint();
    try {
      const res = await fetch(`/api/v1/web/deletions/${encodeURIComponent(opId)}/skip-wait`, {
        method: 'POST', cache: 'no-store',
        headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
        body: '{}',
      });
      if (res.status === 401) { location.assign('/login'); return; }
      if (!res.ok) {
        const body = await res.json().catch(() => ({}));
        writeErrors.set(opId, body.error?.message || '跳过等待失败，请重试。');
      }
    } catch {
      writeErrors.set(opId, '跳过等待失败，请重试。');
    } finally {
      busyOps.delete(opId);
      paint();
      void refreshDeletions();
    }
  }

  async function acknowledgeNotice(opId) {
    if (!mutationCSRFToken || !opId || busyOps.has(opId)) return;
    busyOps.add(opId);
    writeErrors.delete(opId);
    paint();
    try {
      const res = await fetch(`/api/v1/web/deletions/${encodeURIComponent(opId)}/acknowledgement`, {
        method: 'POST', cache: 'no-store',
        headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
        body: '{}',
      });
      if (res.status === 401) { location.assign('/login'); return; }
      if (res.ok) {
        manualNotices = manualNotices.filter(n => n.operation_id !== opId);
      } else {
        const body = await res.json().catch(() => ({}));
        writeErrors.set(opId, body.error?.message || '确认通知失败，请重试。');
      }
    } catch {
      writeErrors.set(opId, '确认通知失败，请重试。');
    } finally {
      busyOps.delete(opId);
      paint();
      void refreshDeletions();
    }
  }

  function paint() {
    if (closed) return;
    const now = Date.now();
    // Prune expired reattach toasts (5 seconds)
    for (let i = reattachToasts.length - 1; i >= 0; i--) {
      if (now >= reattachToasts[i].expiresAt) reattachToasts.splice(i, 1);
    }
    const cards = [];
    const deletionByOp = new Map();
    const liveIds = new Set();
    for (const d of deletions) {
      if (!d?.operation_id) continue;
      liveIds.add(d.operation_id);
      if (!deletionByOp.has(d.operation_id)) deletionByOp.set(d.operation_id, d);
    }
    const manualIds = new Set();
    let hasVisibleWaiting = false;
    let hasVisibleDone = false;

    // 1. Reattach transient toasts
    for (const item of reattachToasts) {
      const card = el('div', 'lifecycle-toast lifecycle-toast-reattach');
      const head = el('div', 'lifecycle-toast-head');
      head.append(checkSVG(), el('strong', 'lifecycle-toast-name', `${item.name} 已重新接入`));
      card.append(head);
      cards.push({kind: 'reattach', activeDeletion: false, opId: '', node: card});
    }
    // 2. Persistent manual_uninstall notices (deduplicated by operation_id; merges active deleting record if present)
    for (const notice of manualNotices) {
      if (!notice?.operation_id || manualIds.has(notice.operation_id)) continue;
      manualIds.add(notice.operation_id);
      const delRec = deletionByOp.get(notice.operation_id);
      const isDeleting = delRec && (delRec.stage === 'deleting' || delRec.stage === 'waiting_agent');
      const card = el('div', 'lifecycle-toast lifecycle-toast-manual');
      card.dataset.operationId = notice.operation_id;
      if (isDeleting) card.dataset.stage = delRec.stage;
      const head = el('div', 'lifecycle-toast-head');
      const ackBtn = el('button', 'lifecycle-toast-ack', '知道了');
      ackBtn.type = 'button';
      ackBtn.disabled = !mutationCSRFToken || busyOps.has(notice.operation_id);
      ackBtn.addEventListener('click', () => void acknowledgeNotice(notice.operation_id));
      const titleText = isDeleting ? `${notice.name || delRec.name || '设备'} 删除中` : `${notice.name || '设备'} 已删除`;
      head.append(warnSVG(), el('strong', 'lifecycle-toast-name', titleText), el('span', 'lifecycle-toast-spacer'));
      if (isDeleting && delRec.stage === 'deleting') {
        const pct = Math.max(0, Math.min(100, Math.round(Number(delRec.progress_percent) || 0)));
        head.append(el('span', 'lifecycle-toast-meta', `${pct}%`));
      }
      head.append(ackBtn);
      const descText = isDeleting
        ? 'Agent 没有响应，正在删除面板数据。请在机器上手动卸载：'
        : 'Agent 没有响应，已删除面板数据。请在机器上手动卸载：';
      const desc = el('span', 'lifecycle-toast-desc', descText);
      const cmdBox = el('div', 'copy-block');
      const cmdCode = el('code', '', notice.command || 'sudo 404-probe-install uninstall agent --confirm-delete-data');
      cmdCode.dataset.root = 'true';
      const copyBtn = el('button', '', '复制');
      copyBtn.type = 'button';
      copyBtn.addEventListener('click', () => {
        navigator.clipboard?.writeText(cmdCode.textContent).then(
          () => PublicEgressCheck?.copyFeedback(copyBtn, true),
          () => PublicEgressCheck?.copyFeedback(copyBtn, false)
        );
      });
      cmdBox.append(cmdCode, copyBtn);
      if (isDeleting && delRec.stage === 'deleting') {
        const pct = Math.max(0, Math.min(100, Math.round(Number(delRec.progress_percent) || 0)));
        const bar = el('span', 'lifecycle-toast-bar');
        const fill = el('i');
        fill.style.width = `${pct}%`;
        bar.append(fill);
        card.append(head, bar, desc, cmdBox);
      } else {
        card.append(head, desc, cmdBox);
      }
      cards.push({kind: 'manual', activeDeletion: Boolean(isDeleting), opId: notice.operation_id, node: card});
    }
    // 3. Active & recently-done deletions (skip any operation_id already represented by manual_uninstall)
    const seenDeletionIds = new Set();
    for (const d of deletions) {
      if (!d?.operation_id || seenDeletionIds.has(d.operation_id)) continue;
      seenDeletionIds.add(d.operation_id);
      if (manualIds.has(d.operation_id)) continue;
      if (d.stage === 'done') {
        if (!doneSeenAt.has(d.operation_id)) doneSeenAt.set(d.operation_id, now);
        if (now - doneSeenAt.get(d.operation_id) >= 5000) continue;
        hasVisibleDone = true;
        const card = el('div', 'lifecycle-toast lifecycle-toast-done');
        card.dataset.operationId = d.operation_id;
        const head = el('div', 'lifecycle-toast-head');
        const pill = el('span', 'lifecycle-toast-pill', '已完成');
        pill.dataset.tone = 'ok';
        head.append(pill, el('strong', 'lifecycle-toast-name', `已删除 ${d.name || '设备'}`));
        card.append(head);
        cards.push({kind: 'done', activeDeletion: false, opId: d.operation_id, node: card});
        continue;
      }
      const card = el('div', 'lifecycle-toast');
      card.dataset.operationId = d.operation_id;
      card.dataset.stage = d.stage;
      if (d.stage === 'waiting_agent') {
        hasVisibleWaiting = true;
        const elapsed = (d.wait_seconds || 0) + Math.max(0, Math.floor((now - fetchedAt) / 1000));
        const head = el('div', 'lifecycle-toast-head');
        head.append(el('span', 'lifecycle-toast-pill', '删除中'), el('strong', 'lifecycle-toast-name', d.name || '设备'), el('span', 'lifecycle-toast-spacer'), el('span', 'lifecycle-toast-meta', fmtMinSec(Math.min(300, elapsed))));
        const sub = el('div', 'lifecycle-toast-sub');
        const skipLink = el('button', 'lifecycle-toast-link', '不等了，直接删除');
        skipLink.type = 'button';
        skipLink.disabled = !mutationCSRFToken || busyOps.has(d.operation_id);
        skipLink.addEventListener('click', () => void skipWait(d.operation_id));
        sub.append(el('span', '', '等待 Agent 开始卸载…'), skipLink);
        card.append(head, sub);
      } else {
        const pct = Math.max(0, Math.min(100, Math.round(Number(d.progress_percent) || 0)));
        const head = el('div', 'lifecycle-toast-head');
        head.append(el('span', 'lifecycle-toast-pill', '删除中'), el('strong', 'lifecycle-toast-name', d.name || '设备'), el('span', 'lifecycle-toast-spacer'), el('span', 'lifecycle-toast-meta', `${pct}%`));
        const bar = el('span', 'lifecycle-toast-bar');
        const fill = el('i');
        fill.style.width = `${pct}%`;
        bar.append(fill);
        const subText = '正在删除面板数据';
        card.append(head, bar, el('div', 'lifecycle-toast-sub', subText));
      }
      cards.push({kind: 'deletion', activeDeletion: true, opId: d.operation_id, node: card});
    }
    for (const id of [...doneSeenAt.keys()]) {
      if (!liveIds.has(id)) doneSeenAt.delete(id);
    }

    const visibleCards = cards.slice(0, 3);
    for (const opId of writeErrors.keys()) {
      if (!liveIds.has(opId) && !manualIds.has(opId)) writeErrors.delete(opId);
    }
    const visible = visibleCards.map(({node, opId}) => {
      const error = writeErrors.get(opId);
      if (error) {
        const feedback = el('div', 'lifecycle-toast-desc', error);
        feedback.setAttribute('role', 'status');
        node.append(feedback);
      }
      return node;
    });
    const hiddenActiveIds = new Set();
    for (const c of cards.slice(3)) {
      if (c.activeDeletion && c.opId) hiddenActiveIds.add(c.opId);
    }
    if (hiddenActiveIds.size > 0) {
      visible.push(el('div', 'lifecycle-toast-more', `另有 ${hiddenActiveIds.size} 台删除中`));
    }
    lifecycleToastsHost.replaceChildren(...visible);
    syncTickTimer(hasVisibleWaiting || hasVisibleDone || reattachToasts.length > 0);
  }

  async function refreshDeletions() {
    if (closed) return;
    if (fetchInFlight) {
      pendingRefresh = true;
      return;
    }
    clearPollTimer();
    fetchInFlight = true;
    const controller = new AbortController();
    pollController = controller;
    try {
      const data = await readJSON('/api/v1/web/deletions', controller.signal);
      if (closed || controller.signal.aborted) return;
      deletions = Array.isArray(data?.deletions) ? data.deletions : [];
      manualNotices = Array.isArray(data?.manual_uninstall) ? data.manual_uninstall : [];
      fetchedAt = Date.now();
      paint();
    } catch {
      // ignore if unsupported or offline; retry will be scheduled below if active deletions remain
    } finally {
      if (pollController === controller) pollController = null;
      fetchInFlight = false;
      if (!closed) {
        if (pendingRefresh) {
          pendingRefresh = false;
          void refreshDeletions();
        } else {
          syncPollTimer();
        }
      }
    }
  }

  function onDeletionStarted(record) {
    if (!record?.operation_id) return;
    deletions = [record, ...deletions.filter(d => d.operation_id !== record.operation_id)];
    fetchedAt = Date.now();
    paint();
    syncPollTimer();
  }

  function showReattachToast(name) {
    reattachToasts.push({name: name || '设备', expiresAt: Date.now() + 5000});
    paint();
  }

  function close() {
    closed = true;
    pendingRefresh = false;
    pollController?.abort();
    pollController = null;
    clearPollTimer();
    syncTickTimer(false);
  }

  return {refreshDeletions, onDeletionStarted, showReattachToast, paint, close};
})();

/* ---- Reattach Agent Dialog Controller ---- */
const reattachController = (() => {
  if (!reattachAgentDialog || !reattachBody) return null;
  let agentId = '';
  let agentName = '';
  let openedReattachedAt = 0;
  let state = 'idle'; // loading | inactive | active | generated | success
  let activeExpiresAt = null;
  let generatedCommand = '';
  let rootChecked = false;
  let errorText = '';
  let busy = false;
  let pollTimer = null;
  let reqController = null;
  let pollController = null;
  let generation = 0;

  const el = (tag, cls, text) => {
    const n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = text;
    return n;
  };
  const fmtExpiry = ms => {
    if (!ms) return '—';
    const d = new Date(ms), pad = n => String(n).padStart(2, '0');
    return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  };
  const amberWarnSVG = () => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('width', '16'); svg.setAttribute('height', '16'); svg.setAttribute('viewBox', '0 0 16 16');
    const p1 = document.createElementNS(ns, 'path'); p1.setAttribute('d', 'M8 1.2 15.2 14.4H.8z'); p1.setAttribute('fill', 'var(--color-status-02)');
    const p2 = document.createElementNS(ns, 'path'); p2.setAttribute('d', 'M8 6v3.8M8 11.8v.2'); p2.setAttribute('stroke', 'var(--color-surface-module)'); p2.setAttribute('stroke-width', '1.7'); p2.setAttribute('stroke-linecap', 'round');
    svg.append(p1, p2); return svg;
  };
  const successSVG = () => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('width', '20'); svg.setAttribute('height', '20'); svg.setAttribute('viewBox', '0 0 20 20');
    const c = document.createElementNS(ns, 'circle'); c.setAttribute('cx', '10'); c.setAttribute('cy', '10'); c.setAttribute('r', '9'); c.setAttribute('fill', 'none'); c.setAttribute('stroke', 'var(--color-success)'); c.setAttribute('stroke-width', '1.6');
    const p = document.createElementNS(ns, 'path'); p.setAttribute('d', 'm6 10.2 2.7 2.7L14 7.6'); p.setAttribute('fill', 'none'); p.setAttribute('stroke', 'var(--color-success)'); p.setAttribute('stroke-width', '1.8'); p.setAttribute('stroke-linecap', 'round'); p.setAttribute('stroke-linejoin', 'round');
    svg.append(c, p); return svg;
  };

  function abortRequests() {
    reqController?.abort();
    reqController = null;
    pollController?.abort();
    pollController = null;
  }

  function stopPoll() {
    if (pollTimer != null) { clearTimeout(pollTimer); pollTimer = null; }
    pollController?.abort();
    pollController = null;
  }

  function startPoll() {
    stopPoll();
    if (!agentId || !reattachAgentDialog.open || state === 'success') return;
    const seq = generation;
    const targetId = agentId;
    const scheduleNext = () => {
      if (seq !== generation || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
      pollTimer = setTimeout(async () => {
        pollTimer = null;
        if (seq !== generation || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
        if (pollController) return;
        const controller = new AbortController();
        pollController = controller;
        try {
          const fresh = await readJSON(`/api/v1/web/agents/${encodeURIComponent(targetId)}`, controller.signal);
          if (seq !== generation || controller.signal.aborted || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
          if (fresh?.agent_id === targetId) {
            const ticket = agentState.read(targetId);
            agentState.commitDetail(ticket, {...fresh, detail_loaded: true});
            if (checkReattached(agents.get(targetId) || fresh)) return;
          }
        } catch { /* ignore transient, timeout, or aborted poll errors */ }
        finally {
          if (pollController === controller) pollController = null;
          scheduleNext();
        }
      }, 3000);
    };
    scheduleNext();
  }

  function checkReattached(agent) {
    if (!reattachAgentDialog.open || !agent || agent.agent_id !== agentId || state === 'success') return false;
    const at = Number(agent.reattached_at || 0);
    if (at > openedReattachedAt) {
      generation++;
      abortRequests();
      stopPoll();
      busy = false;
      generatedCommand = '';
      activeExpiresAt = null;
      state = 'success';
      errorText = '';
      paint();
      return true;
    }
    return false;
  }

  function rootOptionNode() {
    if (!serverBuild.one_click_install) return null;
    const label = el('label', 'reattach-root-label');
    const input = el('input');
    input.type = 'checkbox';
    input.checked = rootChecked;
    input.disabled = busy;
    input.addEventListener('change', () => { rootChecked = input.checked; });
    label.append(input, el('span', '', '开启 root 采集'), el('span', 'details-note', '（仅 Debian）'));
    return label;
  }

  async function generateCommand() {
    if (busy || !mutationCSRFToken || !agentId || state === 'success') return;
    const seq = generation;
    const targetId = agentId;
    reqController?.abort();
    const controller = new AbortController();
    reqController = controller;
    busy = true;
    errorText = '';
    paint();
    try {
      const res = await fetch(`/api/v1/web/agents/${encodeURIComponent(targetId)}/reattach`, {
        method: 'POST', cache: 'no-store', signal: controller.signal,
        headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
        body: JSON.stringify({root_collector: Boolean(serverBuild.one_click_install && rootChecked)}),
      });
      if (res.status === 401) { location.assign('/login'); return; }
      const body = await res.json().catch(() => ({}));
      if (seq !== generation || controller.signal.aborted || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
      if (!res.ok) {
        const code = body?.error?.code;
        errorText = code === 'install_unavailable'
          ? '当前 Server 为开发构建，无法生成重新接入命令。'
          : (body?.error?.message || '生成安装命令失败，请重试。');
        return;
      }
      generatedCommand = body.command || '';
      activeExpiresAt = body.expires_at || null;
      state = 'generated';
      startPoll();
    } catch {
      if (seq === generation && !controller.signal.aborted && reattachAgentDialog.open && agentId === targetId && state !== 'success') {
        errorText = '生成安装命令失败，请重试。';
      }
    } finally {
      if (reqController === controller) reqController = null;
      if (seq === generation && reattachAgentDialog.open && agentId === targetId && state !== 'success') {
        busy = false;
        paint();
      }
    }
  }

  async function revokeCommand() {
    if (busy || !mutationCSRFToken || !agentId || state === 'success') return;
    const seq = generation;
    const targetId = agentId;
    reqController?.abort();
    const controller = new AbortController();
    reqController = controller;
    busy = true;
    errorText = '';
    paint();
    try {
      const res = await fetch(`/api/v1/web/agents/${encodeURIComponent(targetId)}/reattach`, {
        method: 'DELETE', cache: 'no-store', signal: controller.signal,
        headers: {'X-CSRF-Token': mutationCSRFToken},
      });
      if (res.status === 401) { location.assign('/login'); return; }
      if (seq !== generation || controller.signal.aborted || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
      if (!res.ok && res.status !== 204) {
        const body = await res.json().catch(() => ({}));
        errorText = body?.error?.message || '作废失败，请重试。';
        return;
      }
      generatedCommand = '';
      activeExpiresAt = null;
      state = 'inactive';
      stopPoll();
    } catch {
      if (seq === generation && !controller.signal.aborted && reattachAgentDialog.open && agentId === targetId && state !== 'success') {
        errorText = '作废失败，请重试。';
      }
    } finally {
      if (reqController === controller) reqController = null;
      if (seq === generation && reattachAgentDialog.open && agentId === targetId && state !== 'success') {
        busy = false;
        paint();
      }
    }
  }

  function paint() {
    const agent = agents.get(agentId);
    const nodes = [];
    if (errorText) {
      const err = el('div', 'dialog-error', errorText);
      err.setAttribute('role', 'alert');
      nodes.push(err);
    }

    if (state === 'loading') {
      nodes.push(el('p', 'details-note', '正在读取重新接入状态…'));
      const actions = el('div', 'reattach-actions');
      const closeBtn = el('button', '', '取消'); closeBtn.type = 'button';
      closeBtn.addEventListener('click', () => reattachShell.close());
      actions.append(closeBtn);
      nodes.push(actions);
    } else if (state === 'inactive') {
      if (agent?.online && !agent?.disabled_at) {
        const warn = el('div', 'reattach-online-warn');
        const span = el('span');
        span.append('旧 Agent ', el('strong', 'alert-emphasis-warning', '在线'), '，重新接入后会失效');
        warn.append(amberWarnSVG(), span);
        nodes.push(warn);
      }
      const kv = el('div', 'reattach-kv');
      kv.append(
        el('span', 'reattach-kv-label', '保留'),
        el('span', '', '名称、套餐、分组、标签、网络目标、全部历史、忽略项、性能实测记录'),
        el('span', 'reattach-kv-label', '重置'),
        el('span', '', '硬件和磁盘清单、安全基线、磁盘故障标记、盘型（等新 Agent 上报后重新生成）')
      );
      nodes.push(kv);
      const rootOpt = rootOptionNode();
      if (rootOpt) nodes.push(rootOpt);
      else nodes.push(el('p', 'details-note', '当前 Server 不能生成一键安装命令'));
      const actions = el('div', 'reattach-actions');
      const cancelBtn = el('button', '', '取消'); cancelBtn.type = 'button'; cancelBtn.disabled = busy;
      cancelBtn.addEventListener('click', () => reattachShell.close());
      const genBtn = el('button', 'primary-action', busy ? '正在生成…' : '生成安装命令');
      genBtn.type = 'button';
      genBtn.disabled = busy || !mutationCSRFToken || !serverBuild.one_click_install;
      genBtn.addEventListener('click', () => void generateCommand());
      actions.append(cancelBtn, genBtn);
      nodes.push(actions);
    } else if (state === 'active') {
      nodes.push(el('p', '', `已有一条命令，${fmtExpiry(activeExpiresAt)} 前有效`));
      const rootOpt = rootOptionNode();
      if (rootOpt) nodes.push(rootOpt);
      const actions = el('div', 'reattach-actions is-split');
      const revokeBtn = el('button', 'enrollment-revoke', '作废');
      revokeBtn.type = 'button'; revokeBtn.disabled = busy || !mutationCSRFToken;
      revokeBtn.addEventListener('click', () => void revokeCommand());
      const right = el('div', 'reattach-actions-right');
      const closeBtn = el('button', '', '关闭'); closeBtn.type = 'button'; closeBtn.disabled = busy;
      closeBtn.addEventListener('click', () => reattachShell.close());
      const regenBtn = el('button', 'primary-action', busy ? '正在生成…' : '重新生成');
      regenBtn.type = 'button'; regenBtn.disabled = busy || !mutationCSRFToken || !serverBuild.one_click_install;
      regenBtn.addEventListener('click', () => void generateCommand());
      right.append(closeBtn, regenBtn);
      actions.append(revokeBtn, right);
      nodes.push(actions);
    } else if (state === 'generated') {
      nodes.push(el('p', '', '在新机器上用 root 运行：'));
      const cmdBox = el('div', 'copy-block');
      const cmdCode = el('code', '', generatedCommand);
      cmdCode.dataset.root = 'true';
      const copyBtn = el('button', '', '复制');
      copyBtn.type = 'button';
      copyBtn.addEventListener('click', () => {
        navigator.clipboard?.writeText(generatedCommand).then(
          () => PublicEgressCheck?.copyFeedback(copyBtn, true),
          () => PublicEgressCheck?.copyFeedback(copyBtn, false)
        );
      });
      cmdBox.append(cmdCode, copyBtn);
      nodes.push(cmdBox);
      nodes.push(el('span', 'details-note', `只能用一次 · ${fmtExpiry(activeExpiresAt)} 前有效（24 小时）`));
      const wait = el('div', 'reattach-wait');
      wait.append(el('span', 'reattach-wait-dot'), el('span', '', '等待新 Agent 接入…'));
      nodes.push(wait);
      const actions = el('div', 'reattach-actions is-split');
      const revokeBtn = el('button', 'enrollment-revoke', '作废这条命令');
      revokeBtn.type = 'button'; revokeBtn.disabled = busy || !mutationCSRFToken;
      revokeBtn.addEventListener('click', () => void revokeCommand());
      const closeBtn = el('button', '', '关闭'); closeBtn.type = 'button';
      closeBtn.addEventListener('click', () => reattachShell.close());
      actions.append(revokeBtn, closeBtn);
      nodes.push(actions);
    } else if (state === 'success') {
      const wrap = el('div', 'reattach-success');
      const copy = el('div', 'reattach-success-copy');
      const ver = agent?.version && agent.version !== 'unknown' ? `${agent.version} · ` : '';
      const atStr = fmtExpiry(agent?.reattached_at || Date.now());
      copy.append(
        el('strong', '', '已重新接入'),
        el('span', '', `已接入新 Agent ${ver}${atStr}`)
      );
      const doneBtn = el('button', '', '完成'); doneBtn.type = 'button';
      doneBtn.addEventListener('click', () => reattachShell.close());
      wrap.append(successSVG(), copy, doneBtn);
      nodes.push(wrap);
    }

    reattachBody.replaceChildren(...nodes);
  }

  async function open(agent, trigger) {
    if (!agent?.agent_id || agent.revoked) return;
    generation++;
    const seq = generation;
    const targetId = agent.agent_id;
    abortRequests();
    stopPoll();
    agentId = targetId;
    agentName = agent.name || '未命名 Agent';
    openedReattachedAt = Number(agent.reattached_at || 0);
    generatedCommand = '';
    activeExpiresAt = null;
    rootChecked = false;
    errorText = '';
    busy = false;
    state = 'loading';
    reattachShell.heading('重新接入', agentName);
    paint();
    reattachShell.open(trigger);
    const controller = new AbortController();
    reqController = controller;
    try {
      const data = await readJSON(`/api/v1/web/agents/${encodeURIComponent(targetId)}/reattach`, controller.signal);
      if (seq !== generation || controller.signal.aborted || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
      if (data?.active) {
        activeExpiresAt = data.expires_at || null;
        state = 'active';
        startPoll();
      } else {
        state = 'inactive';
      }
      paint();
    } catch {
      if (seq !== generation || controller.signal.aborted || !reattachAgentDialog.open || agentId !== targetId || state === 'success') return;
      state = 'inactive';
      errorText = '读取重新接入状态失败，请重试。';
      paint();
    } finally {
      if (reqController === controller) reqController = null;
    }
  }

  function onClose() {
    generation++;
    abortRequests();
    stopPoll();
    busy = false;
    generatedCommand = '';
    activeExpiresAt = null;
    reattachBody.replaceChildren();
    agentId = '';
    state = 'idle';
  }

  return {
    open,
    onClose,
    checkReattached,
    isOpenFor: id => Boolean(reattachAgentDialog.open && agentId === id),
    close: () => { if (reattachAgentDialog.open) reattachShell.close(); else onClose(); },
  };
})();

async function setAgentDisabled(agent, disabled, button) {
  if (!mutationCSRFToken || agent.revoked) return;
  if(disabled && !await DialogShell.confirm({title:'暂停监控',device:agent.name,message:'暂停后不再接收数据，可以随时恢复。',confirmText:'确认暂停',danger:true,trigger:button}))return;
  const mutation = agentState.beginMutation(agent.agent_id, ['lifecycle']);
  if (!mutation) return;
  button.disabled = true;
  const action = disabled ? 'disable' : 'enable';
  try {
    const response = await fetch(`/api/v1/web/agents/${encodeURIComponent(agent.agent_id)}/${action}`, {
      method: 'POST',
      cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken},
      body: '{}',
    });
    if (response.status === 401) {
      location.assign('/login');
      return;
    }
    if (!response.ok) {
      const detail = await response.json().catch(() => ({}));
      throw new Error(detail?.error?.message || response.statusText || '操作失败，请重试');
    }
    const changed = await response.json();
    if (!changed.agent || changed.agent.revoked || Boolean(changed.agent.disabled_at) !== disabled) {
      throw new Error('Agent state did not change');
    }
    if (!finishResource(mutation, changed.agent)) return;
    render();
    await refresh();
  } catch (error) {
    button.disabled = false;
    const note = button.closest?.('.details-action-row')?.querySelector?.('.details-note');
    if (note && error?.message) { note.textContent = error.message; note.hidden = false; }
  } finally {
    finishResource(mutation);
  }
}

function youtubeRegions() { return dashboardData.catalog().youtube_ad_free_regions || []; }

function googleStatusPanel(agent) {
  const panel = document.createElement('section');
  panel.className = 'google-checks';
  panel.hidden = agent.youtube_check_enabled===false;
  panel.setAttribute('aria-label', 'YouTube 地区检测结果');
  const {label, tone, regionTone} = YouTubeStatus.display(agent, youtubeRegions());
  const item = document.createElement('div');
  item.className = 'google-check';
  const name = document.createElement('span');
  name.className = 'youtube-icon'; name.textContent = '▶'; name.setAttribute('aria-hidden','true');
  const result = document.createElement('strong');
  result.className = `check-result ${tone}`;
  result.textContent = label;
  if (regionTone !== 'unknown') result.dataset.regionTone = regionTone;
  const brand = document.createElement('span');brand.className='youtube-name';brand.textContent='YouTube';
  item.append(name, brand, result);
  panel.append(item);
  return panel;
}

async function rerunGoogleStatus(agent, button, feedback) {
  if (!mutationCSRFToken || agent.youtube_check_enabled===false) return;
  const mutation = agentState.beginMutation(agent.agent_id, ['google']);
  if (!mutation) return;
  agentActionErrors.delete(`${agent.agent_id}/google`);
  button.disabled = true;
  button.textContent = '检测中…';
  feedback.textContent = '';
  try {
    const response = await fetch(`/api/v1/web/agents/${encodeURIComponent(agent.agent_id)}/google-status`, {
      method: 'POST', cache: 'no-store',
      headers: {'Content-Type': 'application/json', 'X-CSRF-Token': mutationCSRFToken}, body: '{}',
    });
    if (response.status === 401) { location.assign('/login'); return; }
    if (!response.ok) {
      let errObj = null;
      let message = 'YouTube 地区检测请求失败';
      try { errObj = (await response.json()).error || null; message = YouTubeStatus.errorText(errObj); } catch (error) { /* use safe fallback */ }
      throw Object.assign(new Error(message), {status: response.status, code: errObj?.code || '', serverMessage: errObj?.message || ''});
    }
    finishResource(mutation, {google_status: {...agents.get(agent.agent_id)?.google_status, pending: true}});
    render();
  } catch (error) {
    button.textContent = '重新检测';
    button.disabled = false;
    const uncertain = (!error.status || error.status >= 500) && error.code !== 'panel_upstream_lost';
    button.disabled = uncertain;
    feedback.textContent = error.serverMessage || (uncertain ? '结果未确认' : YouTubeStatus.errorText(error));
    agentActionErrors.set(`${agent.agent_id}/google`, feedback.textContent);
  } finally {
    finishResource(mutation);
  }
}

for (const button of document.querySelectorAll('[data-copy-target]')) {
  button.addEventListener('click', async () => {
    const target = document.querySelector(`#${button.dataset.copyTarget}`);
    if (!target || !target.textContent) return;
    const label = button.textContent;
    try {
      await navigator.clipboard.writeText(target===createdEnrollment?manualCredential:target.textContent);
      PublicEgressCheck.copyFeedback(button,true);
    } catch (error) {
      PublicEgressCheck.copyFeedback(button,false);
    }
  });
}

const planFields = {
  traffic_mode: '#plan-traffic-mode', quota_value: '#plan-quota-value', quota_unit: '#plan-quota-unit',
  cycle_kind: '#plan-cycle-kind', cycle_count: '#plan-cycle-count', cycle_anchor: '#plan-cycle-anchor', timezone: '#plan-timezone',
  calibration_value: '#plan-calibration-value', calibration_unit: '#plan-calibration-unit',
  bandwidth_value: '#plan-bandwidth-value', bandwidth_unit: '#plan-bandwidth-unit', currency: '#plan-currency',
  purchase_price: '#plan-purchase-price', purchase_price_period: '#plan-purchase-period',
  renewal_price: '#plan-renewal-price', renewal_price_period: '#plan-renewal-period',
  purchase_date: '#plan-purchase-date', renewal_date: '#plan-renewal-date', renewal_url: '#plan-renewal-url', expiry_date: '#plan-expiry-date',
  country_code_override: '#plan-country-code',
};
const renewalURLInput=document.querySelector('#plan-renewal-url');
const renewalURLHint=document.querySelector('#plan-renewal-url-hint');
const renewalURLHelp=renewalURLHint.textContent;
function validateRenewalURL(){
  const {error}=Management.parseRenewalURL(renewalURLInput.value);
  if(error)renewalURLInput.setAttribute('aria-invalid','true');else renewalURLInput.removeAttribute('aria-invalid');
  renewalURLHint.classList.toggle('text-danger',Boolean(error));
  renewalURLHint.textContent=error||renewalURLHelp;
  return !error;
}
renewalURLInput.addEventListener('input',validateRenewalURL);
const planFieldValues=()=>Object.fromEntries(Object.entries(planFields).map(([key,selector])=>[key,key==='currency'&&document.querySelector(selector).value==='__custom__'?document.querySelector('#plan-currency-custom').value:document.querySelector(selector).value]));
const readPlanDraft=()=>({limited:document.querySelector('#quota-limit').value,traffic_enabled:planTrafficEnabled.checked,...planFieldValues()});
let planEditor, planRenewal;
function ensurePlanDialogs(){
  planEditor ||= PlanEditor.create({agents,read:readPlanDraft,
  onclose: () => { pendingPlanAgentID = ''; planEditGeneration++; }, onclear: () => clearPlan(),
});
  planRenewal ||= PlanRenewal.create({agents,
  canWrite: id => Boolean(mutationCSRFToken && agents.has(id) && !agents.get(id).revoked && !agentState.blocked(id) && !agentState.busy(id,'plan')),
  csrf: () => mutationCSRFToken, begin: id => agentState.beginMutation(id,['plan']),
  finish: (token,patch) => finishPlanResource(token,patch),
  changed: () => { if(!suspended)render(); },
  opening: () => { selectorView.hide(); },
  edit: (id,trigger) => { const agent=agents.get(id);if(agent){openPlanDialog(agent,trigger);document.querySelector('#plan-renewal-date').focus();} },
  });
}
function openPlanRenewal(agent,trigger=null) {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(()=>{const live=agents.get(agent.agent_id);if(live)return openPlanRenewal(live,trigger);});
  if(!agents.has(agent.agent_id)||agent.revoked||agentState.blocked(agent.agent_id))return;
  return withPanelAssets('plans',()=>{
    ensurePlanDialogs();
    planEditor.handoff(()=>{if(agents.has(agent.agent_id)&&!agentState.blocked(agent.agent_id))planRenewal.open(agent.agent_id,trigger);});
  },{type:'renewal',id:agent.agent_id});
}

function togglePlanTrafficFields() {
  planTrafficFields.classList.toggle('hidden', !planTrafficEnabled.checked);
}

let planDialogMode='plan',quotaOffConfirmed=true,planOrigin=null;
function openPlanDialog(agent, trigger = null, mode='plan') {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(()=>{const live=agents.get(agent.agent_id);if(live)return openPlanDialog(live,trigger,mode);});
  return withPanelAssets('plans',()=>{
    if(!agents.has(agent.agent_id)||agentState.blocked(agent.agent_id))return;
    ensurePlanDialogs();
    showPlanDialog(agents.get(agent.agent_id),trigger,mode);
  },{type:'plan',id:agent.agent_id,mode});
}

function showPlanDialog(agent, trigger, mode) {
  if(planRenewal?.unconfirmed(agent.agent_id))return;
  planRenewal?.close();
  planOrigin=trigger;
  planEditor.open(agent.agent_id,trigger,()=>{
  planDialogMode=mode;planDialog.dataset.mode=mode;document.querySelector('#plan-title').textContent=mode==='quota'?'流量配额':'编辑套餐';document.querySelector('#plan-information').hidden=mode==='quota';document.querySelector('#quota-information').hidden=mode!=='quota';document.querySelector('#plan-clear').hidden=mode==='quota';document.querySelector('#quota-decimal-note').hidden=mode!=='quota';quotaOffConfirmed=true;document.querySelector('#quota-off-confirm').hidden=true;
  planEditGeneration++;
  pendingPlanAgentID = agent.agent_id;
  planForm.reset();
  const plan = agent.plan || {};
  planQuotaSession = PlanUnits.open(plan);
  planAgentName.textContent = agent.name || agent.state?.hostname || '未命名 Agent';planAgentName.title=planAgentName.textContent;
  planTrafficEnabled.checked = Boolean(plan.traffic_mode);
  for (const [key, selector] of Object.entries(planFields)) {
    const input = document.querySelector(selector);
    const fallback = key === 'cycle_count' ? '1' : key === 'timezone' ? (Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC') : '';
    if(input.tagName==='SELECT'){
      for(const old of Array.from(input.options))if(old.dataset.planStored==='true')old.remove();
      if(plan[key]&&!Array.from(input.options).some(o=>o.value===String(plan[key]))){const o=document.createElement('option');o.value=String(plan[key]);o.textContent=o.value+(key.endsWith('_price_period')?'（未知周期，保留原值）':'');o.dataset.planStored='true';input.append(o);}
    }
    input.value = key.startsWith('calibration_') ? (key === 'calibration_unit' ? 'GB' : '') : (plan[key] ?? fallback);
  }
  validateRenewalURL();
  document.querySelector('#plan-currency-custom').hidden=true;document.querySelector('#plan-currency-custom').required=false;
  if (!plan.traffic_mode) document.querySelector('#plan-traffic-mode').value = 'sum';
  if (!plan.quota_unit) document.querySelector('#plan-quota-unit').value = 'TB';
  if (plan.quota_value) {
    document.querySelector('#plan-quota-value').value = planQuotaSession.shown.value;
    document.querySelector('#plan-quota-unit').value = planQuotaSession.shown.unit;
  }
  const quotaNote = document.querySelector('#plan-quota-note');
  quotaNote.removeAttribute('title');
  quotaNote.textContent='照常统计，不显示进度条';
  if (!plan.cycle_kind) document.querySelector('#plan-cycle-kind').value = 'monthly';if(!plan.cycle_anchor)document.querySelector('#plan-cycle-anchor').value=Management.quotaAnchorDefault(plan,Date.now(),document.querySelector('#plan-timezone').value||'UTC');document.querySelector('#quota-cycle-day').value=Number(document.querySelector('#plan-cycle-anchor').value.slice(-2))||1;document.querySelector('#quota-limit').value=plan.traffic_mode&&!plan.quota_value?'unlimited':'limited';syncPlanTimezone();const cycleMore=document.querySelector('.quota-cycle-more');cycleMore.open=plan.cycle_kind&&plan.cycle_kind!=='monthly'||Number(plan.cycle_count||1)!==1||!plan.timezone;document.querySelector('#quota-cycle-options').setAttribute('aria-expanded',String(cycleMore.open));const days=Card.cycleDays(plan,Date.now());document.querySelector('#quota-cycle-summary').textContent=plan.cycle_start&&plan.cycle_end?'当前周期 '+shortPlanDate(plan.cycle_start)+' – '+shortPlanDate(plan.cycle_end)+(days?'，已过 '+Math.max(0,days.day-1)+' 天':''):'';syncQuotaPresentation();
  planError.classList.add('hidden');
  planError.textContent = '';
  togglePlanTrafficFields();
  });
}

const shortPlanDate=v=>{const d=new Date(v);return String(d.getMonth()+1).padStart(2,'0')+'-'+String(d.getDate()).padStart(2,'0');};
function syncQuotaPresentation(){const limit=document.querySelector('#quota-limit').value;document.querySelector('#quota-amount').hidden=limit==='unlimited';for(const group of document.querySelectorAll('[data-quota-segment]')){const value=group.dataset.quotaSegment==='limit'?limit:document.querySelector('#plan-traffic-mode').value;for(const b of group.querySelectorAll('button'))b.setAttribute('aria-pressed',String(b.dataset.value===value));}const kind=document.querySelector('#plan-cycle-kind').value,monthly=kind==='monthly';document.querySelector('#quota-cycle-count-label').textContent={monthly:'每隔几个月',yearly:'每隔几年',days:'每隔几天'}[kind];const cycleHelp=document.querySelector('#quota-cycle-help');if(cycleHelp){cycleHelp.textContent='';cycleHelp.hidden=true;}document.querySelector('#quota-cycle-day').hidden=document.querySelector('#quota-cycle-day-label').hidden=!monthly;syncRenewalDayOffer();}
function renewalDayOffer(){return Management.renewalDayOffer(agents.get(pendingPlanAgentID)?.plan||{},{kind:document.querySelector('#plan-cycle-kind').value,count:document.querySelector('#plan-cycle-count').value,anchor:document.querySelector('#plan-cycle-anchor').value});}
function syncRenewalDayOffer(){const day=renewalDayOffer();document.querySelector('#quota-renewal-day').hidden=!day;document.querySelector('#quota-renewal-day-text').textContent=day?'续费日是 '+day+' 日':'';}
// Only fills the form; nothing changes until it is saved.
document.querySelector('#quota-renewal-day-apply').addEventListener('click',()=>{const day=renewalDayOffer();if(!day)return;document.querySelector('#quota-cycle-day').value=day;setMonthlyQuotaDay();planEditGeneration++;syncRenewalDayOffer();});
for(const group of document.querySelectorAll('[data-quota-segment]'))for(const b of group.querySelectorAll('button'))b.addEventListener('click',()=>{document.querySelector(group.dataset.quotaSegment==='limit'?'#quota-limit':'#plan-traffic-mode').value=b.dataset.value;planEditGeneration++;syncQuotaPresentation();});
planTrafficEnabled.addEventListener('change',()=>{if(!planTrafficEnabled.checked&&agents.get(pendingPlanAgentID)?.plan?.traffic_mode){quotaOffConfirmed=false;document.querySelector('#quota-off-confirm').hidden=false;}else{quotaOffConfirmed=true;document.querySelector('#quota-off-confirm').hidden=true;togglePlanTrafficFields();}});
document.querySelector('#quota-keep-on').addEventListener('click',()=>{planTrafficEnabled.checked=true;quotaOffConfirmed=true;document.querySelector('#quota-off-confirm').hidden=true;togglePlanTrafficFields();});
document.querySelector('#quota-confirm-off').addEventListener('click',()=>{quotaOffConfirmed=true;document.querySelector('#quota-off-confirm').hidden=true;togglePlanTrafficFields();});
function syncPlanTimezone(){
  const input=document.querySelector('#plan-timezone'),valid=Boolean(Management.planDate(Date.now(),input.value||'UTC'));
  input.setAttribute('aria-invalid',String(!valid));document.querySelector('#plan-timezone-error').hidden=valid;
  document.querySelector('#quota-timezone').textContent='时区：'+(input.value||'UTC')+(valid?'':' · 时区无效');
  return valid;
}
function setMonthlyQuotaDay(){if(syncPlanTimezone())document.querySelector('#plan-cycle-anchor').value=Management.monthlyQuotaAnchor(document.querySelector('#quota-cycle-day').value,Date.now(),document.querySelector('#plan-timezone').value||'UTC');}
document.querySelector('#quota-cycle-day').addEventListener('input',setMonthlyQuotaDay);
document.querySelector('#plan-timezone').addEventListener('input',()=>{if(planDialogMode==='quota'&&document.querySelector('#plan-cycle-kind').value==='monthly')setMonthlyQuotaDay();else syncPlanTimezone();});
document.querySelector('#plan-open-quota').addEventListener('click',()=>{const a=agents.get(pendingPlanAgentID);if(a)openPlanDialog(a,planOrigin,'quota');});
document.querySelector('#plan-cycle-kind').addEventListener('change',()=>{if(document.querySelector('#plan-cycle-kind').value==='monthly')setMonthlyQuotaDay();syncQuotaPresentation();if(document.querySelector('#plan-cycle-kind').value!=='monthly'){document.querySelector('.quota-cycle-more').open=true;document.querySelector('#quota-cycle-options').setAttribute('aria-expanded','true');}});
document.querySelector('#quota-cycle-options').addEventListener('click',()=>{const more=document.querySelector('.quota-cycle-more');more.open=!more.open;document.querySelector('#quota-cycle-options').setAttribute('aria-expanded',String(more.open));if(more.open)document.querySelector('#plan-cycle-count').focus();});
document.querySelector('#plan-currency').addEventListener('change',()=>{const input=document.querySelector('#plan-currency-custom'),custom=document.querySelector('#plan-currency').value==='__custom__';input.hidden=!custom;input.required=custom;if(custom)input.focus();});
planForm.addEventListener('input', () => { planEditGeneration++; syncRenewalDayOffer(); });
planForm.addEventListener('change', () => { planEditGeneration++; });

async function savePlanPayload(agentID, payload, signal) {
  return Management.write(`/api/v1/web/agents/${encodeURIComponent(agentID)}/plan`, {
    method: 'PUT', csrf: mutationCSRFToken, payload, signal, unauthorized: () => location.assign('/login'),
  });
}

planForm.addEventListener('submit', async event => {
  event.preventDefault();
  if (!pendingPlanAgentID || !mutationCSRFToken || !planEditor.canSubmit() || planRenewal?.unconfirmed(pendingPlanAgentID)) return;
  if(planDialogMode==='quota'&&!planTrafficEnabled.checked&&!quotaOffConfirmed)return;
  if(planDialogMode==='plan'&&!validateRenewalURL()){renewalURLInput.focus();return;}
  let payload;try {payload=Management.planSectionPayload(agents.get(pendingPlanAgentID)?.plan||{},planDialogMode,planFieldValues(),{enabled:planTrafficEnabled.checked,limited:document.querySelector('#quota-limit').value==='limited',quotaSession:planQuotaSession});}
  catch (error) { planError.textContent = error.message; planError.classList.remove('hidden'); return; }
  const agentID=pendingPlanAgentID,submittedDraft=JSON.stringify(readPlanDraft());
  const mutation = agentState.beginMutation(agentID, ['plan', 'country']);
  if (!mutation) return;
  const editorToken = planEditor.begin();
  const controller = new AbortController(); planWriteControllers.set(agentID, controller);
  planError.classList.add('hidden');
  try {
    const saved = await savePlanPayload(agentID, payload, controller.signal);
    const {renewal=null, ...plan} = saved||{};
    planRenewal?.invalidate(agentID);
    if (!finishPlanResource(mutation, {plan:saved?plan:null, renewal})) return;
    if (pendingPlanAgentID === agentID && planEditor.snapshot().generation===editorToken&&JSON.stringify(readPlanDraft())===submittedDraft) planDialog.close();
    if(!suspended)render();
  } catch (error) {
    if (!controller.signal.aborted && !agentState.blocked(agentID) && pendingPlanAgentID === agentID && planEditor.snapshot().generation===editorToken&&JSON.stringify(readPlanDraft())===submittedDraft) {
      planError.textContent = error.message || '套餐资料保存失败';
      planError.classList.remove('hidden');
    }
  } finally {
    if (planWriteControllers.get(agentID) === controller) planWriteControllers.delete(agentID);
    finishPlanResource(mutation);
    planEditor.finish(editorToken);
  }
});

async function clearPlan() {
  if (!pendingPlanAgentID || !mutationCSRFToken || !planEditor.canSubmit() || planRenewal?.unconfirmed(pendingPlanAgentID)) return;
  const agentID=pendingPlanAgentID,submittedDraft=JSON.stringify(readPlanDraft());
  const mutation = agentState.beginMutation(agentID, ['plan', 'country']);
  if (!mutation) return;
  const editorToken = planEditor.begin();
  const controller = new AbortController(); planWriteControllers.set(agentID, controller);
  try {
    await savePlanPayload(agentID, Management.planSectionPayload(agents.get(agentID)?.plan||{},'clear'), controller.signal);
    planRenewal?.invalidate(agentID);
    if (!finishPlanResource(mutation, {plan:null, renewal:null})) return;
    if (pendingPlanAgentID === agentID && planEditor.snapshot().generation===editorToken&&JSON.stringify(readPlanDraft())===submittedDraft) planDialog.close();
    if(!suspended)render();
  } catch (error) {
    if (!controller.signal.aborted && !agentState.blocked(agentID) && pendingPlanAgentID === agentID && planEditor.snapshot().generation===editorToken&&JSON.stringify(readPlanDraft())===submittedDraft) {
      planError.textContent = error.message || '套餐资料清除失败';
      planError.classList.remove('hidden');
    }
  } finally {
    if (planWriteControllers.get(agentID) === controller) planWriteControllers.delete(agentID);
    finishPlanResource(mutation);
    planEditor.finish(editorToken);
  }
}

function finishPlanResource(token,patch={}) {
  if(patch.plan?.country_code_override&&token?.groups.includes('country'))patch={...patch,country_code:patch.plan.country_code_override,country_source:'manual'};
  return suspended ? agentState.finishMutation(token,patch) : finishResource(token,patch);
}

function metric(label, value) {
  const box = document.createElement('div');
  box.className = 'metric';
  const name = document.createElement('label');
  name.textContent = label;
  const strong = document.createElement('strong');
  setReadableText(strong, value, `${label}: ${value}`);
  box.append(name, strong);
  return box;
}

function progressBar(percent, tone = '') {
  const track = document.createElement('div');
  track.className = `progress-track ${tone}`.trim();
  track.setAttribute('role', 'progressbar');
  const bounded = Math.max(0, Math.min(100, Number(percent || 0)));
  track.setAttribute('aria-valuenow', bounded.toFixed(1));
  track.setAttribute('aria-valuemin', '0');
  track.setAttribute('aria-valuemax', '100');
  const fill = document.createElement('span');
  fill.style.width = `${bounded}%`;
  track.append(fill);
  return track;
}

function resourceRow(label, value, detail, percent, tone = '') {
  const row = document.createElement('div');
  row.className = `resource-row ${label === 'CPU' ? 'cpu-resource' : ''} ${label === '内存' ? 'memory-resource' : ''}`.trim();
  const head = document.createElement('div');
  const name = document.createElement('span');
  name.textContent = label;
  const strong = document.createElement('strong');
  strong.textContent = value;
  head.append(name, strong);
  row.append(head);
  if (percent != null) row.append(progressBar(percent, tone));
  if (detail) {
    const small = document.createElement('small');
    small.textContent = detail;
    row.append(small);
  }
  return row;
}

function utilizationTone(percent, warning = 70, critical = 90) {
  if (percent == null || !Number.isFinite(Number(percent))) return 'unknown';
  return Number(percent) >= critical ? 'critical' : Number(percent) >= warning ? 'warning' : 'healthy';
}

function stealTone(percent) {
  return utilizationTone(percent, 2, 10);
}

function diskBusyTone(percent) {
  return utilizationTone(percent, 60, 85);
}

function metricTile(kind, icon, label, value, detail, percent, tone, extra) {
  const tile = document.createElement('section');
  tile.className = `metric-tile metric-${kind} tone-${tone || 'unknown'}`;
  const header = document.createElement('div');
  header.className = 'metric-tile-head';
  const title = document.createElement('span');
  title.className = 'metric-tile-label';
  title.innerHTML = `<i aria-hidden="true">${icon}</i>${label}`;
  const strong = document.createElement('strong');
  strong.textContent = value;
  header.append(title, strong);
  const note = document.createElement('small');
  note.textContent = detail;
  note.title = detail;
  tile.append(header, note, progressBar(percent, tone || 'unknown'));
  if (extra) tile.append(extra);
  return tile;
}

function cpuStealRow(state, stale) {
  const value = stale ? null : state.cpu_steal_percent;
  const row = document.createElement('div');
  row.className = `steal-row tone-${value == null ? 'unknown' : stealTone(value)}`;
  const label = document.createElement('span');
  label.textContent = 'CPU steal · 等待宿主机 CPU';
  label.title = '虚拟机等待宿主机 CPU 的时间占比';
  const amount = document.createElement('strong');
  amount.textContent = value == null ? '—' : pct(value);
  row.append(label, amount, progressBar(value, value == null ? 'unknown' : stealTone(value)));
  return row;
}

function pricePeriod(value) {
  return ({once: '一次性', monthly: '/ 月', quarterly: '/ 季', semiannual: '/ 半年', yearly: '/ 年'})[value] || '';
}

function calendarDaysRemaining(date, timezone = 'UTC') {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(date || '')) return '';
  const [year, month, day] = date.split('-').map(Number);
  let todayParts;
  try {
    const parts = new Intl.DateTimeFormat('en-CA', {timeZone: timezone, year: 'numeric', month: '2-digit', day: '2-digit'}).formatToParts(new Date());
    const values = Object.fromEntries(parts.map(part => [part.type, part.value]));
    todayParts = [Number(values.year), Number(values.month), Number(values.day)];
  } catch (error) {
    const today = new Date();
    todayParts = [today.getUTCFullYear(), today.getUTCMonth() + 1, today.getUTCDate()];
  }
  return Math.ceil((Date.UTC(year, month - 1, day) - Date.UTC(todayParts[0], todayParts[1] - 1, todayParts[2])) / 86400000);
}

function calendarCountdown(date, timezone = 'UTC') {
  const remaining = calendarDaysRemaining(date, timezone);
  if (remaining === '') return '';
  if (remaining < 0) return `已过期 ${Math.abs(remaining)} 天`;
  if (remaining === 0) return '今天';
  if (remaining < 60) return `${remaining} 天`;
  const months = Math.floor(remaining / 30);
  return months < 24 ? `约 ${months} 个月` : `约 ${(remaining / 365).toFixed(1)} 年`;
}

function dateInTimezone(timestamp, timezone = 'UTC') {
  try {
    return new Date(Number(timestamp)).toLocaleDateString(undefined, {timeZone: timezone});
  } catch (error) {
    return new Date(Number(timestamp)).toLocaleDateString(undefined, {timeZone: 'UTC'});
  }
}

function planFact(label, value, detail = '') {
  const item = document.createElement('div');
  const name = document.createElement('span');
  name.textContent = label;
  const strong = document.createElement('strong');
  strong.textContent = value;
  item.append(name, strong);
  if (detail) {
    const small = document.createElement('small');
    small.textContent = detail;
    item.append(small);
  }
  return item;
}

function compactPrice(plan) {
  return CardMetrics.price(plan);
}

function planDeadline(agent) {
  const {type,days,field}=DashboardModel.renewal(agent);
  if (type==='invalid') return {label:'日期无效',tone:''};
  if (!Number.isInteger(days)) return {label:'未设续费日',tone:''};
  const renewal=field!=='expiry_date';
  let label;
  if (days<0) label=renewal?'续费日已过 '+Math.abs(days)+' 天':'已到期 '+Math.abs(days)+' 天';
  else if (days===0) label=renewal?'续费日已到':'今天到期';
  else label=days+' 天后'+(renewal?'续费':'到期');
  return {label,tone:type==='overdue'?'danger':type==='due_soon'?'warn':''};
}

function detailFact(label, value) {
  const item = document.createElement('div');
  const name = document.createElement('span');
  name.textContent = label;
  const content = document.createElement('strong');
  content.textContent = value || '—';
  item.append(name, content);
  return item;
}

function setReadableText(element, value, accessibleValue = value) {
  setCardText(element, value);
  element.title = value;
  element.setAttribute('aria-label', accessibleValue);
}

function setCardNameText(element,value){setCardText(element,value);element.title='';element.setAttribute('aria-label',value);}

function systemLogo(os) {
  const logo=document.createElement('img'),system=CardMetrics.os(os);
  logo.src=`/vendor/card-icons/${system.icon}.svg`;logo.alt='';logo.setAttribute('aria-hidden','true');
  logo.addEventListener('error',()=>{if(!logo.src.endsWith('/generic.svg'))logo.src='/vendor/card-icons/generic.svg';},{once:true});
  return logo;
}

let countryNameMap = null;
function countryDisplayName(code) {
  if (!countryNameMap) {
    countryNameMap = new Map((globalThis.Management?.countries?.() || []).map(item => [item.code, item.zh || item.code]));
  }
  return countryNameMap.get(code) || code;
}

function countryMark(code, source, enabled=true) {
  const mark = document.createElement('span');
  mark.className = 'country-mark';
  mark.hidden = !enabled;
  if(!enabled)return mark;
  const normalized = /^[A-Z]{2}$/.test(code || '') ? code : '';
  if (normalized) {
    mark.dataset.countryCode = normalized;
    const regionName = countryDisplayName(normalized);
    mark.title = source === 'manual' ? `${regionName} · 手动设置` : regionName;
    mark.setAttribute('aria-label', mark.title);
    const flag = document.createElement('img');
    flag.className = 'country-flag';
    flag.src = `/vendor/flag-icons/4x3/${normalized.toLowerCase()}.svg`;
    flag.alt = '';
    flag.setAttribute('aria-hidden', 'true');
    flag.addEventListener('error', () => {
      mark.replaceChildren('🌐');
      mark.removeAttribute('data-country-code');
      mark.title = '地区未知';
      mark.setAttribute('aria-label', '地区未知');
    }, {once: true});
    mark.append(flag);
  } else {
    mark.textContent = '🌐';
    mark.title = '地区未知';
    mark.setAttribute('aria-label', '地区未知');
  }
  return mark;
}

async function verifyCountryRequest(agent, button, feedback) {
  const agentID = agent.agent_id;
  if (countryWriteControllers.has(agentID) || agentState.blocked(agentID)) return;
  const controller = new AbortController(); countryWriteControllers.set(agentID, controller);
  button.disabled = true; feedback.textContent = '正在核实服务器上的单次识别记录…';
  let offerNew = false;
  try {
    const committed = await readAgentDetail(agentID, controller.signal);
    if (!committed || controller.signal.aborted || agentState.blocked(agentID)) return;
    agent = agents.get(agentID);
    const operation = agent?.country_code_lookup_operation;
    if (operation && operation.operation_id !== uncertainCountryRequests.get(agentID)) {
      uncertainCountryRequests.delete(agentID); agentActionErrors.delete(`${agentID}/country`);
    } else {
      offerNew = true;
      agentActionErrors.set(`${agentID}/country`, '服务器尚未确认前请求；无法断言失败。可再次核实，或明确确认发起新的单次识别。');
    }
  } catch (error) {
    if (!controller.signal.aborted && !agentState.blocked(agentID)) agentActionErrors.set(`${agentID}/country`, '核实失败，前请求仍不确定；不会自动重新提交。');
  } finally {
    if (countryWriteControllers.get(agentID) === controller) countryWriteControllers.delete(agentID);
    render();
  }
  if (offerNew && !controller.signal.aborted) await refreshCountryCodeLookup(agent, button, feedback, true);
}

async function refreshCountryCodeLookup(agent, button, feedback, newAfterVerification = false) {
  agent = agents.get(agent.agent_id);
  if (!agent || !mutationCSRFToken || agent.country_lookup_enabled===false || !agent.management?.country_code_lookup || !agent.online
    || agent.disabled_at || agent.revoked || (uncertainCountryRequests.has(agent.agent_id) && !newAfterVerification)
    || ['requested', 'delivered'].includes(agent.country_code_lookup_operation?.status)) return;
  agentActionErrors.delete(`${agent.agent_id}/country`);render(new Set([agent.agent_id]));
  if (!await DialogShell.confirm({title:'重新识别出口地区',device:agent.name,trigger:button,message:newAfterVerification
    ? '上次请求结果不明，要重新识别吗？'
    : '通过 ipwho.is 识别出口地区，失败时保留当前值',confirmText:'重新识别'})) return;
  const mutation = agentState.beginMutation(agent.agent_id, ['country']);
  if (!mutation) return;
  const controller = new AbortController(); countryWriteControllers.set(agent.agent_id, controller);
  agentActionErrors.delete(`${agent.agent_id}/country`);
  button.disabled = true;
  button.textContent = '已触发…';
  feedback.textContent = '';
  try {
    const operation = await Management.write(`/api/v1/web/agents/${encodeURIComponent(agent.agent_id)}/country-code/refresh`, {
      csrf: mutationCSRFToken, payload: {}, signal: controller.signal, unauthorized: () => location.assign('/login'),
    });
    if (!finishResource(mutation, {country_code_lookup_operation: operation})) return;
    uncertainCountryRequests.delete(agent.agent_id);
    render();
  } catch (error) {
    if (controller.signal.aborted || agentState.blocked(agent.agent_id) || !agents.has(agent.agent_id)) return;
    if (!error.status || error.status >= 500) uncertainCountryRequests.set(agent.agent_id, agent.country_code_lookup_operation?.operation_id || '');
    button.textContent = '重新识别一次';
    button.disabled = false;
    feedback.textContent = uncertainCountryRequests.has(agent.agent_id)
      ? '提交结果不确定；不会自动重试。请刷新状态核实，当前国家/地区保留。'
      : error.message || '国家/地区识别请求失败';
    agentActionErrors.set(`${agent.agent_id}/country`, error.message || '国家/地区识别请求失败');
  } finally {
    if (countryWriteControllers.get(agent.agent_id) === controller) countryWriteControllers.delete(agent.agent_id);
    finishResource(mutation);
    reconciliation.notify(agent.agent_id);
    render();
  }
}

async function readMutationError(response) {
  try {
    const body = await response.json();
    return body.error?.message || body.message || response.statusText;
  } catch (error) {
    return response.statusText;
  }
}

async function saveAgentName(agent, input, saveButton) {
  const name = input.value.trim();
  if (!Management.validName(input.value)) {
    input.setCustomValidity('名称不能为空，最多 100 UTF-8 字节，且不能包含换行或 NUL');
    input.reportValidity();
    return;
  }
  input.setCustomValidity('');
  const mutation = agentState.beginMutation(agent.agent_id, ['name']);
  if (!mutation) return;
  const draft = input.value, editGeneration = agentNameEditGeneration.get(agent.agent_id);
  const controller = new AbortController();
  nameWriteControllers.set(agent.agent_id, controller);
  saveButton.disabled = true;
  try {
    const updated = await Management.write(`/api/v1/web/agents/${encodeURIComponent(agent.agent_id)}/name`, {
      method: 'PUT', csrf: mutationCSRFToken, payload: {name}, signal: controller.signal,
      unauthorized: () => location.assign('/login'),
    });
    if (!finishResource(mutation, {name: updated.name})) return;
    if (agentNameDrafts.get(agent.agent_id) === draft && agentNameEditGeneration.get(agent.agent_id) === editGeneration) {
      editingAgentNames.delete(agent.agent_id);
      agentNameDrafts.delete(agent.agent_id);
      agentNameErrors.delete(agent.agent_id);
    }
    render();
  } catch (error) {
    if (controller.signal.aborted || agentState.blocked(agent.agent_id) || !agents.has(agent.agent_id)
      || !editingAgentNames.has(agent.agent_id) || agentNameEditGeneration.get(agent.agent_id) !== editGeneration
      || agentNameDrafts.get(agent.agent_id) !== draft) return;
    agentNameErrors.set(agent.agent_id, error.message || '名称保存失败');
    input.setCustomValidity(error.message || '名称保存失败');
    input.reportValidity();
    saveButton.disabled = false;
  } finally {
    if (nameWriteControllers.get(agent.agent_id) === controller) nameWriteControllers.delete(agent.agent_id);
    finishResource(mutation);
    if (!controller.signal.aborted && agents.has(agent.agent_id) && !agentState.blocked(agent.agent_id)) render();
    if (!editingAgentNames.has(agent.agent_id) && agentNameEditGeneration.get(agent.agent_id)===editGeneration && document.activeElement===document.body)
      container.querySelector(`[data-agent-id="${agent.agent_id}"] .agent-name-edit`)?.focus({preventScroll:true});
  }
}

function agentNameControl(agent, state) {
  if (!editingAgentNames.has(agent.agent_id)) {
    const group = document.createElement('span'); group.className = 'agent-name-display';
    const heading = document.createElement('h2');
    setCardNameText(heading, agent.name || state.hostname || '未命名 VPS'); heading.tabIndex=0;
    const edit = document.createElement('button');
    edit.type = 'button'; edit.className = 'agent-name-edit'; edit.textContent = '✎'; edit.title = '编辑名称'; edit.setAttribute('aria-label', '编辑 Agent 名称');
    edit.dataset.focusKey='name-edit';
    edit.disabled = !mutationCSRFToken || agent.revoked || agentState.blocked(agent.agent_id);
    edit.addEventListener('click', () => {
      editingAgentNames.add(agent.agent_id); agentNameDrafts.set(agent.agent_id, agents.get(agent.agent_id)?.name || '');
      agentNameEditGeneration.set(agent.agent_id, (agentNameEditGeneration.get(agent.agent_id) || 0) + 1);
      agentNameErrors.delete(agent.agent_id); render();
      container.querySelector(`[data-agent-id="${agent.agent_id}"] [data-focus-key="name-input"]`)?.focus({preventScroll: true});
    });
    const fullName=document.createElement('span');fullName.className='name-tooltip';fullName.textContent=heading.textContent;fullName.setAttribute('aria-hidden','true');
    group.append(heading, edit, fullName);
    return group;
  }
  const group = document.createElement('span'); group.className = 'agent-name-editor';
  const input = document.createElement('input');
  input.value = agentNameDrafts.get(agent.agent_id) ?? agent.name ?? '';
  input.maxLength = 100; input.setAttribute('aria-label', 'Agent 名称'); input.dataset.focusKey = 'name-input';
  input.setCustomValidity(agentNameErrors.get(agent.agent_id) || '');
  const save = document.createElement('button'); save.type = 'button'; save.textContent = '保存';
  save.disabled = agentState.busy(agent.agent_id, 'name') || agentState.blocked(agent.agent_id);
  const cancel = document.createElement('button'); cancel.type = 'button'; cancel.textContent = '取消';
  input.addEventListener('input', () => { agentNameDrafts.set(agent.agent_id, input.value); agentNameErrors.delete(agent.agent_id); });
  save.addEventListener('click', () => saveAgentName(agent, input, save));
  cancel.addEventListener('click', () => {
    agentNameEditGeneration.set(agent.agent_id, (agentNameEditGeneration.get(agent.agent_id) || 0) + 1);
    nameWriteControllers.get(agent.agent_id)?.abort();
    editingAgentNames.delete(agent.agent_id); agentNameDrafts.delete(agent.agent_id); agentNameErrors.delete(agent.agent_id); render();
    container.querySelector(`[data-agent-id="${agent.agent_id}"] .agent-name-edit`)?.focus({preventScroll:true});
  });
  input.addEventListener('keydown', event => {
    if (event.key === 'Enter') { event.preventDefault(); save.click(); }
    if (event.key === 'Escape') { event.preventDefault(); cancel.click(); }
  });
  group.append(input, save, cancel);
  return group;
}

function countryCodeLookupControls(agent) {
  const controls = document.createElement('div');
  controls.className = 'card-detail-actions country-lookup-controls';
  const button = document.createElement('button');
  button.type = 'button';
  const status = document.createElement('span');
  status.className = 'details-note';
  status.setAttribute('role', 'status');
  status.setAttribute('aria-live', 'polite');
  function update(next) {
    agent = next;
  let statusText = '';
  const operation = agent.country_code_lookup_operation;
  if (operation && uncertainCountryRequests.has(agent.agent_id)
    && operation.operation_id !== uncertainCountryRequests.get(agent.agent_id)) {
    uncertainCountryRequests.delete(agent.agent_id); agentActionErrors.delete(`${agent.agent_id}/country`);
  }
  const capable = Boolean(agent.management?.country_code_lookup);
  const pending = operation?.status === 'requested' || operation?.status === 'delivered';
  setCardText(button, !capable ? '升级 Agent 后可重新识别' : pending ? '识别中…' : uncertainCountryRequests.has(agent.agent_id) ? '核实前次识别请求' : '重新识别');
  button.disabled = !mutationCSRFToken || !capable || !agent.online || Boolean(agent.disabled_at) || agent.revoked || pending || countryWriteControllers.has(agent.agent_id) || agentState.busy(agent.agent_id, 'country') || agentState.blocked(agent.agent_id);
  if (!capable) statusText = '需升级 Agent';
  else if (agent.revoked || agentState.blocked(agent.agent_id)) statusText = '设备已撤销';
  else if (agent.disabled_at) statusText = '设备已暂停';
  else if (!agent.online) statusText = '设备离线';
  else if (operation?.status === 'requested') statusText = '排队中';
  else if (operation?.status === 'delivered') statusText = '识别中';
  else if (operation?.status === 'unknown') statusText = '超时，结果未知';
  else if (operation?.status === 'failed') statusText = '上次识别失败';
  else if (operation?.status === 'succeeded') statusText = `上次识别成功${operation.result_code ? `：${operation.result_code}` : ''}。`;
  if (agent.plan?.country_code_override) statusText = statusText ? `${statusText} 已手动设置，识别结果不生效` : '已手动设置，识别结果不生效';
  if (agentActionErrors.has(`${agent.agent_id}/country`)) statusText = agentActionErrors.get(`${agent.agent_id}/country`);
  if (uncertainCountryRequests.has(agent.agent_id)) statusText = statusText ? `${statusText} 结果未确认，请刷新` : '结果未确认，请刷新';
    status.dataset.result=String(['succeeded','failed','unknown'].includes(operation?.status)||agentActionErrors.has(`${agent.agent_id}/country`));
    status.hidden = !statusText;
    setCardText(status, statusText);
    if (statusText) { status.title = statusText; controls.title = statusText; button.title = statusText; }
    else { status.removeAttribute('title'); controls.removeAttribute('title'); button.removeAttribute('title'); }
    status.dataset.attention=String(['failed','unknown'].includes(operation?.status)||agentActionErrors.has(`${agent.agent_id}/country`));
  }
  update(agent);
  button.addEventListener('click', () => uncertainCountryRequests.has(agent.agent_id)
    ? verifyCountryRequest(agent, button, status) : refreshCountryCodeLookup(agent, button, status));
  controls.append(button, status);
  controls.update = update;
  return controls;
}

const agentCards = new Map();

function updateDisplay(current, next) {
  if (current.nodeType !== next.nodeType || current.nodeName !== next.nodeName) {
    current.replaceWith(next); return next;
  }
  if (current.nodeType === Node.TEXT_NODE) {
    if (current.data !== next.data) current.data = next.data;
    return current;
  }
  for (const attribute of [...current.attributes]) {
    if (!next.hasAttribute(attribute.name)) current.removeAttribute(attribute.name);
  }
  for (const attribute of next.attributes) {
    if (current.getAttribute(attribute.name) !== attribute.value) current.setAttribute(attribute.name, attribute.value);
  }
  const children = [...current.childNodes], incoming = [...next.childNodes];
  for (let i = 0; i < incoming.length; i++) {
    if (children[i]) updateDisplay(children[i], incoming[i]);
    else current.append(incoming[i]);
  }
  for (let i = incoming.length; i < children.length; i++) children[i].remove();
  return current;
}

function setCardText(node, value) {
  if (node.textContent !== value) node.textContent = value;
}

const renderedCardKeys=new Map();
const dormantCards=new Map();
let youtubeRegionKey='',youtubeRegionGeneration=0;
function cardRenderKey(a){return JSON.stringify([dashboardSnapshot?.stale(),globalThis.DeviceScores?.version(),a.name,editingAgentNames.has(a.agent_id),a.online,a.revoked,a.disabled_at,a.country_code,a.country_source,a.country_lookup_enabled,a.youtube_check_enabled,a.state,a.version,a.plan,a.renewal,a.resources,a.network,a.dashboard_traffic,a.traffic,a.google_status,youtubeRegionGeneration,a.outbounds,a.upgrade,a.updater_health,a.masked_egress,a.detail_public_egress,a.public_egress_check?.enabled,a.disk_fault_acknowledged_at,a.startup_disk_failure,a.disk_alert,a.disk_count,a.unused_disk_count,a.delete_mode,a.reattached_at,a.lost_contact_days,a.system_update,a.server_local,a.system_attention,a.security_baseline,agentState.busy(a.agent_id,'disk'),diskAckError(a),a.tag_ids,(a.tag_ids||[]).map(id=>{const t=dashboardData.catalog().tags.find(x=>x.id===id);return t?[t.name,t.color||'']:null;}),mutationCSRFToken,serverBuild.version,serverBuild.upgrade_eligible]);}
const securityBaselineFeedbackMap = new Map();
function securityBaselineFeedback(agentId) {
  const entry = securityBaselineFeedbackMap.get(agentId);
  if (!entry) return '';
  const currentDigest = agents.get(agentId)?.security_baseline?.snapshot_digest || '';
  return entry.digest === currentDigest ? entry.message : '';
}
function openSecurityBaselineDetail(agentId, trigger = null) {
  planRenewal?.close();
  deviceDetails.open(agentId, 'system', trigger, {scrollTo: '#system-security-baseline'});
}
async function acknowledgeSecurityBaseline(agentId, digest) {
  let csrf = mutationCSRFToken;
  if (!csrf) {
    try {
      const session = await readJSON('/api/v1/web/session');
      csrf = session.csrf_token || '';
      mutationCSRFToken = csrf;
    } catch { /* fall through */ }
  }
  if (!csrf) return {ok: false, conflict: false, message: '操作失败，请稍后重试'};
  const token = agentState.beginMutation(agentId, ['security_baseline']);
  if (!token) return {ok: false, conflict: false, message: '操作失败，请稍后重试'};
  securityBaselineFeedbackMap.delete(agentId);
  try {
    await Management.write(`/api/v1/web/agents/${encodeURIComponent(agentId)}/security-baseline-acknowledgement`, {
      method: 'PUT', csrf, payload: {snapshot_digest: digest}, unauthorized: () => location.assign('/login'),
    });
    const prev = agents.get(agentId)?.security_baseline || {};
    const now = dashboardData.serverNow() ?? Date.now();
    finishResource(token, {
      security_baseline: {
        ...prev,
        status: 'ok',
        baseline_at: now,
        change_count: 0,
        changes: [],
      },
    });
    return {ok: true, conflict: false, message: ''};
  } catch (error) {
    agentState.finishMutation(token);
    if (error?.status === 409 && (!error.code || error.code === 'snapshot_changed')) {
      try {
        const [dashRes] = await Promise.allSettled([
          readJSON('/api/v1/web/dashboard?ids=' + encodeURIComponent(agentId)),
          readAgentDetail(agentId),
        ]);
        if (dashRes.status === 'fulfilled') {
          const row = dashRes.value?.items?.find(item => item.agent_id === agentId);
          if (row && row.security_baseline) {
            const ticket = agentState.read(agentId, null, ['security_baseline', 'summary']);
            agentState.commitRead(ticket, DashboardData.normalize(row));
          }
        }
      } catch { /* best effort refresh */ }
      const refreshedDigest = agents.get(agentId)?.security_baseline?.snapshot_digest || '';
      const message = '状态刚有变化，已刷新，请再确认一次';
      securityBaselineFeedbackMap.set(agentId, {digest: refreshedDigest, message});
      if (!suspended) renderDashboard(new Set([agentId]));
      return {ok: false, conflict: true, message};
    }
    const message = error?.serverMessage || '操作失败，请稍后重试';
    securityBaselineFeedbackMap.set(agentId, {digest: agents.get(agentId)?.security_baseline?.snapshot_digest || '', message});
    if (!suspended) renderDashboard(new Set([agentId]));
    return {ok: false, conflict: false, message};
  }
}
async function ignoreSystemCheck(agentId, kind, item) {
  let csrf = mutationCSRFToken;
  if (!csrf) {
    const session = await readJSON('/api/v1/web/session');
    csrf = session.csrf_token || '';
    mutationCSRFToken = csrf;
  }
  if (!csrf) throw new Error('会话已失效');
  await Management.write(`/api/v1/web/agents/${encodeURIComponent(agentId)}/system-check-ignores`, {
    method: 'PUT', csrf, payload: {kind, item}, unauthorized: () => location.assign('/login'),
  });
  await dashboardData.reload();
  if (!suspended) renderDashboard(new Set([agentId]));
}
let renderFrame=0,lastLayout='',snapshotViewportDrawn=false;
let renderAll=false;
const renderDirty=new Set();
const groupViews=new Map();
let bannerHost=null,bannerView=null,compactHost=null,compactView=null;
function ensureBanner(){if(bannerView)return;bannerHost=document.createElement('section');bannerHost.id='agent-list';container.after(bannerHost);bannerView=BannerView.create({host:bannerHost,selector:selectorView,csrf:()=>mutationCSRFToken,blocked:id=>agentState.blocked(id),onOpen:(id,trigger,tab='overview')=>{planRenewal?.close();deviceDetails.open(id,tab,trigger);},onCollapse:id=>dashboardUI.collapse(id),onSort:key=>dashboardUI.sortBy(key),onSlot:slot=>dashboardUI.setSlot(slot),onRestoreScroll:()=>dashboardUI.suppressScroll(120),onIgnore:ignoreSystemCheck,onNavigateNetwork:id=>dashboardUI.openNetwork(id),onAcknowledgeSecurityBaseline:acknowledgeSecurityBaseline,onOpenSecurityBaseline:openSecurityBaselineDetail,onOpenHardware:(id,trigger)=>{planRenewal?.close();deviceDetails.open(id,'hardware',trigger);},onOpenSystem:(id,trigger)=>{planRenewal?.close();deviceDetails.open(id,'system',trigger);}});}
function ensureCompact(){if(compactView)return;compactHost=document.createElement('section');compactHost.id='agent-compact';container.after(compactHost);compactView=CompactView.create({host:compactHost,onOpen:(id,trigger)=>{planRenewal?.close();deviceDetails.open(id,'overview',trigger);},onCollapse:id=>dashboardUI.collapse(id),onRestoreScroll:()=>dashboardUI.suppressScroll(120)});}
function render(ids){if(!ids)renderAll=true;else for(const id of ids)renderDirty.add(id);if(renderFrame)return;renderFrame=requestAnimationFrame(()=>{renderFrame=0;const dirty=renderAll?null:new Set(renderDirty);renderAll=false;renderDirty.clear();renderDashboard(dirty);});}
function renderDashboard(dirty=null) {
  const deadline=performance.now()+8,deferred=new Set();let updated=0;
  const now=dashboardTime();
  if(document.documentElement.dataset.layout==='tablet')tabletUI ||= createTabletUI();
  const catalog=dashboardData.catalog(), tablet=tabletUI?.active();
  if(!tablet)tabletUI?.update(agents,catalog,serverBuild);
  const phoneView=mobileUI?.update(agents,catalog,serverBuild);
  const touchView=tablet?tabletUI.update(agents,catalog,serverBuild):phoneView;
  const legacyModel=dashboardUI.update(agents,catalog,serverBuild,overviewReady,touchView);
  const model=touchView?.devices||legacyModel;
  const prefs=touchView?.prefs||{...dashboardUI.preferences.value,viewMode:dashboardUI.effectiveView()};
  const devices=dashboardUI.page()==='devices';
  const cards=devices&&prefs.viewMode==='cards',compact=!touchView&&devices&&prefs.viewMode==='compact',list=!touchView&&devices&&prefs.viewMode==='list'&&Boolean(globalThis.PanelAssets ? PanelAssets.ready('list') : globalThis.BannerView);
  container.hidden=!cards;
  // A restored page can paint the visible rows in one frame, then use the
  // usual render budget for cards below the viewport.
  let firstViewport=0;
  if(cards&&dashboardSnapshot?.stale()&&!snapshotViewportDrawn){
    const rootFont=parseFloat(getComputedStyle(document.documentElement).fontSize)||16;
    const columns=Math.max(1,Math.floor((container.clientWidth+14)/(22*rootFont+14)));
    firstViewport=columns*Math.max(1,Math.ceil(innerHeight/532));
    snapshotViewportDrawn=true;
  }
  if(list) ensureBanner();
  if(bannerHost) bannerHost.hidden=!list;
  if(compact) ensureCompact();
  if(compactHost) compactHost.hidden=!compact;
  if(!compact) globalThis.CompactView?.hideAlertTooltip?.();
  overview.update(agents,overviewReady,{summary:model.summary,catalog,server:serverBuild});
  upgradeAll?.syncOverview(model.summary.upgrade);
  updateSystemUpdateNavVisibility();
  const allIds=[...agents.keys()],mounted=new Set();
  if(cards)for(const group of model.sections)if(!prefs.collapsed.includes(group.id))for(const a of group.items)mounted.add(a.agent_id);
  for(const [id,view]of agentCards)if(!mounted.has(id)){view.card.remove();agentCards.delete(id);dormantCards.set(id,view);}
  for(const [id,view] of dormantCards)if(!agents.has(id)){view.destroy?.();globalThis.DeviceScores?.unobserve(view.card);dormantCards.delete(id);renderedCardKeys.delete(id);}
  fleetData.sync(agents);networkQuality.sync(allIds,mounted,agents);latencyCharts.sync(allIds);trafficCharts.sync(allIds);
  for(const id of allIds)if(!mounted.has(id)){latencyCharts.setVisible(id,false);trafficCharts.setVisible(id,false);}
  cardObservations.sync(allIds);selectorView.sync(allIds);cardFaces.sync(allIds);
  for(const [id,view]of detailViews)if(!agents.has(id)){view.management.remove();view.overview.remove();detailViews.delete(id);}
  selectorView.refreshActive();
  empty.classList.toggle('hidden',model.list.length>0);empty.textContent=agents.size?'没有符合筛选的设备':'还没有设备';
  if(!devices||touchView&&prefs.viewMode!=='cards')empty.classList.add('hidden');
  if(list)for(const id of bannerView.render(model,prefs,{dirty,server:serverBuild,catalog,youtubeRegions:youtubeRegions(),deadline,now}))deferred.add(id);
  if(compact)for(const id of compactView.render(model,prefs,{dirty,server:serverBuild,catalog,youtubeRegions:youtubeRegions(),deadline,now}))deferred.add(id);
  const liveGroups=new Set(model.sections.map(g=>g.id)),layout=JSON.stringify([dashboardUI.page(),prefs.viewMode,model.segmented,model.sections.map(g=>[g.id,prefs.collapsed.includes(g.id),g.items.map(a=>a.agent_id)])]);
  const cardsReordering=cards&&layout!==lastLayout;
  const activeCardEl=cardsReordering?document.activeElement:null;
  const savedCardScrollX=cardsReordering?(globalThis.scrollX||0):0,savedCardScrollY=cardsReordering?(globalThis.scrollY||0):0;
  for(const [id,view]of groupViews)if(!liveGroups.has(id)){view.node.remove();groupViews.delete(id);}
  let groupPosition=container.firstElementChild;
  if(cards)for(const group of model.sections){
    let gv=groupViews.get(group.id);
    if(!gv){const node=document.createElement('section'),header=document.createElement('button'),body=document.createElement('div');node.className='dashboard-group';header.type='button';header.className='dashboard-group-header';header.addEventListener('click',()=>dashboardUI.collapse(group.id));body.className='dashboard-card-grid';node.append(header,body);gv={node,header,body};groupViews.set(group.id,gv);}
    const collapsed=prefs.collapsed.includes(group.id),counts={online:0,offline:0,paused:0,unknown:0};for(const a of group.items)counts[DashboardModel.lifecycle(a)]++;
    const status=counts.online===group.items.length?'全部在线':Object.entries(counts).filter(([,n])=>n).map(([key,n])=>(DashboardModel.STATUS[key]||'状态未知')+' '+n).join(' · ');
    const title=`${collapsed?'▸':'▾'}  ${group.name} · ${group.items.length} 台`,headerKey=title+status;if(gv.header.dataset.key!==headerKey){gv.header.dataset.key=headerKey;let name=gv.header.querySelector('span'),note=gv.header.querySelector('small');if(!name){name=document.createElement('span');note=document.createElement('small');gv.header.append(name,note);}setCardText(name,title);setCardText(note,status);note.className=counts.online===group.items.length?'all-online':'';}gv.header.setAttribute('aria-expanded',String(!collapsed));gv.header.hidden=!model.segmented;gv.body.hidden=collapsed;
    if(layout!==lastLayout){if(gv.node!==groupPosition){if(gv.node.parentNode===container&&container.moveBefore)container.moveBefore(gv.node,groupPosition);else container.insertBefore(gv.node,groupPosition);}groupPosition=gv.node.nextElementSibling;}
    if(collapsed)continue;
    let position=gv.body.firstElementChild,stackOrder=group.items.length;
    for(const agent of group.items){let view=agentCards.get(agent.agent_id);const remount=!view;
      const order=stackOrder--;
      if(!view&&dormantCards.has(agent.agent_id)){view=dormantCards.get(agent.agent_id);dormantCards.delete(agent.agent_id);agentCards.set(agent.agent_id,view);}
      if(remount||dirty===null||dirty.has(agent.agent_id)){
       if(firstViewport?updated>=firstViewport:updated&&performance.now()>=deadline){deferred.add(agent.agent_id);if(!view)continue;}
       else{const key=cardRenderKey(agent);updated++;
       if(!view){view=createAgentCard(agent);agentCards.set(agent.agent_id,view);}else if(renderedCardKeys.get(agent.agent_id)!==key)view.update(agent);
       renderedCardKeys.set(agent.agent_id,key);
       }
      }
      if(view.card.dataset.tablet!==String(Boolean(tablet))){
        view.card.dataset.tablet=String(Boolean(tablet));view.paintTabletReason(agent);
      }
      if(layout!==lastLayout){
        view.card.style.setProperty('--score-stack-order',order);
        if(view.card!==position){if(view.card.parentNode===gv.body&&gv.body.moveBefore)gv.body.moveBefore(view.card,position);else gv.body.insertBefore(view.card,position);}
      }
      position=view.card.nextElementSibling;
    }
  }
  if(cardsReordering){
    if(activeCardEl&&activeCardEl!==document.body&&activeCardEl.isConnected&&document.activeElement!==activeCardEl)activeCardEl.focus({preventScroll:true});
    if((globalThis.scrollX||0)!==savedCardScrollX||(globalThis.scrollY||0)!==savedCardScrollY){dashboardUI.suppressScroll(120);globalThis.scrollTo?.(savedCardScrollX,savedCardScrollY);}
  }
  if(!deferred.size)lastLayout=layout;else render(deferred);
  const open=deviceDetails.snapshot();if(open.open&&agents.has(open.id)){detailViews.get(open.id)?.update(agents.get(open.id));deviceDetails.update(agents.get(open.id));}
  if(reattachController){for(const a of agents.values()){if(reattachController.isOpenFor(a.agent_id))reattachController.checkReattached(a);}}
  deviceDetails.sync();planEditor?.sync();planRenewal?.sync();
  globalThis.DeviceScores?.hideInactivePopup();
  for(const id of new Set([...trafficResetRequests.keys(),...trafficResetFeedback.keys(),...trafficResetControllers.keys()]))if(!agents.has(id)){trafficResetControllers.get(id)?.abort();trafficResetControllers.delete(id);trafficResetRequests.delete(id);trafficResetFeedback.delete(id);}
}

function cardLifecycle(agent) {return agent.revoked?'revoked':agent.disabled_at?'paused':agent.online===true?'online':agent.online===false&&(agent.state||agent.last_seen)?'offline':'unknown';}
function cardUptimeLabel(agent) {return cardLifecycle(agent)==='offline'?'上次运行':'运行时长';}
function cardRuntimeTitle(agent, oldMetrics) {
  if (!agent.state) return '等待首次上报';
  return oldMetrics ? `最后上报 ${seen(agent.last_seen)}` : '';
}

// The card shows the number of days (or hours) only; the full text, with the old-data note, is the tooltip.
function cardRuntimeShort(agent, oldMetrics) {
  if (!agent.state) return '等待首次上报';
  const seconds = Number(agent.state.uptime || 0), days = Math.floor(seconds / 86400), hours = Math.floor(seconds % 86400 / 3600);
  const label = cardLifecycle(agent) === 'offline' ? '上次运行' : '运行';
  return `${label} ${days ? days + ' 天' : hours + ' 小时'}${oldMetrics ? ' · 旧' : ''}`;
}

function resourceFactsFor(agent) {
  const s=agent?.state||{},old=!agent?.online||agent?.disabled_at||s.stale,prefix=old?'旧数据 · ':'';
  const observed=agent?cardObservations.observe(agent,dashboardTime()):{cpu:'unknown',io:'unknown',stale:true},stale=old||observed.stale;
  const notes=[CardMetrics.annotation('cpu',s.cpu_percent,observed.cpu,stale),CardMetrics.annotation('memory',s.ram_percent,CardMetrics.tone(s.ram_percent),stale),CardMetrics.annotation('disk',s.disk_percent,CardMetrics.tone(s.disk_percent),stale,observed.io)];
  const suffix=i=>[notes[i].capacity,notes[i].io].filter(Boolean).map(text=>' · '+text).join('');
  return [['CPU',`${prefix}${CardMetrics.pct(s.cpu_percent)} · ${s.cpu_cores||'未知'} 核 · steal ${CardMetrics.pct(s.cpu_steal_percent)}${suffix(0)}`],
    ['RAM',`${prefix}${CardMetrics.size(s.ram_used,false,true)} / ${CardMetrics.size(s.ram_total,false,true)} · Swap ${CardMetrics.size(s.swap_used,false,true)} / ${CardMetrics.size(s.swap_total,false,true)}${suffix(1)}`],
    ['DISK',`${prefix}${CardMetrics.size(s.disk_used,false,true)} / ${CardMetrics.size(s.disk_total,false,true)} · 最忙 I/O ${CardMetrics.pct(s.disk_busy_percent)} · 读 ${CardMetrics.size(s.disk_read_rate,true,true)} · 写 ${CardMetrics.size(s.disk_write_rate,true,true)}${suffix(2)}`]];
}

// Match v1.1.0: render only usable, fresh IP families while online and active.
// Hidden families leave no focusable nodes; visible hints contain only masked IPs.
function createPublicEgress(agentID) {
  const egress=document.createElement('div');
  egress.className='public-egress';
  egress.setAttribute('aria-label','Agent 公网出站');
  const items=['ipv4','ipv6'].map((family,index)=>{
    const item=document.createElement('button');item.type='button';item.className='public-egress-item';item.dataset.family=family;
    item.textContent=index?'V6':'V4';


    item.addEventListener('click',event=>event.stopPropagation());
    item.addEventListener('keydown',event=>{event.stopPropagation();if(event.key==='Escape'){item.blur();item.classList.add('tip-dismissed');}});
    item.addEventListener('blur',()=>item.classList.remove('tip-dismissed'));
    item.addEventListener('mouseleave',()=>item.classList.remove('tip-dismissed'));
    item.addEventListener('focus',()=>item.classList.remove('tip-dismissed'));
    item.addEventListener('mouseenter',()=>item.classList.remove('tip-dismissed'));
    return {family,item};
  });
  let shownKey=null;
  function update(agent) {
    const p=agent.detail_public_egress??agent.state?.public_egress;
    const lifecycle=Boolean(!agent.online||agent.disabled_at||agent.revoked||agent.state?.stale);
    const shown=[],families=[];
    for(const {family,item} of items) {
      const raw=p?.[family],masked=agent.masked_egress?.[family];
      const observation=(raw?.checked_at||0)>=(masked?.checked_at||0)&&raw?.checked_at?raw:masked;
      const status=observation?.status||'unknown';
      const stale=Boolean(lifecycle||observation?.stale||!observation?.checked_at||!observation?.valid_until||dashboardTime()>=observation.valid_until);
      const available=status==='available'&&typeof observation?.ip==='string'&&observation.ip.length>0;
      if(!available||stale)continue;
      const mask=observation===masked?masked.ip:PublicEgressCheck.maskIP(observation.ip);
      const full=`${family==='ipv4'?'IPv4':'IPv6'}：${mask}`;
      item.setAttribute('aria-label',full);item.title=full;
      item.dataset.status=status;item.dataset.stale=String(stale);
      shown.push(item);families.push(family);
    }
    const key=families.join();
    if(key!==shownKey){shownKey=key;egress.replaceChildren(...shown);}
  }
  return {element:egress,update};
}

function planActionBlocked(agent) {
  return Boolean(!mutationCSRFToken || agent.revoked || agentState.busy(agent.agent_id, 'plan') || agentState.blocked(agent.agent_id) || planRenewal?.unconfirmed(agent.agent_id));
}

const detailUpgradeTargets=new Map(),detailUpgradeReads=new Map();
async function loadDetailUpgradeTargets(id){
 if(detailUpgradeReads.has(id))return detailUpgradeReads.get(id);
 const task=(async()=>{try{const catalog=await readJSON(`/api/v1/web/agents/${encodeURIComponent(id)}/upgrade-targets`);if(agents.has(id)){detailUpgradeTargets.set(id,catalog.targets?.find(t=>t.supported)||catalog.targets?.[0]||null);render();}}catch{detailUpgradeTargets.set(id,null);}finally{detailUpgradeReads.delete(id);}})();detailUpgradeReads.set(id,task);return task;
}
async function saveDetailCountry(agent,code){
 const id=agent.agent_id;if(planActionBlocked(agent)||planDialog.open||planRenewal?.unconfirmed(id))return;
 const mutation=agentState.beginMutation(id,['plan','country']);if(!mutation)return;
 try{const plan=await savePlanPayload(id,Management.planPayload(agents.get(id)?.plan,{country_code_override:code}));planRenewal?.invalidate(id);
  let country={};if(!plan?.country_code_override){try{const data=await readJSON('/api/v1/web/dashboard?ids='+encodeURIComponent(id)),row=data.items.find(a=>a.agent_id===id);if(row)country={country_code:row.country_code,country_source:row.country_source};}catch{/* Reconciliation retains responsibility if the canonical read is unavailable. */}}
  agentActionErrors.delete(`${id}/country`);
  finishPlanResource(mutation,plan===null?{plan,renewal:null,...country}:{plan,...country});}
 catch(error){agentActionErrors.set(`${id}/country`,error.message||'地区保存失败');}
 finally{finishPlanResource(mutation);reconciliation.notify(id);render();}
}

function canSaveYouTubeRegion(agent) {
  return Boolean(agent.youtube_check_enabled!==false && canEditAgentControl(agent,'google'));
}

function canEditAgentControl(agent,group){
  return Boolean(agent&&mutationCSRFToken&&!agent.revoked&&!agentState.blocked(agent.agent_id)&&!agentState.busy(agent.agent_id,group));
}

async function saveSystemSettings(agent,settings){
  if(!canEditAgentControl(agent,'system_settings'))return '当前无法保存';
  const id=agent.agent_id,token=agentState.beginMutation(id,['system_settings']);
  try{
    const saved=await Management.write(`/api/v1/web/agents/${encodeURIComponent(id)}/system-checks`,{
      method:'PUT',csrf:mutationCSRFToken,payload:settings,unauthorized:()=>location.assign('/login')});
    finishResource(token,{system_check_settings:saved});
    return '';
  }catch(error){
    finishResource(token);
    return error?.serverMessage||'保存失败，请检查目录路径或服务名后重试';
  }
}

async function requestAgentBenchmark(id) {
  let csrf = mutationCSRFToken;
  if (!csrf) {
    try {
      const session = await readJSON('/api/v1/web/session');
      csrf = session.csrf_token || '';
      mutationCSRFToken = csrf;
    } catch { /* fall through */ }
  }
  if (!csrf) return {ok: false, status: 403, message: '会话已失效，请刷新页面'};
  const response = await fetch(`/api/v1/web/agents/${encodeURIComponent(id)}/benchmark`, {
    method: 'POST',
    cache: 'no-store',
    headers: {'Content-Type': 'application/json', 'X-CSRF-Token': csrf},
    body: '{}',
  });
  if (response.status === 401) {
    location.assign('/login');
    return {ok: false, status: 401};
  }
  const body = await response.json().catch(() => ({}));
  if (response.status === 202 || response.ok) {
    reconciliation.notify(id);
    return {ok: true, status: response.status, next_manual_at: body.next_manual_at || 0};
  }
  return {
    ok: false,
    status: response.status,
    next_manual_at: body.next_manual_at || 0,
    message: body.error?.message || '请求失败，请稍后重试',
  };
}

function openSingleSystemUpdate(agent, trigger) {
  if(dashboardSnapshot?.stale())return dashboardSnapshot.guard(()=>{const live=agents.get(agent.agent_id);if(live)return openSingleSystemUpdate(live,trigger);});
  if (!agent || !globalThis.BatchOperations) return;
  BatchOperations.openSystemUpdateConfirm({
    document,
    agent,
    csrf: () => mutationCSRFToken,
    unauthorized: () => location.assign('/login'),
    serverNow: () => dashboardData.serverNow(),
    trigger,
    onCooldown(id, nextAllowedAt) {
      globalThis.SystemChecks?.recordSystemUpdateCooldown?.(id, nextAllowedAt);
      const current = agents.get(id);
      if (current?.system_update) {
        const next = {...current, system_update: {...current.system_update, next_allowed_at: nextAllowedAt}};
        agents.set(id, next);
        deviceDetails.update(next);
      }
    },
    onStarted(id) {
      reconciliation.notify(id);
      hydrateActiveDetail(id);
    },
  });
}

async function setDetailCheck(agent,check,enabled){
  const id=agent.agent_id;
  const group=check==='country'?'country':check==='benchmark'?'management':check==='system-update'?'system_update':'google';
  if(!canEditAgentControl(agent,group))return '';
  const groups=check==='benchmark'?['management','hardware']:[group];
  const token=agentState.beginMutation(id,groups);
  if(!token)return '';
  try{
    const saved=await Management.write(`/api/v1/web/agents/${encodeURIComponent(id)}/checks/${check}`,{
      method:'PUT',csrf:mutationCSRFToken,payload:{enabled},unauthorized:()=>location.assign('/login')});
    const current=agents.get(id);
    let patch={};
    if(check==='country'){
      patch={country_lookup_enabled:saved.enabled};
      if(!saved.enabled)patch.country_code_lookup_operation=null;
    }else if(check==='youtube'){
      patch={youtube_check_enabled:saved.enabled};
      if(!saved.enabled)patch.google_status={...current?.google_status,pending:false};
    }else if(check==='benchmark'){
      patch={management:{...current?.management,benchmark_enabled:saved.enabled}};
      if(current?.hardware?.benchmark){
        const prevBench=current.hardware.benchmark;
        const nextState=saved.enabled?(prevBench.latest?'ok':'pending'):'disabled';
        patch.hardware={...current.hardware,benchmark:{...prevBench,enabled:saved.enabled,state:nextState}};
      }
    }else if(check==='system-update'){
      patch={system_update:{...current?.system_update,allowed:saved.enabled}};
    }
    finishResource(token,patch);
    if(check==='benchmark'||check==='system-update')hydrateActiveDetail(id);
    return '';
  }catch(error){
    finishResource(token);
    return error?.serverMessage||'开关保存失败，请重试';
  }
}

const diskAckError=agent=>{
  const error=agentActionErrors.get(`${agent.agent_id}/disk-ack`);
  if(!error)return '';
  const faultAt=DashboardModel.diskAlertState(agent).last?.started_at||agent.state?.host_health?.last_fault_at||0;
  return error.faultAt===faultAt?error.message||'':'';
};
async function acknowledgeDiskFault(agent){
  const id=agent?.agent_id;
  if(!id||!canEditAgentControl(agent,'disk'))return {ok:false,message:'当前无法操作'};
  const alertState=DashboardModel.diskAlertState(agent);
  if(!alertState.last&&DashboardModel.diskTone(agent)!=='warn')return {ok:true};
  const token=agentState.beginMutation(id,['disk']);
  if(!token)return {ok:false,message:'正在处理中'};
  const key=`${id}/disk-ack`;
  agentActionErrors.delete(key);
  render(new Set([id]));
  try{
    const saved=await Management.write(`/api/v1/web/agents/${encodeURIComponent(id)}/disk-fault-acknowledgement`,{
      method:'PUT',csrf:mutationCSRFToken,payload:{},unauthorized:()=>location.assign('/login')});
    const nextAlert=agent.disk_alert?{...agent.disk_alert,last:null,needs_attention:(agent.disk_alert.active?.length||0)>0}:undefined;
    finishResource(token,nextAlert?{...saved,disk_alert:nextAlert}:saved);
    dashboardData.notify(id);
    if(deviceDetails.snapshot().open&&deviceDetails.snapshot().id===id)hydrateActiveDetail(id);
    return {ok:true};
  }catch(error){
    const message=error.status===409?'磁盘状态已更新':(error?.serverMessage||'保存失败，请重试');
    agentActionErrors.set(key,{faultAt:alertState.last?.started_at||0,message});
    finishResource(token);
    return {ok:false,message};
  }
}

async function saveYouTubeRegion(agent, code) {
  const id = agent.agent_id;
  const currentRegion = () => agents.get(id)?.google_status?.manual_region || '';
  if (!canSaveYouTubeRegion(agent)) return currentRegion();
  const mutation = agentState.beginMutation(id, ['google']);
  if (!mutation) return currentRegion();
  agentActionErrors.delete(`${id}/youtube-region`);
  render(new Set([id]));
  try {
    const saved = await Management.write(`/api/v1/web/agents/${encodeURIComponent(id)}/youtube-region`, {
      method: code ? 'PUT' : 'DELETE',
      payload: code ? {region: code} : undefined,
      csrf: mutationCSRFToken,
      unauthorized: () => location.assign('/login'),
    });
    agentState.finishMutation(mutation, {google_status: {...agents.get(id)?.google_status, manual_region: saved.region}});
  } catch (error) {
    agentActionErrors.set(`${id}/youtube-region`, error?.serverMessage || 'YouTube 地区保存失败');
  } finally {
    agentState.finishMutation(mutation);
    reconciliation.notify(id);
    render(new Set([id]));
  }
  return currentRegion();
}

function createAgentCard(initialAgent) {
    let agent = initialAgent;
    const state = agent.state || {};
    const hasState = Boolean(agent.state);
    const metricsStale = Boolean(!agent.online || agent.disabled_at || state.stale);
    const observed = cardObservations.observe(agent,dashboardTime());
    const oldMetrics = metricsStale || observed.stale;
    const lifecycleLabels = {online:'在线',offline:'离线',paused:'暂停',revoked:'已撤销',unknown:'状态未知'};
    const card = document.createElement('article');
    card.className = 'card agent-card c7';
    card.dataset.agentId = agent.agent_id;
    const head = document.createElement('div');
    head.className = 'card-head c7-head';
    const identity = document.createElement('div');
    identity.className = 'c7-id';
    const sub = document.createElement('div');
    sub.className = 'name c7-sub';
    const status = document.createElement('span');
    const stateName = cardLifecycle(agent);
    card.setAttribute('aria-label', `Agent ${agent.name || '未命名'}，${lifecycleLabels[stateName]}`);
    status.className = `status ${stateName}`;
    status.dataset.agentState = stateName;
    status.textContent = lifecycleLabels[stateName];
    // Online shows nothing and offline is the dimmed card; the other states are named in front of the system line.
    status.hidden = stateName === 'online' || (stateName === 'offline' && !agent.startup_disk_failure);
    const system = CardMetrics.os(state.os);
    const logo = systemLogo(state.os);
    logo.alt = '';
    logo.setAttribute('aria-hidden', 'true');
    const systemText = document.createElement('span');
    systemText.className = 'c7-system';
    setReadableText(systemText, system.text);
    const systemFailure = document.createElement('span');
    systemFailure.className = 'disk-os-failed';
    systemFailure.textContent = '读取失败';
    const publicEgress = createPublicEgress(agent.agent_id);
    const egress = publicEgress.element, updateEgress = publicEgress.update;
    updateEgress(agent);
    const runtime = document.createElement('small');
    runtime.className = 'card-runtime c7-runtime';
    const updateRuntime = (a, old) => {
      const shortText = cardRuntimeShort(a, old), tip = cardRuntimeTitle(a, old);
      setCardText(runtime, shortText);
      if (tip) runtime.title = tip; else runtime.removeAttribute('title');
      runtime.setAttribute('aria-label', tip && tip !== shortText ? `${shortText}，${tip}` : shortText);
    };
    updateRuntime(agent, oldMetrics);
    const version = document.createElement('small');
    const tabletReason=document.createElement('span');
    tabletReason.className='tablet-description';
    sub.append(status, logo, systemText, systemFailure, egress, runtime, version);
    function paintTabletReason(a){
      if(!tabletUI?.active()){tabletReason.remove();delete sub.dataset.tabletIssue;return;}
      const reason=detailAttentionReasons(a)[0];
      if(!reason){tabletReason.remove();delete sub.dataset.tabletIssue;return;}
      const f=DashboardModel.flags(a,serverBuild,dashboardTime());
      tabletReason.dataset.tone=f.offline||f.disk&&/磁盘|硬盘/.test(reason)||reason==='网络质量告警'?'danger':'warn';
      sub.dataset.tabletIssue='true';setCardText(tabletReason,reason);
      if(!tabletReason.isConnected)sub.prepend(tabletReason);
    }
    paintTabletReason(agent);
    let nameControl = agentNameControl(agent, state);
    const mark = countryMark(agent.country_code, agent.country_source, agent.country_lookup_enabled);
    identity.append(nameControl, sub);
    head.append(mark, identity);
    card.classList.add(`state-${stateName}`);
    card.append(head);
    const statusRow=StatusRow.create({document,variant:'card',onIgnore:ignoreSystemCheck,onNavigateNetwork:id=>dashboardUI.openNetwork(id),onAcknowledgeSecurityBaseline:acknowledgeSecurityBaseline,onOpenSecurityBaseline:openSecurityBaselineDetail,onOpenHardware:(id,trigger)=>{planRenewal?.close();deviceDetails.open(id,'hardware',trigger);},onOpenSystem:(id,trigger)=>{planRenewal?.close();deviceDetails.open(id,'system',trigger);}});
    const tags=statusRow.node;
    let warnings=DashboardModel.flags(agent,serverBuild,dashboardTime());
    const updateTags=()=>{
      statusRow.update(StatusRow.items(agent,{catalog:dashboardData.catalog(),server:serverBuild,warnings,score:DeviceScores.forAgent(agent)}));
      const tone=DashboardModel.diskTone(agent),health=agent.state?.host_health;
      systemFailure.hidden=!health?.os_read_failed;
      return tone==='crit';
    };
    const diskFault=updateTags();card.append(tags);

    // ---- machine ----
    const machine = Card.machineFaces(document);
    machine.update(Card.machineView(agent, observed, oldMetrics, diskFault, warnings.resources));
    const machineModule = Card.createModule({document, key: 'machine', label: '机器', host: document.createElement('section'), a: machine.a, b: machine.b});

    // ---- traffic ----
    const trafficNode = trafficCharts.mount(agent);
    const quotaDisplay = plan => { try { return plan?.quota_value ? PlanUnits.display(plan.quota_value, plan.quota_unit) : null; } catch (_) { return null; } };
    const trafficFaces = Card.trafficFaces(document, {chart: trafficNode, onEditPlan: trigger => openPlanDialog(agent, trigger,'quota')});
    const updateTraffic = () => {
      const old = Boolean(!agent.online || agent.disabled_at || agent.state?.stale || cardObservations.observe(agent,dashboardTime()).stale);
      trafficFaces.update(Card.trafficView(agent, {old, now:dashboardTime(), quotaDisplay: quotaDisplay(agent.plan), quotaWarning: warnings.traffic}), Card.trafficDetail(agent));
      trafficFaces.emptyButton.disabled = trafficFaces.quotaButton.disabled = planActionBlocked(agent);
    };
    const trafficModule = Card.createModule({document, key: 'traffic', label: '流量', host: document.createElement('section'), a: trafficFaces.a, b: trafficFaces.b,
      onFace: face => trafficCharts.setActive(agent.agent_id, face === 'B')});

    // ---- network ----
    const qualityNode = networkQuality.mount(agent);
    const latencyNode = latencyCharts.mount(agent);
    // The card may already hold its configuration (read or restored before this chart existed).
    const heldConfig = networkQuality.configOf(agent.agent_id);
    if (heldConfig) latencyCharts.bindConfig(agent.agent_id, heldConfig);
    const networkModule = Card.createModule({document, key: 'network', label: '网络', host: qualityNode, a: networkQuality.faceNode(agent.agent_id), b: latencyNode,
      onFace: face => { networkQuality.setFace(agent.agent_id, face); latencyCharts.setActive(agent.agent_id, face === 'B'); }});
    function updateWarnings(){
      version.className=warnings.upgrade?'dashboard-version-upgrade':'';
      version.hidden=!warnings.upgrade;
      setCardText(version,warnings.upgrade?(agent.version+' · 待升级'):'');
    }
    updateWarnings();
    updateTraffic();
    card.append(machineModule.node, trafficModule.node, qualityNode);

    // ---- which face each module shows; kept in this browser ----
    const modules = [machineModule, trafficModule, networkModule];
    // History/quality plots have their own data/config timers. Rebuilding their
    // SVG paths for a CPU report or a summary calibration is unnecessary.
    const chartKey=a=>JSON.stringify([a.name,a.online,a.revoked,a.disabled_at,a.removal,a.state?.hostname]);
    let renderedCharts=chartKey(agent);
    const remember = () => cardFaces.write(agent.agent_id, modules.map(m => m.face).join(''));
    const flip = document.createElement('button');
    flip.type = 'button'; flip.className = 'c7-flip dv-all'; flip.dataset.focusKey = 'dv-all';
    flip.innerHTML = '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 8h14l-4-4"></path><path d="M20 16H6l4 4"></path></svg>';
    const describeFlip = () => {
      const faces = modules.map(m => m.face), allA = !faces.includes('B'), allB = !faces.includes('A');
      flip.title = allB ? '全部简要' : '全部详细';
      flip.setAttribute('aria-label', flip.title);
      flip.dataset.preset = allA ? 'A' : allB ? 'B' : 'mixed';
    };
    const initialFaces = cardFaces.read(agent.agent_id);
    modules.forEach((module, index) => module.set(initialFaces[index]));
    describeFlip();
    modules.forEach(module => Card.attachFlip(module.node, {toggle: () => { module.toggle(); remember(); describeFlip(); }}));
    flip.addEventListener('click', () => { const next = Card.flipAll(modules.map(m => m.face)); modules.forEach((module, index) => module.set(next[index])); remember(); describeFlip(); });
    head.append(flip);

    // ---- footer: YouTube and the exit choice, then the money ----
    const googleTools = document.createElement('div');
    googleTools.className = 'google-selector-tools c7-foot1';
    googleTools.append(googleStatusPanel(agent));
    let selectorTrigger = selectorView.trigger(agent);
    if (selectorTrigger) googleTools.append(selectorTrigger);
    card.append(googleTools);
    selectorView.refresh(agent.agent_id);

    const scoreStamp = DeviceScores.stamp(document,'card',trigger=>{
      planRenewal?.close();
      deviceDetails.open(agent.agent_id,'overview',trigger);
    });
    const detailToggle = scoreStamp.button;
    detailToggle.classList.add('detail-toggle','score-detail');
    detailToggle.dataset.focusKey = 'manage';
    const updateScore = () => {
      const score = DeviceScores.forAgent(agent);
      scoreStamp.update(score);
      DeviceScores.setOverflow(card,score);
    };
    updateScore();
    head.append(scoreStamp.slot);

    const deadline = planDeadline(agent);
    const editPlan = document.createElement('button');
    editPlan.className = 'edit-plan c7-money';
    editPlan.type = 'button';
    editPlan.dataset.focusKey = 'plan';
    const price = document.createElement('span');
    price.className = 'footer-price c7-money-main';
    price.textContent = compactPrice(agent.plan);
    const editHint = document.createElement('span');
    editHint.className = 'c7-money-side';
    editHint.textContent = agent.plan ? '编辑套餐 ✎' : '添加套餐 ✎';
    editPlan.title = agent.plan ? '编辑套餐' : '添加套餐';
    editPlan.append(price, editHint);
    editPlan.disabled = planActionBlocked(agent);
    editPlan.addEventListener('click', () => openPlanDialog(agent,editPlan));
    const renewPlan = document.createElement('button');
    renewPlan.type='button';renewPlan.className=`renew-plan c7-money ${deadline.tone}`;renewPlan.dataset.focusKey='renewal';
    renewPlan.setAttribute('aria-haspopup','dialog');
    const due = document.createElement('span');
    due.className = 'c7-money-main';
    due.textContent = deadline.label;
    const renewHint = document.createElement('span');
    renewHint.className = 'c7-money-side';
    renewHint.textContent = '续费';
    renewPlan.append(due, renewHint);
    renewPlan.disabled=!mutationCSRFToken||agent.revoked||agentState.busy(agent.agent_id,'plan')||agentState.blocked(agent.agent_id);
    renewPlan.addEventListener('click',()=>openPlanRenewal(agent,renewPlan));
    renewPlan.title='续费';renewPlan.setAttribute('aria-label','续费');
    const actions = document.createElement('div');
    actions.className = 'card-actions c7-foot2';
    actions.append(editPlan, renewPlan);
    card.append(actions);
    const offline = document.createElement('div');
    offline.className = 'c7-offline';
    const offlinePill = document.createElement('span'); offlinePill.className = 'c7-offline-pill'; offlinePill.textContent = '离线';
    const offlineNote = document.createElement('span'); offlineNote.className = 'c7-offline-note';
    offline.append(offlinePill, offlineNote);
    const showOffline = () => { offline.hidden = cardLifecycle(agent) !== 'offline' || agent.startup_disk_failure; setCardText(offlineNote, '最后在线 ' + Card.agoText(agent.last_seen,dashboardTime())); };
    showOffline();
    card.append(offline);

    return {card, modules, paintTabletReason, destroy(){statusRow.destroy();}, setFaces(value){const faces=Card.parseFaces(value);modules.forEach((module,index)=>module.set(faces[index]));remember();describeFlip();}, update(next) {
      agent = next;
      paintTabletReason(agent);
      updateScore();
      const state = agent.state || {}, hasState = Boolean(agent.state);
      const metricsStale = Boolean(!agent.online || agent.disabled_at || state.stale);
      const observed = cardObservations.observe(agent,dashboardTime()), oldMetrics = metricsStale || observed.stale;
      const stateName = cardLifecycle(agent);
      card.className = `card agent-card c7 state-${stateName}`;
      warnings=DashboardModel.flags(agent,serverBuild,dashboardTime());
      const diskFault=updateTags();
      card.setAttribute('aria-label', `Agent ${agent.name || '未命名'}，${lifecycleLabels[stateName]}`);
      status.className = `status ${stateName}`; status.dataset.agentState = stateName;
      setCardText(status, lifecycleLabels[stateName]);
      status.hidden = stateName === 'online' || (stateName === 'offline' && !agent.startup_disk_failure);
      const system = CardMetrics.os(state.os);
      if (logo.getAttribute('src') !== `/vendor/card-icons/${system.icon}.svg`) logo.src = `/vendor/card-icons/${system.icon}.svg`;
      setReadableText(systemText, system.text);
      updateEgress(agent);
      updateDisplay(mark, countryMark(agent.country_code, agent.country_source, agent.country_lookup_enabled));
      const editing = editingAgentNames.has(agent.agent_id);
      if (editing !== nameControl.classList.contains('agent-name-editor')) {
        const nextName = agentNameControl(agent, state); nameControl.replaceWith(nextName); nameControl = nextName;
      }
      if (editing) {
        const input = nameControl.querySelector('input');
        input.setCustomValidity(agentNameErrors.get(agent.agent_id) || '');
        nameControl.querySelector('button').disabled = agentState.busy(agent.agent_id, 'name') || agentState.blocked(agent.agent_id);
      } else {
        setCardNameText(nameControl.querySelector('h2'), agent.name || state.hostname || '未命名 VPS');
        setCardText(nameControl.querySelector('.name-tooltip'), agent.name || state.hostname || '未命名 VPS');
        nameControl.querySelector('button').disabled = !mutationCSRFToken || agent.revoked || agentState.blocked(agent.agent_id);
      }
      updateRuntime(agent, oldMetrics);
      machine.update(Card.machineView(agent, observed, oldMetrics, diskFault, warnings.resources));
      updateWarnings();
      updateTraffic();
      const charts=chartKey(agent);if(charts!==renderedCharts){renderedCharts=charts;trafficCharts.mount(agent);latencyCharts.mount(agent);networkQuality.mount(agent);}
      updateDisplay(googleTools.querySelector('.google-checks'), googleStatusPanel(agent));
      const nextTrigger = selectorView.trigger(agent);
      if (nextTrigger !== selectorTrigger) { selectorTrigger?.remove(); if (nextTrigger) googleTools.append(nextTrigger); selectorTrigger = nextTrigger; }
      selectorView.refresh(agent.agent_id);
      const deadline = planDeadline(agent); renewPlan.className = `renew-plan c7-money ${deadline.tone}`; setCardText(due, deadline.label);
      setCardText(price, compactPrice(agent.plan));
      setCardText(editHint, agent.plan ? '编辑套餐 ✎' : '添加套餐 ✎'); editPlan.title = agent.plan ? '编辑套餐' : '添加套餐';
      editPlan.disabled = planActionBlocked(agent);
      renewPlan.disabled=!mutationCSRFToken||agent.revoked||agentState.busy(agent.agent_id,'plan')||agentState.blocked(agent.agent_id);
      showOffline();
    }};
}

const detailViews=new Map();
function detailsFor(id){
 if(!agents.has(id))return null;
 if(!detailViews.has(id))detailViews.set(id,createAgentDetails(agents.get(id)));
 const view=detailViews.get(id);view.update(agents.get(id));return view;
}
function createAgentDetails(initial){
 let agent=initial;
    const remove = document.createElement('button');
    remove.className = 'remove-agent';
    remove.dataset.agentId = agent.agent_id;
    remove.type = 'button';
    remove.textContent = '撤销…';
    remove.dataset.focusKey = 'remove';
    remove.disabled = !mutationCSRFToken || agentState.blocked(agent.agent_id);
    remove.addEventListener('click', () => openRemoveAgentDialog(agent));
    const stateAction = document.createElement('button');
    stateAction.className = 'agent-state-action';
    stateAction.dataset.agentId = agent.agent_id;
    stateAction.dataset.agentAction = agent.disabled_at ? 'enable' : 'disable';
    stateAction.type = 'button';
    stateAction.textContent = agent.disabled_at ? '恢复监控' : '暂停…';
    stateAction.dataset.focusKey = 'state';
    stateAction.disabled = !mutationCSRFToken || agent.revoked || agentState.busy(agent.agent_id, 'lifecycle') || agentState.blocked(agent.agent_id);
    stateAction.addEventListener('click', () => setAgentDisabled(agent, !agent.disabled_at, stateAction));
    const upgrade = document.createElement('button');
    upgrade.className = 'upgrade-agent';
    upgrade.type = 'button';
    upgrade.textContent = '升级…';
    upgrade.dataset.focusKey = 'upgrade';
    const newer = AgentState.compareStableVersions(agent.version, serverBuild.version) === -1;
    upgrade.disabled = Boolean(agent.server_local) || !mutationCSRFToken || !agent.online || Boolean(agent.disabled_at) || !agent.upgrade_capable || !serverBuild.upgrade_eligible || (!newer && !agent.upgrade_v2) || Boolean(agent.upgrade && !['succeeded', 'failed', 'rolled_back'].includes(agent.upgrade.status)) || agentState.busy(agent.agent_id, 'upgrade') || agentState.blocked(agent.agent_id);
    setUpgradeButtonTitle(upgrade, agent);
    upgrade.addEventListener('click', () => openUpgradeAgentDialog(agent));
    const detailPanel = document.createElement('section');
    detailPanel.className = 'card-detail-panel';
    detailPanel.hidden = true;
    const historyLink = document.createElement('a');
    historyLink.href = `/history.html?id=${encodeURIComponent(agent.agent_id)}`;
    historyLink.textContent = '旧版历史页面';
    historyLink.dataset.focusKey = 'history';
    const recheck = document.createElement('button');
    recheck.type = 'button';
    recheck.textContent = agent.google_status?.pending ? '检测中…' : '重新检测';
    recheck.dataset.focusKey = 'recheck';
    recheck.disabled = !mutationCSRFToken || !agent.online || Boolean(agent.disabled_at) || agent.revoked || !agent.google_status?.supported || agent.google_status?.pending || agentState.busy(agent.agent_id, 'google') || agentState.blocked(agent.agent_id);
    const checkFeedback = document.createElement('span');
    checkFeedback.setAttribute('aria-live', 'polite');
    checkFeedback.textContent = agentActionErrors.get(`${agent.agent_id}/google`) || '';
    recheck.addEventListener('click', () => rerunGoogleStatus(agent, recheck, checkFeedback));
    const management = document.createElement('div');
    management.className = 'agent-actions';
    if (!agent.revoked) management.append(upgrade, stateAction);
    management.append(remove);
    const resetTraffic = document.createElement('button');
    resetTraffic.type = 'button'; resetTraffic.dataset.focusKey = 'traffic-reset';
    resetTraffic.textContent = trafficResetRequests.has(agent.agent_id) ? '核实前次请求' : '重新开始…';
    resetTraffic.disabled = !canResetTraffic(agent);
    resetTraffic.addEventListener('click', () => resetAccumulatedTraffic(agent.agent_id));
    const resetFeedback = document.createElement('span');resetFeedback.setAttribute('aria-live','polite');
    resetFeedback.textContent = trafficResetFeedback.get(agent.agent_id) || '';
    const countryControls = countryCodeLookupControls(agent);
    // Public IP detection lives in the same panel as the other device management actions.
    const egressPanel = PublicEgressCheck.createPanel({
      agentId: agent.agent_id, csrf: () => mutationCSRFToken, idPrefix: 'detail-egress',
      begin: () => agentState.beginMutation(agent.agent_id, ['egress']),
      finish: (token, patch) => finishResource(token, patch),
    });
    egressPanel.update(agent);


    const splitEgress=egressPanel.split();
    const summary=DetailSummary.create({actions:{upgrade,pause:stateAction,remove,reset:resetTraffic,resetFeedback,google:recheck,googleFeedback:checkFeedback,history:historyLink},egress:splitEgress,country:countryControls,
      deleteAgent:a=>openRemoveAgentDialog(a,true),canDeleteAgent:a=>Boolean(mutationCSRFToken&&!agentState.blocked(a.agent_id)),deleteOnlineMessage:deleteAgentOnlineMessage,
      reattachAgent:(a,trigger)=>reattachController?.open(a,trigger),canReattachAgent:a=>Boolean(mutationCSRFToken&&a&&!a.revoked&&!agentState.blocked(a.agent_id)),
      youtubeRegions,saveYouTubeRegion,canSaveYouTubeRegion,youtubeError:a=>agentActionErrors.get(`${a.agent_id}/youtube-region`)||'',serverNow:dashboardData.serverNow,
      setDetailCheck,canEditAgentControl,acknowledgeDiskFault,diskAckError,
      edit:(a,n,mode)=>openPlanDialog(a,n,mode),renew:(a,n)=>openPlanRenewal(a,n),saveCountry:saveDetailCountry,canWrite:a=>!planActionBlocked(a),organization:(a,n)=>organizationDialogs.openAssignment(a.agent_id,n),organizationText:a=>{const c=dashboardData.catalog();return [c.groups.find(g=>g.id===a.group_id)?.name||'未分组',...(a.tag_ids||[]).map(id=>c.tags.find(t=>t.id===id)?.name).filter(Boolean)].join(' · ');}});
    const systemSettings=SystemChecks.settingsEditor(document,saveSystemSettings,a=>canEditAgentControl(a,'system_settings'));
    let scoreModel=DeviceScores.forAgent(agent);
    let scoreSection=DeviceScores.details(document,scoreModel);
    summary.overview.prepend(scoreSection);
    summary.systemSlot.append(systemSettings.node);
    systemSettings.update(agent);
    detailPanel.replaceChildren(summary.management);summary.update(agent,detailUpgradeTargets.get(agent.agent_id),serverBuild);

 return {management:detailPanel,overview:summary.overview,egressPanel,update(next){
  agent=next;egressPanel.update(agent);systemSettings.update(agent);
      const nextScore=DeviceScores.forAgent(agent);
      if(nextScore!==scoreModel){
        scoreModel=nextScore;
        const section=DeviceScores.details(document,scoreModel);
        scoreSection.replaceWith(section);
        scoreSection=section;
      }
      const newer = AgentState.compareStableVersions(agent.version, serverBuild.version) === -1;
      remove.disabled = !mutationCSRFToken || agentState.blocked(agent.agent_id);
      stateAction.dataset.agentAction = agent.disabled_at ? 'enable' : 'disable';
      setCardText(stateAction, agent.disabled_at ? '恢复监控' : '暂停…');
      stateAction.disabled = !mutationCSRFToken || agent.revoked || agentState.busy(agent.agent_id, 'lifecycle') || agentState.blocked(agent.agent_id);
      upgrade.disabled = Boolean(agent.server_local) || !mutationCSRFToken || !agent.online || Boolean(agent.disabled_at) || !agent.upgrade_capable || !serverBuild.upgrade_eligible || (!newer && !agent.upgrade_v2) || Boolean(agent.upgrade && !['succeeded', 'failed', 'rolled_back'].includes(agent.upgrade.status)) || agentState.busy(agent.agent_id, 'upgrade') || agentState.blocked(agent.agent_id);
      setUpgradeButtonTitle(upgrade, agent);
      setCardText(recheck, agent.google_status?.pending ? '检测中…' : '重新检测');
      recheck.disabled = !mutationCSRFToken || !agent.online || Boolean(agent.disabled_at) || agent.revoked || !agent.google_status?.supported || agent.google_status?.pending || agentState.busy(agent.agent_id, 'google') || agentState.blocked(agent.agent_id);
      setCardText(checkFeedback, agentActionErrors.get(`${agent.agent_id}/google`) || '');
      setCardText(resetTraffic, trafficResetRequests.has(agent.agent_id) ? '核实前次请求' : '重新开始…');
      resetTraffic.disabled = !canResetTraffic(agent);
      setCardText(resetFeedback, trafficResetFeedback.get(agent.agent_id) || '');

      countryControls.update(agent);summary.update(agent,detailUpgradeTargets.get(agent.agent_id),serverBuild);

 }};
}

function canResetTraffic(agent) {
  return Boolean(mutationCSRFToken && agent?.online && agent.state && !agent.state.stale && agent.traffic
    && !agent.disabled_at && !agent.revoked && !agentState.busy(agent.agent_id,'traffic') && !agentState.blocked(agent.agent_id)
    && !trafficResetControllers.has(agent.agent_id));
}
async function resetAccumulatedTraffic(id) {
  const agent=agents.get(id);if(!canResetTraffic(agent))return;
  const oldRequest=trafficResetRequests.get(id);
  if(!await DialogShell.confirm({title:'重新开始设备累计',device:agent.name,messageTitle:oldRequest?'原请求编号：'+oldRequest:'',message:oldRequest ? '核实上次重新开始是否生效？' : '重新开始累计流量？套餐用量不变。',confirmText:'确认重新开始',danger:true}))return;
  const mutation=agentState.beginMutation(id,['traffic']);if(!mutation)return;
  const verifying=Boolean(oldRequest),operationID=oldRequest||crypto.randomUUID().replaceAll('-','');trafficResetRequests.set(id,operationID);
  const controller=new AbortController();trafficResetControllers.set(id,controller);trafficResetFeedback.set(id,'正在记录新的累计起点…');render();
  try {
    const traffic=await Management.write(`/api/v1/web/agents/${encodeURIComponent(id)}/traffic/reset`,{
      csrf:mutationCSRFToken,payload:{request_id:operationID},signal:controller.signal,unauthorized:()=>location.assign('/login')});
    if(!finishResource(mutation,verifying?{}:{traffic}))return;
    trafficResetRequests.delete(id);trafficResetFeedback.set(id,verifying?'原请求已执行':'已重新开始累计');
  } catch(error) {
    if(controller.signal.aborted||agentState.blocked(id)||!agents.has(id))return;
    const uncertain=!error.status||error.status>=500;if(!uncertain)trafficResetRequests.delete(id);
    trafficResetFeedback.set(id,uncertain?'结果未确认，累计未变':error.message||'无法重新开始累计统计');
  } finally {
    if(trafficResetControllers.get(id)===controller)trafficResetControllers.delete(id);
    agentState.finishMutation(mutation);reconciliation.notify(id);if(!suspended)render();
  }
}

function finishResource(token, patch = {}) {
  const committed = agentState.finishMutation(token, patch);
  if (committed) {
    reconciliation.notify(token.id);
    // A successful write publishes its mounted view before the editor closes.
    // SSE still uses the scheduled, budgeted dirty-id renderer.
    if(!suspended)renderDashboard(new Set([token.id]));
  }
  return committed;
}

async function hydrateDetails(records, context) {
  const pending = records;
  let next = 0;
  const worker = async () => {
    while (next < pending.length) {
      const record = pending[next++];
      const results = await Promise.allSettled([readAgentDetail(record.agent_id, context?.controller.signal, context),
        readAgentUpgrade(record.agent_id, context)]);
      if (results.some(result => result.status === 'rejected') && (!context || agentState.validCycle(context))) {
        if (panelStatus) panelStatus.setStreamState('error');
        else { stream.textContent = '部分资料读取失败'; stream.classList.remove('live'); }
      }
    }
  };
  const workers = Array.from({length: Math.min(8, pending.length)}, worker);
  await Promise.all(workers);
}

async function readAgentDetail(id, signal, context = null) {
  const ticket = agentState.read(id, context);
  const eventAtStart = pendingTelemetry.get(id);
  try {
    const detail = await readJSON(`/api/v1/web/agents/${encodeURIComponent(id)}`, signal);
    if (signal?.aborted) return false;
    const committed = agentState.commitDetail(ticket, {...detail, detail_loaded: true});
    if (committed) {
      const pending = pendingTelemetry.get(id);
      if (pending) {
        pendingTelemetry.delete(id);
        if (pending !== eventAtStart) agentState.event(pending);
      }
      render(new Set([id]));
    }
    return committed;
  } catch (error) {
    if (signal?.aborted || error.name === 'AbortError') return false;
    if (error.status === 404) {
      if (agentState.missing(ticket)) { pendingTelemetry.delete(id); reconciliation.cancel(id); }
      return false;
    }
    throw error;
  }
}

async function readAgentUpgrade(id, context, signal) {
  const ticket = agentState.read(id, context, ['upgrade']);
  try {
    const upgrade = await readOptionalJSON(`/api/v1/web/agents/${encodeURIComponent(id)}/upgrade`, context?.controller.signal||signal);
    if (agentState.commitRead(ticket, {upgrade})) render();
  } catch (error) {
    if (!context?.controller.signal.aborted && error.name !== 'AbortError' && error.status !== 404) throw error;
  }
}

const pendingTelemetry = new Map();
const detailJobs=new Map();
const prefetchedDetails=new Map();
const overviewOutages=new Map();
function readOverviewOutages(id,preload=false){
 const previous=overviewOutages.get(id);
 if(previous?.pending)return previous.pending;
 if(!preload&&previous?.preloaded&&performance.now()-previous.at<10000){
  previous.preloaded=false;
  return Promise.resolve(previous.data);
 }
 const entry={data:previous?.data,preloaded:preload,at:performance.now(),controller:new AbortController()};
 entry.pending=readJSON(`/api/v1/web/agents/${encodeURIComponent(id)}/outages`,entry.controller.signal).then(data=>{
  if(!Array.isArray(data?.details))throw new Error('invalid outage response');
  entry.data=data;
  return data;
 }).finally(()=>{entry.pending=null;if(!entry.data)overviewOutages.delete(id);});
 overviewOutages.set(id,entry);
 return entry.pending;
}
function hydrateActiveDetail(id,{opening=false}={}){
 if(!agents.has(id)||suspended)return;
 if(detailJobs.has(id)){const job=detailJobs.get(id);if(!opening)job.again=true;return job.task;}
 const preloaded=prefetchedDetails.get(id);
 if(opening&&preloaded?.unused&&agents.get(id)?.detail_loaded&&performance.now()-preloaded.at<10000){
  preloaded.unused=false;
  return;
 }
 const controller=new AbortController();
 const task=Promise.allSettled([readAgentDetail(id,controller.signal),readAgentUpgrade(id,null,controller.signal)]).finally(()=>{
  const job=detailJobs.get(id);if(job?.controller!==controller)return;
  detailJobs.delete(id);
  const active=deviceDetails.snapshot();
  if(job.again&&active.open&&active.id===id&&!suspended)hydrateActiveDetail(id);
 });
 detailJobs.set(id,{controller,task,again:false});return task;
}
let prefetching=0,hoveredDevice,hoverTimer;
const prefetchDevice = id => {
 if(!id||!agents.has(id)||suspended||prefetching>=2||navigator.connection?.saveData)return;
 const previous=prefetchedDetails.get(id);
 const at=performance.now();
 if(previous&&at-previous.at<10000)return;
 prefetching++;
 prefetchedDetails.set(id,{at,unused:true});
 void Promise.allSettled([hydrateActiveDetail(id),readOverviewOutages(id,true)]).finally(()=>{prefetching--;});
};
const deviceAt=target=>target?.closest?.('.agent-card[data-agent-id],.banner-row[data-agent-id],.compact-card[data-agent-id]')?.dataset.agentId;
document.addEventListener('pointerover',event=>{
 const id=deviceAt(event.target);
 if(event.pointerType!=='mouse'||!id||id===hoveredDevice)return;
 clearTimeout(hoverTimer);
 hoveredDevice=id;
 hoverTimer=setTimeout(()=>prefetchDevice(id),100);
});
document.addEventListener('pointerout',event=>{
 if(deviceAt(event.target)!==hoveredDevice||deviceAt(event.relatedTarget)===hoveredDevice)return;
 clearTimeout(hoverTimer);
 hoveredDevice=undefined;
});
document.addEventListener('pointerdown',event=>{
 if(event.pointerType==='touch')prefetchDevice(deviceAt(event.target));
},{passive:true});
addEventListener('pagehide',()=>{
 clearTimeout(hoverTimer);
 for(const entry of overviewOutages.values())entry.controller.abort();
 overviewOutages.clear();
});
const dashboardData=DashboardData.create({state:agentState,read:readJSON,restore:dashboardSnapshot?.restore,
onsnapshot:snapshot=>{
  dashboardSnapshot.show(snapshot);
  if(snapshot.version&&serverBuild.version==='unknown')serverVersion.textContent=snapshot.version;
  if(!panelClock?.cities().length)panelClock?.setCities(snapshot.clock);
  if(DeviceScores.restore(snapshot.scores)){
    dashboardSnapshot.setScores(snapshot.scores);
    document.dispatchEvent(new Event('device-scores-changed'));
  }
},ondata:(data,full)=>{
  if(!dashboardSnapshot)return;
  const thaw=full&&dashboardSnapshot.stale();
  dashboardSnapshot.receive(data,full);
  // The stored dashboard has been replaced by the Server's: read the devices now instead of waiting out a failure.
  if(thaw){panelClock?.updateTimes();fleetData.resume();render();}
},onchange:ids=>{
  const firstSnapshot=dashboardSnapshot?.stale()&&!overviewReady;
  overviewReady=true;
  const nextRegions=youtubeRegions().join(',');
  if(nextRegions===youtubeRegionKey){if(firstSnapshot)renderDashboard(ids);else render(ids);return;}
  youtubeRegionKey=nextRegions;
  youtubeRegionGeneration++;
  const detail=deviceDetails.snapshot();
  if(detail.open)deviceDetails.update(agents.get(detail.id));
  if(firstSnapshot)renderDashboard();else render();
},onsuccess:()=>{if(events?.readyState===EventSource.OPEN){if(panelStatus)panelStatus.setStreamState('live');else{stream.textContent='实时连接';stream.classList.add('live');}}},onerror:()=>{if(!dashboardSnapshot?.stale())dashboardSnapshot?.revealShell();if(panelStatus)panelStatus.setStreamState('error');else{stream.textContent='部分资料读取失败';stream.classList.remove('live');}}});
const reconciliation={
 notify(id){dashboardData.notify(id);if(deviceDetails.snapshot().open&&deviceDetails.snapshot().id===id)hydrateActiveDetail(id);},
 retry(){dashboardData.retry();},cancel(id){detailJobs.get(id)?.controller.abort();detailJobs.delete(id);},
 close(){for(const id of detailJobs.keys())this.cancel(id);dashboardData.close();}
};
function refresh(){return dashboardData.refresh();}
// Operation state is detail-only: dashboard summaries and telemetry cannot finish it.
// Poll just the open device while a check is pending; never resubmit an operation.
const DETAIL_POLL_INTERVAL=2000, SYSTEM_POLL_INTERVAL=5000, DETAIL_POLL_MAX=30000;
let detailCheckTimer=setTimeout(pollActiveDetail,DETAIL_POLL_INTERVAL);
let detailPollDelay=DETAIL_POLL_INTERVAL,detailPollGeneration=0;
let batchWaiting, batchRead;
function resetDetailPoll(tab){
 detailPollGeneration++;
 clearTimeout(detailCheckTimer);
 batchRead?.abort();
 batchWaiting=undefined;
 detailPollDelay=tab==='system'?SYSTEM_POLL_INTERVAL:DETAIL_POLL_INTERVAL;
 if(!suspended&&!document.hidden)detailCheckTimer=setTimeout(pollActiveDetail,detailPollDelay);
}
document.addEventListener('visibilitychange',()=>resetDetailPoll(deviceDetails.snapshot().tab));
// A machine waiting in a batch install shows nothing in its own detail yet: the batch knows.
// Check on the first system poll, then while queued, including one final refresh on completion.
async function watchBatchInstall(id){
 if(batchWaiting===false)return false;
 const previous=batchWaiting;
 const controller=new AbortController();
 batchRead=controller;
 try{
  const batch=await readJSON('/api/v1/web/system-updates/batch',controller.signal);
  if(!controller.signal.aborted)batchWaiting=batch?.state==='running'&&(batch.items||[]).some(item=>item.agent_id===id&&['queued','running'].includes(item.status));
 }catch{/* Retry transient failures on the next tick. */}
 return previous||batchWaiting;
}
async function pollActiveDetail(){
 if(suspended)return;
 const generation=detailPollGeneration;
 const active=deviceDetails.snapshot(),agent=active.open&&!document.hidden&&agents.get(active.id);
 const system=agent&&active.tab==='system';
 const update=agent?.system_update;
 const pending=agent&&(['requested','delivered'].includes(agent.country_code_lookup_operation?.status)||agent.google_status?.pending||(active.tab==='management'&&agent.disabled_at));
 const updating=system&&(update?.running||['requested','running'].includes(update?.history?.[0]?.state)||
  ['requested','rebooting'].includes(update?.reboot?.state)||await watchBatchInstall(active.id));
 if(generation!==detailPollGeneration)return;
 const results=pending||updating?await hydrateActiveDetail(active.id):null;
 if(generation!==detailPollGeneration)return;
 detailPollDelay=results?.some(result=>result.status==='rejected')
  ?Math.min(detailPollDelay*2,DETAIL_POLL_MAX):system?SYSTEM_POLL_INTERVAL:DETAIL_POLL_INTERVAL;
 if(!suspended)detailCheckTimer=setTimeout(pollActiveDetail,detailPollDelay);
}

const organizationAPI=OrganizationAPI.create({csrf:()=>mutationCSRFToken,read:readJSON});
function getOrganizationController(){
  organizationController ||= OrganizationDialogs.create({api:organizationAPI,read:readJSON,agents,state:agentState,refresh:async id=>{await dashboardData.reload();if(id&&!suspended)renderDashboard(new Set([id]));}});
  return organizationController;
}
const organizationDialogs = {
  openManage(kind,trigger) {
    return withPanelAssets('organization',()=>getOrganizationController().openManage(kind,trigger),{type:'manage',kind});
  },
  openAssignment(id,trigger) {
    return withPanelAssets('organization',()=>getOrganizationController().openAssignment(id,trigger),{type:'assignment',id});
  },
  close(){organizationController?.close();},
};
const expenseDialog = {
  open(trigger) {
    return withPanelAssets('expense',()=>{
      expenseController ||= ExpenseDialog.create({api:organizationAPI,visibleIDs:()=>DashboardModel.select(agents,dashboardData.catalog(),dashboardUI.preferences.value,serverBuild).list.map(a=>a.agent_id),refresh:()=>dashboardData.reload()});
      return expenseController.open(trigger&&trigger.offsetParent!==null?trigger:matchMedia('(max-width:44rem)').matches?null:trigger);
    },{type:'expense'});
  },
  close(){expenseController?.close();},
};

function resumePanelAssetAction() {
  const action=globalThis.PanelAssets?.takeResume();
  if(!action)return;
  const agent=agents.get(action.id);
  switch(action.type){
    case 'details': return deviceDetails.open(action.id,action.tab,null,action.options);
    case 'plan': if(agent)return openPlanDialog(agent,null,action.mode);break;
    case 'renewal': if(agent)return openPlanRenewal(agent);break;
    case 'assignment': if(agent)return organizationDialogs.openAssignment(action.id);break;
    case 'manage': return organizationDialogs.openManage(action.kind);
    case 'enrollment': return openEnrollment();
    case 'expense': return expenseDialog.open();
    case 'network-plot': return networkQuality.restoreHistory(action);
  }
}
const upgradeAll=globalThis.BatchOperations?.createUpgradeAll({
  document,
  button:document.querySelector('#overview-upgrade-all'),
  read:readJSON,
  csrf:()=>mutationCSRFToken,
  unauthorized:()=>location.assign('/login'),
  onRefresh:()=>dashboardData.reload(),
});
function updateSystemUpdateNavVisibility(){
  const navBtn=document.querySelector('[data-settings="system-updates"]');
  if(!navBtn)return;
  let hasField=false;
  for(const a of agents.values()){
    if(Object.hasOwn(a,'system_update')){hasField=true;break;}
  }
  navBtn.hidden=!(hasField||upgradeAll?.isSupported());
}

if(globalThis.PanelAssets) DashboardView.startSettingsAlerts({read:readJSON,backupAvailable:dashboardUI.backupAvailable});
const initialAssetRoute=location.href, initialDialogIntent=dialogAssetIntent;
const initialSession=loadMutationSession();
void refresh().then(()=>{
  restoreMobileDetailsFromHistory();
  requestAnimationFrame(()=>dashboardSnapshot?.preparePictures());
  if(globalThis.PanelAssets && !suspended){
    requestAnimationFrame(()=>{
      PanelAssets.warmOnIdle();
      void initialSession.then(()=>{
        if(!suspended&&location.href===initialAssetRoute&&dialogAssetIntent===initialDialogIntent)resumePanelAssetAction();
      });
    });
  }
});
void lifecycleToasts?.refreshDeletions();
upgradeAll?.probe().then(()=>updateSystemUpdateNavVisibility());
let suspended = false;
globalThis.PanelAssets?.protect(()=>agentNameDrafts.size>0||networkQuality.snapshot().panel?.dirty);
function refreshScores(){
  globalThis.DeviceScores?.refresh(readJSON,()=>{
    document.dispatchEvent(new Event('device-scores-changed'));
    render();
  },dashboardSnapshot?.setScores);
}
refreshScores();
setInterval(() => { if (suspended||document.hidden) return; reconciliation.retry(); dashboardUI.refreshVersion(); refreshScores(); if (!agentState.refreshing()) refresh(); }, 15000);
document.addEventListener('visibilitychange',()=>{if(!suspended&&!document.hidden){dashboardData.reload();refreshScores();}});
addEventListener('pagehide', () => { suspended = true; clearTimeout(detailCheckTimer); panelStatus?.close(); panelClock?.close(); mobileUI?.close(); tabletUI?.close(); lifecycleToasts?.close(); reattachController?.close(); upgradeAll?.close(); compactView?.close(); planRenewal?.shutdown(); planEditor?.shutdown(); deviceDetails.shutdown(); organizationDialogs?.close(); expenseDialog?.close(); dashboardUI.close(); networkQuality.close(); latencyCharts.close(); trafficCharts.close(); monitorCoordinator.close(); fleetData.close(); for (const controller of [...planWriteControllers.values(), ...nameWriteControllers.values(), ...countryWriteControllers.values(), ...trafficResetControllers.values()]) controller.abort(); trafficResetControllers.clear();trafficResetRequests.clear();trafficResetFeedback.clear(); selectorController.closeAll(); events?.close(); reconciliation.close(); pendingTelemetry.clear(); agentState.beginRefresh().controller.abort(); });
// A bfcache restore must not retain closed reconciliation or a dead SSE stream.
addEventListener('pageshow', event => { if (event.persisted) location.reload(); });

let streamOpened=false;
function onAgentEvent(event){
 let update;try{update=JSON.parse(event.data);}catch{return;}
 const id=update.agent_id;if (revokedAgentIDs.has(update.agent_id)) return;
 const previous=agents.get(id),fullEvent=agentState.fullEvent(update);
 if(fullEvent)agentState.invalidate(id,[...new Set(Object.keys(update).map(AgentState.resource))]);
 else if(agentState.event(update))render(new Set([id]));
 if(fullEvent||DashboardData.summaryChanged(previous,update))dashboardData.notify(id);
 const detail=deviceDetails.snapshot();
 if(detail.open&&detail.id===id&&(fullEvent||(['system','security'].includes(detail.tab)&&update.system_checked_at!==previous?.system_checked_at)))hydrateActiveDetail(id);
}
function onDashboardEvent(event){try{const value=JSON.parse(event.data);dashboardData.metadata(value);if(value.kind==='delete'){void lifecycleToasts?.refreshDeletions();}if(value.kind==='reattach'&&value.agent_id){if(reattachController?.isOpenFor(value.agent_id)){hydrateActiveDetail(value.agent_id);}else{const targetName=agents.get(value.agent_id)?.name||'设备';lifecycleToasts?.showReattachToast(targetName);}}if(deviceDetails.snapshot().open&&(deviceDetails.snapshot().id===value.agent_id||value.kind==='server-local')&&!value.revoked&&value.kind!=='delete')hydrateActiveDetail(deviceDetails.snapshot().id);}catch{}}
function onOrganizationEvent(event){try{const value=JSON.parse(event.data);dashboardData.organization(value);}catch{}}
function onPanelEvent(event){try{panelStatus?.onPanelEvent(JSON.parse(event.data));}catch{}}
function connectEvents(){
  events?.close();
  const source = new EventSource('/api/v1/web/events');
  events = source;
  source.onopen = () => {
    if (suspended || events !== source) return;
    if (panelStatus) panelStatus.setStreamState('live');
    else { stream.textContent = '实时连接'; stream.classList.add('live'); }
    if(streamOpened||!agentState.refreshing())refresh();streamOpened=true;
    const active=deviceDetails.snapshot();if(active.open)hydrateActiveDetail(active.id);
  };
  source.onerror = () => {
    if (suspended || events !== source) return;
    if (panelStatus) panelStatus.setStreamState('reconnecting');
    else { stream.textContent = '正在重连'; stream.classList.remove('live'); }
  };
  function listen(type, handler) {
    source.addEventListener(type, event => {
      if (!suspended && events === source) handler(event);
    });
  }
  listen('agent', onAgentEvent);
  listen('dashboard', onDashboardEvent);
  listen('organization', onOrganizationEvent);
  listen('panel', onPanelEvent);
}
connectEvents();
void panelStatus?.load();
