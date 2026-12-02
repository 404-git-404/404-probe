/* Outbound topology canvas: pure DOM + SVG Bézier edges, no external libraries. */
(function (root) {
  'use strict';

  const SVG_NS = 'http://www.w3.org/2000/svg';
  const LAYOUT_KEY_PREFIX = 'probe.outboundCanvas.layout.';
  const LAYOUT_SCHEMA_VERSION = 1;
  const NODE_WIDTH = 216;
  const COL_GAP = 72;
  const NODE_GAP = 16;
  const PAD_X = 24;
  const PAD_Y = 28;
  const MIN_ZOOM = 0.5;
  const MAX_ZOOM = 2.0;
  const ZOOM_STEP = 0.1;
  const DEFAULT_REFRESH_MS = 30000;
  const DEFAULT_SWITCH_BUDGET_MS = 30000;
  const DEFAULT_SWITCH_POLL_MS = 250;
  const DRAG_THRESHOLD = 4;

  function isGroupNode(node) {
    return node && (node.type === 'selector' || node.type === 'urltest');
  }

  function formatAgo(timestampMs, nowMs) {
    if (!Number.isFinite(timestampMs) || timestampMs <= 0) return '';
    const now = Number.isFinite(nowMs) ? nowMs : Date.now();
    const diffSec = Math.max(1, Math.floor((now - timestampMs) / 1000));
    if (diffSec < 60) return `${diffSec} 秒前`;
    const mins = Math.floor(diffSec / 60);
    if (mins < 60) return `${mins} 分钟前`;
    const hours = Math.floor(mins / 60);
    if (hours < 24) return `${hours} 小时前`;
    return `${Math.floor(hours / 24)} 天前`;
  }

  function formatDelay(node) {
    if (!node || typeof node.delay_ms !== 'number' || !Number.isFinite(node.delay_ms)) return '';
    if (node.delay_ms === 0) return '超时';
    return `${Math.round(node.delay_ms)} ms`;
  }

  function compareVersionOlderThan160(version) {
    const compare = root.AgentState?.compareReleaseVersions;
    if (typeof compare !== 'function' || typeof version !== 'string' || !version) return false;
    const cmp = compare(version, 'v1.6.0-beta.1');
    return cmp === -1;
  }

  // Sidebar badge derived solely from dashboard agent data (outbounds + version).
  function navBadge(agent) {
    const out = agent?.outbounds;
    if (!out?.configured || out.status === 'not_detected') return {text: '无 sing-box', tone: 'muted'};
    if (compareVersionOlderThan160(agent.version)) return {text: '需升级', tone: 'warn'};
    if (out.stale) return {text: '过期', tone: 'warn'};
    return null;
  }

  // Pure graph layering, cycle-back-edge filtering, and column ordering.
  function computeLayout(graph) {
    const rawNodes = Array.isArray(graph?.nodes) ? graph.nodes : [];
    const byName = new Map();
    const orderedNodes = [];
    for (const node of rawNodes) {
      if (!node || typeof node.name !== 'string' || !node.name || byName.has(node.name)) continue;
      byName.set(node.name, node);
      orderedNodes.push(node);
    }

    const groups = orderedNodes.filter(isGroupNode);
    if (!groups.length) {
      return {
        hasGroups: false,
        nodes: new Map(),
        columns: [],
        columnOf: new Map(),
        backEdges: new Set(),
        edges: [],
        topOrder: [],
      };
    }

    const referencedByGroup = new Set();
    for (const group of groups) {
      for (const choice of group.choices || []) {
        if (byName.has(choice)) referencedByGroup.add(choice);
      }
    }

    // Keep all groups + only exits referenced by at least one group.
    const activeNodes = new Map();
    for (const node of orderedNodes) {
      if (isGroupNode(node) || referencedByGroup.has(node.name)) {
        activeNodes.set(node.name, node);
      }
    }

    // Top-level groups keep the exact order from graph.nodes (server-sorted).
    let topGroups = groups.filter(g => !referencedByGroup.has(g.name));
    if (!topGroups.length) topGroups = [groups[0]];

    // DFS cycle detection to mark back-edges so cyclic configs never loop or throw.
    const backEdges = new Set();
    const edgeKey = (from, to) => `${from}\0${to}`;
    const visitState = new Map(); // 0=unvisited, 1=visiting, 2=done

    function dfs(name) {
      visitState.set(name, 1);
      const node = activeNodes.get(name);
      if (isGroupNode(node)) {
        for (const choice of node.choices || []) {
          if (!activeNodes.has(choice)) continue;
          const st = visitState.get(choice) || 0;
          if (st === 1) {
            backEdges.add(edgeKey(name, choice));
          } else if (st === 0) {
            dfs(choice);
          }
        }
      }
      visitState.set(name, 2);
    }

    for (const g of topGroups) {
      if (!visitState.get(g.name)) dfs(g.name);
    }
    const extraRoots = [];
    for (const g of groups) {
      if (!visitState.get(g.name)) {
        extraRoots.push(g);
        dfs(g.name);
      }
    }

    // Compute longest path from top-level groups for every group node.
    const colOf = new Map();
    const roots = [...topGroups, ...extraRoots];
    for (const r of roots) colOf.set(r.name, 0);

    // Relax longest paths over DAG group edges (at most |groups| passes).
    const groupEdges = [];
    for (const g of groups) {
      for (const choice of g.choices || []) {
        const target = activeNodes.get(choice);
        if (!target || !isGroupNode(target)) continue;
        if (backEdges.has(edgeKey(g.name, choice))) continue;
        groupEdges.push([g.name, choice]);
      }
    }
    for (let pass = 0; pass < groups.length; pass++) {
      let updated = false;
      for (const [u, v] of groupEdges) {
        const du = colOf.get(u);
        if (du == null) continue;
        const next = du + 1;
        if ((colOf.get(v) ?? -1) < next) {
          colOf.set(v, next);
          updated = true;
        }
      }
      if (!updated) break;
    }
    for (const g of groups) {
      if (!colOf.has(g.name)) colOf.set(g.name, 0);
    }

    let maxGroupCol = 0;
    for (const g of groups) {
      maxGroupCol = Math.max(maxGroupCol, colOf.get(g.name) || 0);
    }

    // All referenced exits go into the last column.
    const exits = orderedNodes.filter(n => !isGroupNode(n) && activeNodes.has(n.name));
    const exitCol = exits.length ? maxGroupCol + 1 : maxGroupCol;
    for (const ex of exits) colOf.set(ex.name, exitCol);

    const colCount = exits.length ? exitCol + 1 : maxGroupCol + 1;
    const columns = Array.from({length: colCount}, () => []);

    // Column 0: preserve top-level order from graph.nodes.
    const placed = new Set();
    for (const g of roots) {
      if (colOf.get(g.name) === 0 && !placed.has(g.name)) {
        columns[0].push(g);
        placed.add(g.name);
      }
    }
    for (const g of groups) {
      if (colOf.get(g.name) === 0 && !placed.has(g.name)) {
        columns[0].push(g);
        placed.add(g.name);
      }
    }

    // Subsequent columns: order by first reference scanning previous column(s) top-to-bottom.
    for (let c = 1; c < colCount; c++) {
      const bucket = orderedNodes.filter(n => activeNodes.has(n.name) && colOf.get(n.name) === c);
      const bucketSet = new Set(bucket.map(n => n.name));
      for (let prev = c - 1; prev >= 0; prev--) {
        for (const parent of columns[prev]) {
          if (!isGroupNode(parent)) continue;
          for (const choice of parent.choices || []) {
            if (!bucketSet.has(choice) || placed.has(choice)) continue;
            if (backEdges.has(edgeKey(parent.name, choice))) continue;
            columns[c].push(activeNodes.get(choice));
            placed.add(choice);
          }
        }
      }
      for (const node of bucket) {
        if (!placed.has(node.name)) {
          columns[c].push(node);
          placed.add(node.name);
        }
      }
    }

    // Collect drawable edges (skipping back-edges and missing targets).
    const edges = [];
    for (const g of groups) {
      for (const choice of g.choices || []) {
        if (!activeNodes.has(choice)) continue;
        if (backEdges.has(edgeKey(g.name, choice))) continue;
        edges.push({
          from: g.name,
          to: choice,
          groupType: g.type,
          isCurrent: g.current === choice,
        });
      }
    }

    return {
      hasGroups: true,
      nodes: activeNodes,
      columns,
      columnOf: colOf,
      backEdges,
      edges,
      topOrder: columns[0].map(n => n.name),
    };
  }

  // Check whether nextGraph has identical active topology (node set, types, top-level order,
  // and every group's choice list & order) compared to an existing computed layout.
  function sameTopology(prevLayout, nextGraph) {
    if (!prevLayout?.hasGroups || !Array.isArray(nextGraph?.nodes)) return null;
    const rawNodes = nextGraph.nodes;
    const byName = new Map();
    const ordered = [];
    for (const node of rawNodes) {
      if (!node || typeof node.name !== 'string' || !node.name || byName.has(node.name)) continue;
      byName.set(node.name, node);
      ordered.push(node);
    }
    const groups = ordered.filter(isGroupNode);
    if (!groups.length) return null;
    const referenced = new Set();
    for (const g of groups) {
      for (const c of g.choices || []) {
        if (byName.has(c)) referenced.add(c);
      }
    }
    let activeCount = 0;
    const activeByName = new Map();
    for (const node of ordered) {
      if (isGroupNode(node) || referenced.has(node.name)) {
        activeCount++;
        const prev = prevLayout.nodes.get(node.name);
        if (!prev || prev.type !== node.type) return null;
        if (isGroupNode(node)) {
          const pc = prev.choices || [];
          const nc = node.choices || [];
          if (pc.length !== nc.length) return null;
          for (let i = 0; i < pc.length; i++) {
            if (pc[i] !== nc[i]) return null;
          }
        }
        activeByName.set(node.name, node);
      }
    }
    if (activeCount !== prevLayout.nodes.size) return null;
    // Top-level group order must also match (server config/name ordering).
    let topGroups = groups.filter(g => !referenced.has(g.name));
    if (!topGroups.length) topGroups = [groups[0]];
    if (topGroups.length > prevLayout.topOrder.length) return null;
    for (let i = 0; i < topGroups.length; i++) {
      if (topGroups[i].name !== prevLayout.topOrder[i]) return null;
    }
    return activeByName;
  }

  // Resolve node (x, y) coordinates.
  // - Initial open: auto-layout in first-referenced column order, honoring savedMap (Map).
  // - Same-page refresh: existing nodes keep their previous y (or savedMap y); newly
  //   appeared nodes in a column are appended to the bottom of that column.
  function resolvePositions(layout, heights, savedMap, prevPositions = null) {
    const positions = new Map();
    const saved = savedMap instanceof Map ? savedMap : new Map();
    const prev = prevPositions instanceof Map ? prevPositions : null;
    for (let c = 0; c < layout.columns.length; c++) {
      const x = PAD_X + c * (NODE_WIDTH + COL_GAP);
      const colNodes = layout.columns[c];
      const pinned = new Map();
      for (const node of colNodes) {
        if (saved.has(node.name)) {
          const v = saved.get(node.name);
          if (typeof v === 'number' && Number.isFinite(v)) {
            pinned.set(node.name, Math.max(8, v));
            continue;
          }
        }
        if (prev && prev.has(node.name)) {
          const p = prev.get(node.name);
          if (p && p.col === c && Number.isFinite(p.y)) {
            pinned.set(node.name, Math.max(8, p.y));
          }
        }
      }
      if (!pinned.size) {
        let y = PAD_Y;
        for (const node of colNodes) {
          const h = heights.get(node.name) || 88;
          positions.set(node.name, {x, y, col: c});
          y += h + NODE_GAP;
        }
      } else {
        let maxBottom = PAD_Y - NODE_GAP;
        for (const node of colNodes) {
          if (pinned.has(node.name)) {
            const y = pinned.get(node.name);
            const h = heights.get(node.name) || 88;
            positions.set(node.name, {x, y, col: c});
            maxBottom = Math.max(maxBottom, y + h);
          }
        }
        let nextY = Math.max(PAD_Y, maxBottom + NODE_GAP);
        for (const node of colNodes) {
          if (!positions.has(node.name)) {
            const h = heights.get(node.name) || 88;
            positions.set(node.name, {x, y: nextY, col: c});
            nextY += h + NODE_GAP;
          }
        }
      }
    }
    return positions;
  }

  function storageKey(agentId) {
    return LAYOUT_KEY_PREFIX + agentId;
  }

  // Persist as {"v":1,"positions":[["nodeName", y], ...]} using Map to support all valid
  // node names safely (including "__proto__", "constructor", etc.).
  function readSavedLayout(storage, agentId, validNames) {
    const cleaned = new Map();
    if (!storage || !agentId) return cleaned;
    try {
      const raw = storage.getItem(storageKey(agentId));
      if (!raw) return cleaned;
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)
        || parsed.v !== LAYOUT_SCHEMA_VERSION || !Array.isArray(parsed.positions)) {
        return cleaned;
      }
      let pruned = false;
      for (const entry of parsed.positions) {
        if (!Array.isArray(entry) || entry.length !== 2) {
          pruned = true;
          continue;
        }
        const [name, value] = entry;
        if (typeof name === 'string' && name.length > 0 && typeof value === 'number' && Number.isFinite(value)
          && (!validNames || validNames.has(name))) {
          cleaned.set(name, value);
        } else {
          pruned = true;
        }
      }
      if (pruned && validNames) {
        writeSavedLayout(storage, agentId, cleaned);
      }
      return cleaned;
    } catch {
      return cleaned;
    }
  }

  function writeSavedLayout(storage, agentId, map) {
    if (!storage || !agentId) return;
    try {
      if (map instanceof Map && map.size > 0) {
        storage.setItem(storageKey(agentId), JSON.stringify({v: LAYOUT_SCHEMA_VERSION, positions: [...map.entries()]}));
      } else {
        storage.removeItem(storageKey(agentId));
      }
    } catch {
      // Storage unavailable (private mode / quota): keep working in memory only.
    }
  }

  function clearSavedLayout(storage, agentId) {
    if (!storage || !agentId) return;
    try {
      storage.removeItem(storageKey(agentId));
    } catch {
      // Ignore storage errors.
    }
  }

  function translateSwitchError(code, fallback) {
    if (root.Selector?.translateError) return root.Selector.translateError(code, fallback);
    return fallback || '切换失败';
  }

  function translateUnavailableStatus(data) {
    if (!data || !data.configured) return '这台机器没有配置 sing-box Clash API';
    if (root.Selector?.statusText) return root.Selector.statusText(data) || 'Clash API 当前不可用';
    if (data.status === 'auth_required') return '检测到 Clash API 鉴权；请移除 secret，404-probe 不读取密钥';
    if (data.status === 'not_detected') return '未检测到 sing-box Clash API';
    return 'Clash API 当前不可用';
  }

  function stateMessageFor(data) {
    if (!data) return '';
    switch (data.graph_state) {
      case 'agent_outdated':
        return 'Agent 需要升级到 v1.6.0 才能显示出站画布';
      case 'too_many':
        return '出站太多（超过 512 个），画布无法显示';
      case 'unavailable':
        return translateUnavailableStatus(data);
      case 'ok': {
        const nodes = data.graph?.nodes || [];
        if (!nodes.some(isGroupNode)) return '配置里没有 selector 或 urltest 分组';
        return '';
      }
      default:
        return translateUnavailableStatus(data);
    }
  }

  function bezierPath(x1, y1, x2, y2) {
    const dx = Math.max(48, Math.abs(x2 - x1) * 0.45);
    return `M ${x1} ${y1} C ${x1 + dx} ${y1}, ${x2 - dx} ${y2}, ${x2} ${y2}`;
  }

  function create({
    host,
    nav,
    read,
    fetcher = (...args) => root.fetch(...args),
    csrf = () => '',
    unauthorized = () => {},
    select = () => {},
    onSwitched = () => {},
    serverNow = () => Date.now(),
    storage = null,
    refreshMs = DEFAULT_REFRESH_MS,
    switchBudgetMs = DEFAULT_SWITCH_BUDGET_MS,
    switchPollMs = DEFAULT_SWITCH_POLL_MS,
  }) {
    const doc = host.ownerDocument;
    const getStorage = () => {
      if (storage !== null) return storage;
      try { return root.localStorage; } catch { return null; }
    };
    const now = () => {
      const s = typeof serverNow === 'function' ? serverNow() : null;
      return Number.isFinite(s) && s > 0 ? s : Date.now();
    };

    const el = (tag, className = '', text = '') => {
      const node = doc.createElement(tag);
      if (className) node.className = className;
      if (text !== '') node.textContent = text;
      return node;
    };
    const svgEl = (tag, attrs = {}) => {
      const node = doc.createElementNS(SVG_NS, tag);
      for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, String(v));
      return node;
    };

    const events = new AbortController();
    let agentsList = [];
    let navKey = '';
    let activeId = null;
    let loading = false;
    let loadError = '';
    let data = null;
    let layout = null;
    let savedY = new Map();
    let positions = new Map();
    let selectedGroup = null;
    let showAllCandidates = false;
    let panX = 0;
    let panY = 0;
    let zoom = 1;
    let switching = null; // { group, choice, controller }
    let toast = null; // { tone, text, kind }
    let toastTimer = null;
    let fetchController = null;
    let refreshTimer = null;
    let lastLoadedAt = 0;
    let wireDrag = null;
    let nodeDrag = null;
    let panDrag = null;
    let suppressNextHeaderClick = false;
    let svgBoundsW = 800;
    let svgBoundsH = 500;

    // Static page shell created once inside host.
    const pageHead = el('header', 'ob-head');
    const titleGroup = el('div', 'ob-title-group');
    const titleEl = el('h2', 'ob-title');
    const subtitleEl = el('p', 'ob-subtitle');
    titleGroup.append(titleEl, subtitleEl);

    const toolbar = el('div', 'ob-toolbar');
    const zoomGroup = el('div', 'ob-zoom-group');
    zoomGroup.setAttribute('role', 'group');
    zoomGroup.setAttribute('aria-label', '缩放画布');
    const zoomOutBtn = el('button', 'ob-zoom-btn', '−');
    zoomOutBtn.type = 'button';
    zoomOutBtn.setAttribute('aria-label', '缩小');
    const zoomLabelBtn = el('button', 'ob-zoom-label', '100%');
    zoomLabelBtn.type = 'button';
    zoomLabelBtn.setAttribute('aria-label', '重置缩放到 100%');
    const zoomInBtn = el('button', 'ob-zoom-btn', '+');
    zoomInBtn.type = 'button';
    zoomInBtn.setAttribute('aria-label', '放大');
    zoomGroup.append(zoomOutBtn, zoomLabelBtn, zoomInBtn);

    const candidatesBtn = el('button', 'ob-btn', '显示全部候选连线');
    candidatesBtn.type = 'button';
    candidatesBtn.setAttribute('aria-pressed', 'false');

    const resetBtn = el('button', 'ob-btn', '重置布局');
    resetBtn.type = 'button';

    toolbar.append(zoomGroup, candidatesBtn, resetBtn);
    pageHead.append(titleGroup, toolbar);

    const staleBanner = el('div', 'ob-stale-banner');
    staleBanner.setAttribute('role', 'status');
    staleBanner.hidden = true;

    const bodyGrid = el('div', 'ob-body');

    const stageWrap = el('div', 'ob-stage-wrap');
    const stage = el('div', 'ob-stage');
    stage.setAttribute('role', 'region');
    stage.setAttribute('aria-label', '出站拓扑画布');

    const world = el('div', 'ob-world');
    const edgesSvg = svgEl('svg', {class: 'ob-edges', 'aria-hidden': 'true'});
    const nodesLayer = el('div', 'ob-nodes');
    world.append(edgesSvg, nodesLayer);

    const stateBox = el('div', 'ob-state-box');
    stateBox.setAttribute('role', 'status');
    stateBox.hidden = true;

    const toastEl = el('div', 'ob-toast');
    toastEl.setAttribute('role', 'status');
    toastEl.setAttribute('aria-live', 'polite');
    toastEl.hidden = true;

    stage.append(world, stateBox, toastEl);
    stageWrap.append(stage);

    // Right sidebar: legend + operation guide.
    const aside = el('aside', 'ob-aside');
    aside.setAttribute('aria-label', '图例与操作说明');

    const legendSec = el('section', 'ob-aside-card');
    legendSec.append(el('h3', '', '图例'));
    const legendList = el('ul', 'ob-legend-list');
    const addLegendNode = (badgeText, badgeKind, desc) => {
      const li = el('li', 'ob-legend-item');
      const badge = el('span', `ob-node-badge ob-badge-${badgeKind}`, badgeText);
      const label = el('span', 'ob-legend-text', desc);
      li.append(badge, label);
      legendList.append(li);
    };
    addLegendNode('selector', 'selector', '手动切换分组');
    addLegendNode('urltest', 'urltest', '自动测速分组（只读）');
    addLegendNode('出口', 'exit', '出站节点');

    const addLegendLine = (lineKind, desc) => {
      const li = el('li', 'ob-legend-item');
      const lineSvg = svgEl('svg', {class: 'ob-legend-line', viewBox: '0 0 32 10', 'aria-hidden': 'true'});
      lineSvg.append(svgEl('line', {x1: 1, y1: 5, x2: 31, y2: 5, class: `ob-edge-${lineKind}`}));
      const label = el('span', 'ob-legend-text', desc);
      li.append(lineSvg, label);
      legendList.append(li);
    };
    addLegendLine('current', '当前选择');
    addLegendLine('candidate', '候选出站（仅 selector）');
    addLegendLine('switching', '正在切换');
    legendSec.append(legendList);

    const helpSec = el('section', 'ob-aside-card');
    helpSec.append(el('h3', '', '操作说明'));
    const helpList = el('ul', 'ob-help-list');
    const helpItems = [
      ['点选路径', '点击分组标题，高亮当前路径并查看候选连线；再点一次或点空白处取消。'],
      ['点击切换', '点击 selector 分组的成员行，直接切换到该出站。'],
      ['拖线切换', '按住 selector 行尾圆点插槽拖出连线，松开在成员节点上即可切换；按 Esc 取消。'],
      ['调整布局', '按住节点标题在本列内上下拖动，位置自动保存；“重置布局”恢复默认。'],
      ['平移缩放', '按住空白处拖动平移；Ctrl + 滚轮或右上角按钮缩放（50%–200%）。'],
    ];
    for (const [headText, descText] of helpItems) {
      const li = el('li', 'ob-help-item');
      const strong = el('strong', '', headText);
      const span = el('span', '', descText);
      li.append(strong, span);
      helpList.append(li);
    }
    helpSec.append(helpList);
    aside.append(legendSec, helpSec);

    bodyGrid.append(stageWrap, aside);
    host.replaceChildren(pageHead, staleBanner, bodyGrid);

    // Indexed caches for fast incremental updates and smooth 300-node drag/zoom.
    const nodeEls = new Map();       // name -> HTMLElement
    const nodeSubEls = new Map();    // name -> HTMLElement (.ob-node-sub)
    const nodeHeights = new Map();   // name -> number
    const nodeWidths = new Map();    // name -> number
    const headMidY = new Map();      // name -> number
    const rowEls = new Map();        // `${group}\0${choice}` -> { button, port, meta, dot }
    const portOffsets = new Map();   // `${group}\0${choice}` -> { dx, dy }
    const edgeByKey = new Map();     // `${from}\0${to}` -> edge
    const edgePaths = new Map();     // `${from}\0${to}` -> SVGPathElement
    const edgeState = new Map();     // `${from}\0${to}` -> { visible, kind, dimmed }
    const edgesByFrom = new Map();   // groupName -> Edge[]
    const edgesByTo = new Map();     // targetName -> Edge[]
    const urltestRefs = new Map();   // targetName -> Array<{ group, choice }>
    let dimmedNodes = new Set();     // currently .is-dimmed node names
    let selectedNodeName = null;     // currently .is-selected node name
    let dragPathEl = null;

    function clearCaches() {
      nodeEls.clear();
      nodeSubEls.clear();
      nodeHeights.clear();
      nodeWidths.clear();
      headMidY.clear();
      rowEls.clear();
      portOffsets.clear();
      edgeByKey.clear();
      edgePaths.clear();
      edgeState.clear();
      edgesByFrom.clear();
      edgesByTo.clear();
      urltestRefs.clear();
      dimmedNodes.clear();
      selectedNodeName = null;
      dragPathEl = null;
    }

    function activeAgentName() {
      const found = agentsList.find(a => a.agent_id === activeId);
      return found?.name || activeId || '';
    }

    function renderNav() {
      if (!nav) return;
      const sorted = [...agentsList].sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'));
      const key = JSON.stringify([activeId, sorted.map(a => [a.agent_id, a.name, a.badge?.text || '', a.badge?.tone || ''])]);
      if (key === navKey) return;
      navKey = key;
      const frag = doc.createDocumentFragment();
      for (const item of sorted) {
        const btn = el('button', 'panel-item ob-machine-nav');
        btn.type = 'button';
        btn.dataset.obAgent = item.agent_id;
        if (activeId === item.agent_id) btn.setAttribute('aria-current', 'page');
        const nameSpan = el('span', 'ob-nav-name', item.name);
        nameSpan.title = item.name;
        btn.append(nameSpan);
        if (item.badge) {
          const tag = el('small', 'ob-nav-tag', item.badge.text);
          tag.dataset.tone = item.badge.tone;
          btn.append(tag);
        }
        frag.append(btn);
      }
      nav.replaceChildren(frag);
    }

    function updateAgents(map) {
      agentsList = [...map.values()]
        .filter(a => !a.revoked)
        .map(a => ({
          agent_id: a.agent_id,
          name: a.name || a.state?.hostname || a.agent_id,
          version: a.version || '',
          outbounds: a.outbounds || null,
          badge: navBadge(a),
        }));
      renderNav();
      if (activeId) updateHeader();
    }

    function setToast(tone, text, {autoHideMs = 0, kind = ''} = {}) {
      clearTimeout(toastTimer);
      toastTimer = null;
      if (!text) {
        toast = null;
        toastEl.hidden = true;
        delete toastEl.dataset.tone;
        toastEl.replaceChildren();
        return;
      }
      toast = {tone, text, kind};
      toastEl.hidden = false;
      toastEl.dataset.tone = tone;
      toastEl.setAttribute('role', tone === 'error' ? 'alert' : 'status');
      const msgSpan = el('span', 'ob-toast-text', text);
      toastEl.replaceChildren(msgSpan);
      if (tone === 'error' || tone === 'warning') {
        const dismiss = el('button', 'ob-toast-close', '×');
        dismiss.type = 'button';
        dismiss.setAttribute('aria-label', '关闭提示');
        dismiss.addEventListener('click', () => setToast('', ''));
        toastEl.append(dismiss);
      }
      if (autoHideMs > 0) {
        const currentToast = toast;
        toastTimer = setTimeout(() => {
          if (toast === currentToast) setToast('', '');
        }, autoHideMs);
      }
    }

    const setTextIfChanged = (node, value) => {
      if (node.textContent !== value) node.textContent = value;
    };

    function updateHeader() {
      setTextIfChanged(titleEl, `${activeAgentName()} · 出站画布`);
      const ts = data?.updated_at ?? data?.checked_at ?? null;
      if (data && data.graph_state === 'ok' && layout?.hasGroups) {
        const ago = ts ? formatAgo(ts, now()) : '';
        const orderLabel = data.order_source === 'config' ? '顺序按配置文件' : '顺序按名称';
        setTextIfChanged(subtitleEl, ago ? `当前选择更新于 ${ago} · ${orderLabel}` : orderLabel);
      } else {
        setTextIfChanged(subtitleEl, 'sing-box 出站拓扑与切换');
      }
      const isStale = Boolean(data && data.graph_state === 'ok' && layout?.hasGroups && data.stale);
      staleBanner.hidden = !isStale;
      if (isStale) {
        const ago = ts ? formatAgo(ts, now()) : '未知时间前';
        setTextIfChanged(staleBanner, `数据已过期，最后更新于 ${ago}`);
      } else {
        setTextIfChanged(staleBanner, '');
      }
      const interactive = Boolean(data && data.graph_state === 'ok' && layout?.hasGroups);
      candidatesBtn.disabled = !interactive;
      resetBtn.disabled = !interactive;
      zoomOutBtn.disabled = !interactive || zoom <= MIN_ZOOM + 1e-6;
      zoomInBtn.disabled = !interactive || zoom >= MAX_ZOOM - 1e-6;
      zoomLabelBtn.disabled = !interactive;
      setTextIfChanged(zoomLabelBtn, `${Math.round(zoom * 100)}%`);
      candidatesBtn.setAttribute('aria-pressed', String(showAllCandidates));
    }

    function applyTransform() {
      world.style.transform = `translate(${panX}px, ${panY}px) scale(${zoom})`;
      stage.style.backgroundPosition = `${panX}px ${panY}px`;
      const gridStep = Math.max(10, Math.round(24 * zoom));
      stage.style.backgroundSize = `${gridStep}px ${gridStep}px`;
      updateHeader();
    }

    function setZoom(next, anchorClientX = null, anchorClientY = null) {
      const clamped = Math.round(Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, next)) * 10) / 10;
      if (Math.abs(clamped - zoom) < 1e-6) return;
      const rect = stage.getBoundingClientRect();
      const cx = anchorClientX != null ? anchorClientX - rect.left : rect.width / 2;
      const cy = anchorClientY != null ? anchorClientY - rect.top : rect.height / 2;
      const wx = (cx - panX) / zoom;
      const wy = (cy - panY) / zoom;
      zoom = clamped;
      panX = cx - wx * zoom;
      panY = cy - wy * zoom;
      applyTransform();
    }

    function clientToWorld(clientX, clientY) {
      const rect = stage.getBoundingClientRect();
      return {
        x: (clientX - rect.left - panX) / zoom,
        y: (clientY - rect.top - panY) / zoom,
      };
    }

    function showStateBox(message, isError = false, retry = false) {
      stateBox.hidden = false;
      stateBox.dataset.tone = isError ? 'error' : 'info';
      const p = el('p', 'ob-state-text', message);
      if (retry) {
        const btn = el('button', 'ob-btn', '重试');
        btn.type = 'button';
        btn.addEventListener('click', () => void load(true));
        stateBox.replaceChildren(p, btn);
      } else {
        stateBox.replaceChildren(p);
      }
      nodesLayer.replaceChildren();
      edgesSvg.replaceChildren();
      clearCaches();
    }

    function computeSelectedPath() {
      if (!selectedGroup || !layout?.nodes.has(selectedGroup)) return null;
      const pathNodes = new Set();
      const pathEdges = new Set();
      let cur = selectedGroup;
      while (cur && !pathNodes.has(cur)) {
        pathNodes.add(cur);
        const node = layout.nodes.get(cur);
        if (!isGroupNode(node) || !node.current) break;
        const next = node.current;
        const key = `${cur}\0${next}`;
        if (!layout.nodes.has(next) || layout.backEdges.has(key)) break;
        pathEdges.add(key);
        cur = next;
      }
      return {pathNodes, pathEdges};
    }

    function updateSingleRow(groupNode, choice) {
      const entry = rowEls.get(`${groupNode.name}\0${choice}`);
      if (!entry) return;
      const stale = Boolean(data?.stale);
      const canSwitch = !stale && !switching && Boolean(csrf());
      const isCurrent = groupNode.current === choice;
      const isRowSwitching = Boolean(switching && switching.group === groupNode.name && switching.choice === choice);
      entry.button.classList.toggle('is-current', isCurrent);
      entry.button.classList.toggle('is-switching', isRowSwitching);
      if (groupNode.type === 'selector') {
        entry.button.disabled = Boolean(stale || switching);
        setTextIfChanged(entry.meta, isRowSwitching ? '切换中…' : isCurrent ? '当前' : '');
        if (entry.port) entry.port.classList.toggle('is-disabled', !canSwitch);
      } else {
        entry.button.disabled = true;
        const target = layout.nodes.get(choice);
        const delay = formatDelay(target);
        const parts = [];
        if (delay) parts.push(delay);
        if (isCurrent) parts.push('当前');
        setTextIfChanged(entry.meta, parts.join(' · '));
      }
    }

    function updateAllSelectorDisabled() {
      if (!layout?.hasGroups) return;
      const stale = Boolean(data?.stale);
      const canSwitch = !stale && !switching && Boolean(csrf());
      const disabled = Boolean(stale || switching);
      for (const node of layout.nodes.values()) {
        if (node.type !== 'selector') continue;
        for (const choice of node.choices || []) {
          const entry = rowEls.get(`${node.name}\0${choice}`);
          if (!entry) continue;
          if (entry.button.disabled !== disabled) entry.button.disabled = disabled;
          if (entry.port) entry.port.classList.toggle('is-disabled', !canSwitch);
        }
      }
    }

    function updateSingleEdgeVisual(edge, sel, dragTargets) {
      const key = `${edge.from}\0${edge.to}`;
      const pathEl = edgePaths.get(key);
      if (!pathEl) return;
      const isSwitchEdge = Boolean(switching && switching.group === edge.from && switching.choice === edge.to);
      const showCandidate = edge.groupType === 'selector' && !edge.isCurrent && (showAllCandidates || selectedGroup === edge.from);
      const visible = edge.isCurrent || isSwitchEdge || showCandidate;
      let kind = 'candidate';
      if (isSwitchEdge) kind = 'switching';
      else if (edge.isCurrent) kind = 'current';
      let dimmed = false;
      if (dragTargets) {
        dimmed = true;
      } else if (sel) {
        const isSelCandidate = kind === 'candidate' && edge.from === selectedGroup;
        const isOnPath = sel.pathEdges.has(key);
        dimmed = !isOnPath && !isSelCandidate && kind !== 'switching';
      }

      const prev = edgeState.get(key);
      if (prev && prev.visible === visible && prev.kind === kind && prev.dimmed === dimmed) return;
      edgeState.set(key, {visible, kind, dimmed});
      if (!prev || prev.visible !== visible) {
        pathEl.style.display = visible ? '' : 'none';
      }
      if (!prev || prev.kind !== kind || prev.dimmed !== dimmed) {
        pathEl.setAttribute('class', `ob-edge ob-edge-${kind}${dimmed ? ' is-dimmed' : ''}`);
      }
      if ((kind === 'current' || kind === 'switching') && (!prev || prev.kind !== kind)) {
        edgesSvg.append(pathEl);
      }
    }

    function syncSelectionNodes(sel, dragTargets) {
      if (selectedNodeName !== selectedGroup) {
        if (selectedNodeName) nodeEls.get(selectedNodeName)?.classList.remove('is-selected');
        if (selectedGroup) nodeEls.get(selectedGroup)?.classList.add('is-selected');
        selectedNodeName = selectedGroup;
      }
      if (dragTargets) {
        if (dimmedNodes.size) {
          for (const name of dimmedNodes) nodeEls.get(name)?.classList.remove('is-dimmed');
          dimmedNodes.clear();
        }
        for (const [name, nodeEl] of nodeEls) {
          const isTarget = dragTargets.has(name);
          nodeEl.classList.toggle('is-drop-target', isTarget);
          nodeEl.classList.toggle('is-drag-dimmed', !isTarget && name !== wireDrag.group);
        }
        return;
      }
      // Clear any lingering wire-drag classes only when coming out of drag.
      const nextDimmed = new Set();
      if (sel) {
        for (const name of nodeEls.keys()) {
          if (!sel.pathNodes.has(name)) nextDimmed.add(name);
        }
      }
      for (const name of dimmedNodes) {
        if (!nextDimmed.has(name)) nodeEls.get(name)?.classList.remove('is-dimmed');
      }
      for (const name of nextDimmed) {
        if (!dimmedNodes.has(name)) nodeEls.get(name)?.classList.add('is-dimmed');
      }
      dimmedNodes = nextDimmed;
    }

    function clearWireDragNodeClasses() {
      for (const nodeEl of nodeEls.values()) {
        nodeEl.classList.remove('is-drop-target', 'is-drop-hover', 'is-drag-dimmed');
      }
    }

    function updateHighlights({edgesToUpdate = null} = {}) {
      if (!layout?.hasGroups) return;
      const sel = computeSelectedPath();
      const dragTargets = wireDrag ? wireDrag.validTargets : null;
      syncSelectionNodes(sel, dragTargets);
      const list = edgesToUpdate || layout.edges;
      for (const edge of list) {
        updateSingleEdgeVisual(edge, sel, dragTargets);
      }
    }

    function updateHighlightsAndRows() {
      if (!layout?.hasGroups) return;
      for (const node of layout.nodes.values()) {
        if (!isGroupNode(node)) continue;
        for (const choice of node.choices || []) {
          updateSingleRow(node, choice);
        }
      }
      updateHighlights();
    }

    function getPortWorldCoords(groupName, choiceName) {
      const pos = positions.get(groupName);
      if (!pos) return null;
      const offset = portOffsets.get(`${groupName}\0${choiceName}`);
      if (offset) return {x: pos.x + offset.dx, y: pos.y + offset.dy};
      return null;
    }

    function getTargetWorldCoords(targetName) {
      const pos = positions.get(targetName);
      if (!pos) return null;
      const midY = headMidY.get(targetName) ?? 24;
      return {x: pos.x, y: pos.y + midY};
    }

    function updateEdgePath(edge) {
      const key = `${edge.from}\0${edge.to}`;
      const pathEl = edgePaths.get(key);
      if (!pathEl) return;
      const start = getPortWorldCoords(edge.from, edge.to);
      const end = getTargetWorldCoords(edge.to);
      if (!start || !end) return;
      pathEl.setAttribute('d', bezierPath(start.x, start.y, end.x, end.y));
    }

    function ensureSvgBounds(minW, minH) {
      const nextW = Math.ceil(Math.max(svgBoundsW, minW));
      const nextH = Math.ceil(Math.max(svgBoundsH, minH));
      if (nextW !== svgBoundsW || nextH !== svgBoundsH) {
        svgBoundsW = nextW;
        svgBoundsH = nextH;
        edgesSvg.setAttribute('width', String(svgBoundsW));
        edgesSvg.setAttribute('height', String(svgBoundsH));
        edgesSvg.setAttribute('viewBox', `0 0 ${svgBoundsW} ${svgBoundsH}`);
      }
    }

    function updateAllEdgeGeometry() {
      if (!layout?.hasGroups) return;
      let maxX = 800;
      let maxY = 500;
      for (const [name, pos] of positions) {
        const w = nodeWidths.get(name) || NODE_WIDTH;
        const h = nodeHeights.get(name) || 88;
        maxX = Math.max(maxX, pos.x + w + PAD_X);
        maxY = Math.max(maxY, pos.y + h + PAD_Y);
      }
      svgBoundsW = Math.ceil(maxX);
      svgBoundsH = Math.ceil(maxY);
      edgesSvg.setAttribute('width', String(svgBoundsW));
      edgesSvg.setAttribute('height', String(svgBoundsH));
      edgesSvg.setAttribute('viewBox', `0 0 ${svgBoundsW} ${svgBoundsH}`);

      for (const edge of layout.edges) {
        updateEdgePath(edge);
      }
    }

    // Fast path for node dragging: ZERO DOM reads, updates only incident edges.
    function updateEdgesForNode(nodeName) {
      const pos = positions.get(nodeName);
      if (pos) {
        const w = nodeWidths.get(nodeName) || NODE_WIDTH;
        const h = nodeHeights.get(nodeName) || 88;
        ensureSvgBounds(pos.x + w + PAD_X, pos.y + h + PAD_Y);
      }
      const outEdges = edgesByFrom.get(nodeName);
      if (outEdges) {
        for (const edge of outEdges) updateEdgePath(edge);
      }
      const inEdges = edgesByTo.get(nodeName);
      if (inEdges) {
        for (const edge of inEdges) updateEdgePath(edge);
      }
    }

    function exitSubtitleText(node) {
      const delay = formatDelay(node);
      return delay ? `${node.type || 'outbound'} · ${delay}` : (node.type || 'outbound');
    }

    // Incremental update when graph topology is unchanged: mutates ONLY changed
    // group currents, delay labels, stale state, and affected edges/selection.
    function applyIncrementalUpdate(nextData, nextByName) {
      const prevStale = Boolean(data?.stale);
      const nextStale = Boolean(nextData?.stale);
      const changedGroups = [];
      const changedDelayNodes = [];

      for (const [name, prevNode] of layout.nodes) {
        const nextNode = nextByName.get(name);
        if (!nextNode) continue;
        if (prevNode.delay_ms !== nextNode.delay_ms) {
          prevNode.delay_ms = nextNode.delay_ms;
          changedDelayNodes.push(prevNode);
        }
        if (isGroupNode(prevNode) && prevNode.current !== nextNode.current) {
          const prevCurrent = prevNode.current;
          prevNode.current = nextNode.current;
          changedGroups.push({node: prevNode, prevCurrent, nextCurrent: nextNode.current});
        }
      }

      data = nextData;

      if (prevStale !== nextStale) {
        updateAllSelectorDisabled();
      }

      const affectedEdges = [];
      for (const {node, prevCurrent, nextCurrent} of changedGroups) {
        if (prevCurrent) {
          const prevEdge = edgeByKey.get(`${node.name}\0${prevCurrent}`);
          if (prevEdge) {
            prevEdge.isCurrent = false;
            affectedEdges.push(prevEdge);
          }
          updateSingleRow(node, prevCurrent);
        }
        if (nextCurrent) {
          const nextEdge = edgeByKey.get(`${node.name}\0${nextCurrent}`);
          if (nextEdge) {
            nextEdge.isCurrent = true;
            affectedEdges.push(nextEdge);
          }
          updateSingleRow(node, nextCurrent);
        }
      }

      for (const node of changedDelayNodes) {
        if (!isGroupNode(node)) {
          const sub = nodeSubEls.get(node.name);
          if (sub) setTextIfChanged(sub, exitSubtitleText(node));
        }
        const refs = urltestRefs.get(node.name);
        if (refs) {
          for (const {group, choice} of refs) {
            const groupNode = layout.nodes.get(group);
            if (groupNode) updateSingleRow(groupNode, choice);
          }
        }
      }

      if (changedGroups.length) {
        const sel = computeSelectedPath();
        const dragTargets = wireDrag ? wireDrag.validTargets : null;
        if (selectedGroup) {
          // Selection path may have changed: diff nodes + edges along old/new paths.
          const oldPathEdges = new Set();
          for (const [key, st] of edgeState) {
            if (!st.dimmed && st.kind === 'current') oldPathEdges.add(key);
          }
          syncSelectionNodes(sel, dragTargets);
          const toRefresh = new Set(affectedEdges);
          for (const key of oldPathEdges) {
            const e = edgeByKey.get(key);
            if (e) toRefresh.add(e);
          }
          if (sel) {
            for (const key of sel.pathEdges) {
              const e = edgeByKey.get(key);
              if (e) toRefresh.add(e);
            }
          }
          for (const e of toRefresh) updateSingleEdgeVisual(e, sel, dragTargets);
        } else {
          for (const e of affectedEdges) updateSingleEdgeVisual(e, sel, dragTargets);
        }
      }

      updateHeader();
    }

    function renderGraph({preservePositions = false} = {}) {
      if (!activeId) return;
      if (loading && !data) {
        showStateBox('正在读取出站画布…');
        updateHeader();
        return;
      }
      if (loadError && !data) {
        showStateBox(`读取出站画布失败：${loadError}`, true, true);
        updateHeader();
        return;
      }
      const msg = stateMessageFor(data);
      if (msg) {
        if (data?.graph_state === 'ok' && Array.isArray(data.graph?.nodes)) clearSavedLayout(getStorage(), activeId);
        layout = null;
        selectedGroup = null;
        positions = new Map();
        showStateBox(msg);
        updateHeader();
        return;
      }

      const prevPositions = preservePositions ? positions : null;
      layout = computeLayout(data.graph);
      if (!layout.hasGroups) {
        clearSavedLayout(getStorage(), activeId);
        selectedGroup = null;
        positions = new Map();
        showStateBox('配置里没有 selector 或 urltest 分组');
        updateHeader();
        return;
      }
      if (selectedGroup && !layout.nodes.has(selectedGroup)) selectedGroup = null;

      stateBox.hidden = true;
      savedY = readSavedLayout(getStorage(), activeId, new Set(layout.nodes.keys()));
      clearCaches();

      const nodesFrag = doc.createDocumentFragment();
      for (let c = 0; c < layout.columns.length; c++) {
        for (const node of layout.columns[c]) {
          const card = el('article', 'ob-node');
          card.dataset.nodeName = node.name;
          card.dataset.nodeType = node.type;
          card.dataset.col = String(c);
          card.style.width = `${NODE_WIDTH}px`;

          const head = el('div', 'ob-node-head');
          if (c > 0) {
            const inPort = el('span', 'ob-in-port');
            inPort.setAttribute('aria-hidden', 'true');
            head.append(inPort);
          }

          const headText = el('div', 'ob-node-head-text');
          const nameEl = el('div', 'ob-node-title', node.name);
          nameEl.title = node.name;
          const subEl = el('div', 'ob-node-sub');
          if (node.type === 'selector') {
            subEl.textContent = `手动切换 · ${(node.choices || []).length} 项`;
          } else if (node.type === 'urltest') {
            subEl.textContent = `自动测速 · ${(node.choices || []).length} 项`;
          } else {
            subEl.textContent = exitSubtitleText(node);
          }
          headText.append(nameEl, subEl);
          nodeSubEls.set(node.name, subEl);

          const badgeKind = node.type === 'selector' ? 'selector' : node.type === 'urltest' ? 'urltest' : 'exit';
          const badgeLabel = badgeKind === 'exit' ? '出口' : badgeKind;
          const badge = el('span', `ob-node-badge ob-badge-${badgeKind}`, badgeLabel);

          head.append(headText, badge);
          if (isGroupNode(node)) {
            head.classList.add('is-group-head');
            head.setAttribute('tabindex', '0');
            head.setAttribute('role', 'button');
            head.setAttribute('aria-label', `选中分组 ${node.name}`);
          }
          card.append(head);

          if (isGroupNode(node)) {
            const rowsWrap = el('div', 'ob-node-rows');
            for (const choice of node.choices || []) {
              const btn = el('button', 'ob-row');
              btn.type = 'button';
              btn.dataset.group = node.name;
              btn.dataset.choice = choice;
              if (node.type === 'urltest') {
                btn.classList.add('ob-row-urltest');
                let refs = urltestRefs.get(choice);
                if (!refs) { refs = []; urltestRefs.set(choice, refs); }
                refs.push({group: node.name, choice});
              }

              const dot = el('span', 'ob-row-dot');
              dot.setAttribute('aria-hidden', 'true');
              const label = el('span', 'ob-row-name', choice);
              label.title = choice;
              const meta = el('span', 'ob-row-meta');
              btn.append(dot, label, meta);

              let port = null;
              if (node.type === 'selector') {
                port = el('span', 'ob-row-port');
                port.dataset.portGroup = node.name;
                port.dataset.portChoice = choice;
                port.title = '拖出连线到目标节点以切换';
                port.setAttribute('aria-hidden', 'true');
                btn.append(port);
              }
              rowsWrap.append(btn);
              rowEls.set(`${node.name}\0${choice}`, {button: btn, port, meta, dot});
            }
            card.append(rowsWrap);
          }

          nodesFrag.append(card);
          nodeEls.set(node.name, card);
        }
      }
      nodesLayer.replaceChildren(nodesFrag);

      // Single batched DOM read pass: measure node heights, widths, header midpoints,
      // and row port offsets BEFORE writing any left/top styles.
      for (const [name, nodeEl] of nodeEls) {
        const w = nodeEl.offsetWidth || NODE_WIDTH;
        const h = nodeEl.offsetHeight || 88;
        nodeWidths.set(name, w);
        nodeHeights.set(name, h);
        const head = nodeEl.firstElementChild;
        headMidY.set(name, head ? head.offsetHeight / 2 : 24);
      }
      for (const [key, entry] of rowEls) {
        const btn = entry.button;
        const port = entry.port;
        if (port) {
          portOffsets.set(key, {
            dx: btn.offsetLeft + port.offsetLeft + port.offsetWidth / 2,
            dy: btn.offsetTop + port.offsetTop + port.offsetHeight / 2,
          });
        } else {
          const groupName = key.slice(0, key.indexOf('\0'));
          portOffsets.set(key, {
            dx: nodeWidths.get(groupName) || NODE_WIDTH,
            dy: btn.offsetTop + btn.offsetHeight / 2,
          });
        }
      }

      // Single batched write pass: position all nodes.
      positions = resolvePositions(layout, nodeHeights, savedY, prevPositions);
      for (const [name, pos] of positions) {
        const nodeEl = nodeEls.get(name);
        if (!nodeEl) continue;
        nodeEl.style.left = `${pos.x}px`;
        nodeEl.style.top = `${pos.y}px`;
      }

      // Build SVG edge paths & indexes (candidates first, current on top).
      const svgFrag = doc.createDocumentFragment();
      const sortedEdges = [...layout.edges].sort((a, b) => Number(a.isCurrent) - Number(b.isCurrent));
      for (const edge of sortedEdges) {
        const key = `${edge.from}\0${edge.to}`;
        edgeByKey.set(key, edge);
        let outList = edgesByFrom.get(edge.from);
        if (!outList) { outList = []; edgesByFrom.set(edge.from, outList); }
        outList.push(edge);
        let inList = edgesByTo.get(edge.to);
        if (!inList) { inList = []; edgesByTo.set(edge.to, inList); }
        inList.push(edge);

        const p = svgEl('path', {
          class: `ob-edge ob-edge-${edge.isCurrent ? 'current' : 'candidate'}`,
          'data-from': edge.from,
          'data-to': edge.to,
        });
        svgFrag.append(p);
        edgePaths.set(key, p);
      }
      edgesSvg.replaceChildren(svgFrag);

      updateHighlightsAndRows();
      updateAllEdgeGeometry();
      applyTransform();
    }

    async function fetchGraph(agentId, signal) {
      return read(`/api/v1/web/agents/${encodeURIComponent(agentId)}/outbound-graph`, signal);
    }

    function applyFetchedData(next, {forcePaint = false} = {}) {
      lastLoadedAt = Date.now();
      loading = false;
      loadError = '';
      if (toast?.kind === 'refresh-failed' || (toast?.kind === 'switch-unknown' && next?.graph_state === 'ok')) {
        setToast('', '');
      }
      if (!forcePaint && data && data.graph_state === 'ok' && next?.graph_state === 'ok' && layout?.hasGroups) {
        const nextByName = sameTopology(layout, next.graph);
        if (nextByName) {
          applyIncrementalUpdate(next, nextByName);
          return;
        }
      }
      const hadGraph = Boolean(layout?.hasGroups && data?.graph_state === 'ok' && next?.graph_state === 'ok');
      data = next;
      renderGraph({preservePositions: hadGraph && !forcePaint});
    }

    async function load(forcePaint = false) {
      if (!activeId) return;
      const targetId = activeId;
      fetchController?.abort();
      const controller = new AbortController();
      fetchController = controller;
      if (!data) {
        loading = true;
        loadError = '';
        renderGraph();
      }
      try {
        const next = await fetchGraph(targetId, controller.signal);
        if (controller !== fetchController || targetId !== activeId || controller.signal.aborted) return;
        applyFetchedData(next, {forcePaint});
      } catch (error) {
        if (controller !== fetchController || targetId !== activeId || controller.signal.aborted || error?.name === 'AbortError') return;
        loading = false;
        if (!data) {
          loadError = error?.message || '请求失败';
          renderGraph();
        }
      }
    }

    // Separate follow-up refresh after a confirmed successful switch.
    // Never misreports a refresh error as a switch failure.
    async function refreshAfterConfirmedSwitch(targetId, groupName, expectedCurrent) {
      fetchController?.abort();
      const controller = new AbortController();
      fetchController = controller;
      const wait = ms => new Promise((resolve, reject) => {
        if (controller.signal.aborted) { reject(Object.assign(new Error('aborted'), {name: 'AbortError'})); return; }
        const t = setTimeout(done, ms);
        function done() { clearTimeout(t); controller.signal.removeEventListener('abort', onAbort); resolve(); }
        function onAbort() { clearTimeout(t); reject(Object.assign(new Error('aborted'), {name: 'AbortError'})); }
        controller.signal.addEventListener('abort', onAbort, {once: true});
      });
      try {
        for (let attempt = 0; attempt < 5; attempt++) {
          const latest = await fetchGraph(targetId, controller.signal);
          if (controller !== fetchController || targetId !== activeId || controller.signal.aborted) return;
          const updatedGroup = latest?.graph?.nodes?.find(n => n.name === groupName);
          if (updatedGroup?.current === expectedCurrent) {
            applyFetchedData(latest);
            return;
          }
          if (attempt < 4) await wait(300);
        }
        throw new Error('画布尚未返回已确认的选择');
      } catch (error) {
        if (controller !== fetchController || targetId !== activeId || controller.signal.aborted || error?.name === 'AbortError') return;
        setToast('warning', '已切换，但刷新画布失败，30 秒后自动重试', {kind: 'refresh-failed'});
      }
    }

    async function triggerSwitch(groupName, choiceName) {
      if (!activeId || !layout?.hasGroups || !data || data.stale || switching) return false;
      const groupNode = layout.nodes.get(groupName);
      if (!groupNode || groupNode.type !== 'selector') return false;
      if (!(groupNode.choices || []).includes(choiceName) || groupNode.current === choiceName) return false;
      const token = csrf();
      if (!token) {
        setToast('error', '切换失败：等待安全会话（已保持原出站）', {kind: 'switch-error'});
        return false;
      }

      const targetId = activeId;
      const controller = new AbortController();
      const op = {group: groupName, choice: choiceName, controller};
      switching = op;
      setToast('info', `正在切换 ${groupName} → ${choiceName}…`, {kind: 'switching'});
      updateAllSelectorDisabled();
      updateSingleRow(groupNode, choiceName);
      const switchingEdge = edgeByKey.get(`${groupName}\0${choiceName}`);
      if (switchingEdge) updateHighlights({edgesToUpdate: [switchingEdge]});

      const deadline = Date.now() + switchBudgetMs;
      let rejectAbort;
      const aborted = new Promise((_, reject) => { rejectAbort = reject; });
      const onAbort = () => rejectAbort(Object.assign(new Error('操作已取消'), {name: 'AbortError'}));
      controller.signal.addEventListener('abort', onAbort, {once: true});
      const timer = setTimeout(() => {
        rejectAbort(Object.assign(new Error('切换等待超时'), {name: 'TimeoutError', definite: false}));
        controller.abort();
      }, switchBudgetMs);
      const bounded = p => Promise.race([p, aborted]);

      const wait = ms => bounded(new Promise(resolve => {
        const t = setTimeout(done, Math.min(ms, Math.max(0, deadline - Date.now())));
        function done() {
          clearTimeout(t);
          controller.signal.removeEventListener('abort', done);
          resolve();
        }
        controller.signal.addEventListener('abort', done, {once: true});
      }));

      async function request(path, options = {}) {
        if (controller.signal.aborted) throw Object.assign(new Error('操作已取消'), {name: 'AbortError'});
        const res = await bounded(fetcher(path, {cache: 'no-store', ...options, signal: controller.signal}));
        if (res.status === 401) {
          unauthorized();
          throw Object.assign(new Error('authentication required'), {name: 'AbortError'});
        }
        let body = null;
        try {
          body = await bounded(res.json());
        } catch {
          body = null;
        }
        if (!res.ok) {
          const isClientDefinitive = options.method === 'POST' && res.status >= 400 && res.status < 500;
          const msg = translateSwitchError(body?.error?.code, body?.error?.message || res.statusText);
          throw Object.assign(new Error(msg), {definite: isClientDefinitive});
        }
        if (!body || typeof body !== 'object') {
          throw Object.assign(new Error('无效响应'), {definite: false});
        }
        return body;
      }

      const requestID = root.crypto.randomUUID().replaceAll('-', '');
      let confirmedCurrent = null;
      let failureError = null;
      try {
        const accepted = await request(`/api/v1/web/agents/${encodeURIComponent(targetId)}/outbounds/switch`, {
          method: 'POST',
          headers: {'Content-Type': 'application/json', 'X-CSRF-Token': token},
          body: JSON.stringify({request_id: requestID, selector: groupName, choice: choiceName}),
        });
        const jobId = accepted?.job_id;
        if (!jobId) throw Object.assign(new Error('未取得任务编号'), {definite: false});

        let job;
        do {
          job = await request(`/api/v1/web/jobs/${encodeURIComponent(jobId)}`);
          if (['success', 'failed', 'expired'].includes(job.operation_status)) break;
          await wait(switchPollMs);
        } while (!controller.signal.aborted);

        if (job.operation_status === 'expired') {
          throw Object.assign(new Error('切换任务已过期（可能因暂停或超时）'), {definite: true});
        }
        if (job.operation_status !== 'success' || job.result?.success === false) {
          throw Object.assign(
            new Error(translateSwitchError(job.result?.error_category, job.result?.error_message || '切换失败')),
            {definite: true}
          );
        }
        const current = job.result?.measurement?.selector_switch?.current;
        if (job.result?.success !== true || current !== choiceName) {
          throw Object.assign(new Error('切换读回与目标不一致'), {definite: false});
        }
        confirmedCurrent = current;
      } catch (error) {
        failureError = error;
      } finally {
        clearTimeout(timer);
        controller.signal.removeEventListener('abort', onAbort);
      }

      if (switching !== op || targetId !== activeId) return false;
      switching = null;

      if (confirmedCurrent !== null) {
        // Task definitely succeeded: mark new choice locally immediately, show green toast,
        // and separately run canvas refresh (any refresh failure reports amber warning, not switch failure).
        const currentGroup = layout?.nodes.get(groupName);
        if (currentGroup) {
          const nextNodes = new Map(layout.nodes);
          const updatedGroup = {...currentGroup, current: confirmedCurrent};
          nextNodes.set(groupName, updatedGroup);
          const nextData = {
            ...data,
            graph: {
              ...data.graph,
              nodes: (data.graph?.nodes || []).map(n => (n.name === groupName ? {...n, current: confirmedCurrent} : n)),
            },
          };
          applyIncrementalUpdate(nextData, nextNodes);
        }
        updateAllSelectorDisabled();
        if (currentGroup) updateSingleRow(currentGroup, choiceName);
        if (switchingEdge) updateHighlights({edgesToUpdate: [switchingEdge]});
        setToast('success', `已切换 ${groupName} → ${confirmedCurrent}`, {autoHideMs: 3000, kind: 'switch-success'});
        onSwitched(targetId);
        void refreshAfterConfirmedSwitch(targetId, groupName, confirmedCurrent);
        return true;
      }

      // Restore visuals before reporting failure / unknown outcome.
      updateAllSelectorDisabled();
      updateSingleRow(groupNode, choiceName);
      if (switchingEdge) updateHighlights({edgesToUpdate: [switchingEdge]});

      if (failureError?.name === 'AbortError') return false;

      if (failureError?.definite) {
        setToast('error', `切换失败：${failureError.message || '切换失败'}（已保持原出站）`, {kind: 'switch-error'});
        void load(false);
      } else {
        setToast('warning', '切换结果未知，正在刷新确认…', {kind: 'switch-unknown'});
        void load(false);
      }
      return false;
    }

    function cancelWireDrag() {
      if (!wireDrag) return;
      wireDrag = null;
      if (dragPathEl) {
        dragPathEl.remove();
        dragPathEl = null;
      }
      stage.classList.remove('is-wire-dragging');
      clearWireDragNodeClasses();
      updateHighlights();
    }

    function hitTestNodeAt(clientX, clientY) {
      const elAt = doc.elementFromPoint(clientX, clientY);
      const fromDom = elAt?.closest?.('.ob-node');
      if (fromDom && nodesLayer.contains(fromDom)) return fromDom.dataset.nodeName;
      for (const [name, nodeEl] of nodeEls) {
        const r = nodeEl.getBoundingClientRect();
        if (clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom) {
          return name;
        }
      }
      return null;
    }

    // ---- Event Listeners ----

    nav?.addEventListener('click', e => {
      const btn = e.target.closest('[data-ob-agent]');
      if (!btn) return;
      select(btn.dataset.obAgent);
    }, {signal: events.signal});

    candidatesBtn.addEventListener('click', () => {
      showAllCandidates = !showAllCandidates;
      candidatesBtn.setAttribute('aria-pressed', String(showAllCandidates));
      updateHighlights();
    }, {signal: events.signal});

    resetBtn.addEventListener('click', () => {
      if (!activeId) return;
      clearSavedLayout(getStorage(), activeId);
      savedY = new Map();
      positions = new Map();
      panX = 0;
      panY = 0;
      zoom = 1;
      renderGraph({preservePositions: false});
    }, {signal: events.signal});

    zoomOutBtn.addEventListener('click', () => setZoom(zoom - ZOOM_STEP), {signal: events.signal});
    zoomInBtn.addEventListener('click', () => setZoom(zoom + ZOOM_STEP), {signal: events.signal});
    zoomLabelBtn.addEventListener('click', () => setZoom(1), {signal: events.signal});

    stage.addEventListener('wheel', e => {
      if (!e.ctrlKey && !e.metaKey) return;
      if (!layout?.hasGroups) return;
      e.preventDefault();
      setZoom(zoom + (e.deltaY < 0 ? ZOOM_STEP : -ZOOM_STEP), e.clientX, e.clientY);
    }, {passive: false, signal: events.signal});

    // Pointer down: wire drag > node drag > stage pan.
    stage.addEventListener('pointerdown', e => {
      if (e.button !== 0 || !layout?.hasGroups) return;
      if (e.target.closest('.ob-toast')) return;

      const port = e.target.closest('.ob-row-port');
      if (port) {
        e.preventDefault();
        e.stopPropagation();
        if (data?.stale || switching) return;
        const groupName = port.dataset.portGroup;
        const choiceName = port.dataset.portChoice;
        const groupNode = layout.nodes.get(groupName);
        if (!groupNode || groupNode.type !== 'selector') return;
        const start = getPortWorldCoords(groupName, choiceName);
        if (!start) return;
        const validTargets = new Set((groupNode.choices || []).filter(c => layout.nodes.has(c)));
        wireDrag = {
          group: groupName,
          startChoice: choiceName,
          startX: start.x,
          startY: start.y,
          validTargets,
        };
        dragPathEl = svgEl('path', {class: 'ob-edge ob-edge-drag'});
        const pt = clientToWorld(e.clientX, e.clientY);
        dragPathEl.setAttribute('d', bezierPath(start.x, start.y, pt.x, pt.y));
        edgesSvg.append(dragPathEl);
        stage.classList.add('is-wire-dragging');
        updateHighlights();
        return;
      }

      const head = e.target.closest('.ob-node-head');
      if (head) {
        const nodeEl = head.closest('.ob-node');
        const name = nodeEl?.dataset.nodeName;
        const pos = name ? positions.get(name) : null;
        if (!pos) return;
        e.stopPropagation();
        nodeDrag = {
          name,
          nodeEl,
          startClientY: e.clientY,
          startY: pos.y,
          moved: false,
        };
        return;
      }

      if (!e.target.closest('.ob-node')) {
        panDrag = {
          startClientX: e.clientX,
          startClientY: e.clientY,
          startPanX: panX,
          startPanY: panY,
          moved: false,
        };
      }
    }, {signal: events.signal});

    root.addEventListener('pointermove', e => {
      if (wireDrag && dragPathEl) {
        const pt = clientToWorld(e.clientX, e.clientY);
        dragPathEl.setAttribute('d', bezierPath(wireDrag.startX, wireDrag.startY, pt.x, pt.y));
        const hovered = hitTestNodeAt(e.clientX, e.clientY);
        for (const [name, nodeEl] of nodeEls) {
          nodeEl.classList.toggle('is-drop-hover', Boolean(hovered === name && wireDrag.validTargets.has(name)));
        }
        return;
      }
      if (nodeDrag) {
        const dyScreen = e.clientY - nodeDrag.startClientY;
        if (!nodeDrag.moved && Math.abs(dyScreen) >= DRAG_THRESHOLD) {
          nodeDrag.moved = true;
          nodeDrag.nodeEl.classList.add('is-dragging');
          stage.classList.add('is-node-dragging');
        }
        if (nodeDrag.moved) {
          const nextY = Math.max(8, nodeDrag.startY + dyScreen / zoom);
          const pos = positions.get(nodeDrag.name);
          if (pos) {
            pos.y = nextY;
            nodeDrag.nodeEl.style.top = `${nextY}px`;
            updateEdgesForNode(nodeDrag.name);
          }
        }
        return;
      }
      if (panDrag) {
        const dx = e.clientX - panDrag.startClientX;
        const dy = e.clientY - panDrag.startClientY;
        if (!panDrag.moved && Math.hypot(dx, dy) >= DRAG_THRESHOLD) {
          panDrag.moved = true;
          stage.classList.add('is-panning');
        }
        if (panDrag.moved) {
          panX = panDrag.startPanX + dx;
          panY = panDrag.startPanY + dy;
          applyTransform();
        }
      }
    }, {signal: events.signal});

    root.addEventListener('pointerup', e => {
      if (wireDrag) {
        const {group, validTargets} = wireDrag;
        const hit = hitTestNodeAt(e.clientX, e.clientY);
        cancelWireDrag();
        if (hit && validTargets.has(hit)) {
          void triggerSwitch(group, hit);
        }
        return;
      }
      if (nodeDrag) {
        const {name, nodeEl, moved} = nodeDrag;
        nodeDrag = null;
        nodeEl.classList.remove('is-dragging');
        stage.classList.remove('is-node-dragging');
        if (moved) {
          suppressNextHeaderClick = true;
          setTimeout(() => { suppressNextHeaderClick = false; }, 0);
          const pos = positions.get(name);
          if (pos && activeId) {
            // Save all nodes in the dragged column so untouched siblings stay pinned on reopen
            // while newly appeared nodes still append to the bottom of the column.
            const colNodes = layout?.columns?.[pos.col] || [];
            for (const colNode of colNodes) {
              const colPos = positions.get(colNode.name);
              if (colPos) savedY.set(colNode.name, Math.round(colPos.y));
            }
            savedY.set(name, Math.round(pos.y));
            writeSavedLayout(getStorage(), activeId, savedY);
          }
        }
        return;
      }
      if (panDrag) {
        const wasPan = panDrag.moved;
        panDrag = null;
        stage.classList.remove('is-panning');
        if (!wasPan && selectedGroup) {
          selectedGroup = null;
          updateHighlights();
        }
      }
    }, {signal: events.signal});

    root.addEventListener('keydown', e => {
      if (e.key === 'Escape' && wireDrag) {
        e.preventDefault();
        cancelWireDrag();
      }
    }, {signal: events.signal});

    // Click delegation inside nodesLayer: group header selection & selector row switch.
    nodesLayer.addEventListener('click', e => {
      if (e.target.closest('.ob-row-port')) return;
      const rowBtn = e.target.closest('.ob-row');
      if (rowBtn && !rowBtn.disabled) {
        const groupName = rowBtn.dataset.group;
        const choiceName = rowBtn.dataset.choice;
        if (groupName && choiceName) void triggerSwitch(groupName, choiceName);
        return;
      }
      const head = e.target.closest('.ob-node-head.is-group-head');
      if (head) {
        if (suppressNextHeaderClick) {
          suppressNextHeaderClick = false;
          return;
        }
        const name = head.closest('.ob-node')?.dataset.nodeName;
        if (!name) return;
        selectedGroup = selectedGroup === name ? null : name;
        updateHighlights();
      }
    }, {signal: events.signal});

    nodesLayer.addEventListener('keydown', e => {
      if (e.key !== 'Enter' && e.key !== ' ') return;
      const head = e.target.closest('.ob-node-head.is-group-head');
      if (!head) return;
      e.preventDefault();
      const name = head.closest('.ob-node')?.dataset.nodeName;
      if (!name) return;
      selectedGroup = selectedGroup === name ? null : name;
      updateHighlights();
    }, {signal: events.signal});

    doc.addEventListener('visibilitychange', () => {
      if (!activeId || doc.hidden) return;
      if (Date.now() - lastLoadedAt >= refreshMs) void load(false);
    }, {signal: events.signal});

    function stopTimer() {
      if (refreshTimer !== null) {
        clearInterval(refreshTimer);
        refreshTimer = null;
      }
    }

    function startTimer() {
      stopTimer();
      refreshTimer = setInterval(() => {
        if (!activeId || doc.hidden) return;
        void load(false);
      }, refreshMs);
    }

    function show(agentId) {
      const nextId = agentId || null;
      if (nextId === activeId) return;
      cancelWireDrag();
      nodeDrag = null;
      panDrag = null;
      switching?.controller.abort();
      switching = null;
      fetchController?.abort();
      fetchController = null;
      setToast('', '');
      stopTimer();

      activeId = nextId;
      data = null;
      layout = null;
      savedY = new Map();
      positions = new Map();
      selectedGroup = null;
      showAllCandidates = false;
      panX = 0;
      panY = 0;
      zoom = 1;
      loading = false;
      loadError = '';
      clearCaches();
      renderNav();

      if (!activeId) return;
      startTimer();
      void load(true);
    }

    function close() {
      show(null);
      events.abort();
    }

    return {
      show,
      updateAgents,
      refresh: () => load(false),
      close,
      activeId: () => activeId,
    };
  }

  const api = {
    create,
    computeLayout,
    sameTopology,
    resolvePositions,
    readSavedLayout,
    writeSavedLayout,
    navBadge,
    formatAgo,
    formatDelay,
    stateMessageFor,
    LAYOUT_KEY_PREFIX,
    LAYOUT_SCHEMA_VERSION,
  };
  if (typeof module === 'object' && module.exports) module.exports = api;
  else root.OutboundCanvas = api;
})(typeof globalThis === 'object' ? globalThis : this);
