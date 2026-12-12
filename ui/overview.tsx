import { useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import { api } from './client'
import { describe, statusName } from './model'
import { Copy, ThreadLink, when, LatestDelivery } from './shared'

function Priority() {
  const [direction, setDirection] = useState('')
  const [plan, setPlan] = useState('')
  const [pending, setPending] = useState(false)
  const [hint, setHint] = useState('点击时用 Codex 分析近期摘要，仅给建议。')
  async function prioritize() {
    if (pending) return
    setPending(true)
    try {
      const result = await api.prioritize(direction)
      setPlan(result.text)
      setHint('建议生成于 ' + when(Date.now()) + ' · 不会自动执行或刷新')
    } catch (e) {
      setPlan('')
      setHint((e as Error).message)
    } finally {
      setPending(false)
    }
  }
  return (
    <form
      id="sort"
      onSubmit={(e) => {
        e.preventDefault()
        prioritize()
      }}
    >
      <div class="row">
        <input
          id="direction"
          value={direction}
          onInput={(e) => setDirection(e.currentTarget.value)}
          aria-label="优先方向"
          placeholder="今天优先什么？可留空"
        />
        <button class="primary" id="prioritize" disabled={pending}>
          帮我排序
        </button>
      </div>
      <small id="hint" role="status">
        {pending ? 'Codex 正在分析近期摘要…' : hint}
      </small>
      {plan && <Copy id="plan" value={plan} />}
    </form>
  )
}

type Select = (id: string) => void

function Card({ project: p, select }: { project: ProjectView; select: Select }) {
  const { state, last } = p
  const {
    kind,
    attention,
    limited,
    blocked,
    label,
    decisions,
    scheduled,
    waiting,
    recoveryNote,
    recoveryIssue
  } = describe(p)
  const result = last?.result
    ?.split('\n')
    .filter((line) => {
      if (/^【交付】/.test(line) && last.delivery?.turn === last.turn) return false
      if (/^【下一步】/.test(line) && last.next) return false
      if (/^【等待外部】[^｜|]+[｜|]/.test(line) && p.followups) return false
      if (/^【已结】/.test(line)) return false
      if (/^【复查】/.test(line) && p.followups) return false
      return !(
        /^【需要你】[^｜|]+[｜|]/.test(line) &&
        (decisions.some((d) => d.turn === last.turn) || p.dismissedTurn === last.turn)
      )
    })
    .join('\n')
    .replace(/^\s*【(?:需要你|等待外部|无需你)】\s*/, '')
    .trim()
  const content =
    state?.approvals[0]?.text ||
    p.error ||
    state?.error ||
    last?.progress ||
    (!state?.running && result) ||
    (last?.objective && '原目标 · ' + last.objective) ||
    (!last?.result && last?.request) ||
    state?.task ||
    (last?.result ? '' : '尚无可显示的进展')
  let note = statusName(state?.status) || last?.state
  if (limited) note = statusName(kind) + '，已停止'
  else if (kind === 'interrupted') note = '打开项目可继续原目标'
  else if (kind === 'external') note = '仅观察，执行与等待状态未知'
  else if (state?.running) note = 'PMC 托管'
  else if (blocked) note = '原目标遇到阻塞'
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
        <span class={attention || limited ? 'tag attention' : 'tag'}>{label}</span>
      </div>
      {decisions.map((d) => (
        <div key={d.topic} class="decision">
          <Copy value={d.topic + ' · ' + d.reason} />
        </div>
      ))}
      {recoveryIssue && <p class="decision">{recoveryNote}</p>}
      {content && <Copy value={content} />}
      {kind === 'waiting' && !waiting.length && !scheduled.length && !p.checkpoint && (
        <small>未记录这项等待的唤醒条件</small>
      )}
      <LatestDelivery last={last} />
      {last?.next && (
        <div class="next">
          <Copy value={'下一步 · ' + last.next} />
        </div>
      )}
      {waiting.map((w) => (
        <div key={w.topic} class="waiting">
          <Copy value={'等待外部 · ' + w.topic + ' · ' + w.reason} />
          <small>{w.source}</small>
        </div>
      ))}
      {scheduled
        .filter((d) => !d.sent || d.marker)
        .map((d) => (
          <p key={d.topic} class="meta">
            {d.topic} · {d.status} · {when(d.at)}
          </p>
        ))}
      {p.checkpoint && (
        <p class="meta">
          {p.checkpoint.status} · {when(p.checkpoint.at)}
        </p>
      )}
      {!!p.reviews?.length && (
        <small>
          跟进 {p.reviews.length} 个评审 · {[...new Set(p.reviews.map((w) => w.status))].join('、')}
        </small>
      )}
      <div class="row">
        <small>{[note, stamp].filter(Boolean).join(' · ')}</small>
        <ThreadLink thread={p.id} />
      </div>
    </article>
  )
}

export function Overview({
  projects,
  select,
  review
}: {
  projects: ProjectView[]
  select: Select
  review: () => void
}) {
  const [filter, setFilter] = useState('全部')
  const rows = projects.map((p) => ({ project: p, ...describe(p) }))
  rows.sort((a, b) => Number(b.attention) - Number(a.attention))
  const groups: Record<string, typeof rows> = {
    全部: rows,
    需要你: rows.filter((r) => r.attention),
    等待外部: rows.filter((r) => r.waiting.length || r.kind === 'waiting'),
    待查看: rows.filter((r) => ['unmarked', 'external', 'missing', 'error'].includes(r.kind))
  }
  return (
    <div id="overview">
      <div class="row">
        <h1>工作台</h1>
        <button id="outcomes" onClick={review}>
          交付回顾 ↗
        </button>
      </div>
      <div id="counts" class="row tabs">
        {Object.entries(groups).map(([name, items]) => (
          <button key={name} aria-pressed={name === filter} onClick={() => setFilter(name)}>
            {name} <span>{items.length}</span>
          </button>
        ))}
      </div>
      <Priority />
      <div id="cards">
        {!groups[filter].length && <p class="meta">当前没有符合条件的项目。</p>}
        {groups[filter].map(({ project }) => (
          <Card key={project.id} project={project} select={select} />
        ))}
      </div>
    </div>
  )
}
