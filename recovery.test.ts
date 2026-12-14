import {testToken,authenticatedFetch as fetch,readProjects,writeProjects} from './test-state.ts'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { recoveryRequest } from './followups.ts'
import { goalKey } from './pmc.ts'
import type { Project } from './reviews.ts'

const directive = '【恢复目标】收到审定稿｜复核后交付'
test('负责人明确给出解除依据和剩余工作才能请求恢复', () => {
  const parse = (result: string) => recoveryRequest({ turn: 'reply', result }, '用户反馈')
  assert.equal(parse('【无需你】已经交付。'), undefined)
  assert.equal(parse('【恢复目标】请继续'), undefined)
  assert.equal(parse('~~~\n' + directive + '\n~~~'), undefined)
  assert.equal(parse('> ' + directive), undefined)
  assert.equal(parse('【无需你】审定稿已到。\n' + directive)?.reason, '收到审定稿 · 复核后交付')
})

test('离线回执只恢复同一托管目标一次，保留暂停、已换目标和排队中的工作', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-recover-'))
  mkdirSync(join(root, 'sessions'))
  const cases = ['ok', 'paused', 'changed', 'queued', 'stale', 'unmanaged', 'unknown', 'done', 'old']
  const projects = cases.map((name) => {
    const id = randomUUID()
    const goal = { threadId: id, objective: '交付文稿', createdAt: 1 }
    const key = goalKey(goal)
    const marker = '[PMC-check-a1]'
    const events: object[] = [
      { type: 'thread_goal_updated', goal: { ...goal, status: 'active' } },
      {
        type: 'task_started',
        turn_id: 'reply',
        turn_attribution: { turn_trigger: name === 'unknown' ? '' : 'queue' }
      },
      { type: 'user_message', turn_id: 'reply', message: marker + ' 到期复查' },
      {
        type: 'task_complete',
        turn_id: 'reply',
        last_agent_message: name === 'done' ? '【无需你】已交付' : directive
      }
    ]
    if (name === 'old')
      events.push(
        { type: 'task_started', turn_id: 'other' },
        { type: 'task_complete', turn_id: 'other', last_agent_message: '新进展' }
      )
    writeFileSync(
      join(root, 'sessions', 'rollout-test-' + id + '.jsonl'),
      events.map((payload) => JSON.stringify({ type: 'event_msg', payload })).join('\n') + '\n'
    )
    writeFileSync(join(root, id), JSON.stringify({ name, goal: { ...goal, status: 'blocked' } }))
    return {
      id,
      name,
      managedGoal: name === 'unmanaged' ? undefined : key,
      followups: [{topic:name,
        turn: 'first',
        reason: '核对',
        at: 1,
        sent: true,
        status: '已入队',
        marker,
        blockedGoal: key
      }]
    }
  })
  writeProjects(root, JSON.stringify(projects))
  writeFileSync(join(root, 'calls'), '')
  writeFileSync(
    join(root, 'codex'),
    `#!${process.execPath}
const fs=process.getBuiltinModule('node:fs'),root=process.env.PMC_DIR+'/'
let reads=0
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {method,id,params}=JSON.parse(line)
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='initialized')return
  const {threadId}=params
  const {name,goal}=JSON.parse(fs.readFileSync(root+threadId))
  if(method==='thread/goal/get'){
    if(name==='paused'&&reads++)goal.status='paused'
    if(name==='changed')goal.createdAt++
    return reply({goal})
  }
  if(method==='thread/queue/list')return reply({data:name==='queued'?[{}]:[],nextCursor:null})
  if(method==='thread/resume')return reply({thread:{id:threadId,status:{type:'idle'}}})
  if(method==='thread/turns/list')return reply({data:[{id:name==='stale'?'new':'reply',status:'completed'}]})
  fs.appendFileSync(root+'calls',JSON.stringify({method,params})+'\\n')
  if(method!=='thread/goal/set')process.exit(1)
  const notify=(method,data)=>console.log(JSON.stringify({method,params:{threadId,...data}}))
  const turn={id:'resumed',status:'completed'}
  reply({goal:{...goal,status:'active'}})
  notify('turn/started',{turn})
  notify('thread/goal/updated',{goal:{...goal,status:'complete'}})
  notify('turn/completed',{turn})
})`,
    { mode: 0o700 }
  )
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const read = () => JSON.parse(readProjects(root)) as Project[]
  for (let attempt = 0; attempt < 2; attempt++) {
    const proc = spawn(process.execPath, [join(import.meta.dirname, 'web.ts')], {
      env: { PATH: root, CODEX_HOME: root, PMC_DIR: root, PMC_TOKEN:testToken,PORT: '0' }
    })
    try {
      const [line] = await once(proc.stdout, 'data')
      for (let i = 0; i < 200; i++) {
        const rows = read()
        if (
          rows.every((p) => !p.followups?.some(w=>w.marker)) &&
          rows.filter((p) => p.recovery?.state === 'failed').length === 4 &&
          rows[0].recovery?.startedTurn
        )
          break
        await new Promise((resolve) => setTimeout(resolve, 25))
      }
      const rows = read()
      assert.equal(rows[0].recovery?.startedTurn, 'resumed')
      assert.equal(rows[0].recovery?.source, '到期复查')
      for (const p of rows.slice(1, 5)) assert.equal(p.recovery?.state, 'failed', p.name)
      for (const p of rows.slice(5)) assert.equal(p.recovery, undefined, p.name)
      const url = line.toString().trim().split(' ').at(-1) + '/api'
      assert.equal(
        (
          await fetch(url, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ action: 'check', id: projects[0].id })
          })
        ).status,
        200
      )
      const calls = readFileSync(join(root, 'calls'), 'utf8')
        .trim()
        .split('\n')
        .map((line) => JSON.parse(line))
      assert.deepEqual(calls, [
        {
          method: 'thread/goal/set',
          params: { threadId: projects[0].id, status: 'active', origin: 'automatic' }
        }
      ])
    } finally {
      proc.kill()
      await once(proc, 'exit')
    }
  }
})
