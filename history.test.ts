import { strict as assert } from 'node:assert'
import { test } from 'node:test'
import { appendFileSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { readSession } from './pmc.ts'

test('从同一条会话找回委托、回复和进度，历史不包含工具输出或提示模板', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-log-'))
  t.after(() => rmSync(dir,{recursive:true,force:true}))
  const file = join(dir,'fixture.jsonl')
  const read = readSession(file)
  const record = (type:string, payload:object) =>
    JSON.stringify({type, timestamp:'2026-12-10T08:05:24Z',payload}) + '\n'
  const event = (type:string, values:object={}, turn_id='a') =>
    record('event_msg',{type,turn_id,...values})
  const message = (type:string, text:string) => ({item:{type,content:[{text}]}})
  writeFileSync(file, event('task_started') +
    event('item_completed',message('UserMessage','评估旧版本')) +
    record('response_item',{type:'function_call_output',output:'工具输出'}) +
    event('task_complete',{last_agent_message:'保留兼容逻辑'}) +
    event('thread_goal_updated',{goal:{objective:'检查迁移\n\n---\nname: pmc-owner\n提示模板'}}) +
    event('task_started',{turn_attribution:{turn_trigger:'goal'}},'b') +
    event('item_completed',message('AgentMessage','正在比对'),'b'))
  const s=await read()
  assert.equal(s.busy,true)
  assert.equal(s.progress,'正在比对')
  assert.equal(s.previous,'保留兼容逻辑')
  assert.equal(s.request,'检查迁移')
  assert.deepEqual(s.history.map(e=>e.text),['评估旧版本','保留兼容逻辑','检查迁移'])
  assert.deepEqual(s.history.map(e=>e.turn),['a','a','b'])
  const end = event('task_complete',{last_agent_message:'【需要你】请评审。'},'b')
  appendFileSync(file,end.slice(0,10))
  assert.equal((await read()).busy,true)
  appendFileSync(file,end.slice(10))
  const [a,b]=await Promise.all([read(),read()])
  assert.equal(a.history.length,4)
  assert.equal(b.result,'【需要你】请评审。')
  assert.equal(b.busy,false)
  writeFileSync(file,event('task_started')+event('turn_aborted'))
  assert.equal((await read()).history.length,0)
})

test('两轮之间的目标不归给上轮或插入的消息，目标快照不覆盖当轮补充',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-owner-input-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const path=join(dir,'history')
  const read=readSession(path)
  const add=(type:string,fields:object={})=>
    appendFileSync(path,JSON.stringify({type:'event_msg',payload:{type,...fields}})+'\n')
  const goal=(objective:string)=>add('thread_goal_updated',{goal:{status:'active',objective}})
  const start=(turn_id:string,turn_trigger:string)=>add('task_started',{turn_id,turn_attribution:{turn_trigger}})
  start('a','exec')
  add('task_complete',{turn_id:'a',last_agent_message:'名单已核实'})
  goal('预约会场')
  assert.equal((await read()).history.at(-1)?.turn,'')
  start('b','exec')
  add('user_message',{turn_id:'b',message:'先等人数确认'})
  add('task_complete',{turn_id:'b',last_agent_message:'收到'})
  goal('复核预订')
  await read()
  start('c','goal')
  add('user_message',{turn_id:'c',message:'只查日期，先别预订'})
  goal('复核预订')
  add('task_complete',{turn_id:'c',last_agent_message:'周三可用'})
  const s=await read()
  assert.deepEqual(s.history.filter(h=>h.kind==='目标').map(h=>h.turn),['','c'])
  assert.equal(s.history.at(-1)?.request,'复核预订\n\n本轮补充 · 只查日期，先别预订')
  assert.equal(s.request,'只查日期，先别预订')
  assert.deepEqual(s.history,(await readSession(path)()).history)
})

test('桌面记录取实际进度时间，排除内部上下文和重复消息，结束后保留交付', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-desktop-'))
  t.after(() => rmSync(dir,{recursive:true,force:true}))
  const file = join(dir,'log')
  const read = readSession(file)
  const add = (type:string,payload:object,timestamp:string) =>
    appendFileSync(file,JSON.stringify({type,payload,timestamp})+'\n')
  const reply = (role:string,text:string,phase?:string) =>
    add('response_item',{type:'message',role,phase,content:[{text}]},'10:22')
  add('event_msg',{type:'task_started',turn_id:'1'},'10:20')
  reply('user','<environment_context>不展示</environment_context>')
  reply('user','按旧版对照')
  add('event_msg',{type:'user_message',message:'按旧版对照'},'10:22')
  reply('assistant','对照中','commentary')
  add('token_usage_record',{response_id:'a'},'10:23')
  const s=await read()
  assert.equal(s.progress,'对照中')
  assert.equal(s.progressTime,'10:22')
  assert.equal(s.request,'按旧版对照')
  reply('assistant','【无需你】已验证。','final_answer')
  add('event_msg',{type:'task_complete',turn_id:'1'},'10:25')
  const last=await read()
  assert.deepEqual(last.history.map(x=>x.text),['按旧版对照','【无需你】已验证。'])
  assert.equal(last.result,'【无需你】已验证。')
  assert.equal(last.progress,'')
})

