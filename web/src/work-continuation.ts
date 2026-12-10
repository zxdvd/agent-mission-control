import { workPreviewText } from './overview-results'

export type WorkNextStep = {
  kind: 'merged' | 'closed' | 'abandoned'
  artifact_id: string
  artifact_title: string
  source: 'discovery' | 'detail'
  recorded_at: string
  handoff_at: string
  merged: number
  open: number
  closed: number
  unknown: number
}

export const workLifecycleLabels = { merged: '已合并', closed: '变更已关闭', abandoned: '变更已放弃' }
export const workLifecycleSources = { discovery: '来源列表', detail: '产物详情' }
export const retainedInputLabel = '保留的输入未排队，不会自动执行'
export const noPendingQuestion = '暂无待你答复的问题'
export const unknownWaitCondition = '具体等待条件未记录'

export function recordedWaitCondition(blockedReason?: string, report?: ExecutionReport) {
  return workPreviewText(blockedReason) || ((report?.kind === 'execution_waiting' || report?.kind === 'execution_blocked')
    ? workPreviewText(report.summary) : '')
}

export const managedWorkLabel = '有纳管产物'

export function workNextStepText(step: WorkNextStep) {
  if (step.merged && !(step.open || step.closed || step.unknown)) return '关联代码已合并 · 核对后续安排'
  const counts = [
    step.merged && `${step.merged} 项已合并`,
    step.open && `${step.open} 项开放`,
    step.closed && `${step.closed} 项已关闭或放弃`,
    step.unknown && `${step.unknown} 项状态待核对`,
  ].filter(Boolean).join('、')
  return `关联代码 ${counts} · 核对后续安排`
}

export function workDisplayName(value: string | undefined, fallback: string) {
  const text = value?.trim()
  // Generated object IDs and native session UUIDs can also be imported as titles.
  if (!text || /^(?:(?:W|R|S|Ssn|A|AT|V|U|M)_[0-9a-f]{16}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$/i.test(text)) return fallback
  return text
}

export const executionMilestones: Record<string, string> = {
  execution_started: '已开工',
  execution_progress: '阶段推进',
  execution_waiting: '等待中',
  execution_blocked: '遇到阻塞',
  execution_delivered: '本次交付已记录',
}

export type ExecutionReport = { id: string; actor: string; run_id: string; kind: string; recorded_at: string; summary: string }

export function executionReportLabel(report: ExecutionReport) {
  const source = report.run_id ? 'PMC Worker' : '外部执行方 ' + report.actor
  return source + ' 上报 · ' + executionMilestones[report.kind]
}
