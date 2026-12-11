import { Fragment } from 'react'
import type { ReactNode } from 'react'
import { Icon } from './shared'

export type Page<T> = { items: T[]; next_cursor: string }
export type Coverage = { state: string; confirmed_zero: boolean }
export type DeliveryScope = { counts: Record<string, number>; coverage: Coverage; ready_coverage?: Coverage }

export function coverageFor(scope: DeliveryScope, view: string) {
  return view === 'ready' ? scope.ready_coverage ?? scope.coverage : scope.coverage
}

export function deliveryEnvironment(query: URLSearchParams) {
  return query.get('environment')?.trim().toLowerCase() || 'production'
}

export type WorkLink = { work_id: string; artifact_id: string; relation: string; title?: string; note?: string }
type GerritReviewComment = {
  id?: string; author?: { name?: string; username?: string; email?: string }; message?: string
  date?: string; updated?: string; line?: number; patch_set?: number; _revision_number?: number; unresolved?: boolean
  last_known?: boolean; last_known_unresolved?: boolean
}
export type Artifact = {
  id: string; title: string; uri: string; project: string; kind: string; revision: number
  hidden: boolean; labels: string[]; discovery_reasons: string[]; management_mode: string
  primary_followup_kind: string; primary_followup_ref: string; runtime_binding: string
  observation_supported: boolean; observed_at: string; checked_at: string; last_error: string
  snapshot: {
    revision?: string; base_revision?: string; external_created_at?: string; external_labels?: string[] | Record<string, unknown>
    transport?: string; feedback_coverage?: string
    comments?: Record<string, (GerritReviewComment | null)[] | null>; messages?: (GerritReviewComment | null)[]
  }
  delivery: {
    review_steps?: string[]; personal_review?: string; review: string; review_assignment?: string; mine?: boolean; merge: string; merge_source?: string; mergeability: string; freshness: string; verification: string
    deployment: string; environment: string; ever_deployed: boolean; deployment_observed_at: string; gerrit_watch_baseline?: boolean
  }
  work?: WorkLink[]
}

export type Verification = {
  id: string; kind: string; verdict: string; summary: string; independence: string; observed_at: string
  environment: string; source_work: string; supersedes: string; target_refs: string[]
  subject: { uri: string; revision: string; base_revision: string; scope: string }
  applicability?: string; reviewer: Record<string, unknown>; evidence: unknown[]; evidence_refs: string[]
  findings: unknown[]; details: Record<string, unknown>
}

export type Option = readonly [value: string, label: string]
export function deliveryViewOptions(options: Option[], scope: string): Option[] {
  if (scope !== 'review') return options
  return options.map(option => option[0] === 'pending' ? ['pending', '外部评审中'] : option)
}

export const reviewOptions: Option[] = [
  ['not_requested', '未请求评审'], ['pending', '评审中'], ['feedback', '有评审意见'],
  ['approved', '评审通过'], ['unknown', '未确认'],
]
export const relations: Option[] = [
  ['produces', '实际产出'], ['related', '相关'], ['reference', '参考'], ['covers', '发布覆盖'],
]
export const verificationKinds: Option[] = [
  ['test', '测试'], ['independent_review', '独立代码 Review'], ['self_check', '自查'],
  ['external_review', '外部评审'], ['acceptance', '验收'], ['deployment', '部署记录'], ['production_check', '生产观察'],
]
export const independenceOptions: Option[] = [
  ['unknown', '独立性未确认'], ['verified', '已核实独立回执'], ['reported', '执行者登记'], ['not_independent', '同一执行上下文'],
]
export const verificationVerdicts: Option[] = [['passed', '通过'], ['failed', '未通过'], ['inconclusive', '结论未确认']]
export const deploymentVerdicts: Option[] = [
  ['confirmed', '已确认部署'], ['rolled_back', '已知回滚'], ['withdrawn', '已撤销确认'],
  ['unconfirmed', '部署未确认'], ['attempted', '已尝试'], ['failed', '部署失败'],
]

export function optionLabel(options: Option[], value: string) {
  return options.find(([key]) => value === key)?.[1] ?? value
}

