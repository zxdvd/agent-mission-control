// 单次委托可以同时产生几个有明确名称的等待。主题由原负责人选择，程序只做精确匹配。
export type Delivery = {
  status: string
  marker?: string
  received?: boolean
  delivery?: 'unknown' | 'failed' | 'queued' | 'received' | 'replied' | 'retired'
}
export type FollowUp = Delivery & {
  topic: string
  turn: string
  reason: string
  at?: number
  sent?: boolean
  external?: boolean
}
export type Checkpoint = Omit<FollowUp, 'topic'> & { at: number }
type Plan = { followups?: FollowUp[]; checkpoint?: Checkpoint }
type Reply = { turn: string; result: string }

const dated = /^【复查】[ \t]*(\d{4}-\d\d-\d\dT\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d))[ \t]+(.+)$/
const scheduled = '已安排一次复查'

function* lines(result: string) {
  let fenced = false
  for (const line of result.split(/\r?\n/)) {
    if (/^\s*(?:```|~~~)/.test(line)) fenced = !fenced
    if (!fenced) yield line.trim()
  }
}

// 旧式无主题复查仍然仅对最后一轮有效。
export function checkpoint(s: Reply): Checkpoint | undefined {
  for (const line of lines(s.result)) {
    const m = dated.exec(line)
    if (!m || /[｜|]/.test(m[2]) || !m[2].trim()) continue
    const at = Date.parse(m[1])
    if (at > Date.now()) return { turn: s.turn, at, reason: m[2].trim(), status: scheduled }
  }
}

// 仅接收托管回合的最终回复，不在绑定、读取历史或页面刷新时解析旧安排。
export function remember(p: Plan, reply: Reply, now = Date.now(), allowSchedule = true) {
  for (const line of lines(reply.result)) {
    const clear = /^【已结】([^｜|]+)$/.exec(line)
    const due = allowSchedule ? dated.exec(line) : null
    const action = /^【(需要你|等待外部)】(.+)$/.exec(line)
    const external = action?.[1] === '等待外部'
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
    if (old?.at === at && old?.reason === reason && !!old.external === external) continue
    const row: FollowUp = {
      topic,
      reason,
      turn: reply.turn,
      at,
      external: external || undefined,
      status: due ? scheduled : external ? '等待外部' : '需要你'
    }
    p.followups = [...(p.followups || []).filter((x) => x !== old), row]
  }
}

export function checks(p: Plan): Checkpoint[] {
  const named = (p.followups || []).filter((row): row is FollowUp & { at: number } => row.at !== undefined)
  return p.checkpoint ? [p.checkpoint, ...named] : named
}

export const replyPrompt =
  '一项等待时继续其他工作。每个待决定或外部等待事项（含首行）在最终回复各写一行「【需要你】短主题｜用户动作和链接」或「【等待外部】短主题｜等谁、等什么、满足什么条件后继续，附原链接」。同名更新，解决后写「【已结】原短主题」。'

export const followUpPrompt =
  replyPrompt +
  '只有真实业务时点才改用「【复查】带时区的 ISO 8601 时间 短主题｜业务原因和核验动作」，每次只触发一次。'
