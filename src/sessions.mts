// One App Server handshake and one scoped read. Never forward raw rows or diagnostics.
import { execFile, spawn } from 'node:child_process'
import { accessSync, constants, statSync } from 'node:fs'
import { isAbsolute, resolve } from 'node:path'

type Candidate = { id: string; name: string; updatedAt: string; status: string }
type Turn = {
  status: 'completed' | 'inProgress' | 'interrupted' | 'failed'
  startedAt?: string
  completedAt?: string
}
const sources = ['cli', 'vscode', 'exec', 'appServer']
const statuses = ['notLoaded', 'idle', 'active', 'systemError']
const uuid = /^[a-f\d]{8}-(?:[a-f\d]{4}-){3}[a-f\d]{12}$/i
const record = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)
const unavailable = () => new Error('当前主机无法列出 Codex 会话，请手动绑定原会话 UUID。')
const noTurn = () => new Error('当前版本无法只读核对此会话，请在原会话确认最近一轮。')

// Probe the local bridge file only. Starting it without a real delivery
// would not tell us whether DSH can queue a message for this session.
export function checkDsh() {
  const bin = process.env.PMC_DSH_BIN
  if (bin && isAbsolute(bin)) {
    try {
      accessSync(bin, constants.X_OK)
      if (statSync(bin).isFile())
        return { executable: true, message: 'DSH 投递程序可执行。仍需用原会话回执确认接手。' }
    } catch {
      // Keep the file path and driver details local.
    }
  }
  return { executable: false, message: '请在主机设置 PMC_DSH_BIN，指向可执行的 DSH 投递程序绝对路径。' }
}

function client() {
  const bin = process.env.PMC_CODEX_BIN || 'codex'
  if (process.env.PMC_CODEX_BIN && (!isAbsolute(bin) || bin.includes('\0'))) return null
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('PMC_')))
  return { bin, env }
}

// These two probes neither start a daemon nor send a message. A running
// daemon is still not proof that any specific thread has resumed.
export async function checkClient(): Promise<{
  queue: boolean
  server: boolean
  message: string
  version?: string
}> {
  const cli = client()
  if (!cli)
    return { queue: false, server: false, message: '请检查 PMC_CODEX_BIN 是否为程序绝对路径。工作库仍可用。' }
  const probe = (args: string[]) =>
    new Promise<string>((done) => {
      const child = execFile(
        cli.bin,
        args,
        {
          env: cli.env,
          encoding: 'utf8',
          windowsHide: true,
          timeout: 4000,
          killSignal: 'SIGKILL',
          maxBuffer: 131072,
        },
        (error, stdout) => done(error ? '' : stdout),
      )
      child.stdin?.end()
    }).catch(() => '')
  const [help, raw] = await Promise.all([
    probe(['queue', '--help']),
    probe(['app-server', 'daemon', 'version']),
  ])
  const flags = new Set(help.match(/--[a-z][a-z0-9-]*/g))
  const queue = ['--resume', '--thread', '--message'].every((flag) => flags.has(flag))
  let info: unknown
  try {
    info = JSON.parse(raw)
  } catch {
    // Old clients and unreachable daemons may have no structured response.
  }
  const server = record(info) && info.status === 'running'
  const version = record(info) && (info.appServerVersion ?? info.cliVersion)
  const message = !queue
    ? '未确认队列支持续派。请在主机检查 codex queue --help 和客户端版本。工作库仍可用。'
    : !server
      ? '支持入队，未确认本机服务运行。请检查 codex app-server daemon version，再核对原会话。'
      : '队列支持续派，本机服务正在运行。请以原会话回报确认接手。'
  return {
    queue,
    server,
    message,
    ...(server &&
    typeof version === 'string' &&
    /^\d+\.\d+\.\d+(?:-(?:alpha|beta|rc)(?:\.\d+)?)?$/.test(version)
      ? { version }
      : {}),
  }
}

function select(rows: unknown[], cwd: string): Candidate[] {
  const unique = new Map<string, Candidate>()
  for (const t of rows) {
    if (
      !record(t) ||
      t.cwd !== cwd ||
      t.archived ||
      t.ephemeral ||
      t.parentThreadId != null ||
      typeof t.source !== 'string' ||
      !sources.includes(t.source) ||
      typeof t.id !== 'string' ||
      !uuid.test(t.id) ||
      unique.has(t.id) ||
      typeof t.updatedAt !== 'number' ||
      !Number.isSafeInteger(t.updatedAt) ||
      t.updatedAt <= 0 ||
      t.updatedAt > 253402300799 ||
      !record(t.status) ||
      typeof t.status.type !== 'string' ||
      !statuses.includes(t.status.type)
    )
      continue
    const name =
      typeof t.name === 'string' && t.name.trim() !== (typeof t.preview === 'string' ? t.preview.trim() : '')
        ? t.name
            .trim()
            .replace(/[\r\n\t]+/g, ' ')
            .slice(0, 120)
        : ''
    unique.set(t.id, {
      id: t.id,
      name: name || '未命名会话',
      updatedAt: new Date(t.updatedAt * 1000).toISOString(),
      status: t.status.type,
    })
  }
  return [...unique.values()].sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt)).slice(0, 25)
}

