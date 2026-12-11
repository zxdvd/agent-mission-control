import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ErrorNote, RunTag, Tag, stamp, textError } from './operations-ui'
import { api, Icon, readQuietly, State, useApp, useData, write } from './shared'
import { RichText } from './RichText'
import { ManagerActionReceipt, ManagerReferenceLinks } from './ManagerActions'
import type { BrowserAction, ManagerAction } from './ManagerActions'
import { details } from './navigation'
import type { DetailKind } from './navigation'
import { workPreviewLine } from './overview-results'
import { workDisplayName } from './work-continuation'

export const managerMessagesPath = '/manager/chat/messages'
const unreadPath = '/manager/chat/unread'
const olderReadBatchSize = 8

export type ManagerTurn = {
  id: string
  request_id: string
  sequence?: number
  text: string
  state: 'queued' | 'thinking' | 'answered' | 'dispatched' | 'failed'
  decision?: string
  reply?: string
  error?: { code: string; message: string }
  focus?: ManagerFocus
  action?: ManagerAction
  reply_refs?: ManagerAction['refs']
  project_id?: string
  project_title?: string
  work_id?: string
  work_title?: string
  work_status?: string
  run_id?: string
  run_status?: string
  deferred_results?: {work_id: string; run_id: string; summary: string}[]
  project_delegation?: { accepted_turn: string; project_id: string; revision: number; active: boolean }
  project_handoff?: { phase: 'running' | 'queued' | 'waiting' | 'recorded' | 'unverified'; summary?: string; source_run_id?: string; next?: string; recorded_at?: string;
    waiting_on?: 'review' | 'worker' | 'merge' | 'wake' | 'condition'; next_review_at?: string; review?: string; review_condition?: string;
    disposition?: 'waiting' | 'no_action'; question?: { id: string; text: string } }
  manager_followup?: { work_id: string; work_title: string; run_id: string; update_id?: string; summary: string }
  run_summary?: string
  run_error?: string
  run_needs_review?: boolean
  blocking_run_id?: string
  created_at: string
  updated_at: string
}

type ManagerPage = { items: ManagerTurn[]; next_cursor?: string; current_work_id?: string; current_run_id?: string }
type HistoryGap = { id: string; cursor: string; lastKnownTurn: ManagerTurn }
export type ManagerFocus = { kind: DetailKind | 'project'; id: string }
export type ManagerDetailKind = DetailKind
export const managerFocusLabel = { ...Object.fromEntries(Object.entries(details).map(([kind, { label }]) => [kind, label])), project: '项目' } as Record<ManagerFocus['kind'], string>
type LiveRun = { id: string; status: string; needs_review?: boolean; error?: string; checkpoint?: { summary?: string } }
type UnreadItem = { id: string; turn_id: string; kind: 'attention' | 'run_review' | 'run_finished' | 'clarify' | 'chat_failed'; object_id?: string }
type OpenQuestion = { id: string; state: string; question: string }
type Selection = { item: UnreadItem }

