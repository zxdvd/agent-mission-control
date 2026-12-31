// Pure replay. Only source events can establish a receipt. No timers, network or I/O.
import { updateReview, invalidateOffer, type ReviewUpdate, type Cursor, type Handoff } from './handoff.mjs'
import { held, type RoutineState } from './routines.mjs'
export const labels = {
  risk: '需留意',
  ask: '等你决定',
  gap: '待核对',
  go: '可接续',
  active: '已接手',
  wait: '等条件',
  done: '有结果',
  stop: '已停或撤回',
  idle: '仅作背景',
} as const
export const names = {
  delivery: '原会话投递进度',
  joined: '合并核查同一工单',
  started: '原会话已接手',
  comment: '收到新评论',
  review: '评审平台状态',
  rework: '原会话已接手修改',
  resolved: '评论已有处理结果',
  revision: '候选构建更新',
  ci: 'CI 结果',
  stage: '测试环境部署结果',
  test: '目标环境实测结果',
  withdraw: '撤回实测结论',
  decline: '决定本次不发',
  approve: '收到本批放行决定',
  revoke: '撤回本次授权',
  scheduled: '原调度已登记',
  routine: '长期委托约定',
  output: '关联产出',
  run: '原调度运行结果',
  released: '生产实际部署',
  deployed: '核实外部生产部署',
  sample: '收到生产观察',
  recheck: '登记复验起点',
  stop: '本地已要求停止',
  stopped: '原端已确认停止',
  listening: '原端已登记跟进',
  offline: '原跟进失联',
  question: '需要一次取舍',
  answer: '收到决定',
  receipt: '原端确认接手',
  result: '收到结果',
} as const
export type Status = keyof typeof labels
export type Kind = keyof typeof names
type Identity = { id: string; project: string; title: string; owner: string; evidenceUrl?: string }
export type Work = Identity &
  (
    | { goal: 'task'; exploreUntil?: string }
    | { goal: 'analysis' | 'follow' | 'schedule' | 'background' }
    | { goal: 'test'; env: string }
    | { goal: 'production'; env: string; windows?: number }
    | { goal: 'watch'; rev: string; windows?: number }
    | { goal: 'shared'; parties: string[] }
  )
export type Batch = Identity & { items: string[]; closeAt: string }
type Definition = Work | (Batch & { goal: 'batch' })
export type Goal = Definition['goal']
type Builds = Record<string, string>

// Each payload type carries its own mandatory proof fields.
type Ticket = { system: string; id: string }
type PlanTimes = { startAt: string; due?: string } | { startAt?: undefined; due: string }
export type QueueResult = 'queued' | 'unknown' | 'resume_failed'
const resumeIssue = '已入队，但原会话未能恢复'
const resumeNext = '用同一账号核对主机上的 Codex 服务和原会话队列，不重复发送'
type ProofStep = 'ci' | 'stage' | 'test'
type Proof = { rev: string; origin?: string; result: 'ok' | 'failed' }
const proofName = { ci: 'CI', stage: '测试环境部署', test: '目标环境实测' }
type Payloads = {
  joined: { for: string; from: string }
  started: { note: string; for?: string }
  delivery: { for: string; party?: string; state: 'claimed' | QueueResult }
  comment: { note: string; origin?: string }
  review: ReviewUpdate
  rework: { for: string; patch: string; origin: string; note: string }
  resolved: { for: string; rev?: string; patch?: string; origin?: string }
  revision: { rev: string; origin?: string }
  ci: Proof
  stage: Proof & { env: string }
  test: Proof & { env: string }
  withdraw: { rev: string }
  approve: { builds: Builds; until: string }
  decline: object
  revoke: { for: string }
  scheduled: PlanTimes
  routine:
    | { action: 'describe'; cadence: string; source?: string }
    | { action: 'pause' }
    | { action: 'resume'; for: string }
    | { action: 'external'; state: 'enabled' | 'paused' }
  output: { artifact: 'cr' | 'mr' | 'report' | 'issue' | 'other'; item?: string; note: string }
  run: {
    for: string
    result: 'ok' | 'failed'
    retryOf?: string
    ticket?: Ticket
    observed?: { scheduledAt: string; startedAt: string }
  }
  released: { builds: Builds }
  deployed: {
    change: string
    rev: string
    env: 'production'
    windows: number
    evidenceUrl: string
    note: string
  }
  recheck: { for: string; rev: string; note: string }
  sample: {
    ticket?: Ticket
    rev: string
    env: string
    window: string
    requests: number
    complete: boolean
    result: 'ok' | 'issue'
  }
  stop: { note: string; for?: string; scope?: 'verification' }
  stopped: { for: string }
  listening: { checkAt?: string }
  offline: object
  question: {
    for?: string
    note: string
    until?: string
    fallback: string
    urgent?: boolean
    options?: string[]
    recommended?: string
  }
  answer: { for: string; note: string }
  receipt: { for: string; party: string; note: string }
  result: { note: string; for?: string }
}
type EventOf<K extends Kind> = {
  id: string
  ref: string
  kind: K
  at: string
  seenAt?: string
  evidenceUrl?: string
  note?: string
} & Payloads[K]
export type EngineEvent = { [K in Kind]: EventOf<K> }[Kind]
export type ReplayInput = { schema: 1; asOf: string; work: Work[]; batches?: Batch[]; events: EngineEvent[] }
export type ReplayItem = Identity & {
  kind: Goal
  parent: string | null
  related: string[]
  trail: string[]
  status: Status
  detail: string
  next: string
  urgent?: boolean
  missing?: string[]
  checkpoint?: string
  review?: Handoff
  rework?: { for: string; patch: string }
  failedStep?: ProofStep
  coverage?: string
  incident?: string
  otherIncidents?: string[]
  releaseCheck?: string
  routine?: RoutineState
  nextPlan?: { id: string } & PlanTimes
  inFlightPlans?: string[]
  overduePlan?: { id: string; due: string }
  reviewOnly?: 'requested' | 'confirmed'
  lastEvidenceAt?: string
  silentDays?: number
  exploreUntil?: string
  pendingReviews?: number
  taskCheck?: { id: string; at: string; delivery?: Payloads['delivery']['state']; armed?: boolean }
  deployed?: string
  stopNotice?: Payloads['delivery']['state']
  parties?: string[]
  stopKind?: 'requested' | 'confirmed' | 'authorization'
}
export type TimelineRow = EngineEvent & { seenAt: string; reason: string }
// A receipt shared by a batch and one supplied by an outside release
// owner are distinct. Both must identify this exact item and deployed build.
export function deploymentFor(e: TimelineRow, item: ReplayItem) {
  if (e.reason || !item.deployed) return false
  return item.kind === 'follow'
    ? e.kind === 'deployed' && e.ref === item.id && e.rev === item.deployed
    : item.kind === 'production' &&
        e.kind === 'released' &&
        e.ref === item.parent &&
        e.builds[item.id] === item.deployed
}
export type ReplayStats = Record<Status, number> & {
  work: number
  batches: number
  authorReviews: number
  projects: number
  visible: number
  distinct: number
  duplicates: number
  ignored: number
}
export type ReplayResult = { asOf: string; stats: ReplayStats; items: ReplayItem[]; timeline: TimelineRow[] }

