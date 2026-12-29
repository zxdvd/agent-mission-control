// Local-only integration tests. PATH, HOME, CODEX_HOME, queue and DB are all isolated.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdtempSync, writeFileSync, readFileSync, rmSync, existsSync, realpathSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, relative } from 'node:path'
import { fileURLToPath } from 'node:url'
import { openStore, RevisionConflict } from './store.mjs'
import { conversationProjects, delegateTask, notifyDecision, sendNote } from './conversation.mjs'
import { replay } from './engine.mjs'

const project = 'Orbit Chat'
const session = '00000000-0000-4000-8000-000000000011'
const second = '00000000-0000-4000-8000-000000000012'
const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
const note = {
  id: 'user_01',
  at: '2026-01-01T08:00:00Z',
  project,
  text: "只讨论撤回，不开测。\n保留原文 “--resume” 和单引号 '。",
}

function local(title, fn) {
  test(title, { skip: process.platform === 'win32' && 'requires a POSIX executable fixture' }, async (t) => {
    const root = realpathSync(mkdtempSync(join(tmpdir(), 'pmc-notes-')))
    const path = join(root, '工作 台.sqlite')
    const log = join(root, 'trace.jsonl')
    const settings = join(root, 'runners.json')
    const mock = join(root, 'queue-test.mjs')
    const isolated = {
      PMC_RUNNERS: settings,
      PMC_CODEX_BIN: mock,
      PMC_DB: join(root, 'wrong.sqlite'),
      PMC_HOOK_TOKEN: 'test-token',
      PATH: root,
      HOME: root,
      CODEX_HOME: root,
    }
    const old = Object.fromEntries(Object.keys(isolated).map((k) => [k, process.env[k]]))
    const store = openStore(path)
    t.after(() => {
      store.close()
      for (const [k, v] of Object.entries(old)) {
        if (v === undefined) delete process.env[k]
        else process.env[k] = v
      }
      rmSync(root, { recursive: true, force: true })
    })
    Object.assign(process.env, isolated)
    function configure(data) {
      writeFileSync(settings, JSON.stringify(data))
    }
    function fake(mode = 'ok') {
      writeFileSync(
        mock,
        `#!${process.execPath}
import { appendFileSync } from 'node:fs'
import { DatabaseSync } from 'node:sqlite'
// Match the real receiver's busy timeout when concurrent party receipts commit.
const db = new DatabaseSync(${JSON.stringify(path)}, { readOnly: true, timeout: 10000 })
const committed = db.prepare("SELECT COUNT(*) AS n FROM pmc_records WHERE kind='notes'").get().n
const events = db.prepare("SELECT body FROM pmc_records WHERE kind='events'").all().map(row => JSON.parse(row.body))
db.close()
appendFileSync(${JSON.stringify(log)}, JSON.stringify({
  args: process.argv.slice(2), cwd: process.cwd(), committed, events,
  leaked: Object.keys(process.env).filter(k => k.startsWith('PMC_'))
}) + '\\n')
console.log('private-stdout')
if (${JSON.stringify(mode)} === 'warning') console.error('private-stderr')
if (${JSON.stringify(mode)} === 'exit') process.exitCode = 17
`,
        { mode: 0o700 },
      )
    }
    configure({ projects: [{ project, session, cwd: root }] })
    fake()
    const trace = () =>
      existsSync(log)
        ? readFileSync(log, 'utf8')
            .trim()
            .split('\n')
            .map((v) => JSON.parse(v))
        : []
    const send = (message = note, version = store.read().revision) =>
      sendNote(store, message, version, relative(process.cwd(), path))
    await fn({ root, path, store, configure, trace, send, fake })
  })
}

local('未配置或未绑定只保存用户笔记，后来添加绑定也不重发旧消息', async (f) => {
  f.configure({ bindings: [] })
  assert.deepEqual(conversationProjects(), [])
  assert.deepEqual(await f.send(), { state: 'local' })
  f.configure({ projects: [{ project, session }] })
  assert.deepEqual(await f.send(), { state: 'duplicate' })
  assert.deepEqual(await f.send({ ...note, id: 'b', project: 'Atlas' }), { state: 'local' })
  delete process.env.PMC_RUNNERS
  assert.deepEqual(conversationProjects(), [])
  assert.deepEqual(await f.send({ ...note, id: 'c' }), { state: 'local' })
  assert.equal(f.trace().length, 0)
  assert.deepEqual(f.store.read().notes[0], { ...note, author: 'user' })
})

