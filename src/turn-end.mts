import { DatabaseSync } from 'node:sqlite'
import { dispatch } from './dispatch.mjs'
import { bindings, projectBindings, type Binding } from './link.mjs'
import { replay, type ReplayItem, type TimelineRow } from './engine.mjs'
import { openStore, type Note } from './store.mjs'

type Gap = { ref: string; kind: 'reply' | 'start' | 'result' }
type Message = Note & { author?: string; replyTo?: string; local?: boolean }
const uuid = /^[a-f\d]{8}-(?:[a-f\d]{4}-){3}[a-f\d]{12}$/i

// A Stop hook's session_id can refer to a session tree. Never use it, a
// display name, or a value extracted from a transcript as a thread address.
function thread(value: unknown): string {
  const invalid = () => Error('需要执行端的 threadId 和 turnId，或 Codex 的 agent-turn-complete 通知。')
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw invalid()
  const v = value as Record<string, unknown>
  const notify = v.type === 'agent-turn-complete'
  if (('type' in v && !notify) || 'hook_event_name' in v || 'session_id' in v) throw invalid()
  const id = notify ? v['thread-id'] : v.threadId
  const turn = notify ? v['turn-id'] : v.turnId
  if (
    typeof id !== 'string' ||
    !uuid.test(id) ||
    typeof turn !== 'string' ||
    !/^[a-zA-Z0-9_.:-]{1,160}$/.test(turn)
  )
    throw invalid()
  return id.toLowerCase()
}

// openStore also initializes a new database. A hook must never bootstrap one
// on a typo, or add tables to an unrelated application database.
function existing(path: string) {
  try {
    const db = new DatabaseSync(path, { readOnly: true, timeout: 10000 })
    try {
      const found = db
        .prepare(
          "SELECT count(*) AS n FROM sqlite_schema WHERE type='table' AND name IN ('pmc_head','pmc_records')",
        )
        .get()
      if (found?.n === 2) return
    } finally {
      db.close()
    }
  } catch {
    // No path or native diagnostics in the notification handler's output.
  }
  throw Error('无法核对已有 PMC 工作库，请检查原库路径。')
}

function missingReplies(notes: Message[], project: string): Gap[] {
  const own = notes.filter((n) => n.project === project)
  const replied = new Set(own.filter((n) => n.author === 'agent').map((n) => n.replyTo))
  return own
    .filter((n) => n.author === 'user' && !n.local && !replied.has(n.id))
    .map((n) => ({ ref: n.id, kind: 'reply' }))
}

// Only flag an outstanding *delivery*. A gap in the business evidence, such
// as a missing CI run, does not establish a missing reply from this thread.
function outstanding(
  item: ReplayItem,
  rows: TimelineRow[],
  main?: string,
  bound?: Binding,
): Gap['kind'] | undefined {
  if (item.stopKind) return
  if (item.kind !== 'schedule' && item.status !== 'active' && item.status !== 'gap') return
  const own = rows.filter((e) => !e.reason && e.ref === item.id)
  if (main === item.project && item.taskCheck) return item.taskCheck.delivery ? 'start' : undefined
  if (main === item.project && item.review?.assessment?.questionId) {
    const answer = own.findLast((e) => e.kind === 'answer' && e.for === item.review?.assessment?.questionId)
    if (answer && own.some((e) => e.kind === 'delivery' && e.for === answer.id && e.party === main))
      return item.missing?.includes(main) ? 'start' : 'result'
    return
  }
  if (item.review?.action === 'assess' && (item.review.step || item.review.assessment)) {
    const step = item.review.step
    if (
      step &&
      main === item.project &&
      own.some((e) => e.kind === 'delivery' && e.for === step && e.party === main)
    )
      return item.status === 'active' ? 'result' : 'start'
    return
  }
  // A missing receipt for another night can change the whole row to "gap".
  // Only the actual failed run determines what its recipient owes.
  if (item.kind === 'schedule' && item.project === main) {
    let pending: Gap['kind'] | undefined
    for (const delivery of own) {
      if (delivery.kind !== 'delivery') continue
      const failure = own.find((r) => r.id === delivery.for)
      if (failure?.kind !== 'run' || failure.result !== 'failed') continue
      if (
        own.some(
          (r) =>
            (r.kind === 'result' && r.for === failure.id) ||
            (r.kind === 'run' && r.for === failure.for && r.result === 'ok'),
        )
      )
        continue
      if (own.some((r) => r.kind === 'started' && r.for === failure.id)) return 'result'
      pending = 'start'
    }
    return pending
  }
  const missing = own.some((e) => {
    if (e.kind !== 'delivery') return false
    if (item.kind === 'shared')
      return (
        main &&
        e.party === main &&
        item.missing?.includes(main) &&
        own.findLast((r) => r.kind === 'answer')?.id === e.for
      )
    if (main === item.project) {
      if (item.kind === 'task') return e.for === item.id
      if (item.kind === 'watch') return !own.some((r) => r.kind === 'result' && r.for === e.for)
    }
    if (!bound || Date.parse(e.at) < Date.parse(bound.after)) return false
    if (bound.goal === 'production') {
      if (own.some((r) => r.kind === 'sample' && r.id === e.for))
        return !own.some(
          (r) =>
            (r.kind === 'result' && r.for === e.for) ||
            (r.kind === 'recheck' && Date.parse(r.at) >= Date.parse(e.at)),
        )
      return (
        rows.some((r) => !r.reason && r.kind === 'released' && r.ref === item.parent && r.id === e.for) &&
        !own.some((r) => r.kind === 'listening' && Date.parse(r.at) >= Date.parse(e.at))
      )
    }
    if (item.review?.step) return e.for === item.review.step
    if (item.checkpoint) return e.for === item.checkpoint
    return (
      own.some((r) => r.kind === 'comment' && r.id === e.for && r.origin === bound.origin) &&
      !own.some((r) => r.kind === 'resolved' && r.for === e.for)
    )
  })
  if (missing) return item.status === 'active' ? 'result' : 'start'
}

// A turn is a wake-up signal, not a receipt. The only side effect permitted
// here is the dispatcher's deduplicated revisit of previously live test steps.
export async function checkTurn(path: string, value: unknown, passive = false) {
  const id = thread(value)
  const project = projectBindings().find((p) => p.session.toLowerCase() === id)?.project
  const sources = bindings()
  const assigned = sources.filter((b) => b.session.toLowerCase() === id)
  if (!project && !assigned.length) return { checked: 0, gaps: [], dispatch: [] }
  existing(path)
  const store = openStore(path)
  try {
    const data = store.read()
    const main = data.projects.some((p) => p.name === project) ? project : undefined
    const reviews = assigned.filter((b) =>
      data.work.some((w) => w.id === b.ref && w.project === b.project && w.goal === b.goal),
    )
    const checked = reviews.length + (main ? 1 : 0)
    const gaps: Gap[] = main ? missingReplies(data.notes, main) : []
    // The project can owe a decision about a different worker's review.
    // Use all bound sources to identify evidence, but dispatch only its own work.
    const { items, timeline } = replay(data, undefined, sources)
    for (const item of items) {
      const bound = reviews.find((b) => b.ref === item.id)
      if (!bound && item.project !== main && (!main || !item.missing?.includes(main))) continue
      const kind = outstanding(item, timeline, main, bound)
      if (kind) gaps.push({ ref: item.id, kind })
    }
    const refs = reviews.filter((b) => b.goal === 'test').map((b) => b.ref)
    const sent = !passive && refs.length ? await dispatch(path, refs, [], refs) : []
    return { checked, gaps, dispatch: sent }
  } finally {
    store.close()
  }
}
