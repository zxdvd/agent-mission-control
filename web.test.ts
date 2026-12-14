import {testToken,authenticatedFetch as fetch,readProjects,writeProjects} from './test-state.ts'
import {configure, fixtureURI, putReview} from './test-platform.ts'
import { strict as assert } from 'node:assert'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { appendFileSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import type { ProjectView } from './web.ts'
import { describe } from './ui/model.ts'

type Projects = (ProjectView & {last:NonNullable<ProjectView['last']>})[]

test('粘贴链接只读绑定，已有目标运行中不插话，原会话交付后可读', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-web-'))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(root, 'sessions'))
  const log = join(root, 'sessions', 'rollout-test-' + id + '.jsonl')
  const event = (type: string, fields = {}) => appendFileSync(log,
    JSON.stringify({type:'event_msg', payload:{turn_id:'one', type, ...fields}}) + '\n')
  event('task_started', {turn_attribution:{turn_trigger:'goal'}})
  const server = spawn(process.execPath, [join(import.meta.dirname,'web.ts')], {
    env: { PATH: '', CODEX_HOME:root, PMC_DIR:root, PMC_TOKEN:testToken,PORT:'0' }
  })
  t.after(() => { server.kill(); rmSync(root,{recursive:true,force:true}) })
  const [line] = await once(server.stdout,'data')
  const url = line.toString().trim().split(' ').at(-1) + '/api'
  const post = (body:object, origin = new URL(url).origin) => fetch(url,{
    method:'POST', headers:{'Content-Type':'application/json',origin}, body:JSON.stringify({id,...body})
  })
  for (const [path,type] of [['/','text/html'],['/app.js','text/javascript'],['/style.css','text/css']]) {
    const asset=await fetch(new URL(path,url))
    assert.equal(asset.status,200)
    assert.equal(asset.headers.get('content-type')?.split(';')[0],type)
    assert.ok((await asset.text()).length)
  }
  for (const path of ['/web.ts','/.pmc/workspace.sqlite','/ui/client.ts'])
    assert.equal((await fetch(new URL(path,url))).status,404)
  const bind = {action:'bind',id:'codex://threads/'+id,name:'示例'}
  assert.equal((await post(bind, 'https://example.org')).status,403)
  assert.equal((await post(bind)).status,200)
  const [p] = await (await post(bind)).json() as Projects
  assert.equal(p.last.busy,true)
  assert.equal(p.reviewAvailable,false)
  assert.equal(describe(p).kind,'external')
  assert.match(p.last.summary,/触发 goal/)
  assert.equal((await post({action:'start',task:'推进',budget:10})).status,400)
  assert.equal((await post({action:'message',task:'收到回执'})).status,400)
  assert.equal((await post({action:'steer',task:'纠偏',turnId:'one'})).status,400)
  event('task_complete', {last_agent_message:'本轮证据已保存'})
  const projects = await (await fetch(url)).json() as Projects
  assert.equal(projects.length,1)
  assert.equal(projects[0].last.result,'本轮证据已保存')
  assert.equal(projects[0].last.busy,false)
  assert.equal(describe(projects[0]).kind,'unmarked')
  assert.ok(!('history' in projects[0].last))
  const search = async (params:string) => await (await fetch(new URL('/history?'+params,url))).json() as
    {total:number,hits:{id:string,text:string}[]}
  const result=await search('q=证据')
  assert.equal(result.total,1)
  assert.equal(result.hits[0].id,id)
  assert.equal(result.hits[0].text,'本轮证据已保存')
  assert.equal((await search('id=other')).total,0)
  assert.equal((await search('offset=1')).hits.length,0)
  assert.deepEqual(await (await post({action:'remove'})).json(),[])
  assert.equal((await search('')).total,0)
})

