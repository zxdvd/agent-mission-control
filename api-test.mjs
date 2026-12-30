// In-process HTTP requests and an isolated CLI. No listener, network, or runners.
import { after, test } from 'node:test'
import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const previous = Object.entries(process.env).filter(([key]) => key.startsWith('PMC_'))
for (const [key] of previous) delete process.env[key]
const token = randomUUID()
process.env.PMC_HOOK_TOKEN = token
process.env.PMC_REVIEW_HOST = 'gitlab.invalid'
after(() => {
  delete process.env.PMC_HOOK_TOKEN
  delete process.env.PMC_REVIEW_HOST
  for (const [key, value] of previous) process.env[key] = value
})
const { createApp } = await import('./server.mjs')
const host = '127.0.0.1:4317'
const origin = 'http://' + host
const cliFile = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
const at = '2025-09-18T13:12:00Z'
const project = 'Atlas'
const register = [
  'work',
  'add',
  'report',
  '--project',
  project,
  '--goal',
  'analysis',
  '--title',
  '周报增量',
  '--owner',
  '原评审会话',
]
const notes = (id) => ({ notes: [{ id, at, project, text: '单独留存的笔记 ' + id }] })

function sandbox(t) {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-http-check-'))
  const path = join(dir, 'desk.sqlite')
  const apps = []
  t.after(() => {
    for (const instance of apps) instance.close()
    rmSync(dir, { recursive: true, force: true })
  })
  function cli(args, input = '', db = path) {
    const result = spawnSync(process.execPath, [cliFile, '--db', db, '--json', ...args], {
      cwd: dir,
      encoding: 'utf8',
      input,
      timeout: 15000,
      env: { NODE_ENV: 'test', HOME: dir, USERPROFILE: dir, PATH: dir },
    })
    assert.ifError(result.error)
    assert.equal(result.status, 0, result.stderr)
    return JSON.parse(result.stdout)
  }
  function desktop(address = host) {
    const base = 'http://' + address
    const instance = createApp(path)
    apps.push(instance)
    const request = (route, payload, headers = {}) =>
      instance.app.request(base + route, {
        headers: { Host: address, ...headers },
        ...(payload === undefined ? {} : { method: 'POST', body: JSON.stringify(payload) }),
      })
    async function get(route) {
      const response = await request(route)
      assert.equal(response.status, 200)
      assert.match(response.headers.get('cache-control'), /no-store/)
      if (route === '/api/export') assert.match(response.headers.get('content-disposition'), /^attachment/)
      return response.json()
    }
    const post = (route, payload, headers) =>
      request(route, payload, { 'Content-Type': 'application/json', ...headers })
    const write = (revision, changes) =>
      post('/api/write', { revision, changes }, { Origin: base, 'X-PMC': 'desk' })
    const hook = (body, ref = 'report', secret = token) =>
      post('/hooks/gitlab/' + ref, body, { 'X-Gitlab-Token': secret })
    return { request, write, hook, state: () => get('/api/state'), dump: () => get('/api/export') }
  }
  return { cli, desktop, dir }
}

// Read clocks differ between requests. All stored fields should round-trip.
function content({ asOf, revision, ...rows }) {
  assert.ok(Number.isFinite(Date.parse(asOf)))
  assert.ok(Number.isInteger(revision))
  return rows
}

test('CLI 创建项目和事项后，已打开的桌面立即可读，导出可在空库还原', async (t) => {
  const { cli, desktop, dir } = sandbox(t)
  const desk = desktop()
  assert.equal((await desk.state()).revision, 0)
  cli(['project', 'add', '暂时无事项'])
  const empty = await desk.state()
  assert.equal(empty.projects.length, 1)
  assert.equal(empty.stats.projects, cli(['status']).stats.projects)
  cli(register)
  cli(['note', '--project', project, '--text', '只做评审分析'])
  const current = await desk.state()
  assert.deepEqual(current.linked, [])
  assert.equal(current.notes[0].text, '只做评审分析')
  assert.deepEqual(current.stats, cli(['status']).stats)
  assert.deepEqual(current.items, cli(['status']).items)
  const exported = await desk.dump()
  assert.equal(exported.revision, current.revision)
  assert.deepEqual(content(exported), content(cli(['export'])))
  const copy = join(dir, 'restored.sqlite')
  cli(['ingest', '-'], JSON.stringify(exported), copy)
  assert.deepEqual(content(cli(['export'], '', copy)), content(exported))
})

