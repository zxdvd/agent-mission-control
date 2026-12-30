import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { replay } from './engine.mjs'
import { openStore } from './store.mjs'
import { notifyDecision, delegateTask } from './conversation.mjs'
import { checkTurn } from './turn-end.mjs'
import { createApp } from './server.mjs'

const at = (n) => new Date(Date.UTC(2026, 0, 1, 0, n)).toISOString()
const project = 'Atlas'
const ref = 'mr'
const origin = 'gerrit_' + 'c'.repeat(64)
const evidenceUrl = 'https://review.example.invalid/c/7/4'
const work = [{ project, goal: 'test', id: ref, title: '批量查询', owner: '原会话', env: 'stage' }]
const event = (id, kind, n, fields = {}) => ({ id, kind, ref, at: at(n), ...fields })
const risk = { id: 'R3', outcome: 'needs_decision', note: '还缺一项超出委托的修订', evidenceUrl }
const review = event('read', 'review', 1, {
  signal: 'snapshot',
  origin,
  patch: 'PS4',
  evidenceUrl,
  open: [],
  handled: [risk],
})
const q = event('q', 'question', 2, {
  for: review.id,
  note: '批量接口的返回顺序可能变化。本次是否也统一顺序？',
  options: ['先保持原顺序', '本次统一顺序'],
  recommended: '先保持原顺序',
  fallback: '维持原范围，暂不新增修改',
  evidenceUrl,
})
const a = event('a', 'answer', 3, { for: q.id, note: '只做这次的修订，保留现有顺序。' })
const receipt = event('r', 'receipt', 4, { for: a.id, party: project, note: '已接收，回到原评审核对' })
const next = event('next', 'review', 5, { signal: 'patch', origin, patch: 'PS5', note: '版本更新' })
const closed = event('closed', 'review', 6, {
  signal: 'evidence',
  origin,
  patch: 'PS4',
  evidenceUrl,
  note: '核实处置',
  handled: [{ ...risk, outcome: 'changed', note: '已增加顺序用例' }],
})
const decided = (events) => replay({ schema: 1, work, events, asOf: at(10) })
const item = (...events) => decided(events).items[0]

test('建议留在原事项，只有明确的取舍进入 Inbox，答复与收件都不能充当修复', () => {
  const result = event('advice', 'result', 2, { for: review.id, note: '建议用户决定是否修订' })
  assert.equal(decided([review, result]).stats.ask, 0)
  assert.equal(item(review, result, q).status, 'ask') // same instant, explicit question takes precedence
  assert.equal(item(review, result, { ...q, at: at(3) }).status, 'gap')
  assert.equal(item(review, q).status, 'ask')
  assert.deepEqual(item(review, q).parties, [project])
  assert.match(item(review, q).detail, /PS4.*统一顺序/)
  assert.deepEqual(item(review, q, a).missing, [project])
  assert.equal(item(review, q, a, receipt).status, 'gap')
  assert.match(item(review, q, a, receipt).next, /实际处理依据/)
  assert.equal(item(review, q, a, receipt, closed).review.assessment, undefined)
  assert.equal(item(review, q, a, receipt, closed).status, 'go')
  assert.equal(item(review, q, a, receipt, next).review.assessment, undefined)
  assert.equal(decided([receipt, a, q, review, a]).stats.ask, 0)
  assert.throws(() => item(review, { ...q, for: undefined }), /for/)
  assert.throws(() => item(review, { ...q, recommended: undefined }), /选项/)
  assert.throws(() => item(review, q, a, { ...receipt, party: 'Elsewhere' }), /接收方/)
})

