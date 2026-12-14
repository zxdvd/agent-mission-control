import { test } from 'node:test'
import { strict as assert } from 'node:assert'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { chromium } from 'playwright-core'

test('分次整理，复核末项影响，保留原问题决定，用同一份跨仓成果准备发布',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-inventory-ui-'))
  const owner=randomUUID()
  mkdirSync(join(root,'sessions'))
  const log=join(root,'sessions','rollout-demo-'+owner+'.jsonl')
  const entry=(payload)=>JSON.stringify({type:'event_msg',timestamp:new Date().toISOString(),payload:{turn_id:'initial',...payload}})+'\n'
  writeFileSync(log,entry({type:'task_started'})+entry({type:'task_complete',last_agent_message:'【无需你】汇总了报名进展。'}))
  const prior=randomUUID()
  const oldLog=join(root,'sessions','rollout-demo-'+prior+'.jsonl')
  const old=entry({type:'task_started'})+entry({type:'task_complete',last_agent_message:
    '【交付】旧入口只定义导出方法，另一个仓库负责调用。https://git.example.org/demo/forms/-/merge_requests/23'})
  writeFileSync(oldLog,old)
  writeFileSync(join(root,'projects.json'),JSON.stringify([{id:owner,name:'展会筹备',observedReply:'initial'},
    {id:prior,name:'早期报名方案',observedReply:'initial'}]))
  writeFileSync(join(root,'codex'),'#!'+process.execPath+'\n'+String.raw`
const fs=process.getBuiltinModule('node:fs')
const threadId=process.env.OWNER
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method,params}=JSON.parse(line)
  if(!id)return
  const result=method==='thread/goal/get'?{goal:null}:method==='thread/resume'?{thread:{id:threadId,status:{type:'idle'}}}:{}
  console.log(JSON.stringify({id,result}))
  if(method!=='turn/start')return
  const text=params.input[0].text
  if(!text.startsWith('---\nname: pmc-review-changes\n'))process.exit(1)
  const rows=JSON.parse(text.split('\n').at(-1))
  const ids=JSON.parse(text.split('\n').find(l=>l.startsWith('逐条核实这些 id ')).slice('逐条核实这些 id '.length))
  if(ids.includes(rows[0].id)&&!text.includes('另一个仓库负责调用'))process.exit(2)
  const turn_id=process.getBuiltinModule('node:crypto').randomUUID()
  const notify=method=>console.log(JSON.stringify({method,params:{threadId,turn:{id:turn_id,status:'completed'}}}))
  notify('turn/started')
  const last=rows.at(-1)
  const answer=ids.map(id=>{
    const first=rows[0].id===id
    return '【盘点】'+JSON.stringify({id,group:first?'名单导出':'报名确认',question:first?'不合旧补丁还缺什么？':'确认信息能否读回？',
      answer:first?(last.state==='merged'?'选中行已覆盖，空选仍待核。':'只选三人仍会导出全部。'):'保留现有格式。',
      evidence:'抽样报告 https://example.org/trace',next:'核对空选结果',revisit:'目标分支切换导出入口',
      links:first?[{id:last.id,kind:last.state==='merged'?'部分替代':'可能被替代',why:'另一个仓库的新入口改变名单筛选'}]:[]})
  })
  const batch=text.includes('核对本批发布。范围与基线 线上 2.1')
  const last_agent_message=['【无需你】已核对样例。',...answer,...batch?['【发布复核】两仓同时升级，尚缺制品验证。']:[]].join('\n')
  for(const payload of [{type:'task_started'},{type:'user_message',message:text},{type:'task_complete',last_agent_message}]){
    fs.appendFileSync(process.env.LOG,JSON.stringify({type:'event_msg',timestamp:new Date().toISOString(),payload:{turn_id,...payload}})+'\n')
  }
  notify('turn/completed')
})
`,{mode:0o700})
  const browser=await chromium.launch({executablePath:process.env.CHROME_BIN||
    ['/usr/bin/chromium','/usr/bin/google-chrome','/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'].find(existsSync)})
  const page=await browser.newPage({viewport:{width:1280,height:960}})
  page.setDefaultTimeout(9000)
  let server,url
  async function launch(){
    server=spawn(process.execPath,['web.ts'],{env:{PORT:'0',PMC_DIR:root,CODEX_HOME:root,PATH:root,OWNER:owner,LOG:log}})
    const [line]=await once(server.stdout,'data')
    url=line.toString().trim().split(' ').at(-1)
    await page.goto(url+'/#changes')
    await page.locator('.coverage').waitFor()
  }
  const errors=[]
  page.on('pageerror',e=>errors.push(e.message))
  t.after(async()=>{
    server?.kill()
    await browser.close()
    rmSync(root,{recursive:true,force:true})
  })
  const state=async()=>await (await fetch(url+'/changes')).json()
  const click=label=>page.getByRole('button',{name:label,exact:true}).click()
  const has=(selector,text)=>page.locator(selector,{hasText:text}).first().waitFor()
  const rows=[
    {title:'仅导出已选报名人',repo:'demo/forms',uri:'https://git.example.org/demo/forms/-/merge_requests/23'},
    {title:'确认页沿用原格式',repo:'demo/display',uri:'https://git.example.org/demo/display/-/merge_requests/23'},
    {title:'切换到新导出入口',repo:'demo/export',uri:'https://review.example.org/c/demo/export/+/19'}
  ].map((r,i)=>({...r,state:'open',branch:'develop',revision:'a9be25a'+i}))
  const load=async data=>page.getByLabel('导入 JSON').setInputFiles({
    name:'list.json',mimeType:'application/json',buffer:Buffer.from(JSON.stringify(data))})
  await launch()
  await load(rows)
  await has('.change-title',rows[0].title)
  assert.equal((await state()).items.length,3)
  await page.click('.prior-replies > summary')
  await has('.prior-replies .relation','早期报名方案')
  await page.click('.prior-replies .original summary')
  await has('.prior-replies .original .copy','另一个仓库负责调用')
  assert.equal((await state()).jobs.length,0)
  assert.equal(readFileSync(log,'utf8').trim().split('\n').length,2)
  await page.getByLabel('核对会话').selectOption(owner)
  await click('整理待核与变化 3')
  await has('.relation','可能被替代')
  assert.match(await page.innerText('.change-detail'),/切换到新导出入口/)
  assert.equal(await page.locator('.basis a').first().getAttribute('href'),'https://example.org/trace')
  await page.getByLabel('取舍理由').fill('本次仍要兼容旧入口')
  await click('保留现状')
  await page.locator('.pick [aria-pressed=true]').waitFor()
  await click('加入发布')
  await click('下一条')
  await has('.change-title',rows[1].title)
  await click('加入发布')
  await click('发布准备 2')
  await page.getByLabel('发布范围').fill('线上 2.1 到 2.2')
  await click('保存范围')
  await click('核对整批')
  await has('.release','两仓同时升级')
  await click('全部 3')
  await click('上一条')
  await has('.change-title',rows[0].title)
  if(process.env.PMC_SHOTS)await page.screenshot({path:join(process.env.PMC_SHOTS,'review.png'),fullPage:true})
  await load([{...rows[2],state:'merged'}])
  await has('.caution','原判断待复核')
  assert.equal(await page.locator('.finding').count(),0)
  await page.goto('about:blank')
  server.kill()
  await once(server,'exit')
  await launch()
  await has('.change-title',rows[0].title)
  assert.equal(await page.inputValue('.pick input'),'本次仍要兼容旧入口')
  const db=await state()
  assert.ok(db.report.stale)
  assert.deepEqual(db.items.filter(r=>r.stale).map(r=>r.title),[rows[0].title,rows[2].title])
  await page.getByLabel('核对会话').selectOption(owner)
  await click('整理待核与变化 2')
  await has('.relation','部分替代')
  await has('.updated','上次 · 只选三人仍会导出全部')
  await click('判断变化 1')
  await has('.change-title',rows[0].title)
  await click('全部 3')
  await click('已看过变化')
  await has('.tabs','判断变化 0')
  assert.equal(await page.inputValue('.pick input'),'本次仍要兼容旧入口')
  await page.locator('.relation button').click()
  await has('.relation','对方提到本项')
  for(const width of [390,320,820]){
    await page.setViewportSize({width,height:840})
    assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
    if(process.env.PMC_SHOTS)await page.screenshot({path:join(process.env.PMC_SHOTS,'review-'+width+'.png'),fullPage:true})
  }
  await page.locator('.change-detail .change-link').first().click()
  await has('#title','展会筹备')
  await has('#status','本项目变更')
  assert.doesNotMatch(await page.innerText('#output'),/【盘点】/)
  await page.locator('#status .change-link').click()
  await has('.tabs','本项目 3')
  assert.equal((await state()).jobs.length,0)
  assert.equal(readFileSync(log,'utf8').trim().split('\n').length,11)
  assert.equal(readFileSync(oldLog,'utf8'),old)
  assert.deepEqual(errors,[])
})

