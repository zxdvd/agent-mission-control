// Offline histories only. These fixtures neither register jobs nor contact DSH.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

// Relative to 22:00 in Shanghai. The scheduler's receipt is due by 22:15.
const time = (minute) => new Date(Date.UTC(2026, 11, 21, 14, minute)).toISOString()
const task = { project: 'Harbor 性能', owner: '原 DSH 调度器', goal: 'schedule' }
const work = [
  { ...task, id: 'regular', title: '晚间 P99 采样' },
  {
    ...task,
    id: 'incident',
    title: '慢请求现场留样',
    owner: '原监控通道',
    goal: 'watch',
    rev: 'webV2',
    windows: 2,
  },
]
const signal = (id, kind, minute, extra) => ({ id, ref: 'regular', kind, at: time(minute), ...extra })
const plan = signal('tonight', 'scheduled', -60, { due: time(15) })
const tomorrow = signal('tomorrow', 'scheduled', 20, { due: time(1455) })
const run = signal('run1', 'run', 5, { for: 'tonight', result: 'ok' })
const pause = signal('cancel1', 'stop', -30, { note: '跳过例行采样，保留现场留样' })
const paused = signal('ack1', 'stopped', -20, { for: pause.id })
const wire = signal('wire', 'listening', -40, { ref: 'incident' })
const sample = (id, minute, extra) =>
  signal(id, 'sample', minute, {
    ref: 'incident',
    rev: 'webV2',
    env: 'production',
    window: id,
    requests: 17,
    complete: true,
    result: 'ok',
    ...extra,
  })

function read(events, minute = 45) {
  const result = replay({ schema: 1, work, events, asOf: time(minute) })
  const item = (id) => result.items.find((i) => i.id === id)
  assert.equal(result.stats.ask, 0, '原负责人应核对运行证据，无需用户逐条决定')
  return { regular: item('regular'), incident: item('incident'), ...result }
}

test('三轮失败分别核对。前轮已有交付、中间恢复失败、最新一轮仍可交给原会话', () => {
  const events = [0, 1, 2].flatMap((n) => [
    signal('plan' + n, 'scheduled', 10 * n, { due: time(10 * n + 5) }),
    signal('failure' + n, 'run', 10 * n + 1, { for: 'plan' + n, result: 'failed' }),
  ])
  events.push(
    signal('first', 'result', 4, { for: 'failure0', note: '交付 MR 7' }),
    signal('lost', 'delivery', 12, { for: 'failure1', state: 'resume_failed' }),
  )
  const item = read(events).regular
  assert.equal(item.incident, 'failure2')
  assert.match(item.detail, /failure0[^。]*交付 MR 7/)
  assert.match(item.detail, /failure1[^。]*未能恢复/)
  assert.deepEqual(read([events[0], ...events].reverse()).regular, item)
  events.push(signal('pending', 'delivery', 22, { for: 'failure2', state: 'queued' }))
  const pending = read(events).regular
  assert.equal(pending.status, 'gap')
  assert.equal(pending.incident, undefined)
  assert.match(pending.detail, /failure1[^。]*未能恢复/)
  assert.match(pending.detail, /failure2[^。]*入队/)
  assert.match(pending.detail, /交付 MR 7/)
  events.push(
    signal('third', 'result', 23, { for: 'failure2', note: '新发现' }),
    signal('second', 'result', 24, { for: 'failure1', note: '较晚的复核结论' }),
  )
  const latest = read(events).regular
  assert.match(latest.detail, /failure1[^。]*较晚的复核结论/)
  assert.doesNotMatch(latest.detail, /未能恢复/)
  assert.equal(read(events).timeline.find((e) => e.id === 'lost').state, 'resume_failed')
})

test('有登记但未到期就等，到期无结果列为待核查，迟到回执只能在实际收到后生效', () => {
  const events = [plan, { ...run, seenAt: time(29) }]
  assert.equal(read([], -61).regular.status, 'gap')
  assert.equal(read(events, 14).regular.status, 'wait')
  assert.equal(read(events, 15).regular.status, 'gap')
  assert.equal(read(events, 28).regular.status, 'gap')
  assert.equal(read(events, 29).regular.status, 'done')
})

test('同一通知重投只采信一次，无关计划的回执不能冒充当晚结果', () => {
  const copies = Array.from({ length: 80 }, (_, i) => ({ ...run, seenAt: time(6 + i) }))
  const clean = read([plan, run], 90)
  const repeated = read([...copies.reverse(), run, plan], 90)
  assert.deepEqual(repeated.items, clean.items)
  assert.deepEqual(repeated.timeline, clean.timeline)
  assert.equal(repeated.stats.duplicates, 80)
  const other = read([plan, { ...run, for: 'unrelated' }])
  assert.equal(other.regular.status, 'gap')
  assert.ok(other.timeline.find((e) => e.id === run.id).reason)
})