test('服务重启后只读一次原生目标，收尾展示整轮用量',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-cost-'))
  const id='019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(root,'sessions'))
  const log=join(root,'sessions','rollout-test-'+id+'.jsonl')
  const add=(type:string,data:object)=>appendFileSync(log,JSON.stringify({type,payload:{turn_id:'one',...data}})+'\n')
  add('event_msg',{type:'task_started',turn_attribution:{turn_trigger:'goal'}})
  add('token_usage_record',{usage:{input_tokens:370000,cached_input_tokens:0}})
  add('event_msg',{type:'token_count',info:{last_token_usage:{input_tokens:360000,cached_input_tokens:350000}}})
  add('token_usage_record',{turn_token_usage:{input_tokens:730000,cached_input_tokens:350000,output_tokens:400}})
  add('event_msg',{type:'task_complete',last_agent_message:'本轮结束'})
  writeProjects(root,JSON.stringify([{id,name:'示例'}]))
  appendFileSync(join(root,'codex'),`#!/usr/bin/env node
const input=process.getBuiltinModule('node:readline').createInterface({input:process.stdin})
input.on('line',s=>{
  const {method,id,params}=JSON.parse(s)
  process.getBuiltinModule('node:fs').appendFileSync(process.env.PMC_DIR+'/calls',method+'\\n')
  if(method==='initialized')return
  const paused=process.getBuiltinModule('node:fs').existsSync(process.env.PMC_DIR+'/paused')
  const result=method==='initialize'?{}:{goal:{threadId:params.threadId,status:paused?'paused':'budgetLimited',tokenBudget:80000,tokensUsed:380400}}
  console.log(JSON.stringify({id,result}))
})`,{mode:0o700})
  const server=spawn(process.execPath,[join(import.meta.dirname,'web.ts')],{
    env:{CODEX_HOME:root,PMC_DIR:root,PMC_TOKEN:testToken,PORT:'0',PATH:root+':'+process.env.PATH}
  })
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const [line]=await once(server.stdout,'data')
  const url=line.toString().trim().split(' ').at(-1)+'/api'
  for(let i=0;i<2;i++){
    const [p]=await (await fetch(url)).json() as (Projects[number]&{goal:object})[]
    assert.deepEqual(p.goal,{status:'budgetLimited',budget:80000,used:380400})
    assert.equal(describe(p).attention,false)
    assert.equal(describe(p).limited,true)
    const actionable = {...p,last:{...p.last, handoff:'action' as const,result:'【需要你】请确认开始日期。'}}
    assert.equal(describe(actionable).attention,true)
    assert.equal(describe(actionable).limited,true)
    assert.match(p.last.summary,/未缓存 380000/)
  }
  const {readFileSync}=await import('node:fs')
  assert.equal(readFileSync(join(root,'calls'),'utf8'),'initialize\ninitialized\nthread/goal/get\n')
  appendFileSync(join(root,'paused'),'')
  add('event_msg',{type:'thread_goal_updated',goal:{status:'paused',objective:'复核稿件'}})
  for(let i=0;i<2;i++){
    const [p]=await (await fetch(url)).json() as Projects
    assert.equal(describe(p).kind,'paused')
    assert.equal(p.canResume,false)
  }
  assert.equal(readFileSync(join(root,'calls'),'utf8').match(/thread\/goal\/get/g)?.length,2)
})

test('短交接只在新线程设一次目标，保留原会话和检索入口',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-handoff-'))
  const id='019f8888-5555-7711-b333-888899991111'
  const next='019f8888-5555-7711-b333-888899992222'
  mkdirSync(join(root,'sessions'))
  const log=join(root,'sessions','rollout-test-'+id+'.jsonl')
  appendFileSync(log,[
    {type:'session_meta',payload:{cwd:root,model_provider:'fixture'}},
    {type:'event_msg',payload:{type:'task_started',turn_id:'a',turn_attribution:{turn_trigger:'goal'}}},
    {type:'event_msg',payload:{type:'task_complete',turn_id:'a',last_agent_message:'过去的整段记录'}}
  ].map(e=>JSON.stringify(e)).join('\n')+'\n')
  writeProjects(root,JSON.stringify([{id,name:'例子'}]))
  appendFileSync(join(root,'codex'),`#!/usr/bin/env node
const fs=process.getBuiltinModule('node:fs')
const next='${next}'
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',s=>{
  const {method,id,params}=JSON.parse(s)
  if(method==='initialized')return
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='thread/goal/get')return reply({goal:{threadId:params.threadId,status:'budgetLimited'}})
  if(method==='thread/start'){
    if(params.cwd!==process.env.PMC_DIR||params.modelProvider!=='fixture')process.exit(1)
    return reply({thread:{id:next,status:{type:'idle'}},modelProvider:'fixture'})
  }
  if(method==='thread/goal/set'){
    fs.appendFileSync('target',JSON.stringify(params))
    fs.writeFileSync('sessions/rollout-test-'+next+'.jsonl','')
    const emit=(method,p)=>console.log(JSON.stringify({method,params:{threadId:next,...p}}))
    emit('turn/started',{turn:{id:'b'}})
    for(const tokensUsed of [100,300000,320000])
      emit('thread/goal/updated',{turnId:'b',goal:{status:'active',tokensUsed}})
    return reply({goal:{status:'active',tokensUsed:320000}})
  }
  if(method==='turn/steer'){
    fs.appendFileSync('steer',JSON.stringify(params))
    return reply({})
  }
  process.exit(1)
})`,{mode:0o700})
  const server=spawn(process.execPath,[join(import.meta.dirname,'web.ts')],{
    env:{CODEX_HOME:root,PMC_DIR:root,PMC_TOKEN:testToken,PORT:'0',PATH:root+':'+process.env.PATH}
  })
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const [line]=await once(server.stdout,'data')
  const url=line.toString().trim().split(' ').at(-1)
  const send=(turn:string)=>fetch(url+'/api',{method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({id,action:'handoff',turn,task:'复用旧样本'})})
  assert.equal((await send('changed')).status,400)
  const response=await send('a')
  assert.equal(response.status,200)
  const [p]=await response.json() as {id:string,past:string[]}[]
  assert.equal(p.id,next)
  assert.deepEqual(p.past,[id])
  assert.equal((await send('a')).status,400)
  const {readFileSync}=await import('node:fs')
  const target=JSON.parse(readFileSync(join(root,'target'),'utf8'))
  assert.equal(target.threadId,next)
  assert.equal(target.tokenBudget,null)
  assert.match(target.objective,/复用旧样本/)
  assert.doesNotMatch(target.objective,/过去的整段记录/)
  const history=await (await fetch(url+'/history?id='+next)).json() as {hits:{source:string}[]}
  assert.equal(history.hits[0].source,id)
  const steer=JSON.parse(readFileSync(join(root,'steer'),'utf8'))
  assert.equal(steer.expectedTurnId,'b')
  assert.match(steer.input[0].text,/收尾/)
})

