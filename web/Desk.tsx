import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import {
  Activity,
  ArrowUpRight,
  Boxes,
  Check,
  ChevronRight,
  Clock3,
  CodeXml,
  History,
  Inbox,
  Keyboard,
  ListFilter,
  MessageSquareText,
  ShieldCheck,
  Search,
  SquareTerminal,
  Users,
} from 'lucide-react'
import type { Data } from './app.js'
import type { ReplayItem as Item, EngineEvent, TimelineRow } from '../src/engine.mjs'
import { held } from '../src/routines.mjs'

const icons = [CodeXml, Users, SquareTerminal, Activity, ShieldCheck, Boxes]
export function ProjectIcon({ data, name, size = 14 }: { data: Data; name: string; size?: number }) {
  const index =
    Math.max(
      0,
      data.projects.findIndex((p) => p.name === name),
    ) % icons.length
  const Icon = icons[index]
  return (
    <span className={'p-icon p' + index} aria-hidden>
      <Icon size={size} strokeWidth={1.9} />
    </span>
  )
}

export const canChat = (d: Data, project: string) =>
  d.chats.includes(project) && (!d.dsh.projects.includes(project) || d.dsh.ready)
export const personal = (item: Item) => item.status === 'ask' || !!item.review?.offer
export const draftKey = (project: string, item?: Item) =>
  'pmc.draft.' + JSON.stringify([project, item?.id, item?.review?.patch])
const question = (d: Data, i: Item) =>
  d.timeline.findLast(
    (e): e is Extract<TimelineRow, { kind: 'question' }> =>
      !e.reason && e.ref === i.id && e.kind === 'question',
  )
export function platform(d: Data, i: Item) {
  let source = Object.hasOwn(d.reviews, i.id) ? d.reviews[i.id].split(' · ')[0] : ''
  if (!source && i.review?.evidenceUrl) {
    const path = new URL(i.review.evidenceUrl).pathname
    const gitlab = i.review.origin.startsWith('gitlab_')
    const number = (gitlab ? /\/-\/merge_requests\/(\d+)(?:\/|$)/ : /\/c\/(?:.*\/\+\/)?(\d+)(?:\/|$)/).exec(
      path,
    )?.[1]
    if (number) source = (gitlab ? 'MR !' : 'CR ') + number
  }
  const patch = i.review?.patch
  return [source, patch && (/^[a-f0-9]{40,}$/.test(patch) ? patch.slice(0, 10) : patch)]
    .filter(Boolean)
    .join(' · ')
}
export function stamp(s: string) {
  return new Intl.DateTimeFormat('zh-CN', {
    month: 'numeric',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
  }).format(new Date(s))
}

type Action = {
  [K in 'answer' | 'approve' | 'decline']: Omit<Extract<EngineEvent, { kind: K }>, 'at' | 'id'>
}['answer' | 'approve' | 'decline']
type Actions = {
  data: Data
  busy: boolean
  emit: (event: Action, success: string, notify?: boolean) => Promise<boolean>
}
type Entry = Actions & {
  item: Item
  feedback: () => void
}
function BatchDecision({ data, item, emit, busy }: Entry) {
  const batch = data.batches.find((b) => b.id === item.id)!
  const included = batch.items.map((ref) => {
    const revision = data.timeline.findLast((e) => e.ref === ref && e.kind === 'revision' && !e.reason)
    const rev = revision?.kind === 'revision' ? revision.rev : undefined
    const test = data.timeline.findLast(
      (e) => e.ref === ref && !e.reason && e.kind === 'test' && e.rev === rev && e.result === 'ok',
    )
    return {
      ref,
      rev,
      title: data.items.find((i) => i.id === ref)?.title,
      test: test?.kind === 'test' ? test : undefined,
    }
  })
  const builds = Object.fromEntries(included.map(({ ref, rev }) => [ref, rev || '']))
  return (
    <div className="release-actions">
      <details>
        <summary>看本批 {included.length} 项依据</summary>
        <ul className="included">
          {included.map(({ ref, title, rev, test }) => (
            <li key={ref}>
              <span>{title}</span>
              <span className="code">{rev}</span>
              {test && (
                <small>
                  {test.env} · {stamp(test.at)}
                  {test.evidenceUrl && (
                    <a
                      href={test.evidenceUrl}
                      className="proofLink"
                      target="_blank"
                      rel="noreferrer"
                      aria-label={title + ' 实测记录'}
                    >
                      <ArrowUpRight size={14} />
                    </a>
                  )}
                </small>
              )}
            </li>
          ))}
        </ul>
      </details>
      <small>只登记决定，不调用发布系统。</small>
      <div className="controls">
        <button
          className="btn primary"
          disabled={busy || included.some((x) => !x.rev || !x.test)}
          onClick={() =>
            emit(
              { ref: item.id, kind: 'approve', builds, until: batch.closeAt },
              '本批放行决定已登记，待原发布端回报',
            )
          }
        >
          只放行这 {included.length} 项
        </button>
        <button
          className="btn plain"
          disabled={busy}
          onClick={() => emit({ ref: item.id, kind: 'decline' }, '已记录本批不发')}
        >
          本批不发
        </button>
      </div>
    </div>
  )
}