export function Options({ values }: { values: Option[] }) {
  return <>{values.map(([value, label]) => <option key={value} value={value}>{label}</option>)}</>
}

export function Tag({ children, color = '', icon, title }: { children: ReactNode; color?: string; icon?: string; title?: string }) {
  return <span className={`tag ${color}`.trim()} title={title}>{icon && <Icon name={icon} size="sm" />}{children}</span>
}

export function ReviewNext({ artifact, compact = false }: { artifact: Artifact; compact?: boolean }) {
  const d = artifact.delivery
  if (d.merge !== 'open') return null
  const steps: Record<string, string> = {
    merge_conflict: '合并冲突', rebase_required: '需要 rebase', changes_requested: '评审要求修改', unresolved_discussion: '行内讨论待处理',
    merge_conflict_unknown: '冲突状态未确认',
    waiting_review: !compact && artifact.kind === 'gerrit_change' ? '等人评审（Code-Review）' : '等人评审',
    waiting_checks: !compact && artifact.kind === 'gerrit_change' ? '等必需检查（Verified）' : '等必需检查',
    ci_in_progress: 'CI 运行中', ci_failed: 'CI 未通过', ready: '已满足合并条件', unknown: '提交条件待同步',
  }
  const personal: Record<string, string> = { review_satisfied: '外部评审已满足', reviewed: '我已审过此版本', re_review: '新版本待我重审', awaiting_review: '当前版本待我评审' }
  const vote = personal[d.personal_review ?? ''] ?? (d.review_assignment === 'assigned' ? '已指派给我，个人评审记录待同步' : '')
  const labels = [...(d.review_steps ?? []).map(step => steps[step] ?? step), vote && (d.freshness === 'fresh' ? vote : '上次记录 · ' + vote)].filter(Boolean)
  return labels.length ? <div className="evidence-caption">{labels.join(' · ')}</div> : null
}

export function DeliveryLabel({ artifact: a, field }: { artifact: Artifact; field: 'review' | 'merge' | 'verification' | 'deployment' }) {
  const facts = a.delivery
  const stale = facts.freshness === 'stale'
  if ((field === 'merge' || field === 'review') && !a.observation_supported) return <span className="faint">—</span>
  switch (field) {
    case 'review': {
      const known = optionLabel(reviewOptions, facts.review) || '未确认'
      const color = facts.review === 'approved' ? 'green' : ['feedback', 'not_requested'].includes(facts.review) ? 'amber' : ''
      return <Tag color={stale ? '' : color}>{stale && facts.review && facts.review !== 'unknown' ? `上次：${known}` : known}</Tag>
    }
    case 'merge': {
      const label = ({ open: 'Open', merged: 'Merged', closed: 'Closed', abandoned: 'Abandoned', unknown: '未知' })[facts.merge] ?? facts.merge
      const listConfirmed = facts.merge_source === 'discovery'
      const historical = stale && !listConfirmed
      const merged = !historical && facts.merge === 'merged'
      return <Tag color={merged ? 'green' : ''} icon={merged ? 'check' : undefined}
        title={listConfirmed ? '来源列表确认的合并状态' : undefined}>
        {historical && facts.merge !== 'unknown' ? `上次：${label}` : label}
      </Tag>
    }
    case 'verification':
      switch (facts.verification) {
        case 'passed': return <Tag color={stale ? '' : 'green'} icon={stale ? undefined : 'check'}>{stale ? '历史通过 · 待核对' : '当前版本通过'}</Tag>
        case 'historical': return <Tag color="amber">旧版本证据</Tag>
        case 'partial': return <Tag color="amber">范围有限</Tag>
        case 'failed': return <Tag color="red">有未解决发现</Tag>
        default: return <Tag>未确认</Tag>
      }
    case 'deployment':
      if (!a.observation_supported && facts.deployment === 'unconfirmed') return <span className="faint">—</span>
      return <Tag color={facts.deployment === 'confirmed' ? 'green' : facts.deployment === 'rolled_back' ? 'amber' : ''}>
        {optionLabel(deploymentVerdicts, facts.deployment)}
      </Tag>
  }
}

