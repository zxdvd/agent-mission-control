import { Fragment, useEffect, useId, useRef, useState, useSyncExternalStore } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { api, APIError, Icon, listAll, PageHeader, State, useApp, useData, write } from './shared'
import type { Row } from './shared'
import { applicabilityLabel, observedApplicability, artifactRef, platformName, DeliveryLabel, Freshness, ReviewNext, deploymentVerdicts, verificationVerdicts, optionLabel } from './delivery-ui'
import type { Artifact, Verification } from './delivery-ui'
import { isMergeWait, mergeFollowupPending, Pagination, queueLabels, requestID, RunTag, runDuration, runRole, runTitle, scheduleTitle, useList, whenDue } from './operations-ui'
import { executionReportLabel, managedWorkLabel, noPendingQuestion, recordedWaitCondition, retainedInputLabel, unknownWaitCondition, workDisplayName, workLifecycleLabels, workLifecycleSources, workNextStepText } from './work-continuation'
import type { WorkNextStep } from './work-continuation'
import { workBackgroundPreview, workPreviewLine, workPreviewText } from './overview-results'
import { RichText, safeExternal } from './RichText'
import { ProjectWorkGroups } from './ProjectWorkGroups'
import { WorkInstruction } from './WorkInstruction'
import './planning.css'

type Page = { items: Row[]; next_cursor?: string }
type DetailProps = { id: string }
type Label = { title: string; icon: string; color?: string }
type Choices = Record<string, Label>

const workStates: Choices = {
  open: { title: '开放', icon: 'progress', color: 'blue' },
  done: { title: '已完成', icon: 'checkcircle', color: 'green' },
  paused: { title: '暂停', icon: 'pause', color: 'amber' },
  backlog: { title: '候选', icon: 'circle' },
  cancelled: { title: '已取消', icon: 'x' },
}
const operations: Choices = {
  reconcile: { title: '待核对', icon: 'alert', color: 'amber' },
  queued: { title: '待执行', icon: 'clock', color: 'amber' },
  running: { title: '执行中', icon: 'play', color: 'blue' },
  waiting: { title: '等待', icon: 'clock' },
  other: { title: '待安排', icon: 'circle' },
}
const operationalStatuses: Choices = { ...operations, parked: { ...operations.waiting, title: retainedInputLabel } }
const missionKinds: Choices = {
  goal: { title: '长期目标', icon: 'target' },
  project: { title: '项目', icon: 'box' },
  service: { title: '持续服务', icon: 'shield' },
}
const missionStates: Choices = { open: workStates.open, active: { title: '推进中', icon: 'play', color: 'blue' }, paused: workStates.paused, done: workStates.done, cancelled: workStates.cancelled }
const planStates: Choices = {
  active: { title: '进行中', icon: 'play', color: 'blue' },
  draft: { title: '草稿', icon: 'file' },
  closed: { title: '已结束', icon: 'checkcircle', color: 'green' },
  archived: { title: '已归档', icon: 'box' },
}
const entryStates: Choices = {
  committed: { title: '已承诺', icon: 'progress', color: 'blue' },
  candidate: workStates.backlog,
  deferred: { title: '已延后', icon: 'clock', color: 'amber' },
  carried_over: { title: '跨期接续', icon: 'arrow' },
  done: workStates.done,
}
const windows = [['week', '本周'], ['month', '本月'], ['half', '未来半年'], ['history', '全部计划']] as const
const relations = { produces: '工作产出', related: '相关成果', reference: '参考', covers: '覆盖范围' }
const detailKinds = new Set(['work', 'mission', 'artifact', 'plan', 'run', 'schedule', 'attention', 'verification', 'update'])

const segment = (value: string) => encodeURIComponent(value)
const endpoint = (path: string, params: Record<string, string | undefined>) => {
  const query = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) if (value) query.set(key, value)
  return query.size ? `${path}?${query}` : path
}
function displayDate(value?: string, time = false) {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  return new Intl.DateTimeFormat('zh-CN', time ? { dateStyle: 'short', timeStyle: 'short' } : { dateStyle: 'medium', timeZone: 'UTC' }).format(date)
}
function relative(value?: string) {
  if (!value) return '—'
  const minutes = Math.round((new Date(value).getTime() - Date.now()) / 60000)
  if (!Number.isFinite(minutes)) return value
  if (Math.abs(minutes) < 1) return '刚刚'
  const format = new Intl.RelativeTimeFormat('zh-CN', { numeric: 'auto' })
  if (Math.abs(minutes) < 60) return format.format(minutes, 'minute')
  if (Math.abs(minutes) < 1440) return format.format(Math.round(minutes / 60), 'hour')
  return displayDate(value)
}
function list(path: string, signal: AbortSignal) { return api<Page>(path, { signal }) }
function StateTag({ value, options }: { value: string; options: Choices }) {
  const item = options[value] ?? { title: value || '未知' }
  return <span className={`tag ${item.color ?? ''}`}>{item.title}</span>
}
function WorkOperationalTag({ work }: { work: Row }) {
  if (work.manual_started_at && work.operational === 'other') return <span className="tag">我已开工</span>
  return <StateTag value={work.operational_reason === 'parked' ? 'parked' : work.operational} options={operationalStatuses} />
}
function TargetLink({ kind, id, children }: { kind: string; id: string; children?: ReactNode }) {
  const app = useApp()
  if (!id) return <>—</>
  return detailKinds.has(kind) ? <button className="link planning-target" type="button" onClick={() => app.open(kind, id)}>{children || id}</button> : <>{children || id}</>
}
function useFilters(page: string) {
  const { query, navigate } = useApp()
  return (fields: Record<string, string | undefined>, keepCursor = false) => {
    const updated = new URLSearchParams(query)
    if (!keepCursor) updated.delete('cursor')
    for (const [name, value] of Object.entries(fields)) {
      if (value) updated.set(name, value)
      else updated.delete(name)
    }
    navigate(page, updated)
  }
}
function TabBar({ label, tabs, selected, choose }: { label: string; tabs: readonly (readonly [string, string])[]; selected: string; choose(value: string): void }) {
  return <div className="tabs" role="group" aria-label={label}>
    {tabs.map(([value, name]) => <button type="button" key={value} onClick={() => choose(value)} aria-pressed={selected === value} className={`tab ${selected === value ? 'active' : ''}`}>{name}</button>)}
  </div>
}
function Search({ label, value, submit }: { label: string; value: string; submit(value: string): void }) {
  return <form className="field planning-search" role="search" onSubmit={event => {
    event.preventDefault()
    submit(String(new FormData(event.currentTarget).get('query') ?? '').trim())
  }}>
    <Icon name="search" size="sm" />
    <input key={value} name="query" aria-label={label} type="search" placeholder={label} defaultValue={value} />
    <button type="submit" className="link" aria-label="提交搜索">搜索</button>
  </form>
}
function Pages({ cursor, next, choose }: { cursor: string; next?: string; choose(value: string): void }) {
  if (!cursor && !next) return null
  return <div className="tablefoot">
    {cursor && <button type="button" className="btn" onClick={() => choose('')}>返回首页</button>}
    {next && <button type="button" className="btn" onClick={() => choose(next)}>下一页 <Icon name="chevron" size="sm" /></button>}
  </div>
}
const workTabs = [
  ['all', '全部'], ['open', '开放'], ['unarranged', '待安排'],
  ...Object.entries(operations).map(([key, item]) => [`op:${key}`, key === 'other' ? '其他' : item.title] as const),
  ['done', '已完成'], ['paused', '暂停'], ['backlog', '候选'], ['cancelled', '已取消'],
] as const

