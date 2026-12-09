import { Fragment, useState } from 'react'
import type { ReactNode } from 'react'
import { api, Icon, listAll, useApp, useData } from './shared'
import type { Row } from './shared'

export type ListPage = { items: Row[]; next_cursor?: string; total_count?: number }
type ExecutionProject = { id: string; title: string; default_cwd?: string }

export function useExecutionProjects(enabled: boolean) {
  return useData('execution-projects', signal => listAll<ExecutionProject>('/missions?kind=project&view=summary', signal), enabled)
}

export function ProjectSelect({ value, onChange, projects, disabled }: {
  value: string; onChange(value: string): void; projects?: ExecutionProject[]; disabled: boolean
}) {
  return <select aria-label="关联项目" value={value} onChange={event => onChange(event.target.value)} disabled={disabled}>
    <option value="">不关联项目</option>
    {value && !projects?.some(item => item.id === value) && <option value={value}>{value}</option>}
    {projects?.map(item => <option key={item.id} value={item.id}>{item.title}</option>)}
  </select>
}

export function withQuery(path: string, values: Record<string, string | undefined>) {
  const query = new URLSearchParams()
  for (const [name, value] of Object.entries(values)) {
    if (value) query.set(name, value)
  }
  return query.size ? `${path}?${query}` : path
}

export function useList<T extends ListPage = ListPage>(path: string, enabled = true, refreshAfter?: (data?: T) => number | undefined) {
  const [pages, setPages] = useState<string[]>([''])
  const cursor = pages[pages.length - 1]
  const url = cursor ? `${path}${path.includes('?') ? '&' : '?'}cursor=${encodeURIComponent(cursor)}` : path
  const result = useData<T>(url, signal => api<T>(url, { signal }), enabled, refreshAfter)
  const next = result.data?.next_cursor
  return {
    ...result,
    first: pages.length > 1 ? () => setPages(['']) : undefined,
    previous: pages.length > 1 ? () => setPages(pages.slice(0, -1)) : undefined,
    next: next && next !== cursor ? () => setPages([...pages, next]) : undefined,
  }
}

export function Pagination({ previous, next }: { previous?: () => void; next?: () => void }) {
  if (!previous && !next) return null
  return <div className="tablefoot">
    {previous ? <button className="link" type="button" onClick={previous}>上一页</button> : <span />}
    {next && <button className="link" type="button" onClick={next}>下一页 <Icon name="chevron" size={13} /></button>}
  </div>
}

export function Tag({ children, tone = '' }: { children: ReactNode; tone?: string }) {
  return <span className={`tag ${tone}`}>{children}</span>
}

export function Facts({ entries }: { entries: [string, ReactNode][] }) {
  return <dl className="drawer-facts">{entries.map(([label, value]) => (
    <Fragment key={label}><dt>{label}</dt><dd>{value ?? '—'}</dd></Fragment>
  ))}</dl>
}

export function Section({ title, children }: { title: string; children: ReactNode }) {
  return <section className="drawer-section"><h3>{title}</h3>{children}</section>
}

export function ErrorNote({ children }: { children: ReactNode }) {
  return <div className="inline-alert" role="alert"><Icon name="alert" size={15} /><span>{children}</span></div>
}

export function textError(error: unknown) {
  return error instanceof Error ? error.message : String(error)
}

export function stamp(value: string | undefined, zone?: string) {
  if (!value) return '—'
  const time = new Date(value)
  if (Number.isNaN(time.getTime())) return value
  const options: Intl.DateTimeFormatOptions = { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }
  try {
    return new Intl.DateTimeFormat('zh-CN', { ...options, timeZone: zone || undefined }).format(time)
  } catch {
    return new Intl.DateTimeFormat('zh-CN', options).format(time)
  }
}

export function firstLine(prompt: string | undefined, fallback: string) {
  return prompt?.trim().split('\n')[0] || fallback
}

export function profileOf(row: Row) {
  if (row.profile === 'pmc-readonly' || isMergeWait(row)) return 'PMC 只读核对'
  const profile = row.profile || (row.role === 'manager' ? 'dsh' : 'codex')
  return profile === 'codex' ? 'Codex · HC' : profile === 'dsh' ? 'DSH Headless' : profile
}

export function rowTarget(row: Row) {
  if (!row.target) return '独立执行'
  if (row.target_kind === 'manager') return row.target === 'default' ? '默认 Manager' : `Manager · ${row.target}`
  return row.target
}

export function TargetLink({ row }: { row: Row }) {
  const { open } = useApp()
  return row.target && ['work', 'artifact', 'mission'].includes(row.target_kind)
    ? <button className="link" type="button" onClick={() => open(row.target_kind, row.target)}>{rowTarget(row)}</button>
    : <>{rowTarget(row)}</>
}

export const queueLabels: Record<string, [string, string]> = {
  runtime_unavailable: ['执行环境不可用', 'amber'],
  capacity: ['等待执行槽', 'blue'],
  active_scope: ['等待当前执行收尾', 'blue'],
  reconcile: ['待核对', 'amber'],
  manual_hold: ['手动接管', 'amber'],
  inactive_target: ['责任已暂停或结项', ''],
  artifact_outside_window: ['超出 SCM 活动范围', ''],
  artifact_activity_unknown: ['尚未确认 SCM 活动', 'amber'],
  merge_detail_unconfirmed: ['等待合入详情复核', 'amber'],
}

