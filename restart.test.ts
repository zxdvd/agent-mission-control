import {testToken,authenticatedFetch as fetch,readProjects,writeProjects} from './test-state.ts'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { appendFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { goalKey } from './pmc.ts'
import { describe } from './ui/model.ts'
import type { ProjectView } from './web.ts'

test('服务中断后只补收托管回合一次，暂停和中断均可继续，原目标未被替换', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-resume-'))
  const id = randomUUID()
  mkdirSync(join(root, 'sessions'))
  const log = join(root, 'sessions', 'rollout-test-' + id + '.jsonl')
  const add = (turn_id: string, type: string, extra = {}) =>
    appendFileSync(log, JSON.stringify({ type: 'event_msg', payload: { turn_id, type, ...extra } }) + '\n')
  const put = (file: string, text: string) => writeFileSync(join(root, file), text)
  const goal = { threadId: id, objective: '确认出席并交付名单', createdAt: 6 }
  add('first', 'thread_goal_updated', { goal: { ...goal, status: 'active' } })
  add('first', 'task_started', { turn_attribution: { turn_trigger: 'goal' } })
  add('first', 'task_complete', {
    last_agent_message: '【需要你】日期｜确认哪天出席\n【复查】2099-04-03T00:00:00Z 报名｜核对人数'
  })
  add('offline', 'task_started', { turn_attribution: { turn_trigger: 'goal' } })
  add('offline', 'task_complete', { last_agent_message: '【需要你】材料｜确认最终版本' })
  add('other', 'task_started')
  add('other', 'task_complete', { last_agent_message: '【已结】日期\n【需要你】未托管｜不应导入' })
  add('last', 'task_started', { turn_attribution: { turn_trigger: 'goal' } })
  add('last', 'turn_aborted')
  writeProjects(root,
    JSON.stringify([
      { id, name: '筹备', managedGoal: goalKey(goal), awaiting: [{ turn: 'first' }, { turn: 'last' }] }
    ])
  )
  put('status', 'paused')
  put('calls', '')
  writeFileSync(
    join(root, 'codex'),
    `#!${process.execPath}
const fs=process.getBuiltinModule('node:fs'),root=process.env.PMC_DIR+'/'
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {method,id,params}=JSON.parse(line)
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='initialized')return
  const status=fs.readFileSync(root+'status','utf8')
  const goal={...${JSON.stringify(goal)},status,tokenBudget:1000,tokensUsed:100}
  if(status==='changed') {goal.createdAt++;goal.status='paused'}
  if(method==='thread/goal/get')return reply({goal})
  if(method==='thread/turns/list')return reply({data:[{id:'last',status:'interrupted'}]})
  if(method==='thread/queue/list')return reply({data:[],nextCursor:null})
  fs.appendFileSync(root+'calls',JSON.stringify({method,params})+'\\n')
  if(method==='thread/resume')return reply({thread:{id:params.threadId,status:{type:'idle'}}})
  if(method==='thread/goal/set')return reply({goal:{...goal,status:'active'}})
  process.exit(1)
})`,
    { mode: 0o700 }
  )
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const calls = () =>
    readFileSync(join(root, 'calls'), 'utf8')
      .trim()
      .split('\n')
      .filter(Boolean)
      .map((line) => JSON.parse(line))
  for (const status of ['paused', 'active']) {
    put('status', status)
    put('calls', '')
    const proc = spawn(process.execPath, [join(import.meta.dirname, 'web.ts')], {
      env: { PATH: root, CODEX_HOME: root, PMC_DIR: root, PMC_TOKEN:testToken,PORT: '0' }
    })
    try {
      const [line] = await once(proc.stdout, 'data')
      const url = line.toString().trim().split(' ').at(-1) + '/api'
      const post = (body: object) =>
        fetch(url, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ id, ...body })
        })
      const state = ((await (await fetch(url)).json()) as ProjectView[])[0]
      assert.equal(state.canResume, true)
      assert.equal(describe(state).kind, status === 'paused' ? 'paused' : 'interrupted')
      assert.deepEqual(
        state.followups?.map((f) => f.topic),
        status === 'paused' ? ['日期', '报名', '材料'] : ['报名', '材料']
      )
      assert.equal(JSON.parse(readProjects(root))[0].awaiting, undefined)
      if (status === 'paused') assert.ok((await post({ action: 'dismiss', topic: '日期', turn: 'first' })).ok)
      assert.equal((await post({ action: 'resume', turn: 'old', status })).status, 400)
      put('status', 'changed')
      assert.equal((await post({ action: 'resume', turn: 'last', status })).status, 400)
      assert.deepEqual(calls(), [])
      put('status', status)
      assert.ok((await post({ action: 'resume', turn: 'last', status })).ok)
      assert.deepEqual(
        calls().map((c) => c.method),
        status === 'active' ? ['thread/resume'] : ['thread/resume', 'thread/goal/set']
      )
      if (status === 'paused')
        assert.deepEqual(calls()[1].params, { threadId: id, origin: 'user', status: 'active' })
    } finally {
      proc.kill()
      await once(proc, 'exit')
    }
  }
})