function useManagerUnread(enabled: boolean) {
  const { authRevision } = useApp()
  const [selection, setSelection] = useState<Selection>()
  const [readIDs, setReadIDs] = useState(new Set<string>())
  const [readErrors, setReadErrors] = useState(new Set<string>())
  const readRequests = useRef(new Map<string, AbortController>())
  const pollRequest = useRef<AbortSignal | null>(null)
  const { data, reload } = useData<{ item: UnreadItem | null }>(unreadPath, async signal => {
    pollRequest.current = signal
    try {
      return await readQuietly(unreadPath, signal)
    } finally {
      if (pollRequest.current === signal) pollRequest.current = null
    }
  }, enabled)
  const item = enabled && data?.item && !readIDs.has(data.item.id) ? data.item : undefined

  useLayoutEffect(() => {
    setSelection(undefined)
    setReadIDs(new Set())
    setReadErrors(new Set())
    return () => {
      for (const request of readRequests.current.values()) request.abort()
      readRequests.current.clear()
    }
  }, [authRevision])

  useEffect(() => {
    if (!enabled) return
    const poll = () => {
      if (document.visibilityState === 'visible' && !pollRequest.current) reload()
    }
    const timer = window.setInterval(poll, 5000)
    document.addEventListener('visibilitychange', poll)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', poll)
    }
  }, [enabled, reload])

  const destination = useData<{ turn: ManagerTurn; run?: LiveRun; question?: OpenQuestion }>(`manager-unread:${selection?.item.id ?? ''}`, async signal => {
    const item = selection!.item
    const [turn, run, question] = await Promise.all([
      api<ManagerTurn>(`${managerMessagesPath}/${encodeURIComponent(item.turn_id)}`, { signal }),
      item.object_id && (item.kind === 'run_finished' || item.kind === 'run_review')
        ? api<LiveRun>(`/runs/${encodeURIComponent(item.object_id)}`, { signal }) : undefined,
      item.object_id && item.kind === 'attention'
        ? api<OpenQuestion>(`/attentions/${encodeURIComponent(item.object_id)}`, { signal }) : undefined,
    ])
    return { turn, run, question }
  }, enabled && Boolean(selection))

  function openUnread() {
    setSelection(item ? { item } : undefined)
  }

  const markViewed = useCallback(async (id: string, retry = false) => {
    if (readIDs.has(id) || readRequests.current.has(id) || (readErrors.has(id) && !retry)) return
    const controller = new AbortController()
    readRequests.current.set(id, controller)
    try {
      await api(`${unreadPath}/${encodeURIComponent(id)}/read`, { method: 'POST', signal: controller.signal })
      if (!controller.signal.aborted) {
        setReadIDs(previous => new Set(previous).add(id))
        reload()
      }
    } catch {
      if (!controller.signal.aborted) setReadErrors(previous => new Set(previous).add(id))
    } finally {
      if (readRequests.current.get(id) === controller) readRequests.current.delete(id)
    }
  }, [readIDs, readErrors, reload])

  return { item, selection, destination, openUnread, markViewed, readError: Boolean(item && readErrors.has(item.id)) }
}

export function runInProgress(status: string | undefined) {
  return status === 'queued' || status === 'starting' || status === 'running'
}

export function turnNeedsReply(turn: ManagerTurn) {
  return turn.state === 'queued' || turn.state === 'thinking'
}

function sortableTime(value: string) {
  return value.replace(/(?:\.(\d+))?Z$/, (_, fraction = '') => `.${fraction.padEnd(9, '0')}Z`)
}

function compareTurns(a: ManagerTurn, b: ManagerTurn) {
  if (a.sequence !== undefined && b.sequence !== undefined) return a.sequence - b.sequence
  return sortableTime(a.created_at).localeCompare(sortableTime(b.created_at)) || a.id.localeCompare(b.id)
}

function mergeTurns(current: Map<string, ManagerTurn>, incoming: ManagerTurn[], older = false) {
  const updated = new Map(current)
  for (const turn of incoming) {
    const previous = updated.get(turn.id)
    const updatedAt = sortableTime(turn.updated_at)
    const previousAt = previous && sortableTime(previous.updated_at)
    if (!previousAt || updatedAt > previousAt || (!older && updatedAt === previousAt)) updated.set(turn.id, turn)
  }
  return updated
}

