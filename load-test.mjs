// Synthetic replay, offline. Only the 148 identities come from sample.json.
import { readFileSync } from 'node:fs'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

const sample = JSON.parse(readFileSync(new URL('./sample.json', import.meta.url), 'utf8'))
const work = sample.work.map(({ id, project, title, owner }) => ({ id, project, title, owner }))
const projects = [...new Set(work.map((w) => w.project))]
assert.equal(work.length, 148)
assert.equal(projects.length, 6)
assert.equal(new Set(work.map((w) => w.id)).size, work.length)
const clock = (minute) => new Date(Date.UTC(2026, 11, 21, 1, minute)).toISOString()
const events = [],
  batches = [],
  expected = new Map()
function emit(ref, minute, kind, fields = {}, seen = minute) {
  const id = 'signal-' + String(events.length + 1).padStart(4, '0')
  events.push({ id, ref, kind, at: clock(minute), seenAt: clock(seen), ...fields })
  return id
}
function assign(index, goal, status, options = {}) {
  const w = Object.assign(work[index], { goal, ...options })
  expected.set(w.id, status)
  return w.id
}
const rev = 'r8',
  env = 'staging'
function observe(id, minute, window, requests, extra = {}) {
  emit(id, minute, 'sample', {
    rev,
    env: 'production',
    window,
    complete: true,
    requests,
    result: 'ok',
    ...extra,
  })
}
function tested(id) {
  emit(id, 1, 'revision', { rev })
  emit(id, 2, 'ci', { rev, result: 'ok' })
  emit(id, 3, 'stage', { rev, env, result: 'ok' })
  emit(id, 4, 'test', { rev, env, result: 'ok' })
}

// Two release records are additional to the 148 jobs. Only one was deployed.
for (const [batch, indices] of [
  ['load-live', [0, 1]],
  ['load-expired', [2]],
]) {
  const items = indices.map((i) => assign(i, 'production', i === 0 ? 'done' : 'wait', { env }))
  const builds = Object.fromEntries(items.map((id) => [id, rev]))
  for (const id of items) tested(id)
  batches.push({
    id: batch,
    title: batch,
    project: work[indices[0]].project,
    owner: '发布负责人',
    closeAt: clock(50),
    items,
  })
  emit(batch, 6, 'approve', { builds, until: clock(20) })
  expected.set(batch, batch === 'load-live' ? 'done' : 'gap')
  if (batch === 'load-live') emit(batch, 8, 'released', { builds })
}
emit(work[1].id, 9, 'listening')
observe(work[0].id, 10, 'first', 22)
observe(work[1].id, 10, 'first', 0)

// The third receipt occurred at minute 12, but was visible only at minute 35.
const parties = projects.slice(0, 3)
for (const index of [3, 4, 5]) {
  const id = assign(index, 'shared', ['ask', 'done', 'gap'][index - 3], { parties })
  const q = emit(id, 1, 'question', {
    note: '设备冲突',
    fallback: '保持原预约',
    urgent: true,
    until: clock(90),
  })
  if (index !== 3) {
    const a = emit(id, 7, 'answer', { for: q, note: '按原顺序验证' })
    const receipt = (party) => ({ for: a, party, note: '原执行端确认接手' })
    emit(id, 8, 'receipt', receipt(parties[0]))
    emit(id, 9, 'receipt', receipt(parties[1]))
    if (index === 4) emit(id, 12, 'receipt', receipt(parties[2]), 35)
  }
}
observe(assign(6, 'watch', 'go', { rev }), 12, 'error', 8, { result: 'issue' })
const redeployed = assign(7, 'test', 'go', { env })
tested(redeployed)
emit(redeployed, 6, 'stage', { rev, env, result: 'ok' })

