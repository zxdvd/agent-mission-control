import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, writeFileSync, rmSync, existsSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { createApp } from './server.mjs'
import { openStore } from './store.mjs'
import { convertReview } from './review.mjs'
import { changeLink, connectExisting, loadLinks } from './link.mjs'
import { fileURLToPath } from 'node:url'

test(
  'Two desktops connect one project and one MR, CLI picks up the local links and an export stays portable',
  { skip: process.platform === 'win32' },
  async (t) => {
    const dir = mkdtempSync(join(tmpdir(), 'pmc-link-'))
    const db = join(dir, 'db.sqlite')
    const log = join(dir, 'queue.jsonl')
    const stub = join(dir, 'local.mjs')
    const config = db + '.runners.json'
    const saved = { ...process.env }
    const project = 'Atlas'
    const session = '00000000-0000-4000-8000-000000000014'
    const reviewSession = '00000000-0000-4000-8000-000000000021'
    const refs = { task: 'task1', test: 'mr1' }
    const noteReview = { host: 'gitlab.example.invalid', source: 'gitlab', project: '88', number: '13' }
    const store = openStore(db)
    const { app, close } = createApp(db)
    t.after(() => {
      close()
      store.close()
      for (const k of Object.keys(process.env)) if (!(k in saved)) delete process.env[k]
      Object.assign(process.env, saved)
      rmSync(dir, { recursive: true, force: true })
    })
    process.env.PMC_CODEX_BIN = stub
    process.env.PATH = dir
    delete process.env.PMC_RUNNERS
    writeFileSync(
      stub,
      `#!${process.execPath}
import {appendFileSync} from 'node:fs'
appendFileSync(${JSON.stringify(log)},JSON.stringify(process.argv.slice(2))+'\\n')
`,
      { mode: 0o700 },
    )
    const env = { HOME: dir, PATH: dir, PMC_DB: db, PMC_CODEX_BIN: stub }
    const cli = (args, body) =>
      JSON.parse(
        execFileSync(process.execPath, ['pmc.mjs', '--json', ...args], {
          env,
          input: body ? JSON.stringify(body) : undefined,
          encoding: 'utf8',
        }),
      )
    const calls = () =>
      existsSync(log)
        ? readFileSync(log, 'utf8')
            .trim()
            .split('\n')
            .map((line) => JSON.parse(line))
        : []
    const call = async (url, body, status = 200) => {
      const r = await app.request('http://127.0.0.1/api/' + url, {
        method: body ? 'POST' : 'GET',
        headers: { Host: '127.0.0.1', 'X-PMC': 'desk', 'content-type': 'application/json' },
        body: body ? JSON.stringify(body) : undefined,
      })
      const json = await r.json()
      assert.equal(r.status, status, JSON.stringify(json).slice(0, 180))
      return json
    }
    const now = () => new Date().toISOString()
    const work = Object.entries(refs).map(([goal, id]) => ({
      id,
      goal,
      owner: 'owner',
      title: id,
      project,
      ...(goal === 'test' ? { env: 'staging' } : {}),
    }))
    store.append({
      work: [
        ...work,
        { project, owner: 'owner', title: '夜间巡检', goal: 'schedule', id: 'night' },
        { project, owner: 'owner', title: '试点', goal: 'shared', parties: [project, 'New'], id: 'scope' },
      ],
    })
    const prior = await call('links')
    assert.deepEqual(prior.projects, [])
    const post = (props, status) => call('links', { project, cwd: dir, session, ...props }, status)
    await post({ version: prior.version, investigate: true })
    const links = await call('links')
    assert.equal(links.projects[0].session, session)
    assert.ok(links.projects[0].investigateAfter)
    await post({ version: prior.version, remove: true }, 409)
    await post({ version: links.version, ref: refs.test, review: { ...noteReview, project: 'abc' } }, 400)
    await post({ version: links.version, ref: refs.test, review: noteReview, session: reviewSession })
    assert.deepEqual((await call('state')).linked, ['mr1'])
    assert.deepEqual((await call('state')).chats, [project])
    const linked = await call('links')
    const reviewLabel = 'GitLab MR !13 · gitlab.example.invalid / 88'
    assert.equal((await call('state')).reviews.mr1, reviewLabel)
    assert.equal(cli(['show', 'mr1']).link.review, reviewLabel)
    assert.equal(cli(['show', 'mr1', '--at', now()]).link, undefined)
    assert.equal(linked.reviews[0].session, reviewSession)
    await post({ version: linked.version, ref: refs.test, review: noteReview, session: reviewSession })
    assert.deepEqual(await call('links'), linked, 'saving the same destination preserved the delegation time')
    assert.ok(!JSON.stringify(cli(['export'])).includes(session))
    assert.ok(!JSON.stringify(cli(['export'])).includes(reviewSession))
    assert.equal(calls().length, 0)
    const comment = convertReview(
      'gitlab',
      {
        object_kind: 'note',
        project: { id: 88 },
        merge_request: { iid: 13 },
        object_attributes: { id: 74, noteable_type: 'MergeRequest', created_at: now(), note: 'sensitive' },
      },
      refs.test,
      'gitlab.example.invalid',
    )
    assert.equal(comment.origin, linked.reviews[0].origin)
    assert.equal(cli(['event', '-'], comment).dispatch[0].state, 'queued')
    assert.equal(calls()[0][2], reviewSession)
    assert.ok(calls()[0][4].includes(reviewLabel))
    const task = { revision: store.read().revision, ref: refs.task }
    assert.equal((await call('delegate', task)).state, 'queued')
    assert.equal((await call('delegate', task)).state, 'duplicate')
    assert.equal(calls()[1][2], session)
    assert.equal(calls().length, 2)
    const f = {
      id: 'plan_f',
      kind: 'scheduled',
      ref: 'night',
      at: now(),
      due: new Date(Date.now() + 60000).toISOString(),
    }
    const run = { id: 'failed', kind: 'run', for: f.id, ref: 'night', at: now(), result: 'failed' }
    cli(['ingest', '-', '--passive'], { events: [f, run] })
    cli(['ingest', '-'], { events: [run, { ...f, id: 'plan_g' }] })
    assert.equal(calls().length, 2)
    const result = cli(['event', '-'], { ...run, id: 'second-failed', for: 'plan_g', at: now() })
    assert.equal(result.dispatch.at(-1)?.state, 'queued')
    assert.equal(calls().length, 3)
    const q = {
      id: 'q',
      ref: 'scope',
      kind: 'question',
      at: now(),
      until: new Date(Date.now() + 3600000).toISOString(),
      fallback: '维持现状',
      note: '试点范围',
    }
    store.append({ events: [q] })
    const decision = await call('write', {
      revision: store.read().revision,
      interactive: true,
      notify: true,
      changes: {
        events: [{ ref: 'scope', id: 'answer', kind: 'answer', at: now(), note: '先给两个人', for: 'q' }],
      },
    })
    assert.deepEqual(
      decision.notices.map((x) => x.state),
      ['queued', 'local'],
    )
    assert.equal(calls().length, 4)
    assert.equal((await call('state')).items.find((i) => i.id === 'scope').status, 'gap')
    await post({ version: linked.version, ref: refs.test, remove: true })
    await post({ version: (await call('links')).version, remove: true })
    assert.deepEqual((await call('state')).chats, [])
    assert.deepEqual((await call('state')).linked, [])
    assert.ok(existsSync(config))
    assert.ok(store.read().work.length >= 4)
    assert.equal(calls().length, 4)
  },
)

