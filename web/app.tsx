import { StrictMode, useCallback, useEffect, useRef, useState, type ReactNode, type FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import {
  Layers,
  Inbox,
  Plus,
  Search,
  X,
  ArrowUp,
  ChevronRight,
  MessageSquareText,
  Copy,
  RefreshCw,
  History,
  Link2,
  UserRound,
  Download,
  ExternalLink,
  CircleCheck,
  FileInput,
  ArrowRight,
  ArrowLeft,
  Repeat2,
} from 'lucide-react'
import type {
  ReplayResult,
  ReplayItem as Item,
  TimelineRow,
  Goal,
  Status,
  EngineEvent,
  Batch,
} from '../src/engine.mjs'
import type { Note, Project } from '../src/store.mjs'
import { Connection } from './Connection.js'
import { RoutineList, RoutineDetails, TermsFields } from './Routines.js'
import { artifacts, held, longTerm, routines } from '../src/routines.mjs'
import { Queue, Request, canChat, ProjectIcon, stamp, draftKey, platform, personal as isAsk } from './Desk.js'
import './styles.css'
import './desk.css'
import './routines.css'

// Stored project IDs reject NUL, so a project can never shadow this view.
const routineView = '\0routines'

type Dialog =
  | 'connection'
  | 'project'
  | 'work'
  | 'terms'
  | 'skip'
  | 'search'
  | 'stop'
  | 'guide'
  | 'import'
  | 'history'
  | 'keys'
  | 'update'
type Message = Note & { author?: string; replyTo?: string; state?: string; local?: boolean }
export type Data = ReplayResult & {
  requiresToken: boolean
  projects: Project[]
  notes: Message[]
  revision: number
  sync: string
  labels: Record<Status, string>
  names: Record<EngineEvent['kind'], string>
  linked: string[]
  chats: string[]
  feedback: Record<string, 'item' | 'project'>
  dsh: { projects: string[]; items: string[]; ready: boolean }
  signals: Record<string, string>
  reviews: Record<string, string>
  batches: Batch[]
  issue: string
}
const goals: Record<Goal, string> = {
  task: '一般委托',
  analysis: '只分析评审',
  test: '评审跟到实测',
  schedule: '跟进原定时',
  follow: '等原负责人回报',
  watch: '线上观察',
  batch: '联合发布',
  production: '发布后验证',
  shared: '共用决定',
  background: '背景资料',
}
// On a plain HTTP intranet origin the browser only exposes getRandomValues.
const id = () =>
  crypto.randomUUID?.() ??
  Array.from(crypto.getRandomValues(new Uint8Array(16)), (v) => v.toString(16).padStart(2, '0')).join('')
async function copyText(value: string) {
  if (navigator.clipboard) return navigator.clipboard.writeText(value)
  const previous = document.activeElement
  const field = document.createElement('textarea')
  field.className = 'copySource'
  field.readOnly = true
  field.value = value
  document.body.append(field)
  try {
    field.select()
    if (!document.execCommand('copy')) throw Error('无法复制')
  } finally {
    field.remove()
    if (previous instanceof HTMLElement) previous.focus({ preventScroll: true })
  }
}
const now = () => new Date().toISOString()
const when = (s: string) =>
  new Intl.DateTimeFormat('zh-CN', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  }).format(new Date(s))
const isOpen = (i: Item) => Boolean(i.review?.offer) || !['done', 'stop', 'idle'].includes(i.status)
const ownerLabel = (i: Item) =>
  i.review?.action === 'assess'
    ? i.review.step
      ? '项目主会话判断'
      : i.review.assessment?.questionId
        ? '项目主会话'
        : i.owner
    : i.owner
const noResume = '已入队，但原会话未能恢复。请检查主机上的 Codex 服务，不要重发。'
const needsCheck = (i: Item) => i.status === 'gap' || !!i.silentDays
function Chip({ item, data }: { item: Item; data: Data }) {
  if (item.review?.offer) return <span className="chip ask">待我评审</span>
  if (item.status === 'ask') return <span className="chip ask">待我决定</span>
  if (held(item.routine) && !item.stopKind && !(item.kind === 'task' && item.status === 'done'))
    return <span className="chip wait">{item.routine?.pause ? 'PMC 已暂停' : '原端已暂停'}</span>
  if (item.silentDays || item.status === 'gap') return <span className="chip gap">跟进缺口</span>
  const text =
    item.stopKind === 'authorization'
      ? '放行已撤回'
      : item.stopKind === 'confirmed'
        ? '已停'
        : data.labels[item.status]
  return <span className={'chip ' + item.status}>{text}</span>
}
function Empty({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="empty">
      <CircleCheck size={22} />
      <h3>{title}</h3>
      {children}
    </div>
  )
}
function Overlay({ title, children, close }: { title: string; children: ReactNode; close: () => void }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const m = ref.current!
    m.showModal()
    return () => m.close()
  }, [])
  return (
    <dialog
      ref={ref}
      onCancel={(e) => {
        e.preventDefault()
        close()
      }}
      onClick={(e) => {
        if (e.target === ref.current) {
          const b = ref.current!.getBoundingClientRect()
          if (e.clientX < b.left || e.clientY < b.top || e.clientX > b.right || e.clientY > b.bottom) close()
        }
      }}
    >
      <div className="dialogHead between">
        <h2>{title}</h2>
        <button type="button" className="icon" aria-label="关闭" onClick={close}>
          <X size={19} />
        </button>
      </div>
      {children}
    </dialog>
  )
}
function lockDesk() {
  window.dispatchEvent(new Event('pmc-lock'))
}
async function request(url: string, body?: unknown) {
  const r = await fetch(
    url,
    body === undefined
      ? { cache: 'no-store' }
      : {
          method: 'POST',
          headers: { 'content-type': 'application/json', 'X-PMC': 'desk' },
          body: JSON.stringify(body),
        },
  )
  if (r.status === 401 && url !== '/api/login') lockDesk()
  const out = await r.json().catch(() => ({ error: '工作台服务暂时不可用' }))
  if (!r.ok) throw new Error(out.error || '暂时无法连接')
  return out
}
const factName = (e: TimelineRow, data: Data) =>
  e.kind === 'ci' || e.kind === 'stage' || e.kind === 'test'
    ? { ci: 'CI ', stage: '测试环境部署', test: '目标环境实测' }[e.kind] +
      (e.result === 'ok' ? '通过' : '失败')
    : data.names[e.kind]
