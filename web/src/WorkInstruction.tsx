import { createContext, useContext, useId, useRef, useState } from 'react'
import type { KeyboardEvent, ReactNode } from 'react'
import type { ManagerTurn } from './ManagerConversation'
import { managerMessagesPath, runInProgress, turnNeedsReply } from './ManagerConversation'
import { modelSelectionSources } from './model-options'
import { requestID, runInfo, textError } from './operations-ui'
import { RichText } from './RichText'
import { api, Icon, State, useApp, useData, write } from './shared'

type WorkerReceipt = {
  status: string
  started: boolean
  waiting?: { message: string }
  requires_prior_session?: boolean
  native_session_mode?: 'new' | 'reused'
  selected_model?: string
  selection_source?: string
}
type DetailTurn = ManagerTurn & { display_reply?: string; worker?: WorkerReceipt; disposition?: string }

type InstructionAction = 'ask' | 'execute' | 'resume'
type Draft = { text: string; attempt?: { id: string; action: InstructionAction }; sending?: boolean; error?: string }
const DraftContext = createContext<{
  drafts: Map<string, Draft>
  save: (workID: string, draft?: Draft) => void
  workTitles: ReadonlyMap<string, string>
  rememberTitle: (workID: string, title: string) => void
} | null>(null)

export function WorkInstructionDrafts({ children }: { children: ReactNode }) {
  const { authRevision } = useApp()
  const [session, setSession] = useState(() => ({ authRevision, drafts: new Map<string, Draft>(), workTitles: new Map<string, string>() }))
  if (session.authRevision !== authRevision) setSession({ authRevision, drafts: new Map(), workTitles: new Map() })
  function save(workID: string, draft?: Draft) {
    setSession(previous => {
      if (previous.authRevision !== authRevision) return previous
      const next = new Map(previous.drafts)
      if (draft) next.set(workID, draft)
      else next.delete(workID)
      return { ...previous, drafts: next }
    })
  }
  function rememberTitle(workID: string, title: string) {
    setSession(previous => {
      if (previous.authRevision !== authRevision || previous.workTitles.get(workID) === title) return previous
      return { ...previous, workTitles: new Map(previous.workTitles).set(workID, title) }
    })
  }
  return <DraftContext.Provider value={{ drafts: session.drafts, save, workTitles: session.workTitles, rememberTitle }}>{children}</DraftContext.Provider>
}

export function useWorkChatTitle(workID?: string) {
  const context = useContext(DraftContext)
  return workID ? context?.workTitles.get(workID) : undefined
}

type DetailPage = { items: DetailTurn[] }
function receiptRefreshAfter(page?: DetailPage) {
  const turn = page?.items[0]
  if (turn && turnNeedsReply(turn)) return 1000
  if (!page || runInProgress(turn?.worker?.status)) return 5000
}

export function managerComposerKey(event: KeyboardEvent<HTMLTextAreaElement>, change: (value: string) => void, send: () => void) {
  if (event.key !== 'Enter' || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229 ||
      event.altKey || event.metaKey || event.shiftKey) return
  event.preventDefault()
  const input = event.currentTarget
  if (event.ctrlKey) {
    input.setRangeText('\n', input.selectionStart, input.selectionEnd, 'end')
    change(input.value)
  } else if (!event.repeat && input.value.trim()) send()
}