test('缺少风险、换版、更正依据、到期、暂停和错误编号均使本次答复无效', () => {
  const changed = { ...review, id: 'diff', at: at(3), handled: [{ ...risk, note: '新风险与原选项无关' }] }
  for (const history of [
    [q],
    [review, q, next],
    [review, q, changed],
    [review, q, closed],
    [review, { ...q, until: at(7) }],
    [review, q, event('stop', 'stop', 4, { note: '暂停' })],
    [review, { ...q, for: 'wrong' }],
  ]) {
    const r = decided([...history, { ...a, at: at(7) }, { ...receipt, at: at(8) }])
    assert.equal(r.stats.ask, 0)
    for (const id of [a.id, receipt.id]) assert.ok(r.timeline.find((e) => e.id === id).reason, id)
    assert.equal(r.items[0].missing, undefined)
  }
  const same = { ...review, id: 'readAgain', at: at(3) }
  assert.equal(item(review, q, same).status, 'ask')
  const reply = decided([review, q, a, { ...a, id: 'other', at: at(4), note: '第二个窗口的不同选择' }])
  assert.ok(reply.timeline.find((e) => e.id === 'other').reason)
  assert.match(reply.items[0].detail, /现有顺序/)
})

test('迟到的风险和提问不能事后为本人补出一个决定', () => {
  for (const rows of [
    [{ ...review, seenAt: at(5) }, q, a],
    [review, { ...q, seenAt: at(5) }, a],
  ]) {
    const r = decided(rows)
    assert.ok(r.timeline.find((e) => e.id === a.id).reason)
    assert.equal(r.items[0].missing, undefined)
  }
  assert.equal(item(review, { ...q, seenAt: a.at }, a).missing[0], project)
})

const session = '00000000-0000-4000-8000-000000000772'
function isolated(t) {
  const root = mkdtempSync(join(tmpdir(), 'pmc-choice-'))
  const path = join(root, 'db.sqlite')
  const log = join(root, 'calls')
  const env = {
    PATH: root,
    HOME: root,
    CODEX_HOME: root,
    PMC_RUNNERS: join(root, 'runners.json'),
    PMC_CODEX_BIN: join(root, 'codex'),
  }
  const old = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]))
  Object.assign(process.env, env)
  const store = openStore(path)
  const { app, close } = createApp(path)
  t.after(() => {
    close()
    store.close()
    for (const [k, v] of Object.entries(old)) {
      if (v === undefined) delete process.env[k]
      else process.env[k] = v
    }
    rmSync(root, { recursive: true, force: true })
  })
  writeFileSync(env.PMC_RUNNERS, JSON.stringify({ projects: [{ project, session }] }))
  writeFileSync(
    env.PMC_CODEX_BIN,
    `#!${process.execPath}
require('node:fs').appendFileSync(${JSON.stringify(log)},JSON.stringify(process.argv.slice(2))+'\\n')`,
    { mode: 0o700 },
  )
  const calls = () => readFileSync(log, 'utf8').trim().split('\n').map(JSON.parse)
  const post = (revision, event) =>
    app.request('http://localhost/api/write', {
      method: 'POST',
      headers: { Host: 'localhost', 'X-PMC': 'desk', 'Content-Type': 'application/json' },
      body: JSON.stringify({ revision, interactive: true, notify: true, changes: { events: [event] } }),
    })
  const bindReview = (origin) =>
    writeFileSync(
      env.PMC_RUNNERS,
      JSON.stringify({
        projects: [{ project, session }],
        bindings: [
          {
            project,
            ref,
            session: '00000000-0000-4000-8000-000000000773',
            origin,
            goal: 'test',
            enabled: true,
            after: at(0),
          },
        ],
      }),
    )
  return { store, path, calls, post, bindReview }
}
test(
  '混入另一来源的同名评审时，桌面、提交、转达都只依据当前绑定',
  {
    skip: process.platform === 'win32' && 'requires a POSIX queue fixture',
  },
  async (t) => {
    const { store, path, calls, post, bindReview } = isolated(t)
    const other = 'gerrit_' + 'f'.repeat(64)
    store.append({ work, events: [{ ...review, id: 'different-source', origin: other, at: at(0) }, review, q] })
    assert.equal((await post(store.version(), a)).status, 409)
    bindReview(other)
    assert.equal((await post(store.version(), a)).status, 409)
    bindReview(origin)
    const response = await post(store.version(), a)
    assert.equal(response.status, 200)
    assert.equal((await response.json()).notices[0].state, 'queued')
    const turn = await checkTurn(path, { threadId: session, turnId: 'after-question' })
    assert.deepEqual(turn, { checked: 1, gaps: [{ ref, kind: 'start' }], dispatch: [] })
    bindReview(other)
    assert.deepEqual((await checkTurn(path, { threadId: session, turnId: 'changed-source' })).gaps, [])
    assert.deepEqual(await notifyDecision(store, ref, a.id, path), [])
    assert.equal(calls().length, 1)
  },
)
test(
  '两台桌面答同一问题，只有一次发到提问项目，收到后仍欠依据，换版不续发',
  { skip: process.platform === 'win32' && 'requires a POSIX queue fixture' },
  async (t) => {
    const { store, path, calls, post } = isolated(t)
    store.append({ work, events: [review, q, { ...q, id: 'stale', for: 'unrelated', at: at(3) }] })
    const revision = store.version()
    const response = await post(revision, a)
    assert.equal(response.status, 200)
    assert.equal((await response.json()).notices[0].state, 'queued')
    assert.equal((await post(revision, { ...a, id: 'stale_answer' })).status, 409)
    assert.equal((await post(store.version(), { ...a, id: 'repeat_answer' })).status, 409)
    assert.equal((await notifyDecision(store, ref, a.id, path))[0].state, 'duplicate')
    assert.equal(calls().length, 1)
    assert.equal(calls()[0][2], session)
    const text = calls()[0][4]
    assert.match(text, /PS4/)
    assert.ok(text.includes(a.note))
    assert.match(text, /实际处置证据/)
    const gaps = async () => (await checkTurn(path, { threadId: session, turnId: 'turn' })).gaps
    assert.deepEqual(await gaps(), [{ ref, kind: 'start' }])
    store.append({ events: [{ ...receipt, at: new Date().toISOString() }] })
    assert.deepEqual(await gaps(), [{ ref, kind: 'result' }])
    store.append({ events: [{ ...next, at: new Date().toISOString() }] })
    assert.deepEqual(await gaps(), [])
    assert.deepEqual(await notifyDecision(store, ref, a.id, path), [])
    assert.equal(calls().length, 1)
  },
)

