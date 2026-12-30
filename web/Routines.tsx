import { useLayoutEffect, useRef, useState } from 'react'
import {
  ArrowUpRight,
  ChevronRight,
  ListFilter,
  Pause,
  Play,
  Plus,
  Repeat2,
  Search,
  SkipForward,
} from 'lucide-react'
import type { ReplayItem as Item, TimelineRow } from '../src/engine.mjs'
import type { Routine, RoutineState } from '../src/routines.mjs'
import type { Data } from './app.js'
import { ProjectIcon, stamp } from './Desk.js'

type Group = 'current' | 'attention' | 'missing' | 'paused' | 'finished'
const groups: Record<Group, string> = {
  current: '当前',
  attention: '跟进缺口',
  missing: '未见下轮',
  paused: '已暂停',
  finished: '已结束',
}
function matches(r: Routine, group: Group) {
  return group === 'current' ? !r.finished : r[group]
}

function last(r: Routine) {
  const { item: i, run, result, started, queue } = r
  const fact = (text: string, e: TimelineRow, color = '') => [text + ' · ' + stamp(e.at), e.note || '', color]
  if (i.status === 'risk') return ['停止后仍有记录', i.detail, 'issue']
  if (i.stopKind) return [r.finished ? '已停止' : '停止待确认', i.detail]
  if (i.kind === 'task') {
    if (result) return fact('有结果', result)
    if (i.status === 'active' && started) return fact('已接手', started, 'running')
    if (i.status === 'go') return ['未接手', i.owner]
    return [i.detail, i.next, r.attention ? 'issue' : '']
  }
  if (started) return fact('执行中', started, 'running')
  if (queue)
    return fact(
      { queued: '已入队', claimed: '已领取', unknown: '投递未确认', resume_failed: '恢复失败' }[queue.state],
      queue,
    )
  if (i.overduePlan) return ['未收到回执', stamp(i.overduePlan.due) + ' 到期', 'issue']
  if (run)
    return fact(
      run.result === 'failed' ? '执行失败' : run.retryOf ? '重试成功' : '运行成功',
      run,
      run.result === 'failed' ? 'issue' : 'ok',
    )
  if (r.attention) return ['记录不完整', i.detail, 'issue']
  return ['暂无运行回执', '', 'quiet']
}

function when({ item: i, finished, paused }: Routine) {
  if (finished || i.stopKind) return ['—', '']
  const p = i.nextPlan
  const due = p?.due ? stamp(p.due) + ' 前回执' : ''
  const check = i.taskCheck
  const next = p?.startAt
    ? stamp(p.startAt) + ' 启动'
    : due ||
      (i.kind === 'task'
        ? check && !check.delivery
          ? stamp(check.at) + ' 复查'
          : i.status === 'go'
            ? '未确认接手'
            : i.routine?.terms
              ? '按条件跟进'
              : '持续跟进'
        : '未登记下一轮')
  if (paused)
    return [
      i.routine?.pause ? 'PMC 已暂停' : '原端已暂停',
      i.routine?.pause && i.routine.external?.state === 'enabled' ? '原端仍启用' : p ? '原约定 ' + next : '',
    ]
  return [
    next,
    p
      ? p.startAt
        ? due
        : '未约定启动时间'
      : check && !check.delivery && !check.armed
        ? '未启用自动复查'
        : '',
  ]
}

function RoutineLine({ r, data, open }: { r: Routine; data: Data; open: (i: Item) => void }) {
  const { item: i, attention, production, rounds, failed } = r
  const terms = i.routine?.terms
  const [status, detail, color] = last(r)
  const [next, due] = when(r)
  const owner = terms?.source || i.owner
  const cadence = terms?.cadence || (i.kind === 'schedule' ? '未登记周期' : '持续改进')
  return (
    <button className="routine-grid routine-row" data-routine={i.id} onClick={() => open(i)}>
      <span>
        <b title={i.title}>{i.title}</b>
        <small className="routine-project">
          <ProjectIcon data={data} name={i.project} size={12} />
          <span>{i.project}</span>
          {attention && <em title={i.detail}>跟进缺口</em>}
        </small>
      </span>
      <span title={cadence + ' · ' + owner}>
        <span>{cadence}</span>
        <small>{owner}</small>
      </span>
      <span title={[status, detail, i.detail].filter(Boolean).join(' · ')}>
        <span className={color}>{status}</span>
        <small>{detail || (attention ? i.detail : '')}</small>
      </span>
      <span title={[next, due].filter(Boolean).join(' · ')}>
        <span className={r.missing || r.paused ? 'quiet' : ''}>{next}</span>
        <small>{due}</small>
      </span>
      <span title={r.outputs.map((o) => o.note).join(' · ')}>
        <span className={production ? 'linked' : 'quiet'}>{production || '未登记'}</span>
        <small>
          {i.kind === 'schedule'
            ? rounds
              ? rounds + ' 轮回执' + (failed ? ' · ' + failed + ' 轮失败' : '')
              : '无运行回执'
            : '持续委托'}
        </small>
      </span>
      <ChevronRight size={15} />
    </button>
  )
}

