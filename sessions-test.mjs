// Never use a real Codex client, account, user profile, project or network.
import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, readFileSync, writeFileSync, existsSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { candidates, checkClient, latestTurn } from './sessions.mjs'

const fakeId = (i) => '00000000-0000-4000-8002-' + String(i).padStart(12, '0')
function isolated(name, testBody) {
  test(name, { skip: process.platform === 'win32' && 'POSIX test executable' }, async (t) => {
    const root = mkdtempSync(join(tmpdir(), 'pmc-candidates-'))
    const cwd = join(root, 'project with spaces')
    const bin = join(root, 'fake-codex.mjs')
    const log = join(root, 'requests.jsonl')
    const env = { HOME: root, CODEX_HOME: root, PATH: root, PMC_CODEX_BIN: bin, PMC_PRIVATE: 'private-token' }
    const old = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]))
    Object.assign(process.env, env)
    t.after(() => {
      for (const [k, v] of Object.entries(old)) {
        if (v === undefined) delete process.env[k]
        else process.env[k] = v
      }
      rmSync(root, { recursive: true, force: true })
    })
    const protocol = (data, mode = '') =>
      writeFileSync(
        bin,
        `#!${process.execPath}
      import {appendFileSync} from 'node:fs'
      import {createInterface} from 'node:readline'
      if (process.env.PMC_PRIVATE || process.env.PMC_CODEX_BIN || process.argv.slice(2).join(' ') !== 'app-server --stdio')
        process.exit(5)
      console.error('private-diagnostic')
      const send = obj => process.stdout.write(JSON.stringify(obj)+'\\n')
      for await (const line of createInterface({input:process.stdin})) {
        const m = JSON.parse(line)
        appendFileSync(${JSON.stringify(log)}, line+'\\n')
        if (m.method==='initialize') {
          send({method:'unrelated',params:{note:'private-notification'}})
          send({id:m.id,result:{userAgent:'private-user'}})
        } else if (m.method==='thread/list' || m.method==='thread/turns/list') {
          const mode=${JSON.stringify(mode)}
          if (mode==='unsupported') send({id:m.id,error:{message:'private-error'}})
          else if (mode==='malformed') process.stdout.write('private-invalid-json\\n')
          else if (mode==='close') process.exit(1)
          else {
            const out=JSON.stringify({id:m.id,result:{data:${JSON.stringify(data)},nextCursor:'private-token'}})
            process.stdout.write(out.slice(0,8))
            setImmediate(()=>process.stdout.write(out.slice(8)+'\\n'))
          }
        } else if (m.method!=='initialized') process.exit(6)
      }
    `,
        { mode: 0o700 },
      )
    const calls = () =>
      existsSync(log)
        ? readFileSync(log, 'utf8')
            .trim()
            .split('\n')
            .map((s) => JSON.parse(s))
        : []
    const row = (i, changes = {}) => ({
      id: fakeId(i),
      name: '主会话 ' + i,
      cwd,
      source: 'cli',
      ephemeral: false,
      sessionId: fakeId(0),
      updatedAt: 1722222222 + i,
      status: { type: 'idle' },
      preview: 'private-preview',
      turns: [{ text: 'private-items' }],
      gitInfo: { branch: 'private-branch' },
      projectId: 'private-project',
      ...changes,
    })
    const probe = (help, server, exit = 0) =>
      writeFileSync(
        bin,
        `#!${process.execPath}
      import {appendFileSync} from 'node:fs'
      const command = process.argv.slice(2).join(' ')
      appendFileSync(${JSON.stringify(log)}, JSON.stringify(command)+'\\n')
      if (process.env.PMC_PRIVATE || process.env.PMC_CODEX_BIN) process.exit(5)
      console.error('private-stderr')
      if (command==='queue --help') console.log(${JSON.stringify(help)})
      else if (command==='app-server daemon version') {
        console.log(${JSON.stringify(server)})
        process.exitCode = ${exit}
      } else process.exit(6)
    `,
        { mode: 0o700 },
      )
    await testBody({ cwd, protocol, calls, row, root, probe })
  })
}

