import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

const at = (day) => new Date(Date.UTC(2026, 0, 2) + day * 86400000).toISOString()
const w = (goal, extra = {}) => ({
  id: 'work',
  project: 'Atlas',
  owner: '原会话',
  title: '跟进',
  goal,
  ...extra,
})
const event = (day, kind, extra = {}, id = 'e' + day) => ({ ref: 'work', id, at: at(day), kind, ...extra })
const check = (work, events, day = 12) => replay({ schema: 1, work: [work], events, asOf: at(day) }).items[0]

test('已接手但七天没回报列为待核对。旧通知和无效证据不能把时间刷新', () => {
  const work = w('analysis')
  const events = [
    event(0, 'comment', { note: '待处理' }),
    event(1, 'started', { for: 'e0', note: '已在核对' }),
    event(7, 'started', { for: 'e0', note: '重复回执' }),
    event(8, 'delivery', { for: 'e0', state: 'queued' }),
  ]
  assert.equal(check(work, events, 7).silentDays, undefined)
  const stale = check(work, events, 9)
  assert.equal(stale.silentDays, 8)
  assert.equal(stale.lastEvidenceAt, at(1))
  assert.match(stale.next, /不重复派工/)
  assert.equal(stale.status, 'active')
  events.push(event(10, 'resolved', { for: 'e0', note: '已有分析' }))
  assert.equal(check(work, events).silentDays, undefined)
  assert.equal(check(work, events).status, 'done')
})

test('登记等待后不算失去回音，实际接手再计时', () => {
  const events = [event(0, 'started', { note: '复查中' }), event(1, 'listening', { note: '交由原 CI 回调' })]
  assert.equal(check(w('task'), events).status, 'wait')
  events.push(event(11, 'started', { note: '重新接手' }))
  assert.equal(check(w('task'), events).status, 'active')
  assert.equal(check(w('task'), events).silentDays, undefined)
})

test('已有工作回报最新进展和等待条件，交付之前能看出谁仍在推进', () => {
  const work = w('follow')
  const events = [
    event(1, 'started', { note: '原执行者开始核查' }),
    event(3, 'started', { note: '实测已有凭据，正整理报告' }),
    event(2, 'started', { note: '迟报的前一步', seenAt: at(4) }),
  ]
  const current = check(work, events, 5)
  assert.equal(current.status, 'active')
  assert.equal(current.detail, events[1].note)
  assert.equal(check(work, events).silentDays, 9)
  events.push(event(5, 'listening', { note: '等原发布方确认线上版本' }))
  const waiting = check(work, events)
  assert.equal(waiting.status, 'wait')
  assert.equal(waiting.detail, events[3].note)
  assert.equal(waiting.silentDays, undefined)
  events.push(event(6, 'offline'))
  assert.equal(check(work, events).status, 'gap')
  events.push(event(7, 'result', { note: '原负责人交付本次报告' }))
  assert.equal(check(work, events).status, 'done')
  assert.equal(check(work, events).detail, events[5].note)
})

test('一次成功只覆盖当轮。明确的下一次日期和逾期回执分别可查', () => {
  const work = w('schedule')
  const events = [event(0, 'scheduled', { due: at(1) }), event(1, 'run', { result: 'ok', for: 'e0' })]
  assert.match(check(work, events).detail, /后续计划未登记/)
  events.push(event(1, 'scheduled', { due: at(2) }, 'next'))
  assert.equal(check(work, events, 1).nextPlan.id, 'next')
  assert.equal(check(work, events, 12).status, 'gap')
})

const sample = (n, result, extra = {}) =>
  event(n, 'sample', {
    rev: 'new',
    env: 'production',
    requests: 100,
    window: 'w' + n,
    complete: true,
    result,
    ...extra,
  })
const watch = w('watch', { rev: 'new', windows: 2 })
const recheck = (n, extra = {}) =>
  event(n, 'recheck', { for: 'e2', rev: 'new', note: '上游已回退，重新留样', ...extra })

test('复验再次异常时保留上轮交付和处置依据，不能借它关闭新异常', () => {
  const events = [
    sample(2, 'issue'),
    event(3, 'result', { for: 'e2', note: '已交付 MR 7' }),
    recheck(4),
    sample(5, 'issue'),
    event(6, 'delivery', { for: 'e5', state: 'resume_failed' }),
  ]
  assert.equal(check(watch, events, 5).incident, 'e5')
  const failed = check(watch, events)
  assert.equal(failed.status, 'gap')
  assert.match(failed.detail, /未能恢复/)
  assert.match(failed.detail, /上轮.*已交付 MR 7.*上游已回退/)
  assert.equal(failed.incident, undefined)
  events.push(event(7, 'started', { for: 'e5', note: '复验排查' }))
  assert.equal(check(watch, events).status, 'active')
  assert.match(check(watch, events).detail, /上轮.*已交付 MR 7/)
  events.push(event(8, 'recheck', { for: 'e5', rev: 'new', note: '完成第二次处置' }))
  assert.doesNotMatch(check(watch, events).detail, /已交付 MR 7/)
})

test('投递故障和断线不改变已有交付及其时间', () => {
  const item = check(w('task'), [
    event(1, 'result', { note: '测试报告已交付' }),
    event(2, 'delivery', { for: 'work', state: 'resume_failed' }),
    event(3, 'offline'),
  ])
  assert.equal(item.status, 'done')
  assert.equal(item.detail, '测试报告已交付')
  assert.equal(item.lastEvidenceAt, at(1))
})

test('已知异常必须在处置后重新取样。空时段、旧时段和错版本不累计', () => {
  const events = [
    event(0, 'listening'),
    sample(1, 'ok'),
    sample(2, 'issue'),
    sample(3, 'ok'),
    event(4, 'result', { note: '已找到原因', for: 'e2' }),
  ]
  assert.equal(check(watch, events).status, 'gap')
  events.push(
    recheck(5),
    sample(6, 'ok', { requests: 0 }),
    sample(7, 'ok', { rev: 'old' }),
    sample(8, 'ok', { window: 'w1' }),
    sample(9, 'ok', { complete: false }),
    sample(10, 'ok'),
  )
  assert.equal(check(watch, events).status, 'wait')
  assert.match(check(watch, events).detail, /复验.*1 \/ 2/)
  events.push(sample(11, 'ok'))
  assert.equal(check(watch, events).status, 'done')
  events.push(sample(12, 'issue'))
  assert.equal(check(watch, events).incident, 'e12')
})

test('不能以旧异常、不可见的异常或错版作为复验依据', () => {
  for (const e of [recheck(4, { rev: 'old' }), recheck(4, { for: 'e1' }), recheck(3)]) {
    const events = [
      sample(1, 'issue'),
      { ...sample(2, 'issue'), seenAt: at(4) },
      e,
      sample(7, 'ok'),
      sample(8, 'ok'),
    ]
    assert.notEqual(check(watch, events).status, 'done')
  }
})
