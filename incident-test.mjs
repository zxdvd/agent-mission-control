// Local fixtures only. Each test has an empty PATH, a private SQLite file and
// a fake queue using the absolute path of this Node runtime.
import { test } from 'node:test'
import { execFile } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync, readFileSync, existsSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { checkIncidents } from './incident.mjs'
import { openStore } from './store.mjs'
import { replay } from './engine.mjs'

const at = (minute) => new Date(Date.UTC(2026, 0, 1, 1, minute)).toISOString()
const project = 'Harbor 性能'
const binding = {
  project,
  session: '00000000-0000-4000-8000-000000000019',
  investigateAfter: '2026-01-01T09:05:00+08:00',
}
const work = [
  { id: 'night', project, goal: 'schedule', owner: 'DSH', title: '例行采样' },
  { id: 'live', project, goal: 'watch', owner: '性能负责人', title: '慢请求现场', rev: '2026.1' },
]
const plan = (id, n) => ({ id, ref: 'night', kind: 'scheduled', at: at(n), due: at(n + 4) })
const run = (id, n, target, result = 'failed') => ({
  id,
  ref: 'night',
  kind: 'run',
  at: at(n),
  for: target,
  result,
})
const sample = (id, n, fields = {}) => ({
  id,
  ref: 'live',
  kind: 'sample',
  rev: '2026.1',
  env: 'production',
  requests: 15,
  complete: true,
  result: 'issue',
  window: id,
  at: at(n),
  ...fields,
})
const stop = { id: 'cancel', ref: 'live', at: at(15), kind: 'stop', note: '暂停该项' }

function local(title, fn) {
  test(title, { skip: process.platform === 'win32' && 'requires a POSIX queue fixture' }, async (t) => {
    const root = mkdtempSync(join(tmpdir(), 'pmc-incident-'))
    const path = join(root, 'night.sqlite')
    const file = join(root, 'settings.json')
    const log = join(root, 'calls.jsonl')
    const mock = join(root, 'queue.mjs')
    const env = { HOME: root, CODEX_HOME: root, PATH: root, PMC_CODEX_BIN: mock, PMC_RUNNERS: file }
    const old = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]))
    const store = openStore(path)
    t.after(() => {
      store.close()
      for (const [key, value] of Object.entries(old)) {
        if (value === undefined) delete process.env[key]
        else process.env[key] = value
      }
      rmSync(root, { recursive: true, force: true })
    })
    Object.assign(process.env, env)
    const configure = (b) => writeFileSync(file, JSON.stringify({ projects: [b] }))
    const fake = (status) =>
      writeFileSync(
        mock,
        `#!${process.execPath}
import {appendFileSync} from 'node:fs'
import {DatabaseSync} from 'node:sqlite'
const db = new DatabaseSync(${JSON.stringify(path)}, {readOnly: true, timeout: 10000})
const rows = db.prepare("SELECT body FROM pmc_records WHERE kind='events'").all().map(r => JSON.parse(r.body))
db.close()
const claims = rows.filter(e => e.state === 'claimed').map(e => e.for)
appendFileSync(${JSON.stringify(log)}, JSON.stringify({args:process.argv.slice(2), claims})+'\\n')
process.exitCode = ${status}
`,
        { mode: 0o700 },
      )
    const calls = () =>
      existsSync(log)
        ? readFileSync(log, 'utf8')
            .trim()
            .split('\n')
            .map((row) => JSON.parse(row))
        : []
    const add = (...events) => store.append({ events })
    const check = (...ids) => checkIncidents(path, ids)
    configure(binding)
    fake(0)
    store.append({ work })
    await fn({ store, path, configure, fake, calls, add, check })
  })
}

local('绑定项目不默认授权，时间含时区且按异常发生时间判断', async (f) => {
  f.add(sample('early', 4, { seenAt: at(12) }))
  assert.deepEqual(await f.check('early'), [])
  f.add(plan('due', 3), run('boundary', 5, 'due'))
  assert.deepEqual(await f.check('boundary'), [])
  f.add(plan('new', 15), run('fresh', 16, 'new'))
  f.configure({ project, session: binding.session })
  assert.deepEqual(await f.check('fresh'), [])
  f.configure({ ...binding, project: '其他项目' })
  assert.deepEqual(await f.check('fresh'), [])
  f.configure({ ...binding, investigateAfter: '2026-01-01T09:00:00' })
  await assert.rejects(f.check('fresh'))
  f.configure(binding)
  assert.deepEqual(await f.check('other', 'new'), [])
  assert.equal(f.calls().length, 0)
  assert.equal(
    f.store.read().events.some((e) => e.kind === 'delivery'),
    false,
  )
  assert.deepEqual(await f.check('fresh'), [{ ref: 'night', count: 1, state: 'queued' }])
})