function localBatch(name, run) {
  test(name, (t) => {
    const dir = mkdtempSync(join(tmpdir(), 'pmc-bulk-'))
    const path = join(dir, 'isolated.sqlite')
    const file = path + '.runners.json'
    const env = { HOME: dir, CODEX_HOME: dir, PATH: dir, PMC_RUNNERS: file, PMC_CODEX_BIN: join(dir, 'absent') }
    const saved = { ...process.env }
    Object.assign(process.env, env)
    const store = openStore(path)
    t.after(() => {
      store.close()
      for (const k of Object.keys(env)) {
        if (saved[k] === undefined) delete process.env[k]
        else process.env[k] = saved[k]
      }
      rmSync(dir, { recursive: true, force: true })
    })
    const project = 'Atlas'
    const session = (n) => '00000000-0000-4000-8001-' + String(n).padStart(12, '0')
    const entry = (n) => ({
      ref: 'm' + n,
      session: session(n),
      cwd: dir,
      review: { source: 'gitlab', host: 'code.example.invalid', project: '88', number: String(n) },
    })
    const work = Array.from({ length: 24 }, (_, n) => ({
      id: 'm' + (n + 1),
      project,
      owner: '原执行者',
      title: '已有评审',
      ...(n % 2 ? { goal: 'analysis' } : { goal: 'test', env: 'staging2' }),
    }))
    const identity = { project, owner: '原执行者', title: '实际部署后核查' }
    store.append({
      work: [
        ...work,
        { ...identity, goal: 'production', id: 'post', env: 'stage' },
        { ...identity, goal: 'task', id: 'task' },
        { ...identity, goal: 'analysis', id: 'other', project: 'Other' },
      ],
      batches: [{ ...identity, id: 'ship', items: ['post'], closeAt: '2026-11-30T04:00:00Z' }],
    })
    const connect = (items, passive = false) => connectExisting(path, store.read(), { project, items }, passive)
    run({ path, file, dir, store, entry, session, project, connect, env })
  })
}