export async function candidates(cwd: string): Promise<Candidate[]> {
  if (typeof cwd !== 'string' || !isAbsolute(cwd) || /[\0\r\n]/.test(cwd))
    throw new Error('请使用常驻主机上的绝对工作目录，也可以手动绑定原会话 UUID。')
  const dir = resolve(cwd)
  const rows = await list(
    'thread/list',
    {
      cwd: dir,
      currentAccountOnly: true,
      useStateDbOnly: true,
      archived: false,
      sourceKinds: sources,
      sortKey: 'updated_at',
      sortDirection: 'desc',
      limit: 25,
    },
    unavailable,
  )
  return select(rows, dir)
}

// Evidence about a thread only. Never infer the state of an individual work item.
export async function latestTurn(threadId: string): Promise<Turn | null> {
  if (typeof threadId !== 'string' || !uuid.test(threadId)) throw noTurn()
  const rows = await list(
    'thread/turns/list',
    {
      threadId,
      sortDirection: 'desc',
      itemsView: 'notLoaded',
      limit: 1,
    },
    noTurn,
  )
  if (!rows.length) return null
  const t = rows[0]
  if (
    rows.length !== 1 ||
    !record(t) ||
    t.itemsView !== 'notLoaded' ||
    !Array.isArray(t.items) ||
    t.items.length
  )
    throw noTurn()
  const { status } = t
  if (status !== 'completed' && status !== 'inProgress' && status !== 'interrupted' && status !== 'failed')
    throw noTurn()
  const result: Turn = { status }
  for (const key of ['startedAt', 'completedAt'] as const) {
    const value = t[key]
    if (value == null) continue
    if (typeof value !== 'number' || !Number.isSafeInteger(value) || value <= 0 || value > 253402300799)
      throw noTurn()
    result[key] = new Date(value * 1000).toISOString()
  }
  return result
}

async function list(
  method: 'thread/list' | 'thread/turns/list',
  params: object,
  fail: () => Error,
): Promise<unknown[]> {
  const cli = client()
  if (!cli) throw fail()
  return new Promise<unknown[]>((accept, reject) => {
    // Do not switch the subprocess into a browser-provided working directory.
    const child = spawn(cli.bin, ['app-server', '--stdio'], {
      env: cli.env,
      stdio: ['pipe', 'pipe', 'ignore'],
      windowsHide: true,
      timeout: 8000,
      killSignal: 'SIGKILL',
    })
    let done = false,
      initialized = false,
      pending = '',
      size = 0
    const finish = (rows?: unknown[]) => {
      if (done) return
      done = true
      pending = ''
      child.stdin.end()
      if (rows) accept(rows)
      else {
        child.kill('SIGKILL')
        reject(fail())
      }
    }
    child.once('error', () => finish())
    child.once('close', () => finish())
    child.stdin.on('error', () => finish())
    child.stdout.on('error', () => finish())
    const send = (value: object) => child.stdin.write(JSON.stringify(value) + '\n')
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', (chunk: string) => {
      if (done) return
      size += chunk.length
      if (size > 2 * 1024 * 1024) return finish()
      pending += chunk
      for (let i = pending.indexOf('\n'); i >= 0; i = pending.indexOf('\n')) {
        const line = pending.slice(0, i).trim()
        pending = pending.slice(i + 1)
        if (!line) continue
        let msg: unknown
        try {
          msg = JSON.parse(line)
        } catch {
          return finish()
        }
        if (!record(msg) || msg.method !== undefined || msg.id !== (initialized ? 2 : 1)) continue
        if (msg.error || !record(msg.result)) return finish()
        if (!initialized) {
          initialized = true
          send({ method: 'initialized', params: {} })
          send({ id: 2, method, params })
        } else {
          if (!Array.isArray(msg.result.data)) return finish()
          return finish(msg.result.data)
        }
      }
    })
    send({ id: 1, method: 'initialize', params: { clientInfo: { name: 'pmc_desk', version: '0.3.0' } } })
  }).catch(() => {
    throw fail()
  })
}