local('跳过后仍跑和重复计划保留风险，独立失败仍只核查一次', async (f) => {
  f.add(
    plan('skip', 1),
    { id: 'stop1', kind: 'stop', ref: 'night', at: at(2), for: 'skip', note: '跳过这次' },
    { id: 'ack', kind: 'stopped', ref: 'night', at: at(3), for: 'stop1' },
    run('late', 6, 'skip'),
    plan('double', 7),
    run('first', 8, 'double'),
    run('extra', 9, 'double'),
    plan('current', 10),
    run('real', 11, 'current'),
  )
  const ids = ['late', 'first', 'extra', 'real']
  assert.deepEqual(await f.check(...ids), [{ ref: 'night', count: 1, state: 'queued' }])
  assert.deepEqual(await f.check(...ids), [])
  assert.deepEqual(
    f.calls().map((call) => call.claims),
    [['real']],
  )
  const item = replay(f.store.read()).items.find((i) => i.id === 'night')
  assert.equal(item.status, 'risk')
  assert.match(item.detail, /仍有执行.*无法对应.*入队/)
})

local('迟到的现场失败不被较新的历史导入挡住，也不顺便唤起历史', async (f) => {
  f.add(plan('this', 6), plan('import', 12), run('passive', 14, 'import'), {
    ...run('realtime', 8, 'this'),
    seenAt: at(15),
  })
  assert.deepEqual(await f.check('realtime'), [{ ref: 'night', count: 1, state: 'queued' }])
  assert.deepEqual(await f.check('realtime'), [])
  assert.deepEqual(
    f.calls().map((call) => call.claims),
    [['realtime']],
  )
})

local('单一故障只入队一次，写回核查结论不宣称恢复', async (f) => {
  f.add(sample('issue1', 10, { note: 'private-sample-text' }), sample('issue2', 11))
  const reports = await Promise.all([f.check('issue1', 'issue2', 'issue1'), f.check('issue1')])
  assert.deepEqual(reports.flat(), [{ ref: 'live', state: 'queued', count: 1 }])
  const [call] = f.calls()
  assert.deepEqual(call.claims, ['issue1'])
  const message = call.args[4]
  assert.deepEqual(call.args, ['queue', '--thread', binding.session, '--message', message, '--resume'])
  for (const value of [
    '不补跑',
    '不改生产',
    'started',
    'result',
    'issue1',
    'live',
    'pmc.mjs',
    '--db',
    f.path,
  ]) {
    assert.ok(message.includes(value), '缺少核查范围或回传参数 ' + value)
  }
  assert.equal(message.includes('private-sample-text'), false)
  const state = () => replay(f.store.read()).items.find((i) => i.id === 'live')
  assert.equal(state().incident, undefined)
  assert.notEqual(state().status, 'active')
  f.add({
    id: 'accepted',
    ref: 'live',
    kind: 'started',
    for: 'issue1',
    at: new Date().toISOString(),
    note: '核对原记录',
  })
  assert.equal(state().status, 'active')
  f.add({
    id: 'observed',
    ref: 'live',
    kind: 'result',
    for: 'issue1',
    at: new Date().toISOString(),
    note: '已查直接原因，还要看下一轮',
  })
  f.add(sample('later', 12), sample('lateEarlier', 9, { seenAt: at(13) }))
  assert.deepEqual(await f.check('issue1', 'issue2', 'later', 'lateEarlier'), [])
  assert.equal(f.calls().length, 1)
  assert.notEqual(state().status, 'done')
})

local('正常、零请求、采集不全、版本不符及无回执均不唤醒会话', async (f) => {
  const records = [
    plan('late', 10),
    plan('ok', 14),
    run('okRun', 15, 'ok', 'ok'),
    run('orphan', 19, 'unknown'),
    sample('empty', 11, { requests: 0 }),
    sample('partial', 12, { complete: false }),
    sample('other', 13, { rev: 'stale' }),
    sample('stage', 14, { env: 'staging' }),
    sample('healthy', 15, { result: 'ok' }),
  ]
  f.add(...records)
  assert.deepEqual(await f.check(...records.map((e) => e.id)), [])
  assert.equal(f.calls().length, 0)
})

