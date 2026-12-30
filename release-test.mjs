// Offline replay of a single release shared by ten independent verifiers.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

const at = (m) => new Date(Date.UTC(2026, 11, 17, 13, m)).toISOString()
const work = Array.from({ length: 10 }, (_, n) => ({
  id: 'item' + n,
  project: 'Atlas',
  owner: '原会话' + n,
  title: '改动' + n,
  goal: 'production',
  env: 'staging',
  windows: n === 0 ? 2 : 1,
}))
const ids = work.map((w) => w.id)
const builds = Object.fromEntries(ids.map((id) => [id, id + '-v2']))
const batches = [
  { id: 'batch', project: 'Atlas', title: '一次发布', owner: '发布负责人', items: ids, closeAt: at(40) },
]
const event = (ref, kind, minute, extra) => ({
  ref,
  id: ref + '-' + kind + minute,
  kind,
  at: at(minute),
  ...extra,
})
const ready = ids.flatMap((ref) =>
  ['revision', 'ci', 'stage', 'test'].map((kind, i) =>
    event(ref, kind, i, {
      rev: builds[ref],
      ...(i > 0 ? { result: 'ok' } : {}),
      ...(i >= 2 ? { env: 'staging' } : {}),
    }),
  ),
)
const approval = event('batch', 'approve', 5, { builds, until: at(30) })
const release = event('batch', 'released', 10, { builds })
const live = [approval, release]
const delivery = (ref, state, minute = 10) => event(ref, 'delivery', minute, { for: release.id, state })
const start = (ref) => event(ref, 'started', 12, { for: release.id, note: '正在查本项生产指标' })
const sample = (ref, minute, extra) =>
  event(ref, 'sample', minute, {
    rev: builds[ref],
    env: 'production',
    requests: 11,
    complete: true,
    result: 'ok',
    window: 'w' + minute,
    ...extra,
  })
function read(events, minute = 20) {
  const result = replay({ schema: 1, work, batches, events: [...ready, ...events], asOf: at(minute) })
  return {
    item: (ref) => result.items.find((i) => i.id === ref),
    pending: result.items.filter((i) => i.releaseCheck).map((i) => i.id),
    ...result,
  }
}

test('一次放行和一次部署，十个原会话各接一次，重复部署通知不会再次唤醒', () => {
  assert.deepEqual(read([approval]).pending, [])
  const events = [...live]
  const initial = read(events)
  assert.equal(initial.item('batch').status, 'done')
  assert.equal(initial.item(ids[0]).deployed, builds[ids[0]])
  assert.equal(initial.item(ids[0]).lastEvidenceAt, release.at)
  assert.deepEqual(initial.pending, ids)
  assert.equal(new Set(initial.pending.map((ref) => initial.item(ref).owner)).size, 10)
  for (const ref of ids) {
    const current = read(events)
    assert.equal(current.item(ref).releaseCheck, release.id)
    assert.equal(current.item(ref).status, 'go')
    events.push(delivery(ref, 'claimed'), release)
    assert.equal(read(events).item(ref).releaseCheck, undefined)
    events.push(delivery(ref, 'queued', 11))
    assert.match(read(events).item(ref).next, /已入队/)
  }
  assert.deepEqual(read(events).pending, [])
  assert.equal(read(events).stats.gap, 10)
  events.push(...ids.map(start))
  assert.equal(read(events).stats.active, 10)
  events.push(...ids.map((ref) => sample(ref, 14)))
  const partial = read(events)
  assert.equal(partial.stats.done, 10) // The batch and nine single-window checks.
  assert.equal(partial.item(ids[0]).status, 'active')
  assert.deepEqual(partial.pending, [])
  events.push(sample(ids[0], 15, { requests: 0 }), sample(ids[0], 16, { complete: false }))
  assert.equal(read(events).item(ids[0]).status, 'active')
  events.push(sample(ids[0], 17))
  assert.equal(read(events.reverse()).stats.done, 11)
})