const help = 'Usage: codex queue --thread <THREAD> --message <TEXT>\n    --resume\n'
const running = JSON.stringify({
  status: 'running',
  cliVersion: '0.172.0-alpha.2',
  appServerVersion: '0.172.0-alpha.2',
  socket: '/private-path',
})
isolated('Client check uses only queue help and local daemon version', async ({ probe, calls }) => {
  probe(help, running)
  const state = await checkClient()
  assert.deepEqual(state, { queue: true, server: true, message: state.message, version: '0.172.0-alpha.2' })
  assert.match(state.message, /回报/)
  assert.doesNotMatch(JSON.stringify(state), /private-/)
  assert.deepEqual(calls().sort(), ['app-server daemon version', 'queue --help'])
})

isolated(
  'Unsupported flags, missing commands and unavailable services remain independent',
  async ({ probe, root }) => {
    for (const flag of ['--resume', '--thread', '--message']) {
      probe(help.replace(flag, flag + '-other'), running)
      const state = await checkClient()
      assert.equal(state.queue, false)
      assert.equal(state.server, true)
      assert.match(state.message, /queue --help/)
    }
    for (const [out, code] of [
      [running, 1],
      ['private-diagnostic', 0],
      ['{"status":"stopped"}', 0],
    ]) {
      probe(help, out, code)
      const state = await checkClient()
      assert.equal(state.queue, true)
      assert.equal(state.server, false)
      assert.equal(state.version, undefined)
      assert.match(state.message, /daemon version/)
      assert.doesNotMatch(JSON.stringify(state), /private-|未安装/)
    }
    probe(help, '{"status":"running","appServerVersion":"private-secret"}')
    assert.equal((await checkClient()).version, undefined)
    for (const bin of ['bad-relative-client', join(root, 'not-installed')]) {
      process.env.PMC_CODEX_BIN = bin
      const state = await checkClient()
      assert.equal(state.queue || state.server, false)
      assert.match(state.message, /工作库仍可用/)
      assert.doesNotMatch(JSON.stringify(state), /private-|not-installed|bad-relative-client|未安装/)
    }
  },
)

isolated(
  'One scoped list, no session start, history fetch or fallback to preview',
  async ({ cwd, protocol, calls, row }) => {
    protocol([
      row(1, { name: null }),
      row(2, { source: 'appServer', status: { type: 'notLoaded' }, name: 'private-preview' }),
      row(3, {
        source: 'vscode',
        status: { type: 'active', activeFlags: ['private-flags'] },
        forkedFromId: fakeId(9),
      }),
      row(4, { source: 'exec' }),
      row(5, { source: { subAgent: {} } }),
      row(6, { parentThreadId: fakeId(1) }),
      row(7, { cwd: join(cwd, 'other') }),
      row(8, { archived: true }),
      row(9, { ephemeral: true }),
      row(10, { id: 'private-invalid' }),
      row(11, { status: { type: 'private-status' } }),
      row(4),
    ])
    const rows = await candidates(cwd + '/')
    assert.deepEqual(
      rows.map((r) => r.id),
      [4, 3, 2, 1].map(fakeId),
    )
    assert.equal(rows[1].name, '主会话 3')
    assert.equal(rows[1].status, 'active')
    assert.equal(rows[1].updatedAt, new Date(1722222225000).toISOString())
    assert.equal(rows[2].name, '未命名会话')
    assert.equal(rows[3].name, '未命名会话')
    for (const r of rows) assert.deepEqual(Object.keys(r).sort(), ['id', 'name', 'status', 'updatedAt'])
    assert.doesNotMatch(JSON.stringify(rows), /private-/)
    const sent = calls()
    assert.deepEqual(
      sent.map((r) => r.method),
      ['initialize', 'initialized', 'thread/list'],
    )
    const params = sent[2].params
    assert.deepEqual(params, {
      cwd,
      currentAccountOnly: true,
      useStateDbOnly: true,
      archived: false,
      sourceKinds: ['cli', 'vscode', 'exec', 'appServer'],
      sortKey: 'updated_at',
      sortDirection: 'desc',
      limit: 25,
    })
  },
)