local('同一计划多份结果先核对，叫停的独立观察不恢复', async (f) => {
  f.add(plan('p', 8), run('r1', 9, 'p'), run('r2', 10, 'p'), sample('issue', 10), stop)
  assert.deepEqual(await f.check('issue', 'r1', 'r2'), [])
  assert.equal(f.calls().length, 0)
})

local('两次独立失败各核查一次，投递失联后不重复', async (f) => {
  f.fake(17)
  f.add(plan('p', 8), run('r1', 9, 'p'), plan('q', 18), run('r2', 19, 'q'))
  const results = await f.check('r1', 'r2')
  assert.equal(results.length, 2)
  assert.ok(results.every((r) => r.state === 'unknown' && r.ref === 'night'))
  assert.deepEqual(await f.check('r1', 'r2'), [])
  assert.equal(f.calls().length, 2)
})

local('投递占位刚落库时收到停止信号，发送前复核会拦截', async (f) => {
  f.add(sample('issue', 10))
  const db = new DatabaseSync(f.path)
  try {
    db.exec(`CREATE TRIGGER stop_before_send AFTER INSERT ON pmc_records
      WHEN NEW.kind='events' AND json_extract(NEW.body, '$.state')='claimed'
      BEGIN INSERT INTO pmc_records(kind,id,body) VALUES('events','cancel','${JSON.stringify(stop)}'); END`)
  } finally {
    db.close()
  }
  await f.check('issue')
  assert.equal(f.calls().length, 0)
  assert.ok(f.store.receipt('cancel'))
})

function liveCli(f) {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  return async (record, ...options) => {
    // The spawned CLI takes its normal path, but HOME, PATH, runner and DB
    // remain confined to this test's directory. No real agent is available.
    const env = { ...process.env, NODE_ENV: 'production' }
    delete env.NODE_TEST_CONTEXT
    const { stdout } = await promisify(execFile)(
      process.execPath,
      [cli, '--db', f.path, '--json', 'event', JSON.stringify(record), ...options],
      { env },
    )
    return JSON.parse(stdout)
  }
}

local('失败比计划先到。只在两次都连着同一原会话时派发，停派或历史回放均不补发', async (f) => {
  const send = liveCli(f)
  for (const type of ['passive', 'changed', 'disabled', 'normal', 'stopped']) {
    f.configure(type === 'disabled' ? { ...binding, investigateAfter: undefined } : binding)
    const failure = run('failed-' + type, 12, type)
    const booking = { ...plan(type, 10), seenAt: at(15) }
    await send(failure, ...(type === 'passive' ? ['--passive'] : []))
    if (type === 'changed') f.configure({ ...binding, session: '00000000-0000-4000-8000-000000000029' })
    else f.configure(binding)
    if (type === 'stopped') await send({ ...stop, ref: 'night' })
    const next = await send(booking)
    assert.equal(next.dispatch.length, type === 'normal' ? 1 : 0, type)
    await send(booking)
    await send(failure)
  }
  assert.deepEqual(
    f.calls().map((call) => call.claims),
    [['failed-normal']],
  )
})

local('未预登记的原端回执即使走实时入口也不派工，真计划迟到仍只记录，下一次实时失败照常核查', async (f) => {
  const send = liveCli(f)
  const history = {
    ...run('external-id', 10, 'slot'),
    observed: { scheduledAt: at(8), startedAt: at(9) },
    seenAt: at(12),
  }
  assert.deepEqual((await send(history)).dispatch, [])
  assert.equal((await send({ ...history, seenAt: at(13) })).duplicates, 1)
  assert.deepEqual(await f.check(history.id), [])
  assert.equal(f.store.read().events.length, 1)
  assert.deepEqual((await send({ ...plan('slot', 7), startAt: at(8), seenAt: at(14) })).dispatch, [])
  assert.equal(f.calls().length, 0)
  await send(plan('next', 15))
  await send(run('fresh-failure', 16, 'next'))
  assert.deepEqual(
    f.calls().map((call) => call.claims),
    [['fresh-failure']],
  )
})

