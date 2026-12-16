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
  await first.locator('.change-row',{hasText:'徽章打印'}).locator('.inspect-link').click()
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
  await page.locator('.work-links .review-link').nth(1).waitFor()
  assert.deepEqual(await page.locator('.rail nav a').allTextContents(),['总览','工作方向','我的变更'])
  assert.equal(await page.locator('#connect,#add,#choose,.desk,#work-board form').count(),0)
  await page.locator('.work-tags button').click()
  assert.equal(await page.getAttribute('.session-line a','href'),'codex://threads/'+id)
  await page.keyboard.press('Escape')
  await page.locator('.work-filters button',{hasText:'需要我决定'}).click()
  await page.getByText('查看全部',{exact:true}).click()
  const direction=await browser.newPage({viewport:{width:1240,height:850}})
  await signIn(direction)
  await direction.goto(base+'/#directions/'+encodeURIComponent('成本分析'))
  await direction.locator('.work-links .review-link').nth(1).waitFor()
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
    await tab.locator('.work-links',{hasText:'已合入 1'}).waitFor({timeout:11000})
    assert.match(await tab.innerText('.work-tags'),/待验收/)
    assert.equal(await tab.locator('.work-item').count(),1)
    await tab.locator('.work-links button').click()
    await tab.locator('#work-drawer details summary').click()
    assert.equal(await tab.locator('.fact').count(),2)
    assert.match(await tab.locator('.fact',{hasText:'统计修正'}).innerText(),/CI success/)
    assert.equal(await tab.getByText('统计修正 ↗').getAttribute('href'),mr.uri)
    await tab.locator('#work-drawer button').first().click()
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
  assert.match(await page.innerText('.work-links'),/已合入 1/)
  assert.doesNotMatch(await page.innerText('.coverage-panel'),/0 条/)
  assert.equal(existsSync(join(root,'accepted')),false)
})

