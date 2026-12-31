import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'
import { routines } from './routines.mjs'

const at = (min = 0) => new Date(Date.UTC(2026, 11, 31) + min * 60000).toISOString()
const routine = { id: 'daily', project: 'Portal', goal: 'schedule', title: '性能核查', owner: '原定时' }
const task = { ...routine, goal: 'task', id: 'task' }
const evt = (id, kind, n, fields = {}) => ({ id, kind, at: at(n), ref: routine.id, ...fields })
const inventory = (events, work = [routine], min = 0) =>
  routines(replay({ schema: 1, work, events, asOf: at(min) }))

test('外部执行回执按结束时刻归属，晚到前不可见，未预登记也不会遮住下一轮', () => {
  const run = evt('source-run', 'run', -10, {
    for: 'original-slot',
    observed: { scheduledAt: at(-12), startedAt: at(-11) },
    seenAt: at(-2),
    result: 'failed',
    note: '模型已下线',
  })
  const events = [
    evt('previous', 'scheduled', -31, { startAt: at(-30) }),
    evt('ok', 'run', -28, { for: 'previous', result: 'ok' }),
    run,
    evt('next', 'scheduled', -3, { startAt: at(20) }),
  ]
  assert.equal(inventory(events, [routine], -3)[0].run.id, 'ok')
  const [row] = inventory([...events, run].reverse())
  assert.equal(row.run.id, run.id)
  assert.equal(row.rounds, 2)
  assert.equal(row.failed, 1)
  assert.equal(row.production, '')
  assert.equal(row.item.nextPlan.id, 'next')
  assert.equal(row.item.inFlightPlans, undefined)
  assert.ok(row.attention)
  assert.match(row.item.detail, /1 次执行失败/)
  const retry = evt('retry', 'run', -1, { for: run.for, retryOf: run.id, result: 'ok' })
  const [resolved] = inventory([...events, retry])
  assert.equal(resolved.failed, 0)
  assert.equal(resolved.rounds, 2)
  assert.equal(resolved.recent[0].retries, 1)
  assert.equal(inventory([{ ...run, observed: undefined }])[0].rounds, 0)
  assert.throws(() => inventory([{ ...run, seenAt: undefined }]), /seenAt/)
  assert.throws(() => inventory([{ ...run, for: run.id }]), /独立/)
  for (const change of [{ startedAt: at(-8) }, { scheduledAt: at(-10) }, { startedAt: undefined }])
    assert.throws(() => inventory([{ ...run, observed: { ...run.observed, ...change } }]))
  const conflict = evt(run.for, 'scheduled', -15, { startAt: at(-13) })
  assert.equal(inventory([run, conflict])[0].rounds, 0)
})

test('每个长期目标只占一行，完成一轮不结束委托。单次复查、MR 跟进和观察不混入', () => {
  const work = [
    routine,
    task,
    { ...task, id: 'improve', exploreUntil: '不再有有效样本' },
    { ...task, id: 'conditional' },
    { ...routine, id: 'review', goal: 'test', env: 'staging' },
    { ...routine, id: 'watch', goal: 'watch', rev: 'main' },
    { ...routine, id: 'sameTitle' },
  ]
  const events = [
    evt('a', 'scheduled', -12, { due: at(-8) }),
    evt('b', 'run', -9, { for: 'a', result: 'ok', note: '没有足够样本' }),
    evt('c', 'started', -5, { ref: task.id, note: '已接手' }),
    evt('d', 'listening', -3, { ref: task.id, checkAt: at(4), note: '仅一次' }),
    evt('e', 'routine', -5, { ref: 'conditional', action: 'describe', cadence: '生产超时时' }),
    evt('f', 'result', -4, { ref: 'improve', note: '已达到停止条件' }),
  ]
  const rows = inventory(events, work)
  assert.deepEqual(
    rows
      .filter((r) => !r.finished)
      .map((r) => r.item.id)
      .sort(),
    ['conditional', 'daily', 'sameTitle'],
  )
  assert.equal(rows.find((r) => r.finished).item.id, 'improve')
  const r = rows.find((r) => r.item.id === 'daily')
  assert.equal(r.run.note, '没有足够样本')
  assert.equal(r.missing, true)
  assert.equal(r.production, '')
  assert.equal(inventory(events, work, -6).find((r) => r.item.id === 'improve').finished, false)
})

