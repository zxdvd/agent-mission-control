import { DatabaseSync } from 'node:sqlite'
import { randomUUID } from 'node:crypto'
import { isDeepStrictEqual } from 'node:util'
import { replay, type Work, type Batch, type EngineEvent } from './engine.mjs'

export interface Project {
  id: string
  name: string
}
export interface Note {
  id: string
  project: string
  text: string
  at: string
  ref?: string
  patch?: string
  readAt?: string
}
export interface Snapshot {
  schema: 1
  projects: Project[]
  notes: Note[]
  work: Work[]
  batches: Batch[]
  events: EngineEvent[]
  revision: number
  asOf: string
}
export interface AppendResult {
  added: number
  duplicates: number
  revision: number
}
// Only the local process that accepted a new live event can associate it
// with an executor. Restoring a snapshot never restores this information.
export interface LiveInput {
  fresh: EngineEvent[]
  route?: (event: EngineEvent, work?: Work) => string | undefined
  feedbackRoute?: string
}
export interface Store {
  close(): void
  read(): Snapshot
  version(): number
  append(payload: unknown, expectedRevision?: number, live?: LiveInput): AppendResult
  reserve(select: (data: Snapshot) => EngineEvent | undefined): EngineEvent | undefined
  fromRoute(id: string, route: string): boolean
  receipt(id: string): EngineEvent | null
}

const groups = ['projects', 'work', 'batches', 'events', 'notes'] as const
type Group = (typeof groups)[number]
type Input = Partial<Record<Group, unknown[]>>
type Row = Record<string, unknown>
const lastInstant = '9999-12-31T23:59:59.999Z'
const isGroup = (value: unknown): value is Group => groups.some((g) => g === value)
const record = (v: unknown): v is Row => v !== null && typeof v === 'object' && !Array.isArray(v)
const text = (v: unknown): v is string => typeof v === 'string' && v.trim().length > 0
// Do not allow SQLite to truncate a key at NUL, or UTF-8 to replace a lone surrogate.
const dbKey = (v: unknown): v is string => text(v) && !/[\u0000\uD800-\uDFFF]/u.test(v)
const projectName = (v: unknown): v is string => dbKey(v) && v.length <= 400
class InputError extends Error {}
export class RevisionConflict extends InputError {
  readonly code = 'REVISION_CONFLICT'
  constructor() {
    super('工作台状态已变化，请刷新后再操作')
    this.name = 'RevisionConflict'
  }
}
function reject(message: string): never {
  throw new InputError(message)
}
function instant(value: unknown): number {
  const t =
    typeof value === 'string' && /^\d{4}-\d\d-\d\dT\d\d:\d\d(:\d\d(\.\d{1,3})?)?(Z|[+-]\d\d:\d\d)$/.test(value)
      ? Date.parse(value)
      : NaN
  if (!Number.isFinite(t) || t > Date.parse(lastInstant)) reject('时间须为含时区的 ISO 日期时间')
  return t
}

// Preserve every JSON field, including extensions. Refuse lossy conversions.
function incoming(payload: unknown): Input {
  if (!record(payload) || ('schema' in payload && payload.schema !== 1)) reject('需要 schema 1 的对象')
  for (const k of Object.keys(payload)) {
    if (isGroup(k)) {
      if (!Array.isArray(payload[k])) reject(k + ' 必须是数组')
    } else if (!['schema', 'revision', 'asOf'].includes(k)) reject('未知顶层字段，请将扩展信息放在记录内部')
  }
  let copy: unknown
  try {
    copy = JSON.parse(JSON.stringify(payload))
  } catch {
    reject('数据须能完整保存为 JSON')
  }
  if (!isDeepStrictEqual(payload, copy)) reject('数据包含不能无损保存的 JSON 字段')
  return copy as Input
}

// openStore also initializes a new database. A hook or worker must never bootstrap one
// on a typo, or add tables to an unrelated application database.
export function openExistingStore(path: string): Store {
  try {
    const db = new DatabaseSync(path, { readOnly: true, timeout: 10000 })
    try {
      const found = db
        .prepare(
          "SELECT count(*) AS n FROM sqlite_schema WHERE type='table' AND name IN ('pmc_head','pmc_records')",
        )
        .get()
      if (found?.n !== 2) throw Error('unknown schema')
    } finally {
      db.close()
    }
  } catch {
    throw Error('无法核对已有 PMC 工作库，请检查原库路径。')
  }
  return openStore(path)
}