test('已有监听、接手、失联、投递不明、有效验收和冲突只影响各自的观察', () => {
  const events = [
    ...live,
    event(ids[0], 'listening', 4),
    event(ids[1], 'listening', 11),
    start(ids[2]),
    delivery(ids[2], 'unknown', 13),
    event(ids[3], 'offline', 8),
    delivery(ids[4], 'unknown'),
    sample(ids[5], 11),
    sample(ids[6], 11),
    sample(ids[6], 12, { window: 'w11', requests: 1 }),
    start(ids[7]),
    event(ids[7], 'offline', 13),
    start(ids[8]),
    event(ids[8], 'listening', 14),
  ]
  const current = read(events)
  assert.deepEqual(current.pending, [ids[9]])
  assert.deepEqual(
    ids.map((ref) => current.item(ref).status),
    ['wait', 'wait', 'active', 'gap', 'gap', 'done', 'gap', 'gap', 'wait', 'go'],
  )
  const stopped = event(ids[9], 'stop', 16, { note: '只停止这一项验收' })
  assert.deepEqual(read([...live, stopped]).pending, ids.slice(0, 9))
  assert.deepEqual(read([...events, stopped]).pending, [])
})

test('放行按实际发布时间核对，迟报和跨天复查可继续，窗口外部署和事后放行一律不派', () => {
  const late = { ...release, seenAt: at(1440) }
  assert.deepEqual(read([approval, late], 1439).pending, [])
  assert.deepEqual(read([approval, late], 1441).pending, ids)
  for (const events of [
    [release],
    [{ ...approval, seenAt: at(11) }, release],
    [approval, { ...release, at: at(30) }],
    [
      { ...approval, until: at(60) },
      { ...release, at: at(40) },
    ],
    [approval, { ...release, builds: { ...builds, item3: 'wrong' } }],
    [approval, { ...release, builds: { item0: builds.item0 } }],
    [...live, event('batch', 'revoke', 7, { for: approval.id })],
    [...live, event('batch', 'revoke', 13, { for: approval.id })],
    [...live, event('batch', 'released', 13, { builds })],
    [...live, event(ids[3], 'stop', 7, { note: '发布前叫停' })],
    [...live, event(ids[3], 'revision', 12, { rev: 'new' })],
    [...live, event(ids[3], 'withdraw', 12, { rev: builds.item3 })],
  ]) {
    const current = read(events, 1441)
    assert.deepEqual(current.pending, [])
    assert.equal(current.item('batch').status, 'risk')
  }
})

test('已处理的旧评审不冒充上线验收，关联错误的接手和投递不占用本次验证', () => {
  const ref = ids[0]
  const comment = event(ref, 'comment', 0, { note: '上线前评审' })
  const current = read([
    ...live,
    comment,
    event(ref, 'started', 1, { for: comment.id, note: '已接手评论' }),
    event(ref, 'resolved', 2, { for: comment.id }),
    event(ref, 'test', 11, { rev: builds[ref], env: 'staging', result: 'ok' }),
    { ...start(ref), for: 'previous' },
    { ...delivery(ref, 'queued'), for: 'previous' },
  ])
  assert.equal(current.item(ref).releaseCheck, release.id)
  assert.equal(current.stats.ignored, 2)
})

const ref = 'merged'
const merged = { id: ref, project: 'Atlas', owner: '原会话', title: '跟进已合入的改动', goal: 'follow' }
const follow = (...events) => replay({ schema: 1, work: [merged], events, asOf: at(90) }).items[0]
const deployed = event(ref, 'deployed', 5, {
  change: 'merge-v2',
  rev: 'build73',
  env: 'production',
  windows: 2,
  evidenceUrl: 'https://deploy.example.invalid/build/73',
  note: '生产部署清单确认 build73 包含 merge-v2',
})
const observed = (minute, extra) => sample(ref, minute, { rev: deployed.rev, ...extra })
const again = { ...deployed, id: 'again', at: at(12) }