export function Request(props: Entry) {
  const { data, item: i, feedback, emit, busy } = props
  const q = i.status === 'ask' ? question(data, i) : undefined
  const batch = data.batches.find((b) => b.id === i.id)
  const draft = 'pmc.answer.' + JSON.stringify([i.id, q?.id])
  const [writing, setWriting] = useState(() => (q && sessionStorage.getItem(draft) ? q.id : ''))
  const due = q?.until || batch?.closeAt
  const offer = i.review?.offer
  const recipients = i.parties?.filter((p) => canChat(data, p)) || []
  const answer = (note: string) =>
    q &&
    note &&
    emit(
      { ref: i.id, kind: 'answer', for: q.id, note },
      '决定已保存。接手状态以原端记录为准',
      !!recipients.length,
    ).then((saved) => {
      if (saved) sessionStorage.removeItem(draft)
    })
  const choices = q?.options || []
  const summary = offer
    ? [offer.change, offer.tests, offer.risk, offer.suggestion]
    : [
        q?.note && q.note !== i.title ? q.note : batch ? i.detail : '',
        q?.recommended && '建议选「' + q.recommended + '」',
        q?.recommended && q.recommended === q.fallback ? '未答也按此处理' : i.next,
      ]
  const label = platform(data, i)
  return (
    <>
      <div className="why">
        <div className="request-title">
          {due && (
            <span className="due">
              <Clock3 size={13} />
              {stamp(due)} 前
            </span>
          )}
          {i.urgent && !due && <span className="due">紧急</span>}
          {i.rework && offer && (
            <span className="revised">
              <Check size={14} />
              新版已实测
            </span>
          )}
        </div>
        <div className="summary">
          {label && (
            <>
              <span className="ref" title={i.review?.patch}>
                {label}
              </span>
              <i className="sep" />
            </>
          )}
          {[...new Set(summary.filter(Boolean))].join(' · ')}
        </div>
      </div>
      <div className="controls">
        {offer && (
          <a
            className="btn review"
            href={i.review?.evidenceUrl}
            target="_blank"
            rel="noreferrer"
            title={'到原平台评审 ' + label}
          >
            去评审
            <ArrowUpRight size={16} />
          </a>
        )}
        {q &&
          choices.map((option) => (
            <button
              type="button"
              className={'btn ' + (option === q.recommended ? 'primary' : 'plain')}
              key={option}
              disabled={busy}
              onClick={() => answer(option)}
            >
              {option}
            </button>
          ))}
        {q && (
          <button
            className={choices.length ? 'other-answer' : 'btn primary'}
            aria-expanded={writing === q.id}
            onClick={() => setWriting(writing === q.id ? '' : q.id)}
          >
            {choices.length ? '另答' : '写决定'}
          </button>
        )}
        <button className="btn feedback" onClick={feedback}>
          <MessageSquareText size={16} />
          {offer ? '反馈' : '追问'}
        </button>
      </div>
      {q && writing === q.id && (
        <form
          className="custom-answer"
          key={q.id}
          onSubmit={(e) => {
            e.preventDefault()
            answer(String(new FormData(e.currentTarget).get('text') || '').trim())
          }}
        >
          <input
            aria-label="决定"
            name="text"
            defaultValue={sessionStorage.getItem(draft) || ''}
            onChange={(e) => sessionStorage.setItem(draft, e.target.value)}
            required
            autoFocus
            maxLength={400}
            placeholder="写下你的决定…"
          />
          <button className="btn primary" disabled={busy}>
            {recipients.length ? '记录并通知' : '记录决定'}
          </button>
          {!!i.parties?.length && (
            <small>
              {recipients.length ? '通知 ' + recipients.join('、') + ' 的项目会话。' : '尚未连接项目主会话。'}
              {recipients.length !== i.parties.length && '未连接的项目只记录决定。'}
            </small>
          )}
        </form>
      )}
      {batch && <BatchDecision {...props} />}
    </>
  )
}

