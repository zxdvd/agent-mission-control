// 单次委托可以同时产生几个有明确名称的等待。主题由原负责人选择，程序只做精确匹配。
export type Delivery = {
  status: string
  marker?: string
  queuedFrom?: string
  queuedHash?: string
  blockedGoal?: string
  received?: boolean
  delivery?: 'unknown' | 'failed' | 'queued' | 'received' | 'replied' | 'retired'
}
export type FollowUp = Delivery & {
  topic: string
  turn: string
  reason: string
  at?: number
  proposedAt?: number
  job?: {url:string; state?:string; revision?:string; warning?:string; readAt?:number}
  sent?: boolean
  external?: boolean
  wait?: { turn: string; reason: string }
  checked?: { turn: string; reason: string }
}
type Plan = { followups?: FollowUp[] }
type Reply = { turn: string; result: string }

const dated = /^【复查】[ \t]*(\d{4}-\d\d-\d\dT\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d))[ \t]+(.+)$/
const scheduled = '已安排一次复查'

export function* replyLines(result: string) {
  let fenced = false
  for (const line of result.split(/\r?\n/)) {
    if (/^\s*(?:```|~~~)/.test(line)) fenced = !fenced
    if (!fenced) yield line.trim()
  }
}

// 只登记负责人在最终回复中明确指出的成果，避免把所有结束的回合都叫交付。
export function report(text: string) {
  const deliveries: string[] = []
  let next = ''
  for (const line of replyLines(text)) {
    const match = /^【(交付|下一步)】(.+)$/.exec(line)
    if (!match) continue
    const value = match[2].trim()
    if (!value) continue
    if (match[1] === '下一步') next = value
    else if (!deliveries.includes(value)) deliveries.push(value)
  }
  return { deliveries, next }
}

export const reportPrompt =
  '交代本次变化能确认什么、还缺什么。新增可用成果才另起一行写「【交付】成果、验证范围和依据」，多项分行。给原链接或从本轮工作目录核实可打开的报告路径。举例或描述界面时用用途说明，避免出现无关文件名。仍可推进时写「【下一步】具体行动」，能做就直接做。'

export type Recovery = {
  turn: string
  source: '评审动态' | '作业回执' | '到期复查' | '用户反馈'
  reason: string
  startedTurn?: string
  state: 'pending' | 'submitted' | 'started' | 'failed'
  error?: string
}

export const recoveryPrompt =
  '先在本轮核实新证据并尽量完成工作。不要尝试用 update_goal 设置 active。仅当原阻塞已实际解除、仍有可直接执行的原目标工作且需要跨轮时，在最终回复末尾另起一行写「【恢复目标】解除依据｜下一项具体工作」，由 PMC 恢复原目标一次。已完成就更新目标为完成，仍受阻或只有等待就不要请求恢复。'

export function recoveryRequest(reply: Reply, source: Recovery['source']): Recovery | undefined {
  const last = [...replyLines(reply.result)].filter(Boolean).at(-1)
  const match = /^【恢复目标】([^｜|]+)[｜|](.+)$/.exec(last || '')
  if (!match?.[1].trim() || !match[2].trim()) return
  return { turn: reply.turn, source, reason: match[1].trim() + ' · ' + match[2].trim(), state: 'pending' }
}

export function links(text: string): string[] {
  return text.match(/https?:\/\/[^\s<>"'）)\]，。；、]+/g) || []
}

// 合入回执只接受本批已约定的原链接。普通评论、复查和恢复回合都不能续约。
export function remember(p: Plan, reply: Reply, now = Date.now(), allowSchedule: boolean | 'observe' | readonly string[] = true, jobs:boolean|Set<string>=false) {
  const merges = typeof allowSchedule === 'object' ? new Set(allowSchedule) : undefined
  for (const line of replyLines(reply.result)) {
    const clear = /^【已结】([^｜|]+)/.exec(line)
    const due = allowSchedule ? dated.exec(line) : null
    const action = /^【(需要你|等待外部|等待作业)】(.+)$/.exec(line)
    const task = action?.[1] === '等待作业'
    const external = task || action?.[1] === '等待外部'
    const fields = /^([^｜|]+)[｜|](.+)$/.exec(due?.[2] || action?.[2] || '')
    const topic = (clear?.[1] || fields?.[1])?.trim()
    if (!topic) continue
    const old = p.followups?.find((row) => row.topic === topic)
    if (old?.marker) continue
    if (clear) {
      if (old) p.followups = p.followups!.filter((row) => row !== old)
      continue
    }
    const reason = fields?.[2].trim()
    const at = due ? Date.parse(due[1]) : undefined
    if (!reason || (at !== undefined && !(at > now))) continue
    // 在原会话直接写的作业只保留为等待。自动回执不能扩大范围或自行续约。
    const track = task && (jobs === true || jobs && jobs.has(topic))
    if (task && !track && allowSchedule !== 'observe' && allowSchedule !== true) continue
    const url = track ? links(reason)[0] : undefined
    if (external && !url && old?.job && !old.sent) continue
    // 直接在原会话提到的时间只留作等待。没有 at 就永远不会进入 checks()。
    if (at && allowSchedule === 'observe') {
      if (old?.external) old.proposedAt = at
      else if (!old) (p.followups ??= []).push({
        topic, reason, turn: reply.turn, external: true, proposedAt: at, status: '复查未登记'
      })
      continue
    }
    // 复查前收到新证据，更新等待原因，保留原先约定的核验动作和时间。
    if (external && !url && old?.at && !old.sent) {
      if (old.turn !== reply.turn) old.wait = { turn: reply.turn, reason }
      continue
    }
    if (due && merges && !links(reason).some(url => merges.delete(url))) continue
    if (old?.at === at && old?.job?.url===url && old?.reason === reason && !!old.external === external) continue
    const row: FollowUp = {
      topic,
      reason,
      turn: reply.turn,
      at,
      external: external || undefined,
      job: url?{url}:undefined,
      checked: external ? old?.checked : undefined,
      status: due ? scheduled : url ? '待核实作业' : external ? '等待外部' : '需要你'
    }
    p.followups = [...(p.followups || []).filter((x) => x !== old), row]
  }
}

export function checks(p: Plan) {
  return (p.followups || []).filter(row => row.at !== undefined || row.job)
}

export const jobPrompt='若验收卡在一个确定的 GitLab 作业，且本轮未等到终态，可用「【等待作业】原短主题｜作业原链接 目标版本、环境和到时要验的行为」替代同名等待。只写仍在运行或排队的具体 /-/jobs/数字 地址。PMC 只读这项作业，终态时交回一次。不能将流水线、分支或合入当作就绪证据。'

export const replyPrompt =
  '一项等待时继续其他工作。每个待决定或外部等待事项（含首行）在最终回复各写一行「【需要你】短主题｜用户动作和链接」或「【等待外部】短主题｜等谁、满足什么条件能继续、谁会通知原会话」。不同依赖分开写。等待行只附能推进该项的评审原链接。同名等待保留已有复查。完成、取消或明确交还他人时写「【已结】原短主题」。若还要等对方回信，再写一行同名等待。'

export const followUpPrompt =
  '只有真实业务时点才改用「【复查】带时区的 ISO 8601 时间 短主题｜业务原因和核验动作」，每次只触发一次。收到自动回执后恢复原目标时不再安排复查。'
