// An isolated SQLite store and a fake queue command. Never contact a real agent.
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, existsSync, readFileSync, rmSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { checkTurn } from './turn-end.mjs'
import { liveRoute } from './dispatch.mjs'
import { bindings } from './link.mjs'
import { openStore } from './store.mjs'

const main = '00000000-0000-4000-8000-000000000022'
const review = '00000000-0000-4000-8000-000000000023'
const other = '00000000-0000-4000-8000-000000000024'
const turn = (threadId) => ({ threadId, turnId: 'turn-fixture' })
const notice = (id) => ({
  type: 'agent-turn-complete',
  'thread-id': id,
  'turn-id': 'turn-fixture',
  'input-messages': ['private-body'],
  'last-assistant-message': 'private-answer',
})
const at = (n) => new Date(Date.UTC(2025, 0, 1, 0, 0, n)).toISOString()
const origin = 'gitlab_' + 'a'.repeat(64)
const bound = {
  project: 'Atlas',
  session: review,
  enabled: true,
  goal: 'test',
  after: at(1),
  ref: 'mr',
  origin,
}
const work = (id, goal = 'task') => ({
  id,
  project: 'Atlas',
  goal,
  title: 'private-title',
  owner: 'private-owner',
  ...(goal === 'test' ? { env: 'stage' } : {}),
})
const ev = (ref, kind, n, more = {}) => ({ ref, id: ref + '_' + n, at: at(n), kind, ...more })
const queued = (ref) => ev(ref, 'delivery', 1, { for: ref, state: 'queued' })
const stage = [
  ev('mr', 'revision', 2, { rev: 'r1' }),
  ev('mr', 'ci', 3, { rev: 'r1', origin, result: 'ok' }),
  ev('mr', 'stage', 4, { rev: 'r1', env: 'stage', origin, result: 'ok' }),
]

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'pmc turn '))
  const db = join(root, 'test.sqlite')
  const runner = join(root, 'bindings.json')
  const cli = join(root, 'mock.mjs')
  const log = join(root, 'calls.jsonl')
  const env = { HOME: root, CODEX_HOME: root, PATH: root, PMC_RUNNERS: runner, PMC_CODEX_BIN: cli }
  const saved = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]))
  Object.assign(process.env, env)
  const store = openStore(db)
  t.after(() => {
    store.close()
    for (const [k, v] of Object.entries(saved)) {
      if (v === undefined) delete process.env[k]
      else process.env[k] = v
    }
    rmSync(root, { recursive: true, force: true })
  })
  writeFileSync(
    cli,
    `#!${process.execPath}
    import { appendFileSync } from 'node:fs'
    appendFileSync(${JSON.stringify(log)}, JSON.stringify(process.argv.slice(2))+'\\n')
  `,
    { mode: 0o700 },
  )
  const configure = (entry = bound) =>
    writeFileSync(
      runner,
      JSON.stringify({
        projects: [{ session: main, project: 'Atlas' }],
        bindings: [entry],
      }),
    )
  configure()
  store.append({ work: [work('mr', 'test')] })
  const live = (events) => store.append({ events }, undefined, { fresh: [], route: liveRoute(bindings()) })
  const calls = () => (existsSync(log) ? readFileSync(log, 'utf8').trim().split('\n').map(JSON.parse) : [])
  return { db, store, calls, configure, live }
}

test('Only exact bound thread IDs, never a Stop session, name, other event or new database', async (t) => {
  const { db, store, calls } = fixture(t)
  for (const value of [
    null,
    {},
    turn('Atlas'),
    { threadId: main },
    { type: 'other', ...turn(main) },
    { hook_event_name: 'Stop', session_id: main, turn_id: 't1' },
  ])
    await assert.rejects(checkTurn(db, value), /threadId/)
  const v = store.version()
  assert.deepEqual(await checkTurn(db, turn(other)), { checked: 0, gaps: [], dispatch: [] })
  const absent = db + '.absent'
  await assert.rejects(checkTurn(absent, turn(main)), /已有 PMC/)
  assert.equal(existsSync(absent), false)
  writeFileSync(absent, '')
  await assert.rejects(checkTurn(absent, turn(main)), /已有 PMC/)
  assert.equal(readFileSync(absent).length, 0)
  assert.equal(store.version(), v)
  assert.deepEqual(calls(), [])
})