test('回执、复核和交付独立，滚动七天内按计划、事项及凭据去重，晚到和无效记录不刷新产出', () => {
  const week = 7 * 1440
  const artifact = { artifact: 'mr', item: task.id, note: '查询缓存' }
  const link = { artifact: 'report', evidenceUrl: 'https://example.invalid/report', note: '性能对照' }
  const events = [
    evt('a', 'scheduled', -week - 10, { due: at(-week + 30) }),
    evt('b', 'run', -week + 5, { for: 'a', result: 'failed' }),
    evt('c', 'run', -week + 10, { for: 'a', retryOf: 'b', result: 'ok' }),
    evt('d', 'scheduled', -300, { due: at(-60) }),
    evt('e', 'run', -100, { for: 'd', result: 'failed', note: '快照失败' }),
    evt('f', 'started', -90, { for: 'e', note: '复核' }),
    evt('g', 'result', -80, { for: 'e', note: '只查完增量部分' }),
    evt('h', 'run', -60, { for: 'wrong', result: 'ok' }),
    evt('old', 'output', -week, { ...link, evidenceUrl: 'https://example.invalid/old', seenAt: at(-2) }),
    evt('future', 'output', -80, { ...link, evidenceUrl: 'https://example.invalid/future', seenAt: at(1) }),
    evt('o1', 'output', -110, artifact),
    evt('o2', 'output', -80, artifact),
    evt('o3', 'output', -75, link),
    evt('o4', 'output', -45, link),
    evt('next', 'scheduled', -50, { due: at(80) }),
  ]
  const [row] = inventory(events, [routine, task])
  assert.equal(row.rounds, 2)
  assert.equal(row.failed, 1)
  assert.equal(row.run.id, 'e')
  assert.equal(row.result.note, '只查完增量部分')
  assert.equal(row.recent[1].retries, 1)
  assert.equal(row.item.nextPlan.due, at(80))
  assert.equal(row.production, '1 MR · 1 报告')
  assert.deepEqual(row.item.related, [task.id])
  assert.deepEqual(row, inventory([...events].reverse().concat(events[3]), [routine, task])[0])
  const [later] = inventory(events, [routine, task], week)
  assert.equal(later.rounds, 0)
  assert.equal(later.production, '')
  assert.equal(later.run.id, 'e')
  assert.equal(later.item.overduePlan.id, 'next')
})

test('调整约定不算执行，外部暂停与本机暂停互不覆盖，仍显示在途结果和停止后的越界运行', () => {
  const events = [
    evt('plan', 'scheduled', -80, { startAt: at(-60) }),
    evt('start', 'started', -60, { for: 'plan', note: '正在查样本' }),
    evt('terms', 'routine', -53, { action: 'describe', cadence: '工作日低峰', source: 'DSH' }),
    evt('hold', 'routine', -50, { action: 'pause' }),
    evt('off', 'routine', -45, { action: 'external', state: 'paused' }),
    evt('resume', 'routine', -40, { action: 'resume', for: 'hold' }),
    evt('finish', 'run', -35, { for: 'plan', result: 'ok' }),
    evt('on', 'routine', -30, { action: 'external', state: 'enabled' }),
    evt('hold2', 'routine', -29, { action: 'pause' }),
    evt('stale', 'routine', -27, { action: 'resume', for: 'hold' }),
    evt('stop', 'stop', -19, { note: '结束' }),
    evt('ack', 'stopped', -18, { for: 'stop' }),
    evt('new', 'scheduled', -16, { due: at(-8) }),
    evt('post', 'run', -10, { for: 'new', result: 'ok' }),
  ]
  const view = (min) => inventory(events, [routine], min)[0]
  assert.equal(view(-41).item.lastEvidenceAt, at(-60))
  assert.equal(view(-41).started.id, 'start')
  assert.equal(view(-38).paused, true)
  assert.equal(view(-34).run.id, 'finish')
  assert.equal(view(-30).paused, false)
  assert.equal(view(-25).item.routine.pause.id, 'hold2')
  assert.equal(view(-17).finished, true)
  assert.equal(view(0).attention, true)
  assert.equal(view(0).item.status, 'risk')
  assert.equal(view(0).rounds, 1)
})

test('不能用无依据产出、错误关联或假开关填满清单', () => {
  const artifact = { artifact: 'cr', note: 'CR 45' }
  for (const e of [
    evt('a', 'output', -2, artifact),
    evt('b', 'output', -2, { ...artifact, item: 'unknown' }),
    evt('c', 'output', -2, { ...artifact, item: routine.id }),
    evt('d', 'routine', -1, { action: 'external', state: 'ok' }),
    evt('e', 'routine', -1, { action: 'describe', cadence: ' ' }),
    evt('f', 'routine', -1, { action: 'resume' }),
  ])
    assert.throws(() => inventory([e]))
})