test('已阻塞的原目标只接受新一轮反馈，不覆盖目标，明确的复查时间会保留',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-blocked-'))
  const id='019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(root,'sessions'))
  const log=join(root,'sessions','rollout-test-'+id+'.jsonl')
  appendFileSync(log,[
    {type:'task_started',turn_attribution:{turn_trigger:'goal'}},
    {type:'task_complete',last_agent_message:'【等待外部】等复核窗口'}
  ].map(e=>JSON.stringify({type:'event_msg',payload:{turn_id:'first',...e}})).join('\n')+'\n')
  writeProjects(root,JSON.stringify([{id,name:'复核材料'}]))
  appendFileSync(join(root,'codex'),`#!/usr/bin/env node
const fs=process.getBuiltinModule('node:fs'),root=process.env.PMC_DIR
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',s=>{
  const {method,id,params}=JSON.parse(s)
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='initialized')return
  const {threadId}=params
  if(threadId!=='${id}') process.exit(1)
  if(method==='thread/goal/get')return reply({goal:{threadId,status:'blocked'}})
  if(method==='thread/resume')return reply({thread:{id:threadId,status:{type:'idle'}}})
  if(method!=='turn/start')process.exit(1)
  fs.appendFileSync(root+'/sent','1')
  reply({})
  for(const type of ['task_started','task_complete']){
    const last_agent_message='【等待外部】已确认复核窗口。\\n【复查】2099-01-01T12:00:00+08:00 验收｜核对最终结果'
    fs.appendFileSync('${log}',JSON.stringify({type:'event_msg',payload:{turn_id:'new',type,last_agent_message}})+'\\n')
    const method=type==='task_started'?'turn/started':'turn/completed'
    console.log(JSON.stringify({method,params:{threadId,turn:{id:'new',status:'completed'}}}))
  }
})`,{mode:0o700})
  const server=spawn(process.execPath,[join(import.meta.dirname,'web.ts')],{
    env:{PATH:root+':'+process.env.PATH,PMC_DIR:root,CODEX_HOME:root,PMC_TOKEN:testToken,PORT:'0'}
  })
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const [line]=await once(server.stdout,'data')
  const url=line.toString().trim().split(' ').at(-1)+'/api'
  const send=(turn:string)=>fetch(url,{method:'POST',headers:{'Content-Type':'application/json'},
    body:JSON.stringify({id,turn,action:'message',task:'窗口时间已公布'})})
  assert.equal((await send('stale')).status,400)
  assert.equal((await send('first')).status,200)
  const read=async()=>((await (await fetch(url)).json()) as Projects)[0]
  let p=await read()
  for(let retry=0;!p.followups?.length && retry<30;retry++){
    await new Promise(resolve=>setTimeout(resolve,30))
    p=await read()
  }
  assert.equal(p.id,id)
  assert.equal(p.followups?.[0].turn,'new')
  assert.equal(p.followups?.[0].reason,'核对最终结果')
  assert.equal(p.state?.rounds,1)
  assert.equal((await send('first')).status,400)
  const {readFileSync}=await import('node:fs')
  assert.equal(readFileSync(join(root,'sent'),'utf8'),'1')
})