isolated(
  'Keep only the 25 most recently updated records; empty scoped results stay empty',
  async ({ cwd, protocol, row }) => {
    protocol(Array.from({ length: 30 }, (_, i) => row(i + 1)))
    const rows = await candidates(cwd)
    assert.equal(rows.length, 25)
    assert.equal(rows[0].id, fakeId(30))
    assert.equal(rows.at(-1).id, fakeId(6))
    protocol([])
    assert.deepEqual(await candidates(cwd), [])
  },
)

isolated(
  'Malformed replies, unsupported clients and missing binary return a safe manual fallback',
  async ({ cwd, protocol, root }) => {
    const safe = (err) => /手动绑定/.test(err.message) && !/private-|\/tmp\//.test(err.message)
    for (const mode of ['unsupported', 'malformed', 'close']) {
      protocol([], mode)
      await assert.rejects(candidates(cwd), safe)
    }
    process.env.PMC_CODEX_BIN = join(root, 'not-installed')
    await assert.rejects(candidates(cwd), safe)
  },
)

isolated(
  'Reject relative roots and binary paths before launching any process',
  async ({ cwd, protocol, calls }) => {
    protocol([])
    for (const bad of ['.', 'project', '', '/invalid\0path', '/invalid\npath'])
      await assert.rejects(candidates(bad), /绝对工作目录/)
    process.env.PMC_CODEX_BIN = 'fake-codex.mjs'
    await assert.rejects(candidates(cwd), /手动绑定/)
    assert.equal(calls().length, 0)
  },
)

isolated(
  'Read only the newest turn metadata, without resuming a thread or returning diagnostics',
  async ({ protocol, calls }) => {
    const threadId = fakeId(12)
    for (const status of ['completed', 'inProgress', 'interrupted', 'failed']) {
      const running = status === 'inProgress'
      protocol([
        {
          id: fakeId(7),
          items: [],
          itemsView: 'notLoaded',
          status,
          startedAt: 1722222222,
          completedAt: running ? null : 1722222262,
          error: { message: 'private-error' },
          rootTurnId: fakeId(5),
        },
      ])
      assert.deepEqual(await latestTurn(threadId), {
        status,
        startedAt: new Date(1722222222000).toISOString(),
        ...(running ? {} : { completedAt: new Date(1722222262000).toISOString() }),
      })
    }
    protocol([{ id: fakeId(8), status: 'completed', itemsView: 'notLoaded', items: [] }])
    assert.deepEqual(await latestTurn(threadId), { status: 'completed' })
    protocol([])
    assert.equal(await latestTurn(threadId), null)
    const sent = calls()
    assert.equal(sent.length, 18)
    for (let i = 0; i < sent.length; i += 3) {
      assert.deepEqual(
        sent.slice(i, i + 3).map((x) => x.method),
        ['initialize', 'initialized', 'thread/turns/list'],
      )
      assert.deepEqual(sent[i + 2].params, {
        threadId,
        itemsView: 'notLoaded',
        sortDirection: 'desc',
        limit: 1,
      })
    }
  },
)

isolated(
  'Reject inaccessible or loaded turn data without a fallback history read',
  async ({ protocol, calls }) => {
    const safe = (err) => /无法只读核对/.test(err.message) && !/private-|\/tmp\//.test(err.message)
    const id = fakeId(2)
    const turn = { id: fakeId(3), status: 'completed', itemsView: 'notLoaded', items: [] }
    protocol([turn])
    for (const bad of ['', '../bad', id + '\n', null]) await assert.rejects(latestTurn(bad), safe)
    assert.equal(calls().length, 0)
    for (const response of [
      [{ ...turn, status: 'private-unknown' }],
      [{ ...turn, itemsView: 'summary' }],
      [{ ...turn, itemsView: undefined }],
      [{ ...turn, items: [{ text: 'private-text' }] }],
      [{ ...turn, startedAt: 'private-time' }],
      [turn, turn],
    ]) {
      protocol(response)
      await assert.rejects(latestTurn(id), safe)
    }
    protocol([], 'unsupported')
    await assert.rejects(latestTurn(id), safe)
    assert.deepEqual(
      calls().map((r) => r.method),
      Array(7).fill(['initialize', 'initialized', 'thread/turns/list']).flat(),
    )
  },
)
