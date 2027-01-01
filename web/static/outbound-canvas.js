/* Outbound topology canvas: pure DOM + SVG Bézier edges, no external libraries. */
(function(root){
 'use strict';
 const SVG_NS='http://www.w3.org/2000/svg';
 const LAYOUT_KEY_PREFIX='probe.outboundCanvas.layout.';
 const TOUR_DONE_KEY='probe.outboundCanvas.tourDone.v2';
 const EXIT_SORT_KEY='probe.outboundCanvas.exitSort';
 const EXIT_COLLAPSED_KEY='probe.outboundCanvas.exitCollapsed';
 const EXIT_SORTS=[['pull','按拉出顺序'],['used','正在用的排前面'],['delay','按延迟'],['name','按名称']];
 const ASIDE_COLLAPSED_KEY='probe.outboundCanvas.asideCollapsed';
 const LAYOUT_SCHEMA_VERSION=3;
 const GROUP_WIDTH=220,EXIT_WIDTH=184,COL_STEP=300,EXIT_GAP=COL_STEP-GROUP_WIDTH,NODE_GAP=16,PAD_X=32,PAD_Y=16,PAN_MARGIN=200;
 // Reserve the height of an exit card with its connectivity result visible.
 const CLEARANCE=12,EXIT_PLACEMENT_HEIGHT=70;
 const MIN_ZOOM=0.5,MAX_ZOOM=2.0,ZOOM_STEP=0.1,DRAG_THRESHOLD=4;
 const MIN_FIT_ZOOM=0.8,TOUCH_WIRE_SNAP=24;
 const TOUCH_VIEW_HELP='单指拖空白处平移，双指缩放。';
 const DEFAULT_REFRESH_MS=30000,DEFAULT_SWITCH_BUDGET_MS=30000,DEFAULT_SWITCH_POLL_MS=250;
 const MAX_DELAY_BATCH_NAMES=64;
 const DEFAULT_TRAFFIC_POLL_MS=2000,DEFAULT_DELAY_POLL_MS=1000,OVERVIEW_MAX_CONCURRENT=4;

 const compareExitNames=new Intl.Collator('zh-CN',{numeric:true,sensitivity:'base'}).compare;
 const isGroupNode=n=>Boolean(n&&(n.type==='selector'||n.type==='urltest'));
 const nodeWidthFor=n=>isGroupNode(n)?GROUP_WIDTH:EXIT_WIDTH;
 const placementHeight=(node,height)=>isGroupNode(node)?height||88:Math.max(EXIT_PLACEMENT_HEIGHT,height||0);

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

 function computeTrafficFlow(upBps,downBps){
  const up=Math.max(0,Number(upBps)||0),down=Math.max(0,Number(downBps)||0),total=up+down;
  if(!Number.isFinite(total)||total<1000)return {upBps:up,downBps:down,totalBps:Number.isFinite(total)?total:0,active:false,level:0,durationSec:0,opacity:0};
  const level=Math.max(0,Math.min(1,Math.log10(total/1000)/6));
  const durationSec=4-3.6*level;
  const opacity=0.35+0.65*level;
  return {upBps:up,downBps:down,totalBps:total,active:true,level,durationSec,opacity};
 }

 function formatTrafficRate(bps){
  let v=Math.max(0,Number(bps)||0);
  if(!Number.isFinite(v))v=0;
  const units=['B','KB','MB','GB'];
  let i=0;
  while(v>=1000&&i<units.length-1){v/=1000;i++;}
  return `${i===0?Math.round(v):v.toFixed(1)} ${units[i]}/s`;
 }

 function formatEdgeTrafficTooltip(upBps,downBps){
  return `↑ ${formatTrafficRate(upBps)} ↓ ${formatTrafficRate(downBps)}`;
 }

 function translateDelayError(code){
  switch(code){
   case 'unsupported': return '需升级 Agent';
   case 'delay_running': return '正在测试，请稍候';
   case 'offline': return '机器离线';
   case 'clash_unavailable': return 'Clash API 不可用';
   case 'invalid_names': return '节点已变化，请刷新后重试';
   default: return '测试失败';
  }
 }

 function overviewStatusForAgent(agent){
  if(!agent)return {text:'状态未知',tone:'muted'};
  if(agent.disabled_at)return {text:'已暂停',tone:'muted'};
  if(agent.online===false)return {text:'离线',tone:'muted'};
  const out=agent.outbounds;
  if(!out||!out.configured||out.status==='not_detected')return {text:'未配置 Clash API',tone:'muted'};
  if(compareVersionOlderThan160(agent.version))return {text:'Agent 需升级',tone:'warn'};
  if(out.status==='auth_required')return {text:'Clash API 设置了密钥',tone:'warn'};
  if(out.stale)return {text:'数据已过期',tone:'warn'};
  if(out.available===false)return {text:'Clash API 不可用',tone:'warn'};
  return null;
 }

 function overviewStatusForGraph(d){
  if(!d)return {text:'读取失败',tone:'warn'};
  if(d.graph_state==='agent_outdated')return {text:'Agent 需升级',tone:'warn'};
  if(d.graph_state==='too_many')return {text:'出站太多，无法显示',tone:'warn'};
  if(d.stale)return {text:'数据已过期',tone:'warn'};
  if(d.graph_state==='ok'){
   return (d.graph?.nodes||[]).some(isGroupNode)?null:{text:'没有可显示的分组',tone:'muted'};
  }
  if(!d.configured||d.status==='not_detected')return {text:'未配置 Clash API',tone:'muted'};
  if(d.status==='auth_required')return {text:'Clash API 设置了密钥',tone:'warn'};
  return {text:'Clash API 不可用',tone:'warn'};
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

 // Follow the current choice from each top-level group. Index all final exits
 // in those groups, but put only current and manually pulled exits on the canvas.
 function computeLayout(graph,pulledExits=new Set()){
  const rawNodes=Array.isArray(graph?.nodes)?graph.nodes:[];
  const allNodes=new Map(),orderedNodes=[];
  for(const n of rawNodes){
   if(!n||typeof n.name!=='string'||!n.name||allNodes.has(n.name))continue;
   allNodes.set(n.name,n);orderedNodes.push(n);
  }
  const allGroups=orderedNodes.filter(isGroupNode);
  if(!allGroups.length)return {hasGroups:false,allNodes,exits:new Map(),nodes:new Map(),columns:[],columnOf:new Map(),exitCol:-1,backEdges:new Set(),edges:[],topOrder:[]};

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

  const exits=new Map();
  for(const g of groupCols.flat()){
   const choices=new Set(g.choices||[]);
   for(const name of new Set([...choices,g.current])){
    const node=allNodes.get(name);
    if(!node||isGroupNode(node))continue;
    if(!exits.has(name))exits.set(name,{node,groups:[],usedBy:[]});
    const exit=exits.get(name);
    if(choices.has(name))exit.groups.push(g.name);
    if(g.current===name)exit.usedBy.push(g.name);
   }
  }
  const visibleExits=[];
  for(const [name,exit] of exits)if(exit.usedBy.length||pulledExits.has(name))visibleExits.push(exit.node);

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
  return {hasGroups:true,allNodes,exits,nodes:visibleNodes,columns,columnOf:colOf,exitCol,backEdges,edges,topOrder:columns[0].map(n=>n.name)};
 }

 function sameTopology(prev,nextGraph,pulledExits){
  if(!prev?.hasGroups||!Array.isArray(nextGraph?.nodes))return null;
  const next=computeLayout(nextGraph,pulledExits);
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
  return next;
 }

 function resolvePositions(layout,heights,savedMap,prevPositions=null,widths=null,placement=null){
  const positions=new Map(),saved=savedMap instanceof Map?savedMap:new Map(),prev=prevPositions instanceof Map?prevPositions:null;
  const wFor=n=>(widths instanceof Map&&widths.get(n.name))||nodeWidthFor(n);
  const readSavedPoint=(name,autoX)=>{
   if(!saved.has(name))return null;
   const v=saved.get(name);
   if(typeof v==='number'&&Number.isFinite(v))return {x:autoX,y:Math.max(8,v)};
   if(v&&typeof v==='object'&&Number.isFinite(v.y)){
    return {x:typeof v.x==='number'&&Number.isFinite(v.x)?Math.max(8,v.x):autoX,y:Math.max(8,v.y)};
   }
   return null;
  };
  const place=(n,point,col)=>{
   const spot=nearestOpenSpot(point,wFor(n),placementHeight(n,heights.get(n.name)),positions,
    name=>wFor(layout.nodes.get(name)),name=>placementHeight(layout.nodes.get(name),heights.get(name)),n.name);
   positions.set(n.name,{...spot,col});
   return spot;
  };

  if(!prev||!prev.size){
   // Fresh render / reopen / reset layout: keep the original column-based arrangement.
   for(let c=0;c<layout.columns.length;c++){
    if(c===layout.exitCol)continue;
    const autoX=PAD_X+c*COL_STEP,colNodes=layout.columns[c],pinned=new Map();
    for(const n of colNodes){
     if(placement?.name===n.name)continue;
     const sp=readSavedPoint(n.name,autoX);
     if(sp)pinned.set(n.name,sp);
    }
    if(!pinned.size){
     let y=PAD_Y;
     for(const n of colNodes){if(placement?.name===n.name)continue;const h=heights.get(n.name)||88;positions.set(n.name,{x:autoX,y,col:c});y+=h+NODE_GAP;}
    }else{
     let maxBottom=PAD_Y-NODE_GAP;
     for(const n of colNodes)if(pinned.has(n.name)){
      const pt=pinned.get(n.name),h=heights.get(n.name)||88;
      positions.set(n.name,{x:pt.x,y:pt.y,col:c});maxBottom=Math.max(maxBottom,pt.y+h);
     }
     let nextY=Math.max(PAD_Y,maxBottom+NODE_GAP);
     for(const n of colNodes)if(!positions.has(n.name)&&placement?.name!==n.name){
      const h=heights.get(n.name)||88;positions.set(n.name,{x:autoX,y:nextY,col:c});nextY+=h+NODE_GAP;
     }
    }
   }
   const placedNode=layout.nodes.get(placement?.name);
   if(isGroupNode(placedNode))place(placedNode,placement.point,layout.columnOf.get(placedNode.name));
  }else{
   // Live update: keep all already-drawn blocks fixed, place newly appearing groups
   // at the nearest open spot, and then place newly appearing exits.
   for(let c=0;c<layout.columns.length;c++){
    for(const n of layout.columns[c]){
     if(!prev.has(n.name))continue;
     const p=prev.get(n.name);
     if(p&&Number.isFinite(p.x)&&Number.isFinite(p.y))positions.set(n.name,{x:Math.max(8,p.x),y:Math.max(8,p.y),col:c});
    }
   }
   const placedNode=layout.nodes.get(placement?.name);
   if(isGroupNode(placedNode)&&!positions.has(placedNode.name)){
    place(placedNode,placement.point,layout.columnOf.get(placedNode.name));
   }
   for(let c=0;c<layout.columns.length;c++){
    if(c===layout.exitCol)continue;
    const autoX=PAD_X+c*COL_STEP,colNodes=layout.columns[c];
    let maxBottom=PAD_Y-NODE_GAP;
    for(const n of colNodes){
     const pt=positions.get(n.name);
     if(pt&&pt.x<autoX+GROUP_WIDTH+CLEARANCE&&pt.x+wFor(n)+CLEARANCE>autoX){
      maxBottom=Math.max(maxBottom,pt.y+(heights.get(n.name)||88));
     }
    }
    let nextY=Math.max(PAD_Y,maxBottom+NODE_GAP);
    for(const n of colNodes){
     if(positions.has(n.name))continue;
     const sp=readSavedPoint(n.name,autoX);
     const spot=place(n,sp||{x:autoX,y:nextY},c);
     if(!sp&&spot.x<autoX+GROUP_WIDTH+CLEARANCE&&spot.x+wFor(n)+CLEARANCE>autoX){
      nextY=Math.max(nextY,spot.y+(heights.get(n.name)||88)+NODE_GAP);
     }
    }
   }
  }

  const c=layout.exitCol;
  for(const n of layout.columns[c]||[]){
   if(positions.has(n.name))continue;
   const preferred=saved.get(n.name);
   let point={x:PAD_X+c*COL_STEP,y:PAD_Y};
   const owner=layout.exits.get(n.name).usedBy[0];
   if(owner)point=rightOf(positions.get(owner),wFor(layout.nodes.get(owner)));
   if(placement?.name===n.name)point=placement.point;
   else if(Number.isFinite(preferred?.x)&&Number.isFinite(preferred?.y))point=preferred;
   place(n,point,c);
  }
  return positions;
 }

 function rightOf(pos,width=GROUP_WIDTH){return {x:pos.x+width+EXIT_GAP,y:pos.y};}

 // A closest legal top-left corner is either at the desired x coordinate
 // or on a blocker boundary. At each x, merge the forbidden y intervals.
 function nearestOpenSpot(point,width,height,positions,widthFor,heightFor,skip){
  const x=Math.max(8,Math.round(point.x)),y=Math.max(8,Math.round(point.y));
  const blockers=[];
  for(const [name,p] of positions){
   if(name===skip)continue;
   blockers.push({left:p.x-width-CLEARANCE,right:p.x+widthFor(name)+CLEARANCE,
    top:p.y-height-CLEARANCE,bottom:p.y+heightFor(name)+CLEARANCE});
  }
  if(!blockers.some(b=>x>b.left&&x<b.right&&y>b.top&&y<b.bottom))return {x,y};
  const xOptions=new Set([x,8]);
  for(const b of blockers){if(b.left>=8)xOptions.add(b.left);if(b.right>=8)xOptions.add(b.right);}
  blockers.sort((a,b)=>a.top-b.top);
  let best=null,bestDistance=Infinity;
  for(const candidateX of xOptions){
   const dx=(candidateX-x)**2;
   if(dx>=bestDistance)continue;
   let top=-Infinity,bottom=-Infinity;
   for(const b of blockers){
    if(candidateX<=b.left||candidateX>=b.right)continue;
    if(b.top>=bottom){
     if((top<y&&y<bottom)||b.top>=y)break;
     top=b.top;bottom=b.bottom;
    }else bottom=Math.max(bottom,b.bottom);
   }
   let candidateY=y;
   if(top<y&&y<bottom)candidateY=top>=8&&y-top<=bottom-y?top:bottom;
   const distance=dx+(candidateY-y)**2;
   if(distance<bestDistance){bestDistance=distance;best={x:candidateX,y:candidateY};}
  }
  return best;
 }

 const storageKey=id=>LAYOUT_KEY_PREFIX+id;

 function readSavedLayout(storage,agentId,allNodes){
  const cleaned=new Map();
  if(!storage||!agentId)return cleaned;
  try{
   const raw=storage.getItem(storageKey(agentId));if(!raw)return cleaned;
   const parsed=JSON.parse(raw);
   const version=parsed?.v;
   if(![1,2,LAYOUT_SCHEMA_VERSION].includes(version)||!Array.isArray(parsed.positions))return cleaned;
   for(const entry of parsed.positions){
    if(!Array.isArray(entry)||entry.length!==(version===1?2:3))continue;
    const [name,x,y]=version===1?[entry[0],null,entry[1]]:entry;
    if(typeof name!=='string'||!name||!(x===null||Number.isFinite(x))||!Number.isFinite(y))continue;
    if(!allNodes?.has(name)||(version!==LAYOUT_SCHEMA_VERSION&&!isGroupNode(allNodes.get(name))))continue;
    cleaned.set(name,{x,y});
   }
   if(version!==LAYOUT_SCHEMA_VERSION||cleaned.size!==parsed.positions.length)writeSavedLayout(storage,agentId,cleaned);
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
 function readPreference(storage,key){try{return storage?.getItem(key)??null;}catch{return null;}}
 function writePreference(storage,key,value){try{storage?.setItem(key,value);}catch{}}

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

 function estimateThumbnailHeights(layout){
  const heights=new Map();
  for(const n of layout.nodes.values()){
   if(n.type==='selector'){
    const hasChild=(n.choices||[]).some(ch=>isGroupNode(layout.allNodes.get(ch)));
    heights.set(n.name,hasChild?112:82);
   }else if(n.type==='urltest'){
    const rows=Math.min(4,Math.max(1,(n.choices||[]).length));
    heights.set(n.name,48+rows*22);
   }else{
    heights.set(n.name,52);
   }
  }
  return heights;
 }

 function renderThumbnailSvg(doc,graph,savedMap){
  const l=computeLayout(graph);
  if(!l.hasGroups)return null;
  const heights=estimateThumbnailHeights(l);
  const posMap=resolvePositions(l,heights,savedMap,null);
  if(!posMap.size)return null;
  let minX=Infinity,minY=Infinity,maxX=-Infinity,maxY=-Infinity;
  for(const [name,pos] of posMap){
   const n=l.nodes.get(name),w=nodeWidthFor(n),h=heights.get(name)||60;
   if(pos.x<minX)minX=pos.x;if(pos.y<minY)minY=pos.y;
   if(pos.x+w>maxX)maxX=pos.x+w;if(pos.y+h>maxY)maxY=pos.y+h;
  }
  const pad=28,vbX=Math.floor(minX-pad),vbY=Math.floor(minY-pad);
  const vbW=Math.max(240,Math.ceil(maxX-minX+pad*2)),vbH=Math.max(140,Math.ceil(maxY-minY+pad*2));
  const svg=doc.createElementNS(SVG_NS,'svg');
  svg.setAttribute('class','ob-ov-svg');
  svg.setAttribute('viewBox',`${vbX} ${vbY} ${vbW} ${vbH}`);
  svg.setAttribute('preserveAspectRatio','xMidYMid meet');
  svg.setAttribute('aria-hidden','true');
  const strokeW=Math.max(3.5,Math.min(10,Math.max(vbW,vbH)/120));
  for(const edge of l.edges){
   if(!edge.isCurrent)continue;
   const fromN=l.nodes.get(edge.from),fromP=posMap.get(edge.from),toP=posMap.get(edge.to);
   if(!fromN||!fromP||!toP)continue;
   const p=doc.createElementNS(SVG_NS,'path');
   p.setAttribute('class','ob-ov-edge');
   p.setAttribute('d',bezierPath(fromP.x+nodeWidthFor(fromN),fromP.y+22,toP.x,toP.y+22));
   p.setAttribute('stroke-width',strokeW.toFixed(1));
   svg.append(p);
  }
  for(const [name,pos] of posMap){
   const n=l.nodes.get(name);if(!n)continue;
   const w=nodeWidthFor(n),h=heights.get(name)||52;
   const kind=n.type==='selector'?'selector':n.type==='urltest'?'urltest':'exit';
   const g=doc.createElementNS(SVG_NS,'g');
   g.setAttribute('class','ob-ov-node');g.setAttribute('data-node-type',n.type);
   const body=doc.createElementNS(SVG_NS,'rect');
   body.setAttribute('class','ob-ov-node-rect');
   body.setAttribute('x',String(pos.x));body.setAttribute('y',String(pos.y));
   body.setAttribute('width',String(w));body.setAttribute('height',String(h));body.setAttribute('rx','12');
   const head=doc.createElementNS(SVG_NS,'rect');
   head.setAttribute('class',`ob-ov-head-${kind}`);
   head.setAttribute('x',String(pos.x+2));head.setAttribute('y',String(pos.y+2));
   head.setAttribute('width',String(w-4));head.setAttribute('height',String(Math.min(26,h-4)));head.setAttribute('rx','10');
   const bar=doc.createElementNS(SVG_NS,'rect');
   bar.setAttribute('class','ob-ov-node-bar');
   bar.setAttribute('x',String(pos.x+16));bar.setAttribute('y',String(pos.y+11));
   bar.setAttribute('width',String(Math.round(w*0.52)));bar.setAttribute('height','8');bar.setAttribute('rx','4');
   g.append(body,head,bar);
   if(h>=76){
    const bar2=doc.createElementNS(SVG_NS,'rect');
    bar2.setAttribute('class','ob-ov-node-bar');
    bar2.setAttribute('x',String(pos.x+16));bar2.setAttribute('y',String(pos.y+44));
    bar2.setAttribute('width',String(Math.round(w*0.64)));bar2.setAttribute('height','7');bar2.setAttribute('rx','3.5');
    g.append(bar2);
   }
   svg.append(g);
  }
  return svg;
 }

 function create({host,nav,read,fetcher=(...a)=>root.fetch(...a),csrf=()=>'',unauthorized=()=>{},select=()=>{},onSwitched=()=>{},serverNow=()=>Date.now(),storage=null,refreshMs=DEFAULT_REFRESH_MS,switchBudgetMs=DEFAULT_SWITCH_BUDGET_MS,switchPollMs=DEFAULT_SWITCH_POLL_MS,trafficPollMs=DEFAULT_TRAFFIC_POLL_MS,delayPollMs=DEFAULT_DELAY_POLL_MS}){
  const doc=host.ownerDocument;
  const getStorage=()=>{if(storage!==null)return storage;try{return root.localStorage;}catch{return null;}};
  const now=()=>{const s=typeof serverNow==='function'?serverNow():null;return Number.isFinite(s)&&s>0?s:Date.now();};
  const el=(tag,cls='',txt='')=>{const n=doc.createElement(tag);if(cls)n.className=cls;if(txt!=='')n.textContent=txt;return n;};
  const svgEl=(tag,attrs={})=>{const n=doc.createElementNS(SVG_NS,tag);for(const [k,v] of Object.entries(attrs))n.setAttribute(k,String(v));return n;};
  const setText=(n,v)=>{if(n&&n.textContent!==v)n.textContent=v;};

  const events=new AbortController();
  let agentsList=[],agentsById=new Map(),filterView=null,orderedIds=[],navKey='',mode='hidden',activeId=null,loading=false,loadError='',data=null,layout=null;
  let savedPositions=new Map(),positions=new Map(),openDrawers=new Set();
  const pulledExits=new Set(),exitRows=new Map(),exitNumbers=new Map(),nodeNumbers=new Map();
  let pullOrder=[],exitOrder=[],renderedExits=[];
  let exitSort=readPreference(getStorage(),EXIT_SORT_KEY);
  if(!EXIT_SORTS.some(([value])=>value===exitSort))exitSort='pull';
  let exitCollapsePreference=readPreference(getStorage(),EXIT_COLLAPSED_KEY),exitCollapsed=false,exitHovered=false;
  const mediumScreen=root.matchMedia('(44rem <= width < 82rem)'),coarsePointer=root.matchMedia('(pointer: coarse)');
  const tablet=()=>host.ownerDocument?.documentElement?.dataset.layout==='tablet';
  const fitsScreen=()=>tablet()||mediumScreen.matches;
  let exitDrag=null,switchingPlacement=null,queuedGraph=null,drawerSortFrame=null;
  let selectedGroup=null,showAllCandidates=false,panX=0,panY=0,zoom=1;
  let fitPending=true,pinch=null,ignoreTouchClick=false,lastPressWasDirect=false;
  const touches=new Map();
  let switching=null,toast=null,toastTimer=null,mergeTimer=null,fetchController=null,refreshTimer=null,lastLoadedAt=0;
  let wireDrag=null,subDrag=null,nodeDrag=null,panDrag=null,drawerTap=null,suppressNextHeaderClick=false;
  let svgBoundsW=800,svgBoundsH=500,tourState=null,tourCheckedForShow=false;
  // Traffic flow state (canvas only)
  let trafficAnswered=false,trafficState=null,trafficEdges=new Map(),trafficTimer=null,trafficController=null,hoveredEdgeKey=null;
  // Connectivity delay test state (canvas only, kept until next test or refresh/machine switch)
  const delayResults=new Map();
  let delayUnsupported=false,delayPollTimer=null,delayPollController=null,delayRun=null;
  // Overview state
  let overviewKey='',overviewAbort=null,overviewObserver=null;
  const overviewCache=new Map(),overviewQueue=[],overviewInFlight=new Set(),overviewCardRefs=new Map();

  // Overview shell
  const overviewView=el('div','ob-overview');overviewView.hidden=true;
  const overviewHead=el('header','ob-ov-head'),overviewTitle=el('h2','','出站'),overviewCount=el('span','ob-ov-count');
  overviewHead.append(overviewTitle,overviewCount);
  const overviewBody=el('div','ob-ov-body');
  overviewView.append(overviewHead,overviewBody);

  // Canvas shell
  const canvasView=el('div','ob-canvas-view');canvasView.hidden=true;
  const pageHead=el('header','ob-head'),titleGroup=el('div','ob-title-group');
  const titleEl=el('h2','ob-title'),subtitleEl=el('p','ob-subtitle');
  titleGroup.append(titleEl,subtitleEl);

  const toolbar=el('div','ob-toolbar');
  const navGroup=el('div','ob-nav-group');navGroup.setAttribute('role','group');navGroup.setAttribute('aria-label','切换设备');
  const prevBtn=el('button','ob-nav-btn','上一台');prevBtn.type='button';prevBtn.dataset.obNav='prev';prevBtn.disabled=true;
  const nextBtn=el('button','ob-nav-btn','下一台');nextBtn.type='button';nextBtn.dataset.obNav='next';nextBtn.disabled=true;
  navGroup.append(prevBtn,nextBtn);
  const trafficNoteEl=el('span','ob-traffic-note','流量：需升级 Agent');trafficNoteEl.hidden=true;
  const tourBtn=el('button','ob-tour-btn','?');tourBtn.type='button';tourBtn.setAttribute('aria-label','操作引导');tourBtn.title='操作引导';
  const testAllBtn=el('button','ob-btn','测试全部');testAllBtn.type='button';testAllBtn.dataset.obTestAll='';testAllBtn.disabled=true;
  const candidatesBtn=el('button','ob-btn','显示全部候选连线');candidatesBtn.type='button';candidatesBtn.setAttribute('aria-pressed','false');
  const resetBtn=el('button','ob-btn','重置布局');resetBtn.type='button';

  const zoomGroup=el('div','ob-zoom-group');zoomGroup.setAttribute('role','group');zoomGroup.setAttribute('aria-label','缩放画布');
  const zoomOutBtn=el('button','ob-zoom-btn','−');zoomOutBtn.type='button';zoomOutBtn.setAttribute('aria-label','缩小');
  const zoomLabelBtn=el('button','ob-zoom-label','100%');zoomLabelBtn.type='button';zoomLabelBtn.setAttribute('aria-label','重置缩放到 100%');
  const zoomInBtn=el('button','ob-zoom-btn','+');zoomInBtn.type='button';zoomInBtn.setAttribute('aria-label','放大');
  zoomGroup.append(zoomOutBtn,zoomLabelBtn,zoomInBtn);
  toolbar.append(trafficNoteEl,navGroup,tourBtn,testAllBtn,candidatesBtn,resetBtn,zoomGroup);
  pageHead.append(titleGroup,toolbar);

  const staleBanner=el('div','ob-stale-banner');staleBanner.setAttribute('role','status');staleBanner.hidden=true;
  const bodyGrid=el('div','ob-body'),stageWrap=el('div','ob-stage-wrap');
  const stage=el('div','ob-stage');stage.setAttribute('role','region');stage.setAttribute('aria-label','出站拓扑画布');

  const world=el('div','ob-world');
  const edgesSvg=svgEl('svg',{class:'ob-edges','aria-hidden':'true'});
  const edgesBaseGroup=svgEl('g',{class:'ob-edges-base'});
  const edgesFlowGroup=svgEl('g',{class:'ob-edges-flow'});
  const edgesHitGroup=svgEl('g',{class:'ob-edges-hit'});
  edgesSvg.append(edgesBaseGroup,edgesFlowGroup,edgesHitGroup);
  const nodesLayer=el('div','ob-nodes'),ghostLayer=el('div','ob-ghost-layer');ghostLayer.setAttribute('aria-hidden','true');
  const dropLayer=el('div','ob-ghost-layer');dropLayer.setAttribute('aria-hidden','true');
  const dropOutline=el('div','ob-drop-outline');
  world.append(edgesSvg,nodesLayer,ghostLayer,dropLayer);

  const edgeTipEl=el('div','ob-edge-tip');edgeTipEl.setAttribute('role','tooltip');edgeTipEl.hidden=true;
  const nameTip=el('div','ob-name-tip');nameTip.setAttribute('role','tooltip');nameTip.hidden=true;
  const stateBox=el('div','ob-state-box');stateBox.setAttribute('role','status');stateBox.hidden=true;
  const toastEl=el('div','ob-toast');toastEl.setAttribute('role','status');toastEl.setAttribute('aria-live','polite');toastEl.hidden=true;
  stage.append(world,edgeTipEl,stateBox,toastEl);stageWrap.append(stage);

  const exitDrawer=el('aside','ob-exit-drawer');exitDrawer.setAttribute('aria-label','最终出口');exitDrawer.hidden=true;
  const exitHead=el('header','ob-exit-drawer-head'),exitTitle=el('h3','ob-exit-title');
  const exitClear=el('button','ob-exit-icon ob-exit-clear','×');exitClear.type='button';exitClear.title='显示全部出口';exitClear.setAttribute('aria-label',exitClear.title);
  const exitToggle=el('button','ob-exit-icon ob-exit-toggle');exitToggle.type='button';
  exitHead.append(exitTitle,exitClear,exitToggle);
  const exitFilters=el('div','ob-exit-filters');
  const exitSortSelect=el('select','ob-exit-sort');exitSortSelect.setAttribute('aria-label','最终出口排序');
  for(const [value,label] of EXIT_SORTS){const option=el('option','',label);option.value=value;exitSortSelect.append(option);}
  exitSortSelect.value=exitSort;
  const exitSearch=el('input','ob-exit-search');exitSearch.type='search';exitSearch.placeholder='搜索出口';exitSearch.setAttribute('aria-label','搜索出口');
  exitFilters.append(exitSortSelect,exitSearch);
  const exitList=el('div','ob-exit-list');exitList.setAttribute('aria-label','出口列表');
  const exitEmpty=el('p','ob-exit-empty');exitList.append(exitEmpty);
  exitDrawer.append(exitHead,exitFilters,exitList);

  // Right collapsible legend and instructions
  const aside=el('aside','ob-aside');aside.setAttribute('aria-label','图例与操作说明');
  const asideToggle=el('button','ob-aside-toggle');asideToggle.type='button';
  const asideToggleIcon=el('span','ob-aside-toggle-icon','›');asideToggleIcon.setAttribute('aria-hidden','true');
  asideToggle.append(el('span','ob-aside-toggle-label','图例与操作说明'),asideToggleIcon);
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
   '从抽屉拖出口到画布空白处：放在虚线框的位置，再从分组圆点拖线连上。',
   '从抽屉拖出口到分组上：直接切换，方块自动放在分组右边。',
   '拖动分组右侧的圆点，放到亮绿框的出口上：切换到该出口。',
   '打开“子分组”，把子分组拖到画布上：切换到该子分组，它的出口排到抽屉最后。',
   '没有分组在用的子分组自动收起，出口自动收回抽屉。',
   '点分组标题：只亮它的当前路径，抽屉只列它能连的出口，点「切换」也可以换。',
   '拖动节点标题可自由摆放，“重置布局”恢复自动排列。',
  ])helpList.append(el('li','ob-help-item',line));
  const viewHelp=el('li','ob-help-item');
  function syncViewHelp(){
   setText(viewHelp,coarsePointer.matches?TOUCH_VIEW_HELP:'滚轮上下平移，Shift + 滚轮左右平移，按住空白处拖动平移，Ctrl + 滚轮缩放。');
  }
  syncViewHelp();helpList.append(viewHelp);
  helpSec.append(helpList);
  asideBody.append(legendSec,helpSec);
  aside.append(asideToggle,asideBody);
  let desktopAsideCollapsed=readPreference(getStorage(),ASIDE_COLLAPSED_KEY)!=='0',tabletAsideCollapsed=true;
  const isAsideCollapsed=()=>fitsScreen()?tabletAsideCollapsed:desktopAsideCollapsed;
  function applyAsideCollapsed({syncTransform=false}={}){
   const asideCollapsed=isAsideCollapsed();
   bodyGrid.classList.toggle('is-aside-collapsed',asideCollapsed);
   aside.dataset.collapsed=String(asideCollapsed);
   asideBody.hidden=asideCollapsed;
   asideToggle.setAttribute('aria-expanded',String(!asideCollapsed));
   const label=asideCollapsed?'展开图例与说明':'收起图例与说明';
   asideToggle.setAttribute('aria-label',label);asideToggle.title=label;
   asideToggleIcon.textContent=fitsScreen()?(asideCollapsed?'⌄':'⌃'):(asideCollapsed?'‹':'›');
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

  bodyGrid.append(stageWrap,exitDrawer,aside);
  canvasView.append(pageHead,staleBanner,bodyGrid,tourLayer,nameTip);
  host.replaceChildren(overviewView,canvasView);

  // Indexed caches
  const nodeEls=new Map(),nodeSubEls=new Map(),nodeDelayEls=new Map(),nodeTestBtns=new Map(),nodeHeights=new Map(),nodeWidths=new Map(),headMidY=new Map();
  const outPortEls=new Map(),outPortOffsets=new Map(),selectorCurEls=new Map(),drawerRefs=new Map();
  const urltestRowEls=new Map();
  const edgeByKey=new Map(),edgePaths=new Map(),edgeFlowPaths=new Map(),edgeHitPaths=new Map(),edgeState=new Map(),edgesByFrom=new Map(),edgesByTo=new Map();
  let dimmedNodes=new Set(),selectedNodeName=null,dragPathEl=null,switchingPathEl=null,activeGhostEl=null;

  function clearCaches(){
   for(const m of [nodeEls,nodeNumbers,nodeSubEls,nodeDelayEls,nodeTestBtns,nodeHeights,nodeWidths,headMidY,outPortEls,outPortOffsets,selectorCurEls,drawerRefs,urltestRowEls,edgeByKey,edgePaths,edgeFlowPaths,edgeHitPaths,edgeState,edgesByFrom,edgesByTo,dimmedNodes])m.clear();
   selectedNodeName=null;dragPathEl=null;switchingPathEl=null;hoveredEdgeKey=null;edgeTipEl.hidden=true;
  }
  function clearGhost(){clearTimeout(mergeTimer);mergeTimer=null;activeGhostEl=null;ghostLayer.replaceChildren();}
  function clearSwitchingPath(){if(switchingPathEl){switchingPathEl.remove();switchingPathEl=null;}}
  const activeAgentName=()=>agentsList.find(a=>a.agent_id===activeId)?.name||activeId||'';

  function buildNavSections(){
   if(filterView){
    return filterView.sections.map(sec=>({
     id:sec.id,
     name:sec.name,
     items:sec.items.map(a=>agentsById.get(a.agent_id)||{agent_id:a.agent_id,name:a.name||a.state?.hostname||a.agent_id,version:a.version||'',online:a.online!==false,disabled_at:a.disabled_at||null,outbounds:a.outbounds||null,badge:navBadge(a)}),
    }));
   }
   const sorted=[...agentsList].sort((a,b)=>a.name.localeCompare(b.name,'zh-CN')||a.agent_id.localeCompare(b.agent_id));
   return [{id:'__all',name:'全部设备',items:sorted}];
  }

  function renderNav(){
   const sections=buildNavSections();
   // A machine listed under several groups is stepped through once, where it first appears.
   orderedIds=[...new Set(sections.flatMap(s=>s.items.map(item=>item.agent_id)))];
   if(!nav)return;
   const segmented=Boolean(filterView?.segmented);
   const key=JSON.stringify([activeId,segmented,Boolean(filterView?.single),
    sections.map(s=>[s.id,s.name,s.items.map(a=>[a.agent_id,a.name,a.badge?.text||'',a.badge?.tone||''])])]);
   if(key===navKey)return;
   navKey=key;
   const frag=doc.createDocumentFragment();
   const makeRow=item=>{
    const btn=el('button','panel-item ob-machine-nav');btn.type='button';btn.dataset.obAgent=item.agent_id;
    if(activeId===item.agent_id)btn.setAttribute('aria-current','page');
    const nameSpan=el('span','ob-nav-name',item.name);nameSpan.title=item.name;btn.append(nameSpan);
    if(item.badge){const tag=el('small','ob-nav-tag',item.badge.text);tag.dataset.tone=item.badge.tone;btn.append(tag);}
    return btn;
   };
   if(segmented){
    for(const sec of sections){
     const hdr=el('div','panel-group-header');hdr.dataset.groupId=sec.id;
     hdr.append(el('span','',sec.name),el('small','',String(sec.items.length)));
     frag.append(hdr);
     for(const item of sec.items)frag.append(makeRow(item));
     if(!sec.items.length)frag.append(el('div','panel-drawer-empty','这个分组还没有设备'));
    }
   }else{
    for(const item of sections[0]?.items||[])frag.append(makeRow(item));
   }
   nav.replaceChildren(frag);
  }

  function updateAgents(map,view=null){
   agentsList=[...map.values()].filter(a=>!a.revoked).map(a=>({agent_id:a.agent_id,name:a.name||a.state?.hostname||a.agent_id,version:a.version||'',online:a.online!==false,disabled_at:a.disabled_at||null,outbounds:a.outbounds||null,badge:navBadge(a)}));
   agentsById=new Map(agentsList.map(a=>[a.agent_id,a]));
   filterView=view||null;
   renderNav();
   if(mode==='overview')renderOverview();
   else if(activeId)updateHeader();
  }

  function stepMachine(delta){
   if(!orderedIds.some(id=>id!==activeId))return;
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

  function syncDelayControls(){
   const ok=Boolean(data&&data.graph_state==='ok'&&layout?.hasGroups);

   // Testing waits for the first traffic answer: it says whether this Agent can do it at all.
   const unsupported=delayUnsupported||trafficState==='unsupported';
   const blocked=!ok||!trafficAnswered||unsupported;
   testAllBtn.disabled=blocked||pullOrder.length===0;
   testAllBtn.title=unsupported?'需升级 Agent':'测试抽屉里的全部出口';
   for(const btn of nodeTestBtns.values()){
    btn.disabled=blocked;
    btn.title=unsupported?'需升级 Agent':'测试连通性';
   }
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
   trafficNoteEl.hidden=trafficState!=='unsupported';
   const canStep=orderedIds.some(id=>id!==activeId);
   prevBtn.disabled=!canStep;nextBtn.disabled=!canStep;
   tourBtn.disabled=!ok;candidatesBtn.disabled=!ok;resetBtn.disabled=!ok||Boolean(switching);
   zoomOutBtn.disabled=!ok||zoom<=MIN_ZOOM+1e-6;zoomInBtn.disabled=!ok||zoom>=MAX_ZOOM-1e-6;zoomLabelBtn.disabled=!ok;
   setText(zoomLabelBtn,`${Math.round(zoom*100)}%`);
   candidatesBtn.setAttribute('aria-pressed',String(showAllCandidates));
   syncDelayControls();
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

  function applyTransform({syncHeader=false,clamp=true}={}){
   if(clamp)clampPan();
   world.style.transform=`translate(${panX}px, ${panY}px) scale(${zoom})`;
   world.style.setProperty('--ob-unzoom',String(1/zoom));
   stage.style.backgroundPosition=`${panX}px ${panY}px`;
   const step=Math.max(10,Math.round(24*zoom));
   stage.style.backgroundSize=`${step}px ${step}px`;
   if(syncHeader)updateHeader();
  }

  function setZoom(next,ax=null,ay=null){
   fitPending=false;
   const cl=Math.round(Math.min(MAX_ZOOM,Math.max(MIN_ZOOM,next))*10)/10;
   if(Math.abs(cl-zoom)<1e-6)return;
   const r=stage.getBoundingClientRect(),cx=ax!=null?ax-r.left-stage.clientLeft:stage.clientWidth/2,cy=ay!=null?ay-r.top-stage.clientTop:stage.clientHeight/2;
   const wx=(cx-panX)/zoom,wy=(cy-panY)/zoom;
   zoom=cl;panX=cx-wx*zoom;panY=cy-wy*zoom;
   applyTransform({syncHeader:true});
  }

  function sizeWorkspace(){
   if(canvasView.hidden||!fitsScreen())return;
   const top=bodyGrid.getBoundingClientRect().top+root.scrollY;
   bodyGrid.style.setProperty('--ob-workspace-top',`${top}px`);
  }

  function fitInitialView(){
   if(!fitPending||!stage.clientWidth||!stage.clientHeight)return;
   fitPending=false;
   if(!fitsScreen())return;
   const {minX,minY,maxX,maxY}=contentBounds(),inset=12;
   zoom=Math.max(MIN_FIT_ZOOM,Math.min(1,
    (stage.clientWidth-2*inset)/(maxX-minX),(stage.clientHeight-2*inset)/(maxY-minY)));
   panX=inset-minX*zoom;panY=inset-minY*zoom;
  }

  const clientToWorld=(cx,cy,r=null)=>{const rect=r||stage.getBoundingClientRect();return {x:(cx-rect.left-stage.clientLeft-panX)/zoom,y:(cy-rect.top-stage.clientTop-panY)/zoom};};

  function showStateBox(message,isError=false,retry=false){
   closeTour(false);stateBox.hidden=false;stateBox.dataset.tone=isError?'error':'info';
   const p=el('p','ob-state-text',message);
   if(retry){const b=el('button','ob-btn','重试');b.type='button';b.addEventListener('click',()=>void load(true));stateBox.replaceChildren(p,b);}
   else stateBox.replaceChildren(p);
   exitDrawer.hidden=true;
   nodesLayer.replaceChildren();edgesBaseGroup.replaceChildren();edgesFlowGroup.replaceChildren();edgesHitGroup.replaceChildren();clearGhost();clearCaches();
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
   const can=canSwitch(),sw=Boolean(switching&&switching.group===g.name);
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
   const enabled=canSwitch();
   for(const {button} of exitRows.values())button.disabled=!enabled;
   for(const [name,elNode] of nodeEls){
    const ret=elNode.querySelector('.ob-exit-return');
    if(ret)ret.disabled=switching?.choice===name;
   }
   resetBtn.disabled=!Boolean(data&&data.graph_state==='ok'&&layout?.hasGroups)||Boolean(switching);
  }

  function updateSingleFlowVisual(k,st){
   const fp=edgeFlowPaths.get(k),hp=edgeHitPaths.get(k);
   if(hp)hp.style.display=st&&st.visible?'':'none';
   if(!fp)return;
   const allowFlow=trafficState==='ok'||trafficState==='stale';
   const t=allowFlow?trafficEdges.get(k):null;
   const flow=t?computeTrafficFlow(t.up_bps,t.down_bps):null;
   if(!allowFlow||!st||!st.visible||st.kind==='switching'||!flow?.active){
    fp.style.display='none';
    fp.dataset.flowState='idle';
    fp.dataset.flowLevel='0';
    fp.classList.remove('is-stale','is-dimmed');
    return;
   }
   fp.style.display='';
   fp.style.setProperty('--ob-flow-duration',`${flow.durationSec.toFixed(3)}s`);
   fp.style.setProperty('--ob-flow-opacity',flow.opacity.toFixed(3));
   fp.dataset.flowState=trafficState==='stale'?'stale':'flowing';
   fp.dataset.flowLevel=flow.level.toFixed(3);
   fp.dataset.flowDuration=flow.durationSec.toFixed(3);
   fp.dataset.flowOpacity=flow.opacity.toFixed(3);
   fp.classList.toggle('is-stale',trafficState==='stale');
   fp.classList.toggle('is-dimmed',Boolean(st.dimmed));
  }

  function applyTrafficVisuals(){
   trafficNoteEl.hidden=trafficState!=='unsupported';
   if(layout?.hasGroups){
    for(const e of layout.edges){
     const k=`${e.from}\0${e.to}`;
     updateSingleFlowVisual(k,edgeState.get(k));
    }
   }
   if(hoveredEdgeKey){
    if(trafficState==='ok'||trafficState==='stale'){
     const t=trafficEdges.get(hoveredEdgeKey)||{up_bps:0,down_bps:0};
     setText(edgeTipEl,formatEdgeTrafficTooltip(t.up_bps,t.down_bps));
    }else{
     hoveredEdgeKey=null;edgeTipEl.hidden=true;
    }
   }
  }

  function updateSingleEdgeVisual(edge,sel,dragTargets){
   const k=`${edge.from}\0${edge.to}`,p=edgePaths.get(k);if(!p)return;
   const isSw=Boolean(switching&&!switching.ghostPos&&switching.group===edge.from&&switching.choice===edge.to);
   const showCand=edge.groupType==='selector'&&!edge.isCurrent&&(showAllCandidates||selectedGroup===edge.from);
   const visible=edge.isCurrent||isSw||showCand;
   const kind=isSw?'switching':edge.isCurrent?'current':'candidate';
   let dimmed=false;
   if(dragTargets)dimmed=true;
   else if(sel)dimmed=!sel.pathEdges.has(k)&&!(kind==='candidate'&&edge.from===selectedGroup)&&kind!=='switching';
   const prev=edgeState.get(k);
   if(prev&&prev.visible===visible&&prev.kind===kind&&prev.dimmed===dimmed)return;
   const nextState={visible,kind,dimmed};
   edgeState.set(k,nextState);
   if(!prev||prev.visible!==visible)p.style.display=visible?'':'none';
   if(!prev||prev.kind!==kind||prev.dimmed!==dimmed)p.setAttribute('class',`ob-edge ob-edge-${kind}${dimmed?' is-dimmed':''}`);
   if((kind==='current'||kind==='switching')&&(!prev||prev.kind!==kind))edgesBaseGroup.append(p);
   updateSingleFlowVisual(k,nextState);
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
   if(switchingPathEl)edgesBaseGroup.append(switchingPathEl);
   if(dragPathEl)edgesBaseGroup.append(dragPathEl);
  }

  function updateAllGroupContents(edgesToUpdate=null){
   if(!layout?.hasGroups)return;
   for(const n of layout.nodes.values()){
    if(n.type==='selector')updateSelectorVisual(n);
    else if(n.type==='urltest')for(const c of n.choices||[])updateUrltestRow(n,c);
   }
   updateHighlights({edgesToUpdate});
  }

  const drawingPosition=name=>nodeDrag?.name===name&&nodeDrag.point?nodeDrag.point:positions.get(name);

  function getOutPortWorldCoords(name){
   const pos=drawingPosition(name);if(!pos)return null;
   const o=outPortOffsets.get(name);
   return o?{x:pos.x+o.dx,y:pos.y+o.dy}:{x:pos.x+(nodeWidths.get(name)||GROUP_WIDTH),y:pos.y+(headMidY.get(name)??22)};
  }
  function getTargetWorldCoords(name){const pos=drawingPosition(name);return pos?{x:pos.x,y:pos.y+(headMidY.get(name)??22)}:null;}

  function updateEdgePath(edge){
   const k=`${edge.from}\0${edge.to}`,p=edgePaths.get(k);if(!p)return;
   const a=getOutPortWorldCoords(edge.from),b=getTargetWorldCoords(edge.to);
   if(a&&b){
    const d=bezierPath(a.x,a.y,b.x,b.y);
    p.setAttribute('d',d);
    const fp=edgeFlowPaths.get(k);if(fp)fp.setAttribute('d',d);
    const hp=edgeHitPaths.get(k);if(hp)hp.setAttribute('d',d);
   }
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
   const pos=drawingPosition(name);
   if(pos)ensureSvgBounds(pos.x+(nodeWidths.get(name)||GROUP_WIDTH)+PAD_X,pos.y+(nodeHeights.get(name)||88)+PAD_Y);
   const outs=edgesByFrom.get(name);if(outs)for(const e of outs)updateEdgePath(e);
   const ins=edgesByTo.get(name);if(ins)for(const e of ins)updateEdgePath(e);
   if(switching&&(switching.group===name||switching.choice===name))updateSwitchingOverlayPath();
  }

  const exitSubtitleText=n=>{const d=formatDelay(n);return d?`${n.type||'outbound'} · ${d}`:(n.type||'outbound');};

  function reflowColumnAfterDrawerToggle(colIdx,toggledName,prevHeight){
   const colNodes=layout?.columns?.[colIdx];if(!colNodes)return;
   const startIdx=colNodes.findIndex(n=>n.name===toggledName);
   if(startIdx<0)return;
   const toggledPos=positions.get(toggledName);if(!toggledPos)return;
   const newHeight=nodeHeights.get(toggledName)||88;
   let prevOldBottom=toggledPos.y+prevHeight;
   let nextY=toggledPos.y+newHeight+NODE_GAP;
   for(let i=startIdx+1;i<colNodes.length;i++){
    const n=colNodes[i],pos=positions.get(n.name),h=nodeHeights.get(n.name)||88;
    if(!pos||pos.x!==toggledPos.x)continue;
    if(savedPositions.has(n.name)){
     prevOldBottom=Math.max(prevOldBottom,pos.y+h);
     nextY=Math.max(nextY,pos.y+h+NODE_GAP);
     continue;
    }
    const oldY=pos.y;
    const tightlyStacked=oldY===prevOldBottom+NODE_GAP;
    prevOldBottom=Math.max(prevOldBottom,oldY+h);
    const targetY=oldY<nextY?nextY:(tightlyStacked?nextY:oldY);
    if(targetY!==oldY){pos.y=targetY;const card=nodeEls.get(n.name);if(card)card.style.top=`${targetY}px`;updateEdgesForNode(n.name);}
    nextY=pos.y+h+NODE_GAP;
   }
  }

  function toggleDrawer(groupName){
   const dr=drawerRefs.get(groupName),card=nodeEls.get(groupName);if(!dr||!card)return;
   const prevHeight=nodeHeights.get(groupName)||card.offsetHeight||88;
   const isOpen=!openDrawers.has(groupName);
   if(isOpen)openDrawers.add(groupName);else openDrawers.delete(groupName);
   dr.list.hidden=!isOpen;dr.toggle.setAttribute('aria-expanded',String(isOpen));
   setText(dr.arrow,isOpen?'⌃':'⌄');card.classList.toggle('has-open-drawer',isOpen);
   const h=card.offsetHeight||88;nodeHeights.set(groupName,h);
   const pos=positions.get(groupName);
   if(pos){reflowColumnAfterDrawerToggle(pos.col,groupName,prevHeight);ensureSvgBounds(pos.x+(nodeWidths.get(groupName)||GROUP_WIDTH)+PAD_X,pos.y+h+PAD_Y);}
  }

  function syncPullOrder(previousLayout){
   const prior=new Set(pullOrder),repeated=new Set();
   pullOrder=pullOrder.filter(name=>layout.exits.has(name));
   if(!prior.size){
    for(const column of layout.columns){
     const groups=column.filter(isGroupNode).sort((a,b)=>positions.get(a.name).y-positions.get(b.name).y);
     for(const group of groups){
      for(const name of [...(group.choices||[]),group.current])if(layout.exits.has(name))prior.add(name);
     }
    }
    pullOrder=[...prior];
   }
   for(const [name,exit] of layout.exits){
    if(!prior.has(name))pullOrder.push(name);
    else if(previousLayout&&exit.groups.some(group=>!previousLayout.nodes.has(group)))repeated.add(name);
   }
   for(const name of pulledExits){
    const exit=layout.exits.get(name);
    if(!exit||exit.usedBy.length)pulledExits.delete(name);
   }
   return repeated;
  }

  const canSwitch=()=>Boolean(data&&!data.stale&&!switching&&csrf());
  const isDragging=()=>Boolean(wireDrag||subDrag||nodeDrag||panDrag||exitDrag||pinch||drawerTap);

  function syncExitCollapse(){
   exitCollapsed=exitCollapsePreference==='1';
   bodyGrid.classList.toggle('is-exit-collapsed',exitCollapsed);
   exitDrawer.classList.toggle('is-collapsed',exitCollapsed);
   exitToggle.setAttribute('aria-expanded',String(!exitCollapsed));
   exitToggle.title=exitCollapsed?'展开最终出口':'收窄最终出口';
   exitToggle.setAttribute('aria-label',exitToggle.title);
   setText(exitToggle,exitCollapsed?'‹':'›');
   exitFilters.hidden=exitCollapsed;
  }

  function delayForExit(node){
   const result=delayResults.get(node.name);
   if(result?.state==='error'||result?.state==='failed')return {text:result.text,tone:'bad',rank:2};
   const ms=result?.ms??node.delay_ms;
   if(ms===0)return {text:'超时',tone:'bad',rank:2};
   if(Number.isFinite(ms)&&ms>0)return {text:`${Math.round(ms)} ms`,tone:ms<=150?'good':'warn',rank:0,ms};
   return {text:node.type||'outbound',tone:'',rank:1};
  }

  function paintExitRow(name){
   const exit=layout?.exits.get(name),row=exitRows.get(name);
   if(!exit||!row)return;
   const {node,usedBy}=exit,selected=layout.nodes.get(selectedGroup);
   const delay=delayForExit(node),number=exitNumbers.get(name),active=usedBy.length>0;
   const current=selected?.current===name;
   const owners=usedBy.join('、')||(pulledExits.has(name)?'已拉出':'');
   const onCanvas=layout.nodes.has(name);
   row.el.classList.toggle('is-on-canvas',onCanvas);
   row.onCanvas.hidden=!onCanvas;
   row.el.classList.toggle('is-current',current);
   row.el.title=`${number} · ${name}`;
   const result=delayResults.get(name);
   row.el.dataset.delayState=result?.state??'';
   setText(row.number,String(number));setText(row.delay,result?.state==='testing'?result.text:delay.text);row.delay.dataset.tone=delay.tone;
   setText(row.owners,owners?` · ${owners}`:'');
   row.button.hidden=selected?.type!=='selector'||current||!exit.groups.includes(selectedGroup);
   row.button.disabled=!canSwitch();
   const tone=delay.tone==='bad'?'bad':active?'active':'';
   row.number.dataset.tone=tone;
   const badge=nodeNumbers.get(name);
   if(badge){
    setText(badge,String(number));badge.dataset.tone=tone;
    const ret=nodeEls.get(name).querySelector('.ob-exit-return');
    ret.hidden=!pulledExits.has(name);
    ret.disabled=switching?.choice===name;
   }
  }

  function renderExitDrawer({sortNow=false}={}){
   if(!layout?.hasGroups)return;
   exitDrawer.hidden=false;
   const selected=layout.nodes.get(selectedGroup),query=exitSearch.value.trim().toLowerCase();
   setText(exitTitle,selected?`${selected.name} 可以连`:`最终出口 ${pullOrder.length}`);
   exitTitle.title=exitTitle.textContent;
   exitClear.hidden=!selected;
   exitSearch.hidden=pullOrder.length<=12;
   const retained=new Set(exitOrder);
   if(!sortNow&&(exitHovered||isDragging())&&exitOrder.length){
    exitOrder=exitOrder.filter(name=>layout.exits.has(name));
    for(const name of pullOrder)if(!retained.has(name))exitOrder.push(name);
   }else{
    exitOrder=[...pullOrder];
    if(exitSort==='used')exitOrder.sort((a,b)=>Number(Boolean(layout.exits.get(b).usedBy.length))-Number(Boolean(layout.exits.get(a).usedBy.length)));
    if(exitSort==='name')exitOrder.sort(compareExitNames);
    if(exitSort==='delay'){
     const metrics=new Map(exitOrder.map(name=>[name,delayForExit(layout.exits.get(name).node)]));
     exitOrder.sort((a,b)=>{const aa=metrics.get(a),bb=metrics.get(b);return aa.rank-bb.rank||(aa.ms??0)-(bb.ms??0);});
    }
   }
   const shown=[];
   for(const [index,name] of exitOrder.entries()){
    const exit=layout.exits.get(name);
    exitNumbers.set(name,index+1);
    if(!exitRows.has(name)){
     const row=el('div','ob-exit-row');row.dataset.exitName=name;
     const number=el('span','ob-exit-number'),label=el('div','ob-exit-label');
     const nameLine=el('div','ob-exit-name-line'),nameEl=el('span','ob-exit-name',name),onCanvas=el('span','ob-exit-on-canvas','在画布');
     const sub=el('span','ob-exit-sub');
     const delay=el('span','ob-exit-delay'),owners=el('span','ob-exit-owners');
     const button=el('button','ob-exit-switch','切换');button.type='button';button.dataset.switchExit=name;
     button.setAttribute('aria-label',`切换到 ${name}`);
     nameLine.append(nameEl,onCanvas);
     sub.append(delay,owners);label.append(nameLine,sub);row.append(number,label,button);
     exitRows.set(name,{el:row,number,delay,owners,button,onCanvas});
    }
    paintExitRow(name);
    if((!selected||exit.groups.includes(selectedGroup))&&(exitSearch.hidden||name.toLowerCase().includes(query)))shown.push(name);
   }
   for(const name of exitRows.keys())if(!layout.exits.has(name)){exitRows.delete(name);exitNumbers.delete(name);}
   const onlyGroups=selected&&(selected.choices||[]).length>0&&(selected.choices||[]).every(name=>isGroupNode(layout.allNodes.get(name)));
   setText(exitEmpty,onlyGroups?'这个分组只有子分组，从分组里拖出来':query&&!exitSearch.hidden?'没有匹配的出口':'没有最终出口');
   exitEmpty.hidden=shown.length>0;
   if(shown.length!==renderedExits.length||shown.some((name,index)=>name!==renderedExits[index])){
    const scroll=exitList.scrollTop;
    let next=exitEmpty;
    for(let index=shown.length-1;index>=0;index--){
     const row=exitRows.get(shown[index]).el;
     if(row.nextSibling!==next)exitList.insertBefore(row,next);
     next=row;
    }
    const shownNames=new Set(shown);
    for(const row of exitList.querySelectorAll('[data-exit-name]'))if(!shownNames.has(row.dataset.exitName))row.remove();
    renderedExits=shown;
    exitList.scrollTop=scroll;
   }
  }

  function flashOutline(target){
   const on={outline:'2px solid var(--color-accent)',outlineOffset:'2px'};
   const off={outline:'2px solid transparent',outlineOffset:'2px'};
   if(root.matchMedia('(prefers-reduced-motion: reduce)').matches){
    target.animate([on,on],{duration:650});
    return;
   }
   target.animate([on,off],{duration:420,iterations:2});
  }

  function flashRepeatedExits(names){
   let first=null;
   for(const name of exitOrder){
    if(!names.has(name))continue;
    const row=exitRows.get(name)?.el;
    if(!row?.isConnected)continue;
    flashOutline(row);first??=row;
   }
   if(!first)return;
   const row=first.getBoundingClientRect(),list=exitList.getBoundingClientRect();
   if(row.top<list.top)exitList.scrollTop+=row.top-list.top;
   else if(row.bottom>list.bottom)exitList.scrollTop+=row.bottom-list.bottom;
  }

  function setSelectedGroup(name){
   selectedGroup=name;updateHighlights();renderExitDrawer();
  }

  function applyIncrementalUpdate(nextData,nextLayout){
   const prevLayout=layout;
   layout={...nextLayout,edges:prevLayout.edges};
   data=nextData;
   const affected=new Set();
   for(const [name,node] of layout.nodes){
    const prevNode=prevLayout.nodes.get(name);
    if(!isGroupNode(node)&&prevNode.delay_ms!==node.delay_ms)setText(nodeSubEls.get(name),exitSubtitleText(node));
    if(!isGroupNode(node)||prevNode.current===node.current)continue;
    for(const choice of [prevNode.current,node.current]){
     const edge=edgeByKey.get(`${name}\0${choice}`);
     if(edge){edge.isCurrent=node.current===choice;affected.add(edge);}
    }
   }
   // The selected path can include downstream edges of a changed selector.
   updateAllGroupContents(selectedGroup?undefined:[...affected]);
   syncPullOrder(prevLayout);
   renderExitDrawer();
   updateHeader();
  }

  function applyNodeDelayUI(name,{remeasure=true}={}){
   const dEl=nodeDelayEls.get(name);if(!dEl)return;
   const res=delayResults.get(name);
   if(!res){
    dEl.hidden=true;delete dEl.dataset.delayState;setText(dEl,'');
   }else{
    dEl.hidden=false;dEl.dataset.delayState=res.state;setText(dEl,res.text);
   }
   if(remeasure){
    const card=nodeEls.get(name);
    if(card){
     const prevH=nodeHeights.get(name),prevMid=headMidY.get(name);
     const w=card.offsetWidth||nodeWidthFor(layout?.nodes.get(name)),h=card.offsetHeight||88;
     const mid=card.firstElementChild?card.firstElementChild.offsetHeight/2:22;
     nodeWidths.set(name,w);nodeHeights.set(name,h);headMidY.set(name,mid);
     if(outPortEls.has(name))outPortOffsets.set(name,{dx:w,dy:mid});
     if(prevH!==h||prevMid!==mid)updateEdgesForNode(name);
    }
   }
  }

  function renderGraph({preservePositions=false,keepSavedPositions=preservePositions}={}){
   if(!activeId)return;
   if(loading&&!data){showStateBox('正在读取出站画布…');updateHeader();return;}
   if(loadError&&!data){showStateBox(`读取出站画布失败：${loadError}`,true,true);updateHeader();return;}
   const msg=stateMessageFor(data);
   if(msg){
    if(data?.graph_state==='ok'&&Array.isArray(data.graph?.nodes))clearSavedLayout(getStorage(),activeId);
    layout=null;selectedGroup=null;positions=new Map();showStateBox(msg);updateHeader();return;
   }
   const previousLayout=layout,prevPositions=preservePositions?positions:null;
   layout=computeLayout(data.graph,pulledExits);
   if(selectedGroup&&!layout.nodes.has(selectedGroup))selectedGroup=null;

   stateBox.hidden=true;
   if(!keepSavedPositions)savedPositions=readSavedLayout(getStorage(),activeId,layout.allNodes);
   else for(const name of savedPositions.keys())if(!layout.allNodes.has(name))savedPositions.delete(name);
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
     const delayEl=el('div','ob-node-delay');delayEl.hidden=true;
     headText.append(nameEl,subEl,delayEl);nodeSubEls.set(node.name,subEl);nodeDelayEls.set(node.name,delayEl);

     const bk=node.type==='selector'?'selector':node.type==='urltest'?'urltest':'exit';
     const headRight=el('div','ob-node-head-right');
     const badgeEl=el('span',`ob-node-badge ob-badge-${bk}`,bk==='urltest'?'urltest · 自动':bk==='exit'?'出口':'selector');
     const testBtn=el('button','ob-test-btn','测试');testBtn.type='button';testBtn.dataset.testNode=node.name;
     testBtn.setAttribute('aria-label',`测试 ${node.name}`);
     if(bk==='exit'){
      const number=el('span','ob-exit-number');head.append(number);nodeNumbers.set(node.name,number);
      headRight.append(testBtn);
      const close=el('button','ob-exit-icon ob-exit-return','×');close.type='button';close.dataset.returnExit=node.name;
      close.title=`收回 ${node.name}`;close.setAttribute('aria-label',close.title);close.hidden=!pulledExits.has(node.name);headRight.append(close);
     }else headRight.append(badgeEl,testBtn);
     nodeTestBtns.set(node.name,testBtn);
     head.append(headText,headRight);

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
       const dot=el('span','ob-row-dot');dot.setAttribute('aria-hidden','true');
       const lbl=el('span','ob-row-name',choice);lbl.title=choice;
       const meta=el('span','ob-row-meta');row.append(dot,lbl,meta);rowsWrap.append(row);
       urltestRowEls.set(`${node.name}\0${choice}`,{row,meta});
      }
      card.append(rowsWrap);
     }
     nodesFrag.append(card);nodeEls.set(node.name,card);
     if(delayResults.has(node.name))applyNodeDelayUI(node.name,{remeasure:false});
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
   positions=resolvePositions(layout,nodeHeights,savedPositions,prevPositions,nodeWidths,switchingPlacement);
   if(switchingPlacement?.remember){
    const pos=positions.get(switchingPlacement.name);
    if(pos){savedPositions.set(switchingPlacement.name,{x:pos.x,y:pos.y});writeSavedLayout(getStorage(),activeId,savedPositions);}
   }
   switchingPlacement=null;
   const repeated=syncPullOrder(previousLayout);
   for(const [name,pos] of positions){const n=nodeEls.get(name);if(n){n.style.left=`${pos.x}px`;n.style.top=`${pos.y}px`;}}

   const baseFrag=doc.createDocumentFragment(),flowFrag=doc.createDocumentFragment(),hitFrag=doc.createDocumentFragment();
   for(const edge of [...layout.edges].sort((a,b)=>Number(a.isCurrent)-Number(b.isCurrent))){
    const k=`${edge.from}\0${edge.to}`;edgeByKey.set(k,edge);
    let ol=edgesByFrom.get(edge.from);if(!ol){ol=[];edgesByFrom.set(edge.from,ol);}ol.push(edge);
    let il=edgesByTo.get(edge.to);if(!il){il=[];edgesByTo.set(edge.to,il);}il.push(edge);
    const p=svgEl('path',{class:`ob-edge ob-edge-${edge.isCurrent?'current':'candidate'}`,'data-from':edge.from,'data-to':edge.to});
    const fp=svgEl('path',{class:'ob-edge-flow','data-from':edge.from,'data-to':edge.to,'data-flow-state':'idle'});fp.style.display='none';
    const hp=svgEl('path',{class:'ob-edge-hit','data-from':edge.from,'data-to':edge.to});hp.style.display='none';
    baseFrag.append(p);flowFrag.append(fp);hitFrag.append(hp);
    edgePaths.set(k,p);edgeFlowPaths.set(k,fp);edgeHitPaths.set(k,hp);
   }
   edgesBaseGroup.replaceChildren(baseFrag);
   edgesFlowGroup.replaceChildren(flowFrag);
   edgesHitGroup.replaceChildren(hitFrag);
   updateAllGroupContents();updateAllEdgeGeometry();applyTrafficVisuals();
   renderExitDrawer();
   updateHeader();sizeWorkspace();fitInitialView();applyTransform({syncHeader:true,clamp:!fitsScreen()});
   flashRepeatedExits(repeated);
   if(switching)renderSwitchOverlay(switching);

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
   steps.push({id:'exits',title:'从抽屉拖出出口',text:'没用到的出口都在这里。拖到分组上就切换过去，拖到空白处先放着。',getRect:()=>rectForEl(exitDrawer,6)});
   steps.push({id:'wire',title:'拖线切换出口',text:'从分组右侧的绿点拖线到亮绿框的出口，就切换过去。',getRect:()=>rectForEl(first?outPortEls.get(first.name):null,8)});
   let firstDr=null;
   for(const n of layout.nodes.values())if(n.type==='selector'&&drawerRefs.has(n.name)){firstDr=drawerRefs.get(n.name).toggle;break;}
   if(firstDr)steps.push({id:'drawer',title:'拖出子分组',text:'打开“子分组”，把子分组拖到画布上松开，就切换到它。',getRect:()=>rectForEl(firstDr,6)});
   let child=null;
   for(let c=1;c<layout.columns.length;c++)if(c!==layout.exitCol&&layout.columns[c]?.length){child=layout.columns[c][0];break;}
   steps.push({id:'collapse',title:'自动收起',text:'切走以后，没人用的子分组会收起，出口回到抽屉。',getRect:()=>child?rectForEl(nodeEls.get(child.name),6):(rectForExitCol()||rectForEl(stage,0))});
   steps.push({id:'controls',title:'调整画面',text:'拖标题摆放节点，“重置布局”恢复。'+
    (coarsePointer.matches?TOUCH_VIEW_HELP:'滚轮平移，Ctrl + 滚轮缩放。'),getRect:()=>rectForEl(toolbar,6)});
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
   activeGhostEl.style.removeProperty('width');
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
   if(isDragging()||switching){queuedGraph={next,forcePaint};return;}
   if(toast?.kind==='refresh-failed'||(toast?.kind==='switch-unknown'&&next?.graph_state==='ok'))setToast('','');
   if(!forcePaint&&!switchingPlacement&&data?.graph_state==='ok'&&next?.graph_state==='ok'&&layout?.hasGroups){
    const nextLayout=sameTopology(layout,next.graph,pulledExits);
    if(nextLayout){applyIncrementalUpdate(next,nextLayout);return;}
   }
   const had=Boolean(layout?.hasGroups&&data?.graph_state==='ok'&&next?.graph_state==='ok');
   data=next;renderGraph({preservePositions:had&&!forcePaint});
  }

  function finishDrag(){
   if(isDragging())return;
   if(queuedGraph&&!switching){
    const {next,forcePaint}=queuedGraph;queuedGraph=null;applyFetchedData(next,{forcePaint});
   }else if(!exitHovered)renderExitDrawer();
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

  function renderSwitchOverlay(op){
   clearSwitchingPath();
   const {group,choice,ghostPos,wasVisible}=op;
   if(ghostPos){
    const width=nodeWidthFor(layout.allNodes.get(choice));
    const ghost=showGhost(ghostPos.x,ghostPos.y,`${choice} · 切换中…`,'is-switching');
    ghost.style.width=`${width}px`;
    ensureSvgBounds(ghostPos.x+width+PAD_X,ghostPos.y+60+PAD_Y);
   }else{
    const edge=edgeByKey.get(`${group}\0${choice}`);
    if(edge){updateHighlights({edgesToUpdate:[edge]});return;}
    if(!wasVisible)return;
   }
   switchingPathEl=svgEl('path',{class:'ob-edge ob-edge-switching','data-from':group,'data-to':choice});
   edgesBaseGroup.append(switchingPathEl);updateSwitchingOverlayPath();
  }

  async function triggerSwitch(groupName,choiceName,placement=null){
   if(!activeId||!layout?.hasGroups||!data||data.stale||switching)return false;
   const gNode=layout.nodes.get(groupName);
   if(!gNode||gNode.type!=='selector'||!(gNode.choices||[]).includes(choiceName))return false;
   if(gNode.current===choiceName){setToast('info',`${choiceName} 已经是 ${groupName} 的当前选择`,{autoHideMs:2000,kind:'already-current'});return false;}
   const token=csrf();
   if(!token){setToast('error','切换失败：等待安全会话（已保持原出站）',{kind:'switch-error'});return false;}

   const targetId=activeId,wasVisible=layout.nodes.has(choiceName);
   const ghostPos=placement?.preview??placement?.point??null;
   const controller=new AbortController(),op={group:groupName,choice:choiceName,ghostPos,wasVisible,controller};
   switching=op;
   setToast('info',`正在切换 ${groupName} → ${choiceName}…`,{kind:'switching'});
   updateAllSelectorInteractivity();
   renderSwitchOverlay(op);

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
    if(!res.ok)throw Object.assign(new Error(translateSwitchError(body?.error?.code,body?.error?.message||res.statusText)),{code:body?.error?.code||'',definite:opts.method==='POST'&&((res.status>=400&&res.status<500)||body?.error?.code==='panel_upstream_lost')});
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
    queuedGraph=null; // A refresh started before confirmation may still show the old selection.
    if(placement?.point)switchingPlacement={name:confirmed,point:placement.point,remember:placement.remember};
    applyFetchedData({...data,graph:{...data.graph,nodes:(data.graph?.nodes||[]).map(n=>n.name===groupName?{...n,current:confirmed}:n)}},{forcePaint:false});
    updateAllSelectorInteractivity();
    if(ghostPos&&wasVisible&&!placement?.point){
     const tp=positions.get(confirmed);if(tp)startMergeAnimation(ghostPos.x,ghostPos.y,tp.x,tp.y,confirmed);
    }else if(placement?.flash&&nodeEls.has(confirmed))flashOutline(nodeEls.get(confirmed));
    setToast('success',`已切换 ${groupName} → ${confirmed}`,{autoHideMs:3000,kind:'switch-success'});
    onSwitched(targetId);void refreshAfterConfirmedSwitch(targetId,groupName,confirmed);
    return true;
   }

   updateAllSelectorInteractivity();
   queuedGraph=null;
   const re=edgeByKey.get(`${groupName}\0${choiceName}`);if(re)updateHighlights({edgesToUpdate:[re]});
   if(failErr?.name==='AbortError'){if(toast?.kind==='switching')setToast('','');return false;}
   if(failErr?.definite)setToast('error',`切换失败：${failErr.message||'切换失败'}（已保持原出站）`,{kind:'switch-error'});
   else if(failErr?.code==='outcome_unknown')setToast('warning',failErr.message||'没有确认成功，请刷新看一下',{kind:'switch-unknown'});
   else setToast('warning','切换结果确认中…',{kind:'switch-unknown'});
   void load(false);
   return false;
  }

  // ---- Traffic Flow Polling (Canvas only, 2s when visible) ----
  function hideEdgeTip(){hoveredEdgeKey=null;edgeTipEl.hidden=true;}

  function positionEdgeTip(clientX,clientY){
   const sr=stage.getBoundingClientRect();
   const w=edgeTipEl.offsetWidth||130,h=edgeTipEl.offsetHeight||28;
   const x=Math.max(8,Math.min(sr.width-w-8,clientX-sr.left+12));
   const y=Math.max(8,Math.min(sr.height-h-8,clientY-sr.top-h-10));
   edgeTipEl.style.left=`${Math.round(x)}px`;
   edgeTipEl.style.top=`${Math.round(y)}px`;
  }

  function stopTrafficPolling(){
   clearTimeout(trafficTimer);trafficTimer=null;
   trafficController?.abort();trafficController=null;
  }

  async function pollTrafficOnce(){
   if(mode!=='canvas'||!activeId||doc.hidden)return;
   const targetId=activeId;
   trafficController?.abort();
   const controller=new AbortController();
   trafficController=controller;
   try{
    const res=await fetcher(`/api/v1/web/agents/${encodeURIComponent(targetId)}/outbound-traffic`,{cache:'no-store',signal:controller.signal});
    if(controller!==trafficController||targetId!==activeId||mode!=='canvas'||controller.signal.aborted)return;
    if(res.status===401){unauthorized();return;}
    if(res.ok){
     const body=await res.json().catch(()=>null);
     if(controller!==trafficController||targetId!==activeId||mode!=='canvas'||controller.signal.aborted)return;
     if(body&&typeof body==='object'){
      const st=typeof body.state==='string'?body.state:null;
      trafficState=st;
      if(st==='ok'||st==='stale'){
       const nextMap=new Map();
       for(const e of Array.isArray(body.edges)?body.edges:[]){
        if(e&&typeof e.from==='string'&&typeof e.to==='string')nextMap.set(`${e.from}\0${e.to}`,{up_bps:Number(e.up_bps)||0,down_bps:Number(e.down_bps)||0});
       }
       trafficEdges=nextMap;
      }else if(st==='unsupported'||st==='offline'||st==='clash_unavailable'){
       trafficEdges=new Map();
      }
      applyTrafficVisuals();
     }
    }
   }catch(err){
    if(err?.name==='AbortError')return;
   }finally{
    if(controller===trafficController&&!controller.signal.aborted&&mode==='canvas'&&targetId===activeId){
     // A failed read counts as an answer too, so an error cannot keep the buttons off for good.
     trafficAnswered=true;syncDelayControls();
    }
    if(controller===trafficController&&mode==='canvas'&&targetId===activeId&&!doc.hidden){
     clearTimeout(trafficTimer);
     trafficTimer=setTimeout(()=>void pollTrafficOnce(),trafficPollMs);
    }
   }
  }

  function startTrafficPolling(){
   stopTrafficPolling();
   if(mode==='canvas'&&activeId&&!doc.hidden)void pollTrafficOnce();
  }

  // ---- Connectivity Delay Testing (POST /outbound-delay + 1s poll) ----
  function pauseDelayPolling(){
   clearTimeout(delayPollTimer);delayPollTimer=null;
   delayPollController?.abort();delayPollController=null;
  }

  function stopDelayRun(){
   pauseDelayPolling();
   delayRun?.post?.abort();
   delayRun=null;
  }

  function updateDelayResult(name,result){
   if(result)delayResults.set(name,result);else delayResults.delete(name);
   applyNodeDelayUI(name);
   paintExitRow(name);
   if(exitSort==='delay'&&!drawerSortFrame)drawerSortFrame=root.requestAnimationFrame(()=>{
    drawerSortFrame=null;renderExitDrawer();
   });
  }

  function disableDelayTests(){
   delayUnsupported=true;
   syncDelayControls();
   setToast('warning','需升级 Agent',{autoHideMs:3500,kind:'delay-error'});
  }

  function continueDelayRun(){
   const run=delayRun;
   if(!run||doc.hidden)return;
   if(run.batch){
    if(run.batch.requestId&&delayPollTimer===null&&!delayPollController){
     delayPollTimer=setTimeout(()=>{
      delayPollTimer=null;
      void pollDelayOnce(run,run.batch);
     },delayPollMs);
    }
   }else if(run.next<run.names.length){
    void submitDelayBatch(run);
   }else{
    stopDelayRun();
   }
  }

  async function pollDelayOnce(run,batch){
   if(delayRun!==run||doc.hidden)return;
   const controller=new AbortController();
   delayPollController=controller;
   const current=()=>delayRun===run&&delayPollController===controller&&!doc.hidden;
   const failBatch=()=>{
    for(const name of batch.names)updateDelayResult(name,{state:'failed',text:'测试失败'});
   };
   try{
    const res=await fetcher(`${run.url}/${encodeURIComponent(batch.requestId)}`,{cache:'no-store',signal:controller.signal});
    if(!current())return;
    if(res.status===401){stopDelayRun();unauthorized();return;}
    const body=await res.json().catch(()=>null);
    if(!current())return;
    if(!res.ok||!['pending','done','failed'].includes(body?.state)){
     failBatch();stopDelayRun();return;
    }
    if(body.state==='pending')return;
    if(body.state==='done'){
     const results=new Map();
     for(const item of Array.isArray(body.results)?body.results:[]){
      if(typeof item?.name==='string')results.set(item.name,item);
     }
     for(const name of batch.names){
      const item=results.get(name);
      const passed=!item?.error&&Number.isFinite(item?.delay_ms);
      updateDelayResult(name,passed&&item.delay_ms===0?{state:'error',text:'超时'}:passed?{state:'ok',ms:item.delay_ms,text:`${Math.round(item.delay_ms)} ms`}:{state:'error',text:'不通'});
     }
    }else if(body.error_code==='unsupported'){
     for(const name of batch.names)updateDelayResult(name,batch.previous.get(name));
     stopDelayRun();
     disableDelayTests();
     return;
    }else{
     failBatch();
     if(body.error_code&&body.error_code!=='timeout')setToast('error',translateDelayError(body.error_code),{autoHideMs:3500,kind:'delay-error'});
    }
    run.batch=null;
   }catch{
    if(current()){failBatch();stopDelayRun();}
   }finally{
    if(delayPollController===controller){
     delayPollController=null;
     continueDelayRun();
    }
   }
  }

  async function submitDelayBatch(run){
   const names=run.names.slice(run.next,run.next+MAX_DELAY_BATCH_NAMES);
   run.next+=names.length;
   const batch={names,previous:new Map(names.map(name=>[name,delayResults.get(name)])),requestId:''};
   const controller=new AbortController();
   run.batch=batch;run.post=controller;
   for(const name of names)updateDelayResult(name,{state:'testing',text:'测试中…'});
   const rejectBatch=(code,message)=>{
    for(const name of names)updateDelayResult(name,batch.previous.get(name));
    stopDelayRun();
    if(code==='unsupported')disableDelayTests();
    else setToast(code==='delay_running'?'warning':'error',message,{autoHideMs:3500,kind:'delay-error'});
   };
   try{
    // Keep an already-sent POST until it returns its request ID. While hidden,
    // only the status GET is cancelled and the next batch waits for visibility.
    const res=await fetcher(run.url,{method:'POST',cache:'no-store',signal:controller.signal,
     headers:{'Content-Type':'application/json','X-CSRF-Token':run.token},body:JSON.stringify({names})});
    if(delayRun!==run)return;
    if(res.status===401){stopDelayRun();unauthorized();return;}
    const body=await res.json().catch(()=>null);
    if(delayRun!==run)return;
    run.post=null;
    if(!res.ok){
     const code=body?.error?.code||body?.code||'';
     const panelError=code==='panel_upstream_lost'||code==='outcome_unknown';
     rejectBatch(code,(panelError&&body?.error?.message)||translateDelayError(code));
     return;
    }
    if(typeof body?.request_id!=='string'||!body.request_id){
     rejectBatch('','测试失败');
     return;
    }
    batch.requestId=body.request_id;
    continueDelayRun();
   }catch{
    if(delayRun===run){run.post=null;rejectBatch('','测试失败');}
   }
  }

  function triggerDelayTest(rawNames){
   if(mode!=='canvas'||!activeId||!layout?.hasGroups||delayUnsupported||doc.hidden)return;
   if(delayRun){setToast('warning',translateDelayError('delay_running'),{autoHideMs:3500,kind:'delay-error'});return;}
   const names=[...new Set(rawNames.filter(name=>layout.nodes.has(name)||layout.exits.has(name)))];
   if(!names.length)return;
   const token=csrf();
   if(!token){setToast('error','测试失败：等待安全会话',{autoHideMs:3500,kind:'delay-error'});return;}
   delayRun={url:`/api/v1/web/agents/${encodeURIComponent(activeId)}/outbound-delay`,names,token,
    post:null,next:0,batch:null};
   continueDelayRun();
  }


  // ---- Outbound Overview Page (Lazy thumbnails, max 4 concurrent, NO traffic calls) ----
  function stopOverview(){
   overviewAbort?.abort();overviewAbort=null;
   overviewObserver?.disconnect();overviewObserver=null;
   overviewQueue.length=0;overviewInFlight.clear();overviewCardRefs.clear();overviewKey='';
  }

  function paintOverviewCardThumb(agentId,entry){
   const ref=overviewCardRefs.get(agentId);if(!ref)return;
   const thumb=ref.thumb;
   if(entry.status==='loading'){
    const s=el('span','ob-ov-status','加载中…');thumb.replaceChildren(s);return;
   }
   if(entry.status==='error'){
    const s=el('span','ob-ov-status','加载失败');s.dataset.tone='warn';thumb.replaceChildren(s);return;
   }
   const st=overviewStatusForGraph(entry.data);
   if(st){
    const s=el('span','ob-ov-status',st.text);s.dataset.tone=st.tone;thumb.replaceChildren(s);return;
   }
   const nodes=Array.isArray(entry.data?.graph?.nodes)?entry.data.graph.nodes:[];
   const allNodes=new Map((entry.data.graph?.nodes||[]).map(n=>[n.name,n]));
   const saved=readSavedLayout(getStorage(),agentId,allNodes);
   const svg=renderThumbnailSvg(doc,entry.data.graph,saved);
   if(svg)thumb.replaceChildren(svg);
   else{const s=el('span','ob-ov-status','没有可显示的分组');s.dataset.tone='muted';thumb.replaceChildren(s);}
  }

  function pumpOverviewQueue(){
   if(mode!=='overview'||!overviewAbort)return;
   const signal=overviewAbort.signal;
   while(overviewInFlight.size<OVERVIEW_MAX_CONCURRENT&&overviewQueue.length>0){
    const id=overviewQueue.shift();
    if(!id||overviewInFlight.has(id)||overviewCache.get(id)?.status==='done')continue;
    overviewInFlight.add(id);
    overviewCache.set(id,{status:'loading',data:null});
    paintOverviewCardThumb(id,{status:'loading'});
    void (async()=>{
     try{
      const d=await fetchGraph(id,signal);
      if(signal.aborted||mode!=='overview')return;
      const entry={status:'done',data:d};
      overviewCache.set(id,entry);
      paintOverviewCardThumb(id,entry);
     }catch(err){
      if(signal.aborted||err?.name==='AbortError'||mode!=='overview')return;
      const entry={status:'error',data:null};
      overviewCache.set(id,entry);
      paintOverviewCardThumb(id,entry);
     }finally{
      if(!signal.aborted&&mode==='overview'){
       overviewInFlight.delete(id);
       pumpOverviewQueue();
      }
     }
    })();
   }
  }

  function enqueueOverviewLoad(id){
   if(mode!=='overview'||!id)return;
   const cached=overviewCache.get(id);
   if(cached&&(cached.status==='done'||cached.status==='loading'))return;
   if(!overviewQueue.includes(id))overviewQueue.push(id);
   pumpOverviewQueue();
  }

  function ensureOverviewObserver(){
   if(overviewObserver||typeof root.IntersectionObserver!=='function')return;
   overviewObserver=new root.IntersectionObserver(entries=>{
    if(mode!=='overview')return;
    for(const entry of entries){
     if(!entry.isIntersecting)continue;
     const card=entry.target,id=card?.dataset?.obCardAgent;
     overviewObserver?.unobserve(card);
     if(id)enqueueOverviewLoad(id);
    }
   },{rootMargin:'80px'});
  }

  function renderOverview(){
   if(mode!=='overview')return;
   const sections=buildNavSections();
   const single=Boolean(filterView?.single);
   const segmented=Boolean(filterView?.segmented);
   const totalRegistered=filterView?.totalCount??agentsList.length;
   const visibleCount=sections.reduce((n,s)=>n+s.items.length,0);
   setText(overviewCount,single?`${visibleCount} / ${totalRegistered} 台`:`全部 ${totalRegistered} 台`);
   const key=JSON.stringify([single,segmented,totalRegistered,
    sections.map(s=>[s.id,s.name,s.items.map(a=>[a.agent_id,a.name,a.online,Boolean(a.disabled_at),a.version,a.outbounds?.configured,a.outbounds?.available,a.outbounds?.status,a.outbounds?.stale])])]);
   if(key===overviewKey)return;
   overviewKey=key;

   overviewObserver?.disconnect();
   overviewObserver=null;
   overviewCardRefs.clear();
   if(!overviewAbort)overviewAbort=new AbortController();
   ensureOverviewObserver();

   const frag=doc.createDocumentFragment();
   const makeCard=item=>{
    const card=el('button','ob-ov-card');card.type='button';card.dataset.obCardAgent=item.agent_id;
    const thumb=el('div','ob-ov-thumb');
    const foot=el('div','ob-ov-card-foot');
    const nameEl=el('span','ob-ov-card-name',item.name);nameEl.title=item.name;
    foot.append(nameEl);
    card.append(thumb,foot);
    overviewCardRefs.set(item.agent_id,{card,thumb});

    const staticStatus=overviewStatusForAgent(item);
    if(staticStatus){
     const s=el('span','ob-ov-status',staticStatus.text);s.dataset.tone=staticStatus.tone;
     thumb.append(s);
    }else{
     const cached=overviewCache.get(item.agent_id);
     if(cached){
      paintOverviewCardThumb(item.agent_id,cached);
     }else{
      thumb.append(el('span','ob-ov-status','加载中…'));
      if(overviewObserver)overviewObserver.observe(card);
      else enqueueOverviewLoad(item.agent_id);
     }
    }
    return card;
   };

   if(visibleCount===0){
    frag.append(el('p','ob-ov-empty',single&&totalRegistered>0?'这个分组还没有设备':'还没有设备'));
   }else if(segmented){
    const groupsWrap=el('div','dashboard-groups');
    for(const sec of sections){
     if(!sec.items.length)continue;
     const grp=el('section','dashboard-group ob-ov-group');grp.dataset.groupId=sec.id;
     const hdr=el('div','dashboard-group-header');
     hdr.append(el('span','',`${sec.name} · ${sec.items.length} 台`));
     const grid=el('div','ob-ov-grid');
     for(const item of sec.items)grid.append(makeCard(item));
     grp.append(hdr,grid);groupsWrap.append(grp);
    }
    frag.append(groupsWrap);
   }else{
    const grid=el('div','ob-ov-grid');
    for(const item of sections[0]?.items||[])grid.append(makeCard(item));
    frag.append(grid);
   }
   overviewBody.replaceChildren(frag);
  }

  // ---- Drag Helpers ----
  function releaseCap(pid){if(pid==null)return;try{if(stage.hasPointerCapture?.(pid))stage.releasePointerCapture(pid);}catch{}}
  function cancelWireDrag(){
   if(!wireDrag)return;releaseCap(wireDrag.pointerId);wireDrag=null;
   if(dragPathEl){dragPathEl.remove();dragPathEl=null;}
   stage.classList.remove('is-wire-dragging');clearWireDragNodeClasses();updateHighlights();
  }
  function cancelSubDrag(){
   if(!subDrag)return;releaseCap(subDrag.pointerId);subDrag.ghost?.remove();subDrag=null;
   if(dragPathEl){dragPathEl.remove();dragPathEl=null;}
   stage.classList.remove('is-sub-dragging');dropOutline.remove();
  }
  function finishNodeDrag(spot=null){
   if(!nodeDrag)return;
   const {name,nodeEl,moved,pointerId}=nodeDrag;
   nodeDrag=null;releaseCap(pointerId);nodeEl.classList.remove('is-dragging');
   stage.classList.remove('is-node-dragging');dropOutline.remove();
   if(!moved)return;
   const pos=positions.get(name);
   if(spot)Object.assign(pos,spot);
   drawNodePosition(name,nodeEl,pos);
  }
  function cancelExitDrag(){
   if(!exitDrag)return;
   releaseCap(exitDrag.pointerId);exitDrag.ghost?.remove();exitDrag=null;dropOutline.remove();
   exitDrawer.classList.remove('is-dragging-exit');stage.classList.remove('is-exit-dragging');clearWireDragNodeClasses();
  }
  function cancelPanDrag(restore=true){
   if(!panDrag)return;
   if(restore&&panDrag.moved){panX=panDrag.startPanX;panY=panDrag.startPanY;applyTransform();}
   releaseCap(panDrag.pointerId);stage.classList.remove('is-panning');panDrag=null;
  }
  function cancelAllDrags(){drawerTap=null;cancelWireDrag();cancelSubDrag();finishNodeDrag();cancelExitDrag();cancelPanDrag();}

  function freeSpot(name,point,width,height){
   return nearestOpenSpot(point,width,height,positions,n=>nodeWidths.get(n)||GROUP_WIDTH,
    n=>placementHeight(layout.nodes.get(n),nodeHeights.get(n)),name);
  }

  function drawNodePosition(name,card,point){
   card.style.left=`${point.x}px`;card.style.top=`${point.y}px`;
   updateEdgesForNode(name);
  }

  function previewDrop(spot,width,height){
   if(!spot){dropOutline.remove();return;}
   dropOutline.style.left=`${spot.x}px`;dropOutline.style.top=`${spot.y}px`;
   dropOutline.style.width=`${width}px`;dropOutline.style.height=`${height}px`;
   if(!dropOutline.isConnected)dropLayer.append(dropOutline);
  }

  function movePointerGhost(ghost,e,offsetX,offsetY){
   if(!ghost.isConnected)doc.body.append(ghost);
   const direct=isDirectPointer(e);
   if(direct){
    offsetX=ghost.offsetWidth/2;
    offsetY=ghost.offsetHeight+EXIT_PLACEMENT_HEIGHT/2+8/zoom;
   }
   ghost.style.transform=`translate(${e.clientX-offsetX*zoom}px, ${e.clientY-offsetY*zoom}px) scale(${zoom})`;
  }

  function createExitGhost(name){
   const {node,usedBy}=layout.exits.get(name),delay=delayForExit(node);
   const result=delayResults.get(name);
   const card=el('div','ob-node ob-pointer-ghost ob-pointer-exit');card.setAttribute('aria-hidden','true');
   card.dataset.nodeType=node.type;card.style.width=`${EXIT_WIDTH}px`;
   const head=el('div','ob-node-head');
   const number=el('span','ob-exit-number',String(exitNumbers.get(name)));
   number.dataset.tone=delay.tone==='bad'?'bad':usedBy.length?'active':'';
   const details=el('div','ob-node-head-text');
   const latency=el('div','ob-node-sub ob-exit-delay',result?.state==='testing'?result.text:delay.text);
   latency.dataset.tone=delay.tone;
   details.append(el('div','ob-node-title',name),latency);
   head.append(number,details);card.append(head);
   return card;
  }

  function flashCanvasExit(name){
   const card=nodeEls.get(name);
   if(!card)return;
   const rect=card.getBoundingClientRect(),view=stage.getBoundingClientRect();
   if(rect.left<view.left||rect.right>view.right){
    panX+=rect.width>=stage.clientWidth?view.left+12-rect.left:rect.left<view.left?view.left+12-rect.left:view.right-12-rect.right;
   }
   if(rect.top<view.top||rect.bottom>view.bottom){
    panY+=rect.height>=stage.clientHeight?view.top+12-rect.top:rect.top<view.top?view.top+12-rect.top:view.bottom-12-rect.bottom;
   }
   applyTransform();flashOutline(card);
  }

  function switchFromDrawer(groupName,name){
   const group=layout?.nodes.get(groupName);
   if(group?.type!=='selector'||!(group.choices||[]).includes(name))return;
   if(group.current===name){flashCanvasExit(name);return;}
   if(!canSwitch())return;
   if(layout.nodes.has(name)){void triggerSwitch(group.name,name,{flash:true});return;}
   const point=rightOf(positions.get(group.name),nodeWidths.get(group.name));
   const preview=freeSpot(name,point,EXIT_WIDTH,EXIT_PLACEMENT_HEIGHT);
   void triggerSwitch(group.name,name,{point,preview});
  }

  function hitTestCanvasAt(cx,cy){
   const under=doc.elementFromPoint(cx,cy);
   if(!under||!stage.contains(under)||under.closest('.ob-toast,.ob-state-box'))return {inCanvas:false,nodeName:null};
   const domHit=under.closest('.ob-node');
   return {inCanvas:true,nodeName:domHit&&nodesLayer.contains(domHit)?domHit.dataset.nodeName:null};
  }

  function exitDrop(e,drag){
   const {inCanvas,nodeName}=hitTestCanvasAt(e.clientX,e.clientY);
   if(!inCanvas)return null;
   const hit=layout.nodes.get(nodeName);
   const height=EXIT_PLACEMENT_HEIGHT,onCanvas=layout.nodes.has(drag.name);
   if(isGroupNode(hit)){
    if(!drag.targets.has(hit.name))return null;
    const point=rightOf(positions.get(hit.name),nodeWidths.get(hit.name));
    return {group:hit,spot:onCanvas?null:freeSpot(drag.name,point,EXIT_WIDTH,height)};
   }
   if(onCanvas)return {spot:null};
   const pt=clientToWorld(e.clientX,e.clientY);
   return {spot:freeSpot(drag.name,{x:pt.x-EXIT_WIDTH/2,y:pt.y-height/2},EXIT_WIDTH,height)};
  }

  function draggedNodePoint(e,drag){
   const pt=clientToWorld(e.clientX,e.clientY);
   return {x:pt.x-drag.grabX,y:pt.y-drag.grabY};
  }

  function subGhostPoint(e){
   const pt=clientToWorld(e.clientX,e.clientY);
   return {x:pt.x-GROUP_WIDTH/2,y:pt.y-22};
  }

  function subDrop(point,drag){
   if(layout.nodes.has(drag.choice))return {preview:point};
   return {point:freeSpot(drag.choice,point,GROUP_WIDTH,drag.height),remember:true};
  }

  function savePoint(name,point){
   savedPositions.set(name,{x:point.x,y:point.y});
   writeSavedLayout(getStorage(),activeId,savedPositions);
  }

  function wireDrop(e){
   const {inCanvas,nodeName}=hitTestCanvasAt(e.clientX,e.clientY);
   if(wireDrag.validTargets.has(nodeName))return nodeName;
   if(!inCanvas||!wireDrag.direct)return null;
   let nearest=null,best=TOUCH_WIRE_SNAP;
   for(const name of wireDrag.validTargets){
    if(isGroupNode(layout.nodes.get(name)))continue;
    const r=nodeEls.get(name).getBoundingClientRect();
    const dx=Math.max(r.left-e.clientX,0,e.clientX-r.right),dy=Math.max(r.top-e.clientY,0,e.clientY-r.bottom);
    const distance=Math.hypot(dx,dy);
    if(distance<=best&&(nearest===null||distance<best)){nearest=name;best=distance;}
   }
   return nearest;
  }

  function updateExitDragVisual(e){
   const drag=exitDrag;if(!drag?.moved)return;
   const drop=exitDrop(e,drag),group=drop?.group;
   const hovered=group?.name??null;
   movePointerGhost(drag.ghost,e,72,22);
   if(hovered!==drag.hoveredGroup){
    nodeEls.get(drag.hoveredGroup)?.classList.remove('is-drop-hover');
    nodeEls.get(hovered)?.classList.add('is-drop-hover');
    drag.hoveredGroup=hovered;
   }
   previewDrop(drop?.spot,EXIT_WIDTH,EXIT_PLACEMENT_HEIGHT);
  }

  function updateWireDragVisual(e){
   if(!wireDrag||!dragPathEl)return;
   const pt=clientToWorld(e.clientX,e.clientY);
   dragPathEl.setAttribute('d',bezierPath(wireDrag.startX,wireDrag.startY,pt.x,pt.y));
   const nextH=wireDrop(e);
   if(nextH!==wireDrag.hoveredTarget){
    nodeEls.get(wireDrag.hoveredTarget)?.classList.remove('is-drop-hover');
    nodeEls.get(nextH)?.classList.add('is-drop-hover');
    wireDrag.hoveredTarget=nextH;
   }
  }

  function updateSubDragVisual(e){
   if(!subDrag?.moved)return;
   const point=subGhostPoint(e);
   const {inCanvas}=hitTestCanvasAt(e.clientX,e.clientY);
   const drop=inCanvas?subDrop(point,subDrag):null;
   movePointerGhost(subDrag.ghost,e,GROUP_WIDTH/2,22);
   previewDrop(drop?.point||(isDirectPointer(e)?drop?.preview:null),GROUP_WIDTH,subDrag.height);
   dragPathEl.setAttribute('d',bezierPath(subDrag.portX,subDrag.portY,point.x,point.y+22));
  }

  function updateNodeDragVisual(e){
   const drag=nodeDrag;if(!drag?.moved)return;
   drag.point=draggedNodePoint(e,drag);
   const spot=freeSpot(drag.name,drag.point,drag.width,drag.height);
   drawNodePosition(drag.name,drag.nodeEl,drag.point);
   previewDrop(spot,drag.width,drag.height);
  }

  const isDirectPointer=e=>e.pointerType==='touch'||e.pointerType==='pen';
  // Some browsers deliver the tap as a MouseEvent without pointer metadata.
  const directClick=e=>isDirectPointer(e)||e.sourceCapabilities?.firesTouchEvents||
   (!e.pointerType&&e.isTrusted&&e.detail>0&&lastPressWasDirect);
  const pinchMetrics=([a,b])=>({x:(a.x+b.x)/2,y:(a.y+b.y)/2,distance:Math.max(1,Math.hypot(a.x-b.x,a.y-b.y))});

  function startTouch(e){
   if(mode!=='canvas'||!layout?.hasGroups)return;
   lastPressWasDirect=isDirectPointer(e);
   if(!touches.size){ignoreTouchClick=false;nameTip.hidden=true;hideEdgeTip();}
   if(e.pointerType!=='touch')return;
   const onStage=stage.contains(e.target);
   if(!onStage&&!exitList.contains(e.target)&&!touches.size)return;
   touches.set(e.pointerId,{x:e.clientX,y:e.clientY,onStage});
   if(touches.size<2||ignoreTouchClick)return;
   ignoreTouchClick=true;
   const contacts=[...touches.values()];
   const onCanvas=contacts.some(p=>p.onStage)||(exitDrag?.moved&&contacts.some(p=>hitTestCanvasAt(p.x,p.y).inCanvas));
   if(onCanvas)cancelPanDrag(false);
   cancelAllDrags();
   hideEdgeTip();nameTip.hidden=true;
   if(onCanvas){
    const {x,y,distance}=pinchMetrics(contacts);
    pinch={ids:[...touches.keys()],distance,anchor:clientToWorld(x,y),zoom};
    fitPending=false;
   }else finishDrag();
  }

  function moveTouch(e){
   const touch=touches.get(e.pointerId);
   if(!touch)return false;
   touch.x=e.clientX;touch.y=e.clientY;
   if(pinch&&pinch.ids.includes(e.pointerId)){
    const {x,y,distance}=pinchMetrics(pinch.ids.map(id=>touches.get(id)));
    const rect=stage.getBoundingClientRect();
    zoom=Math.min(MAX_ZOOM,Math.max(MIN_ZOOM,pinch.zoom*distance/pinch.distance));
    panX=x-rect.left-stage.clientLeft-pinch.anchor.x*zoom;
    panY=y-rect.top-stage.clientTop-pinch.anchor.y*zoom;
    applyTransform({syncHeader:true,clamp:false});
   }
   return ignoreTouchClick;
  }

  function endTouch(e){
   if(!touches.delete(e.pointerId))return false;
   if(pinch?.ids.includes(e.pointerId)){pinch=null;finishDrag();}
   return ignoreTouchClick;
  }

  function showEdgeTip(e,hit){
   if(!hit||isDragging()||(trafficState!=='ok'&&trafficState!=='stale'))return;
   const {from,to}=hit.dataset;
   hoveredEdgeKey=`${from}\0${to}`;
   const traffic=trafficEdges.get(hoveredEdgeKey)||{up_bps:0,down_bps:0};
   setText(edgeTipEl,formatEdgeTrafficTooltip(traffic.up_bps,traffic.down_bps));
   edgeTipEl.hidden=false;
   positionEdgeTip(e.clientX,e.clientY);
  }

  // ---- Events ----
  const sig={signal:events.signal};
  const capture={...sig,capture:true};
  doc.addEventListener('pointerdown',startTouch,capture);
  doc.addEventListener('touchmove',e=>{
   if(e.cancelable&&(pinch||(ignoreTouchClick&&touches.size&&stage.contains(e.target))||
      (exitDrag?.moved&&exitList.contains(e.target))))e.preventDefault();
  },{...sig,passive:false});
  canvasView.addEventListener('contextmenu',e=>{
   if(e.target.closest('.ob-stage,.ob-exit-row')&&!e.target.closest('input,select'))e.preventDefault();
  },sig);
  canvasView.addEventListener('click',e=>{
   if(!directClick(e))return;
   if(ignoreTouchClick){e.preventDefault();e.stopImmediatePropagation();return;}
   const hit=e.target.closest('.ob-edge-hit');
   if(hit){showEdgeTip(e,hit);return;}
   const label=e.target.closest('.ob-exit-name,.ob-exit-title,.ob-node-title,.ob-selector-current-val,.ob-sub-name,.ob-row-name');
   if(!label||label.scrollWidth<=label.clientWidth)return;
   setText(nameTip,label.textContent);
   nameTip.hidden=false;
   nameTip.style.left=`${Math.max(8,Math.min(e.clientX-nameTip.offsetWidth/2,root.innerWidth-nameTip.offsetWidth-8))}px`;
   nameTip.style.top=`${e.clientY>nameTip.offsetHeight+16?e.clientY-nameTip.offsetHeight-12:e.clientY+16}px`;
  },capture);
  nav?.addEventListener('click',e=>{const b=e.target.closest('[data-ob-agent]');if(b)select(b.dataset.obAgent);},sig);
  overviewBody.addEventListener('click',e=>{const card=e.target.closest('[data-ob-card-agent]');if(card)select(card.dataset.obCardAgent);},sig);
  prevBtn.addEventListener('click',()=>stepMachine(-1),sig);
  nextBtn.addEventListener('click',()=>stepMachine(1),sig);
  asideToggle.addEventListener('click',()=>{
   if(fitsScreen())tabletAsideCollapsed=!tabletAsideCollapsed;
   else{
    desktopAsideCollapsed=!desktopAsideCollapsed;
    writePreference(getStorage(),ASIDE_COLLAPSED_KEY,desktopAsideCollapsed?'1':'0');
   }
   applyAsideCollapsed({syncTransform:!fitsScreen()});
  },sig);
  tourBtn.addEventListener('click',()=>openTour(),sig);
  testAllBtn.addEventListener('click',()=>triggerDelayTest(pullOrder),sig);
  syncExitCollapse();
  exitToggle.addEventListener('click',()=>{
   exitCollapsePreference=exitCollapsed?'0':'1';
   writePreference(getStorage(),EXIT_COLLAPSED_KEY,exitCollapsePreference);
   syncExitCollapse();
   if(layout?.hasGroups)applyTransform();
  },sig);
  exitSortSelect.addEventListener('change',()=>{
   exitSort=exitSortSelect.value;writePreference(getStorage(),EXIT_SORT_KEY,exitSort);
   renderExitDrawer({sortNow:true});
  },sig);
  exitSearch.addEventListener('input',()=>renderExitDrawer(),sig);
  exitClear.addEventListener('click',()=>setSelectedGroup(null),sig);
  exitDrawer.addEventListener('pointerenter',e=>{if(e.pointerType==='mouse')exitHovered=true;},sig);
  exitDrawer.addEventListener('pointerleave',e=>{if(e.pointerType==='mouse'){exitHovered=false;if(!isDragging())renderExitDrawer();}},sig);
  exitList.addEventListener('click',e=>{
   const button=e.target.closest('[data-switch-exit]');
   const group=layout?.nodes.get(selectedGroup);
   if(button&&!button.disabled&&group?.type==='selector')switchFromDrawer(group.name,button.dataset.switchExit);
  },sig);
  exitList.addEventListener('pointerdown',e=>{
   if(e.button!==0||(e.pointerType==='touch'&&(ignoreTouchClick||!e.isPrimary))||isDragging()||e.target.closest('button'))return;
   const row=e.target.closest('[data-exit-name]');if(!row)return;
   const name=row.dataset.exitName;
   if(switching&&switching.choice===name&&switching.ghostPos)return;
   exitDrag={name,pointerId:e.pointerId,startClientX:e.clientX,startClientY:e.clientY,moved:false,targets:new Set(),hoveredGroup:null};
  },sig);
  tourBackdrop.addEventListener('click',()=>nextTour(),sig);
  tourNextBtn.addEventListener('click',()=>nextTour(),sig);
  tourSkipBtn.addEventListener('click',()=>closeTour(true),sig);
  candidatesBtn.addEventListener('click',()=>{showAllCandidates=!showAllCandidates;candidatesBtn.setAttribute('aria-pressed',String(showAllCandidates));updateHighlights();},sig);
  resetBtn.addEventListener('click',()=>{if(!activeId||switching)return;clearSavedLayout(getStorage(),activeId);pulledExits.clear();savedPositions=new Map();positions=new Map();selectedGroup=null;panX=0;panY=0;zoom=1;fitPending=true;renderGraph({preservePositions:false});},sig);
  zoomOutBtn.addEventListener('click',()=>setZoom(zoom-ZOOM_STEP),sig);
  zoomInBtn.addEventListener('click',()=>setZoom(zoom+ZOOM_STEP),sig);
  zoomLabelBtn.addEventListener('click',()=>setZoom(1),sig);

  edgesHitGroup.addEventListener('pointerover',e=>{
   if(e.pointerType==='mouse')showEdgeTip(e,e.target.closest('.ob-edge-hit'));
  },sig);
  edgesHitGroup.addEventListener('pointermove',e=>{
   if(e.pointerType!=='mouse'||!hoveredEdgeKey||edgeTipEl.hidden)return;
   positionEdgeTip(e.clientX,e.clientY);
  },sig);
  edgesHitGroup.addEventListener('pointerout',e=>{
   if(e.pointerType!=='mouse')return;
   const hit=e.target.closest('.ob-edge-hit');
   if(!hit)return;
   if(e.relatedTarget&&e.relatedTarget.closest?.('.ob-edge-hit')===hit)return;
   hideEdgeTip();
  },sig);

  stage.addEventListener('wheel',e=>{
   if(!layout?.hasGroups)return;e.preventDefault();
   if(pinch)return;
   fitPending=false;
   const prevPanX=panX,prevPanY=panY;
   if(e.ctrlKey||e.metaKey){setZoom(zoom+(e.deltaY<0?ZOOM_STEP:-ZOOM_STEP),e.clientX,e.clientY);}
   else{
    if(e.shiftKey)panX-=(e.deltaX!==0?e.deltaX:e.deltaY);
    else{panX-=e.deltaX;panY-=e.deltaY;}
    applyTransform();
   }
   if(panDrag){panDrag.startPanX+=panX-prevPanX;panDrag.startPanY+=panY-prevPanY;}
   if(exitDrag?.moved)updateExitDragVisual(e);
   else if(wireDrag&&dragPathEl)updateWireDragVisual(e);
   else if(subDrag?.moved)updateSubDragVisual(e);
   else if(nodeDrag?.moved)updateNodeDragVisual(e);
  },{passive:false,signal:events.signal});

  stage.addEventListener('pointerdown',e=>{
   if(e.button!==0||(e.pointerType==='touch'&&(ignoreTouchClick||!e.isPrimary))||isDragging()||!layout?.hasGroups)return;
   if(e.target.closest('.ob-toast')||e.target.closest('.ob-state-box')||e.target.closest('.ob-test-btn,.ob-exit-return'))return;
   hideEdgeTip();

   const outPort=e.target.closest('.ob-out-port');
   if(outPort){
    e.preventDefault();e.stopPropagation();if(data?.stale||switching)return;
    const gName=outPort.dataset.outPortGroup,gNode=layout.nodes.get(gName);
    if(!gNode||gNode.type!=='selector')return;
    const start=getOutPortWorldCoords(gName);if(!start)return;
    const sr=stage.getBoundingClientRect();
    wireDrag={group:gName,startX:start.x,startY:start.y,direct:isDirectPointer(e),clientX:e.clientX,clientY:e.clientY,
     validTargets:new Set((gNode.choices||[]).filter(c=>layout.nodes.has(c))),hoveredTarget:null,pointerId:e.pointerId};
    try{stage.setPointerCapture?.(e.pointerId);}catch{}
    dragPathEl=svgEl('path',{class:'ob-edge ob-edge-drag'});
    const pt=clientToWorld(e.clientX,e.clientY,sr);
    dragPathEl.setAttribute('d',bezierPath(start.x,start.y,pt.x,pt.y));edgesBaseGroup.append(dragPathEl);
    stage.classList.add('is-wire-dragging');updateHighlights();return;
   }

   const subItem=e.target.closest('.ob-sub-item');
   if(subItem){
    e.preventDefault();e.stopPropagation();if(data?.stale||switching)return;
    const gName=subItem.dataset.subGroup,cName=subItem.dataset.subChoice,gNode=layout.nodes.get(gName);
    if(!gNode||gNode.type!=='selector'||!cName)return;
    const sp=getOutPortWorldCoords(gName);if(!sp)return;
    const child=layout.allNodes.get(cName);
    const height=nodeHeights.get(cName)||(child?.type==='urltest'?
     (coarsePointer.matches?60:48)+(child.choices?.length||1)*(coarsePointer.matches?29:22):
     (coarsePointer.matches?144:112));
    subDrag={group:gName,choice:cName,portX:sp.x,portY:sp.y,startClientX:e.clientX,startClientY:e.clientY,height,moved:false,pointerId:e.pointerId};
    return;
   }

   const drawerBtn=e.target.closest('.ob-drawer-toggle');
   if(drawerBtn){
    if(isDirectPointer(e))drawerTap={button:drawerBtn,pointerId:e.pointerId,x:e.clientX,y:e.clientY,moved:false};
    return;
   }

   const head=e.target.closest('.ob-node-head');
   if(head){
    const nodeEl=head.closest('.ob-node'),name=nodeEl?.dataset.nodeName,pos=name?positions.get(name):null;
    if(!pos)return;e.stopPropagation();
    const pt=clientToWorld(e.clientX,e.clientY);
    nodeDrag={name,nodeEl,startClientX:e.clientX,startClientY:e.clientY,grabX:pt.x-pos.x,grabY:pt.y-pos.y,
     width:nodeWidths.get(name),height:placementHeight(layout.nodes.get(name),nodeHeights.get(name)),moved:false,pointerId:e.pointerId};
    return;
   }

   if(!e.target.closest('.ob-node')){
    e.preventDefault();
    panDrag={startClientX:e.clientX,startClientY:e.clientY,startPanX:panX,startPanY:panY,moved:false,pointerId:e.pointerId,
     edgeTap:isDirectPointer(e)&&Boolean(e.target.closest('.ob-edge-hit'))};
   }
  },sig);

  root.addEventListener('pointermove',e=>{
   if(moveTouch(e))return;
   if(drawerTap?.pointerId===e.pointerId){
    if(Math.hypot(e.clientX-drawerTap.x,e.clientY-drawerTap.y)>=DRAG_THRESHOLD)drawerTap.moved=true;
    return;
   }
   if(exitDrag?.pointerId===e.pointerId){
    const drag=exitDrag,dx=e.clientX-drag.startClientX,dy=e.clientY-drag.startClientY;
    if(!drag.moved){
     if(isDirectPointer(e)){
      if(Math.abs(dy)>=DRAG_THRESHOLD&&Math.abs(dy)>Math.abs(dx)){
       cancelExitDrag();finishDrag();return;
      }
      if(dx>-DRAG_THRESHOLD)return;
     }else if(Math.abs(dx)<DRAG_THRESHOLD&&Math.abs(dy)<DRAG_THRESHOLD){
      return;
     }
     drag.moved=true;try{stage.setPointerCapture?.(drag.pointerId);}catch{}
     drag.ghost=createExitGhost(drag.name);
     hideEdgeTip();exitDrawer.classList.add('is-dragging-exit');stage.classList.add('is-exit-dragging');
     for(const name of layout.exits.get(drag.name).groups){
      const group=layout.nodes.get(name);
      if(group.type==='selector'&&(group.current===drag.name||canSwitch()))drag.targets.add(name);
     }
     for(const [name,card] of nodeEls){
      if(!isGroupNode(layout.nodes.get(name)))continue;
      card.classList.toggle('is-drop-target',drag.targets.has(name));
      card.classList.toggle('is-drag-dimmed',!drag.targets.has(name));
     }
    }
    updateExitDragVisual(e);
    return;
   }
   if(wireDrag?.pointerId===e.pointerId&&dragPathEl){
    updateWireDragVisual(e);
    return;
   }
   if(subDrag?.pointerId===e.pointerId){
    if(!subDrag.moved&&Math.hypot(e.clientX-subDrag.startClientX,e.clientY-subDrag.startClientY)>=DRAG_THRESHOLD){
     subDrag.moved=true;try{stage.setPointerCapture?.(subDrag.pointerId);}catch{}
     subDrag.ghost=el('div','ob-ghost ob-pointer-ghost ob-pointer-sub',`${subDrag.choice} · 松开切换`);
     subDrag.ghost.setAttribute('aria-hidden','true');
     stage.classList.add('is-sub-dragging');dragPathEl=svgEl('path',{class:'ob-edge ob-edge-drag'});edgesBaseGroup.append(dragPathEl);
    }
    if(subDrag.moved)updateSubDragVisual(e);
    return;
   }
   if(nodeDrag?.pointerId===e.pointerId){
    if(!nodeDrag.moved&&Math.hypot(e.clientX-nodeDrag.startClientX,e.clientY-nodeDrag.startClientY)>=DRAG_THRESHOLD){
     nodeDrag.moved=true;try{stage.setPointerCapture?.(nodeDrag.pointerId);}catch{}
     nodeDrag.nodeEl.classList.add('is-dragging');stage.classList.add('is-node-dragging');
    }
    if(nodeDrag.moved)updateNodeDragVisual(e);
    return;
   }
   if(panDrag?.pointerId===e.pointerId){
    const dx=e.clientX-panDrag.startClientX,dy=e.clientY-panDrag.startClientY;
    if(!panDrag.moved&&Math.hypot(dx,dy)>=DRAG_THRESHOLD){
     panDrag.moved=true;try{stage.setPointerCapture?.(panDrag.pointerId);}catch{}
     stage.classList.add('is-panning');
    }
    if(panDrag.moved){fitPending=false;panX=panDrag.startPanX+dx;panY=panDrag.startPanY+dy;applyTransform();}
   }
  },sig);

  root.addEventListener('pointerup',e=>{
   if(endTouch(e))return;
   if(drawerTap?.pointerId===e.pointerId){
    const {button,moved}=drawerTap;drawerTap=null;
    ignoreTouchClick=true;
    if(!moved&&doc.elementFromPoint(e.clientX,e.clientY)?.closest('.ob-drawer-toggle')===button)toggleDrawer(button.dataset.drawerGroup);
   }else if(exitDrag?.pointerId===e.pointerId){
    const {name,moved}=exitDrag,drop=moved?exitDrop(e,exitDrag):null;
    if(moved&&isDirectPointer(e))ignoreTouchClick=true;
    cancelExitDrag();
    if(drop){
     if(drop.group){
      finishDrag();
      switchFromDrawer(drop.group.name,name);
      return;
     }else if(layout.nodes.has(name))flashCanvasExit(name);
     else{
      pulledExits.add(name);savePoint(name,drop.spot);
      renderGraph({preservePositions:true});
     }
    }
   }else if(wireDrag?.pointerId===e.pointerId){
    const {group,direct,clientX,clientY}=wireDrag;
    const hit=direct&&Math.hypot(e.clientX-clientX,e.clientY-clientY)<DRAG_THRESHOLD?null:wireDrop(e);
    if(direct)ignoreTouchClick=true;
    cancelWireDrag();finishDrag();
    if(hit&&layout?.nodes.has(hit))void triggerSwitch(group,hit);
    return;
   }else if(subDrag?.pointerId===e.pointerId){
    const {group,choice,height,moved}=subDrag;
    if(moved&&isDirectPointer(e))ignoreTouchClick=true;
    const inCanvas=moved&&hitTestCanvasAt(e.clientX,e.clientY).inCanvas;
    const pt=inCanvas?subGhostPoint(e):null;
    cancelSubDrag();finishDrag();
    if(!moved)setToast('info','拖到画布上松开才会切换',{autoHideMs:2200,kind:'sub-hint'});
    else if(inCanvas&&layout?.nodes.has(group))void triggerSwitch(group,choice,subDrop(pt,{choice,height}));
    return;
   }else if(nodeDrag?.pointerId===e.pointerId){
    const {name,width,height,moved}=nodeDrag;
    const spot=moved?freeSpot(name,draggedNodePoint(e,nodeDrag),width,height):null;
    finishNodeDrag(spot);
    if(spot){
     if(isDirectPointer(e))ignoreTouchClick=true;
     suppressNextHeaderClick=true;setTimeout(()=>{suppressNextHeaderClick=false;},0);
     savePoint(name,spot);
    }
   }else if(panDrag?.pointerId===e.pointerId){
    const {moved,edgeTap}=panDrag;cancelPanDrag(false);
    if(moved&&isDirectPointer(e))ignoreTouchClick=true;
    if(!moved&&!edgeTap&&selectedGroup)setSelectedGroup(null);
   }else return;
   finishDrag();
  },sig);

  function cancelInteraction({clearTouches=false}={}){
   if(touches.size||isDragging())ignoreTouchClick=true;
   pinch=null;
   if(clearTouches)touches.clear();
   cancelAllDrags();hideEdgeTip();nameTip.hidden=true;finishDrag();
  }
  const ownsDrag=id=>[exitDrag,wireDrag,subDrag,nodeDrag,panDrag,drawerTap].some(drag=>drag?.pointerId===id);
  root.addEventListener('pointercancel',e=>{
   if(ownsDrag(e.pointerId)||pinch?.ids.includes(e.pointerId))cancelInteraction();
   touches.delete(e.pointerId);
  },sig);
  stage.addEventListener('lostpointercapture',e=>{
   if(e.target===stage&&ownsDrag(e.pointerId))cancelInteraction();
  },sig);
  root.addEventListener('blur',()=>cancelInteraction({clearTouches:true}),sig);
  root.addEventListener('keydown',e=>{
   if(e.key!=='Escape')return;
   if(tourState){e.preventDefault();closeTour(true);return;}
   if(isDragging()){e.preventDefault();cancelInteraction();}
  },sig);
  root.addEventListener('resize',()=>{
   if(mode!=='canvas')return;
   if(isDragging()||touches.size)cancelInteraction();
   applyAsideCollapsed();sizeWorkspace();
   if(layout?.hasGroups){if(tablet()){fitPending=true;fitInitialView();}applyTransform({clamp:!fitsScreen()});}
   if(tourState)positionTourStep();
  },sig);
  coarsePointer.addEventListener('change',()=>{
   syncViewHelp();
   if(mode!=='canvas'||!layout?.hasGroups)return;
   cancelInteraction();
   // A pointer change can alter node heights while the same page stays open.
   renderGraph({preservePositions:false,keepSavedPositions:true});
  },sig);
  const workspaceObserver=new root.ResizeObserver(sizeWorkspace);
  workspaceObserver.observe(pageHead);workspaceObserver.observe(staleBanner);

  nodesLayer.addEventListener('click',e=>{
   const testBtn=e.target.closest('.ob-test-btn');
   if(testBtn){e.stopPropagation();if(testBtn.dataset.testNode)triggerDelayTest([testBtn.dataset.testNode]);return;}
   const putBack=e.target.closest('[data-return-exit]');
   if(putBack&&switching?.choice!==putBack.dataset.returnExit&&pulledExits.delete(putBack.dataset.returnExit)){renderGraph({preservePositions:true});return;}
   if(e.target.closest('.ob-out-port')||e.target.closest('.ob-sub-item'))return;
   const drBtn=e.target.closest('.ob-drawer-toggle');
   if(drBtn){if(drBtn.dataset.drawerGroup)toggleDrawer(drBtn.dataset.drawerGroup);return;}
   const head=e.target.closest('.ob-node-head.is-group-head');
   if(head){
    if(suppressNextHeaderClick){suppressNextHeaderClick=false;return;}
    const name=head.closest('.ob-node')?.dataset.nodeName;if(!name)return;
    setSelectedGroup(selectedGroup===name?null:name);
   }
  },sig);

  nodesLayer.addEventListener('keydown',e=>{
   if(e.target.closest('.ob-test-btn,.ob-exit-return'))return;
   if(e.key!=='Enter'&&e.key!==' ')return;
   const head=e.target.closest('.ob-node-head.is-group-head');if(!head)return;
   e.preventDefault();const name=head.closest('.ob-node')?.dataset.nodeName;if(!name)return;
   setSelectedGroup(selectedGroup===name?null:name);
  },sig);

  doc.addEventListener('visibilitychange',()=>{
   if(doc.hidden){
    cancelInteraction({clearTouches:true});
    stopTrafficPolling();
    pauseDelayPolling();
   }else if(mode==='canvas'&&activeId){
    startTrafficPolling();
    continueDelayRun();
    if(Date.now()-lastLoadedAt>=refreshMs)void load(false);
   }
  },sig);

  function stopTimer(){if(refreshTimer!==null){clearInterval(refreshTimer);refreshTimer=null;}}
  function startTimer(){stopTimer();refreshTimer=setInterval(()=>{if(mode==='canvas'&&activeId&&!doc.hidden)void load(false);},refreshMs);}

  function resetCanvasRuntime(){
   pinch=null;touches.clear();ignoreTouchClick=false;lastPressWasDirect=false;nameTip.hidden=true;
   cancelAllDrags();closeTour(false);switching?.controller.abort();switching=null;clearSwitchingPath();clearGhost();
   fetchController?.abort();fetchController=null;setToast('','');stopTimer();
   stopTrafficPolling();stopDelayRun();
   trafficAnswered=false;trafficState=null;trafficEdges=new Map();delayResults.clear();delayUnsupported=false;hideEdgeTip();
   data=null;layout=null;savedPositions=new Map();positions=new Map();openDrawers=new Set();
   if(drawerSortFrame!==null)root.cancelAnimationFrame(drawerSortFrame);
   drawerSortFrame=null;queuedGraph=null;switchingPlacement=null;
   pulledExits.clear();exitRows.clear();exitNumbers.clear();
   pullOrder=[];exitOrder=[];renderedExits=[];exitHovered=false;exitSearch.value='';
   exitList.replaceChildren(exitEmpty);exitDrawer.hidden=true;
   selectedGroup=null;showAllCandidates=false;panX=0;panY=0;zoom=1;fitPending=true;loading=false;loadError='';tourCheckedForShow=false;
   clearCaches();
  }

  function show(agentId){
   const nextMode=agentId==null?'hidden':agentId===''?'overview':'canvas';
   const nextId=nextMode==='canvas'?agentId:null;
   if(nextMode===mode&&nextId===activeId)return;
   resetCanvasRuntime();
   stopOverview();
   mode=nextMode;activeId=nextId;
   overviewView.hidden=mode!=='overview';
   canvasView.hidden=mode!=='canvas';
   renderNav();
   if(mode==='overview'){
    overviewCache.clear();
    renderOverview();
    return;
   }
   if(mode==='canvas'&&activeId){
    updateHeader();startTimer();void load(true);startTrafficPolling();
   }
  }
  function close(){show(null);workspaceObserver.disconnect();events.abort();}

  return {show,updateAgents,refresh:()=>load(false),close,activeId:()=>activeId,mode:()=>mode};
 }

 const api={create,computeLayout,sameTopology,resolvePositions,readSavedLayout,writeSavedLayout,navBadge,formatAgo,formatDelay,stateMessageFor,computeTrafficFlow,formatTrafficRate,formatEdgeTrafficTooltip,translateDelayError,overviewStatusForAgent,overviewStatusForGraph,renderThumbnailSvg,LAYOUT_KEY_PREFIX,TOUR_DONE_KEY,ASIDE_COLLAPSED_KEY,LAYOUT_SCHEMA_VERSION};
 if(typeof module==='object'&&module.exports)module.exports=api;
 else root.OutboundCanvas=api;
})(typeof globalThis==='object'?globalThis:this);
