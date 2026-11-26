'use strict';
(() => {
  const $ = id => document.getElementById(id);
  const base = '/v0/management/plugins/claude-weekly-share/';
  let key = '', snapshot = null, refreshing = false;
  const labels = {ready:'预算可用',paused:'已暂停',budget_not_configured:'待设置预算',quota_unknown:'等待额度证据',quota_stale:'额度证据过期',awaiting_weekly_reset:'等待周重置确认',provider_weekly_exhausted:'账户周额度耗尽',provider_five_hour_exhausted:'五小时额度耗尽',usage_unconfirmed:'用量待确认',reservation_overrun:'单次预占不足',local_budget_exhausted:'个人周预算用尽',insufficient_reservation_budget:'剩余不足预占',weekly_reset_unconfirmed:'周周期变化待确认',oauth_reauthentication_required:'需要重新登录',quota_endpoint_rate_limited:'额度查询被限流',quota_network_error:'额度查询网络错误',quota_endpoint_unavailable:'额度查询暂不可用',credential_unavailable:'凭证不可用'};
  const eventLabels = {weekly_reset:'已确认周重置，开启新周账本',settings:'已更新预算或暂停设置，保留本周账目',reservation_overrun:'实际成本超过单次预占，本周期暂停',usage_unconfirmed:'请求结束但用量未结算，保留预占'};
  const usd = n => '$' + (Number(n || 0)/1e6).toLocaleString('en-US',{minimumFractionDigits:2,maximumFractionDigits:6});
  const num = n => Number(n || 0).toLocaleString();
  function node(tag, cls, text) { const n=document.createElement(tag);if(cls)n.className=cls;if(text!==undefined)n.textContent=text;return n; }
  function message(text,error=false) { $('message').textContent=text;$('message').className=error?'error':''; }
  async function api(path,body) {
    const headers={Authorization:'Bearer '+key};if(body)headers['Content-Type']='application/json';
    const res=await fetch(base+path,{method:body?'POST':'GET',headers,body:body?JSON.stringify(body):undefined,cache:'no-store',credentials:'omit',redirect:'error'});
    if(!res.ok){if(res.status===401){disconnect();throw new Error('管理密钥无效或已失效。');}throw new Error('操作失败（HTTP '+res.status+'），请检查插件状态和服务端日志。');}
    return res.json();
  }
  function metric(label,value) {const d=node('div');d.append(node('span','metric-label',label),node('div','metric-value',value));return d;}
  function render() {
    const data=snapshot;const list=data.accounts || [];
    $('version').textContent='v'+data.version;
    const ready=list.filter(a=>a.reason==='ready').length;
    $('summary').textContent=list.length+' 个账户 · '+ready+' 个预算可用 · '+new Date(data.generated_at).toLocaleString();
    const root=$('accounts');root.replaceChildren();
    if(!list.length)root.append(node('p','muted','尚未发现可识别的 Claude OAuth 账户。请检查 Claude 连接、账户 email 字段和后台额度查询状态。'));
    for(const a of list){
      const card=node('article','account');const top=node('div','account-top');const title=node('div');title.append(node('h3','',a.label),node('p','muted','账户 '+a.id));
      top.append(title,node('span','status'+(a.reason==='ready'?'':' blocked'),labels[a.reason]||a.reason));card.append(top);
      const grid=node('div','account-metrics');const own=metric('本地 API 等价已用 / 个人周预算',usd(a.usage.spent_microusd)+' / '+usd(a.budget_microusd));
      const meter=node('div','meter');meter.setAttribute('role','meter');meter.setAttribute('aria-label','个人预算使用，估算口径');meter.setAttribute('aria-valuemin','0');meter.setAttribute('aria-valuemax',String(a.budget_microusd));meter.setAttribute('aria-valuenow',String(a.usage.spent_microusd));
      const used=node('span','meter-used'),held=node('span','meter-held');const budget=a.budget_microusd||1;used.style.width=Math.min(100,a.usage.spent_microusd/budget*100)+'%';held.style.width=Math.max(0,Math.min(100-a.usage.spent_microusd/budget*100,a.usage.reserved_microusd/budget*100))+'%';meter.append(used,held);own.append(meter,node('p','muted','在途预占 '+usd(a.usage.reserved_microusd)+' · 按本地请求计量'));
      const hasQuota=a.period&&new Date(a.observed_at).getFullYear()>2000;
      grid.append(own,metric('全账户周剩余',hasQuota?Math.max(0,100-a.provider_used_percent).toFixed(1)+'%':'未确认'),metric('账户周重置时间',a.period?new Date(a.reset_at).toLocaleString():'未确认'));card.append(grid);
      const foot=node('div','account-foot');foot.append(node('span','token-line','本周 '+num(a.usage.requests)+' 次 · 新输入 '+num(a.usage.input_tokens)+' · 输出 '+num(a.usage.output_tokens)+' · 缓存读 '+num(a.usage.cache_read_tokens)+' · 缓存写 '+num(a.usage.cache_write_tokens)));
      const button=node('button','','设置预算');button.type='button';button.addEventListener('click',()=>edit(a));foot.append(button);card.append(foot);root.append(card);
    }
    const dl=$('settings');dl.replaceChildren();for(const [label,value] of [['份额比例','校准周容量的 10%'],['单次请求预占',usd(data.config.request_reserve_usd*1e6)],['每账户并发上限',data.config.max_inflight_per_account],['额度检查间隔',data.config.poll_interval],['证据有效期',data.config.max_quota_age],['已配置价格规则',Object.keys(data.config.prices||{}).length]]){dl.append(node('dt','',label),node('dd','',String(value)));}
    const events=$('events');events.replaceChildren();for(const e of (data.events||[]).slice(0,8)){const li=node('li','',eventLabels[e.kind]||e.message);const time=node('time','',new Date(e.at).toLocaleString());li.append(time);events.append(li);}if(!events.children.length)events.append(node('li','muted','暂无操作记录'));
    $('login').hidden=true;$('dashboard').hidden=false;
    if(data.roster_error)message('账户列表暂时不可读取：'+data.roster_error,true);
  }
  async function load(){if(!key||refreshing)return;refreshing=true;try{snapshot=await api('status');render();}catch(e){message(e.message,true);}finally{refreshing=false;}}
  function edit(a){$('dialog-message').textContent='';$('account-id').value=a.id;$('account-name').textContent=a.id;$('label').value=a.label;$('capacity').value=a.capacity_microusd/1e6;$('paused').checked=a.paused;preview();$('account-dialog').showModal();}
  function preview(){$('budget-preview').textContent='个人周预算 = '+usd(Number($('capacity').value)*1e6*0.1)+' API 等价成本（10%）。';}
  function disconnect(){key='';snapshot=null;$('management-key').value='';$('dashboard').hidden=true;$('login').hidden=false;$('accounts').replaceChildren();$('events').replaceChildren();$('settings').replaceChildren();}
  $('connect-form').addEventListener('submit',async e=>{e.preventDefault();key=$('management-key').value.trim();$('management-key').value='';message('');await load();});
  $('disconnect').addEventListener('click',disconnect);
  $('capacity').addEventListener('input',preview);
  $('cancel-dialog').addEventListener('click',()=>$('account-dialog').close());
  $('account-form').addEventListener('submit',async e=>{e.preventDefault();const button=$('save-account');button.disabled=true;try{await api('account',{id:$('account-id').value,label:$('label').value,weekly_capacity_usd:Number($('capacity').value),paused:$('paused').checked});$('account-dialog').close();message('设置已保存，本周已用账目保持不变。');await load();}catch(error){$('dialog-message').textContent=error.message;}finally{button.disabled=false;}});
  $('refresh').addEventListener('click',async()=>{try{await api('refresh',{});message('已排队刷新。上游额度查询最多每分钟一次；后台会自动更新。');}catch(e){message(e.message,true);}});
  $('export').addEventListener('click',async()=>{try{const data=await api('export');const url=URL.createObjectURL(new Blob([JSON.stringify(data,null,2)],{type:'application/json'}));const a=node('a');a.href=url;a.download='cps-weekly-ledger.json';a.click();setTimeout(()=>URL.revokeObjectURL(url),1000);}catch(e){message(e.message,true);}});
  setInterval(load,15000);
})();