test('Project gaps reflect actual sends and pending replies, never a transcript or invented receipt', async (t) => {
  const { db, store, calls, live } = fixture(t)
  const note = { project: 'Atlas', at: at(1), author: 'user', text: 'private-user-text' }
  store.append({
    notes: [
      { ...note, id: 'open' },
      { ...note, id: 'local', local: true },
      { ...note, id: 'other', project: 'Harbor' },
      { ...note, id: 'replied' },
      { ...note, id: 'ack', author: 'delivery', replyTo: 'open', state: 'queued' },
      { ...note, id: 'reply', author: 'agent', replyTo: 'replied' },
    ],
    work: ['todo', 'active', 'waiting', 'stopped', 'done', 'unsent'].map((ref) => work(ref)),
    events: [
      ...['todo', 'active', 'waiting', 'stopped', 'done'].map(queued),
      ev('active', 'started', 2, { note: 'private-task' }),
      ev('waiting', 'started', 2, { note: 'private-task' }),
      ev('waiting', 'listening', 3),
      ev('stopped', 'stop', 2, { note: 'private-stop' }),
      ev('done', 'result', 2, { note: 'private-result' }),
    ],
  })
  live(stage)
  const before = store.version()
  const msg = notice(main.toUpperCase())
  Object.defineProperty(msg, 'last-assistant-message', {
    get() {
      throw Error('must not inspect text')
    },
  })
  const result = await checkTurn(db, msg)
  assert.equal(result.checked, 1)
  assert.deepEqual(result.gaps.map((g) => g.ref + '/' + g.kind).sort(), [
    'active/result',
    'open/reply',
    'todo/start',
  ])
  assert.doesNotMatch(JSON.stringify(result), /private|turn-fixture/)
  assert.deepEqual(result.dispatch, [])
  assert.deepEqual(calls(), [])
  assert.equal(store.version(), before)
})

test(
  'One live stage is revisited once across duplicate turns, a queue receipt still needs a start',
  {
    skip: process.platform === 'win32' && 'POSIX fake executable',
  },
  async (t) => {
    const { db, store, calls, live } = fixture(t)
    live(stage)
    const before = store.version()
    assert.deepEqual(await checkTurn(db, turn(review), true), { checked: 1, gaps: [], dispatch: [] })
    assert.equal(store.version(), before)
    const results = await Promise.all([checkTurn(db, notice(review)), checkTurn(db, turn(review))])
    assert.equal(results.flatMap((x) => x.dispatch).filter((r) => r.state === 'queued').length, 1)
    assert.deepEqual((await checkTurn(db, turn(review))).gaps, [{ ref: 'mr', kind: 'start' }])
    assert.equal(calls().length, 1)
    assert.deepEqual(calls()[0].slice(0, 3), ['queue', '--thread', review])
    assert.match(calls()[0][4], /mr_4/)
    assert.doesNotMatch(JSON.stringify(calls()), /private-|turn-fixture/)
    assert.deepEqual(
      store
        .read()
        .events.slice(3)
        .map((e) => e.kind),
      ['delivery', 'delivery'],
    )
    const started = store.read().events.at(-1).at
    store.append({ events: [ev('mr', 'started', 5, { for: 'mr_4', at: started, note: 'private-start' })] })
    assert.deepEqual((await checkTurn(db, turn(review))).gaps, [{ ref: 'mr', kind: 'result' }])
    store.append({ events: [ev('mr', 'listening', 6, { at: new Date().toISOString() })] })
    assert.deepEqual((await checkTurn(db, turn(review))).gaps, [])
    assert.equal(calls().length, 1)
  },
)

