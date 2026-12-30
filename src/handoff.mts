// A code review belongs to the original work. Patch identifiers come from the
// review platform, and are independent of build names used by CI and staging.
import type { QueueResult } from './engine.mjs'

export type Offer = { why: string; change: string; tests: string; risk: string; suggestion: string }
type Disposition = {
  id: string
  outcome: 'changed' | 'declined' | 'needs_decision'
  note: string
  evidenceUrl: string
}
type Facts = {
  open: string[]
  authored?: boolean
  votes?: string[]
  handled?: Disposition[]
  offer?: Offer
  reviewed?: { patch: string; evidenceUrl: string } | null
  hold?: string
  closed?: boolean
}
export type ReviewUpdate = { origin: string; patch: string } & (
  | { signal: 'patch' | 'checks'; note: string }
  | {
      signal: 'evidence'
      evidenceUrl: string
      note: string
      missing?: string[]
      handled?: Disposition[]
      eligibleAt?: string
    }
  | ({ signal: 'snapshot'; evidenceUrl: string } & Facts)
)
export type Handoff = Facts & {
  patch: string
  origin: string
  evidenceUrl?: string
  readAt?: string
  eligibleAt?: string
  handled: Disposition[]
  missing: string[]
  action?: 'refresh' | 'resolve' | 'proof' | 'prepare' | 'assess'
  assessment?: { note: string; evidenceUrl?: string; questionId?: string }
  step?: string
}
export type Cursor = {
  view: Handoff
  retired: Set<string>
  delivery?: QueueResult | 'claimed' | 'started'
}

// An unrelated notification on this patch can withdraw an offer, but cannot
// cancel an external booking or retire a still valid request for judgment.
function pendingCheck(view: Handoff, claimed: boolean) {
  return view.action === 'assess' || (view.action === 'proof' && (view.eligibleAt || claimed))
}