export function Work() {
  const { query, open } = useApp()
  const choose = useFilters('work')
  const status = query.get('status') ?? ''
  const unarranged = query.get('unarranged') === 'true'
  const operation = unarranged ? '' : query.get('operational') ?? ''
  const cursor = query.get('cursor') ?? ''
  const search = query.get('q') ?? ''
  const mission = query.get('mission_id') ?? ''
  const path = endpoint('/work', { unarranged: unarranged ? 'true' : undefined, status: operation ? 'open' : status,
    operational: operation, q: search, mission_id: mission, cursor, limit: '40' })
  const loadingWork = useData(path, signal => list(path, signal))
  const missions = useData('work-mission-labels', signal => listAll('/missions?view=summary', signal))
  const missionTitles = new Map(missions.data?.map(item => [item.id, item.title]))
  const items = loadingWork.data?.items ?? []
  const selected = unarranged ? 'unarranged' : operation ? `op:${operation}` : status || 'all'
  function chooseTab(value: string) {
    if (value === 'unarranged') choose({ unarranged: 'true', status: '', operational: '' })
    else if (value.startsWith('op:')) choose({ unarranged: '', status: 'open', operational: value.slice(3) })
    else choose({ unarranged: '', status: value === 'all' ? '' : value, operational: '' })
  }
  const error = loadingWork.error
  const loading = loadingWork.loading
  return <>
    <PageHeader title="工作事项" subtitle="跟进责任、执行状态与实际交付。" />
    <TabBar label="工作状态" selected={selected} tabs={workTabs} choose={chooseTab} />
    <div className="toolbar planning-toolbar">
      <Search label="搜索工作事项" value={search} submit={value => choose({ q: value })} />
      <select className="details-field planning-filter" aria-label="筛选所属项目、目标或服务" value={mission} onChange={event => choose({ mission_id: event.target.value })}>
        <option value="">全部项目、目标与服务</option>
        {mission && !missionTitles.has(mission) && <option value={mission}>{mission}</option>}
        {missions.data?.map(item => <option key={item.id} value={item.id}>{item.title}</option>)}
      </select>
      <span className="grow" />
      {loadingWork.data && !error && <span className="tiny muted">{cursor || loadingWork.data.next_cursor ? '本页 ' : ''}{items.length} 项工作</span>}
    </div>
    <div className="panel worklist">
      <State error={error} loading={loading && items.length === 0} empty={!items.length && '暂无匹配的工作'} retry={loadingWork.reload} />
      {Object.entries(workStates).map(([group, item]) => {
        const rows = items.filter(work => work.status === group)
        return rows.length ? <Fragment key={group}>
          <div className="group-label"><Icon name={item.icon} size="sm" />{item.title}<span className="faint num">{rows.length}</span></div>
          {rows.map(work => {
            const next = group === 'open' && work.next_step ? workNextStepText(work.next_step) : ''
            const handoff = !next && group !== 'done' && group !== 'cancelled' && workPreviewLine(work.continuation_md)
            const blocker = group === 'open' && work.health === 'blocked' && workPreviewLine(work.health_reason)
            const fact = (group === 'cancelled' && workPreviewLine(work.cancel_reason)) || workPreviewLine(work.latest_update) ||
              (!blocker && !next && !handoff && (workPreviewLine(work.phase) || (work.next_due_at && '下次安排 · ' + displayDate(work.next_due_at, true))))
            const showOperation = group === 'open' && work.operational && (work.operational !== 'other' || work.manual_started_at || unarranged || work.operational_reason === 'parked')
            return <button key={work.id} type="button" className="work-row planning-button-row" onClick={() => open('work', work.id)}>
              <span className={`status-icon ${item.color ?? ''}`}><Icon name={item.icon} /></span>
              <span className="planning-row-primary">
                <span className="row planning-wrap"><strong className="work-name">{workDisplayName(workPreviewLine(work.title), '工作事项')}</strong>
                  {showOperation ? <WorkOperationalTag work={work} /> : <StateTag value={group} options={workStates} />}
                  {group === 'open' && work.health === 'blocked' && <span className="tag amber">受阻</span>}
                </span>
                {blocker && <span className="work-list-summary">{blocker}</span>}
                {fact && fact !== blocker && <span className="work-list-summary">{fact}</span>}
                {next && next !== blocker && next !== fact && <span className="work-list-summary">下一步 · {next}</span>}
                {handoff && handoff !== blocker && handoff !== fact && <span className="work-list-summary">上次交接 · {handoff}</span>}
                <span className="meta">{missionTitles.get(work.mission_id)}
                  {work.created_at && <time dateTime={work.created_at}>创建于 {displayDate(work.created_at)}</time>}
                </span>
              </span>
              <Icon name="chevron" size="sm" />
            </button>
          })}
        </Fragment> : null
      })}
      <Pages cursor={cursor} next={loadingWork.data?.next_cursor} choose={value => choose({ cursor: value }, true)} />
    </div>
  </>
}

export function Missions() {
  const { query, open } = useApp()
  const choose = useFilters('missions')
  const cursor = query.get('cursor') ?? '', kind = query.get('kind') ?? '', search = query.get('q') ?? ''
  const planID = query.get('plan_id') ?? ''
  const path = endpoint('/missions', { q: search, kind, status: query.get('status') ?? '', plan_id: planID, cursor, include_work_counts: 'true' })
  const missions = useData(path, signal => list(path, signal))
  return <>
    <PageHeader title="目标与项目" subtitle={planID ? '该计划关联的项目、目标和持续服务。' : '项目、长期目标和持续服务。'} />
    <div className="toolbar planning-toolbar">
      <Search label="搜索目标与项目" value={search} submit={value => choose({ q: value })} />
      <select className="details-field planning-filter" aria-label="筛选目标类型" value={kind} onChange={event => choose({ kind: event.target.value })}>
        <option value="">全部类型</option><Options values={missionKinds} />
      </select>
      {planID && <button className="link" type="button" onClick={() => choose({ plan_id: '' })}>清除关联计划筛选</button>}
    </div>
    <State loading={missions.loading && !missions.data} error={missions.error}
      empty={missions.data?.items.length === 0 && (planID ? '暂无符合条件的关联目标' : '暂无目标或项目')} retry={missions.reload} />
    <div className="mission-list">{missions.data?.items.map(mission => {
      const category = missionKinds[mission.kind]
      return <button key={mission.id} type="button" className="panel mission-row planning-button-row" onClick={() => open('mission', mission.id)}>
        <span className="mission-symbol"><Icon name={category?.icon ?? 'target'} /></span>
        <span className="grow planning-row-primary">
          <span className="row planning-wrap"><strong className="planning-heading">{mission.title}</strong><StateTag value={mission.kind} options={missionKinds} /></span>
          {mission.objective && <span className="planning-mission-description">{mission.objective}</span>}
          <span className="mission-footer">
            {Number.isInteger(mission.open_work_count) && <span><Icon name="list" size="sm" /> {mission.open_work_count} 项开放责任</span>}
            {Number.isInteger(mission.done_work_count) && <span><Icon name="checkcircle" size="sm" /> {mission.done_work_count} 项已完成</span>}
            {mission.target_date && <span><Icon name="calendar" size="sm" /> {displayDate(mission.target_date)}</span>}
          </span>
          {mission.health && <span className="source-note">{mission.health}</span>}
        </span>
        <span className="mission-aside"><Icon name="chevron" size="sm" /></span>
      </button>
    })}</div>
    <Pages cursor={cursor} next={missions.data?.next_cursor} choose={value => choose({ cursor: value }, true)} />
  </>
}

function PlanWindowTag({ plan }: { plan: Row }) {
  return <span className="eyebrow">{displayDate(plan.period_start)} — {displayDate(plan.period_end)}</span>
}
function PlanEntryRow({ entry, index, planID, edit }: { entry: Row; index: number; planID: string; edit?: () => void }) {
  const { open } = useApp()
  const canOpen = detailKinds.has(entry.target_type) && entry.target_id
  const title = entry.title || entry.target_id
  const order = entry.focus_order > 0 ? entry.focus_order : index + 1
  return <div className="plan-row planning-plan-row">
    <div className="plan-index" aria-label={`重点顺序 ${order}`}>{String(order).padStart(2, '0')}</div>
    <div className="grow">
      <div className="row space planning-wrap">
        <button type="button" className="planning-entry-title" onClick={() => {
          if (edit) edit()
          else if (canOpen) open(entry.target_type, entry.target_id)
          else open('plan', planID)
        }}>{title}</button>
        <StateTag value={entry.status} options={entryStates} />
      </div>
      {entry.expected_outcome && <p>{entry.expected_outcome}</p>}
      {entry.reason && <div className="tiny muted">{entry.reason}</div>}
      {edit && canOpen && <TargetLink kind={entry.target_type} id={entry.target_id}>打开关联对象</TargetLink>}
    </div>
  </div>
}
export function Plans() {
  const { query, open, navigate } = useApp()
  const selected = query.get('period') ?? 'week'
  const choose = useFilters('plans')
  const cursor = query.get('cursor') ?? ''
  const path = endpoint('/plans', { window: selected, cursor, limit: '15' })
  const all = useData(path, signal => list(path, signal))
  const windowed = selected === 'week' || selected === 'month' || selected === 'half'
  const currentPath = endpoint('/plans', { window: selected, current: 'true', limit: '1' })
  const current = useData(currentPath, signal => list(currentPath, signal), windowed)
  const currentPlan = windowed ? current.data?.items[0] : undefined
  const loadingCurrent = windowed && current.loading && !current.data
  const today = new Date().toISOString().slice(0, 10)
  const filtered = all.data?.items ?? []
  const pageCurrent = windowed ? undefined : filtered.find(plan => plan.status === 'active' && plan.period_start <= today && plan.period_end >= today)
  const active = loadingCurrent ? undefined : currentPlan ?? pageCurrent ?? filtered[0]
  const rest = filtered.filter(plan => plan.id !== active?.id)
  const plan = useData(`rolling-detail:${active?.id ?? ''}`, async signal => active ? api(`/plans/${segment(active.id)}?include_related_missions=true`, { signal }) : undefined)
  const activity = useData('plan-activity', signal => list('/activity?category=planning&order=desc&limit=5', signal))
  const entries: Row[] = plan.data?.entries ?? []
  const missions: Row[] = plan.data?.related_missions ?? []
  return <>
    <PageHeader title="滚动规划" subtitle="按实际结果安排近期重点、阶段成果和长期方向。">
      <button type="button" className="btn optional" onClick={() => navigate('activity', new URLSearchParams({ tab: 'operations', category: 'planning' }))}><Icon name="activity" />查看动态</button>
    </PageHeader>
    <TabBar label="计划时间范围" selected={selected} tabs={windows} choose={period => choose({ period })} />
    <State error={plan.error} retry={plan.reload} />
    <div className="plans-layout">
      <div className="stack planning-plan-stack">
        <div className="panel">
          {windowed && current.error && <State error={current.error} retry={current.reload} />}
          <State loading={loadingCurrent || (all.loading && !active)} error={all.error}
            empty={!active && !(windowed && current.error) && '这个时间范围暂无计划'} retry={all.reload} />
          {active && <>
            <div className="plan-title">
              {currentPlan && <div className="eyebrow">当前计划</div>}
              <PlanWindowTag plan={active} />
              <div className="row space planning-wrap"><h2>{active.title || '计划'}</h2><button type="button" className="link" onClick={() => open('plan', active.id)}>查看计划 <Icon name="chevron" size="sm" /></button></div>
              {active.summary_md && <RichText value={active.summary_md} />}
              {active.expected_outcomes && <div className="source-note">{active.expected_outcomes}</div>}
            </div>
            <State loading={plan.loading && !plan.data} empty={!plan.error && plan.data && !entries.length && '暂无计划条目'} />
            {entries.map((entry, index) => <PlanEntryRow key={entry.id} entry={entry} index={index} planID={active.id} />)}
            {plan.data?.entries_next_cursor && <div className="tablefoot"><button type="button" className="link" onClick={() => open('plan', active.id)}>查看全部条目</button></div>}
          </>}
        </div>
        {(rest.length > 0 || cursor || all.data?.next_cursor) && <div className="panel">
          {rest.map(item => <button key={item.id} type="button" className="panel-row row planning-button-row" onClick={() => open('plan', item.id)}>
            <Icon name="calendar" /><span className="grow planning-row-primary"><strong>{item.title || '计划'}</strong><PlanWindowTag plan={item} /></span><StateTag value={item.status} options={planStates} /><Icon name="chevron" size="sm" />
          </button>)}
          <Pages cursor={cursor} next={all.data?.next_cursor} choose={value => choose({ cursor: value }, true)} />
        </div>}
      </div>
      <div className="stack planning-plan-stack">
        <div className="panel">
          <div className="panel-head"><h3>计划调整</h3><Icon name="calendar" size="sm" /></div>
          <State loading={activity.loading && !activity.data} error={activity.error} empty={activity.data?.items.length === 0 && '暂无计划调整'} retry={activity.reload} />
          {activity.data?.items.map(item => <button type="button" key={item.id} className="panel-row planning-button-row"
            disabled={!item.plan_id} onClick={() => open('plan', item.plan_id)}>
            <strong className="small">{item.summary}</strong><span className="block tiny muted">{displayDate(item.created_at, true)}</span>
          </button>)}
        </div>
        <div className="panel">
          <div className="panel-head"><h3>关联目标</h3>{active && <button type="button" className="link" onClick={() => navigate('missions', new URLSearchParams({ plan_id: active.id }))}>全部</button>}</div>
          <State loading={Boolean(active) && plan.loading && !plan.data} empty={!plan.error && !missions.length && '暂无关联目标'} />
          {missions.map(item => <button type="button" key={item.id} className="panel-row row planning-button-row" onClick={() => open('mission', item.id)}>
            <Icon name={missionKinds[item.kind]?.icon ?? 'target'} size="sm" /><span className="grow">{item.title}</span><Icon name="chevron" size="sm" />
          </button>)}
          {plan.data?.related_missions_has_more && <div className="tablefoot"><span>显示前 {missions.length} 项</span></div>}
        </div>
      </div>
    </div>
  </>
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return <section className="drawer-section"><h3>{title}</h3>{children}</section>
}
function Facts({ values }: { values: [string, ReactNode][] }) {
  return <dl className="drawer-facts">{values.map(([label, value]) => <Fragment key={label}><dt>{label}</dt><dd>{value || '—'}</dd></Fragment>)}</dl>
}
function Options({ values }: { values: Choices }) { return <>{Object.entries(values).map(([id, item]) => <option key={id} value={id}>{item.title}</option>)}</> }
function Field({ label, children }: { label: string; children: ReactNode }) { return <label className="planning-form-row"><span>{label}</span>{children}</label> }
function Input({ label, name, value, type = 'text', required = false, placeholder }: { label: string; name: string; value?: string | number | null; type?: string; required?: boolean; placeholder?: string }) {
  return <Field label={label}><input name={name} defaultValue={value ?? ''} type={type} required={required} placeholder={placeholder} /></Field>
}
function TextArea({ label, name, value }: { label: string; name: string; value?: string }) {
  return <Field label={label}><textarea name={name} defaultValue={value ?? ''} rows={3} /></Field>
}
function Select({ label, name, value, children }: { label: string; name: string; value?: string; children: ReactNode }) {
  return <Field label={label}><select name={name} defaultValue={value ?? ''}>{children}</select></Field>
}