export function useManagerConversation(enabled: boolean, visible: boolean, watchUnread: boolean, workID?: string) {
  const conversationPath = '/manager/chat?limit=30' + (workID ? '&detail_work_id=' + encodeURIComponent(workID) : '')
  const { authRevision } = useApp()
  const unread = useManagerUnread(watchUnread)
  const headRequest = useRef<AbortSignal | null>(null)
  const head = useData<ManagerPage>(conversationPath, async signal => {
    headRequest.current = signal
    try {
      return await api(conversationPath, { signal })
    } finally {
      if (headRequest.current === signal) headRequest.current = null
    }
  }, enabled)
  const [records, setRecords] = useState(new Map<string, ManagerTurn>())
  const [olderCursor, setOlderCursor] = useState<string | null>()
  const [historyGaps, setHistoryGaps] = useState<HistoryGap[]>([])
  const [loadingOlder, setLoadingOlder] = useState(false)
  const [olderError, setOlderError] = useState('')
  const [retrying, setRetrying] = useState<{ id: string; error?: string }>()
  const olderRequest = useRef<AbortController | null>(null)
  const latestHeadTurn = useRef<ManagerTurn | undefined>(undefined)
  const nextOlderRead = useRef(0)
  const activeAuth = useRef(authRevision)
  activeAuth.current = authRevision
  const gap = historyGaps.at(-1)
  const cursor = gap?.cursor ?? (olderCursor === undefined ? head.data?.next_cursor : olderCursor)

  useEffect(() => {
    const page = head.data
    if (!page) return
    const newest = page.items.at(-1)
    const oldest = page.items[0]
    const prior = latestHeadTurn.current
    // Keep the original tail cursor when a head refresh skips past a whole page.
    if (oldest && prior && page.next_cursor && compareTurns(prior, oldest) < 0 &&
        (oldest.sequence === undefined || prior.sequence === undefined || oldest.sequence > prior.sequence + 1)) {
      const newGap = { id: oldest.id, cursor: page.next_cursor, lastKnownTurn: prior }
      setHistoryGaps(previous => [...previous, newGap])
    }
    if (newest) {
      if (!prior || compareTurns(prior, newest) < 0) latestHeadTurn.current = newest
      setOlderCursor(previous => previous === undefined ? page.next_cursor ?? null : previous)
    }
    setRecords(previous => mergeTurns(previous, page.items))
  }, [head.data])

  useLayoutEffect(() => {
    setRecords(new Map())
    setOlderCursor(undefined)
    setHistoryGaps([])
    setOlderError('')
    setLoadingOlder(false)
    setRetrying(undefined)
    latestHeadTurn.current = undefined
    nextOlderRead.current = 0
    return () => {
      olderRequest.current?.abort()
      olderRequest.current = null
    }
  }, [authRevision])

  const turns = useMemo(() => [...records.values()].sort(compareTurns), [records])
  const oldestOnHead = head.data?.items?.[0]
  const awaitingReply = turns.some(turn => turnNeedsReply(turn) && (!oldestOnHead || compareTurns(turn, oldestOnHead) >= 0))
  const active = awaitingReply || turns.some(turn => runInProgress(turn.run_status))
  const olderTurns = oldestOnHead ? turns.filter(turn => turnNeedsReply(turn) && compareTurns(turn, oldestOnHead) < 0).map(turn => turn.id) : []
  const liveHead = new Set(head.data?.items?.map(turn => turn.run_id))
  const olderRuns = [...new Set(turns.flatMap(turn => {
    return turn.run_id && !liveHead.has(turn.run_id) && runInProgress(turn.run_status) ? [turn.run_id] : []
  }))].sort()
  const hasOlderPending = olderTurns.length > 0 || olderRuns.length > 0
  const olderPollRequest = useRef<AbortSignal | null>(null)
  const liveOlder = useData(`manager-older:${olderTurns.join(',')}|${olderRuns.join(',')}`, async signal => {
    olderPollRequest.current = signal
    try {
      const targets = [
        ...olderTurns.map(id => ({ id, kind: 'turn' })),
        ...olderRuns.map(id => ({ id, kind: 'run' })),
      ]
      const size = Math.min(olderReadBatchSize, targets.length)
      const start = targets.length > size ? nextOlderRead.current % targets.length : 0
      const batch = Array.from({ length: size }, (_, offset) => targets[(start + offset) % targets.length])
      nextOlderRead.current = start + size
      const [turns, runs] = await Promise.all([
        Promise.allSettled(batch.filter(target => target.kind === 'turn').map(({ id }) => api<ManagerTurn>(`${managerMessagesPath}/${encodeURIComponent(id)}`, { signal }))),
        Promise.allSettled(batch.filter(target => target.kind === 'run').map(({ id }) => api<LiveRun>(`/runs/${encodeURIComponent(id)}`, { signal }))),
      ])
      return {
        turns: turns.flatMap(result => result.status === 'fulfilled' ? [result.value] : []),
        runs: runs.flatMap(result => result.status === 'fulfilled' ? [result.value] : []),
      }
    } finally {
      if (olderPollRequest.current === signal) olderPollRequest.current = null
    }
  }, enabled && hasOlderPending)

  useEffect(() => {
    const data = liveOlder.data
    if (!data || (!data.turns.length && !data.runs.length)) return
    const byID = new Map(data.runs.map(run => [run.id, run]))
    setRecords(previous => {
      const updated = mergeTurns(previous, data.turns)
      for (const turn of updated.values()) {
        const run = turn.run_id && byID.get(turn.run_id)
        if (run) updated.set(turn.id, { ...turn, run_status: run.status, run_needs_review: Boolean(run.needs_review),
          run_error: run.error ?? '', run_summary: run.checkpoint?.summary ?? '' })
      }
      return updated
    })
  }, [liveOlder.data])

  useEffect(() => {
    if (!enabled || !(visible || active)) return
    const timer = window.setInterval(() => {
      if (!headRequest.current) head.reload()
    }, awaitingReply ? 650 : 5000)
    return () => window.clearInterval(timer)
  }, [enabled, visible, active, awaitingReply, head.reload])

  useEffect(() => {
    if (!enabled || !hasOlderPending) return
    const timer = window.setInterval(() => {
      if (!olderPollRequest.current) liveOlder.reload()
    }, 5000)
    return () => window.clearInterval(timer)
  }, [enabled, hasOlderPending, liveOlder.reload])

  function record(turn: ManagerTurn) {
    if (authRevision !== activeAuth.current) return
    setRecords(previous => mergeTurns(previous, [turn]))
    head.reload()
  }

  async function loadOlder() {
    if (!cursor || olderRequest.current) return
    const controller = new AbortController()
    olderRequest.current = controller
    setOlderError('')
    setLoadingOlder(true)
    try {
      const page = await api<ManagerPage>(`${conversationPath}&cursor=${encodeURIComponent(cursor)}`, { signal: controller.signal })
      if (controller.signal.aborted) return
      setRecords(previous => mergeTurns(previous, page.items, true))
      const nextCursor = page.next_cursor && page.next_cursor !== cursor ? page.next_cursor : null
      if (gap) {
        const reachedKnownHistory = page.items.some(turn => compareTurns(turn, gap.lastKnownTurn) <= 0)
        setHistoryGaps(previous => previous.flatMap(item => item.id !== gap.id ? [item]
          : nextCursor && !reachedKnownHistory ? [{ ...item, cursor: nextCursor }] : []))
      } else {
        setOlderCursor(nextCursor)
      }
    } catch (cause) {
      if (!controller.signal.aborted) setOlderError(textError(cause))
    } finally {
      if (olderRequest.current === controller) olderRequest.current = null
      if (!controller.signal.aborted) setLoadingOlder(false)
    }
  }

  async function retry(id: string) {
    if (retrying && !retrying.error) return
    setRetrying({ id })
    try {
      record(await write<ManagerTurn>('POST', `${managerMessagesPath}/${encodeURIComponent(id)}/retry`))
      if (authRevision === activeAuth.current) setRetrying(undefined)
    } catch (cause) {
      if (authRevision !== activeAuth.current) return
      head.reload()
      setRetrying({ id, error: textError(cause) })
    }
  }

  return { head, turns, cursor, visible, loadingOlder, olderError, loadOlder, record, retrying, retry, unread }
}