test('缺标准日志时只读原生分页历史，不能将元数据等同可恢复',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-native-'))
  t.after(()=>rmSync(root,{recursive:true,force:true}))
  const id='019f8888-5555-7711-b333-888899991111'
  const {spawnSync}=await import('node:child_process')
  const cli=join(import.meta.dirname,'pmc.ts')
  writeFileSync(join(root,'codex'),`#!/usr/bin/env node
const lines=process.getBuiltinModule('node:readline').createInterface({input:process.stdin})
lines.on('line',line=>{
  const {method,params,id}=JSON.parse(line)
  if(method==='initialized')return
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='thread/read'){
    const empty=process.env.MISSING.startsWith('empty')
    return reply({thread:{id:params.threadId,status:{type:empty?'idle':'notLoaded'},
      preview:'',turns:params.includeTurns && process.env.MISSING==='empty-fallback'?[]:undefined}})
  }
  if(method!=='thread/turns/list'||params.sortDirection!=='asc')process.exit(1)
  if(process.env.MISSING==='empty')return reply({data:[],nextCursor:null})
  if(process.env.MISSING)return console.log(JSON.stringify({id,error:{message:'missing source rollout'}}))
  const second=!!params.cursor
  reply({data:[{id:second?'b':'a',status:'completed',items:[
    {type:'agentMessage',text:second?'本轮已验证':'旧结果'},
    {type:'commandExecution',output:'不应显示'}
  ]}],nextCursor:second?null:'2'})
})`,{mode:0o700})
  const read=(missing='')=>spawnSync(process.execPath,[cli,id],{env:{
    CODEX_HOME:root,PATH:root+':'+process.env.PATH,MISSING:missing
  },encoding:'utf8',timeout:5000})
  const ok=read()
  assert.equal(ok.status,0,ok.stderr)
  assert.equal(ok.stdout.trim(),'本轮已验证')
  assert.match(ok.stderr,/原生历史/)
  const lost=read('1')
  assert.equal(lost.status,1)
  assert.match(lost.stderr,/缺少原始记录/)
  for (const mode of ['empty','empty-fallback','empty-unconfirmed']) {
    const result=spawnSync(process.execPath,['--input-type=module','-e',
      `import {nativeSession} from './pmc.ts';console.log(JSON.stringify(await nativeSession('${id}')))`
    ],{cwd:import.meta.dirname,env:{CODEX_HOME:root,PATH:root+':'+process.env.PATH,MISSING:mode},encoding:'utf8',timeout:5000})
    if (mode==='empty-unconfirmed') {
      assert.equal(result.status,1)
      continue
    }
    assert.equal(result.status,0,result.stderr)
    const state=JSON.parse(result.stdout)
    assert.equal(state.turn,'')
    assert.equal(state.busy,false)
    assert.deepEqual(state.history,[])
  }
})

test('最近五轮按日志还原目标、补充、评审和复查，不把缺失来源算成目标触发',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-turns-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const file=join(dir,'log')
  const read=readSession(file)
  const event=(turn_id:string,type:string,fields={})=>appendFileSync(file,
    JSON.stringify({type:'event_msg',payload:{turn_id,type,...fields}})+'\n')
  for(const [turn,trigger,text] of [
    ['0','exec','旧轮'],
    ['1','goal','<codex_internal_context source="goal">'],
    ['2','goal','改为核对第二份材料'],
    ['3','queue','[PMC-review-123ace] 有新的评审动态'],
    ['4','queue','[PMC-check-bbcc] 到期复查'],
    ['5','','[PMC-check-bbcc] 手动引用']
  ]){
    event(turn,'task_started',{turn_attribution:{turn_trigger:trigger}})
    event(turn,'user_message',{message:text})
    event(turn,turn==='5'?'turn_aborted':'task_complete',{last_agent_message:'核对结果 '+turn})
    await read()
  }
  const {recent}=await read()
  assert.deepEqual(recent,(await readSession(file)()).recent)
  assert.deepEqual(recent.map(r=>r.trigger),['','check','review','goal','goal'])
  assert.deepEqual(recent.filter(r=>r.feedback).map(r=>r.turn),['2'])
  assert.equal(recent[0].phase,'aborted')
  assert.equal(recent[0].excerpt,'')
  assert.equal(recent[1].excerpt,'核对结果 4')
})