// A webhook is a reason to read the platform, never a vote or an answer.
// Keep the actual disposition for each discussion until it reopens or
// the revision changes. A later partial report may add evidence, not erase it.
export function updateReview(
  previous: Cursor | undefined,
  e: ReviewUpdate & { id: string; at: string },
  claimed: boolean,
): Cursor | string {
  const prior = previous?.view
  if (prior && prior.origin !== e.origin) return '与本项的评审来源不一致'
  if (previous?.retired.has(e.patch)) return '该评审版本已经替换'
  const changed = prior && prior.patch !== e.patch
  if (e.signal === 'evidence' && (!prior?.readAt || changed)) return '补证没有对应的当前版本平台记录'
  // Stream events have second precision. A delayed first read of a lower
  // patch set must not retire a newer one merely because its ID sorts last.
  if (changed && e.origin.startsWith('gerrit_') && Number(e.patch.slice(2)) < Number(prior.patch.slice(2)))
    return 'Gerrit 补丁集早于当前版本'
  if (changed && e.origin.startsWith('gitlab_') && e.signal === 'snapshot') {
    // A SHA identifies a commit but cannot order two commits. Suspend the
    // request and read the current head before replacing existing evidence.
    const view = { ...prior, action: 'refresh' as const, step: e.id, offer: undefined }
    if (prior.action === 'refresh' && claimed) return previous!
    return { view, retired: previous!.retired }
  }
  if (changed && e.signal === 'checks') return '分项状态没有对应当前评审版本'
  if (prior && e.signal === 'checks' && pendingCheck(prior, claimed)) return previous!
  if (!changed && prior && e.signal === 'patch') return '已登记这一评审版本'
  const retired = previous?.retired || new Set<string>()
  if (changed) retired.add(prior.patch)
  const known = new Set([
    ...(prior?.open || []),
    ...(prior?.missing || []),
    ...(prior?.handled.map((d) => d.id) || []),
  ])
  const handled = new Map((changed ? [] : prior?.handled)?.map((d) => [d.id, d]))
  const view: Handoff = {
    origin: e.origin,
    patch: e.patch,
    authored: prior?.authored,
    open: [],
    missing: [],
    handled: [],
  }
  if (!changed && prior?.reviewed) view.reviewed = prior.reviewed
  if (e.signal === 'patch' || e.signal === 'checks') {
    if (!changed) {
      view.open = prior?.open || []
      view.evidenceUrl = prior?.evidenceUrl
      view.readAt = prior?.readAt
    }
    view.action = 'refresh'
  } else if (e.signal === 'snapshot' || e.signal === 'evidence') {
    if (e.signal === 'snapshot') {
      view.readAt = e.at
      view.evidenceUrl = e.evidenceUrl
      view.authored = e.authored ?? prior?.authored ?? (e.offer ? true : undefined)
      if (e.reviewed === null) delete view.reviewed
      else if (e.reviewed?.patch === e.patch) view.reviewed = e.reviewed
      view.open = [...e.open].sort()
      view.votes = e.votes
      if (e.hold) view.hold = e.hold
      else if (!changed && !e.offer && !view.reviewed) view.hold = prior?.hold
      if (e.closed) view.closed = true
    } else if (prior) {
      // A source inspection or test report cannot assert a new platform read.
      view.readAt = prior.readAt
      view.evidenceUrl = prior.evidenceUrl
      view.open = prior.open
      view.votes = prior.votes
      view.closed = prior.closed
      // Keep deliberate holds. A single audit note is not a standing
      // instruction to withhold an otherwise ready author review.
      view.hold = prior.hold
      for (const id of e.missing || []) {
        known.add(id)
        handled.delete(id)
      }
    }
    for (const answer of e.handled || []) handled.set(answer.id, answer)
    for (const id of view.open) if (handled.get(id)?.outcome !== 'needs_decision') handled.delete(id)
  }
  view.handled = Array.from(handled.values())
  view.missing = [...known].filter((id) => !handled.has(id) && !view.open.includes(id)).sort()
  // The worker can finish a check by disproving an earlier explanation.
  // Only an explicit request about an out-of-scope risk goes to the project.
  const risks = (v?: Handoff) =>
    v?.handled
      .filter((d) => d.outcome === 'needs_decision')
      .map((d) => [d.id, d.note, d.evidenceUrl])
      .sort(([a], [b]) => a.localeCompare(b, 'en')) || []
  const needs = risks(view)
  const sameRisks = !changed && JSON.stringify(needs) === JSON.stringify(risks(prior))
  if (needs.length && sameRisks) view.assessment = prior?.assessment
  if ((e.signal === 'snapshot' || e.signal === 'evidence') && needs.length) view.action = 'assess'
  else if ((e.signal === 'snapshot' || e.signal === 'evidence') && !view.closed) {
    if (view.open.length) view.action = 'resolve'
    else if (view.missing.length) view.action = 'proof'
    else if (e.signal === 'evidence') view.action = 'refresh'
    else if (e.signal === 'snapshot' && !view.reviewed && !view.hold && view.authored) {
      view.offer = e.offer || (!changed ? prior?.offer : undefined)
      if (!view.offer) view.action = 'prepare'
    }
  }
  // A passive import has no delivery. A live read can pick up that gap, but
  // must preserve a real claim even when its receipt sorts after the reread.
  const same =
    !changed &&
    (claimed || prior?.eligibleAt) &&
    view.action &&
    prior?.step &&
    prior.action === view.action &&
    (view.action === 'assess'
      ? sameRisks
      : JSON.stringify(prior.open) === JSON.stringify(view.open) &&
        JSON.stringify(prior.missing) === JSON.stringify(view.missing))
  if (view.action && !(view.action === 'assess' && view.assessment)) view.step = same ? prior!.step : e.id
  if (view.action === 'proof')
    view.eligibleAt = (e.signal === 'evidence' && e.eligibleAt) || (same ? prior?.eligibleAt : undefined)
  return { view, retired, delivery: same ? previous?.delivery : undefined }
}

export function invalidateOffer(cursor: Cursor, claimed: boolean) {
  delete cursor.view.offer
  if (pendingCheck(cursor.view, claimed)) return
  delete cursor.view.step
  delete cursor.view.eligibleAt
  delete cursor.delivery
  cursor.view.action = 'refresh'
}
