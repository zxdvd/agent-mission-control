import { strict as assert } from 'node:assert'
import { spawn } from 'node:child_process'
import { mkdtempSync, mkdirSync, appendFileSync, writeFileSync, readFileSync, rmSync } from 'node:fs'
import { once } from 'node:events'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import type { ProjectView } from './web.ts'
import { describe } from './ui/model.ts'
import { goalKey } from './pmc.ts'

test('原目标先跟评审，受阻后用户追加验收，旧意见不重发，后来的评论与合入各接续一次', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-registration-'))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(dir, 'sessions'))
  const log = join(dir, 'sessions', 'rollout-test-' + id + '.jsonl')
  const event = (turn_id: string, payload: object) => appendFileSync(log,
    JSON.stringify({type: 'event_msg', payload: {turn_id, ...payload}, timestamp: new Date().toISOString()}) + '\n')
  const reply = (id: string, result: string, trigger = 'goal', message = '') => {
    event(id, {type: 'task_started', turn_attribution: {turn_trigger: trigger}})
    if (message) event(id, {type: 'user_message', message})
    event(id, {type: 'task_complete', last_agent_message: result})
  }
  const uri = (key: string) => 'https://example.org/review/' + key
  const goal = { threadId:id, objective:'跟进手册评审', createdAt:1, status:'blocked' }
  const rows = ['existing', 'new', 'other'].map(key => ({
    id: key, kind: 'gitlab_mr', title: '同名评审', uri: uri(key), delivery: {freshness: 'fresh', merge: 'open'},
    snapshot: {feedback: [{key: 'prior', kind: 'comment', body: '登记前的意见'}]}
  }))
  rows[0].snapshot.feedback=[]
  const put = () => writeFileSync(join(dir, 'reviews'), JSON.stringify(rows))
  put()
  writeFileSync(join(dir, 'pmc'), '#!'+process.execPath+`
const fs=process.getBuiltinModule('node:fs')
const data=JSON.parse(fs.readFileSync(process.env.PMC_DIR+'/reviews'))
console.log(JSON.stringify(process.argv[2]==='artifact' ? data.find(a=>a.id===process.argv[4]) : {items:data}))`, {mode: 0o700})
  writeFileSync(join(dir, 'codex'), '#!'+process.execPath+`
const fs=process.getBuiltinModule('node:fs')
if (process.argv[2]==='queue'){
  fs.appendFileSync(process.env.PMC_DIR+'/sent',JSON.stringify(process.argv.slice(2))+'\\n')
} else {
  process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
    const {id,method,params}=JSON.parse(line)
    if (!id) return
    const threadId='${id}'
    const result=method==='thread/goal/get'?{goal:${JSON.stringify(goal)}}:
      method==='thread/resume'?{thread:{id:threadId,status:{type:'idle'}}}:{}
    console.log(JSON.stringify({id,result}))
    if (method==='turn/start') {
      const text=params.input[0].text
      const notify=method=>console.log(JSON.stringify({method,params:{threadId,turn:{id:'more',status:'completed'}}}))
      notify('turn/started')
      const result='【等待外部】手册｜等合入 ${uri("new")}'+(text.includes('【跟进评审】')?'\\n【跟进评审】${uri("new")}｜合入后 核查发布稿':'')
      for (const payload of [{type:'task_started'},{type:'user_message',message:text},{type:'task_complete',last_agent_message:result}])
        fs.appendFileSync('${log}',JSON.stringify({type:'event_msg',payload:{turn_id:'more',...payload}})+'\\n')
      notify('turn/completed')
    }
  })
}`, {mode: 0o700})
  const sent = join(dir, 'sent')
  writeFileSync(sent, '')
  reply('first', '【无需你】已找回旧决定。\n【跟进评审】'+uri('other'))
  reply('managed', [
    '【无需你】已交付独立成果。',
    '【交付】名单 https://example.org/attendees',
    '【等待外部】手册｜等评审回复，随后更新手册 '+uri('new'),
    '【等待外部】场地｜等主办方确认',
    '【跟进评审】'+uri('existing'),
    '【跟进评审】'+uri('new')+'｜CI',
    '【跟进评审】'+uri('missing'),
    '```text','【跟进评审】'+uri('other'),'```'
  ].join('\n'))
  writeFileSync(join(dir, 'projects.json'), JSON.stringify([{
    id, name:'沙龙', managedGoal:goalKey(goal), observedReply:'first', awaiting:[{turn:'managed', reviewRegistration:true}],
    reviews:[{id:'existing', title:'同名评审', uri:uri('existing'), seen:[], status:'已登记', afterMerge:'保留既有动作'}]
  }]))
  const server = spawn(process.execPath, ['web.ts'], {env:{PATH:dir, CODEX_HOME:dir, PMC_DIR:dir, PORT:'0'}})
  t.after(()=>{server.kill();rmSync(dir,{recursive:true,force:true})})
  const [line] = await once(server.stdout, 'data')
  const url = line.toString().trim().split(' ').at(-1)+'/api'
  const api = async (action?: string) => {
    const response = await fetch(url, action ? {
      method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({action,id})
    } : undefined)
    assert.equal(response.status,200)
    return (await response.json() as ProjectView[])[0]
  }
  let project: ProjectView = await api('check')
  for (let i=0; i<80&&!project.reviews?.some(w=>w.id==='new'); i++) {
    await new Promise(r=>setTimeout(r,20))
    project=await api()
  }
  assert.deepEqual(project.reviews?.map(r=>[r.id,r.afterMerge]), [['existing','保留既有动作'],['new',undefined]])
  assert.equal(project.reviews?.[1].followCI,true)
  assert.match(project.reviewRequests?.[0].error||'',/未找到/)
  assert.equal(readFileSync(sent,'utf8'),'')
  // 只跟评论和 CI 的目标已阻塞，用户后来才决定验收到合入后。不能重建基线。
  const submitted=await fetch(url,{
    method:'POST', headers:{'Content-Type':'application/json'},
    body:JSON.stringify({action:'message',id,turn:'managed',task:'合入后也请核查发布稿'})
  })
  assert.equal(submitted.status,200)
  await submitted.text()
  for (let i=0;i<60&&!project.reviews?.[1].afterMerge;i++) {
    await new Promise(r=>setTimeout(r,20))
    project=await api()
  }
  assert.deepEqual(project.reviews?.map(r=>[r.id,r.afterMerge]), [['existing','保留既有动作'],['new','核查发布稿']])
  assert.equal(project.reviews?.[1].followCI,true)
  Object.assign(rows[1].snapshot, {revision:'draft-2'})
  rows[1].snapshot.feedback.push({key:'new', kind:'comment', body:'请修改入场时间'})
  put()
  for(let i=0;i<40&&!readFileSync(sent,'utf8');i++) {
    await api('check')
    await new Promise(r=>setTimeout(r,20))
  }
  const [args] = readFileSync(sent,'utf8').trim().split('\n').filter(Boolean).map(s=>JSON.parse(s))
  assert.ok(args,'新意见应送到原会话')
  assert.equal(args[args.indexOf('--thread')+1],id)
  const msg=args[args.indexOf('--message')+1]
  assert.match(msg,/请修改入场时间/)
  assert.doesNotMatch(msg,/登记前的意见/)
  reply('returned','【无需你】已修订。\n【交付】定稿手册\n【已结】手册\n【跟进评审】'+uri('other'),'queue',msg)
  project=await api('check')
  assert.deepEqual(project.followups?.map(f=>f.topic),['场地'])
  assert.deepEqual(project.reviews?.map(r=>r.id),['existing','new'])
  assert.equal(project.last?.delivery?.items[0],'定稿手册')
  assert.equal(project.reviews?.[1].receipt?.turn,'returned')
  assert.equal(project.reviews?.[1].receipt?.revision,'draft-2')
  assert.equal(project.last?.earlierDeliveries[0]?.items[0],'名单 https://example.org/attendees')
  assert.equal(readFileSync(sent,'utf8').trim().split('\n').length,1)
  // 合入是最后一条已订阅事件。等待理由即便保留原链接，也不再表示有人跟进部署。
  Object.assign(rows[1].snapshot, {revision:'draft-3'})
  Object.assign(rows[1].delivery,{merge:'merged',merge_source:'detail'})
  put()
  await api('check')
  const mergeArgs=JSON.parse(readFileSync(sent,'utf8').trim().split('\n')[1])
  const merge=mergeArgs[mergeArgs.indexOf('--message')+1]
  reply('merged','【等待外部】发布稿｜等印刷回执 '+uri('new'),'queue',merge)
  reply('other','【无需你】名单已交付。','exec','有多少人参加')
  project=await api()
  const view=describe(project)
  assert.equal(project.reviews?.[1].receipt?.turn,'merged')
  assert.equal(project.reviews?.[1].receipt?.revision,'draft-3')
  assert.match(view.waiting.find(w=>w.topic==='发布稿')!.source,/合入.*PMC 尚无自动唤醒.*项目.*通知/)
  assert.match(view.label,/等待|接续/)
  assert.equal(view.decisions.length,0)
  assert.equal(readFileSync(sent,'utf8').trim().split('\n').length,2)

})

