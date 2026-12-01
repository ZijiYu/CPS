'use strict';
(() => {
  const $ = id => document.getElementById(id);
  const base = '/v0/management/plugins/claude-weekly-share/';
  let snapshot = null, refreshing = false, reconnectPending = false, rejectedKey = '';
  const expiredSession = '控制台登录已失效，请返回 VibeProxy／CPAMC 控制台重新登录。';

  // CPAMC's current v2 persisted-session format (MIT-licensed management UI).
  // Read only: the console remains the sole owner of login and key storage.
  function consoleKey() {
    try {
      if (localStorage.getItem('isLoggedIn') !== 'true') return '';
      const raw = localStorage.getItem('cli-proxy-auth');
      const prefix = 'enc::v2::';
      if (!raw || raw.length > 65536 || !raw.startsWith(prefix)) return '';
      const mask = new TextEncoder().encode('cli-proxy-api-webui::secure-storage|' + location.host);
      const encoded = atob(raw.slice(prefix.length));
      const decoded = Uint8Array.from(encoded, (ch, i) => ch.charCodeAt(0) ^ mask[i % mask.length]);
      const state = JSON.parse(new TextDecoder().decode(decoded)).state;
      if (!state || state.rememberPassword !== true || typeof state.apiBase !== 'string') return '';
      const server = new URL(state.apiBase);
      if (server.origin !== location.origin || server.username || server.password || server.pathname !== '/' || server.search || server.hash) return '';
      return typeof state.managementKey === 'string' ? state.managementKey.trim() : '';
    } catch { return ''; }
  }
  class ConsoleSessionError extends Error {}
  function requireConsole(note = '请在 VibeProxy／CPAMC 控制台登录并勾选“记住密码”，本页会自动复用该会话。') {
    snapshot = null;
    $('dashboard').hidden = true;
    $('login').hidden = false;
    $('connection-note').textContent = note;
    $('accounts').replaceChildren();
    $('events').replaceChildren();
    $('settings').replaceChildren();
    for (const id of ['account-dialog','share-dialog']) if ($(id).open) $(id).close();
    $('account-form').reset();
    $('share-form').reset();
    $('edit-share').hidden = true;
    message('');
  }
  const labels = {official_share_attribution_unavailable:'官方份额无法独立计量',ready:'预算可用',paused:'已暂停',budget_not_configured:'待设置预算',quota_unknown:'等待额度证据',quota_stale:'额度证据过期',awaiting_weekly_reset:'等待周重置确认',provider_weekly_exhausted:'账户周额度耗尽',provider_five_hour_exhausted:'五小时额度耗尽',usage_unconfirmed:'用量待确认',reservation_overrun:'单次预占不足',local_budget_exhausted:'个人周预算用尽',insufficient_reservation_budget:'剩余不足预占',weekly_reset_unconfirmed:'周周期变化待确认',oauth_reauthentication_required:'需要重新登录',quota_endpoint_rate_limited:'额度查询被限流',quota_network_error:'额度查询网络错误',quota_endpoint_unavailable:'额度查询暂不可用',quota_read_failed:'额度查询读取失败',quota_snapshot_rejected:'额度读数被拒绝',credential_unavailable:'凭证不可用'};
  const eventLabels = {weekly_reset:'已确认周重置，开启新周账本',settings:'已更新预算或暂停设置，保留本周账目',share:'已更新周上限，保留本周账目',reservation_overrun:'实际成本超过单次预占，本周期暂停',usage_unconfirmed:'请求结束但用量未结算，保留预占'};
  const usd = n => '$' + (Number(n || 0)/1e6).toLocaleString('en-US',{minimumFractionDigits:2,maximumFractionDigits:6});
  const num = n => Number(n || 0).toLocaleString();
  // Shares are percentage points of the official weekly quota: a default, and optionally one per account.
  const pct = n => Number(n).toLocaleString('en-US',{maximumFractionDigits:6});
  const defaultShare = () => Number(snapshot.share_percent) || 10;
  const limitOf = a => Number(a.local_limit_percent) || defaultShare();
  function node(tag, cls, text) { const n=document.createElement(tag);if(cls)n.className=cls;if(text!==undefined)n.textContent=text;return n; }
  function message(text,error=false) { $('message').textContent=text;$('message').className=error?'error':''; }
  async function api(path,body) {
    const key = consoleKey();
    if (!key || key===rejectedKey) { requireConsole(key?expiredSession:undefined); throw new ConsoleSessionError(); }
    const headers={Authorization:'Bearer '+key};if(body)headers['Content-Type']='application/json';
    const res=await fetch(base+path,{method:body?'POST':'GET',headers,body:body?JSON.stringify(body):undefined,cache:'no-store',credentials:'omit',redirect:'error'});
    if(!res.ok){if(res.status===401||res.status===403){rejectedKey=key;requireConsole(expiredSession);throw new ConsoleSessionError(expiredSession);}throw new Error('操作失败（HTTP '+res.status+'），请检查插件状态和服务端日志。');}
    const data=await res.json();
    if(key!==consoleKey()){requireConsole();throw new ConsoleSessionError();}
    return data;
  }
  function metric(label,value) {const d=node('div');d.append(node('span','metric-label',label),node('div','metric-value',value));return d;}
  function render() {
    const data=snapshot;const list=data.accounts || [];
    const percentage=data.metering==='official_percentage_delta';const official=percentage||data.metering==='official_weekly_share';
    const share=pct(defaultShare());const custom=list.filter(a=>a.share_percent!=null).length;const customNote=custom?'（'+custom+' 个账户单独设置）':'';
    $('share-value').textContent=share;$('share-value').value=share;$('edit-share').hidden=false;
    $('hero-text').textContent=(official?'本地采样估算达到 ':'本地 API 等价成本达到校准容量的 ')+share+'% 后切换，确认周重置后自动恢复。'+(custom?'单独设置上限的账户按各自的值。':'');
    $('metering-title').textContent=percentage?'官方周使用率增量 · 保守估算':official?'官方周份额模式 · 尚缺独立归因数据':'旧版 API 等价金额估算';
    $('metering-description').textContent=percentage?'累计本地请求前后官方周使用率的增量，达到账户上限（默认 '+share+' 个百分点）后切换。其他人并发会计入采样窗口；统计延迟和读数精度可能遗漏迟到用量，单次请求可能越过上限。这不是精确独立份额。':official?'当前 OAuth 数据只提供席位整体周使用率，无法精确区分本地与他人的消耗。严格模式会暂停 Claude 请求。':'此模式按手动校准的金额计量，不代表 Claude 官方订阅周额度的 '+share+'%。';
    $('share-caption').textContent=(official?'官方周额度的默认目标上限':'旧版校准容量的默认个人上限');
    $('version').textContent='v'+data.version;
    const ready=list.filter(a=>a.reason==='ready').length;
    $('summary').textContent=list.length+' 个账户 · '+ready+' 个预算可用 · '+new Date(data.generated_at).toLocaleString();
    const root=$('accounts');root.replaceChildren();
    if(!list.length)root.append(node('p','muted','尚未发现可识别的 Claude OAuth 账户。请检查 Claude 连接、账户 email 字段和后台额度查询状态。'));
    for(const a of list){
      const card=node('article','account');const top=node('div','account-top');const title=node('div');title.append(node('h3','',a.label),node('p','muted','账户 '+a.id));
      top.append(title,node('span','status'+(a.reason==='ready'?'':' blocked'),labels[a.reason]||a.reason));card.append(top);
      const grid=node('div','account-metrics');const estimated=a.local_used_percent==null?'等待额度证据':Number(a.local_used_percent).toLocaleString(undefined,{maximumFractionDigits:6})+'%';const own=official?metric(percentage?'本地采样增量估算 / 周上限':'本地官方周份额 / 目标上限',percentage?estimated+' / '+pct(limitOf(a))+'%':'无法归因 / '+pct(limitOf(a))+'%'):metric('本地 API 等价已用 / 个人周预算',usd(a.usage.spent_microusd)+' / '+usd(a.budget_microusd));
      const meter=node('div','meter');meter.setAttribute('role','meter');meter.setAttribute('aria-label','个人预算使用，估算口径');meter.setAttribute('aria-valuemin','0');meter.setAttribute('aria-valuemax',String(a.budget_microusd));meter.setAttribute('aria-valuenow',String(a.usage.spent_microusd));
      const used=node('span','meter-used'),held=node('span','meter-held');const budget=a.budget_microusd||1;used.style.width=Math.min(100,a.usage.spent_microusd/budget*100)+'%';held.style.width=Math.max(0,Math.min(100-a.usage.spent_microusd/budget*100,a.usage.reserved_microusd/budget*100))+'%';meter.append(used,held);if(!official)own.append(meter,node('p','muted','在途预占 '+usd(a.usage.reserved_microusd)+' · 按本地请求计量'));else if(percentage){used.style.width=Math.min(100,Number(a.local_used_percent||0)/limitOf(a)*100)+'%';held.style.width='0%';meter.setAttribute('aria-valuemax',String(limitOf(a)));meter.setAttribute('aria-valuenow',String(a.local_used_percent||0));meter.setAttribute('aria-label','官方周使用率增量估算');own.append(meter,node('p','muted','每个查询间隔采样一个请求窗口，其余请求先按 Token 估算，下次读数时以官方增量校正。'));if(Number(a.local_provisional_percent)>0)own.append(node('p','muted','其中 '+Number(a.local_provisional_percent).toLocaleString(undefined,{maximumFractionDigits:6})+'% 为待官方读数校正的 Token 估算。'));if(a.reason==='ready'&&a.last_error)own.append(node('p','muted',(labels[a.last_error]||a.last_error)+'，沿用 '+new Date(a.observed_at).toLocaleTimeString()+' 的读数。'));}else own.append(node('p','muted','上游未提供本代理独立消耗，不能由全账户百分比推算。'));
      if(a.share_percent!=null)own.append(node('p','muted','本账户单独设置了上限，默认值为 '+share+'%。'));
      const hasQuota=a.period&&new Date(a.observed_at).getFullYear()>2000;
      grid.append(own,metric('全账户周剩余',hasQuota?Math.max(0,100-a.provider_used_percent).toFixed(1)+'%':'未确认'),metric('账户周重置时间',a.period?new Date(a.reset_at).toLocaleString():'未确认'));card.append(grid);
      const foot=node('div','account-foot');foot.append(node('span','token-line','本周 '+num(a.usage.requests)+' 次 · 新输入 '+num(a.usage.input_tokens)+' · 输出 '+num(a.usage.output_tokens)+' · 缓存读 '+num(a.usage.cache_read_tokens)+' · 缓存写 '+num(a.usage.cache_write_tokens)));
      const button=node('button','',official?'账户设置':'设置预算');button.type='button';button.addEventListener('click',()=>edit(a));foot.append(button);card.append(foot);root.append(card);
    }
    const settings=official?[['计量模式',percentage?'官方百分比增量估算':'官方周份额（严格）'],['周上限','默认 '+share+' 个百分点'+customNote],['每账户并发','1（采样窗口隔离）'],['结束后采样延迟',data.config.settle_delay||'2s'],['等待读数上限',data.config.settle_timeout||'10s'],['额度检查间隔',data.config.poll_interval],['每账户查询最小间隔',data.config.quota_min_interval||'1m'],['沿用旧读数所需余量',(data.config.fallback_headroom_percent??10)+' 个百分点'],['证据有效期',data.config.max_quota_age]]:[['份额比例','默认为校准周容量的 '+share+'%'+customNote],['单次请求预占',usd(data.config.request_reserve_usd*1e6)],['每账户并发上限',data.config.max_inflight_per_account],['额度检查间隔',data.config.poll_interval],['证据有效期',data.config.max_quota_age],['已配置价格规则',Object.keys(data.config.prices||{}).length]];
    const dl=$('settings');dl.replaceChildren();for(const [label,value] of settings){dl.append(node('dt','',label),node('dd','',String(value)));}
    const events=$('events');events.replaceChildren();for(const e of (data.events||[]).slice(0,8)){const li=node('li','',eventLabels[e.kind]||e.message);const time=node('time','',new Date(e.at).toLocaleString());li.append(time);events.append(li);}if(!events.children.length)events.append(node('li','muted','暂无操作记录'));
    $('login').hidden=true;$('dashboard').hidden=false;
    if(data.roster_error)message('账户列表暂时不可读取：'+data.roster_error,true);
  }
  async function load(){if(refreshing){reconnectPending=true;return;}const key=consoleKey();if(!key||key===rejectedKey){requireConsole(key?expiredSession:undefined);return;}refreshing=true;try{snapshot=await api('status');render();}catch(e){if(e instanceof ConsoleSessionError)requireConsole(e.message||undefined);else message(e.message,true);}finally{refreshing=false;if(reconnectPending){reconnectPending=false;setTimeout(load,0);}}}
  function edit(a){const official=snapshot.metering!=='calibrated_api_equivalent_estimate';$('capacity-fields').hidden=official;$('capacity').required=!official;$('dialog-message').textContent='';$('account-id').value=a.id;$('account-name').textContent=a.id;$('label').value=a.label;$('capacity').value=a.capacity_microusd/1e6;$('paused').checked=a.paused;$('share').value=a.share_percent==null?'':a.share_percent;$('share').placeholder='跟随默认 '+pct(defaultShare());$('share-note').textContent='留空则跟随默认上限（当前 '+pct(defaultShare())+'%）。可填 0.1 至 100。';preview();$('account-dialog').showModal();}
  function preview(){const share=Number($('share').value)||defaultShare();$('budget-preview').textContent='个人周预算 = '+usd(Number($('capacity').value)*1e4*share)+' API 等价成本（'+pct(share)+'%）。';}
  $('retry-connection').addEventListener('click',()=>{rejectedKey='';load();});
  window.addEventListener('storage',event=>{if(event.key===null||event.key==='cli-proxy-auth'||event.key==='isLoggedIn'){rejectedKey='';if(!consoleKey())requireConsole();load();}});
  window.addEventListener('focus',load);
  $('capacity').addEventListener('input',preview);
  $('share').addEventListener('input',preview);
  $('edit-share').addEventListener('click',()=>{if(!snapshot)return;$('share-message').textContent='';$('default-share').value=defaultShare();$('share-dialog').showModal();});
  $('cancel-share').addEventListener('click',()=>$('share-dialog').close());
  $('share-form').addEventListener('submit',async e=>{e.preventDefault();const button=$('save-share');button.disabled=true;try{await api('share',{share_percent:Number($('default-share').value)});$('share-dialog').close();message('默认周上限已保存，本周已用账目保持不变。');await load();}catch(error){$('share-message').textContent=error.message;}finally{button.disabled=false;}});
  $('cancel-dialog').addEventListener('click',()=>$('account-dialog').close());
  $('account-form').addEventListener('submit',async e=>{e.preventDefault();const button=$('save-account');button.disabled=true;try{const body={id:$('account-id').value,label:$('label').value,paused:$('paused').checked,share_percent:$('share').value===''?0:Number($('share').value)};if(snapshot.metering==='calibrated_api_equivalent_estimate')body.weekly_capacity_usd=Number($('capacity').value);await api('account',body);$('account-dialog').close();message('设置已保存，本周已用账目保持不变。');await load();}catch(error){$('dialog-message').textContent=error.message;}finally{button.disabled=false;}});
  $('refresh').addEventListener('click',async()=>{try{await api('refresh',{});message('已排队刷新。上游额度查询最多每分钟一次；后台会自动更新。');}catch(e){message(e.message,true);}});
  $('export').addEventListener('click',async()=>{try{const data=await api('export');const url=URL.createObjectURL(new Blob([JSON.stringify(data,null,2)],{type:'application/json'}));const a=node('a');a.href=url;a.download='cps-weekly-ledger.json';a.click();setTimeout(()=>URL.revokeObjectURL(url),1000);}catch(e){message(e.message,true);}});
  setInterval(load,15000);
  load();
})();
