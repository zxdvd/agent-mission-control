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
  await first.goto(url)
  await first.click('#add')
  await first.click('#bind summary')
  await first.selectOption('#device','随身电脑')
  await first.fill('#name','现场入口')
  await first.fill('#link',id)
  await first.click('#bind .primary')
  await first.locator('.origin',{hasText:'随身电脑'}).waitFor()
  const write=async(path,body)=>{
    const r=await fetch(url+path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
    const result=await r.json()
    assert.equal(r.status,200,result.error)
    return result
  }
  await write('/api',{id,action:'watch',reviews:[uri],followCI:true,afterMerge:'验收正式站'})
  await second.goto(url+'/#'+id)
  await second.locator('#result .file-link').first().click()
  await second.locator('#evidence pre',{hasText:'8 组样本'}).waitFor()
  await second.keyboard.press('Escape')
  await second.getByRole('button',{name:'取消合入后验收'}).click()
  await second.locator('#watches',{hasText:'验收已取消，评论跟进保留'}).waitFor()
  await second.getByText('记录决定或保存短报告').click()
  await second.selectOption('.common select','report')
  await second.fill('.common [name=title]','核对结果')
  await second.fill('.common [name=text]','8 组样本通过，留存短报告')
  await second.fill('.common [name=version]','v2')
  await second.getByRole('button',{name:'保存记录'}).click()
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
  await Promise.all([first.waitForSelector('#connect'),other.waitForSelector('#connect')])
  assert.equal(await other.evaluate(()=>localStorage.getItem('pmc.token')),token)
  const third=await profile.newPage()
  await third.goto(url)
  await third.locator('#connect').waitFor()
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

test('只粘原会话链接就能交代，手机可看 Manager 回传和 Markdown 表格，不需要先填项目名',async t=>{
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
  await page.goto(base)
  await page.click('#connect')
  await page.fill('#link','codex://threads/'+id)
  await page.click('#bind .primary')
  await page.locator('#output td',{hasText:'82ms'}).waitFor()
  assert.equal(await page.innerText('#output strong'),'样本一致')
  assert.equal(await page.innerText('#output h2'),'性能对照')
  assert.equal(await page.locator('#output .file-link').count(),1)
  assert.equal(await page.evaluate(()=>window.unexpected),undefined)
  assert.ok(await page.locator('link[rel=icon]').count())
  await page.getByRole('button',{name:'工作台',exact:true}).click()
  await page.getByLabel('选择 Manager').selectOption(id)
  await page.getByLabel('交给 Manager').fill('只查这周改善了什么')
  await page.getByRole('button',{name:'交代',exact:true}).click()
  await page.locator('.work-row',{hasText:'已入队'}).first().waitFor()
  await page.reload()
  await page.locator('.work-row',{hasText:'只查这周改善了什么'}).first().waitFor()
  assert.ok(existsSync(join(root,'accepted')))
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
  const message=readFileSync(join(root,'accepted'),'utf8')
  appendFileSync(file,[{type:'task_started',turn_attribution:{turn_trigger:'queue'}},{type:'user_message',message},
    {type:'task_complete',last_agent_message:'【收尾】已核对原始依据。\n\n'+reply}]
    .map(payload=>JSON.stringify({type:'event_msg',payload:{turn_id:'answer',...payload}})+'\n').join(''))
  await page.reload()
  await page.locator('.work-row .prose td',{hasText:'82ms'}).first().waitFor()
  assert.doesNotMatch(await page.innerText('#cards'),/【收尾】|82ms/)
  assert.equal(await page.getByRole('button',{name:'待查看 0'}).count(),1)
  if(process.env.PMC_SHOTS)await page.screenshot({path:join(process.env.PMC_SHOTS,'desk.png'),fullPage:true})
  const r=await fetch(base+'/changes',{method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({action:'import',rows:[{uri:'https://git.example.org/demo/usage/-/merge_requests/4',repo:'demo/usage',title:'统计修正',state:'open'}]})})
  assert.ok(r.ok)
  await page.getByRole('button',{name:'我的变更'}).click()
  await page.getByRole('button',{name:'交给 Manager 整理 1'}).click()
  await page.locator('.work-row',{hasText:'现在不合会少什么'}).first().waitFor()
  assert.match(readFileSync(join(root,'accepted'),'utf8'),/统计修正/)
  assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
})
