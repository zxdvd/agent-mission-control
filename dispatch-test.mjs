// Local-only integration test. Never call an installed Codex or use a real client profile.
// The fake CLI and SQLite databases are created in a fresh, private temp directory per test.
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, readFileSync, existsSync, rmSync } from 'node:fs'
import { once } from 'node:events'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { DatabaseSync } from 'node:sqlite'
import { Worker } from 'node:worker_threads'
import { execFileSync } from 'node:child_process'
import { dispatch } from './dispatch.mjs'
import { bindings, reviewOrigin } from './link.mjs'
import { openStore } from './store.mjs'
import { replay } from './engine.mjs'
import { convertReview } from './review.mjs'

const ref = 'lc18'
const session = '00000000-0000-4000-8000-000000000014'
const when = (n) => new Date(Date.UTC(2025, 0, 1, 0, 0, n)).toISOString()
const ev = (kind, id, n, extra = {}) => ({
  kind,
  id,
  ref,
  at: when(n),
  ...(['ci', 'stage', 'test'].includes(kind) ? { result: 'ok' } : {}),
  ...extra,
})
const comment = (id = 501, iid = 18) =>
  convertReview(
    'gitlab',
    {
      object_kind: 'note',
      project: { id: 88 },
      merge_request: { iid },
      object_attributes: { id, noteable_type: 'MergeRequest', note: 'private-body', created_at: when(5) },
    },
    ref,
    'fixture.example.invalid',
  )
const origin = comment().origin
// Use distinct CLI processes, as on a real host where the review worker,
// deployment webhook and turn-end callback arrive in separate writes.
function invoke(f, command, payload, ...flags) {
  const env = { ...process.env, NODE_ENV: 'production' }
  delete env.NODE_TEST_CONTEXT
  return JSON.parse(
    execFileSync(process.execPath, ['pmc.mjs', '--json', '--db', f.db, command, '-', ...flags], {
      input: JSON.stringify(payload),
      env,
      encoding: 'utf8',
    }),
  )
}
const local = (name, t, run) =>
  test(name, { skip: process.platform === 'win32' && 'POSIX test executable' }, async (ctx) => {
    const root = mkdtempSync(join(tmpdir(), 'pmc-CI-stage-review-'))
    const file = join(root, 'binding.json')
    const db = join(root, 'local.sqlite')
    const cli = join(root, 'fake-queue.mjs')
    const log = join(root, 'calls.jsonl')
    const env = {
      PMC_RUNNERS: file,
      PMC_CODEX_BIN: cli,
      PMC_DSH_BIN: join(root, 'dsh.mjs'),
      PMC_TEST_PRIVATE: 'never-forward-this',
      PATH: root,
      HOME: root,
      CODEX_HOME: root,
    }
    const previous = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]))
    const store = openStore(db)
    ctx.after(() => {
      store.close()
      for (const [key, value] of Object.entries(previous)) {
        if (value === undefined) delete process.env[key]
        else process.env[key] = value
      }
      rmSync(root, { recursive: true, force: true })
    })
    Object.assign(process.env, env)
    // Absolute interpreter and binary plus an empty PATH ensure a missing mock fails closed.
    writeFileSync(
      cli,
      `#!${process.execPath}
import { appendFileSync } from 'node:fs'
appendFileSync(${JSON.stringify(log)}, JSON.stringify({
  args:process.argv.slice(2), cwd:process.cwd(),
  leaked: Boolean(process.env.PMC_TEST_PRIVATE || process.env.PMC_RUNNERS)
})+'\\n')
console.log('result private-stdout completed successfully')
if (${JSON.stringify(t.mode)} === 'warning') console.error('private-stderr')
if (${JSON.stringify(t.mode)} === 'error') process.exitCode=7
`,
      { mode: 0o700 },
    )
    const work = {
      id: ref,
      project: 'Atlas',
      owner: 'existing-session',
      goal: t.goal ?? 'analysis',
      title: 'Review',
    }
    if (work.goal === 'test') work.env = 'staging'
    const binding = {
      enabled: true,
      ref,
      origin,
      session,
      goal: work.goal,
      after: when(1),
      project: work.project,
      cwd: root,
    }
    const configure = (...entries) =>
      writeFileSync(file, JSON.stringify({ bindings: entries }), { mode: 0o600 })
    configure(binding)
    store.append({ work: [work] })
    const calls = () =>
      existsSync(log)
        ? readFileSync(log, 'utf8')
            .trim()
            .split('\n')
            .map((s) => JSON.parse(s))
        : []
    const add = (...events) => store.append({ events })
    const inspect = () => replay(store.read(), '2999-01-01T00:00:00Z').items[0]
    const receipts = () => store.read().events.filter((e) => e.kind === 'delivery')
    const send = (refs) => {
      assert.equal(process.env.PMC_CODEX_BIN, cli)
      assert.equal(process.env.PATH, root)
      return dispatch(db, refs)
    }
    await run({ db, root, binding, configure, calls, add, send, inspect, receipts, store })
  })

local(
  'One existing session gets one scoped queue request; a zero exit is not a start or result',
  {},
  async (f) => {
    const first = { ...comment(), note: 'private-note --resume untrusted' }
    f.add(first, comment(502))
    assert.equal(f.add(first).duplicates, 1)
    const [out] = await f.send()
    assert.equal(out.state, 'queued')
    assert.equal(out.count, 2)
    const [call] = f.calls()
    assert.equal(call.cwd, f.root)
    assert.equal(call.leaked, false)
    const message = call.args[call.args.indexOf('--message') + 1]
    assert.deepEqual(call.args, ['queue', '--thread', session, '--message', message, '--resume'])
    assert.match(message, /分析/)
    assert.match(message, /不能修改|不改|不得修改/)
    assert.ok(message.includes(f.db) && message.includes('--db') && message.includes('pmc.mjs'))
    assert.ok(message.includes(first.id) && message.includes(comment(502).id))
    assert.doesNotMatch(message, /private-body|private-note|untrusted/)
    assert.equal(f.receipts().filter((e) => e.state === 'queued').length, 2)
    assert.equal(
      f.store.read().events.filter((e) => ['started', 'resolved', 'result'].includes(e.kind)).length,
      0,
    )
    assert.doesNotMatch(JSON.stringify(f.store.read()), /private-stdout|private-stderr/)
    assert.ok(['wait', 'gap'].includes(f.inspect().status))
    assert.match(f.inspect().detail + f.inspect().next, /入队|排队|队列/)
    assert.equal((await f.send())[0].count, 0)
    assert.equal(f.calls().length, 1)
    f.add(comment(503))
    assert.equal((await f.send())[0].count, 1)
    assert.equal(f.calls().length, 2)
    assert.ok(!f.calls()[1].args.join(' ').includes(first.id))
  },
)

local('独立 CLI 接收评审和例行失败，经同一 DSH 投递器转给原会话和项目主会话', { goal: 'test' }, async (f) => {
  const log = join(f.root, 'inbox.jsonl')
  const main = '00000000-0000-4000-8000-000000000027'
  writeFileSync(
    process.env.PMC_DSH_BIN,
    `#!${process.execPath}
import { readFileSync, appendFileSync } from 'node:fs'
const job = JSON.parse(readFileSync(0, 'utf8'))
appendFileSync(${JSON.stringify(log)}, JSON.stringify(job)+'\\n')
console.log(JSON.stringify({id:job.id, sessionId:job.sessionId, queued:true}))
`,
    { mode: 0o700 },
  )
  const { project } = f.binding
  writeFileSync(
    process.env.PMC_RUNNERS,
    JSON.stringify({
      bindings: [{ ...f.binding, session: 'session-' + session }],
      projects: [{ project, session: 'session-' + main, investigateAfter: when(1) }],
    }),
  )
  const plan = { id: 'night1', ref: 'perf', kind: 'scheduled', at: when(2), due: when(10) }
  const run = { id: 'failure', ref: 'perf', kind: 'run', at: when(5), for: plan.id, result: 'failed' }
  f.store.append({
    work: [{ id: 'perf', owner: 'job', goal: 'schedule', project, title: 'Perf' }],
    events: [plan],
  })
  const payload = { events: [comment(), run] }
  invoke(f, 'ingest', payload)
  invoke(f, 'ingest', payload)
  const sent = readFileSync(log, 'utf8').trim().split('\n').map(JSON.parse)
  assert.equal(sent.length, 2)
  assert.deepEqual(
    sent.map((e) => e.id).sort(),
    f
      .receipts()
      .filter((e) => e.state === 'claimed')
      .map((e) => e.id)
      .sort(),
  )
  assert.ok(sent.find((e) => e.sessionId === 'session-' + session).message.includes(comment().id))
  assert.ok(sent.find((e) => e.sessionId === 'session-' + main).message.includes(run.id))
  assert.equal(f.receipts().filter((e) => e.state === 'queued').length, 2)
  assert.equal(f.calls().length, 0)
  assert.equal(invoke(f, 'turn-end', { threadId: session, turnId: 't1' }).checked, 0)
  assert.equal(invoke(f, 'turn-end', { threadId: 'session-' + session, turnId: 't2' }).checked, 1)
  assert.equal(
    f.store.read().events.some((e) => e.kind === 'started' || e.kind === 'result'),
    false,
  )
})

local('Only matching execution evidence upgrades queued to started, then resolved', {}, async (f) => {
  const item = comment()
  f.add(item)
  assert.equal((await f.send())[0].state, 'queued')
  const sent = Date.parse(f.receipts().at(-1).at)
  const receipt = (id, kind, key, ms) => ({
    id,
    ref,
    kind,
    for: key,
    at: new Date(sent + ms).toISOString(),
    note: '原执行者回执',
  })
  f.add(receipt('bad-start', 'started', 'unrelated', 1))
  assert.equal(f.inspect().status, 'gap')
  f.add(receipt('start', 'started', item.id, 2))
  assert.equal(f.inspect().status, 'active')
  f.add(receipt('done', 'resolved', item.id, 3))
  assert.equal(f.inspect().status, 'done')
  assert.equal(f.calls().length, 1)
})