const shortFact = (e: TimelineRow, item?: Item) => {
  let a = e.note || ''
  if (e.kind === 'review') {
    if (e.signal === 'evidence')
      return [e.patch, e.note, e.handled?.map((x) => x.note).join('。')].filter(Boolean).join(' · ')
    if (e.signal !== 'snapshot') return e.patch + ' · ' + e.note
    return [
      e.patch,
      e.closed ? '已关闭' : e.open.length + ' 条未结讨论',
      e.hold,
      e.reviewed?.patch === e.patch && '已有同版作者评审凭据',
      e.votes?.join('、'),
      e.handled?.map((x) => x.id + ' ' + x.note).join('。'),
    ]
      .filter(Boolean)
      .join(' · ')
  }
  if ('rev' in e) a = [e.rev, 'env' in e ? e.env : '', a].filter(Boolean).join(' · ')
  if (e.kind === 'deployed') a = e.change + ' 已包含在 ' + a + ' · 约定 ' + e.windows + ' 个时段'
  if (e.kind === 'delivery')
    a =
      (e.party ? e.party + ' · ' : '') +
      {
        queued: '已入队，等待接手',
        claimed: '登记投递，尚无结果',
        unknown: '投递结果未知，先核对',
        resume_failed: noResume,
      }[e.state]
  if (e.kind === 'stop' && e.scope === 'verification') a = '仅停止验证 · ' + a
  if (e.kind === 'stop' && e.for) a = '仅一次原定时 · ' + a
  if (e.kind === 'scheduled')
    a =
      (e.startAt ? '约定 ' + stamp(e.startAt) + ' 启动 · ' : '') +
      (e.due ? '预计在 ' + stamp(e.due) + ' 前收到结果' : '未约定最晚回执')
  if (e.kind === 'run')
    a = [
      e.result === 'ok' ? '运行成功' : '运行失败',
      e.retryOf && '重试',
      e.observed &&
        '原端记录，计划 ' + stamp(e.observed.scheduledAt) + '，实际启动 ' + stamp(e.observed.startedAt),
      a,
    ]
      .filter(Boolean)
      .join(' · ')
  if (e.kind === 'routine')
    a = [
      e.action === 'describe'
        ? [e.cadence, e.source].filter(Boolean).join(' · ')
        : e.action === 'external'
          ? e.state === 'paused'
            ? '原端已暂停'
            : '原端已启用'
          : e.action === 'pause'
            ? '暂停 PMC 派发'
            : '恢复 PMC 派发',
      a,
    ]
      .filter(Boolean)
      .join(' · ')
  if (e.kind === 'output') a = artifacts[e.artifact] + ' · ' + e.note
  if (e.kind === 'sample')
    a +=
      ' · ' +
      e.requests +
      ' 次请求 · ' +
      (e.complete ? '采集完整' : '采集不全') +
      ' · ' +
      (e.result === 'ok' ? '未见异常' : '发现异常')
  if ((e.kind === 'run' || e.kind === 'sample') && e.ticket)
    a += ' · ' + e.ticket.system + ' / ' + e.ticket.id
  if (e.kind === 'joined') a = '共同原因交给原工单核查，运行和恢复仍独立确认。'
  if (e.kind === 'receipt') a = e.party + ' · ' + e.note
  if (e.kind === 'question') a = e.note + (e.until ? ' · ' + stamp(e.until) + ' 到期' : '')
  if (e.kind === 'listening' && e.checkAt) a += ' · ' + stamp(e.checkAt) + ' 复查一次'
  if (e.kind === 'approve' || e.kind === 'released')
    a = Object.entries(e.builds)
      .filter(([id]) => item?.parent !== e.ref || item.id === id)
      .map(([k, v]) => k + ' / ' + v)
      .join('，')
  return a
}
function ReviewEvidence({ review: r }: { review: NonNullable<Item['review']> }) {
  return (
    <div className="reviewEvidence">
      {r.readAt && <small>最近核对平台　{stamp(r.readAt)}</small>}
      {r.eligibleAt && <p>原端最早可执行　{stamp(r.eligibleAt)}</p>}
      {r.hold && <p>暂缓递交 · {r.hold}</p>}
      {r.open.length > 0 && <p>未结讨论　{r.open.join('、')}</p>}
      {r.missing.length > 0 && <p>待补依据　{r.missing.join('、')}</p>}
      {!!r.votes?.length && <p>平台分项　{r.votes.join('、')}</p>}
      {r.reviewed && (
        <a className="proofLink" target="_blank" rel="noreferrer" href={r.reviewed.evidenceUrl}>
          本版已有作者评审凭据 <ExternalLink size={13} />
        </a>
      )}
      {r.handled.map((x) => (
        <p key={x.id}>
          <a className="proofLink" href={x.evidenceUrl} target="_blank" rel="noreferrer">
            {x.id} ·{' '}
            {x.outcome === 'changed' ? '已改' : x.outcome === 'needs_decision' ? '风险仍在' : '未采纳'}{' '}
            <ExternalLink size={12} />
          </a>{' '}
          {x.note}
        </p>
      ))}
    </div>
  )
}
function TurnStatus({ item, project, dsh }: { item?: string; project?: string; dsh: Data['dsh'] }) {
  const [msg, setMsg] = useState('')
  const [pending, setPending] = useState(false)
  if (item ? dsh.items.includes(item) : project && dsh.projects.includes(project))
    return <small>最近一轮可在 DSH 原会话核对。本项仍以实际回执为准。</small>
  async function inspect() {
    setPending(true)
    try {
      const { turn } = await request('/api/turn', { ref: item, project })
      const state: Record<string, string> = {
        completed: '已结束',
        inProgress: '执行中',
        interrupted: '被中断',
        failed: '执行失败',
      }
      if (!turn) setMsg('当前绑定的会话没有可见轮次。')
      else {
        const at = turn.completedAt || turn.startedAt
        setMsg(
          '当前会话最近一轮' +
            (at ? ' · ' + stamp(at) : '') +
            ' ' +
            state[turn.status] +
            '。该轮可能在做其他事，本项仍以回执为准。',
        )
      }
    } catch (e) {
      setMsg(e instanceof Error ? e.message : '未查到最近一轮，请到原会话核对。')
    } finally {
      setPending(false)
    }
  }
  return (
    <div className="peek">
      <button type="button" className="link" disabled={pending} onClick={inspect}>
        <History size={14} />
        {pending ? '正在只读核对…' : '查看会话最近一轮'}
      </button>
      {msg && <p role="status">{msg}</p>}
    </div>
  )
}
function Conversation({
  data,
  project,
  item,
  inline,
  connect,
  send,
  busy,
}: {
  data: Data
  project: string
  item?: Item
  inline?: boolean
  connect: (project: string, ref?: string) => void
  send: (m: Message) => Promise<boolean>
  busy: boolean
}) {
  const draft = draftKey(project, item)
  const [pending, setPending] = useState<{ id: string; at: string; text: string }>(() => {
    const saved = localStorage.getItem(draft)
    if (saved)
      try {
        const n = JSON.parse(saved)
        if (typeof n?.text === 'string' && n.id && n.at && !data.notes.some((m) => m.id === n.id)) return n
      } catch {}
    return { id: id(), at: now(), text: '' }
  })
  const text = pending.text
  // Delivery receipts and CLI replies inherit the exact scope of their parent.
  const own = data.notes.filter((n) => n.project === project)
  const parents = new Map(own.filter((n) => !n.replyTo).map((n) => [n.id, n.ref]))
  const notes = own.filter((n) =>
    n.replyTo ? parents.has(n.replyTo) && parents.get(n.replyTo) === item?.id : n.ref === item?.id,
  )
  const destination = item
    ? Object.hasOwn(data.feedback, item.id)
      ? data.feedback[item.id]
      : undefined
    : canChat(data, project)
      ? 'project'
      : undefined
  const live = !!destination
  const recipient = destination === 'item' ? '事项原会话' : '项目主会话'
  const lastSent = notes.findLast((n) => n.author === 'user' && !n.local)
  const feed = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const el = feed.current!
    el.scrollTop = el.scrollHeight
  }, [notes.length])
  const input = (val: string) => {
    const next = { id: id(), at: now(), text: val }
    setPending(next)
    if (val) localStorage.setItem(draft, JSON.stringify(next))
    else localStorage.removeItem(draft)
  }
  async function submit(e: FormEvent) {
    e.preventDefault()
    if (!text.trim() || busy) return
    const ok = await send({
      ...pending,
      project,
      text: text.trim(),
      ...(item ? { ref: item.id, patch: item.review?.patch, readAt: item.review?.readAt } : {}),
    })
    if (ok) {
      setPending({ id: id(), at: now(), text: '' })
      if (localStorage.getItem(draft) === JSON.stringify(pending)) localStorage.removeItem(draft)
    }
  }
  const importRequest =
    '帮我把这个项目已有的工作接进来。先读主机上的接入说明，按事项归并当前会话、评审、原定时和已有回执。只把核实过的工作和证据写入 PMC，保留叫停和改口。不要另开会话或重建定时。缺来源就留缺口，最后只汇报覆盖情况和真正要我决定的事。'
  const revisit = data.items.filter((i) => i.project === project && (i.coverage || needsCheck(i)))
  return (
    <section className={'chat ' + (inline ? 'inline-talk' : 'side-talk')}>
      <div className="talk-head">
        <MessageSquareText size={16} />
        <strong>{live ? recipient : '工作台笔记'}</strong>
        <span>
          {inline ? (live ? '不会发到评审平台' : '只保存笔记，未发送到执行端') : item?.title || project}
        </span>
        {!live && item && (inline || longTerm(item)) && (
          <button className="link" onClick={() => connect(project, item.review?.offer ? item.id : undefined)}>
            <Link2 size={14} />
            {item.review?.offer ? '连接原评审会话' : '连接项目主会话'}
          </button>
        )}
      </div>
      <div className="chatfeed" ref={feed}>
        {!inline && notes.length === 0 && (
          <div className="starter">
            <MessageSquareText size={27} />
            <h2>{live ? '接着原会话聊' : item ? '留下这件事的约定' : '留下这个项目的约定'}</h2>
            <p>
              {live
                ? item
                  ? '可以追问进展或提出修改要求。回复和依据会留在这件事里。'
                  : '从项目主会话了解进展、调整方向或交代新工作。'
                : '还没有连接原会话。此处的笔记和其他桌面共用，接入前不会派工。'}
            </p>
          </div>
        )}
        {notes
          .filter((n) => n.author !== 'delivery')
          .map((n) => {
            const me = n.author === 'user',
              ack = notes.find((r) => r.replyTo === n.id && r.author === 'delivery'),
              replied = notes.some((r) => r.replyTo === n.id && r.author === 'agent')
            return (
              <article className={me ? 'message mine' : 'message'} key={n.id}>
                <div className="meta">
                  {me ? '我' : n.author === 'agent' ? (item ? 'Agent' : '项目 Agent') : '项目记录'}　
                  {stamp(n.at)}
                  {n.patch && <span title={n.patch}>{n.patch.slice(0, 10)}</span>}
                </div>
                <p>{n.text}</p>
                {me && (
                  <small>
                    {replied
                      ? item
                        ? '已回复'
                        : '项目会话已回复'
                      : n.local
                        ? '已保存笔记'
                        : !ack
                          ? '已存入项目，未收到投递回执'
                          : ack.state === 'queued'
                            ? '已入队，尚需原会话接手'
                            : ack.state === 'resume_failed'
                              ? noResume
                              : '投递结果待核对，请勿重复发送'}
                  </small>
                )}
                {live && !replied && n.id === lastSent?.id && (
                  <TurnStatus
                    {...(destination === 'item' ? { item: item!.id } : { project })}
                    dsh={data.dsh}
                  />
                )}
              </article>
            )
          })}
      </div>
      {!item && live && !text && (
        <div className="suggest">
          {!!revisit.length && (
            <button
              className="secondary"
              onClick={() =>
                input(
                  '帮我核对当前项目里尚未接手和缺回报的工作。先用 status 和 show 查看最新委托、停止记录与已有证据，再查原会话和原系统。能在既有委托内补齐的就推进，需要等条件的写清谁在等什么。不要重复派工、重建定时或扩大范围。只告诉我已经解决的事、仍缺的证据和需要我决定的取舍。',
                )
              }
            >
              核对 {revisit.length} 项跟进缺口
            </button>
          )}
          <button className="secondary" onClick={() => input(importRequest)}>
            <FileInput size={14} />
            帮我接入已有工作
          </button>
        </div>
      )}
      {item &&
        longTerm(item) &&
        live &&
        !text &&
        !item.stopKind &&
        !(item.kind === 'task' && item.status === 'done') && (
          <div className="suggest">
            <button
              className="secondary"
              onClick={() =>
                input(
                  '核对这项长期委托的原始触发源、实际开关、最近运行和下一次安排。用 routines 和 show 对照，按 README 的长期委托说明补齐有证据的记录及产出。保持原调度，不补跑。',
                )
              }
            >
              核对原端安排
            </button>
            <button
              className="secondary"
              onClick={() => {
                input(
                  '请在原执行端调整这项长期委托，核实生效后更新工作台记录，不新建任务、不补跑。我的调整是',
                )
                requestAnimationFrame(() =>
                  document.querySelector<HTMLTextAreaElement>('.composer textarea')?.focus(),
                )
              }}
            >
              调整实际安排
            </button>
          </div>
        )}
      <form className="composer" onSubmit={submit}>
        <textarea
          placeholder={
            live
              ? item
                ? '追问进展，或说明希望怎么改…'
                : '和 ' + project + ' 的原会话继续聊…'
              : item
                ? '写一条事项笔记…'
                : '写一条项目笔记…'
          }
          aria-label={item ? '事项输入' : '项目输入'}
          maxLength={8000}
          disabled={busy}
          value={text}
          onChange={(e) => input(e.target.value)}
          onKeyDown={(e) => {
            if (!e.nativeEvent.isComposing && e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              e.currentTarget.form?.requestSubmit()
            }
          }}
        />
        <div className="between">
          <small>
            {live
              ? 'Enter 发送 · Shift + Enter 换行'
              : item?.stopKind
                ? '跟进已停止，只保存笔记'
                : '只保存笔记，不会派工'}
          </small>
          <button className="primary" disabled={!text.trim() || busy}>
            {live ? '发送' : '保存笔记'} <ArrowUp size={15} />
          </button>
        </div>
      </form>
    </section>
  )
}
function SignIn({ enter }: { enter: () => void }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (busy) return
    const input = e.currentTarget.elements.namedItem('token') as HTMLInputElement
    setBusy(true)
    setError('')
    try {
      await request('/api/login', { token: input.value.trim() })
      enter()
    } catch (err) {
      setError(err instanceof Error ? err.message : '暂时连不上工作台，请重试。')
      input.select()
    } finally {
      setBusy(false)
    }
  }
  return (
    <main className="signin">
      <form onSubmit={submit}>
        <div className="brand">
          <span>
            <Layers size={21} />
          </span>
          <strong>PMC</strong>
          <em>项目工作台</em>
        </div>
        <h1>登录工作台</h1>
        <p className="muted">{window.location.host}</p>
        <label>
          访问令牌
          <input
            type="password"
            name="token"
            required
            autoFocus
            autoComplete="current-password"
            placeholder="输入工作台的固定令牌"
            aria-invalid={!!error}
          />
        </label>
        {error && <p role="alert">{error}</p>}
        <button className="primary" disabled={busy}>
          {busy ? '正在登录…' : '进入工作台'} <ArrowRight size={16} />
        </button>
        <small>这个浏览器会记住登录。换设备时再输入一次。</small>
      </form>
    </main>
  )
}
function Root() {
  const [locked, setLocked] = useState(false)
  useEffect(() => {
    const lock = () => setLocked(true)
    window.addEventListener('pmc-lock', lock)
    return () => window.removeEventListener('pmc-lock', lock)
  }, [])
  return locked ? <SignIn enter={() => setLocked(false)} /> : <App />
}
function HistoryList({ data, open }: { data: Data; open: (item: Item) => void }) {
  const records: { id: string; ref: string; at: string; text: string }[] = []
  const reviewed = new Set<string>()
  for (const e of data.timeline) {
    if (e.reason) continue
    if (e.kind === 'review' && e.signal === 'snapshot' && e.reviewed?.patch === e.patch) {
      const key = e.ref + ':' + e.patch
      if (reviewed.has(key)) continue
      reviewed.add(key)
      records.push({ id: e.id, ref: e.ref, at: e.at, text: '原平台已评审 · ' + e.patch })
    } else if (['answer', 'approve', 'decline', 'revoke', 'rework', 'stop'].includes(e.kind)) {
      records.push({ id: e.id, ref: e.ref, at: e.at, text: factName(e, data) + '　' + shortFact(e) })
    }
  }
  for (const n of data.notes) {
    if (n.ref && n.author === 'user')
      records.push({ id: n.id, ref: n.ref, at: n.at, text: (n.local ? '笔记' : '反馈') + '　' + n.text })
  }
  if (!records.length) return <p className="muted">还没有决定、评审或事项反馈记录。</p>
  return (
    <>
      {records
        .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
        .map((r) => {
          const item = data.items.find((i) => i.id === r.ref)
          return (
            item && (
              <button key={r.id} className="hit" onClick={() => open(item)}>
                <span>
                  <small>
                    {item.project} · {stamp(r.at)}
                  </small>
                  <strong>{item.title}</strong>
                  <small>{r.text}</small>
                </span>
                <ChevronRight size={15} />
              </button>
            )
          )
        })}
    </>
  )
}

