// Bounded checks of the real reducer. Expected outcomes depend only on the
// generated facts, never on the reducer's ordering or its internal states.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'
import { claimPlan } from './claim.mjs'

const at = (n) => new Date(Date.UTC(2026, 0, 1) + n * 60000).toISOString()
const owner = { project: 'Atlas', owner: 'Worker' }
const event = (id, kind, n, fields) => ({ ref: 'w', id, kind, at: at(n), ...fields })
function* product(...sets) {
  if (!sets.length) return yield []
  const [first, ...rest] = sets
  for (const value of first) for (const suffix of product(...rest)) yield [value, ...suffix]
}

// Count all failures, but print only the first witness for reproduction.
function check(t, cases, run) {
  let count = 0,
    failures = 0,
    witness
  for (const args of cases) {
    count++
    try {
      run(...args)
    } catch (error) {
      failures++
      witness ??= { args, error: error.message }
    }
  }
  t.diagnostic(`${count} 种组合，${failures} 个反例`)
  assert.equal(failures, 0, JSON.stringify(witness))
}

const builds = { w: 'B' }
const env = 'staging'
const production = { ...owner, id: 'w', goal: 'production', title: '批内验收', env }
const batch = { ...owner, id: 'batch', title: '发布', items: ['w'], closeAt: at(20) }
const proof = ['ci', 'stage', 'test'].map((kind, i) =>
  event(kind, kind, 4 + i, { rev: 'B', result: 'ok', ...(i ? { env } : {}) }),
)
const approve = event('yes', 'approve', 7, { ref: 'batch', builds, until: at(12) })
const released = event('ship', 'released', 9, { ref: 'batch', builds })
test('外部生产凭据仅接续原跟进一次。首次异常、乱序重报、已有接手和冲突不能伪造交付', (t) => {
  const work = [{ ...owner, id: 'w', goal: 'follow', title: '核对外部上线后的请求' }]
  const receipt = event('first', 'deployed', 4, {
    seenAt: at(6),
    change: 'merged',
    rev: 'r8',
    env: 'production',
    windows: 1,
    evidenceUrl: 'https://deployment.example.invalid/8',
    note: '核实线上构建包含该变更',
  })
  const cases = product(
    ['原件', '重报', '迟报', '构建冲突'],
    ['未派', '入队', '已接', '监听', '撤回', '失联'],
    ['未采', '有效', '异常', '空窗', '采集不全', '错版', '测试环境'],
    [false, true],
  )
  check(t, cases, (copy, state, sample, reversed) => {
    const events = [receipt, event('before', 'listening', 5)]
    if (copy !== '原件')
      events.push({
        ...receipt,
        id: 'another',
        at: at(copy === '迟报' ? 3 : 8),
        seenAt: at(12),
        rev: copy === '构建冲突' ? 'r9' : 'r8',
      })
    if (state === '入队') events.push(event('queue', 'delivery', 7, { for: 'first', state: 'queued' }))
    if (state === '已接') events.push(event('own', 'started', 7, { for: 'first', note: '接手' }))
    if (state === '监听') events.push(event('wait', 'listening', 7))
    if (state === '撤回') events.push(event('stop', 'stop', 7, { note: '停止本项' }))
    if (state === '失联') events.push(event('lost', 'offline', 7))
    if (sample !== '未采')
      events.push(
        event('sample', 'sample', 9, {
          window: 'hour',
          requests: sample === '空窗' ? 0 : 10,
          complete: sample !== '采集不全',
          env: sample === '测试环境' ? 'stage' : 'production',
          rev: sample === '错版' ? 'r7' : 'r8',
          result: sample === '异常' ? 'issue' : 'ok',
        }),
      )
    const [item] = replay({
      schema: 1,
      asOf: at(20),
      work,
      events: reversed ? events.reverse() : events,
    }).items
    const eligible = copy !== '构建冲突' && state !== '撤回'
    assert.equal(item.status === 'done', eligible && sample === '有效')
    assert.equal(item.releaseCheck, eligible && state === '未派' && sample !== '有效' ? 'first' : undefined)
    assert.equal(item.incident, eligible && state === '监听' && sample === '异常' ? 'sample' : undefined)
  })
})
const versions = ['A', 'B', 'AA', 'AB', 'BA', 'BB', 'ABA', 'BAB', 'ABB', 'BAA']
test('单次复查须已接手且约定唯一。同刻的两种等待不能由事件编号决定是否唤起', (t) => {
  const work = [{ ...owner, id: 'w', goal: 'task', title: '核对下一个采样窗口' }]
  const start = event('start', 'started', 1, { note: '已接手' })
  const waiting = event('mid', 'listening', 2, { note: '核对报表', checkAt: at(5) })
  const cases = product(
    ['等待', '同刻改期', '同刻交还监听', '稍后改期', '交还监听', '主动恢复', '失联', '交付', '撤回'],
    [false, true],
    [false, true],
    ['a', 'z'],
    [4, 6],
  )
  check(t, cases, (change, taken, reversed, id, cutoff) => {
    const updates = {
      同刻改期: [{ ...waiting, id, checkAt: at(8) }],
      同刻交还监听: [event(id, 'listening', 2, { note: '已有回调' })],
      稍后改期: [{ ...waiting, id, at: at(3), checkAt: at(8) }],
      交还监听: [event(id, 'listening', 3, { note: '已有回调' })],
      主动恢复: [{ ...start, id, at: at(3) }],
      失联: [event(id, 'offline', 3)],
      交付: [event(id, 'result', 3, { note: '有实际数据' })],
      撤回: [event(id, 'stop', 3, { note: '已撤回' })],
    }
    const events = [...(taken ? [start] : []), waiting, ...(updates[change] || [])]
    if (reversed) events.reverse().push(waiting)
    const [item] = replay({ schema: 1, asOf: at(cutoff), work, events }).items
    const expected = taken ? (change === '等待' ? 'mid' : change === '稍后改期' ? id : undefined) : undefined
    assert.equal(item.taskCheck?.id, expected)
    if (expected) assert.equal(item.status, expected === 'mid' && cutoff >= 5 ? 'gap' : 'wait')
    if (taken && change.startsWith('同刻')) assert.equal(item.status, 'gap')
  })
})
test('同刻的构建不能按编号分出先后。只有唯一版本、完整实测和有效决定才可唤回验收', (t) => {
  const cases = product(
    versions,
    [false, true],
    ['完整', 'ci', 'stage', 'test', '迟到', '失败'],
    ['有效', '未授权', '撤回', '过期', '换版', '撤证', '重部署'],
    [false, true],
  )
  check(t, cases, (heads, clarified, evidence, decision, reversed) => {
    const revisions = [...heads].map((rev, i) => event('r' + i, 'revision', 1, { rev }))
    const events = [
      ...revisions,
      ...(clarified ? [event('confirmed', 'revision', 2, { rev: 'B' })] : []),
      ...proof
        .filter((e) => e.kind !== evidence)
        .map((e) => (evidence === '迟到' && e.kind === 'test' ? { ...e, seenAt: at(8) } : e)),
      ...(evidence === '失败' ? [{ ...proof[2], id: 'bad', result: 'failed' }] : []),
      ...(decision === '未授权' ? [] : [{ ...approve, until: decision === '过期' ? at(9) : approve.until }]),
      ...({
        撤回: [event('no', 'revoke', 8, { ref: 'batch', for: 'yes' })],
        换版: [event('new', 'revision', 8, { rev: 'A' })],
        撤证: [event('undo', 'withdraw', 8, { rev: 'B' })],
        重部署: [{ ...proof[1], id: 'again', at: at(8) }],
      }[decision] || []),
      released,
    ]
    if (reversed) events.reverse().push(revisions[0], released)
    const { items } = replay({ schema: 1, work: [production], batches: [batch], asOf: at(10), events })
    const valid = (clarified || !heads.includes('A')) && evidence === '完整' && decision === '有效'
    const child = items.find((item) => item.id === 'w')
    assert.equal(items.find((item) => item.id === 'batch').status, valid ? 'done' : 'risk')
    assert.equal(child.releaseCheck, valid ? 'ship' : undefined)
    assert.equal(child.deployed, 'B', '部署已发生，即使不合规也不能抹掉')
  })
})