test('投递中断重启后，先核对队列和最新暂停状态，独立评论可接续，旧消息不重发', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-delivery-'))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(root,'sessions'))
  const log = join(root,'sessions','rollout-test-'+id+'.jsonl')
  const event = (turn_id:string, type:string, data={}) => appendFileSync(log,
    JSON.stringify({type:'event_msg',payload:{turn_id,type,...data}})+'\n')
  event('a','task_started',{turn_attribution:{turn_trigger:'goal'}})
  event('a','task_complete',{last_agent_message:'已交付另一事项'})
  const {readFileSync,writeFileSync,existsSync}=await import('node:fs')
  const sent=join(root,'sent')
  const read=()=>JSON.parse(readProjects(root))[0]
  const put=(name:string,value:string)=>writeFileSync(join(root,name),value)
  put('goal','blocked')
  put('queue','empty')
  writeProjects(root,JSON.stringify([{id,name:'活动',followups:[
    {topic:'合同',reason:'等场地方回签',external:true,turn:'a',status:'等待外部'},
    {topic:'报价',reason:'等供应商报价',external:true,turn:'a',status:'等待外部'},
    {topic:'配色',reason:'选定封面',turn:'a',status:'需要你'},
    {topic:'场地',reason:'核对场地',turn:'a',at:1,status:'已安排一次复查'}
  ]}]))
  writeFileSync(join(root,'codex'),`#!${process.execPath}
const fs=process.getBuiltinModule('node:fs')
const root=process.env.PMC_DIR+'/'
const read=k=>fs.readFileSync(root+k,'utf8')
if(process.argv[2]==='queue'){
  fs.appendFileSync(root+'sent',JSON.stringify(process.argv[6])+'\\n')
  process.exit(fs.existsSync(root+'succeed')?0:1)
}
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method,params}=JSON.parse(line)
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='initialized')return
  if(method==='thread/goal/get')return reply({goal:{threadId:params.threadId,status:read('goal')}})
  if(method==='thread/queue/list' && !fs.existsSync(root+'waited')){
    fs.writeFileSync(root+'waited','')
    return setTimeout(()=>reply({data:[],nextCursor:null}),500)
  }
  if(method==='thread/queue/list')return reply(read('queue')==='unknown'?{}:{data:read('queue')==='empty'?[]:[{}],nextCursor:null})
  process.exit(1)
})`,{mode:0o700})
  configure(root)
  const start=async()=>{
    const server=spawn(process.execPath,[join(import.meta.dirname,'web.ts')],{
      env:{PATH:root,PMC_TOKEN:testToken,PORT:'0',CODEX_HOME:root,PMC_DIR:root}
    })
    const [line]=await once(server.stdout,'data')
    const url=line.toString().trim().split(' ').at(-1)+'/api'
    const request=async(body?:object,code=200)=>{
      const r=await fetch(url,body?{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,...body})}:{})
      assert.equal(r.status,code)
      return (await r.json() as Projects)[0]
    }
    return {server,request}
  }
  let app=await start()
  t.after(()=>{app.server.kill();rmSync(root,{recursive:true,force:true})})
  for(let i=0;i<120 && !read().followups[3].status.includes('未确认');i++)
    await new Promise(r=>setTimeout(r,25))
  const old=read().followups[3]
  assert.ok(old.marker)
  assert.equal(old.delivery,'unknown')
  assert.ok(existsSync(sent))
  app.server.kill()
  app=await start()
  const {request}=app
  const initial=await request()
  assert.equal(initial.goal?.status,'blocked')
  assert.equal(describe(initial).waiting.length,2)
  assert.equal(describe(initial).decisions.length,1)
  const review=(id:string,body?:string)=>putReview(root,id,{comments:body?[body]:[]})
  review('mr')
  await request({action:'watch',reviews:[fixtureURI('mr')],followCI:true,afterMerge:'核实交付'})
  // 原负责人接着登记本项目的另一份评审，保留之前的跟进约定和未送达的评论。
  review('mr','原评审的新评论')
  review('cr','登记前的意见')
  const batch={action:'watch',reviews:[fixtureURI('mr'),fixtureURI('cr'),'https://review.example.org/42']}
  await request(batch)
  review('cr','第二份评审的新评论')
  const watches=(await request(batch)).reviews!
  assert.deepEqual(watches.map(w=>w.uri),[fixtureURI('mr'),fixtureURI('cr')])
  assert.equal(watches[0].followCI,true)
  assert.equal(watches[0].afterMerge,'核实交付')
  put('succeed','1')
  const messages=()=>readFileSync(sent,'utf8').trim().split('\n').map(line=>JSON.parse(line))
  for(const state of ['unknown','busy']){
    put('queue',state)
    await request({action:'check'})
    assert.equal(messages().length,1)
  }
  const retire={action:'retire',marker:old.marker,verified:true}
  await request(retire,400)
  put('queue','empty')
  put('goal','paused')
  const paused=await request({action:'check'})
  assert.equal(paused.goal?.status,'paused')
  assert.equal(messages().length,1)
  put('goal','blocked')
  const sentReview=await request({action:'check'})
  assert.equal(messages().length,2)
  assert.match(messages()[1],/原评审的新评论/)
  assert.match(messages()[1],/第二份评审的新评论/)
  assert.doesNotMatch(messages()[1],/登记前的意见/)
  assert.doesNotMatch(messages()[1],/核对场地/)
  assert.equal(sentReview.reviews?.[0].delivery,'queued')
  const marker=sentReview.reviews![0].marker!
  event('b','task_started',{turn_attribution:{turn_trigger:'exec'}})
  event('b','user_message',{message:marker+' 错误来源'})
  event('b','task_complete',{last_agent_message:'【已结】报价'})
  assert.equal((await request()).reviews![0].marker,marker)
  event('c','task_started',{turn_attribution:{turn_trigger:'queue'}})
  event('c','user_message',{message:messages()[1]})
  event('c','task_complete',{last_agent_message:
    '【已结】合同\n【需要你】日期｜确认日期\n【复查】2099-01-01T00:00:00Z 循环｜不应创建'})
  const p=await request()
  assert.equal(read().reviews[0].delivery,'replied')
  assert.deepEqual(describe(p).waiting.map(f=>f.topic),['报价'])
  assert.deepEqual(describe(p).decisions.map(f=>f.topic),['配色','日期'])
  assert.deepEqual(describe(p).scheduled.map(f=>f.topic),['场地'])
  assert.equal(read().followups.at(-1).topic,'日期')
  await request(retire)
  await request(retire,400)
  await request({action:'check'})
  assert.equal(read().followups.find((x:{topic:string})=>x.topic==='场地').delivery,'retired')
  assert.equal(messages().length,2)
})