const allowed: Record<Goal, readonly Kind[]> = {
  task: ['started', 'result', 'delivery', 'routine', 'output'],
  analysis: ['comment', 'resolved', 'delivery', 'review'],
  test: [
    'comment',
    'review',
    'rework',
    'resolved',
    'revision',
    'ci',
    'stage',
    'test',
    'withdraw',
    'delivery',
    'result',
    'question',
    'answer',
    'receipt',
  ],
  production: [
    'comment',
    'resolved',
    'revision',
    'ci',
    'stage',
    'test',
    'withdraw',
    'sample',
    'recheck',
    'delivery',
    'result',
    'joined',
  ],
  watch: ['sample', 'delivery', 'result', 'recheck', 'joined'],
  shared: ['question', 'answer', 'receipt', 'delivery'],
  follow: ['result', 'comment', 'deployed', 'sample', 'recheck', 'delivery', 'joined'],
  background: [],
  batch: ['approve', 'released', 'revoke', 'decline'],
  schedule: ['scheduled', 'run', 'delivery', 'result', 'joined', 'routine', 'output'],
}
const common: readonly Kind[] = ['stop', 'stopped', 'offline', 'listening', 'started']
function fail(message: string): never {
  throw new Error(message)
}
function object(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}
function has<T extends object>(obj: T, k: unknown): k is Extract<keyof T, string> {
  return typeof k === 'string' && Object.hasOwn(obj, k)
}
function str(value: unknown, field: string): string {
  return typeof value === 'string' && value.trim().length && value.length <= 400
    ? value
    : fail('请检查字段 ' + field)
}
function key(value: unknown, field: string): string {
  const s = str(value, field)
  return /^[a-zA-Z0-9_-]{1,80}$/.test(s) ? s : fail(field + ' 只接受字母、数字、下划线和短横线')
}
function ts(value: unknown): number {
  if (
    typeof value !== 'string' ||
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d(:\d\d(\.\d{1,3})?)?(Z|[+-]\d\d:\d\d)$/.test(value) ||
    !Number.isFinite(Date.parse(value))
  )
    fail('时间需要日期和时区，例如 2026-12-21T08:00:00+08:00')
  return Date.parse(value)
}
export { ts as parseInstant }
function canonical(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(canonical)
  if (object(v))
    return Object.fromEntries(
      Object.keys(v)
        .sort()
        .map((k) => [k, canonical(v[k])]),
    )
  return v
}
function same(a: unknown, b: unknown): boolean {
  return JSON.stringify(canonical(a)) === JSON.stringify(canonical(b))
}
function validateLink(value: unknown) {
  if (value === undefined) return
  const url = typeof value === 'string' && value.length <= 2048 && URL.parse(value)
  if (!url || !['http:', 'https:'].includes(url.protocol) || url.username || url.password)
    fail('evidenceUrl 请填写不带账号和密码的 HTTP 或 HTTPS 链接')
}
function validateReview(e: Record<string, unknown>) {
  const origin = str(e.origin, 'origin')
  if (!/^(gitlab|gerrit)_[a-f0-9]{64}$/.test(origin)) fail('请使用当前评审的来源标识 origin')
  const patch = str(e.patch, 'patch')
  if (origin.startsWith('gerrit_') && !/^PS[1-9]\d{0,9}$/.test(patch)) fail('Gerrit 版本须为 PS 加编号')
  if (origin.startsWith('gitlab_') && !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(patch))
    fail('GitLab 版本须为完整提交号')
  if (e.signal !== 'evidence' && ('missing' in e || 'eligibleAt' in e))
    fail('只有补证能登记缺失讨论和原端执行时间')
  const platform = ['open', 'votes', 'offer', 'reviewed', 'closed', 'authored', 'hold']
  if (e.signal === 'patch' || e.signal === 'checks') {
    if ([...platform, 'handled'].some((k) => k in e)) fail('换版和分项通知不能代替平台快照')
    str(e.note, 'note')
    return
  }
  if (e.signal !== 'snapshot' && e.signal !== 'evidence') fail('未知评审信号')
  const link = (value: unknown) => {
    if (!value) fail('缺少可核查的 evidenceUrl')
    validateLink(value)
  }
  link(e.evidenceUrl)
  const ids = new Set<string>()
  const discussion = (id: unknown) => {
    const value = str(id, 'discussion')
    if (ids.has(value)) fail('同一讨论不能重复或同时标为已处理和未解决')
    ids.add(value)
  }
  if (e.signal === 'snapshot') {
    if (!Array.isArray(e.open)) fail('须明确读回未解决的讨论 open')
    for (const id of e.open) discussion(id)
  } else {
    str(e.note, 'note')
    if (platform.some((k) => k in e)) fail('补证不能代替平台快照')
    if (e.missing !== undefined) {
      if (!Array.isArray(e.missing)) fail('请列出缺少处理依据的讨论')
      for (const id of e.missing) discussion(id)
    }
    if (e.eligibleAt !== undefined) {
      if (!ids.size) fail('外部补证安排要列明对应的讨论')
      ts(e.eligibleAt)
    }
    if (!ids.size && !(Array.isArray(e.handled) && e.handled.length)) fail('补证需指向具体讨论')
  }
  if (e.handled !== undefined) {
    if (!Array.isArray(e.handled)) fail('请逐条列出处理依据')
    for (const d of e.handled) {
      if (!object(d) || !['changed', 'declined', 'needs_decision'].includes(str(d.outcome, 'outcome')))
        fail('处理依据需要 changed、declined 或 needs_decision')
      discussion(d.id)
      str(d.note, 'note')
      link(d.evidenceUrl)
    }
  }
  if (e.offer !== undefined) {
    if (!object(e.offer)) fail('请核对递交评审的内容')
    for (const field of ['why', 'change', 'tests', 'risk', 'suggestion']) str(e.offer[field], field)
  }
  if (e.reviewed != null) {
    if (!object(e.reviewed)) fail('作者评审需要确切版本和凭据')
    str(e.reviewed.patch, 'patch')
    link(e.reviewed.evidenceUrl)
  }
  if (e.votes !== undefined) {
    if (!Array.isArray(e.votes)) fail('请逐项给出当前投票')
    for (const vote of e.votes) str(vote, 'votes')
  }
  if (e.hold !== undefined) str(e.hold, 'hold')
  if (e.authored !== undefined && typeof e.authored !== 'boolean') fail('authored 应为布尔值')
  if (e.closed !== undefined && typeof e.closed !== 'boolean') fail('closed 应为布尔值')
}
function checkDefinition(d: unknown): asserts d is Definition {
  if (!object(d) || !has(allowed, d.goal)) fail('未知委托类型')
  key(d.id, 'id')
  validateLink(d.evidenceUrl)
  if (d.exploreUntil !== undefined) {
    if (d.goal !== 'task') fail('只有一般委托可以明确允许持续改进')
    str(d.exploreUntil, 'exploreUntil')
  }
  for (const f of ['project', 'title', 'owner']) str(d[f], f)
  if (d.goal === 'production' || d.goal === 'test') str(d.env, 'env')
  if (d.goal === 'watch') str(d.rev, 'rev')
  if (
    (d.goal === 'production' || d.goal === 'watch') &&
    d.windows !== undefined &&
    (typeof d.windows !== 'number' || !Number.isInteger(d.windows) || d.windows < 1)
  )
    fail('windows 应为正整数')
  if (d.goal === 'shared') {
    if (!Array.isArray(d.parties) || !d.parties.length || new Set(d.parties).size !== d.parties.length)
      fail('需要各接收方')
    for (const party of d.parties) str(party, 'party')
  }
  if (d.goal === 'batch') {
    ts(d.closeAt)
    if (!Array.isArray(d.items) || !d.items.length) fail('批次不能为空')
    for (const item of d.items) key(item, 'items')
  }
}
function validateEvent(e: Record<string, unknown>, def: Definition): asserts e is EngineEvent {
  const { kind } = e
  key(e.id, 'event.id')
  validateLink(e.evidenceUrl)
  if (
    !has(names, kind) ||
    !(
      allowed[def.goal].includes(kind) ||
      (def.goal !== 'batch' && def.goal !== 'background' && common.includes(kind))
    )
  )
    fail('事件与委托不匹配')
  if (kind === 'recheck') {
    key(e.for, 'for')
    str(e.note, 'note')
  }
  if (kind === 'deployed') {
    str(e.change, 'change')
    str(e.rev, 'rev')
    str(e.note, 'note')
    if (e.env !== 'production' || !e.evidenceUrl)
      fail('外部部署需要实际生产环境 env=production 和本项变更已上线的凭据 evidenceUrl')
    if (typeof e.windows !== 'number' || !Number.isSafeInteger(e.windows) || e.windows < 1)
      fail('请按原约定填写生产观察时段数 windows 正整数')
    const fields = [
      'id',
      'ref',
      'kind',
      'at',
      'seenAt',
      'note',
      'evidenceUrl',
      'rev',
      'env',
      'change',
      'windows',
    ]
    const extra = Object.keys(e).find((field) => !fields.includes(field))
    if (extra !== undefined) fail('已核实的部署凭据不接受字段 ' + extra)
  }
  if (['ci', 'stage', 'test', 'revision', 'withdraw', 'sample', 'recheck'].includes(kind)) str(e.rev, 'rev')
  if (['stage', 'test', 'sample'].includes(kind)) str(e.env, 'env')
  if (kind === 'ci' || kind === 'stage' || kind === 'test') {
    // An event kind identifies the step, never its outcome.
    if (!Object.hasOwn(e, 'result') || (e.result !== 'ok' && e.result !== 'failed'))
      fail('验证结果必须明确填写 result 为 ok 或 failed')
    const fields = ['id', 'ref', 'kind', 'at', 'seenAt', 'evidenceUrl', 'note', 'rev', 'origin', 'result']
    if (kind !== 'ci') fields.push('env')
    const extra = Object.keys(e).find((field) => !fields.includes(field))
    if (extra !== undefined) fail('验证凭据不接受字段 ' + extra + '，结果请只填 result')
  }
  if (
    e.note !== undefined ||
    ['comment', 'question', 'answer', 'result', 'receipt', 'stop', 'started'].includes(kind)
  )
    str(e.note, 'note')
  if (
    ['resolved', 'stopped', 'answer', 'receipt', 'revoke', 'run', 'delivery'].includes(kind) ||
    (kind === 'result' && ['schedule', 'watch', 'production', 'test'].includes(def.goal)) ||
    (kind === 'started' && e.for !== undefined)
  )
    key(e.for, 'for')
  if (
    kind === 'delivery' &&
    !['claimed', 'queued', 'resume_failed', 'unknown'].includes(str(e.state, 'state'))
  )
    fail('投递进度应为 claimed、queued、resume_failed 或 unknown')
  if (['comment', 'resolved', 'revision', 'ci', 'stage', 'test'].includes(kind) && e.origin !== undefined)
    str(e.origin, 'origin')
  if (kind === 'resolved' && e.rev !== undefined) str(e.rev, 'rev')
  if (kind === 'resolved' && e.patch !== undefined) str(e.patch, 'patch')
  if (kind === 'rework') {
    key(e.for, 'for')
    str(e.patch, 'patch')
    str(e.origin, 'origin')
    str(e.note, 'note')
  }
  if (kind === 'review') {
    validateReview(e)
    if (def.goal === 'analysis' && e.offer && e.authored !== true)
      fail('只读分析也可能涉及他人的改动，送审时须明确确认本人产出 authored=true')
  }
  if (
    kind === 'stop' &&
    e.scope !== undefined &&
    (def.goal !== 'test' || e.scope !== 'verification' || e.for !== undefined)
  )
    fail('仅跟到实测的评审可以单独停止验证')
  if (kind === 'approve' || (kind === 'question' && (def.goal === 'shared' || e.until !== undefined)))
    ts(e.until)
  if (kind === 'question') {
    if (def.goal === 'test') {
      key(e.for, 'for')
      if (!Array.isArray(e.options) || e.options.length < 2 || !e.recommended)
        fail('评审取舍需给出选项和建议')
    }
    str(e.fallback, 'fallback')
    if (e.options !== undefined) {
      if (!Array.isArray(e.options) || !e.options.length || new Set(e.options).size !== e.options.length)
        fail('请给出不重复的候选答复')
      for (const option of e.options) str(option, 'option')
    }
    if (e.recommended !== undefined && (!Array.isArray(e.options) || !e.options.includes(e.recommended)))
      fail('建议需对应候选答复')
    if (e.urgent !== undefined && typeof e.urgent !== 'boolean') fail('urgent 必须是布尔值')
  }
  if (kind === 'delivery' && def.goal === 'shared' && !def.parties.includes(str(e.party, 'party')))
    throw Error('投递对象不在本次决定的接收方中')
  if (
    kind === 'receipt' &&
    !(def.goal === 'test'
      ? e.party === def.project
      : def.goal === 'shared' && def.parties.includes(str(e.party, 'party')))
  )
    fail('未知接收方')
  if (kind === 'routine') {
    if (e.action === 'describe') {
      str(e.cadence, 'cadence')
      if (e.source !== undefined) str(e.source, 'source')
    } else if (e.action === 'resume') key(e.for, 'for')
    else if (e.action === 'external') {
      if (e.state !== 'enabled' && e.state !== 'paused') fail('请填写原端实际状态 enabled 或 paused')
    } else if (e.action !== 'pause') fail('未知长期委托操作')
  }
  if (kind === 'output') {
    str(e.note, 'note')
    if (!['cr', 'mr', 'report', 'issue', 'other'].includes(str(e.artifact, 'artifact'))) fail('未知产出类型')
    if (e.item !== undefined) key(e.item, 'item')
    if (!e.item && !e.evidenceUrl) fail('产出需关联具体事项或提供原始链接')
  }
  if (kind === 'scheduled') {
    if (e.startAt === undefined && e.due === undefined)
      fail('定时登记需要约定启动时间 startAt 或最晚回执时间 due')
    const registered = ts(e.at)
    const start = e.startAt === undefined ? registered : ts(e.startAt)
    if (start < registered) fail('定时登记不能晚于约定启动时间')
    if (e.due !== undefined && ts(e.due) < start) fail('最晚回执时间不能早于登记或约定启动时间')
  }
  if (kind === 'listening' && e.checkAt !== undefined) {
    if (def.goal !== 'task' || e.id === e.ref) fail('单次复查仅供一般委托使用，等待编号须独立')
    str(e.note, 'note')
    if (ts(e.checkAt) <= ts(e.at)) fail('单次复查须晚于登记时间')
  }
  if (kind === 'stop' && e.for !== undefined) {
    if (def.goal !== 'schedule') fail('只有原定时可以指定单次停止')
    key(e.for, 'for')
  }
  if (kind === 'joined') {
    key(e.for, 'for')
    key(e.from, 'from')
  }
  if ((kind === 'run' || kind === 'sample') && e.ticket !== undefined) {
    if (!object(e.ticket)) fail('工单需要来源和编号')
    str(e.ticket.system, 'ticket.system')
    str(e.ticket.id, 'ticket.id')
  }
  if (kind === 'run' && e.retryOf !== undefined) key(e.retryOf, 'retryOf')
  if (kind === 'run' && e.result !== 'ok' && e.result !== 'failed') fail('定时结果应为 ok 或 failed')
  if (kind === 'run' && e.observed !== undefined) {
    if (!object(e.observed) || e.for === e.id) fail('外部回执需要独立的轮次编号和原始时间')
    const { scheduledAt, startedAt } = e.observed
    if (ts(scheduledAt) > ts(startedAt) || ts(startedAt) > ts(e.at))
      fail('请核对外部轮次的计划、实际启动和结束时间')
  }
  if (kind === 'sample') {
    if (
      typeof e.requests !== 'number' ||
      !Number.isSafeInteger(e.requests) ||
      e.requests < 0 ||
      typeof e.complete !== 'boolean' ||
      (e.result !== 'ok' && e.result !== 'issue')
    )
      fail('观察需要 requests、complete 和 result')
    key(e.window, 'window')
  }
  if (kind === 'approve' || kind === 'released') {
    if (!object(e.builds) || !Object.keys(e.builds).length) fail('缺少实际构建清单')
    for (const [id, rev] of Object.entries(e.builds)) {
      key(id, 'builds')
      str(rev, 'rev')
    }
  }
}

