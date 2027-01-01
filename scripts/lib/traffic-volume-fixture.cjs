'use strict';

const MINUTE=60000, HOUR=60*MINUTE, DAY=24*HOUR, BEIJING=8*HOUR;

function volumeFixture(start,end,device=0){
  const span=end-start;
  const resolution=span<=2*HOUR?5*MINUTE:span<=48*HOUR?HOUR:DAY;
  const first=Math.floor((start+BEIJING)/resolution)*resolution-BEIJING;
  const buckets=Array.from({length:Math.ceil((end-first)/resolution)},(_,i)=>{
    const at=first+i*resolution, until=at+resolution;
    const step=(resolution===HOUR?1e9:resolution===DAY?10e9:1e8);
    const weight=(Math.min(until,end)-Math.max(at,start))/resolution;
    const missing=i===2||i===3;
    const variation=i%8+1;
    return {start:Math.max(at,start),end:Math.min(until,end),
      rx_bytes:missing?null:Math.round(step*weight*(variation+.25+device*.2)),
      tx_bytes:missing?null:Math.round(step*weight*(1.3+variation*.31)),includes_gap:i===4};
  });
  return {volume_resolution_ms:resolution,volume_buckets:buckets,
    rx_total:buckets.reduce((sum,bucket)=>sum+(bucket.rx_bytes??0),0),
    tx_total:buckets.reduce((sum,bucket)=>sum+(bucket.tx_bytes??0),0)};
}

module.exports={volumeFixture};