function useMutation({ showServerConflict = false } = {}) {
  const { notify, refresh } = useApp()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const lock = useRef(false)
  async function mutate<T>(action: () => Promise<T>, message: string | ((value: T) => string), success?: (value: T) => void) {
    if (lock.current) return
    lock.current = true
    setBusy(true)
    setError('')
    try {
      const value = await action()
      notify(typeof message === 'function' ? message(value) : message)
      refresh()
      success?.(value)
    } catch (failure) {
      setError(!showServerConflict && failure instanceof APIError && failure.status === 409
        ? '记录已由其他会话修改。请读取最新内容、核对变更后再保存。'
        : failure instanceof Error ? failure.message : '保存失败')
    } finally {
      lock.current = false
      setBusy(false)
    }
  }
  return { busy, error, mutate }
}
const numeric = new Set(['priority_int', 'focus_order'])
function payload(data: FormData, current?: Row) {
  const result: Row = {}
  for (const [name, value] of data.entries()) {
    const key = name === 'priority_int' ? 'priority' : name
    const normalized = numeric.has(name) ? Number(value) : value
    const original = current?.[key] ?? (numeric.has(name) ? 0 : '')
    if (current ? original !== normalized : normalized !== '') result[key] = normalized
  }
  if (current) result.expected_revision = current.revision
  return result
}
function RecordForm({ path, original, label, cancel, saved, children, reload }: {
  path: string; original?: Row; label: string; cancel(): void; saved?(row: Row): void; children: ReactNode; reload?(): void
}) {
  const mutation = useMutation()
  const [baseline] = useState(original)
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const fields = payload(new FormData(event.currentTarget), baseline)
    void mutation.mutate(() => write(baseline ? 'PATCH' : 'POST', path, fields), baseline ? '已保存修改' : '已创建记录', saved)
  }
  return <form className="planning-form" onSubmit={submit}>
    <fieldset disabled={mutation.busy} className="planning-form-fields">{children}</fieldset>
    <State error={mutation.error} retry={mutation.error.startsWith('记录已') ? reload : undefined} />
    <div className="modal-actions">
      <button type="button" className="btn" onClick={cancel}>取消</button>
      <button className="btn primary" type="submit" disabled={mutation.busy}>{mutation.busy ? '正在保存…' : label}</button>
    </div>
  </form>
}
const workMissionLabel = '所属项目、目标或服务'

function MissionChooser({ value, exclude, label = workMissionLabel, name = 'mission_id' }: { value?: string; exclude?: string; label?: string; name?: string }) {
  const data = useData('editable-missions', signal => listAll('/missions?view=summary', signal))
  const items = data.data?.filter(item => item.id !== exclude) ?? []
  const [selection, setSelection] = useState(value ?? '')
  return <>
    <Field label={label}><select name={name} value={selection} onChange={event => setSelection(event.target.value)}>
      <option value="">未关联</option>
      {selection && !items.some(item => item.id === selection) && <option value={selection}>{selection}</option>}
      {items.map(item => <option key={item.id} value={item.id}>{item.title}</option>)}
    </select></Field>
    {data.error && <State error={data.error} retry={data.reload} />}
  </>
}
function WorkFields({ work, mission }: { work?: Row; mission?: string }) {
  return <>
    <Input label="工作标题" name="title" value={work?.title} required placeholder="描述需要落实的责任" />
    <TextArea label="预期结果" name="outcome" value={work?.outcome} />
    <MissionChooser value={work?.mission_id ?? mission} />
    {work && <>
      <div className="planning-fields-inline">
        <Select label="业务状态" name="status" value={work.status}><Options values={workStates} /></Select>
        <Input label="当前阶段" name="phase" value={work.phase} />
        <Input label="优先级" name="priority" value={work.priority} />
      </div>
      <Input label="上级工作 ID" name="parent_id" value={work.parent_id} />
      <Input label="执行配置" name="runtime_binding" value={work.runtime_binding} />
      <TextArea label="背景" name="context_md" value={work.context_md} />
      <TextArea label="验收说明" name="acceptance_md" value={work.acceptance_md} />
      <TextArea label="接续摘要" name="continuation_md" value={work.continuation_md} />
      <Input label="健康判断" name="health" value={work.health} />
      <TextArea label="判断依据" name="health_reason" value={work.health_reason} />
      <Input label="取消原因" name="cancel_reason" value={work.cancel_reason} />
    </>}
  </>
}
function MissionFields({ mission }: { mission?: Row }) {
  const [kind, setKind] = useState(mission?.kind ?? 'project')
  const [directory, setDirectory] = useState(mission?.default_cwd ?? '')
  return <>
    <Input label="名称" name="title" value={mission?.title} required />
    <Field label="类型"><select name="kind" value={kind} onChange={event => setKind(event.target.value)}><Options values={missionKinds} /></select></Field>
    {kind === 'project' ? <>
      <Select label="主动跟进" name="followup_mode" value={mission?.followup_mode ?? 'off'}><option value="off">关闭</option><option value="draft">自动准备工作草稿</option></Select>
      <p className="source-note">服务会把本项目尚无安排的工作材料交给已配置的 Manager 模型，生成草稿和下一步，存回原工作。项目暂停或服务处于手动模式时暂停跟进。</p>
      <Field label="项目默认目录"><input name="default_cwd" value={directory} onChange={event => setDirectory(event.target.value)}
        placeholder="/path/to/project" autoComplete="off" aria-describedby="project-default-directory-help" /></Field>
      <p className="source-note" id="project-default-directory-help">可留空。填写时使用执行主机上的绝对路径。</p>
    </> : mission?.default_cwd && <>
      <input type="hidden" name="default_cwd" value="" />
      <p className="source-note">切换类型后将清除项目默认目录。</p>
    </>}
    {kind !== 'project' && mission?.followup_mode === 'draft' && <input type="hidden" name="followup_mode" value="off" />}
    <TextArea label="目标" name="objective" value={mission?.objective} />
    <TextArea label="成功标准" name="success_criteria" value={mission?.success_criteria} />
    <TextArea label="背景" name="context_md" value={mission?.context_md} />
    <MissionChooser label="上级项目、目标或服务" name="parent_id" value={mission?.parent_id} exclude={mission?.id} />
    <div className="planning-fields-inline">
      <Select label="状态" name="status" value={mission?.status ?? 'open'}><Options values={missionStates} /></Select>
      <Input label="优先级" name="priority_int" value={mission?.priority} type="number" />
      <Input label="目标时间" name="target_date" value={mission?.target_date} type="date" />
    </div>
    {mission && <>
      <Input label="价值" name="value" value={mission.value} />
      <Input label="健康判断" name="health" value={mission.health} />
    </>}
  </>
}
function periodDates(scope: string) {
  const today = new Date()
  const start = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate()))
  const end = new Date(start)
  if (scope === 'week') {
    start.setUTCDate(start.getUTCDate() - (start.getUTCDay() + 6) % 7)
    end.setTime(start.getTime() + 6 * 86400000)
  } else {
    start.setUTCDate(1)
    end.setUTCMonth(start.getUTCMonth() + (scope === 'half' ? 6 : 1), 0)
  }
  return { start: start.toISOString().slice(0, 10), end: end.toISOString().slice(0, 10) }
}
function PlanFields({ plan, scope = 'week' }: { plan?: Row; scope?: string }) {
  const dates = periodDates(scope)
  return <>
    <Input label="计划名称" name="title" value={plan?.title} />
    <Field label="时间范围"><input name="scope" defaultValue={plan?.scope ?? scope} list="planning-window-options" /></Field>
    <datalist id="planning-window-options">{windows.filter(([key]) => key !== 'history').map(([key, title]) => <option key={key} value={key} label={title} />)}</datalist>
    <div className="planning-fields-inline">
      <Input label="开始日期" name="period_start" type="date" value={plan?.period_start ?? dates.start} required />
      <Input label="结束日期" name="period_end" type="date" value={plan?.period_end ?? dates.end} required />
    </div>
    <TextArea label="计划说明" name="summary_md" value={plan?.summary_md} />
    <TextArea label="预期成果" name="expected_outcomes" value={plan?.expected_outcomes} />
    <Select label="状态" name="status" value={plan?.status ?? 'active'}><Options values={planStates} /></Select>
    <TextArea label="调整原因" name="reason" value={plan?.reason} />
  </>
}
function useCreate(kind: string) {
  const app = useApp()
  return {
    cancel: app.close,
    saved: (row: Row) => app.open(kind, row.id),
  }
}
export function WorkCreate() {
  const { query } = useApp()
  return <RecordForm path="/work" label="新建工作" {...useCreate('work')}><WorkFields mission={query.get('mission_id') ?? undefined} /></RecordForm>
}
export function MissionCreate() {
  return <RecordForm path="/missions" label="创建" {...useCreate('mission')}><MissionFields /></RecordForm>
}
export function PlanCreate() {
  const { query } = useApp()
  const period = query.get('period')
  const scope = period === 'month' || period === 'half' ? period : 'week'
  return <RecordForm path="/plans" label="新建计划" {...useCreate('plan')}><PlanFields scope={scope} /></RecordForm>
}