test('空目录从网页设置平台，界面同时展示成功来源、登录失败和未核实数量',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-source-ui-'))
  const stub=(name,js)=>writeFileSync(join(root,name),'#!'+process.execPath+'\n'+js,{mode:0o700})
  stub('glab','console.error("HTTP 401 Unauthorized private-output");process.exit(1)')
  stub('ssh','console.log(JSON.stringify({project:"hall",number:7,subject:"年初的会场安排",status:"NEW",branch:"stable",owner:{username:"planner"}}));'+
    'console.log(JSON.stringify({type:"stats",rowCount:1,moreChanges:false}))')
  const owner=randomUUID()
  mkdirSync(join(root,'sessions'))
  const log=join(root,'sessions','rollout-demo-'+owner+'.jsonl')
  const initial=['task_started','task_complete'].map(type=>JSON.stringify({type:'event_msg',payload:{
    type,turn_id:'first',last_agent_message:'【无需你】已核对日期。'}})).join('\n')+'\n'
  writeFileSync(log,initial)
  writeFileSync(join(root,'projects.json'),JSON.stringify([{id:owner,name:'会场安排',observedReply:'first'}]))
  const svc=spawn(process.execPath,['web.ts'],{env:{HOME:root,CODEX_HOME:root,PMC_DIR:root,PATH:root,PORT:'0'}})
  const started=once(svc.stdout,"data")
  const browser=await chromium.launch({executablePath:process.env.CHROME_BIN||
    ['/usr/bin/chromium','/usr/bin/google-chrome','/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'].find(existsSync)})
  t.after(async()=>{svc.kill();await browser.close();rmSync(root,{recursive:true,force:true})})
  const [line]=await started
  const page=await browser.newPage({viewport:{width:390,height:860}})
  page.setDefaultTimeout(8000)
  const url=line.toString().trim().split(' ').at(-1)
  await page.goto(url+'/#changes')
  await page.getByRole('button',{name:'设置来源'}).click()
  await page.fill('input[name=gitlaburl]','https://lab.example.org')
  await page.fill('input[name=gerriturl]','https://review.example.org')
  await page.fill('input[name=gerritalias]','example')
  await page.fill('input[name=gerrituser]','planner')
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
  await page.getByRole('button',{name:'保存来源'}).click()
  await page.locator('#source-settings').waitFor({state:'hidden'})
  await page.reload()
  await page.getByRole('button',{name:'设置来源'}).click()
  assert.equal(await page.inputValue('input[name=gerritalias]'),'example')
  await page.locator('#source-settings').getByRole('button',{name:'取消'}).click()
  await page.getByRole('button',{name:'读取全部开放项'}).click()
  await page.locator('.change-title',{hasText:'年初的会场安排'}).waitFor()
  assert.match(await page.innerText('.source-gaps'),/GitLab · 数量未知.*身份核验.*401/)
  await page.click('.coverage summary')
  assert.match(await page.innerText('.coverage'),/Gerrit.*不限活动时间.*读回 1 条/)
  assert.doesNotMatch(await page.innerText('.inventory'),/private-output|读回 0 条/)
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
  if(process.env.PMC_SHOTS)await page.screenshot({path:join(process.env.PMC_SHOTS,'sources.png'),fullPage:true})
  await page.goto(url+'/#'+owner)
  await page.click('#choose')
  await page.getByText(/GitLab.*身份核验.*401/).first().waitFor()
  await page.locator('#options [name=review]').check()
  await page.click('#watch')
  await page.locator('#watches',{hasText:'年初的会场安排'}).waitFor()
  await page.getByRole('button',{name:'我的变更'}).click()
  await page.locator('.change-detail',{hasText:'会场安排 · 等待新评论'}).waitFor()
  assert.equal(readFileSync(log,'utf8'),initial)
})
