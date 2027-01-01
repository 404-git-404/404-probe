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
  const trafficUnits=['B','KB','MB','GB','TB','PB','EB'];
  const volumePeriods={300000:'每 5 分钟',3600000:'每小时',86400000:'每天'};
  const bytes=new Intl.NumberFormat('zh-CN');
  function volumeHint(bucket){
    const local=at=>new Date(at+BEIJING).toISOString();
    const from=local(bucket.start), to=local(bucket.end);
    const fullDay=bucket.end-bucket.start===DAY&&(bucket.start+BEIJING)%DAY===0;
    const clock=(iso,at)=>iso.slice(11,at%60000===0?16:at%1000===0?19:23);
    const fromTime=from.slice(5,10)+' '+clock(from,bucket.start);
    const toTime=(from.slice(0,10)===to.slice(0,10)?'':to.slice(5,10)+' ')+clock(to,bucket.end);
    const time=fullDay?from.slice(0,10):fromTime+' – '+toTime;
    const values=bucket.rx_bytes==null?'无数据':'<span class="net-traffic-down">↓ '+bytes.format(bucket.rx_bytes)+
      ' B</span> <span class="net-traffic-up">↑ '+bytes.format(bucket.tx_bytes)+' B</span>';
    const gap=bucket.includes_gap?'含断开期间的流量':'';
    return {time,values,gap};
  }
  function trafficScale(value){
    let factor=1, index=0;
    while(value/factor>=1000&&index<trafficUnits.length-1){factor*=1000;index++;}
    return {factor,unit:trafficUnits[index]};
  }
  function trafficNumber(value){
    return String(Number(value.toFixed(2)));
  }
  function formatTraffic(value,rate=false){
    if(value==null)return '—';
    const {factor,unit}=trafficScale(value);
    return trafficNumber(value/factor)+' '+unit+(rate?'/s':'');
  }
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

  function attach(boxes,{start,end,lines,metric,lossKey,smooth,threshold,onZoom,tooltip,rail,tooltipEl,trafficBox,trafficTip,trafficReading,trafficLimit,volumeMode,volumeLimit,tablet=false,pinnedFocus=null,initialCursor=null,onCursor}){
    const uid=++uidSeq;
    const mainBox=boxes[0], lossBox=boxes[1];
    const span=Math.max(1,end-start);
    const visible=lines.filter(line=>!line.hidden);
    const sizeBox=mainBox||trafficBox;
    const scopeEl=sizeBox.closest('#network-placeholder')||globalThis.document?.documentElement;
    let drag=null, scrub=null, touchActive=tablet&&initialCursor!=null, hoverAt=initialCursor, hoverPlot=null, railFocusSlot=pinnedFocus, plotFocusSlot=null, geo=null;
    let traffic=null;
    const events=new AbortController();
    const isPhone=()=>Boolean(root.matchMedia?.('(max-width:44rem)')?.matches);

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
      const W=Math.max(220,sizeBox.clientWidth);
      const L=50,R=10,H=tablet?Math.max(96,mainBox?.clientHeight||0):326,top=tablet?15:28,low=H-(tablet?9:26),inner=Math.max(1,W-L-R);
      const H2=tablet?Math.max(68,lossBox?.clientHeight||0):138,top2=10,low2=H2-(tablet?9:24);
      const isLatency=metric!=='jitter_ms';
      const x=at=>L+((clamp(at,start,end)-start)/span)*inner;
      const timeFromX=px=>Math.round(start+clamp((px-L)/inner,0,1)*span);
      const tickCount=W<480?4:6;
      const tickTimes=Array.from({length:tickCount+1},(_,k)=>start+(span*k)/tickCount);
      const evBands=[];
      for(let day=Math.floor((start+BEIJING)/DAY);day<=Math.floor((end+BEIJING)/DAY);day++){
        const evA=day*DAY-BEIJING+20*HOUR, evB=evA+3*HOUR;
        if(evB>start&&evA<end)evBands.push([x(evA),x(evB)]);
      }
      const cEvTop=colorToken('--net-ev-fill-top',scopeEl)||'rgba(255,255,255,0.048)';
      const cEvBot=colorToken('--net-ev-fill-bot',scopeEl)||'rgba(255,255,255,0.018)';
      const cEvStroke=colorToken('--net-ev-stroke',scopeEl)||'rgba(245,182,74,0.65)';
      const cHatch=colorToken('--net-hatch',scopeEl)||'rgba(148,163,184,0.17)';
      geo={W,L,R,inner,x,timeFromX,tickTimes,evBands,cEvTop,cEvBot,cHatch};
      if(!mainBox||!lossBox){drawTraffic();return;}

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

      for(const [ex1,ex2] of evBands){
        svg+='<rect class="net-evening" x="'+ex1.toFixed(1)+'" y="'+top+'" width="'+Math.max(1,ex2-ex1).toFixed(1)+'" height="'+(low-top)+'" fill="url(#net-ev-main-'+uid+')"/>';
        svg+='<line x1="'+ex1.toFixed(1)+'" x2="'+ex2.toFixed(1)+'" y1="'+top+'" y2="'+top+'" stroke="'+esc(cEvStroke)+'" stroke-width="1.5"/>';
        if(ex2-ex1>44){
          svg+='<text class="net-ev-label" x="'+((ex1+ex2)/2).toFixed(1)+'" y="'+(top+14)+'" text-anchor="middle">晚高峰</text>';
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

      for(let k=0;k<=tickCount;k++){
        const at=tickTimes[k];
        const px=x(at);
        if(k>0&&k<tickCount){
          svg+='<line class="net-grid-v" x1="'+px.toFixed(1)+'" x2="'+px.toFixed(1)+'" y1="'+top+'" y2="'+low+'"/>';
        }
        const anchor=k===0?'start':k===tickCount?'end':'middle';
        if(!tablet)svg+='<text x="'+px.toFixed(1)+'" y="'+(H-5)+'" text-anchor="'+anchor+'">'+beijing(at,span)+'</text>';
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
        if(!tablet)svg2+='<text x="'+px.toFixed(1)+'" y="'+(H2-4)+'" text-anchor="'+anchor+'">'+beijing(at,span)+'</text>';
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

      Object.assign(geo,{
        top,low,top2,low2,y,y2,renderedVals,markers,available,barW,
        mainSvg:mainBox.querySelector('svg'),
        lossSvg:lossBox.querySelector('svg'),
        mainCross:mainBox.querySelector('.net-cross'),
        lossCross:lossBox.querySelector('.net-cross'),
        mainBrush:mainBox.querySelector('.net-brush'),
        lossBrush:lossBox.querySelector('.net-brush'),
      });
      drawTraffic();
      applyFocusVisuals();
    }

    function drawTraffic(){
      if(!trafficBox||!traffic)return;
      const {W,L,R,inner,x,evBands,tickTimes,cEvTop,cEvBot,cHatch}=geo;
      const H=tablet?Math.max(88,trafficBox.clientHeight):200,top=10,low=H-24;
      const volume=volumeMode?.(traffic);
      const resolution=volume?traffic.volume_resolution_ms:traffic.resolution_ms;
      const samples=volume?traffic.volume_buckets.map((bucket,index)=>({
        start:bucket.start,end:bucket.end,index,values:bucket.rx_bytes==null?null:[bucket.rx_bytes,bucket.tx_bytes]
      })):traffic.points.map((values,i)=>{
        const at=traffic.first+i*resolution;
        return {start:at,end:at+resolution,values};
      });
      const points=samples.filter(p=>p.start<end&&p.end>start);
      const values=[points.map(p=>p.values?.[0]??null),points.map(p=>p.values?.[1]??null)];
      const maximum=Math.max(0,...values[0],...values[1]);
      const limit=volume?volumeLimit?.(traffic):trafficLimit?.();
      const {factor,unit}=!volume&&limit?{factor:1e6,unit:'MB'}:trafficScale(limit??maximum);
      const scaledMax=maximum/factor||1;
      const targetStep=scaledMax/(volume?5:4);
      const magnitude=10**Math.floor(Math.log10(targetStep));
      const step=limit?limit/factor/5:[1,2,2.5,5,10].find(n=>n*magnitude>=targetStep)*magnitude;
      const ticks=volume||limit?5:Math.ceil(scaledMax/step);
      const yTop=ticks*step;
      const y=value=>low-(low-top)*value/(factor*yTop);
      // Above a fixed top the line runs along it and the stretch is marked.
      const drawn=limit?values.map(series=>series.map(v=>v==null?null:Math.min(v,limit))):values;
      const over=[];
      if(limit&&!volume)points.forEach((point,i)=>{
        if(!(values[0][i]>limit||values[1][i]>limit))return;
        const until=point.end,last=over[over.length-1];
        if(last&&last[1]===point.start)last[1]=until;else over.push([point.start,until]);
      });
      const panel=trafficBox.closest('.net-traffic-panel');
      panel.querySelector('.net-traffic-unit').textContent=' · '+unit+(volume?' · '+volumePeriods[resolution]:'/s');
      let capped=false;
      let svg='<defs>'+
        '<linearGradient id="net-ev-traffic-'+uid+'" x1="0" y1="0" x2="0" y2="1">'+
        '<stop offset="0%" stop-color="'+esc(cEvTop)+'"/><stop offset="100%" stop-color="'+esc(cEvBot)+'"/></linearGradient>'+
        '<pattern id="net-gap-traffic-'+uid+'" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">'+
        '<line x1="0" y1="0" x2="0" y2="7" stroke="'+esc(cHatch)+'" stroke-width="2"/></pattern>'+
        '<clipPath id="net-clip-traffic-'+uid+'"><rect x="'+L+'" y="'+(top-2)+'" width="'+inner+'" height="'+(low-top+4)+'"/></clipPath></defs>';
      if(!volume||resolution<DAY)for(const [a,b] of evBands){
        svg+='<rect class="net-evening" x="'+a.toFixed(1)+'" y="'+top+'" width="'+Math.max(1,b-a).toFixed(1)+'" height="'+(low-top)+'" fill="url(#net-ev-traffic-'+uid+')"/>';
      }
      let gapStart=null;
      for(const point of points.concat({start:end,values:[]})){
        if(!point.values){gapStart=gapStart??point.start;continue;}
        if(gapStart==null)continue;
        const a=x(gapStart), b=x(point.start);
        if(b>a)svg+='<rect class="net-gap" x="'+a.toFixed(1)+'" y="'+top+'" width="'+Math.max(2,b-a).toFixed(1)+'" height="'+(low-top)+'" fill="url(#net-gap-traffic-'+uid+')"/>';
        gapStart=null;
      }
      tickTimes.forEach((at,i)=>{
        const px=x(at).toFixed(1), last=i===tickTimes.length-1;
        if(i>0&&!last)svg+='<line class="net-grid-v" x1="'+px+'" x2="'+px+'" y1="'+top+'" y2="'+low+'"/>';
        const anchor=i===0?'start':last?'end':'middle';
        svg+='<text x="'+px+'" y="'+(H-4)+'" text-anchor="'+anchor+'">'+beijing(at,span)+'</text>';
      });
      for(let i=0;i<=ticks;i++){
        const v=i*step;
        const py=y(v*factor);
        svg+='<line class="'+(v===0?'net-grid-base':'net-grid')+'" x1="'+L+'" x2="'+(W-R)+'" y1="'+py.toFixed(1)+'" y2="'+py.toFixed(1)+'"/>';
        svg+='<text class="net-y-tick" x="'+(L-8)+'" y="'+(py+4).toFixed(1)+'" text-anchor="end">'+trafficNumber(v)+'</text>';
      }
      svg+='<g clip-path="url(#net-clip-traffic-'+uid+')">';
      if(volume){
        points.forEach((point,i)=>{
          const from=x(point.start),to=x(point.end);
          const width=Math.max(4,(to-from)*.86);
          const left=clamp((from+to-width)/2,L,W-R-width);
          svg+='<g class="net-volume-pair" data-bucket="'+point.index+'">'+
            '<rect class="net-volume-highlight" x="'+left+'" y="'+top+'" width="'+width+'" height="'+(low-top)+'"/>';
          if(point.values){
            for(let series=0;series<2;series++){
              const a=left+series*width/2,b=a+width/2;
              const py=Math.min(low-1,y(drawn[series][i]));
              svg+='<rect class="net-volume-bar '+(series?'net-traffic-up':'net-traffic-down')+
                '" x="'+a+'" y="'+py+'" width="'+(width/2-.35)+'" height="'+(low-py)+'"/>';
              if(limit&&values[series][i]>limit){
                capped=true;
                svg+='<line class="net-over" x1="'+a+'" x2="'+(b-.35)+'" y1="'+top+'" y2="'+top+'"/>';
              }
            }
          }
          svg+='</g>';
        });
      }else{
        const down=buildPath(points,drawn[0],x,y),up=buildPath(points,drawn[1],x,y);
        const area=down.segments.map(seg=>seg.d+' L'+seg.x1.toFixed(1)+' '+low+' L'+seg.x0.toFixed(1)+' '+low+' Z').join(' ');
        svg+='<path class="net-traffic-fill" d="'+area+'"/>'+
          '<path class="net-traffic-line net-traffic-down" d="'+down.linePath+'"/>'+
          '<path class="net-traffic-line net-traffic-up" d="'+up.linePath+'"/>';
      }
      panel.querySelector('.net-traffic-over').hidden=!capped&&!over.length;
      svg+='</g>'+over.map(([from,to])=>{const a=x(from),b=Math.min(W-R,Math.max(x(to),a+2));
        return '<line class="net-over" x1="'+a.toFixed(1)+'" x2="'+b.toFixed(1)+'" y1="'+top+'" y2="'+top+'"/>';}).join('')+
        '<line class="net-cross" y1="'+top+'" y2="'+low+'" visibility="hidden"/>'+
        '<rect class="net-brush" y="'+top+'" height="'+(low-top)+'" visibility="hidden"/>';
      trafficBox.innerHTML='<svg width="'+W+'" height="'+H+'" viewBox="0 0 '+W+' '+H+'" aria-hidden="true">'+svg+'</svg>';
      Object.assign(geo,{
        trafficTop:top,trafficLow:low,
        volumeHighlight:null,
        trafficCross:trafficBox.querySelector('.net-cross'),
        trafficBrush:trafficBox.querySelector('.net-brush')
      });
      if(hoverAt!=null)renderHover(hoverAt);
      if(drag&&hoverAt!=null)renderBrush(hoverAt);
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
      if(!geo||(!visible.length&&!traffic))return;
      const refPts=visible[0]?.points||[];
      const refIdx=findPointIndex(refPts,at);
      const trafficIndex=traffic?clamp(Math.floor((at-traffic.first)/traffic.resolution_ms),0,traffic.points.length-1):-1;
      const snapAt=refIdx>=0?refPts[refIdx].start:traffic?traffic.first+trafficIndex*traffic.resolution_ms:at;
      const volume=traffic&&volumeMode?.(traffic);
      const volumeIndex=volume?findPointIndex(traffic.volume_buckets,at):-1;
      const bucket=volume?traffic.volume_buckets[volumeIndex]:null;
      const px=geo.x(volume?at:snapAt);
      geo.volumeHighlight?.classList.remove('is-highlighted');
      geo.volumeHighlight=bucket?trafficBox.querySelector('[data-bucket="'+volumeIndex+'"]'):null;
      geo.volumeHighlight?.classList.add('is-highlighted');
      const focused=activeFocusSlot();

      for(const cross of [geo.mainCross,geo.lossCross,geo.trafficCross]){
        if(!cross)continue;
        cross.setAttribute('x1',px.toFixed(1));
        cross.setAttribute('x2',px.toFixed(1));
        cross.setAttribute('visibility','visible');
      }

      for(const dot of geo.mainSvg?.querySelectorAll('.net-hover-dot')||[]){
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

      if(tablet){
        if(trafficReading){
          trafficReading.hidden=!bucket;
          if(bucket){
            const {time,values,gap}=volumeHint(bucket);
            trafficReading.innerHTML=time+' '+values+(gap?' · '+gap:'');
          }
        }
        onCursor?.(snapAt);
        return;
      }
      if(trafficTip){
        trafficTip.hidden=hoverPlot!=='traffic'||!traffic;
        if(!trafficTip.hidden&&bucket){
          const {time,values,gap}=volumeHint(bucket);
          trafficTip.innerHTML='<div class="net-tip-time">'+time+'</div><div class="net-traffic-tip-rates">'+values+'</div>'+
            (gap?'<div class="net-tip-sub">'+gap+'</div>':'');
          positionTooltip(trafficTip,px,geo.W);
        }else if(!trafficTip.hidden){
          const point=traffic.points[Math.floor((snapAt-traffic.first)/traffic.resolution_ms)];
          const time=beijing(snapAt,2*DAY);
          trafficTip.innerHTML='<div class="net-tip-time">'+time+'</div>'+
            (point?'<div class="net-traffic-tip-rates"><span class="net-traffic-down">↓ '+formatTraffic(point[0],true)+
            '</span><span class="net-traffic-up">↑ '+formatTraffic(point[1],true)+'</span></div>'+
            (traffic.resolution_ms>60000?'<div class="net-tip-sub">最高一分钟 ↓ '+formatTraffic(point[2],true)+
            ' ↑ '+formatTraffic(point[3],true)+'</div>':''):'<div>无数据</div>');
          positionTooltip(trafficTip,px,geo.W);
        }
      }
      if(!tooltipEl)return;
      if(hoverPlot==='traffic'){tooltipEl.hidden=true;return;}
      const marks=[];
      if(isEveningAt(snapAt))marks.push({kind:'ev',label:'晚高峰'});
      if(refIdx>=0&&!geo.available.has(snapAt))marks.push({kind:'gap',label:'无数据'});
      for(const [timestamp,mark] of geo.markers){
        if(Math.abs(geo.x(timestamp)-px)<=6)marks.push({kind:'chg',label:mark.label});
      }
      tooltipEl.innerHTML=tooltip(visible,snapAt,marks,focused);
      positionTooltip(tooltipEl,px,geo.W);
    }

    function positionTooltip(el,px,width){
      el.hidden=false;
      const tw=el.offsetWidth||240;
      let left=px+16+tw>width-8?Math.max(8,px-tw-14):px+16;
      if(width<480)left=Math.max(4,Math.min(left,width-tw-4));
      el.style.left=left+'px';
      el.style.top='10px';
    }

    function clearHover(){
      hoverAt=null;
      hoverPlot=null;
      onCursor?.(null);
      if(plotFocusSlot!==null){
        plotFocusSlot=null;
        applyFocusVisuals();
      }
      geo?.mainCross?.setAttribute('visibility','hidden');
      geo?.lossCross?.setAttribute('visibility','hidden');
      geo?.trafficCross?.setAttribute('visibility','hidden');
      geo?.mainSvg?.querySelectorAll('.net-hover-dot').forEach(d=>d.setAttribute('visibility','hidden'));
      if(tooltipEl)tooltipEl.hidden=true;
      if(trafficTip)trafficTip.hidden=true;
      if(trafficReading)trafficReading.hidden=true;
      geo?.volumeHighlight?.classList.remove('is-highlighted');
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

    function renderBrush(at){
      const brushes=[geo?.mainBrush,geo?.lossBrush,geo?.trafficBrush];
      if(!drag){
        for(const brush of brushes)brush?.setAttribute('visibility','hidden');
        return;
      }
      const a=geo.x(Math.min(drag.at,at)), b=geo.x(Math.max(drag.at,at));
      for(const brush of brushes){
        if(!brush)continue;
        brush.setAttribute('x',a.toFixed(1));
        brush.setAttribute('width',Math.max(1,b-a).toFixed(1));
        brush.setAttribute('visibility','visible');
      }
    }

    function bindPlot(box,kind){
      if(!box)return;
      const isTraffic=kind==='traffic', isLoss=kind==='loss';
      const topBound=()=>isTraffic?geo.trafficTop:isLoss?geo.top2:geo.top;
      const lowBound=()=>isTraffic?geo.trafficLow:isLoss?geo.low2:geo.low;
      const interactive=()=>geo&&(isTraffic?traffic:visible.length);
      const listen=(name,fn,opts)=>box.addEventListener(name,fn,{signal:events.signal,...opts});
      listen('pointermove',e=>{
        if(!interactive())return;
        if(scrub&&scrub.pointer===e.pointerId){
          const rect=box.getBoundingClientRect();
          const px=e.clientX-rect.left;
          const dx=Math.abs(e.clientX-scrub.startX), dy=Math.abs(e.clientY-scrub.startY);
          if(!scrub.active){
            if(dy>dx&&dy>6){scrub=null;clearHover();return;}
            if(dx>=4)scrub.active=true;
          }
          const at=geo.timeFromX(clamp(px,geo.L,geo.W-geo.R));
          hoverAt=at;hoverPlot=kind;
          renderHover(at);
          return;
        }
        if(e.pointerType==='touch'||(drag&&e.pointerId!==drag.pointer))return;
        const rect=box.getBoundingClientRect();
        const px=e.clientX-rect.left, py=e.clientY-rect.top;
        const topB=topBound(), lowB=lowBound();
        if(!drag&&(px<geo.L||px>geo.W-geo.R||py<topB-10||py>lowB+8)){clearHover();return;}
        const at=geo.timeFromX(px);
        hoverAt=at;hoverPlot=kind;
        if(!railFocusSlot){
          const next=isTraffic?null:findNearestSlot(px,py,isLoss);
          if(next!==plotFocusSlot){
            plotFocusSlot=next;
            applyFocusVisuals();
          }
        }
        renderHover(at);
        if(drag)renderBrush(at);
      });
      listen('pointerdown',e=>{
        if(!interactive()||drag||e.button!==0)return;
        const rect=box.getBoundingClientRect();
        const px=e.clientX-rect.left, py=e.clientY-rect.top;
        const topB=topBound(), lowB=lowBound();
        if(px<geo.L||px>geo.W-geo.R||py<topB||py>lowB)return;
        if(e.pointerType==='touch'||isPhone()||tablet){
          touchActive=true;
          scrub={pointer:e.pointerId,startX:e.clientX,startY:e.clientY,active:false};
          const at=geo.timeFromX(px);
          hoverAt=at;hoverPlot=kind;
          renderHover(at);
          return;
        }
        touchActive=false;
        drag={at:geo.timeFromX(px),startX:px,pointer:e.pointerId};
        box.setPointerCapture(e.pointerId);
      });
      listen('touchmove',e=>{
        if(scrub?.active&&e.cancelable)e.preventDefault();
      },{passive:false});
      listen('pointerup',e=>{
        if(scrub?.pointer===e.pointerId){
          scrub=null;
          return;
        }
        if(drag?.pointer!==e.pointerId||!geo)return;
        const rect=box.getBoundingClientRect();
        const px=e.clientX-rect.left, a=drag.at, b=geo.timeFromX(px), moved=Math.abs(px-drag.startX);
        drag=null;
        renderBrush();
        if(moved>=8&&Math.abs(b-a)>0)onZoom([Math.min(a,b),Math.max(a,b)]);
      });
      listen('pointercancel',e=>{
        if(scrub?.pointer===e.pointerId){
          scrub=null;
          clearHover();
          return;
        }
        if(drag?.pointer!==e.pointerId)return;
        drag=null;
        renderBrush();
        clearHover();
      });
      listen('pointerleave',e=>{
        if(e.pointerType==='touch'||isPhone()||tablet)return;
        if(!drag&&hoverPlot===kind)clearHover();
      });
      listen('blur',()=>{if(hoverPlot===kind&&!touchActive)clearHover();});
      listen('keydown',e=>{
        if(!interactive())return;
        if(e.key==='Escape'){clearHover();return;}
        if(e.key!=='ArrowLeft'&&e.key!=='ArrowRight')return;
        e.preventDefault();
        const pts=visible[0]?.points||[];
        const volume=kind==='traffic'&&traffic&&volumeMode?.(traffic);
        const step=volume?traffic.volume_resolution_ms:pts[0]&&pts[0].end>pts[0].start?pts[0].end-pts[0].start:traffic?.resolution_ms||span/20;
        hoverPlot=kind;
        hoverAt=clamp((hoverAt??start)+step*(e.key==='ArrowLeft'?-1:1),start,end);
        renderHover(hoverAt);
      });
    }

    const doc=sizeBox.ownerDocument;
    doc?.addEventListener('pointerdown',e=>{
      if(!touchActive||hoverAt==null)return;
      if(e.target?.closest?.('.net-chart'))return;
      touchActive=false;
      clearHover();
    },{capture:true,passive:true,signal:events.signal});
    root.addEventListener?.('scroll',()=>{
      if(touchActive&&hoverAt!=null&&!scrub?.active){
        touchActive=false;
        clearHover();
      }
    },{capture:true,passive:true,signal:events.signal});

    if(rail&&!tablet){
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

    bindPlot(mainBox,'main');
    bindPlot(lossBox,'loss');
    bindPlot(trafficBox,'traffic');
    draw();
    const observer=new ResizeObserver(draw);
    observer.observe(sizeBox);
    if(tablet&&lossBox)observer.observe(lossBox);
    if(tablet&&trafficBox&&trafficBox!==sizeBox)observer.observe(trafficBox);
    return {
      setTraffic(data){
        traffic=data;
        if(!traffic){
          if(trafficBox)trafficBox.innerHTML='';
          if(geo){geo.trafficCross=null;geo.trafficBrush=null;}
          if(hoverPlot==='traffic')clearHover();
          else if(trafficTip)trafficTip.hidden=true;
          if(trafficReading)trafficReading.hidden=true;
          return;
        }
        if(mainBox)drawTraffic();
        else draw();
      },
      dispose(){observer.disconnect();events.abort();}
    };
  }

  root.NetworkStatusCharts={
    attach,beijing,resolutionLabel,spark,niceAxis,formatTraffic,
    color:seriesColor,
    get colors(){return seriesTokens.map((_,i)=>seriesColor(i));}
  };
})(globalThis);