test('两个桌面持有同一版本，只接纳一次修改，旧版本整组拒绝，刷新后保留双方笔记', async (t) => {
  const { cli, desktop } = sandbox(t)
  cli(register)
  const a = desktop(),
    b = desktop()
  const first = await a.state(),
    second = await b.state()
  assert.equal(first.revision, second.revision)
  const changes = [notes('desk-a'), notes('desk-b')]
  const attempts = await Promise.all([
    a.write(first.revision, changes[0]),
    b.write(second.revision, changes[1]),
  ])
  assert.deepEqual(attempts.map((r) => r.status).sort(), [200, 409])
  const winner = attempts.findIndex((r) => r.status === 200)
  const loser = 1 - winner
  assert.match((await attempts[loser].json()).error, /版本|变化|刷新/)
  const fresh = await b.state()
  assert.equal(fresh.revision, first.revision + 1)
  assert.deepEqual(fresh.notes, changes[winner].notes)
  assert.equal((await b.write(fresh.revision, changes[loser])).status, 200)
  const current = await a.state()
  assert.equal(current.revision, first.revision + 2)
  assert.deepEqual(current.notes.map((n) => n.id).sort(), ['desk-a', 'desk-b'])
  assert.deepEqual(cli(['export']).notes, current.notes)
  const retry = await b.write(current.revision, changes[loser])
  assert.deepEqual(await retry.json(), { added: 0, duplicates: 1, revision: current.revision })
  const bad = { ...notes('rollback'), events: [{ id: 'bad', ref: 'missing', kind: 'offline', at }] }
  assert.equal((await b.write(current.revision, bad)).status, 400)
  assert.equal((await a.state()).revision, current.revision)
  assert.deepEqual(cli(['export']).notes, current.notes)
})

function comment(id) {
  return {
    object_kind: 'note',
    event_type: 'note',
    project: { id: 81, web_url: 'https://gitlab.invalid/never-fetch' },
    merge_request: { id: 88, iid: 17, target_project_id: 81 },
    object_attributes: {
      id,
      noteable_type: 'MergeRequest',
      noteable_id: 88,
      action: 'create',
      note: 'private-message-body',
      created_at: '2025-09-18 13:10:00 UTC',
    },
  }
}