test('目标启动与续接按激活边界区分，五轮窗口滑动后仍能复原', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-sources-'))
  t.after(() => rmSync(dir, {recursive:true, force:true}))
  const file = join(dir,'log')
  const read = readSession(file)
  const event = (type:string, data:object={}) =>
    appendFileSync(file,JSON.stringify({type:'event_msg',payload:{type,...data}})+'\n')
  const activate = (objective='整理素材') => event('thread_goal_updated',{goal:{status:'active',objective}})
  let id = 0
  async function next(trigger='goal', during?:()=>void, end='task_complete') {
    const turn_id=String(++id)
    event('task_started',{turn_id,turn_attribution:{turn_trigger:trigger}})
    during?.()
    event(end,{turn_id})
    return (await read()).recent[0]
  }
  assert.equal((await next()).goalStart,undefined)
  assert.equal((await next()).goalStart,undefined)
  activate()
  assert.equal((await next()).goalStart,'activation')
  for(let i=0;i<6;i++) assert.equal((await next()).goalStart,'continuation')
  const replay=await readSession(file)()
  assert.deepEqual(replay.recent,(await read()).recent)
  assert.ok(replay.recent.every(row=>row.goalStart==='continuation'))
  activate()
  assert.equal((await next()).goalStart,'continuation')
  activate('复核素材')
  assert.equal((await next()).goalStart,'activation')
  await next('goal',()=>event('thread_goal_updated',{goal:{status:'paused'}}))
  assert.equal((await next()).goalStart,undefined)
  activate()
  await next('goal',()=>event('thread_goal_cleared'))
  assert.equal((await next()).goalStart,undefined)
  activate()
  await next('goal',undefined,'turn_aborted')
  assert.equal((await next()).goalStart,undefined)
  activate()
  await next()
  assert.ok((await next('goal',()=>event('user_message',{message:'改用备选材料'}))).feedback)
  assert.equal((await next()).goalStart,undefined)
  activate()
  await next()
  await next('queue')
  assert.equal((await next()).goalStart,undefined)
  await next('queue')
  activate()
  assert.equal((await next()).goalStart,'activation')
  assert.equal((await next()).goalStart,'continuation')
})

test('长委托优先保留原生目标全文，模型的截断副本不产生第二个目标',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-long-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const file=join(dir,'log')
  const task='交代事项'.repeat(450)+'保留最后的验收条件'
  const objective=task+'\n\n---\nname: pmc-owner\n负责人说明'
  const start=(turn_id:string)=>({type:'event_msg',payload:{
    type:'task_started',turn_id,turn_attribution:{turn_trigger:'goal'}
  }})
  writeFileSync(file,[
    {type:'event_msg',payload:{type:'thread_goal_updated',goal:{status:'active',objective}}},
    start('one'),
    {type:'response_item',payload:{type:'function_call_output',name:'goal_objective',
      output:task.slice(0,500)+'…1394 tokens truncated…负责人说明'}},
    {type:'event_msg',payload:{type:'task_complete',turn_id:'one'}},
    start('two')
  ].map(r=>JSON.stringify(r)).join('\n')+'\n')
  const s=await readSession(file)()
  assert.equal(s.request,task)
  assert.deepEqual(s.history.map(h=>h.text),[task])
  assert.equal(s.recent[0].goalStart,'continuation')
})

test('活动目标更新用量不重启，暂停后恢复和新目标仍单独计启动', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-goal-update-'))
  t.after(() => rmSync(dir, {recursive:true, force:true}))
  const file = join(dir, 'log')
  const read = readSession(file)
  const event = (type:string, fields:object) =>
    appendFileSync(file, JSON.stringify({type:'event_msg',payload:{type,...fields}})+'\n')
  const update = (goal:object) => event('thread_goal_updated', {goal})
  async function round(turn_id:string) {
    event('task_started', {turn_id,turn_attribution:{turn_trigger:'goal'}})
    event('task_complete', {turn_id})
    return (await read()).recent[0].goalStart
  }
  const goal = {objective:'核对清单',status:'active',created_at:1}
  update({...goal,tokens_used:0})
  assert.equal(await round('a'),'activation')
  update({...goal,tokens_used:100})
  assert.equal(await round('b'),'continuation')
  update({tokens_used:120})
  assert.equal(await round('c'),'continuation')
  update({...goal,status:'paused'})
  update({...goal,tokens_used:120})
  assert.equal(await round('d'),'activation')
  update({...goal,created_at:2,tokens_used:0})
  assert.equal(await round('e'),'activation')
  update({objective:'核对另一张清单',status:'active',createdAt:3,tokensUsed:0})
  assert.equal(await round('f'),'activation')
  update({objective:'核对另一张清单',status:'active',createdAt:3,tokensUsed:30})
  assert.equal(await round('g'),'continuation')
  const same = {status:'active', objective:'核对另一张清单'}
  update({...same, id:'first'})
  assert.equal(await round('h'),'continuation')
  update({...same, id:'second'})
  assert.equal(await round('i'),'activation')
  assert.deepEqual((await readSession(file)()).recent,(await read()).recent)
})