test('同名构建和同一时刻的两份放行。编号不能择定来源，或让撤回失效', (t) => {
  const origin = 'gitlab_' + 'a'.repeat(64)
  const other = 'gitlab_' + 'b'.repeat(64)
  const cases = product(
    ['a', 'z'],
    ['a2', 'z2'],
    [origin, other],
    ['相同', '时限不同', '范围不同'],
    ['保留', '撤一', '撤二', '重新放行'],
  )
  check(t, cases, (headId, approvalId, source, scope, choice) => {
    const events = [
      event('head', 'revision', 1, { rev: 'B', origin }),
      event(headId, 'revision', 1, { rev: 'B', origin: source }),
      ...proof.map((e) => ({ ...e, origin })),
      approve,
      {
        ...approve,
        id: approvalId,
        until: scope === '时限不同' ? at(15) : approve.until,
        builds: scope === '范围不同' ? { w: 'A' } : builds,
      },
      ...(choice === '保留'
        ? []
        : [event('cancel', 'revoke', 8, { ref: 'batch', for: choice === '撤二' ? approvalId : approve.id })]),
      ...(choice === '重新放行' ? [{ ...approve, id: 'new', at: at(8.5) }] : []),
      released,
    ]
    const valid = source === origin && (choice === '重新放行' || (scope === '相同' && choice === '保留'))
    const { items } = replay({ schema: 1, work: [production], batches: [batch], asOf: at(10), events })
    assert.equal(items.find((item) => item.id === 'batch').status, valid ? 'done' : 'risk')
    assert.equal(items.find((item) => item.id === 'w').releaseCheck, valid ? 'ship' : undefined)
  })
})

