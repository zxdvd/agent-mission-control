// Offline histories only. These fixtures neither register jobs nor contact DSH.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'
import { openStore } from './store.mjs'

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
const taking = signal('taking', 'started', 1, { for: plan.id, note: '性能会话正在取样' })
const evening = signal('tonight', 'scheduled', -60, { startAt: '2026-12-21T21:35:00+08:00' })
const reserved = signal('claim', 'delivery', -40, { for: plan.id, state: 'claimed' })

test('占位到入队还没有接手。投递不明保留在途，实际接手与运行结果逐步取代它', () => {
  const events = [plan, booked, reserved]
  for (const [state, text] of [
    ['claimed', /已占位/],
    ['unknown', /投递结果未知/],
    ['queued', /已入队.*尚未确认接手/],
    ['resume_failed', /未能恢复/],
  ]) {
    const delivery = { ...reserved, id: 'out', state, at: time(-39) }
    const item = read([...events, delivery], 0).regular
    assert.equal(item.status, 'gap')
    assert.match(item.detail, text)
    assert.equal(item.incident, undefined)
    assert.deepEqual(item.inFlightPlans, [plan.id])
    assert.deepEqual(item.nextPlan, slot(booked))
    assert.deepEqual(read([...events, delivery], 16).regular.overduePlan, slot(plan))
    const started = read([...events, delivery, taking], 2).regular
    assert.equal(started.status, 'active')
    assert.doesNotMatch(started.detail, text)
    assert.deepEqual(started.inFlightPlans, [plan.id])
    assert.equal(read([...events, delivery, taking, run]).regular.inFlightPlans, undefined)
  }
})

test('只确认一轮停止只释放这一轮。整项确认后旧投递不重占，新接手仍标风险并占用到实际结束', () => {
  const second = { ...reserved, id: 'otherClaim', for: booked.id }
  const both = [plan, booked, reserved, second, skipTonight]
  assert.deepEqual(read(both).regular.inFlightPlans.sort(), [booked.id, plan.id])
  assert.deepEqual(read([...both, paused]).regular.inFlightPlans, [booked.id])
  const stop = { ...pause, id: 'all', at: time(-19) }
  const ack = { ...paused, id: 'ackAll', at: time(-18), for: stop.id }
  const late = { ...second, id: 'late', state: 'queued', at: time(-32), seenAt: time(0) }
  const stopped = [...both, paused, stop, ack, late]
  assert.deepEqual(read([...both, paused, stop]).regular.inFlightPlans, [booked.id])
  const unknown = { ...second, id: 'unknown', state: 'unknown', at: time(-38) }
  const notice = { ...second, id: 'stopNotice', for: stop.id, state: 'queued', at: time(-17) }
  assert.match(read([...both, paused, unknown, stop, notice]).regular.detail, /停止要求已入队.*投递结果未知/)
  assert.equal(read(stopped).regular.inFlightPlans, undefined)
  const violation = read([...stopped, taking]).regular
  assert.equal(violation.status, 'risk')
  assert.deepEqual(violation.inFlightPlans, [plan.id])
  assert.equal(read([...stopped, taking, run]).regular.inFlightPlans, undefined)
})

test('派发失败调查不占用下一轮。下轮投递不明也不能屏蔽前一轮的失败核查', () => {
  const next = { ...reserved, id: 'unknown', state: 'unknown', for: booked.id, at: time(11) }
  const events = [plan, booked, reserved, taking, failure, next]
  const failed = read(events).regular
  assert.equal(failed.incident, failure.id)
  assert.match(failed.detail, /投递结果未知/)
  assert.deepEqual(failed.inFlightPlans, [booked.id])
  const investigation = check(failure, 'delivery', 6, { state: 'queued' })
  const sent = read([...events, investigation]).regular
  assert.deepEqual(sent.inFlightPlans, [booked.id])
  assert.equal(sent.incident, undefined)
  assert.match(sent.detail, /核查已入队/)
  assert.equal(read([...events, investigation, nextRun], 1450).regular.inFlightPlans, undefined)
})

test('已有例行委托只约了启动时间。到点核对接手，不能捏造最晚回执或据此补跑', (t) => {
  const store = openStore(':memory:')
  t.after(() => store.close())
  store.append({ work })
  store.append({ events: [evening] })
  const current = (minute) => replay(store.read(), time(minute)).items.find((i) => i.id === evening.ref)
  assert.deepEqual(current(-26).nextPlan, { id: evening.id, startAt: evening.startAt })
  assert.equal(current(-26).status, 'wait')
  const atStart = current(-25)
  assert.equal(atStart.status, 'gap')
  assert.equal(atStart.nextPlan, undefined)
  assert.equal(atStart.overduePlan, undefined)
  assert.equal(atStart.incident, undefined)
  assert.match(atStart.detail, /已到约定启动时间.*接手/)
  assert.doesNotMatch(atStart.detail, /超时|失败|已过约定回执/)
  assert.match(atStart.next, /不补跑/)
  store.append({ events: [taking] })
  assert.equal(current(1440).status, 'active')
  assert.equal(current(1440).overduePlan, undefined)
  store.append({ events: [{ ...run, seenAt: time(1441) }] })
  assert.equal(current(1441).status, 'done')
})