export function openStore(path: string): Store {
  const db = new DatabaseSync(path, { timeout: 10000 })
  function transaction<T>(write: boolean, fn: () => T): T {
    db.exec(write ? 'BEGIN IMMEDIATE' : 'BEGIN')
    try {
      const value = fn()
      db.exec('COMMIT')
      return value
    } catch (error) {
      try {
        db.exec('ROLLBACK')
      } catch {
        /* SQLite may already have rolled back. */
      }
      if (error instanceof InputError) throw error
      throw new Error('无法完成数据库事务，请检查文件状态与数据格式')
    }
  }
  try {
    db.exec('PRAGMA busy_timeout = 10000; PRAGMA trusted_schema = OFF; PRAGMA synchronous = FULL;')
    // A second connection may own the dispatcher ledger. Avoid taking its write
    // lock when opening an already initialized store just to read the queue.
    const initialized = db
      .prepare(
        "SELECT count(*) AS n FROM sqlite_schema WHERE type='table' AND name IN ('pmc_head','pmc_records','pmc_live')",
      )
      .get()
    if (initialized?.n !== 3)
      transaction(true, () =>
        db.exec(`
      CREATE TABLE IF NOT EXISTS pmc_head (
        singleton INTEGER PRIMARY KEY CHECK(singleton=1), revision INTEGER NOT NULL
      ) STRICT;
      INSERT OR IGNORE INTO pmc_head VALUES (1,0);
      CREATE TABLE IF NOT EXISTS pmc_records (
        seq INTEGER PRIMARY KEY, kind TEXT NOT NULL, id TEXT NOT NULL,
        project_name TEXT UNIQUE, body TEXT NOT NULL, UNIQUE(kind,id)
      ) STRICT;
      CREATE TABLE IF NOT EXISTS pmc_live (id TEXT PRIMARY KEY, route TEXT NOT NULL) STRICT;
    `),
      )
    const byName = db.prepare('SELECT id FROM pmc_records WHERE project_name=?')
    const byId = db.prepare('SELECT body FROM pmc_records WHERE kind=? AND id=?')
    const insert = db.prepare('INSERT INTO pmc_records(kind,id,project_name,body) VALUES (?,?,?,?)')
    const registerLive = db.prepare('INSERT INTO pmc_live(id,route) VALUES (?,?)')
    const routed = db.prepare('SELECT 1 FROM pmc_live WHERE id=? AND route=?')
    const earlier = db.prepare("UPDATE pmc_records SET body=? WHERE kind='events' AND id=?")
    const revision = db.prepare('SELECT revision FROM pmc_head WHERE singleton=1')
    const rows = db.prepare('SELECT kind,body FROM pmc_records ORDER BY seq')
    const definitions = db.prepare('SELECT body FROM pmc_records WHERE kind=? ORDER BY seq')
    function currentRevision(): number {
      const n = revision.get()?.revision
      if (typeof n !== 'number' || !Number.isSafeInteger(n)) reject('版本记录无效')
      return n
    }
    function snapshot(): Snapshot {
      const result: Snapshot = {
        schema: 1,
        work: [],
        batches: [],
        events: [],
        projects: [],
        notes: [],
        revision: currentRevision(),
        asOf: new Date().toISOString(),
      }
      for (const row of rows.all()) {
        if (!isGroup(row.kind) || typeof row.body !== 'string') reject('数据库记录格式不匹配')
        // Records are validated below, before their transaction is committed.
        const collection: unknown[] = result[row.kind]
        collection.push(JSON.parse(row.body))
      }
      return result
    }
    function save(kind: Group, row: unknown): 'new' | 'duplicate' | 'earlier' {
      if (!record(row)) reject(kind + ' 需要对象记录')
      let name: string | null = null
      if (kind === 'projects') {
        if (!projectName(row.name)) reject('项目名无效')
        name = row.name
        const prior = byName.get(name)
        if (prior && Object.keys(row).length === 1) return 'duplicate'
        if (!('id' in row)) row.id = prior?.id ?? randomUUID()
        if (prior && prior.id !== row.id) reject('项目名称已对应其他 ID')
      } else if (kind !== 'events') {
        if (!projectName(row.project)) reject(kind + ' 缺少有效的项目名')
        if (!byName.get(row.project)) save('projects', { name: row.project })
      }
      if (!dbKey(row.id)) reject(kind + ' 的 id 无效')
      if (kind === 'notes') {
        if (!text(row.text)) reject('笔记不能为空')
        instant(row.at)
      }
      if (kind === 'events') {
        const at = instant(row.at)
        if ('seenAt' in row && instant(row.seenAt) < at) reject('seenAt 不能早于 at')
      }
      const prior = byId.get(kind, row.id)
      if (!prior) {
        insert.run(kind, row.id, name, JSON.stringify(row))
        return 'new'
      }
      if (typeof prior.body !== 'string') reject('数据库记录格式不匹配')
      const old: Row = JSON.parse(prior.body)
      if (isDeepStrictEqual(row, old)) return 'duplicate'
      if (kind === 'events') {
        const { seenAt: oldSeen, ...oldBody } = old
        const { seenAt: newSeen, ...newBody } = row
        if (isDeepStrictEqual(oldBody, newBody)) {
          if (instant(newSeen ?? row.at) < instant(oldSeen ?? old.at)) {
            earlier.run(JSON.stringify(row), row.id)
            return 'earlier'
          }
          return 'duplicate'
        }
      }
      reject(kind + ' 出现相同 ID、内容不同的记录，本次写入已取消')
    }
    function append(payload: unknown, expectedRevision?: number, live?: LiveInput): AppendResult {
      const input = incoming(payload)
      return write(() => input, expectedRevision, live)
    }
    function reserve(select: (data: Snapshot) => EngineEvent | undefined): EngineEvent | undefined {
      let selected: EngineEvent | undefined
      const result = write(() => {
        // Both the evidence and asOf must be current after waiting for the
        // writer. The selector is synchronous. Delivery belongs after commit.
        selected = select(snapshot())
        return selected === undefined ? {} : incoming({ events: [selected] })
      })
      return result.added === 1 ? selected : undefined
    }
    function write(prepare: () => Input, expectedRevision?: number, live?: LiveInput): AppendResult {
      const fresh: EngineEvent[] = []
      // Reserve the writer before checking record identities and revisions.
      const outcome = transaction(true, () => {
        if (expectedRevision !== undefined && currentRevision() !== expectedRevision)
          throw new RevisionConflict()
        const input = prepare()
        let added = 0,
          duplicates = 0,
          changed = false
        for (const k of groups)
          for (const row of input[k] ?? []) {
            const result = save(k, row)
            if (live && k === 'events' && result === 'new') fresh.push(row as EngineEvent)
            if (live?.feedbackRoute && k === 'notes' && result === 'new')
              registerLive.run('feedback:' + (row as Note).id, live.feedbackRoute)
            if (result === 'new') added++
            else duplicates++
            if (result !== 'duplicate') changed = true
          }
        if (changed) {
          // Definitions are immutable. Existing events were validated at their
          // own commit and save() rejects conflicting identities. Validate the
          // complete definitions and this input, even events in the future.
          // Full progress is still derived from all evidence on every read.
          if (input.events?.length || input.work?.length || input.batches?.length) {
            const list = (kind: string) => definitions.all(kind).map((r) => JSON.parse(String(r.body)))
            const work: Work[] = list('work')
            try {
              replay({ schema: 1, work, batches: list('batches'), events: input.events || [] }, lastInstant)
            } catch (error) {
              reject(
                '记录与委托不匹配，请核对事件、事项引用、批次、目标环境和时间。' +
                  (error instanceof Error ? error.message : ''),
              )
            }
            if (fresh.length && live?.route) {
              const byWork = new Map(work.map((w) => [w.id, w]))
              for (const event of fresh) {
                const route = live.route(event, byWork.get(event.ref))
                if (route) registerLive.run(event.id, route)
              }
            }
          }
          db.exec('UPDATE pmc_head SET revision=revision+1 WHERE singleton=1')
        }
        return { added, duplicates, revision: currentRevision() }
      })
      if (live) for (const e of fresh) live.fresh.push(e)
      return outcome
    }
    function receipt(id: string): EngineEvent | null {
      if (!dbKey(id)) return null
      const row = byId.get('events', id)
      return row && typeof row.body === 'string' ? (JSON.parse(row.body) as EngineEvent) : null
    }
    let closed = false
    return {
      close() {
        if (!closed) {
          db.close()
          closed = true
        }
      },
      read() {
        return transaction(false, snapshot)
      },
      version: currentRevision,
      fromRoute: (id, route) => !!routed.get(id, route),
      append,
      reserve,
      receipt,
    }
  } catch (error) {
    db.close()
    throw error
  }
}