test('同一计划出现两个运行编号要核实，即便两次均报成功', () => {
  const extra = { ...run, id: 'run2', at: time(7) }
  assert.equal(read([plan, run, extra]).regular.status, 'gap')
  assert.equal(read([plan, run, { ...extra, result: 'failed' }]).regular.status, 'gap')
  assert.equal(read([plan, run, extra, tomorrow]).regular.status, 'gap')
  assert.equal(read([plan, { ...run, result: 'failed' }]).regular.status, 'go')
})

test('明晚的登记不能盖掉今晚的漏报，旧回执晚到只补齐对应一轮', () => {
  const events = [plan, tomorrow, { ...run, seenAt: time(35) }]
  assert.equal(read(events, 34).regular.status, 'gap')
  assert.equal(read(events, 35).regular.status, 'wait')
  assert.equal(read(events, 1455).regular.status, 'gap')
  const next = signal('runTomorrow', 'run', 1445, { for: tomorrow.id, result: 'ok' })
  assert.equal(read([...events, next], 1455).regular.status, 'done')
  assert.equal(read([plan, tomorrow, next], 1455).regular.status, 'gap')
})

test('跳过例行任务须等原端确认，同项目独立留样可以继续完成', () => {
  const stale = { ...paused, id: 'priorAck', for: 'previous' }
  const history = [plan, wire, pause, stale, { ...paused, seenAt: time(30) }, sample('p1', 1), sample('p2', 12)]
  const before = read(history, 15)
  assert.equal(before.regular.status, 'gap')
  assert.equal(before.incident.status, 'done')
  assert.equal(read(history, 30).regular.status, 'stop')
  assert.equal(read(history, 30).incident.status, 'done')
})

test('已停后仍有实际运行立即标风险，先执行后迟报不误算为重跑', () => {
  assert.equal(read([plan, pause, paused, run]).regular.status, 'risk')
  const past = { ...run, at: time(-35), seenAt: time(20) }
  assert.equal(read([plan, pause, paused, past]).regular.status, 'stop')
})

test('叫停后原端重新登记同一时段，不凭登记恢复，实际运行必须暴露风险', () => {
  const replacement = { ...plan, id: 'rescheduled', at: time(-10) }
  const history = [plan, pause, paused, replacement]
  assert.equal(read(history).regular.status, 'stop')
  assert.equal(read([...history, { ...run, for: replacement.id }]).regular.status, 'risk')
})

test('原定时运行成功不能代替生产观察，零请求、采集不全、重复时段和旧版本均不计入', () => {
  const history = [
    plan,
    run,
    wire,
    sample('first', 2),
    sample('empty', 6, { requests: 0 }),
    sample('partial', 8, { complete: false }),
    sample('same', 10, { window: 'first' }),
    sample('wrongRev', 11, { rev: 'webV1' }),
    sample('wrongEnv', 12, { env: 'staging' }),
  ]
  const current = read(history)
  assert.equal(current.regular.status, 'done')
  assert.equal(current.incident.status, 'wait')
  assert.equal(read([...history, sample('second', 20)]).incident.status, 'done')
  assert.equal(read([...history, sample('anomaly', 21, { result: 'issue' })]).incident.status, 'go')
})

const failure = { ...run, result: 'failed' }
const alarm = sample('alarm', 6, { result: 'issue' })
const check = (event, kind, minute, extra) =>
  signal(kind + minute, kind, minute, {
    ref: event.ref,
    for: event.id,
    ...extra,
  })

for (const [key, trigger, base] of [
  ['regular', failure, [plan]],
  ['incident', alarm, [wire]],
]) {
  test(trigger.kind + ' 核查只派一次，区分投递、接手、查明原因和实际验收', () => {
    const events = [...base, trigger]
    const current = () => read(events)[key]
    assert.equal(current().incident, trigger.id)
    for (const [i, state] of ['claimed', 'unknown', 'queued'].entries()) {
      events.push(check(trigger, 'delivery', 7 + i, { state }))
      assert.equal(current().status, 'gap')
      assert.equal(current().incident, undefined)
    }
    assert.match(current().detail, /已入队/)
    events.push(
      check(trigger, 'started', 10, { note: '正在对照日志' }),
      check(trigger, 'delivery', 11, { state: 'unknown' }),
    )
    assert.equal(current().status, 'active')
    assert.equal(current().incident, undefined)
    events.push(
      check(trigger, 'result', 12, { note: '上游连接超时' }),
      check(trigger, 'started', 13, { note: '迟到的接手' }),
    )
    assert.match(current().detail, /上游连接超时/)
    assert.match(current().next, /真实流量|未成功/)
    assert.equal(current().status, 'gap')
    assert.equal(current().incident, undefined)
  })

  test(trigger.kind + ' 失联或叫停不续派，重新连接不能重派已接手的核查', () => {
    const history = [...base, trigger]
    const lost = signal('lost', 'offline', 9, { ref: trigger.ref })
    const back = signal('back', 'listening', 10, { ref: trigger.ref })
    assert.equal(read([...history, lost])[key].incident, undefined)
    assert.equal(read([...history, lost, back])[key].incident, trigger.id)
    const taken = check(trigger, 'started', 8, { note: '原会话已在核查' })
    assert.equal(read([...history, taken, lost, back])[key].incident, undefined)
    assert.equal(read([...history, { ...pause, ref: trigger.ref, at: time(12) }])[key].incident, undefined)
  })
}

