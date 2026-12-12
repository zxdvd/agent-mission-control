import type { ProjectView } from '../web.ts'

const names = {
  connecting: '正在连接',
  active: '目标推进中',
  paused: '已暂停',
  complete: '目标已完成',
  blocked: '遇到阻塞',
  usageLimited: '用量受限',
  budgetLimited: '预算已到',
  error: '未能推进',
  replied: '本轮已结束',
  closing: '正在收尾',
  message: '处理反馈中',
  external: '原会话未见结束记录',
  missing: '记录不可用',
  approval: '需要确认',
  action: '需要你',
  waiting: '等待外部',
  done: '无需你',
  unmarked: '待查看',
  unknown: '状态未知'
}

type Status = keyof typeof names
export function statusName(key?: string) {
  return key && Object.hasOwn(names, key) ? names[key as Status] : undefined
}

function status(p: ProjectView): Status {
  const { state, goal, last } = p
  if (state?.approvals.length) return 'approval'
  if (state?.running) {
    if (state.status === 'active') return state.message ? 'message' : 'active'
    return state.inTurn ? 'closing' : 'connecting'
  }
  if (!last) return 'missing'
  if (last.busy) return 'external'
  const key = goal?.status || state?.status
  if (key === 'budgetLimited' || key === 'usageLimited') return key
  if (state?.status === 'error') return 'error'
  if (last.handoff === 'action' && p.dismissedTurn === last.turn) return 'replied'
  if (last.result) return last.handoff
  return statusName(key) ? (key as Status) : 'unknown'
}

export function describe(p: ProjectView) {
  const kind = status(p)
  const limited = kind === 'budgetLimited' || kind === 'usageLimited'
  const busy = !!(p.state?.running || p.last?.busy)
  const decisions = (p.followups || []).filter((row) => !row.at)
  const scheduled = (p.followups || []).filter((row) => row.at).sort((a, b) => a.at! - b.at!)
  const attention =
    decisions.length > 0 ||
    kind === 'approval' ||
    (!busy && p.last?.handoff === 'action' && p.dismissedTurn !== p.last.turn)
  const blocked = !busy && (p.goal?.status || p.state?.status) === 'blocked'
  const label =
    attention && kind !== 'approval'
      ? names.action
      : kind === 'unknown'
        ? p.last?.state || names.unknown
        : names[kind]
  const goal = p.goal || p.state
  const goalName = p.goal?.status === 'active' ? '已有原生目标' : statusName(goal?.status)
  const tokens =
    !busy && goal && !p.state?.message && goal.used != null
      ? '目标累计 ' +
        goal.used.toLocaleString('zh-CN') +
        (goal.budget ? ' / ' + goal.budget.toLocaleString('zh-CN') : '')
      : ''
  const details = [
    label,
    goalName !== label && goalName,
    p.state && !p.state.message && p.state.rounds > 0 && '本次托管 ' + p.state.rounds + ' 轮',
    tokens
  ]
    .filter(Boolean)
    .join(' · ')
  return { kind, attention, limited, blocked, busy, label, details, decisions, scheduled }
}