test('外部合入跟进必须有完整生产部署依据才能转入只读观察，不能自行测试、放行或发布', () => {
  const waiting = follow(event(ref, 'listening', 1), observed(2), observed(3))
  assert.equal(waiting.status, 'wait')
  assert.equal(waiting.releaseCheck, undefined)
  for (const key of ['change', 'rev', 'env', 'windows', 'evidenceUrl', 'note']) {
    const incomplete = { ...deployed }
    delete incomplete[key]
    assert.throws(() => follow(incomplete), key)
  }
  for (const invalid of [
    { change: ' ' },
    { rev: ' ' },
    { env: 'staging' },
    { windows: 0 },
    { windows: 1.5 },
    { evidenceUrl: '不是链接' },
    { note: ' ' },
    { result: 'ok' },
  ])
    assert.throws(() => follow({ ...deployed, ...invalid }), JSON.stringify(invalid))
  for (const action of [ready[3], approval, release])
    assert.throws(() => follow(deployed, { ...action, ref, at: at(9) }), action.kind)
})

test('部署清除先前等待，原会话只接一次。普通结果不能代替同构建两个有流量的完整生产时段', () => {
  const events = [event(ref, 'listening', 1), observed(2), deployed]
  const pending = follow(...events, again)
  assert.equal(pending.status, 'go')
  assert.equal(pending.releaseCheck, deployed.id)
  assert.equal(pending.deployed, deployed.rev)
  events.push(event(ref, 'delivery', 6, { for: deployed.id, state: 'queued' }))
  assert.equal(follow(...events, again).releaseCheck, undefined)
  events.push(event(ref, 'started', 7, { for: deployed.id, note: '已接手核对生产指标' }))
  assert.equal(follow(...events).status, 'active')
  events.push(
    event(ref, 'listening', 8),
    event(ref, 'result', 9, { note: '已检查' }),
    again,
    observed(13, { rev: deployed.change }),
    observed(14, { env: 'staging' }),
    observed(15, { requests: 0 }),
    observed(16, { complete: false }),
    observed(17),
    observed(18, { window: 'w17' }),
  )
  assert.equal(follow(...events).status, 'wait')
  assert.equal(follow(...events, observed(19)).status, 'done')
})

test('迟报不能顶替已派出的观察，也不能重开核实前已交付的跟进', () => {
  const backfill = { ...again, at: at(4) }
  const delayed = { ...backfill, seenAt: at(10) }
  const queued = event(ref, 'delivery', 6, { for: deployed.id, state: 'queued' })
  const finished = event(ref, 'result', 6, { note: '原约定已交付' })
  assert.equal(follow(deployed, queued, delayed).releaseCheck, undefined)
  assert.equal(follow(deployed, queued, backfill).releaseCheck, undefined)
  assert.equal(follow(event(ref, 'listening', 8), delayed).releaseCheck, delayed.id)
  assert.equal(follow(finished, delayed).status, 'done')
})

test('部署依据冲突时停止派工和验收，已停止或已交付的跟进不重开', () => {
  for (const conflict of [{ change: 'merge-v3' }, { rev: 'build74' }, { windows: 1 }]) {
    const events = [deployed, { ...again, ...conflict }]
    assert.equal(follow(...events).releaseCheck, undefined)
    assert.equal(follow(...events, observed(13), observed(14)).status, 'gap')
  }
  const stop = event(ref, 'stop', 1, { note: '停止跟进' })
  assert.equal(follow(stop, deployed).releaseCheck, undefined)
  assert.equal(follow(stop, event(ref, 'stopped', 2, { for: stop.id }), deployed).status, 'stop')
  const finished = follow(event(ref, 'result', 2, { note: '已完成原约定' }), deployed)
  assert.equal(finished.status, 'done')
  assert.equal(finished.deployed, undefined)
})

test('外部部署异常须对应原异常和生产构建复验，旧窗口重报不计入新一轮', () => {
  const issue = observed(8, { result: 'issue' })
  const events = [deployed, event(ref, 'listening', 6), observed(7), issue]
  assert.equal(follow(...events).incident, issue.id)
  const retry = event(ref, 'recheck', 10, { for: issue.id, rev: deployed.rev, note: '上游已恢复，重新留样' })
  for (const wrong of [{ for: deployed.id }, { rev: deployed.change }])
    assert.notEqual(follow(...events, { ...retry, ...wrong }, observed(11), observed(12)).status, 'done')
  events.push(retry, observed(11, { window: 'w7' }), observed(12))
  assert.equal(follow(...events).status, 'wait')
  assert.equal(follow(...events, observed(13)).status, 'done')
})
