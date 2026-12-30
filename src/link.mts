// One machine owns the local destinations. They are deliberately absent from
// the portable work export. The optional JSON file is shared with CLI imports.
import { existsSync, readFileSync, renameSync, statSync, unlinkSync, writeFileSync } from 'node:fs'
import { isAbsolute, resolve } from 'node:path'
import { createHash, randomUUID } from 'node:crypto'
import { RevisionConflict, type Snapshot } from './store.mjs'
import { replay } from './engine.mjs'

export interface Review {
  source: 'gitlab' | 'gerrit'
  host: string
  project: string
  number: string
}
export const describeReview = (r: Review) =>
  (r.source === 'gitlab' ? 'GitLab MR !' : 'Gerrit CR ') + r.number + ' · ' + r.host + ' / ' + r.project
export const reviewOrigin = (review: Review) =>
  review.source +
  '_' +
  createHash('sha256')
    .update(JSON.stringify([review.host.toLowerCase(), String(review.project), String(review.number)]))
    .digest('hex')
export type Binding = {
  ref: string
  project: string
  session: string
  after: string
  enabled: true
  cwd?: string
} & (
  | { goal: 'test' | 'analysis'; origin: string; review?: Review }
  | { goal: 'production' | 'follow'; origin?: never; review?: never }
)
export const isObserver = (goal: unknown) => goal === 'production' || goal === 'follow'
const validId = (x: unknown): x is string => typeof x === 'string' && /^[a-zA-Z0-9_-]{1,80}$/.test(x)
// Keep the executor in the address. Route comparisons must distinguish two
// native sessions even if their clients happen to issue the same UUID.
const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i
export function sessionAddress(value: unknown): value is string {
  return (
    typeof value === 'string' &&
    uuid.test(value.startsWith('session-') ? value.slice('session-'.length) : value)
  )
}
export function bindings(file = process.env.PMC_RUNNERS): Binding[] {
  if (!file) return []
  if (!isAbsolute(file)) throw Error('PMC_RUNNERS 应为本机授权文件的绝对路径')
  let raw
  try {
    raw = JSON.parse(readFileSync(file, 'utf8'))
  } catch {
    throw Error('无法读取本机授权文件')
  }
  if (Array.isArray(raw?.projects) && raw.bindings === undefined) return []
  if (!Array.isArray(raw?.bindings)) throw Error('授权文件缺少 bindings')
  const chosen: Binding[] = []
  for (const b of raw.bindings) {
    if (b?.enabled === false) continue
    if (isObserver(b?.goal) && (b.origin !== undefined || b.review !== undefined))
      throw Error('上线后核查只绑定本项与原会话，请勿混用评审来源')
    if (b?.review) {
      const { source, host, project, number } = b.review
      if (
        !['gitlab', 'gerrit'].includes(source) ||
        typeof host !== 'string' ||
        !host.trim() ||
        !String(project ?? '').trim() ||
        !/^\d+$/.test(String(number))
      )
        throw Error('检查评审来源的实例、项目与编号')
      const origin = reviewOrigin(b.review)
      if (b.origin !== undefined && b.origin !== origin) throw Error('评审来源与绑定标识不一致')
      b.origin = origin
    }
    if (
      b?.enabled !== true ||
      !validId(b.ref) ||
      typeof b.project !== 'string' ||
      !b.project.trim() ||
      !['test', 'analysis', 'production', 'follow'].includes(b.goal) ||
      !sessionAddress(b.session) ||
      (!isObserver(b.goal) &&
        (typeof b.origin !== 'string' || !/^(gitlab|gerrit)_[a-f0-9]{64}$/.test(b.origin))) ||
      typeof b.after !== 'string' ||
      !/^\d{4}-\d\d-\d\dT\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d)$/.test(b.after) ||
      !Number.isFinite(Date.parse(b.after)) ||
      (b.cwd !== undefined && (typeof b.cwd !== 'string' || !isAbsolute(b.cwd)))
    ) {
      throw Error('授权项无效。请核对项目、范围、评审来源、会话 UUID 与起始时间')
    }
    if (chosen.some((x) => x.ref === b.ref || (b.origin && x.origin === b.origin)))
      throw Error('同一评审来源或事项不能被分配两次')
    chosen.push(b)
  }
  return chosen
}
export type ProjectBinding = { project: string; session: string; cwd?: string; investigateAfter?: string }