const scheduleStates: Record<string, [string, string]> = {
  active: ['已启用', 'green'],
  paused: ['已暂停', ''],
  cancelled: ['已取消', ''],
  completed: ['本次安排已入队', 'blue'],
}

const timingLabels: Record<string, string> = { at: '指定时间', after: '延时', every: '固定间隔', cron: 'Cron' }

export function isMergeWait(row: Row) {
  return row.timing_kind === 'gitlab_merged' || row.timing_kind === 'gerrit_merged'
}

export function mergeWaitChange(row: Row) {
  return row.timing_kind === 'gerrit_merged' ? 'Gerrit CR' : 'GitLab MR'
}

export function mergeFollowupPending(schedule: Row) {
  return ['queued', 'parked', 'claimed'].includes(schedule.merge_followup_state)
}

function scheduleState(schedule: Row): [string, string] {
  if (isMergeWait(schedule) && schedule.state === 'paused' && schedule.last_dispatch_at &&
      schedule.merge_followup_state === 'cancelled' && !schedule.latest_run) return ['已暂停，核对已撤销', '']
  if (isMergeWait(schedule) && schedule.state === 'completed') {
    if (schedule.merge_wait_outcome?.reason === 'merged_before_arm') return ['登记时已合入，未派工', '']
    if (schedule.latest_run?.status === 'finished') return ['已只读核对', 'green']
    if (mergeFollowupPending(schedule)) return ['已触发，等待原工作接续', 'blue']
    if (schedule.merge_followup_state === 'expired') return ['输入已过期', '']
    if (schedule.merge_followup_state === 'cancelled') return ['输入已取消', '']
    return ['已触发，暂无核对回执', '']
  }
  return scheduleStates[schedule.state] || [schedule.state || '未知', 'amber']
}

export function scheduleTitle(schedule: Row) {
  if (isMergeWait(schedule)) {
    const change = mergeWaitChange(schedule)
    if (schedule.merge_wait_outcome?.reason === 'merged_before_arm') return `${change} 合入等待回执`
    if (schedule.timing_kind === 'gerrit_merged') {
      if (schedule.latest_run?.status === 'finished') return 'Gerrit CR 合入核对回执'
      return schedule.state === 'active' ? '等待 Gerrit CR 合入证据' : 'Gerrit CR 合入核对'
    }
    return `等待 ${change} 合入`
  }
  return firstLine(schedule.prompt, schedule.skill || schedule.id)
}

export function timing(schedule: Row) {
  if (isMergeWait(schedule)) return '一次核对'
  return [timingLabels[schedule.timing_kind], schedule.timing_spec].filter(Boolean).join(' · ')
}

export function whenDue(schedule: Row) {
  if (schedule.state !== 'active') return scheduleState(schedule)[0]
  if (schedule.timing_kind === 'gerrit_merged') return '等待可核实的合入时间证据'
  if (isMergeWait(schedule)) return '等待合入'
  if (!schedule.next_due_at) return '暂无下一次安排'
  return stamp(schedule.next_due_at, schedule.timezone)
}

export function ScheduleTag({ row }: { row: Row }) {
  const [label, tone] = scheduleState(row)
  return <Tag tone={tone}>{label}</Tag>
}

const runStates: Record<string, [string, string, string]> = {
  queued: ['待执行', '', 'clock'],
  starting: ['启动中', 'blue', 'progress'],
  running: ['执行中', 'blue', 'activity'],
  finished: ['已结算', 'green', 'checkcircle'],
  failed: ['执行异常', 'amber', 'alert'],
  unknown: ['状态未知', 'amber', 'alert'],
  cancelled: ['已取消', '', 'circle'],
}

export function runInfo(run: Row) {
  return runStates[run.status] || ['状态未知', 'amber', 'alert']
}

export function RunTag({ run, showStatus = false }: { run: Row; showStatus?: boolean }) {
  const [label, tone] = runInfo(run)
  const notice = run.needs_review ? '待核对' : run.manual_hold ? '手动接管' : ''
  return <>
    {(showStatus || !notice) && <Tag tone={tone}>{label}</Tag>}
    {notice && <Tag tone="amber">{notice}</Tag>}
  </>
}

// Use only the current phase's observed boundaries. A later attempt has its own start.
export function runDuration(run: Row) {
  const queued = run.status === 'queued'
  const start = Date.parse(queued ? run.created_at : run.started_at)
  const end = run.ended_at ? Date.parse(run.ended_at)
    : !run.location_reason && (queued || run.status === 'running') ? Date.now() : NaN
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return undefined
  const minutes = Math.floor((end - start) / 60000)
  const duration = minutes < 1 ? '不足 1 分钟' : minutes < 60 ? `${minutes} 分钟` : `${Math.floor(minutes / 60)} 小时 ${minutes % 60} 分钟`
  return `${queued ? '排队' : '本次执行'} ${duration}`
}

export function runRole(run: Row) {
  if (run.profile === 'pmc-readonly') return 'PMC 只读核对'
  if (run.role === 'manager') return 'Manager'
  if (run.role === 'worker') return 'Worker'
}

export function runTitle(run: Row) {
  return firstLine(run.prompt, run.role === 'manager' ? 'Manager 执行' : run.id)
}

export function runtimeActive(run: Row | undefined) {
  return run && ['starting', 'running', 'unknown'].includes(run.status)
}

export function requestID() {
  return globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
}
