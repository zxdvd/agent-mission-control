import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ErrorNote, RunTag, Tag, stamp, textError } from './operations-ui'
import { api, Icon, State, useApp, useData, write } from './shared'

const conversationPath = '/manager/chat?limit=30'
export const managerMessagesPath = '/manager/chat/messages'

export type ManagerTurn = {
  id: string
  request_id: string
  sequence?: number
  text: string
  state: 'queued' | 'thinking' | 'answered' | 'dispatched' | 'failed'
  reply?: string
  error?: { code: string; message: string }
  focus?: ManagerFocus
  work_id?: string
  work_title?: string
  work_status?: string
  run_id?: string
  run_status?: string
  run_summary?: string
  run_error?: string
  run_needs_review?: boolean
  blocking_run_id?: string
  created_at: string
  updated_at: string
}

type ManagerPage = { items: ManagerTurn[]; next_cursor?: string; current_work_id?: string; current_run_id?: string }
export type ManagerFocus = { kind: 'work' | 'artifact'; id: string }
export type ManagerDetailKind = ManagerFocus['kind'] | 'run'
type LiveRun = { id: string; status: string; needs_review?: boolean; error?: string; checkpoint?: { summary?: string } }

function runInProgress(status: string | undefined) {
  return status === 'queued' || status === 'starting' || status === 'running'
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

export function useManagerConversation(enabled: boolean, visible: boolean) {
  const { authRevision } = useApp()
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
  const [loadingOlder, setLoadingOlder] = useState(false)
  const [olderError, setOlderError] = useState('')
  const [retrying, setRetrying] = useState<{ id: string; error?: string }>()
  const olderRequest = useRef<AbortController | null>(null)
  const activeAuth = useRef(authRevision)
  activeAuth.current = authRevision
  const cursor = olderCursor === undefined ? head.data?.next_cursor : olderCursor

  useEffect(() => {
    const items = head.data?.items
    if (items) setRecords(previous => mergeTurns(previous, items))
  }, [head.data])

  useLayoutEffect(() => {
    setRecords(new Map())
    setOlderCursor(undefined)
    setOlderError('')
    setLoadingOlder(false)
    setRetrying(undefined)
    return () => {
      olderRequest.current?.abort()
      olderRequest.current = null
    }
  }, [authRevision])

  const turns = useMemo(() => [...records.values()].sort(compareTurns), [records])
  const oldestOnHead = head.data?.items?.[0]
  const awaitingReply = turns.some(turn => (turn.state === 'queued' || turn.state === 'thinking') &&
    (!oldestOnHead || compareTurns(turn, oldestOnHead) >= 0))
  const active = awaitingReply || turns.some(turn => runInProgress(turn.run_status))
  const liveHead = new Set(head.data?.items?.map(turn => turn.run_id))
  const olderRuns = [...new Set(turns.flatMap(turn => {
    return turn.run_id && !liveHead.has(turn.run_id) && runInProgress(turn.run_status) ? [turn.run_id] : []
  }))].sort()
  const hasOlderRuns = olderRuns.length > 0
  const liveOlder = useData(`manager-older-runs:${olderRuns.join(',')}`, async signal => {
    const results = await Promise.allSettled(olderRuns.map(id => api<LiveRun>(`/runs/${encodeURIComponent(id)}`, { signal })))
    return results.flatMap(result => result.status === 'fulfilled' ? [result.value] : [])
  }, enabled && hasOlderRuns)

  useEffect(() => {
    if (!liveOlder.data?.length) return
    const byID = new Map(liveOlder.data.map(run => [run.id, run]))
    setRecords(previous => {
      const updated = new Map(previous)
      for (const turn of previous.values()) {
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
    if (!enabled || !hasOlderRuns) return
    const timer = window.setInterval(liveOlder.reload, 5000)
    return () => window.clearInterval(timer)
  }, [enabled, hasOlderRuns, liveOlder.reload])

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
      setOlderCursor(page.next_cursor && page.next_cursor !== cursor ? page.next_cursor : null)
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

  return { head, turns, cursor, loadingOlder, olderError, loadOlder, record, retrying, retry }
}

type TaskCard = Pick<ManagerTurn, 'work_id' | 'work_title' | 'work_status' | 'run_id' | 'run_status' |
  'run_summary' | 'run_error' | 'run_needs_review' | 'blocking_run_id'>

function taskCards(turns: ManagerTurn[]) {
  const cards = new Map<string, TaskCard>()
  const anchors = new Map<string, string>()
  for (const turn of turns) {
    if (!turn.work_id && !turn.run_id && turn.state !== 'dispatched') continue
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

export function ManagerHistory({ history, floating, submissionRevision, onOpenDetail }: {
  history: ReturnType<typeof useManagerConversation>; floating: boolean; submissionRevision: number
  onOpenDetail(kind: ManagerDetailKind, id: string): void
}) {
  const panel = useRef<HTMLDivElement>(null)
  const followLatest = useRef(true)
  const lastSubmission = useRef(submissionRevision)
  const { turns, head, cursor, loadingOlder, olderError, loadOlder, retrying, retry } = history
  const cards = useMemo(() => taskCards(turns), [turns])
  const latest = turns.at(-1)

  useLayoutEffect(() => {
    if (lastSubmission.current !== submissionRevision) {
      lastSubmission.current = submissionRevision
      followLatest.current = true
    }
    const element = panel.current
    if (element && followLatest.current) element.scrollTop = element.scrollHeight
  }, [turns, submissionRevision])

  return <div className={floating ? 'manager-float-history' : 'manager-page-history'} ref={panel}
    tabIndex={0} role="region" aria-label="Manager 对话记录"
    onScroll={event => {
      const element = event.currentTarget
      followLatest.current = element.scrollHeight - element.clientHeight - element.scrollTop < 24
    }}>
    <State loading={head.loading && !head.data} error={head.error} empty={!head.loading && !turns.length ? '暂无对话消息' : undefined} retry={head.reload} />
    {cursor && <div className="manager-history-earlier">
      <button className="btn small" type="button" disabled={loadingOlder} onClick={() => {
        followLatest.current = false
        void loadOlder()
      }}>{loadingOlder ? '正在读取…' : '加载更早消息'}</button>
      {olderError && <ErrorNote>{olderError}</ErrorNote>}
    </div>}
    {turns.map(turn => {
      const card = cards.get(turn.id)
      const isRetrying = retrying?.id === turn.id && !retrying.error
      return <article key={turn.id} aria-label={turn.text} className="manager-turn">
        <div className="chat-msg user"><div className="chat-bubble operations-preserve"><span className="manager-speaker">你</span><div>{turn.text}</div></div></div>
        {turn.reply && <div className="chat-msg"><div className="avatar" aria-hidden="true">M</div>
          <div className="chat-bubble operations-preserve" aria-live={latest?.id === turn.id ? 'polite' : undefined}>
            <span className="manager-speaker">{turn.work_id ? 'Manager · 提交时' : 'Manager'}</span><div>{turn.reply}</div>
          </div>
        </div>}
        {(turn.state === 'queued' || turn.state === 'thinking') && <p className="source-note" role="status">
          {turn.state === 'queued' ? '等待 Manager 处理' : 'Manager 正在处理'}
        </p>}
        {turn.state === 'failed' && <div className="manager-conversation-error">
          <ErrorNote>{turn.error?.message || 'Manager 未能处理此消息。'}</ErrorNote>
          {retrying?.id === turn.id && retrying.error && <ErrorNote>{retrying.error}</ErrorNote>}
          {latest?.id === turn.id && <button className="btn small" type="button" onClick={() => void retry(turn.id)} disabled={isRetrying}>
            {isRetrying ? '正在重试…' : '重试处理'}
          </button>}
        </div>}
        {card && <section className="panel manager-task" aria-label={card.work_title || '关联工作'}>
          <div className="row operations-targets"><strong>{card.work_title || '关联工作'}</strong>
            {card.work_id && head.data?.current_work_id === card.work_id && <Tag>当前工作</Tag>}
            {card.run_status ? <RunTag run={{ status: card.run_status, needs_review: card.run_needs_review }} /> : <Tag>{workStatus[card.work_status ?? ''] || '已登记'}</Tag>}
          </div>
          {card.run_summary && <p className="operations-preserve">{card.run_summary}</p>}
          {card.run_error && <p className="source-note operations-preserve">{card.run_error}</p>}
          <div className="row operations-targets">
            {card.work_id && <button className="btn small" type="button" onClick={() => onOpenDetail('work', card.work_id!)}>查看工作 <Icon name="chevron" size={13} /></button>}
            {card.run_id && <button className="btn small" type="button" onClick={() => onOpenDetail('run', card.run_id!)}>查看执行 <Icon name="chevron" size={13} /></button>}
            {card.blocking_run_id && card.blocking_run_id !== card.run_id && <button className="btn small" type="button"
              onClick={() => onOpenDetail('run', card.blocking_run_id!)}>查看先前执行 <Icon name="chevron" size={13} /></button>}
          </div>
        </section>}
        <div className="row manager-turn-time">
          <time className="tiny muted" dateTime={turn.created_at}>{stamp(turn.created_at)}</time>
          {turn.focus && !turn.work_id && <button className="link tiny" type="button"
            onClick={() => onOpenDetail(turn.focus!.kind, turn.focus!.id)}>查看关联{turn.focus.kind === 'artifact' ? '产物' : '工作'}</button>}
        </div>
      </article>
    })}
  </div>
}