localBatch('同一项目 25 个原会话一次接入，预检不落盘，重做不改变起点，不派工', (f) => {
  const entries = Array.from({ length: 24 }, (_, i) => f.entry(i + 1))
  entries[1].review = { source: 'gerrit', host: 'cr.example.invalid', project: 'atlas/web', number: 89 }
  entries.push({ ref: 'post', session: f.session(25) })
  const before = f.store.read()
  const preview = f.connect(entries, true)
  assert.equal(preview.added, 0)
  assert.equal(preview.wouldAdd, 25)
  assert.ok(preview.items.every((i) => i.state === 'wouldAdd'))
  assert.equal(existsSync(f.file), false)
  const start = Date.now()
  const report = f.connect(entries)
  const end = Date.now()
  assert.equal(report.added, 25)
  assert.equal(report.skipped, 0)
  assert.ok(!JSON.stringify(report).includes(f.session(1)))
  const saved = loadLinks(f.path)
  assert.deepEqual(saved.projects, [])
  assert.equal(saved.reviews[0].goal, 'test')
  assert.equal(saved.reviews[1].goal, 'analysis')
  assert.match(saved.reviews[1].origin, /^gerrit_/)
  assert.equal(saved.reviews.at(-1).goal, 'production')
  assert.equal(saved.reviews.at(-1).origin, undefined)
  assert.equal(new Set(saved.reviews.map((b) => b.after)).size, 1)
  assert.ok(saved.reviews.every((b) => Date.parse(b.after) >= start && Date.parse(b.after) <= end))
  const inode = statSync(f.file).ino
  entries[0].review.host = 'CODE.EXAMPLE.INVALID'
  assert.equal(f.connect(entries).unchanged, 25)
  assert.equal(statSync(f.file).ino, inode)
  assert.deepEqual(loadLinks(f.path), saved)
  assert.equal(f.store.read().revision, before.revision)
  assert.equal(f.store.read().events.length, 0)
})

