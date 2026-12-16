import {testToken,authenticatedFetch as fetch,signIn} from '../test-state.ts'
import {test} from 'node:test'
import {strict as assert} from 'node:assert'
import {spawn} from 'node:child_process'
import {once} from 'node:events'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import {appendFileSync,existsSync,mkdirSync,mkdtempSync,readFileSync,rmSync,writeFileSync} from 'node:fs'
import {chromium} from 'playwright-core'
import {fixtureURI,configure,putReview} from '../test-platform.ts'

test('从两个独立浏览器接入原机，改接续范围，离线看证据，继续同一份取舍与发布批次',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-workspace-ui-'))
  const book=join(root,'book'),id=crypto.randomUUID()
  mkdirSync(join(book,'sessions'),{recursive:true})
  configure(root)
  putReview(root,'sample',{title:'徽章打印'})
  const uri=fixtureURI('sample')
  const log=[{type:'session_meta',payload:{cwd:book}},...[
    {type:'task_started'},{type:'task_complete',last_agent_message:'【无需你】已核实\n【交付】[入口样本](proof.md)'}
  ].map(r=>({type:'event_msg',payload:{turn_id:'first',...r},timestamp:new Date().toISOString()}))]
  writeFileSync(join(book,'sessions','rollout-demo-'+id+'.jsonl'),log.map(r=>JSON.stringify(r)+'\n').join(''))
  writeFileSync(join(book,'proof.md'),'通过预览环境的 8 组样本')
  const svc=spawn(process.execPath,['web.ts'],{env:{PMC_TOKEN:testToken,PORT:'0',HOME:root,PMC_DIR:root,CODEX_HOME:root,PATH:root}})
  let device,browser
  t.after(async()=>{device?.kill();svc.kill();await browser?.close();rmSync(root,{recursive:true,force:true})})
  const url=(await once(svc.stdout,'data'))[0].toString().trim().split(' ').at(-1)
  device=spawn(process.execPath,['cli.ts','device','随身电脑'],{env:{PMC_TOKEN:testToken,PMC_URL:url,HOME:book,PMC_DIR:book,CODEX_HOME:book,PATH:book}})
  await once(device.stdout,'data')
  browser=await chromium.launch({executablePath:process.env.CHROME_BIN||
    ['/usr/bin/chromium','/usr/bin/google-chrome','/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'].find(existsSync)})
  const first=await browser.newPage(),second=await browser.newPage({viewport:{width:390,height:844}})
  await signIn(first)
  await signIn(second)
  const errors=[]
  for(const page of [first,second]){
    page.setDefaultTimeout(12000)
    page.on('pageerror',e=>errors.push(e.message))
  }
  const write=async(path,body)=>{
    const r=await fetch(url+path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
    const result=await r.json()
    assert.equal(r.status,200,result.error)
    return result
  }
  await write('/workspace',{request:crypto.randomUUID(),action:'bind',id,name:'现场入口',device:'随身电脑'})
  await first.goto(url+'/#'+id)
  await first.locator('.origin',{hasText:'随身电脑'}).waitFor()
  await write('/api',{id,action:'watch',reviews:[uri],followCI:true,afterMerge:'验收正式站'})
  await second.goto(url+'/#'+id)
  await second.locator('#result .file-link').first().click()
  await second.locator('#evidence pre',{hasText:'8 组样本'}).waitFor()
  await second.keyboard.press('Escape')
  await second.getByRole('button',{name:'取消合入后验收'}).click()
  await second.locator('#watches',{hasText:'验收已取消，评论跟进保留'}).waitFor()
  await write('/workspace',{id,request:crypto.randomUUID(),action:'report',title:'核对结果',text:'8 组样本通过，留存短报告',version:'v2'})
  await second.locator('.common summary',{hasText:'1 份短报告'}).waitFor()
  await first.reload()
  await first.locator('#watches',{hasText:'验收已取消'}).waitFor()
  assert.match(await first.innerText('#watches'),/跟进评论和 CI 失败/)
  const exit=once(device,'exit')
  device.kill()
  await exit
  await second.reload()
  await second.locator('#status',{hasText:'原设备离线'}).waitFor()
  assert.match(await second.innerText('.origin'),/上次确认/)
  await second.locator('.common summary',{hasText:'1 份短报告'}).click()
  assert.match(await second.innerText('.common'),/8 组样本通过/)
  assert.match(await second.innerText('.common'),/原约定 验收正式站/)
  assert.equal(await second.locator('#start').isVisible(),false)
  assert.equal(await second.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1),true)
  await first.goto(url+'/#')
  await first.locator('.coverage-panel',{hasText:'随身电脑 已断线'}).waitFor()
  await write('/changes',{action:'import',rows:[
    {repo:'events/other',uri:fixtureURI('other'),title:'独立确认',state:'open'},
    {repo:'events/sample',uri,title:'徽章打印',state:'open',revision:'v2'}]})
  await first.goto(url+'/#changes')
  await first.locator('.panes button',{hasText:'徽章打印'}).first().click()
  await first.getByLabel('取舍理由').fill('仍需单独核实')
  await first.getByText('保留现状',{exact:true}).click()
  await first.locator('.pick [aria-pressed=true]').waitFor()
  await first.getByText('加入发布',{exact:true}).click()
  await first.locator('.batch-add[aria-pressed=true]').waitFor()
  await second.goto(url+'/#changes')
  await second.locator('.change-title',{hasText:'徽章打印'}).waitFor()
  assert.equal(await second.getByLabel('取舍理由').inputValue(),'仍需单独核实')
  assert.equal(await second.innerText('.batch-add'),'移出发布')
  assert.deepEqual(errors,[])
})

