import { strict as assert } from 'node:assert'
import { test } from 'node:test'
import { appendFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { readSession } from './pmc.ts'
import { checkpoint, remember } from './followups.ts'
import { checkDue, type Project } from './reviews.ts'

test('独立事项按主题更新，普通进展不清除等待，同名解决不影响其他事项', () => {
  const p: Project = { id: 'local', name: '筹备' }
  const update = (turn: string, result: string) => remember(p, { turn, result })
  update('a', '【需要你】场地｜确认场地 A\n【复查】2099-02-01T12:00:00+08:00 报名｜汇总人数')
  update('b', '【无需你】已完成另一项交付。')
  update('c', '【需要你】场地｜确认备选场地 B')
  assert.equal(p.followups?.length, 2)
  assert.equal(p.followups?.find((x) => x.topic === '场地')?.reason, '确认备选场地 B')
  update('d', '【复查】无时区 报名｜无效\n【复查】2020-01-01T00:00:00Z 报名｜已过期')
  assert.equal(p.followups?.find((x) => x.topic === '报名')?.reason, '汇总人数')
  const example = '~~~\n【已结】场地\n【复查】2099-02-01T00:00:00Z 不采纳\n~~~'
  update('e', example)
  assert.equal(checkpoint({ turn: 'e', result: example }), undefined)
  update('f', '【已结】报名')
  assert.deepEqual(
    p.followups?.map((x) => x.topic),
    ['场地']
  )
})

test('原会话做完其他事再收到到期复查，重启合批一次，未到期和需用户决定的事项保持原样', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-follow-'))
  const path = process.env.PATH
  t.after(() => {
    process.env.PATH = path
    rmSync(dir, { recursive: true, force: true })
  })
  process.env.PATH = dir + ':' + path
  const calls = join(dir, 'queue')
  writeFileSync(calls, '')
  writeFileSync(join(dir, 'codex'), '#!/bin/sh\necho "$@" >> "' + calls + '"\n', { mode: 0o700 })
  const log = join(dir, 'session')
  const read = readSession(log)
  const event = (type: string, turn_id: string, fields = {}) =>
    appendFileSync(log, JSON.stringify({ type: 'event_msg', payload: { type, turn_id, ...fields } }) + '\n')
  let p: Project = { id: 'original', name: '活动安排' }
  remember(
    p,
    {
      turn: 'one',
      result: [
        '【需要你】封面｜选定设计',
        '【复查】2025-01-01T12:00:00Z 会议室｜查预订结果',
        '【复查】2025-01-01T12:00:00Z 资料｜查印刷回执',
        '【复查】2099-01-01T12:00:00Z 报名｜远期任务'
      ].join('\n')
    },
    Date.parse('2024-01-01')
  )
  const check = (busy = false) =>
    checkDue(
      p,
      read,
      () => busy,
      () => {},
      () => assert.fail('无需恢复')
    )
  event('task_started', 'two')
  await check()
  event('turn_aborted', 'two')
  await check()
  assert.match(p.followups![1].status, /原回合中断/)
  event('task_started', 'second-attempt')
  event('task_complete', 'second-attempt', { last_agent_message: '清单已交付' })
  await check(true)
  assert.equal(readFileSync(calls, 'utf8'), '')
  p = JSON.parse(JSON.stringify(p))
  await check()
  const sent = readFileSync(calls, 'utf8')
  assert.match(sent, /queue --thread original/)
  assert.match(sent, /查预订结果/)
  assert.match(sent, /查印刷回执/)
  assert.doesNotMatch(sent, /选定设计|远期任务/)
  assert.equal(sent.split('queue --thread').length, 2)
  const marker = p.followups![1].marker
  assert.ok(marker)
  p = JSON.parse(JSON.stringify(p))
  await check()
  event('task_started', 'three', { turn_attribution: { turn_trigger: 'queue' } })
  event('user_message', 'three', { message: marker + ' 到期复查' })
  event('task_complete', 'three', { last_agent_message: '【复查】2099-02-01T12:00:00Z 自循环｜忽略' })
  await check()
  await check()
  assert.equal(p.followups!.length, 4)
  assert.equal(p.followups!.filter((f) => f.status === '原会话已回复').length, 2)
  assert.equal(readFileSync(calls, 'utf8'), sent)
})

test('外部等待、用户决定和复查可按同一主题转换，自动回复不能自行续约', () => {
  const p: Project = { id: 'local', name: '示例' }
  remember(p, { turn: 'a', result: '【等待外部】确认｜等场地方报价\n【等待外部】名单｜等报名结束' })
  remember(p, { turn: 'b', result: '【无需你】已完成其他交付' })
  const restored: Project = JSON.parse(JSON.stringify(p))
  remember(
    restored,
    {
      turn: 'c',
      result: '【需要你】确认｜等场地方报价\n【已结】名单\n【复查】2099-12-01T00:00:00Z 新增｜禁止'
    },
    Date.now(),
    false
  )
  assert.deepEqual(
    restored.followups?.map((x) => [x.topic, x.status]),
    [['确认', '需要你']]
  )
  remember(restored, { turn: 'd', result: '【复查】2099-12-01T00:00:00Z 确认｜核实合同' })
  assert.ok(restored.followups?.[0].at)
})

test('命令无法启动时明确记为未发送，不反复重试', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-no-cli-'))
  const path = process.env.PATH
  t.after(() => {
    process.env.PATH = path
    rmSync(dir, { recursive: true, force: true })
  })
  process.env.PATH = dir
  const log = join(dir, 'log')
  writeFileSync(log, '')
  const s = await readSession(log)()
  s.turn = 't'
  s.phase = 'completed'
  const p: Project = {
    id: 'local',
    name: '项目',
    checkpoint: { at: 1, turn: 't', reason: '核实', status: '' }
  }
  const check = () =>
    checkDue(
      p,
      async () => s,
      () => false,
      () => {},
      () => assert.fail('不应恢复')
    )
  await check()
  assert.equal(p.checkpoint?.delivery, 'failed')
  assert.match(p.checkpoint!.status, /未发送/)
  writeFileSync(join(dir, 'codex'), '#!/bin/sh\nexit 0\n', { mode: 0o700 })
  await check()
  assert.equal(p.checkpoint?.delivery, 'failed')
})