export function Chip({ item, data }: { item: Item; data: Data }) {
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

export function matchesWork(data: Data, item: Item, query: string) {
  if (!query.trim()) return true
  return [item.title, item.id, item.project, item.detail, item.owner, item.review?.offer?.suggestion, platform(data, item)]
    .join(' ')
    .toLowerCase()
    .includes(query.trim().toLowerCase())
}

type ListProps = {
  data: Data
  items: Item[]
  openItem: (item: Item) => void
  openProject?: (name: string) => void
}

export function WorkList({ data, items, openItem, openProject }: ListProps) {
  const list = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const navigate = (e: KeyboardEvent) => {
      if (e.isComposing || e.altKey || e.metaKey || e.ctrlKey || document.querySelector('dialog[open]')) return
      if (e.target instanceof HTMLElement && e.target.closest('input,textarea,select,[contenteditable]')) return
      const key = e.key.toLowerCase()
      if (key !== 'j' && key !== 'k') return
      if (!list.current) return
      const rows = Array.from(list.current.querySelectorAll<HTMLButtonElement>('.project-row'))
      const at = rows.findIndex((row) => row === document.activeElement)
      const next = key === 'j'
        ? Math.min(at + 1, rows.length - 1)
        : at < 0 ? rows.length - 1 : Math.max(0, at - 1)
      e.preventDefault()
      rows[next]?.focus()
    }
    window.addEventListener('keydown', navigate)
    return () => window.removeEventListener('keydown', navigate)
  }, [])
  return (
    <div ref={list} className="work-list">
      {items.map((item) => {
        const offer = item.review?.offer
        const summary = offer
          ? [platform(data, item), item.rework && '新版已实测', offer.suggestion]
          : [item.detail, item.status === 'ask' && item.next]
        return (
          <div className="work-entry" key={item.id}>
            {openProject && (
              <button
                className="origin"
                onClick={() => openProject(item.project)}
                title={'进入 ' + item.project + ' 项目'}
              >
                <ProjectIcon data={data} name={item.project} />
                <span>{item.project}</span>
              </button>
            )}
            <button
              className="project-row"
              data-row={item.id}
              onClick={() => openItem(item)}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.altKey || e.metaKey || e.ctrlKey || e.repeat) return
                const key = e.key.toLowerCase()
                if (key === 'f') {
                  openItem(item)
                  requestAnimationFrame(() =>
                    document.querySelector<HTMLTextAreaElement>('.composer textarea')?.focus(),
                  )
                }
                if (key === 'r' && offer && item.review?.evidenceUrl)
                  window.open(item.review.evidenceUrl, '_blank', 'noopener,noreferrer')
              }}
            >
              <span>
                <b>{item.title}</b>
                <small>
                  {item.coverage && <span className="coverageReason">{item.coverage} · </span>}
                  {summary.filter(Boolean).join(' · ')}
                </small>
              </span>
              <Chip item={item} data={data} />
              <ChevronRight size={15} />
            </button>
          </div>
        )
      })}
    </div>
  )
}

type InboxProps = ListProps & {
  active: boolean
  history: () => void
  help: () => void
  create: () => void
}

export function InboxList({ active, history, help, create, ...props }: InboxProps) {
  const { data: d, items: queue } = props
  const [filter, setFilter] = useState('')
  const [query, setQuery] = useState('')
  const scroll = useRef<HTMLElement>(null)
  const lastScroll = useRef(0)
  useLayoutEffect(() => {
    const el = scroll.current
    if (!el) return
    el.scrollTop = lastScroll.current
    return () => {
      lastScroll.current = el.scrollTop
    }
  }, [active])
  if (!active) return null
  const filtered = queue.filter((i) => (!filter || i.project === filter) && matchesWork(d, i, query))
  return (
    <main className="desk scroll inbox" ref={scroll}>
      <div className="workspace">
        <div className="desk-heading">
          <div className="title">
            <h1>待我处理</h1>
            <b className="total">{filtered.length}</b>
          </div>
          <div className="queue-tools">
            <label className="routine-scope">
              <ListFilter size={15} />
              <select aria-label="按项目筛选待我处理" value={filter} onChange={(e) => setFilter(e.target.value)}>
                <option value="">全部项目</option>
                {d.projects.map((p) => (
                  <option key={p.id} value={p.name}>{p.name}</option>
                ))}
              </select>
            </label>
            <label className="work-search">
              <Search size={15} />
              <input
                type="search"
                aria-label="筛选待我处理"
                placeholder="筛选"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
            </label>
            <i className="tool-div" />
            <button className="tool" onClick={history}>
              <History size={16} />
              处理记录
            </button>
          </div>
        </div>
        {filtered.length ? (
          <WorkList {...props} items={filtered} />
        ) : (
          <div className="empty">
            <div className="empty-icon">
              <Inbox size={34} />
              <b>
                <Check size={15} strokeWidth={3} />
              </b>
            </div>
            <h2>{query ? '没有匹配的事项' : filter ? '这个项目暂无待办' : '暂时没有需要你处理的事'}</h2>
            {filter || query ? (
              <button
                className="btn plain"
                onClick={() => {
                  setFilter('')
                  setQuery('')
                }}
              >
                显示全部 {queue.length} 项
              </button>
            ) : d.projects.length ? (
              <p>决定和评审会出现在这里。进展和跟进缺口可在各项目查看。</p>
            ) : (
              <>
                <p>建一个项目，接入已有会话和工作。</p>
                <button className="btn primary" onClick={create}>
                  新建项目
                </button>
              </>
            )}
          </div>
        )}
        <div className="queue-foot">
          <span>
            <kbd>J</kbd>
            <kbd>K</kbd> 选择
          </span>
          <span>
            <kbd>F</kbd> 反馈
          </span>
          <span>
            <kbd>Enter</kbd> 打开事项
          </span>
          <button onClick={help} title="快捷键">
            <Keyboard size={17} />
          </button>
        </div>
      </div>
    </main>
  )
}