test('Token 首次验证后跨标签页共用，更换后清除旧值，退出同步且不重放操作',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-login-'))
  let server,browser,port='0'
  const launch=async token=>{
    server=spawn(process.execPath,['web.ts'],{env:{PORT:port,PMC_TOKEN:token,HOME:root,CODEX_HOME:root,PMC_DIR:root,PATH:root}})
    const base=(await once(server.stdout,'data'))[0].toString().trim().split(' ').at(-1)
    port=new URL(base).port
    return base
  }
  t.after(async()=>{server?.kill();await browser?.close();rmSync(root,{recursive:true,force:true})})
  const token=crypto.randomUUID(),next=crypto.randomUUID()
  const url=await launch(token)
  browser=await chromium.launch({executablePath:process.env.CHROME_BIN||
    ['/usr/bin/chromium','/usr/bin/google-chrome','/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'].find(existsSync)})
  const profile=await browser.newContext({viewport:{width:375,height:820}})
  profile.setDefaultTimeout(10000)
  const first=await profile.newPage(),other=await profile.newPage()
  const requests=[]
  profile.on('request',r=>requests.push({url:r.url(),method:r.method(),auth:r.headers().authorization}))
  const login=async(page,value)=>{
    await page.locator('#workspace-token').fill(value)
    await page.getByRole('button',{name:'进入工作台'}).click()
  }
  await Promise.all([first.goto(url),other.goto(url)])
  await first.locator('#workspace-token').waitFor()
  await other.locator('#workspace-token').waitFor()
  assert.ok(!requests.some(r=>r.url.endsWith('/api')))
  await login(first,'invalid')
  await first.getByRole('alert').waitFor()
  assert.equal(await first.evaluate(()=>localStorage.getItem('pmc.token')),null)
  await login(first,token)
  await Promise.all([first.waitForSelector('#work-board'),other.waitForSelector('#work-board')])
  assert.equal(await other.evaluate(()=>localStorage.getItem('pmc.token')),token)
  const third=await profile.newPage()
  await third.goto(url)
  await third.locator('#work-board').waitFor()
  assert.ok(await third.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
  const closed=once(server,'exit')
  server.kill()
  await closed
  await launch(next)
  await third.reload()
  await Promise.all([first,other,third].map(p=>p.waitForSelector('#workspace-token')))
  assert.equal(await other.evaluate(()=>localStorage.getItem('pmc.token')),null)
  await login(other,next)
  await third.locator('#logout').click()
  await Promise.all([first,other,third].map(p=>p.waitForSelector('#workspace-token')))
  assert.equal(await first.evaluate(()=>localStorage.getItem('pmc.token')),null)
  assert.ok(requests.every(r=>r.method==='GET'&&!r.url.includes(token)&&!r.url.includes(next)))
  assert.ok(requests.some(r=>r.url.endsWith('/api')&&r.auth==='Bearer '+next))
  assert.ok(requests.every(r=>!r.url.endsWith('.js')||!r.auth))
})

