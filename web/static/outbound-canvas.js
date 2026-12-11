/* Outbound topology canvas: pure DOM + SVG Bézier edges, no external libraries. */
(function(root){
 'use strict';
 const SVG_NS='http://www.w3.org/2000/svg';
 const LAYOUT_KEY_PREFIX='probe.outboundCanvas.layout.';
 const TOUR_DONE_KEY='probe.outboundCanvas.tourDone';
 const ASIDE_COLLAPSED_KEY='probe.outboundCanvas.asideCollapsed';
 const LAYOUT_SCHEMA_VERSION=2;
 const GROUP_WIDTH=220,EXIT_WIDTH=184,COL_STEP=300,NODE_GAP=16,PAD_X=32,PAD_Y=16,PAN_MARGIN=200;
 const MIN_ZOOM=0.5,MAX_ZOOM=2.0,ZOOM_STEP=0.1,DRAG_THRESHOLD=4;
 const DEFAULT_REFRESH_MS=30000,DEFAULT_SWITCH_BUDGET_MS=30000,DEFAULT_SWITCH_POLL_MS=250;

 const isGroupNode=n=>Boolean(n&&(n.type==='selector'||n.type==='urltest'));
 const nodeWidthFor=n=>isGroupNode(n)?GROUP_WIDTH:EXIT_WIDTH;

 function formatAgo(ts,nowMs){
  if(!Number.isFinite(ts)||ts<=0)return '';
  const diff=Math.max(1,Math.floor(((Number.isFinite(nowMs)?nowMs:Date.now())-ts)/1000));
  if(diff<60)return `${diff} 秒前`;
  const m=Math.floor(diff/60);if(m<60)return `${m} 分钟前`;
  const h=Math.floor(m/60);if(h<24)return `${h} 小时前`;
  return `${Math.floor(h/24)} 天前`;
 }

 function formatDelay(n){
  if(!n||typeof n.delay_ms!=='number'||!Number.isFinite(n.delay_ms))return '';
  return n.delay_ms===0?'超时':`${Math.round(n.delay_ms)} ms`;
 }

 function compareVersionOlderThan160(v){
  const cmp=root.AgentState?.compareReleaseVersions;
  return typeof cmp==='function'&&typeof v==='string'&&v?cmp(v,'v1.6.0-beta.1')===-1:false;
 }

 function navBadge(agent){
  const out=agent?.outbounds;
  if(!out?.configured||out.status==='not_detected')return {text:'无 sing-box',tone:'muted'};
  if(compareVersionOlderThan160(agent.version))return {text:'需升级',tone:'warn'};
  if(out.stale)return {text:'过期',tone:'warn'};
  return null;
 }

 // Dynamic visible graph computation: top-level groups always visible; child groups visible
 // iff recursively chosen as `current`; exits are the union of direct exit members of visible groups.
 function computeLayout(graph){
  const rawNodes=Array.isArray(graph?.nodes)?graph.nodes:[];
  const allNodes=new Map(),orderedNodes=[];
  for(const n of rawNodes){
   if(!n||typeof n.name!=='string'||!n.name||allNodes.has(n.name))continue;
   allNodes.set(n.name,n);orderedNodes.push(n);
  }
  const allGroups=orderedNodes.filter(isGroupNode);
  if(!allGroups.length)return {hasGroups:false,allNodes,nodes:new Map(),columns:[],columnOf:new Map(),exitCol:-1,backEdges:new Set(),edges:[],topOrder:[]};

  const referenced=new Set();
  for(const g of allGroups)for(const c of g.choices||[])if(allNodes.has(c))referenced.add(c);
  let topGroups=allGroups.filter(g=>!referenced.has(g.name));
  if(!topGroups.length)topGroups=[allGroups[0]];

  const edgeKey=(a,b)=>`${a}\0${b}`;
  const backEdges=new Set(),visit=new Map(),visGroups=new Set();
  function dfsCurrent(name){
   visit.set(name,1);visGroups.add(name);
   const n=allNodes.get(name);
   if(isGroupNode(n)&&typeof n.current==='string'&&n.current){
    const next=allNodes.get(n.current);
    if(next&&isGroupNode(next)){
     const st=visit.get(next.name)||0;
     if(st===1)backEdges.add(edgeKey(name,next.name));
     else if(st===0)dfsCurrent(next.name);
    }
   }
   visit.set(name,2);
  }
  for(const g of topGroups)if(!visit.get(g.name))dfsCurrent(g.name);

  const colOf=new Map();
  for(const g of topGroups)colOf.set(g.name,0);
  const curGroupEdges=[];
  for(const name of visGroups){
   const g=allNodes.get(name);
   if(g&&typeof g.current==='string'&&g.current&&visGroups.has(g.current)&&!backEdges.has(edgeKey(name,g.current)))curGroupEdges.push([name,g.current]);
  }
  for(let pass=0;pass<visGroups.size;pass++){
   let upd=false;
   for(const [u,v] of curGroupEdges){
    const du=colOf.get(u);
    if(du!=null&&(colOf.get(v)??-1)<du+1){colOf.set(v,du+1);upd=true;}
   }
   if(!upd)break;
  }
  let maxGroupCol=0;
  for(const name of visGroups){
   if(!colOf.has(name))colOf.set(name,0);
   maxGroupCol=Math.max(maxGroupCol,colOf.get(name)||0);
  }

  const groupCols=Array.from({length:maxGroupCol+1},()=>[]);
  const placed=new Set();
  for(const g of topGroups)if(colOf.get(g.name)===0&&!placed.has(g.name)){groupCols[0].push(g);placed.add(g.name);}
  for(const g of allGroups)if(visGroups.has(g.name)&&colOf.get(g.name)===0&&!placed.has(g.name)){groupCols[0].push(g);placed.add(g.name);}
  for(let c=1;c<=maxGroupCol;c++){
   const bucket=allGroups.filter(g=>visGroups.has(g.name)&&colOf.get(g.name)===c);
   const bSet=new Set(bucket.map(g=>g.name));
   for(let prev=c-1;prev>=0;prev--){
    for(const p of groupCols[prev])for(const ch of p.choices||[]){
     if(!bSet.has(ch)||placed.has(ch)||backEdges.has(edgeKey(p.name,ch)))continue;
     groupCols[c].push(allNodes.get(ch));placed.add(ch);
    }
   }
   for(const g of bucket)if(!placed.has(g.name)){groupCols[c].push(g);placed.add(g.name);}
  }

  const visibleExits=[],exitSeen=new Set();
  for(let c=0;c<=maxGroupCol;c++){
   for(const g of groupCols[c]){
    for(const ch of g.choices||[]){
     const t=allNodes.get(ch);
     if(t&&!isGroupNode(t)&&!exitSeen.has(ch)){exitSeen.add(ch);visibleExits.push(t);}
    }
    if(typeof g.current==='string'&&g.current&&!exitSeen.has(g.current)){
     const t=allNodes.get(g.current);
     if(t&&!isGroupNode(t)){exitSeen.add(g.current);visibleExits.push(t);}
    }
   }
  }

  const columns=[...groupCols];
  let exitCol=-1;
  if(visibleExits.length){
   exitCol=maxGroupCol+1;columns.push(visibleExits);
   for(const ex of visibleExits)colOf.set(ex.name,exitCol);
  }
  const visibleNodes=new Map();
  for(const col of columns)for(const n of col)visibleNodes.set(n.name,n);

  const edges=[],seenEdges=new Set();
  for(let c=0;c<=maxGroupCol;c++){
   for(const g of groupCols[c]){
    const pushEdge=(ch,isCur)=>{
     const k=edgeKey(g.name,ch);
     if(seenEdges.has(k)||backEdges.has(k)||!visibleNodes.has(ch))return;
     seenEdges.add(k);edges.push({from:g.name,to:ch,groupType:g.type,isCurrent:isCur});
    };
    for(const ch of g.choices||[]){
     const t=visibleNodes.get(ch);if(!t)continue;
     if(g.current===ch)pushEdge(ch,true);
     else if(g.type==='selector'&&!isGroupNode(t))pushEdge(ch,false);
    }
    if(typeof g.current==='string'&&g.current&&visibleNodes.has(g.current))pushEdge(g.current,true);
   }
  }
  return {hasGroups:true,allNodes,nodes:visibleNodes,columns,columnOf:colOf,exitCol,backEdges,edges,topOrder:columns[0].map(n=>n.name)};
 }

 function sameTopology(prev,nextGraph){
  if(!prev?.hasGroups||!Array.isArray(nextGraph?.nodes))return null;
  const next=computeLayout(nextGraph);
  if(!next.hasGroups||next.columns.length!==prev.columns.length||next.exitCol!==prev.exitCol||next.nodes.size!==prev.nodes.size)return null;
  for(let c=0;c<prev.columns.length;c++){
   const pc=prev.columns[c],nc=next.columns[c];
   if(pc.length!==nc.length)return null;
   for(let i=0;i<pc.length;i++){
    const p=pc[i],n=nc[i];
    if(p.name!==n.name||p.type!==n.type)return null;
    if(isGroupNode(p)){
     const a=p.choices||[],b=n.choices||[];
     if(a.length!==b.length)return null;
     for(let j=0;j<a.length;j++){
      if(a[j]!==b[j]||isGroupNode(prev.allNodes.get(a[j]))!==isGroupNode(next.allNodes.get(b[j])))return null;
     }
    }
   }
  }
  if(next.edges.length!==prev.edges.length)return null;
  const prevKeys=new Set(prev.edges.map(e=>`${e.from}\0${e.to}`));
  for(const e of next.edges)if(!prevKeys.has(`${e.from}\0${e.to}`))return null;
  return next.nodes;
 }

 function resolvePositions(layout,heights,savedMap,prevPositions=null){
  const positions=new Map(),saved=savedMap instanceof Map?savedMap:new Map(),prev=prevPositions instanceof Map?prevPositions:null;
  for(let c=0;c<layout.columns.length;c++){
   const autoX=PAD_X+c*COL_STEP,colNodes=layout.columns[c],pinned=new Map();
   for(const n of colNodes){
    if(saved.has(n.name)){
     const v=saved.get(n.name);
     if(typeof v==='number'&&Number.isFinite(v)){pinned.set(n.name,{x:autoX,y:Math.max(8,v)});continue;}
     if(v&&typeof v==='object'&&Number.isFinite(v.y)){
      pinned.set(n.name,{x:typeof v.x==='number'&&Number.isFinite(v.x)?Math.max(8,v.x):autoX,y:Math.max(8,v.y)});
      continue;
     }
    }
    if(prev?.has(n.name)){
     const p=prev.get(n.name);
     if(p&&p.col===c&&Number.isFinite(p.x)&&Number.isFinite(p.y))pinned.set(n.name,{x:Math.max(8,p.x),y:Math.max(8,p.y)});
    }
   }
   if(!pinned.size){
    let y=PAD_Y;
    for(const n of colNodes){const h=heights.get(n.name)||88;positions.set(n.name,{x:autoX,y,col:c});y+=h+NODE_GAP;}
   }else{
    let maxBottom=PAD_Y-NODE_GAP;
    for(const n of colNodes)if(pinned.has(n.name)){
     const pt=pinned.get(n.name),h=heights.get(n.name)||88;
     positions.set(n.name,{x:pt.x,y:pt.y,col:c});maxBottom=Math.max(maxBottom,pt.y+h);
    }
    let nextY=Math.max(PAD_Y,maxBottom+NODE_GAP);
    for(const n of colNodes)if(!positions.has(n.name)){
     const h=heights.get(n.name)||88;positions.set(n.name,{x:autoX,y:nextY,col:c});nextY+=h+NODE_GAP;
    }
   }
  }
  return positions;
 }

 const storageKey=id=>LAYOUT_KEY_PREFIX+id;

 function readSavedLayout(storage,agentId,validNames){
  const cleaned=new Map();
  if(!storage||!agentId)return cleaned;
  try{
   const raw=storage.getItem(storageKey(agentId));if(!raw)return cleaned;
   const parsed=JSON.parse(raw);
   if(!parsed||typeof parsed!=='object'||Array.isArray(parsed)||!Array.isArray(parsed.positions))return cleaned;
   if(parsed.v===2){
    let pruned=false;
    for(const entry of parsed.positions){
     if(!Array.isArray(entry)||entry.length!==3){pruned=true;continue;}
     const [name,x,y]=entry;
     if(typeof name==='string'&&name&&(x===null||Number.isFinite(x))&&Number.isFinite(y)&&(!validNames||validNames.has(name)))cleaned.set(name,{x,y});
     else pruned=true;
    }
    if(pruned&&validNames)writeSavedLayout(storage,agentId,cleaned);
    return cleaned;
   }
   if(parsed.v===1){
    let pruned=false;const keptV1=[];
    for(const entry of parsed.positions){
     if(!Array.isArray(entry)||entry.length!==2){pruned=true;continue;}
     const [name,y]=entry;
     if(typeof name==='string'&&name&&typeof y==='number'&&Number.isFinite(y)&&(!validNames||validNames.has(name))){cleaned.set(name,{x:null,y});keptV1.push([name,y]);}
     else pruned=true;
    }
    if(pruned&&validNames){try{if(keptV1.length)storage.setItem(storageKey(agentId),JSON.stringify({v:1,positions:keptV1}));else storage.removeItem(storageKey(agentId));}catch{}}
    return cleaned;
   }
  }catch{}
  return cleaned;
 }

 function writeSavedLayout(storage,agentId,map,fallbackPositions=null){
  if(!storage||!agentId)return;
  try{
   const entries=[];
   if(map instanceof Map){
    for(const [name,val] of map.entries()){
     if(typeof name!=='string'||!name||!val||typeof val!=='object'||!Number.isFinite(val.y))continue;
     let x=val.x;
     if(typeof x!=='number'||!Number.isFinite(x)){
      const fb=fallbackPositions?.get?.(name);
      // A hidden legacy node still needs its automatic column when it reappears.
      x=Number.isFinite(fb?.x)?Math.round(fb.x):null;
     }
     entries.push([name,x===null?null:Math.round(x),Math.round(val.y)]);
    }
   }
   if(entries.length)storage.setItem(storageKey(agentId),JSON.stringify({v:LAYOUT_SCHEMA_VERSION,positions:entries}));
   else storage.removeItem(storageKey(agentId));
  }catch{}
 }

 function clearSavedLayout(storage,agentId){try{if(storage&&agentId)storage.removeItem(storageKey(agentId));}catch{}}
 function readTourDone(storage){try{return Boolean(storage&&storage.getItem(TOUR_DONE_KEY)==='1');}catch{return false;}}
 function writeTourDone(storage){try{if(storage)storage.setItem(TOUR_DONE_KEY,'1');}catch{}}
 function readAsideCollapsed(storage){try{return Boolean(storage&&storage.getItem(ASIDE_COLLAPSED_KEY)==='1');}catch{return false;}}
 function writeAsideCollapsed(storage,collapsed){try{if(storage)storage.setItem(ASIDE_COLLAPSED_KEY,collapsed?'1':'0');}catch{}}

 const translateSwitchError=(code,fb)=>root.Selector?.translateError?root.Selector.translateError(code,fb):(fb||'切换失败');
 function translateUnavailableStatus(d){
  if(!d||!d.configured)return '这台机器没有配置 sing-box Clash API';
  if(d.status==='auth_required')return 'Clash API 设置了密钥，请移除 secret';
  if(root.Selector?.statusText)return root.Selector.statusText(d)||'Clash API 当前不可用';
  if(d.status==='not_detected')return '未检测到 sing-box Clash API';
  return 'Clash API 当前不可用';
 }

 function stateMessageFor(d){
  if(!d)return '';
  if(d.graph_state==='agent_outdated')return 'Agent 需要升级到 v1.6.0 才能显示出站画布';
  if(d.graph_state==='too_many')return '出站太多（超过 512 个），画布无法显示';
  if(d.graph_state==='ok')return (d.graph?.nodes||[]).some(isGroupNode)?'':'配置里没有 selector 或 urltest 分组';
  return translateUnavailableStatus(d);
 }

 const bezierPath=(x1,y1,x2,y2)=>{const dx=Math.max(52,Math.abs(x2-x1)*0.45);return `M ${x1} ${y1} C ${x1+dx} ${y1}, ${x2-dx} ${y2}, ${x2} ${y2}`;};

 function create({host,nav,read,fetcher=(...a)=>root.fetch(...a),csrf=()=>'',unauthorized=()=>{},select=()=>{},onSwitched=()=>{},onClearFilter=()=>{},serverNow=()=>Date.now(),storage=null,refreshMs=DEFAULT_REFRESH_MS,switchBudgetMs=DEFAULT_SWITCH_BUDGET_MS,switchPollMs=DEFAULT_SWITCH_POLL_MS}){
  const doc=host.ownerDocument;
  const getStorage=()=>{if(storage!==null)return storage;try{return root.localStorage;}catch{return null;}};
  const now=()=>{const s=typeof serverNow==='function'?serverNow():null;return Number.isFinite(s)&&s>0?s:Date.now();};
  const el=(tag,cls='',txt='')=>{const n=doc.createElement(tag);if(cls)n.className=cls;if(txt!=='')n.textContent=txt;return n;};
  const svgEl=(tag,attrs={})=>{const n=doc.createElementNS(SVG_NS,tag);for(const [k,v] of Object.entries(attrs))n.setAttribute(k,String(v));return n;};
  const setText=(n,v)=>{if(n&&n.textContent!==v)n.textContent=v;};

  const events=new AbortController();
  let agentsList=[],agentsById=new Map(),filterView=null,orderedIds=[],navKey='',activeId=null,loading=false,loadError='',data=null,layout=null;
  let savedPositions=new Map(),positions=new Map(),openDrawers=new Set();
  let selectedGroup=null,showAllCandidates=false,panX=0,panY=0,zoom=1;
  let switching=null,toast=null,toastTimer=null,mergeTimer=null,fetchController=null,refreshTimer=null,lastLoadedAt=0;
  let wireDrag=null,subDrag=null,nodeDrag=null,panDrag=null,suppressNextHeaderClick=false;
  let svgBoundsW=800,svgBoundsH=500,tourState=null,tourCheckedForShow=false;

  // Static page shell
  const pageHead=el('header','ob-head'),titleGroup=el('div','ob-title-group');
  const titleEl=el('h2','ob-title'),subtitleEl=el('p','ob-subtitle');
  titleGroup.append(titleEl,subtitleEl);

  const toolbar=el('div','ob-toolbar');
  const navGroup=el('div','ob-nav-group');navGroup.setAttribute('role','group');navGroup.setAttribute('aria-label','切换设备');
  const prevBtn=el('button','ob-nav-btn','上一台');prevBtn.type='button';prevBtn.dataset.obNav='prev';prevBtn.disabled=true;
  const nextBtn=el('button','ob-nav-btn','下一台');nextBtn.type='button';nextBtn.dataset.obNav='next';nextBtn.disabled=true;
  navGroup.append(prevBtn,nextBtn);
  const tourBtn=el('button','ob-tour-btn','?');tourBtn.type='button';tourBtn.setAttribute('aria-label','操作引导');tourBtn.title='操作引导';
  const candidatesBtn=el('button','ob-btn','显示全部候选连线');candidatesBtn.type='button';candidatesBtn.setAttribute('aria-pressed','false');
  const resetBtn=el('button','ob-btn','重置布局');resetBtn.type='button';

  const zoomGroup=el('div','ob-zoom-group');zoomGroup.setAttribute('role','group');zoomGroup.setAttribute('aria-label','缩放画布');
  const zoomOutBtn=el('button','ob-zoom-btn','−');zoomOutBtn.type='button';zoomOutBtn.setAttribute('aria-label','缩小');
  const zoomLabelBtn=el('button','ob-zoom-label','100%');zoomLabelBtn.type='button';zoomLabelBtn.setAttribute('aria-label','重置缩放到 100%');
  const zoomInBtn=el('button','ob-zoom-btn','+');zoomInBtn.type='button';zoomInBtn.setAttribute('aria-label','放大');
  zoomGroup.append(zoomOutBtn,zoomLabelBtn,zoomInBtn);
  toolbar.append(navGroup,tourBtn,candidatesBtn,resetBtn,zoomGroup);
  pageHead.append(titleGroup,toolbar);

  const staleBanner=el('div','ob-stale-banner');staleBanner.setAttribute('role','status');staleBanner.hidden=true;
  const bodyGrid=el('div','ob-body'),stageWrap=el('div','ob-stage-wrap');
  const stage=el('div','ob-stage');stage.setAttribute('role','region');stage.setAttribute('aria-label','出站拓扑画布');

  const world=el('div','ob-world');
  const edgesSvg=svgEl('svg',{class:'ob-edges','aria-hidden':'true'});
  const nodesLayer=el('div','ob-nodes'),ghostLayer=el('div','ob-ghost-layer');ghostLayer.setAttribute('aria-hidden','true');
  world.append(edgesSvg,nodesLayer,ghostLayer);

  const stateBox=el('div','ob-state-box');stateBox.setAttribute('role','status');stateBox.hidden=true;
  const toastEl=el('div','ob-toast');toastEl.setAttribute('role','status');toastEl.setAttribute('aria-live','polite');toastEl.hidden=true;
  stage.append(world,stateBox,toastEl);stageWrap.append(stage);

  // Right collapsible drawer (keeps original S686-S694 legend & instructions)
  const aside=el('aside','ob-aside');aside.setAttribute('aria-label','图例与操作说明');
  const asideToggle=el('button','ob-aside-toggle');asideToggle.type='button';
  const asideToggleIcon=el('span','ob-aside-toggle-icon','›');asideToggleIcon.setAttribute('aria-hidden','true');
  asideToggle.append(asideToggleIcon);
  const asideBody=el('div','ob-aside-body');
  const legendSec=el('section','ob-aside-card');legendSec.append(el('h3','','图例'));
  const legendList=el('ul','ob-legend-list');
  const addLegendLine=(k,d)=>{const li=el('li','ob-legend-item'),s=svgEl('svg',{class:'ob-legend-line',viewBox:'0 0 28 10','aria-hidden':'true'});s.append(svgEl('line',{x1:1,y1:5,x2:27,y2:5,class:`ob-edge-${k}`}));li.append(s,el('span','ob-legend-text',d));legendList.append(li);};
  addLegendLine('current','当前路径');
  addLegendLine('candidate','可选出口（选中分组时显示）');
  addLegendLine('switching','切换中');
  const addLegendSwatch=(cls,d)=>{const li=el('li','ob-legend-item'),sw=el('span',cls);sw.setAttribute('aria-hidden','true');li.append(sw,el('span','ob-legend-text',d));legendList.append(li);};
  addLegendSwatch('ob-legend-port','输出插槽（拖线切换）');
  addLegendSwatch('ob-legend-urltest','urltest：自动选择，只看不切');
  legendSec.append(legendList);

  const helpSec=el('section','ob-aside-card');helpSec.append(el('h3','','操作说明'));
  const helpList=el('ul','ob-help-list');
  for(const line of [
   '拖动分组右侧的圆点，放到亮绿框的出口上：切换到该出口。',
   '打开“子分组”，把子分组拖到画布上：切换到该子分组，它会出现在画布上，可继续往下套。',
   '切回出口后，不再被任何分组使用的子分组和出口自动收起；仍被别的分组使用的保留。',
   '点分组标题：只亮它的当前路径并显示可选出口。',
   '拖动节点标题可自由摆放，“重置布局”恢复自动排列。',
   '滚轮上下平移，Shift + 滚轮左右平移，按住空白处拖动平移，Ctrl + 滚轮缩放。',
  ])helpList.append(el('li','ob-help-item',line));
  helpSec.append(helpList);
  asideBody.append(legendSec,helpSec);
  aside.append(asideToggle,asideBody);
  let asideCollapsed=readAsideCollapsed(getStorage());
  function applyAsideCollapsed({syncTransform=false}={}){
   bodyGrid.classList.toggle('is-aside-collapsed',asideCollapsed);
   aside.dataset.collapsed=String(asideCollapsed);
   asideBody.hidden=asideCollapsed;
   asideToggle.setAttribute('aria-expanded',String(!asideCollapsed));
   const label=asideCollapsed?'展开图例与说明':'收起图例与说明';
   asideToggle.setAttribute('aria-label',label);asideToggle.title=label;
   asideToggleIcon.textContent=asideCollapsed?'‹':'›';
   if(syncTransform)root.requestAnimationFrame(()=>{if(layout?.hasGroups)applyTransform();if(tourState)positionTourStep();});
  }
  applyAsideCollapsed();

  // Tour overlay
  const tourLayer=el('div','ob-tour-layer');tourLayer.hidden=true;
  const tourBackdrop=el('div','ob-tour-backdrop'),tourRing=el('div','ob-tour-ring'),tourCard=el('div','ob-tour-card');
  tourCard.setAttribute('role','dialog');tourCard.setAttribute('aria-modal','true');tourCard.setAttribute('aria-label','出站画布操作引导');
  const tourStepEl=el('span','ob-tour-step'),tourTitleEl=el('h3','ob-tour-title'),tourTextEl=el('p','ob-tour-text');
  const tourActions=el('div','ob-tour-actions');
  const tourSkipBtn=el('button','ob-tour-skip','跳过');tourSkipBtn.type='button';
  const tourNextBtn=el('button','ob-tour-next','下一步');tourNextBtn.type='button';
  tourActions.append(tourSkipBtn,tourNextBtn);tourCard.append(tourStepEl,tourTitleEl,tourTextEl,tourActions);
  tourLayer.append(tourBackdrop,tourRing,tourCard);

  bodyGrid.append(stageWrap,aside);
  host.replaceChildren(pageHead,staleBanner,bodyGrid,tourLayer);

  // Indexed caches
  const nodeEls=new Map(),nodeSubEls=new Map(),nodeHeights=new Map(),nodeWidths=new Map(),headMidY=new Map();
  const outPortEls=new Map(),outPortOffsets=new Map(),selectorCurEls=new Map(),drawerRefs=new Map();
  const urltestRowEls=new Map(),urltestRefs=new Map();
  const edgeByKey=new Map(),edgePaths=new Map(),edgeState=new Map(),edgesByFrom=new Map(),edgesByTo=new Map();
  let dimmedNodes=new Set(),selectedNodeName=null,dragPathEl=null,switchingPathEl=null,activeGhostEl=null;

  function clearCaches(){
   for(const m of [nodeEls,nodeSubEls,nodeHeights,nodeWidths,headMidY,outPortEls,outPortOffsets,selectorCurEls,drawerRefs,urltestRowEls,urltestRefs,edgeByKey,edgePaths,edgeState,edgesByFrom,edgesByTo,dimmedNodes])m.clear();
   selectedNodeName=null;dragPathEl=null;switchingPathEl=null;
  }
  function clearGhost(){clearTimeout(mergeTimer);mergeTimer=null;activeGhostEl=null;ghostLayer.replaceChildren();}
  function clearSwitchingPath(){if(switchingPathEl){switchingPathEl.remove();switchingPathEl=null;}}
  const activeAgentName=()=>agentsList.find(a=>a.agent_id===activeId)?.name||activeId||'';

  function buildNavSections(){
   if(filterView){
    return filterView.sections.map(sec=>({
     id:sec.id,
     name:sec.name,
     items:sec.items.map(a=>agentsById.get(a.agent_id)||{agent_id:a.agent_id,name:a.name||a.state?.hostname||a.agent_id,version:a.version||'',outbounds:a.outbounds||null,badge:navBadge(a)}),
    }));
   }
   const sorted=[...agentsList].sort((a,b)=>a.name.localeCompare(b.name,'zh-CN')||a.agent_id.localeCompare(b.agent_id));
   return [{id:'__all',name:'全部设备',items:sorted}];
  }

  function renderNav(){
   const sections=buildNavSections();
   orderedIds=sections.flatMap(s=>s.items.map(item=>item.agent_id));
   if(!nav)return;
   const filterLabel=filterView?.filterLabel||'';
   const segmented=Boolean(filterView?.segmented);
   const key=JSON.stringify([activeId,filterLabel,segmented,filterView?.totalCount||0,
    sections.map(s=>[s.id,s.name,s.items.map(a=>[a.agent_id,a.name,a.badge?.text||'',a.badge?.tone||''])])]);
   if(key===navKey)return;
   navKey=key;
   const frag=doc.createDocumentFragment();
   if(filterLabel){
    const bar=el('div','panel-filter-bar');bar.dataset.filterBar='';
    const lbl=el('span','panel-filter-label',`筛选：${filterLabel}`);lbl.title=`筛选：${filterLabel}`;
    const clr=el('button','panel-filter-clear','×');clr.type='button';clr.dataset.clearFilter='';
    clr.setAttribute('aria-label','清除筛选');clr.title='清除筛选';
    bar.append(lbl,clr);frag.append(bar);
   }
   const makeRow=item=>{
    const btn=el('button','panel-item ob-machine-nav');btn.type='button';btn.dataset.obAgent=item.agent_id;
    if(activeId===item.agent_id)btn.setAttribute('aria-current','page');
    const nameSpan=el('span','ob-nav-name',item.name);nameSpan.title=item.name;btn.append(nameSpan);
    if(item.badge){const tag=el('small','ob-nav-tag',item.badge.text);tag.dataset.tone=item.badge.tone;btn.append(tag);}
    return btn;
   };
   if(orderedIds.length===0&&filterView&&filterView.totalCount>0){
    frag.append(el('div','panel-drawer-empty','没有符合筛选的设备'));
   }else if(segmented){
    for(const sec of sections){
     if(!sec.items.length)continue;
     const hdr=el('div','panel-group-header');hdr.dataset.groupId=sec.id;
     hdr.append(el('span','',sec.name),el('small','',String(sec.items.length)));
     frag.append(hdr);
     for(const item of sec.items)frag.append(makeRow(item));
    }
   }else{
    for(const item of sections[0]?.items||[])frag.append(makeRow(item));
   }
   nav.replaceChildren(frag);
  }

  function updateAgents(map,view=null){
   agentsList=[...map.values()].filter(a=>!a.revoked).map(a=>({agent_id:a.agent_id,name:a.name||a.state?.hostname||a.agent_id,version:a.version||'',outbounds:a.outbounds||null,badge:navBadge(a)}));
   agentsById=new Map(agentsList.map(a=>[a.agent_id,a]));
   filterView=view||null;
   renderNav();if(activeId)updateHeader();
  }

  function stepMachine(delta){
   if(orderedIds.length<=1)return;
   const idx=orderedIds.indexOf(activeId);
   const targetIdx=idx>=0?(idx+delta+orderedIds.length)%orderedIds.length:(delta<0?orderedIds.length-1:0);
   const targetId=orderedIds[targetIdx];
   if(targetId&&targetId!==activeId)select(targetId);
  }

  function setToast(tone,text,{autoHideMs=0,kind=''}={}){
   clearTimeout(toastTimer);toastTimer=null;
   if(!text){toast=null;toastEl.hidden=true;delete toastEl.dataset.tone;toastEl.replaceChildren();return;}
   toast={tone,text,kind};toastEl.hidden=false;toastEl.dataset.tone=tone;
   toastEl.setAttribute('role',tone==='error'?'alert':'status');
   toastEl.replaceChildren(el('span','ob-toast-text',text));
   if(tone==='error'||tone==='warning'){
    const dismiss=el('button','ob-toast-close','×');dismiss.type='button';dismiss.setAttribute('aria-label','关闭提示');
    dismiss.addEventListener('click',()=>setToast('',''));toastEl.append(dismiss);
   }
   if(autoHideMs>0){const cur=toast;toastTimer=setTimeout(()=>{if(toast===cur)setToast('','');},autoHideMs);}
  }

  function updateHeader(){
   setText(titleEl,`${activeAgentName()} · 出站画布`);
   const ts=data?.updated_at??data?.checked_at??null;
   const ok=Boolean(data&&data.graph_state==='ok'&&layout?.hasGroups);
   if(ok){
    const ago=ts?formatAgo(ts,now()):'';
    const sub=ago?`更新于 ${ago}`:'';
    setText(subtitleEl,sub);
    subtitleEl.hidden=!sub;
   }else{
    setText(subtitleEl,'');
    subtitleEl.hidden=true;
   }
   const isStale=Boolean(ok&&data.stale);
   staleBanner.hidden=!isStale;
   setText(staleBanner,isStale?`数据已过期，${ts?formatAgo(ts,now()):'未知时间前'}更新`:'');
   const canStep=orderedIds.length>1;
   prevBtn.disabled=!canStep;nextBtn.disabled=!canStep;
   tourBtn.disabled=!ok;candidatesBtn.disabled=!ok;resetBtn.disabled=!ok;
   zoomOutBtn.disabled=!ok||zoom<=MIN_ZOOM+1e-6;zoomInBtn.disabled=!ok||zoom>=MAX_ZOOM-1e-6;zoomLabelBtn.disabled=!ok;
   setText(zoomLabelBtn,`${Math.round(zoom*100)}%`);
   candidatesBtn.setAttribute('aria-pressed',String(showAllCandidates));
  }

  function contentBounds(){
   if(!positions.size)return {minX:PAD_X,minY:12,maxX:600,maxY:400};
   let minX=Infinity,minY=Infinity,maxX=-Infinity,maxY=-Infinity;
   for(const [name,pos] of positions){
    const w=nodeWidths.get(name)||GROUP_WIDTH,h=nodeHeights.get(name)||88;
    if(pos.x<minX)minX=pos.x;if(pos.y<minY)minY=pos.y;
    if(pos.x+w>maxX)maxX=pos.x+w;if(pos.y+h>maxY)maxY=pos.y+h;
   }
   return {minX,minY,maxX,maxY};
  }

  function clampPan(){
   const sw=stage.clientWidth,sh=stage.clientHeight;
   if(!sw||!sh||!positions.size)return;
   const {minX,minY,maxX,maxY}=contentBounds();
   const cw=Math.max(0,(maxX-minX)*zoom),ch=Math.max(0,(maxY-minY)*zoom);
   const minPX=Math.min(sw-maxX*zoom-PAN_MARGIN,-Math.min(PAN_MARGIN,Math.max(80,cw*0.5)));
   const maxPX=Math.max(PAN_MARGIN-minX*zoom,Math.min(sw-maxX*zoom,PAN_MARGIN));
   const minPY=Math.min(sh-maxY*zoom-PAN_MARGIN,-Math.min(PAN_MARGIN,Math.max(80,ch*0.5)));
   const maxPY=Math.max(PAN_MARGIN-minY*zoom,Math.min(sh-maxY*zoom,PAN_MARGIN));
   const visible=24;
   panX=Math.min(maxPX,sw-minX*zoom-visible,Math.max(minPX,visible-maxX*zoom,panX));
   panY=Math.min(maxPY,sh-minY*zoom-visible,Math.max(minPY,visible-maxY*zoom,panY));
  }

  function applyTransform({syncHeader=false}={}){
   clampPan();
   world.style.transform=`translate(${panX}px, ${panY}px) scale(${zoom})`;
   stage.style.backgroundPosition=`${panX}px ${panY}px`;
   const step=Math.max(10,Math.round(24*zoom));
   stage.style.backgroundSize=`${step}px ${step}px`;
   if(syncHeader)updateHeader();
  }

  function setZoom(next,ax=null,ay=null){
   const cl=Math.round(Math.min(MAX_ZOOM,Math.max(MIN_ZOOM,next))*10)/10;
   if(Math.abs(cl-zoom)<1e-6)return;
   const r=stage.getBoundingClientRect(),cx=ax!=null?ax-r.left:r.width/2,cy=ay!=null?ay-r.top:r.height/2;
   const wx=(cx-panX)/zoom,wy=(cy-panY)/zoom;
   zoom=cl;panX=cx-wx*zoom;panY=cy-wy*zoom;
   applyTransform({syncHeader:true});
  }

  const clientToWorld=(cx,cy,r=null)=>{const rect=r||stage.getBoundingClientRect();return {x:(cx-rect.left-panX)/zoom,y:(cy-rect.top-panY)/zoom};};

  function showStateBox(message,isError=false,retry=false){
   closeTour(false);stateBox.hidden=false;stateBox.dataset.tone=isError?'error':'info';
   const p=el('p','ob-state-text',message);
   if(retry){const b=el('button','ob-btn','重试');b.type='button';b.addEventListener('click',()=>void load(true));stateBox.replaceChildren(p,b);}
   else stateBox.replaceChildren(p);
   nodesLayer.replaceChildren();edgesSvg.replaceChildren();clearGhost();clearCaches();
  }

  function computeSelectedPath(){
   if(!selectedGroup||!layout?.nodes.has(selectedGroup))return null;
   const pathNodes=new Set(),pathEdges=new Set();let cur=selectedGroup;
   while(cur&&!pathNodes.has(cur)){
    pathNodes.add(cur);const n=layout.nodes.get(cur);
    if(!isGroupNode(n)||!n.current)break;
    const next=n.current,k=`${cur}\0${next}`;
    if(!layout.nodes.has(next)||layout.backEdges.has(k))break;
    pathEdges.add(k);cur=next;
   }
   return {pathNodes,pathEdges};
  }

  function updateSelectorVisual(g){
   if(!g||g.type!=='selector')return;
   const can=!data?.stale&&!switching,sw=Boolean(switching&&switching.group===g.name);
   const cv=selectorCurEls.get(g.name);
   if(cv){const t=sw?`${switching.choice}（切换中…）`:(g.current||'—');setText(cv,t);cv.title=t;cv.classList.toggle('is-switching',sw);}
   const port=outPortEls.get(g.name);
   if(port){port.classList.toggle('is-disabled',!can);port.classList.toggle('is-switching',sw);}
   const dr=drawerRefs.get(g.name);
   if(dr)for(const [sub,it] of dr.items){
    const isCur=g.current===sub,onCanvas=Boolean(layout?.nodes.has(sub));
    it.el.classList.toggle('is-current',isCur);it.el.classList.toggle('is-disabled',!can);
    setText(it.note,isCur?'当前':onCanvas?'画布上':'');
   }
  }

  function updateUrltestRow(g,choice){
   const e=urltestRowEls.get(`${g.name}\0${choice}`);if(!e)return;
   const isCur=g.current===choice;e.row.classList.toggle('is-current',isCur);
   const d=formatDelay(layout?.nodes.get(choice)||layout?.allNodes.get(choice));
   setText(e.meta,[d,isCur?'当前':''].filter(Boolean).join(' · '));
  }

  function updateAllSelectorInteractivity(){
   if(!layout?.hasGroups)return;
   for(const n of layout.nodes.values())if(n.type==='selector')updateSelectorVisual(n);
  }

  function updateSingleEdgeVisual(edge,sel,dragTargets){
   const k=`${edge.from}\0${edge.to}`,p=edgePaths.get(k);if(!p)return;
   const isSw=Boolean(switching&&!switching.drop&&switching.group===edge.from&&switching.choice===edge.to);
   const showCand=edge.groupType==='selector'&&!edge.isCurrent&&(showAllCandidates||selectedGroup===edge.from);
   const visible=edge.isCurrent||isSw||showCand;
   const kind=isSw?'switching':edge.isCurrent?'current':'candidate';
   let dimmed=false;
   if(dragTargets)dimmed=true;
   else if(sel)dimmed=!sel.pathEdges.has(k)&&!(kind==='candidate'&&edge.from===selectedGroup)&&kind!=='switching';
   const prev=edgeState.get(k);
   if(prev&&prev.visible===visible&&prev.kind===kind&&prev.dimmed===dimmed)return;
   edgeState.set(k,{visible,kind,dimmed});
   if(!prev||prev.visible!==visible)p.style.display=visible?'':'none';
   if(!prev||prev.kind!==kind||prev.dimmed!==dimmed)p.setAttribute('class',`ob-edge ob-edge-${kind}${dimmed?' is-dimmed':''}`);
   if((kind==='current'||kind==='switching')&&(!prev||prev.kind!==kind))edgesSvg.append(p);
  }

  function syncSelectionNodes(sel,dragTargets){
   if(selectedNodeName!==selectedGroup){
    if(selectedNodeName)nodeEls.get(selectedNodeName)?.classList.remove('is-selected');
    if(selectedGroup)nodeEls.get(selectedGroup)?.classList.add('is-selected');
    selectedNodeName=selectedGroup;
   }
   if(dragTargets){
    if(dimmedNodes.size){for(const n of dimmedNodes)nodeEls.get(n)?.classList.remove('is-dimmed');dimmedNodes.clear();}
    for(const [name,elNode] of nodeEls){
     const isT=dragTargets.has(name);
     elNode.classList.toggle('is-drop-target',isT);elNode.classList.toggle('is-drag-dimmed',!isT&&name!==wireDrag.group);
    }
    return;
   }
   const next=new Set();
   if(sel)for(const name of nodeEls.keys())if(!sel.pathNodes.has(name))next.add(name);
   for(const name of dimmedNodes)if(!next.has(name))nodeEls.get(name)?.classList.remove('is-dimmed');
   for(const name of next)if(!dimmedNodes.has(name))nodeEls.get(name)?.classList.add('is-dimmed');
   dimmedNodes=next;
  }

  function clearWireDragNodeClasses(){for(const elNode of nodeEls.values())elNode.classList.remove('is-drop-target','is-drop-hover','is-drag-dimmed');}

  function updateHighlights({edgesToUpdate=null}={}){
   if(!layout?.hasGroups)return;
   const sel=computeSelectedPath(),dragTargets=wireDrag?wireDrag.validTargets:null;
   syncSelectionNodes(sel,dragTargets);
   for(const e of edgesToUpdate||layout.edges)updateSingleEdgeVisual(e,sel,dragTargets);
   if(switchingPathEl)edgesSvg.append(switchingPathEl);
   if(dragPathEl)edgesSvg.append(dragPathEl);
  }

  function updateAllGroupContents(){
   if(!layout?.hasGroups)return;
   for(const n of layout.nodes.values()){
    if(n.type==='selector')updateSelectorVisual(n);
    else if(n.type==='urltest')for(const c of n.choices||[])updateUrltestRow(n,c);
   }
   updateHighlights();
  }

  function getOutPortWorldCoords(name){
   const pos=positions.get(name);if(!pos)return null;
   const o=outPortOffsets.get(name);
   return o?{x:pos.x+o.dx,y:pos.y+o.dy}:{x:pos.x+(nodeWidths.get(name)||GROUP_WIDTH),y:pos.y+(headMidY.get(name)??22)};
  }
  function getTargetWorldCoords(name){const pos=positions.get(name);return pos?{x:pos.x,y:pos.y+(headMidY.get(name)??22)}:null;}

  function updateEdgePath(edge){
   const p=edgePaths.get(`${edge.from}\0${edge.to}`);if(!p)return;
   const a=getOutPortWorldCoords(edge.from),b=getTargetWorldCoords(edge.to);
   if(a&&b)p.setAttribute('d',bezierPath(a.x,a.y,b.x,b.y));
  }

  function updateSwitchingOverlayPath(){
   if(!switching||!switchingPathEl)return;
   const a=getOutPortWorldCoords(switching.group);if(!a)return;
   const b=switching.ghostPos?{x:switching.ghostPos.x,y:switching.ghostPos.y+22}:getTargetWorldCoords(switching.choice);
   if(b)switchingPathEl.setAttribute('d',bezierPath(a.x,a.y,b.x,b.y));
  }

  function ensureSvgBounds(minW,minH){
   const nw=Math.ceil(Math.max(svgBoundsW,minW)),nh=Math.ceil(Math.max(svgBoundsH,minH));
   if(nw!==svgBoundsW||nh!==svgBoundsH){
    svgBoundsW=nw;svgBoundsH=nh;
    edgesSvg.setAttribute('width',String(nw));edgesSvg.setAttribute('height',String(nh));edgesSvg.setAttribute('viewBox',`0 0 ${nw} ${nh}`);
   }
  }

  function updateAllEdgeGeometry(){
   if(!layout?.hasGroups)return;
   let mx=800,my=500;
   for(const [name,pos] of positions){mx=Math.max(mx,pos.x+(nodeWidths.get(name)||GROUP_WIDTH)+PAD_X);my=Math.max(my,pos.y+(nodeHeights.get(name)||88)+PAD_Y);}
   svgBoundsW=Math.ceil(mx);svgBoundsH=Math.ceil(my);
   edgesSvg.setAttribute('width',String(svgBoundsW));edgesSvg.setAttribute('height',String(svgBoundsH));edgesSvg.setAttribute('viewBox',`0 0 ${svgBoundsW} ${svgBoundsH}`);
   for(const e of layout.edges)updateEdgePath(e);
   updateSwitchingOverlayPath();
  }

  function updateEdgesForNode(name){
   const pos=positions.get(name);
   if(pos)ensureSvgBounds(pos.x+(nodeWidths.get(name)||GROUP_WIDTH)+PAD_X,pos.y+(nodeHeights.get(name)||88)+PAD_Y);
   const outs=edgesByFrom.get(name);if(outs)for(const e of outs)updateEdgePath(e);
   const ins=edgesByTo.get(name);if(ins)for(const e of ins)updateEdgePath(e);
   if(switching&&(switching.group===name||switching.choice===name))updateSwitchingOverlayPath();
  }

  const exitSubtitleText=n=>{const d=formatDelay(n);return d?`${n.type||'outbound'} · ${d}`:(n.type||'outbound');};

  function reflowColumnAfterDrawerToggle(colIdx){
   const colNodes=layout?.columns?.[colIdx];if(!colNodes)return;
   let nextY=PAD_Y;
   for(const n of colNodes){
    const pos=positions.get(n.name),h=nodeHeights.get(n.name)||88;if(!pos)continue;
    if(savedPositions.has(n.name)){nextY=Math.max(nextY,pos.y+h+NODE_GAP);continue;}
    if(pos.y!==nextY){pos.y=nextY;const card=nodeEls.get(n.name);if(card)card.style.top=`${nextY}px`;updateEdgesForNode(n.name);}
    nextY=pos.y+h+NODE_GAP;
   }
  }

  function toggleDrawer(groupName){
   const dr=drawerRefs.get(groupName),card=nodeEls.get(groupName);if(!dr||!card)return;
   const isOpen=!openDrawers.has(groupName);
   if(isOpen)openDrawers.add(groupName);else openDrawers.delete(groupName);
   dr.list.hidden=!isOpen;dr.toggle.setAttribute('aria-expanded',String(isOpen));
   setText(dr.arrow,isOpen?'⌃':'⌄');card.classList.toggle('has-open-drawer',isOpen);
   const h=card.offsetHeight||88;nodeHeights.set(groupName,h);
   const pos=positions.get(groupName);
   if(pos){reflowColumnAfterDrawerToggle(pos.col);ensureSvgBounds(pos.x+(nodeWidths.get(groupName)||GROUP_WIDTH)+PAD_X,pos.y+h+PAD_Y);}
  }

  function applyIncrementalUpdate(nextData,nextByName){
   const prevStale=Boolean(data?.stale),nextStale=Boolean(nextData?.stale);
   const changedGroups=[],changedDelays=[];
   for(const [name,prevNode] of layout.nodes){
    const nextNode=nextByName.get(name);if(!nextNode)continue;
    if(prevNode.delay_ms!==nextNode.delay_ms){prevNode.delay_ms=nextNode.delay_ms;changedDelays.push(prevNode);}
    if(isGroupNode(prevNode)&&prevNode.current!==nextNode.current){
     const prevCur=prevNode.current;prevNode.current=nextNode.current;
     changedGroups.push({node:prevNode,prevCur,nextCur:nextNode.current});
    }
   }
   for(const raw of nextData?.graph?.nodes||[])if(raw&&typeof raw.name==='string'&&!layout.nodes.has(raw.name))layout.allNodes.set(raw.name,raw);
   data=nextData;
   if(prevStale!==nextStale)updateAllSelectorInteractivity();
   const affected=[];
   for(const {node,prevCur,nextCur} of changedGroups){
    if(prevCur){const pe=edgeByKey.get(`${node.name}\0${prevCur}`);if(pe){pe.isCurrent=false;affected.push(pe);}if(node.type==='urltest')updateUrltestRow(node,prevCur);}
    if(nextCur){const ne=edgeByKey.get(`${node.name}\0${nextCur}`);if(ne){ne.isCurrent=true;affected.push(ne);}if(node.type==='urltest')updateUrltestRow(node,nextCur);}
    if(node.type==='selector')updateSelectorVisual(node);
   }
   for(const n of changedDelays){
    if(!isGroupNode(n)){const sub=nodeSubEls.get(n.name);if(sub)setText(sub,exitSubtitleText(n));}
    const refs=urltestRefs.get(n.name);
    if(refs)for(const {group,choice} of refs){const gn=layout.nodes.get(group);if(gn)updateUrltestRow(gn,choice);}
   }
   if(changedGroups.length){
    const sel=computeSelectedPath(),dragT=wireDrag?wireDrag.validTargets:null;
    if(selectedGroup){
     const oldPath=new Set();
     for(const [k,st] of edgeState)if(!st.dimmed&&st.kind==='current')oldPath.add(k);
     syncSelectionNodes(sel,dragT);
     const toRefresh=new Set(affected);
     for(const k of oldPath){const e=edgeByKey.get(k);if(e)toRefresh.add(e);}
     if(sel)for(const k of sel.pathEdges){const e=edgeByKey.get(k);if(e)toRefresh.add(e);}
     for(const e of toRefresh)updateSingleEdgeVisual(e,sel,dragT);
    }else for(const e of affected)updateSingleEdgeVisual(e,sel,dragT);
   }
   updateHeader();
  }

  function renderGraph({preservePositions=false}={}){
   if(!activeId)return;
   if(loading&&!data){showStateBox('正在读取出站画布…');updateHeader();return;}
   if(loadError&&!data){showStateBox(`读取出站画布失败：${loadError}`,true,true);updateHeader();return;}
   const msg=stateMessageFor(data);
   if(msg){
    if(data?.graph_state==='ok'&&Array.isArray(data.graph?.nodes))clearSavedLayout(getStorage(),activeId);
    layout=null;selectedGroup=null;positions=new Map();showStateBox(msg);updateHeader();return;
   }
   const prevPositions=preservePositions?positions:null;
   layout=computeLayout(data.graph);
   if(!layout.hasGroups){clearSavedLayout(getStorage(),activeId);selectedGroup=null;positions=new Map();showStateBox('配置里没有 selector 或 urltest 分组');updateHeader();return;}
   if(selectedGroup&&!layout.nodes.has(selectedGroup))selectedGroup=null;

   stateBox.hidden=true;
   const allValid=new Set(layout.allNodes.keys());
   if(!preservePositions)savedPositions=readSavedLayout(getStorage(),activeId,allValid);
   else for(const k of [...savedPositions.keys()])if(!allValid.has(k))savedPositions.delete(k);
   clearCaches();

   const nodesFrag=doc.createDocumentFragment();
   for(let c=0;c<layout.columns.length;c++){
    for(const node of layout.columns[c]){
     const card=el('article','ob-node');card.dataset.nodeName=node.name;card.dataset.nodeType=node.type;card.dataset.col=String(c);
     card.style.width=`${nodeWidthFor(node)}px`;

     const head=el('div','ob-node-head');
     if(c>0){const ip=el('span','ob-in-port');ip.setAttribute('aria-hidden','true');head.append(ip);}
     const headText=el('div','ob-node-head-text'),nameEl=el('div','ob-node-title',node.name);nameEl.title=node.name;
     const subEl=el('div','ob-node-sub',node.type==='selector'?`${(node.choices||[]).length} 个成员`:node.type==='urltest'?`${(node.choices||[]).length} 个成员 · 自动测速`:exitSubtitleText(node));
     headText.append(nameEl,subEl);nodeSubEls.set(node.name,subEl);

     const bk=node.type==='selector'?'selector':node.type==='urltest'?'urltest':'exit';
     head.append(headText,el('span',`ob-node-badge ob-badge-${bk}`,bk==='urltest'?'urltest · 自动':bk==='exit'?'出口':'selector'));

     if(isGroupNode(node)){
      head.classList.add('is-group-head');head.setAttribute('tabindex','0');head.setAttribute('role','button');head.setAttribute('aria-label',`选中分组 ${node.name}`);
      const op=el('span',`ob-out-port${node.type==='urltest'?' is-urltest':''}`);
      op.dataset.outPortGroup=node.name;op.dataset.outPortType=node.type;
      op.title=node.type==='selector'?'拖到出口上切换':'自动选择，不能拖';
      op.setAttribute('aria-hidden','true');head.append(op);outPortEls.set(node.name,op);
     }
     card.append(head);

     if(node.type==='selector'){
      const curRow=el('div','ob-selector-current'),curVal=el('strong','ob-selector-current-val',node.current||'—');
      curVal.title=node.current||'';curRow.append(el('span','ob-selector-current-label','当前：'),curVal);card.append(curRow);
      selectorCurEls.set(node.name,curVal);
      const childGroups=(node.choices||[]).filter(ch=>isGroupNode(layout.allNodes.get(ch)));
      if(childGroups.length){
       const drWrap=el('div','ob-drawer'),isOpen=openDrawers.has(node.name);
       if(isOpen)card.classList.add('has-open-drawer');
       const tBtn=el('button','ob-drawer-toggle');tBtn.type='button';tBtn.dataset.drawerGroup=node.name;tBtn.setAttribute('aria-expanded',String(isOpen));
       const arrow=el('span','ob-drawer-arrow',isOpen?'⌃':'⌄');arrow.setAttribute('aria-hidden','true');
       tBtn.append(el('span','',`子分组（${childGroups.length}）`),arrow);
       const listEl=el('div','ob-drawer-list');listEl.hidden=!isOpen;
       const items=new Map();
       for(const sub of childGroups){
        const it=el('div','ob-sub-item');it.dataset.subGroup=node.name;it.dataset.subChoice=sub;it.title='拖到画布上切换';
        const grip=el('span','ob-sub-grip','⠿');grip.setAttribute('aria-hidden','true');
        const lbl=el('span','ob-sub-name',sub);lbl.title=sub;
        const note=el('span','ob-sub-note');it.append(grip,lbl,note);listEl.append(it);items.set(sub,{el:it,note});
       }
       drWrap.append(tBtn,listEl);card.append(drWrap);drawerRefs.set(node.name,{toggle:tBtn,arrow,list:listEl,items});
      }
     }else if(node.type==='urltest'){
      const rowsWrap=el('div','ob-node-rows');
      for(const choice of node.choices||[]){
       const row=el('div','ob-row ob-row-urltest');row.dataset.group=node.name;row.dataset.choice=choice;
       let refs=urltestRefs.get(choice);if(!refs){refs=[];urltestRefs.set(choice,refs);}refs.push({group:node.name,choice});
       const dot=el('span','ob-row-dot');dot.setAttribute('aria-hidden','true');
       const lbl=el('span','ob-row-name',choice);lbl.title=choice;
       const meta=el('span','ob-row-meta');row.append(dot,lbl,meta);rowsWrap.append(row);
       urltestRowEls.set(`${node.name}\0${choice}`,{row,meta});
      }
      card.append(rowsWrap);
     }
     nodesFrag.append(card);nodeEls.set(node.name,card);
    }
   }
   nodesLayer.replaceChildren(nodesFrag);

   // Batched DOM read pass
   for(const [name,elNode] of nodeEls){
    const w=elNode.offsetWidth||nodeWidthFor(layout.nodes.get(name)),h=elNode.offsetHeight||88;
    nodeWidths.set(name,w);nodeHeights.set(name,h);
    const mid=elNode.firstElementChild?elNode.firstElementChild.offsetHeight/2:22;
    headMidY.set(name,mid);
    if(outPortEls.has(name))outPortOffsets.set(name,{dx:w,dy:mid});
   }

   // Batched DOM write pass
   positions=resolvePositions(layout,nodeHeights,savedPositions,prevPositions);
   for(const [name,pos] of positions){const n=nodeEls.get(name);if(n){n.style.left=`${pos.x}px`;n.style.top=`${pos.y}px`;}}

   const svgFrag=doc.createDocumentFragment();
   for(const edge of [...layout.edges].sort((a,b)=>Number(a.isCurrent)-Number(b.isCurrent))){
    const k=`${edge.from}\0${edge.to}`;edgeByKey.set(k,edge);
    let ol=edgesByFrom.get(edge.from);if(!ol){ol=[];edgesByFrom.set(edge.from,ol);}ol.push(edge);
    let il=edgesByTo.get(edge.to);if(!il){il=[];edgesByTo.set(edge.to,il);}il.push(edge);
    const p=svgEl('path',{class:`ob-edge ob-edge-${edge.isCurrent?'current':'candidate'}`,'data-from':edge.from,'data-to':edge.to});
    svgFrag.append(p);edgePaths.set(k,p);
   }
   edgesSvg.replaceChildren(svgFrag);
   updateAllGroupContents();updateAllEdgeGeometry();applyTransform({syncHeader:true});

   if(!tourCheckedForShow){
    tourCheckedForShow=true;
    if(!readTourDone(getStorage()))root.requestAnimationFrame(()=>{if(activeId&&layout?.hasGroups)openTour();});
   }
  }

  // ---- Guided Tour ----
  function rectForEl(t,pad=6){
   if(!t)return null;const r=t.getBoundingClientRect();
   return r&&(r.width||r.height)?{x:r.left-pad,y:r.top-pad,w:r.width+pad*2,h:r.height+pad*2}:null;
  }
  function rectForExitCol(){
   if(!layout?.hasGroups||layout.exitCol<0)return null;
   let x1=Infinity,y1=Infinity,x2=-Infinity,y2=-Infinity;
   for(const ex of layout.columns[layout.exitCol]||[]){
    const c=nodeEls.get(ex.name);if(!c)continue;const r=c.getBoundingClientRect();if(!r.width&&!r.height)continue;
    x1=Math.min(x1,r.left);y1=Math.min(y1,r.top);x2=Math.max(x2,r.right);y2=Math.max(y2,r.bottom);
   }
   if(!Number.isFinite(x1))return null;
   const sr=stage.getBoundingClientRect(),top=Math.max(sr.top+8,y1-6),bot=Math.min(sr.bottom-8,y2+6);
   return {x:x1-6,y:top,w:(x2-x1)+12,h:Math.max(48,bot-top)};
  }

  function buildTourSteps(){
   if(!layout?.hasGroups)return [];
   const steps=[];
   let first=(layout.columns[0]||[]).find(n=>n.type==='selector')||[...layout.nodes.values()].find(n=>n.type==='selector')||layout.columns[0]?.[0];
   steps.push({id:'wire',title:'拖线切换出口',text:'从分组右侧的绿点拖线到亮绿框的出口，就切换过去。',getRect:()=>rectForEl(first?outPortEls.get(first.name):null,8)});
   let firstDr=null;
   for(const n of layout.nodes.values())if(n.type==='selector'&&drawerRefs.has(n.name)){firstDr=drawerRefs.get(n.name).toggle;break;}
   if(firstDr)steps.push({id:'drawer',title:'拖出子分组',text:'打开“子分组”，把子分组拖到画布上松开，就切换到它。',getRect:()=>rectForEl(firstDr,6)});
   let child=null;
   for(let c=1;c<layout.columns.length;c++)if(c!==layout.exitCol&&layout.columns[c]?.length){child=layout.columns[c][0];break;}
   steps.push({id:'collapse',title:'自动收起',text:'切回出口后，没人用的子分组会自动收起。',getRect:()=>child?rectForEl(nodeEls.get(child.name),6):(rectForExitCol()||rectForEl(stage,0))});
   steps.push({id:'controls',title:'调整画面',text:'拖标题摆放节点，“重置布局”恢复。滚轮平移，Ctrl + 滚轮缩放。',getRect:()=>rectForEl(toolbar,6)});
   return steps;
  }

  function positionTourStep(){
   if(!tourState)return;
   const {steps,index}=tourState,st=steps[index];if(!st){closeTour(true);return;}
   setText(tourStepEl,`${index+1} / ${steps.length}`);setText(tourTitleEl,st.title);setText(tourTextEl,st.text);
   setText(tourNextBtn,index===steps.length-1?'完成':'下一步');
   tourLayer.dataset.tourStep=String(index+1);tourLayer.dataset.tourTotal=String(steps.length);tourLayer.dataset.tourId=st.id;
   const vw=root.innerWidth||1280,vh=root.innerHeight||800;
   const rect=st.getRect()||{x:vw/2-60,y:vh/2-24,w:120,h:48};
   tourRing.style.left=`${Math.round(rect.x)}px`;tourRing.style.top=`${Math.round(rect.y)}px`;
   tourRing.style.width=`${Math.round(rect.w)}px`;tourRing.style.height=`${Math.round(rect.h)}px`;
   const cw=Math.min(320,vw-24),ch=tourCard.offsetHeight||190;
   let cx=rect.x+rect.w+16,cy=rect.y;
   if(cx+cw>vw-12){if(rect.x-cw-16>=12)cx=rect.x-cw-16;else{cx=Math.max(12,Math.min(vw-cw-12,rect.x));cy=rect.y+rect.h+16;}}
   if(cy+ch>vh-12)cy=Math.max(12,Math.min(vh-ch-12,rect.y-ch-16));
   tourCard.style.left=`${Math.round(cx)}px`;tourCard.style.top=`${Math.round(Math.max(12,Math.min(vh-ch-12,cy)))}px`;
  }
  function openTour(){if(!layout?.hasGroups)return;const steps=buildTourSteps();if(!steps.length)return;tourState={steps,index:0};tourLayer.hidden=false;positionTourStep();}
  function closeTour(markDone=true){if(markDone&&tourState)writeTourDone(getStorage());tourState=null;tourLayer.hidden=true;delete tourLayer.dataset.tourStep;delete tourLayer.dataset.tourTotal;delete tourLayer.dataset.tourId;}
  function nextTour(){if(!tourState)return;if(tourState.index+1>=tourState.steps.length)closeTour(true);else{tourState.index++;positionTourStep();}}

  // ---- Ghost & Merge ----
  function showGhost(x,y,text,mod=''){
   clearTimeout(mergeTimer);mergeTimer=null;
   if(!activeGhostEl||!ghostLayer.contains(activeGhostEl)){activeGhostEl=el('div','ob-ghost');ghostLayer.replaceChildren(activeGhostEl);}
   activeGhostEl.className=mod?`ob-ghost ${mod}`:'ob-ghost';
   activeGhostEl.style.left=`${Math.round(x)}px`;activeGhostEl.style.top=`${Math.round(y)}px`;setText(activeGhostEl,text);
   return activeGhostEl;
  }
  function startMergeAnimation(fx,fy,tx,ty,title){
   clearGhost();const g=showGhost(fx,fy,title,'is-merge');
   root.requestAnimationFrame(()=>{if(activeGhostEl!==g)return;g.style.left=`${Math.round(tx)}px`;g.style.top=`${Math.round(ty)}px`;g.classList.add('is-moving');});
   mergeTimer=setTimeout(()=>{if(activeGhostEl===g)clearGhost();},390);
  }

  // ---- Data Fetch & Switch ----
  const fetchGraph=(id,signal)=>read(`/api/v1/web/agents/${encodeURIComponent(id)}/outbound-graph`,signal);

  function applyFetchedData(next,{forcePaint=false}={}){
   lastLoadedAt=Date.now();loading=false;loadError='';
   if(toast?.kind==='refresh-failed'||(toast?.kind==='switch-unknown'&&next?.graph_state==='ok'))setToast('','');
   if(!forcePaint&&data?.graph_state==='ok'&&next?.graph_state==='ok'&&layout?.hasGroups){
    const nextByName=sameTopology(layout,next.graph);
    if(nextByName){applyIncrementalUpdate(next,nextByName);return;}
   }
   const had=Boolean(layout?.hasGroups&&data?.graph_state==='ok'&&next?.graph_state==='ok');
   data=next;renderGraph({preservePositions:had&&!forcePaint});
  }

  async function load(forcePaint=false){
   if(!activeId)return;const targetId=activeId;
   fetchController?.abort();const controller=new AbortController();fetchController=controller;
   if(!data){loading=true;loadError='';renderGraph();}
   try{
    const next=await fetchGraph(targetId,controller.signal);
    if(controller!==fetchController||targetId!==activeId||controller.signal.aborted)return;
    applyFetchedData(next,{forcePaint});
   }catch(err){
    if(controller!==fetchController||targetId!==activeId||controller.signal.aborted||err?.name==='AbortError')return;
    loading=false;if(!data){loadError=err?.message||'请求失败';renderGraph();}
   }
  }

  async function refreshAfterConfirmedSwitch(targetId,groupName,expected){
   fetchController?.abort();const controller=new AbortController();fetchController=controller;
   const wait=ms=>new Promise((res,rej)=>{
    if(controller.signal.aborted){rej(Object.assign(new Error('aborted'),{name:'AbortError'}));return;}
    const t=setTimeout(()=>{controller.signal.removeEventListener('abort',ab);res();},ms);
    function ab(){clearTimeout(t);rej(Object.assign(new Error('aborted'),{name:'AbortError'}));}
    controller.signal.addEventListener('abort',ab,{once:true});
   });
   try{
    for(let i=0;i<5;i++){
     const latest=await fetchGraph(targetId,controller.signal);
     if(controller!==fetchController||targetId!==activeId||controller.signal.aborted)return;
     if(latest?.graph?.nodes?.find(n=>n.name===groupName)?.current===expected){applyFetchedData(latest);return;}
     if(i<4)await wait(300);
    }
    throw new Error('画布尚未返回已确认的选择');
   }catch(err){
    if(controller!==fetchController||targetId!==activeId||controller.signal.aborted||err?.name==='AbortError')return;
    setToast('warning','已切换，画布刷新失败，稍后重试',{kind:'refresh-failed'});
   }
  }

  async function triggerSwitch(groupName,choiceName,dropPos=null){
   if(!activeId||!layout?.hasGroups||!data||data.stale||switching)return false;
   const gNode=layout.nodes.get(groupName);
   if(!gNode||gNode.type!=='selector'||!(gNode.choices||[]).includes(choiceName))return false;
   if(gNode.current===choiceName){setToast('info',`${choiceName} 已经是 ${groupName} 的当前选择`,{autoHideMs:2000,kind:'already-current'});return false;}
   const token=csrf();
   if(!token){setToast('error','切换失败：等待安全会话（已保持原出站）',{kind:'switch-error'});return false;}

   const targetId=activeId,wasVisible=layout.nodes.has(choiceName);
   const ghostPos=dropPos?{x:Math.max(8,Math.round(dropPos.x-GROUP_WIDTH/2)),y:Math.max(8,Math.round(dropPos.y-22))}:null;
   const controller=new AbortController(),op={group:groupName,choice:choiceName,drop:dropPos,ghostPos,wasVisible,controller};
   switching=op;
   setToast('info',`正在切换 ${groupName} → ${choiceName}…`,{kind:'switching'});
   updateAllSelectorInteractivity();
   clearSwitchingPath();
   if(ghostPos){
    showGhost(ghostPos.x,ghostPos.y,`${choiceName} · 切换中…`,'is-switching');
    ensureSvgBounds(ghostPos.x+GROUP_WIDTH+PAD_X,ghostPos.y+60+PAD_Y);
    switchingPathEl=svgEl('path',{class:'ob-edge ob-edge-switching','data-from':groupName,'data-to':choiceName});
    edgesSvg.append(switchingPathEl);updateSwitchingOverlayPath();
   }else{
    const exEdge=edgeByKey.get(`${groupName}\0${choiceName}`);
    if(exEdge)updateHighlights({edgesToUpdate:[exEdge]});
    else if(wasVisible){
     switchingPathEl=svgEl('path',{class:'ob-edge ob-edge-switching','data-from':groupName,'data-to':choiceName});
     edgesSvg.append(switchingPathEl);updateSwitchingOverlayPath();
    }
   }

   const deadline=Date.now()+switchBudgetMs;
   let rejAb;const aborted=new Promise((_,r)=>{rejAb=r;});
   const onAb=()=>rejAb(Object.assign(new Error('操作已取消'),{name:'AbortError'}));
   controller.signal.addEventListener('abort',onAb,{once:true});
   const timer=setTimeout(()=>{rejAb(Object.assign(new Error('切换等待超时'),{name:'TimeoutError',definite:false}));controller.abort();},switchBudgetMs);
   const bounded=p=>Promise.race([p,aborted]);
   const wait=ms=>bounded(new Promise(res=>{const t=setTimeout(dn,Math.min(ms,Math.max(0,deadline-Date.now())));function dn(){clearTimeout(t);controller.signal.removeEventListener('abort',dn);res();}controller.signal.addEventListener('abort',dn,{once:true});}));

   async function req(path,opts={}){
    if(controller.signal.aborted)throw Object.assign(new Error('操作已取消'),{name:'AbortError'});
    const res=await bounded(fetcher(path,{cache:'no-store',...opts,signal:controller.signal}));
    if(res.status===401){unauthorized();throw Object.assign(new Error('authentication required'),{name:'AbortError'});}
    let body=null;try{body=await bounded(res.json());}catch{}
    if(!res.ok)throw Object.assign(new Error(translateSwitchError(body?.error?.code,body?.error?.message||res.statusText)),{definite:opts.method==='POST'&&res.status>=400&&res.status<500});
    if(!body||typeof body!=='object')throw Object.assign(new Error('无效响应'),{definite:false});
    return body;
   }

   const requestID=root.crypto.randomUUID().replaceAll('-','');
   let confirmed=null,failErr=null;
   try{
    const acc=await req(`/api/v1/web/agents/${encodeURIComponent(targetId)}/outbounds/switch`,{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':token},body:JSON.stringify({request_id:requestID,selector:groupName,choice:choiceName})});
    if(!acc?.job_id)throw Object.assign(new Error('未取得任务编号'),{definite:false});
    let job;
    do{
     job=await req(`/api/v1/web/jobs/${encodeURIComponent(acc.job_id)}`);
     if(['success','failed','expired'].includes(job.operation_status))break;
     await wait(switchPollMs);
    }while(!controller.signal.aborted);
    if(job.operation_status==='expired')throw Object.assign(new Error('切换任务已过期（可能因暂停或超时）'),{definite:true});
    if(job.operation_status!=='success'||job.result?.success===false)throw Object.assign(new Error(translateSwitchError(job.result?.error_category,job.result?.error_message||'切换失败')),{definite:true});
    const cur=job.result?.measurement?.selector_switch?.current;
    if(job.result?.success!==true||cur!==choiceName)throw Object.assign(new Error('切换读回与目标不一致'),{definite:false});
    confirmed=cur;
   }catch(e){failErr=e;}finally{clearTimeout(timer);controller.signal.removeEventListener('abort',onAb);}

   if(switching!==op||targetId!==activeId)return false;
   switching=null;clearSwitchingPath();clearGhost();

   if(confirmed!==null){
    if(ghostPos&&!wasVisible){savedPositions.set(confirmed,{x:ghostPos.x,y:ghostPos.y});writeSavedLayout(getStorage(),activeId,savedPositions,positions);}
    applyFetchedData({...data,graph:{...data.graph,nodes:(data.graph?.nodes||[]).map(n=>n.name===groupName?{...n,current:confirmed}:n)}},{forcePaint:false});
    updateAllSelectorInteractivity();
    if(ghostPos&&wasVisible){
     const tp=positions.get(confirmed);if(tp)startMergeAnimation(ghostPos.x,ghostPos.y,tp.x,tp.y,confirmed);
     setToast('success',`已切换 ${groupName} → ${confirmed}`,{autoHideMs:3000,kind:'switch-success'});
    }else setToast('success',`已切换 ${groupName} → ${confirmed}`,{autoHideMs:3000,kind:'switch-success'});
    onSwitched(targetId);void refreshAfterConfirmedSwitch(targetId,groupName,confirmed);
    return true;
   }

   updateAllSelectorInteractivity();
   const re=edgeByKey.get(`${groupName}\0${choiceName}`);if(re)updateHighlights({edgesToUpdate:[re]});
   if(failErr?.name==='AbortError')return false;
   if(failErr?.definite)setToast('error',`切换失败：${failErr.message||'切换失败'}（已保持原出站）`,{kind:'switch-error'});
   else setToast('warning','切换结果确认中…',{kind:'switch-unknown'});
   void load(false);
   return false;
  }

  // ---- Drag Helpers ----
  function releaseCap(pid){if(pid==null)return;try{if(stage.hasPointerCapture?.(pid))stage.releasePointerCapture(pid);}catch{}}
  function cancelWireDrag(){
   if(!wireDrag)return;releaseCap(wireDrag.pointerId);wireDrag=null;
   if(dragPathEl){dragPathEl.remove();dragPathEl=null;}
   stage.classList.remove('is-wire-dragging');clearWireDragNodeClasses();updateHighlights();
  }
  function cancelSubDrag(){
   if(!subDrag)return;releaseCap(subDrag.pointerId);subDrag=null;
   if(dragPathEl){dragPathEl.remove();dragPathEl=null;}
   stage.classList.remove('is-sub-dragging');if(!switching)clearGhost();
  }
  function cancelNodeDrag(){if(!nodeDrag)return;releaseCap(nodeDrag.pointerId);nodeDrag.nodeEl.classList.remove('is-dragging');stage.classList.remove('is-node-dragging');nodeDrag=null;}
  function cancelPanDrag(){if(!panDrag)return;releaseCap(panDrag.pointerId);stage.classList.remove('is-panning');panDrag=null;}
  function cancelAllDrags(){cancelWireDrag();cancelSubDrag();cancelNodeDrag();cancelPanDrag();}

  function hitTestNodeAt(cx,cy){
   const domHit=doc.elementFromPoint(cx,cy)?.closest?.('.ob-node');
   return domHit&&nodesLayer.contains(domHit)?domHit.dataset.nodeName:null;
  }

  // ---- Events ----
  const sig={signal:events.signal};
  nav?.addEventListener('click',e=>{if(e.target.closest('[data-clear-filter]')){onClearFilter();return;}const b=e.target.closest('[data-ob-agent]');if(b)select(b.dataset.obAgent);},sig);
  prevBtn.addEventListener('click',()=>stepMachine(-1),sig);
  nextBtn.addEventListener('click',()=>stepMachine(1),sig);
  asideToggle.addEventListener('click',()=>{asideCollapsed=!asideCollapsed;writeAsideCollapsed(getStorage(),asideCollapsed);applyAsideCollapsed({syncTransform:true});},sig);
  tourBtn.addEventListener('click',()=>openTour(),sig);
  tourBackdrop.addEventListener('click',()=>nextTour(),sig);
  tourNextBtn.addEventListener('click',()=>nextTour(),sig);
  tourSkipBtn.addEventListener('click',()=>closeTour(true),sig);
  candidatesBtn.addEventListener('click',()=>{showAllCandidates=!showAllCandidates;candidatesBtn.setAttribute('aria-pressed',String(showAllCandidates));updateHighlights();},sig);
  resetBtn.addEventListener('click',()=>{if(!activeId)return;clearSavedLayout(getStorage(),activeId);savedPositions=new Map();positions=new Map();selectedGroup=null;panX=0;panY=0;zoom=1;renderGraph({preservePositions:false});},sig);
  zoomOutBtn.addEventListener('click',()=>setZoom(zoom-ZOOM_STEP),sig);
  zoomInBtn.addEventListener('click',()=>setZoom(zoom+ZOOM_STEP),sig);
  zoomLabelBtn.addEventListener('click',()=>setZoom(1),sig);

  stage.addEventListener('wheel',e=>{
   if(!layout?.hasGroups)return;e.preventDefault();
   if(e.ctrlKey||e.metaKey){setZoom(zoom+(e.deltaY<0?ZOOM_STEP:-ZOOM_STEP),e.clientX,e.clientY);return;}
   if(e.shiftKey)panX-=(e.deltaX!==0?e.deltaX:e.deltaY);
   else{panX-=e.deltaX;panY-=e.deltaY;}
   applyTransform();
  },{passive:false,signal:events.signal});

  stage.addEventListener('pointerdown',e=>{
   if(e.button!==0||(e.pointerType==='touch'&&e.isPrimary===false)||!layout?.hasGroups)return;
   if(e.target.closest('.ob-toast')||e.target.closest('.ob-state-box'))return;

   const outPort=e.target.closest('.ob-out-port');
   if(outPort){
    e.preventDefault();e.stopPropagation();if(data?.stale||switching)return;
    const gName=outPort.dataset.outPortGroup,gNode=layout.nodes.get(gName);
    if(!gNode||gNode.type!=='selector')return;
    const start=getOutPortWorldCoords(gName);if(!start)return;
    const sr=stage.getBoundingClientRect();
    wireDrag={group:gName,startX:start.x,startY:start.y,validTargets:new Set((gNode.choices||[]).filter(c=>layout.nodes.has(c))),hoveredTarget:null,stageRect:sr,pointerId:e.pointerId};
    try{stage.setPointerCapture?.(e.pointerId);}catch{}
    dragPathEl=svgEl('path',{class:'ob-edge ob-edge-drag'});
    const pt=clientToWorld(e.clientX,e.clientY,sr);
    dragPathEl.setAttribute('d',bezierPath(start.x,start.y,pt.x,pt.y));edgesSvg.append(dragPathEl);
    stage.classList.add('is-wire-dragging');updateHighlights();return;
   }

   const subItem=e.target.closest('.ob-sub-item');
   if(subItem){
    e.preventDefault();e.stopPropagation();if(data?.stale||switching)return;
    const gName=subItem.dataset.subGroup,cName=subItem.dataset.subChoice,gNode=layout.nodes.get(gName);
    if(!gNode||gNode.type!=='selector'||!cName)return;
    const sp=getOutPortWorldCoords(gName);if(!sp)return;
    const sr=stage.getBoundingClientRect(),pt=clientToWorld(e.clientX,e.clientY,sr);
    subDrag={group:gName,choice:cName,portX:sp.x,portY:sp.y,startClientX:e.clientX,startClientY:e.clientY,worldX:pt.x,worldY:pt.y,moved:false,stageRect:sr,pointerId:e.pointerId};
    return;
   }

   if(e.target.closest('.ob-drawer-toggle'))return;

   const head=e.target.closest('.ob-node-head');
   if(head){
    const nodeEl=head.closest('.ob-node'),name=nodeEl?.dataset.nodeName,pos=name?positions.get(name):null;
    if(!pos)return;e.stopPropagation();
    nodeDrag={name,nodeEl,startClientX:e.clientX,startClientY:e.clientY,startX:pos.x,startY:pos.y,moved:false,pointerId:e.pointerId};
    return;
   }

   if(!e.target.closest('.ob-node')){
    e.preventDefault();
    panDrag={startClientX:e.clientX,startClientY:e.clientY,startPanX:panX,startPanY:panY,moved:false,pointerId:e.pointerId};
   }
  },sig);

  root.addEventListener('pointermove',e=>{
   if(wireDrag&&dragPathEl){
    const pt=clientToWorld(e.clientX,e.clientY,wireDrag.stageRect);
    dragPathEl.setAttribute('d',bezierPath(wireDrag.startX,wireDrag.startY,pt.x,pt.y));
    const hit=hitTestNodeAt(e.clientX,e.clientY);
    const nextH=hit&&wireDrag.validTargets.has(hit)?hit:null;
    if(nextH!==wireDrag.hoveredTarget){
     if(wireDrag.hoveredTarget)nodeEls.get(wireDrag.hoveredTarget)?.classList.remove('is-drop-hover');
     if(nextH)nodeEls.get(nextH)?.classList.add('is-drop-hover');
     wireDrag.hoveredTarget=nextH;
    }
    return;
   }
   if(subDrag){
    const pt=clientToWorld(e.clientX,e.clientY,subDrag.stageRect);subDrag.worldX=pt.x;subDrag.worldY=pt.y;
    if(!subDrag.moved&&Math.hypot(e.clientX-subDrag.startClientX,e.clientY-subDrag.startClientY)>=DRAG_THRESHOLD){
     subDrag.moved=true;try{stage.setPointerCapture?.(subDrag.pointerId);}catch{}
     stage.classList.add('is-sub-dragging');dragPathEl=svgEl('path',{class:'ob-edge ob-edge-drag'});edgesSvg.append(dragPathEl);
    }
    if(subDrag.moved){
     const gx=pt.x-GROUP_WIDTH/2,gy=pt.y-22;
     showGhost(gx,gy,`${subDrag.choice} · 松开切换`);
     if(dragPathEl)dragPathEl.setAttribute('d',bezierPath(subDrag.portX,subDrag.portY,gx,pt.y));
    }
    return;
   }
   if(nodeDrag){
    const dx=e.clientX-nodeDrag.startClientX,dy=e.clientY-nodeDrag.startClientY;
    if(!nodeDrag.moved&&Math.hypot(dx,dy)>=DRAG_THRESHOLD){
     nodeDrag.moved=true;try{stage.setPointerCapture?.(nodeDrag.pointerId);}catch{}
     nodeDrag.nodeEl.classList.add('is-dragging');stage.classList.add('is-node-dragging');
    }
    if(nodeDrag.moved){
     const pos=positions.get(nodeDrag.name);
     if(pos){
      pos.x=Math.max(8,nodeDrag.startX+dx/zoom);pos.y=Math.max(8,nodeDrag.startY+dy/zoom);
      nodeDrag.nodeEl.style.left=`${pos.x}px`;nodeDrag.nodeEl.style.top=`${pos.y}px`;updateEdgesForNode(nodeDrag.name);
     }
    }
    return;
   }
   if(panDrag){
    const dx=e.clientX-panDrag.startClientX,dy=e.clientY-panDrag.startClientY;
    if(!panDrag.moved&&Math.hypot(dx,dy)>=DRAG_THRESHOLD){
     panDrag.moved=true;try{stage.setPointerCapture?.(panDrag.pointerId);}catch{}
     stage.classList.add('is-panning');
    }
    if(panDrag.moved){panX=panDrag.startPanX+dx;panY=panDrag.startPanY+dy;applyTransform();}
   }
  },sig);

  root.addEventListener('pointerup',e=>{
   if(wireDrag){
    const {group,validTargets}=wireDrag,hit=hitTestNodeAt(e.clientX,e.clientY);
    cancelWireDrag();if(hit&&validTargets.has(hit))void triggerSwitch(group,hit,null);return;
   }
   if(subDrag){
    const {group,choice,moved,stageRect}=subDrag,pt=clientToWorld(e.clientX,e.clientY,stageRect);
    cancelSubDrag();
    if(!moved)setToast('info','拖到画布上松开才会切换',{autoHideMs:2200,kind:'sub-hint'});
    else if(stage.contains(doc.elementFromPoint(e.clientX,e.clientY)))void triggerSwitch(group,choice,pt);
    return;
   }
   if(nodeDrag){
    const {name,nodeEl,moved,pointerId}=nodeDrag;releaseCap(pointerId);nodeDrag=null;
    nodeEl.classList.remove('is-dragging');stage.classList.remove('is-node-dragging');
    if(moved){
     suppressNextHeaderClick=true;setTimeout(()=>{suppressNextHeaderClick=false;},0);
     const pos=positions.get(name);
     if(pos&&activeId){savedPositions.set(name,{x:Math.round(pos.x),y:Math.round(pos.y)});writeSavedLayout(getStorage(),activeId,savedPositions,positions);}
    }
    return;
   }
   if(panDrag){
    const wasPan=panDrag.moved;releaseCap(panDrag.pointerId);panDrag=null;stage.classList.remove('is-panning');
    if(!wasPan&&selectedGroup){selectedGroup=null;updateHighlights();}
   }
  },sig);

  root.addEventListener('pointercancel',()=>cancelAllDrags(),sig);
  root.addEventListener('blur',()=>cancelAllDrags(),sig);
  root.addEventListener('keydown',e=>{
   if(e.key!=='Escape')return;
   if(tourState){e.preventDefault();closeTour(true);return;}
   if(wireDrag){e.preventDefault();cancelWireDrag();return;}
   if(subDrag){e.preventDefault();cancelSubDrag();}
  },sig);
  root.addEventListener('resize',()=>{if(tourState)positionTourStep();if(layout?.hasGroups)applyTransform();},sig);

  nodesLayer.addEventListener('click',e=>{
   if(e.target.closest('.ob-out-port')||e.target.closest('.ob-sub-item'))return;
   const drBtn=e.target.closest('.ob-drawer-toggle');
   if(drBtn){if(drBtn.dataset.drawerGroup)toggleDrawer(drBtn.dataset.drawerGroup);return;}
   const head=e.target.closest('.ob-node-head.is-group-head');
   if(head){
    if(suppressNextHeaderClick){suppressNextHeaderClick=false;return;}
    const name=head.closest('.ob-node')?.dataset.nodeName;if(!name)return;
    selectedGroup=selectedGroup===name?null:name;updateHighlights();
   }
  },sig);

  nodesLayer.addEventListener('keydown',e=>{
   if(e.key!=='Enter'&&e.key!==' ')return;
   const head=e.target.closest('.ob-node-head.is-group-head');if(!head)return;
   e.preventDefault();const name=head.closest('.ob-node')?.dataset.nodeName;if(!name)return;
   selectedGroup=selectedGroup===name?null:name;updateHighlights();
  },sig);

  doc.addEventListener('visibilitychange',()=>{if(activeId&&!doc.hidden&&Date.now()-lastLoadedAt>=refreshMs)void load(false);},sig);

  function stopTimer(){if(refreshTimer!==null){clearInterval(refreshTimer);refreshTimer=null;}}
  function startTimer(){stopTimer();refreshTimer=setInterval(()=>{if(activeId&&!doc.hidden)void load(false);},refreshMs);}

  function show(agentId){
   const nextId=agentId||null;if(nextId===activeId)return;
   cancelAllDrags();closeTour(false);switching?.controller.abort();switching=null;clearSwitchingPath();clearGhost();
   fetchController?.abort();fetchController=null;setToast('','');stopTimer();
   activeId=nextId;data=null;layout=null;savedPositions=new Map();positions=new Map();openDrawers=new Set();
   selectedGroup=null;showAllCandidates=false;panX=0;panY=0;zoom=1;loading=false;loadError='';tourCheckedForShow=false;
   clearCaches();renderNav();
   if(!activeId)return;updateHeader();startTimer();void load(true);
  }
  function close(){show(null);events.abort();}

  return {show,updateAgents,refresh:()=>load(false),close,activeId:()=>activeId};
 }

 const api={create,computeLayout,sameTopology,resolvePositions,readSavedLayout,writeSavedLayout,navBadge,formatAgo,formatDelay,stateMessageFor,LAYOUT_KEY_PREFIX,TOUR_DONE_KEY,ASIDE_COLLAPSED_KEY,LAYOUT_SCHEMA_VERSION};
 if(typeof module==='object'&&module.exports)module.exports=api;
 else root.OutboundCanvas=api;
})(typeof globalThis==='object'?globalThis:this);
