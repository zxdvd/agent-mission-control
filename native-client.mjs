// Optional Linux test. Exercise a genuine local Codex CLI against a loopback
// Responses endpoint. No account, external model, existing profile, or hooks.
import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, readFileSync, writeFileSync, rmSync } from 'node:fs'
import { join, dirname, isAbsolute } from 'node:path'
import { createServer } from 'node:http'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { promisify } from 'node:util'
import { once } from 'node:events'
import { execFile, spawn } from 'node:child_process'
import { tmpdir } from 'node:os'
import { setTimeout as delay } from 'node:timers/promises'

const app = process.argv[2] || fileURLToPath(new URL('./release/', import.meta.url))
assert.ok(isAbsolute(app), 'Use an absolute path to the unpacked runtime')
const worker = join(app, 'pmc.mjs')
const { candidates, latestTurn } = await import(pathToFileURL(join(app, 'sessions.mjs')).href)
const { createApp, serve } = await import(pathToFileURL(join(app, 'server.mjs')).href)
const bin = process.env.PMC_CODEX_BIN
if (bin) assert.ok(isAbsolute(bin), 'Use an absolute PMC_CODEX_BIN path')
const root = mkdtempSync(join(tmpdir(), 'pmc-client-'))
const cwd = join(root, 'project')
const home = join(root, '.codex')
const temp = join(root, 'tmp')
const xdg = join(root, 'runtime')
const db = join(root, 'test.sqlite')
for (const dir of [cwd, home, temp, xdg]) mkdirSync(dir, { mode: 0o700 })
const env = {
  HOME: root,
  CODEX_HOME: home,
  XDG_RUNTIME_DIR: xdg,
  XDG_CONFIG_HOME: join(root, '.config'),
  XDG_STATE_HOME: join(root, '.local', 'state'),
  XDG_CACHE_HOME: join(root, '.cache'),
  TMPDIR: temp,
  PATH: dirname(process.execPath) + ':' + process.env.PATH,
  LANG: 'C.UTF-8',
  NO_PROXY: '127.0.0.1,localhost',
  HTTP_PROXY: 'http://127.0.0.1:1',
  HTTPS_PROXY: 'http://127.0.0.1:1',
  ...(bin ? { PMC_CODEX_BIN: bin } : {}),
}
for (const key of Object.keys(process.env)) delete process.env[key]
Object.assign(process.env, env)
const previous = process.cwd()
process.chdir(cwd)