test('按失败计划分别核查，漏报、成功、无匹配、冲突和已停后执行均不触发', () => {
  for (const events of [
    [plan],
    [plan, run],
    [failure],
    [plan, failure, { ...run, id: 'again' }],
    [plan, pause, failure],
  ]) {
    assert.equal(read(events).regular.incident, undefined)
  }
  const second = signal('run2', 'run', 30, { for: tomorrow.id, result: 'failed' })
  const mixed = read([plan, tomorrow, second]).regular
  assert.equal(mixed.incident, second.id)
  assert.match(mixed.detail, /未收到回执/)
  const events = [plan, failure, tomorrow, second]
  assert.equal(read(events).regular.incident, second.id)
  events.push(check(second, 'delivery', 31, { state: 'queued' }))
  assert.equal(read(events).regular.incident, failure.id)
  events.push(check(failure, 'result', 32, { note: '首轮超时' }))
  assert.equal(read(events).regular.incident, undefined)
  assert.match(read(events).regular.detail, /首轮超时/)
})

test('生产告警仅采信完整且有流量的目标版本，同一构建的后续或迟到异常共用一次核查', () => {
  for (const extra of [
    { complete: false },
    { requests: 0 },
    { rev: 'old' },
    { env: 'test' },
    { result: 'ok' },
  ]) {
    assert.equal(read([wire, { ...alarm, ...extra }]).incident.incident, undefined)
  }
  const conflict = { ...alarm, id: 'other', result: 'ok' }
  assert.equal(read([alarm, conflict]).incident.incident, undefined)
  const earlier = { ...sample('earlier', 3, { result: 'issue' }), seenAt: time(14) }
  const events = [earlier, alarm, sample('again', 10, { result: 'issue' })]
  assert.equal(read(events).incident.incident, alarm.id)
  events.push(check(alarm, 'delivery', 6, { state: 'queued' }))
  assert.equal(read(events).incident.incident, undefined)
  events.push(check(alarm, 'result', 15, { note: '已定位慢接口' }), sample('more', 16, { result: 'issue' }))
  assert.equal(read(events).incident.incident, undefined)
  assert.match(read(events).incident.detail, /已定位慢接口/)
})

test('核查回执须对应有效异常，旧的计划接手记录继续有效', () => {
  const old = signal('original', 'started', 3, { for: plan.id, note: '原调度接手' })
  const misplaced = check(plan, 'result', 8, { note: '只对应计划编号' })
  const current = read([plan, old, failure, misplaced])
  assert.equal(current.regular.incident, failure.id)
  assert.equal(current.timeline.find((e) => e.id === old.id).reason, '')
  assert.ok(current.timeline.find((e) => e.id === misplaced.id).reason)
  assert.throws(() => read([plan, failure, signal('bad', 'result', 8, { note: '无异常编号' })]), /for/)
})

const skipTonight = { ...pause, for: plan.id }
const booked = { ...tomorrow, at: time(-90) }
const nextRun = signal('tomorrow-ok', 'run', 1444, { for: tomorrow.id, result: 'ok' })
const slot = ({ id, due }) => ({ id, due })

test('前夜的排查和待确认的跳过都不能盖住另一次逾期，迟到只补原轮次', () => {
  const busy = check(failure, 'started', 10, { note: '核对前夜日志' })
  const base = [plan, failure, tomorrow, busy, { ...nextRun, seenAt: time(1470) }]
  const overdue = read(base, 1456).regular
  assert.equal(overdue.status, 'gap')
  assert.deepEqual(overdue.overduePlan, slot(tomorrow))
  assert.equal(overdue.incident, undefined)
  assert.match(overdue.detail, /未收到回执.*核对前夜日志/)
  assert.match(overdue.next, /不补跑/)
  assert.equal(read(base, 1470).regular.status, 'active')
  assert.equal(read(base, 1470).regular.overduePlan, undefined)
  const pending = read([plan, tomorrow, skipTonight], 1456).regular
  assert.match(pending.detail, /未收到回执.*尚未确认/)
  assert.deepEqual(pending.overduePlan, slot(tomorrow))
  const fresh = read([plan, failure, tomorrow], 1456).regular
  assert.equal(fresh.status, 'gap')
  assert.equal(fresh.incident, failure.id)
  const normal = read([plan, run, tomorrow]).regular
  assert.equal(normal.status, 'wait')
  assert.match(normal.detail, /成功回执.*下一轮已登记/)
})