test(
  '共享待评队列只暂停可选改动，不阻塞已交办事项、告警和补证。看过本版即解除',
  { skip: process.platform === 'win32' && 'requires a POSIX queue fixture' },
  async (t) => {
    const { store, path, calls } = isolated(t)
    const task = {
      project,
      id: 'night',
      goal: 'task',
      title: '优化延迟',
      owner: '原会话',
      exploreUntil: '无可验证收益时收尾',
    }
    const watch = { project, id: 'ops', goal: 'watch', rev: 'b', owner: '值班', title: '线上观察' }
    const offer = {
      why: '末页',
      change: '删除重复请求',
      tests: '用例已通过',
      risk: '边界',
      suggestion: '请看末页',
    }
    const ready = { ...review, ref: 'ready', id: 'offer', handled: [], offer, authored: true }
    const waiting = { ...review, handled: [], open: ['gap'] }
    store.append({
      work: [...work, { ...work[0], project: 'Other', id: 'ready' }, task, watch],
      events: [
        waiting,
        { ...waiting, at: at(2), id: 'cleared', open: [] },
        ready,
        event('issue', 'sample', 3, {
          ref: 'ops',
          rev: 'b',
          env: 'production',
          window: 'w',
          requests: 2,
          complete: true,
          result: 'issue',
        }),
      ],
    })
    const current = (id) => replay(store.read()).items.find((i) => i.id === id)
    assert.equal(current('night').pendingReviews, 1)
    assert.equal(current(ref).review.action, 'proof')
    assert.equal(current(ref).pendingReviews, undefined)
    assert.equal(current('ops').incident, 'issue')
    assert.equal((await delegateTask(store, 'night', store.version(), path)).state, 'queued')
    assert.match(calls()[0][4], /--json show -- 'night'/)
    assert.match(calls()[0][4], /当前有 1 份.*暂缓新增可选改动.*线上异常和补证照常/)
    const { offer: sent, ...read } = ready
    store.append({
      events: [{ ...read, id: 'seen', at: at(4), reviewed: { patch: 'PS4', evidenceUrl } }],
    })
    assert.equal(current('night').pendingReviews, undefined)
    assert.equal(calls().length, 1)
  },
)