interface Schedule {
  plan: { id: string } & PlanTimes
  delivery?: Payloads['delivery']['state']
  started?: string
  run?: EventOf<'run'>
  extraRun?: boolean
  incident?: string
  stop?: string
  stopped?: boolean
}
const planDelivery = {
  claimed: '已占位，尚未确认投递',
  unknown: '投递结果未知，尚未确认接手',
  queued: '已入队，尚未确认接手',
  resume_failed: resumeIssue,
}
const deliveryOrder = { claimed: 0, unknown: 1, queued: 2, resume_failed: 3 }
function releasePlan(plan: Schedule) {
  delete plan.started
  delete plan.delivery
}
interface Incident {
  joined?: { ref: string; original: Incident }
  id: string
  seen: number
  delivery?: Payloads['delivery']['state']
  started?: string
  result?: EventOf<'result'>
}
interface State {
  routine?: RoutineState
  review?: Cursor
  rework?: EventOf<'rework'>
  // Undefined before the first identified event, null if the unbound
  // history combines sources. A valid binding filters conflicts at replay.
  reviewOrigin?: string | null
  open: Set<string>
  startedComments: Set<string>
  deliveries: Map<string, Payloads['delivery']['state']>
  accepted: Set<string>
  receipts: Set<string>
  decisionDeliveries: Map<string, Payloads['delivery']['state']>
  samples: Map<string, EventOf<'sample'>>
  rev: string | null
  ambiguousRevision?: boolean
  proofOrigin?: string
  ignore: number
  readySeen: number
  wired?: boolean
  listening?: EventOf<'listening'>
  conflictingWait?: boolean
  stopped?: boolean
  stop?: string
  verificationStop?: string
  stopNotice?: Payloads['delivery']['state']
  verifiedStop?: boolean
  started?: EventOf<'started'>
  result?: string
  closed?: boolean
  schedules: Map<string, Schedule>
  incidents: Map<string, Incident>
  afterStop?: 'started' | 'run'
  question?: EventOf<'question'>
  answer?: EventOf<'answer'>
  issue?: { id: string; seen: number }
  rechecking?: { note: string; result?: string }
  conflict?: boolean
  checkpoint?: { id: string; state?: Payloads['delivery']['state'] | 'started' }
  failure?: EventOf<ProofStep>
  ci?: boolean
  stage?: boolean
  test?: boolean
  withdrawn?: boolean
  allowed?: EventOf<'approve'>
  allowedSeen?: number
  lastApproval?: { at: number; builds: Builds; until: number; conflict?: boolean }
  revoked?: boolean
  shipped?: EventOf<'released'>
  external?: EventOf<'deployed'>
  disputedDeployment?: boolean
  authorized?: boolean
  deployed?: string
  after?: string
  lost?: string
}
type Observation = { e: EngineEvent; occurred: number; seen: number }
function emptyState(d: Definition): State {
  return {
    open: new Set(),
    startedComments: new Set(),
    deliveries: new Map(),
    accepted: new Set(),
    receipts: new Set(),
    decisionDeliveries: new Map(),
    samples: new Map(),
    schedules: new Map(),
    incidents: new Map(),
    rev: d.goal === 'watch' ? d.rev : null,
    ignore: 0,
    readySeen: 0,
  }
}
function ready(s: State): boolean {
  return Boolean(s.rev && s.ci && s.stage && s.test && !s.open.size && !s.stop)
}
function observationWindows(d: Definition, s: State) {
  return s.external?.windows ?? (((d.goal === 'watch' || d.goal === 'production') && d.windows) || 1)
}
function reviewQuestion(s: State) {
  const v = s.review?.view
  return v?.action === 'assess' && s.question && v.assessment?.questionId === s.question.id && !s.open.size
    ? s.question
    : undefined
}
function resetProof(s: State): void {
  s.ci = s.stage = s.test = s.withdrawn = false
  delete s.failure
  delete s.checkpoint
}