test('另一晚仍在叫停后运行，轮末照查独立失败的结果，整项叫停不再催', async (t) => {
  const { db, store } = fixture(t)
  const ref = 'night'
  store.append({
    work: [work(ref, 'schedule')],
    events: [
      ev(ref, 'scheduled', 1, { due: at(5) }),
      ev(ref, 'stop', 2, { for: 'night_1', note: '跳过这一轮' }),
      ev(ref, 'run', 3, { for: 'night_1', result: 'ok' }),
      ev(ref, 'scheduled', 4, { due: at(9) }),
      ev(ref, 'run', 6, { for: 'night_4', result: 'failed' }),
      ev(ref, 'delivery', 7, { for: 'night_6', state: 'queued' }),
      ev(ref, 'started', 8, { for: 'night_6', note: '本轮在查' }),
    ],
  })
  const gaps = async () => (await checkTurn(db, turn(main))).gaps
  assert.deepEqual(await gaps(), [{ ref, kind: 'result' }])
  store.append({ events: [ev(ref, 'stop', 10, { note: '整项停止' })] })
  assert.deepEqual(await gaps(), [])
})

test('另一晚没回执不能让已接手的原核查变成未接手，重试成功后不再催', async (t) => {
  const { db, store, calls } = fixture(t)
  const ref = 'night'
  store.append({
    work: [work(ref, 'schedule')],
    events: [
      ev(ref, 'scheduled', 1, { due: at(5) }),
      ev(ref, 'run', 2, { for: 'night_1', result: 'failed' }),
      ev(ref, 'delivery', 3, { for: 'night_2', state: 'queued' }),
      ev(ref, 'scheduled', 10, { due: at(15) }),
    ],
  })
  const gaps = async () => (await checkTurn(db, turn(main))).gaps
  assert.deepEqual(await gaps(), [{ ref, kind: 'start' }])
  store.append({ events: [ev(ref, 'started', 4, { for: 'night_2', note: '已接手失败轮次' })] })
  assert.deepEqual(await gaps(), [{ ref, kind: 'result' }])
  store.append({ events: [ev(ref, 'run', 6, { for: 'night_1', retryOf: 'night_2', result: 'ok' })] })
  assert.deepEqual(await gaps(), [])
  assert.deepEqual(calls(), [])
})

test('Analysis-only delivery remains a gap until its own reply, never dispatches another comment', async (t) => {
  const { db, store, configure, calls } = fixture(t)
  configure({ ...bound, ref: 'analysis', goal: 'analysis' })
  store.append({
    work: [work('analysis', 'analysis')],
    events: [
      ev('analysis', 'comment', 2, { origin, note: 'private-comment' }),
      ev('analysis', 'delivery', 3, { for: 'analysis_2', state: 'queued' }),
      ev('analysis', 'resolved', 4, { for: 'wrong-comment' }),
    ],
  })
  assert.deepEqual(await checkTurn(db, notice(review)), {
    checked: 1,
    gaps: [{ ref: 'analysis', kind: 'start' }],
    dispatch: [],
  })
  store.append({ events: [ev('analysis', 'started', 5, { for: 'analysis_2', note: 'private-start' })] })
  assert.deepEqual((await checkTurn(db, turn(review))).gaps, [{ ref: 'analysis', kind: 'result' }])
  store.append({
    events: [
      ev('analysis', 'resolved', 6, { for: 'analysis_2' }),
      ev('analysis', 'comment', 7, { origin, note: 'new-private-comment' }),
    ],
  })
  assert.deepEqual(await checkTurn(db, notice(review)), { checked: 1, gaps: [], dispatch: [] })
  assert.deepEqual(calls(), [])
})

test('Imported steps, changed bindings, stopped work and historical comments never ride a completion', async (t) => {
  const { db, store, configure, live, calls } = fixture(t)
  store.append({ events: stage.slice(0, 2) })
  await checkTurn(db, turn(review))
  live(stage.slice(2))
  configure({ ...bound, session: other })
  assert.equal((await checkTurn(db, turn(review))).checked, 0)
  await checkTurn(db, turn(other))
  configure()
  store.append({
    events: [
      ev('mr', 'stop', 5, { note: 'private', scope: 'verification' }),
      ev('mr', 'comment', 6, { note: 'private', origin }),
    ],
  })
  await checkTurn(db, turn(review))
  assert.deepEqual(calls(), [])
  assert.equal(
    store.read().events.some((e) => e.kind === 'delivery'),
    false,
  )
})

