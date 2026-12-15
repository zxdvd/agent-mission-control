import { useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import { ReviewActions } from './inbox'
import { describe, statusName } from './model'
import { Copy, ThreadLink, when, RecentDeliveries, Original } from './shared'

type Select = (id: string) => void
const waitId = (project: string, topic: string) => 'wait-' + project + '-' + encodeURIComponent(topic)

function Card({ project: p, select, offline }: { project: ProjectView; select: Select; offline: boolean }) {
  const { state, last } = p
  const {
    kind,
    attention,
    limited,
    blocked,
    blockNotice,
    label,
    decisions,
    scheduled,
    waiting,
    recoveryNote,
    recoveryIssue
  } = describe(p)
  const active = p.reviews?.filter(w => !w.receipt?.merged || w.marker) || []
  const currentDelivery = last?.delivery && last.delivery.turn === last.turn
  const result = last?.result
    ?.split('\n')
    .filter((line) => {
      if (/^【交付】/.test(line) && last.delivery?.turn === last.turn) return false
      if (/^【下一步】/.test(line) && last.next) return false
      if (/^【等待(?:外部|作业)】[^｜|]+[｜|]/.test(line) && p.followups) return false
      if (/^【(?:交办|核对变更|跟进评审|取消合入后|决定)】|^【已结】[^｜|]+$/.test(line)) return false
      if (/^【复查】/.test(line) && p.followups) return false
      return !(
        /^【需要你】[^｜|]+[｜|]/.test(line) &&
        (decisions.some((d) => d.turn === last.turn) || p.dismissedTurn === last.turn)
      )
    })
    .join('\n')
    .replace(/^\s*【(?:需要你|等待外部|等待作业|无需你)】\s*/, '')
    .trim()
  const atDesk=p.work?.some(w=>w.summary&&w.steps.some(s=>s.to===p.id&&s.turn===last?.turn&&s.reply&&s.revision===w.revision))
  const content =
    state?.approvals[0]?.text ||
    p.error ||
    state?.error ||
    last?.progress ||
    (!state?.running && (atDesk?'本轮结论见 Manager 委托':result)) ||
    (!last?.result && last?.objective && '原目标 · ' + last.objective) ||
    (!last?.result && last?.request) ||
    state?.task ||
    (last?.result ? '' : '尚无可显示的进展')
  let note = statusName(state?.status) || last?.state
  if (limited) note = statusName(kind) + '，已停止'
  else if (kind === 'interrupted') note = '打开项目可继续原目标'
  else if (kind === 'paused') note = '暂停期间不自动唤醒'
  else if (kind === 'external') note = '仅观察，执行与等待状态未知'
  else if (state?.running) note = 'PMC 托管'
  else if (blocked) note = '原目标遇到阻塞'
  if (p.offline) note = '上次确认 '+when(p.lastSeen)
  if (p.device && p.device!=='server') note=[p.device,note].filter(Boolean).join(' · ')
  const stamp =
    last?.progressTime && last.progress
      ? '进展 ' + when(last.progressTime)
      : last?.time
        ? '记录 ' + when(last.time)
        : ''
  return (
    <article>
      <div class="row">
        <button onClick={() => select(p.id)}>{p.name} ›</button>
        {!offline && <span class={attention || limited ? 'tag attention' : 'tag'}>{label}</span>}
      </div>
      {p.messages?.at(-1)?.state && p.messages.at(-1)?.state!=='已有回复' &&
        <small>最近交代 · {p.messages.at(-1)?.state} · {p.messages.at(-1)?.title}</small>}
      {decisions.map((d) => (
        <div key={d.topic} class="decision">
          <Copy value={d.topic + ' · ' + d.reason} reviews={p.reviews} origin={{source:p.id,turn:d.turn}} />
        </div>
      ))}
      {recoveryIssue && <p class="decision">{recoveryNote}</p>}
      {content && <Copy rich={content===result} value={content.replace(/^【盘点】.*$/gm,'').trim()} origin={last && content === result ? { source: p.id, turn: last.turn } : undefined} />}
      {!!p.changeIds?.length&&<a class="change-link" href={'#changes/'+p.id}>本项目变更 {p.changeIds.length}{p.stale?' · '+p.stale+' 条变化':''} ›</a>}
      {blockNotice ? <p class="waiting">{blockNotice}</p> : kind === 'waiting' && !waiting.length && !scheduled.length && (
        <small>未记录这项等待的唤醒条件</small>
      )}
      {currentDelivery && <RecentDeliveries project={p} />}
      {last?.next && (
        <div class="next">
          <Copy value={'下一步 · ' + last.next} />
        </div>
      )}
      {waiting.toSorted((a,b) => Number(b.turn === last?.turn) - Number(a.turn === last?.turn)).map((w) => (
        <div key={w.topic} class="waiting" id={waitId(p.id, w.topic)} tabIndex={-1}>
          <Copy value={(w.job ? '作业 · ' : w.sent ? '复查 · ' : '等待外部 · ') + w.topic + ' · ' + w.reason}
            reviews={p.reviews} origin={{source:p.id,turn:w.turn}} />
          <small>{w.source}</small>
          {w.checkTurn && <Original key={w.checkTurn} id={p.id} turn={w.checkTurn} label="查看复查原文" />}
        </div>
      ))}
      {scheduled
        .filter((d) => !d.sent || d.marker)
        .map((d) => (
          <div key={d.topic} class="meta">
            {d.topic} · {d.status} · {when(d.at)}
            {d.wait && <Copy value={d.wait.reason} reviews={p.reviews} />}
          </div>
        ))}
      {p.reviewRequests?.filter(r => r.error).map(r => (
        <div key={r.uri} class="waiting">
          <Copy value={'评审尚未登记 · ' + r.error + ' ' + r.uri} />
        </div>
      ))}
      {active.length > 0 && (
        <small>
          跟进 {active.length} 个评审 · {[...new Set(active.flatMap((w) => [w.status, w.warning].filter(Boolean)))].join('、')}
        </small>
      )}
      {!currentDelivery && <RecentDeliveries project={p} />}
      <div class="row">
        <small>{offline ? stamp : [note, stamp].filter(Boolean).join(' · ')}</small>
        <ThreadLink thread={p.id} />
      </div>
    </article>
  )
}

export function Overview({
  projects,
  active,
  offline,
  select,
  review
}: {
  projects: ProjectView[]
  active: boolean
  offline: boolean
  select: Select
  review: () => void
}) {
  const [filter, setFilter] = useState('全部')
  const rows = projects.map((p) => ({ project: p, ...describe(p) }))
  rows.sort((a, b) => Number(b.attention) - Number(a.attention))
  const groups: Record<string, typeof rows> = {
    全部: rows,
    待你回应: rows.filter((r) => r.attention),
    等待外部: rows.filter((r) => r.waiting.length || r.scheduled.some(d => !d.sent || d.marker) || r.kind === 'waiting'),
    待查看: rows.filter((r) => r.needsReview || ['unmarked', 'external', 'missing', 'error'].includes(r.kind))
  }
  const shown = offline ? rows : groups[filter]
  const gaps = shown.flatMap(({ project, waiting }) => waiting
    .filter(w => w.untracked && (w.checkTurn || w.sent))
    .map(w => ({ id: waitId(project.id, w.topic), name: project.name + ' · ' + w.topic })))
  return (
    <div id="overview">
      <div class="row">
        <h1>工作台</h1>
        <button id="outcomes" disabled={offline} onClick={review}>
          交付回顾 ↗
        </button>
      </div>
      {active && !offline && <ReviewActions projects={projects} select={select} />}
      <div id="counts" class="row tabs" hidden={offline}>
        {Object.entries(groups).map(([name, items]) => (
          <button key={name} aria-pressed={name === filter} onClick={() => setFilter(name)}>
            {name} <span>{items.length}</span>
          </button>
        ))}
      </div>
      {gaps.length > 0 && (
        <div id="check-gaps">
          <span>复查后接续待核实</span>
          {gaps.map(({ id, name }) => (
            <button key={id} onClick={() => document.getElementById(id)?.focus()}>{name}</button>
          ))}
        </div>
      )}
      <div id="cards">
        {!shown.length && <p class="meta">当前没有符合条件的项目。</p>}
        {shown.map(({ project }) => (
          <Card key={project.id} project={project} select={select} offline={offline} />
        ))}
      </div>
    </div>
  )
}
