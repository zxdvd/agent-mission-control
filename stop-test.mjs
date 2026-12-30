// Use a disposable database, project, user profile and queue executable.
import test from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { replay } from './engine.mjs'
import { notifyStop } from './stop.mjs'
import { openStore } from './store.mjs'

const ref = 'mr17',
  project = 'Atlas'
const session = '00000000-0000-4000-8000-000000000014'
const main = '00000000-0000-4000-8000-000000000016'
const when = (n) => new Date(Date.UTC(2025, 0, 1, 0, n)).toISOString()
const stop = { id: 'stop1', kind: 'stop', ref, at: when(1), note: 'private-reason' }
const verify = { ...stop, scope: 'verification' }
const later = { ...stop, id: 'stop2', at: when(3) }
const receipt = { id: 'ack', kind: 'stopped', ref, for: stop.id, at: when(2) }

function local(name, goal, run, mode = 'queued') {
  test(name, { skip: process.platform === 'win32' && 'POSIX test executable' }, async (t) => {
    const root = mkdtempSync(join(tmpdir(), 'pmc-stop-'))
    const path = join(root, 'local db.sqlite'),
      config = join(root, 'bindings.json')
    const cli = join(root, 'queue.mjs'),
      log = join(root, 'calls.jsonl')
    const env = { PMC_RUNNERS: config, PMC_CODEX_BIN: cli, PATH: root, HOME: root, CODEX_HOME: root }
    const previous = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]))
    const store = openStore(path)
    t.after(() => {
      store.close()
      for (const [key, value] of Object.entries(previous)) {
        if (value === undefined) delete process.env[key]
        else process.env[key] = value
      }
      rmSync(root, { recursive: true, force: true })
    })
    Object.assign(process.env, env)
    writeFileSync(
      cli,
      `#!${process.execPath}
import { appendFileSync } from 'node:fs'
appendFileSync(${JSON.stringify(log)}, JSON.stringify(process.argv.slice(2))+'\\n')
if ('${mode}' === 'resume_failed') console.error('Message was queued, but could not resume thread 123')
if ('${mode}' === 'unknown') process.exitCode = 7
`,
      { mode: 0o700 },
    )
    const production = goal === 'production'
    const work = { id: ref, project, goal, env: 'staging', title: 'private-title', owner: 'original' }
    const batches = production ? [{ ...work, id: 'ship', items: [ref], closeAt: when(30) }] : []
    store.append({ work: [work], batches })
    const binding = {
      enabled: true,
      ref,
      project,
      session,
      after: when(0),
      cwd: root,
      ...(production || goal === 'follow'
        ? { goal }
        : { goal: goal === 'analysis' ? goal : 'test', origin: 'gitlab_' + 'a'.repeat(64) }),
    }
    const configure = (...bindings) =>
      writeFileSync(config, JSON.stringify({ projects: [{ project, session: main }], bindings }))
    configure(binding)
    const calls = () =>
      existsSync(log)
        ? readFileSync(log, 'utf8')
            .trim()
            .split('\n')
            .map((s) => JSON.parse(s))
        : []
    const add = (...events) => store.append({ events })
    const send = (id = stop.id, db = store) => notifyStop(path, db, ref, id)
    const progress = () =>
      store
        .read()
        .events.filter((e) => e.kind === 'delivery')
        .map((e) => [e.for, e.state])
    const item = () => replay(store.read()).items.find((i) => i.id === ref)
    await run({ path, store, binding, configure, calls, add, send, progress, item })
  })
}