// Current connections can identify the intended source even when an unrelated
// CI receipt arrived first. Historical snapshots never borrow today's links.
type ReviewLink = { ref: string; project: string; goal: Goal; origin?: string }
export function replay(data: unknown, cutoff?: string, links: readonly ReviewLink[] = []): ReplayResult {
  if (
    !object(data) ||
    data.schema !== 1 ||
    !Array.isArray(data.work) ||
    !Array.isArray(data.events) ||
    (data.batches !== undefined && !Array.isArray(data.batches))
  )
    fail('需要 schema 1、work 和 events')
  const asOf = cutoff ?? str(data.asOf, 'asOf')
  const end = ts(asOf)
  const defs = new Map<string, Definition>()
  const groups = new Map<string, string>()
  const states = new Map<string, State>()
  const events = new Map<string, Observation>()
  const handoffs = new Set<string>()
  const history = new Map<string, string[]>()
  const projects = new Set<string>()
  const bound = new Map(links.filter((link) => link.origin).map((link) => [link.ref, link]))
  const batches: unknown[] = data.batches ?? []
  const defBy = (id: string) => defs.get(id) ?? fail('记录指向未知事项')
  const state = (id: string) => states.get(id) ?? fail('缺少事项状态')
  const trail = (id: string) => history.get(id) ?? fail('缺少事项记录')
  function register(d: Definition) {
    if (defs.has(d.id)) fail('事项 ID 重复')
    defs.set(d.id, d)
    states.set(d.id, emptyState(d))
    history.set(d.id, [])
  }
  for (const work of data.work as unknown[]) {
    checkDefinition(work)
    if (work.goal === 'batch') fail('发布批次须放在 batches 中')
    register(work)
    projects.add(work.project)
  }
  for (const raw of batches) {
    if (!object(raw)) fail('批次格式错误')
    const d: unknown = { ...raw, goal: 'batch' }
    checkDefinition(d)
    if (d.goal !== 'batch') fail('批次格式错误')
    register(d)
    for (const id of d.items) {
      if (groups.has(id) || defBy(id).goal !== 'production') fail('批次范围不明确')
      groups.set(id, d.id)
    }
  }
  for (const d of defs.values()) {
    if (d.goal === 'production' && !groups.has(d.id)) fail('每项生产委托需归属一个批次')
  }
  let duplicates = 0,
    visible = 0
  // Deduplicate only the observations visible at this cutoff.
  for (const raw of data.events as unknown[]) {
    if (!object(raw)) fail('事件格式错误')
    const { seenAt, ...e } = raw
    const occurred = ts(e.at),
      seen = seenAt === undefined ? occurred : ts(seenAt)
    if (seen < occurred) fail('seenAt 不能早于 at')
    if (seen > end) continue
    visible++
    validateEvent(e, defBy(key(e.ref, 'ref')))
    if (e.kind === 'run' && e.observed && seenAt === undefined) fail('外部回执需注明实际读取时间 seenAt')
    if (e.kind === 'output' && e.item && (e.item === e.ref || !defs.has(e.item)))
      fail('请关联另一件已登记的工作')
    if ((e.kind === 'delivery' || e.kind === 'started') && e.for) handoffs.add(e.ref + '/' + e.for)
    const prev = events.get(e.id)
    if (prev) {
      if (!same(prev.e, e)) fail('同一来源编号出现冲突，请核对原始记录')
      duplicates++
      prev.seen = Math.min(prev.seen, seen)
    } else events.set(e.id, { e, occurred, seen })
  }
  // A fact must precede its receipts even when both clocks round to the same instant.
  const precedence: Partial<Record<Kind, number>> = {
    scheduled: -14,
    stop: -13,
    question: -5,
    answer: -4,
    comment: -12,
    review: -11,
    revision: -10,
    ci: -9,
    stage: -8,
    test: -7,
    approve: -6,
    released: -5,
    deployed: -5,
    run: -5,
    sample: -4,
    delivery: -3,
    started: -2,
    resolved: -1,
  }
  const tie = (e: EngineEvent) => {
    if (e.kind === 'routine') {
      if (e.action === 'describe') return -12
      // Conflicting reports from the same instant cannot enable dispatch.
      if (e.action === 'external') return e.state === 'paused' ? -10 : -11
      return e.action === 'pause' ? -9 : -8
    }
    return e.kind === 'run' && e.retryOf ? -4 : (precedence[e.kind] ?? 0)
  }
  // The same second can contain a push, a platform read and a separate
  // audit. Their identifiers carry no ordering information.
  const reviewOrder = { patch: 0, checks: 1, snapshot: 2, evidence: 3 }
  const reviewRank = (e: EngineEvent) => (e.kind === 'review' ? reviewOrder[e.signal] : 0)
  // Contradictory results at one clock tick cannot establish a pass.
  const negative = (e: EngineEvent) =>
    Number((e.kind === 'ci' || e.kind === 'stage' || e.kind === 'test') && e.result === 'failed')
  const ordered = [...events.values()].sort(
    (a, b) =>
      a.occurred - b.occurred ||
      tie(a.e) - tie(b.e) ||
      reviewRank(a.e) - reviewRank(b.e) ||
      negative(a.e) - negative(b.e) ||
      a.e.id.localeCompare(b.e.id, 'en'),
  )
  const outsideSource = (e: EngineEvent) => {
    const link = bound.get(e.ref)
    const d = defBy(e.ref)
    return (
      link &&
      link.project === d.project &&
      link.goal === d.goal &&
      'origin' in e &&
      e.origin &&
      e.origin !== link.origin
    )
  }
  // Different builds at the same instant have no authoritative ordering.
  // Mark every side of the conflict, including the first one in the trail.
  const heads = new Map<string, { rev: string; origin?: string; seen: number } | null>()
  // A delayed release can predate a result already received on this desk.
  // Preserve the first known outcome, including a real handoff that a
  // backfilled copy without a seenAt would otherwise displace.
  const firstFollow = new Map<
    string,
    { receipt: EventOf<'deployed'> | EventOf<'result'>; seen: number; taken: boolean }
  >()
  for (const { e, occurred, seen } of ordered) {
    if (e.kind === 'deployed' || (e.kind === 'result' && !e.for && defBy(e.ref).goal === 'follow')) {
      const prior = firstFollow.get(e.ref)
      const taken = e.kind === 'deployed' && handoffs.has(e.ref + '/' + e.id)
      if (!prior || (taken && !prior.taken) || (taken === prior.taken && seen < prior.seen))
        firstFollow.set(e.ref, { receipt: e, seen, taken })
    }
    if (e.kind !== 'revision' || outsideSource(e)) continue
    const key = e.ref + '/' + occurred
    const previous = heads.get(key)
    if (
      previous === null ||
      (previous && (previous.rev !== e.rev || (previous.origin && e.origin && previous.origin !== e.origin)))
    )
      heads.set(key, null)
    else
      heads.set(key, {
        rev: e.rev,
        origin: e.origin ?? previous?.origin,
        seen: Math.min(previous?.seen ?? seen, seen),
      })
  }
  const snapshot = (d: Batch) => Object.fromEntries(d.items.map((k) => [k, state(k).rev]))
  const complete = (d: Batch) => d.items.every((id) => ready(state(id)))
  function invalidate(id: string, reason: string) {
    const parent = groups.get(id)
    if (!parent) return
    const s = state(parent)
    if (s.shipped) s.after = reason
    else if (s.allowed) {
      s.lost = reason
      delete s.allowed
    }
  }
  const timeline: TimelineRow[] = []
  const assigned = new Map<string, Incident>()
  const connected = new Map<string, Set<string>>()
  const connect = (ref: string, other: string) => {
    if (ref === other) return
    if (!connected.has(ref)) connected.set(ref, new Set())
    connected.get(ref)!.add(other)
  }
  for (const { e, seen, occurred } of ordered) {
    const row: TimelineRow = { ...e, seenAt: new Date(seen).toISOString(), reason: '' }
    const s = state(e.ref),
      d = defBy(e.ref)
    const skip = (why: string) => {
      s.ignore++
      row.reason = why
    }
    trail(e.ref).push(e.id)
    timeline.push(row)
    if (outsideSource(e)) {
      skip('与当前绑定的评审来源不一致')
      continue
    }
    if (e.kind === 'routine' || e.kind === 'output') {
      if (
        d.goal === 'task' &&
        !d.exploreUntil &&
        !s.routine &&
        !(e.kind === 'routine' && e.action === 'describe')
      ) {
        skip('该事项没有长期约定')
        continue
      }
      if (e.kind === 'output') {
        if (e.item) {
          connect(e.ref, e.item)
          connect(e.item, e.ref)
        }
        continue
      }
      if (s.stop || (d.goal === 'task' && s.result)) {
        skip('已结束的委托不能通过调整约定重开')
        continue
      }
      const r = (s.routine ??= {})
      const wasHeld = held(r)
      if (e.action === 'describe') {
        r.terms = { cadence: e.cadence, source: e.source, scope: e.note }
      } else if (e.action === 'external') {
        r.external = { state: e.state, at: e.at }
      } else if (e.action === 'pause') {
        if (r.pause) skip('PMC 已暂停本项')
        else r.pause = { id: e.id, at: e.at }
      } else if (r.pause?.id === e.for) delete r.pause
      else skip('恢复请求与当前暂停记录不匹配')
      if (wasHeld && !held(r)) r.resumedAt = e.at
      continue
    }
    // Delivery to a slot occupies it, but is neither a start nor a failure
    // investigation. A late queue acknowledgement cannot reopen the slot.
    if (e.kind === 'delivery' && s.schedules.has(e.for)) {
      const plan = s.schedules.get(e.for)!
      if (s.stopped || plan.stopped || plan.run || plan.started) skip('本轮已有接手、运行或停止回执')
      else if (plan.delivery && deliveryOrder[plan.delivery] >= deliveryOrder[e.state])
        skip('本轮已有同等或更明确的投递记录')
      else plan.delivery = e.state
      continue
    }
    // A late retry, recheck or stop can retire the original investigation in
    // event time. Its real delivery claim still prevents re-sending this
    // ticket. Without a valid live investigation it proves no outcome.
    if (
      (d.goal === 'schedule' || d.goal === 'watch' || d.goal === 'production' || s.external) &&
      e.kind === 'delivery' &&
      e.state === 'claimed' &&
      !assigned.has(e.for) &&
      events.get(e.for)?.e.ref === e.ref
    ) {
      assigned.set(e.for, { id: e.for, seen, delivery: 'unknown' })
    }
    if (e.kind === 'scheduled') {
      // Retain the identity even after a stop. It may later prove that the
      // external scheduler ran despite the request, never that it should run.
      s.schedules.set(e.id, { plan: e })
      if (s.stop) skip('叫停后的调度登记仅留作核查，不恢复执行')
      continue
    }
    // A handoff names the scheduled slot. A failure investigation instead
    // names a specific run, and must stay separate from the next slot.
    if (e.kind === 'run' || (e.kind === 'started' && e.for && s.schedules.has(e.for))) {
      let plan = s.schedules.get(e.for!)
      if (e.kind === 'run' && e.observed) {
        // A source can prove a completed occurrence without proving when it
        // was booked. Keep its identity for retries, never emit a scheduled
        // event or offer the occurrence to an executor.
        const startAt = e.observed.scheduledAt
        if (plan?.plan.startAt && ts(plan.plan.startAt) !== ts(startAt)) {
          skip('外部轮次与原登记的启动时间不符')
          continue
        }
        if (!plan && !events.has(e.for) && !e.retryOf) {
          plan = { plan: { id: e.for, startAt } }
          s.schedules.set(e.for, plan)
        }
      }
      if (!plan) {
        skip('未匹配到原调度登记')
        continue
      }
      if (s.stop || plan.stop) {
        if (e.kind === 'run') {
          plan.run = e
          releasePlan(plan)
        } else if (!plan.run || ts(plan.run.at) < occurred) plan.started = e.note
        if (s.afterStop !== 'run') s.afterStop = e.kind
        skip(e.kind === 'run' ? '叫停后仍有执行记录，核对生效范围' : '叫停后仍有接手记录，核对生效范围')
        continue
      }
      if (e.kind === 'started') {
        if (!plan.run) {
          plan.started = e.note
          s.wired = true
        }
        continue
      }
      if ((plan.run || e.retryOf) && (plan.run?.result !== 'failed' || e.retryOf !== plan.run.id)) {
        plan.extraRun = true
        // A retry naming a different plan makes those two plans uncertain.
        // An unrelated third night is still independent.
        const prior = e.retryOf && events.get(e.retryOf)?.e
        if (prior && prior.ref === e.ref && prior.kind === 'run') {
          const other = s.schedules.get(prior.for)
          if (other) other.extraRun = true
        }
        skip('同一轮的后续运行未指向上一次失败记录')
        continue
      }
      plan.run = e
      releasePlan(plan)
      // A failed retry is still the same investigation. Only a linked success
      // retires it, without removing its history or closing another plan.
      if (e.result === 'failed' && !plan.incident) {
        plan.incident = e.id
        s.incidents.set(e.id, { id: e.id, seen })
      } else if (e.result === 'ok' && plan.incident) s.incidents.delete(plan.incident)
      continue
    }
    if (e.kind === 'stop') {
      if (e.scope === 'verification') {
        if (s.stop || s.verificationStop) skip('本轮验证已要求停止')
        else {
          s.verificationStop = e.id
          delete s.checkpoint
        }
        continue
      }
      if (d.goal === 'schedule' && e.for) {
        const plan = s.schedules.get(e.for)
        if (!plan || plan.run || plan.stop || s.stop) skip('这次安排不存在、已运行或已要求停止')
        else plan.stop = e.id
        continue
      }
      s.stop = e.id
      delete s.stopNotice
      s.stopped = false
      // Stopping one observation after deployment does not cancel its siblings.
      if (!s.deployed) invalidate(e.ref, d.title + ' 已叫停')
      continue
    }
    if (e.kind === 'stopped') {
      const plan = d.goal === 'schedule' && [...s.schedules.values()].find((p) => p.stop === e.for)
      if (s.stop === e.for) {
        s.stopped = true
        for (const slot of s.schedules.values()) releasePlan(slot)
      } else if (s.verificationStop === e.for) s.verifiedStop = true
      else if (plan) {
        plan.stopped = true
        releasePlan(plan)
      } else skip('没有对应的停止请求')
      continue
    }
    // Sending a change of scope is a separate fact from the original
    // executor actually complying. A late delivery never undoes its receipt.
    if (e.kind === 'delivery' && e.for === (s.stop || s.verificationStop)) {
      if (
        (s.stop ? s.stopped : s.verifiedStop) ||
        s.stopNotice === 'queued' ||
        (s.stopNotice && e.state === 'claimed')
      )
        skip('改口已有更明确的回执')
      else s.stopNotice = e.state
      continue
    }
    if (s.stop) {
      skip('停止决定之后的信号只留档')
      continue
    }
    if (e.kind === 'joined') {
      const check = s.incidents.get(e.for)
      const current = events.get(e.for)?.e
      const source = events.get(e.from)?.e
      const original = assigned.get(e.from)
      if (
        !check ||
        check === original ||
        check.started ||
        check.delivery ||
        check.result ||
        check.joined ||
        !original ||
        !current ||
        !('ticket' in current) ||
        !current.ticket ||
        !source ||
        !('ticket' in source) ||
        source.ticket?.system !== current.ticket.system ||
        source.ticket.id !== current.ticket.id ||
        defBy(source.ref).project !== d.project
      ) {
        skip('无法对应同项目、同一来源的有效工单核查')
        continue
      }
      // Share only the investigation and its outcome, never a successful
      // execution or a production sample from a different work item.
      check.joined = { ref: source.ref, original }
      connect(e.ref, source.ref)
      connect(source.ref, e.ref)
      continue
    }
    if (s.verificationStop && ['revision', 'ci', 'stage', 'test', 'withdraw'].includes(e.kind)) {
      skip('后续验证已叫停，评审意见照常跟进')
      continue
    }
    if ((d.goal === 'test' || d.goal === 'analysis') && e.kind !== 'resolved' && 'origin' in e && e.origin) {
      if (s.reviewOrigin === undefined) s.reviewOrigin = e.origin
      else if (s.reviewOrigin !== e.origin) s.reviewOrigin = null
    }
    if (
      (e.kind === 'delivery' || e.kind === 'result' || (e.kind === 'started' && e.for)) &&
      (d.goal === 'watch' ||
        d.goal === 'schedule' ||
        ((d.goal === 'production' || s.external) &&
          (e.kind === 'result' || (e.for && s.incidents.has(e.for)))))
    ) {
      const check = e.for && s.incidents.get(e.for)
      if (check && e.kind === 'delivery') assigned.set(e.for, check)
      if (!check) skip('未匹配本项的有效异常')
      else if (check.joined) skip('核查已关联原工单，结论由原执行者回报')
      else if (check.result) skip('本次异常已有核查结论')
      else if (e.kind === 'result') check.result = e
      else if (e.kind === 'started') {
        check.started = e.note
        s.wired = true
      } else if (check.started || check.delivery === 'queued' || (check.delivery && e.state === 'claimed')) {
        skip('本次核查已有更明确的进展')
      } else check.delivery = e.state
      continue
    }
    if (e.kind === 'delivery') {
      if (d.goal === 'task' && s.listening?.checkAt && e.for === s.listening.id) {
        const prior = s.deliveries.get(e.for)
        if (!s.started || s.result || s.conflictingWait || occurred < ts(s.listening.checkAt))
          skip('当前没有已到期的复查')
        else if (prior === 'queued' || (prior && e.state === 'claimed')) skip('复查已有投递记录')
        else s.deliveries.set(e.for, e.state)
        continue
      }
      if (d.goal === 'shared' || (d.goal === 'test' && e.for === s.answer?.id)) {
        if (
          !s.answer ||
          s.answer.id !== e.for ||
          !e.party ||
          (d.goal === 'test' && (!reviewQuestion(s) || d.project !== e.party))
        )
          skip('仅采信本次决定的通知')
        else if (s.receipts.has(e.party)) skip('已收到接手回执')
        else if (s.decisionDeliveries.get(e.party) !== 'queued') s.decisionDeliveries.set(e.party, e.state)
        continue
      }
      if (s.review?.view.step === e.for) {
        const current = s.review.delivery
        if (current === 'started' || current === 'queued' || (current && e.state === 'claimed'))
          skip('评审跟进已有更明确的接续记录')
        else s.review.delivery = e.state
        continue
      }
      if (s.checkpoint?.id === e.for) {
        if (s.checkpoint.state !== 'started' && s.checkpoint.state !== 'queued') s.checkpoint.state = e.state
        else skip('本步已有更明确的接续记录')
        continue
      }
      const onTask = d.goal === 'task'
      if (onTask ? e.for !== d.id || s.result : !s.open.has(e.for)) {
        skip('没有对应的在途委托或未处理评论')
      } else if (onTask ? s.started : s.startedComments.has(e.for)) {
        skip('已确认接手，旧投递记录不改变进展')
      } else {
        const previous = s.deliveries.get(e.for)
        // Transport acknowledgement is monotone and never proves execution.
        if (previous === 'queued' || (previous && e.state === 'claimed')) skip('已有同等或更明确的投递记录')
        else s.deliveries.set(e.for, e.state)
      }
      continue
    }
    if (e.kind === 'started') {
      if (s.review && e.for && s.review.view.step === e.for) {
        if (s.review.delivery === 'started') skip('评审跟进已经接手')
        else {
          s.review.delivery = 'started'
          s.wired = true
        }
        continue
      }
      if (s.checkpoint && e.for === s.checkpoint.id) {
        s.checkpoint.state = 'started'
        s.wired = true
        delete s.listening
        continue
      }
      if (s.external) {
        skip('核查接手须对应实际部署或本次异常')
        continue
      }
      if (d.goal === 'analysis' || d.goal === 'test' || d.goal === 'production') {
        if (!e.for || !s.open.has(e.for)) {
          skip('未匹配当前未处理的评论')
          continue
        }
        if (s.startedComments.has(e.for)) {
          skip('这条评论已有接手记录')
          continue
        }
        s.startedComments.add(e.for)
        s.deliveries.delete(e.for)
      } else {
        if (d.goal === 'task' && s.result) {
          skip('委托已有结果')
          continue
        }
        const check =
          d.goal === 'task' && s.listening?.checkAt && e.for === s.listening.id && s.deliveries.has(e.for)
        if (e.for && !check && !(d.goal === 'task' ? e.for === d.id : s.open.has(e.for))) {
          skip('未对应当前工作')
          continue
        }
        s.started = e
        delete s.listening
        if (d.goal === 'task') s.deliveries.clear()
      }
      s.wired = true
      continue
    }
    if (e.kind === 'listening') {
      if (s.external && occurred < events.get(s.external.id)!.seen) {
        skip('登记时尚未获知实际部署，不能代替上线后的观察')
        continue
      }
      if (e.checkAt && (!s.started || s.result || events.get(s.started.id)!.seen > occurred)) {
        skip('先确认本项已接手且仍欠交付，才能约定复查')
        continue
      }
      if (d.goal === 'task') {
        if (s.listening) s.deliveries.delete(s.listening.id)
        s.conflictingWait = !!(
          s.listening &&
          ts(s.listening.at) === occurred &&
          (s.conflictingWait || s.listening.checkAt || e.checkAt)
        )
      }
      s.wired = true
      s.listening = e
      continue
    }
    if (e.kind === 'offline') {
      s.wired = false
      delete s.listening
      delete s.started
      for (const check of s.incidents.values())
        if (check.started) {
          delete check.started
          check.delivery = 'unknown'
        }
      if (s.checkpoint?.state === 'started') s.checkpoint.state = 'unknown'
      if (s.review?.delivery === 'started') s.review.delivery = 'unknown'
      for (const id of s.startedComments) s.deliveries.set(id, 'unknown')
      s.startedComments.clear()
      continue
    }
    if (e.kind === 'comment') {
      if (s.review && (!e.origin || s.review.view.origin === e.origin))
        invalidateOffer(s.review, handoffs.has(e.ref + '/' + s.review.view.step))
      s.open.add(e.id)
      s.readySeen = Math.max(s.readySeen, seen)
      invalidate(e.ref, d.title + ' 有新评审意见')
      continue
    }
    if (e.kind === 'rework') {
      const r = s.review?.view
      if (
        !r?.offer ||
        r.patch !== e.patch ||
        r.origin !== e.origin ||
        s.open.size ||
        s.verificationStop ||
        s.rework?.patch === e.patch
      ) {
        skip('修改请求没有对应的可修改送审版本')
        continue
      }
      s.rework = e
      s.rev = null
      resetProof(s)
      continue
    }
    if (e.kind === 'review') {
      const old = s.review?.view.patch
      const step = s.review?.view.step
      const updated = updateReview(s.review, e, !!step && handoffs.has(e.ref + '/' + step))
      if (typeof updated === 'string') {
        skip(updated)
        continue
      }
      if ((old && updated.view.patch !== old) || (!old && e.signal === 'patch')) {
        s.rev = null
        resetProof(s)
      }
      // A read-only review may expose an author's offer but a snapshot
      // cannot grant a new task to a worker or to the project manager.
      if (d.goal === 'analysis') delete updated.view.step
      s.review = updated
      continue
    }
    if (e.kind === 'resolved') {
      const comment = events.get(e.for)?.e
      if (!s.open.has(e.for) || comment?.kind !== 'comment') skip('没有匹配的待处理评论')
      else if (e.origin && comment.origin && e.origin !== comment.origin) skip('回复与原评论的评审来源不符')
      else if ((e.rev && e.rev !== s.rev) || (e.patch && e.patch !== s.review?.view.patch))
        skip('回复未对应当前版本')
      else {
        s.open.delete(e.for)
        if (d.goal === 'test' && !s.open.size && s.review?.view.action === 'refresh' && !s.review.view.step)
          s.review.view.step = e.id
        s.readySeen = Math.max(s.readySeen, seen)
        s.closed = true
        s.startedComments.delete(e.for)
        s.deliveries.delete(e.for)
      }
      continue
    }
    if (e.kind === 'revision') {
      const head = heads.get(e.ref + '/' + occurred)
      s.ambiguousRevision = !head
      if (!head) {
        invalidate(e.ref, d.title + ' 的候选构建有冲突')
        s.rev = null
        delete s.proofOrigin
        resetProof(s)
        skip('同一时刻出现不同候选构建或来源，不能按通知编号选定版本')
        continue
      }
      if (s.rev !== e.rev || (s.proofOrigin && head.origin && head.origin !== s.proofOrigin)) {
        invalidate(e.ref, d.title + ' 的构建从 ' + (s.rev || '未知') + ' 换成了 ' + e.rev)
        s.rev = e.rev
        s.proofOrigin = head.origin
        s.readySeen = Math.max(s.readySeen, head.seen)
        resetProof(s)
      } else s.proofOrigin ??= head.origin
      continue
    }
    if (e.kind === 'question') {
      if (d.goal === 'test') {
        const view = s.review?.view
        if (
          view?.action !== 'assess' ||
          !view.step ||
          view.step !== e.for ||
          s.open.size ||
          events.get(view.step)!.seen > occurred
        ) {
          skip('本人取舍没有对应当前版本的待判断风险')
          continue
        }
        view.assessment = { note: e.note, evidenceUrl: e.evidenceUrl, questionId: e.id }
        delete view.step
      }
      s.question = e
      delete s.answer
      s.receipts.clear()
      s.decisionDeliveries.clear()
      continue
    }
    if (e.kind === 'answer') {
      if (
        !s.question ||
        e.for !== s.question.id ||
        events.get(s.question.id)!.seen > occurred ||
        (s.question.until && occurred >= ts(s.question.until)) ||
        (d.goal === 'test' && (!reviewQuestion(s) || s.answer))
      )
        skip('决定没有匹配的有效问题')
      else {
        s.answer = e
        s.receipts.clear()
        s.decisionDeliveries.clear()
      }
      continue
    }
    if (e.kind === 'receipt') {
      if (!s.answer || s.answer.id !== e.for || (d.goal === 'test' && !reviewQuestion(s)))
        skip('仅采信对应本次决定的回执')
      else s.receipts.add(e.party)
      continue
    }
    if (e.kind === 'result') {
      if (d.goal === 'follow' && firstFollow.get(e.ref)?.receipt.kind === 'deployed') {
        skip('已转入生产观察，须回报实际生产样本')
        continue
      }
      if (d.goal === 'task' && e.for && e.for !== d.id) {
        skip('单次复查不能充当委托交付，请按事实回报新的等待或本项目标的实际结果')
        continue
      }
      if (d.goal === 'test') {
        const view = s.review?.view
        if (!view || view.action !== 'assess' || !view.step || view.step !== e.for)
          skip('判断未对应当前版本待项目会话处理的风险')
        else {
          view.assessment = { note: e.note, evidenceUrl: e.evidenceUrl }
          delete view.step
        }
        continue
      }
      s.result = e.note
      continue
    }
    if (e.kind === 'decline') {
      s.allowed = undefined
      s.revoked = true
      if (s.shipped) s.after = '本次不发的决定晚于生产部署'
      continue
    }
    if (e.kind === 'revoke') {
      const target = events.get(e.for)
      if (target?.e.kind !== 'approve' || target.e.ref !== e.ref || s.lastApproval?.at !== target.occurred) {
        skip('撤回未匹配本次放行')
        continue
      }
      delete s.allowed
      s.revoked = true
      if (s.shipped) s.after = '收到撤回，不能自动推断已回滚'
      continue
    }
    if (e.kind === 'approve') {
      if (d.goal !== 'batch') fail('放行记录不属于批次')
      if (s.shipped) {
        skip('已经有实际部署记录')
        continue
      }
      const prior = s.lastApproval
      if (!prior || prior.at !== occurred)
        s.lastApproval = { at: occurred, builds: e.builds, until: ts(e.until) }
      else if (prior.conflict || prior.until !== ts(e.until) || !same(prior.builds, e.builds)) {
        prior.conflict = true
        delete s.allowed
        s.lost = '同一时刻收到不同的放行范围或时限'
        skip(s.lost)
        continue
      }
      if (d.items.some((k) => state(k).readySeen > occurred)) {
        delete s.allowed
        s.lost = '放行时有测试或评审记录尚不可见'
        skip(s.lost)
      } else if (
        !complete(d) ||
        !same(e.builds, snapshot(d)) ||
        occurred >= ts(e.until) ||
        occurred >= ts(d.closeAt)
      ) {
        delete s.allowed
        s.lost = '放行时证据、范围或时限不符'
        skip(s.lost)
      } else {
        s.allowed = e
        s.allowedSeen = prior?.at === occurred ? Math.min(s.allowedSeen ?? seen, seen) : seen
        s.revoked = false
        delete s.lost
      }
      continue
    }
    // An external deployment is a fact for this one follow-up, never a
    // request or permission to publish. Prior waiting was for the deployment.
    if (e.kind === 'deployed') {
      const first = firstFollow.get(e.ref)!.receipt
      if (first.kind === 'result' || s.result) skip('已交付的跟进不重新开启')
      else if (first.id !== e.id) {
        const { change, rev, windows } = first
        if (e.change !== change || e.rev !== rev || e.windows !== windows) {
          s.disputedDeployment = true
          skip('外部生产部署或观察范围冲突')
        } else skip('同一项的部署已有记录')
      } else {
        s.external = e
        s.deployed = e.rev
        s.checkpoint = { id: e.id }
        delete s.listening
        delete s.started
      }
      continue
    }
    if (e.kind === 'released') {
      if (d.goal !== 'batch') fail('部署记录不属于批次')
      if (s.shipped) {
        s.conflict = true
        skip('本批已见部署记录，需核实是否重复')
        continue
      }
      s.shipped = e
      s.authorized =
        !!s.allowed &&
        s.allowedSeen !== undefined &&
        s.allowedSeen <= occurred &&
        occurred < Math.min(ts(s.allowed.until), ts(d.closeAt)) &&
        same(s.allowed.builds, e.builds) &&
        same(snapshot(d), e.builds) &&
        complete(d)
      // Approval governs the moment of deployment. Verification may continue
      // after that window, including when this receipt arrives the next day.
      for (const id of d.items)
        if (Object.hasOwn(e.builds, id)) {
          const child = state(id)
          child.deployed = e.builds[id]
          if (s.authorized) child.checkpoint = { id: e.id }
        }
      continue
    }
    if (e.kind === 'recheck') {
      const rev = d.goal === 'watch' ? s.rev : s.deployed
      if (!s.issue || s.issue.id !== e.for || e.rev !== rev || s.issue.seen > occurred || s.conflict) {
        skip('复验起点需要匹配已经可见的最近异常和实际构建')
        continue
      }
      // A fresh observation period uses only new windows. Keep prior sample
      // identities so retransmitting an old success cannot count a second time.
      const previous = s.incidents.get(e.for)
      s.rechecking = { note: e.note, result: (previous?.joined?.original || previous)?.result?.note }
      s.accepted.clear()
      s.incidents.clear()
      delete s.issue
      delete s.checkpoint
      continue
    }
    if (e.kind === 'sample') {
      const rev = d.goal === 'watch' ? s.rev : s.deployed
      if (!rev || e.rev !== rev || e.env !== 'production') {
        skip('没有匹配的生产部署或版本')
        continue
      }
      const prior = s.samples.get(e.window)
      if (prior) {
        if (prior.complete !== e.complete || prior.requests !== e.requests || prior.result !== e.result)
          s.conflict = true
        skip(s.conflict ? '同一时段数据相互矛盾' : '重复时段不累计')
        continue
      }
      s.samples.set(e.window, e)
      if (e.result === 'issue') s.issue = { id: e.id, seen }
      // A one-off release is not permanent monitoring. Only resume it for
      // a credible exception while its original observer was still waiting.
      // A sample seen during an active turn, or after acceptance, is evidence
      // for review but must not start a second investigation.
      const batch = groups.get(e.ref)
      const shipment = s.external || (batch && state(batch).shipped)
      const waitingForSample =
        shipment &&
        s.listening &&
        ts(s.listening.at) >= events.get(shipment.id)!.seen &&
        events.get(s.listening.id)!.seen <= occurred &&
        (!s.checkpoint?.state || s.checkpoint.state === 'started') &&
        s.accepted.size < observationWindows(d, s)
      if (
        (d.goal === 'watch' || waitingForSample || s.incidents.size) &&
        e.result === 'issue' &&
        e.complete &&
        e.requests > 0
      ) {
        // One investigation per watched build. Retain aliases so an older
        // sample arriving late cannot orphan a claim on the first visible one.
        const first = s.incidents.values().next().value
        const check = first ?? { id: e.id, seen }
        if (seen < check.seen) {
          check.id = e.id
          check.seen = seen
        }
        s.incidents.set(e.id, check)
      }
      if (e.complete && e.requests > 0 && e.result === 'ok') s.accepted.add(e.window)
      continue
    }
    // Treat only proof for the active revision and environment as positive
    // evidence. Delayed evidence cannot retroactively validate an approval.
    if (e.rev !== s.rev) {
      skip('与当前候选构建不一致')
      continue
    }
    if (e.kind === 'withdraw') {
      s.test = false
      s.withdrawn = true
      invalidate(e.ref, d.title + ' 的测试证据已撤回')
      continue
    }
    if (e.kind !== 'ci' && ((d.goal !== 'test' && d.goal !== 'production') || d.env !== e.env)) {
      skip('并非约定的测试环境')
      continue
    }
    // A shared build name does not establish that two reviews have the same source.
    if (e.origin && s.proofOrigin && e.origin !== s.proofOrigin) {
      skip('与本次验证的评审来源不一致')
      continue
    }
    if (e.kind === 'ci' || e.result === 'failed' || (e.kind === 'stage' ? s.ci : s.stage))
      s.proofOrigin ??= e.origin
    if (e.result === 'failed') {
      // Keep a real handoff even if a backfilled failure lacks seenAt.
      // Otherwise prefer the first visible failure with a known source.
      const prior = s.failure
      if (
        prior?.kind === e.kind &&
        (handoffs.has(e.ref + '/' + prior.id) ||
          (!handoffs.has(e.ref + '/' + e.id) &&
            events.get(prior.id)!.seen <= seen &&
            (prior.origin || !e.origin)))
      ) {
        skip('同一步失败已有记录，等待新的有效结果')
        continue
      }
      if (e.kind === 'ci') s.ci = false
      if (e.kind !== 'test') s.stage = false
      s.test = false
      s.failure = e
      if (d.goal === 'test') s.checkpoint = { id: e.id }
      invalidate(e.ref, d.title + ' 的' + proofName[e.kind] + '失败')
      continue
    }
    if (e.kind === 'ci') {
      if (s.failure?.kind === 'ci') delete s.failure
      if (!s.ci && d.goal === 'test' && !s.failure) s.checkpoint = { id: e.id }
      if (!s.ci) s.readySeen = Math.max(s.readySeen, seen)
      s.ci = true
      continue
    }
    if (e.kind === 'stage') {
      if (!s.ci) skip('未见对应构建的 CI 通过记录')
      else {
        delete s.failure
        if (d.goal === 'test') s.checkpoint = { id: e.id }
        s.stage = true
        if (s.test) invalidate(e.ref, d.title + ' 重新部署，需复测')
        s.test = false
        s.readySeen = Math.max(s.readySeen, seen)
      }
    } else if (e.kind === 'test') {
      if (!s.stage) skip('未见目标环境实际部署')
      else {
        delete s.failure
        if (!s.test) s.readySeen = Math.max(s.readySeen, seen)
        s.test = true
        if (d.goal === 'test') delete s.checkpoint
        s.withdrawn = false
      }
    }
  }

  function describe(d: Definition): ReplayItem {
    const s = state(d.id),
      parent = groups.get(d.id),
      p = parent ? state(parent) : undefined
    const mixedReview = s.review && s.reviewOrigin === null
    let nextPlan: ReplayItem['nextPlan']
    const inFlightPlans: string[] = []
    const deliveries: string[] = []
    if (d.goal === 'schedule') {
      let earliest = Infinity
      for (const { plan, started, delivery, run, stop, extraRun } of s.schedules.values()) {
        if (delivery || started) inFlightPlans.push(plan.id)
        if (delivery && !started) deliveries.push(plan.id + ' ' + planDelivery[delivery])
        if (s.stop || started || delivery || run || stop || extraRun) continue
        const when = ts(plan.startAt ?? plan.due)
        if (when <= end || when >= earliest) continue
        earliest = when
        nextPlan =
          plan.startAt === undefined
            ? { id: plan.id, due: plan.due }
            : { id: plan.id, startAt: plan.startAt, ...(plan.due ? { due: plan.due } : {}) }
      }
    }
    const base = {
      id: d.id,
      title: d.title,
      project: d.project,
      owner: d.owner,
      ...(d.evidenceUrl ? { evidenceUrl: d.evidenceUrl } : {}),
      kind: d.goal,
      parent: parent ?? null,
      related: d.goal === 'batch' ? d.items : [...(connected.get(d.id) || [])],
      trail: trail(d.id),
      ...(d.goal === 'shared'
        ? { parties: d.parties }
        : d.goal === 'test' && !s.stop && reviewQuestion(s)
          ? { parties: [d.project] }
          : {}),
      ...(d.goal === 'task' && d.exploreUntil ? { exploreUntil: d.exploreUntil } : {}),
      ...(s.routine ? { routine: s.routine } : {}),
      ...(s.deployed ? { deployed: s.deployed } : {}),
      ...(s.rework && !s.stop && !mixedReview
        ? { rework: { for: s.rework.for, patch: s.rework.patch } }
        : {}),
      ...(s.review && !s.stop && !mixedReview
        ? {
            review: s.open.size
              ? { ...s.review.view, step: undefined, offer: undefined }
              : // An offer is not proof of the requested change. Re-reading the
                // old patch or losing proof on the new one must not re-prompt.
                s.ambiguousRevision || (s.rework && (s.rework.patch === s.review.view.patch || !ready(s)))
                ? { ...s.review.view, offer: undefined }
                : s.review.view,
          }
        : {}),
      ...(s.stopNotice && !(s.stop ? s.stopped : s.verifiedStop) ? { stopNotice: s.stopNotice } : {}),
      ...(s.failure && !s.stop && !s.verificationStop && !mixedReview ? { failedStep: s.failure.kind } : {}),
      ...(nextPlan ? { nextPlan } : {}),
      ...(inFlightPlans.length ? { inFlightPlans } : {}),
      ...(s.verificationStop && !s.stop
        ? { reviewOnly: s.verifiedStop ? ('confirmed' as const) : ('requested' as const) }
        : {}),
    }
    const row = (
      status: Status,
      detail: string,
      next: string,
      extra: Pick<
        ReplayItem,
        | 'urgent'
        | 'missing'
        | 'stopKind'
        | 'checkpoint'
        | 'incident'
        | 'otherIncidents'
        | 'releaseCheck'
        | 'overduePlan'
      > = {},
    ): ReplayItem => ({ ...base, status, detail, next, ...extra })
    const waiting = (detail: string, next: string) =>
      s.wired === true
        ? row('wait', detail, next)
        : row(
            'gap',
            detail + '。' + (s.wired === false ? '原跟进已失联' : '没有有效跟进回执'),
            '核对原执行端是否仍在跟，不重复派工。后续应等' + next,
          )
    const deliveryGap = () => {
      if ([...s.deliveries.values()].includes('resume_failed')) return row('gap', resumeIssue, resumeNext)
      const allQueued = [...s.deliveries.values()].every((k) => k === 'queued')
      return row(
        'gap',
        allQueued ? '已入队，原会话接手未确认' : '投递结果待核对',
        '先核对原会话是否接手，禁止重复派发',
      )
    }
    const investigation = (detail: string, next: string, disputed?: Set<string>) => {
      const localChecks = [...new Set(s.incidents.values())].filter((c) => !disputed?.has(c.id))
      const shared = localChecks.findLast((c) => c.joined)?.joined
      if (shared) detail += '。与“' + defBy(shared.ref).title + '”共用工单核查'
      const checks = [...new Set(localChecks.map((c) => c.joined?.original || c))]
      const label = (id: string) => (checks.length > 1 ? id + ' ' : '')
      const conclusions = checks.flatMap((c) => c.result || []).sort((a, b) => ts(b.at) - ts(a.at))
      const latest = conclusions[0]
      if (latest)
        detail +=
          '。' +
          label(latest.for!) +
          '核查结论为“' +
          latest.note +
          '”' +
          (conclusions.length > 1 ? '，另有 ' + (conclusions.length - 1) + ' 份结论可回看' : '')
      const failed = checks.filter((c) => !c.result && !c.started && c.delivery === 'resume_failed')
      if (failed.length)
        detail +=
          '。' +
          label(failed.at(-1)!.id) +
          resumeIssue +
          (failed.length > 1 ? '，另有 ' + (failed.length - 1) + ' 次恢复失败' : '')
      if (s.rechecking)
        detail +=
          '。上轮' +
          (s.rechecking.result ? '核查“' + s.rechecking.result + '”，' : '') +
          '处置“' +
          s.rechecking.note +
          '”'
      if (s.wired === false) return row('gap', detail + '。原会话已失联', '先核对原会话，避免重派')
      const fresh = checks.filter((c) => !c.delivery && !c.started && !c.result)
      if (fresh.length) {
        const [incident, ...others] = fresh.map((c) => c.id).reverse()
        return row('go', detail, label(incident) + next, {
          incident,
          ...(others.length ? { otherIncidents: others } : {}),
        })
      }
      const pending = checks.findLast((c) => !c.result && !c.started && c.delivery !== 'resume_failed')
      if (pending)
        return row(
          'gap',
          detail +
            '。' +
            label(pending.id) +
            (pending.delivery === 'queued' ? '核查已入队，尚未接手' : '核查投递待确认'),
          failed.length ? resumeNext : '先核对原会话，避免重复执行',
        )
      if (failed.length) return row('gap', detail, resumeNext)
      const active = checks.findLast((c) => !c.result && c.started)
      if (active) return row('active', detail + '。正在核查，' + active.started, '等待原会话回报核查结论')
      return row(
        'gap',
        detail,
        d.goal === 'watch' || s.deployed
          ? '仍需同一构建有真实流量的完整生产记录，不能据此判定恢复'
          : '原计划仍未成功。核对后续实际运行记录，不自动补跑',
      )
    }
    if (d.goal === 'background')
      return row('idle', '只保留事项名称和原负责人', '本轮未提供动态证据，不能判定进展')
    const afterStop = s.afterStop === 'started' ? '原端仍有接手记录' : s.afterStop && '原端仍有执行记录'
    const stopPending = s.stop && deliveries.length ? '。' + deliveries.join('。') : ''
    if (afterStop && s.stop)
      return row('risk', '已要求停止，' + afterStop + stopPending, '核对实际时间与暂停是否生效。不要补跑', {
        stopKind: s.stopped ? 'confirmed' : 'requested',
      })
    if (s.stop) {
      return s.stopped
        ? row(
            'stop',
            '原执行端已确认停止' + (s.ignore ? '。之后的 ' + s.ignore + ' 条信号只留档' : ''),
            '不重派，不接受旧通知恢复执行',
            { stopKind: 'confirmed' },
          )
        : row(
            'gap',
            (s.stopNotice === 'queued'
              ? '停止要求已入队，原执行端尚未确认'
              : s.stopNotice === 'resume_failed'
                ? '停止要求' + resumeIssue
                : s.stopNotice
                  ? '已要求停止，通知投递待核对'
                  : '本地已要求停止，原执行端尚未确认') + stopPending,
            '核查原端是否仍在运行。旧通知不再续派，不能承诺已停',
            {
              stopKind: 'requested',
            },
          )
    }
    if (mixedReview)
      return row(
        'gap',
        '同一事项出现多个评审来源，暂缓送审和验收',
        '由项目会话核对实例、项目和评审编号，连接正确的原评审后重新核对已有证据',
      )
    if (d.goal === 'task') {
      if (s.result) return row('done', s.result, '收到原执行者记录，结论限于本次委托')
      if (held(s.routine))
        return row(
          'wait',
          s.routine?.pause ? 'PMC 已暂停本项派发' : '原端已暂停本项',
          '已发出的工作仍可回报。恢复后不补发过期复查',
        )
      if (s.listening && s.conflictingWait)
        return row(
          'gap',
          '同一时刻登记了不同的等待安排，已暂停复查',
          '请原项目会话确认当前安排，用新的时间和编号登记一次',
        )
      if (s.started && s.listening?.checkAt) {
        const { id, checkAt: at, note } = s.listening
        const delivery = s.deliveries.get(id)
        if (!delivery && s.routine?.resumedAt && ts(at) <= ts(s.routine.resumedAt))
          return row('wait', '原定复查时间已过，恢复后不补发', '等待原执行者回报新的安排')
        const check =
          end < ts(at)
            ? row('wait', '已约定单次复查', note!)
            : delivery === 'resume_failed'
              ? row('gap', '复查' + resumeIssue, resumeNext)
              : delivery
                ? row(
                    'gap',
                    delivery === 'queued' ? '复查已入队，尚未确认接手' : '复查投递待确认',
                    '先核对原会话，不重复发送',
                  )
                : row('gap', '已到复查时间，仍无新进展', note!)
        return { ...check, taskCheck: { id, at, ...(delivery ? { delivery } : {}) } }
      }
      if (s.started && s.listening)
        return row(
          'wait',
          '已接手，原端已登记等待',
          s.listening.note || '等下一次约定的外部信号，已有接手记录，无需重复安排',
        )
      if (s.started) return row('active', s.started.note, '原会话已接手，等待实际结果')
      if (s.deliveries.size) return deliveryGap()
      if (s.wired === false)
        return row('gap', '原会话已失联，无法确认是否仍在执行', '先核对原会话的最近一次实际动作，避免重派')
      if (s.wired) return row('wait', '原端已登记跟进，尚未回报开始执行', '等原执行者的接手或执行记录')
      return row('go', '已记录委托，尚未看到原会话接手', '把本项交给原执行者。收到接手记录前，不当作执行中')
    }
    if (d.goal === 'schedule') {
      const plans = [...s.schedules.values()]
      if (!plans.length && held(s.routine))
        return row(
          'wait',
          s.routine?.pause ? 'PMC 已暂停新轮次领取' : '原调度已回报暂停',
          '保留原委托，等待恢复后的实际安排',
        )
      if (!plans.length && s.routine?.terms)
        return row(
          'gap',
          '只登记了执行规则，尚未收到具体轮次',
          '由原执行端回报已确定的下一轮，不推算启动时间',
        )
      if (!plans.length) return row('gap', '没有原调度登记记录', '先查原任务，不能据此重建')
      const conflicts = plans.filter((p) => p.extraRun)
      const disputed = new Set(
        conflicts.flatMap((p) => (p.incident && s.incidents.has(p.incident) ? p.incident : [])),
      )
      const pending = plans.filter((p) => !p.run && !p.stop && !p.extraRun)
      // A planned start is not a deadline for a result. In particular an
      // accepted run can remain in progress without a promised finish time.
      const overdue = pending.flatMap(({ plan: { id, due } }) => (due && ts(due) <= end ? [{ id, due }] : []))
      const missingStart = pending.filter(
        ({ plan, started, delivery }) =>
          !started &&
          !delivery &&
          plan.startAt &&
          ts(plan.startAt) <= end &&
          (!plan.due || ts(plan.due) > end),
      )
      const active = pending.filter((p) => p.started)
      const started = active.length
        ? `${d.owner} 已接手 ${active[0].plan.id}，${active[0].started}` +
          (active.length > 1 ? '。另有 ' + (active.length - 1) + ' 轮已接手' : '')
        : ''
      const failed =
        s.incidents.size > disputed.size
          ? investigation(
              s.incidents.size - disputed.size + ' 次执行失败',
              '由原执行者核对失败原因和重试范围，避免重复执行',
              disputed,
            )
          : undefined
      const unconfirmed = plans.filter((p) => p.stop && !p.stopped)
      // A previous investigation can continue while another run is overdue.
      // Preserve the specific failure eligible for routing, never infer that
      // the missing run itself failed or needs to execute again.
      if (
        overdue.length ||
        missingStart.length ||
        deliveries.length ||
        unconfirmed.length ||
        conflicts.length ||
        afterStop
      ) {
        const first = overdue.sort((a, b) => ts(a.due) - ts(b.due))[0]
        const detail = [
          afterStop && '已要求跳过，' + afterStop,
          conflicts.length ? conflicts.length + ' 次计划的运行记录无法对应' : '',
          first && overdue.length + ' 次已过约定回执时间，未收到回执',
          missingStart.length ? missingStart.length + ' 轮已到约定启动时间，尚未收到接手或运行记录' : '',
          ...deliveries,
          unconfirmed.length ? unconfirmed.length + ' 次已要求跳过，原调度尚未确认' : '',
          failed?.detail,
          started,
        ]
          .filter(Boolean)
          .join('。')
        const next = [
          afterStop && '核对跳过是否生效，不补跑',
          conflicts.length ? '核实是否重跑，保留原调度，不另建任务' : '',
          first && '先查原调度是否执行，区分漏跑与通知未送达，不补跑',
          missingStart.length ? '核对原执行端的接手情况，不补跑' : '',
          deliveries.length ? '核对原队列和接手记录，不重复派工' : '',
          unconfirmed.length ? '只核对指定轮次是否跳过，其他计划照常' : '',
          failed?.next,
        ]
          .filter(Boolean)
          .join('。')
        return row(afterStop ? 'risk' : 'gap', detail, next, {
          ...(first ? { overduePlan: first } : {}),
          ...(failed?.incident ? { incident: failed.incident } : {}),
          ...(failed?.otherIncidents ? { otherIncidents: failed.otherIncidents } : {}),
        })
      }
      if (failed) return started ? { ...failed, detail: failed.detail + '。' + started } : failed
      const skipped = plans.filter((p) => p.stopped).length
      const prefix = skipped ? '原调度已确认跳过 ' + skipped + ' 次。' : ''
      if (started)
        return s.wired === false
          ? row('gap', prefix + started + '。原跟进已失联', '先核对原端，不重复派工')
          : row('active', prefix + started, '等待本轮运行回执，不重复派工')
      const lastRun = plans
        .map((p) => p.run)
        .filter((r) => !!r)
        .sort((a, b) => ts(b.at) - ts(a.at))[0]
      const success = lastRun?.retryOf ? '原调度已回报重试成功' : '原定时有本轮成功回执'
      if (pending.length)
        return row(
          'wait',
          prefix +
            (lastRun
              ? success + '。下一轮已登记'
              : nextPlan?.startAt
                ? '原定时已登记，尚未到约定启动时间'
                : '原定时已登记，尚未到核对时间'),
          nextPlan?.startAt ? '等待原执行端接手或回报运行结果' : '等原调度回执。到期没有回执再核查',
        )
      if (skipped === plans.length)
        return row('done', prefix + '未见后续安排', '只跳过指定轮次。由原调度回报下一次已知计划')
      return row(
        'done',
        prefix + success + '。后续计划未登记',
        '仅确认本轮运行，业务结论另看证据。请原调度回报下一次已知安排',
      )
    }
    if (d.goal === 'shared' || (d.goal === 'test' && reviewQuestion(s))) {
      const parties = d.goal === 'shared' ? d.parties : [d.project]
      const q = s.question
      if (!q) return row('gap', '尚未看到可核对的取舍', '请项目负责人核对外部约定与替代办法')
      if (!s.answer) {
        if (q.until && end >= ts(q.until))
          return row(
            'gap',
            '窗口已过。原约定为“' + q.fallback + '”',
            '不再催答。先查实际执行，未收到结果前不能判定已兑现',
          )
        const prefix = d.goal === 'test' ? s.review!.view.patch + ' · ' : ''
        return row('ask', prefix + q.note, '未答复时' + q.fallback, { urgent: q.urgent === true })
      }
      const rest = parties.filter((x) => !s.receipts.has(x))
      const detail = s.answer.note + '。' + s.receipts.size + ' / ' + parties.length + ' 方确认接手'
      const asleep = rest.filter((p) => s.decisionDeliveries.get(p) === 'resume_failed')
      if (asleep.length)
        return row('gap', detail + '。' + asleep.join('、') + resumeIssue, resumeNext, { missing: rest })
      if (d.goal === 'test' && !rest.length)
        return row('gap', detail, '项目会话已收决定，仍需核对当前版本的实际处理依据')
      return rest.length
        ? row('gap', detail, '补查' + rest.join('、') + '的接收回执，无需用户再决定', { missing: rest })
        : row('done', detail, '交接已核实。各自的执行结果仍由原工作验收')
    }
    if (d.goal === 'batch') {
      const n = d.items.length,
        ok = d.items.filter((id) => ready(state(id))).length
      const note = ok + ' / ' + n + ' 项实测有效'
      if (s.shipped) {
        if (!s.authorized || s.conflict || s.after) {
          const reason = s.conflict
            ? '又出现一条部署记录'
            : s.after
              ? '随后' + s.after
              : '无法匹配当时有效的授权和证据'
          return row('risk', '已见生产部署，' + reason, '优先核对实际版本与影响，不重复发布，不自动回滚')
        }
        return row(
          'done',
          '已核对本批 ' + n + ' 项的生产部署，范围与放行一致',
          '复用一份发布结果。每一项仍按原约定分别验收',
        )
      }
      if (s.revoked)
        return row(
          'stop',
          '本批已决定不发或撤回授权，原评审仍可跟进',
          '不沿用旧决定。外部是否已停仍以原发布端为准',
          { stopKind: 'authorization' },
        )
      if (s.lost && ok !== n)
        return row(
          'gap',
          s.lost + '。' + note,
          '原放行失效，整批暂停。原负责人补证后重新确认范围，不沿用旧决定',
        )
      if (end >= ts(d.closeAt) || (s.allowed && end >= ts(s.allowed.until)))
        return row('gap', '窗口已过，尚无生产部署证据', '原放行不再有效。核实原平台记录，不推断已发或未发')
      if (s.lost)
        return row(
          'ask',
          s.lost + '。原放行失效，现已补齐证据',
          '需要你重新决定整个批次。没有明确的新放行就不推进',
        )
      if (ok !== n) return row('wait', note + '，批次尚未齐备', '由相关事项补齐证据。此刻不需要你批准')
      if (!s.allowed)
        return row(
          'ask',
          note + '。是否按原窗口放行这批改动？',
          '没有明确放行就不推进。构建、测试证据或范围变化后原决定失效',
        )
      return row(
        'wait',
        '已收到本批放行，尚未看到生产部署回执',
        '由发布负责人核对实际版本，放行本身不能证明已上线',
      )
    }
    if (d.goal === 'follow' && !s.external) {
      if (s.result) return row('done', s.result, '只确认本次约定的结果')
      if (s.listening)
        return row('wait', s.listening.note || s.started?.note || '原端已登记等待', '等原执行者按约定回报')
      if (s.started) return row('active', s.started.note, '原执行者已经接手，等实际结果或明确的等待条件')
      return waiting('原工作还没有返回结果', '原执行者的下一份实际结果')
    }
    if (s.open.size && d.goal !== 'follow') {
      const fresh = s.open.size - s.startedComments.size - s.deliveries.size
      if (fresh > 0) {
        const other = fresh < s.open.size ? '。只接续新增意见，已有接手或投递记录的不要重派' : ''
        return row(
          'go',
          fresh + ' 条原评审意见待处理',
          (d.goal === 'analysis'
            ? '只分析并答复委托人，不修代码、不合入'
            : s.verificationStop
              ? '只继续处理评审意见，后续验证已叫停'
              : '沿原评审跟进，核对后续修订和测试范围，不另开一份工作') + other,
        )
      }
      if (s.deliveries.size) return deliveryGap()
      return row(
        'active',
        '原执行者已接手 ' + s.startedComments.size + ' 条评论',
        '等评论处理结果。保留原委托范围',
      )
    }
    if (d.goal === 'analysis' && s.review) {
      const r = s.review.view
      if (r.offer) return row('wait', r.patch + ' · 已递交本人评审', '在原平台评审，等同版凭据回报')
      if (r.action) {
        const reason = {
          refresh: '需读回当前评审状态',
          prepare: '需核对是否值得递交本人评审',
          resolve: r.open.length + ' 条讨论仍未解决',
          proof: r.missing.length + ' 条讨论缺本版处理依据',
          assess: '有超出只读委托范围的风险',
        }[r.action]
        return row(
          r.eligibleAt && ts(r.eligibleAt) > end ? 'wait' : 'gap',
          r.patch + ' · ' + reason,
          '核对原平台和已有依据。仅分析评审，不自动修订或发起验证',
        )
      }
      if (r.closed || r.reviewed)
        return row(
          'done',
          r.patch + (r.closed ? ' · 评审已关闭' : ' · 本人已评本版'),
          '仅确认本次评审，部署与观察分别核实',
        )
      if (r.hold) return waiting(r.patch + ' · 暂缓递交。' + r.hold, '新的平台记录或处理依据')
    }
    if (s.review?.view.action) {
      const r = s.review.view
      if (r.action === 'assess') {
        const info = r.patch + ' · 补证发现风险，超出原委托范围'
        if (r.assessment)
          return row(
            'gap',
            info + '。项目判断“' + r.assessment.note + '”',
            '尚没有后续修订的执行回执，沿用原授权，不据此改代码或送审',
          )
        const next = '由项目主会话核对原委托，判断下一步由谁处理。尚未确认后续修订安排'
        if (s.review.delivery === 'started') return row('active', info + '。项目主会话已接手', next)
        if (s.review.delivery)
          return row(
            'gap',
            info +
              '。项目主会话' +
              (s.review.delivery === 'queued'
                ? '已入队，等待接手'
                : s.review.delivery === 'resume_failed'
                  ? '未能恢复'
                  : '接收待核对'),
            '核对项目主会话，不重复发送，不自动修订',
          )
        return row('go', info, next)
      }
      const detail =
        r.patch +
        ' · ' +
        (r.action === 'refresh'
          ? '需重新核对评审平台'
          : r.action === 'prepare'
            ? '本人的变更尚缺送审判断'
            : r.action === 'resolve'
              ? r.open.length + ' 条讨论仍未解决'
              : r.missing.length + ' 条讨论缺本版处理依据')
      const next =
        r.action === 'resolve'
          ? '原会话核对讨论，按原委托处理后读回当前状态'
          : r.action === 'prepare'
            ? '请原会话核对是否值得递交，补充送审说明或暂缓理由'
            : r.action === 'proof'
              ? '原会话只补改动、测试或不采纳依据，不改代码、不重发评审'
              : '原会话只读核对当前版本、分项票和未结讨论'
      const sent = s.review.delivery
      if (sent === 'started') return row('active', detail + '，原会话已接手', next)
      if (sent === 'resume_failed') return row('gap', detail + '。' + resumeIssue, resumeNext)
      if (r.eligibleAt && !sent) {
        const due = ts(r.eligibleAt) <= end
        return row(
          due ? 'gap' : 'wait',
          detail + (due ? '，已到可执行时间，尚无接手回执' : '，原端已安排，尚未到可执行时间'),
          due ? '核对原调度和原会话的接手记录，不重复派发' : '等待原调度回报实际接手，不重复派发',
        )
      }
      if (sent || s.wired === false)
        return row(
          'gap',
          detail + (sent === 'queued' ? '，已入队，等待接手' : '，接续待核对'),
          '核对原会话，不重复派发',
        )
      return row('go', detail, next)
    }
    if (s.verificationStop)
      return s.verifiedStop
        ? waiting('原端已确认停止验证，仍跟进评论', '原评审出现新评论')
        : row('gap', '已要求停止验证，原端尚未确认', '核实验证是否停下。评审意见继续交回原会话')
    if (d.goal === 'analysis')
      return s.closed
        ? row('done', '已交付评论分析', '到这里结束。没有授权修复或合入')
        : waiting('只授权评审分析', '原评审出现新评论')
    if (s.ambiguousRevision)
      return row('gap', '同一时刻出现不同候选构建或来源', '由原负责人读回当前构建，再核对该版本的验证证据')
    if (s.disputedDeployment)
      return row('gap', '实际生产构建、变更或观察约定有冲突', '核对原部署和本项包含关系，暂不验收或重复派发')
    if (
      d.goal === 'production' &&
      s.deployed &&
      (!p?.authorized || p.conflict || p.after || s.deployed !== s.rev)
    )
      return row('gap', '实际部署与已核对的放行证据无法对应', '保留观察结果，先核对批次，当前不能验收')
    if (d.goal === 'watch' || s.deployed) {
      const count = s.accepted.size
      const goal = observationWindows(d, s)
      if (s.conflict) return row('gap', '同一观察时段有冲突数据', '先核查原始采集，暂不能通过')
      if (s.incidents.size)
        return investigation('生产观察发现异常', '由原负责人核查异常原因，生产操作沿用现有授权')
      // The first observation and the receipt may arrive together. The
      // finding belongs to that one handoff, never a separate investigation.
      const handoff = s.deployed && !s.listening && s.wired !== false && s.checkpoint
      if (s.issue && !handoff) return row('go', '生产观察发现异常', '原负责人继续排查，生产操作沿用现有授权')
      const detail =
        (s.issue ? '生产观察发现异常，' : '') +
        (s.rechecking ? '复验 · ' : '') +
        '有效时段 ' +
        count +
        ' / ' +
        goal +
        (s.samples.size > count ? '，空窗或采集不全未计入' : '')
      if (!s.issue && count >= goal) return row('done', detail, '本次验收条件已满足，不推断根因已消除')
      if (handoff) {
        const info = s.deployed + ' 已上线，' + detail
        if (handoff.state === 'started') return row('active', info, '原会话已接手，等待实际生产观察')
        if (handoff.state === 'resume_failed') return row('gap', info + '。' + resumeIssue, resumeNext)
        if (handoff.state)
          return row(
            'gap',
            info,
            handoff.state === 'queued'
              ? '观察已入队，原会话尚未确认接手'
              : '投递待确认，先核对原会话，不重复派发',
          )
        return row('go', info, '由原会话核对本项的生产观察，不重复发布', { releaseCheck: handoff.id })
      }
      return waiting(detail, '下次同构建且有真实请求的完整生产记录')
    }
    if (d.goal !== 'test' && d.goal !== 'production') fail('未知委托类型')
    if (s.rework && s.rework.patch === s.review?.view.patch && !s.review.view.closed)
      return row('active', s.rework.patch + ' · 原会话已接手修改', '等新版和约定环境的实测结果，再递交评审')
    if (!s.rev) return row('go', '尚无候选构建', '核对评审修订与目标构建的对应关系')
    const failed = s.failure
      ? [s.rev, s.failure.kind === 'ci' ? '' : d.env, proofName[s.failure.kind] + '失败', s.failure.note]
          .filter(Boolean)
          .join(' · ')
      : ''
    const investigate = '核对失败原因和已有处理，按原委托补齐当前构建的验证'
    if (d.goal === 'test' && s.checkpoint) {
      const info =
        failed ||
        (s.stage ? s.rev + ' 已部署到 ' + d.env + '，还缺实测' : s.rev + ' 已通过 CI，尚未见到目标部署')
      const extra = { checkpoint: s.checkpoint.id }
      if (s.checkpoint.state === 'started' && s.listening) {
        const condition = failed
          ? '等待原端回报处理结果'
          : s.stage
            ? '等待目标环境实测结果'
            : '等待 ' + d.env + ' 的实际部署回执'
        return row('wait', info, s.listening.note || condition, extra)
      }
      if (s.checkpoint.state === 'started')
        return row('active', info, '原会话已接手这一步，等实际结果', extra)
      if (s.checkpoint.state === 'resume_failed')
        return row('gap', info + '。' + resumeIssue, resumeNext, extra)
      if (s.checkpoint.state)
        return row(
          'gap',
          info,
          s.checkpoint.state === 'queued'
            ? '本步已入队，待原会话确认接手'
            : '接续尚未确认，先核对原会话，避免重复执行',
          extra,
        )
      return row(
        'go',
        info,
        failed
          ? investigate
          : s.stage
            ? '在约定的测试环境补齐当前构建的实测证据'
            : '先查 ' + d.env + ' 是否已部署，再按原委托继续',
        extra,
      )
    }
    if (failed) return row('go', failed, investigate)
    if (!s.ci) return waiting(s.rev + ' 尚无 CI 通过记录', '当前构建的 CI 结果')
    if (!s.stage) return row('go', s.rev + ' 已通过 CI', '先查 ' + d.env + ' 是否已经部署该构建，再做实测')
    if (!s.test)
      return row(
        'go',
        s.rev + ' 已部署到 ' + d.env + (s.withdrawn ? '，旧实测已撤回' : '，还缺实测'),
        '在约定的测试环境补齐当前构建的实测证据',
      )
    if (d.goal === 'test')
      return row('done', '已在 ' + d.env + ' 实测 ' + s.rev, '委托到此结束，没有生产权限')
    if (p?.shipped) return row('gap', '生产部署未覆盖这一项', '核对实际清单，不能借用同批其他事项的结果')
    return row('wait', '已在 ' + d.env + ' 实测 ' + s.rev, '等同批发布的实际结果，整批只问一次')
  }
  const items = [...defs.values()].map(describe)
  // One person's review queue is shared across projects. Only additional
  // discretionary changes pause. The assigned work itself stays actionable.
  const authorReviews = items.filter((i) => i.review?.offer).length
  if (authorReviews)
    for (const item of items) {
      if (item.exploreUntil && !item.stopKind && item.status !== 'done') item.pendingReviews = authorReviews
    }
  // An old acknowledgement is evidence of handoff, not a heartbeat. Use
  // occurrence time, so late delivery and duplicate notices cannot refresh it.
  const evidence = new Map<string, string>()
  for (const row of timeline) {
    if (row.reason || row.kind === 'delivery' || row.kind === 'offline' || row.kind === 'routine') continue
    evidence.set(row.ref, row.at)
    if (row.kind === 'released')
      for (const id of Object.keys(row.builds)) if (groups.get(id) === row.ref) evidence.set(id, row.at)
  }
  for (const item of items) {
    const last = evidence.get(item.id)
    if (!last) continue
    item.lastEvidenceAt = last
    if (item.status !== 'active') continue
    const quiet = Math.floor((end - ts(last)) / 86400000)
    if (quiet >= 7) {
      item.silentDays = quiet
      item.detail = '已接手，' + quiet + ' 天没有新进展回报。' + item.detail
      item.next = '先核对原会话是否仍在执行或等待。保留已有接手记录，不重复派工'
    }
  }
  const rank = Object.keys(labels) as Status[]
  items.sort(
    (a, b) => Number(!!b.urgent) - Number(!!a.urgent) || rank.indexOf(a.status) - rank.indexOf(b.status),
  )
  const stats: ReplayStats = {
    work: data.work.length,
    batches: batches.length,
    authorReviews,
    projects: projects.size,
    visible,
    distinct: events.size,
    duplicates,
    ignored: timeline.filter((x) => x.reason).length,
    risk: 0,
    ask: 0,
    gap: 0,
    go: 0,
    active: 0,
    wait: 0,
    done: 0,
    stop: 0,
    idle: 0,
  }
  for (const item of items) stats[item.status]++
  return { asOf, stats, items, timeline }
}