type ListProps = {
  data: Data
  rows: Routine[]
  active: boolean
  open: (i: Item) => void
  create: () => void
  project: string
  choose: (project: string) => void
}

export function RoutineList({ data, rows, active, open, create, project, choose }: ListProps) {
  const [group, setGroup] = useState<Group>('current')
  const [query, setQuery] = useState('')
  const root = useRef<HTMLElement>(null)
  const pos = useRef(0)
  useLayoutEffect(() => {
    const el = root.current
    if (!el) return
    el.scrollTop = pos.current
    return () => {
      pos.current = el.scrollTop
    }
  }, [active])
  if (!active) return null
  const filtered = rows.filter(
    ({ item, outputs }) =>
      (!project || item.project === project) &&
      [
        item.title,
        item.id,
        item.project,
        item.owner,
        item.routine?.terms?.source,
        item.routine?.terms?.cadence,
        ...outputs.map((o) => o.note),
      ]
        .join(' ')
        .toLowerCase()
        .includes(query.trim().toLowerCase()),
  )
  const selected = filtered.filter((r) => matches(r, group))
  const current = rows.filter((r) => !r.finished)
  const reset = () => {
    choose('')
    setGroup('current')
    setQuery('')
  }
  return (
    <main className="desk scroll routines" ref={root}>
      <div className="workspace">
        <div className="desk-heading">
          <div className="title">
            <h1>长期委托</h1>
            <b className="total">{current.length}</b>
            <small>
              覆盖 {new Set(current.map((r) => r.item.project)).size} 个项目 · 含{' '}
              {current.filter((r) => r.paused).length} 项暂停
            </small>
          </div>
          <div className="queue-tools">
            <label className="routine-scope">
              <ListFilter size={15} />
              <select
                aria-label="按项目筛选长期委托"
                value={project}
                onChange={(e) => choose(e.target.value)}
              >
                <option value="">全部项目</option>
                {data.projects.map((p) => (
                  <option key={p.id} value={p.name}>
                    {p.name}
                  </option>
                ))}
              </select>
            </label>
            <i className="tool-div" />
            <button className="tool" onClick={create}>
              <Plus size={16} />
              {data.projects.length ? '登记委托' : '建立项目'}
            </button>
          </div>
        </div>
        <div className="routine-sticky">
          <div className="subtabs">
            {(Object.keys(groups) as Group[]).map((key) => (
              <button
                className={group === key ? 'now' : ''}
                aria-pressed={group === key}
                key={key}
                onClick={() => setGroup(key)}
              >
                {groups[key]} <small>{filtered.filter((r) => matches(r, key)).length}</small>
              </button>
            ))}
            <label>
              <Search size={15} />
              <input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                type="search"
                aria-label="筛选长期委托"
                placeholder="搜索委托或产出"
              />
            </label>
          </div>
          {!!selected.length && (
            <div className="routine-grid routine-head">
              <span>委托 / 项目</span>
              <span>周期 / 来源</span>
              <span>最近执行</span>
              <span>下次安排</span>
              <span>近 7 天产出</span>
            </div>
          )}
        </div>
        {selected.map((r) => (
          <RoutineLine key={r.item.id} data={data} r={r} open={open} />
        ))}
        {!selected.length && (
          <div className="empty">
            <Repeat2 size={23} />
            <h3>{rows.length ? '该范围内没有匹配的委托' : '还没有登记长期委托'}</h3>
            {rows.length ? (
              <button className="link" onClick={reset}>
                查看全部当前委托
              </button>
            ) : (
              <p>原定时、持续改进和明确按条件触发的工作会汇总到这里。</p>
            )}
          </div>
        )}
        {!!selected.length && (
          <p className="routine-foot">
            按已登记的委托计数。时间按本机时区显示，产出只统计明确关联的工作和链接。
          </p>
        )}
      </div>
    </main>
  )
}

