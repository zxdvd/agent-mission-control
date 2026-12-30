// Run with node cli-test.mjs. Each test has an isolated home and temporary DB.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
const at = (minute) => '2025-12-08T09:' + String(minute).padStart(2, '0') + ':00+08:00'
const work = (id, goal, project = 'Atlas') => [
  'work',
  'add',
  id,
  '--goal',
  goal,
  '--owner',
  '原会话',
  '--project',
  project,
  '--title',
  '跟进 ' + id,
]

function sandbox(t) {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const db = join(dir, '试用', 'pmc.sqlite')
  const env = { ...process.env, HOME: dir, USERPROFILE: dir, PMC_DB: db }
  delete env.PMC_HOST
  delete env.PMC_WEB_TOKEN
  const run = (args, input = '', success = true) => {
    const child = spawnSync(process.execPath, [cli, ...args], {
      cwd: dir,
      env,
      input,
      encoding: 'utf8',
      timeout: 15000,
    })
    assert.ifError(child.error)
    assert.equal(child.status, success ? 0 : 1, args.join(' ') + '\n' + child.stderr + child.stdout)
    if (!success) assert.equal(child.stdout, '')
    return success ? child.stdout : child.stderr
  }
  const json = (args, stdin) => JSON.parse(run(['--json', ...args], stdin))
  const publish = (record) => json(['event', '-'], JSON.stringify(record))
  return { dir, db, run, json, publish, env }
}

test('工作台开放内网必须有固定令牌，错误配置在打开数据库前就报错', (t) => {
  const { env, db, run } = sandbox(t)
  const failed = (...args) => run(['serve', ...args], '', false)
  assert.match(failed('--host', '::'), /PMC_WEB_TOKEN/)
  env.PMC_HOST = '::'
  assert.match(failed(), /PMC_WEB_TOKEN/)
  env.PMC_WEB_TOKEN = '  '
  assert.match(failed(), /PMC_WEB_TOKEN/)
  env.PMC_WEB_TOKEN = 'test-only'
  assert.match(failed('--host', 'pmc.example.invalid'), /监听 IP/)
  assert.ok(!existsSync(db))
})

test('原始依据和单次验证链接可回读，不接受脚本或明文账号', (t) => {
  const { json, run, publish } = sandbox(t)
  const basis = 'https://git.example.invalid/group/project/-/merge_requests/52'
  const evidenceUrl = 'https://ci.example.invalid/build/52'
  const accountLink = new URL(evidenceUrl)
  accountLink.username = 'example'
  json([...work('report', 'task'), '--link', basis])
  publish({ ref: 'report', id: 'r', kind: 'result', at: at(4), note: '已核对', evidenceUrl })
  const detail = json(['show', 'report'])
  assert.equal(detail.item.evidenceUrl, basis)
  assert.equal(detail.events[0].evidenceUrl, evidenceUrl)
  assert.ok(run(['show', 'report']).includes(evidenceUrl))
  assert.match(run([...work('invalid', 'task'), '--link', 'javascript:alert(1)'], '', false), /evidenceUrl/)
  assert.match(
    run(
      ['event', '-'],
      JSON.stringify({
        ref: 'report',
        id: 'bad',
        kind: 'result',
        at: at(5),
        note: '错误链接',
        evidenceUrl: accountLink.href,
      }),
      false,
    ),
    /evidenceUrl/,
  )
  assert.equal(json(['export']).events.length, 1)
})

test('持续改进必须有单项停止条件，不能给评审隐式扩权', (t) => {
  const { json, run } = sandbox(t)
  const stop = '连续两轮收益均不足 5% 时结束'
  json([...work('optimize', 'task'), '--explore-until', stop])
  assert.equal(json(['show', 'optimize']).item.exploreUntil, stop)
  assert.match(run(['status']), /停止条件/)
  json(work('single', 'task'))
  assert.equal(json(['show', 'single']).item.exploreUntil, undefined)
  assert.match(run([...work('review', 'analysis'), '--explore-until', stop], '', false), /一般委托/)
  assert.match(run([...work('empty', 'task'), '--explore-until', '   '], '', false), /停止条件/)
  assert.equal(json(['export']).work.length, 2)
})

test('help 无副作用，显式库优先，项目与笔记可跨进程接续', (t) => {
  const { dir, db, run, json } = sandbox(t)
  assert.match(run(['help']), /PMC_DB/)
  assert.equal(existsSync(db), false)
  assert.equal(json(['project', 'add', 'Orbit Chat']).added, 1)
  assert.equal(json(['project', 'add', 'Orbit Chat']).duplicates, 1)
  assert.equal(json(['note', '--project', 'Orbit Chat', '--text', '先讨论，不开测']).added, 1)
  assert.equal(json(['projects']).projects[0].name, 'Orbit Chat')
  assert.equal(json(['status', '--project', 'Orbit Chat']).stats.projects, 1)
  assert.equal(json(['export']).notes[0].text, '先讨论，不开测')
  const another = join(dir, 'other.sqlite')
  assert.equal(json(['projects', '--db', another]).projects.length, 0)
  assert.equal(json(['projects']).projects.length, 1)
  assert.equal(existsSync(join(dir, '.pmc')), false)
})