for (const goal of ['analysis', 'test', 'production', 'follow']) {
  local(goal + ' stops at the original session once across two desktops', goal, async (f) => {
    f.add(goal === 'test' ? verify : stop)
    const second = openStore(f.path)
    try {
      assert.deepEqual(await Promise.all([f.send(), f.send(stop.id, second)]), [
        { state: 'queued' },
        { state: 'duplicate' },
      ])
    } finally {
      second.close()
    }
    const [args] = f.calls()
    assert.equal(f.calls().length, 1)
    assert.deepEqual(args, ['queue', '--thread', session, '--message', args[4], '--resume'])
    assert.ok(args[4].includes(f.path))
    assert.match(args[4], goal === 'test' ? /仅停止本项后续验证.*评论.*照常/ : /停止本事项全部后续工作/)
    assert.match(args[4], /其他事项照常.*不强杀.*不回滚.*不重开/)
    assert.match(args[4], /event - --passive\n.*"kind":"stopped","for":"stop1"/)
    assert.doesNotMatch(args[4], /private-/)
    assert.ok(!args[4].includes(main))
    assert.deepEqual(f.progress(), [
      [stop.id, 'claimed'],
      [stop.id, 'queued'],
    ])
    assert.equal(f.item().stopNotice, 'queued')
    f.add(receipt)
    assert.deepEqual(await f.send(), { state: 'received' })
    assert.equal(f.item().stopNotice, undefined)
    assert.equal(f.calls().length, 1)
  })
}

local(
  'A newer whole stop replaces a verification stop, even if verification was acknowledged',
  'test',
  async (f) => {
    f.add(verify, receipt)
    assert.deepEqual(await f.send(), { state: 'received' })
    f.add(later)
    assert.deepEqual(await f.send(), { state: 'local' })
    assert.deepEqual(await f.send(later.id), { state: 'queued' })
    assert.equal(f.calls().length, 1)
    assert.match(f.calls()[0][4], /停止本事项全部后续工作/)
  },
)

local('No fallback to a main thread or a different delegation', 'test', async (f) => {
  f.add(stop)
  f.configure()
  assert.deepEqual(await f.send(), { state: 'local' })
  for (const patch of [
    { ref: 'other' },
    { project: 'other' },
    { goal: 'analysis' },
    { enabled: false },
    { after: when(2) },
  ]) {
    f.configure({ ...f.binding, ...patch })
    assert.deepEqual(await f.send(), { state: 'local' })
  }
  assert.deepEqual([f.calls(), f.progress()], [[], []])
})

local('Schedule stops do not wake review or main sessions', 'schedule', async (f) => {
  f.add(stop)
  assert.deepEqual(await f.send(), { state: 'local' })
  assert.deepEqual([f.calls(), f.progress()], [[], []])
})

local('A competing desktop claims first, then exits before recording the queue result', 'test', async (f) => {
  f.add(stop)
  const db = {
    ...f.store,
    append(data, revision) {
      f.add({ ...data.events[0], id: 'other-desktop' })
      return f.store.append(data, revision)
    },
  }
  assert.deepEqual(await f.send(stop.id, db), { state: 'duplicate' })
  assert.deepEqual(f.progress(), [[stop.id, 'claimed']])
  assert.deepEqual(f.calls(), [])
})

for (const mode of ['unknown', 'resume_failed']) {
  local(
    'Uncertain stop delivery is never re-sent after ' + mode,
    'analysis',
    async (f) => {
      f.add(stop)
      assert.deepEqual(await f.send(), { state: mode })
      assert.deepEqual(await f.send(), { state: 'duplicate' })
      assert.equal(f.calls().length, 1)
      assert.deepEqual(f.progress(), [
        [stop.id, 'claimed'],
        [stop.id, mode],
      ])
      assert.equal(f.item().stopNotice, mode)
    },
    mode,
  )
}

for (const race of ['acknowledged', 'superseded', 'rebound']) {
  local('Check again after claiming when ' + race, 'test', async (f) => {
    f.add(verify)
    const db = {
      ...f.store,
      append(data, revision) {
        const saved = f.store.append(data, revision)
        if (data.events[0].state === 'claimed') {
          if (race === 'rebound') f.configure({ ...f.binding, session: main })
          else f.add(race === 'acknowledged' ? receipt : later)
        }
        return saved
      },
    }
    assert.deepEqual(await f.send(stop.id, db), { state: race === 'acknowledged' ? 'received' : 'unknown' })
    assert.deepEqual(f.calls(), [])
    assert.equal(f.item().stopNotice, race === 'rebound' ? 'unknown' : undefined)
  })
}