export function TermsFields({
  terms,
  required = true,
}: {
  terms?: RoutineState['terms']
  required?: boolean
}) {
  return (
    <>
      <label>
        周期或触发条件{!required && <small>选填</small>}
        <input
          name="cadence"
          defaultValue={terms?.cadence}
          required={required}
          maxLength={400}
          placeholder="如工作日 18:00，或监控连续两次异常时"
        />
      </label>
      <label>
        执行来源
        <input name="source" defaultValue={terms?.source} maxLength={400} placeholder="如 DSH 原生定时" />
      </label>
    </>
  )
}

type DetailProps = {
  row: Routine
  edit: () => void
  skip: () => void
  toggle: () => void
  disabled: boolean
  open: (i: Item) => void
  data: Data
}
export function RoutineDetails({ row: r, edit, skip, toggle, disabled, open, data }: DetailProps) {
  const { item: i, production, outputs } = r
  const { terms, pause, external } = i.routine || {}
  const live = !r.finished && !i.stopKind
  return (
    <section className="routine-details">
      <div className="between">
        <h4>长期委托</h4>
        {live && (
          <button className="link" onClick={edit} disabled={disabled}>
            调整记录
          </button>
        )}
      </div>
      <p>
        {terms?.cadence || (i.kind === 'task' ? '持续改进' : '未登记周期')} · {terms?.source || i.owner}
      </p>
      {terms?.scope && <p>{terms.scope}</p>}
      {external && (
        <p>
          原端回报　{external.state === 'paused' ? '已暂停' : '已启用'} · {stamp(external.at)}
        </p>
      )}
      {live && (
        <>
          <div className="actions">
            <button className="secondary" onClick={toggle} disabled={disabled}>
              {pause ? <Play size={14} /> : <Pause size={14} />}
              {pause ? '恢复 PMC 派发' : '暂停 PMC 派发'}
            </button>
            {i.nextPlan && (
              <button className="secondary" onClick={skip} disabled={disabled}>
                <SkipForward size={15} />
                跳过下一轮
              </button>
            )}
          </div>
          <small>
            {pause ? 'PMC 已暂停新派发。恢复时不补跑已过期的轮次。' : '暂停仅影响 PMC 后续派发。'}
            外部定时和在途工作仍由原端控制。
          </small>
        </>
      )}
      {(r.run || production || r.rounds > 0) && (
        <div className="routine-recap">
          {r.run && (
            <p>
              上次运行　{r.run.result === 'ok' ? '成功' : '失败'} · {stamp(r.run.at)}
              {r.run.note && ' · ' + r.run.note}
            </p>
          )}
          {i.kind === 'schedule' && r.result?.for && <p>核查记录　{r.result.note}</p>}
          {r.rounds > 0 ? (
            <details>
              <summary>
                近 7 天　{r.rounds} 轮回执 · {production || '未登记产出'}
              </summary>
              {r.recent.map(({ run, retries }) => (
                <p key={run.id}>
                  {stamp(run.at)}　{run.result === 'failed' ? '失败' : '成功'}
                  {retries > 0 && '（重试 ' + retries + ' 次）'}
                  {run.note && ' · ' + run.note}
                </p>
              ))}
              {r.rounds > r.recent.length && <small>这里显示最近 7 轮，完整记录见下方依据与回执。</small>}
            </details>
          ) : (
            <p>近 7 天　{production || '未登记产出'}</p>
          )}
          {outputs.map((o) => {
            const target = o.item && data.items.find((w) => w.id === o.item)
            return target ? (
              <button className="link" key={o.id} onClick={() => open(target)}>
                {o.note}
                <ChevronRight size={14} />
              </button>
            ) : (
              <a className="proofLink" key={o.id} href={o.evidenceUrl} target="_blank" rel="noreferrer">
                {o.note} <ArrowUpRight size={13} />
              </a>
            )
          })}
        </div>
      )}
    </section>
  )
}