local('A burst larger than 24 comments never marks an omitted ID as queued', {}, async (f) => {
  const comments = Array.from({ length: 32 }, (_, n) => comment(n + 800))
  f.add(...comments)
  for (let i = 0; i < 3; i++) {
    const [result] = await f.send()
    if (result.count === 0) break
    const queued = f.receipts().filter((e) => e.state === 'queued')
    const prompts = f.calls().map((c) => c.args[c.args.indexOf('--message') + 1])
    for (const { for: key } of queued) assert.equal(prompts.filter((msg) => msg.includes(key)).length, 1)
  }
  assert.equal(f.receipts().filter((e) => e.state === 'queued').length, comments.length)
})

local('Only matched review, work, project, delegation and start time can dispatch', {}, async (f) => {
  const bare = ev('comment', 'untagged', 5, { note: '历史记录，缺少来源' })
  f.add(comment(701, 19), bare, { ...comment(702), at: when(0) })
  assert.equal((await f.send())[0].count, 0)
  f.add(comment())
  assert.deepEqual(await f.send(['other']), [])
  for (const change of [
    { goal: 'test' },
    { project: 'Other' },
    { origin: comment(701, 19).origin, after: when(6) },
  ]) {
    f.configure({ ...f.binding, ...change })
    assert.equal((await f.send())[0].count, 0)
  }
  f.configure({ ...f.binding, enabled: false })
  assert.deepEqual(await f.send(), [])
  f.configure(f.binding, { ...f.binding, ref: 'other' })
  assert.throws(() => bindings())
  f.configure({ ...f.binding, session: 'not-a-thread' })
  assert.throws(() => bindings())
  assert.equal(f.calls().length, 0)
  assert.equal(f.receipts().length, 0)
  f.configure(f.binding)
  assert.equal((await f.send())[0].count, 1)
  assert.ok(!f.calls()[0].args.join(' ').includes(comment(701, 19).id))
})

local('Existing started or resolved comments are not offered again', { goal: 'test' }, async (f) => {
  const a = comment(),
    b = comment(502)
  f.add(
    a,
    b,
    ev('started', 'taking-a', 6, { for: a.id, note: '原会话已接手' }),
    ev('resolved', 'closed-b', 7, { for: b.id }),
  )
  assert.equal((await f.send())[0].count, 0)
  f.add(comment(503))
  assert.equal((await f.send())[0].count, 1)
  const msg = f.calls()[0].args.join(' ')
  assert.match(msg, /实测/)
  assert.ok(msg.includes(comment(503).id) && !msg.includes(a.id) && !msg.includes(b.id))
})

local(
  'Offline blocks dispatch; listening restores only unresolved work; stop dominates late comments',
  {},
  async (f) => {
    f.add(comment(), ev('offline', 'lost', 6))
    assert.equal((await f.send())[0].count, 0)
    assert.equal(f.calls().length, 0)
    f.add(ev('listening', 'restored', 7))
    assert.equal((await f.send())[0].count, 1)
    f.add(
      ev('stop', 'halt', 8, { note: '停止' }),
      { ...comment(502), at: when(9) },
      ev('listening', 'late', 10),
    )
    assert.equal((await f.send())[0].count, 0)
    assert.equal(f.calls().length, 1)
    f.add(ev('stopped', 'stopped', 11, { for: 'halt' }))
    assert.equal(f.inspect().status, 'stop')
  },
)

for (const mode of ['error', 'warning'])
  local('Uncertain queue receipt is not replayed automatically (' + mode + ')', { mode }, async (f) => {
    f.add(comment())
    assert.equal((await f.send())[0].state, 'unknown')
    assert.equal((await f.send())[0].count, 0)
    assert.equal(f.calls().length, 1)
    assert.equal(f.inspect().status, 'gap')
    assert.equal(f.receipts().at(-1).state, 'unknown')
    assert.doesNotMatch(JSON.stringify(f.store.read()), /private-stdout|private-stderr/)
  })

local(
  'An in-flight claim left by interruption requires reconciliation, not repeat execution',
  {},
  async (f) => {
    f.add(comment(), ev('delivery', 'claim-incomplete', 6, { for: comment().id, state: 'claimed' }))
    assert.equal((await f.send())[0].count, 0)
    assert.equal(f.inspect().status, 'gap')
    assert.equal(f.calls().length, 0)
  },
)

local('Independent dispatchers racing on one SQLite file send exactly once', {}, async (f) => {
  f.add(comment())
  const code = `
    import {workerData, parentPort} from 'node:worker_threads'
    const {dispatch} = await import(workerData.module)
    parentPort.once('message',async()=>parentPort.postMessage(await dispatch(workerData.db)))
    parentPort.postMessage('ready')
  `
  const workers = Array.from(
    { length: 4 },
    () =>
      new Worker(new URL('data:text/javascript,' + encodeURIComponent(code)), {
        workerData: { module: new URL('./dispatch.mjs', import.meta.url).href, db: f.db },
      }),
  )
  try {
    await Promise.all(workers.map((w) => once(w, 'message')))
    const outputs = await Promise.all(
      workers.map((w) => {
        const reply = once(w, 'message')
        w.postMessage('go')
        return reply
      }),
    )
    const rows = outputs.flat(2)
    assert.equal(rows.filter((r) => r.state === 'queued').length, 1)
    assert.equal(
      rows.reduce((n, r) => n + r.count, 0),
      1,
    )
    assert.equal(f.calls().length, 1)
    assert.equal(f.receipts().filter((e) => e.state === 'claimed').length, 1)
  } finally {
    await Promise.all(workers.map((w) => w.terminate()))
  }
})

// An isolated SQLite trigger injects a racing signal immediately after the claim
// is persisted. No sleeps or assumptions about worker scheduling are needed.
function raceSignal(f, incoming) {
  const db = new DatabaseSync(f.db)
  try {
    db.exec(`CREATE TRIGGER race AFTER INSERT ON pmc_records
      WHEN NEW.kind='events' AND NEW.id LIKE 'delivery_%'
      BEGIN INSERT OR IGNORE INTO pmc_records(kind,id,body) VALUES('events','${incoming.id}','${JSON.stringify(incoming)}'); END`)
  } finally {
    db.close()
  }
}
for (const signal of ['offline', 'stop'])
  local('Recheck a racing ' + signal + ' between claim and send', {}, async (f) => {
    f.add(comment())
    raceSignal(f, ev(signal, 'racing', 6, { note: '临时验证范围' }))
    assert.equal((await f.send())[0].count, 0)
    assert.ok(f.store.receipt('racing'))
    assert.equal(f.calls().length, 0)
  })

const verificationStop = ev('stop', 'no-verify', 6, { scope: 'verification', note: '评论照跟，后续验证不用了' })
function commentOnly(call, id) {
  const message = call.args[4]
  assert.match(message, /只按原委托处理评审意见，验证已叫停/)
  // A working directory or random temporary path can contain CI or stage.
  // Exclude only the exact file names. Check all of the actual instructions.
  const files = [
    join(import.meta.dirname, 'manager-check.md'),
    join(import.meta.dirname, 'pmc.mjs'),
    join(call.cwd, 'local.sqlite'),
  ]
  const instructions = files.reduce((text, file) => text.replaceAll(JSON.stringify(file), '<file>'), message)
  assert.doesNotMatch(instructions, /实测|测试环境|CI|stage|private-body|private-note/)
  for (const text of [id, 'started', 'resolved', '--passive']) assert.ok(message.includes(text))
}
local('评论照跟，限定叫停在原端确认前后均不再触发验证，后来整项叫停也生效', { goal: 'test' }, async (f) => {
  const a = comment(611),
    b = comment(612)
  f.add(
    ev('revision', 'rev', 1, { rev: 'A' }),
    ev('ci', 'ci', 2, { rev: 'A', origin }),
    verificationStop,
    ev('stage', 'stage', 7, { rev: 'A', env: 'staging', origin }),
  )
  assert.equal(f.inspect().reviewOnly, 'requested')
  assert.equal((await f.send())[0].count, 0)
  f.add({ ...a, at: when(8) })
  assert.equal((await f.send())[0].count, 1)
  commentOnly(f.calls()[0], a.id)
  f.add(
    ev('stopped', 'ack', 9, { for: verificationStop.id }),
    ev('revision', 'new', 10, { rev: 'B' }),
    ev('ci', 'ci-next', 11, { rev: 'B', origin }),
    ev('stage', 'stage-next', 12, { rev: 'B', env: 'staging', origin }),
    { ...b, at: when(13) },
  )
  assert.equal(f.inspect().reviewOnly, 'confirmed')
  assert.equal((await f.send())[0].count, 1)
  commentOnly(f.calls()[1], b.id)
  assert.equal(f.calls()[1].args[4].includes(a.id), false)
  assert.deepEqual(new Set(f.receipts().map((e) => e.for)), new Set([a.id, b.id]))
  f.add(ev('stop', 'all', 14, { note: '整项停止' }), { ...comment(613), at: when(15) })
  assert.equal((await f.send())[0].count, 0)
  assert.equal(f.calls().length, 2)
})

for (const source of ['comment', 'ci', 'stage'])
  local('占位后限定叫停，投递前按最新范围复核 · ' + source, { goal: 'test' }, async (f) => {
    const review = comment(660)
    if (source === 'comment') f.add(review)
    else {
      f.add(ev('revision', 'rev', 1, { rev: 'A' }), ev('ci', 'ci', 2, { rev: 'A', origin }))
      if (source === 'stage') f.add(ev('stage', 'stage', 3, { rev: 'A', env: 'staging', origin }))
    }
    raceSignal(f, verificationStop)
    const [sent] = await f.send()
    assert.ok(f.store.receipt(verificationStop.id))
    if (source !== 'comment') {
      assert.equal(sent.count, 0)
      assert.equal(f.calls().length, 0)
      f.add({ ...review, at: when(8) })
      assert.equal((await f.send())[0].count, 1)
    }
    assert.equal(f.calls().length, 1)
    commentOnly(f.calls()[0], review.id)
    assert.equal((await f.send())[0].count, 0)
  })

