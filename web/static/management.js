/* P2a field writes: reuse P1's single fetch + body deadline. */
(function (root) {
  'use strict';
  function validName(value) {
    const name = value.trim();
    const bytes = new TextEncoder().encode(name).length;
    return Boolean(name) && bytes <= 100 && !/[\r\n\0]/.test(name);
  }
  function write(path, {method = 'POST', payload, csrf, signal, fetcher = root.fetch,
    timeoutMs = 10000, unauthorized = () => {}}) {
    return root.AgentState.fetchJSON(path, {signal, timeoutMs, unauthorized,
      fetcher: async (url, options) => {
        const response = await fetcher(url, {...options, method,
          headers: {'Content-Type': 'application/json', 'X-CSRF-Token': csrf},
          body: JSON.stringify(payload)});
        if (response.status === 401) return response;
        if (!response.ok) {
          let body;
          try { body = await response.json(); } catch (_) { /* status is authoritative */ }
          throw Object.assign(new Error(body?.error?.message || response.statusText || '请求失败'),
            {status: response.status, code: body?.error?.code || body?.code || '', serverMessage: body?.error?.message || ''});
        }
        return response.status === 204 ? {ok: true, status: 200, json: async () => null} : response;
      }});
  }
  // Same ISO subset as internal/protocol/country.go; no pseudo-region flags.
  const codes = 'AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BV BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GS GT GU GW GY HK HM HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM PA PE PF PG PH PK PL PM PN PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SJ SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TF TG TH TJ TK TL TM TN TO TR TT TV TW TZ UA UG UM US UY UZ VA VC VE VG VI VN VU WF WS YE YT ZA ZM ZW'.split(' ');
  function countries(intl = root.Intl) {
    let zh, en;
    try { zh = new intl.DisplayNames(['zh'], {type: 'region'}); en = new intl.DisplayNames(['en'], {type: 'region'}); } catch (_) { /* codes remain usable */ }
    return codes.map(code => ({code, zh: zh?.of(code) || code, en: en?.of(code) || code}));
  }
  function matches(query, current = '', catalog = countries()) {
    const needle = query.trim().toLocaleLowerCase();
    const result = catalog.filter(item => [item.code, item.zh, item.en].some(value => value.toLocaleLowerCase().includes(needle)));
    if (/^[A-Z]{2}$/.test(current) && !result.some(item => item.code === current)) {
      result.unshift(catalog.find(item => item.code === current) || {code: current, zh: current, en: current});
    }
    return result;
  }
  function countryPicker({search, select, clear, preview, status, onchange}) {
    const catalog = countries();
    let selected = '';
    function render() {
      select.replaceChildren();
      const automatic = root.document.createElement('option');
      automatic.value = ''; automatic.textContent = '使用 Agent 识别值'; select.append(automatic);
      const found = matches(search.value, selected, catalog);
      for (const item of found) {
        const option = root.document.createElement('option'); option.value = item.code;
        option.textContent = `${item.zh} · ${item.en} (${item.code})`; select.append(option);
      }
      select.value = selected;
      preview.replaceChildren();
      if (selected) {
        const flag = root.document.createElement('img'); flag.src = `/vendor/flag-icons/4x3/${selected.toLowerCase()}.svg`;
        flag.alt = selected; flag.width = 24; flag.height = 18;
        flag.addEventListener('error', () => { flag.hidden = true; }); preview.append(flag);
      }
      const needle = search.value.trim().toLocaleLowerCase();
      const count = catalog.filter(item => [item.code, item.zh, item.en].some(value => value.toLocaleLowerCase().includes(needle))).length;
      status.textContent = `${count ? `${count} 个匹配地区` : '无匹配地区；当前选择仍保留'}。${selected ? `手动覆盖 ${selected}` : '使用 Agent 识别值'}；保存套餐后生效。`;
    }
    search.addEventListener('input', render);
    select.addEventListener('change', () => { selected = select.value; render(); onchange(); });
    clear.addEventListener('click', () => { selected = ''; search.value = ''; render(); onchange(); });
    return {set(code) { selected = /^[A-Z]{2}$/.test(code || '') ? code : ''; search.value = ''; render(); }};
  }
  function planPayload(plan={},patch={}) {
    const base=plan&&typeof plan==='object'&&!Array.isArray(plan)?plan:{};
    const extra=patch&&typeof patch==='object'&&!Array.isArray(patch)?patch:{};
    const keys=['traffic_mode','quota_value','quota_unit','cycle_kind','cycle_count','cycle_anchor','timezone','bandwidth_value','bandwidth_unit','currency','purchase_price','purchase_price_period','renewal_price','renewal_price_period','purchase_date','renewal_date','renewal_url','expiry_date','country_code_override'];
    return {...Object.fromEntries(keys.map(k=>[k,base[k]??(k==='cycle_count'?0:'')])),...extra};
  }
  function parseRenewalURL(value) {
    const text=typeof value==='string'?value.trim():'';
    if(!text)return {url:null,error:''};
    if(!/^https?:\/\//i.test(text))return {url:null,error:'只支持 http:// 或 https:// 开头的网址'};
    if(/^https?:\/\/[^/?#]*@/i.test(text))return {url:null,error:'网址里不能带账号和密码'};
    const invalid='请输入有效的网址';
    if(new TextEncoder().encode(text).length>2048||/[\s\p{Cc}]/u.test(text))return {url:null,error:invalid};
    try {
      const url=new URL(text);
      if(!['http:','https:'].includes(url.protocol)||!url.hostname)return {url:null,error:invalid};
      if(url.username||url.password)return {url:null,error:'网址里不能带账号和密码'};
      return {url,error:''};
    } catch { return {url:null,error:invalid}; }
  }
  function validPlanDate(value){const m=/^(\d{4})-(\d{2})-(\d{2})$/.exec(value);if(!m||+m[1]<1)return false;const d=new Date(0);d.setUTCFullYear(+m[1],+m[2]-1,+m[3]);return d.getUTCFullYear()===+m[1]&&d.getUTCMonth()===+m[2]-1&&d.getUTCDate()===+m[3];}
  function planDate(now=Date.now(),timezone='UTC'){
    try{
      const parts=new Intl.DateTimeFormat('en-US',{timeZone:timezone,year:'numeric',month:'2-digit',day:'2-digit'}).formatToParts(new Date(now)),value=k=>parts.find(p=>p.type===k).value;
      return `${value('year').padStart(4,'0')}-${value('month')}-${value('day')}`;
    }catch{return '';}
  }
  // The selected reset day must begin an active month, using the plan timezone.
  function monthlyQuotaAnchor(day,now=Date.now(),timezone='UTC'){
    day=Number(day);if(!Number.isInteger(day)||day<1||day>31)return '';
    const today=planDate(now,timezone);if(!today)return '';
    let [year,month,dateDay]=today.split('-').map(Number);if(day>dateDay&&--month===0){month=12;year--;}
    const date=new Date(0);
    // Preserve the original reset day: Server clamps each short month using
    // this anchor's day, so the anchor itself must never be clamped.
    for(;;){date.setUTCFullYear(year,month,0);if(date.getUTCDate()>=day)break;if(--month===0){month=12;year--;}}
    return `${String(year).padStart(4,'0')}-${String(month).padStart(2,'0')}-${String(day).padStart(2,'0')}`;
  }
  const renewalDay=plan=>validPlanDate(plan?.renewal_date||'')?Number(plan.renewal_date.slice(-2)):0;
  const everyMonth=(kind,count)=>kind==='monthly'&&Number(count||1)===1;
  // Where a quota that never had a reset day starts: on the renewal day when
  // the plan has one, otherwise today.
  function quotaAnchorDefault(plan={},now=Date.now(),timezone='UTC'){
    const day=(!plan.cycle_kind||everyMonth(plan.cycle_kind,plan.cycle_count))?renewalDay(plan):0;
    return day?monthlyQuotaAnchor(day,now,timezone):planDate(now,timezone);
  }
  // The renewal day to offer when the saved quota and the form both reset every
  // month and both on another day; 0 when there is nothing to offer.
  function renewalDayOffer(plan={},form={}){
    const day=renewalDay(plan),other=anchor=>Number(String(anchor||'').slice(-2))!==day;
    if(!day||!plan.cycle_anchor||!everyMonth(plan.cycle_kind,plan.cycle_count)||!everyMonth(form.kind,form.count))return 0;
    return other(plan.cycle_anchor)&&other(form.anchor)?day:0;
  }
  // Both presentations edit a disjoint subset of one full PUT contract.
  function planSectionPayload(plan={},section,fields={},options={}) {
    const base=plan&&typeof plan==='object'&&!Array.isArray(plan)?plan:{};
    const input=fields&&typeof fields==='object'&&!Array.isArray(fields)?fields:{};
    const opts=options&&typeof options==='object'&&!Array.isArray(options)?options:{};
    const copy=keys=>Object.fromEntries(keys.map(k=>[k,String(input[k]??'').trim()]));
    const information=['currency','purchase_price','purchase_price_period','renewal_price','renewal_price_period','purchase_date','renewal_date','renewal_url','expiry_date','bandwidth_value','bandwidth_unit'];
    if(section==='clear')return planPayload(base,Object.fromEntries(information.map(k=>[k,''])));
    if(section==='plan'){
      const patch=copy([...information,'timezone']);patch.currency=patch.currency.toUpperCase();for(const key of ['purchase_date','renewal_date','expiry_date'])if(patch[key]&&!validPlanDate(patch[key]))throw Error('请填写有效日期（YYYY-MM-DD）');
      for(const [amount,unit]of [['bandwidth_value','bandwidth_unit'],['purchase_price','purchase_price_period'],['renewal_price','renewal_price_period']])if(!patch[amount])patch[unit]='';
      return planPayload(base,patch);
    }
    if(section!=='quota')throw Error('未知套餐编辑范围');
    const patch=copy(['traffic_mode','quota_value','quota_unit','cycle_kind','cycle_count','cycle_anchor']);patch.cycle_count=Number(patch.cycle_count||0);patch.timezone=base.timezone||String(input.timezone||'UTC');
    if(!opts.enabled){for(const k of ['traffic_mode','quota_value','quota_unit','cycle_kind','cycle_anchor'])patch[k]='';patch.cycle_count=0;return planPayload(base,patch);}
    if(!validPlanDate(patch.cycle_anchor))throw Error('请选择有效的周期起点日期');
    if(!opts.limited){patch.quota_value='';patch.quota_unit='';}
    else if(!patch.quota_value)throw Error('请填写每期额度，或选择“不限流量”');
    const units=root.PlanUnits||(typeof require==='function'?require('./plan-units.js'):null);
    const result=units.payload(opts.quotaSession, {...patch,calibration_value:String(input.calibration_value||'').trim(),calibration_unit:String(input.calibration_unit||'GB')},true);
    const payload=planPayload(base,result);if(result.calibration_value){payload.calibration_value=result.calibration_value;payload.calibration_unit=result.calibration_unit;}
    return payload;
  }
  const matchesDeviceName=(input,name)=>typeof name==='string'&&!!name.trim()&&typeof input==='string'&&input.trim()===name.trim();
  const api = {validPlanDate,planDate,monthlyQuotaAnchor,quotaAnchorDefault,renewalDayOffer,planSectionPayload,matchesDeviceName,validName, write, countries, matches, countryPicker, planPayload, parseRenewalURL};
  if (typeof module !== 'undefined' && module.exports) module.exports = api;
  else root.Management = api;
})(globalThis);

/* Presentation and native-dialog lifecycle only; callers own every mutation. */
(function(root){
 'use strict';
 const stack=[];let saved=null;
 const visible=n=>!!(n?.isConnected&&!n.disabled&&n.getClientRects?.().length&&!n.closest?.('[hidden],.hidden'));
 function attach(dialog,{size='medium',title='',subtitle='',trigger=null,onclose=()=>{},decorate=true,requestClose=null,read=null,dirty=null,busy=()=>false,guard=true}={}){
  if(dialog._shell)return dialog._shell;
  const doc=dialog.ownerDocument||root.document;
  if(decorate)dialog.classList.add('dialog-shell','dialog-'+size);
  let origin=null,opened=false,pressed=false,baseline='',asking=false,epoch=0;
  const values=()=>read?JSON.stringify(read()):JSON.stringify([...dialog.querySelectorAll('input,select,textarea')].filter(n=>n.type!=='hidden').map(n=>[n.id||n.name,n.type==='checkbox'||n.type==='radio'?n.checked:n.value]));
  function markSaved(){baseline=values();}
  function hasDraft(){return dialog.open&&(busy()||(dirty?dirty():values()!==baseline));}
  function setGuard(options){if(options.read)read=options.read;if(options.dirty)dirty=options.dirty;if(options.busy)busy=options.busy;if(options.title)title=options.title;if(options.guard!==undefined)guard=options.guard;markSaved();}
  function end(){if(!opened||dialog.open)return;opened=false;const i=stack.indexOf(dialog);if(i>=0)stack.splice(i,1);
   if(!stack.length&&saved){doc.body.style.overflow=saved.overflow;root.scrollTo?.(saved.x,saved.y);saved=null;}
   onclose();
   const parent=stack.at(-1),fallback=parent?.querySelector('button:not(:disabled),input:not(:disabled),select:not(:disabled)')||doc.querySelector('.agent-card .detail-toggle,#add-agent');
   (visible(origin)?origin:visible(fallback)?fallback:null)?.focus({preventScroll:true});
  }
  const nativeOpen=dialog.showModal.bind(dialog),nativeClose=dialog.close.bind(dialog);
  function open(from=trigger||doc.activeElement){if(dialog.open)return;origin=from||doc.activeElement;opened=true;epoch++;markSaved();
   if(!stack.length)saved={overflow:doc.body.style.overflow,x:root.scrollX||0,y:root.scrollY||0};
   stack.push(dialog);doc.body.style.overflow='hidden';nativeOpen();
  }
  function close(){epoch++;if(dialog.open)nativeClose();end();}
  async function dismiss(){
   if(!dialog.open||asking||busy())return false;
   const owner=epoch;
   if(guard&&(dirty?dirty():values()!==baseline)){
    asking=true;
    const accepted=await confirm({title:'放弃修改？',device:title||dialog.querySelector('h2')?.textContent||dialog.getAttribute('aria-label')||'',message:'改动还没保存，关掉就没了。',cancelText:'继续编辑',confirmText:'放弃修改',danger:true,doubleConfirm:false});
    asking=false;if(!accepted||!dialog.open||epoch!==owner||busy())return false;
   }
   if(requestClose)requestClose();else close();return true;
  }
  const outside=e=>{const r=dialog.getBoundingClientRect();return e.target===dialog&&(e.clientX<r.left||e.clientX>r.right||e.clientY<r.top||e.clientY>r.bottom);};
  dialog.addEventListener('pointerdown',e=>{pressed=e.button===0&&e.isPrimary!==false&&outside(e);});
  dialog.addEventListener('pointercancel',()=>{pressed=false;});
  dialog.addEventListener('click',e=>{const shouldDismiss=pressed&&outside(e);pressed=false;if(shouldDismiss)dismiss();});
  dialog.addEventListener('keydown',e=>{if(e.key!=='Tab')return;const nodes=[...dialog.querySelectorAll('button,input,select,textarea,a[href],[tabindex]')].filter(n=>visible(n)&&n.tabIndex!==-1),first=nodes[0],last=nodes.at(-1);if(!first){e.preventDefault();dialog.focus();}else if(e.shiftKey&&doc.activeElement===first){e.preventDefault();last.focus();}else if(!e.shiftKey&&doc.activeElement===last){e.preventDefault();first.focus();}});
  dialog.addEventListener('cancel',e=>{e.preventDefault();dismiss();});dialog.addEventListener('close',end);
  // Existing controllers may continue using showModal/close; no request logic moves here.
  dialog.showModal=()=>open();dialog.close=close;
  function heading(text=title,device=subtitle){title=text;let head=dialog.querySelector(':scope > .shell-head');if(!head){head=doc.createElement('div');head.className='shell-head';const group=doc.createElement('div'),h=doc.createElement('h2'),p=doc.createElement('p');h.id=dialog.id+'-shell-title';dialog.setAttribute('aria-labelledby',h.id);group.append(h,p);head.append(group);dialog.prepend(head);}head.querySelector('h2').textContent=text;const caption=head.querySelector('p');caption.textContent=device;caption.title=device;caption.hidden=!device;caption.classList.toggle('dialog-device-name',!!device&&dialog.id!=='add-agent-dialog');}
  if(title&&decorate)heading();
  return dialog._shell={open,close,heading,requestClose:dismiss,markSaved,hasDraft,setGuard,setOrigin:n=>{origin=n;}};
 }
 function doubleConfirm(button,{onConfirm,label,confirmText='再点一次确认',timeoutMs=5000,dialog,canConfirm=null,needsSecondClick=()=>true}={}){
  if(!button)return {reset(){},setLabel(){},isArmed:()=>false,isRunning:()=>false,destroy(){}};
  const targetDialog=dialog!==undefined?dialog:button.closest?.('dialog')||null;
  let baseLabel=label!==undefined?String(label):(button.textContent||'').trim();
  let armed=false,running=false,timer=null;
  button.classList.add('double-confirm-btn');
  button.dataset.confirmArmed='false';
  button.textContent=baseLabel;
  function clearTimer(){if(timer!=null){clearTimeout(timer);timer=null;}}
  function reset(nextLabel){
   if(nextLabel!==undefined)baseLabel=String(nextLabel);
   clearTimer();
   armed=false;
   button.classList.remove('is-confirm-armed');
   button.dataset.confirmArmed='false';
   button.textContent=baseLabel;
   if(!running)button.disabled=Boolean(canConfirm&&!canConfirm());
  }
  function setLabel(nextLabel){
   baseLabel=String(nextLabel);
   if(!armed)button.textContent=baseLabel;
  }
  function arm(){
   const rect=button.getBoundingClientRect?.();
   if(rect&&rect.width>0){
    const locked=Math.ceil(rect.width),curMin=parseFloat(button.style.minWidth)||0;
    if(locked>curMin)button.style.minWidth=locked+'px';
   }
   clearTimer();
   armed=true;
   button.classList.add('is-confirm-armed');
   button.dataset.confirmArmed='true';
   button.textContent=confirmText;
   timer=setTimeout(()=>{timer=null;reset();},timeoutMs);
  }
  async function handleClick(event){
   if(event){event.preventDefault();event.stopPropagation();}
   if(running||button.disabled)return;
   if(canConfirm&&!canConfirm())return;
   if(!armed&&needsSecondClick()){arm();return;}
   clearTimer();
   armed=false;
   running=true;
   button.disabled=true;
   try{
    await onConfirm?.();
   }finally{
    running=false;
    button.classList.remove('is-confirm-armed');
    button.dataset.confirmArmed='false';
    button.textContent=baseLabel;
    const dialogOpen=!targetDialog||Boolean(targetDialog.open);
    if(button.isConnected&&dialogOpen&&(!canConfirm||canConfirm())){
     button.disabled=false;
    }
   }
  }
  function handleClose(){if(!targetDialog?.open)reset();}
  button.addEventListener('click',handleClick);
  targetDialog?.addEventListener('close',handleClose);
  function destroy(){
   clearTimer();
   button.removeEventListener('click',handleClick);
   targetDialog?.removeEventListener('close',handleClose);
  }
  return {reset,setLabel,isArmed:()=>armed,isRunning:()=>running,destroy};
 }
 function confirm({title,device='',message,messageTitle='',cancelText='取消',confirmText='确认',danger=false,doubleConfirm:useDoubleConfirm=danger,dashboardLogout=false,trigger=null}={}){
  const doc=root.document,d=doc.createElement('dialog');d.id='action-confirm';doc.body.append(d);
  if(dashboardLogout)d.dataset.dashboardLogout='';
  let settle=()=>{};const shell=attach(d,{size:'small',title,subtitle:device,onclose:()=>settle()});
  const actions=doc.createElement('div');actions.className='shell-actions';const cancel=doc.createElement('button'),yes=doc.createElement('button');cancel.type=yes.type='button';cancel.textContent=cancelText;yes.textContent=confirmText;yes.className=danger?'danger-action':'primary-action';actions.append(cancel,yes);
  if(message){const body=doc.createElement('div');body.className='shell-content';const p=doc.createElement('p');p.textContent=message;if(messageTitle)p.title=messageTitle;body.append(p);d.append(body,actions);}else{d.append(actions);}
  return new Promise(resolve=>{let accepted=false,dc=null;const accept=()=>{accepted=true;shell.close();};if(useDoubleConfirm){dc=doubleConfirm(yes,{dialog:d,label:confirmText,onConfirm:accept});}else{yes.addEventListener('click',accept);}cancel.addEventListener('click',shell.close);settle=()=>{dc?.destroy();resolve(accepted);d.remove();};shell.open(trigger);cancel.focus({preventScroll:true});});
 }
 async function confirmPassword(password,csrf,signal){
  const response=await fetch('/api/v1/web/confirm-password',{
   method:'POST',cache:'no-store',signal,
   headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},body:JSON.stringify({password}),
  });
  const result=await response.json().catch(()=>null);
  if(response.status===401)location.assign('/login');
  if(!response.ok||!result?.token){
   const error=result?.error;
   const message=error?.code==='wrong_current'&&Number.isInteger(error.remaining)
    ? `密码不正确，还能试 ${error.remaining} 次`
    : response.status===429?'服务器正忙，请稍后重试。':'密码确认失败，请重试。';
   throw new Error(message);
  }
  return result.token;
 }
 const api={attach,confirm,doubleConfirm,confirmPassword};if(typeof module==='object'&&module.exports)module.exports.DialogShell=api;else root.DialogShell=api;
})(globalThis);