test('工作区规则只跟随本机数据目录，新环境不继承其他机器的约定',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-config-'))
  t.after(()=>rmSync(root,{recursive:true,force:true}))
  const {spawnSync}=await import('node:child_process')
  const read=(dir:string)=>spawnSync(process.execPath,['--input-type=module','-e',
    "import {workspaceInstructions} from './workspace.ts'; console.log(JSON.stringify(workspaceInstructions))"
  ],{cwd:import.meta.dirname,env:{PMC_DIR:dir},encoding:'utf8'}).stdout.trim()
  assert.equal(read(root),'""')
  appendFileSync(join(root,'instructions.md'),'使用本地日历。\n')
  assert.equal(read(root),'"使用本地日历。"')
  assert.equal(read(join(root,'other')),'""')
})

test('原入口仍持有会话时明确退回委托，保留原目标与用户输入', async t => {
  const root=mkdtempSync(join(tmpdir(),'pmc-existing-writer-'))
  const id='019f8888-5555-7711-b333-888899991111'
  const {writeFileSync,readFileSync}=await import('node:fs')
  mkdirSync(join(root,'sessions'))
  const log=join(root,'sessions','rollout-test-'+id+'.jsonl')
  const events=[{type:'task_started'}, {type:'task_complete',last_agent_message:'原有结果'}]
  writeFileSync(log,events.map(payload=>JSON.stringify({type:'event_msg',payload:{...payload,turn_id:'previous'}})).join('\n')+'\n')
  writeFileSync(join(root,'codex'),'#!'+process.execPath+`
const fs=process.getBuiltinModule('node:fs')
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method}=JSON.parse(line)
  if (!id) return
  fs.appendFileSync(process.env.PMC_DIR+'/calls',method+'\\n')
  if (method==='thread/resume') {
    console.log(JSON.stringify({id,error:{message:'thread already has an active writer'}}))
    return
  }
  console.log(JSON.stringify({id,result:method==='thread/goal/get'?{goal:null}:{}}))
})`,{mode:0o700})
  const server=spawn(process.execPath,['web.ts'],{env:{PATH:root,CODEX_HOME:root,PMC_DIR:root,PMC_TOKEN:testToken,PORT:'0'}})
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const [line]=await once(server.stdout,'data')
  const url=line.toString().trim().split(' ').at(-1)+'/api'
  const post=(data:object)=>fetch(url,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,...data})})
  assert.equal((await post({action:'bind',name:'项目'})).status,200)
  const start=await post({action:'start',task:'核对等价性并报告采用判断',turn:'previous'})
  assert.equal(start.status,400)
  assert.match((await start.json()).error,/原会话.*此次委托未发出/)
  const listed=await (await fetch(url)).json() as ProjectView[]
  assert.equal(listed[0].last?.result,'原有结果')
  assert.equal(listed[0].state?.status,'error')
  const calls=readFileSync(join(root,'calls'),'utf8')
  assert.doesNotMatch(calls,/thread\/start|thread\/goal\/set|turn\/start|thread\/queue/)
  assert.equal(calls.match(/thread\/resume/g)?.length,1)
})

