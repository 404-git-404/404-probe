/* Arrival/request barriers for the actual unversioned Web DTO. No wall-clock ordering. */
(function (root) {
  'use strict';
  // Public formal-release ordering, also used by the pending-upgrade summary.
  // null means incomparable; never label unknown/pre-release builds "latest".
  function compareStableVersions(left, right) {
    const parts = value => {
      if(typeof value!=='string'||!/^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/.test(value))return null;
      const p=value.slice(1).split('.'),max='18446744073709551615';
      return p.some(n=>n.length>max.length||(n.length===max.length&&n>max))?null:p;
    };
    const a=parts(left),b=parts(right);if(!a||!b)return null;
    for(let i=0;i<3;i++){
      if(a[i].length!==b[i].length)return a[i].length<b[i].length?-1:1;
      if(a[i]!==b[i])return a[i]<b[i]?-1:1;
    }
    return 0;
  }
  const upgradeReasons = Object.freeze({
    upgrade_in_progress: '正在升级，请等待完成',
    rc_agent_required: '不能直接升级到测试版',
    updater_unavailable: '升级服务不可用，见升级服务排查文档',
    updater_socket_missing: '升级服务异常，在机器上运行一次：sudo systemctl restart 404-probe-agent-updater',
    updater_directory_missing: '升级服务异常，在机器上运行一次：sudo systemctl restart 404-probe-agent-updater',
    updater_unreachable: '升级服务异常，在机器上运行一次：sudo systemctl restart 404-probe-agent-updater',
    updater_identity_mismatch: '升级服务文件被改动，见升级服务排查文档',
    updater_unsupported: '这个系统不支持面板升级',
    rc_updater_required: '升级服务太旧，不支持测试版',
    agent_unavailable: '机器离线、已暂停或已撤销',
    version_unrecognized: '无法识别当前版本',
    already_latest: '已是最新',
    agent_newer_than_server: 'Agent 比面板新，不能降级',
    rc_server_agent_required: '面板是测试版，需先在机器上更新 Agent',
    server_build_ineligible: '当前面板版本不能远程升级',
  });
  function upgradeReasonDisplay(target, agent) {
    const code=target?.reason_code;
    const order=compareReleaseVersions(agent?.version,'v1.0.1');
    // Display only: retain the Server's support decision and reason code.
    if (['updater_unavailable','updater_socket_missing','updater_directory_missing','updater_unreachable','updater_identity_mismatch','rc_agent_required','rc_updater_required','rc_server_agent_required'].includes(code) && agent && !agent.upgrade_v2 && order!==null && order<=0)
      return '版本太旧，请在机器上重装';
    return Object.hasOwn(upgradeReasons,target?.reason_code) ? upgradeReasons[target.reason_code] : target?.reason || '';
  }
  function updaterTroubleshootingURL(server) {
    const tag = compareStableVersions(server?.version, server?.version) === 0 && !server?.dirty ? server.version : 'main';
    return `https://github.com/404-git-404/404-probe/blob/${tag}/docs/updater-troubleshooting.md`;
  }
  function appendUpgradeReason(element, target, server, agent) {
    element.textContent = upgradeReasonDisplay(target, agent);
    if (!element.textContent.includes('升级服务排查文档')) return;
    const [before, ...after] = element.textContent.split('升级服务排查文档');
    const link = document.createElement('a');
    link.textContent = '升级服务排查文档'; link.href = updaterTroubleshootingURL(server);
    link.target = '_blank'; link.rel = 'noopener noreferrer';
    element.replaceChildren(document.createTextNode(before), link, document.createTextNode(after.join('升级服务排查文档')));
  }
  function updaterHealthReason(health) {
    if (!health || health.status === 'healthy') return '';
    if(health.status === 'missing') return health.reason === 'runtime_directory_missing' ? 'updater_directory_missing' : 'updater_socket_missing';
    const codes={unreachable:'updater_unreachable',identity_mismatch:'updater_identity_mismatch',unsupported:'updater_unsupported'};
    return Object.hasOwn(codes,health.status)?codes[health.status]:'updater_unavailable';
  }
  function compareReleaseVersions(a, b) {
    const parse = value => {
      if (typeof value !== 'string' || value.length > 64) return null;
      const m = /^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(beta|rc)\.([1-9][0-9]*))?$/.exec(value);
      if (!m) return null;
      const values = [m[1],m[2],m[3],m[4] === 'beta' ? '0' : m[4] === 'rc' ? '1' : '2',m[5] || '0'];
      return values.some(n=>BigInt(n)>18446744073709551615n) ? null : values.map(BigInt);
    };
    const l=parse(a),r=parse(b); if(!l||!r)return null;
    for(let i=0;i<l.length;i++)if(l[i]!==r[i])return l[i]<r[i]?-1:1;
    return 0;
  }
  function upgradeButtonHint(agent, server, busy = false) {
    if (agent?.server_local) return '随 Server 一起升级';
    if (busy || (agent.upgrade && !['succeeded', 'failed', 'rolled_back'].includes(agent.upgrade.status))) return '正在升级，请等待完成';
    const order = compareReleaseVersions(agent.version, server.version);
    const rcAware = agent.upgrade_v2 && compareReleaseVersions(agent.version, 'v1.0.3-rc.1') !== null && compareReleaseVersions(agent.version, 'v1.0.3-rc.1') >= 0;
    const code = !agent.online || agent.disabled_at || agent.revoked ? 'agent_unavailable'
      : order === null ? 'version_unrecognized' : order === 0 ? 'already_latest' : order === 1 ? 'agent_newer_than_server'
      : updaterHealthReason(agent.updater_health) || (!agent.upgrade_capable ? 'updater_unavailable'
      : /-rc\./.test(server.version) && !rcAware ? 'rc_agent_required'
      : /-rc\./.test(agent.version) && !agent.upgrade_v2 ? 'rc_updater_required'
      : /-beta\./.test(agent.version) && !agent.upgrade_v2 ? 'updater_unavailable'
      : (server.required_protocol ?? 2) === 2 && !agent.upgrade_v2 ? 'updater_unavailable'
      : !server.upgrade_eligible ? 'server_build_ineligible' : '');
    return upgradeReasonDisplay({reason_code: code}, agent) || '';
  }
  const resource = key => ({
    name: 'name', revoked: 'lifecycle', disabled_at: 'lifecycle', created_at: 'lifecycle',
    delete_mode: 'lifecycle', server_local: 'lifecycle', reattached_at: 'lifecycle',
    country_code: 'country', country_source: 'country', country_code_lookup_operation: 'country', country_lookup_enabled: 'country',
    plan: 'plan', outbounds: 'outbounds', upgrade: 'upgrade', google_status: 'google', youtube_check_enabled: 'google',
    public_egress_check: 'egress', detail_public_egress: 'egress', disk_fault_acknowledged_at: 'disk', startup_disk_failure: 'disk', disk_alert: 'disk',
    system_check_settings:'system_settings',system_checks:'system_checks',debian_stable_major:'system_checks',security_baseline:'security_baseline',
    hardware:'hardware',system_update:'system_update',disk_count:'summary',unused_disk_count:'summary',lost_contact_days:'summary',
    security: 'security', management: 'management', traffic: 'traffic', removal: 'removal',
    group_id:'organization', tag_ids:'organization', organization_revision:'organization',
    renewal:'plan', dashboard_traffic:'plan', search_fields:'summary', masked_ips:'summary', masked_egress:'summary', dashboard_loaded:'summary', dashboard_received_at:'summary', network:'summary', network_slots:'summary',
  })[key] || 'runtime';
  const fullEvent = value => ['created_at', 'revoked', 'management', 'outbounds', 'google_status', 'security', 'plan']
    .some(key => Object.hasOwn(value, key));
  async function fetchJSON(path, {fetcher, signal, optional = false, timeoutMs = 10000, unauthorized = () => {}}) {
    const controller = new AbortController();
    let rejectInterrupted, timer;
    const interrupted = new Promise((_, reject) => { rejectInterrupted = reject; });
    function interrupt(error) { controller.abort(); rejectInterrupted(error); }
    const cancel = () => interrupt(Object.assign(new Error('Read cancelled'), {name: 'AbortError'}));
    signal?.addEventListener('abort', cancel, {once: true});
    timer = setTimeout(() => interrupt(Object.assign(new Error('Read timed out'), {name: 'TimeoutError'})), timeoutMs);
    if (signal?.aborted) cancel();
    // Race also bounds response.json() and fetchers that ignore AbortSignal.
    const work = (async () => {
      if (controller.signal.aborted) throw Object.assign(new Error('Read cancelled'), {name: 'AbortError'});
      const response = await fetcher(path, {cache: 'no-store', signal: controller.signal});
      if (controller.signal.aborted) throw Object.assign(new Error('Read cancelled'), {name: 'AbortError'});
      if (response.status === 401) { unauthorized(); throw new Error('authentication required'); }
      if (optional && response.status === 204) return null;
      if (!response.ok) throw Object.assign(new Error(response.statusText), {status: response.status});
      return response.json();
    })();
    try { return await Promise.race([work, interrupted]); }
    finally { clearTimeout(timer); signal?.removeEventListener('abort', cancel); }
  }
  function create() {
    const agents = new Map(), entries = new Map(), revokedAgentIDs = new Set();
    let clock = 0, generation = 0, cycle = null;
    function entry(id) {
      if (!entries.has(id)) entries.set(id, {revision: ++clock, lifetime: 0, versions: new Map(), reads: new Map(), pending: new Map(), blocked: false, deleting: false});
      return entries.get(id);
    }
    const version = (e, group) => e.versions.get(group) || 0;
    function changed(e, groups) {
      for (const group of groups) e.versions.set(group, version(e, group) + 1);
      e.revision = ++clock;
    }
    function merge(id, patch, allowed) {
      const e = entry(id), current = agents.get(id) || {agent_id: id}, next = {...current}, groups = new Set();
      for (const [key, value] of Object.entries(patch)) {
        if (key === 'agent_id' || key === 'detail_loaded') continue;
        const group = resource(key);
        if (allowed(group)) {
          // Summaries omit sensitive observations. A checked unavailable observation
          // clears an address; an omitted/unchecked family preserves it.
          if(key === 'state' && value && current.state){
            const old=current.state.public_egress||{}, incoming=value.public_egress||{};
            const public_egress={...old,...incoming,ipv4:old.ipv4,ipv6:old.ipv6};
            for(const family of ['ipv4','ipv6']){
              const observation=incoming[family];
              if(observation?.checked_at>0&&(observation.status==='unavailable'||(observation.status==='available'&&typeof observation.ip==='string'&&observation.ip.length>0)||(observation.status==='unknown'&&!old[family]?.ip)))public_egress[family]=observation;
            }
            next.state={...current.state,...value,public_egress};
          }else if(key==='state'&&value===null&&current.state){
            next.state={...current.state,stale:true};
          }else if(key==='system_update'&&value&&current.system_update&&!Object.hasOwn(value,'history')&&Object.hasOwn(current.system_update,'history')){
            next.system_update={...current.system_update,...value};
          }else next[key] = value;
          groups.add(group);
        }
      }
      if (!groups.size) return false;
      if (patch.detail_loaded) next.detail_loaded = true;
      agents.set(id, next); changed(e, groups); return true;
    }
    function beginRefresh() {
      cycle?.controller.abort();
      const controller = new AbortController();
      cycle = {generation: ++generation, controller, start: clock,
        before: new Map([...entries].map(([id, e]) => [id, new Map(e.versions)]))};
      return cycle;
    }
    const validCycle = value => value === cycle && !value.controller.signal.aborted;
    function endRefresh(value) { if (value === cycle) cycle = null; }
    function read(id, context = null, groups = null) {
      const e = entry(id), token = {id, entry: e, lifetime: e.lifetime, start: e.revision, context,
        versions: new Map(e.versions), reads: new Map(), groups};
      // Per-resource latest invocation; an upgrade read cannot invalidate detail fields.
      const all = groups || ['runtime','name','lifecycle','country','plan','outbounds','google','egress','disk','security','system_checks','system_settings','security_baseline','hardware','system_update','management','traffic','removal','organization','summary'];
      for (const group of all) {
        const next = (e.reads.get(group) || 0) + 1;
        e.reads.set(group, next); token.reads.set(group, next);
      }
      return token;
    }
    function validRead(token) {
      return entries.get(token.id) === token.entry && token.lifetime === token.entry.lifetime
        && !token.entry.blocked && (!token.context || validCycle(token.context));
    }
    function commitRead(token, patch) {
      if (!validRead(token) || !patch || (patch.agent_id && patch.agent_id !== token.id)) return false;
      if (patch.revoked) { missing(token); return false; }
      return merge(token.id, patch, group => token.reads.has(group)
        && token.entry.reads.get(group) === token.reads.get(group)
        && version(token.entry, group) === (token.versions.get(group) || 0)
        && !token.entry.pending.has(group));
    }
    function missing(token) {
      if (!validRead(token) || token.entry.revision !== token.start || token.entry.pending.size) return false;
      // A newer request can already be in flight without having changed revision.
      if ([...token.reads].some(([group, read]) => token.entry.reads.get(group) !== read)) return false;
      agents.delete(token.id); entries.delete(token.id); revokedAgentIDs.delete(token.id); return true;
    }
    function commitDetail(token, detail) {
      if (!detail) return false;
      const current=agents.get(token.id);
      const previous=current?.detail_public_egress??current?.state?.public_egress;
      const incoming=detail.state?.public_egress;
      const detailEgress={...previous,...incoming};
      // Preserve checked observations across empty replies. A checked failure
      // from the detail endpoint is authoritative for the panel.
      for(const family of ['ipv4','ipv6']){
        if((previous?.[family]?.checked_at||0)>(incoming?.[family]?.checked_at||0))detailEgress[family]=previous[family];
      }
      // webAgentDetailView omitempty means absence is authoritative removal,
      // unlike a partial event, list summary, upgrade or mutation patch.
      return commitRead(token, {country_code: '', country_source: '', country_code_lookup_operation: null,
        removal: null, traffic: null, plan: null, ...detail,
        detail_public_egress: detail.public_egress_check?.enabled===false?{}:detailEgress});
    }
    function commitList(value, records, {seed=false}={}) {
      if (!validCycle(value)) return false;
      const present = new Set();
      for (const record of records) {
        const id = record.agent_id; present.add(id);
        const e = entry(id);
        if (e.blocked || record.revoked) continue;
        const before = value.before.get(id) || new Map();
        merge(id, record, group => version(e, group) === (before.get(group) || 0) && !e.pending.has(group));
      }
      for (const [id, e] of entries) {
        if (!present.has(id) && e.revision <= value.start && !e.pending.size && !e.deleting) {
          agents.delete(id); entries.delete(id); revokedAgentIDs.delete(id);
        }
      }
      if(seed){
        // The network request was already in flight. Cached rows become its
        // starting state without counting as newer events or mutations.
        value.start=clock;
        value.before=new Map([...entries].map(([id,e])=>[id,new Map(e.versions)]));
      }
      return true;
    }
    function event(update) {
      if (revokedAgentIDs.has(update.agent_id)) return false;
      // Full management snapshots have no server revision. Re-read rather than trust
      // potentially queued old fields. This also reflects other clients' writes.
      if (fullEvent(update) || !agents.has(update.agent_id)) return false;
      const current=agents.get(update.agent_id), incoming=update.state?.public_egress;
      const previous=current.detail_public_egress;
      if(previous&&incoming&&current.public_egress_check?.enabled!==false){
        const observations={...previous};
        let newer=false;
        for(const family of ['ipv4','ipv6']){
          if((incoming[family]?.checked_at||0)>(previous[family]?.checked_at||0)){
            observations[family]=incoming[family];
            newer=true;
          }
        }
        if(newer)update={...update,detail_public_egress:observations};
      }
      return merge(update.agent_id, update, group => (group === 'runtime'||group === 'egress'||group === 'security_baseline') && !entry(update.agent_id).pending.has(group));
    }
    function beginMutation(id, groups) {
      const e = entry(id);
      if (!agents.has(id) || e.blocked || groups.some(group => e.pending.has(group))) return null;
      const token = {id, entry: e, lifetime: e.lifetime, groups};
      changed(e, groups);
      for (const group of groups) e.pending.set(group, token);
      return token;
    }
    function finishMutation(token, patch = {}) {
      if (!token || entries.get(token.id) !== token.entry || token.entry.lifetime !== token.lifetime) return false;
      if (!token.groups.every(group => token.entry.pending.get(group) === token)) return false;
      for (const group of token.groups) token.entry.pending.delete(group);
      changed(token.entry, token.groups);
      if (token.entry.blocked || !agents.has(token.id)) return false;
      return Object.keys(patch).length ? merge(token.id, patch, group => token.groups.includes(group)) : true;
    }
    function beginDelete(id) {
      const e = entry(id);
      if (!agents.has(id) || e.blocked) return null;
      e.blocked = true; e.deleting = true; e.lifetime++; changed(e, ['lifecycle']); revokedAgentIDs.add(id);
      return {id, entry: e, lifetime: e.lifetime};
    }
    function finishDelete(token, success) {
      if (!token || entries.get(token.id) !== token.entry || token.lifetime !== token.entry.lifetime) return false;
      token.entry.deleting = false;
      token.entry.lifetime++; token.entry.pending.clear(); changed(token.entry, ['lifecycle']);
      if (success) agents.delete(token.id);
      else { token.entry.blocked = false; revokedAgentIDs.delete(token.id); }
      // Successful barriers retire on a subsequent authoritative absence list.
      // Old request tokens retain the old entry/lifetime and cannot resurrect it;
      // unknown SSE identities must pass a fresh active detail read.
      return true;
    }
    return {agents, revokedAgentIDs, beginRefresh, validCycle, endRefresh, read, commitRead, commitDetail, missing,
      invalidate(id,groups){const e=entry(id);if(!e.blocked)changed(e,groups);},
      commitList, event, fullEvent, beginMutation, finishMutation, beginDelete, finishDelete,
      busy: (id, group) => entries.get(id)?.pending.has(group) || false,
      pending: id => Boolean(entries.get(id)?.pending.size),
      blocked: id => entries.get(id)?.blocked || false, refreshing: () => cycle !== null};
  }
  function reconcile(store, read, changed, failed = () => {}) {
    const jobs = new Map();
    let active = 0, closed = false;
    function pump() {
      if (closed) return;
      for (const [id, job] of jobs) {
        if (active >= 8) break;
        if (job.running || !job.queued || store.blocked(id) || store.pending(id)) continue;
        job.running = true; job.queued = false; active++;
        const dirty = job.dirty, controller = new AbortController();
        job.controller = controller;
        Promise.resolve().then(() => read(id, controller.signal)).then(result => {
          if (closed || jobs.get(id) !== job || controller.signal.aborted) return;
          if (result) changed();
          job.queued = job.dirty !== dirty;
          job.failed = false;
        }).catch(error => {
          if (closed || jobs.get(id) !== job || controller.signal.aborted || error.name === 'AbortError') return;
          job.failed = true; job.queued = false; failed(error);
          // No immediate retry loop; a later full notification or periodic poll retries.
        }).finally(() => {
          active--; job.running = false;
          if (jobs.get(id) === job && !job.queued && !job.failed && !store.pending(id)) jobs.delete(id);
          pump();
        });
      }
    }
    function notify(id) {
      if (closed || store.blocked(id)) return;
      const job = jobs.get(id) || {dirty: 0, queued: false, running: false};
      job.dirty++; job.queued = true; jobs.set(id, job); pump();
    }
    function cancel(id) { const job = jobs.get(id); jobs.delete(id); job?.controller?.abort(); }
    return {notify, cancel, retry() {
      for (const job of jobs.values()) if (job.failed) job.queued = true;
      pump();
    }, close() { closed = true; for (const id of jobs.keys()) cancel(id); },
    size: () => jobs.size};
  }
  const api = {create, resource, fullEvent, reconcile, fetchJSON, compareReleaseVersions, compareStableVersions, upgradeReasonDisplay, upgradeButtonHint, updaterHealthReason, updaterTroubleshootingURL, appendUpgradeReason};
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.AgentState = api;
})(globalThis);
