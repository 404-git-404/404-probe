(function(root){
  'use strict';
  const HOUR=3600000, DAY=24*HOUR, BEIJING=8*HOUR;
  const clamp=(v,min,max)=>Math.max(min,Math.min(max,v));
  const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
  const beijing=(at,span=DAY)=>{
    const iso=new Date(at+BEIJING).toISOString();
    return span<=DAY?iso.slice(11,16):span<=7*DAY?iso.slice(5,16).replace('T',' '):iso.slice(5,10);
  };
  const isEveningAt=at=>{
    const h=((((at+BEIJING)%DAY)+DAY)%DAY)/HOUR;
    return h>=20&&h<23;
  };
  const resolutionLabel=ms=>({60000:'1 分钟',300000:'5 分钟',3600000:'1 小时'})[ms]||'—';
  const seriesTokens=['net-series-1','net-series-2','net-series-3','net-series-4','net-series-5','net-series-6','net-series-7','net-series-8'];
  const fallbackLight=['#2375ca','#7e57c6','#0b866e','#c66a15','#c64580','#588c21','#2d7d9a','#ad5341'];
  const fallbackDark=['#5ca8fc','#b392f8','#3ecfb0','#f2a452','#f07cb0','#9bd15b','#5cd4e8','#f28770'];
  const colorToken=(name,el)=>globalThis.getComputedStyle?.(el||globalThis.document?.documentElement)?.getPropertyValue(name).trim()||'';
  const seriesColor=index=>{
    const idx=((index%seriesTokens.length)+seriesTokens.length)%seriesTokens.length;
    const token='--color-'+seriesTokens[idx];
    const resolved=colorToken(token);
    if(resolved)return resolved;
    const isDark=globalThis.document?.documentElement?.dataset?.theme==='dark';
    return (isDark?fallbackDark:fallbackLight)[idx];
  };

  function niceAxis(maxVal,isLatency){
    const safe=Math.max(maxVal||0,isLatency?50:20);
    const presets=isLatency
      ?[[50,10],[100,25],[200,50],[250,50],[400,100],[500,100],[750,250],[1000,250],[1500,500],[2000,500],[3000,1000],[4000,1000]]
      :[[20,5],[40,10],[50,10],[100,25],[200,50],[250,50],[400,100],[500,100],[1000,250],[2000,500]];
    for(const [top,step] of presets){
      if(safe<=top)return {top,step};
    }
    const raw=safe/4;
    const pow=Math.pow(10,Math.floor(Math.log10(raw)));
    const frac=raw/pow;
    const step=(frac<=1?1:frac<=2?2:frac<=2.5?2.5:frac<=5?5:10)*pow;
    const top=Math.max(step*4,Math.ceil(safe/step)*step);
    return {top,step};
  }

  function smoothedValues(points,getValue,smooth){
    const out=new Array(points.length).fill(null);
    let prev=null;
    for(let i=0;i<points.length;i++){
      const raw=getValue(points[i]);
      if(raw==null){prev=null;continue;}
      prev=prev!=null&&smooth?prev*0.72+raw*0.28:raw;
      out[i]=prev;
    }
    return out;
  }

  function buildPath(points,vals,xFn,yFn){
    let linePath='', seg='', prevNull=true, firstX=0, lastX=0;
    const segments=[];
    for(let i=0;i<points.length;i++){
      const v=vals[i];
      if(v==null){
        if(seg){segments.push({d:seg,x0:firstX,x1:lastX});seg='';}
        prevNull=true;
        continue;
      }
      const px=xFn(points[i].start), py=yFn(v);
      const cmd=(prevNull?'M':'L')+px.toFixed(1)+' '+py.toFixed(1);
      linePath+=cmd;
      seg+=cmd;
      if(prevNull){firstX=px;}
      lastX=px;
      prevNull=false;
    }
    if(seg)segments.push({d:seg,x0:firstX,x1:lastX});
    // Render isolated single points as tiny horizontal strokes so they stay visible.
    if(segments.length){
      let isolated='';
      for(const s of segments){
        isolated+=s.d;
        if(!s.d.includes('L'))isolated+='l.1 0';
      }
      linePath=isolated;
    }
    return {linePath,segments};
  }

  function spark(points){
    if(!points?.length)return '';
    const values=points.map(p=>p.p50_ms).filter(v=>v!=null);
    if(!values.length)return '';
    const lo=Math.min(...values),hi=Math.max(...values),start=points[0].start;
    const span=points.at(-1).start-start||1;
    const vals=smoothedValues(points,p=>p.p50_ms,false);
    const {linePath}=buildPath(points,vals,t=>1+118*(t-start)/span,v=>26-22*(v-lo)/(hi-lo||1));
    return '<svg class="net-spark" aria-hidden="true" viewBox="0 0 120 28" preserveAspectRatio="none"><path d="'+linePath+'"/></svg>';
  }

  function distToSegment(px,py,x1,y1,x2,y2){
    const dx=x2-x1, dy=y2-y1;
    const lenSq=dx*dx+dy*dy;
    if(lenSq<=0.0001)return Math.hypot(px-x1,py-y1);
    const t=clamp(((px-x1)*dx+(py-y1)*dy)/lenSq,0,1);
    return Math.hypot(px-(x1+t*dx),py-(y1+t*dy));
  }

  let uidSeq=0;

  function attach(boxes,{start,end,lines,metric,lossKey,smooth,threshold,onZoom,tooltip,rail,tooltipEl}){
    const uid=++uidSeq;
    const mainBox=boxes[0], lossBox=boxes[1];
    const span=Math.max(1,end-start);
    const visible=lines.filter(line=>!line.hidden);
    const scopeEl=mainBox.closest('#network-placeholder')||globalThis.document?.documentElement;
    let drag=null, hoverAt=null, railFocusSlot=null, plotFocusSlot=null, geo=null;
    const events=new AbortController();

    const activeFocusSlot=()=>{
      const slot=railFocusSlot??plotFocusSlot;
      return slot&&visible.some(l=>l.object.slot===slot)?slot:null;
    };

    function findPointIndex(points,at){
      if(!points.length)return -1;
      const step=points[0].end>points[0].start?points[0].end-points[0].start:span/Math.max(1,points.length);
      let idx=clamp(Math.floor((at-points[0].start)/step),0,points.length-1);
      while(idx+1<points.length&&points[idx+1].start<=at)idx++;
      while(idx>0&&points[idx].start>at)idx--;
      return idx;
    }

    function draw(){
      if(!mainBox||!lossBox)return;
      const W=Math.max(220,mainBox.clientWidth);
      const L=50, R=10, H=326, top=28, low=H-26, inner=Math.max(1,W-L-R);
      const H2=138, top2=10, low2=H2-24;
      const isLatency=metric!=='jitter_ms';
      const x=at=>L+((clamp(at,start,end)-start)/span)*inner;
      const timeFromX=px=>Math.round(start+clamp((px-L)/inner,0,1)*span);

      const available=new Set(), markers=new Map(), renderedVals=new Map();
      let dataMax=0;
      for(const line of visible){
        const vals=smoothedValues(line.points,p=>p[metric],smooth);
        renderedVals.set(line.object.slot,vals);
        for(let i=0;i<line.points.length;i++){
          const p=line.points[i];
          if(p.samples)available.add(p.start);
          const v=vals[i];
          if(v!=null&&v>dataMax)dataMax=v;
        }
        for(const change of line.changes||[])markers.set(change.at,{label:line.name+' 换过目标',className:'net-change'});
        if(line.semanticsChange!=null)markers.set(line.semanticsChange,{label:line.name+' 统计方式变更',className:'net-change net-semantics'});
      }

      let axisTarget=Math.max(dataMax*1.06,isLatency?50:20);
      if(isLatency&&threshold>0&&dataMax>0&&threshold<=dataMax*1.4){
        axisTarget=Math.max(axisTarget,threshold*1.15);
      }
      const {top:yTop,step:yStep}=niceAxis(axisTarget,isLatency);
      const y=v=>low-((low-top)*v)/yTop;
      const y2=v=>low2-((low2-top2)*clamp(v,0,100))/100;

      const cEvTop=colorToken('--net-ev-fill-top',scopeEl)||'rgba(255,255,255,0.048)';
      const cEvBot=colorToken('--net-ev-fill-bot',scopeEl)||'rgba(255,255,255,0.018)';
      const cEvStroke=colorToken('--net-ev-stroke',scopeEl)||'rgba(245,182,74,0.65)';
      const cHatch=colorToken('--net-hatch',scopeEl)||'rgba(148,163,184,0.17)';

      const areaGrads=visible.map((line,i)=>{
        const col=line.color||seriesColor(line.seriesIndex??i);
        return '<linearGradient id="net-area-'+uid+'-'+i+'" x1="0" y1="0" x2="0" y2="1">'+
          '<stop offset="0%" stop-color="'+esc(col)+'" stop-opacity="0.18"/>'+
          '<stop offset="82%" stop-color="'+esc(col)+'" stop-opacity="0.02"/>'+
          '<stop offset="100%" stop-color="'+esc(col)+'" stop-opacity="0"/>'+
          '</linearGradient>';
      }).join('');

      let svg='<defs>'+
        '<linearGradient id="net-ev-main-'+uid+'" x1="0" y1="0" x2="0" y2="1">'+
        '<stop offset="0%" stop-color="'+esc(cEvTop)+'"/><stop offset="100%" stop-color="'+esc(cEvBot)+'"/></linearGradient>'+
        '<pattern id="net-gap-main-'+uid+'" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">'+
        '<line x1="0" y1="0" x2="0" y2="7" stroke="'+esc(cHatch)+'" stroke-width="2"/></pattern>'+
        '<clipPath id="net-clip-main-'+uid+'"><rect x="'+L+'" y="'+(top-2)+'" width="'+inner+'" height="'+(low-top+4)+'"/></clipPath>'+
        areaGrads+'</defs>';

      const evBands=[];
      for(let day=Math.floor((start+BEIJING)/DAY);day<=Math.floor((end+BEIJING)/DAY);day++){
        const evA=day*DAY-BEIJING+20*HOUR, evB=evA+3*HOUR;
        if(evB>start&&evA<end){
          const ex1=x(Math.max(evA,start)), ex2=x(Math.min(evB,end));
          evBands.push([ex1,ex2]);
          svg+='<rect class="net-evening" x="'+ex1.toFixed(1)+'" y="'+top+'" width="'+Math.max(1,ex2-ex1).toFixed(1)+'" height="'+(low-top)+'" fill="url(#net-ev-main-'+uid+')"/>';
          svg+='<line x1="'+ex1.toFixed(1)+'" x2="'+ex2.toFixed(1)+'" y1="'+top+'" y2="'+top+'" stroke="'+esc(cEvStroke)+'" stroke-width="1.5"/>';
          if(ex2-ex1>44){
            svg+='<text class="net-ev-label" x="'+((ex1+ex2)/2).toFixed(1)+'" y="'+(top+14)+'" text-anchor="middle">晚高峰</text>';
          }
        }
      }

      const refPoints=visible[0]?.points||[];
      const gapBands=[];
      let gapStart=null;
      for(const p of refPoints){
        if(!available.has(p.start)){gapStart=gapStart??p.start;continue;}
        if(gapStart!=null){gapBands.push([gapStart,p.start]);gapStart=null;}
      }
      if(gapStart!=null)gapBands.push([gapStart,end]);
      for(const [a,b] of gapBands){
        const gx1=x(a), gx2=x(b);
        svg+='<rect class="net-gap" x="'+gx1.toFixed(1)+'" y="'+top+'" width="'+Math.max(2,gx2-gx1).toFixed(1)+'" height="'+(low-top)+'" fill="url(#net-gap-main-'+uid+')"/>';
      }

      const tickCount=W<480?4:6;
      const tickTimes=[];
      for(let k=0;k<=tickCount;k++){
        const at=start+(span*k)/tickCount;
        tickTimes.push(at);
        const px=x(at);
        if(k>0&&k<tickCount){
          svg+='<line class="net-grid-v" x1="'+px.toFixed(1)+'" x2="'+px.toFixed(1)+'" y1="'+top+'" y2="'+low+'"/>';
        }
        const anchor=k===0?'start':k===tickCount?'end':'middle';
        svg+='<text x="'+px.toFixed(1)+'" y="'+(H-5)+'" text-anchor="'+anchor+'">'+beijing(at,span)+'</text>';
      }

      for(let v=0;v<=yTop+0.001;v+=yStep){
        const py=y(v);
        const isBase=v===0;
        svg+='<line class="'+(isBase?'net-grid-base':'net-grid')+'" x1="'+L+'" x2="'+(W-R)+'" y1="'+py.toFixed(1)+'" y2="'+py.toFixed(1)+'"/>';
        const isTop=Math.abs(v-yTop)<0.1;
        svg+='<text class="net-y-tick" x="'+(L-8)+'" y="'+(py+4).toFixed(1)+'" text-anchor="end">'+Math.round(v)+(isTop?' ms':'')+'</text>';
      }

      for(const [at,mark] of markers){
        if(at<start||at>end)continue;
        const cx=x(at);
        svg+='<line class="'+mark.className+'" x1="'+cx.toFixed(1)+'" x2="'+cx.toFixed(1)+'" y1="'+top+'" y2="'+low+'"/>';
        svg+='<polygon class="net-change-mark" points="'+cx.toFixed(1)+','+(top-3.5)+' '+(cx+3).toFixed(1)+','+top+' '+cx.toFixed(1)+','+(top+3.5)+' '+(cx-3).toFixed(1)+','+top+'"/>';
      }

      const alertStep=visible.length>5?3:4.2;
      visible.forEach((line,laneIdx)=>{
        const ay=4+laneIdx*alertStep;
        const slotAttr=esc(line.object.slot);
        for(const alert of line.alerts||[]){
          const a=Math.max(start,alert.start), b=Math.min(end,alert.end??end);
          if(b<=a)continue;
          svg+='<line class="net-chart-alert" data-slot="'+slotAttr+'" x1="'+x(a).toFixed(1)+'" x2="'+x(b).toFixed(1)+'" y1="'+ay.toFixed(1)+'" y2="'+ay.toFixed(1)+'"/>';
        }
      });

      let areasHtml='', linesHtml='';
      visible.forEach((line,i)=>{
        const slotAttr=esc(line.object.slot);
        const seriesNum=((line.seriesIndex??i)%8)+1;
        const col=line.color||seriesColor(line.seriesIndex??i);
        const vals=renderedVals.get(line.object.slot);
        const {linePath,segments}=buildPath(line.points,vals,x,y);
        const areaD=segments.map(seg=>seg.d+' L'+seg.x1.toFixed(1)+' '+low+' L'+seg.x0.toFixed(1)+' '+low+' Z').join(' ');
        areasHtml+='<path class="net-series-area" data-slot="'+slotAttr+'" d="'+areaD+'" fill="url(#net-area-'+uid+'-'+i+')"/>';
        linesHtml+='<path class="net-series" data-slot="'+slotAttr+'" data-series="'+seriesNum+'" d="'+linePath+'" stroke="'+esc(col)+'"/>';
      });
      svg+='<g clip-path="url(#net-clip-main-'+uid+')" class="net-areas-g">'+areasHtml+'</g>';
      svg+='<g clip-path="url(#net-clip-main-'+uid+')" class="net-lines-g">'+linesHtml+'</g>';

      if(isLatency&&threshold>0&&threshold<=yTop){
        const ty=y(threshold);
        const thLabel='门槛 '+threshold;
        const pillW=Math.max(58,thLabel.length*8+16);
        const pillX=W-R-pillW-2;
        svg+='<line class="net-threshold" x1="'+L+'" x2="'+(pillX-3).toFixed(1)+'" y1="'+ty.toFixed(1)+'" y2="'+ty.toFixed(1)+'"/>';
        svg+='<rect class="net-th-pill" x="'+pillX.toFixed(1)+'" y="'+(ty-10).toFixed(1)+'" width="'+pillW+'" height="20" rx="5"/>';
        svg+='<text class="net-th-label" x="'+(pillX+pillW/2).toFixed(1)+'" y="'+(ty+4).toFixed(1)+'" text-anchor="middle">'+thLabel+'</text>';
      }

      const dotsHtml=visible.map((line,i)=>{
        const slotAttr=esc(line.object.slot);
        const seriesNum=((line.seriesIndex??i)%8)+1;
        const col=line.color||seriesColor(line.seriesIndex??i);
        return '<circle class="net-hover-dot" data-slot="'+slotAttr+'" data-series="'+seriesNum+'" r="4" fill="'+esc(col)+'" visibility="hidden"/>';
      }).join('');
      svg+='<line class="net-cross" y1="'+top+'" y2="'+low+'" visibility="hidden"/>';
      svg+='<g class="net-dots-g">'+dotsHtml+'</g>';
      svg+='<rect class="net-brush" y="'+top+'" height="'+(low-top)+'" visibility="hidden"/>';

      mainBox.innerHTML='<svg class="net-main-svg" width="'+W+'" height="'+H+'" viewBox="0 0 '+W+' '+H+'" aria-hidden="true">'+svg+'</svg>';

      // Packet Loss Sub-Chart (exact same W / L / R for aligned time axes)
      let svg2='<defs>'+
        '<linearGradient id="net-ev-loss-'+uid+'" x1="0" y1="0" x2="0" y2="1">'+
        '<stop offset="0%" stop-color="'+esc(cEvTop)+'"/><stop offset="100%" stop-color="'+esc(cEvBot)+'"/></linearGradient>'+
        '<pattern id="net-gap-loss-'+uid+'" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">'+
        '<line x1="0" y1="0" x2="0" y2="7" stroke="'+esc(cHatch)+'" stroke-width="2"/></pattern>'+
        '<clipPath id="net-clip-loss-'+uid+'"><rect x="'+L+'" y="'+(top2-2)+'" width="'+inner+'" height="'+(low2-top2+4)+'"/></clipPath>'+
        '</defs>';

      for(const [ex1,ex2] of evBands){
        svg2+='<rect class="net-evening" x="'+ex1.toFixed(1)+'" y="'+top2+'" width="'+Math.max(1,ex2-ex1).toFixed(1)+'" height="'+(low2-top2)+'" fill="url(#net-ev-loss-'+uid+')"/>';
      }
      for(const [a,b] of gapBands){
        const gx1=x(a), gx2=x(b);
        svg2+='<rect class="net-gap" x="'+gx1.toFixed(1)+'" y="'+top2+'" width="'+Math.max(2,gx2-gx1).toFixed(1)+'" height="'+(low2-top2)+'" fill="url(#net-gap-loss-'+uid+')"/>';
      }
      tickTimes.forEach((at,k)=>{
        const px=x(at);
        if(k>0&&k<tickTimes.length-1){
          svg2+='<line class="net-grid-v" x1="'+px.toFixed(1)+'" x2="'+px.toFixed(1)+'" y1="'+top2+'" y2="'+low2+'"/>';
        }
        const anchor=k===0?'start':k===tickTimes.length-1?'end':'middle';
        svg2+='<text x="'+px.toFixed(1)+'" y="'+(H2-4)+'" text-anchor="'+anchor+'">'+beijing(at,span)+'</text>';
      });
      [0,50,100].forEach(v=>{
        const py=y2(v);
        svg2+='<line class="'+(v===0?'net-grid-base':'net-grid')+'" x1="'+L+'" x2="'+(W-R)+'" y1="'+py.toFixed(1)+'" y2="'+py.toFixed(1)+'"/>';
        svg2+='<text x="'+(L-8)+'" y="'+(py+4).toFixed(1)+'" text-anchor="end">'+v+'%</text>';
      });
      for(const [at,mark] of markers){
        if(at<start||at>end)continue;
        const cx=x(at);
        svg2+='<line class="'+mark.className+'" x1="'+cx.toFixed(1)+'" x2="'+cx.toFixed(1)+'" y1="'+top2+'" y2="'+low2+'"/>';
      }

      const count=Math.max(1,refPoints.length||1);
      const barW=Math.max(1.5,Math.min(3.8,(inner/count)*0.8));
      let lossPaths='';
      visible.forEach((line,si)=>{
        const slotAttr=esc(line.object.slot);
        const seriesNum=((line.seriesIndex??si)%8)+1;
        const col=line.color||seriesColor(line.seriesIndex??si);
        const offset=(si-(visible.length-1)/2)*Math.min(1.5,barW*0.55);
        let d='';
        for(const p of line.points){
          const lv=p[lossKey];
          if(lv!=null&&lv>0){
            const px=(x(p.start)+offset).toFixed(1);
            d+='M'+px+' '+low2+'V'+y2(lv).toFixed(1);
          }
        }
        lossPaths+='<path class="net-loss-path" data-slot="'+slotAttr+'" data-series="'+seriesNum+'" d="'+d+'" stroke="'+esc(col)+'" stroke-width="'+barW.toFixed(1)+'"/>';
      });
      svg2+='<g clip-path="url(#net-clip-loss-'+uid+')" class="net-loss-g">'+lossPaths+'</g>';
      svg2+='<line class="net-cross" y1="'+top2+'" y2="'+low2+'" visibility="hidden"/>';
      svg2+='<rect class="net-brush" y="'+top2+'" height="'+(low2-top2)+'" visibility="hidden"/>';

      lossBox.innerHTML='<svg class="net-loss-svg" width="'+W+'" height="'+H2+'" viewBox="0 0 '+W+' '+H2+'" aria-hidden="true">'+svg2+'</svg>';

      geo={
        W,L,R,H,H2,top,low,top2,low2,inner,x,y,y2,timeFromX,renderedVals,markers,available,barW,
        mainSvg:mainBox.querySelector('svg'),
        lossSvg:lossBox.querySelector('svg'),
        mainCross:mainBox.querySelector('.net-cross'),
        lossCross:lossBox.querySelector('.net-cross'),
        mainBrush:mainBox.querySelector('.net-brush'),
        lossBrush:lossBox.querySelector('.net-brush'),
      };
      applyFocusVisuals();
      if(hoverAt!=null)renderHover(hoverAt);
    }

    function applyFocusVisuals(){
      const focused=activeFocusSlot();
      if(geo?.mainSvg&&geo?.lossSvg){
        geo.mainSvg.classList.toggle('has-focus',focused!=null);
        geo.lossSvg.classList.toggle('has-focus',focused!=null);
        for(const g of [geo.mainSvg.querySelector('.net-areas-g'),geo.mainSvg.querySelector('.net-lines-g'),geo.lossSvg.querySelector('.net-loss-g')]){
          if(!g)continue;
          let topEl=null;
          for(const el of g.children){
            const match=focused!=null&&el.dataset.slot===focused;
            el.classList.toggle('is-focused',match);
            if(match)topEl=el;
          }
          if(topEl)g.appendChild(topEl);
        }
        for(const el of geo.mainSvg.querySelectorAll('.net-chart-alert')){
          el.classList.toggle('is-focused',focused!=null&&el.dataset.slot===focused);
        }
      }
      if(rail){
        for(const item of rail.querySelectorAll('[data-net-legend]')){
          const slot=item.dataset.netLegend;
          const isHidden=item.getAttribute('aria-pressed')==='false';
          item.classList.toggle('is-focused',focused===slot);
          item.classList.toggle('is-dimmed',focused!=null&&focused!==slot&&!isHidden);
        }
      }
      if(hoverAt!=null)renderHover(hoverAt);
    }

    function renderHover(at){
      if(!geo||!visible.length)return;
      const refPts=visible[0]?.points||[];
      const refIdx=findPointIndex(refPts,at);
      const snapAt=refIdx>=0?refPts[refIdx].start:at;
      const px=geo.x(snapAt);
      const focused=activeFocusSlot();

      for(const cross of [geo.mainCross,geo.lossCross]){
        if(!cross)continue;
        cross.setAttribute('x1',px.toFixed(1));
        cross.setAttribute('x2',px.toFixed(1));
        cross.setAttribute('visibility','visible');
      }

      for(const dot of geo.mainSvg.querySelectorAll('.net-hover-dot')){
        const slot=dot.dataset.slot;
        const line=visible.find(l=>l.object.slot===slot);
        const vals=geo.renderedVals.get(slot);
        const idx=line?findPointIndex(line.points,snapAt):-1;
        const v=idx>=0&&vals?vals[idx]:null;
        if(v==null){dot.setAttribute('visibility','hidden');continue;}
        dot.setAttribute('cx',px.toFixed(1));
        dot.setAttribute('cy',geo.y(v).toFixed(1));
        dot.setAttribute('r',focused===slot?'4.8':focused?'2.4':'3.5');
        dot.setAttribute('opacity',focused&&focused!==slot?'0.2':'1');
        dot.setAttribute('visibility','visible');
      }

      if(!tooltipEl)return;
      const marks=[];
      if(isEveningAt(snapAt))marks.push({kind:'ev',label:'晚高峰'});
      if(refIdx>=0&&!geo.available.has(snapAt))marks.push({kind:'gap',label:'无数据'});
      for(const [timestamp,mark] of geo.markers){
        if(Math.abs(geo.x(timestamp)-px)<=6)marks.push({kind:'chg',label:mark.label});
      }
      tooltipEl.innerHTML=tooltip(visible,snapAt,marks,focused);
      tooltipEl.hidden=false;
      const tw=tooltipEl.offsetWidth||240;
      const left=px+16+tw>geo.W-8?Math.max(8,px-tw-14):px+16;
      tooltipEl.style.left=left+'px';
      tooltipEl.style.top='10px';
    }

    function clearHover(){
      hoverAt=null;
      if(plotFocusSlot!==null){
        plotFocusSlot=null;
        applyFocusVisuals();
      }
      geo?.mainCross?.setAttribute('visibility','hidden');
      geo?.lossCross?.setAttribute('visibility','hidden');
      geo?.mainSvg?.querySelectorAll('.net-hover-dot').forEach(d=>d.setAttribute('visibility','hidden'));
      if(tooltipEl)tooltipEl.hidden=true;
    }

    function findNearestSlot(px,py,isLoss){
      if(!geo||!visible.length)return null;
      let bestSlot=null;
      let bestDist=11; // ~10px proximity threshold
      if(!isLoss){
        for(const line of visible){
          const pts=line.points, vals=geo.renderedVals.get(line.object.slot);
          if(!pts.length||!vals)continue;
          const idx=findPointIndex(pts,geo.timeFromX(px));
          const lo=Math.max(0,idx-2), hi=Math.min(pts.length-1,idx+2);
          for(let k=lo;k<=hi;k++){
            const v1=vals[k];
            if(v1==null)continue;
            const x1=geo.x(pts[k].start), y1=geo.y(v1);
            let d=Math.hypot(px-x1,py-y1);
            if(k+1<pts.length&&vals[k+1]!=null){
              const x2=geo.x(pts[k+1].start), y2=geo.y(vals[k+1]);
              d=Math.min(d,distToSegment(px,py,x1,y1,x2,y2));
            }
            if(d<bestDist){bestDist=d;bestSlot=line.object.slot;}
          }
        }
      }else{
        visible.forEach((line,si)=>{
          const pts=line.points;
          if(!pts.length)return;
          const offset=(si-(visible.length-1)/2)*Math.min(1.5,geo.barW*0.55);
          const idx=findPointIndex(pts,geo.timeFromX(px));
          const lo=Math.max(0,idx-2), hi=Math.min(pts.length-1,idx+2);
          for(let k=lo;k<=hi;k++){
            const lv=pts[k][lossKey];
            if(lv==null||lv<=0)continue;
            const bx=geo.x(pts[k].start)+offset;
            const by=geo.y2(lv);
            if(py>=by-6&&py<=geo.low2+4){
              const d=Math.abs(px-bx);
              if(d<bestDist){bestDist=d;bestSlot=line.object.slot;}
            }
          }
        });
      }
      return bestSlot;
    }

    function bindPlot(box,isLoss){
      if(!box)return;
      const listen=(name,fn)=>box.addEventListener(name,fn,{signal:events.signal});
      listen('pointermove',e=>{
        if(!geo||!visible.length)return;
        const rect=box.getBoundingClientRect();
        const px=e.clientX-rect.left, py=e.clientY-rect.top;
        const topB=isLoss?geo.top2:geo.top, lowB=isLoss?geo.low2:geo.low;
        if(!drag&&(px<geo.L||px>geo.W-geo.R||py<topB-10||py>lowB+8)){clearHover();return;}
        const at=geo.timeFromX(px);
        hoverAt=at;
        if(!railFocusSlot){
          const next=findNearestSlot(px,py,isLoss);
          if(next!==plotFocusSlot){
            plotFocusSlot=next;
            applyFocusVisuals();
          }
        }
        renderHover(at);
        if(drag){
          const a=geo.x(Math.min(drag.at,at)), b=geo.x(Math.max(drag.at,at));
          for(const brush of [geo.mainBrush,geo.lossBrush]){
            if(!brush)continue;
            brush.setAttribute('x',a.toFixed(1));
            brush.setAttribute('width',Math.max(1,b-a).toFixed(1));
            brush.setAttribute('visibility','visible');
          }
        }
      });
      listen('pointerdown',e=>{
        if(!geo||e.button!==0)return;
        const rect=box.getBoundingClientRect();
        const px=e.clientX-rect.left, py=e.clientY-rect.top;
        const topB=isLoss?geo.top2:geo.top, lowB=isLoss?geo.low2:geo.low;
        if(px<geo.L||px>geo.W-geo.R||py<topB||py>lowB)return;
        drag={at:geo.timeFromX(px),startX:px};
        box.setPointerCapture(e.pointerId);
      });
      listen('pointerup',e=>{
        if(!drag||!geo)return;
        const rect=box.getBoundingClientRect();
        const px=e.clientX-rect.left, a=drag.at, b=geo.timeFromX(px), moved=Math.abs(px-drag.startX);
        drag=null;
        geo.mainBrush?.setAttribute('visibility','hidden');
        geo.lossBrush?.setAttribute('visibility','hidden');
        if(moved>=8&&Math.abs(b-a)>0)onZoom([Math.min(a,b),Math.max(a,b)]);
      });
      listen('pointercancel',()=>{
        drag=null;
        geo?.mainBrush?.setAttribute('visibility','hidden');
        geo?.lossBrush?.setAttribute('visibility','hidden');
        clearHover();
      });
      listen('pointerleave',()=>{if(!drag)clearHover();});
      listen('blur',clearHover);
      listen('keydown',e=>{
        if(!geo||!visible.length)return;
        if(e.key==='Escape'){clearHover();return;}
        if(e.key!=='ArrowLeft'&&e.key!=='ArrowRight')return;
        e.preventDefault();
        const pts=visible[0]?.points||[];
        const step=pts[0]&&pts[0].end>pts[0].start?pts[0].end-pts[0].start:span/20;
        hoverAt=clamp((hoverAt??start)+step*(e.key==='ArrowLeft'?-1:1),start,end);
        renderHover(hoverAt);
      });
    }

    if(rail){
      rail.addEventListener('pointerover',e=>{
        const item=e.target.closest('[data-net-legend]');
        if(!item)return;
        const slot=item.dataset.netLegend;
        if(item.getAttribute('aria-pressed')==='false'){
          if(railFocusSlot!==null){railFocusSlot=null;applyFocusVisuals();}
          return;
        }
        if(railFocusSlot!==slot){
          railFocusSlot=slot;
          applyFocusVisuals();
        }
      },{signal:events.signal});
      rail.addEventListener('pointerleave',()=>{
        if(railFocusSlot!==null){
          railFocusSlot=null;
          applyFocusVisuals();
        }
      },{signal:events.signal});
    }

    bindPlot(mainBox,false);
    bindPlot(lossBox,true);
    draw();
    const observer=new ResizeObserver(draw);
    if(mainBox)observer.observe(mainBox);
    return ()=>{observer.disconnect();events.abort();};
  }

  root.NetworkStatusCharts={
    attach,beijing,resolutionLabel,spark,niceAxis,
    color:seriesColor,
    get colors(){return seriesTokens.map((_,i)=>seriesColor(i));}
  };
})(globalThis);