test('新会话生成日志后能按原生队列标记认出评审回执', async t => {
  const dir=mkdtempSync(join(tmpdir(),'pmc-first-rollout-'))
  const id='019f8888-5555-7711-b333-888899991111'
  const marker='[PMC-review-abcdef] 新评论'
  mkdirSync(join(dir,'sessions'))
  writeFileSync(join(dir,'codex'),'#!'+process.execPath+`
const fs=process.getBuiltinModule('node:fs')
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method,params}=JSON.parse(line)
  if (!id) return
  const message=process.env.REVIEW_MARKER
  const turn=fs.existsSync(process.env.PMC_DIR+'/settled')?[{id:'review',status:'completed',items:[
    {type:'userMessage',content:[{text:message}]},{type:'agentMessage',text:'【交付】已处理'}
  ]}]:[]
  const result=method==='thread/read'?{thread:{id:params.threadId,status:{type:'idle'},preview:''}}
    :method==='thread/turns/list'?{data:turn,nextCursor:null}:method==='thread/goal/get'?{goal:null}:{}
  console.log(JSON.stringify({id,result}))
})`,{mode:0o700})
  const server=spawn(process.execPath,['web.ts'],{env:{PORT:'0',PATH:dir,PMC_DIR:dir,CODEX_HOME:dir,REVIEW_MARKER:marker}})
  t.after(()=>{server.kill();rmSync(dir,{recursive:true,force:true})})
  const [line]=await once(server.stdout,'data')
  const url=line.toString().trim().split(' ').at(-1)+'/api'
  const bind=async()=> {
    const r=await fetch(url,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:'bind',id,name:'示例'})})
    assert.equal(r.status,200)
    return (await r.json() as ProjectView[])[0]
  }
  assert.equal((await bind()).last?.turn,'')
  writeFileSync(join(dir,'settled'),'')
  const messages=[
    {type:'task_started',turn_attribution:{turn_trigger:'queue'}},
    {type:'item_completed',item:{type:'UserMessage',content:[{text:marker}]}},
    {type:'task_complete',last_agent_message:'【交付】已处理'}
  ]
  writeFileSync(join(dir,'sessions','rollout-demo-'+id+'.jsonl'),
    messages.map(payload=>JSON.stringify({type:'event_msg',payload:{...payload,turn_id:'review'}})).join('\n')+'\n')
  const project=await bind()
  assert.equal(project.last?.delivery?.trigger,'review')
  assert.equal(project.last?.delivery?.items[0],'已处理')
})