export function observedApplicability(item: Verification, artifact?: Artifact) {
  if (item.applicability !== 'current') return item.applicability
  if (artifact?.delivery.freshness === 'stale') return 'stale'
  if (artifact?.delivery.freshness !== 'fresh') return 'unknown'
  const baseMatches = (item.kind === 'production_check' && !item.subject.base_revision) ||
    (artifact.snapshot.base_revision || '') === (item.subject.base_revision || '')
  return artifact.snapshot.revision === item.subject.revision && baseMatches ? 'current' : 'historical'
}

export function applicabilityLabel(applicability?: string) {
  return ({ current: '当前版本适用', historical: '旧版本证据', stale: '历史证据 · 待核对', partial: '范围有限', different_subject: '关联参考', superseded: '已被替代', unknown: '适用性未确认' })[applicability ?? '']
}

export function formatDate(value?: string) {
  if (!value) return '—'
  const time = new Date(value)
  if (!Number.isFinite(time.valueOf())) return value
  return new Intl.DateTimeFormat('zh-CN', { dateStyle: 'medium', timeStyle: 'short' }).format(time)
}

function relativeDate(value: string) {
  const time = Date.parse(value)
  if (!Number.isFinite(time)) return formatDate(value)
  const minutes = Math.max(0, Math.floor((Date.now() - time) / 60000))
  if (minutes === 0) return '刚刚'
  if (minutes < 60) return `${minutes} 分钟前`
  if (minutes < 1440) return `${Math.floor(minutes / 60)} 小时前`
  return formatDate(value)
}

export function Freshness({ artifact: a }: { artifact: Artifact }) {
  switch (a.delivery.freshness) {
    case 'unsupported': return <div className="sync-cell">不支持自动观察<div className="subsync">手工记录</div></div>
    case 'stale': return <div className="sync-cell" title={a.last_error || undefined}>
      <span className="bad"><Icon name="alert" size="sm" /> {a.last_error ? '同步失败' : '同步待核对'}</span>
      <div className="subsync">{a.observed_at ? `上次成功 ${relativeDate(a.observed_at)}` : '尚无成功快照'}</div>
    </div>
    case 'initial': return <div className="sync-cell"><span className="pending"><Icon name="clock" size="sm" /> 等待首次同步</span><div className="subsync">{a.delivery.merge_source === 'discovery' ? '详情状态待核对' : '状态未知'}</div></div>
    default: return <div className="sync-cell" title={formatDate(a.observed_at)}>{relativeDate(a.observed_at)}<div className="subsync">最近确认</div></div>
  }
}

export function artifactRef(a: Artifact) {
  if (a.kind === 'gitlab_mr') {
    const match = a.uri.match(/\/merge_requests\/(\d+)(?:[/?#]|$)/)
    if (match) return `!${match[1]}`
  }
  if (a.kind === 'gerrit_change') {
    const match = a.uri.match(/\/(?:\+\/|c\/)(\d+)(?:[/?#]|$)/)
    if (match) return `CR ${match[1]}`
  }
  return a.id
}

export function platformName(a: Artifact) {
  if (a.kind === 'gitlab_mr') return 'GitLab'
  if (a.kind === 'gerrit_change') return 'Gerrit'
  return '其他'
}

export function externalURL(uri: string) {
  try {
    const url = new URL(uri)
    if (url.protocol === 'https:' || url.protocol === 'http:') return url.href
  } catch { /* Non-web references are available as text. */ }
  return undefined
}

export function externalLabels(a: Artifact) {
  const value = a.snapshot.external_labels
  if (Array.isArray(value)) return value
  return Object.keys(value ?? {}).sort()
}

export function Section({ title, children }: { title: ReactNode; children: ReactNode }) {
  return <section className="drawer-section"><h3>{title}</h3>{children}</section>
}

export function Facts({ entries }: { entries: [ReactNode, ReactNode][] }) {
  return <dl className="drawer-facts">{entries.map(([label, content], index) => <Fragment key={index}><dt>{label}</dt><dd>{content}</dd></Fragment>)}</dl>
}

export function errorText(error: unknown) {
  return error instanceof Error ? error.message : '操作失败，请重试'
}