test('重启后原生目标阻塞且日志空白，显示同轮失败依据，不误用旧错误或重发委托', async t => {
  const root = mkdtempSync(join(tmpdir(),'pmc-failed-'))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(root,'sessions'))
  const log = join(root,'sessions','rollout-test-'+id+'.jsonl')
  const turn = (turn_id:string, last_agent_message='')=>{
    for (const type of ['task_started','task_complete']) appendFileSync(log, JSON.stringify({
      type:'event_msg',payload:{turn_id,type,turn_attribution:{turn_trigger:'goal'},last_agent_message}
    })+'\n')
  }
  turn('first','【无需你】已完成独立事项')
  turn('failed')
  writeProjects(root, JSON.stringify([{id,name:'试用'}]))
  appendFileSync(join(root,'codex'),`#!${process.execPath}
const fs=process.getBuiltinModule('node:fs')
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method,params}=JSON.parse(line)
  if(method==='initialized')return
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='thread/goal/get')return reply({goal:{threadId:params.threadId,status:'blocked'}})
  fs.appendFileSync(process.env.PMC_DIR+'/reads',method+' '+params.limit+'\\n')
  reply({data:[{id:'failed',status:'failed',error:{message:'原生服务需要重新登录'}}]})
})`,{mode:0o700})
  const server = spawn(process.execPath,['web.ts'],{env:{PATH:root,PMC_DIR:root,CODEX_HOME:root,PMC_TOKEN:testToken,PORT:'0'}})
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const [line] = await once(server.stdout,'data')
  const read = async()=>((await (await fetch(line.toString().trim().split(' ').at(-1)+'/api')).json()) as Projects)[0]
  for(let i=0;i<2;i++){
    const p=await read()
    assert.equal(describe(p).kind,'error')
    assert.match(p.error||'',/重新登录/)
    assert.equal(p.last.result,'')
  }
  turn('other')
  assert.equal((await read()).error,undefined)
  turn('worked','【等待外部】等待场地确认')
  const next=await read()
  assert.equal(next.error,undefined)
  assert.equal(describe(next).kind,'waiting')
  assert.equal(describe(next).needsReview,true)
  assert.match(describe(next).blockNotice,/未登记/)
  const {readFileSync}=await import('node:fs')
  assert.equal(readFileSync(join(root,'reads'),'utf8'),'thread/turns/list 1\n'.repeat(2))
})

test('同一项验收跨两个评审，前一个合入后仍显示后一个实际跟进的变化', () => {
  const uri = 'https://example.org/mr/'
  const wait = {topic:'验收',reason:'前端 '+uri+'1 后端 '+uri+'2',turn:'now',external:true,
    status:'等待外部',checked:{turn:'check',reason:'核实版本'}}
  const front = {id:'1',title:'前端',uri:uri+'1',status:'原会话已回复',afterMerge:'核实验收',
    receipt:{merged:true,summary:'已合入'}}
  const back = {id:'2',title:'后端',uri:uri+'2',status:'等待新评论',afterMerge:'核实验收'}
  const p = {name:'试用', id:'session', reviewAvailable:true, followups:[wait], reviews:[front,back]} as ProjectView
  const source = describe(p).waiting[0].source
  assert.match(source,/前端.*已合入/)
  assert.match(source,/后端.*新评论、合入/)
  assert.equal(describe(p).needsReview,false)
  p.reviews = p.reviews?.slice(0,1)
  assert.equal(describe(p).needsReview,true)
  p.followups = [{...wait,reason:'后端仍未就绪'}]
  assert.equal(describe(p).needsReview,true)
  assert.equal(describe(p).attention,false)
})