test('只跳过今晚，次日换设备仍可看到明晚的原计划，按最早未到期时间选择', () => {
  const scheduled = [booked, plan]
  assert.deepEqual(read(scheduled, -45).regular.nextPlan, slot(plan))
  const history = [...scheduled, skipTonight, { ...paused, seenAt: time(22) }]
  const before = read(history, 19).regular
  assert.equal(before.status, 'gap')
  assert.match(before.detail, /尚未确认/)
  assert.deepEqual(before.nextPlan, slot(booked))
  const after = read([...history, skipTonight, paused].reverse(), 23).regular
  assert.equal(after.status, 'wait')
  assert.match(after.detail, /确认跳过/)
  assert.deepEqual(after.nextPlan, slot(booked))
  assert.equal(read(history, 1455).regular.nextPlan, undefined)
  assert.equal(read(history, 1455).regular.status, 'gap')
  const complete = read([...history, nextRun], 1445).regular
  assert.equal(complete.status, 'done')
  assert.equal(complete.nextPlan, undefined)
  const only = read([plan, skipTonight, paused]).regular
  assert.equal(only.status, 'done')
  assert.doesNotMatch(only.detail, /成功/)
})

test('跳过回执只认对应请求，已停仍跑要报风险，错误编号不会扩大成整项叫停', () => {
  const history = [plan, booked, skipTonight]
  assert.equal(read([...history, { ...paused, for: plan.id }]).regular.status, 'gap')
  const laterFailure = read([...history, { ...nextRun, result: 'failed' }], 1450).regular
  assert.equal(laterFailure.status, 'gap')
  assert.equal(laterFailure.incident, nextRun.id)
  for (const events of [[run], [paused, failure]]) {
    const current = read([...history, ...events]).regular
    assert.equal(current.status, 'risk')
    assert.equal(current.incident, undefined)
    assert.deepEqual(current.nextPlan, slot(booked))
  }
  const early = { ...run, at: time(-40), seenAt: time(10) }
  assert.equal(read([...history, paused, early]).regular.status, 'wait')
  const wrong = read([plan, booked, { ...skipTonight, for: 'missing' }, paused], 1)
  assert.deepEqual(wrong.regular.nextPlan, slot(plan))
  assert.equal(wrong.stats.ignored, 2)
  assert.equal(read([plan, booked, pause, paused]).regular.nextPlan, undefined)
  assert.throws(() => read([plan, { ...skipTonight, for: '' }]), /for/)
})

const retry = signal('retry1', 'run', 10, { for: plan.id, retryOf: failure.id, result: 'ok' })
test('仅原调度明确关联的重试成功能结束失败，保留原始诊断和明晚的计划', () => {
  const reason = check(failure, 'result', 8, { note: '上游超时' })
  const history = [plan, failure, reason, { ...retry, seenAt: time(25) }]
  assert.equal(read(history, 24).regular.status, 'gap')
  const success = read(history, 25)
  assert.equal(success.regular.status, 'done')
  assert.match(success.regular.detail, /重试成功/)
  assert.equal(success.regular.incident, undefined)
  assert.ok(success.timeline.some((e) => !e.reason && e.note === reason.note))
  assert.equal(read([...history, booked]).regular.status, 'wait')
  assert.deepEqual(read([...history, booked]).regular.nextPlan, slot(booked))
})

test('连续失败共用本轮核查，重试只能指向同一轮的上一次失败', () => {
  const failedAgain = { ...retry, result: 'failed' }
  const events = [plan, failure, check(failure, 'started', 7, { note: '核对日志' }), failedAgain]
  const current = read(events).regular
  assert.equal(current.status, 'active')
  assert.equal(current.incident, undefined)
  const recovered = { ...retry, id: 'retry2', at: time(12), retryOf: failedAgain.id }
  assert.equal(read([...events, recovered].reverse()).regular.status, 'done')
  for (const invalid of [
    [plan, retry],
    [plan, run, retry],
    [plan, failure, { ...retry, retryOf: 'unknown' }],
    [plan, failure, booked, { ...retry, for: booked.id }],
    [...events, { ...recovered, retryOf: failure.id }],
  ]) {
    const item = read(invalid).regular
    assert.equal(item.status, 'gap')
    assert.equal(item.incident, undefined)
  }
  assert.throws(() => read([plan, failure, { ...retry, retryOf: '' }]), /retryOf/)
})
