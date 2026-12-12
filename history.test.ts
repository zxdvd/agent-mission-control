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