export function projectBindings(file = process.env.PMC_RUNNERS): ProjectBinding[] {
  if (!file) return []
  if (!isAbsolute(file)) throw Error('PMC_RUNNERS 需要绝对路径')
  let data: unknown
  try {
    data = JSON.parse(readFileSync(file, 'utf8'))
  } catch {
    throw Error('无法读取项目会话配置')
  }
  if (!object(data)) throw Error('项目会话配置需要 JSON 对象')
  if (data.projects === undefined) return []
  if (!Array.isArray(data.projects)) throw Error('projects 需要项目列表')
  const bindings: ProjectBinding[] = []
  for (const row of data.projects) {
    if (object(row) && row.enabled === false) continue
    if (
      !object(row) ||
      (row.enabled !== undefined && row.enabled !== true) ||
      typeof row.project !== 'string' ||
      !row.project.trim() ||
      /[\0\r\n]/.test(row.project) ||
      !sessionAddress(row.session) ||
      (row.cwd !== undefined && (typeof row.cwd !== 'string' || !isAbsolute(row.cwd) || row.cwd.includes('\0')))
    ) {
      throw Error('请核对项目名、会话 UUID 和工作目录')
    }
    const { project, session, cwd, investigateAfter } = row
    if (
      investigateAfter !== undefined &&
      (typeof investigateAfter !== 'string' ||
        !/(Z|[+-]\d\d:\d\d)$/.test(investigateAfter) ||
        !Number.isFinite(Date.parse(investigateAfter)))
    ) {
      throw Error('自动核查需要含时区的起始时间')
    }
    if (bindings.some((b) => b.project === project || b.session.toLowerCase() === session.toLowerCase())) {
      throw Error('项目和主会话需要一一对应')
    }
    bindings.push({
      project,
      session,
      ...(cwd ? { cwd } : {}),
      ...(investigateAfter ? { investigateAfter } : {}),
    })
  }
  return bindings
}

export type LinkUpdate = {
  version: string
  project: string
  ref?: string
  cwd?: string
  session?: string
  investigate?: boolean
  review?: Review
  remove?: boolean
}
type Config = { projects?: Record<string, unknown>[]; bindings?: Record<string, unknown>[] }
function current(path: string) {
  if (path === ':memory:') throw Error('内存库不能保存会话绑定')
  const file = process.env.PMC_RUNNERS || resolve(path) + '.runners.json'
  if (!isAbsolute(file)) throw Error('请使用绝对路径指定 PMC_RUNNERS')
  const content = existsSync(file) ? readFileSync(file, 'utf8') : ''
  const version = createHash('sha256').update(content).digest('hex')
  return { file, content, version }
}
export function loadLinks(path: string) {
  const { version, content, file } = current(path)
  const projects = content ? projectBindings(file) : []
  const reviews = content ? bindings(file) : []
  return { version, projects, reviews }
}

type Row = Record<string, unknown>
const object = (value: unknown): value is Row =>
  value !== null && typeof value === 'object' && !Array.isArray(value)

function destination(project: string, input: Row) {
  const session = typeof input.session === 'string' ? input.session.trim() : ''
  if (!sessionAddress(session)) throw Error('请填写 Codex 会话 UUID 或 DSH 的 session-UUID')
  const cwd = typeof input.cwd === 'string' ? input.cwd.trim() : ''
  if (
    (input.cwd !== undefined && typeof input.cwd !== 'string') ||
    (cwd && (!isAbsolute(cwd) || !existsSync(cwd) || !statSync(cwd).isDirectory()))
  )
    throw Error('请填写主机上存在的项目绝对目录')
  return { project, session, ...(cwd ? { cwd } : {}), enabled: true }
}