test('下一轮按启动时间优先排序。已接手的轮次不可再跳过，有回执时限才判逾期', () => {
  const both = { ...evening, due: time(40) }
  const other = { ...plan, id: 'other' }
  const events = [other, both]
  assert.deepEqual(read(events, -26).regular.nextPlan, { id: both.id, startAt: both.startAt, due: both.due })
  assert.deepEqual(read(events, -25).regular.nextPlan, slot(other))
  assert.deepEqual(read([...events, { ...taking, at: time(-28) }], -26).regular.nextPlan, slot(other))
  assert.deepEqual(read([plan, taking, booked], 2).regular.nextPlan, slot(booked))
  assert.equal(read([both, taking], 39).regular.status, 'active')
  assert.deepEqual(read([both, taking], 40).regular.overduePlan, slot(both))
  assert.deepEqual(read([both], 40).regular.overduePlan, slot(both))
  for (const fields of [
    {},
    { startAt: '21:35' },
    { startAt: time(-61) },
    { startAt: time(1), due: time(0) },
    { due: time(-61) },
  ])
    assert.throws(() => read([signal('invalid', 'scheduled', -60, fields)]), /时间|时区/)
})

test('只有启动时间的轮次可以单独跳过。缺接手或停后接手不能盖掉次晚独立失败', () => {
  const failNext = { ...nextRun, result: 'failed' }
  const base = [evening, booked, failNext]
  const gap = read(base, 1450).regular
  assert.equal(gap.status, 'gap')
  assert.match(gap.detail, /启动时间/)
  assert.equal(gap.incident, failNext.id)
  assert.equal(gap.overduePlan, undefined)
  const skipped = [...base, skipTonight, paused]
  assert.deepEqual(read(skipped, 1).regular.nextPlan, slot(booked))
  assert.equal(read(skipped, 1450).regular.incident, failNext.id)
  const risk = read([...skipped, taking], 1450).regular
  assert.equal(risk.status, 'risk')
  assert.equal(risk.incident, failNext.id)
  assert.equal(read([evening, failure]).regular.incident, failure.id)
})

test('原端接手本轮仅证明已开始。到期仍缺回执，实际结果到达后才结束本轮', (t) => {
  const store = openStore(':memory:')
  t.after(() => store.close())
  const current = (minute) => replay(store.read(), time(minute)).items.find((i) => i.id === plan.ref)
  store.append({ work, events: [plan, booked] })
  store.append({ events: [taking] })
  assert.equal(store.append({ events: [{ ...taking, seenAt: time(3) }] }).duplicates, 1)
  const active = current(3)
  assert.equal(active.status, 'active')
  assert.match(active.detail, /原 DSH 调度器.*已接手.*性能会话正在取样/)
  assert.match(active.next, /等待.*回执/)
  assert.equal(active.incident, undefined)
  const overdue = current(15)
  assert.equal(overdue.status, 'gap')
  assert.deepEqual(overdue.overduePlan, slot(plan))
  assert.match(overdue.detail, /未收到回执.*性能会话正在取样/)
  assert.deepEqual(overdue.nextPlan, slot(booked))
  store.append({ events: [{ ...run, seenAt: time(18) }] })
  assert.equal(current(17).status, 'gap')
  assert.equal(current(18).status, 'wait')
  assert.doesNotMatch(current(18).detail, /正在取样/)
  const offline = read([plan, taking, signal('lost', 'offline', 2)], 3).regular
  assert.equal(offline.status, 'gap')
  assert.match(offline.detail, /失联/)
})

test('跳过或整项停止后仍接手立即报风险。停前接手仅在停后送达，不报风险', () => {
  for (const stop of [pause, skipTonight]) {
    const base = [plan, booked, stop, paused]
    const late = { ...taking, at: time(-40), seenAt: time(8) }
    assert.equal(read([...base, late], 10).regular.status, stop.for ? 'wait' : 'stop')
    const violation = read([...base, taking], 10).regular
    assert.equal(violation.status, 'risk')
    assert.match(violation.detail, /仍有接手记录/)
    assert.doesNotMatch(violation.detail, /执行记录|成功/)
    assert.match(read([...base, taking, run], 10).regular.detail, /仍有执行记录/)
    assert.equal(violation.nextPlan?.id, stop.for ? booked.id : undefined)
  }
})

test('本轮接手和前轮异常核查分别显示。接手不吞掉另一轮的失败或漏报', () => {
  const busy = signal('busy', 'started', 1440, { for: booked.id, note: '次晚取样' })
  const events = [plan, booked, busy]
  const missed = read(events, 1441).regular
  assert.equal(missed.status, 'gap')
  assert.deepEqual(missed.overduePlan, slot(plan))
  assert.match(missed.detail, /次晚取样/)
  const fresh = read([...events, failure], 1441).regular
  assert.equal(fresh.incident, failure.id)
  assert.match(fresh.detail, /次晚取样/)
  const investigating = check(failure, 'started', 9, { note: '复核首晚超时' })
  const current = read([...events, failure, investigating], 1441).regular
  assert.equal(current.incident, undefined)
  assert.match(current.detail, /复核首晚超时.*次晚取样/)
  const done = read([...events, failure, investigating, nextRun], 1445).regular
  assert.match(done.detail, /复核首晚超时/)
  assert.doesNotMatch(done.detail, /次晚取样/)
})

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