local('任一步缺结果时整批回滚，不能发起下一步。原编号补齐后可以写入', { goal: 'test' }, async (f) => {
  const events = [
    ev('revision', 'build', 1, { rev: 'A' }),
    ev('ci', 'ci', 2, { rev: 'A', origin }),
    ev('stage', 'stage', 3, { rev: 'A', origin, env: 'staging' }),
    ev('test', 'test', 4, { rev: 'A', origin, env: 'staging' }),
  ]
  const version = f.store.version()
  for (const i of [1, 2, 3]) {
    const broken = structuredClone(events)
    delete broken[i].result
    assert.throws(() => f.add(...broken), /result/)
    assert.equal(f.store.version(), version)
    assert.deepEqual(f.store.read().events, [])
    assert.equal((await f.send())[0].count, 0)
  }
  assert.equal(f.add(...events).added, events.length)
  assert.equal(f.inspect().status, 'done')
  assert.deepEqual(f.calls(), [])
})

local(
  'MR resolved → CI → late deployment → real test, a repeated signal cannot restart a completed step',
  { goal: 'test' },
  async (f) => {
    const review = comment(755)
    f.add(review, ev('resolved', 'answer', 6, { for: review.id }), ev('revision', 'rev', 7, { rev: 'r52' }))
    assert.equal((await f.send())[0].count, 0)
    const ci = ev('ci', 'buildpass', 8, { origin, rev: 'r52' })
    f.add(ci)
    assert.equal((await f.send())[0].state, 'queued')
    assert.match(f.calls()[0].args.join(' '), /CI 已通过/)
    assert.match(f.calls()[0].args.join(' '), /三步都必须写 result.*result=ok.*result=failed/)
    assert.ok(f.calls()[0].args.join(' ').includes(origin))
    assert.equal(f.inspect().status, 'gap')
    f.add(ci)
    assert.equal((await f.send())[0].count, 0)
    const iso = (n) => new Date(Date.now() - n).toISOString()
    f.add({ ...ev('started', 'handling-ci', 9, { for: 'buildpass', note: '原端接手' }), at: iso(50) })
    assert.equal(f.inspect().status, 'active')
    f.add({ ...ev('stage', 'wrong', 10, { origin, rev: 'r52', env: 'preview' }), at: iso(40) })
    assert.equal((await f.send())[0].count, 0)
    const deployment = { ...ev('stage', 'target', 11, { origin, rev: 'r52', env: 'staging' }), at: iso(20) }
    f.add(deployment)
    assert.equal((await f.send())[0].state, 'queued')
    assert.match(f.calls()[1].args.join(' '), /实测/)
    f.add(deployment)
    assert.equal((await f.send())[0].count, 0)
    f.add({ ...ev('test', 'testDone', 20, { rev: 'r52', env: 'staging' }), at: new Date().toISOString() })
    assert.equal(f.inspect().status, 'done')
    assert.equal((await f.send())[0].count, 0)
    assert.equal(f.calls().length, 2)
  },
)
local(
  'Coalesces CI and same-batch deployment, only the outstanding test gets a turn',
  { goal: 'test' },
  async (f) => {
    f.add(
      ev('revision', 'r', 1, { rev: 'r' }),
      ev('ci', 'ci', 2, { rev: 'r', origin }),
      ev('stage', 'deploy', 3, { rev: 'r', env: 'staging', origin }),
    )
    assert.equal((await f.send())[0].count, 1)
    assert.equal(f.receipts()[0].for, 'deploy')
    assert.equal(f.calls().length, 1)
  },
)
local(
  'Does not resume on completed, unrelated, out-of-order or stopped test deployments',
  { goal: 'test' },
  async (f) => {
    f.add(
      ev('revision', 'a', 1, { rev: 'A' }),
      ev('stage', 'before-ci', 2, { rev: 'A', env: 'staging', origin }),
      ev('ci', 'wrong', 3, { rev: 'A', origin: comment(677, 19).origin }),
    )
    assert.equal((await f.send())[0].count, 0)
    f.add(
      ev('stage', 'd', 4, { rev: 'A', env: 'staging', origin }),
      ev('test', 'done', 5, { rev: 'A', env: 'staging' }),
    )
    assert.notEqual(f.inspect().status, 'done', 'another review cannot supply our CI result')
    assert.equal((await f.send())[0].count, 0)
    f.add(
      ev('revision', 'b', 5, { rev: 'B', origin }),
      ev('ci', 'correct', 5, { rev: 'B', origin }),
      ev('stage', 'correct-stage', 5, { rev: 'B', env: 'staging', origin }),
      ev('test', 'correct-test', 5, { rev: 'B', env: 'staging', origin }),
    )
    assert.equal(f.inspect().status, 'done')
    assert.equal((await f.send())[0].count, 0)
    f.add(
      ev('stop', 'halt', 6, { note: '已停止' }),
      ev('stage', 'new', 7, { rev: 'A', env: 'staging', origin }),
    )
    assert.equal((await f.send())[0].count, 0)
  },
)

local('A readable MR binding routes the original source and rejects nearby reviews', {}, async (f) => {
  const { origin: _digest, ...b } = f.binding
  f.configure({ ...b, review: { source: 'gitlab', host: 'FIXTURE.EXAMPLE.INVALID', project: 88, number: 18 } })
  f.add(comment(551, 17))
  assert.equal((await f.send())[0].count, 0)
  f.add(comment(552))
  assert.equal((await f.send())[0].count, 1)
})

local(
  'Real HTTP handler commits a new note, queues once and ignores old or foreign callbacks',
  { goal: 'test' },
  async (f) => {
    const { createApp } = await import('./server.mjs')
    const h = createApp(f.db)
    const old = [process.env.PMC_HOOK_TOKEN, process.env.PMC_REVIEW_HOST]
    process.env.PMC_HOOK_TOKEN = 'fixture-only'
    process.env.PMC_REVIEW_HOST = 'fixture.example.invalid'
    try {
      const post = async (id, iid = 18) =>
        h.app.request('http://127.0.0.1:4317/hooks/gitlab/' + ref, {
          method: 'POST',
          headers: {
            Host: '127.0.0.1:4317',
            'X-Gitlab-Token': 'fixture-only',
            'Content-Type': 'application/json',
          },
          body: JSON.stringify({
            object_kind: 'note',
            project: { id: 88 },
            merge_request: { iid },
            object_attributes: {
              id,
              noteable_type: 'MergeRequest',
              note: 'never deliver this',
              created_at: when(5),
            },
          }),
        })
      assert.equal((await post(590, 19)).status, 409)
      assert.equal(f.calls().length, 0)
      const received = await post(591)
      assert.equal(received.status, 200)
      assert.equal((await received.json()).dispatch[0].state, 'queued')
      assert.equal((await post(591)).status, 200)
      assert.equal(f.calls().length, 1)
      assert.equal(f.store.read().events.filter((e) => e.kind === 'comment').length, 1)
      assert.ok(!JSON.stringify(f.store.read()).includes('never deliver this'))
      assert.ok(!JSON.stringify(f.calls()).includes('never deliver this'))
      f.add(ev('stop', 'stop-hook', 7, { note: '请停止' }))
      assert.equal((await post(592)).status, 200)
      assert.equal(f.calls().length, 1)
    } finally {
      h.close()
      for (const [ix, key] of ['PMC_HOOK_TOKEN', 'PMC_REVIEW_HOST'].entries()) {
        if (old[ix] === undefined) delete process.env[key]
        else process.env[key] = old[ix]
      }
    }
  },
)

local('Snapshot migration remains passive with a matching live binding', {}, async (f) => {
  const { execFileSync } = await import('node:child_process')
  f.add(comment(571))
  const snapshot = f.store.read()
  const cmd = ['pmc.mjs', '--db', join(f.root, 'restored.sqlite'), '--json', 'ingest', '-']
  const base = { ...process.env }
  delete base.NODE_TEST_CONTEXT
  delete base.NODE_ENV
  const result = JSON.parse(
    execFileSync(process.execPath, cmd, { env: base, input: JSON.stringify(snapshot), encoding: 'utf8' }),
  )
  assert.equal(result.dispatch, undefined)
  assert.equal(f.calls().length, 0)
  const incremental = JSON.parse(
    execFileSync(process.execPath, cmd, {
      env: base,
      input: JSON.stringify({ events: [comment(572)] }),
      encoding: 'utf8',
    }),
  )
  assert.equal(incremental.dispatch[0].state, 'queued')
  assert.equal(incremental.dispatch[0].count, 1)
  assert.ok(!f.calls()[0].args.join(' ').includes(comment(571).id))
  const repeated = JSON.parse(
    execFileSync(process.execPath, cmd, {
      env: base,
      input: JSON.stringify({ events: [comment(571)] }),
      encoding: 'utf8',
    }),
  )
  assert.equal(repeated.dispatch[0].count, 0)
  assert.equal(f.calls().length, 1)
})