test('同一事项在首页和方向页自动读回合入，断线保留验收、原会话和 Markdown 证据，未投递',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-desk-'))
  const id=crypto.randomUUID()
  mkdirSync(join(root,'sessions'))
  const reply='## 性能对照\n\n**样本一致** [报告](report.md)\n\n| 项目 | 耗时 |\n|---|---:|\n| 导出 | 82ms |\n\n<script>window.unexpected=true</script>'
  const file=join(root,'sessions','rollout-demo-'+id+'.jsonl')
  writeFileSync(file,[{type:'task_started'},{type:'user_message',message:'整理服务成本'},{type:'task_complete',last_agent_message:reply}]
    .map(payload=>JSON.stringify({type:'event_msg',payload:{turn_id:'old',...payload}})+'\n').join(''))
  writeFileSync(join(root,'codex'),'#!'+process.execPath+'\n'+String.raw`
const fs=require('node:fs')
if(process.argv[2]==='queue')fs.writeFileSync(process.env.PMC_DIR+'/accepted',process.argv[6])
else require('node:readline').createInterface({input:process.stdin}).on('line',l=>{
  const {method,id}=JSON.parse(l)
  if(id)console.log(JSON.stringify({id,result:method==='thread/goal/get'?{goal:null}:{data:[],nextCursor:null}}))
})
`,{mode:0o700})
  const server=spawn(process.execPath,['web.ts'],{env:{HOME:root,PATH:root,CODEX_HOME:root,PMC_DIR:root,PMC_TOKEN:testToken,PORT:'0'}})
  const base=(await once(server.stdout,'data'))[0].toString().trim().split(' ').at(-1)
  const browser=await chromium.launch({executablePath:process.env.CHROME_BIN||
    ['/usr/bin/chromium','/usr/bin/google-chrome','/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'].find(existsSync)})
  t.after(async()=>{server.kill();await browser.close();rmSync(root,{recursive:true,force:true})})
  const page=await browser.newPage({viewport:{width:375,height:812}})
  await signIn(page)
  page.setDefaultTimeout(6500)
  const write=async(path,body)=>{
    const r=await fetch(base+path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
    const data=await r.json()
    assert.ok(r.ok,data.error)
    if(data.receipt)assert.equal(data.receipt.state,'已生效')
  }
  await write('/workspace',{request:'link',action:'bind',id,device:'server',name:'核对成本'})
  await page.goto(base+'/#'+id)
  const input=page.locator('#task')
  await input.fill('核对')
  await input.press('Control+Enter')
  assert.equal(await input.inputValue(),'核对\n')
  await input.fill('')
  await page.locator('#output td',{hasText:'82ms'}).waitFor()
  assert.equal(await page.innerText('#output strong'),'样本一致')
  assert.equal(await page.innerText('#output h2'),'性能对照')
  assert.equal(await page.locator('#output .file-link').count(),1)
  assert.equal(await page.evaluate(()=>window.unexpected),undefined)
  assert.ok(await page.locator('link[rel=icon]').count())
  const mr={uri:fixtureURI('usage'),title:'统计修正',repo:'events/usage',state:'open',revision:'a1234567',observed:'2026-12-01'}
  const cr={uri:fixtureURI('cr'),title:'更新导出格式',repo:'events',state:'open',patchset:3}
  await write('/changes',{action:'import',rows:[mr,cr]})
  await write('/workspace',{action:'item',request:'desk',key:'cost',patch:{direction:'成本分析',title:'核实导出耗时',
    owner:'数据组',decision:'是否开放批量导出？',acceptance:'待验收',next:'预览部署后核对耗时',sessions:[id],changes:[mr.uri,cr.uri]}})
  await page.getByRole('link',{name:'工作台',exact:true}).click()
  await page.locator('.work-tags',{hasText:'2 开放'}).waitFor()
  assert.equal(await page.locator('aside,nav,#connect,#add,#choose,.desk,#work-board form').count(),0)
  assert.equal(await page.getAttribute('.session-line a','href'),'codex://threads/'+id)
  await page.locator('.work-filters button',{hasText:'需要我决定'}).click()
  await page.getByText('查看全部',{exact:true}).click()
  const direction=await browser.newPage({viewport:{width:1240,height:850}})
  await signIn(direction)
  await direction.goto(base+'/#directions/'+encodeURIComponent('成本分析'))
  await direction.locator('.work-tags',{hasText:'2 开放'}).waitFor()
  // 模拟平台命令，走与后台同步相同的清单、详情和归并路径。两页均不重载。
  writeFileSync(join(root,'sources.json'),JSON.stringify({gitlab:{url:'https://git.example.org'}}))
  writeFileSync(join(root,'glab'),'#!'+process.execPath+'\n'+
    'const m='+JSON.stringify({web_url:mr.uri,iid:1,title:mr.title,sha:mr.revision,state:'merged',
      updated_at:'2026-12-02',author:{username:'me'},head_pipeline:{sha:mr.revision,status:'success'}})+
    ';const target=process.argv.at(-1);console.log(JSON.stringify(target==="user"?{username:"me"}:'+
    'target.includes("state=opened")?[]:target.startsWith("merge_requests?")?[m]:m))',{mode:0o700})
  await write('/changes',{action:'refresh'})
  await write('/changes',{action:'import',rows:[mr]})
  for(const tab of [direction,page]){
    await tab.locator('.work-tags',{hasText:'1 已合入'}).waitFor({timeout:11000})
    assert.match(await tab.innerText('.work-tags'),/待验收/)
    assert.equal(await tab.locator('.work-item').count(),1)
    await tab.locator('.work-item summary').click()
    assert.equal(await tab.locator('.fact').count(),2)
    assert.match(await tab.locator('.fact',{hasText:'统计修正'}).innerText(),/CI success/)
    assert.equal(await tab.getByText('统计修正 ↗').getAttribute('href'),mr.uri)
    assert.ok(await tab.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
  }
  if(process.env.PMC_SHOTS){
    await page.screenshot({path:join(process.env.PMC_SHOTS,'board-mobile.png'),fullPage:true})
    await direction.screenshot({path:join(process.env.PMC_SHOTS,'board.png'),fullPage:true})
  }
  configure(root)
  await write('/changes',{action:'refresh'})
  await page.locator('.coverage-panel',{hasText:/GitLab · .*失败/}).waitFor({timeout:11000})
  await page.locator('.coverage-panel',{hasText:'来源未查全'}).waitFor()
  assert.match(await page.innerText('.work-tags'),/1 已合入/)
  assert.doesNotMatch(await page.innerText('.coverage-panel'),/0 条/)
  assert.equal(existsSync(join(root,'accepted')),false)
})