function DrawerButton({ title = '编辑', icon = 'file', onClick }: { title?: string; icon?: string; onClick(): void }) {
  return <button type="button" className="btn" onClick={onClick}><Icon name={icon} size="sm" />{title}</button>
}
function WorkItemLink({ item }: { item: Row }) {
  const { open } = useApp()
  const state = workStates[item.status]
  return <button type="button" className="panel-row row planning-button-row" onClick={() => open('work', item.id)}>
    <Icon name={state?.icon ?? 'list'} />
    <span className="grow planning-row-primary"><strong>{item.title}</strong><span className="block tiny muted">{item.id}{item.phase ? ` · ${item.phase}` : ''}</span></span>
    <StateTag value={item.status} options={workStates} />
  </button>
}
function LinkedRows({ path, label, kind, title, icon }: { path: string; label: string; kind: string; title(row: Row): string; icon: string }) {
  const { open } = useApp()
  const [cursor, setCursor] = useState('')
  const request = endpoint(path.split('?')[0], { ...Object.fromEntries(new URLSearchParams(path.split('?')[1])), cursor })
  const data = useData(request, signal => list(request, signal))
  if (!cursor && data.data?.items.length === 0 && !data.error) return null
  return <Section title={label}>
    <div className="panel">
      <State loading={data.loading && !data.data} error={data.error} empty={data.data?.items.length === 0 && '暂无记录'} retry={data.reload} />
      {data.data?.items.map(item => <button type="button" key={item.id} className="panel-row row planning-button-row" onClick={() => open(kind, item.id)}>
        <Icon name={icon} size="sm" /><span className="grow">{title(item)}</span>{item.status && <span className="tag">{item.status}</span>}<Icon name="chevron" size="sm" />
      </button>)}
      <Pages cursor={cursor} next={data.data?.next_cursor} choose={setCursor} />
    </div>
  </Section>
}
function workArtifactName(link: Row, artifact: Artifact | undefined, pullNumber?: string) {
  const uri = artifact?.uri || link.uri || ''
  const recordedRef = artifact && artifactRef(artifact)
  const ref = recordedRef && recordedRef !== artifact?.id ? recordedRef : ''
  const number = ref.startsWith('!') ? 'MR ' + ref : ref || (pullNumber ? 'PR #' + pullNumber : '')
  const title = workDisplayName(artifact?.title || link.title, '')
  if (!title || title === uri) return number || uri || '关联产物'
  if (!number || new RegExp(number + '(?!\\d)').test(title)) return title
  if (ref.startsWith('!') && (title === ref || title.startsWith(ref + ' '))) return 'MR ' + title
  return number + ' · ' + title
}

function shortRevision(revision: string) {
  return /^[a-f0-9]{40,64}$/i.test(revision) ? revision.slice(0, 8) : revision
}

function relationDescription(link: Row) {
  return [relations[link.relation as keyof typeof relations] ?? link.relation, link.note].filter(Boolean).join(' · ')
}