test('GitLab 评论只入原事项，重投不重派，跨 CLI 和桌面可见接手与处理结果', async (t) => {
  const { desktop, cli } = sandbox(t)
  const a = desktop(),
    b = desktop()
  const initial = cli(register)
  const event = comment(703)
  assert.equal((await a.hook(event, 'report', 'invalid-test-token')).status, 403)
  assert.equal((await a.hook(event, 'no-such-item')).status, 400)
  const auto = comment(704)
  auto.object_attributes.system = true
  assert.deepEqual(await (await a.hook(auto)).json(), { ignored: true })
  assert.equal((await a.state()).revision, initial.revision)
  const response = await a.hook(event)
  assert.equal(response.status, 200)
  const added = await response.json()
  assert.deepEqual(added, { added: 1, duplicates: 0, revision: initial.revision + 1 })
  const snapshot = await b.state()
  assert.equal(snapshot.items.length, 1)
  assert.equal(snapshot.items[0].status, 'go')
  assert.deepEqual(snapshot.linked, [])
  const row = (await b.dump()).events[0]
  assert.equal(row.ref, 'report')
  assert.equal(row.kind, 'comment')
  assert.match(row.id, /^gitlab_[a-f0-9]{64}$/)
  assert.match(row.origin, /^gitlab_[a-f0-9]{64}$/)
  assert.match(row.note, /!17/)
  assert.deepEqual(cli(['export']).events, [row])
  assert.deepEqual(cli(['show', 'report', '--at', at]).events, [], '收到通知前的回看不能提前看到评论')
  const started = {
    id: 'claimed',
    ref: 'report',
    kind: 'started',
    for: row.id,
    at: new Date().toISOString(),
    note: '接手分析',
  }
  const receipt = cli(['event', '-'], JSON.stringify(started))
  assert.equal((await a.state()).items[0].status, 'active')
  const duplicate = { added: 0, duplicates: 1, revision: receipt.revision }
  assert.deepEqual(await (await b.hook(event)).json(), duplicate)
  assert.equal((await a.state()).items[0].status, 'active')
  assert.equal((await a.write(snapshot.revision, notes('stale-after-cli'))).status, 409)
  const resolved = { id: 'finished', ref: row.ref, kind: 'resolved', for: row.id, at: new Date().toISOString() }
  assert.equal((await b.write(receipt.revision, { events: [resolved] })).status, 200)
  assert.equal(cli(['show', 'report']).item.status, 'done')
  assert.equal((await (await a.hook(event)).json()).duplicates, 1)
  assert.equal((await b.state()).items[0].status, 'done')
  assert.equal((await (await b.hook(comment(705))).json()).added, 1)
  const final = await a.dump()
  assert.deepEqual(final.notes, [])
  assert.deepEqual(
    final.events.map((e) => e.kind),
    ['comment', 'started', 'resolved', 'comment'],
  )
  assert.equal(final.events.at(-1).origin, row.origin)
  assert.notEqual(final.events.at(-1).id, row.id)
  assert.equal(cli(['show', 'report']).item.status, 'go')
  assert.doesNotMatch(JSON.stringify(final), /private-message-body|never-fetch/)
  assert.ok(!JSON.stringify(final).includes(token))
})

test('桌面写入需要本地来源和版本，拒绝的请求不更改数据', async (t) => {
  const { desktop } = sandbox(t)
  const desk = desktop()
  const payload = { revision: 0, changes: notes('not-saved') }
  const headers = { 'X-PMC': 'desk' }
  assert.equal((await desk.request('/api/write', payload)).status, 403)
  assert.equal(
    (await desk.request('/api/write', payload, { ...headers, Origin: 'https://example.invalid' })).status,
    403,
  )
  assert.equal((await desk.request('/api/state', undefined, { Host: 'example.invalid' })).status, 403)
  assert.equal((await desk.write(undefined, notes('unversioned'))).status, 400)
  const result = await desk.dump()
  assert.equal(result.revision, 0)
  assert.deepEqual(result.projects, [])
  assert.deepEqual(result.notes, [])
})

function tokenDesk(t) {
  const { desktop, cli } = sandbox(t)
  const address = 'desk.example.invalid:4317'
  const headers = { Origin: 'http://' + address, 'X-PMC': 'desk', 'Content-Type': 'application/json' }
  const web = randomUUID()
  process.env.PMC_WEB_TOKEN = web
  t.after(() => {
    delete process.env.PMC_WEB_TOKEN
  })
  return { web, headers, cli, open: () => desktop(address) }
}

