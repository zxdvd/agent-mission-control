import type { ReplayItem, ReplayResult, TimelineRow } from './engine.mjs'

export type RoutineState = {
  terms?: { cadence: string; source?: string; scope?: string }
  external?: { state: 'enabled' | 'paused'; at: string }
  pause?: { id: string; at: string }
  resumedAt?: string
}

export function held(r?: RoutineState) {
  return !!r?.pause || r?.external?.state === 'paused'
}

export function longTerm(item: ReplayItem) {
  return item.kind === 'schedule' || (item.kind === 'task' && !!(item.exploreUntil || item.routine?.terms))
}

export const artifacts = { cr: 'CR', mr: 'MR', report: '报告', issue: '问题', other: '其他' }
type Fact<K extends TimelineRow['kind']> = Extract<TimelineRow, { kind: K }>

// All counts use the occurrence time of facts visible at this cutoff. Each
// slot has one outcome even after retries. A run is never itself a deliverable.
export function routines({ items, timeline, asOf }: ReplayResult) {
  const since = Date.parse(asOf) - 7 * 86400000
  const selected = items.filter(longTerm)
  const byRef = new Map(selected.map((i) => [i.id, [] as TimelineRow[]]))
  for (const e of timeline) if (!e.reason) byRef.get(e.ref)?.push(e)
  return selected
    .map((item) => {
      const history = byRef.get(item.id)!
      const finished = item.status === 'stop' || (item.kind === 'task' && item.status === 'done')
      const paused = !finished && !item.stopKind && held(item.routine)
      const missing = !finished && !paused && !item.stopKind && item.kind === 'schedule' && !item.nextPlan
      const attempts = new Map<string, Fact<'run'>>()
      const retries = new Map<string, number>()
      const outputs = new Map<string, Fact<'output'>>()
      let run: Fact<'run'> | undefined
      let result: Fact<'result'> | undefined
      let started: Fact<'started'> | undefined
      let queue: Fact<'delivery'> | undefined
      for (const e of history) {
        if (e.kind === 'started' && (item.kind === 'task' || (e.for && item.inFlightPlans?.includes(e.for))))
          started = e
        if (e.kind === 'delivery' && item.inFlightPlans?.includes(e.for)) queue = e
        if (e.kind === 'result') result = e
        if (e.kind === 'run') run = e
        if (Date.parse(e.at) <= since) continue
        if (e.kind === 'run') {
          attempts.set(e.for, e)
          if (e.retryOf) retries.set(e.for, 1 + (retries.get(e.for) || 0))
        }
        if (e.kind === 'output') outputs.set(e.item ? 'item:' + e.item : 'url:' + e.evidenceUrl, e)
      }
      const recent = [...attempts.values()].sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
      const failed = recent.filter((e) => e.result === 'failed').length
      const attention =
        !finished &&
        (!!item.incident ||
          !!item.silentDays ||
          item.status === 'risk' ||
          (item.status === 'gap' &&
            (!paused || !!item.inFlightPlans?.length) &&
            (item.kind === 'task' || !!item.stopKind || history.some((e) => e.kind === 'scheduled'))))
      const counts = new Map<string, number>()
      for (const o of outputs.values()) {
        const name = artifacts[o.artifact]
        counts.set(name, (counts.get(name) || 0) + 1)
      }
      const production = [...counts].map(([name, count]) => count + ' ' + name).join(' · ')
      return {
        item,
        finished,
        paused,
        missing,
        attention,
        run,
        result,
        started,
        queue,
        rounds: attempts.size,
        failed,
        production,
        outputs: [...outputs.values()].reverse(),
        recent: recent.slice(0, 7).map((e) => ({ run: e, retries: retries.get(e.for) || 0 })),
      }
    })
    .sort((a, b) => {
      const rank = (r: typeof a) =>
        r.finished ? 5 : r.attention ? 0 : r.paused ? 4 : r.item.inFlightPlans?.length ? 1 : r.missing ? 2 : 3
      return rank(a) - rank(b)
    })
}

export type Routine = ReturnType<typeof routines>[number]