type TaskCard = Pick<ManagerTurn, 'work_id' | 'work_title' | 'work_status' | 'run_id' | 'run_status' |
  'run_summary' | 'run_error' | 'run_needs_review' | 'blocking_run_id'>

function taskCards(turns: ManagerTurn[]) {
  const cards = new Map<string, TaskCard>()
  const anchors = new Map<string, string>()
  for (const turn of turns) {
    if (!turn.work_id && !turn.run_id && turn.state !== 'dispatched') continue
    if (!turn.work_id && turn.run_id && turn.action?.name === 'create_run') {
      cards.set(turn.id, turn)
      continue
    }
    const task = turn.work_id || turn.run_id || turn.id
    const anchor = anchors.get(task)
    const previous = anchor ? cards.get(anchor) : undefined
    const sameRun = !turn.run_id || turn.run_id === previous?.run_id
    if (anchor) cards.delete(anchor)
    anchors.set(task, turn.id)
    cards.set(turn.id, {
      work_id: turn.work_id ?? previous?.work_id,
      work_title: turn.work_title ?? previous?.work_title,
      work_status: turn.work_status ?? previous?.work_status,
      run_id: turn.run_id ?? previous?.run_id,
      run_status: turn.run_status ?? (sameRun ? previous?.run_status : undefined),
      run_summary: turn.run_summary ?? (sameRun ? previous?.run_summary : undefined),
      run_error: turn.run_error ?? (sameRun ? previous?.run_error : undefined),
      run_needs_review: turn.run_needs_review ?? (sameRun ? previous?.run_needs_review : undefined),
      blocking_run_id: turn.blocking_run_id,
    })
  }
  return cards
}

const workStatus: Record<string, string> = { open: '开放', backlog: '待安排', paused: '已暂停', done: '已完成', cancelled: '已取消' }