test('交付可跨轮找回，引用、复查、普通进展与中断不冒充交付',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-delivery-log-'))
  t.after(()=>rmSync(root,{recursive:true,force:true}))
  const file=join(root,'session')
  const read=readSession(file)
  const event=(turn_id:string,type:string,fields={})=>appendFileSync(file,JSON.stringify({
    type:'event_msg',timestamp:'2026-07-22T11:00:00Z',payload:{type,turn_id,...fields}
  })+'\n')
  event('a','thread_goal_updated',{goal:{status:'active',objective:'完成印刷审校'}})
  event('a','task_started',{turn_attribution:{turn_trigger:'goal'}})
  event('a','task_complete',{last_agent_message:[
    '【无需你】第一批已校对','【交付】第一版封面 cover.pdf','【交付】色样 proof.pdf',
    '【交付】色样 proof.pdf','~~~','【交付】示例','~~~','> 【交付】引用','【下一步】复核正文'
  ].join('\n')})
  const a=await read()
  assert.deepEqual(a.delivery?.items,['第一版封面 cover.pdf','色样 proof.pdf'])
  assert.equal(a.next,'复核正文')
  event('b','task_started',{turn_attribution:{turn_trigger:'goal'}})
  event('b','task_complete',{last_agent_message:'【等待外部】正文｜等待签样'})
  event('c','task_started',{turn_attribution:{turn_trigger:'queue'}})
  event('c','user_message',{message:'[PMC-check-a1] 到期复查\n【交付】来自输入的示例'})
  event('c','turn_aborted',{last_agent_message:'【交付】未完成'})
  const after=await readSession(file)()
  assert.equal(after.objective,'完成印刷审校')
  assert.equal(after.next,'')
  assert.deepEqual(after.delivery,a.delivery)
  assert.deepEqual(after.history.filter(h=>h.deliveries).map(h=>h.turn),['a'])
  for (const id of ['d','e','f']) {
    event(id,'task_started',{turn_attribution:{turn_trigger:'queue'}})
    event(id,'user_message',{message:'[PMC-review-12ab] 新意见'})
    event(id,'task_complete',{last_agent_message:'【交付】修订稿 '+id})
  }
  const latest=await read()
  assert.equal(latest.delivery?.trigger,'review')
  assert.deepEqual(latest.earlierDeliveries.map(item=>item.turn),['e','d'])
  assert.equal(latest.history.filter(item=>item.deliveries).length,4)
})

test('按评审原话复核处理结果，保留当时的版本、局限和讨论链接，核销仍用原消息', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-receipt-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const file = join(root, 'log')
  const raw = '[PMC-review-ab12] 有新的评审动态，跟进 A_abc 2 条新评论。\n内部投递说明\n以下是部分摘录。\n' +
    JSON.stringify([{
      id: 'A_abc', uri: 'https://example.org/changes/20', revision: 'head2', base_revision: 'base1',
      patchset: 3, 提示: '部分讨论未同步', 新增: 2,
      摘录: [{ path: 'export.ts', line: 12, body: '核实空记录', url: 'https://example.org/note/8' }]
    }])
  const write = (input: string) => writeFileSync(file, [
    {type:'task_started',turn_attribution:{turn_trigger:'queue'}},
    {type:'user_message',message:input},
    {type:'user_message',message:'这次只核实，不提交'},
    {type:'task_complete',last_agent_message:'已补齐样例'}
  ].map(payload=>JSON.stringify({ type:'event_msg', payload:{...payload,turn_id:'check'} })).join('\n')+'\n')
  write(raw)
  const s = await readSession(file)()
  assert.equal(s.history[0].text, raw)
  assert.equal(s.history[2].trigger, 'review')
  assert.equal(s.history[2].feedback, true)
  const source = s.history[2].request || ''
  for (const term of ['changes/20','head2','base1','补丁集 3','部分讨论未同步','export.ts:12','核实空记录','note/8']) {
    assert.ok(source.includes(term), term)
  }
  assert.doesNotMatch(source, /A_abc|内部投递说明/)
  assert.match(source, /核实空记录[\s\S]*本轮补充[\s\S]*这次只核实，不提交/)
  write(raw.slice(0, -1))
  const cut = (await readSession(file)()).history[2].request || ''
  assert.match(cut, /摘录不完整/)
  assert.doesNotMatch(cut, /核实空记录|内部投递说明/)
})