function WorkArtifacts({ work, overview = false, stagePreview }: { work: Row; overview?: boolean; stagePreview: Row[] }) {
  const { open } = useApp()
  const step: WorkNextStep | undefined = work.next_step
  const mutation = useMutation({ showServerConflict: true })
  const mergeRequests = useRef(new Map<string, string>())
  const [add, setAdd] = useState(false)
  const [cursor, setCursor] = useState('')
  const links: Row[] = work.artifacts ?? []
  const linksPath = `/work/${segment(work.id)}/artifacts`
  const factsPath = endpoint('/artifacts', { work_id: work.id, environment: work.delivery?.environment, hidden: 'any', limit: '20', cursor })
  const groups = new Map<string, Row[]>()
  for (const link of links) {
    const group = groups.get(link.artifact_id)
    if (group) group.push(link)
    else groups.set(link.artifact_id, [link])
  }
  const ids = [...groups.keys()]
  const isOutput = (id: string) => groups.get(id)?.some(link => link.relation === 'produces' || link.relation === 'covers')
  const priority = [step?.artifact_id, ...stagePreview.map(f => f.target)].filter((id): id is string => Boolean(id && groups.has(id)))
  const preview = overview ? [...new Set([...priority, ...ids.filter(isOutput), ...ids])].slice(0, 3) : []
  const previewKey = JSON.stringify([work.id, work.delivery?.environment, preview])
  const facts = useData<{ items: Artifact[]; next_cursor?: string }>(overview ? previewKey : factsPath, async signal => {
    if (overview) {
      const items = await Promise.all(preview.map(id => api<Artifact>(
        endpoint('/artifacts/' + segment(id), { environment: work.delivery?.environment }), { signal })))
      return { items }
    }
    return api(factsPath, { signal })
  }, links.length > 0)
  const byID = new Map(facts.data?.items.map(artifact => [artifact.id, artifact]))
  const visibleIDs = overview ? preview : facts.data?.items.map(artifact => artifact.id) ?? ids.slice(0, 20)
  const tracked = facts.data?.items.filter(a => !a.hidden && a.management_mode === 'tracked') ?? []
  const hasTrackedMR = tracked.some(a => a.kind === 'gitlab_mr')
  const hasTrackedCR = tracked.some(a => a.kind === 'gerrit_change')
  const canWait = ['open', 'backlog'].includes(work.status)
  const gitlabWaitsPath = endpoint('/schedules', { target_kind: 'work', target: work.id, timing_kind: 'gitlab_merged' })
  const gitlabWaits = useData(gitlabWaitsPath, signal => listAll(gitlabWaitsPath, signal), hasTrackedMR)
  const gerritWaitsPath = endpoint('/schedules', { target_kind: 'work', target: work.id, timing_kind: 'gerrit_merged' })
  const gerritWaits = useData(gerritWaitsPath, signal => listAll(gerritWaitsPath, signal), hasTrackedCR)
  function waitForMerge(artifact: Artifact) {
    const key = work.id + '/' + artifact.id
    const id = mergeRequests.current.get(key) ?? requestID()
    mergeRequests.current.set(key, id)
    const trigger = artifact.kind === 'gerrit_change' ? 'when_gerrit_merged' : 'when_gitlab_merged'
    void mutation.mutate(() => write<Row>('POST', '/schedules', { target_kind: 'work', target: work.id, [trigger]: artifact.id, request_id: id }),
      saved => saved.state === 'completed' ? whenDue(saved) : '已安排合入后核对',
      saved => { mergeRequests.current.delete(key); open('schedule', saved.id) })
  }
  function addLink(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    const id = String(fields.get('id') ?? '').trim()
    void mutation.mutate(() => write('POST', `${linksPath}/${segment(id)}`, { relation: fields.get('relation'), note: fields.get('note') }), '已关联产物', () => setAdd(false))
  }
  const lifecycle = step && <span className="small muted">交接后记录：{workLifecycleLabels[step.kind]} · {workLifecycleSources[step.source]} · <time dateTime={step.recorded_at}>{displayDate(step.recorded_at, true)}</time></span>
  if (overview && !links.length && !step) return null
  return <Section title="关联产物">
    {step && !groups.has(step.artifact_id) && <div className="panel-row">
      <TargetLink kind="artifact" id={step.artifact_id}>{workDisplayName(step.artifact_title, '接续产物')}</TargetLink> · {lifecycle}
    </div>}
    {links.length ? <div className={overview ? 'panel' : 'work-evidence-list'}>
      <State loading={facts.loading && !facts.data} error={facts.error} retry={facts.reload} empty={facts.data && !visibleIDs.length && '本页暂无产物'} />
      {visibleIDs.map(id => {
        const relationships = groups.get(id)
        if (!relationships) return null
        const link = relationships[0]
        const artifact = byID.get(link.artifact_id)
        const href = safeExternal(artifact?.uri || link.uri)
        const pullNumber = href ? new URL(href).pathname.match(/^\/[^/]+\/[^/]+\/pull\/(\d+)(?:\/|$)/)?.[1] : undefined
        const kind = artifact?.kind || link.kind
        const reviewHref = kind === 'gitlab_mr' || kind === 'gerrit_change' || pullNumber ? href : undefined
        const name = workArtifactName(link, artifact, pullNumber)
        const merge = artifact?.delivery.merge
        const blocked = artifact?.delivery.review_steps?.some(step =>
          ['merge_conflict', 'rebase_required', 'changes_requested', 'unresolved_discussion', 'ci_failed'].includes(step))
        const needsReview = ['re_review', 'awaiting_review'].includes(artifact?.delivery.personal_review ?? '')
        const deployment = artifact?.delivery.deployment
        const rowStages = stagePreview.filter(f => f.target === id)
        const change = id === step?.artifact_id ? lifecycle : null
        const showDeployment = deployment && deployment !== 'unconfirmed' && (!overview ||
          !rowStages.some(f => f.kind === 'deployment' && f.target === artifact.id && f.environment === artifact.delivery.environment))

        const waits = artifact?.kind === 'gerrit_change' ? gerritWaits : gitlabWaits
        const artifactWaits = waits.data?.filter(schedule => schedule.timing_spec === link.artifact_id)
        const liveWait = artifactWaits?.find(schedule => schedule.state === 'active' || schedule.state === 'paused')
        const mergeWait = artifactWaits?.find(mergeFollowupPending) ?? liveWait ?? artifactWaits?.find(schedule => schedule.state === 'completed')
        const showWait = artifact && (artifact.kind === 'gitlab_mr' || artifact.kind === 'gerrit_change') && !artifact.hidden && artifact.management_mode === 'tracked'

        const title = reviewHref
          ? <a className="link planning-target" href={reviewHref} target="_blank" rel="noreferrer" title="在新标签页打开原评审">{name} <Icon name="external" size="sm" /></a>
          : <TargetLink kind="artifact" id={id}>{name}</TargetLink>
        const mergeLabel = artifact?.observation_supported && merge && merge !== 'unknown' && <DeliveryLabel artifact={artifact} field="merge" />
        const otherLink = reviewHref ? <TargetLink kind="artifact" id={id}>PMC 记录</TargetLink>
          : href && <a className="external-link" aria-label={`打开原链接 · ${name}`} title="打开原链接" href={href} target="_blank" rel="noreferrer"><Icon name="external" size="sm" /></a>
        const release = showDeployment && artifact && <div className="small">{artifact.delivery.environment} <DeliveryLabel artifact={artifact} field="deployment" /></div>
        const followup = <>
          {showWait && mergeWait && (!overview || mergeWait.state !== 'active') && <TargetLink kind="schedule" id={mergeWait.id}>
            {mergeWait.state === 'active' && mergeWait.timing_kind === 'gitlab_merged' ? '已安排合入后核对' : whenDue(mergeWait)}
          </TargetLink>}
          {!overview && showWait && canWait && !liveWait && artifact.delivery.merge === 'open' && artifact.delivery.freshness === 'fresh' &&
            (artifact.kind === 'gerrit_change' && !artifact.delivery.gerrit_watch_baseline
              ? <div className="source-note">登记合入等待需要 Gerrit Watch 确认当前开放的补丁集。</div>
              : <button className="link" type="button" disabled={mutation.busy || !waits.data} onClick={() => waitForMerge(artifact)}>合入后核对工作</button>)}
        </>
        if (overview) return <div className="panel-row planning-artifact-row" key={id}>
          <div className="row planning-wrap">
            <div className="platform-icon"><Icon name="git" size="sm" /></div>
            <div className="grow">{title}</div>{mergeLabel}{!reviewHref && otherLink}
          </div>
          {change}
          {artifact && (blocked || needsReview) && <ReviewNext artifact={artifact} />}
          {rowStages.map(f => <StageRecord key={f.id} fact={f} showTarget={false} nextID={work.progress.next_evidence_id} preview />)}
          {release}{followup}
        </div>

        const humanEvidenceID = work.progress?.next_owner === 'human' ? work.progress.next_evidence_id : undefined
        const stageAlerts: Row[] = (work.progress?.stages ?? []).filter((fact: Row) => fact.target === id &&
          (['failed', 'withdrawn', 'rolled_back'].includes(fact.verdict) || fact.id === humanEvidenceID))
        const stageShowsRelease = stageAlerts.some(fact => fact.kind === 'deployment' && fact.environment === artifact?.delivery.environment && fact.verdict === deployment)
        return <div className="planning-artifact-row work-evidence-row" key={id}>
          <div className="row planning-wrap">{title}{otherLink}{mergeLabel}
            {artifact && !artifact.observation_supported && <span className="small muted">手工记录</span>}
          </div>
          {change}
          {artifact?.observation_supported && <>
            <div className="work-evidence-source">
              <strong>{platformName(artifact)}</strong><ReviewNext artifact={artifact} />
              {artifact.delivery.freshness === 'fresh'
                ? artifact.observed_at && <time className="tiny muted" dateTime={artifact.observed_at} title={displayDate(artifact.observed_at, true)}>{relative(artifact.observed_at)}确认</time>
                : <Freshness artifact={artifact} />}
            </div>
            <div className="row small"><span>PMC 独立审查</span><DeliveryLabel artifact={artifact} field="verification" /></div>
          </>}
          {!stageShowsRelease && release}
          <div className="work-evidence-actions">
            {followup}
            {relationships.map(relation => <div className="row" key={relation.relation}>
              {(relationships.length > 1 || relation.relation !== 'produces' || relation.note) && <span>{relationDescription(relation)}</span>}
              <button type="button" className="link" aria-label={`移除产物关系 ${name} · ${relations[relation.relation as keyof typeof relations] ?? relation.relation}`} disabled={mutation.busy} onClick={() => {
                const path = endpoint(`${linksPath}/${segment(id)}`, { relation: relation.relation })
                void mutation.mutate(() => write('DELETE', path), '已移除产物关系')
              }}>解除关联</button>
            </div>)}
          </div>
          <VerificationRows target={id} artifact={artifact} stages={stageAlerts} />
        </div>
      })}
      {!overview && <Pages cursor={cursor} next={facts.data?.next_cursor} choose={setCursor} />}
    </div> : null}
    {!overview && !add && <div className="planning-detail-actions"><DrawerButton icon="plus" title="关联现有产物" onClick={() => setAdd(true)} /></div>}
    {add && <form className="planning-form planning-inline-form" onSubmit={addLink}>
      <Input label="产物 ID" name="id" required placeholder="A_…" />
      <Select label="关系" name="relation" value="produces">{Object.entries(relations).map(([key, title]) => <option key={key} value={key}>{title}</option>)}</Select>
      <Input label="备注" name="note" />
      <div className="modal-actions"><button type="button" className="btn" onClick={() => setAdd(false)}>取消</button><button type="submit" className="btn primary" disabled={mutation.busy}>关联产物</button></div>
    </form>}
    <State error={mutation.error} />
    {hasTrackedMR && <State error={gitlabWaits.error} retry={gitlabWaits.reload} />}
    {hasTrackedCR && <State error={gerritWaits.error} retry={gerritWaits.reload} />}
  </Section>
}
function WorkDependencies({ work }: { work: Row }) {
  const mutation = useMutation()
  const [add, setAdd] = useState(false)
  const path = `/work/${segment(work.id)}/dependencies`
  const dependencies: Row[] = work.dependencies ?? []
  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    void mutation.mutate(() => write('POST', path, { target: fields.get('target'), note: fields.get('note') }), '已添加依赖', () => setAdd(false))
  }
  return <Section title="依赖关系">
    {dependencies.length ? <div className="panel">{dependencies.map(dep => {
      const href = safeExternal(dep.target)
      return <div className="panel-row row" key={dep.target}>
        <div className="grow">{href
          ? <a className="link planning-target" href={href} target="_blank" rel="noreferrer">{dep.target} <Icon name="external" size="sm" /></a>
          : <TargetLink kind={dep.target.startsWith('W_') ? 'work' : ''} id={dep.target}>{workDisplayName(dep.target, '查看依赖工作')}</TargetLink>}{dep.note && <div className="tiny muted">{dep.note}</div>}</div>
        <button type="button" className="iconbtn" aria-label={`移除依赖 ${dep.target}`} disabled={mutation.busy} onClick={() => {
          void mutation.mutate(() => write('DELETE', endpoint(path, { target: dep.target })), '已移除依赖')
        }}><Icon name="x" size="sm" /></button>
      </div>
    })}</div> : null}
    {!add ? <div className="planning-detail-actions"><DrawerButton icon="plus" title="添加依赖" onClick={() => setAdd(true)} /></div> :
      <form className="planning-form planning-inline-form" onSubmit={save}>
        <Input label="工作 ID 或链接" name="target" required />
        <Input label="依赖说明" name="note" />
        <div className="modal-actions"><button type="button" className="btn" onClick={() => setAdd(false)}>取消</button><button type="submit" className="btn primary" disabled={mutation.busy}>添加依赖</button></div>
      </form>}
    <State error={mutation.error} />
  </Section>
}