local('只投递到指定主会话，保留多行文本，命令行回报不会再次投递', async (f) => {
  f.configure({
    bindings: [],
    projects: [
      { project: 'Atlas', session: second },
      { project, session, cwd: f.root },
    ],
  })
  assert.deepEqual(conversationProjects(), ['Atlas', project])
  const [a, retry] = await Promise.all([f.send(note, 0), f.send(note, 0)])
  assert.deepEqual(a, { state: 'queued' })
  assert.deepEqual(retry, { state: 'duplicate' })
  assert.deepEqual(await f.send(), { state: 'duplicate' })
  const [request] = f.trace()
  assert.equal(request.committed, 1)
  assert.equal(request.cwd, f.root)
  assert.deepEqual(request.leaked, [])
  const message = request.args[4]
  assert.deepEqual(request.args, ['queue', '--thread', session, '--message', message, '--resume'])
  assert.ok(message.endsWith(note.text))
  assert.ok(message.includes(cli))
  assert.ok(message.includes(f.path))
  assert.ok(message.includes('--db'))
  assert.ok(message.includes('note --project'))
  assert.ok(message.includes('--text'))
  assert.equal(message.includes('wrong.sqlite'), false)
  const notes = f.store.read().notes
  assert.deepEqual(notes[0], { ...note, author: 'user' })
  assert.equal(notes[1].author, 'delivery')
  assert.equal(notes[1].replyTo, note.id)
  assert.equal(notes[1].state, 'queued')
  assert.equal(notes[1].project, project)
  assert.doesNotMatch(JSON.stringify(notes), /private-stdout/)
  execFileSync(process.execPath, [
    cli,
    '--db',
    f.path,
    'note',
    '--project',
    project,
    '--text',
    '已记录先讨论的范围',
  ])
  const reply = f.store.read().notes.at(-1)
  assert.equal(reply.author, undefined)
  assert.equal(reply.text, '已记录先讨论的范围')
  assert.equal(f.trace().length, 1)
  assert.equal(existsSync(process.env.PMC_DB), false)
})

local('同一个旧版本下的不同消息发生冲突，不能误投或覆盖', async (f) => {
  f.store.append({ projects: [{ name: project }] })
  await assert.rejects(f.send(note, 0), RevisionConflict)
  assert.equal(f.trace().length, 0)
  assert.equal(f.store.read().notes.length, 0)
  await f.send()
  await assert.rejects(f.send({ ...note, text: '不同内容' }))
  assert.equal(f.trace().length, 1)
  assert.equal(f.store.read().notes[0].text, note.text)
})

local('配置无效、同名多会话或会话跨项目复用都拒绝投递', async (f) => {
  const groups = [
    [{ project, session: 'not-a-uuid' }],
    [
      { project, session },
      { project, session: second },
    ],
    [
      { project, session },
      { project: 'Atlas', session },
    ],
    [{ project, session, cwd: '../relative' }],
  ]
  for (const [i, projects] of groups.entries()) {
    f.configure({ projects })
    assert.throws(() => conversationProjects())
    assert.equal((await f.send({ ...note, id: 'invalid' + i })).state, 'unknown')
  }
  assert.equal(f.trace().length, 0)
})

for (const mode of ['warning', 'exit', 'missing']) {
  local('执行器 ' + mode + ' 时保留原消息，投递标为未确认，重复请求不重投', async (f) => {
    if (mode === 'missing') process.env.PMC_CODEX_BIN = join(f.root, 'missing')
    else f.fake(mode)
    assert.equal((await f.send()).state, 'unknown')
    assert.equal((await f.send()).state, 'duplicate')
    assert.equal(f.trace().length, mode === 'missing' ? 0 : 1)
    const notes = f.store.read().notes
    assert.equal(notes.length, 2)
    assert.equal(notes[1].state, 'unknown')
    assert.equal(notes[1].replyTo, notes[0].id)
    assert.doesNotMatch(JSON.stringify(notes), /private-(stdout|stderr)/)
  })
}

const job = { id: 'trial', project, goal: 'task', title: '比较二人同时认领的两种规则', owner: '项目主会话' }
const signal = (id, kind) => ({ id, ref: job.id, at: new Date().toISOString(), kind, note: '原会话记录' })
const delegate = (f, revision = f.store.read().revision, store = f.store) =>
  delegateTask(store, job.id, revision, relative(process.cwd(), f.path))

local('明确的持续改进只跟本项，接手时保留约定的停止条件', async (f) => {
  const exploreUntil = '连续两个有流量的对照窗口改善均不足 5% 时结束'
  f.store.append({ work: [{ ...job, title: '改善部署页加载速度', exploreUntil }] })
  assert.equal(f.trace().length, 0)
  await delegate(f)
  const message = f.trace()[0].args[4]
  assert.ok(message.includes(exploreUntil))
  assert.match(message, /仅在本件目标内/)
  assert.match(message, /不循环轮询/)
  const next = { ...job, id: 'next' }
  const saved = f.store.append({ work: [next] })
  await delegateTask(f.store, next.id, saved.revision, f.path)
  assert.equal(f.trace().length, 2)
  assert.match(f.trace()[1].args[4], /交付约定结果即收尾/)
  assert.ok(!f.trace()[1].args[4].includes(exploreUntil))
})