test('两轮独立计划。前夜叫停、迟跑或重复都不能吞掉下一轮核查，整项停止则都不唤起', (t) => {
  const first = event('first', 'scheduled', 0, { due: at(5) })
  const cancel = event('skip', 'stop', 1, { for: first.id, note: '仅跳过第一轮' })
  const ack = event('skipped', 'stopped', 2, { for: cancel.id })
  const ok = event('ok', 'run', 3, { for: first.id, result: 'ok' })
  const extra = { ...ok, id: 'extra', at: at(4) }
  const second = event('second', 'scheduled', 6, { due: at(12) })
  const failed = event('failed', 'run', 8, { for: second.id, result: 'failed' })
  const prior = {
    正常: [ok],
    未回: [],
    待停: [cancel],
    已停: [cancel, ack],
    仍跑: [cancel, ack, ok],
    重跑: [ok, extra],
    冲突: [{ ...ok, result: 'failed' }, extra],
  }
  const current = {
    等待: [],
    逾期: [],
    失败: [failed],
    成功: [{ ...failed, result: 'ok' }],
    在途: [failed, event('sent', 'delivery', 9, { for: failed.id, state: 'queued' })],
    接手: [failed, event('taken', 'started', 9, { for: failed.id, note: '在查' })],
    已查: [failed, event('result', 'result', 10, { for: failed.id, note: '已定位' })],
    重试: [failed, event('retry', 'run', 10, { for: second.id, retryOf: failed.id, result: 'ok' })],
  }
  const work = [{ ...owner, id: 'w', goal: 'schedule', title: '性能采样' }]
  const cases = product(Object.keys(prior), Object.keys(current), [false, true], [false, true])
  check(t, cases, (a, b, stopped, reversed) => {
    const events = [first, ...prior[a], second, ...current[b]]
    if (stopped) events.push(event('end', 'stop', 7, { note: '整项停止' }))
    if (reversed) events.reverse().push(first, second)
    const asOf = at(b === '等待' ? 11 : 13)
    const [item] = replay({ schema: 1, work, events, asOf }).items
    assert.equal(item.incident, !stopped && b === '失败' ? failed.id : undefined)
    assert.equal(item.nextPlan?.id, !stopped && b === '等待' ? second.id : undefined)
    const overdue = a === '未回' ? first.id : b === '逾期' ? second.id : undefined
    assert.equal(item.overduePlan?.id, stopped ? undefined : overdue)
    if (a === '仍跑') assert.equal(item.status, 'risk')
    if (!stopped && b === '接手') assert.match(item.detail, /在查/)
    if (!stopped && b === '已查') assert.match(item.detail, /已定位/)
  })
})