test('一次接手只算一次，迟到的评论不提前显示，项目统计各自独立', (t) => {
  const { json, publish, run } = sandbox(t)
  json(work('mr17', 'analysis'))
  json(work('design', 'task', 'Orbit Chat'))
  const comment = { id: 'cr1', ref: 'mr17', kind: 'comment', at: at(1), seenAt: at(4), note: '核对增量' }
  const result = json(['event', JSON.stringify(comment)])
  const duplicate = publish(comment)
  assert.equal(duplicate.duplicates, 1)
  assert.equal(duplicate.revision, result.revision)
  publish({ id: 'start', ref: 'mr17', kind: 'started', for: 'cr1', at: at(5), note: '原会话已接手' })
  publish({ id: 'job', ref: 'design', kind: 'started', at: at(6), note: '开始设计' })
  const snapshot = (minute) => json(['status', '--project', 'Atlas', '--at', at(minute)])
  assert.equal(snapshot(3).stats.visible, 0)
  assert.equal(snapshot(4).stats.go, 1)
  const current = snapshot(7)
  assert.equal(current.stats.active, 1)
  assert.equal(current.stats.work, 1)
  assert.equal(current.stats.visible, 2)
  assert.deepEqual(
    current.items.map((i) => i.id),
    ['mr17'],
  )
  assert.equal(json(['show', 'design']).item.status, 'active')
  assert.deepEqual(
    json(['show', 'mr17', '--at', at(4)]).events.map((e) => e.id),
    ['cr1'],
  )
  assert.match(run(['show', 'mr17']), /核对增量/)
  assert.equal(json(['status']).stats.projects, 2)
})

test('长期清单可按项目和时间查，历史轮次不挤占日常摘要，show 仍能展开', (t) => {
  const { json, publish, run } = sandbox(t)
  json(work('night', 'schedule'))
  json(work('other', 'schedule', 'Portal'))
  publish({ id: 'plan', ref: 'night', kind: 'scheduled', at: at(1), due: at(20) })
  publish({ id: 'control', ref: 'night', kind: 'routine', at: at(4), action: 'pause' })
  assert.equal(json(['routines', '--at', at(3)]).current, 2)
  assert.equal(json(['routines', '--at', at(3)]).paused, 0)
  const list = json(['routines', '--project', 'Atlas', '--at', at(5)])
  assert.equal(list.paused, 1)
  assert.equal(list.entries.length, 1)
  assert.equal(list.entries[0].item.routine.pause.id, 'control')
  assert.equal(list.entries[0].item.nextPlan.id, 'plan')
  assert.ok(!Object.hasOwn(list.entries[0].item, 'trail'))
  assert.equal(json(['show', 'night']).events.length, 2)
  assert.match(run(['routines', '--project', 'Atlas']), /PMC 已暂停/)
})

test('单条分析、调度和共用决定可登记，未知事件回滚整组，错误不改库', (t) => {
  const { run, json, publish } = sandbox(t)
  json([...work('release', 'test'), '--env', 'staging'])
  json([...work('sample', 'watch'), '--rev', 'r1', '--windows', '2'])
  json([...work('slot', 'shared'), '--party', 'CLI', '--party', 'Harbor'])
  json(work('night', 'schedule'))
  publish({ id: 'plan', ref: 'night', kind: 'scheduled', at: at(2), due: at(20) })
  assert.equal(json(['show', 'night', '--at', at(15)]).item.status, 'wait')
  assert.equal(json(['show', 'night', '--at', at(21)]).item.status, 'gap')
  const old = json(['export'])
  const mixed = {
    projects: [{ name: '不应保留' }],
    events: [{ id: 'bad', ref: 'missing', kind: 'offline', at: at(1) }],
  }
  run(['ingest', '-'], JSON.stringify(mixed), false)
  for (const args of [
    ['event', '{'],
    ['show', 'no-such-id'],
    ['status', '--at', '2025-12-08T09:00'],
    ['status', '--project', '不存在'],
    ['note', '--text', '缺少项目'],
    ['work', 'add', 'x'],
    [...work('bad', 'watch'), '--rev', 'x', '--windows', '0'],
    ['serve', '--port', '65536'],
    ['status', '--db', 'a', '--db', 'b'],
  ])
    assert.ok(run(args, '', false).trim().length)
  const current = json(['export'])
  assert.equal(current.revision, old.revision)
  assert.deepEqual(current.projects, old.projects)
  assert.deepEqual(current.events, old.events)
})

