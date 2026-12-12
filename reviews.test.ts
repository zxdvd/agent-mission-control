import { strict as assert } from 'node:assert'
import { mkdtempSync, writeFileSync, readFileSync, rmSync, appendFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { test } from 'node:test'
import { checkpoint, checkDue, watch, checkReviews, type Project } from './reviews.ts'
import { readSession } from './pmc.ts'

test('两份评审合并唤起，旧评、投票、未结束回合和重复采集不触发，重启后认同轮回复',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'reviews-'))
  const path=process.env.PATH
  t.after(()=>{ process.env.PATH=path;rmSync(dir,{recursive:true,force:true}) })
  process.env.PATH=dir+':'+path
  const file=join(dir,'session')
  const read=readSession(file)
  const event=(type:string,turn_id:string,data={})=>appendFileSync(file,
    JSON.stringify({type:'event_msg',payload:{type,turn_id,...data}})+'\n')
  const sent=join(dir,'sent')
  writeFileSync(sent,'')
  writeFileSync(join(dir,'pmc'),'#!/bin/sh\ncat "'+dir+'/$3"\n',{mode:0o700})
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$@" >> "'+sent+'"\necho "Warning: message was queued, but could not resume thread" >&2\n',{mode:0o700})
  const calls=()=>readFileSync(sent,'utf8')
  const data=(id:string,body:string,merge='open',merge_source='detail')=>writeFileSync(join(dir,id),JSON.stringify({
    id,kind:id==='mr'?'gitlab_mr':'gerrit_change',uri:'https://example.org/'+id,title:id,
    delivery:{freshness:'fresh',merge,merge_source},snapshot:{feedback:[
      {kind:'vote',key:'v',body:'vote-'+body},{kind:'comment',key:'old',body:'旧建议'},
      {kind:id==='mr'?'comment':'message',key:'update',body}
    ]}
  }))
  data('mr','之前');data('cr','之前')
  let project:Project={id:'thread',name:'示例',reviews:[await watch('mr'),await watch('cr')]}
  const check=()=>checkReviews(project,read,()=>false,()=>{})
  event('task_started','1')
  await check()
  data('mr','新行评');data('cr','新总评')
  await check()
  assert.equal(calls(),'')
  event('task_complete','1',{last_agent_message:'已收尾'})
  await check()
  const initial=calls()
  assert.match(initial,/queue --thread thread/)
  assert.match(initial,/新行评/)
  assert.match(initial,/新总评/)
  assert.doesNotMatch(initial,/vote-|旧建议/)
  assert.equal(initial.split('queue --thread').length,2)
  assert.match(project.reviews![0].status,/入队，唤起失败/)
  project=JSON.parse(JSON.stringify(project))
  await check()
  const marker=project.reviews![0].marker
  assert.ok(marker)
  event('task_started','2',{turn_attribution:{turn_trigger:'queue'}})
  event('user_message','2',{message:marker+' 收到评审'})
  await check()
  assert.match(project.reviews![0].status,/已接收/)
  event('task_complete','2',{last_agent_message:'已处理'})
  await check()
  assert.equal(project.reviews![0].status,'原会话已回复')
  await check()
  assert.equal(calls(),initial)
  data('mr','已关闭的反馈','merged')
  await check()
  assert.equal(calls(),initial)
  project.reviews![0].afterMerge='核验迁移结果'
  data('mr','旧反馈','merged','discovery')
  await check()
  assert.equal(calls(),initial)
  data('mr','旧反馈','merged')
  data('cr','修订后的建议')
  await check()
  assert.match(calls().slice(initial.length),/修订后的建议/)
  assert.match(calls().slice(initial.length),/核验迁移结果/)
  assert.doesNotMatch(calls().slice(initial.length),/旧反馈/)
})

test('只接受明确的未来时间和原因，有新回合时撤下旧复查',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'due-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const log=join(dir,'session')
  writeFileSync(log,'')
  const s=await readSession(log)()
  s.turn='original'
  s.state='本轮已结束'
  for(const text of ['过会再看','2099-01-01T10:00 没有时区','2099-01-01T12:00:00Z','2020-01-01T12:00:00Z 已过期']){
    s.result='【复查】'+text
    assert.equal(checkpoint(s),undefined)
  }
  s.result='【等待外部】已约好采样窗口。\n【复查】2099-01-01T12:00:00+08:00 核验报告'
  const p:Project={name:'示例',id:'thread',checkpoint:checkpoint(s)}
  assert.equal(p.checkpoint?.reason,'核验报告')
  const check=()=>checkDue(p,async()=>s,()=>false,()=>assert.fail('不应发送'),()=>assert.fail('不应唤起'))
  await check()
  assert.equal(p.checkpoint?.sent,undefined)
  s.turn='new'
  await check()
  assert.equal(p.checkpoint,undefined)
})