test('例行接手按实际发生时间核对停令，迟报、重复和倒序不改变判断', (t) => {
  const work = [{ ...owner, id: 'w', goal: 'schedule', title: '例行取样' }]
  const times = [{ due: at(9) }, { startAt: at(6) }, { startAt: at(6), due: at(9) }]
  const cases = product(
    times,
    ['继续', '跳过', '整停'],
    [3, 4, 5],
    [5, 10],
    [5, 6, 10],
    [false, true],
    [false, true],
  )
  check(t, cases, (timing, scope, started, seen, cutoff, ack, reversed) => {
    const plan = event('plan', 'scheduled', 0, timing)
    const take = event('take', 'started', started, { for: plan.id, note: '正在取样', seenAt: at(seen) })
    const events = [plan, take]
    if (scope !== '继续') {
      events.push(event('stop', 'stop', 4, { note: scope, ...(scope === '跳过' ? { for: plan.id } : {}) }))
      if (ack) events.push(event('ack', 'stopped', 5, { for: 'stop' }))
    }
    if (reversed) events.reverse().push(take)
    const [item] = replay({ schema: 1, work, events, asOf: at(cutoff) }).items
    const visible = seen <= cutoff
    if (scope === '继续') {
      const overdue = timing.due && cutoff >= 9
      const missing = timing.startAt && cutoff >= 6 && !visible
      const future = !visible && cutoff < (timing.startAt ? 6 : 9)
      assert.equal(item.status, overdue || missing ? 'gap' : visible ? 'active' : 'wait')
      assert.equal(item.overduePlan?.id, overdue ? plan.id : undefined)
      assert.deepEqual(item.nextPlan, future ? { id: plan.id, ...timing } : undefined)
    } else if (visible && started >= 4) assert.equal(item.status, 'risk')
    else assert.equal(item.status, !ack ? 'gap' : scope === '跳过' ? 'done' : 'stop')
    assert.equal(item.incident, undefined)
  })
})

test('例行投递占用只由运行结果或确认停止释放。仅停后实际接手能再次占用', (t) => {
  const work = [{ ...owner, id: 'w', goal: 'schedule', title: '夜间采样' }]
  const plan = event('slot', 'scheduled', 0, { due: at(20) })
  const cases = product(
    ['claimed', 'queued', 'unknown', 'resume_failed'],
    ['继续', '跳过', '整停'],
    [false, true],
    [0, 3, 5, 7],
    [false, true],
    [false, true],
  )
  check(t, cases, (state, scope, ack, started, run, reversed) => {
    const delivery = event('pending', 'delivery', 1, { state, for: plan.id })
    const events = [plan, delivery, { ...delivery, id: 'late', at: at(9) }]
    const stopped = scope !== '继续'
    if (stopped) {
      events.push(event('stop', 'stop', 4, { note: scope, ...(scope === '跳过' ? { for: plan.id } : {}) }))
      if (ack) events.push(event('ack', 'stopped', 6, { for: 'stop' }))
    }
    if (started) events.push(event('take', 'started', started, { for: plan.id, note: '取样' }))
    if (run) events.push(event('result', 'run', 8, { for: plan.id, result: 'ok' }))
    if (reversed) events.reverse().push(delivery)
    const [item] = replay({ schema: 1, work, events, asOf: at(10) }).items
    const held = !run && (!stopped || !ack || started > 6)
    assert.deepEqual(item.inFlightPlans, held ? [plan.id] : undefined)
    assert.equal(item.nextPlan, undefined)
    assert.equal(item.incident, undefined)
    if (stopped && (started >= 4 || run)) assert.equal(item.status, 'risk')
    if (!stopped) assert.equal(item.status, run ? 'done' : started ? 'active' : 'gap')
  })
})

