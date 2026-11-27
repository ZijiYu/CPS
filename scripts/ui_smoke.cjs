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
    const file=decodeURIComponent((req.url||'').split('?')[0]).replace(originPath,'');
    if(!['index.html','app.js','style.css'].includes(file)){res.writeHead(404);res.end();return;}
    const type={'index.html':'text/html; charset=utf-8','app.js':'application/javascript','style.css':'text/css'}[file];
    res.writeHead(200,{'Content-Type':type,'Content-Security-Policy':"default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'"});res.end(fs.readFileSync(path.join(web,file)));
  });
  await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
  const browser=await chromium.launch({headless:true,...(process.env.CPS_CHROME?{executablePath:process.env.CPS_CHROME}:{})});
  const page=await browser.newPage({viewport:{width:1280,height:900}});
  const errors=[];page.on('pageerror',e=>errors.push(e.message));
  const now=new Date();
  const account=(id,spent,reason)=>({id,label:'账户 '+id.toUpperCase(),capacity_microusd:100000000,paused:false,period:'fixture-week',reset_at:new Date(now.getTime()+86400000).toISOString(),observed_at:now.toISOString(),provider_used_percent:40,budget_microusd:10000000,reason,usage:{spent_microusd:spent,reserved_microusd:0,requests:36,input_tokens:128000,output_tokens:24000,cache_read_tokens:64000,cache_write_tokens:4000}});
  const state={version:'0.1.0',share_percent:10,metering:'calibrated_api_equivalent_estimate',generated_at:now.toISOString(),config:{request_reserve_usd:.5,max_inflight_per_account:1,poll_interval:'5m',max_quota_age:'15m',prices:{'claude-test':{}}},accounts:[account('a',3200000,'ready'),account('b',10000000,'local_budget_exhausted'),account('c',900000,'ready')],events:[]};
  let writes=0;
  await page.route('**/v0/management/plugins/claude-weekly-share/**',async route=>{
    const req=route.request();if(req.headers().authorization!=='Bearer fixture-key'){await route.fulfill({status:401,json:{error:'unauthorized'}});return;}
    if(req.url().endsWith('/account')){const body=req.postDataJSON();const a=state.accounts.find(x=>x.id===body.id);a.label=body.label;if(body.weekly_capacity_usd!==undefined){a.capacity_microusd=Math.round(body.weekly_capacity_usd*1e6);a.budget_microusd=Math.floor(a.capacity_microusd*.1);}else assert.notEqual(state.metering,'calibrated_api_equivalent_estimate');a.paused=body.paused;a.reason=state.metering==='official_weekly_share'?'official_share_attribution_unavailable':a.paused?'paused':'ready';writes++;await route.fulfill({json:{ok:true}});return;}
    if(req.url().endsWith('/refresh')){await route.fulfill({status:202,json:{status:'queued'}});return;}
    await route.fulfill({json:state});
  });
  try{
    await page.goto('http://127.0.0.1:'+server.address().port+originPath+'index.html');
    await page.locator('#management-key').fill('wrong-key');await page.locator('#connect-form button').click();await page.getByRole('status').filter({hasText:'管理密钥无效'}).waitFor();
    await page.locator('#management-key').fill('fixture-key');await page.locator('#connect-form button').click();await page.locator('#dashboard:not([hidden])').waitFor();
    assert.equal(await page.locator('.account').count(),3);assert.ok(await page.getByText('个人周预算用尽',{exact:true}).isVisible());
    await page.getByRole('button',{name:'设置预算'}).first().click();await page.locator('#label').fill('<img src=x onerror=alert(1)>');await page.locator('#paused').check();await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});await page.getByRole('heading',{name:'<img src=x onerror=alert(1)>',exact:true}).waitFor();
    assert.equal(writes,1);assert.equal(state.accounts[0].usage.spent_microusd,3200000);assert.equal(await page.locator('.account img').count(),0);
    assert.equal(await page.evaluate(()=>Object.keys(localStorage).length),0);
    await page.getByRole('button',{name:'设置预算'}).first().click();await page.locator('#label').fill('账户 A');await page.locator('#paused').uncheck();await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});await page.getByRole('heading',{name:'账户 A',exact:true}).waitFor();
    const out=path.resolve('dist/ui');fs.mkdirSync(out,{recursive:true});await page.screenshot({path:path.join(out,'desktop.png'),fullPage:true});
    await page.setViewportSize({width:390,height:844});assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));await page.getByRole('button',{name:'设置预算'}).first().click();await page.screenshot({path:path.join(out,'mobile.png'),fullPage:true});
    assert.ok(await page.evaluate(()=>{const r=document.getElementById('account-dialog').getBoundingClientRect();return r.left>=0&&r.right<=innerWidth;}));
    await page.getByRole('button',{name:'取消',exact:true}).click();await page.getByRole('button',{name:'断开',exact:true}).click();assert.ok(await page.locator('#connect-form').isVisible());
    state.metering='official_weekly_share';state.version='0.1.1';state.accounts.forEach(a=>{a.reason='official_share_attribution_unavailable';a.budget_microusd=0;});
    await page.setViewportSize({width:1280,height:900});await page.locator('#management-key').fill('fixture-key');await page.locator('#connect-form button').click();await page.locator('#dashboard:not([hidden])').waitFor();
    await page.getByText('无法归因 / 10%',{exact:true}).first().waitFor();assert.ok(!(await page.locator('#accounts').innerText()).includes('$'));
    await page.screenshot({path:path.join(out,'desktop.png'),fullPage:true});
    await page.getByRole('button',{name:'账户设置',exact:true}).first().click();assert.ok(await page.locator('#capacity-fields').isHidden());
    await page.locator('#label').fill('账户 A');await page.getByRole('button',{name:'保存设置'}).click();await page.locator('#account-dialog').waitFor({state:'hidden'});
    await page.setViewportSize({width:390,height:844});await page.getByRole('button',{name:'账户设置',exact:true}).first().click();await page.screenshot({path:path.join(out,'mobile.png'),fullPage:true});assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    await page.getByRole('button',{name:'取消',exact:true}).click();await page.getByRole('button',{name:'断开',exact:true}).click();state.metering='official_percentage_delta';state.accounts.forEach((a,i)=>{a.local_used_percent=[3.2,10.6,0.9][i];a.reason=i===1?'local_budget_exhausted':'ready';});
    await page.setViewportSize({width:1280,height:900});await page.locator('#management-key').fill('fixture-key');await page.locator('#connect-form button').click();await page.locator('#dashboard:not([hidden])').waitFor();await page.getByText('3.2% / 10%',{exact:true}).waitFor();assert.ok(!(await page.locator('#accounts').innerText()).includes('$'));await page.screenshot({path:path.join(out,'desktop.png'),fullPage:true});
    await page.setViewportSize({width:390,height:844});await page.getByRole('button',{name:'账户设置',exact:true}).first().click();assert.ok(await page.locator('#capacity-fields').isHidden());await page.screenshot({path:path.join(out,'mobile.png'),fullPage:true});assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth));
    assert.deepEqual(errors,[]);console.log('PASS: auth, legacy preservation, strict rejection state, percentage estimates, no dollar input, safe labels, key privacy, mobile layout');
  } finally {await browser.close();await new Promise(resolve=>server.close(resolve));}
})().catch(e=>{console.error(e);process.exitCode=1;});