local('两个窗口同时交接只入队一次，原会话写回 started 和 result 后才改变进度', async (f) => {
  const { revision } = f.store.append({ work: [job] })
  const secondStore = openStore(f.path)
  try {
    const results = await Promise.all([delegate(f, revision), delegate(f, revision, secondStore)])
    assert.deepEqual(results.map((r) => r.state).sort(), ['duplicate', 'queued'])
    assert.equal((await delegate(f)).state, 'duplicate')
    const [request] = f.trace()
    assert.equal(f.trace().length, 1)
    assert.equal(request.events.length, 1)
    assert.equal(request.events[0].kind, 'delivery')
    assert.equal(request.events[0].state, 'claimed')
    assert.equal(request.events[0].for, job.id)
    assert.equal(request.events[0].ref, job.id)
    const message = request.args[4]
    assert.deepEqual(request.args, ['queue', '--thread', session, '--message', message, '--resume'])
    for (const value of [cli, f.path, '--db', job.id, job.title, 'started', 'result', 'event -']) {
      assert.ok(message.includes(value), '未给出接续信息 ' + value)
    }
    assert.equal(message.includes('wrong.sqlite'), false)
    assert.deepEqual(request.leaked, [])
    const state = () => replay(f.store.read()).items.find((i) => i.id === job.id).status
    assert.equal(state(), 'gap')
    assert.deepEqual(
      f.store.read().events.map((e) => e.state),
      ['claimed', 'queued'],
    )
    const report = (kind) =>
      execFileSync(process.execPath, [cli, '--db', f.path, 'event', '-'], {
        input: JSON.stringify(signal(kind, kind)),
        env: { ...process.env, PMC_RUNNERS: '' },
      })
    report('started')
    assert.equal(state(), 'active')
    report('result')
    assert.equal(state(), 'done')
    assert.equal(f.trace().length, 1)
  } finally {
    secondStore.close()
  }
})

local('项目未绑定不写投递记录，陈旧版本和非 task 都不投递', async (f) => {
  const { revision } = f.store.append({ work: [job, { ...job, id: 'analysis', goal: 'analysis' }] })
  f.configure({ projects: [{ project: 'other', session }] })
  assert.equal((await delegate(f)).state, 'local')
  assert.equal(f.store.read().revision, revision)
  f.configure({ projects: [{ project, session }] })
  await assert.rejects(delegateTask(f.store, 'analysis', revision, f.path))
  await assert.rejects(delegate(f, revision - 1), RevisionConflict)
  assert.equal(f.store.read().events.length, 0)
  assert.equal(f.trace().length, 0)
})

local('已要求停止的工作不能交接，缺少停止回执也不会恢复', async (f) => {
  f.store.append({ work: [job], events: [signal('hold', 'stop')] })
  await assert.rejects(delegate(f))
  assert.equal(f.trace().length, 0)
  assert.equal(f.store.read().events.length, 1)
})

local('抢占刚提交，另一台设备就叫停，发送前再次核对', async (f) => {
  const { revision } = f.store.append({ work: [job] })
  const other = openStore(f.path)
  try {
    const wrapper = {
      ...f.store,
      append(data, expected) {
        const result = f.store.append(data, expected)
        if (data.events[0].state === 'claimed') other.append({ events: [signal('hold', 'stop')] })
        return result
      },
    }
    assert.equal((await delegate(f, revision, wrapper)).state, 'unknown')
    assert.equal(f.trace().length, 0)
    assert.equal(replay(f.store.read()).items[0].stopKind, 'requested')
    assert.equal(f.store.read().events.at(-1).state, 'unknown')
  } finally {
    other.close()
  }
})

local('执行器失败时保留未确认记录，不能借更新版本重复交接', async (f) => {
  f.fake('exit')
  f.store.append({ work: [job] })
  assert.equal((await delegate(f)).state, 'unknown')
  assert.deepEqual(
    f.store.read().events.map((e) => e.state),
    ['claimed', 'unknown'],
  )
  assert.equal((await delegate(f)).state, 'duplicate')
  assert.equal(f.trace().length, 1)
  assert.equal(replay(f.store.read()).items[0].status, 'gap')
})

local('版本比较和写入之间另一个事务已经接手，当前请求不能抢占', async (f) => {
  const { revision } = f.store.append({ work: [job] })
  const wrapper = {
    ...f.store,
    append(data, expected) {
      f.store.append({ events: [signal('take', 'started')] })
      return f.store.append(data, expected)
    },
  }
  await assert.rejects(delegate(f, revision, wrapper), RevisionConflict)
  assert.equal(f.trace().length, 0)
  assert.equal(f.store.read().events.length, 1)
  assert.equal(replay(f.store.read()).items[0].status, 'active')
})