test('首轮正在写入时临时的中断摘要不撤销登记，关页后仍接住同轮等待', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-start-'))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(dir,'sessions'))
  writeFileSync(join(dir,'projects.json'),JSON.stringify([{id,name:'试用',observedReply:''}]))
  writeFileSync(join(dir,'codex'),'#!'+process.execPath+`
const fs=process.getBuiltinModule('node:fs'),root=process.env.PMC_DIR,threadId='${id}'
const file=root+'/sessions/rollout-demo-'+threadId+'.jsonl'
const send=value=>console.log(JSON.stringify(value))
const event=payload=>fs.appendFileSync(file,JSON.stringify({type:'event_msg',payload:{turn_id:'one',...payload}})+'\\n')
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method}=JSON.parse(line)
  if (!id) return
  const reply=result=>send({id,result})
  if (method==='thread/turns/list')
    return reply({data:fs.existsSync(file)?[{id:'one',status:'interrupted',completedAt:null,items:[]}]:[],nextCursor:null})
  if (method==='thread/read'||method==='thread/resume')return reply({thread:{id:threadId,status:{type:'idle'},preview:''}})
  if (method==='thread/goal/get')return reply({goal:null})
  if (method!=='thread/goal/set')return reply({})
  event({type:'task_started',turn_attribution:{turn_trigger:'goal'}})
  send({method:'turn/started',params:{threadId,turn:{id:'one'}}})
  reply({goal:{threadId,status:'active'}})
  const wait=setInterval(()=>{
    if(!fs.existsSync(root+'/finish'))return
    clearInterval(wait)
    event({type:'task_complete',last_agent_message:'【等待外部】场地｜等场地方确认'})
    send({method:'turn/completed',params:{threadId,turn:{id:'one',status:'completed'}}})
    send({method:'thread/goal/updated',params:{threadId,goal:{status:'blocked'}}})
  },10).unref()
})`,{mode:0o700})
  const server=spawn(process.execPath,['web.ts'],{env:{PORT:'0',PATH:dir,PMC_DIR:dir,CODEX_HOME:dir}})
  t.after(()=>{server.kill();rmSync(dir,{recursive:true,force:true})})
  const [line]=await once(server.stdout,'data')
  const api=line.toString().trim().split(' ').at(-1)+'/api'
  const response=await fetch(api,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({id,action:'start',task:'确认场地'})})
  assert.equal(response.status,200)
  const project=()=>JSON.parse(readFileSync(join(dir,'projects.json'),'utf8'))[0]
  assert.equal(project().awaiting?.[0].turn,'one')
  writeFileSync(join(dir,'finish'),'')
  for (let i=0;i<100 && !project().followups;i++) await new Promise(resolve=>setTimeout(resolve,20))
  assert.equal(project().followups?.[0].topic,'场地')
  assert.equal(project().awaiting,undefined)
})