test('复查后仍等，页面给出该轮回复时间，不把后来的其他工作当作已检查', () => {
  const time = '2026-12-12T19:03:58Z'
  const wait = { topic: '交样', reason: '仍缺扫描件', turn: 'early', external: true, status: '等待外部',
    checked:{turn:'early',reason:'核对齐套情况'} }
  const other = { topic: '场地', reason: '同轮提到，仍等通知', turn: 'early', external: true, status: '等待外部' }
  const p = {
    id: 'samples', name: '交样', followups: [wait, other],
    last: { time: '2026-12-12T20:00:00Z', turn: 'later', recent: [
      { turn: 'later', trigger: 'message', ended: '2026-12-12T20:00:00Z' },
      { turn: 'early', trigger: 'check', ended: time, phase: 'completed' }
    ] }
  } as ProjectView
  const earlier = describe(p).waiting[0]
  assert.equal(describe(p).waiting[1].checkTurn,undefined)
  assert.doesNotMatch(describe(p).waiting[1].source,/已复查|复查回复/)
  assert.equal(earlier.checkTurn, 'early')
  assert.ok(earlier.source.includes('复查回复于 ' + new Date(time).toLocaleString('zh-CN', { hour12: false })))
  assert.match(earlier.source, /尚无自动唤醒安排/)
  assert.equal(describe(p).needsReview, true)
  const uri = 'https://example.org/review/12'
  wait.reason += ' ' + uri
  p.reviews = [{ id: 'one', uri, title: '交样', status: '等待同步', warning: '暂无新数据' }] as ProjectView['reviews']
  assert.match(describe(p).waiting[0].source, /未安排下次复查.*暂无新数据/)
  wait.turn = 'later'
  assert.equal(describe(p).waiting[0].checkTurn, 'early')
})

test('独立交付不掩盖阻塞，未核实接续不算用户决定，也不假定评审会解除阻塞', () => {
  const p = { id:'room', name:'放映', goal:{status:'blocked'}, reviewAvailable:true,
    last:{turn:'b',handoff:'done',result:'【无需你】剪辑已核对。',recent:[{turn:'b',phase:'completed'}]} } as ProjectView
  const first=describe(p)
  assert.equal(first.needsReview,true)
  assert.equal(first.attention,false)
  assert.match(first.label,/接续/)
  assert.match(first.blockNotice,/未登记.*原会话/)
  assert.equal(first.waiting.length,0)
  const uri='https://example.org/review/11'
  p.reviews=[{id:'11',uri,title:'分镜',status:'跟进中'}] as ProjectView['reviews']
  assert.match(describe(p).blockNotice,/未确认.*评审/)
  p.followups=[{topic:'放映',turn:'a',external:true,status:'等待外部',reason:'等场地确认'}]
  const separate=describe(p)
  assert.equal(separate.needsReview,true)
  assert.match(separate.waiting[0].source,/尚无自动唤醒/)
  assert.equal(separate.blockNotice,'')
  p.followups[0].reason='收到修改意见后检查 '+uri
  assert.equal(describe(p).needsReview,false)
  p.followups=[{topic:'放映',turn:'b',reason:'开放时核对',at:Date.now()+10000,status:'已安排一次复查'}]
  assert.equal(describe(p).blockNotice,'')
  p.followups=[{topic:'放映',turn:'b',reason:'选哪一天',status:'需要你'}]
  assert.equal(describe(p).attention,true)
  assert.equal(describe(p).blockNotice,'')
  p.followups=[]
  p.goal!.status='complete'
  assert.equal(describe(p).needsReview,false)
})

test('作业读不到或回执后仍未结案时显示接续缺口，与独立用户决定分开',()=>{
  const p={id:'room',name:'放映',reviewAvailable:true,goal:{status:'blocked'},
    last:{turn:'early',handoff:'waiting',result:'等待',recent:[{turn:'early',phase:'completed'}]}} as ProjectView
  p.followups=[
    {topic:'放映',turn:'early',external:true,status:'PMC 正在跟进',reason:'到时核实版本',checked:{turn:'early',reason:'核对场地'},
      job:{url:'https://git.example.org/site/-/jobs/12',state:'running',revision:'abc8123'}},
    {topic:'海报',turn:'first',status:'需要你',reason:'确认标题'}]
  const row=p.followups[0]
  assert.match(describe(p).waiting[0].source,/已复查.*正在跟进.*running.*abc8123/)
  assert.equal(describe(p).needsReview,false)
  row.job!.warning='HTTP 401'
  assert.equal(describe(p).needsReview,true)
  assert.match(describe(p).waiting[0].source,/读取失败.*401/)
  delete row.job!.warning
  Object.assign(row,{sent:true,delivery:'replied',status:'原会话已回复'})
  assert.match(describe(p).waiting[0].source,/未确认结案/)
  assert.equal(describe(p).needsReview,true)
  assert.deepEqual(describe(p).decisions.map(d=>d.topic),['海报'])
})

