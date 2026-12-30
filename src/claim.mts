// The host owns the calendar, current capacity and worker selection. Its
// explicit list of windows is the only authority to claim an existing plan.
import { createHash } from 'node:crypto'
import { parseInstant, replay, type EngineEvent } from './engine.mjs'
import type { Snapshot, Store } from './store.mjs'
import { held } from './routines.mjs'

type Window = { ref: string; plan: string; from: number; until: number; paused: boolean }
type Request = { capacity: number; validUntil: number; plans: Window[] }
const id = (s: unknown): s is string => typeof s === 'string' && /^[a-zA-Z0-9_-]{1,80}$/.test(s)

function parse(input: Record<string, unknown>): Request {
  const { capacity, validUntil, plans } = input
  if (
    Object.keys(input).some((k) => !['capacity', 'validUntil', 'plans'].includes(k)) ||
    typeof capacity !== 'number' ||
    !Number.isSafeInteger(capacity) ||
    capacity < 0 ||
    !Array.isArray(plans)
  )
    throw Error('请提供当前总容量 capacity、容量有效期 validUntil 和授权轮次 plans')
  const seen = new Set<string>()
  return {
    capacity,
    validUntil: parseInstant(validUntil),
    plans: plans.map((entry) => {
      if (
        !entry ||
        typeof entry !== 'object' ||
        Array.isArray(entry) ||
        Object.keys(entry).some((k) => !['ref', 'plan', 'from', 'until', 'paused'].includes(k)) ||
        !id(entry.ref) ||
        !id(entry.plan) ||
        seen.has(entry.plan) ||
        (entry.paused !== undefined && typeof entry.paused !== 'boolean')
      )
        throw Error('请逐项核对事项 ref、唯一计划 plan、from、until 和可选的暂停标记 paused')
      const from = parseInstant(entry.from),
        until = parseInstant(entry.until)
      if (from >= until) throw Error('允许启动的时间窗必须有正时长')
      seen.add(entry.plan)
      return { ref: entry.ref, plan: entry.plan, from, until, paused: entry.paused === true }
    }),
  }
}

function assess(data: Snapshot, request: Request) {
  const { items, timeline } = replay(data)
  const now = Date.parse(data.asOf)
  const inFlight = items.flatMap((i) => i.inFlightPlans || [])
  const busy = new Set(items.filter((i) => i.inFlightPlans?.length).map((i) => i.id))
  const slots = new Map<string, Extract<EngineEvent, { kind: 'scheduled' }>>()
  const stopped = new Set<string>()
  const taken = new Set<string>()
  for (const e of timeline) if (e.kind === 'scheduled' && !e.reason) slots.set(e.id, e)
  // A questionable run is still evidence against sending again. An early
  // receipt may also sort before its plan. Match both work and occurrence,
  // since task IDs and event IDs are separate namespaces.
  for (const e of timeline) {
    if (!('for' in e) || !e.for || slots.get(e.for)?.ref !== e.ref) continue
    if (e.kind === 'stop') stopped.add(e.for)
    if (e.kind === 'run' || e.kind === 'delivery' || e.kind === 'started') taken.add(e.for)
  }
  const cancelled = new Set(items.filter((i) => i.stopKind).map((i) => i.id))
  const routines = new Map(items.map((i) => [i.id, i.routine]))
  const checks = request.plans.map(({ ref, plan, from, until, paused }) => {
    const slot = slots.get(plan)
    const routine = routines.get(ref)
    const end = slot?.due ? Math.min(until, Date.parse(slot.due)) : until
    const reason = () => {
      if (paused || held(routine)) return 'paused'
      if (cancelled.has(ref) || stopped.has(plan)) return 'stopped'
      if (slot?.ref !== ref) return 'unmatched'
      if (taken.has(plan)) return 'taken'
      if (now >= request.validUntil) return 'stale'
      if (now >= end) return 'expired'
      if (routine?.resumedAt && Date.parse(slot.startAt ?? slot.due!) <= Date.parse(routine.resumedAt))
        return 'expired'
      if (now < from || (slot.startAt && now < Date.parse(slot.startAt))) return 'early'
      if (busy.has(ref)) return 'busy'
      if (inFlight.length >= request.capacity) return 'capacity'
      return 'ready'
    }
    return { ref, plan, until: new Date(end).toISOString(), reason: reason() }
  })
  // Multiple missed cron ticks have to be coalesced by the actual calendar.
  // Never guess which overlapping occurrence the operator still wants.
  const ready = new Set<string>()
  const overlap = new Set<string>()
  for (const row of checks)
    if (row.reason === 'ready') {
      if (ready.has(row.ref)) overlap.add(row.ref)
      ready.add(row.ref)
    }
  for (const row of checks) if (row.reason === 'ready' && overlap.has(row.ref)) row.reason = 'overlap'
  const first = checks
    .filter((row) => row.reason === 'ready')
    .sort((a, b) => a.until.localeCompare(b.until) || a.plan.localeCompare(b.plan, 'en'))[0]
  const selected = first && {
    ref: first.ref,
    plan: first.plan,
    until: new Date(Math.min(request.validUntil, Date.parse(first.until))).toISOString(),
  }
  return { asOf: data.asOf, inFlight, checks, selected }
}

// One synchronous transaction, no DSH, Codex or shell calls. A process that
// lost its response may inspect the original claim but never obtain it again.
export function claimPlan(store: Store, input: Record<string, unknown>, passive = false) {
  const request = parse(input)
  if (passive) return { claimed: false, ...assess(store.read(), request) }
  let report!: ReturnType<typeof assess>
  const saved = store.reserve((data) => {
    report = assess(data, request)
    const slot = report.selected
    if (!slot) return
    const id =
      'slot_' +
      createHash('sha256')
        .update(slot.ref + '/' + slot.plan)
        .digest('hex')
        .slice(0, 40)
    return {
      kind: 'delivery',
      id,
      ref: slot.ref,
      for: slot.plan,
      state: 'claimed',
      at: data.asOf,
      note: '本轮已领取，启动窗口截止 ' + slot.until + '。尚未确认入队。',
    }
  })
  if (!saved) return { claimed: false, ...report }
  return { claimed: true, id: saved.id, at: saved.at, ...report.selected }
}