test('文件与 stdin 导入一致，批次能看到子项证据，导出恢复不重派', (t) => {
  const { dir, json, run } = sandbox(t)
  const common = { project: 'Atlas', owner: '原负责人' }
  const events = ['revision', 'ci', 'stage', 'test'].map((kind, n) => ({
    id: 'e' + n,
    ref: 'w1',
    kind,
    rev: 'a',
    at: at(n),
    ...(n > 0 ? { result: 'ok' } : {}),
    ...(n > 1 ? { env: 'staging' } : {}),
  }))
  const fixture = {
    schema: 1,
    work: [{ ...common, id: 'w1', goal: 'production', title: '周报', env: 'staging' }],
    batches: [{ ...common, id: 'batch', title: '候选', closeAt: at(40), items: ['w1'] }],
    events: [
      ...events,
      { id: 'permit', ref: 'batch', kind: 'approve', at: at(10), until: at(35), builds: { w1: 'a' } },
    ],
    notes: [{ id: 'n1', project: 'Atlas', text: '只发该构建', at: at(10) }],
  }
  const file = join(dir, '例子.json')
  writeFileSync(file, JSON.stringify(fixture))
  assert.equal(json(['ingest', file]).added, 8)
  const scope = ['--at', at(12)]
  assert.equal(json(['status', '--at', at(5)]).stats.ask, 1)
  assert.equal(json(['show', 'batch', ...scope]).events.length, 5)
  assert.equal(json(['show', 'w1', ...scope]).events.at(-1).id, 'permit')
  const exported = run(['export'])
  const target = ['--db', join(dir, 'restore', 'other.sqlite')]
  json([...target, 'ingest', '-'], exported)
  assert.equal(json([...target, 'ingest', '-'], exported).added, 0)
  const restored = json([...target, 'export'])
  const saved = JSON.parse(exported)
  for (const key of ['projects', 'work', 'batches', 'notes', 'events'])
    assert.deepEqual(restored[key], saved[key])
  assert.deepEqual(json([...target, 'status', ...scope]).items, json(['status', ...scope]).items)
})

test('CLI 在已实测的原事项递交本版评审，导出导入不丢逐条依据，旧截止点看不到未来更正', (t) => {
  const { json, run, publish, dir } = sandbox(t)
  const ref = 'cursor',
    origin = 'gerrit_' + 'f'.repeat(64)
  json([...work(ref, 'test'), '--env', 'stage'])
  const event = (n, kind, extra) => ({ id: 'proof' + n, ref, origin, kind, at: at(n), ...extra })
  for (const [i, kind] of ['revision', 'ci', 'stage', 'test'].entries())
    publish(
      event(i, kind, { rev: 'r5', ...(i > 0 ? { result: 'ok' } : {}), ...(i > 1 ? { env: 'stage' } : {}) }),
    )
  const evidenceUrl = 'https://review.example.invalid/c/3/5'
  const readback = { signal: 'snapshot', patch: 'PS5', open: [], evidenceUrl }
  const offer = {
    why: '避免多发请求',
    change: '检查游标',
    tests: '已做兼容性验证',
    risk: '旧版',
    suggestion: '请看协议约定',
  }
  const handled = [
    { id: 'D', outcome: 'declined', note: '旧版要求该字段', evidenceUrl: evidenceUrl + '#compat' },
  ]
  publish(event(5, 'review', { ...readback, offer, handled }))
  const summary = run(['status'])
  for (const text of [
    '待你评审',
    'PS5',
    offer.suggestion,
    handled[0].note,
    handled[0].evidenceUrl,
    '已在 stage 实测',
  ])
    assert.ok(summary.includes(text), text)
  assert.equal(json(['status']).stats.ask, 0)
  assert.equal(json(['status']).stats.authorReviews, 1)
  const project = json(['show', ref]).item.project
  assert.equal(json(['status', '--project', project]).stats.authorReviews, 1)
  publish(event(6, 'review', { ...readback, reviewed: { patch: 'PS5', evidenceUrl: evidenceUrl + '#vote' } }))
  assert.doesNotMatch(run(['status']), /待你评审/)
  assert.equal(json(['status']).stats.authorReviews, 0)
  assert.match(run(['status', '--at', at(5)]), /待你评审/)
  const saved = run(['export'])
  const recovered = ['--db', join(dir, 'new.sqlite')]
  json([...recovered, 'ingest', '-', '--passive'], saved)
  const copy = json([...recovered, 'show', ref]).item
  assert.equal(copy.status, 'done')
  assert.deepEqual(copy.review.handled, handled)
  assert.deepEqual(copy, json(['show', ref]).item)
})