const requests = []
const server = createServer(async (req, res) => {
  const chunks = []
  for await (const data of req) chunks.push(data)
  const text = Buffer.concat(chunks).toString()
  if (req.url !== '/v1/responses') {
    res.writeHead(404)
    res.end()
    return
  }
  const id = 'resp_' + (requests.length + 1)
  requests.push({
    first: text.includes('pmc-seed-context'),
    project: text.includes('pmc-project-context'),
    review: text.includes('PMC 收到原评审的新评论'),
    assessment: text.includes('请项目主会话只读核对证据'),
    ...(text.includes('pmc-actual-decision') ? { decision: true } : {}),
    ...(text.includes('pmc-task-target') ? { delegated: true } : {}),
    ...(text.includes('原委托约定的一次复查已到时间') ? { due: true } : {}),
    private: text.includes('private-gitlab-comment') || text.includes('private-audit-result'),
  })
  // Only emit final assistant text, never tool calls or shell commands.
  const item = {
    type: 'message',
    id: 'msg_' + id,
    status: 'completed',
    role: 'assistant',
    content: [{ type: 'output_text', text: 'Local PMC test response ' + id, annotations: [] }],
  }
  const response = {
    id,
    object: 'response',
    model: 'gpt-5.4',
    status: 'completed',
    created_at: Math.floor(Date.now() / 1000),
    output: [item],
    usage: { input_tokens: 2, output_tokens: 2, total_tokens: 4 },
  }
  res.writeHead(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-cache', 'x-request-id': id })
  const emit = (type, data) =>
    res.write('event: ' + type + '\ndata: ' + JSON.stringify({ type, ...data }) + '\n\n')
  emit('response.created', { response: { ...response, status: 'in_progress', output: [] } })
  emit('response.output_item.added', { output_index: 0, item: { ...item, content: [], status: 'in_progress' } })
  emit('response.output_text.delta', {
    item_id: item.id,
    output_index: 0,
    content_index: 0,
    delta: item.content[0].text,
  })
  emit('response.output_item.done', { output_index: 0, item })
  emit('response.completed', { response })
  res.end()
})
async function run(executable, args, input) {
  const task = promisify(execFile)(executable, args, { env, cwd, timeout: 20000, encoding: 'utf8' })
  task.child.stdin.on('error', () => {})
  task.child.stdin.end(input === undefined ? '' : JSON.stringify(input))
  return (await task).stdout
}
const pmc = async (args, input) =>
  JSON.parse(await run(process.execPath, [worker, '--json', '--db', db, ...args], input))
async function until(condition, what) {
  for (let i = 0; i < 50; i++) {
    if (await condition()) return
    await delay(120)
  }
  throw Error('Timeout waiting for ' + what)
}
let local
async function stop() {
  if (!local || local.exitCode !== null || local.signalCode !== null) return
  const exit = once(local, 'exit')
  local.kill('SIGTERM')
  const force = setTimeout(() => local.kill('SIGKILL'), 3000)
  try {
    await exit
  } finally {
    clearTimeout(force)
  }
}
try {
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  writeFileSync(
    join(home, 'config.toml'),
    `model_provider = "isolated_pmc"
model = "gpt-5.4"
check_for_update_on_startup = false
approval_policy = "never"
sandbox_mode = "read-only"
[features]
plugins = false
apps = false
[analytics]
enabled = false
[model_providers.isolated_pmc]
name = "Temporary PMC test"
base_url = "http://127.0.0.1:${server.address().port}/v1"
wire_api = "responses"
requires_openai_auth = false
request_max_retries = 0
stream_max_retries = 0
`,
    { mode: 0o600 },
  )
  const before = await pmc(['doctor'])
  assert.equal(before.queue, true, before.message)
  assert.equal(before.server, false, 'Expected an isolated profile')
  const result = await run(bin || 'codex', ['exec', '--skip-git-repo-check', '--json', 'pmc-seed-context'])
  const rows = result
    .trim()
    .split('\n')
    .map((line) => JSON.parse(line))
  assert.equal(rows.at(-1).type, 'turn.completed')
  const id = rows.find((row) => row.type === 'thread.started').thread_id
  assert.deepEqual(
    (await candidates(cwd)).map((x) => x.id),
    [id],
  )
  assert.equal((await latestTurn(id)).status, 'completed')
  const original = { first: true, project: false, review: false, assessment: false, private: false }
  const main = { ...original, first: false, project: true }
  assert.deepEqual(requests, [original])
  const projectResult = await run(bin || 'codex', [
    'exec',
    '--skip-git-repo-check',
    '--json',
    'pmc-project-context',
  ])
  const projectId = projectResult
    .trim()
    .split('\n')
    .map(JSON.parse)
    .find((row) => row.type === 'thread.started').thread_id
  assert.notEqual(projectId, id)
  assert.deepEqual(requests, [original, main])
  console.log('PASS | isolated CLI created a thread, PMC found it and read turn metadata')
  local = spawn(bin || 'codex', ['app-server', '--listen', 'unix://'], { env, cwd, stdio: 'ignore' })
  await until(async () => (await pmc(['doctor'])).server, 'local Codex server')
  const project = 'Atlas'
  const ref = 'mr18'
  await pmc([
    'work',
    'add',
    ref,
    '--project',
    project,
    '--owner',
    'Codex',
    '--title',
    'Test review',
    '--goal',
    'test',
    '--env',
    'staging2',
  ])
  const review = { source: 'gitlab', host: 'gitlab.example.invalid', project: '88', number: '18' }
  const plan = { project, items: [{ ref, session: id, cwd, review }] }
  assert.equal((await pmc(['connect', '-', '--passive'], plan)).wouldAdd, 1)
  assert.equal((await pmc(['connect', '-'], plan)).added, 1)
  assert.equal((await pmc(['connect', '-'], plan)).unchanged, 1)
  const file = db + '.runners.json'
  const config = JSON.parse(readFileSync(file, 'utf8'))
  writeFileSync(file, JSON.stringify({ ...config, projects: [{ project, session: projectId, cwd }] }))
  const comment = (n) => ({
    object_kind: 'note',
    project: { id: 88 },
    merge_request: { iid: 18 },
    object_attributes: {
      created_at: new Date().toISOString(),
      noteable_type: 'MergeRequest',
      id: n,
      note: 'private-gitlab-comment',
    },
  })
  const send = (data) => pmc(['receive', 'gitlab', '-', '--host', 'gitlab.example.invalid'], data)
  const first = comment(501)
  assert.equal((await send(first)).dispatch[0].state, 'queued')
  await until(() => requests.length === 3, 'resumed review')
  assert.deepEqual(requests[2], { ...original, review: true })
  await until(async () => (await latestTurn(id))?.status === 'completed', 'completed local turn')
  assert.equal((await send(first)).duplicates, 1)
  assert.equal((await pmc(['show', ref])).item.status, 'gap', 'Completion alone is not a work receipt')
  console.log(
    'PASS | GitLab-shaped event reached the original thread with its earlier context, no duplicate delivery',
  )
  // Only the two transport paths are real. Feed a fictional platform read
  // and a later finding through the CLI, as a worker would after a turn.
  const seen = await pmc(['show', ref])
  const received = seen.events.find((e) => e.kind === 'comment')
  const fact = {
    ref,
    origin: received.origin,
    patch: 'a'.repeat(40),
    kind: 'review',
    evidenceUrl: 'https://gitlab.example.invalid/review/18',
  }
  const at = new Date().toISOString()
  await pmc(['ingest', '-', '--passive'], {
    events: [
      { ...fact, at, id: 'read', signal: 'snapshot', open: [], hold: '核对旧客户端的重试' },
      {
        ref,
        at,
        id: 'answered',
        kind: 'resolved',
        origin: fact.origin,
        patch: fact.patch,
        for: received.id,
        note: '已回复',
      },
    ],
  })
  const finding = {
    ...fact,
    at: new Date().toISOString(),
    id: 'finding',
    signal: 'evidence',
    note: '本轮只核对',
    handled: [
      {
        id: 'case-7',
        outcome: 'needs_decision',
        note: 'private-audit-result',
        evidenceUrl: fact.evidenceUrl + '#test',
      },
    ],
  }
  assert.equal((await pmc(['event', '-'], finding)).dispatch[0].state, 'queued')
  await until(() => requests.length === 4, 'resumed project assessment')
  assert.deepEqual(requests[3], { ...main, assessment: true })
  await until(async () => (await latestTurn(projectId))?.status === 'completed', 'completed project turn')
  assert.equal((await pmc(['event', '-'], finding)).duplicates, 1)
  const pending = (await pmc(['show', ref])).item
  assert.equal(pending.review.action, 'assess')
  assert.equal(pending.review.assessment, undefined)
  assert.equal(pending.status, 'gap')
  console.log(
    'PASS | scope change reached the distinct project thread once. A completed turn did not authorize a revision',
  )
  const desk = createApp(db)
  try {
    const post = async (route, body) => {
      const response = await desk.app.request('http://localhost/api/' + route, {
        method: 'POST',
        headers: { Host: 'localhost', 'Content-Type': 'application/json', 'X-PMC': 'desk' },
        body: JSON.stringify(body),
      })
      assert.equal(response.status, 200)
      return response.json()
    }
    const options = ['仅修服务端', '一并改客户端']
    await pmc(['event', '-', '--passive'], {
      id: 'question',
      ref,
      kind: 'question',
      for: pending.review.step,
      at: new Date().toISOString(),
      note: '是否同时修改客户端？',
      options,
      recommended: options[0],
      fallback: '维持本次范围',
    })
    const ask = await pmc(['show', ref])
    assert.equal(ask.item.status, 'ask')
    const response = await post('write', {
      revision: ask.revision,
      interactive: true,
      notify: true,
      changes: {
        events: [
          { ref, id: 'answer', kind: 'answer', for: 'question', note: 'pmc-actual-decision 只修服务端' },
        ],
      },
    })
    assert.deepEqual(response.notices, [{ party: project, state: 'queued' }])
    await until(() => requests.length === 5, 'decision on project thread')
    assert.deepEqual(requests[4], { ...main, assessment: true, decision: true })
    await until(async () => (await latestTurn(projectId))?.status === 'completed', 'completed decision turn')
    assert.deepEqual((await pmc(['show', ref])).item.missing, [project])
    console.log(
      'PASS | one real answer reached the same project thread, still awaiting receipt and disposition',
    )

    const task = 'sample-window'
    await pmc([
      'work',
      'add',
      task,
      '--project',
      project,
      '--title',
      'pmc-task-target',
      '--owner',
      'Codex',
      '--goal',
      'task',
    ])
    const { revision } = await pmc(['show', task])
    assert.equal((await post('delegate', { ref: task, revision })).state, 'queued')
    await until(() => requests.length === 6, 'delegation on project thread')
    assert.deepEqual(requests[5], { ...requests[4], delegated: true })
    await until(async () => (await latestTurn(projectId))?.status === 'completed', 'completed assignment turn')
    await pmc(['event', '-'], {
      kind: 'started',
      id: 'take',
      ref: task,
      at: new Date().toISOString(),
      note: '已接手核对采样',
    })
    await pmc(['event', '-'], {
      kind: 'listening',
      id: 'window',
      ref: task,
      at: new Date().toISOString(),
      note: '核对下一次完整采样',
      checkAt: new Date(Date.now() + 1800).toISOString(),
    })
    assert.equal((await pmc(['show', task])).item.taskCheck.armed, true)
    const host = serve({ path: db, port: 0 })
    try {
      await once(host, 'listening')
      await until(() => requests.length === 7, 'one unattended check')
      assert.deepEqual(requests[6], { ...requests[5], due: true })
      await until(
        async () => (await latestTurn(projectId))?.status === 'completed',
        'completed scheduled check',
      )
      await until(
        async () => (await pmc(['show', task])).item.taskCheck?.delivery === 'queued',
        'check delivery',
      )
      assert.equal((await pmc(['show', task])).item.status, 'gap')
    } finally {
      await new Promise((resolve) => host.close(resolve))
    }
    console.log(
      'PASS | without a browser, the single check resumed the delegated project with its context and left business proof open',
    )
  } finally {
    desk.close()
  }
  await stop()
  const check = await pmc(['doctor'])
  assert.equal(check.server, false)
  const next = comment(502)
  const answer = await send(next)
  assert.equal(answer.dispatch[0].state, 'resume_failed')
  assert.equal((await send(next)).duplicates, 1)
  const shown = (await pmc(['show', ref])).item
  assert.equal(shown.status, 'gap')
  assert.match(shown.detail, /原会话未能恢复/)
  assert.equal(requests.length, 7)
  console.log('PASS | server offline, queue warning identified, duplicate ignored, work remains unverified')
} finally {
  await stop()
  server.closeAllConnections()
  server.close()
  process.chdir(previous)
  rmSync(root, { recursive: true, force: true, maxRetries: 3, retryDelay: 60 })
}