// Fourteen groups cover each of the following ten cases.
for (let n = 8; n < work.length; n += 10) {
  for (const confirmed of [true, false]) {
    const id = assign(n + Number(!confirmed), 'analysis', confirmed ? 'stop' : 'gap')
    const stop = emit(id, 1, 'stop', { note: '撤销本轮评审' })
    if (confirmed) emit(id, 2, 'stopped', { for: stop })
    emit(id, 3, 'comment', { note: '旧评审又来了一条通知' })
  }
  const lost = assign(n + 2, 'follow', 'gap')
  emit(lost, 1, 'listening')
  emit(lost, 2, 'offline')
  emit(assign(n + 3, 'follow', 'wait'), 1, 'listening')
  emit(assign(n + 4, 'analysis', 'go'), 2, 'comment', { note: '仅分析评论' })
  const empty = assign(n + 5, 'watch', 'wait', { rev, windows: 2 })
  emit(empty, 1, 'listening')
  observe(empty, 2, 'valid', 5)
  observe(empty, 3, 'valid', 5) // A different notification for the same window.
  observe(empty, 4, 'empty', 0)
  observe(empty, 5, 'partial', 8, { complete: false })
  tested(assign(n + 6, 'test', 'done', { env }))
  const pending = assign(n + 7, 'test', 'go', { env })
  emit(pending, 1, 'revision', { rev })
  emit(pending, 2, 'ci', { rev, result: 'ok' })
  emit(pending, 3, 'stage', { rev, env: 'other', result: 'ok' })
  const conflict = assign(n + 8, 'watch', 'gap', { rev })
  observe(conflict, 1, 'same', 0)
  observe(conflict, 2, 'same', 12)
  emit(assign(n + 9, 'follow', 'done'), 2, 'result', { note: '原负责人交付了约定结果' })
}

const byTime = (a, b) => a.at.localeCompare(b.at) || a.id.localeCompare(b.id)
events.sort(byTime)
const base = { schema: 1, work, batches, events, asOf: clock(60) }
const noisy = [...events]
const copies = work.length * 80
for (let i = 0; i < copies; i++) {
  const e = events[i % events.length]
  noisy.push({ ...e, seenAt: new Date(Date.parse(e.seenAt) + ((i % 24) + 1) * 60000).toISOString() })
}
let seed = 817
for (let n = noisy.length - 1; n > 0; n--) {
  seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
  const j = seed % (n + 1)
  ;[noisy[j], noisy[n]] = [noisy[n], noisy[j]]
}
assert.ok(noisy.some((e, i) => i && e.at < noisy[i - 1].at))
const checks = []
for (const minute of [15, 25, 60]) {
  const cut = clock(minute)
  const clean = replay(base, cut)
  const run = replay({ ...base, events: noisy }, cut)
  const { visible, duplicates, ...stats } = run.stats
  assert.equal(visible, noisy.filter((e) => e.seenAt <= cut).length)
  assert.equal(clean.stats.distinct, events.filter((e) => e.seenAt <= cut).length)
  assert.equal(clean.stats.duplicates, 0)
  assert.equal(duplicates, visible - clean.stats.distinct)
  assert.deepEqual(run.stats, { ...clean.stats, visible, duplicates })
  assert.deepEqual(run.items, clean.items)
  assert.deepEqual(run.timeline, clean.timeline)
  const items = new Map(run.items.map((item) => [item.id, item]))
  assert.equal(items.size, work.length + batches.length)
  assert.equal(items.size, expected.size)
  for (const [id, verdict] of expected) {
    const actual = items.get(id)
    const answer =
      id === 'load-expired' && minute < 20 ? 'wait' : id === work[4].id && minute < 35 ? 'gap' : verdict
    assert.equal(actual.status, answer, id + ' @ ' + minute)
    assert.ok(actual.trail.length, id + ' lacks evidence')
  }
  if (minute < 35) assert.deepEqual(items.get(work[4].id).missing, [parties[2]])
  assert.deepEqual(items.get(work[5].id).missing, [parties[2]])
  assert.equal(stats.ask, 1)
  assert.equal(run.items.filter((x) => x.urgent).length, 1)
  if (minute === 60) assert.equal(duplicates, copies)
  checks.push({ minute, visible, duplicates, ...stats })
}
console.log(JSON.stringify({ mode: '合成回放，仅检验判断结果，无外部执行', checks }, null, 2))