function VerificationRows({ target, artifact, workEvidence = false, stages = [] }: {
  target: string; artifact?: Artifact; workEvidence?: boolean; stages?: Row[]
}) {
  const { open } = useApp()
  const [cursor, setCursor] = useState('')
  const path = endpoint('/verifications', { target, cursor, limit: workEvidence ? undefined : '3' })
  const data = useData(path, signal => api<{ items: Verification[]; next_cursor?: string }>(path, { signal }))
  const records = data.data?.items ?? []
  const extraStages = cursor ? [] : stages.filter(f => !records.some(item => item.id === f.id))
  if (data.data && !records.length && !extraStages.length && !data.error && !cursor) return null
  const rows = <div className="panel">
      <State loading={data.loading && !data.data} error={data.error} retry={data.reload} />
      {extraStages.map(f => <div key={f.id}>
        <StageRecord fact={f} showTarget={false} nextID={f.id} />
        {f.revision && <span className="tiny muted" title={f.revision}>版本 {shortRevision(f.revision)} </span>}
        <span className="tiny muted">{[f.base_revision && '基线 ' + shortRevision(f.base_revision), f.scope].filter(Boolean).join(' · ')}</span>
      </div>)}
      {records.map(item => {
        const stage = stages.find(f => f.id === item.id)
        const revision = item.subject?.revision
        return <button key={item.id} type="button" className="panel-row row planning-button-row" onClick={() => open('verification', item.id)}>
          <Icon name="shield" /><span className="grow planning-row-primary"><strong>{item.summary || '查看验证记录'}</strong>
            {revision && <span className="block tiny muted" title={revision}>版本 {shortRevision(revision)}</span>}
            {stage && <span className="block tiny muted">{[displayDate(stage.recorded_at, true),
              stage.base_revision && '基线 ' + shortRevision(stage.base_revision), stage.scope].filter(Boolean).join(' · ')}</span>}
          </span>
          {!workEvidence && item.verdict && <span className="small">{[item.environment,
            stage ? item.kind === 'deployment' ? '发布记录' : '验收记录' : '记录结论',
            optionLabel(item.kind === 'deployment' ? deploymentVerdicts : verificationVerdicts, item.verdict)].filter(Boolean).join(' · ')}</span>}
          {item.applicability && <span className="tag">{applicabilityLabel(observedApplicability(item, artifact)) || '适用范围待核对'}</span>}
          <Icon name="chevron" size="sm" />
        </button>
      })}
      <Pages cursor={cursor} next={data.data?.next_cursor} choose={setCursor} />
    </div>
  return workEvidence ? <Section title="工作验证记录">{rows}</Section> : rows
}
function WorkHistory({ work }: { work: Row }) {
  const history = useList(endpoint('/activity', { object_id: work.id, limit: '30', order: 'desc' }))
  return <>
    <LinkedRows path={endpoint('/runs', { target_kind: 'work', target: work.id })} label="执行记录" kind="run" icon="terminal" title={run => workDisplayName(run.prompt, '查看执行')} />
    <LinkedRows path={endpoint('/updates', { target_type: 'work', target_id: work.id })} label="进展记录" kind="update" icon="file" title={item => item.summary} />
    {(history.loading || history.error || Boolean(history.data?.items.length) || history.previous) && <Section title="相关动态">
      <div className="panel">
        <State loading={history.loading && !history.data} error={history.error} retry={history.reload} />
        {history.data?.items.map(item => <div className="panel-row" key={item.id}>
          <div className="small">{item.summary}</div><div className="tiny muted">{[item.actor, displayDate(item.created_at, true)].filter(Boolean).join(' · ')}</div>
        </div>)}
        <Pagination previous={history.previous} next={history.next} />
      </div>
    </Section>}
  </>
}
function WorkProgress({ work, onCancel }: { work: Row; onCancel(): void }) {
  const mutation = useMutation()
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const fields = new FormData(event.currentTarget)
    void mutation.mutate(() => write('POST', '/updates', { kind: 'progress', target_type: 'work', target_id: work.id, summary: fields.get('summary') }), '已记录进展', onCancel)
  }
  return <form className="planning-form planning-inline-form" onSubmit={submit}>
    <Field label="进展"><textarea name="summary" rows={3} required /></Field>
    <State error={mutation.error} />
    <div className="modal-actions"><button type="button" className="btn" onClick={onCancel}>取消</button><button type="submit" className="btn primary" disabled={mutation.busy}>保存进展</button></div>
  </form>
}

function ContinuationLinks({ path, kind, label, icon, title, exclude }: { path: string; kind: string; label: string; icon: string; title(row: Row): ReactNode; exclude?: string }) {
  const records = useList(path)
  if (records.error) return <button className="link" type="button" onClick={records.reload}>重试读取{label}</button>
  return <>
    {records.data?.items.filter(row => row.id !== exclude).map(row => <TargetLink key={row.id} kind={kind} id={row.id}>
      <span className="row"><Icon size="sm" name={icon} />{title(row)}</span>
    </TargetLink>)}
    {records.previous && <button className="link" type="button" onClick={records.previous}>上一组{label}</button>}
    {records.next && <button className="link" type="button" onClick={records.next}>下一组{label}</button>}
  </>
}

const pollCurrentRuns = () => 5000

function CurrentRuns({ workID, visible }: { workID: string; visible: boolean }) {
  const path = endpoint('/runs', { target_kind: 'work', target: workID, limit: '4', active: 'true' })
  const runs = useList(path, visible, pollCurrentRuns)
  const items = runs.data?.items
  useEffect(() => {
    if (items?.length === 0 && !runs.error) runs.first?.()
  }, [items, runs.error, runs.first])
  if (!runs.error && !items?.length && !runs.previous) return null
  return <div role="group" aria-label="当前执行" className="continuation-links">
    <strong className="small">当前执行</strong>
    <State error={runs.error} retry={runs.reload} />
    {items?.map(run => <div key={run.id}>
      <TargetLink kind="run" id={run.id}><span className="row"><Icon size="sm" name="terminal" />
        {workDisplayName(workPreviewLine(runTitle(run)), '查看执行')} <RunTag run={run} showStatus /></span></TargetLink>
      <div className="small muted">{[runRole(run), runDuration(run),
        run.model_selection?.model
          ? `已选 ${run.model_selection.model}${run.model_selection.effort ? ' · ' + run.model_selection.effort : ''}`
          : run.profile !== 'pmc-readonly' && '模型未上报',
      ].filter(Boolean).join(' · ')}</div>
      {run.waiting && <div className="small muted">
        {[queueLabels[run.waiting.code]?.[0], workPreviewText(run.waiting.message)].filter(Boolean).join(' · ')}
        {run.waiting.run_id && run.waiting.run_id !== run.id && <> · <TargetLink kind="run" id={run.waiting.run_id}>查看阻塞执行</TargetLink></>}
      </div>}
    </div>)}
    <Pagination previous={runs.previous} next={runs.next} />
  </div>
}

function WorkContinuationLinks({ work, evidenceArtifactID }: { work: Row; evidenceArtifactID?: string }) {
  const target = { target_kind: 'work', target: work.id, limit: '4' }
  return <div className="continuation-links">
    {work.status === 'open' && <>
      <ContinuationLinks path={endpoint('/schedules', { ...target, state: 'active' })} kind="schedule" label="安排" icon="clock"
        title={schedule => {
          const link = isMergeWait(schedule) && work.artifacts?.find((item: Row) => item.artifact_id === schedule.timing_spec)
          return [workDisplayName(scheduleTitle(schedule), '查看安排'), link && workDisplayName(link.title, '')].filter(Boolean).join(' · ')
        }} />
      <ContinuationLinks path={endpoint('/artifacts', { primary_followup_work_id: work.id, management_mode: 'managed', limit: '4' })}
        kind="artifact" label="纳管产物" icon="git" exclude={evidenceArtifactID} title={artifact => `${workDisplayName(artifact.title, '查看产物')} · 纳管产物`} />
    </>}
    <ContinuationLinks path={endpoint('/attentions', { target_type: 'work', target_id: work.id, state: 'open', limit: '4' })}
      kind="attention" label="待决定事项" icon="alert" exclude={work.progress?.attention_id} title={attention => `待决定 · ${workPreviewText(attention.question) || '查看事项'}`} />
  </div>
}

function StageRecord({ fact: f, nextID, showTarget = true, preview = false }: { fact: Row; nextID?: string; showTarget?: boolean; preview?: boolean }) {
  const summary = preview ? workPreviewText(f.summary) : f.summary
  const next = preview ? workPreviewText(f.next) : f.next
  return <div className="panel-row">
    <TargetLink kind="verification" id={f.id}>{[f.kind === 'deployment' ? '环境发布' : '场景验收', f.environment,
      showTarget && workDisplayName(f.title, ''), optionLabel(f.kind === 'deployment' ? deploymentVerdicts : verificationVerdicts, f.verdict)].filter(Boolean).join(' · ')}</TargetLink>
    {summary && <div className="small">{summary}</div>}
    {next && f.id !== nextID && <div className="small">记录的下一步 · {[f.next_owner, next].filter(Boolean).join(' · ')}</div>}
    <time className="tiny muted">{displayDate(f.recorded_at, true)}</time>
  </div>
}

function WorkProgressFacts({ work, history = false, shownSummary }: { work: Row; history?: boolean; shownSummary?: string }) {
  const latest: Row[] = work.progress?.latest ?? []
  const sources: Record<string, string> = { attention: '已答复', update: '进展记录' }
  const report = history ? undefined : work.progress?.execution_report
  const reportText = workPreviewText(report?.summary)
  const conclusion = work.progress?.conclusion
  const conclusionText = workPreviewText(conclusion?.summary)
  const facts = history ? latest.filter(f => f.kind === 'attention') : latest.filter(f =>
    f.id !== report?.id && f.id !== conclusion?.id && workPreviewText(f.summary) !== conclusionText &&
    (f.kind !== 'run' || f.source === 'pmc-readonly'),
  ).slice(0, 1)
  if (!report && !facts.length) return null
  const progressTitle = facts[0]?.kind === 'run' ? '已记录的进展' : '当前进展'
  return <Section title={history ? '最近答复' : progressTitle}>
    {report && <div className="panel-row work-latest-result">
      {reportText !== shownSummary && reportText !== conclusionText && <RichText value={reportText} linkURLs />}
      <TargetLink kind="update" id={report.id}>{executionReportLabel(report)} · {displayDate(report.recorded_at, true)}</TargetLink>
    </div>}
    {facts.map(f => <div className={history ? 'panel-row' : 'panel-row work-latest-result'} key={f.id}>
      {workPreviewText(f.summary) !== shownSummary && <RichText value={history ? f.summary : workPreviewText(f.summary)} linkURLs />}
      <TargetLink kind={f.kind} id={f.id}>{f.source === 'pmc-readonly' ? 'PMC 只读核对' : sources[f.kind]} · {displayDate(f.recorded_at, true)}</TargetLink>
    </div>)}
  </Section>
}