test('内网工作台登录后能读写和导出，原口令重启仍有效，退出清除凭据，换口令后旧登录失效', async (t) => {
  const { web, headers, open } = tokenDesk(t)
  const desk = open()
  for (const route of ['/api/state', '/api/links', '/api/export'])
    assert.equal((await desk.request(route)).status, 401, route)
  for (const route of ['client?runner=dsh', 'sessions', 'turn', 'links', 'note', 'delegate', 'write', 'logout'])
    assert.equal((await desk.request('/api/' + route, {}, headers)).status, 401, route)
  assert.equal((await desk.request('/api/login', { token: web }, { Origin: headers.Origin })).status, 403)
  const login = (token) => desk.request('/api/login', { token }, headers)
  const wrong = await login(token)
  assert.equal(wrong.status, 401)
  assert.ok(!(await wrong.text()).includes(token))
  const ok = await login(web)
  assert.equal(ok.status, 200)
  const cookie = ok.headers.get('set-cookie')
  assert.match(cookie, /HttpOnly/i)
  assert.match(cookie, /SameSite=Strict/i)
  assert.match(cookie, /Max-Age=[1-9]|Expires=/i)
  assert.ok(!cookie.includes(web) && !(await ok.text()).includes(web))

  const auth = { ...headers, Cookie: cookie.split(';')[0] }
  const changes = notes('from-office')
  const save = (h) => desk.request('/api/write', { revision: 0, changes }, h)
  assert.equal((await save({ ...auth, Origin: 'http://other.example.invalid' })).status, 403)
  assert.equal((await save(auth)).status, 200)
  const restarted = open()
  for (const route of ['/api/state', '/api/export']) {
    const result = await restarted.request(route, undefined, auth)
    assert.equal(result.status, 200)
    const data = await result.json()
    assert.deepEqual(data.notes, changes.notes)
    assert.ok(!JSON.stringify(data).includes(web))
  }
  const logout = await restarted.request('/api/logout', {}, auth)
  assert.ok(logout.ok)
  assert.match(logout.headers.get('set-cookie'), /Max-Age=0|Expires=.*1970/i)
  process.env.PMC_WEB_TOKEN = randomUUID()
  assert.equal((await open().request('/api/state', undefined, auth)).status, 401)
})

test('脚本可用工作台口令读状态，评审回调和工作台各用自己的口令', async (t) => {
  const { web, open, cli } = tokenDesk(t)
  cli(register)
  const desk = open()
  const read = (key) => desk.request('/api/state', undefined, { Authorization: 'Bearer ' + key })
  assert.equal((await read(token)).status, 401)
  assert.equal((await desk.hook(comment(712), 'report', web)).status, 403)
  assert.equal((await desk.hook(comment(712))).status, 200)
  const state = await read(web)
  assert.equal(state.status, 200)
  assert.deepEqual(
    (await state.json()).timeline.map((e) => e.kind),
    ['comment'],
  )
})

test('未绑定主会话时只保存本地消息，重试不会重发或覆盖另一桌面的新消息', async (t) => {
  const { desktop, cli } = sandbox(t)
  const first = desktop(),
    second = desktop()
  const { revision } = cli(['project', 'add', project])
  const note = notes('request').notes[0]
  const send = (desk, data) =>
    desk.request('/api/note', data, {
      'Content-Type': 'application/json',
      'X-PMC': 'desk',
      Origin: origin,
    })
  assert.deepEqual((await first.state()).chats, [])
  assert.deepEqual(await (await send(first, { revision, note })).json(), { state: 'local' })
  assert.equal((await send(second, { revision, note: notes('second').notes[0] })).status, 409)
  cli(['note', '--project', project, '--text', '原会话的独立记录'])
  const before = await second.state()
  assert.deepEqual(await (await send(first, { revision, note })).json(), { state: 'duplicate' })
  const after = await second.state()
  assert.equal(after.revision, before.revision)
  assert.deepEqual(after.notes, before.notes)
  assert.deepEqual(
    after.notes.map((n) => n.text),
    [note.text, '原会话的独立记录'],
  )
  assert.deepEqual(after.timeline, [])
})