function noticeMatches(item: UnreadItem | undefined, turn: ManagerTurn, card: TaskCard | undefined) {
  if (item?.turn_id !== turn.id) return false
  switch (item.kind) {
    case 'clarify': return turn.decision === 'clarify' && Boolean(turn.reply)
    case 'chat_failed': return turn.state === 'failed'
    case 'run_finished': return item.object_id === card?.run_id && card?.run_status === 'finished'
    case 'run_review': return item.object_id === card?.run_id && (card?.run_needs_review || card?.run_status === 'unknown')
    default: return false
  }
}

function matchingRun(item: UnreadItem | undefined, run: LiveRun | undefined) {
  return run && item?.object_id === run.id &&
    (item.kind === 'run_finished' && run.status === 'finished' ||
      item.kind === 'run_review' && (run.needs_review || run.status === 'unknown')) ? run : undefined
}

function WorkerResultText({ value }: { value: string }) {
  const [expanded, setExpanded] = useState(false)
  const preview = workPreviewLine(value)
  if (preview === value.trim()) return <p className="operations-preserve">{value}</p>
  return <>
    {!expanded && preview && <p>{preview}</p>}
    <details className="planning-evidence-details" onToggle={event => setExpanded(event.currentTarget.open)}>
      <summary>{expanded ? '收起完整结果' : '查看完整结果'}</summary>
      <RichText value={value} linkURLs />
    </details>
  </>
}

function ProjectHandoff({ handoff, resultSummary, onOpenDetail }: {
  handoff: NonNullable<ManagerTurn['project_handoff']>; resultSummary?: string; onOpenDetail(kind: ManagerDetailKind, id: string): void
}) {
  const question = handoff.question
  const wait = handoff.waiting_on && { review: '已登记复查', worker: '等待已受理的执行回执', merge: '等待已登记的合入回执', wake: '已登记后续，等待接续',
    condition: '已记录等待条件' }[handoff.waiting_on]
  const status = {
    running: '原负责人正在处理', queued: '已有输入待原负责人领取',
    waiting: wait,
    recorded: handoff.disposition === 'no_action' ? '已记录暂无可推进事项' : handoff.next ? '已记录本轮交接' : '本轮已结束，未登记后续安排',
    unverified: '本轮交接未核实',
  }[handoff.phase]
  return <section className="operations-preserve" aria-label="原负责人交接">
    <div className="row operations-targets"><strong>{status}</strong>
      {handoff.recorded_at && <time className="tiny muted" dateTime={handoff.recorded_at}>{stamp(handoff.recorded_at)}</time>}
    </div>
    {handoff.summary && handoff.summary !== resultSummary && <RichText value={handoff.summary} linkURLs />}
    {handoff.next && handoff.next !== handoff.review_condition && <p className="source-note">交接事项 · {handoff.next}</p>}
    {wait && handoff.phase !== 'waiting' && <p className="source-note">{wait}</p>}
    {handoff.next_review_at && <p className="source-note">登记复查时间 · {stamp(handoff.next_review_at)}{handoff.review && ` · ${handoff.review}`}</p>}
    {handoff.review_condition && handoff.review_condition !== handoff.review &&
      <p className="source-note">{handoff.waiting_on === 'condition' ? '等待条件' : '复查条件'} · {handoff.review_condition}</p>}
    {question && <div>
      {question.text && <p className="source-note">{question.text}</p>}
      <button className="btn small" type="button" onClick={() => onOpenDetail('attention', question.id)}>需要你决定</button>
    </div>}
  </section>
}