export function WorkInstruction({ workID, workTitle, visible, onRecord }: { workID: string; workTitle?: string; visible: boolean; onRecord?(turn: ManagerTurn): void }) {
  const { refresh, open } = useApp()
  const { drafts, save, rememberTitle } = useContext(DraftContext)!
  const inputID = useId()
  const options = useRef<HTMLDetailsElement>(null)
  const draft = drafts.get(workID)
  const text = draft?.text ?? ''
  const sending = draft?.sending
  const path = '/manager/chat?' + new URLSearchParams({ detail_work_id: workID, limit: '1', include_display: 'true' })
  const { data, error: readError, reload } = useData<DetailPage>(path, signal => api(path, { signal }), visible, receiptRefreshAfter)
  const [accepted, setAccepted] = useState<DetailTurn>()
  const latest = data?.items[0]
  // The POST receipt can arrive before the latest history read catches up.
  const turn = accepted && (!latest || (accepted.sequence ?? 0) > (latest.sequence ?? 0)) ? accepted : latest
  const pending = turn && turnNeedsReply(turn)
  const worker = turn?.worker
  const runID = turn?.run_id || turn?.blocking_run_id
  const resumeIssue = worker?.requires_prior_session && (worker.waiting?.message || turn?.run_error)
  const active = runInProgress(worker?.status)
  const blockingID = turn?.blocking_run_id
  const runLabel = turn?.run_id ? '本条安排的执行' : turn?.disposition === 'waiting_previous_attempt' ? '查看阻塞执行' : '已有执行'

  async function send(action: InstructionAction) {
    if (!draft || sending || pending || !text.trim()) return
    if (options.current) options.current.open = false
    const attempt = draft.attempt?.action === action ? draft.attempt : { id: requestID(), action }
    save(workID, { text, attempt, sending: true })
    try {
      const receipt = await write<DetailTurn>('POST', managerMessagesPath, {
        request_id: attempt.id, detail_work_id: workID, text: text.trim(), allow_dispatch: action !== 'ask',
        ...(action === 'resume' && { require_prior_session: true }),
      })
      if (workTitle) rememberTitle(workID, workTitle)
      onRecord?.(receipt)
      setAccepted(receipt)
      save(workID)
      refresh()
    } catch (cause) {
      save(workID, { text, attempt, error: textError(cause) })
    }
  }

  const change = (value: string) => save(workID, value ? { text: value } : undefined)
  const disabled = !text.trim() || sending || pending
  const input = <textarea id={inputID} aria-label="补充指令" rows={onRecord ? 2 : 1} maxLength={8000} value={text}
    disabled={sending} title="Enter 发送，Ctrl+Enter 换行" placeholder={onRecord ? '询问这项工作，或写下要执行的指令' : '给这项工作补充指示…'}
    onChange={event => change(event.target.value)} onKeyDown={event => managerComposerKey(event, change, () => void send('ask'))} />
  const sendButton = <button className="btn" type="button" disabled={disabled} onClick={() => void send('ask')}>
    {sending ? '发送中…' : onRecord ? '询问 Manager' : '发送'}
  </button>
  const workerActions = <>
    <button className="btn" type="button" disabled={disabled} onClick={() => void send('execute')}>请 Worker 执行</button>
    <button className="btn" type="button" disabled={disabled} onClick={() => void send('resume')}>仅沿用原会话执行</button>
  </>
  return <section className={onRecord ? 'drawer-section work-instruction' : 'work-instruction work-composer'} aria-label="补充指令">
    {onRecord && <>
      <h3><label htmlFor={inputID}>补充指令</label></h3>
      {input}
      <div className="row">{sendButton}{workerActions}</div>
    </>}
    <State error={draft?.error || readError} retry={readError ? reload : undefined} />
    {turn && <div role="status">
      <strong>本条指令回执{pending && ' · Manager 处理中'}</strong>
      <div className="small muted truncate" title={turn.text}>{turn.text}</div>
      {turn.error ? <p>{turn.error.message}</p> : turn.reply && <RichText value={worker ? turn.reply.split('\n')[0] : turn.display_reply || turn.reply} />}
      {worker && runID && <div className="small">
        <button type="button" className="link" onClick={() => open('run', runID)}>{runLabel} · {
          worker.status === 'queued' ? '已安排（排队中）' : active && !worker.started ? '已安排' : runInfo(worker)[0]
        }</button>
        {worker.requires_prior_session && !worker.native_session_mode && active && (resumeIssue ? ' · 已要求沿用原会话' : ' · 已要求沿用，等待原生会话回报')}
        {worker.native_session_mode && (worker.native_session_mode === 'new' ? ' · 新开原生会话' : ' · 沿用原生会话')}
        {worker.selected_model && <> · 已选 {worker.selected_model}{worker.selection_source && `（${modelSelectionSources[worker.selection_source] ?? worker.selection_source}）`}</>}
        {' · 原卡未显示实际模型，可查看执行详情'}
        {resumeIssue && <p>{resumeIssue}</p>}
      </div>}
      {blockingID && turn.run_id && blockingID !== turn.run_id && <button type="button" className="link" onClick={() => open('run', blockingID)}>查看阻塞执行 · {blockingID}</button>}
    </div>}
    {!onRecord && <div className="work-composer-input">
      {input}{sendButton}
      <details ref={options} className="work-composer-options">
        <summary aria-label="执行选项" title="执行选项"><Icon name="chevron-down" size={14} /></summary>
        <div>{workerActions}</div>
      </details>
    </div>}
  </section>
}