function reviewOf(value: unknown): Review {
  if (!object(value)) throw Error('请填写原评审的来源、项目和编号')
  const { source, host, project, number } = value
  const positive = (v: unknown) =>
    (typeof v === 'string' || Number.isSafeInteger(v)) && /^[1-9]\d*$/.test(String(v))
  if (
    (source !== 'gitlab' && source !== 'gerrit') ||
    typeof host !== 'string' ||
    !/^[\p{L}\p{N}._:-]{1,160}$/u.test(host) ||
    !(source === 'gitlab' ? positive(project) : typeof project === 'string' && project.trim()) ||
    !positive(number)
  )
    throw Error('请核对实例名、源项目及评审编号。GitLab 使用数字项目 ID')
  return { source, host, project: String(project), number: String(number) }
}

function targetFor(db: Snapshot, project: string, ref: string) {
  const target = db.work.find((w) => w.id === ref && w.project === project)
  if (!target || !['analysis', 'test', 'production', 'follow'].includes(target.goal))
    throw Error('请选择本项目的评审或上线观察事项')
  return target
}

function workLink(target: ReturnType<typeof targetFor>, input: Row, after: string) {
  const entry = { ...destination(target.project, input), ref: target.id, goal: target.goal, after }
  if (isObserver(target.goal)) {
    if (input.review !== undefined) throw Error('上线后核查无需评审来源')
    return entry
  }
  return { ...entry, review: reviewOf(input.review) }
}

// Desktop edits and bulk imports use the same compare-and-replace operation.
// Serialize the final version check and rename across independent CLI processes.
function save(path: string, base: ReturnType<typeof current>, cfg: Config) {
  const { file, version } = base
  const temp = file + '.' + randomUUID() + '.new'
  const lock = file + '.lock'
  try {
    writeFileSync(temp, JSON.stringify(cfg, null, 2) + '\n', { flag: 'wx', mode: 0o600 })
    projectBindings(temp)
    bindings(temp)
    try {
      writeFileSync(lock, '', { flag: 'wx', mode: 0o600 })
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code === 'EEXIST') throw new RevisionConflict()
      throw err
    }
    try {
      if (current(path).version !== version) throw new RevisionConflict()
      renameSync(temp, file)
    } finally {
      unlinkSync(lock)
    }
  } finally {
    if (existsSync(temp)) unlinkSync(temp)
  }
  process.env.PMC_RUNNERS = file
}

export function changeLink(path: string, db: Snapshot, body: LinkUpdate) {
  const base = current(path)
  if (body.version !== base.version) throw new RevisionConflict()
  const { project, ref, remove } = body
  if (!db.projects.some((p) => p.name === project)) throw Error('请先登记项目')
  const target = ref === undefined ? null : targetFor(db, project, ref)
  if (target && !remove && replay(db).items.find((i) => i.id === ref)?.stopKind)
    throw Error('本项已经叫停，不能重新接入')
  const cfg: Config = base.content ? JSON.parse(base.content) : {}
  const column = ref === undefined ? 'projects' : 'bindings'
  const prior = cfg[column] || []
  if (!Array.isArray(prior)) throw Error('请先检查本机的会话配置')
  const matches = (row: Row) => (ref === undefined ? row.project === project : row.ref === ref)
  const rows = prior.filter((row) => !matches(row))
  const old = prior.find(matches)
  if (!remove) {
    const now = new Date().toISOString()
    if (target) {
      const next = workLink(target, body, now)
      const key = 'review' in next ? reviewOrigin(next.review) : undefined
      const priorBinding = old && bindings(base.file).find((b) => b.ref === ref)
      // Opening the connection editor and saving without any change cannot
      // move the delegation start past a deployment already being handled.
      if (
        priorBinding &&
        priorBinding.project === next.project &&
        priorBinding.goal === next.goal &&
        priorBinding.session.toLowerCase() === next.session.toLowerCase() &&
        priorBinding.cwd === next.cwd &&
        priorBinding.origin === key
      ) {
        if (current(path).version !== base.version) throw new RevisionConflict()
        return { connected: true }
      }
      rows.push(next)
    } else {
      const entry = destination(project, body)
      const since = (old?.session === entry.session && old?.enabled !== false && old?.investigateAfter) || now
      rows.push({ ...entry, ...(body.investigate ? { investigateAfter: since } : {}) })
    }
  }
  cfg[column] = rows
  save(path, base, cfg)
  return { connected: !remove }
}