test('领取必须同时满足当前容量、启动窗口、授权轮次和停止范围。预检不授予执行权', (t) => {
  const work = ['w', 'other'].map((id) => ({ ...owner, id, goal: 'schedule', title: '夜间检查' }))
  const cases = product(
    [3, 4, 5, 6, 7, 8, 9],
    [0, 1, 2],
    ['没有在途', '同项在途', '他项在途', '已完成'],
    ['继续', '暂停', '跳过', '整停', '已尝试'],
    [false, true],
    [false, true],
  )
  check(t, cases, (minute, capacity, flight, state, expired, reversed) => {
    const ref = flight === '同项在途' ? 'w' : 'other'
    const events = [
      event('plan', 'scheduled', 0, { startAt: at(5), due: at(9) }),
      event('busy', 'scheduled', 0, { ref, due: at(4) }),
    ]
    if (flight !== '没有在途')
      events.push(event('before', 'delivery', 1, { ref, for: 'busy', state: 'unknown' }))
    if (flight === '已完成') events.push(event('finish', 'run', 2, { ref, for: 'busy', result: 'failed' }))
    if (state === '已尝试') events.push(event('old', 'delivery', 2, { for: 'plan', state: 'claimed' }))
    if (state === '跳过' || state === '整停')
      events.push(
        event('stop', 'stop', 2, { note: '暂停本次', ...(state === '跳过' ? { for: 'plan' } : {}) }),
      )
    if (reversed) events.reverse()
    const data = { schema: 1, asOf: at(minute), work, events }
    const request = {
      capacity,
      validUntil: at(expired ? 5 : 10),
      plans: [{ ref: 'w', plan: 'plan', from: at(4), until: at(8), paused: state === '暂停' }],
    }
    const result = claimPlan({ read: () => data }, request, true)
    const allowed =
      minute >= 5 &&
      minute < 8 &&
      !expired &&
      state === '继续' &&
      flight !== '同项在途' &&
      capacity > (flight === '他项在途' ? 1 : 0)
    assert.equal(result.claimed, false)
    assert.equal(result.selected?.plan, allowed ? 'plan' : undefined)
  })
})

test('外部完成记录不授予执行权，真登记迟到也不重领，暂停和叫停仍生效', (t) => {
  const work = [{ ...owner, id: 'w', goal: 'schedule', title: '外部轮次' }]
  const cases = product(
    ['ok', 'failed'],
    ['无登记', '先登记', '后收到'],
    ['继续', '暂停', '停止'],
    [false, true],
  )
  check(t, cases, (result, plan, state, reverse) => {
    const events = [
      event('run', 'run', 5, {
        for: 'slot',
        result,
        seenAt: at(8),
        observed: { scheduledAt: at(3), startedAt: at(4) },
      }),
      event('next', 'scheduled', 6, { startAt: at(15) }),
    ]
    if (plan !== '无登记')
      events.push(event('slot', 'scheduled', 1, { startAt: at(3), seenAt: at(plan === '先登记' ? 1 : 9) }))
    if (state === '停止') events.push(event('stop', 'stop', 2, { note: '停止' }))
    if (state === '暂停') events.push(event('hold', 'routine', 2, { action: 'pause' }))
    if (reverse) events.reverse().push({ ...events[0] })
    const data = { schema: 1, work, events, asOf: at(10) }
    const {
      items: [item],
      timeline,
    } = replay(data)
    assert.equal(item.inFlightPlans, undefined)
    assert.equal(item.status === 'risk', state === '停止')
    assert.equal(item.nextPlan?.id, state === '停止' ? undefined : 'next')
    assert.equal(timeline.filter((e) => e.kind === 'scheduled').length, plan === '无登记' ? 1 : 2)
    const request = {
      capacity: 1,
      validUntil: at(19),
      plans: [{ ref: 'w', plan: 'slot', from: at(2), until: at(18) }],
    }
    const report = claimPlan({ read: () => data }, request, true)
    assert.equal(report.selected, undefined)
    assert.equal(
      report.checks[0].reason,
      state === '暂停' ? 'paused' : state === '停止' ? 'stopped' : plan === '无登记' ? 'unmatched' : 'taken',
    )
  })
})