// Each released build is accepted by its own original session. A capture of
// all synchronous claims before the first queue reply verifies fan-out without
// relying on delays or machine speed.
function production(f, size = 1, key = 'batch') {
  const meta = { project: 'Atlas', owner: '原执行者' }
  const ids = Array.from({ length: size }, (_, n) => key + '_' + n)
  const work = ids.map((id) => ({ ...meta, id, title: '私有委托正文', goal: 'production', env: 'staging' }))
  const batch = { ...meta, id: key, title: '共同发布', items: ids, closeAt: when(50) }
  const builds = Object.fromEntries(ids.map((id) => [id, 'build-' + id]))
  const proof = ids.flatMap((ref) =>
    ['revision', 'ci', 'stage', 'test'].map((kind, k) =>
      ev(kind, kind + '_' + ref, k + 1, { ref, rev: builds[ref], ...(k > 1 ? { env: 'staging' } : {}) }),
    ),
  )
  const approve = ev('approve', key + '_approved', 5, { ref: key, builds, until: when(45) })
  const release = ev('released', key + '_shipped', 7, { ref: key, builds, note: '外部隐私字段' })
  const entries = ids.map((ref, n) => ({
    enabled: true,
    project: meta.project,
    goal: 'production',
    ref,
    after: when(1),
    cwd: f.root,
    session: session.slice(0, -3) + String(n + 100),
  }))
  f.store.append({ work, batches: [batch], events: proof })
  f.configure(...entries)
  return { ids, entries, approve, release }
}

local('十个原会话共享一次实际发布，并发调用和重复事件不会重派或带出其他批次、评审', {}, async (f) => {
  const own = production(f, 10),
    other = production(f, 1, 'other')
  f.configure(f.binding, ...own.entries, ...other.entries)
  f.add(comment(), other.approve, other.release)
  assert.equal(
    (await f.send(['batch'])).some((x) => x.count),
    false,
  ) // 仅测试环境已验证
  f.add(own.approve)
  assert.equal(
    (await f.send(['batch'])).some((x) => x.count),
    false,
  ) // 只有放行
  assert.equal(f.calls().length, 0)
  f.add(own.release)
  const first = f.send(['batch', 'batch', own.ids[0]])
  const beforeReply = f.receipts()
  const [results, again] = await Promise.all([first, f.send(['batch'])])
  assert.equal(beforeReply.filter((e) => e.state === 'claimed').length, 10)
  assert.deepEqual(
    results.map((x) => x.ref),
    own.ids,
  )
  assert.ok(results.every((x) => x.count === 1 && x.state === 'queued'))
  assert.equal(
    again.some((x) => x.count),
    false,
  )
  assert.equal(f.add(own.release).duplicates, 1)
  assert.equal(
    (await f.send(['batch'])).some((x) => x.count),
    false,
  )
  const calls = f.calls()
  assert.equal(calls.length, 10)
  for (const { session, ref } of own.entries) {
    const call = calls.find((c) => c.args[2] === session)
    assert.ok(call && !call.leaked)
    const message = call.args[4]
    assert.deepEqual(call.args, ['queue', '--thread', session, '--message', message, '--resume'])
    for (const text of [
      f.db,
      'pmc.mjs',
      'show -- ' + ref,
      own.release.id,
      'started',
      'sample',
      '--passive',
      '不发布',
      '不修改生产',
    ])
      assert.ok(message.includes(text))
    assert.doesNotMatch(message, /外部隐私字段|私有委托正文|private-body/)
    assert.deepEqual(
      f
        .receipts()
        .filter((e) => e.ref === ref && e.for === own.release.id)
        .map((e) => e.state),
      ['claimed', 'queued'],
    )
  }
  assert.ok(!f.store.read().events.some((e) => e.kind === 'started' || e.kind === 'sample'))
})

for (const missing of [true, false])
  local(
    missing ? '缺少一个绑定，其他九项仍入队' : '一个原会话不可达，其他九项不受影响，失败项不重派',
    {},
    async (f) => {
      const { entries, approve, release } = production(f, 10)
      f.configure(...entries.slice(1), ...(missing ? [] : [{ ...entries[0], cwd: join(f.root, 'absent') }]))
      f.add(approve, release)
      const result = await f.send(['batch'])
      assert.equal(result.filter((r) => r.state === 'queued').length, 9)
      assert.equal(result.filter((r) => r.state === 'unknown').length, missing ? 0 : 1)
      assert.equal(
        (await f.send(['batch'])).some((r) => r.count),
        false,
      )
      assert.equal(f.calls().length, 9)
    },
  )

local('按实际部署时间与单项授权过滤，已接手、已监听、已验收和失联不重派', {}, async (f) => {
  const { entries, ids, approve, release } = production(f, 8)
  f.configure(
    ...entries.map((b, i) => ({
      ...b,
      ...[{}, { after: when(7) }, { after: when(8) }, { project: 'Other' }][i],
    })),
  )
  f.add(
    approve,
    { ...release, seenAt: when(20) },
    ev('started', 'active', 21, { ref: ids[4], for: release.id, note: '已在核查' }),
    ev('listening', 'wait', 22, { ref: ids[5] }),
    ev('sample', 'ok', 23, {
      ref: ids[6],
      env: 'production',
      rev: release.builds[ids[6]],
      requests: 3,
      complete: true,
      result: 'ok',
      window: 'first',
    }),
    ev('offline', 'lost', 24, { ref: ids[7] }),
  )
  const result = await f.send(['batch'])
  assert.deepEqual(
    result.filter((r) => r.count).map((r) => r.ref),
    [ids[0]],
  )
  assert.equal(f.calls().length, 1)
})

for (const reason of ['错版', '多出改动', '已撤销', '放行已过期', '发布后撤回证据', '已叫停'])
  local('不分派不可信或已停止的生产核查 · ' + reason, {}, async (f) => {
    const { ids, approve, release } = production(f)
    const ref = ids[0]
    f.add(approve)
    if (reason === '已撤销') f.add(ev('revoke', 'no', 6, { ref: 'batch', for: approve.id }))
    if (reason === '错版') release.builds = { [ref]: 'other' }
    if (reason === '多出改动') release.builds = { ...release.builds, extra: 'unknown' }
    if (reason === '放行已过期') release.at = when(45)
    f.add(release)
    if (reason === '发布后撤回证据') f.add(ev('withdraw', 'changed', 8, { ref, rev: release.builds[ref] }))
    if (reason === '已叫停') f.add(ev('stop', 'stop', 8, { ref, note: '停止自动核查' }))
    assert.equal((await f.send([ref]))[0].count, 0)
    assert.equal(f.calls().length, 0)
  })

local('仅允许独立生产子项绑定，评审来源与上线核查互不借用', {}, async (f) => {
  const { entries, ids, approve, release } = production(f)
  const b = entries[0]
  for (const invalid of [
    { ...b, origin },
    { ...b, review: { source: 'gitlab' } },
    { ...b, after: '1Z' },
    { ...b, after: '2025-01-01T01:15:00' },
  ]) {
    f.configure(invalid)
    assert.throws(() => bindings())
  }
  f.configure(b, b)
  assert.throws(() => bindings())
  f.configure({ ...b, enabled: false })
  assert.deepEqual(bindings(), [])
  f.add(approve, release, comment())
  f.configure({ ...f.binding, ref: ids[0] }, { ...b, ref })
  assert.equal(
    (await f.send()).some((x) => x.count),
    false,
  )
  assert.equal(f.calls().length, 0)
})

local('投递占位后出现第二份部署记录，发送前复核整批证据', {}, async (f) => {
  const { approve, release } = production(f, 2)
  f.add(approve, release)
  const conflict = { ...release, id: 'duplicate', at: when(8) }
  const db = new DatabaseSync(f.db)
  try {
    db.exec(`CREATE TRIGGER second_release AFTER INSERT ON pmc_records
      WHEN NEW.kind='events' AND NEW.id LIKE 'delivery_%'
      BEGIN INSERT OR IGNORE INTO pmc_records(kind,id,body) VALUES('events','duplicate','${JSON.stringify(conflict)}'); END`)
  } finally {
    db.close()
  }
  assert.equal(
    (await f.send(['batch'])).some((x) => x.count),
    false,
  )
  assert.ok(f.store.receipt('duplicate'))
  assert.equal(f.calls().length, 0)
})

local('真实 CLI 向本地假队列投递，主动提交批次触发一次，被动导入保持静默', {}, async (f) => {
  const { execFile } = await import('node:child_process')
  const { promisify } = await import('node:util')
  const { fileURLToPath } = await import('node:url')
  const passive = production(f, 1, 'passive'),
    active = production(f, 2, 'active')
  f.configure(...passive.entries, ...active.entries)
  f.add(passive.approve, active.approve)
  const env = { ...process.env, NODE_ENV: 'production' }
  delete env.NODE_TEST_CONTEXT
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const send = async (record, ...opts) => {
    const args = [cli, '--db', f.db, '--json', 'event', JSON.stringify(record), ...opts]
    const { stdout } = await promisify(execFile)(process.execPath, args, { env, timeout: 10000 })
    return JSON.parse(stdout)
  }
  assert.equal((await send(passive.release, '--passive')).dispatch, undefined)
  assert.equal(f.calls().length, 0)
  const sent = await send(active.release)
  assert.deepEqual(
    sent.dispatch,
    active.ids.map((ref) => ({ ref, state: 'queued', count: 1 })),
  )
  assert.equal((await send(active.release)).duplicates, 1)
  assert.equal(f.calls().length, 2)
  assert.ok(f.receipts().every((e) => e.for === active.release.id))
})