local('真实 CLI 被动导入不投递，旧记录再次送达也不唤醒，新失败只投递一次', async (f) => {
  const send = liveCli(f)
  const oldFailure = run('old', 10, 'p')
  const fresh = run('new', 20, 'q')
  f.add(plan('p', 8), plan('q', 18))
  const saved = await send(oldFailure, '--passive')
  assert.equal(saved.added, 1)
  assert.equal((await send(oldFailure)).duplicates, 1)
  assert.equal(f.calls().length, 0)
  const first = await send(fresh)
  assert.deepEqual(first.dispatch, [{ ref: 'night', state: 'queued', count: 1 }])
  assert.equal((await send(fresh)).duplicates, 1)
  assert.equal(f.calls().length, 1)
  assert.deepEqual(f.calls()[0].claims, ['new'])
})

const ticket = { system: 'oncall.example.invalid', id: 'INC-42' }
local('迟到的重试成功不抹掉真实投递，也不重复通知同工单的后续告警', async (f) => {
  f.add(plan('p', 6), { ...run('failure', 7, 'p'), ticket })
  await f.check('failure')
  const success = { ...run('retry', 8, 'p', 'ok'), retryOf: 'failure', seenAt: new Date().toISOString() }
  f.add(success, sample('secondary', 9, { ticket }))
  assert.deepEqual(await f.check('secondary'), [])
  assert.deepEqual(await f.check('secondary'), [])
  assert.equal(f.calls().length, 1)
  const view = replay(f.store.read())
  assert.equal(view.items.find((i) => i.id === 'night').status, 'done')
  const watch = view.items.find((i) => i.id === 'live')
  assert.equal(watch.status, 'gap')
  assert.match(watch.detail, /共用工单核查/)
  assert.match(watch.next, /核对原会话/)
  assert.equal(f.store.read().events.filter((e) => e.kind === 'joined').length, 1)
})

local('同工单一次核查，原定时成功不能替监控验收', async (f) => {
  f.add(plan('once', 6), { ...run('failure', 7, 'once'), ticket }, sample('alert', 9, { ticket }))
  const notices = await f.check('failure', 'alert')
  assert.equal(notices.length, 1)
  assert.equal(f.calls().length, 1)
  const view = (id) => replay(f.store.read()).items.find((i) => i.id === id)
  assert.equal(view('live').status, 'gap')
  assert.match(view('live').detail, /共用工单核查/)
  assert.deepEqual(view('live').related, ['night'])
  assert.deepEqual(view('night').related, ['live'])
  assert.equal(f.store.read().events.filter((e) => e.kind === 'joined').length, 1)
  f.add({
    id: 'analysis',
    kind: 'result',
    at: new Date().toISOString(),
    ref: 'night',
    for: 'failure',
    note: '根因在上游限流',
  })
  assert.match(view('live').detail, /上游限流/)
  assert.notEqual(view('live').status, 'done')
  f.add({ ...run('retry', 10, 'once', 'ok'), at: new Date(Date.now() + 1).toISOString(), retryOf: 'failure' })
  const later = replay(f.store.read(), new Date(Date.now() + 100).toISOString())
  assert.equal(later.items.find((i) => i.id === 'night').status, 'done')
  assert.notEqual(later.items.find((i) => i.id === 'live').status, 'done')
  await f.check('failure', 'alert')
  assert.equal(f.calls().length, 1)
})

local('同一工单在两个转入时刻仍能合查，重投不多写一次', async (f) => {
  f.add(sample('spike', 6, { ticket }))
  await f.check('spike')
  f.add(plan('scheduled', 7), { ...run('tooSlow', 9, 'scheduled'), ticket })
  assert.equal((await f.check('tooSlow')).length, 0)
  assert.equal((await f.check('tooSlow')).length, 0)
  assert.equal(f.calls().length, 1)
  assert.equal(f.store.read().events.filter((e) => e.kind === 'joined').length, 1)
})

local('相似描述或相同编号不能跨来源、跨处理会话合查', async (f) => {
  f.add(
    plan('a1', 7),
    { ...run('e1', 8, 'a1'), ticket },
    sample('e2', 9, { ticket: { ...ticket, system: 'other.example.invalid' } }),
  )
  await f.check('e1', 'e2')
  assert.equal(f.calls().length, 2)
  f.configure({ ...binding, session: '00000000-0000-4000-8000-000000000020' })
  f.add(plan('a3', 10), { ...run('e3', 11, 'a3'), ticket })
  await f.check('e3')
  assert.equal(f.calls().length, 3)
  assert.equal(f.store.read().events.filter((e) => e.kind === 'joined').length, 0)
})