function WorkOverviewText({ value, label, compact = false }: { value: string; label: string; compact?: boolean }) {
  const [expanded, setExpanded] = useState(false)
  const readable = workPreviewText(value)
  const preview = compact && [...readable].length > 160 ? workBackgroundPreview(readable) : readable
  if (preview === value.trim()) return <RichText value={value} linkURLs />
  return <>
    {!expanded && preview && <RichText value={preview} linkURLs />}
    <details className="planning-evidence-details" onToggle={event => setExpanded(event.currentTarget.open)}>
      <summary>{expanded ? `收起完整${label}` : `查看完整${label}`}</summary>
      <RichText value={value} linkURLs />
    </details>
  </>
}

function subscribeVisibility(notify: () => void) {
  document.addEventListener('visibilitychange', notify)
  return () => document.removeEventListener('visibilitychange', notify)
}
const documentVisible = () => document.visibilityState === 'visible'

export function WorkDetail({ id, foreground }: DetailProps & { foreground: boolean }) {
  const documentInFront = useSyncExternalStore(subscribeVisibility, documentVisible)
  const visible = foreground && documentInFront
  const { open, detailTab: tab, setDetailTab } = useApp()
  const evidenceID = useId()
  const disclosure = useRef<HTMLButtonElement>(null)
  const expanded = tab === 'verification'
  const path = `/work/${segment(id)}`
  const data = useData(path, signal => api(path, { signal }))
  const missionID = data.data?.mission_id
  const mission = useData(`work-detail-mission:${missionID ?? ''}`, async signal => missionID ? api(`/missions/${segment(missionID)}`, { signal }) : undefined)
  const [edit, setEdit] = useState(false)
  const [addProgress, setAddProgress] = useState(false)
  const mutation = useMutation()
  const work = data.data
  useEffect(() => {
    if (expanded && work?.id) disclosure.current?.scrollIntoView({ block: 'start' })
  }, [expanded, work?.id])
  if (!work) return <div className="drawer-main"><State loading={data.loading} error={data.error} retry={data.reload} /></div>
  const background: string = work.context_md ?? ''
  const latestFact: Row | undefined = work.progress?.latest?.[0]
  const conclusion = work.progress?.conclusion
  const conclusionText = workPreviewText(conclusion?.summary)
  const compactContext = Boolean(conclusionText || latestFact?.kind === 'run')
  const step: WorkNextStep | undefined = work.next_step
  const linkedIDs = new Set((work.artifacts ?? []).map((link: Row) => link.artifact_id))
  const stages: Row[] = work.progress?.stages ?? []
  const stagePreview = stages.filter(f => f.kind !== 'deployment' || f.verdict !== 'unconfirmed').slice(0, 2)
  const otherStages = stages.filter((f: Row) => f.target !== work.id && !linkedIDs.has(f.target))
  const attentionID = work.progress?.attention_id
  const owner = work.progress?.next_owner
  const nextOwner = owner === 'human' ? '需要我处理' : owner === 'agent' ? 'Agent 下一步' : workDisplayName(owner === 'unknown' ? '' : owner, '已记录的安排')
  const nextAction = workPreviewText(work.progress?.next_action) ||
    (attentionID || work.progress?.next_evidence_id ? '查看待处理事项' : '')
  const waiting = work.status === 'open' && work.operational === 'waiting'
  const waitReason = waiting && !attentionID ? work.operational_reason || 'unknown' : ''
  const report = work.progress?.execution_report
  const healthReason = workPreviewText(work.health_reason)
  const blockedReason = work.health === 'blocked' ? healthReason : ''
  const previousHandoff = waitReason && waitReason !== 'parked' && !blockedReason && workPreviewText(work.continuation_md)
  const waitNote = waitReason && (previousHandoff || recordedWaitCondition(blockedReason, report))
  const waitTitle = waitReason === 'parked' ? '暂搁' : waitReason === 'external' ? managedWorkLabel :
    waitReason === 'schedule' ? '等待已安排的接续' : '等待'
  const waitStatus = waitReason === 'parked' ? `${noPendingQuestion} · ${retainedInputLabel}` :
    waitReason === 'schedule' && !work.next_due_at ? '已有接续安排' : ''
  const nextSection = <section className="drawer-section work-next">
    <h3>{attentionID ? nextOwner : waiting ? waitTitle : '下一步'}</h3>
    {waitStatus && <div className="small muted">{waitStatus}</div>}
    {waitNote && waitNote !== nextAction && waitNote !== conclusionText && <div className="continuation-box">
      <WorkOverviewText key={work.id} value={waitNote} label="等待说明" compact />
    </div>}
    {waitReason && waitReason !== 'schedule' && !waitNote && !nextAction &&
      <div className="small muted">{waitReason === 'parked' ? unknownWaitCondition : '接续条件未记录'}</div>}
    {nextAction && <div className="continuation-box">
      {!attentionID && <strong>{nextOwner}</strong>}
      {attentionID ? <TargetLink kind="attention" id={attentionID}>{nextAction}</TargetLink>
        : work.progress.next_evidence_id ? <TargetLink kind="verification" id={work.progress.next_evidence_id}>{nextAction}</TargetLink>
        : <span>{nextAction}</span>}
    </div>}
    {work.next_due_at && <div className="small">下次安排 · {displayDate(work.next_due_at, true)}</div>}
    <WorkContinuationLinks work={work} evidenceArtifactID={step?.artifact_id} />
  </section>
  const handoff = work.continuation_md && <Section title="上次记录的交接">
    <RichText value={work.continuation_md} />
    {step?.handoff_at && <time className="tiny muted">{displayDate(step.handoff_at, true)}</time>}
  </Section>
  return <><div className="drawer-main planning-detail">
    <State error={data.error} retry={data.reload} />
    {missionID && <div className="eyebrow"><TargetLink kind="mission" id={missionID}>{workDisplayName(mission.data?.title, '所属项目、目标或服务')}</TargetLink></div>}
    <h1>{workDisplayName(workPreviewText(work.title), '工作事项')}</h1>
    <div className="tags">
      {edit ? <StateTag value={work.status} options={workStates} /> : <select className="details-field work-status" aria-label="业务状态" value={work.status} disabled={mutation.busy} onChange={event => {
        const status = event.target.value
        void mutation.mutate(() => write('PATCH', path, { status, expected_revision: work.revision }), '已更新工作状态')
      }}><Options values={workStates} /></select>}
      {work.manual_started_at ? <span className="tag">我已开工</span> : work.status === 'open' && work.operational !== 'running' &&
        <button type="button" className="btn" disabled={mutation.busy} onClick={() =>
          void mutation.mutate(() => write('PATCH', path, { start_work: true, expected_revision: work.revision }), '已在原工作上开工')}>开始工作</button>}
      {(work.operational === 'reconcile' || ((edit || tab === 'history' || !waiting) && work.operational_reason === 'parked')) && <WorkOperationalTag work={work} />}
      {work.phase && <span className="tag">{work.phase}</span>}{work.priority && <span className="tag">优先级 · {work.priority}</span>}
      {work.updated_at && <time className="tiny muted" title={displayDate(work.updated_at, true)}>{relative(work.updated_at)}更新</time>}
    </div>
    <State error={mutation.error} retry={data.reload} />
    {edit ? <Section title="编辑工作">
      <RecordForm path={path} original={work} label="保存修改" cancel={() => setEdit(false)} saved={() => setEdit(false)}
        reload={() => { setEdit(false); data.reload() }}><WorkFields work={work} /></RecordForm>
    </Section> : <>
      <div className="section-tab"><TabBar label="工作详情" tabs={[[ 'overview', '概况' ], ['history', '动态与运行']]} selected={tab === 'history' ? tab : 'overview'}
        choose={value => setDetailTab(value === 'history' ? 'history' : 'overview')} /></div>
      {tab === 'history' ? <><WorkProgressFacts work={work} history />{handoff}<WorkHistory work={work} /></> : <>
        {conclusionText ? <Section title="已记录的结论">
          <WorkOverviewText key={conclusion.id} value={conclusion.summary} label="结论" />
          <TargetLink kind="update" id={conclusion.id}>查看结论记录 · {displayDate(conclusion.recorded_at, true)}</TargetLink>
        </Section> : <div className="small muted">尚无已记录的工作结论</div>}
        {nextSection}
        <CurrentRuns key={work.id} workID={work.id} visible={visible} />
        {work.cancel_reason && <Section title="取消原因"><RichText value={work.cancel_reason} /></Section>}
        {work.health && <div className="small">{[work.health, healthReason !== waitNote && healthReason].filter(Boolean).join(' · ')} <time className="muted">{work.health_updated_at && displayDate(work.health_updated_at, true)}</time></div>}
        {!expanded && <>
          {stagePreview.filter(f => !linkedIDs.has(f.target)).map(f => <StageRecord key={f.id + f.target} fact={f} nextID={work.progress?.next_evidence_id} preview />)}
          <WorkArtifacts work={work} stagePreview={stagePreview} overview />
        </>}
        <button ref={disclosure} className="link work-evidence-toggle" type="button" aria-expanded={expanded} aria-controls={evidenceID}
          onClick={() => setDetailTab(expanded ? 'overview' : 'verification')}>
          <Icon name={expanded ? 'down' : 'chevron'} size="sm" />产物与证据
          {linkedIDs.size > 0 && <span className="small muted">（{linkedIDs.size} 项产物）</span>}
        </button>
        <div id={evidenceID} hidden={!expanded}>
          {expanded && <>
            <WorkArtifacts work={work} stagePreview={stagePreview} />
            <VerificationRows target={work.id} workEvidence />
            {otherStages.length > 0 && <Section title="其他发布与验收记录">
              {otherStages.map(f => <StageRecord key={f.id + f.target} fact={f} nextID={work.progress?.next_evidence_id} />)}
            </Section>}
            <WorkDependencies work={work} />
          </>}
        </div>
        <WorkProgressFacts work={work} shownSummary={waitNote || (attentionID ? nextAction : undefined)} />
        {work.outcome && <Section title="预期成果"><WorkOverviewText value={work.outcome} label="预期成果" compact={compactContext} /></Section>}
        {background && <Section title="背景"><WorkOverviewText key={work.id} value={background} label="背景" compact={compactContext} /></Section>}
        {work.acceptance_md && <Section title="验收说明"><WorkOverviewText value={work.acceptance_md} label="验收说明" /></Section>}
        {work.parent_id && <TargetLink kind="work" id={work.parent_id}>查看上级工作</TargetLink>}
      </>}
      <div className="planning-detail-actions">
        <DrawerButton title="编辑工作" onClick={() => setEdit(true)} />
        <DrawerButton icon="plus" title="补充进展" onClick={() => setAddProgress(true)} />
      </div>
      {addProgress && <WorkProgress work={work} onCancel={() => setAddProgress(false)} />}
    </>}
    {work.id !== id && <button type="button" className="link" onClick={() => open('work', work.id)}>打开完整 ID 的详情</button>}
  </div>
    <WorkInstruction key={work.id} workID={work.id} workTitle={work.title} visible={visible} />
  </>
}