test('本地和原端分开暂停，过期恢复、错误的恢复编号和单次跳过均不会多派', (t) => {
  const work = [{ ...owner, id: 'w', goal: 'schedule', title: '定时验证' }]
  const cases = product(
    ['未暂停', '暂停中', '恢复', '旧恢复'],
    ['未知', '启用', '暂停', '重启'],
    [3, 6, 8, 11, 15],
    [false, true],
    [false, true],
    [false, true],
  )
  check(t, cases, (local, host, start, skip, taken, reverse) => {
    const events = [event('plan', 'scheduled', 0, { startAt: at(start), due: at(20) })]
    if (local !== '未暂停') events.push(event('pause', 'routine', 2, { action: 'pause' }))
    if (local === '恢复' || local === '旧恢复')
      events.push(
        event('resume', 'routine', 6, { action: 'resume', for: local === '恢复' ? 'pause' : 'older' }),
      )
    if (host !== '未知')
      events.push(
        event('host', 'routine', 4, { action: 'external', state: host === '启用' ? 'enabled' : 'paused' }),
      )
    if (host === '重启') events.push(event('restart', 'routine', 8, { action: 'external', state: 'enabled' }))
    if (skip) events.push(event('skip', 'stop', 1, { for: 'plan', note: '仅这次' }))
    if (taken) events.push(event('accept', 'started', 9, { for: 'plan', note: '已接手' }))
    if (reverse) events.reverse().push({ ...events[0] })
    const data = { schema: 1, asOf: at(12), work, events }
    const report = claimPlan(
      { read: () => data },
      { capacity: 2, validUntil: at(19), plans: [{ ref: 'w', plan: 'plan', from: at(1), until: at(19) }] },
      true,
    )
    const allowed =
      (local === '未暂停' || (local === '恢复' && start > 6)) &&
      (host === '未知' || host === '启用' || (host === '重启' && start > 8)) &&
      start <= 12 &&
      !skip &&
      !taken
    assert.equal(report.selected?.plan, allowed ? 'plan' : undefined)
    assert.equal(report.inFlight.length, taken ? 1 : 0)
  })
})

test('交回修改后，只有新版当前构建实测通过且送审依据仍成立才再次提醒', (t) => {
  const origin = 'gerrit_' + 'b'.repeat(64)
  const work = [{ ...owner, id: 'w', title: '核对缓存上限', goal: 'test', env }]
  const offer = { why: '内存', change: '限制缓存', tests: '边界用例', risk: '命中率', suggestion: '核对上限' }
  const received = event('read', 'review', 0, {
    origin,
    patch: 'PS2',
    signal: 'snapshot',
    open: [],
    offer,
    evidenceUrl: 'https://example.invalid/c/42/2',
  })
  const taking = event('taken', 'rework', 1, { origin, patch: 'PS2', for: 'note', note: '接手修改' })
  check(
    t,
    product(
      ['PS2', 'PS3'],
      ['无', '本地', '有效', '撤回', '失败', '换构建'],
      ['有效', '叫停', '撤评', '新评论'],
      [false, true],
    ),
    (patch, test, change, reverse) => {
      const events = [
        received,
        taking,
        { ...received, id: 'again', at: at(2), patch },
        event('build', 'revision', 3, { rev: 'B' }),
        ...proof.slice(0, 2),
      ]
      if (test !== '无')
        events.push({
          ...proof[2],
          env: test === '本地' ? 'local' : env,
          result: test === '失败' ? 'failed' : 'ok',
        })
      if (test === '撤回') events.push(event('withdraw', 'withdraw', 7, { rev: 'B' }))
      if (test === '换构建') events.push(event('rebuild', 'revision', 7, { rev: 'C' }))
      if (change === '叫停') events.push(event('stop', 'stop', 8, { note: '停止' }))
      if (change === '撤评')
        events.push({ ...received, id: 'hold', at: at(8), patch, offer: undefined, hold: '等待外部确认' })
      if (change === '新评论') events.push(event('comment', 'comment', 8, { note: '复核命中率' }))
      if (reverse) events.reverse().push(taking)
      const result = replay({ schema: 1, asOf: at(10), work, events })
      const expected = patch === 'PS3' && test === '有效' && change === '有效'
      assert.equal(!!result.items[0].review?.offer, expected)
      assert.equal(result.stats.authorReviews, Number(expected))
    },
  )
})
