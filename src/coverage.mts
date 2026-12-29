import type { Binding } from './dispatch.mjs'
import type { ReplayItem, TimelineRow } from './engine.mjs'

// Annotate work already deemed actionable by replay. Never dispatch from this
// view or treat a missing receipt as permission to resend a message.
export function attachCoverage(items: ReplayItem[], timeline: TimelineRow[], inputs: Binding[]) {
  const pending = new Map<string, ReplayItem>()
  for (const item of items) {
    delete item.coverage
    if (item.status === 'go' && (item.kind === 'test' || item.kind === 'analysis')) pending.set(item.id, item)
  }
  if (!pending.size) return

  const links = new Map(inputs.filter((b) => b.enabled).map((b) => [b.ref, b]))
  const taken = new Set<string>()
  for (const e of timeline) {
    if (e.reason || !pending.has(e.ref)) continue
    if ((e.kind === 'resolved' || e.kind === 'started' || e.kind === 'delivery') && e.for) taken.add(e.for)
  }
  const reasons = new Map<string, Set<string>>()
  for (const e of timeline) {
    const item = pending.get(e.ref)
    if (!item || e.reason || taken.has(e.id)) continue
    // Replay selects the single outstanding verification step. Earlier
    // revisions, deployments and attempts must not influence its routing.
    if (e.kind !== 'comment' && item.checkpoint !== e.id) continue
    const link = links.get(item.id)
    let reason: string
    if (!link || link.project !== item.project || link.goal !== item.kind) reason = '未连接原评审会话'
    else if (Date.parse(e.at) < Date.parse(link.after)) reason = '记录早于连接，未自动派发'
    else if (!('origin' in e) || !e.origin || e.origin !== link.origin) reason = '评审来源未匹配'
    else reason = '尚未收到接手回执'
    if (!reasons.has(item.id)) reasons.set(item.id, new Set())
    reasons.get(item.id)!.add(reason)
  }
  for (const [id, why] of reasons) pending.get(id)!.coverage = [...why].join('、')
}