test('桌面无变化只读版本，跨桌面更新、到期、迟到回执与沉默七天仍立即刷新', async (t) => {
  const now = Date.parse('2026-01-10T00:00:00Z')
  t.mock.timers.enable({ apis: ['Date'], now })
  const day = 86400000
  const date = (n) => new Date(now + n * day).toISOString()
  const { desktop } = sandbox(t)
  const desk = desktop(),
    other = desktop()
  const sync = async (d) => (await desk.request('/api/state?sync=' + d.sync)).json()
  const work = ['task', 'schedule'].map((goal) => ({ id: goal, goal, title: goal, owner: '原端', project }))
  const events = [
    { id: 'one', kind: 'scheduled', at: date(0), ref: 'schedule', due: date(1) },
    { id: 'late', kind: 'run', at: date(0.9), ref: 'schedule', for: 'one', seenAt: date(2), result: 'ok' },
    { id: 't', kind: 'started', at: date(0), ref: 'task', note: '已在核对' },
  ]
  assert.equal((await desk.write(0, { work, events })).status, 200)
  const first = await desk.state()
  assert.ok(first.sync)
  assert.equal((await desk.state()).sync, first.sync)
  assert.equal((await sync(first)).same, true)
  assert.equal(first.items.find((i) => i.id === 'schedule').status, 'wait')
  t.mock.timers.tick(day)
  const overdue = await sync(first)
  assert.equal(overdue.items.find((i) => i.id === 'schedule').status, 'gap')
  assert.equal((await sync(overdue)).same, true)
  t.mock.timers.tick(day)
  const actual = await sync(overdue)
  assert.equal(actual.items.find((i) => i.id === 'schedule').status, 'done')
  t.mock.timers.tick(5 * day)
  const quiet = await sync(actual)
  assert.equal(quiet.items.find((i) => i.id === 'task').silentDays, 7)
  assert.equal((await other.write(first.revision, notes('updated'))).status, 200)
  const changed = await sync(quiet)
  assert.equal(changed.notes.at(-1).id, 'updated')
  assert.equal((await sync(changed)).same, true)
})

test('两台桌面跨过约定启动时间会刷新。过期弹窗不能跳过下一轮，未约定回执不报超时', async (t) => {
  const now = Date.parse('2026-11-02T21:34:00+08:00')
  t.mock.timers.enable({ apis: ['Date'], now })
  const minute = (n) => new Date(now + n * 60000).toISOString()
  const { desktop } = sandbox(t)
  const desk = desktop()
  const once = { id: 'slot', ref: 'night', kind: 'scheduled', at: minute(0), startAt: minute(1) }
  const interactive = (revision, events) =>
    desk.request(
      '/api/write',
      { revision, changes: { events }, interactive: true },
      { 'X-PMC': 'desk', 'Content-Type': 'application/json' },
    )
  assert.equal(
    (
      await desk.write(0, {
        work: [{ id: 'night', title: '实际执行', goal: 'schedule', project, owner: '原端' }],
        events: [once, { ...once, id: 'later', startAt: minute(61), due: minute(81) }],
      })
    ).status,
    200,
  )
  const before = await desk.state()
  assert.equal(before.items[0].nextPlan.id, once.id)
  t.mock.timers.tick(60000)
  const after = await (await desk.request('/api/state?sync=' + before.sync)).json()
  assert.equal(after.items[0].nextPlan.id, 'later')
  assert.equal(after.items[0].overduePlan, undefined)
  assert.equal(after.items[0].status, 'gap')
  const stop = { id: 'skip', kind: 'stop', ref: 'night', for: once.id, note: '仅本次' }
  assert.equal((await interactive(before.revision, [stop])).status, 409)
  assert.equal((await interactive(before.revision, [{ ...once, id: 'past' }])).status, 400)
  assert.equal(
    (
      await desktop().write(before.revision, {
        events: [
          { id: 'start', ref: 'night', kind: 'started', for: once.id, at: minute(1), note: '原端已接手' },
        ],
      })
    ).status,
    200,
  )
  assert.equal((await desk.state()).items[0].status, 'active')
})

test('完整响应可压缩，两台桌面独立打开仍可复用同一版本', async (t) => {
  const { desktop } = sandbox(t)
  const desk = desktop()
  const data = Array.from({ length: 100 }, (_, n) => notes('big' + n).notes[0])
  assert.equal((await desk.write(0, { notes: data })).status, 200)
  const full = await desk.state()
  const res = await desk.request('/api/state', undefined, { 'Accept-Encoding': 'gzip' })
  assert.equal(res.headers.get('content-encoding'), 'gzip')
  const { gunzipSync } = await import('node:zlib')
  const zipped = Buffer.from(await res.arrayBuffer())
  const unpacked = JSON.parse(gunzipSync(zipped))
  assert.equal(unpacked.sync, full.sync)
  assert.deepEqual(unpacked.notes, full.notes)
  assert.ok(zipped.length < JSON.stringify(full).length)
})