function App() {
  const [data, setData] = useState<Data>()
  const [view, setView] = useState('')
  const [routineProject, setRoutineProject] = useState('')
  const [routineVisit, setRoutineVisit] = useState(0)
  const [scope, setScope] = useState<'item' | 'project'>('project')
  const [mode, setMode] = useState('all')
  const [query, setQuery] = useState('')
  const [returnTo, setReturnTo] = useState('')
  const [picked, setPicked] = useState('')
  const [dialog, setDialog] = useState<Dialog>()
  const [connection, setConnection] = useState<{ project: string; workId?: string; production?: boolean }>()
  const [filter, setFilter] = useState('')
  const [goal, setGoal] = useState<Goal>('task')
  const [explore, setExplore] = useState(false)
  const [stopScope, setStopScope] = useState('all')
  const [stopPlan, setStopPlan] = useState<Item['nextPlan']>()
  const [error, setError] = useState('')
  const [toast, setToast] = useState('')
  const [busy, setBusy] = useState(false)
  const [offline, setOffline] = useState(false)
  const [base, setBase] = useState(0)
  const baseRef = useRef(0),
    response = useRef(0),
    sync = useRef('')
  const toastRef = useRef<number | undefined>(undefined)
  const table = useRef<HTMLDivElement>(null)
  const positions = useRef(new Map<string, { pos: number; mode: string; query: string }>())
  const refresh = useCallback(async () => {
    const n = ++response.current
    try {
      const d: Data | { same: true; asOf: string } = await request(
        '/api/state' + (sync.current ? '?sync=' + sync.current : ''),
      )
      if (n !== response.current) return
      if ('same' in d) {
        setData((previous) => (previous ? { ...previous, asOf: d.asOf } : previous))
        setOffline(false)
        return
      }
      sync.current = d.sync
      baseRef.current = d.revision
      setData(d)
      setOffline(false)
    } catch {
      if (n === response.current) setOffline(true)
    }
  }, [])
  function tip(t: string) {
    setToast(t)
    window.clearTimeout(toastRef.current)
    toastRef.current = window.setTimeout(() => setToast(''), 3400)
  }
  function open(k: Dialog) {
    setError('')
    setBase(baseRef.current)
    setDialog(k)
    if (k === 'search') setFilter('')
    if (k === 'work') {
      setGoal(view === routineView ? 'schedule' : 'task')
      setExplore(false)
    }
    if ((k === 'stop' || k === 'update') && focus) setPicked(focus.id)
    if (k === 'stop' || k === 'skip') {
      setStopScope(focus?.nextPlan ? 'once' : 'all')
      setStopPlan(focus?.nextPlan)
    }
  }
  function connect(project: string, workId?: string) {
    setConnection({
      project,
      workId,
      production: d.items.some((i) => i.id === workId && (i.kind === 'production' || i.kind === 'follow')),
    })
    open('connection')
  }
  function close() {
    setDialog(undefined)
    setError('')
  }
  useEffect(() => {
    const trans = () => {
      if (!document.hidden) void refresh()
    }
    trans()
    const interval = setInterval(trans, 5000)
    const search = (e: KeyboardEvent) => {
      if (
        e.key.toLowerCase() === 'k' &&
        (e.ctrlKey || e.metaKey) &&
        !document.querySelector('dialog[open]')
      ) {
        e.preventDefault()
        open('search')
      }
    }
    window.addEventListener('focus', trans)
    window.addEventListener('keydown', search)
    return () => {
      clearInterval(interval)
      window.removeEventListener('focus', trans)
      window.removeEventListener('keydown', search)
    }
  }, [refresh])
  useEffect(() => {
    const escape = (e: KeyboardEvent) => {
      if (
        e.key === 'Escape' &&
        !e.isComposing &&
        view &&
        !dialog &&
        !(e.target instanceof HTMLTextAreaElement)
      )
        back()
    }
    window.addEventListener('keydown', escape)
    return () => window.removeEventListener('keydown', escape)
  })
  if (!data)
    return (
      <main className="loader">
        {offline ? (
          <>
            <h2>暂时连不上工作台</h2>
            <button className="secondary" onClick={refresh}>
              重新连接
            </button>
          </>
        ) : (
          '正在读取项目…'
        )}
      </main>
    )
  const d = data
  const showRoutines = view === routineView
  const project = d.projects.find((p) => p.id === view)
  const rows = project ? d.items.filter((i) => i.project === project.name) : d.items
  const inbox = d.items.filter(isAsk)
  const focus = rows.find((i) => i.id === picked)
  const inventory = routines(d)
  const currentRoutines = inventory.filter((r) => !r.finished)
  const routine = focus && inventory.find((r) => r.item.id === focus.id)
  const groups = [
    ['all', '全部'],
    ['mine', '待我处理'],
    ['open', '跟进中'],
    ['done', '有结果'],
    ['gap', '跟进缺口'],
    ['night', '例行与观察'],
  ]
  const subset = (key: string) =>
    rows.filter((i) => {
      if (key === 'mine') return isAsk(i)
      if (key === 'gap') return needsCheck(i) || !!i.coverage
      if (key === 'night') return longTerm(i) || i.kind === 'watch' || !!i.deployed
      if (key === 'open') return isOpen(i) && !isAsk(i)
      if (key === 'done') return i.status === 'done' && !isAsk(i)
      return true
    })
  const entries = subset(mode).filter((i) =>
    [i.title, i.id, i.detail, i.owner, platform(d, i)]
      .join(' ')
      .toLowerCase()
      .includes(query.trim().toLowerCase()),
  )
  const latest = rows
    .filter((i) => i.lastEvidenceAt)
    .sort((a, b) => Date.parse(b.lastEvidenceAt!) - Date.parse(a.lastEvidenceAt!))[0]
  const ptr = (item: Item) => d.projects.find((p) => p.name === item.project)
  const trail = (item: Item) =>
    d.timeline.filter(
      (e) =>
        e.ref === item.id ||
        (e.ref === item.parent && e.kind === 'released' && Object.hasOwn(e.builds, item.id)),
    )
  const noteError = (e: unknown) => {
    const msg = e instanceof Error ? e.message : '记录失败'
    setError(msg)
    if (!dialog) tip(msg)
  }
  async function save(changes: unknown, success: string, version = base, notify = false) {
    if (busy) return false
    setBusy(true)
    setError('')
    try {
      const result = await request('/api/write', {
        revision: version,
        changes,
        interactive: dialog !== 'import',
        notify,
      })
      const sent = result.notices?.filter((n: { state: string }) => n.state === 'queued').length
      await refresh()
      const stop = result.stopNotice?.state
      tip(
        result.warning ||
          (stop
            ? stop === 'resume_failed'
              ? noResume
              : stop === 'queued'
                ? '改口已入队，等原会话确认'
                : stop === 'received'
                  ? '原会话已确认停止'
                  : '叫停已保存，请核对原会话是否收到'
            : notify
              ? '决定已保存，' + (sent || 0) + ' 方已入队。接手以回执为准'
              : success),
      )
      if (dialog) close()
      return true
    } catch (e) {
      noteError(e)
      await refresh()
      return false
    } finally {
      setBusy(false)
    }
  }
  function go(key: string, select = '', previous = '') {
    if (project && !focus) positions.current.set(view, { pos: table.current?.scrollTop || 0, mode, query })
    const last = positions.current.get(key)
    setView(key)
    setReturnTo(previous)
    setPicked(select)
    setScope(select ? 'item' : 'project')
    setMode(last?.mode || 'all')
    setQuery(last?.query || '')
    close()
    requestAnimationFrame(() => {
      if (table.current) table.current.scrollTop = select ? 0 : last?.pos || 0
    })
  }
  function pickItem(i: Item) {
    go(
      ptr(i)?.id || '',
      i.id,
      routine && returnTo === routineView ? routineView + '/' + routine.item.id : view,
    )
  }
  function openRoutines(project = '') {
    setRoutineProject(project)
    setRoutineVisit((n) => n + 1)
    go(routineView)
  }
  function back() {
    if (focus && returnTo.startsWith(routineView + '/')) {
      const parent = d.items.find((i) => i.id === returnTo.split('/')[1])
      if (parent) return go(ptr(parent)!.id, parent.id, routineView)
    }
    go(focus ? returnTo : '')
  }
  const proj = project?.name || (showRoutines && routineProject) || d.projects[0]?.name
  async function create(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    const field = (name: string) => String(form.get(name) || '').trim()
    const projectName = field('project')
    const terms = (ref: string) => ({
      id: id(),
      ref,
      kind: 'routine',
      action: 'describe',
      at: now(),
      cadence: field('cadence'),
      source: field('source') || undefined,
      note: field('terms') || undefined,
    })
    if (dialog === 'terms' && focus) {
      if (!field('cadence')) return setError('请填入周期或触发条件。')
      await save({ events: [terms(focus.id)] }, '约定记录已更新，原端设置保持不变')
      return
    }
    if (dialog === 'project') {
      const key = id()
      if (await save({ projects: [{ id: key, name: projectName }] }, '已建立项目')) go(key)
    } else if (dialog === 'work') {
      const key = field('id') || 'w-' + id().slice(0, 8)
      const w = {
        id: key,
        project: projectName,
        title: field('title'),
        owner: field('owner'),
        goal,
        ...(goal === 'test' ? { env: field('env') } : {}),
        ...(goal === 'task' && explore ? { exploreUntil: field('exploreUntil') } : {}),
        ...(goal === 'watch' ? { rev: field('rev'), windows: Number(field('windows')) } : {}),
      }
      const events = []
      if (field('cadence')) events.push(terms(key))
      else if (field('source') || (showRoutines && goal === 'task' && !explore))
        return setError('请填入周期或触发条件。')
      if (goal === 'schedule') {
        const startAt = field('startAt'),
          due = field('due')
        if (!startAt && !due && !field('cadence')) return setError('请填写周期、约定启动时间或最晚回执时间。')
        if (startAt || due)
          events.push({
            id: id(),
            ref: key,
            at: now(),
            kind: 'scheduled',
            ...(startAt ? { startAt: new Date(startAt).toISOString() } : {}),
            ...(due ? { due: new Date(due).toISOString() } : {}),
          })
      }
      if (await save({ work: [w], events }, '已登记事项'))
        go(d.projects.find((p) => p.name === projectName)?.id || '', key, showRoutines ? routineView : '')
    }
  }
  async function sendNote(n: Message) {
    if (busy) return false
    setBusy(true)
    try {
      const result = await request('/api/note', {
        revision: d.revision,
        note: n,
        sync: d.sync,
        send: n.ref ? Object.hasOwn(d.feedback, n.ref) : canChat(d, n.project),
      })
      await refresh()
      tip(
        result.state === 'queued'
          ? '原会话已入队'
          : result.state === 'resume_failed'
            ? noResume
            : result.state === 'local'
              ? '已存入项目笔记'
              : '已保留记录，请核对原会话',
      )
      return true
    } catch (e) {
      noteError(e)
      await refresh()
      return false
    } finally {
      setBusy(false)
    }
  }
  async function delegate(ref: string) {
    if (busy) return
    setBusy(true)
    try {
      const { state } = await request('/api/delegate', { ref, revision: d.revision })
      tip(
        state === 'queued'
          ? '已入队，等待项目会话接手'
          : state === 'resume_failed'
            ? noResume
            : state === 'local'
              ? '未连接项目会话，已保留事项'
              : state === 'duplicate'
                ? '已有投递记录，无需重发'
                : '投递结果待核对，请先查原会话',
      )
    } catch (e) {
      noteError(e)
    } finally {
      await refresh()
      setBusy(false)
    }
  }
  const actions = {
    data: d,
    busy: busy || offline,
    emit: (event: Omit<EngineEvent, 'at' | 'id'>, success: string, notify = false) =>
      save({ events: [{ ...event, id: id(), at: now() }] }, success, d.revision, notify),
  }
  const talk = (item?: Item, inline = false) => {
    const name = item?.project || project!.name
    return (
      <Conversation
        key={draftKey(name, item)}
        project={name}
        item={item}
        inline={inline}
        connect={connect}
        data={d}
        busy={busy || offline}
        send={sendNote}
      />
    )
  }
  const et = focus ? trail(focus).reverse() : []
  const decision = et.find((e) => e.kind === 'answer' && !e.reason)
  const allow = et.find((x) => x.kind === 'approve' && !x.reason)
  const mayStop =
    focus &&
    !focus.stopKind &&
    focus.kind !== 'batch' &&
    (isOpen(focus) || (focus.status === 'done' && ['analysis', 'test', 'schedule'].includes(focus.kind)))
  const mayLog =
    focus && ['task', 'follow'].includes(focus.kind) && isOpen(focus) && !focus.stopKind && !focus.deployed
  const sourceLabel = focus && typeof d.reviews?.[focus.id] === 'string' ? d.reviews[focus.id] : ''
  const details = focus && (
    <>
      <div className="inspectorTitle between">
        <span>{goals[focus.kind]}</span>
        <button
          className="icon"
          title="复制事项编号"
          onClick={() =>
            copyText(focus.id)
              .then(() => tip('已复制事项编号'))
              .catch(() => tip('编号 ' + focus.id))
          }
        >
          <Copy size={15} />
        </button>
      </div>
      <div className="info" key={focus.id}>
        <h2>{focus.title}</h2>
        <div className="owner">
          <Chip item={focus} data={d} />
          <UserRound size={14} />
          {ownerLabel(focus)}
        </div>
        {isAsk(focus) && (
          <div className="item-action">
            <Request
              {...actions}
              item={focus}
              feedback={() => {
                setScope('item')
                requestAnimationFrame(() =>
                  document.querySelector<HTMLTextAreaElement>('.composer textarea')?.focus(),
                )
              }}
            />
          </div>
        )}
        {sourceLabel && <p className="subtle">{sourceLabel}</p>}
        {focus.evidenceUrl && (
          <a className="proofLink" href={focus.evidenceUrl} target="_blank" rel="noreferrer">
            打开原始依据 <ExternalLink size={13} />
          </a>
        )}
        {routine && (
          <RoutineDetails
            row={routine}
            data={d}
            open={pickItem}
            disabled={busy || offline}
            edit={() => open('terms')}
            skip={() => open('skip')}
            toggle={() => {
              const pause = focus.routine?.pause
              void save(
                {
                  events: [
                    {
                      id: id(),
                      at: now(),
                      kind: 'routine',
                      ref: focus.id,
                      ...(pause ? { action: 'resume', for: pause.id } : { action: 'pause' }),
                    },
                  ],
                },
                pause ? '已解除 PMC 暂停，不补跑过期安排' : '已暂停 PMC 派发，外部定时不变',
                d.revision,
              )
            }}
          />
        )}
        <section>
          <h4>当前结论</h4>
          <p>{focus.detail}</p>
          {focus.coverage && <p className="coverageReason">待接手 · {focus.coverage}</p>}
          {focus.lastEvidenceAt && <small>最近依据　{stamp(focus.lastEvidenceAt)}</small>}
          {focus.overduePlan && (
            <p className="coverageReason">
              最早缺回执的计划　{stamp(focus.overduePlan.due)} · {focus.overduePlan.id}
            </p>
          )}
          {focus.nextPlan?.startAt && (
            <p>
              下一轮约定启动　{stamp(focus.nextPlan.startAt)}
              {!focus.nextPlan.due && ' · 未约定最晚回执'}
            </p>
          )}
          {focus.nextPlan?.due && <p>下一轮最晚回执　{stamp(focus.nextPlan.due)}</p>}
          {focus.taskCheck && (
            <p>
              单次复查　{stamp(focus.taskCheck.at)}
              {!focus.taskCheck.delivery &&
                (focus.taskCheck.armed ? ' · 由本机唤起原项目会话' : ' · 未启用自动复查')}
            </p>
          )}
          {focus.exploreUntil && <p>允许在本项内持续改进。停止条件为「{focus.exploreUntil}」</p>}
          {focus.pendingReviews && (
            <p>
              还有 {focus.pendingReviews} 份改动待你评审。暂缓新增可选改动，已交办工作、线上异常和补证照常。
            </p>
          )}
        </section>
        <section className="next">
          <h4>
            <ArrowRight size={15} />
            接下来
          </h4>
          <p>{focus.next}</p>
        </section>
        {focus.review && (
          <section>
            <h4>代码评审 · {focus.review.patch}</h4>
            {focus.review.closed && <p>平台已关闭本评审</p>}
            {focus.review.offer && <p>{focus.review.offer.why}</p>}
            <ReviewEvidence review={focus.review} />
            {focus.review.evidenceUrl && (
              <a className="proofLink" href={focus.review.evidenceUrl} target="_blank" rel="noreferrer">
                打开原评审 <ExternalLink size={13} />
              </a>
            )}
          </section>
        )}
        {decision && focus.missing?.length && (
          <section>
            <h4>接收情况</h4>
            {focus.missing.map((p) => {
              const delivery = et.find(
                (e) => e.kind === 'delivery' && e.party === p && e.for === decision.id && !e.reason,
              )
              return (
                <div className="between" key={p}>
                  <p>{p}</p>
                  <small>
                    {delivery?.kind === 'delivery'
                      ? delivery.state === 'queued'
                        ? '已入队，未接手'
                        : delivery.state === 'resume_failed'
                          ? '已入队，恢复失败'
                          : '投递待核对'
                      : '未通知'}
                  </small>
                </div>
              )
            })}
            <button
              className="link"
              onClick={() => {
                const text =
                  focus.title +
                  '\n' +
                  decision.note +
                  '\nPMC 事项 ' +
                  focus.id +
                  '，决定 ' +
                  decision.id +
                  '。请在确认接手后以 receipt 回写，party 填项目名称，for 填决定编号。'
                copyText(text)
                  .then(() => tip('已复制决定和回报说明'))
                  .catch(() => tip('请从依据与回执中查看原决定'))
              }}
            >
              <Copy size={14} />
              复制交接内容
            </button>
          </section>
        )}
        {focus.reviewOnly && (
          <p className="caution">
            {focus.reviewOnly === 'confirmed'
              ? '原端已停止验证'
              : focus.stopNotice === 'queued'
                ? '停止验证的要求已入队，待原端确认'
                : focus.stopNotice === 'resume_failed'
                  ? '停止验证的要求已入队，但会话未能恢复'
                  : '验证已叫停，待原端确认'}
            。评审评论照常跟进。
          </p>
        )}
        {(focus.kind === 'production' ||
          (focus.kind === 'follow' && (focus.deployed || d.linked.includes(focus.id)))) &&
          ((!focus.stopKind && isOpen(focus)) || d.linked.includes(focus.id)) && (
            <button className="link connect" onClick={() => connect(focus.project, focus.id)}>
              <Link2 size={14} />
              {d.linked.includes(focus.id) ? '管理核查连接' : '连接上线后核查会话'}
            </button>
          )}
        {['test', 'analysis'].includes(focus.kind) && (!focus.stopKind || d.linked.includes(focus.id)) && (
          <button className="link connect" onClick={() => connect(focus.project, focus.id)}>
            <Link2 size={14} />
            {d.linked.includes(focus.id) ? '管理评审连接' : '连接原评审会话'}
          </button>
        )}
        {d.linked.includes(focus.id) && (
          <small>
            {typeof d.signals[focus.id] === 'string'
              ? '最近匹配的来源回报　' + stamp(d.signals[focus.id])
              : '已选定会话，尚未看到接入后的匹配信号。'}
          </small>
        )}
        {(needsCheck(focus) || focus.status === 'active') &&
          (focus.review?.action === 'assess' && focus.review.step ? (
            d.chats.includes(focus.project) && (
              <TurnStatus key={focus.project} project={focus.project} dsh={d.dsh} />
            )
          ) : d.linked.includes(focus.id) ? (
            <TurnStatus key={focus.id} item={focus.id} dsh={d.dsh} />
          ) : d.chats.includes(focus.project) &&
            et.some((e) => e.kind === 'delivery' && !e.reason) &&
            ['schedule', 'watch', 'task'].includes(focus.kind) ? (
            <TurnStatus key={focus.project} project={focus.project} dsh={d.dsh} />
          ) : null)}
        {(focus.kind === 'task' || focus.review?.action === 'assess') &&
          focus.status === 'go' &&
          !d.chats.includes(focus.project) && (
            <button className="link connect" onClick={() => connect(focus.project)}>
              <Link2 size={14} />
              连接项目主会话
            </button>
          )}
        <div className="actions">
          {focus.kind === 'task' && focus.status === 'go' && canChat(d, focus.project) && (
            <button className="primary" disabled={busy || offline} onClick={() => delegate(focus.id)}>
              交给项目会话
            </button>
          )}
          {mayLog && (
            <button className="secondary" onClick={() => open('update')}>
              记录进展
            </button>
          )}
          {mayStop && (
            <button className="quiet" onClick={() => open('stop')}>
              停止跟进
            </button>
          )}
          {focus.kind === 'batch' && focus.status === 'wait' && allow && (
            <button
              className="secondary"
              onClick={() =>
                save(
                  { events: [{ id: id(), kind: 'revoke', ref: focus.id, for: allow.id, at: now() }] },
                  '已撤回本次授权，仍需查外部执行状态',
                  d.revision,
                )
              }
            >
              撤回本次放行
            </button>
          )}
        </div>
        {(focus.parent || focus.related.length > 0) && (
          <section>
            <h4>关联事项</h4>
            {[focus.parent, ...focus.related].map((k) => {
              const r = d.items.find((w) => w.id === k)
              return (
                r && (
                  <button className="related between" key={k} onClick={() => pickItem(r)}>
                    {r.title}
                    <ChevronRight size={14} />
                  </button>
                )
              )
            })}
          </section>
        )}
        <section>
          <div className="between">
            <h4>依据与回执</h4>
            <small>{et.length} 条</small>
          </div>
          {et.length === 0 && <p className="subtle">暂无原执行端记录。</p>}
          {et.map((e) => (
            <article className={'fact ' + (e.reason ? 'ignored' : '')} key={e.id}>
              <div className="between">
                <b>{e.kind === 'review' && e.signal === 'evidence' ? '评审补证' : factName(e, d)}</b>
                <small>{stamp(e.at)}</small>
              </div>
              {shortFact(e, focus) && <p>{shortFact(e, focus)}</p>}
              {e.evidenceUrl && (
                <a className="proofLink" href={e.evidenceUrl} target="_blank" rel="noreferrer">
                  查看原记录 <ExternalLink size={12} />
                </a>
              )}
              {Date.parse(e.seenAt) > Date.parse(e.at) + 60000 && <small>收到于 {stamp(e.seenAt)}</small>}
              {e.reason && <p className="caution">{e.reason}</p>}
            </article>
          ))}
        </section>
        <details>
          <summary>原记录编号</summary>
          <div className="code">{focus.id}</div>
          {et.map((e) => (
            <p key={e.id} className="code">
              {factName(e, d)}　{e.id}
            </p>
          ))}
        </details>
      </div>
    </>
  )
  function eventChange(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (!focus) return
    const f = new FormData(e.currentTarget)
    const kind = dialog === 'stop' || dialog === 'skip' ? 'stop' : String(f.get('kind'))
    if (dialog === 'skip' && (stopScope !== 'once' || !stopPlan)) return
    const scope =
      kind !== 'stop'
        ? {}
        : stopScope === 'once'
          ? { for: stopPlan!.id }
          : stopScope === 'verification'
            ? { scope: 'verification' }
            : {}
    void save(
      {
        events: [{ id: id(), ref: focus.id, at: now(), kind, note: String(f.get('note')).trim(), ...scope }],
      },
      dialog === 'skip'
        ? '仅跳过指定一轮，等待原调度确认'
        : kind === 'stop'
          ? '已保存叫停范围，仍需确认原端状态'
          : '已写入本项',
      base,
      kind === 'stop' && f.has('notifyStop'),
    )
  }
  const matches = d.items.filter((i) =>
    filter
      .trim()
      .toLowerCase()
      .split(/\s+/)
      .every((t) =>
        [
          i.id,
          i.title,
          i.owner,
          i.project,
          i.detail,
          i.next,
          d.labels[i.status],
          platform(d, i),
          i.review?.patch,
          i.review?.evidenceUrl,
        ]
          .join(' ')
          .toLowerCase()
          .includes(t),
      ),
  )
  const itemChat = scope === 'item' ? focus : undefined
  return (
    <div className="frame shell">
      <aside className="nav">
        <button className="brand" onClick={() => go('')} title="回到待我处理">
          <svg width="32" height="32" viewBox="0 0 32 32" fill="none" aria-hidden>
            <path
              d="M15 2.7q1-.6 2 0l12.7 7.1q1.2.8 0 1.6L17 18.5q-1 .6-2 0L2.3 11.4Q1 10.6 2.3 9.8Z"
              fill="#345be7"
            />
            <path d="M2.4 15.2 15 22.3q1 .6 2 0l12.6-7.1v4.4L17 26.7q-1 .6-2 0L2.4 19.6Z" fill="#8aa5ff" />
            <path
              d="M11 10.9 14.5 13l6.8-4.5"
              stroke="#fff"
              strokeWidth="2"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          </svg>
          <span>PMC</span>
        </button>
        <nav>
          <button className={'nav-link main-link ' + (!view ? 'nav-on' : '')} onClick={() => go('')}>
            <Inbox size={19} />
            <strong>待我处理</strong>
            <b className="badge">{inbox.length}</b>
          </button>
          <button
            className={'nav-link routine-link ' + (showRoutines ? 'nav-on' : '')}
            onClick={() => openRoutines()}
          >
            <Repeat2 size={18} />
            <strong>长期委托</strong>
            <span className="nav-count">{currentRoutines.length}</span>
          </button>
          <button className="nav-link search-link" onClick={() => open('search')}>
            <Search size={18} />
            查找工作<kbd>{/Mac/i.test(navigator.platform) ? '⌘ K' : 'Ctrl K'}</kbd>
          </button>
          <div className="project-heading">
            项目 <span>{d.projects.length}</span>
            <button title="新建项目" aria-label="新建项目" onClick={() => open('project')}>
              <Plus size={17} />
            </button>
          </div>
          {d.projects.map((p) => {
            const count = inbox.filter((i) => i.project === p.name).length
            return (
              <button
                className={'nav-link project-link ' + (p.id === view ? 'nav-on' : '')}
                key={p.id}
                onClick={() => go(p.id)}
                title={p.name}
              >
                <ProjectIcon data={d} name={p.name} />
                <span>{p.name}</span>
                {!!count && (
                  <span className="nav-count" title={count + ' 项待我处理'}>
                    {count}
                  </span>
                )}
              </button>
            )
          })}
        </nav>
        <div className="nav-bottom">
          {d.issue && <p className="caution">{d.issue}</p>}
          <div className="aside-info">
            <button onClick={() => open('guide')}>
              <Link2 size={15} />
              接入与备份
            </button>
          </div>
          <button className="sync" title="刷新原记录" onClick={refresh}>
            <em className={offline ? 'bad' : ''} />
            {offline ? '连接中断，点击重试' : when(d.asOf) + ' 已同步'}
            <RefreshCw size={14} />
          </button>
        </div>
      </aside>
      <Queue
        {...actions}
        active={!view}
        openItem={pickItem}
        openProject={(name) => go(d.projects.find((p) => p.name === name)!.id)}
        talk={(i) => talk(i, true)}
        history={() => open('history')}
        help={() => open('keys')}
        create={() => open('project')}
      />
      <RoutineList
        key={routineVisit}
        data={d}
        rows={inventory}
        active={showRoutines}
        open={pickItem}
        project={routineProject}
        choose={setRoutineProject}
        create={() => open(d.projects.length ? 'work' : 'project')}
      />
      {project && (
        <div className="project-desk">
          <div className="proj-body">
            <div className="project-top">
              <button className="back" onClick={back}>
                <ArrowLeft size={16} />
                {focus && returnTo === routineView ? '返回长期委托' : '返回'}
              </button>
              <i className="tool-div" />
              {focus ? (
                <>
                  <button className="crumb" onClick={() => go(project.id)}>
                    <ProjectIcon data={d} name={project.name} size={12} />
                    {project.name}
                  </button>
                  <ChevronRight size={14} />
                  事项详情
                </>
              ) : (
                '项目进展'
              )}
              <button className="tool add-work" onClick={() => open('work')}>
                <Plus size={15} />
                登记工作
              </button>
            </div>
            <main className="proj-main scroll" key={focus?.id || view} ref={table}>
              {focus ? (
                details
              ) : (
                <>
                  <div className="proj-hero">
                    <div className="project-name">
                      <ProjectIcon data={d} name={project.name} size={23} />
                      <h1>{project.name}</h1>
                    </div>
                    {latest && (
                      <button className="highlight" onClick={() => pickItem(latest)}>
                        <span>最近进展 · {stamp(latest.lastEvidenceAt!)}</span>
                        <b>{latest.title}</b>
                        {latest.detail}
                        <ChevronRight size={15} />
                      </button>
                    )}
                  </div>
                  <div className="subtabs">
                    {groups.map(([key, label]) => (
                      <button
                        className={mode === key ? 'now' : ''}
                        key={key}
                        onClick={() => {
                          setMode(key)
                          setQuery('')
                        }}
                      >
                        {label} <small>{subset(key).length}</small>
                      </button>
                    ))}
                    <label>
                      <Search size={15} />
                      <input
                        aria-label="筛选项目工作"
                        placeholder="筛选"
                        value={query}
                        onChange={(e) => setQuery(e.target.value)}
                      />
                    </label>
                  </div>
                  {mode === 'night' && rows.some(longTerm) && (
                    <button className="link project-routines" onClick={() => openRoutines(project.name)}>
                      <Repeat2 size={14} />
                      查看本项目的长期委托 <ChevronRight size={14} />
                    </button>
                  )}
                  {entries.map((i) => (
                    <button className="project-row" key={i.id} onClick={() => pickItem(i)}>
                      <span>
                        <b>{i.title}</b>
                        <small>
                          {i.coverage && <span className="coverageReason">{i.coverage} · </span>}
                          {i.review?.offer?.suggestion || i.detail}
                        </small>
                      </span>
                      <Chip item={i} data={d} />
                      <ChevronRight size={15} />
                    </button>
                  ))}
                  {!entries.length &&
                    (rows.length ? (
                      <Empty title="这一组没有匹配的事项">
                        <button
                          className="link"
                          onClick={() => {
                            setQuery('')
                            setMode('all')
                          }}
                        >
                          看全部事项
                        </button>
                      </Empty>
                    ) : (
                      <Empty title="还没有接入工作">
                        <button className="link" onClick={() => open('work')}>
                          登记一件事
                        </button>
                      </Empty>
                    ))}
                </>
              )}
            </main>
          </div>
          <div className="conversation-pane">
            <div className="talk-switch">
              <h3>对话</h3>
              {focus && (
                <div>
                  <button className={!itemChat ? 'now' : ''} onClick={() => setScope('project')}>
                    项目
                  </button>
                  <button className={itemChat ? 'now' : ''} onClick={() => setScope('item')}>
                    事项
                  </button>
                </div>
              )}
              {!itemChat && (
                <button className="link" onClick={() => connect(project.name)}>
                  <Link2 size={14} />
                  {d.chats.includes(project.name) ? '管理连接' : '连接项目主会话'}
                </button>
              )}
            </div>
            {talk(itemChat)}
          </div>
        </div>
      )}
      {dialog && (
        <Overlay
          title={
            {
              connection: connection?.production
                ? '连接上线后核查会话'
                : connection?.workId
                  ? '连接评审会话'
                  : '连接项目主会话',
              project: '新建项目',
              work: showRoutines ? '登记长期委托' : '登记工作',
              terms: '调整长期委托记录',
              guide: '接入与备份',
              search: '查找所有项目',
              history: '处理记录',
              keys: '快捷键',
              stop: '停止跟进这一项',
              skip: '只跳过指定轮次',
              update: '记录实际进展',
              import: '从 JSON 接续',
            }[dialog]
          }
          close={close}
        >
          {error && (
            <div className="failure">
              {error}
              {base !== d.revision && (
                <button
                  type="button"
                  className="link"
                  onClick={() => {
                    setBase(d.revision)
                    setError('')
                  }}
                >
                  已看新状态，保留输入后重试
                </button>
              )}
            </div>
          )}
          {dialog === 'connection' && connection && (
            <Connection
              {...connection}
              request={request}
              finish={(msg) => {
                close()
                tip(msg)
                void refresh()
              }}
            />
          )}
          {dialog === 'keys' && (
            <div className="shortcut-list">
              {[
                ['J / K', '选择下一项 / 上一项'],
                ['F', '追问或反馈'],
                ['Enter', '查看完整事项'],
                ['R', '去原平台评审'],
                ['Ctrl K / ⌘ K', '搜索全部工作'],
                ['Esc', '关闭或返回'],
              ].map(([key, label]) => (
                <div key={key}>
                  {label}
                  <kbd>{key}</kbd>
                </div>
              ))}
            </div>
          )}
          {dialog === 'history' && <HistoryList data={d} open={pickItem} />}
          {dialog === 'search' && (
            <>
              <input
                className="query"
                autoFocus
                aria-label="查找"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                placeholder="项目、事项、负责人或 CR / MR 编号…"
                onKeyDown={(e) => {
                  if (e.key === 'Enter' && !e.nativeEvent.isComposing && matches[0]) pickItem(matches[0])
                }}
              />
              {d.projects
                .filter((p) => filter.trim() && p.name.toLowerCase().includes(filter.trim().toLowerCase()))
                .map((p) => (
                  <button key={p.id} className="hit" onClick={() => go(p.id)}>
                    <ProjectIcon data={d} name={p.name} />
                    {p.name} · 项目进展与对话
                  </button>
                ))}
              <p className="muted">{matches.length} 项匹配</p>
              {matches.map((i) => (
                <button key={i.id} className="hit" onClick={() => pickItem(i)}>
                  <span>
                    <strong>{i.title}</strong>
                    <small>
                      {i.project} · {i.owner} · {i.id} {platform(d, i)}
                    </small>
                  </span>
                  <Chip item={i} data={d} />
                </button>
              ))}
            </>
          )}
          {dialog === 'project' && (
            <form onSubmit={create}>
              <label>
                项目名
                <input autoFocus name="project" required maxLength={80} placeholder="例如 Atlas" />
              </label>
              <p className="muted">先建一个入口。现有记录可通过 CLI 接入，无需逐条录入。</p>
              <button className="primary" disabled={busy}>
                建立项目
              </button>
            </form>
          )}
          {dialog === 'terms' && focus && (
            <form onSubmit={create}>
              <h3>{focus.title}</h3>
              <TermsFields terms={focus.routine?.terms} />
              <label>
                约定范围
                <textarea
                  name="terms"
                  maxLength={400}
                  defaultValue={focus.routine?.terms?.scope}
                  placeholder="负责什么、交付什么、什么时候停"
                />
              </label>
              <p className="muted">
                这里只更新工作台记录。要调整实际调度，可在事项对话里交给已连接的执行者，再按原端回报更新。
              </p>
              <button className="primary" disabled={busy || offline}>
                保存约定
              </button>
            </form>
          )}
          {dialog === 'work' && (
            <form onSubmit={create}>
              <label>
                要跟进的事
                <input
                  autoFocus
                  name="title"
                  required
                  maxLength={200}
                  placeholder="如研发周报增量查询的评审"
                />
              </label>
              <div className="fieldrow">
                <label>
                  项目
                  <select name="project" defaultValue={proj}>
                    {d.projects.map((p) => (
                      <option key={p.id}>{p.name}</option>
                    ))}
                  </select>
                </label>
                <label>
                  原负责人
                  <input name="owner" defaultValue="原会话" required maxLength={80} />
                </label>
              </div>
              <label>
                跟进范围
                <select
                  name="goal"
                  value={goal}
                  onChange={(e) => {
                    setGoal(e.target.value as Goal)
                    setExplore(false)
                  }}
                >
                  {(
                    (showRoutines
                      ? ['schedule', 'task']
                      : ['task', 'analysis', 'test', 'follow', 'schedule', 'watch']) as Goal[]
                  ).map((g) => (
                    <option value={g} key={g}>
                      {showRoutines && g === 'task' ? '按条件触发或持续改进' : goals[g]}
                    </option>
                  ))}
                </select>
              </label>
              {goal === 'task' && (
                <label className="toggle">
                  <input
                    name="explore"
                    type="checkbox"
                    checked={explore}
                    onChange={(e) => setExplore(e.target.checked)}
                  />
                  在这件事里主动寻找下一个改进点
                </label>
              )}
              {goal === 'task' && explore && (
                <label>
                  什么时候停
                  <input
                    name="exploreUntil"
                    required
                    maxLength={400}
                    placeholder="例如连续两次优化都没有明显收益就停"
                  />
                </label>
              )}
              {goal === 'test' && (
                <label>
                  目标环境
                  <input name="env" required placeholder="例如 staging2" />
                </label>
              )}
              {goal === 'watch' && (
                <div className="fieldrow">
                  <label>
                    生产构建
                    <input name="rev" required />
                  </label>
                  <label>
                    有效时段数
                    <input name="windows" type="number" defaultValue="2" min="1" required />
                  </label>
                </div>
              )}
              {(goal === 'schedule' || (goal === 'task' && showRoutines)) && (
                <TermsFields required={goal === 'task' && !explore} />
              )}
              {goal === 'schedule' && (
                <>
                  <label>
                    原定时本轮约定启动时间
                    <input name="startAt" type="datetime-local" />
                  </label>
                  <label>
                    原定时本轮最晚回执时间
                    <input name="due" type="datetime-local" />
                  </label>
                </>
              )}
              <label>
                事项编号 <small>可留空自动生成</small>
                <input name="id" placeholder="英文、数字、短横线、下划线" pattern="[A-Za-z0-9_\-]{1,80}" />
              </label>
              <p className="muted">
                {goal === 'schedule'
                  ? '只知道周期时可以留空时间。已约定的时间按本机时区填写。只登记，不另建定时任务。'
                  : '这里只登记工作。原会话接手、实测与停止分别以回执为准。'}
              </p>
              <button className="primary" disabled={busy}>
                登记事项
              </button>
            </form>
          )}
          {(dialog === 'stop' || dialog === 'skip') && focus && (
            <form onSubmit={eventChange}>
              <h3>{focus.title}</h3>
              {dialog === 'skip' && stopPlan ? (
                <p>
                  只跳过{' '}
                  {stopPlan.startAt ? stamp(stopPlan.startAt) + ' 启动' : stamp(stopPlan.due!) + ' 前应回执'}{' '}
                  的这一轮，其他轮次照常。
                </p>
              ) : (
                (stopPlan || (focus.kind === 'test' && !focus.reviewOnly)) && (
                  <label>
                    范围
                    <select name="scope" value={stopScope} onChange={(e) => setStopScope(e.target.value)}>
                      {stopPlan && (
                        <option value="once">
                          只跳过{' '}
                          {stopPlan.startAt
                            ? stamp(stopPlan.startAt) + ' 启动'
                            : stamp(stopPlan.due!) + ' 前应回执'}{' '}
                          这一次，后续照常
                        </option>
                      )}
                      {focus.kind === 'test' && !focus.reviewOnly && (
                        <option value="verification">后续验证停下，评审评论照跟</option>
                      )}
                      <option value="all">停止整个事项的后续跟进</option>
                    </select>
                  </label>
                )
              )}
              <p className="muted">
                PMC 会停止所选范围内的后续派发。已经执行的工作和外部定时仍需到原端确认。其他事项不受影响。
              </p>
              {d.linked.includes(focus.id) && (
                <label className="toggle">
                  <input
                    type="checkbox"
                    name="notifyStop"
                    defaultChecked={focus.status === 'active' || focus.status === 'gap'}
                  />
                  同时通知已连接的原会话，请它核实并回报。不强制中断。
                </label>
              )}
              <label>
                交代
                <input
                  key={stopScope}
                  autoFocus
                  required
                  name="note"
                  defaultValue={
                    stopScope === 'once'
                      ? '这一次跳过，后续照常'
                      : stopScope === 'verification'
                        ? '评审评论照跟，后续不用验了'
                        : '从现在起停止本项跟进'
                  }
                  maxLength={400}
                />
              </label>
              <div className="actions">
                <button className="primary" disabled={busy}>
                  {stopScope === 'once'
                    ? '只跳过这一次'
                    : stopScope === 'verification'
                      ? '只停止验证'
                      : '只停止本项'}
                </button>
                <button type="button" className="quiet" onClick={close}>
                  取消
                </button>
              </div>
            </form>
          )}
          {dialog === 'update' && focus && (
            <form onSubmit={eventChange}>
              <h3>{focus.title}</h3>
              <label>
                已确认的事实
                <select name="kind">
                  <option value="started">原执行者已经接手</option>
                  <option value="result">已有实际结果</option>
                  <option value="listening">原端已登记等待</option>
                  <option value="offline">原端暂时失联</option>
                </select>
              </label>
              <label>
                依据
                <textarea name="note" placeholder="记录查到的结果、范围或证据" maxLength={400} required />
              </label>
              <button className="primary" disabled={busy}>
                保存进展
              </button>
            </form>
          )}
          {dialog === 'guide' && (
            <div className="guide">
              <h3>在原会话继续</h3>
              <p>
                在服务所在主机的 PMC 目录里，Codex 与工作台可以共用同一份记录。已绑定 {d.chats.length}{' '}
                个项目会话和 {d.linked.length} 个事项的原执行者。
              </p>
              <pre>node pmc.mjs status{focus ? '\nnode pmc.mjs show ' + focus.id : ''}</pre>
              <p>
                如服务指定了其他数据库，CLI 也要用相同的 <code>--db</code>
                。可将运行包中的接入说明交给这台主机上的 Codex。
              </p>
              <h3>定时和评审还在原处</h3>
              <p>重投只更新原工作。没有接入的来源暂时不可见，缺少结果的安排会在项目的“跟进缺口”列出。</p>
              <h3>带走记录</h3>
              <p>
                导出文件包含项目、笔记、工作及原始回执。原工具中的会话和计划留在原处。导入只追加记录，不唤醒会话。
              </p>
              <div className="actions">
                <a className="secondary" href="/api/export" download="pmc-export.json">
                  <Download size={16} />
                  导出 JSON
                </a>
                <button className="secondary" onClick={() => open('import')}>
                  <FileInput size={16} />从 JSON 接续
                </button>
                {d.requiresToken && (
                  <button
                    className="quiet"
                    onClick={() =>
                      request('/api/logout', {})
                        .then(lockDesk)
                        .catch(() => setError('退出失败，请检查连接后重试。'))
                    }
                  >
                    退出登录
                  </button>
                )}
              </div>
            </div>
          )}
          {dialog === 'import' && (
            <form
              onSubmit={async (e) => {
                e.preventDefault()
                const file = new FormData(e.currentTarget).get('file')
                if (!(file instanceof File) || file.size === 0) return
                try {
                  const payload = JSON.parse(await file.text())
                  if (await save(payload, '已接续现有记录')) go('')
                } catch {
                  setError('请使用有效的 PMC JSON 文件。')
                }
              }}
            >
              <p className="muted">
                选择 PMC
                导出文件或符合接入约定的增量记录。同一编号内容冲突时整批不写入。只恢复记录，不自动派工。
              </p>
              <input
                type="file"
                accept=".json,application/json"
                name="file"
                aria-label="选择 JSON 文件"
                required
              />
              <div className="actions">
                <button className="primary" disabled={busy}>
                  导入记录
                </button>
              </div>
            </form>
          )}
        </Overlay>
      )}
      {toast && (
        <div className="toast" role="status">
          {toast}
        </div>
      )}
    </div>
  )
}
createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <Root />
  </StrictMode>,
)