const shared = { ...job, id: 'slot', goal: 'shared', title: '共用测试机', parties: [project, 'CLI', 'QA'] }
const dec = (id, kind, minute, fields) => ({
  ref: shared.id,
  id,
  kind,
  at: new Date(Date.UTC(2026, 0, 1, 0, minute)).toISOString(),
  ...fields,
})
const question = dec('q', 'question', 1, {
  note: '保留预约吗',
  until: '2099-01-01T00:00:00Z',
  fallback: '原约定',
})
const answer = dec('a', 'answer', 2, { for: 'q', note: '保留现有预约。' })
const received = (party) =>
  dec('ack_' + party.replaceAll(' ', '_'), 'receipt', 4, { for: 'a', note: '收到', party })
const notify = (f, answerId = 'a', store = f.store) => notifyDecision(store, shared.id, answerId, f.path)
const both = [
  { project, session },
  { project: 'CLI', session: second },
]

local('逐方转达已生效的决定，重复请求无重投，队列回执不替代项目接收', async (f) => {
  f.configure({ projects: [...both, { project: 'QA 项目', session: '00000000-0000-4000-8000-000000000013' }] })
  f.store.append({ work: [shared], events: [question, answer] })
  const [first, repeated] = await Promise.all([notify(f), notify(f)])
  assert.deepEqual(
    first.map((v) => v.state),
    ['queued', 'queued', 'local'],
  )
  assert.deepEqual(
    repeated.map((v) => v.state),
    ['duplicate', 'duplicate', 'local'],
  )
  const requests = f.trace()
  assert.equal(requests.length, 2)
  for (const { project: party, session: target } of both) {
    const request = requests.find((r) => r.args[2] === target)
    assert.ok(request.events.some((e) => e.party === party && e.for === 'a' && e.state === 'claimed'))
    const message = request.args[4]
    assert.deepEqual(request.args, ['queue', '--thread', target, '--message', message, '--resume'])
    for (const word of [
      cli,
      f.path,
      question.note,
      answer.note,
      '不执行后续动作',
      '"kind":"receipt"',
      '"for":"a"',
      party,
    ]) {
      assert.ok(message.includes(word), '需说明 ' + word)
    }
    assert.deepEqual(request.leaked, [])
  }
  const state = () => replay(f.store.read()).items[0]
  assert.equal(state().status, 'gap')
  assert.deepEqual(state().missing, shared.parties)
  assert.equal(f.store.read().events.filter((e) => e.kind === 'delivery').length, 4)
  f.store.append({ events: shared.parties.map(received) })
  assert.equal(state().status, 'done')
  assert.deepEqual(
    (await notify(f)).map((v) => v.state),
    ['received', 'received', 'received'],
  )
  assert.equal(f.trace().length, 2)
})

local('已收到回执的一方无需再发，未绑定方不留投递痕迹，失联不重试', async (f) => {
  f.configure({ projects: both })
  f.fake('exit')
  f.store.append({ work: [shared], events: [question, answer, received(project)] })
  assert.deepEqual(
    (await notify(f)).map((v) => v.state),
    ['received', 'unknown', 'local'],
  )
  assert.deepEqual(
    (await notify(f)).map((v) => v.state),
    ['received', 'duplicate', 'local'],
  )
  assert.deepEqual(
    f.store
      .read()
      .events.filter((e) => e.kind === 'delivery')
      .map((e) => e.party),
    ['CLI', 'CLI'],
  )
  assert.equal(f.trace().length, 1)
})

local('换问题后不再传旧决定，已叫停也不传新决定', async (f) => {
  f.store.append({
    work: [shared],
    events: [
      question,
      answer,
      { ...question, id: 'q2', at: dec('q2', 'question', 3).at },
      dec('a2', 'answer', 4, { for: 'q2', note: '改期' }),
    ],
  })
  assert.deepEqual(await notify(f), [])
  f.store.append({ events: [dec('hold', 'stop', 5, { note: '停止转达' })] })
  assert.deepEqual(await notify(f, 'a2'), [])
  assert.equal(f.trace().length, 0)
  assert.equal(f.store.read().events.filter((e) => e.kind === 'delivery').length, 0)
})

local('写入投递标记后，另一台设备已补回接收记录，当前窗口不再重发', async (f) => {
  f.store.append({ work: [shared], events: [question, answer] })
  const wrapper = {
    ...f.store,
    append(data, expected) {
      const result = f.store.append(data, expected)
      if (data.events[0].state === 'claimed') f.store.append({ events: [received(project)] })
      return result
    },
  }
  assert.deepEqual(
    (await notify(f, 'a', wrapper)).map((v) => v.state),
    ['received', 'local', 'local'],
  )
  assert.equal(f.trace().length, 0)
})
