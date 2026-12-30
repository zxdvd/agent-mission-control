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
