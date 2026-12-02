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
export const retainedInputLabel = '输入已保留'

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