localBatch('已有绑定、跨项目、禁用或叫停和歧义的来源逐项保留，独立连接仍可添加', (f) => {
  const main = { project: f.project, session: f.session(31), enabled: true }
  const disabled = { ...f.entry(6), enabled: false, project: f.project, goal: 'analysis' }
  writeFileSync(f.file, JSON.stringify({ projects: [main], bindings: [disabled], custom: 'kept' }))
  assert.equal(f.connect([f.entry(1)]).added, 1)
  const original = loadLinks(f.path)
  f.store.append({
    events: [
      { id: 's', ref: 'm5', kind: 'stop', at: '2025-01-01T00:00:00Z', note: '停下' },
      {
        id: 'v',
        ref: 'm15',
        kind: 'stop',
        scope: 'verification',
        at: '2025-01-01T00:00:00Z',
        note: '评论照跟',
      },
    ],
  })
  const inputs = [
    { ...f.entry(1), session: f.session(8) },
    { ...f.entry(2), review: f.entry(1).review },
    { ...f.entry(3), review: f.entry(4).review },
    f.entry(4),
    f.entry(5),
    f.entry(6),
    { ...f.entry(7), ref: 'other' },
    { ...f.entry(8), ref: 'task' },
    { ...f.entry(9), after: '2020-01-01T00:00:00Z' },
    { ...f.entry(10), session: 'bad' },
    { ...f.entry(11), cwd: 'relative' },
    { ...f.entry(2), ref: 'post' },
    { ...f.entry(2), review: undefined },
    null,
    f.entry(13),
    { ...f.entry(13), session: f.session(22) },
    f.entry(15),
    f.entry(14),
  ]
  const check = f.connect(inputs, true)
  assert.equal(check.skipped, inputs.length - 2)
  assert.deepEqual(loadLinks(f.path), original)
  const report = f.connect(inputs)
  assert.equal(report.added, 2)
  assert.ok(report.items.slice(0, -2).every((i) => i.state === 'skipped' && i.reason))
  assert.deepEqual(
    report.items.map((i) => i.reason),
    check.items.map((i) => i.reason),
  )
  const result = loadLinks(f.path)
  assert.deepEqual(
    result.reviews.map((r) => r.ref),
    ['m1', 'm15', 'm14'],
  )
  assert.deepEqual(result.reviews[0], original.reviews[0])
  const raw = JSON.parse(readFileSync(f.file, 'utf8'))
  assert.deepEqual(raw.projects, [main])
  assert.deepEqual(raw.bindings[0], disabled)
  assert.equal(raw.custom, 'kept')
})

localBatch('桌面在预检后改动连接，批量写入拒绝覆盖，保留新版本并清理临时文件', (f) => {
  const version = loadLinks(f.path).version
  const item = f.entry(1)
  // Simulate another process committing just after this batch read its base.
  Object.defineProperty(item, 'session', {
    get() {
      if (!existsSync(f.file))
        changeLink(f.path, f.store.read(), { version, project: f.project, session: f.session(99) })
      return f.session(1)
    },
  })
  assert.throws(() => f.connect([item]), { code: 'REVISION_CONFLICT' })
  assert.deepEqual(loadLinks(f.path).reviews, [])
  assert.equal(loadLinks(f.path).projects[0].session, f.session(99))
  assert.equal(
    readdirSync(f.dir).some((n) => n.endsWith('.new') || n.endsWith('.lock')),
    false,
  )
  writeFileSync(f.file + '.lock', 'another writer')
  assert.throws(() => f.connect([f.entry(2)]), { code: 'REVISION_CONFLICT' })
  assert.equal(readFileSync(f.file + '.lock', 'utf8'), 'another writer')
  assert.deepEqual(loadLinks(f.path).reviews, [])
})

localBatch('仅接受单一已登记项目，不能借批量接口连接主会话或改写生效时间', (f) => {
  for (const value of [
    null,
    { items: [] },
    { project: 'absent', items: [] },
    { project: f.project, items: [], after: 'old' },
  ])
    assert.throws(() => connectExisting(f.path, f.store.read(), value))
  const report = f.connect([
    { session: f.session(1) },
    { ...f.entry(1), goal: 'test' },
    { ...f.entry(3), origin: 'fake' },
  ])
  assert.equal(report.skipped, 3)
  assert.equal(existsSync(f.file), false)
})

localBatch('隔离 CLI 连接只写主机配置，预检以后再正式接入', (f) => {
  const src = join(f.dir, 'links.json')
  writeFileSync(src, JSON.stringify({ project: f.project, items: [f.entry(1), f.entry(2)] }))
  const cli = (opts) =>
    JSON.parse(
      execFileSync(
        process.execPath,
        [
          fileURLToPath(new URL('./pmc.mjs', import.meta.url)),
          '--json',
          '--db',
          f.path,
          'connect',
          src,
          ...opts,
        ],
        { env: f.env, encoding: 'utf8', timeout: 10000 },
      ),
    )
  assert.equal(cli(['--passive']).wouldAdd, 2)
  assert.equal(existsSync(f.file), false)
  assert.equal(cli([]).added, 2)
  assert.equal(cli([]).unchanged, 2)
  assert.equal(f.store.read().events.length, 0)
})