test('跨会话核对找回只出现在工具中的原链接与编号，不编造交付、负责人或跟进',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-lookup-'))
  const id='01a00001-1111-7000-b111-000000000001', past='01a00002-1111-7000-b111-000000000002'
  mkdirSync(join(root,'sessions'))
  const uri='https://review.example.org/c/site/+/635412'
  const file=(source:string)=>join(root,'sessions','rollout-sample-'+source+'.jsonl')
  const record=(source:string,type:string,payload:object)=>appendFileSync(file(source),
    JSON.stringify({type,timestamp:'2026-12-11T00:00:00Z',payload})+'\n')
  const event=(source:string,type:string,turn_id:string,other={})=>record(source,'event_msg',{type,turn_id,...other})
  event(past,'task_started','before')
  record(past,'response_item',{type:'function_call',name:'exec_command',arguments:JSON.stringify({cmd:'gerrit query change:635412'})})
  record(past,'response_item',{type:'function_call_output',output:'只在工具中出现\n关联状态 '+uri+'/2 等待合入\n无关的大段记录'})
  event(past,'task_complete','before',{last_agent_message:'这次只核对联动条件，已有独立接单者。'})
  event(id,'task_started','now')
  record(id,'response_item',{type:'function_call_output',output:'匹配到其他记录 6354128 不应读入'})
  record(id,'response_item',{type:'function_call_output',output:'https://another.example.org/c/site/+/635412 同号不同站点'})
  record(id,'response_item',{type:'function_call_output',output:'PRIVATE-TOKEN: never-forward-me '+uri})
  event(id,'task_complete','now',{last_agent_message:'独立检查完成。'})
  writeProjects(root,JSON.stringify([{name:'会场',id,past:[past],observedReply:'now'}]))
  const svc=spawn(process.execPath,['web.ts'],{env:{CODEX_HOME:root,PMC_DIR:root,PMC_TOKEN:testToken,PORT:'0',PATH:root}})
  t.after(()=>{svc.kill();rmSync(root,{recursive:true,force:true})})
  const [line]=await once(svc.stdout,'data')
  const url=line.toString().trim().split(' ').at(-1)
  const headers={'Content-Type':'application/json',origin:url}
  const {items:[item]}=await (await fetch(url+'/changes',{method:'POST',headers,body:JSON.stringify({
    action:'import',rows:[{uri,title:'联动',repo:'site',branch:'main',state:'open'}]})})).json() as any
  const get=async(path:string):Promise<any>=>(await fetch(url+path)).json()
  const lookup=()=>get('/changes?evidence='+item.id)
  const history=await lookup()
  assert.deepEqual(history.matches,[])
  assert.ok(history.clues?.some((c:any)=>c.match==='原链接'&&c.part==='工具输出'&&c.source===past&&c.turn==='before'&&c.excerpt.includes('等待合入')))
  assert.ok(history.clues.some((c:any)=>c.match==='仅编号'&&c.part==='工具输入'&&c.excerpt.includes('gerrit query')))
  assert.ok(history.clues.some((c:any)=>c.answer?.includes('已有独立接单者')))
  assert.ok(!history.clues.some((c:any)=>c.match==='仅编号'&&c.answer))
  assert.doesNotMatch(JSON.stringify(history),/never-forward-me|其他记录|同号不同站点|无关的大段|只在工具中出现/)
  const query=await get('/history?q=635412')
  assert.equal(query.total,0)
  assert.ok(query.clues.some((c:any)=>c.turn==='before'))
  assert.deepEqual((await get('/history?q=635412&kind=deliveries')).clues,[])
  assert.deepEqual((await get('/history?q=635412&kind=replies')).clues,[])
  assert.deepEqual((await get('/history?q=635412&since='+Date.now())).clues,[])
  assert.deepEqual((await get('/history?q=635412&id=other')).clues,[])
  assert.doesNotMatch(JSON.stringify(await get('/history')),/635412|never-forward-me/)
  event(id,'task_started','later')
  record(id,'response_item',{type:'custom_tool_call_output',output:'配套待查 635412 状态未知'})
  event(id,'task_complete','later',{last_agent_message:'未确认有调用。'})
  assert.ok((await lookup()).clues.some((c:any)=>c.turn==='later'&&c.match==='仅编号'))
  const db=await get('/changes')
  assert.ok(!db.items[0].owners&&!db.items[0].assessment&&!db.jobs.length)
  assert.doesNotMatch(JSON.stringify(db),/gerrit query|配套待查/)
  const [project]=await get('/api')
  assert.deepEqual(project.changeIds,[])
  assert.ok(!project.reviews&&!project.last.delivery)
})