test('工作台三页从登录进入，跨仓按确认批次归组，点击评审直达，抽屉返回保留筛选和位置',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-workbench-'))
  const server=spawn(process.execPath,['web.ts'],{env:{HOME:root,PATH:root,CODEX_HOME:root,PMC_DIR:root,PMC_TOKEN:testToken,PORT:'0'}})
  let browser
  t.after(async()=>{server.kill();await browser?.close();rmSync(root,{recursive:true,force:true})})
  const url=String((await once(server.stdout,'data'))[0]).trim().split(' ').at(-1)
  const write=async(path,body)=>{
    const response=await fetch(url+path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
    const data=await response.json()
    assert.ok(response.ok,data.error)
    if(data.receipt)assert.equal(data.receipt.state,'已生效')
  }
  const item=(key,patch)=>write('/workspace',{action:'item',request:crypto.randomUUID(),key,patch:{direction:'数据导出',...patch}})
  const review=(id,repo,title,state='open',days=1)=>({
    uri:id%2?'https://git.example.org/'+repo+'/-/merge_requests/'+id:'https://review.example.org/c/'+repo+'/+/'+id,
    repo,title,state,branch:'main',observed:new Date(Date.now()-days*86400000).toISOString()
  })
  const rows=[
    review(1,'api','缩小查询范围'),review(2,'web','按选择导出'),review(3,'jobs','记录耗时','merged'),
    review(4,'tools','旧版基线','merged'),review(5,'api','比对样本','open',20),
    review(6,'web','比对样本'),review(7,'jobs','独立判断'),review(8,'scripts','没有关联'),
    ...Array.from({length:16},(_,i)=>review(i+9,'tools','校验字段 '+i)),
    review(25,'client','兼容检查')
  ]
  await write('/changes',{action:'import',rows})
  const ref=(index,batch)=>({uri:rows[index].uri,batch})
  await item('deliver',{title:'建立基线',stage:'已交付',acceptance:'已验收',result:'已保存样本',changes:[ref(3,'run')]})
  await item('choice',{title:'确定兼容范围',decision:'旧格式是否继续支持？',changes:[rows.at(-1).uri],evidence:'**兼容记录**'})
  await item('plan',{title:'补边界样本',stage:'下一步',next:'复用本轮样本'})
  await item('other',{direction:'其他',title:'同名检查',changes:[ref(6,'run')]})
  await item('export',{title:'确认导出结果',goal:'只导出选中行',phase:'预览环境核对',result:'抽样五行通过',
    evidence:'**抽样报告**',owner:'导出组',acceptance:'待验收',next:'验证空选',waiting:'预览就绪',
    changes:[ref(0,'run'),ref(1,'run'),ref(2,'run'),rows[4].uri,rows[5].uri,ref(6,'run')]})
  browser=await chromium.launch({executablePath:process.env.CHROME_BIN||
    ['/usr/bin/chromium','/usr/bin/google-chrome','/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'].find(existsSync)})
  for(const width of [1440,390,320]){
    const page=await browser.newPage({viewport:{width,height:840}})
    const errors=[]
    page.setDefaultTimeout(7000)
    page.on('pageerror',e=>errors.push(e.message))
    page.on('request',r=>{if(r.method()==='POST')errors.push(r.url())})
    await page.context().route('https://*.example.org/**',route=>route.fulfill({body:'review'}))
    const fits=async name=>{
      assert.ok(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth&&
        document.querySelector('.rail').scrollWidth<=document.querySelector('.rail').clientWidth),name+' '+width)
      if(process.env.PMC_SHOTS)await page.screenshot({path:join(process.env.PMC_SHOTS,name+'-'+width+'.png')})
    }
    const nav=page.getByRole('navigation')
    await page.goto(url)
    await page.locator('#workspace-token').fill(testToken)
    await page.getByRole('button',{name:'进入工作台'}).click()
    await page.locator('.work-item').first().waitFor()
    assert.equal(await nav.locator('[aria-current]').innerText(),'总览')
    const rail=await page.locator('.rail').boundingBox()
    assert.ok(width>740?rail.width<=160&&rail.height===840:rail.height<55)
    assert.equal(await page.locator('.work-item').count(),5)
    await fits('home')
    await nav.getByText('工作方向').click()
    await page.locator('.brief',{hasText:'只导出选中行'}).waitFor()
    assert.match(await page.innerText('.brief'),/预览环境核对/)
    assert.equal(await page.locator('.work-item').count(),4)
    assert.equal(await page.locator('.work-section h2').count(),4)
    const active=page.locator('.work-item',{hasText:'确认导出结果'})
    for(const text of ['抽样五行通过','导出组','验证空选','待验收','已合入 1'])assert.ok((await active.innerText()).includes(text))
    assert.equal(await active.locator('.review-link').first().getAttribute('href'),rows[0].uri)
    if(width>740)assert.ok((await page.locator('.work-item').last().boundingBox()).y<800)
    await fits('direction')
    await active.locator('.work-tags button').click()
    const drawer=page.getByRole('dialog')
    await drawer.getByText('抽样报告').waitFor()
    assert.equal(await drawer.locator('strong').innerText(),'抽样报告')
    assert.match(await drawer.innerText(),/待验收/)
    assert.equal(await drawer.getByText('记录耗时 ↗').isVisible(),false)
    await drawer.locator('summary').click()
    assert.equal(await drawer.getByText('记录耗时 ↗').getAttribute('href'),rows[2].uri)
    await fits('drawer')
    await page.keyboard.press('Escape')
    await page.locator('.work-directions a',{hasText:'其他'}).click()
    await page.locator('.work-item',{hasText:'同名检查'}).waitFor()
    assert.match(await page.innerText('.work-item'),/结果未知[\s\S]*负责人未知/)
    assert.match(await page.innerText('.brief'),/未知/)
    await nav.getByText('我的变更').click()
    await page.locator('.topic').first().waitFor()
    const list=page.locator('.change-list')
    const group=list.locator('.work-section',{hasText:'确认导出结果 · 同批变更'})
    assert.equal(await group.locator('.change-row').count(),2)
    assert.match(await group.innerText(),/另有 1 条已合入/)
    assert.equal(await list.getByText('旧版基线 ↗').count(),0)
    assert.equal(await list.getByText('记录耗时 ↗').count(),0)
    assert.equal(await list.locator('.work-section',{hasText:'比对样本'}).count(),2)
    assert.equal(await list.locator('.change-row',{hasText:'独立判断'}).locator('.text-link').count(),2)
    await fits('changes')
    for(const [label,uri] of [['缩小查询范围 ↗',rows[0].uri],['CR 2 ↗',rows[1].uri]]){
      const opened=page.waitForEvent('popup')
      await group.getByText(label,{exact:true}).click()
      const tab=await opened
      await tab.waitForURL(uri)
      assert.equal(await tab.evaluate(()=>window.opener),null)
      await tab.close()
    }
    await page.getByLabel('显示已合入').check()
    assert.equal(await group.locator('.change-row').count(),3)
    assert.equal(await list.getByText('旧版基线 ↗').count(),1)
    await page.getByLabel('显示已合入').uncheck()
    await page.getByLabel('更新时间').selectOption('久未更新')
    assert.equal(await list.locator('.change-row').count(),1)
    await page.getByLabel('更新时间').selectOption('近期')
    await page.getByLabel('方向',{exact:true}).selectOption({label:'未确认关联'})
    assert.equal(await list.locator('.change-row').count(),17)
    await page.getByLabel('方向',{exact:true}).selectOption({label:'数据导出'})
    assert.equal(await group.locator('.change-row').count(),2)
    await page.getByLabel('方向',{exact:true}).selectOption({label:'全部'})
    await page.locator('.topic',{hasText:'同批变更'}).first().click()
    const link=list.locator('.change-row',{hasText:'兼容检查'}).locator('.text-link')
    await link.scrollIntoViewIfNeeded()
    const pos=await page.evaluate(()=>window.scrollY)
    assert.ok(pos>0)
    await link.click()
    await drawer.getByText('兼容记录').waitFor()
    const box=await drawer.boundingBox()
    assert.equal(box.x+box.width,width)
    await drawer.getByRole('button',{name:/关闭/}).click()
    await drawer.waitFor({state:'hidden'})
    assert.equal(await page.evaluate(()=>window.scrollY),pos)
    assert.ok(await link.evaluate(el=>el===document.activeElement))
    assert.equal(await group.locator('.topic').getAttribute('aria-expanded'),'false')
    assert.equal(await page.getByLabel('更新时间').inputValue(),'近期')
    assert.deepEqual(errors,[])
    await page.close()
  }
})
