import { links } from '../followups.ts'
import type { ProjectView } from '../web.ts'

const names = {
  connecting: '正在连接',
  active: '目标推进中',
  paused: '已暂停',
  interrupted: '目标待接续',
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
  done: '本轮无需回应',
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
  if (key === 'paused') return 'paused'
  if (p.canResume) return 'interrupted'
  if (p.error || state?.status === 'error') return 'error'
  if (last.handoff === 'action' && p.dismissedTurn === last.turn) return 'replied'
  if (last.result) return last.handoff
  return statusName(key) ? (key as Status) : 'unknown'
}

function wakeSource(p: ProjectView, reason: string) {
  const urls = links(reason)
  const watch = p.reviews?.find((w) => urls.some((url) => url === w.uri))
  if (!watch) {
    const request = p.reviewRequests?.find((row) => urls.includes(row.uri))
    if (!request) return '尚无自动唤醒安排'
    return request.error ? '尚未登记 · ' + request.error : 'PMC 正在登记评审'
  }
  if (watch.receipt?.merged) return watch.marker ? '合入回执 · ' + watch.status : '该评审已合入，尚无自动唤醒安排'
  if (watch.warning) return watch.warning
  const events = ['新评论', watch.followCI && 'CI 失败', watch.afterMerge && '合入']
  return '该评审仅跟进' + events.filter(Boolean).join('、')
}

export function describe(p: ProjectView) {
  const kind = status(p)
  const limited = kind === 'budgetLimited' || kind === 'usageLimited'
  const busy = !!(p.state?.running || p.last?.busy)
  const decisions = (p.followups || []).filter((row) => !row.at && !row.external)
  const unresolved = (row: NonNullable<ProjectView['followups']>[number]) =>
    row.at && row.sent && !row.marker && row.delivery !== 'retired'
  const waiting = (p.followups || [])
    .filter((row) => row.external || unresolved(row))
    .map((row) => ({
      ...row,
      source: unresolved(row) ? row.status + '，未确认结案，没有后续安排' : wakeSource(p, row.reason)
    }))
  const needsReview = waiting.some(w => w.sent) || !!p.reviewRequests?.some(r => r.error)
  const batches = new Map<string, { labels: string[]; status: string }>()
  let deliveryIssue = false
  for (const row of [...(p.followups || []), ...(p.reviews || []), ...(p.checkpoint ? [p.checkpoint] : [])]) {
    if (!row.marker || row.delivery === 'received') continue
    if (row.delivery === 'failed' || row.delivery === 'unknown') deliveryIssue = true
    const batch = batches.get(row.marker) || { labels: [] as string[], status: row.status }
    batch.labels.push('title' in row ? row.title || row.uri : 'topic' in row ? row.topic : row.reason)
    batches.set(row.marker, batch)
  }
  const scheduled = (p.followups || []).filter((row) => row.at && !unresolved(row)).sort((a, b) => a.at! - b.at!)
  const recovery = p.last?.recent.some(
    (row) => row.turn === p.recovery?.startedTurn || row.turn === p.recovery?.turn
  )
    ? p.recovery
    : undefined
  const recoveryIssue =
    !busy &&
    (recovery?.state === 'failed' || recovery?.state === 'submitted') &&
    recovery.turn === p.last?.turn
  const recoveryNote =
    recovery &&
    {
      pending: '负责人请求恢复原目标',
      submitted: '已请求恢复，未确认启动',
      started: '已恢复原目标',
      failed: '未恢复原目标'
    }[recovery.state] +
      ' · ' +
      recovery.source +
      ' · ' +
      (recovery.error || recovery.reason)
  const userAction =
    kind === 'interrupted' ||
    decisions.length > 0 ||
    kind === 'approval' ||
    (!busy && p.last?.handoff === 'action' && p.dismissedTurn !== p.last.turn)
  const blocked = !busy && (p.goal?.status || p.state?.status) === 'blocked'
  const attention = userAction || recoveryIssue || deliveryIssue
  let label = kind === 'unknown' ? p.last?.state || names.unknown : names[kind]
  if (kind !== 'approval') {
    if (userAction && (kind !== 'interrupted' || decisions.length > 0)) label = names.action
    else if (recoveryIssue) label = '恢复待核实'
    else if (deliveryIssue) label = '投递待核实'
    else if (needsReview && !busy) label = '接续待查看'
    else if (['done', 'replied', 'complete'].includes(kind)) {
      if (waiting.length) label = '仍有等待'
      else if (scheduled.some(d => !d.sent || d.marker)) label = '仍有复查'
    }
  }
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
  return {
    kind,
    attention,
    limited,
    blocked,
    busy,
    label,
    details,
    decisions,
    scheduled,
    waiting,
    needsReview,
    batches,
    recoveryNote,
    recoveryIssue
  }
}

const sources: Record<string, string> = {
  goal: '原生目标',
  review: '评审动态',
  check: '到期复查',
  queue: '排队消息',
  exec: '命令行',
  message: '单次委托'
}

export function turnSource(
  row: { trigger: string; goalStart?: string; feedback?: boolean },
  recoveredBy?: string
) {
  const source = recoveredBy
    ? recoveredBy + '后恢复原目标'
    : row.goalStart === 'activation'
      ? '目标设定或恢复后启动'
      : row.goalStart === 'continuation' && !row.feedback
        ? '自动续接'
        : sources[row.trigger] || row.trigger || '来源未标明'
  return row.feedback ? source + ' · 轮内有补充' : source
}