export function ManagerHistory({ history, floating, submissionRevision, onOpenDetail, onReplyToDelegation, onConfirm, confirmation, confirmed, busy, applyBrowserAction }: {
  history: ReturnType<typeof useManagerConversation>; floating: boolean; submissionRevision: number
  onOpenDetail(kind: ManagerDetailKind, id: string): void
  onReplyToDelegation(turn: ManagerTurn): void
  onConfirm(id: string, stop?: ManagerTurn['project_delegation']): void; confirmation?: { id: string; error?: string }; confirmed: ReadonlySet<string>; busy: boolean
  applyBrowserAction(action: BrowserAction): void
}) {
  const panel = useRef<HTMLDivElement>(null)
  const followLatest = useRef(true)
  const lastSubmission = useRef(submissionRevision)
  const viewed = useRef<Selection>(history.unread.selection)
  const { head, cursor, visible, loadingOlder, olderError, loadOlder, retrying, retry, unread } = history
  const { selection, destination, markViewed } = unread
  const turns = useMemo(() => {
    const original = destination.data?.turn
    if (!original || history.turns.some(turn => turn.id === original.id)) return history.turns
    return [...history.turns, original].sort(compareTurns)
  }, [history.turns, destination.data])
  const cards = useMemo(() => taskCards(turns), [turns])
  const latest = turns.at(-1)

  useLayoutEffect(() => {
    if (lastSubmission.current !== submissionRevision) {
      lastSubmission.current = submissionRevision
      followLatest.current = true
    }
    const element = panel.current
    if (!element) return
    const reveal = () => {
      if (!visible || !selection || viewed.current === selection || document.visibilityState !== 'visible') return false
      const lastHeadID = head.data?.items?.at(-1)?.id
      if ((!head.data && head.loading) || (lastHeadID && !history.turns.some(turn => turn.id === lastHeadID))) return false
      const target = element.querySelector<HTMLElement>('[data-manager-unread-target]')
      if (!target) return false
      viewed.current = selection
      followLatest.current = false
      element.scrollTop += target.getBoundingClientRect().top - element.getBoundingClientRect().top
      target.focus({ preventScroll: true })
      void markViewed(selection.item.id)
      return true
    }
    if (!reveal() && followLatest.current) element.scrollTop = element.scrollHeight
    document.addEventListener('visibilitychange', reveal)
    return () => document.removeEventListener('visibilitychange', reveal)
  }, [turns, selection, visible, markViewed, submissionRevision, head.data, head.loading, history.turns])

  useEffect(() => {
    if (!visible || !unread.item || selection?.item.id === unread.item.id) return
    const element = panel.current
    const notice = element?.querySelector<HTMLElement>('[data-manager-readable-notice]')
    if (!notice) return
    const { id } = unread.item
    const observer = new IntersectionObserver(([entry]) => {
      if (entry.intersectionRatio < 0.5 || document.visibilityState !== 'visible') return
      observer.disconnect()
      void markViewed(id)
    }, { root: element, threshold: 0.5 })
    observer.observe(notice)
    return () => observer.disconnect()
  }, [turns, visible, unread.item, selection, markViewed])

  return <div className={floating ? 'manager-float-history' : 'manager-page-history'} ref={panel}
    tabIndex={0} role="region" aria-label="Manager 对话记录"
    onScroll={event => {
      const element = event.currentTarget
      followLatest.current = element.scrollHeight - element.clientHeight - element.scrollTop < 24
    }}>
    <State loading={head.loading && !head.data} error={head.error} empty={!head.loading && !turns.length ? '暂无对话消息' : undefined} retry={head.reload} />
    {selection && <State loading={destination.loading && !destination.data} error={destination.error} retry={destination.reload} />}
    {cursor && <div className="manager-history-earlier">
      <button className="btn small" type="button" disabled={loadingOlder} onClick={() => {
        followLatest.current = false
        void loadOlder()
      }}>{loadingOlder ? '正在读取…' : '加载更早消息'}</button>
      {olderError && <ErrorNote>{olderError}</ErrorNote>}
    </div>}
    {turns.map(turn => {
      const selected = destination.data?.turn.id === turn.id ? selection?.item : undefined
      const card = cards.get(turn.id)
      const cardTitle = card?.work_title || (card?.run_id && !card.work_id ? '关联执行' : '关联工作')
      const readable = noticeMatches(unread.item, turn, card) ? unread.item : undefined
      const focus = noticeMatches(selected, turn, card) ? selected : undefined
      const result = focus ? undefined : matchingRun(selected, destination.data?.run)
      const question = selected?.kind === 'attention' && destination.data?.question?.state === 'open' ? destination.data.question : undefined
      const isRetrying = retrying?.id === turn.id && !retrying.error
      const projectID = turn.project_id
      const reference = turn.focus
      const projectAlreadyLinked = reference?.kind === 'project' && turn.action?.name === 'create_run' && turn.action.refs?.some(ref =>
        (ref.kind === 'project' || ref.kind === 'mission') && ref.id === reference.id)
      const followup = turn.manager_followup
      const replacesRunSummary = turn.project_delegation?.active && turn.project_handoff?.summary && turn.project_handoff.source_run_id === card?.run_id
      const scheduledReview = turn.request_id?.startsWith('global-schedule/')
      const workerResultReply = turn.decision === 'reply' && turn.request_id?.startsWith('global-work-result/')
      const queryReceipt = turn.action?.status === 'completed' && ['list_artifacts', 'list_delivery', 'get_overview'].includes(turn.action.name)
      const receipt = turn.action && <ManagerActionReceipt
        action={confirmed.has(turn.id) ? { ...turn.action, confirmation_pending: false } : turn.action}
        onOpenDetail={onOpenDetail} onConfirm={busy ? undefined : () => onConfirm(turn.id)} applyBrowserAction={applyBrowserAction}
        confirming={confirmation?.id === turn.id && !confirmation.error} error={confirmation?.id === turn.id ? confirmation.error : undefined} />
      return <article key={turn.id} aria-label={turn.text} className="manager-turn">
        <div className={scheduledReview ? 'chat-msg' : 'chat-msg user'}>
          <div className="chat-bubble operations-preserve">
            <span className="manager-speaker">{scheduledReview ? '系统 · 预约复查' : '你'}</span>
            <div>{turn.text}</div>
          </div>
        </div>
        {turn.reply && <div className="chat-msg"><div className="avatar" aria-hidden="true">M</div>
          <div className="chat-bubble operations-preserve" aria-live={latest?.id === turn.id ? 'polite' : undefined}
            data-manager-unread-target={focus?.kind === 'clarify' || undefined} tabIndex={focus?.kind === 'clarify' ? -1 : undefined}
            data-manager-readable-notice={readable?.kind === 'clarify' || undefined}>
            <span className="manager-speaker">{turn.work_id || projectID || (turn.action && !queryReceipt) ? 'Manager · 提交回执' : 'Manager'}</span>
            {workerResultReply ? <WorkerResultText value={turn.reply} /> : <RichText value={turn.reply} />}
            <ManagerReferenceLinks refs={turn.reply_refs?.filter(ref => ref.id !== followup?.work_id)} onOpenDetail={onOpenDetail} />
          </div>
        </div>}
        {turn.deferred_results?.map(item => <section className="panel manager-task" key={item.run_id}>
          <strong>后续阶段已交付</strong><p>{item.summary}</p>
          <button className="btn small" onClick={() => onOpenDetail('work', item.work_id)}>查看原工作</button>
        </section>)}
        {turnNeedsReply(turn) && <p className="source-note" role="status">
          {turn.state === 'queued' ? '等待 Manager 处理' : 'Manager 正在处理'}
        </p>}
        {turn.state === 'failed' && <div className="manager-conversation-error"
          data-manager-unread-target={focus?.kind === 'chat_failed' || undefined} tabIndex={focus?.kind === 'chat_failed' ? -1 : undefined}
          data-manager-readable-notice={readable?.kind === 'chat_failed' || undefined}>
          <ErrorNote>{turn.error?.message || 'Manager 未能处理此消息。'}</ErrorNote>
          {retrying?.id === turn.id && retrying.error && <ErrorNote>{retrying.error}</ErrorNote>}
          {latest?.id === turn.id && <button className="btn small" type="button" onClick={() => void retry(turn.id)} disabled={isRetrying}>
            {isRetrying ? '正在重试…' : '重试处理'}
          </button>}
        </div>}
        {projectID && <section className="panel manager-task" aria-label={turn.project_title || '关联项目'}>
          <div className="row operations-targets">
            <strong>{turn.project_title || projectID}</strong>
            <button className="btn small" type="button" onClick={() => onOpenDetail('mission', projectID)}>查看项目 <Icon name="chevron" size={13} /></button>
          </div>
        </section>}
        {queryReceipt ? <details><summary>查看查询回执</summary>{receipt}</details> : receipt}
        {turn.project_delegation && <section aria-label="持续委托">
          <div className="row operations-targets">
            <span>{turn.project_delegation.active ? '持续委托有效' : '持续委托已停止'}</span>
            {turn.project_delegation.active && <button className="btn small" type="button" disabled={busy} onClick={() => onReplyToDelegation(turn)}>回复此委托</button>}
            {turn.project_delegation.active && <button className="btn small" type="button" disabled={busy}
              onClick={() => {
                if (window.confirm('停止这项持续委托并撤回其排队安排？')) onConfirm(turn.id, turn.project_delegation)
              }}>停止持续委托</button>}
          </div>
          {turn.project_delegation.active && turn.project_handoff && <ProjectHandoff handoff={turn.project_handoff}
            resultSummary={followup?.summary} onOpenDetail={onOpenDetail} />}
        </section>}
        {card && (!result || card.run_id !== result.id) && <section className="panel manager-task" aria-label={cardTitle}
          data-manager-unread-target={Boolean(focus?.object_id && focus.object_id === card.run_id) || undefined}
          tabIndex={focus?.object_id && focus.object_id === card.run_id ? -1 : undefined}
          data-manager-readable-notice={Boolean(readable?.object_id && readable.object_id === card.run_id) || undefined}>
          <div className="row operations-targets"><strong>{cardTitle}</strong>
            {card.work_id && head.data?.current_work_id === card.work_id && <Tag>最近关联</Tag>}
          </div>
          <div className="row operations-targets">
            {card.work_id && <div className="row tiny muted" role="group" aria-label="工作状态">
              <span>工作状态</span><Tag>{workStatus[card.work_status ?? ''] || '状态未知'}</Tag>
            </div>}
            {card.run_id && <div className="row tiny muted" role="group" aria-label="关联执行状态">
              <span>关联执行状态</span><RunTag run={{ status: card.run_status, needs_review: card.run_needs_review }} showStatus />
            </div>}
          </div>
          {followup ? <div>
            <strong>续办进展 · {workDisplayName(followup.work_title, '工作事项')}</strong>
            <RichText value={followup.summary} linkURLs />
            <div className="row operations-targets">
              <button className="btn small" type="button" onClick={() => onOpenDetail('work', followup.work_id)}>查看原工作</button>
              {followup.update_id
                ? <button className="btn small" type="button" onClick={() => onOpenDetail('update', followup.update_id!)}>查看进展记录</button>
                : <button className="btn small" type="button" onClick={() => onOpenDetail('run', followup.run_id)}>查看续办执行</button>}
            </div>
          </div> : !replacesRunSummary && card.run_summary && (card.run_status === 'finished' ? <WorkerResultText value={card.run_summary} /> : <p className="operations-preserve">{card.run_summary}</p>)}
          {card.run_error && (card.run_status === 'failed' ? <ErrorNote>{card.run_error}</ErrorNote> :
            <p className="source-note operations-preserve">{card.run_error}</p>)}
          <div className="row operations-targets">
            {card.work_id && <button className="btn small" type="button" onClick={() => onOpenDetail('work', card.work_id!)}>查看工作 <Icon name="chevron" size={13} /></button>}
            {card.run_id && <button className="btn small" type="button" onClick={() => onOpenDetail('run', card.run_id!)}>查看执行 <Icon name="chevron" size={13} /></button>}
            {card.blocking_run_id && card.blocking_run_id !== card.run_id && <button className="btn small" type="button"
              onClick={() => onOpenDetail('run', card.blocking_run_id!)}>查看先前执行 <Icon name="chevron" size={13} /></button>}
          </div>
        </section>}
        {result && <section className="panel manager-task" aria-label="相关执行结果" data-manager-unread-target tabIndex={-1}>
          <div className="row operations-targets"><RunTag run={result} showStatus /></div>
          {result.checkpoint?.summary && (result.status === 'finished' ? <WorkerResultText value={result.checkpoint.summary} /> : <p className="operations-preserve">{result.checkpoint.summary}</p>)}
          {result.error && (result.status === 'failed' ? <ErrorNote>{result.error}</ErrorNote> :
            <p className="source-note operations-preserve">{result.error}</p>)}
          <button className="btn small" type="button" onClick={() => onOpenDetail('run', result.id)}>查看执行 <Icon name="chevron" size={13} /></button>
        </section>}
        {question && <section className="panel manager-task" aria-label="待决定事项"
          data-manager-unread-target tabIndex={-1}>
          <p className="operations-preserve">{question.question}</p>
          <button className="btn small" type="button" onClick={() => onOpenDetail('attention', question.id)}>
            查看待决定事项 <Icon name="chevron" size={13} />
          </button>
        </section>}
        <div className="row manager-turn-time">
          <time className="tiny muted" dateTime={turn.created_at}>{stamp(turn.created_at)}</time>
          {reference && !turn.work_id && !projectID && !projectAlreadyLinked && <button className="link tiny" type="button"
            onClick={() => onOpenDetail(reference.kind === 'project' ? 'mission' : reference.kind, reference.id)}>查看关联{managerFocusLabel[reference.kind]}</button>}
        </div>
      </article>
    })}
  </div>
}