type Decision = { ref: string; state: 'added' | 'wouldAdd' | 'unchanged' | 'skipped'; reason?: string }

// An import adds only explicitly confirmed destinations. It never replaces a
// previous assignment, binds a project manager or resumes historical work.
export function connectExisting(path: string, db: Snapshot, value: unknown, passive = false) {
  if (
    !object(value) ||
    typeof value.project !== 'string' ||
    !Array.isArray(value.items) ||
    Object.keys(value).some((key) => key !== 'project' && key !== 'items')
  )
    throw Error('请提供一个项目 project 和对应的连接数组 items')
  const { project } = value
  if (!db.projects.some((p) => p.name === project)) throw Error('请先登记项目')
  const base = current(path)
  const cfg: Config = base.content ? JSON.parse(base.content) : {}
  const known = base.content ? bindings(base.file) : []
  if (base.content) projectBindings(base.file)
  const stopped = new Set(
    replay(db)
      .items.filter((i) => i.stopKind)
      .map((i) => i.id),
  )
  const now = new Date().toISOString()
  const plans = value.items.map((input) => {
    const ref = object(input) && typeof input.ref === 'string' ? input.ref : ''
    try {
      if (!object(input) || !ref) throw Error('缺少事项编号 ref')
      if (Object.keys(input).some((key) => !['ref', 'session', 'cwd', 'review'].includes(key)))
        throw Error('仅接受 ref、session、cwd 和 review，不能指定生效时间或修改范围')
      const target = targetFor(db, project, ref)
      if (stopped.has(ref)) throw Error('事项已经叫停')
      if (cfg.bindings?.some((b) => b.ref === ref && b.enabled === false)) throw Error('已有连接被禁用')
      const row = workLink(target, input, now)
      const review = 'review' in row ? row.review : undefined
      const origin = review && reviewOrigin(review)
      const old = known.find((b) => b.ref === ref)
      if (
        old &&
        (old.project !== project ||
          old.goal !== row.goal ||
          old.origin !== origin ||
          old.session.toLowerCase() !== row.session.toLowerCase() ||
          old.cwd !== row.cwd)
      )
        throw Error('已有不同连接，原连接保留')
      if (origin && known.some((b) => b.origin === origin && b.ref !== ref))
        throw Error('该评审来源已绑定其他事项')
      return { ref, row, origin, existing: !!old }
    } catch (err) {
      return { ref, reason: err instanceof Error ? err.message : '请核对本项连接' }
    }
  })
  const added = new Set<string>()
  const items: Decision[] = plans.map(({ ref, row, origin, existing, reason }) => {
    if (!row) return { ref, state: 'skipped', reason }
    if (existing) return { ref, state: 'unchanged' }
    // Do not pick a winner based on input order if new assignments disagree.
    if (
      plans.some(
        (p) =>
          p.row &&
          p.ref === ref &&
          (p.origin !== origin ||
            p.row.session.toLowerCase() !== row.session.toLowerCase() ||
            p.row.cwd !== row.cwd),
      )
    )
      return { ref, state: 'skipped', reason: '同一事项指定了不同连接' }
    if (origin && plans.some((p) => p.origin === origin && p.ref !== ref))
      return { ref, state: 'skipped', reason: '多个事项使用同一评审来源' }
    if (added.has(ref)) return { ref, state: 'unchanged' }
    added.add(ref)
    ;(cfg.bindings ??= []).push(row)
    return { ref, state: passive ? 'wouldAdd' : 'added' }
  })
  if (!passive && added.size) save(path, base, cfg)
  else if (current(path).version !== base.version) throw new RevisionConflict()
  return {
    project,
    passive,
    added: passive ? 0 : added.size,
    wouldAdd: passive ? added.size : 0,
    unchanged: items.filter((i) => i.state === 'unchanged').length,
    skipped: items.filter((i) => i.state === 'skipped').length,
    items,
  }
}