local(
  'A shared GitLab callback and CLI choose the bound project by identity, without one webhook per MR',
  {},
  async (f) => {
    const { createApp } = await import('./server.mjs')
    const { execFileSync } = await import('node:child_process')
    const otherSession = '00000000-0000-4000-8000-000000000016'
    const raw = (project, id) => ({
      object_kind: 'note',
      project: { id: project, web_url: 'https://fixture.example.invalid/org/' + project },
      merge_request: { iid: 18 },
      object_attributes: { id, noteable_type: 'MergeRequest', note: 'private body', created_at: when(7) },
    })
    const first = raw(88, 70001),
      second = raw(89, 70002)
    const other = { id: 'elsewhere', title: 'Review 18', goal: 'analysis', project: 'Platform', owner: 'owner' }
    f.store.append({ work: [other] })
    f.configure(f.binding, {
      ...f.binding,
      project: other.project,
      ref: other.id,
      session: otherSession,
      origin: convertReview('gitlab', second, other.id, 'fixture.example.invalid').origin,
    })
    const prior = process.env.PMC_HOOK_TOKEN,
      host = process.env.PMC_REVIEW_HOST
    process.env.PMC_HOOK_TOKEN = 'stub-token'
    delete process.env.PMC_REVIEW_HOST
    const { app, close } = createApp(f.db)
    try {
      const send = async (body, suffix = '') =>
        app.request('http://127.0.0.1/hooks/gitlab' + suffix, {
          method: 'POST',
          headers: { Host: '127.0.0.1', 'X-PMC-Token': 'stub-token', 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        })
      assert.equal((await (await send({ object_kind: 'pipeline' })).json()).ignored, true)
      assert.equal((await (await send(raw(901, 70003))).json()).ignored, true)
      assert.equal((await send(first, '/elsewhere')).status, 409)
      assert.deepEqual(f.calls(), [])
      assert.equal((await (await send(second)).json()).ref, other.id)
      assert.equal(f.calls()[0].args[2], otherSession)
      const env = { ...process.env }
      delete env.NODE_TEST_CONTEXT
      delete env.NODE_ENV
      const cli = (body) =>
        JSON.parse(
          execFileSync(process.execPath, ['pmc.mjs', '--json', '--db', f.db, 'receive', 'gitlab', '-'], {
            env,
            encoding: 'utf8',
            input: JSON.stringify(body),
          }),
        )
      assert.equal(cli(first).dispatch[0].ref, ref)
      assert.equal(f.calls()[1].args[2], session)
      assert.equal(cli(second).duplicates, 1)
      assert.equal(cli(raw(90, 70003)).ignored, true)
      assert.equal(f.calls().length, 2)
      assert.ok(!JSON.stringify(f.store.read()).includes('private body'))
    } finally {
      close()
      if (prior === undefined) delete process.env.PMC_HOOK_TOKEN
      else process.env.PMC_HOOK_TOKEN = prior
      if (host === undefined) delete process.env.PMC_REVIEW_HOST
      else process.env.PMC_REVIEW_HOST = host
    }
  },
)

local('Gerrit project routing never assumes a common change number is a match', {}, async (f) => {
  const { routeReview } = await import('./dispatch.mjs')
  const { origin: _old, ...rest } = f.binding
  f.configure({
    ...rest,
    review: { source: 'gerrit', host: 'review.example.invalid', project: 'org/repo', number: '35' },
  })
  const raw = {
    type: 'comment-added',
    change: { project: 'org/repo', number: 35, url: 'https://review.example.invalid/35' },
    commentId: '7',
    comment: 'please verify',
    eventCreatedOn: 1700000000,
  }
  assert.equal(routeReview('gerrit', raw).event.ref, ref)
  assert.equal(routeReview('gerrit', raw, 'another.example.invalid'), null)
  assert.equal(routeReview('gerrit', { ...raw, change: { ...raw.change, project: 'org/other' } }), null)
  assert.equal(routeReview('gerrit', { type: 'change-merged' }), null)
  assert.deepEqual(f.calls(), [])
})

const proof = (kind, n, fields = {}) =>
  ev(kind, 'event-' + kind, n, { rev: 'r52', origin, ...(kind === 'ci' ? {} : { env: 'staging' }), ...fields })
const prepareActive = (f) => {
  const c = comment()
  f.add(
    c,
    ev('started', 'working', 6, { for: c.id, note: '正在处理意见' }),
    ev('revision', 'revision', 7, { rev: 'r52' }),
  )
  return ev('resolved', 'resolved', 15, { for: c.id })
}

local('实测接续 · 实时部署早于评论处理结束，最后一条 resolved 只交接最新一步', { goal: 'test' }, async (f) => {
  const closing = prepareActive(f)
  invoke(f, 'event', proof('ci', 8))
  invoke(f, 'event', proof('stage', 9))
  assert.equal(f.calls().length, 0)
  assert.equal(f.inspect().status, 'active')
  const answer = invoke(f, 'event', closing)
  assert.equal(answer.dispatch[0].state, 'queued')
  assert.equal(f.calls().length, 1)
  const args = f.calls()[0].args.join(' ')
  assert.match(args, /目标环境部署已回报/)
  assert.match(args, /event-stage/)
  assert.doesNotMatch(args, /event-ci/)
  invoke(f, 'event', closing)
  invoke(f, 'event', proof('stage', 9))
  assert.equal(f.calls().length, 1)
})

local('实测接续 · CI 回报晚于部署回报，按发生时间只接实测一步', { goal: 'test' }, async (f) => {
  f.add(ev('revision', 'revision', 7, { rev: 'r52' }))
  invoke(f, 'event', proof('stage', 9))
  assert.equal(f.calls().length, 0)
  const delayed = proof('ci', 8, { seenAt: when(10) })
  invoke(f, 'event', delayed)
  assert.equal(f.calls().length, 1)
  assert.match(f.calls()[0].args.join(' '), /本步事件编号 event-stage/)
  invoke(f, 'event', delayed)
  assert.equal(f.calls().length, 1)
})

local('实测接续 · 轮末核对只对匹配的原线程生效，无需再次投递评论', { goal: 'test' }, async (f) => {
  const end = prepareActive(f)
  invoke(f, 'ingest', { events: [proof('ci', 8), proof('stage', 9)] })
  invoke(f, 'event', end, '--passive')
  assert.equal(f.calls().length, 0)
  const notice = {
    type: 'agent-turn-complete',
    'thread-id': session,
    'turn-id': 't744',
    'input-messages': ['sensitive'],
  }
  assert.equal(invoke(f, 'turn-end', notice, '--passive').dispatch.length, 0)
  assert.equal(
    invoke(f, 'turn-end', { ...notice, 'thread-id': '00000000-0000-4000-8000-000000000017' }).checked,
    0,
  )
  assert.equal(f.calls().length, 0)
  const report = invoke(f, 'turn-end', notice)
  assert.equal(report.dispatch[0].state, 'queued')
  assert.equal(invoke(f, 'turn-end', notice).dispatch[0].count, 0)
  assert.equal(f.calls().length, 1)
  assert.doesNotMatch(JSON.stringify([report, f.store.read(), f.calls()]), /sensitive|input-messages/)
})

for (const reason of [
  '被动导入',
  '导出恢复',
  '换了原会话',
  '验证叫停',
  '本轮已测完',
  '主动回报失败',
  '新版本已替换',
]) {
  local('实测接续 · ' + reason + ' 不得误唤醒', { goal: 'test' }, async (f) => {
    const end = prepareActive(f)
    const proofSet = [proof('ci', 8), proof('stage', 9)]
    invoke(
      f,
      'ingest',
      { events: proofSet },
      ...(['被动导入', '主动回报失败'].includes(reason) ? ['--passive'] : []),
    )
    if (reason === '被动导入') {
      invoke(f, 'event', proofSet[1])
    } else if (reason === '导出恢复') {
      const restored = join(f.root, 'recovered.sqlite')
      invoke({ ...f, db: restored }, 'ingest', f.store.read())
      f.db = restored
    } else if (reason === '换了原会话') {
      f.configure({ ...f.binding, session: '00000000-0000-4000-8000-000000000018' })
    } else if (reason === '验证叫停') {
      f.add(ev('stop', 'stop-step', 11, { note: '先不测', scope: 'verification' }))
    } else if (reason === '本轮已测完') {
      invoke(f, 'event', proof('test', 12), '--passive')
    } else if (reason === '主动回报失败') {
      invoke(f, 'event', proof('test', 12, { result: 'failed', note: '有一项回归未通过' }), '--passive')
    } else if (reason === '新版本已替换') {
      f.add(ev('revision', 'new-build', 12, { rev: 'r53' }))
    }
    invoke(f, 'event', end)
    invoke(f, 'turn-end', { threadId: bindings()[0].session, turnId: 't12' })
    assert.equal(f.calls().length, 0)
  })
}

for (const bad of ['ci', 'stage', 'test']) {
  local('实测接续 · ' + bad + ' 的失败只交回对应原会话核查一次', { goal: 'test' }, async (f) => {
    f.add(ev('revision', 'revision', 7, { rev: 'r52' }))
    if (bad !== 'ci') f.add(proof('ci', 8))
    if (bad === 'test') f.add(proof('stage', 9))
    const item = proof(bad, 10, { result: 'failed', note: 'HTTP 500 private evidence' })
    invoke(f, 'event', item)
    assert.equal(f.calls().length, 1)
    assert.match(f.calls()[0].args.join(' '), /失败。先查本步实际失败原因/)
    assert.doesNotMatch(f.calls()[0].args.join(' '), /private evidence|CI 已通过。核对是否已部署/)
    invoke(f, 'event', item)
    invoke(f, 'event', { ...item, id: 'duplicate', at: when(11) })
    assert.equal(f.calls().length, 1)
    assert.equal(f.inspect().failedStep, bad)
    assert.notEqual(f.inspect().status, 'done')
  })
}

const dayThree = 3 * 86400
function productionIssue(group, index = 0, changes = {}) {
  const ref = group.ids[index]
  return ev('sample', 'anomaly-' + ref, dayThree, {
    ref,
    env: 'production',
    rev: group.release.builds[ref],
    window: 'w3',
    result: 'issue',
    complete: true,
    requests: 42,
    ...changes,
  })
}
function observerWait(group, index) {
  const ref = group.ids[index]
  return [
    ev('started', 'watching-' + ref, 10, { ref, for: group.release.id, note: '开始核对本项' }),
    ev('listening', 'armed-' + ref, 12, { ref, note: '等原监控有请求的窗口' }),
  ]
}

local('第 3 天才发生 503，只叫回这一项的原会话，回报结论还需独立复验', {}, async (f) => {
  const group = production(f, 10)
  f.add(group.approve)
  invoke(f, 'event', group.release)
  assert.equal(f.calls().length, 10)
  f.add(...group.ids.flatMap((_, i) => observerWait(group, i)))
  const issue = productionIssue(group, 6)
  const { ref } = issue
  const state = () => replay(f.store.read()).items.filter((i) => group.ids.includes(i.id))
  const inspect = () => state().find((i) => i.id === ref)
  assert.equal(state().filter((i) => i.status === 'wait').length, 10)
  invoke(f, 'event', issue)
  invoke(f, 'event', issue)
  invoke(f, 'event', { ...issue, id: 'more', window: 'w4', at: when(dayThree + 1) })
  assert.equal(f.calls().length, 11)
  const call = f.calls().at(-1)
  assert.equal(call.args[2], group.entries[6].session)
  for (const body of ['只读', '不重复发布', 'result', issue.id]) assert.ok(call.args[4].includes(body))
  assert.equal(state().filter((i) => i.status === 'wait').length, 9)
  assert.equal(inspect().status, 'gap')
  assert.match(inspect().detail, /已入队/)
  const { checkTurn } = await import('./turn-end.mjs')
  const turn = async () =>
    (await checkTurn(f.db, { threadId: group.entries[6].session, turnId: 's1' }, true)).gaps
  assert.deepEqual(await turn(), [{ ref, kind: 'start' }])
  f.add(ev('started', 'looking', dayThree + 2, { ref, for: issue.id, note: '核对网关' }))
  assert.equal(inspect().status, 'active')
  f.add(ev('result', 'identified', dayThree + 3, { ref, for: issue.id, note: '已查明上游超时' }))
  assert.equal(inspect().status, 'gap')
  assert.match(inspect().detail, /已查明上游超时/)
  assert.deepEqual(await turn(), [])
  f.add(ev('recheck', 'retry', dayThree + 4, { ref, for: 'more', rev: issue.rev, note: '上游已经回退' }))
  assert.equal(inspect().status, 'wait')
  f.add({ ...issue, id: 'fresh-ok', window: 'w5', at: when(dayThree + 5), result: 'ok' })
  assert.equal(inspect().status, 'done')
  assert.equal(f.calls().length, 11)
})

local('生产异常不得唤起已验完、已停、失联、无流量、被动回放或改派后的会话', {}, async (f) => {
  const group = production(f, 12)
  const { ids, approve, release, entries } = group
  f.add(approve, release, ...ids.flatMap((_, i) => (i === 0 ? [] : observerWait(group, i))))
  f.add(
    ev('stop', 'stop1', 20, { ref: ids[1], note: '不用再验' }),
    ev('offline', 'gone', 20, { ref: ids[2] }),
    { ...productionIssue(group, 3), id: 'complete', result: 'ok', window: 'first', at: when(21) },
    { ...productionIssue(group, 4), id: 'conflicting', result: 'ok', requests: 0, at: when(21) },
    ev('started', 'activeTurn', 20, { ref: ids[5], for: release.id, note: '已在原处排查' }),
  )
  const invalid = [
    {},
    {},
    {},
    {},
    {},
    {},
    { requests: 0 },
    { complete: false },
    { rev: 'another' },
    { env: 'staging' },
    {},
    {},
  ]
  f.configure(...entries.map((b, i) => (i === 10 ? { ...b, session, after: when(23) } : b)))
  const events = invalid.map((extra, i) => productionIssue(group, i, extra))
  invoke(f, 'event', events[11], '--passive')
  invoke(f, 'ingest', { events })
  assert.equal(f.calls().length, 0)
  assert.equal(f.receipts().length, 0)
})

local('同一已确认工单的生产异常，只在同一接收方和委托范围内合查', {}, async (f) => {
  const group = production(f, 2)
  const { ids, approve, release, entries } = group
  f.configure(...entries.map((b) => ({ ...b, session })))
  f.add(approve, release, ...ids.flatMap((_, i) => observerWait(group, i)))
  const events = ids.map((_, i) => productionIssue(group, i, { ticket: { system: 'oncall', id: 'INC-63' } }))
  invoke(f, 'ingest', { events })
  assert.equal(f.calls().length, 1)
  const truth = replay(f.store.read())
  assert.equal(truth.timeline.filter((e) => e.kind === 'joined' && !e.reason).length, 1)
  assert.ok(truth.items.filter((i) => ids.includes(i.id)).every((i) => i.status === 'gap'))
})

local('历史文件按真实 CR 分流，跨项目同号、重复、未绑定和格式错误不串到其他会话', {}, async (f) => {
  const { origin: _old, ...rest } = f.binding
  const other = { id: 'platform35', title: '同号评审', goal: 'analysis', project: 'Platform', owner: 'owner' }
  f.store.append({ work: [other] })
  const binding = (target, repo) => ({
    ...rest,
    ref: target.id,
    project: target.project,
    review: { source: 'gerrit', host: 'review.example.invalid', project: repo, number: '35' },
  })
  f.configure(binding({ id: ref, project: 'Atlas' }, 'org/atlas'), binding(other, 'org/core'))
  const cr = (project, commentId = '4') => ({
    type: 'comment-added',
    change: { project, number: 35, url: 'https://review.example.invalid/35' },
    commentId,
    comment: 'PRIVATE_HISTORY',
    eventCreatedOn: 1760000000,
  })
  const left = cr('org/atlas'),
    right = cr('org/core')
  const array = [left, right, left, cr('org/unbound'), { type: 'change-merged' }]
  const jsonl = array.map((e) => JSON.stringify(e)).join('\n')
  const env = { ...process.env, NODE_ENV: 'production' }
  delete env.NODE_TEST_CONTEXT
  const accept = (input, ...flags) =>
    JSON.parse(
      execFileSync(process.execPath, ['pmc.mjs', 'receive', 'gerrit', '-', '--json', '--db', f.db, ...flags], {
        input,
        env,
        encoding: 'utf8',
        stdio: ['pipe', 'pipe', 'pipe'],
      }),
    )
  assert.throws(() => accept(jsonl))
  assert.equal(f.store.read().events.length, 0)
  const report = accept(jsonl, '--passive')
  assert.equal(report.added, 2)
  assert.equal(report.skipped, 2)
  assert.equal(report.duplicates, 1)
  assert.equal(accept(JSON.stringify(array), '--passive').added, 0)
  const snapshot = f.store.read()
  assert.deepEqual(
    snapshot.events.map((e) => e.ref),
    [ref, other.id],
  )
  assert.ok(!JSON.stringify(snapshot).includes('PRIVATE_HISTORY'))
  assert.throws(() => accept(JSON.stringify([cr('org/core', '7'), { type: 'comment-added' }]), '--passive'))
  assert.equal(f.store.read().events.length, 2)
  assert.equal(accept(JSON.stringify(left)).duplicates, 1)
  assert.equal(f.calls().length, 0)
  assert.equal(accept(JSON.stringify(cr('org/core', '9'))).dispatch[0].state, 'queued')
  assert.equal(f.calls().length, 1)
  assert.ok(f.calls()[0].args[4].includes('platform35'))
})

local('一条评审从换版、核查到再次递交。重复快照不续派，缺依据只唤起一次补证', { goal: 'test' }, async (f) => {
  const { routeReview } = await import('./dispatch.mjs')
  const { origin: _old, ...rest } = f.binding
  const review = { source: 'gerrit', host: 'review.example.invalid', project: 'org/core', number: '8' }
  f.configure({ ...rest, review })
  const origin = reviewOrigin(review)
  const evidenceUrl = 'https://review.example.invalid/c/8/2'
  const raw = {
    type: 'patchset-created',
    change: { project: review.project, number: 8, url: evidenceUrl },
    patchSet: { number: 2, revision: '0'.repeat(40) },
    eventCreatedOn: Date.parse(when(5)) / 1000,
  }
  const offer = { why: '减少重试', change: '使用游标', tests: '覆盖空页', risk: '旧版', suggestion: '看边界' }
  const snapshot = (n, fields) =>
    ev('review', 'read' + n, n, {
      origin,
      patch: 'PS2',
      signal: 'snapshot',
      evidenceUrl,
      open: [],
      ...fields,
    })
  const patch = routeReview('gerrit', raw).event
  assert.equal(patch.origin, origin)
  assert.equal(patch.patch, 'PS2')
  assert.equal(routeReview('gerrit', { ...raw, change: { ...raw.change, project: 'org/other' } }), null)
  assert.equal(invoke(f, 'event', patch).dispatch[0].count, 1)
  assert.match(f.calls()[0].args[4], /只读.*当前版本/)
  assert.equal(invoke(f, 'event', patch).dispatch[0].count, 0)
  const first = snapshot(6, { offer, votes: ['Code-Review +1'] })
  assert.equal(invoke(f, 'event', first).dispatch[0].count, 0)
  assert.deepEqual(f.inspect().review.offer, offer)
  const reopened = snapshot(7, { open: ['d1'] })
  assert.equal(invoke(f, 'event', reopened).dispatch[0].count, 1)
  assert.equal(f.inspect().review.offer, undefined)
  assert.match(f.calls()[1].args[4], /未解决的讨论/)
  assert.equal(invoke(f, 'event', snapshot(8, { open: ['d1'] })).dispatch[0].count, 0)
  assert.equal(invoke(f, 'event', snapshot(9, { offer })).dispatch[0].count, 1)
  assert.equal(f.inspect().review.action, 'proof')
  const msg = f.calls()[2].args[4]
  assert.match(msg, /只补.*依据/)
  assert.match(msg, /不改代码/)
  assert.doesNotMatch(msg, /跟进到目标测试环境实测/)
  assert.equal(invoke(f, 'event', snapshot(10, { offer })).dispatch[0].count, 0)
  invoke(
    f,
    'event',
    snapshot(11, {
      offer,
      handled: [{ id: 'd1', outcome: 'declined', note: '协议约定兼容空值', evidenceUrl }],
    }),
  )
  assert.deepEqual(f.inspect().review.offer, offer)
  assert.equal(f.calls().length, 3)
  const negative = routeReview('gerrit', {
    ...raw,
    type: 'comment-added',
    eventCreatedOn: Date.parse(when(12)) / 1000,
    comment: 'Patch Set 2: UT-1',
    approvals: [{ type: 'UT', value: '-1' }],
  }).event
  assert.equal(negative.signal, 'checks')
  assert.equal(invoke(f, 'event', negative).dispatch[0].count, 1)
  assert.equal(f.inspect().review.offer, undefined)
  assert.equal(f.inspect().review.handled.length, 1)
  assert.equal(f.calls().length, 4)
})

local('GitLab 推送新提交才唤起复核。标题更新、重复、导入与停止后均不唤醒', { goal: 'test' }, async (f) => {
  const { routeReview } = await import('./dispatch.mjs')
  const payload = (n) => ({
    object_kind: 'merge_request',
    project: { id: 88, web_url: 'https://fixture.example.invalid/core' },
    object_attributes: {
      iid: 18,
      action: 'update',
      title: 'private-title',
      oldrev: 'a'.repeat(40),
      last_commit: { id: 'b'.repeat(39) + n },
      updated_at: when(n),
    },
  })
  const title = payload(4)
  delete title.object_attributes.oldrev
  assert.equal(routeReview('gitlab', title), null)
  const change = (n) => routeReview('gitlab', payload(n)).event
  const uppercase = payload(3)
  uppercase.object_attributes.last_commit.id = uppercase.object_attributes.last_commit.id.toUpperCase()
  assert.equal(routeReview('gitlab', uppercase).event.id, change(3).id)
  uppercase.object_attributes.oldrev = change(3).patch
  assert.equal(routeReview('gitlab', uppercase), null)
  invoke(f, 'event', change(3), '--passive')
  assert.equal(invoke(f, 'event', change(3)).dispatch[0].count, 0)
  assert.equal(invoke(f, 'event', change(4)).dispatch[0].count, 1)
  assert.equal(invoke(f, 'event', change(4)).dispatch[0].count, 0)
  assert.doesNotMatch(f.calls()[0].args[4], /private-title/)
  f.add(ev('stop', 'stop-event', 6, { note: '暂停' }))
  invoke(f, 'event', change(8))
  assert.equal(f.calls().length, 1)
})

local('被动读回仍缺依据时，下一条相同的实时快照唤醒一次，已派过的不再抢占', { goal: 'test' }, async (f) => {
  const snapshot = (n) =>
    ev('review', 'read' + n, n, {
      origin,
      patch: 'c'.repeat(40),
      signal: 'snapshot',
      evidenceUrl: 'https://fixture.example.invalid/core/18',
      open: ['A'],
    })
  const note = comment()
  assert.equal(invoke(f, 'event', note).dispatch[0].count, 1)
  invoke(f, 'event', snapshot(6), '--passive')
  const done = ev('resolved', 'reply', 7, { for: note.id, origin, note: '已回复' })
  assert.equal(invoke(f, 'event', done).dispatch[0].count, 0)
  assert.equal(f.calls().length, 1)
  assert.equal(invoke(f, 'event', snapshot(8)).dispatch[0].count, 1)
  assert.equal(invoke(f, 'event', snapshot(9)).dispatch[0].count, 0)
  assert.equal(f.inspect().review.step, 'read8')
  assert.equal(f.calls().length, 2)
})

local('原生换版回调撞上未结束的评论，轮末只接续同一连接下的实时缺口', { goal: 'test' }, async (f) => {
  const { createApp } = await import('./server.mjs')
  const { checkTurn } = await import('./turn-end.mjs')
  const h = createApp(f.db)
  const old = [process.env.PMC_HOOK_TOKEN, process.env.PMC_REVIEW_HOST]
  process.env.PMC_HOOK_TOKEN = 'fixture-only'
  process.env.PMC_REVIEW_HOST = 'fixture.example.invalid'
  const current = comment()
  const next = {
    object_kind: 'merge_request',
    project: { id: 88 },
    object_attributes: {
      iid: 18,
      action: 'update',
      oldrev: 'a'.repeat(40),
      last_commit: { id: 'b'.repeat(40) },
      updated_at: when(7),
    },
  }
  const post = () =>
    h.app.request('http://127.0.0.1:4317/hooks/gitlab', {
      method: 'POST',
      headers: { Host: '127.0.0.1:4317', 'X-Gitlab-Token': 'fixture-only', 'Content-Type': 'application/json' },
      body: JSON.stringify(next),
    })
  try {
    f.add(current, ev('started', 'busy', 6, { for: current.id, note: '核对中' }))
    assert.equal((await (await post()).json()).dispatch[0].count, 0)
    assert.equal((await (await post()).json()).duplicates, 1)
    f.add(ev('resolved', 'respond', 8, { for: current.id, origin, note: '原意见已回' }))
    const finish = { threadId: session, turnId: 'end-review-turn' }
    assert.equal((await checkTurn(f.db, finish)).dispatch[0].count, 1)
    assert.equal((await checkTurn(f.db, finish)).dispatch[0].count, 0)
    assert.equal(f.calls().length, 1)
    assert.match(f.calls()[0].args[4], /只读核对原平台/)
  } finally {
    h.close()
    for (const [ix, key] of ['PMC_HOOK_TOKEN', 'PMC_REVIEW_HOST'].entries()) {
      if (old[ix] === undefined) delete process.env[key]
      else process.env[key] = old[ix]
    }
  }
})

local('原端已有补证安排，不再派发。补证推翻原结论后只交给项目主会话判断一次', { goal: 'test' }, async (f) => {
  const projectSession = '00000000-0000-4000-8000-000000000044'
  writeFileSync(
    process.env.PMC_RUNNERS,
    JSON.stringify({
      projects: [{ project: 'Atlas', session: projectSession }],
      bindings: [f.binding],
    }),
  )
  const common = { origin, patch: 'd'.repeat(40), evidenceUrl: 'https://fixture.example.invalid/core/18' }
  const read = ev('review', 'current', 3, {
    ...common,
    signal: 'snapshot',
    open: [],
    votes: ['CI +1'],
    hold: '再核对旧协议',
  })
  const scheduled = ev('review', 'planned', 4, {
    ...common,
    signal: 'evidence',
    missing: ['item-A'],
    eligibleAt: when(6),
    note: '原定时负责补证',
  })
  const turn = { threadId: session, turnId: 't1' }
  invoke(f, 'event', read)
  invoke(f, 'event', scheduled)
  assert.equal(f.inspect().status, 'gap')
  assert.equal((await f.send())[0].count, 0)
  assert.equal(invoke(f, 'turn-end', turn).dispatch[0].count, 0)
  assert.equal(f.calls().length, 0)
  invoke(f, 'event', ev('started', 'original', 7, { for: scheduled.id, note: '核对现有用例' }), '--passive')
  assert.equal(f.inspect().status, 'active')
  const finding = ev('review', 'checked', 8, {
    ...common,
    signal: 'evidence',
    note: '未改代码',
    handled: [
      {
        id: 'item-A',
        outcome: 'needs_decision',
        note: '旧版重试未覆盖',
        evidenceUrl: common.evidenceUrl + '#test',
      },
    ],
  })
  assert.equal(invoke(f, 'event', finding).dispatch[0].count, 1)
  assert.equal(invoke(f, 'event', finding).dispatch[0].count, 0)
  assert.equal(invoke(f, 'turn-end', turn).dispatch[0].count, 0)
  assert.deepEqual(f.calls()[0].args.slice(0, 3), ['queue', '--thread', projectSession])
  assert.match(f.calls()[0].args[4], /只读核对证据/)
  assert.equal(f.inspect().review.readAt, read.at)
  assert.equal(f.inspect().review.step, finding.id)
  assert.equal(f.calls().length, 1)
})

function analysisReview(f, review, evidenceUrl) {
  const origin = reviewOrigin(review)
  f.configure({ ...f.binding, review, origin })
  const env = { ...process.env, NODE_ENV: 'production' }
  delete env.NODE_TEST_CONTEXT
  const cli = (args, data) =>
    JSON.parse(
      execFileSync(process.execPath, ['pmc.mjs', '--json', '--db', f.db, ...args], {
        input: JSON.stringify(data),
        encoding: 'utf8',
        env,
      }),
    )
  const offer = {
    why: '重试可能放大流量',
    change: '限制重试次数',
    tests: '已有验证通过',
    risk: '生产低频 503 仍待观察',
    suggestion: '请复核重试上限',
  }
  return {
    offer,
    receive: (data) => cli(['receive', review.source, '-', '--host', review.host], data),
    status: () => cli(['status', '--project', f.binding.project]),
    snapshot: (n, patch, extra) =>
      ev('review', 'read' + n, n, {
        origin,
        patch,
        evidenceUrl,
        signal: 'snapshot',
        open: [],
        authored: true,
        offer,
        ...extra,
      }),
  }
}

local(
  '只读 Gerrit 评审无需测试环境。PS2 可送审，分项负票与 PS3 只撤旧建议，评论只交原会话分析',
  { goal: 'analysis' },
  async (f) => {
    const review = { source: 'gerrit', host: 'review.example.invalid', project: 'org/core', number: '35' }
    const url = 'https://review.example.invalid/c/org/core/+/35'
    const { offer, snapshot, receive, status } = analysisReview(f, review, url)
    const raw = (n, patch, data = {}) => ({
      type: 'patchset-created',
      change: { project: review.project, number: 35, url },
      patchSet: { number: patch },
      eventCreatedOn: Date.parse(when(n)) / 1000,
      ...data,
    })
    const read = snapshot(5, 'PS2', { votes: ['Verified +1', 'Code-Review +1'] })
    invoke(f, 'ingest', { events: [read] }, '--passive')
    const initial = status()
    assert.equal(f.store.read().work[0].env, undefined)
    assert.equal(initial.stats.authorReviews, 1)
    assert.equal(initial.stats.ask, 0)
    assert.deepEqual(initial.items[0].review.offer, offer)
    assert.equal(initial.items[0].review.evidenceUrl, url)
    const unrelated = raw(6, 3, { change: { project: 'org/elsewhere', number: 35, url } })
    assert.equal(receive(unrelated).ignored, true)
    assert.equal(status().stats.authorReviews, 1)
    const checks = raw(7, 2, {
      type: 'comment-added',
      comment: 'Patch Set 2: Verified-1',
      approvals: [{ type: 'Verified', value: '-1' }],
    })
    assert.equal(receive(checks).added, 1)
    assert.equal(status().stats.authorReviews, 0)
    invoke(f, 'ingest', { events: [snapshot(8, 'PS2', { votes: ['Verified +1'] })] })
    assert.equal(status().stats.authorReviews, 1)
    assert.equal(receive(raw(9, 3)).added, 1)
    invoke(f, 'event', snapshot(10, 'PS2'))
    const newer = status()
    assert.equal(newer.stats.authorReviews, 0)
    assert.equal(newer.items[0].review.patch, 'PS3')
    assert.equal((await f.send())[0].count, 0)
    assert.deepEqual(f.calls(), [])

    const note = raw(11, 3, { type: 'comment-added', commentId: 'c93', comment: 'PRIVATE_COMMENT' })
    assert.equal(receive(note).dispatch[0].state, 'queued')
    assert.equal(receive(note).duplicates, 1)
    assert.equal(f.calls().length, 1)
    const [{ args }] = f.calls()
    assert.deepEqual(args.slice(0, 3), ['queue', '--thread', session])
    assert.match(args[4], /分析/)
    assert.match(args[4], /不能修改|不改|不得修改/)
    assert.doesNotMatch(args[4], /PRIVATE_COMMENT|跟进到目标测试环境|本轮接着实测|用 revision 记下/)
  },
)

local(
  '只读 GitLab 评审换版与补证只更新事实，原生通知、主动检查和轮末都不派验证',
  { goal: 'analysis' },
  async (f) => {
    const review = { source: 'gitlab', host: 'fixture.example.invalid', project: '88', number: '18' }
    const evidenceUrl = 'https://fixture.example.invalid/core/-/merge_requests/18'
    const { snapshot, receive, status } = analysisReview(f, review, evidenceUrl)
    const first = 'a'.repeat(40)
    const patch = 'b'.repeat(40)
    const change = {
      object_kind: 'merge_request',
      project: { id: 88 },
      object_attributes: {
        iid: 18,
        action: 'update',
        oldrev: first,
        last_commit: { id: patch },
        updated_at: when(5),
      },
    }
    invoke(f, 'ingest', { events: [snapshot(4, first)] })
    assert.equal(receive({ ...change, project: { id: 89 } }).ignored, true)
    assert.equal(status().stats.authorReviews, 1)
    assert.equal(receive(change).added, 1)
    assert.equal(receive(change).duplicates, 1)
    assert.equal(status().stats.authorReviews, 0)
    invoke(f, 'event', snapshot(6, patch, { reviewed: { patch: first, evidenceUrl } }))
    assert.equal(status().stats.authorReviews, 1)
    const missing = ev('review', 'missing', 7, {
      signal: 'evidence',
      patch,
      origin,
      evidenceUrl,
      missing: ['d1'],
      note: '讨论缺少处理依据',
    })
    invoke(f, 'ingest', { events: [missing] })
    const current = status()
    assert.equal(current.stats.authorReviews, 0)
    assert.deepEqual(current.items[0].review.missing, ['d1'])
    assert.equal((await f.send())[0].count, 0)
    invoke(f, 'turn-end', { threadId: session, turnId: 'review-only' })
    assert.deepEqual(f.calls(), [])
    assert.deepEqual(f.receipts(), [])
  },
)

// These changes were already merged elsewhere. There is no PMC release batch
// or staging assignment, and the project manager is not their observer.
function merged(f, ids) {
  const project = f.binding.project
  const work = ids.map((id) => ({ id, project, goal: 'follow', owner: '原会话', title: '等部署 ' + id }))
  f.store.append({ work })
  const items = ids.map((ref, i) => ({ ref, session: session.slice(0, -3) + String(200 + i), cwd: f.root }))
  const projects = [{ project, session, investigateAfter: when(1) }]
  const configure = (bindings) =>
    writeFileSync(process.env.PMC_RUNNERS, JSON.stringify({ projects, bindings }))
  configure(items.map((b) => ({ ...b, enabled: true, project, goal: 'follow', after: when(5) })))
  return { project, items, configure }
}

const deployed = (ref, n = 8) =>
  ev('deployed', 'deployment-' + ref, n, {
    ref,
    change: 'merged-' + ref,
    rev: 'app-72',
    env: 'production',
    windows: 2,
    evidenceUrl: 'https://deploy.example.invalid/app/72',
    note: 'PRIVATE_MANIFEST 记录了该合入修订与构建的对应关系',
  })

local('三项已合入的跟进只绑定原会话，部署实际包含哪项就只唤起哪项', {}, async (f) => {
  const { project, items, configure } = merged(f, ['first', 'second', 'third'])
  configure([])
  const links = { project, items }
  const review = { source: 'gitlab', host: 'fixture.example.invalid', project: '88', number: '18' }
  assert.equal(invoke(f, 'connect', { project, items: [{ ...items[0], review }] }).skipped, 1)
  assert.equal(invoke(f, 'connect', { project, items: [{ ...items[0], origin }] }).skipped, 1)
  assert.equal(invoke(f, 'connect', links, '--passive').wouldAdd, 3)
  assert.equal(bindings().length, 0)
  assert.equal(invoke(f, 'connect', links).added, 3)
  assert.ok(bindings().every((b) => b.goal === 'follow' && !b.review && !b.origin))
  assert.equal(invoke(f, 'connect', links).unchanged, 3)
  const { ref, session: observer } = items[1]
  invoke(f, 'event', ev('listening', 'waiting', 6, { ref, note: '已合入，等实际部署' }))
  assert.deepEqual(f.calls(), [])
  const event = { ...deployed(ref), at: new Date().toISOString() }
  assert.equal(invoke(f, 'event', event).dispatch[0].state, 'queued')
  assert.equal(invoke(f, 'event', event).duplicates, 1)
  assert.equal(f.calls().length, 1)
  const [{ args }] = f.calls()
  assert.deepEqual(args.slice(0, 3), ['queue', '--thread', observer])
  for (const token of [ref, event.id, '只读', 'started', 'sample']) assert.ok(args[4].includes(token))
  assert.doesNotMatch(args[4], /PRIVATE_MANIFEST|目标测试环境|请.*合入代码/)
  assert.deepEqual(
    f.receipts().map((e) => [e.ref, e.for, e.state]),
    [
      [ref, event.id, 'claimed'],
      [ref, event.id, 'queued'],
    ],
  )
  const data = f.store.read()
  assert.equal(data.batches.length, 0)
  assert.ok(data.events.every((e) => ['listening', 'deployed', 'delivery'].includes(e.kind)))
})

local('导入、历史重放、授权前及同刻部署、停止、普通评论和合入结果都不能触发核查', {}, async (f) => {
  const { items } = merged(f, ['passive', 'snapshot', 'early', 'equal', 'stopped', 'commented', 'merged'])
  const passive = deployed('passive')
  const snapshot = deployed('snapshot')
  invoke(f, 'event', passive, '--passive')
  invoke(f, 'ingest', { ...f.store.read(), events: [snapshot] })
  invoke(f, 'ingest', {
    events: [
      passive,
      snapshot,
      { ...deployed('early', 3), seenAt: when(10) },
      deployed('equal', 5),
      ev('stop', 'stop-follow', 7, { ref: 'stopped', note: '停止跟进' }),
      deployed('stopped'),
      ev('comment', 'message', 9, { ref: 'commented', note: '评论提到已部署' }),
      ev('result', 'merge-only', 9, { ref: 'merged', note: '已合入，暂无部署依据' }),
    ],
  })
  invoke(f, 'turn-end', { threadId: items[0].session, turnId: 'unrelated' })
  assert.deepEqual(f.calls(), [])
  assert.deepEqual(f.receipts(), [])
})

local('合入后原会话已接手并等待，第三天有流量的 503 只唤起原观察者一次', {}, async (f) => {
  const { items } = merged(f, ['latency', 'other'])
  const { ref, session: observer } = items[0]
  const event = deployed(ref)
  invoke(f, 'event', event)
  invoke(f, 'ingest', {
    events: [
      ev('started', 'taking', 10, { ref, for: event.id, note: '核对生产构建' }),
      ev('listening', 'armed', 11, { ref, note: '等网关实际流量' }),
    ],
  })
  const sample = (id, n, extra) =>
    ev('sample', id, n, {
      ref,
      rev: event.rev,
      env: 'production',
      window: id,
      result: 'issue',
      requests: 51,
      complete: true,
      ...extra,
    })
  invoke(f, 'ingest', {
    events: [
      sample('empty', 12, { requests: 0 }),
      sample('wrong', 13, { rev: 'app-71' }),
      sample('normal', 14, { result: 'ok' }),
    ],
  })
  assert.equal(f.calls().length, 1)
  const issue = sample('gateway-503', dayThree)
  invoke(f, 'event', issue)
  invoke(f, 'event', issue)
  invoke(f, 'event', sample('still-failing', dayThree + 1))
  assert.deepEqual(
    f.calls().map((call) => call.args[2]),
    [observer, observer],
  )
  assert.ok(f.calls()[1].args[4].includes(issue.id))
  assert.match(f.calls()[1].args[4], /只读/)
  assert.deepEqual(
    f
      .receipts()
      .filter((e) => e.state === 'queued')
      .map((e) => e.for),
    [event.id, issue.id],
  )
  const gaps = (threadId) => invoke(f, 'turn-end', { threadId, turnId: 'after-503' }, '--passive').gaps
  assert.deepEqual(gaps(observer), [{ ref, kind: 'start' }])
  assert.deepEqual(gaps(session), [])
})