test(
  '作者交付缺口只交回原会话一次。轮末区分待接手、欠判断与暂缓',
  {
    skip: process.platform === 'win32' && 'POSIX fake executable',
  },
  async (t) => {
    const { db, store, calls, live } = fixture(t)
    const readback = {
      origin,
      patch: 'b'.repeat(40),
      signal: 'snapshot',
      authored: true,
      open: [],
      evidenceUrl: 'https://gitlab.example.invalid/core/18',
    }
    live([ev('mr', 'review', 3, readback)])
    const check = () => checkTurn(db, turn(review))
    assert.equal((await checkTurn(db, turn(main))).dispatch.length, 0)
    assert.equal((await check()).dispatch[0].count, 1)
    assert.match(calls()[0][4], /只读.*递交/)
    assert.deepEqual((await check()).gaps, [{ ref: 'mr', kind: 'start' }])
    const now = new Date().toISOString()
    store.append({ events: [ev('mr', 'started', 4, { at: now, for: 'mr_3', note: '接手' })] })
    assert.deepEqual((await check()).gaps, [{ ref: 'mr', kind: 'result' }])
    live([ev('mr', 'review', 5, { ...readback, at: new Date().toISOString() })])
    assert.equal((await check()).dispatch[0].count, 0)
    live([ev('mr', 'review', 6, { ...readback, at: new Date().toISOString(), hold: '待完整证据' })])
    assert.deepEqual((await check()).gaps, [])
    assert.equal(calls().length, 1)
  },
)

test(
  '补证要求项目会话判断，不再派原执行者。判断回执不授权修订，换人和导入不会偷跑',
  {
    skip: process.platform === 'win32' && 'POSIX fake executable',
  },
  async (t) => {
    const { db, store, calls, live, configure } = fixture(t)
    const evidenceUrl = 'https://fixture.example.invalid/project/review/42'
    const update = (n, id = 'item-A') =>
      ev('mr', 'review', n, {
        origin,
        patch: 'b'.repeat(40),
        signal: 'snapshot',
        evidenceUrl,
        open: [],
        handled: [{ id, outcome: 'needs_decision', note: 'private-finding', evidenceUrl }],
      })
    store.append({ events: [update(2)] })
    const finish = (id = review) => checkTurn(db, turn(id))
    assert.equal((await finish()).dispatch[0].count, 0)
    live([update(3)])
    assert.equal((await finish()).dispatch[0].count, 1)
    assert.deepEqual(calls()[0].slice(0, 3), ['queue', '--thread', main])
    assert.match(calls()[0][4], /只读.*判断/)
    assert.doesNotMatch(calls()[0][4], /private-finding/)
    assert.deepEqual((await finish()).gaps, [])
    assert.deepEqual((await finish(main)).gaps, [{ ref: 'mr', kind: 'start' }])
    const atNow = () => new Date().toISOString()
    store.append({ events: [ev('mr', 'started', 4, { at: atNow(), note: '项目会话已接手', for: 'mr_3' })] })
    assert.deepEqual((await finish(main)).gaps, [{ ref: 'mr', kind: 'result' }])
    store.append({ events: [ev('mr', 'result', 5, { at: atNow(), note: '建议另行确认范围', for: 'mr_3' })] })
    assert.deepEqual((await finish(main)).gaps, [])
    await finish()
    assert.equal(calls().length, 1)
    live([{ ...update(6, 'new-finding'), at: atNow() }])
    writeFileSync(
      process.env.PMC_RUNNERS,
      JSON.stringify({ projects: [{ project: 'Atlas', session: other }], bindings: [bound] }),
    )
    assert.equal((await finish()).dispatch[0].count, 0)
    assert.equal(calls().length, 1)
    configure()
  },
)
