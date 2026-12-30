import { StrictMode, useCallback, useEffect, useRef, useState, type ReactNode, type FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import {
  Layers,
  Inbox,
  PanelsTopLeft,
  Plus,
  Search,
  X,
  ArrowUp,
  ChevronRight,
  MessageSquareText,
  Copy,
  FolderPlus,
  RefreshCw,
  History,
  Link2,
  UserRound,
  Download,
  ExternalLink,
  CircleCheck,
  FileInput,
  PanelRight,
  ArrowRight,
  ArrowLeft,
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
import './styles.css'

type Dialog = 'connection' | 'project' | 'work' | 'search' | 'stop' | 'guide' | 'import' | 'inbox' | 'update'
type Message = Note & { author?: string; replyTo?: string; state?: string; local?: boolean }
type Data = ReplayResult & {
  requiresToken: boolean
  projects: Project[]
  notes: Message[]
  revision: number
  sync: string
  labels: Record<Status, string>
  names: Record<EngineEvent['kind'], string>
  linked: string[]
  chats: string[]
  dsh: { projects: string[]; items: string[] }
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
const stamp = (s: string) =>
  new Intl.DateTimeFormat('zh-CN', {
    month: 'numeric',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  }).format(new Date(s))
const when = (s: string) =>
  new Intl.DateTimeFormat('zh-CN', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  }).format(new Date(s))
const isOpen = (i: Item) => Boolean(i.review?.offer) || !['done', 'stop', 'idle'].includes(i.status)
const isAsk = (i: Item) => i.status === 'ask' || Boolean(i.review?.offer)
const ownerLabel = (i: Item) =>
  i.review?.action === 'assess'
    ? i.review.step
      ? '项目主会话判断'
      : i.review.assessment?.questionId
        ? '项目主会话'
        : i.owner
    : i.owner
function attention(items: Item[], compact = false) {
  const reviews = items.filter((i) => i.review?.offer).length
  const choices = items.filter((i) => i.status === 'ask').length
  if (compact && reviews && choices) return reviews + ' 待评审 · ' + choices + ' 待决定'
  return [reviews && reviews + ' 项待你评审', choices && choices + ' 项等你决定'].filter(Boolean).join(' · ')
}
const noResume = '已入队，但原会话未能恢复。请检查主机上的 Codex 服务，不要重发。'
const needsCheck = (i: Item) => i.status === 'gap' || !!i.silentDays
function Mark({ name }: { name: string }) {
  let h = 0
  for (const c of name) h = (h * 11 + c.charCodeAt(0)) % 6
  const abbr = /^[A-Za-z]+ [A-Za-z]+/.test(name)
    ? name
        .split(' ')
        .slice(0, 2)
        .map((x) => x[0])
        .join('')
    : Array.from(name).slice(0, 2).join('')
  return <span className={'mark color' + h}>{abbr.toUpperCase()}</span>
}
function Chip({ item, data }: { item: Item; data: Data }) {
  if (item.review?.offer) return <span className="chip ask">待你评审</span>
  if (item.silentDays) return <span className="chip gap">待核对</span>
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
    ? { ci: 'CI ', stage: '测试环境部署', test: '目标环境实测' }[e.kind] + (e.result === 'ok' ? '通过' : '失败')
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
  if (e.kind === 'run') a = e.result === 'ok' ? '运行成功' : '运行失败'
  if (e.kind === 'sample')
    a +=
      ' · ' +
      e.requests +
      ' 次请求 · ' +
      (e.complete ? '采集完整' : '采集不全') +
      ' · ' +
      (e.result === 'ok' ? '未见异常' : '发现异常')
  if ((e.kind === 'run' || e.kind === 'sample') && e.ticket) a += ' · ' + e.ticket.system + ' / ' + e.ticket.id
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
            {x.id} · {x.outcome === 'changed' ? '已改' : x.outcome === 'needs_decision' ? '风险仍在' : '未采纳'}{' '}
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
  send,
  busy,
}: {
  data: Data
  project: string
  send: (m: Message) => Promise<boolean>
  busy: boolean
}) {
  const draft = 'pmc.draft.' + project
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
  const notes = data.notes.filter((n) => n.project === project)
  const live = data.chats.includes(project)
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
    const ok = await send({ ...pending, project, text: text.trim() })
    if (ok) input('')
  }
  const importRequest =
    '帮我把这个项目已有的工作接进来。先读主机上的接入说明，按事项归并当前会话、评审、原定时和已有回执。只把核实过的工作和证据写入 PMC，保留叫停和改口。不要另开会话或重建定时。缺来源就留缺口，最后只汇报覆盖情况和真正要我决定的事。'
  const revisit = data.items.filter((i) => i.project === project && (i.coverage || needsCheck(i)))
  return (
    <section className="chat">
      <div className="chatfeed" ref={feed}>
        {notes.length === 0 && (
          <div className="starter">
            <MessageSquareText size={27} />
            <h2>{live ? '接着原会话聊' : '留下这个项目的约定'}</h2>
            <p>
              {live
                ? '消息会送到已有的项目会话，原会话可通过 CLI 回报。'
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
                  {me ? '我' : n.author === 'agent' ? '项目 Agent' : '项目记录'}　{stamp(n.at)}
                </div>
                <p>{n.text}</p>
                {me && (
                  <small>
                    {replied
                      ? '项目会话已回复'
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
                {live && !replied && n.id === lastSent?.id && <TurnStatus project={project} dsh={data.dsh} />}
              </article>
            )
          })}
      </div>
      {live && !text && (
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
      <form className="composer" onSubmit={submit}>
        <textarea
          placeholder={live ? '和 ' + project + ' 的原会话继续聊…' : '写一条项目笔记…'}
          aria-label="项目输入"
          maxLength={8000}
          disabled={busy}
          value={text}
          onChange={(e) => input(e.target.value)}
          onKeyDown={(e) => {
            if (!e.nativeEvent.isComposing && e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
              e.preventDefault()
              e.currentTarget.form?.requestSubmit()
            }
          }}
        />
        <div className="between">
          <small>{live ? '原项目会话 · Ctrl + Enter 发送' : '笔记保存在工作台，不会派工'}</small>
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
function App() {
  const [data, setData] = useState<Data>()
  const [view, setView] = useState(() => localStorage.getItem('pmc.project') || '')
  const [tab, setTab] = useState<'board' | 'chat'>(() =>
    localStorage.getItem('pmc.tab.' + view) === 'chat' ? 'chat' : 'board',
  )
  const [sideItem, setSideItem] = useState(false)
  const [days, setDays] = useState(1)
  function showTab(next: 'board' | 'chat') {
    setTab(next)
    setSideItem(false)
    localStorage.setItem('pmc.tab.' + view, next)
  }
  const [mode, setMode] = useState('open')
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
  const [inboxTarget, setInboxTarget] = useState('')
  const [inboxInspect, setInboxInspect] = useState('')
  const [base, setBase] = useState(0)
  const baseRef = useRef(0),
    response = useRef(0),
    sync = useRef('')
  const toastRef = useRef<number | undefined>(undefined)
  const table = useRef<HTMLDivElement>(null)
  const positions = useRef(
    new Map<string, { pos: number; pick: string; tab: 'board' | 'chat'; mode: string }>(),
  )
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
  function open(k: Dialog, target = '') {
    setError('')
    setBase(baseRef.current)
    setDialog(k)
    if (k === 'search') setFilter('')
    if (k === 'work') {
      setGoal('task')
      setExplore(false)
    }
    if ((k === 'stop' || k === 'update') && focus) setPicked(focus.id)
    if (k === 'stop') {
      setStopScope(focus?.nextPlan ? 'once' : 'all')
      setStopPlan(focus?.nextPlan)
    }
    if (k === 'inbox') {
      setInboxTarget(target)
      setInboxInspect('')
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
      if (e.key.toLowerCase() === 'k' && (e.ctrlKey || e.metaKey)) {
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
  const project = d.projects.find((p) => p.id === view)
  const rows = project ? d.items.filter((i) => i.project === project.name) : d.items
  const inbox = d.items.filter(isAsk)
  const selectedRequests = inboxTarget ? inbox.filter((i) => i.id === inboxTarget) : inbox
  const urgent = d.items.find((i) => i.urgent && isAsk(i))
  const risk = d.items.filter((i) => i.status === 'risk')
  const openRows = rows.filter(isOpen)
  const uncovered = rows.filter((i) => i.status === 'go' && i.coverage)
  const recent = new Map<string, number>()
  for (const ev of d.timeline) {
    const seen = Date.parse(ev.seenAt)
    if (!ev.reason && seen >= Date.parse(d.asOf) - days * 86400000) {
      recent.set(ev.ref, Math.max(recent.get(ev.ref) || 0, seen))
      if (ev.kind === 'released')
        for (const id of Object.keys(ev.builds))
          if (d.items.some((i) => i.id === id && i.parent === ev.ref))
            recent.set(id, Math.max(recent.get(id) || 0, seen))
    }
  }
  const subset = (k: string) =>
    rows.filter((i) =>
      k === 'open'
        ? isOpen(i)
        : k === 'all'
          ? true
          : k === 'recent'
            ? recent.has(i.id)
            : k === 'gap'
              ? needsCheck(i)
              : k === 'active'
                ? i.status === 'active' && !i.silentDays
                : k === 'night'
                  ? ['schedule', 'watch'].includes(i.kind) || !!i.deployed
                  : i.status === k,
    )
  const activeTab = project ? tab : 'board'
  const showingCoverage = activeTab === 'board' && mode === 'coverage' && uncovered.length > 0
  const selected = mode === 'coverage' ? 'open' : mode
  const chosen = selected === 'open' && openRows.length === 0 && rows.length ? 'all' : selected
  const entries = showingCoverage ? uncovered : subset(chosen)
  if (chosen === 'recent') entries.sort((a, b) => recent.get(b.id)! - recent.get(a.id)!)
  const focus = (showingCoverage ? entries : rows).find((i) => i.id === picked) || entries[0]
  function filterRows(next: string) {
    setMode(next)
    setPicked('')
    if (table.current) table.current.scrollTop = 0
  }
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
      if (dialog === 'inbox' && !inboxTarget && inbox.length > 1) {
        setBase(baseRef.current)
        setInboxInspect('')
      } else close()
      return true
    } catch (e) {
      noteError(e)
      await refresh()
      return false
    } finally {
      setBusy(false)
    }
  }
  function go(key: string, select?: string) {
    positions.current.set(view, { pos: table.current?.scrollTop || 0, pick: picked, mode, tab })
    const last = positions.current.get(key)
    localStorage.setItem('pmc.project', key)
    const preferred = localStorage.getItem('pmc.tab.' + key) === 'chat' ? 'chat' : 'board'
    setView(key)
    setPicked(select || last?.pick || '')
    setTab(select ? 'board' : last?.tab || preferred)
    setSideItem(false)
    setMode(select ? 'all' : last?.mode || 'open')
    close()
    requestAnimationFrame(() => {
      if (!table.current) return
      if (select) table.current.querySelector('.work.focused')?.scrollIntoView({ block: 'nearest' })
      else table.current.scrollTop = last?.pos || 0
    })
  }
  function pickItem(item: Item) {
    setPicked(item.id)
    if (project && project.name !== item.project) go(ptr(item)?.id || '', item.id)
  }
  const proj = project?.name || d.projects[0]?.name
  const selProject = project?.id || ''
  async function create(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    const field = (name: string) => String(form.get(name) || '').trim()
    const projectName = field('project')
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
      if (goal === 'schedule') {
        const startAt = field('startAt'),
          due = field('due')
        if (!startAt && !due) return setError('请至少填写约定启动时间或最晚回执时间。')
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
        go(d.projects.find((p) => p.name === projectName)?.id || '', key)
    }
  }
  async function sendNote(n: Message) {
    if (busy) return false
    setBusy(true)
    try {
      const result = await request('/api/note', {
        revision: d.revision,
        note: n,
        send: d.chats.includes(n.project),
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
  const askCard = (i: Item) => {
    const r = i.review
    if (r?.offer) {
      const info = r.offer
      return (
        <section className="askCard authorReview" key={i.id}>
          <div className="between">
            <small>
              {i.project} · {i.owner}
            </small>
            <Chip data={d} item={i} />
          </div>
          <h3>{i.title}</h3>
          <p className="reviewFocus">{info.suggestion}</p>
          <dl>
            <dt>原因</dt>
            <dd>{info.why}</dd>
            <dt>改动</dt>
            <dd>{info.change}</dd>
            <dt>验证</dt>
            <dd>{info.tests}</dd>
            <dt>风险</dt>
            <dd>{info.risk}</dd>
          </dl>
          <p className="subtle">当前进展　{i.detail}</p>
          {(r.handled.length > 0 || !!r.votes?.length) && (
            <details>
              <summary>本版依据{r.handled.length ? ' · ' + r.handled.length + ' 条处置' : ''}</summary>
              <ReviewEvidence review={r} />
            </details>
          )}
          <a className="proofLink" href={r.evidenceUrl} target="_blank" rel="noreferrer">
            到原平台评审 {r.patch} <ExternalLink size={14} />
          </a>
        </section>
      )
    }
    const events = trail(i)
    const q = events
      .filter((x) => !x.reason)
      .filter((x) => x.kind === 'question')
      .at(-1)
    const recipients = i.parties?.filter((p) => d.chats.includes(p)) || []
    const b = d.batches.find((x) => x.id === i.id)
    const included = (b?.items || []).map((ref) => {
      const revision = d.timeline.findLast((e) => e.ref === ref && e.kind === 'revision' && !e.reason)
      const rev = revision?.kind === 'revision' ? revision.rev : undefined
      const test = d.timeline.findLast(
        (e) => e.ref === ref && !e.reason && e.kind === 'test' && e.rev === rev && e.result === 'ok',
      )
      return {
        ref,
        rev,
        title: d.items.find((r) => r.id === ref)?.title,
        test: test?.kind === 'test' ? test : undefined,
      }
    })
    const builds = Object.fromEntries(included.map(({ ref, rev }) => [ref, rev]))
    const inspecting = inboxInspect === i.id
    const toggleProof = (
      <button
        className="link"
        aria-expanded={inspecting}
        onClick={() => setInboxInspect(inspecting ? '' : i.id)}
      >
        <History size={14} />
        {inspecting ? '收起依据' : '看依据'}
      </button>
    )
    return (
      <section className="askCard" key={i.id}>
        <div className="between">
          <small>
            {i.project} · {ownerLabel(i)}
          </small>
          <Chip data={d} item={i} />
        </div>
        <h3>{i.title}</h3>
        <p>{i.detail}</p>
        <p className="subtle">{i.next}</p>
        {q && i.review?.assessment?.questionId === q.id && (
          <details>
            <summary>查看本版风险依据</summary>
            <ReviewEvidence review={i.review} />
          </details>
        )}
        {q && (
          <form
            key={q.id}
            onSubmit={(e) => {
              e.preventDefault()
              const n = String(new FormData(e.currentTarget).get('text') || '').trim()
              if (n)
                void save(
                  { events: [{ id: id(), ref: i.id, kind: 'answer', for: q.id, at: now(), note: n }] },
                  '决定已保存。接手状态以原端记录为准',
                  base,
                  recipients.length > 0,
                )
            }}
          >
            {q.options?.length && (
              <div className="choices">
                {q.options.map((option) => (
                  <button
                    className="secondary"
                    type="button"
                    key={option}
                    onClick={(e) => {
                      const input = e.currentTarget.form?.elements.namedItem('text')
                      if (input instanceof HTMLInputElement) {
                        input.value = option
                        input.focus()
                      }
                    }}
                  >
                    {option === q.recommended && <span>建议</span>}
                    {option}
                  </button>
                ))}
              </div>
            )}
            <input name="text" placeholder="写下你的决定…" aria-label="决定" required maxLength={400} />
            {!!i.parties?.length && (
              <p className="subtle">
                {recipients.length
                  ? '会通知 ' + recipients.join('、') + ' 的项目会话。'
                  : '尚未连接项目主会话。'}
                {i.parties.some((p) => !recipients.includes(p)) && '未连接的项目只记录决定，不会收到通知。'}
              </p>
            )}
            <div className="between">
              <small>{q.until ? '截至 ' + stamp(q.until) : '仅适用于本次取舍'}</small>
              <button className="primary" disabled={busy}>
                {recipients.length ? '记录并通知' : '记录决定'}
              </button>
            </div>
          </form>
        )}
        {b && (
          <>
            {toggleProof}
            <ul className="included">
              {included.map(({ ref, title, rev, test }) => (
                <li key={ref}>
                  <span>{title}</span>
                  <span className="code">{rev}</span>
                  {inspecting && test && (
                    <small>
                      {test.env} · {stamp(test.at)}
                      {test.evidenceUrl && (
                        <a
                          href={test.evidenceUrl}
                          className="proofLink"
                          aria-label={title + ' 实测记录'}
                          target="_blank"
                          rel="noreferrer"
                        >
                          <ExternalLink size={13} />
                        </a>
                      )}
                    </small>
                  )}
                </li>
              ))}
            </ul>
            <p className="subtle">只登记你的决定，不调用发布系统。窗口截至 {stamp(b.closeAt)}。</p>
            <div className="actions">
              <button
                className="primary"
                disabled={busy || included.some(({ rev, test }) => !rev || !test)}
                onClick={() =>
                  save(
                    { events: [{ id: id(), ref: i.id, kind: 'approve', builds, at: now(), until: b.closeAt }] },
                    '本批放行决定已登记，待原发布端回报',
                  )
                }
              >
                只放行这 {b.items.length} 项
              </button>
              <button
                className="secondary"
                disabled={busy}
                onClick={() =>
                  save({ events: [{ id: id(), ref: i.id, kind: 'decline', at: now() }] }, '已记录本批不发')
                }
              >
                本批不发
              </button>
            </div>
          </>
        )}
        {!b && toggleProof}
        {!b && inspecting && (
          <div>
            {events
              .filter((e) => !e.reason)
              .map((e) => (
                <p className="subtle" key={e.id}>
                  {stamp(e.at)} · {factName(e, d)} {shortFact(e)}
                  {e.evidenceUrl && (
                    <a href={e.evidenceUrl} className="proofLink" target="_blank" rel="noreferrer">
                      查看原记录 <ExternalLink size={13} />
                    </a>
                  )}
                </p>
              ))}
          </div>
        )}
      </section>
    )
  }
  const badge = (n: number) => (n > 0 ? <strong className="num">{n}</strong> : null)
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
  const endInfo = entries.length === 0 && rows.length > 0
  const total = rows.filter((i) => i.kind !== 'batch').length
  const visibleProjects = d.projects.length
  const sourceLabel = focus && typeof d.reviews?.[focus.id] === 'string' ? d.reviews[focus.id] : ''
  const details = focus && (
    <>
      <div className="inspectorTitle between">
        {activeTab === 'chat' ? (
          <button className="link" onClick={() => setSideItem(false)}>
            <ArrowLeft size={15} />
            项目进展
          </button>
        ) : (
          <span>事项详情</span>
        )}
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
        <div className="crumb">
          <Mark name={focus.project} />
          {focus.project}
          <ChevronRight size={12} />
          {goals[focus.kind]}
        </div>
        <h2>{focus.title}</h2>
        <div className="owner">
          <Chip item={focus} data={d} />
          <UserRound size={14} />
          {ownerLabel(focus)}
        </div>
        {sourceLabel && <p className="subtle">{sourceLabel}</p>}
        {focus.evidenceUrl && (
          <a className="proofLink" href={focus.evidenceUrl} target="_blank" rel="noreferrer">
            打开原始依据 <ExternalLink size={13} />
          </a>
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
            {focus.review.offer && <p>{focus.review.offer.suggestion}</p>}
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
          {isAsk(focus) && (
            <button className="primary" onClick={() => open('inbox', focus.id)}>
              {focus.review?.offer ? '查看送审内容' : '查看决定'}
            </button>
          )}
          {focus.kind === 'task' && focus.status === 'go' && d.chats.includes(focus.project) && (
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
  const sideList = activeTab === 'chat' && !sideItem && (
    <>
      <div className="inspectorTitle between">
        <span>项目进展</span>
        <button className="icon" onClick={() => open('work')} aria-label="新事项">
          <Plus size={17} />
        </button>
      </div>
      <div className="sideList">
        <p>
          {openRows.length} 件跟进中　{rows.filter((i) => i.status === 'done').length} 件有结果
        </p>
        {rows.map((i) => (
          <button
            key={i.id}
            className="sideRow"
            onClick={() => {
              setPicked(i.id)
              setSideItem(true)
            }}
          >
            <div className="between">
              <b>{i.title}</b>
              <Chip item={i} data={d} />
            </div>
            <p>{i.detail}</p>
          </button>
        ))}
        {!rows.length && (
          <Empty title="还没有接入工作">
            <button className="link" onClick={() => open('work')}>
              登记一件事
            </button>
          </Empty>
        )}
      </div>
    </>
  )
  const filters = [
    ['open', '跟进中'],
    ['gap', '待核对'],
    ['night', '例行与观察'],
    ['recent', '回看变化'],
    ['all', '全部'],
  ]
  function eventChange(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (!focus) return
    const f = new FormData(e.currentTarget)
    const kind = dialog === 'stop' ? 'stop' : String(f.get('kind'))
    const scope =
      kind !== 'stop'
        ? {}
        : stopScope === 'once'
          ? { for: stopPlan!.id }
          : stopScope === 'verification'
            ? { scope: 'verification' }
            : {}
    void save(
      { events: [{ id: id(), ref: focus.id, at: now(), kind, note: String(f.get('note')).trim(), ...scope }] },
      kind === 'stop' ? '已保存叫停范围，仍需确认原端状态' : '已写入本项',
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
        [i.id, i.title, i.owner, i.project, i.detail, i.next, d.labels[i.status]]
          .join(' ')
          .toLowerCase()
          .includes(t),
      ),
  )
  return (
    <div className="shell">
      <aside className="nav">
        <div className="brand">
          <span>
            <Layers size={21} />
          </span>
          <strong>PMC</strong>
          <em>项目工作台</em>
        </div>
        <button className="navbtn" onClick={() => open('inbox')}>
          <Inbox />
          我的 Inbox{badge(inbox.length)}
        </button>
        <button className={'navbtn ' + (!project ? 'selected' : '')} onClick={() => go('')}>
          <PanelsTopLeft />
          所有项目
        </button>
        <button className="navbtn" onClick={() => open('search')}>
          <Search />
          查找事项<kbd>Ctrl K</kbd>
        </button>
        <div className="sectiontitle between">
          <b>项目　{visibleProjects}</b>
          <button className="icon" title="新建项目" aria-label="新建项目" onClick={() => open('project')}>
            <Plus size={17} />
          </button>
        </div>
        <div className="projectList">
          {d.projects.map((p) => {
            const group = d.items.filter((i) => i.project === p.name)
            const n = group.filter(isAsk).length,
              k = group.filter(needsCheck).length
            const s = group.filter(isOpen).length
            const line = n
              ? attention(group, true)
              : k
                ? k + ' 项待核对'
                : s
                  ? s + ' 项跟进中'
                  : group.some((i) => i.status === 'idle')
                    ? '部分工作尚无记录'
                    : group.length
                      ? '本轮暂无待办'
                      : '还没有事项'
            return (
              <button
                key={p.id}
                className={'project ' + (selProject === p.id ? 'selected' : '')}
                onClick={() => go(p.id)}
              >
                <Mark name={p.name} />
                <span>
                  <b>{p.name}</b>
                  <small>{line}</small>
                </span>
                {n > 0 && <i />}
              </button>
            )
          })}
        </div>
        <div className="navfoot">
          <button className="navbtn" onClick={() => open('guide')}>
            <Link2 />
            接入与备份
          </button>
          <button className="sync" title="刷新原记录" onClick={refresh}>
            <em className={offline ? 'bad' : ''} />
            {offline ? '连接中断，点击重试' : when(d.asOf) + ' 已同步'}
            <RefreshCw size={14} />
          </button>
        </div>
      </aside>
      <main>
        <header className="top between">
          <div className="title">
            <h1>{project?.name || '所有项目'}</h1>
            {project && (
              <div className="tabs">
                <button className={tab === 'board' ? 'chosen' : ''} onClick={() => showTab('board')}>
                  项目进展
                </button>
                <button className={tab === 'chat' ? 'chosen' : ''} onClick={() => showTab('chat')}>
                  主会话
                </button>
              </div>
            )}
          </div>
          {project && activeTab === 'chat' ? (
            <button className="secondary" onClick={() => connect(project.name)}>
              <Link2 size={15} />
              {d.chats.includes(project.name) ? '管理连接' : '连接原会话'}
            </button>
          ) : (
            visibleProjects > 0 && (
              <button className="primary" onClick={() => open('work')}>
                <Plus size={16} />
                新事项
              </button>
            )
          )}
        </header>
        {(offline || d.issue || urgent || risk.length > 0) && (
          <button
            className="banner"
            onClick={() =>
              offline
                ? refresh()
                : urgent
                  ? open('inbox', urgent.id)
                  : risk.length
                    ? go(ptr(risk[0])?.id || '', risk[0].id)
                    : open('guide')
            }
          >
            {offline
              ? '暂时离线，显示上次结果。点此重试。'
              : d.issue || urgent?.title || risk[0]?.title + ' · 请核对实际影响'}
            <ChevronRight size={16} />
          </button>
        )}
        {activeTab === 'chat' && project ? (
          <Conversation
            key={project.id}
            project={project.name}
            data={d}
            busy={busy || offline}
            send={sendNote}
          />
        ) : !visibleProjects ? (
          <div className="welcome">
            <span className="emblem">
              <Layers size={28} />
            </span>
            <h1>先接一个手头的项目</h1>
            <p>
              在这里看工作进展，原会话和定时任务可以照常运行。每项工作只登记一次，后续的评论和结果会回到原处。
            </p>
            <div className="actions">
              <button className="primary" onClick={() => open('project')}>
                <FolderPlus size={16} />
                建立第一个项目
              </button>
              <button className="secondary" onClick={() => open('import')}>
                从 JSON 接续
              </button>
            </div>
            <button className="link" onClick={() => open('guide')}>
              用 Codex 帮我接入 <ArrowRight size={14} />
            </button>
          </div>
        ) : (
          <>
            <div className="summary">
              <div className="between">
                <span className="kicker">
                  {project ? '项目概览' : visibleProjects + ' 个项目'}　·　{total} 件工作
                </span>
                {inbox.length > 0 && (
                  <button className="link" onClick={() => open('inbox')}>
                    {inbox.some((i) => i.review?.offer) ? attention(inbox) : inbox.length + ' 个决定等你'}
                    <ChevronRight size={14} />
                  </button>
                )}
              </div>
              <h2>
                {rows.length === 0
                  ? '把已有的工作接进来'
                  : rows.some(isAsk)
                    ? rows.some((i) => i.review?.offer)
                      ? attention(rows)
                      : rows.filter(isAsk).length + ' 件事等你定'
                    : rows.some((i) => i.status === 'risk')
                      ? '有异常需要核对实际影响'
                      : openRows.length
                        ? '当前没有需要你决定的事'
                        : rows.some((i) => i.status === 'idle')
                          ? '部分事项只有名称，还没有进展依据'
                          : '本轮跟进已结束'}
              </h2>
              <div className="summaryLine">
                <p>
                  {rows.length === 0
                    ? '可以从一条评审、一个正在做的任务或一项例行安排开始。'
                    : openRows.length
                      ? [
                          ['active', '项已接手'],
                          ['go', '项可接续'],
                          ['wait', '项等条件'],
                          ['gap', '项待核对'],
                          ['risk', '项需留意'],
                        ]
                          .flatMap(([k, v]) => (subset(k).length ? [subset(k).length + ' ' + v] : []))
                          .join('　') || '只在这里处理需要你的取舍。'
                      : rows.some((i) => i.status === 'idle')
                        ? '缺记录的工作不能判定已完成。'
                        : '可以在下方回看已确认的结果。'}
                </p>
                {uncovered.length > 0 && (
                  <button
                    className="link coverageLink"
                    aria-pressed={showingCoverage}
                    onClick={() => filterRows(showingCoverage ? 'open' : 'coverage')}
                  >
                    {uncovered.length} 项评审待接手
                    {showingCoverage ? <X size={13} /> : <ChevronRight size={14} />}
                  </button>
                )}
              </div>
            </div>
            <nav className="filters">
              {filters.map(([k, t]) => (
                <button key={k} className={chosen === k ? 'here' : ''} onClick={() => filterRows(k)}>
                  {t}
                  <small>{subset(k).length}</small>
                </button>
              ))}
            </nav>
            <div className="worklist" ref={table}>
              {chosen === 'recent' && (
                <div className="recap">
                  <div className="between">
                    <b>有新记录的工作</b>
                    <div className="tabs">
                      {[1, 7].map((n) => (
                        <button
                          key={n}
                          className={days === n ? 'chosen' : ''}
                          onClick={() => {
                            setDays(n)
                            setPicked('')
                          }}
                        >
                          {n === 1 ? '近 24 小时' : '近 7 天'}
                        </button>
                      ))}
                    </div>
                  </div>
                  <p>同一件事的多次更新合为一行，显示当前进展。</p>
                  {d.projects.map((p) => {
                    const group = entries.filter((i) => i.project === p.name)
                    if (!group.length) return null
                    const taken = group.filter((i) => i.status === 'done').length
                    const unknown = group.filter(needsCheck).length
                    const asks = group.filter(isAsk).length
                    const lead =
                      group.find((i) => i.status === 'risk') ||
                      group.find(isAsk) ||
                      group.find(needsCheck) ||
                      group.find((i) => i.coverage) ||
                      group.find((i) => i.status === 'done') ||
                      group[0]
                    return (
                      <button
                        className="since"
                        key={p.id}
                        onClick={() => {
                          if (!project) {
                            go(p.id)
                            setMode('recent')
                            setTab('board')
                            setPicked(lead.id)
                          } else pickItem(lead)
                        }}
                      >
                        <Mark name={p.name} />
                        <b>{p.name}</b>
                        {!project && <span className="highlight">{lead.title}</span>}
                        <small>
                          {[
                            asks && attention(group),
                            unknown && unknown + ' 待核对',
                            taken && taken + ' 有结果',
                            group.length + ' 更新',
                          ]
                            .filter(Boolean)
                            .join('　')}
                        </small>
                        <ChevronRight size={14} />
                      </button>
                    )
                  })}
                </div>
              )}
              {entries.map((i) => (
                <button
                  className={'work ' + (focus?.id === i.id ? 'focused' : '')}
                  key={i.id}
                  onClick={() => pickItem(i)}
                >
                  <div className="between">
                    <h3>{i.title}</h3>
                    <Chip item={i} data={d} />
                  </div>
                  <p>
                    {i.coverage && <span className="coverageReason">{i.coverage} · </span>}
                    {i.detail}
                  </p>
                  <div className="meta">
                    {!project && <b>{i.project}</b>}
                    <span>{ownerLabel(i)}</span>
                    <span>{goals[i.kind]}</span>
                    {chosen === 'recent' ? (
                      <span>{stamp(new Date(recent.get(i.id)!).toISOString())}</span>
                    ) : (
                      i.lastEvidenceAt && <span>{stamp(i.lastEvidenceAt)}</span>
                    )}
                  </div>
                </button>
              ))}
              {!entries.length &&
                (endInfo ? (
                  <Empty title="这一组暂时没有事项">
                    <button
                      className="link"
                      onClick={() => {
                        setMode('all')
                        setPicked('')
                      }}
                    >
                      看全部事项
                    </button>
                  </Empty>
                ) : (
                  <Empty title="还没有跟进记录">
                    <button className="link" onClick={() => open('work')}>
                      登记一件事
                    </button>
                  </Empty>
                ))}
            </div>
          </>
        )}
      </main>
      <aside className="inspector">
        {sideList || details || (
          <div className="noInfo">
            <PanelRight size={26} />
            <h3>在这里核对进展</h3>
            <p>选中一件事，查看负责人、下一步和原始回执。</p>
          </div>
        )}
      </aside>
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
              work: '登记工作',
              guide: '接入与备份',
              search: '查找所有项目',
              inbox: '我的 Inbox',
              stop: '停止跟进这一项',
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
          {dialog === 'inbox' && (
            <>
              {inboxTarget ? (
                inbox.length > selectedRequests.length && (
                  <button className="link" onClick={() => open('inbox')} disabled={busy}>
                    查看全部 {inbox.length} 项
                  </button>
                )
              ) : (
                <p className="muted">
                  {inbox.length ? attention(inbox) : '暂无待处理事项'}，涉及{' '}
                  {new Set(inbox.map((i) => i.project)).size} 个项目。进度更新留在原事项。
                </p>
              )}
              {selectedRequests.map(askCard)}
              {inboxTarget && !selectedRequests.length && (
                <Empty title="这件事已不再等你处理">
                  <p>{d.items.find((i) => i.id === inboxTarget)?.detail}</p>
                </Empty>
              )}
              {!inboxTarget && !inbox.length && (
                <Empty title="没有等你决定的事">
                  <p>
                    {d.items.some(needsCheck)
                      ? d.items.filter(needsCheck).length + ' 项还缺确认，可在“待核对”查看。'
                      : '已登记的工作仍按原安排推进。'}
                  </p>
                </Empty>
              )}
            </>
          )}
          {dialog === 'search' && (
            <>
              <input
                className="query"
                autoFocus
                aria-label="查找"
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                placeholder="标题、项目、负责人、状态、编号…"
              />
              <p className="muted">{matches.length} 项匹配</p>
              {matches.map((i) => (
                <button key={i.id} className="hit" onClick={() => go(ptr(i)?.id || '', i.id)}>
                  <span>
                    <strong>{i.title}</strong>
                    <small>
                      {i.project} · {i.owner} · {i.id}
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
          {dialog === 'work' && (
            <form onSubmit={create}>
              <label>
                要跟进的事
                <input autoFocus name="title" required maxLength={200} placeholder="如研发周报增量查询的评审" />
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
                  {(['task', 'analysis', 'test', 'follow', 'schedule', 'watch'] as Goal[]).map((g) => (
                    <option value={g} key={g}>
                      {goals[g]}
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
                  ? '按本机时区填已约定的时间，至少填一项。只登记，不另建定时任务。'
                  : '这里只登记工作。原会话接手、实测与停止分别以回执为准。'}
              </p>
              <button className="primary" disabled={busy}>
                登记事项
              </button>
            </form>
          )}
          {dialog === 'stop' && focus && (
            <form onSubmit={eventChange}>
              <h3>{focus.title}</h3>
              {(stopPlan || (focus.kind === 'test' && !focus.reviewOnly)) && (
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
              <p>重投只更新原工作。没有接入的来源暂时不可见，缺少结果的安排会在“待核对”列出。</p>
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
