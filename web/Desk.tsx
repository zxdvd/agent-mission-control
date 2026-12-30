import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from 'react'
import {
  Activity,
  ArrowUpRight,
  Boxes,
  Check,
  ChevronDown,
  ChevronRight,
  Clock3,
  CodeXml,
  GitPullRequest,
  History,
  Inbox,
  Keyboard,
  ListFilter,
  MessageSquareText,
  ShieldCheck,
  Split,
  SquareTerminal,
  Users,
} from 'lucide-react'
import type { Data } from './app.js'
import type { ReplayItem as Item, EngineEvent, TimelineRow } from '../src/engine.mjs'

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
  expanded?: boolean
  open?: () => void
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

// Use the same actions on the queue and on the work itself. A reply does
// not count as a decision, and following a link cannot acknowledge a review.
export function Request(props: Entry) {
  const { data, item: i, feedback, expanded, open, emit, busy } = props
  const q = i.status === 'ask' ? question(data, i) : undefined
  const batch = data.batches.find((b) => b.id === i.id)
  const [writing, setWriting] = useState('')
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
    )
  const choices = q?.options || []
  const summary = offer
    ? [offer.change, offer.tests, offer.risk, offer.suggestion]
    : [
        q?.note && q.note !== i.title ? q.note : batch ? i.detail : '',
        q?.recommended && '建议选「' + q.recommended + '」',
        q?.recommended && q.recommended === q.fallback ? '未答也按此处理' : i.next,
      ]
  const label = platform(data, i)
  const hasDraft = open && !expanded && localStorage.getItem(draftKey(i.project, i))
  const last =
    open &&
    !expanded &&
    data.notes.findLast(
      (n) => n.ref === i.id && n.patch === i.review?.patch && n.author === 'user' && !n.local,
    )
  const reply =
    last &&
    data.notes.findLast((n) => n.author === 'agent' && n.replyTo === last.id && n.project === i.project)
  const ack = last && data.notes.find((n) => n.author === 'delivery' && n.replyTo === last.id)
  return (
    <>
      <div className="why">
        <div className="request-title">
          {open && (
            <button className="subject" onClick={open} title="查看事项、进展与对话">
              {i.title}
              <ChevronRight size={15} />
            </button>
          )}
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
        {last && (
          <button className="reply-line" onClick={feedback} title="查看事项对话">
            {reply
              ? '回复 · ' + reply.text
              : ack && ack.state !== 'queued'
                ? ack.text
                : '反馈已记录 · 等原会话回复'}
          </button>
        )}
        {hasDraft && (
          <button className="draft-label" onClick={feedback}>
            有未发出的反馈
          </button>
        )}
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
        <button
          className={'btn feedback ' + (expanded ? 'selected' : '')}
          aria-expanded={expanded}
          onClick={feedback}
        >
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

type QueueProps = Actions & {
  active: boolean
  openItem: (item: Item) => void
  openProject: (name: string) => void
  talk: (item: Item) => ReactNode
  history: () => void
  help: () => void
  create: () => void
}
export function Queue({ active, openItem, openProject, talk, history, help, create, ...props }: QueueProps) {
  const d = props.data
  const [filter, setFilter] = useState('')
  const [menu, setMenu] = useState(false)
  const [fold, setFold] = useState({ decide: false, review: false })
  const [focus, setFocus] = useState('')
  const [expanded, setExpanded] = useState('')
  const scroll = useRef<HTMLElement>(null)
  const lastScroll = useRef(0)
  const queue = d.items.filter(personal)
  const filtered = queue.filter((i) => !filter || i.project === filter)
  const decide = filtered.filter((i) => !i.review?.offer)
  const review = filtered.filter((i) => i.review?.offer)
  const groups = { decide, review }
  const visible = [...(fold.decide ? [] : decide), ...(fold.review ? [] : review)]
  const long = filtered.length > 8
  const row = (id: string) =>
    scroll.current?.querySelector<HTMLElement>('[data-row="' + CSS.escape(id) + '"]')
  function toggle(id: string) {
    setFocus(id)
    setExpanded(expanded === id ? '' : id)
    if (expanded !== id)
      requestAnimationFrame(() => {
        row(id)?.querySelector('textarea')?.focus({ preventScroll: true })
        row(id)?.scrollIntoView({ block: 'nearest' })
      })
  }
  function jump(type: keyof typeof groups) {
    setFold({ ...fold, [type]: false })
    setFocus('')
    requestAnimationFrame(() =>
      scroll.current?.querySelector('[data-group="' + type + '"]')?.scrollIntoView({ block: 'start' }),
    )
  }
  useLayoutEffect(() => {
    if (!active || !scroll.current) return
    const el = scroll.current
    el.scrollTop = lastScroll.current
    return () => {
      lastScroll.current = el.scrollTop
    }
  }, [active])
  useEffect(() => {
    if (!active) return
    const keys = (e: KeyboardEvent) => {
      if (e.isComposing || e.altKey || e.metaKey || e.ctrlKey || document.querySelector('dialog[open]'))
        return
      if (e.key === 'Escape') {
        if (menu) setMenu(false)
        else if (expanded) {
          row(expanded)?.querySelector<HTMLButtonElement>('.feedback')?.focus()
          setExpanded('')
        } else setFocus('')
        return
      }
      if (
        menu ||
        (e.target instanceof HTMLElement && e.target.closest('input,textarea,select,[contenteditable]'))
      )
        return
      const key = e.key.toLowerCase()
      const pos = visible.findIndex((i) => i.id === focus)
      if (key === 'j' || key === 'k') {
        const next =
          visible[
            pos < 0
              ? key === 'j'
                ? 0
                : visible.length - 1
              : Math.max(0, Math.min(visible.length - 1, pos + (key === 'j' ? 1 : -1)))
          ]
        if (!next) return
        e.preventDefault()
        if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
        setFocus(next.id)
        row(next.id)?.scrollIntoView({ block: 'nearest' })
      } else if (pos >= 0) {
        const i = visible[pos]
        if (key === 'f') toggle(i.id)
        if (key === 'r') row(i.id)?.querySelector<HTMLAnchorElement>('a.review')?.click()
        if (key === 'enter' && !(e.target instanceof HTMLElement && e.target.closest('button,a,summary')))
          openItem(i)
      }
    }
    const outside = (e: MouseEvent) => {
      if (!(e.target instanceof Element && e.target.closest('.queue-tools .rel'))) setMenu(false)
    }
    window.addEventListener('keydown', keys)
    window.addEventListener('click', outside)
    return () => {
      window.removeEventListener('keydown', keys)
      window.removeEventListener('click', outside)
    }
  })
  if (!active) return null
  function filterBy(name: string) {
    setFilter(name)
    setMenu(false)
    setExpanded('')
    setFocus('')
    setFold({ decide: false, review: false })
    scroll.current?.scrollTo(0, 0)
  }
  function group(type: keyof typeof groups) {
    const rows = groups[type]
    const decision = type === 'decide'
    if (!rows.length) return null
    return (
      <section className="queue-group" data-group={type}>
        <button
          className={'group-head ' + type}
          aria-expanded={!fold[type]}
          onClick={() => setFold({ ...fold, [type]: !fold[type] })}
        >
          <span>{decision ? <Split size={16} /> : <GitPullRequest size={16} />}</span>
          <h2>{decision ? '待我决定' : '待我评审'}</h2>
          <span className="group-count">{rows.length}</span>
          {fold[type] ? <ChevronRight size={15} /> : <ChevronDown size={15} />}
        </button>
        {!fold[type] &&
          rows.map((i) => (
            <article
              key={i.id}
              data-row={i.id}
              className={'request ' + (focus === i.id ? 'cursor ' : '') + (expanded === i.id ? 'opened' : '')}
            >
              <div className="req-grid">
                <button
                  className="origin"
                  onClick={() => openProject(i.project)}
                  title={'进入 ' + i.project + ' 项目'}
                >
                  <ProjectIcon data={d} name={i.project} size={17} />
                  <span>{i.project}</span>
                </button>
                <Request
                  {...props}
                  item={i}
                  feedback={() => toggle(i.id)}
                  expanded={expanded === i.id}
                  open={() => openItem(i)}
                />
              </div>
              {expanded === i.id && <div className="unfold">{talk(i)}</div>}
            </article>
          ))}
      </section>
    )
  }
  return (
    <main className={'desk scroll ' + (long ? 'long' : '')} ref={scroll}>
      <div className="workspace">
        <div className="desk-heading">
          <div className="title">
            <h1>待我处理</h1>
            <b className="total">{filtered.length}</b>
            {long && (
              <div className="group-jump">
                <button onClick={() => jump('decide')} disabled={!decide.length}>
                  <Split size={15} />
                  决定 {decide.length}
                </button>
                <button onClick={() => jump('review')} disabled={!review.length}>
                  <GitPullRequest size={15} />
                  评审 {review.length}
                </button>
              </div>
            )}
          </div>
          <div className="queue-tools">
            <div className="rel">
              <button
                className={'tool ' + (filter ? 'filtered' : '')}
                aria-expanded={menu}
                onClick={() => setMenu(!menu)}
              >
                <ListFilter size={16} />
                {filter || '全部项目'} <ChevronDown size={14} />
              </button>
              {menu && (
                <div className="popover filter">
                  {['', ...d.projects.map((p) => p.name)].map((name) => (
                    <button
                      className={filter === name ? 'selected' : ''}
                      key={name}
                      onClick={() => filterBy(name)}
                    >
                      {name ? <ProjectIcon data={d} name={name} /> : <Inbox size={17} />} {name || '全部项目'}
                      <span>{queue.filter((i) => !name || i.project === name).length}</span>
                      {filter === name && <Check size={14} />}
                    </button>
                  ))}
                </div>
              )}
            </div>
            <i className="tool-div" />
            <button className="tool" onClick={history}>
              <History size={16} />
              处理记录
            </button>
          </div>
        </div>
        {filtered.length ? (
          <>
            {group('decide')}
            {group('review')}
          </>
        ) : (
          <div className="empty">
            <div className="empty-icon">
              <Inbox size={34} />
              <b>
                <Check size={15} strokeWidth={3} />
              </b>
            </div>
            <h2>{filter ? '这个项目暂无待办' : '暂时没有需要你处理的事'}</h2>
            {filter ? (
              <button className="btn plain" onClick={() => filterBy('')}>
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