export function MissionDetail({ id }: DetailProps) {
  const { navigate, open } = useApp()
  const path = `/missions/${segment(id)}`
  const data = useData(path, signal => api(path, { signal }))
  const [edit, setEdit] = useState(false)
  const [cursor, setCursor] = useState('')
  const [childCursor, setChildCursor] = useState('')
  const workPath = endpoint('/work', { mission_id: id, cursor })
  const work = useData(workPath, signal => list(workPath, signal), Boolean(data.data && data.data.kind !== 'project'))
  const childPath = endpoint('/missions', { parent_id: id, cursor: childCursor })
  const children = useData(childPath, signal => list(childPath, signal))
  const mission = data.data
  const drafting = mission?.followup_mode === 'draft' && !mission.followup_runtime_paused && ['open', 'active'].includes(mission.status)
  useEffect(() => {
    if (!drafting || edit) return
    const timer = window.setInterval(() => { if (!document.hidden) data.reload() }, 10000)
    return () => window.clearInterval(timer)
  }, [drafting, edit, data.reload])
  if (!mission) return <State loading={data.loading} error={data.error} retry={data.reload} />
  const isProject = mission.kind === 'project'
  const kindLabel = isProject ? '项目' : mission.kind === 'service' ? '服务' : '目标'
  return <div className="planning-detail">
    <State error={data.error} retry={data.reload} />
    <div className="eyebrow">{missionKinds[mission.kind]?.title ?? mission.kind}</div>
    <h1>{mission.title}</h1>
    <StateTag value={mission.status} options={missionStates} />
    {mission.objective && <div className="desc"><RichText value={mission.objective} /></div>}
    {edit ? <Section title={`编辑${kindLabel}`}><RecordForm path={path} original={mission} label="保存修改" cancel={() => setEdit(false)} saved={() => setEdit(false)}
      reload={() => { setEdit(false); data.reload() }}><MissionFields mission={mission} /></RecordForm></Section> : <>
      <Facts values={[
        ['主动跟进', isProject && (mission.followup_mode === 'draft' ? '自动准备工作草稿' : '关闭')],
        ['跟进状态', mission.followup_mode === 'draft' && (mission.followup_runtime_paused ? '服务处于手动模式，自动跟进已暂停' : drafting ? mission.followup_error : '已随项目暂停')],
        ['最近准备的工作', isProject && mission.followup_last_work && <button type="button" className="link planning-target" onClick={() => open('work', mission.followup_last_work, 'history')}>{mission.followup_last_work_title || mission.followup_last_work}</button>],
        ['目标时间', mission.target_date && displayDate(mission.target_date)],
        ['上级项目、目标或服务', mission.parent_id && <TargetLink kind="mission" id={mission.parent_id} />],
        ...(isProject ? [['项目默认目录', mission.default_cwd ? <code>{mission.default_cwd}</code> : '未设置'] as [string, ReactNode]] : []),
        ...(mission.priority ? [['优先级', mission.priority] as [string, ReactNode]] : []),
        ...(mission.value ? [['价值', mission.value] as [string, ReactNode]] : []),
        ...(mission.health ? [['健康判断', mission.health] as [string, ReactNode]] : []),
      ]} />
      <div className="planning-detail-actions">
        <DrawerButton title={`编辑${kindLabel}`} onClick={() => setEdit(true)} />
        <DrawerButton title="查看规划" icon="calendar" onClick={() => navigate('plans')} />
      </div>
      {mission.success_criteria && <Section title="成功标准"><RichText value={mission.success_criteria} /></Section>}
      {mission.context_md && <Section title="背景"><RichText value={mission.context_md} /></Section>}
      <Section title="关联工作">{isProject ? <ProjectWorkGroups key={id} project={id} WorkLink={WorkItemLink} /> : <div className="panel">
        <State error={work.error} loading={work.loading && !work.data} empty={work.data?.items.length === 0 && '暂无关联工作'} retry={work.reload} />
        {work.data?.items.map(item => <WorkItemLink item={item} key={item.id} />)}
        <Pages cursor={cursor} next={work.data?.next_cursor} choose={setCursor} />
      </div>}
        <div className="planning-detail-actions"><button type="button" className="link" onClick={() => navigate('work', new URLSearchParams({ mission_id: id }))}>筛选此{kindLabel}的工作</button></div>
      </Section>
      {(children.error || childCursor || Boolean(children.data?.items.length)) && <Section title="下级目标"><div className="panel">
        <State loading={children.loading && !children.data} error={children.error} empty={children.data?.items.length === 0 && '本页暂无下级目标'} retry={children.reload} />
        {children.data?.items.map(row => <div className="panel-row row" key={row.id}><Icon name="target" /><TargetLink kind="mission" id={row.id}>{row.title}</TargetLink></div>)}
        <Pages cursor={childCursor} next={children.data?.next_cursor} choose={setChildCursor} />
      </div></Section>}
    </>}
  </div>
}

function EntryFields({ entry }: { entry?: Row }) {
  return <>
    <Input label="条目标题" name="title" value={entry?.title} />
    <div className="planning-fields-inline">
      <Select label="关联类型" name="target_type" value={entry?.target_type}><option value="">无</option>
        {entry?.target_type && !['work', 'mission', 'artifact'].includes(entry.target_type) && <option value={entry.target_type}>{entry.target_type}</option>}
        <option value="work">工作</option><option value="mission">目标</option><option value="artifact">产物</option>
      </Select>
      <Input label="关联对象 ID" name="target_id" value={entry?.target_id} />
    </div>
    <TextArea label="预期结果" name="expected_outcome" value={entry?.expected_outcome} />
    <div className="planning-fields-inline">
      <Select label="条目状态" name="status" value={entry?.status ?? 'candidate'}><Options values={entryStates} /></Select>
      <Input label="重点顺序" name="focus_order" type="number" value={entry?.focus_order ?? 0} />
    </div>
    <Input label="上一时间窗口的计划条目 ID" name="carryover_from" value={entry?.carryover_from} />
    <TextArea label="调整原因" name="reason" value={entry?.reason} />
  </>
}
export function PlanDetail({ id }: DetailProps) {
  const path = `/plans/${segment(id)}`
  const data = useData(path, signal => api(path, { signal }))
  const [cursor, setCursor] = useState('')
  const [edit, setEdit] = useState(false)
  const [entry, setEntry] = useState<Row | 'new'>()
  const entriesPath = `${path}/entries`
  const pagePath = endpoint(entriesPath, { cursor })
  const listData = useData(pagePath, signal => list(pagePath, signal))
  const plan = data.data
  if (!plan) return <State loading={data.loading} error={data.error} retry={data.reload} />
  return <div className="planning-detail">
    <State error={data.error} retry={data.reload} />
    <PlanWindowTag plan={plan} />
    <h1>{plan.title || '计划'}</h1>
    <StateTag value={plan.status} options={planStates} />
    {plan.summary_md && <div className="desc"><RichText value={plan.summary_md} /></div>}
    {edit ? <Section title="编辑计划">
      <RecordForm path={path} original={plan} label="保存修改" cancel={() => setEdit(false)} saved={() => setEdit(false)}
        reload={() => { setEdit(false); data.reload() }}><PlanFields plan={plan} /></RecordForm>
    </Section> : <>
      {plan.expected_outcomes && <Section title="预期成果"><RichText value={plan.expected_outcomes} /></Section>}
      {plan.reason && <Section title="调整原因"><RichText value={plan.reason} /></Section>}
      <div className="planning-detail-actions">
        <DrawerButton title="编辑计划" onClick={() => setEdit(true)} />
        {!entry && <DrawerButton title="添加条目" icon="plus" onClick={() => setEntry('new')} />}
      </div>
    </>}
    {entry && <Section title={entry === 'new' ? '新计划条目' : '编辑计划条目'}>
      <RecordForm key={entry === 'new' ? entry : entry.id} path={entry === 'new' ? entriesPath : `${entriesPath}/${segment(entry.id)}`} original={entry === 'new' ? undefined : entry}
        label={entry === 'new' ? '添加条目' : '保存条目'} cancel={() => setEntry(undefined)} saved={() => setEntry(undefined)}
        reload={() => { setEntry(undefined); listData.reload() }}><EntryFields entry={entry === 'new' ? undefined : entry} /></RecordForm>
    </Section>}
    <Section title="计划条目">
      <div className="panel">
        <State error={listData.error} loading={listData.loading && !listData.data} empty={listData.data?.items.length === 0 && '暂无计划条目'} retry={listData.reload} />
        {listData.data?.items.map((item, index) => <PlanEntryRow key={item.id} index={index} entry={item} planID={id} edit={() => setEntry(item)} />)}
        <Pages cursor={cursor} next={listData.data?.next_cursor} choose={setCursor} />
      </div>
    </Section>
  </div>
}
