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
  offline: '原设备离线 · 当前未知',
  unknown: '状态未知'
}

type Status = keyof typeof names
export function statusName(key?: string) {
  return key && Object.hasOwn(names, key) ? names[key as Status] : undefined
}

function status(p: ProjectView): Status {
  const { state, goal, last } = p
  if(p.offline)return 'offline'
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
  if (last.result&&last.handoff==='unmarked'&&p.work?.some(w=>w.closed&&w.steps.some(s=>s.to===p.id&&s.turn===last.turn&&s.reply?.includes('【收尾】'))))return 'replied'
  if (last.result) return last.handoff
  return statusName(key) ? (key as Status) : 'unknown'
}

function wakeSource(p: ProjectView, row: NonNullable<ProjectView['followups']>[number]) {
  if(row.job){
    const {state,revision,warning,readAt}=row.job
    const label=[state,revision?.slice(0,10),readAt&&new Date(readAt).toLocaleString('zh-CN',{hour12:false})].filter(Boolean).join(' · ')
    const text=warning?'作业读取失败 · '+warning:row.sent?
      row.status+(row.marker?'':'，未确认结案，没有后续安排'):state?row.status:'作业尚未核实'
    return {source:[text,label].filter(Boolean).join(' · '),untracked:!!warning||!state||!!row.sent&&!row.marker,hasReview:false}
  }
  const urls = links(row.reason)
  const watches = p.reviews?.filter(w => urls.includes(w.uri)) || []
  const sources = watches.map(w => {
    const name = watches.length > 1 ? (w.title || w.uri) + ' · ' : '该评审'
    if (w.receipt?.merged) return name + (w.marker ? '合入回执 · ' + w.status : '已合入')
    if (w.warning || !p.reviewAvailable) return name + (w.warning || '尚未设置评审来源')
    const events = ['新评论', w.followCI && 'CI 失败', w.afterMerge && '合入']
    return name + '仅跟进' + events.filter(Boolean).join('、')
  })
  const request = p.reviewRequests?.find(r => urls.includes(r.uri))
  if (request) sources.push(request.error ? '尚未登记 · ' + request.error : 'PMC 正在登记评审')
  const ended = watches.every(w => w.receipt?.merged && !w.marker)
  if (ended && !request) sources.push('PMC 尚无自动唤醒安排。若项目不直接通知原会话，需要有人把进展带回原会话')
  const untracked = !!row.proposedAt || (ended && !request) || !!request?.error ||
    watches.some(w => !w.receipt?.merged && (w.warning || !p.reviewAvailable))
  return { source: sources.join('，'), untracked, hasReview: !ended || !!request }
}

export function describe(p: ProjectView) {
  const kind = status(p)
  const limited = kind === 'budgetLimited' || kind === 'usageLimited'
  const busy = !p.offline && !!(p.state?.running || p.last?.busy)
  const decisions = (p.followups || []).filter((row) => !row.at && !row.external)
  const unresolved = (row: NonNullable<ProjectView['followups']>[number]) =>
    row.at && row.sent && !row.marker && row.delivery !== 'retired'
  const waiting = (p.followups || [])
    .filter((row) => row.external || unresolved(row))
    .map((row) => {
      if (unresolved(row)) return { ...row, checkTurn: row.checked?.turn, source: row.status + '，未确认结案，没有后续安排', untracked: true }
      // 复查答复也会顺带更新其他等待。只认该主题对应的复查，不能用整轮来源推断。
      const checkTurn = row.checked?.turn
      const reply = p.last?.recent.find(r => r.turn === checkTurn && r.phase === 'completed')
      const checked = checkTurn && reply?.ended
        ? '复查回复于 ' + new Date(reply.ended).toLocaleString('zh-CN', { hour12: false }) + ' · '
        : row.checked ? '已复查 · ' : ''
      const wake = wakeSource(p, row)
      const proposal = row.proposedAt ? '复查未登记 · 原回复提到 ' + new Date(row.proposedAt).toLocaleString('zh-CN', {hour12:false}) + ' · ' : ''
      const once = checkTurn && wake.hasReview ? '本项未安排下次复查 · ' : ''
      return { ...row, checkTurn, untracked: wake.untracked, source: checked + once + proposal + wake.source }
    })
  const batches = new Map<string, { labels: string[]; status: string }>()
  let deliveryIssue = false
  for (const row of [...(p.followups || []), ...(p.reviews || [])]) {
    if (!row.marker || row.delivery === 'received') continue
    if (row.delivery === 'failed' || row.delivery === 'unknown') deliveryIssue = true
    const batch = batches.get(row.marker) || { labels: [] as string[], status: row.status }
    batch.labels.push('title' in row ? row.title || row.uri : row.topic)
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
    (!p.offline && !busy && p.last?.handoff === 'action' && p.dismissedTurn !== p.last.turn)
  const blocked = !busy && (p.goal?.status || p.state?.status) === 'blocked'
  const attention = userAction || recoveryIssue || deliveryIssue
  // 旧会话可能仅在普通回复中说明阻塞。不能把同项目里的评审当成这项等待的回执。
  const hasCheck = scheduled.some(d => !d.sent || d.marker)
  let blockNotice = ''
  if (blocked && !attention && !waiting.length && !hasCheck && !batches.size &&
      kind !== 'error' && kind !== 'missing' && recovery?.state !== 'pending') {
    blockNotice = p.reviews?.some(w => !w.receipt?.merged) || p.reviewRequests?.length
      ? '未确认已选评审的变化能解除当前阻塞。其他依赖需另有通知。'
      : 'PMC 未登记后续复查，也没有正在跟进的评审。若项目没有直接通知，需要有人把新进展带回原会话。'
  }
  const needsReview = !!blockNotice || waiting.some(w => w.untracked) || !!p.reviewRequests?.some(r => r.error)
  let label = kind === 'unknown' ? p.last?.state || names.unknown : names[kind]
  if (kind !== 'approval' && kind!=='offline') {
    if (userAction && (kind !== 'interrupted' || decisions.length > 0)) label = names.action
    else if (recoveryIssue) label = '恢复待核实'
    else if (deliveryIssue) label = '投递待核实'
    else if (needsReview && !busy && !['paused', 'error', 'missing'].includes(kind) && !limited) label = '接续待查看'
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
    blockNotice,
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
  job: '作业回执',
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
