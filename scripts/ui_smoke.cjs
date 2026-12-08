// Browser-only presentation checks. All account data and management responses
// are synthetic; no provider endpoint or real credential is contacted.
const {chromium}=require('playwright');
const http=require('node:http');
const fs=require('node:fs');
const path=require('node:path');
const assert=require('node:assert/strict');

(async()=>{
  const web=path.resolve(__dirname,'../internal/web');
  const originPath='/v0/resource/plugins/claude-weekly-share/';
  const server=http.createServer((req,res)=>{
    if(req.url==='/management.html'){res.writeHead(200,{'Content-Type':'text/html'});res.end('<!doctype html><title>CPAMC fixture</title>');return;}
    const file=decodeURIComponent((req.url||'').split('?')[0]).replace(originPath,'');
    if(!['index.html','app.js','style.css'].includes(file)){res.writeHead(404);res.end();return;}
    const type={'index.html':'text/html; charset=utf-8','app.js':'application/javascript','style.css':'text/css'}[file];
    res.writeHead(200,{'Content-Type':type,'Content-Security-Policy':"default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'"});res.end(fs.readFileSync(path.join(web,file)));
  });
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
  const browser=await chromium.launch({headless:true,...(process.env.CPS_CHROME?{executablePath:process.env.CPS_CHROME}:{})});
  const context=await browser.newContext({viewport:{width:1280,height:900}});
  const page=await context.newPage();
  const errors=[];page.on('pageerror',e=>errors.push(e.message));
  const now=new Date();
  const account=(id,spent,reason)=>({id,label:'账户 '+id.toUpperCase(),capacity_microusd:100000000,paused:false,period:'fixture-week',reset_at:new Date(now.getTime()+86400000).toISOString(),observed_at:now.toISOString(),provider_used_percent:40,budget_microusd:10000000,reason,usage:{spent_microusd:spent,reserved_microusd:0,requests:36,input_tokens:128000,output_tokens:24000,cache_read_tokens:64000,cache_write_tokens:4000}});
  const state={version:'0.1.0',share_percent:10,metering:'calibrated_api_equivalent_estimate',generated_at:now.toISOString(),config:{request_reserve_usd:.5,max_inflight_per_account:1,poll_interval:'5m',max_quota_age:'15m',quota_min_interval:'1m',fallback_headroom_percent:10,settle_timeout:'10s',prices:{'claude-test':{}}},accounts:[account('a',3200000,'ready'),account('b',10000000,'local_budget_exhausted'),account('c',900000,'ready')],events:[]};
  const origin='http://127.0.0.1:'+server.address().port;
  const host=await page.context().newPage();await host.goto(origin+'/management.html');
  const setSession=async(key='fixture-key',apiBase=origin,remember=true)=>host.evaluate(({key,apiBase,remember})=>{
    const data=JSON.stringify({state:{apiBase,managementKey:key,rememberPassword:remember},version:0});
    const mask=new TextEncoder().encode('cli-proxy-api-webui::secure-storage|'+location.host);
    const bytes=new TextEncoder().encode(data);const encoded=Array.from(bytes,(b,i)=>String.fromCharCode(b^mask[i%mask.length])).join('');
    localStorage.setItem('cli-proxy-auth','enc::v2::'+btoa(encoded));localStorage.setItem('isLoggedIn','true');
  },{key,apiBase,remember});
  let writes=0,reads=0;
  await page.context().route('**/v0/management/plugins/claude-weekly-share/**',async route=>{
    const req=route.request();reads++;if(req.headers().authorization!=='Bearer fixture-key'){await route.fulfill({status:401,json:{error:'unauthorized'}});return;}
    if(req.url().endsWith('/share')){const body=req.postDataJSON();assert.ok(body.share_percent>=0.1&&body.share_percent<=100);state.share_percent=body.share_percent;state.accounts.forEach(a=>{if(a.share_percent==null)a.local_limit_percent=body.share_percent;});writes++;await route.fulfill({json:{ok:true}});return;}
    if(req.url().endsWith('/account')){const body=req.postDataJSON();const a=state.accounts.find(x=>x.id===body.id);a.label=body.label;assert.equal(typeof body.share_percent,'number');a.share_percent=body.share_percent||null;a.local_limit_percent=body.share_percent||state.share_percent;if(body.weekly_capacity_usd!==undefined){a.capacity_microusd=Math.round(body.weekly_capacity_usd*1e6);a.budget_microusd=Math.floor(a.capacity_microusd*.1);}else assert.notEqual(state.metering,'calibrated_api_equivalent_estimate');a.paused=body.paused;a.reason=state.metering==='official_weekly_share'?'official_share_attribution_unavailable':a.paused?'paused':'ready';writes++;await route.fulfill({json:{ok:true}});return;}
    if(req.url().endsWith('/pin')){const body=req.postDataJSON();assert.equal(typeof body.id,'string');state.pinned_id=body.id;writes++;await route.fulfill({json:{ok:true}});return;}
    if(req.url().endsWith('/refresh')){await route.fulfill({status:202,json:{status:'queued'}});return;}
    // Routing as the plugin reports it: the hand-chosen account if it can serve, else the first ready one.
    state.accounts.forEach((a,i)=>{a.order=i+1;a.pinned=!!state.pinned_id&&a.id===state.pinned_id;});const chosen=state.accounts.find(a=>a.pinned&&a.reason==='ready')||state.accounts.find(a=>a.reason==='ready');state.accounts.forEach(a=>{a.active=a===chosen;});
    await route.fulfill({json:state});
  });
  try{
    await page.goto(origin+originPath+'index.html');
    assert.equal(await page.locator('input[type=password]').count(),0);
    await page.locator('#connection-note').filter({hasText:'控制台登录'}).waitFor();assert.equal(reads,0);
    await setSession('fixture-key','http://different-server.invalid');await page.waitForTimeout(100);assert.equal(reads,0);
    await setSession('fixture-key',origin,false);await page.waitForTimeout(100);assert.equal(reads,0);
    await setSession('wrong-key');await page.locator('#connection-note').filter({hasText:'登录已失效'}).waitFor();const rejectedReads=reads;await page.evaluate(()=>window.dispatchEvent(new Event('focus')));await page.waitForTimeout(100);assert.equal(reads,rejectedReads);
    await setSession();await page.locator('#dashboard:not([hidden])').waitFor();
    const savedSession=await host.evaluate(()=>localStorage.getItem('cli-proxy-auth'));
    await page.reload();await page.locator('#dashboard:not([hidden])').waitFor();
    assert.equal(await page.evaluate(()=>localStorage.getItem('cli-proxy-auth')),savedSession);
    assert.equal(await page.locator('.account').count(),3);assert.ok(await page.getByText('个人周预算用尽',{exact:true}).isVisible());
    await page.getByRole('button',{name:'设置预算'}).first().click();await page.locator('#label').fill('<img src=x onerror=alert(1)>');await page.locator('#paused').check();await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});await page.getByRole('heading',{name:'<img src=x onerror=alert(1)>',exact:true}).waitFor();
    assert.equal(writes,1);assert.equal(state.accounts[0].usage.spent_microusd,3200000);assert.equal(await page.locator('.account img').count(),0);
    assert.deepEqual(await page.evaluate(()=>Object.keys(localStorage).sort()),['cli-proxy-auth','isLoggedIn']);
    await page.getByRole('button',{name:'设置预算'}).first().click();await page.locator('#label').fill('账户 A');await page.locator('#paused').uncheck();await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});await page.getByRole('heading',{name:'账户 A',exact:true}).waitFor();
    const out=path.resolve('dist/ui');fs.mkdirSync(out,{recursive:true});await page.screenshot({path:path.join(out,'desktop.png'),fullPage:true});
    await page.setViewportSize({width:390,height:844});assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));await page.getByRole('button',{name:'设置预算'}).first().click();await page.screenshot({path:path.join(out,'mobile.png'),fullPage:true});
    assert.ok(await page.evaluate(()=>{const r=document.getElementById('account-dialog').getBoundingClientRect();return r.left>=0&&r.right<=innerWidth;}));
    await page.getByRole('button',{name:'取消',exact:true}).click();await host.evaluate(()=>localStorage.removeItem('isLoggedIn'));await page.locator('#login:not([hidden])').waitFor();assert.equal(await page.locator('.account').count(),0);
    state.metering='official_weekly_share';state.version='0.1.2';state.accounts.forEach(a=>{a.reason='official_share_attribution_unavailable';a.budget_microusd=0;});
    await page.setViewportSize({width:1280,height:900});await setSession();await page.locator('#dashboard:not([hidden])').waitFor();
    await page.getByText('无法归因 / 10%',{exact:true}).first().waitFor();assert.ok(!(await page.locator('#accounts').innerText()).includes('$'));
    await page.screenshot({path:path.join(out,'desktop.png'),fullPage:true});
    await page.getByRole('button',{name:'账户设置',exact:true}).first().click();assert.ok(await page.locator('#capacity-fields').isHidden());
    await page.locator('#label').fill('账户 A');await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});
    await page.setViewportSize({width:390,height:844});await page.getByRole('button',{name:'账户设置',exact:true}).first().click();await page.screenshot({path:path.join(out,'mobile.png'),fullPage:true});assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    await page.getByRole('button',{name:'取消',exact:true}).click();await host.evaluate(()=>localStorage.removeItem('isLoggedIn'));await page.locator('#login:not([hidden])').waitFor();state.metering='official_percentage_delta';state.accounts.forEach((a,i)=>{a.local_used_percent=[3.2,10.6,0.9][i];a.reason=i===1?'local_budget_exhausted':'ready';});
    await page.setViewportSize({width:1280,height:900});await setSession();await page.locator('#dashboard:not([hidden])').waitFor();await page.getByText('3.2% / 10%',{exact:true}).waitFor();assert.ok(!(await page.locator('#accounts').innerText()).includes('$'));
    // Hero tally, collapsed metering note and the per-metric help tooltip.
    assert.equal(await page.locator('#tally-ready').innerText(),'2');assert.equal(await page.locator('#tally-exhausted').innerText(),'1');assert.ok(await page.locator('#tally-other-item').isHidden());assert.ok(await page.locator('#live').isVisible());
    assert.equal(await page.locator('details.notice').getAttribute('open'),null);assert.ok(await page.locator('#metering-description').isHidden());
    await page.locator('.tip-button').first().focus();await page.locator('.tip-bubble').first().waitFor({state:'visible'});await page.keyboard.press('Escape');await page.locator('.tip-bubble').first().waitFor({state:'hidden'});
    // The default share is editable, and one account can take its own value or return to the default.
    assert.equal(await page.locator('#share-value').innerText(),'10');const before=writes;
    await page.getByRole('button',{name:'修改默认上限'}).click();assert.equal(await page.locator('#default-share').inputValue(),'10');await page.locator('#default-share').fill('20');await page.getByRole('button',{name:'保存',exact:true}).click();await page.locator('#share-dialog').waitFor({state:'hidden'});
    await page.getByText('3.2% / 20%',{exact:true}).waitFor();assert.equal(await page.locator('#share-value').innerText(),'20');
    await page.getByRole('button',{name:'账户设置',exact:true}).first().click();assert.equal(await page.locator('#share').inputValue(),'');await page.locator('#share').fill('12.5');await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});
    await page.getByText('3.2% / 12.5%',{exact:true}).waitFor();await page.getByText('0.9% / 20%',{exact:true}).waitFor();await page.getByText('单独设置上限 · 默认 20%',{exact:true}).waitFor();
    await page.screenshot({path:path.join(out,'desktop.png'),fullPage:true});
    await page.getByRole('button',{name:'账户设置',exact:true}).first().click();assert.equal(await page.locator('#share').inputValue(),'12.5');await page.locator('#share').fill('');await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});
    await page.getByText('3.2% / 20%',{exact:true}).waitFor();assert.equal(writes,before+3);
    // The account in use is highlighted, and can be switched by hand and back.
    assert.equal(await page.locator('.account.active').count(),1);assert.equal(await page.locator('.account.active h3').innerText(),'账户 A');assert.equal(await page.locator('#active-name').innerText(),'账户 A');assert.ok(await page.locator('#active-auto').isHidden());
    assert.equal(await page.getByRole('button',{name:'切换到 账户 B'}).count(),0);await page.getByText('第 1 顺位',{exact:false}).first().waitFor();
    await page.getByRole('button',{name:'切换到 账户 C'}).click();await page.locator('#active-name',{hasText:'账户 C'}).waitFor();
    assert.equal(await page.locator('.account.active h3').innerText(),'账户 C');assert.ok(await page.locator('#active-pin').isVisible());assert.equal(state.pinned_id,state.accounts[2].id);
    await page.locator('#active-auto').click();await page.locator('#active-name',{hasText:'账户 A'}).waitFor();assert.equal(state.pinned_id,'');assert.equal(writes,before+5);
    await page.setViewportSize({width:390,height:844});await page.getByRole('button',{name:'账户设置',exact:true}).first().click();assert.ok(await page.locator('#capacity-fields').isHidden());await page.screenshot({path:path.join(out,'mobile.png'),fullPage:true});assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    await page.getByRole('button',{name:'取消',exact:true}).click();
    await host.evaluate((src)=>{const f=document.createElement('iframe');f.src=src;document.body.append(f);},originPath+'index.html');
    await host.frameLocator('iframe').locator('#dashboard:not([hidden])').waitFor();
    await host.evaluate(()=>localStorage.removeItem('isLoggedIn'));await page.locator('#login:not([hidden])').waitFor();
    await host.frameLocator('iframe').locator('#login:not([hidden])').waitFor();
    await host.evaluate(()=>{localStorage.setItem('isLoggedIn','true');localStorage.setItem('cli-proxy-auth','enc::v2::invalid');});await page.waitForTimeout(100);assert.ok(await page.locator('#login').isVisible());
    assert.deepEqual(errors,[]);console.log('PASS: console-session reuse, reload, iframe, logout, invalid/wrong-server sessions, no password field or extra key storage, account settings, editable default and per-account share, hero tally, collapsed note, help tooltip, in-use highlight and manual switch, safe labels, mobile layout');
  } finally {await browser.close();await new Promise(resolve=>server.close(resolve));}
})().catch(e=>{console.error(e);process.exitCode=1;});
