import { createContext, useContext, useEffect, useRef, useState } from 'react'
import type { FormEvent, KeyboardEvent, ReactNode, Ref } from 'react'
import { api, APIError, Icon, listAll, PageHeader, State, useApp, useData, write } from './shared'
import type { Row } from './shared'
import {
  ErrorNote, Facts, Pagination, ProjectSelect, RunTag, ScheduleTag, Section, Tag, TargetLink, firstLine,
  isMergeWait, mergeFollowupPending, mergeWaitChange, profileOf, queueLabels, requestID, rowTarget, runDuration, runInfo, runRole, runTitle, runtimeActive, scheduleTitle, stamp,
  textError, timing, useExecutionProjects, useList, whenDue, withQuery,
} from './operations-ui'
import { ExecutionForm } from './ExecutionForms'
import { WorkInstruction, managerComposerKey, useWorkChatTitle } from './WorkInstruction'
import { FeishuPairing } from './Feishu'
import { FeishuSettings, SCMSettings } from './IntegrationSettings'
import { ModelSettings } from './ModelSettings'
import { ManagerHistory, managerFocusLabel, managerMessagesPath, useManagerConversation } from './ManagerConversation'
import type { ManagerDetailKind, ManagerFocus, ManagerTurn } from './ManagerConversation'
import { activityTabs, readActivityView } from './navigation'
import type { DetailTab } from './navigation'
import { useBrowserAction } from './ManagerActions'
import type { BrowserAction } from './ManagerActions'
import { modelSelectionSources, modelDispatchFields, modelDraftFrom, modelProfileLabels, ModelOptions, useModelSettings } from './model-options'
import type { ModelProfile } from './model-options'
import { artifactRef, deploymentVerdicts, Freshness, optionLabel, platformName, verificationKinds, verificationVerdicts } from './delivery-ui'
import type { Artifact } from './delivery-ui'
import { discoveryProviderName } from './delivery-sources'
import type { DiscoverySource } from './delivery-sources'
import { recordLine } from './overview-results'
import { workDisplayName } from './work-continuation'
import './operations.css'

export { RunCreate, ScheduleCreate } from './ExecutionForms'

function rowKey(event: KeyboardEvent<HTMLElement>, open: () => void) {
  if (event.target !== event.currentTarget || !['Enter', ' '].includes(event.key)) return
  event.preventDefault()
  open()
}

function useOperationAction(reload: () => void) {
  const { notify, refresh } = useApp()
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  async function act(path: string, message: string | ((result: Row) => string), body?: Row, method = 'POST') {
    if (busy) return false
    setBusy(path)
    setError('')
    try {
      const result = await write<Row>(method, path, body)
      notify(typeof message === 'function' ? message(result) : message)
      refresh()
      return true
    } catch (cause) {
      if (cause instanceof APIError && cause.status === 409 && cause.message === 'schedule revision has changed') {
        setError('安排已变更，请查看最新回执后再选择操作。')
        refresh()
      } else {
        setError(textError(cause))
      }
      return false
    } finally {
      setBusy('')
      reload()
    }
  }
  return { act, busy, error }
}

const blockedTargetStates: Record<string, string> = {
  paused: '目标已暂停', done: '目标已完成', cancelled: '目标已取消',
  outside_activity_window: '超出 SCM 活动范围',
  activity_unconfirmed: '尚未确认 SCM 活动',
  project_unavailable: '关联项目已不可用',
}

function scheduleDispatchStatus(schedule: Row, blocked?: string) {
  if (blocked) return `${blocked}，暂不派发`
  if (schedule.state === 'paused' || schedule.state === 'cancelled') return '已停用'
  if (schedule.state === 'completed') return '本次安排已入队'
  if (!schedule.next_due_at) return '暂无下一次安排'
  return Date.parse(schedule.next_due_at) <= Date.now() ? '已到计划时间' : '等待计划时间'
}

function scheduleControls(schedule: Row) {
  const blocked = blockedTargetStates[schedule.target_status]
  const canPause = schedule.state === 'active'
  const canResume = schedule.state === 'paused' && !blocked && (isMergeWait(schedule) ? !schedule.last_dispatch_at : Boolean(schedule.next_due_at))
  return { canPause, canResume, canCancel: canPause || schedule.state === 'paused' || mergeFollowupPending(schedule) }
}

function changeSchedule(act: ReturnType<typeof useOperationAction>['act'], schedule: Row, action: 'pause' | 'resume' | 'cancel') {
  const states = { pause: 'paused', resume: 'active', cancel: 'cancelled' }
  const messages = { pause: '安排已暂停', resume: '安排已恢复', cancel: '安排已取消' }
  const path = `/schedules/${encodeURIComponent(schedule.id)}`
  return isMergeWait(schedule) ? act(path, messages[action], { state: states[action], revision: schedule.revision }, 'PATCH')
    : act(`${path}/${action}`, messages[action])
}

export function Schedules() {
  const { open } = useApp()
  const list = useList('/schedules?limit=50')
  const { act, busy, error } = useOperationAction(list.reload)
  const schedules = list.data?.items || []
  return <>
    <PageHeader title="定时接续" subtitle="等待时不占执行资源。安排未来检查、周期巡检与局部责任接续。" />
    {error && <ErrorNote>{error}</ErrorNote>}
    <div className="panel">
      <State loading={list.loading && !list.data} error={list.error} empty={!list.loading && !schedules.length ? '暂无定时安排' : undefined} retry={list.reload} />
      {schedules.map(schedule => {
        const active = schedule.state === 'active'
        const blocked = (active || schedule.state === 'paused') && blockedTargetStates[schedule.target_status]
        const { canPause, canResume } = scheduleControls(schedule)
        const detail = () => open('schedule', schedule.id)
        const title = scheduleTitle(schedule)
        return <div className={`schedule-row${isMergeWait(schedule) ? ' merge-wait-row' : ''}`} role="group" key={schedule.id} onClick={detail}>
          <div className={`status-icon ${active ? 'blue' : ''}`}><Icon name="clock" /></div>
          <div className="grow operations-min">
            <button className="title operations-title" type="button" onClick={event => { event.stopPropagation(); detail() }}>{title}</button>
            <div className="tiny muted operations-subline">{isMergeWait(schedule) ? schedule.timing_spec : profileOf(schedule)}{schedule.target ? ` · ${rowTarget(schedule)}` : ''}</div>
          </div>
          <span className="sch-timing small muted">{timing(schedule)}</span>
          <span className="sch-next small" title={blocked ? undefined : schedule.next_due_at || undefined}>{blocked || whenDue(schedule)}</span>
          {canPause || canResume ? <button className={`switch ${canPause ? 'on' : ''}`} type="button" role="switch" aria-checked={canPause} aria-label={`${canPause ? '暂停' : '启用'} ${title}`}
            disabled={Boolean(busy)} onClick={event => { event.stopPropagation(); void changeSchedule(act, schedule, canPause ? 'pause' : 'resume') }}><span /></button>
            : <span />}
        </div>
      })}
      <Pagination previous={list.previous} next={list.next} />
      {schedules.length > 0 && <div className="tablefoot"><span>本页 {schedules.filter(schedule => schedule.state === 'active').length} 个已启用的安排</span><span>同一巡检不重叠 · 停机后合并补查</span></div>}
    </div>
  </>
}

export function ScheduleDetail({ id }: { id: string }) {
  const { open, refresh, notify } = useApp()
  const path = `/schedules/${encodeURIComponent(id)}`
  const record = useData<Row>(path, signal => api(path, { signal }))
  const [editing, setEditing] = useState(false)
  const [confirm, setConfirm] = useState<Row>()
  const { act, busy, error } = useOperationAction(record.reload)
  const schedule = record.data
  if (!schedule) return <State loading={record.loading} error={record.error} retry={record.reload} />
  const active = schedule.state === 'active'
  const blocked = blockedTargetStates[schedule.target_status]
  const mergeWait = isMergeWait(schedule)
  const change = mergeWaitChange(schedule)
  const gerrit = schedule.timing_kind === 'gerrit_merged'
  const outcome = schedule.merge_wait_outcome
  const mergeSource = outcome?.merge_source === 'rest_submitted' ? 'Gerrit REST submitted'
    : outcome?.merge_source === 'ssh_submit_approval' ? 'Gerrit SSH SUBM' : undefined
  const queuedFollowup = mergeFollowupPending(schedule)
  const { canPause, canResume, canCancel } = scheduleControls(schedule)
  const confirming = confirm && confirm.id === schedule.id && (!mergeWait || canCancel && confirm.revision === schedule.revision)
  const cancelLabel = queuedFollowup ? '撤销已入队的核对' : '取消安排'
  const latest = schedule.latest_run
  return <>
    <div className="eyebrow">{profileOf(schedule)}</div>
    <h1>{scheduleTitle(schedule)}</h1>
    <ScheduleTag row={schedule} />
    {schedule.prompt && !mergeWait && <p className="desc operations-preserve">{schedule.prompt}</p>}
    {record.error && <ErrorNote>{record.error}</ErrorNote>}
    {error && <ErrorNote>{error}</ErrorNote>}
    <Facts entries={mergeWait ? [
      ['关联工作', <TargetLink row={schedule} />],
      [gerrit ? change : 'GitLab 产物', <button className="link" type="button" onClick={() => open('artifact', schedule.timing_spec)}>{schedule.timing_spec}</button>],
      ...(active && blocked ? [['目标状态', blocked] as [string, ReactNode]] : []),
      ...(schedule.last_dispatch_at ? [['PMC 入队时间', <time dateTime={schedule.last_dispatch_at}>{schedule.last_dispatch_at}</time>] as [string, ReactNode]] : []),
      ...(latest ? [['核对回执', <button className="link" type="button" onClick={() => open('run', latest.id)}>查看核对回执</button>] as [string, ReactNode]] : []),
      ...(outcome?.reason === 'merged_before_arm' ? [
        ['未触发原因', `${gerrit ? 'Gerrit' : 'GitLab'} 确认的合入时间未晚于本次等待的登记时间。`],
        [gerrit ? 'Gerrit 合入时间' : 'GitLab 合入时间', <time dateTime={outcome.merged_at}>{outcome.merged_at}</time>],
        ...(mergeSource ? [['合入时间来源', mergeSource] as [string, ReactNode]] : []),
        ['上次开放确认的来源时间', <time dateTime={outcome.baseline_at}>{outcome.baseline_at}</time>],
        ['等待登记时间', <time dateTime={outcome.armed_at}>{outcome.armed_at}</time>],
        ['合入详情来源更新时间', <time dateTime={outcome.scm_activity_at}>{outcome.scm_activity_at}</time>],
        ['PMC 观察时间', <time dateTime={outcome.observed_at}>{outcome.observed_at}</time>],
      ] as [string, ReactNode][] : []),
    ] : [
      ['执行周期', timing(schedule)], ['下一次执行', blocked || whenDue(schedule)], ['时区', schedule.timezone],
      ['关联责任', <TargetLink row={schedule} />], ['执行方式', profileOf(schedule)], ['Skill', schedule.skill],
      ['Session', schedule.session_id ? <code>{schedule.session_id}</code> : undefined],
      ['最近登记派发', stamp(schedule.last_dispatch_at, schedule.timezone)],
      ['最近实际执行', latest ? <div className="row operations-targets">
        <span>{stamp(latest.started_at, schedule.timezone)}</span><RunTag run={latest} />
        <button className="link" type="button" onClick={() => open('run', latest.id)}>查看执行</button>
      </div> : '暂无确认记录'],
      ['派发状态', scheduleDispatchStatus(schedule, blocked)],
    ]} />
    {editing ? <Section title="编辑安排">
      <ExecutionForm mode="schedule" key={schedule.revision} record={schedule} onCancel={() => setEditing(false)}
        onSaved={() => { setEditing(false); notify('定时安排已更新'); record.reload(); refresh() }} />
    </Section> : !outcome && <>
      {(!mergeWait || active || schedule.state === 'paused' && !schedule.last_dispatch_at) && <Section title="接续说明"><div className="note">{mergeWait
        ? gerrit ? 'PMC 需要 Gerrit 详情提供这条 CR 可核实的合入时间（REST submitted 或 SSH SUBM）。合入与登记时间落在同一秒时，时间顺序待确认，安排会继续等待。确认合入晚于登记后，PMC 在原工作中保存一次只读回执，附上合入证据和已记录的下一步。'
          : 'GitLab 详情确认这条 MR 合入后，PMC 在原工作中只读核对一次，留下合入证据和已记录的下一步。'
        : '到达计划时间后，系统先登记持久的执行请求。同一巡检已有在途执行时，最多保留一次待补请求。'}</div></Section>}
      {confirming && <Section title={cancelLabel}>
        <div className="note">{queuedFollowup ? '确认后，这次已入队的核对将被撤销。' : mergeWait ? '确认后取消这次合入跟进。' : '确认取消后，此安排的未来请求将被撤销。已经启动的执行可以继续收尾。'}</div>
        <div className="modal-actions">
          <button className="btn" type="button" onClick={() => setConfirm(undefined)}>返回</button>
          <button className="btn primary" type="button" disabled={Boolean(busy)} onClick={async () => {
            if (await changeSchedule(act, confirm, 'cancel')) setConfirm(undefined)
          }}>确认{cancelLabel}</button>
        </div>
      </Section>}
      {!confirming && <div className="modal-actions operations-actions">
        {canCancel && <button className="btn" type="button" onClick={() => setConfirm(schedule)} disabled={Boolean(busy)}>{cancelLabel}</button>}
        {!mergeWait && <button className="btn" type="button" onClick={() => setEditing(true)} disabled={Boolean(busy)}><Icon name="calendar" size={14} /> 编辑安排</button>}
        {(canPause || canResume) && <button className="btn primary" type="button" disabled={Boolean(busy)} onClick={() => void changeSchedule(act, schedule, canPause ? 'pause' : 'resume')}>
          <Icon name={canPause ? 'pause' : 'play'} size={14} /> {canPause ? '暂停安排' : '恢复安排'}</button>}
      </div>}
    </>}
  </>
}

function activityKind(entry: Row) {
  const kind = String(entry.kind || '')
  if (kind.startsWith('artifact.') && !['artifact.registered', 'artifact.updated', 'artifact.merged'].includes(kind)) return 'external'
  if ((kind === 'update.finding' && objectKind(entry.object_id) === 'artifact') || kind.startsWith('verification.') || ['update.highlight', 'update.result', 'work.completed'].includes(kind)) return 'results'
  if (/^(update|attention|mission|plan|schedule)\./.test(kind)) return 'operations'
  return 'all'
}

function objectKind(id: string) {
  const prefix = String(id || '').split(/[_-]/)[0]
  return ({ W: 'work', A: 'artifact', M: 'mission', R: 'run', S: 'schedule', T: 'attention', AT: 'attention', P: 'plan', U: 'update', V: 'verification' } as Record<string, string>)[prefix]
}

const activityLabels: Record<string, string> = {
  'artifact.feedback': '外部评审意见', 'artifact.feedback_removed': '外部意见有变更', 'artifact.revision': '外部版本更新',
  'artifact.ci': '外部 CI 更新', 'artifact.review': '外部评审更新', 'artifact.status': '外部状态更新',
  'artifact.merge': '外部合并事实', 'artifact.external_labels': '外部标签更新', 'artifact.sync_failed': '外部同步失败',
  'artifact.registered': '登记产物', 'artifact.updated': '更新产物', 'artifact.merged': '合并重复产物档案',
  'scm.digest': '外部事实汇总', 'work.completed': '完成工作', 'update.result': '交付结果', 'update.highlight': '重要成果', 'update.finding': '核对发现', 'update.progress': '进展', 'update.decision': '决定',
  'verification.recorded': '登记验证证据', 'verification.target_linked': '关联验证证据',
  'run.checkpoint': '登记执行交接', 'run.finished': '执行结算', 'run.queued': '已登记执行请求',
  'run.starting': '已认领执行', 'run.unknown': '执行状态未知', 'run.failed': '执行异常',
  'run.reconciled': '执行已核对', 'schedule.due': '计划时间已到', 'schedule.created': '新建安排',
  'schedule.gitlab_merged': 'GitLab MR 合入后核对', 'schedule.gitlab_merge_armed': '等待 GitLab MR 合入',
  'schedule.gitlab_merge_before_arm': '登记时已合入，未派工',
  'schedule.gerrit_merged': 'Gerrit CR 合入后核对', 'schedule.gerrit_merge_armed': '登记 Gerrit CR 合入核对',
  'schedule.gerrit_merge_before_arm': 'Gerrit CR 登记时已合入',
  'schedule.updated': '安排已更新', 'work.created': '创建工作', 'work.updated': '更新工作',
  'work.continuation_saved': '保存工作交接', 'work.started': '手动开工', 'work.start_ended': '结束手动开工',
  'plan.updated': '更新计划', 'plan.entry.updated': '调整计划条目',
}

export function ResultRow({ entry, completed, compact = false }: { entry: Row; completed: boolean; compact?: boolean }) {
  const { open } = useApp()
  const kind = objectKind(entry.object_id)
  const facts = entry.result
  const artifactUpdate = kind === 'artifact' && ['update.finding', 'update.result', 'update.highlight'].includes(entry.kind)
  const summary = recordLine(entry.summary)
  const label = completed ? activityLabels['work.completed'] : activityLabels[entry.kind] || '成果记录'
  const title = recordLine(facts?.title) || summary || label
  const merge = facts?.merge === 'merged' && ['已合入', facts.merge_source === 'discovery' ? '来源列表' : '产物详情',
    facts.merge_at && stamp(facts.merge_at)].filter(Boolean).join(' · ')
  const verification = facts?.verification_kind && [
    optionLabel(verificationKinds, facts.verification_kind), facts.environment,
    optionLabel(facts.verification_kind === 'deployment' ? deploymentVerdicts : verificationVerdicts, facts.verdict),
  ].filter(Boolean).join(' · ')
  const content = <>
    <span className="result-record-copy"><strong>{title}</strong>
      {!completed && summary && summary !== title && <span className="result-record-summary">{summary}</span>}
      <span className="result-record-facts">{[label, !artifactUpdate && (verification || merge), !artifactUpdate && !verification && !compact && '部署未核实'].filter(Boolean).join(' · ')}</span>
    </span>
    <time className="tiny muted" dateTime={entry.created_at}>{completed ? '完成于' : '记录于'} {stamp(entry.created_at)}</time>
    {kind && <Icon name="chevron" size="sm" />}
  </>
  return kind ? <button type="button" className="result-record" onClick={() => open(kind, entry.object_id, artifactUpdate ? 'history' : undefined)}>{content}</button>
    : <div className="result-record">{content}</div>
}

function ActivityFeed({ category, target, filter }: { category: string; target: string; filter: string }) {
  const { open, navigate } = useApp()
  const path = withQuery('/activity', { limit: '35', order: 'desc', target, kind: filter, view: category === 'results' ? 'result_summary' : undefined, category: filter ? undefined : category === 'all' && !target ? 'feed' : category })
  const list = useList(path)
  const rows = list.data?.items || []
  return <div className="panel activity-list">
    <div className="panel-head"><h3>{category === 'planning' ? '计划调整' : filter === 'update.highlight' ? '重要成果' : category === 'results' ? '全部成果' : '近期动态'}</h3><span className="tiny muted">{rows.length} 条业务动态</span></div>
    <State loading={list.loading && !list.data} error={list.error} empty={!list.loading && !rows.length ? '暂无动态' : undefined} retry={list.reload} />
    {rows.map(entry => {
      if (category === 'results') {
        // The results category includes historical work.updated events only for completion.
        const completed = entry.kind === 'work.completed' || (!filter && entry.kind === 'work.updated')
        return <ResultRow key={entry.id} entry={entry} completed={completed} />
      }
      const kind = entry.plan_id ? 'plan' : objectKind(entry.object_id)
      const detail = () => { if (entry.kind === 'scm.digest') navigate('activity', new URLSearchParams({ tab: 'external' })); else if (kind) open(kind, entry.plan_id || entry.object_id) }
      const icon = ({ results: 'spark', external: 'git', operations: 'calendar' } as Record<string, string>)[activityKind(entry)] || 'activity'
      return <div className="activity-row" key={entry.id} role={kind || entry.kind === 'scm.digest' ? 'button' : undefined} tabIndex={kind || entry.kind === 'scm.digest' ? 0 : undefined}
        onClick={kind || entry.kind === 'scm.digest' ? detail : undefined} onKeyDown={event => rowKey(event, detail)}>
        <div className="act-icon"><Icon name={icon} size={16} /></div>
        <div><div className="act-title">{entry.summary || activityLabels[entry.kind] || entry.kind}</div>
          <div className="act-meta">{[activityLabels[entry.kind] || entry.kind, entry.object_id, entry.actor].filter(Boolean).join(' · ')}</div></div>
        <time className="act-time" dateTime={entry.created_at}>{stamp(entry.created_at)}</time>
      </div>
    })}
    <Pagination previous={list.previous} next={list.next} />
  </div>
}

function RunRows({ runs }: { runs: Row[] }) {
  const { open } = useApp()
  return <>{runs.map(run => {
    const [, tone, icon] = runInfo(run)
    const detail = () => open('run', run.id)
    const waiting = run.status === 'queued' ? queueLabels[run.waiting?.code] : undefined
    return <button className="panel-row clickable row operations-row" key={run.id} type="button" onClick={detail}>
      <div className={`status-icon ${run.needs_review ? 'amber' : tone}`}><Icon name={icon} /></div>
      <div className="grow operations-min"><div className="bold small operations-title">{runTitle(run)}</div>
        <div className="tiny muted">{run.id} · {profileOf(run)} · {rowTarget(run)}</div>
        {run.error && !waiting && <div className="source-note operations-error-line">{run.error}</div>}
      </div>
      {run.location_reason ? <Tag>历史 · 本机不可接续</Tag> : waiting ? <Tag tone={waiting[1]}>{waiting[0]}</Tag> : <RunTag run={run} />}
      <time className="tiny muted operations-time" dateTime={run.started_at || run.created_at}>{stamp(run.started_at || run.created_at)}</time>
      <Icon name="chevron" size={14} />
    </button>
  })}</>
}

function PageCount({ page, total }: { page: number; total?: number }) {
  return <span className="tiny muted">本页 {page}{total !== undefined && ` / ${total}`} 项</span>
}

function RunsList({ target, targetKind, filter, clearFilter }: {
  target: string; targetKind: string; filter: string; clearFilter(): void
}) {
  const inProgress = filter === 'in-progress'
  const reconcile = filter === 'reconcile'
  const runs = useList(withQuery('/runs', {
    limit: '35', target, target_kind: targetKind,
    in_progress: inProgress ? 'true' : '', reconcile: reconcile ? 'true' : '',
  }))
  useRunRefresh(Boolean(filter), runs.reload)
  const rows = runs.data?.items ?? []
  const title = inProgress ? '执行中（含启动中）' : reconcile ? '待核对的执行' : '全部执行记录'
  return <div className="panel">
    <div className="panel-head"><h3>{title}</h3>
      {runs.data && !runs.error && <PageCount page={rows.length} total={runs.data.total_count} />}
      {filter && <button className="link" type="button" onClick={clearFilter}>查看全部执行记录</button>}
    </div>
    <State loading={runs.loading && !runs.data} error={runs.error} empty={!runs.loading && !rows.length ? '暂无匹配的执行记录' : undefined} retry={runs.reload} />
    <RunRows runs={rows} />
    <Pagination previous={runs.previous} next={runs.next} />
  </div>
}

const pendingLabels: Record<string, [string, string]> = {
  queued: ['待执行', ''], claimed: ['已认领', 'blue'], parked: ['保留 · 未排队', 'amber'],
}

const queueDescriptions: Record<string, string> = {
  runtime_unavailable: '请求已保留，执行环境可用后会重新判断派发条件。',
  capacity: '适用的执行槽已用尽，请求会留在队列中。',
  active_scope: '同一责任或 Session 仍有在途执行。',
  reconcile: '核对原生进程及外部结果后再处理保留的输入。',
  manual_hold: '自动处理处于暂停状态。',
  inactive_target: '当前责任状态不允许自动派发。',
  artifact_outside_window: '产物最近一次外部活动已超出当前范围，暂不自动执行。',
  artifact_activity_unknown: '产物的外部活动时间尚未确认，暂不自动执行。',
  merge_detail_unconfirmed: '等待 GitLab 详情再次确认这条关联 MR 的同一合入记录。',
}

function QueueExplanation({ reason, runID, shownMessage, gerritMerge }: {
  reason: Row; runID?: string; shownMessage?: string; gerritMerge?: boolean
}) {
  const { open } = useApp()
  return <>
    {gerritMerge && reason.code === 'merge_detail_unconfirmed' ? '等待 Gerrit 详情再次确认这条关联 CR 的同一合入记录。' : queueDescriptions[reason.code]}
    {reason.message && reason.message !== shownMessage ? ` ${reason.message}` : ''}
    {reason.run_id && reason.run_id !== runID &&
      <div className="operations-targets">
        <button className="link" type="button" onClick={() => open('run', reason.run_id)}>查看阻塞执行</button>
        <span className="tiny muted"> · {reason.run_id}</span>
      </div>}
  </>
}

function pendingTitle(entry: Row) {
  const payload = entry.payload || {}
  return firstLine(payload.instruction || payload.prompt || payload.summary,
    activityLabels[entry.kind] || ({ 'schedule.due': '定时接续', manual: '手动派发', 'run.continuation': '本轮交接安排' } as Record<string, string>)[entry.kind] || entry.kind)
}

function PendingList({ target, targetKind, allInputs, toggleInputFilter }: {
  target: string; targetKind: string; allInputs: boolean; toggleInputFilter(): void
}) {
  const { open } = useApp()
  const list = useList(withQuery('/pending', { limit: '35', target, target_kind: targetKind, state: allInputs ? '' : 'queued' }))
  useRunRefresh(true, list.reload)
  const rows = list.data?.items ?? []
  return <div className="panel">
    <div className="panel-head"><h3>{allInputs ? '未结算执行输入' : '待执行输入'}</h3>
      {list.data && !list.error && <PageCount page={rows.length} total={list.data.total_count} />}
      <button className="link" type="button" onClick={toggleInputFilter}>{allInputs ? '仅查看待执行输入' : '查看全部未结算输入'}</button>
    </div>
    <State loading={list.loading && !list.data} error={list.error} empty={!list.loading && !rows.length ? '暂无输入' : undefined} retry={list.reload} />
    {rows.map(entry => {
      const reason = entry.waiting
      const [label, tone] = queueLabels[reason?.code] || pendingLabels[entry.state] || [entry.state, '']
      return <div className="panel-row row" key={entry.id}>
        <div className="status-icon blue"><Icon name="clock" /></div>
        <div className="grow operations-min">
          <div className="small bold operations-title">{pendingTitle(entry)}</div>
          <div className="tiny muted">{entry.id} · {stamp(entry.created_at)}</div>
          {reason?.code && <div className="source-note operations-error-line"><QueueExplanation reason={reason} gerritMerge={entry.kind === 'schedule.gerrit_merged'} /></div>}
          <div className="row operations-targets">
            {entry.target && <TargetLink row={entry} />}
            {entry.schedule_id && <button className="link" type="button" onClick={() => open('schedule', entry.schedule_id)}>查看定时安排</button>}
            {entry.artifact_id && entry.artifact_id !== entry.target && <button className="link" type="button" onClick={() => open('artifact', entry.artifact_id)}>查看来源产物</button>}
          </div>
        </div>
        <Tag tone={tone}>{label}</Tag>
      </div>
    })}
    <Pagination previous={list.previous} next={list.next} />
  </div>
}

type Doctor = {
  status: string; version: string; database?: { status: string; sqlite_version?: string };
  scm?: DiscoverySource[]; scm_error?: string; restore_pending?: boolean; runtime?: Row;
}

const sourceStates: Record<string, [string, string]> = {
  not_configured: ['尚未配置', ''], misconfigured: ['配置异常', 'amber'],
  queued: ['列表检查已排队', 'blue'], error: ['列表检查失败', 'amber'],
  pending_initial_sync: ['等待首次列表检查', 'blue'],
  watch_only: ['仅观察产物', ''], disabled: ['仅观察产物', ''],
}

function ScmTag({ source }: { source: DiscoverySource }) {
  const [label, tone] = source.status === 'synced'
    ? !source.discovery_enabled ? sourceStates.watch_only
      : source.discovery_coverage === 'confirmed' ? ['列表检查成功', 'green'] : ['列表覆盖待核对', 'amber']
    : sourceStates[source.status] || (source.configured ? ['列表状态未知', 'amber'] : sourceStates.not_configured)
  return <Tag tone={tone}>{label}</Tag>
}

const scmTransports: Record<string, string> = { glab: 'glab', ssh: 'SSH', http: 'HTTP' }

function ScmSourceFacts({ source }: { source: DiscoverySource }) {
  const transport = source.transport && scmTransports[source.transport]
  const instance = [source.instance, transport].filter(Boolean).join(' · ')
  return <>
    {instance && <div className="tiny muted operations-error-line">{instance}</div>}
    {source.discovery_coverage === 'confirmed' && <div className="tiny muted">近期列表覆盖已确认</div>}
    {source.checked_at && source.checked_at !== source.last_success_at && <div className="tiny muted">最近列表检查 · <time dateTime={source.checked_at}>{stamp(source.checked_at)}</time></div>}
    {source.last_success_at && <div className="tiny muted">最近成功检查列表 · <time dateTime={source.last_success_at}>{stamp(source.last_success_at)}</time></div>}
    {source.last_error && <div className="source-note operations-error-line">{source.last_error}</div>}
  </>
}

function Diagnostics({ target, targetKind }: { target: string; targetKind: string }) {
  const { navigate, open } = useApp()
  const runs = useList(withQuery('/runs', { limit: '30', reconcile: 'true', target, target_kind: targetKind }))
  const system = useData<Doctor>('/doctor', signal => api<Doctor>('/doctor', { signal }))
  const artifacts = useList<{ items: Artifact[]; next_cursor?: string }>('/delivery?audience=all&view=sync&limit=20')
  const issues = artifacts.data?.items || []
  return <div className="stack operations-panels">
    <div className="panel">
      <div className="panel-head"><h3>待核对的执行</h3>
        <button className="link" type="button" onClick={runs.reload}><Icon name="refresh" size={13} /> 刷新</button>
      </div>
      <State loading={runs.loading && !runs.data} error={runs.error} empty={!runs.loading && !runs.data?.items.length ? '暂无已知的待核对执行' : undefined} />
      <RunRows runs={runs.data?.items || []} />
      <Pagination previous={runs.previous} next={runs.next} />
    </div>
    <section className="panel" aria-labelledby="diagnostic-discovery-title">
      <div className="panel-head"><h3 id="diagnostic-discovery-title">来源列表检查</h3></div>
      <State loading={system.loading && !system.data} error={system.error || system.data?.scm_error} retry={system.reload} />
      {system.data?.scm?.some(source => source.discovery_enabled) && <div className="panel-row tiny muted">范围由配置中的账号、项目和活动窗口决定。</div>}
      {(system.data?.scm || []).map(source => <div className="panel-row row" key={source.provider}>
        <Icon name="git" size={15} />
        <div className="grow operations-min"><div className="bold small">{discoveryProviderName(source.provider)}</div>
          <ScmSourceFacts source={source} />
        </div>
        <ScmTag source={source} />
      </div>)}
    </section>
    <section className="panel" aria-labelledby="diagnostic-details-title">
      <div className="panel-head"><h3 id="diagnostic-details-title">产物详情待核对</h3>
        <button className="link" type="button" onClick={() => navigate('delivery', new URLSearchParams({ audience: 'all', view: 'sync' }))}>查看代码交付 <Icon name="chevron" size={13} /></button>
      </div>
      {issues.length > 0 && <div className="panel-row tiny muted">当前活动范围内的可见产物。打开详情可刷新该项缓存。</div>}
      <State loading={artifacts.loading && !artifacts.data} error={artifacts.error} retry={artifacts.reload}
        empty={artifacts.data && !issues.length ? artifacts.previous ? '本页暂无待核对的产物' : '当前活动范围内暂无已登记产物需要核对详情' : undefined} />
      {issues.map(artifact => <button className="panel-row row clickable operations-row" key={artifact.id} type="button"
        onClick={() => open('artifact', artifact.id)}>
        <Icon name="alert" size={15} />
        <div className="grow operations-min"><div className="bold small operations-title">{artifactRef(artifact)} · {artifact.title}</div>
          <div className="tiny muted">{[platformName(artifact), artifact.project].filter(Boolean).join(' · ')}</div>
          {artifact.checked_at && <div className="tiny muted">最近详情检查 · <time dateTime={artifact.checked_at}>{stamp(artifact.checked_at)}</time></div>}
          {artifact.last_error && <div className="source-note operations-error-line">{artifact.last_error}</div>}
        </div>
        <Freshness artifact={artifact} />
        <Icon name="chevron" size={14} />
      </button>)}
      <Pagination previous={artifacts.previous} next={artifacts.next} />
    </section>
    {system.data?.runtime && <div className="panel">
      <div className="panel-head"><h3>运行环境</h3></div>
      <SettingsRow label="Work Agent · Codex" desc={system.data.runtime.worker?.reason}><RuntimeTag runtime={system.data.runtime.worker} /></SettingsRow>
      <SettingsRow label="自动 Manager · DSH" desc={system.data.runtime.manager?.reason}><RuntimeTag runtime={system.data.runtime.manager} /></SettingsRow>
    </div>}
  </div>
}

export function Activity() {
  const { navigate, query } = useApp()
  const { tab, requested } = readActivityView(query)
  const target = query.get('target') || query.get('object_id') || ''
  const executionTabs = ['runs', 'pending', 'diagnostics']
  const targetKind = executionTabs.includes(tab) ? query.get('target_kind') || '' : ''
  const requestedKind = query.get('kind') || ''
  const kind = requestedKind && !requestedKind.includes('.') && requested === 'updates' ? `update.${requestedKind}` : requestedKind
  const category = query.get('category') === 'planning' && tab === 'operations' ? 'planning' : tab
  const runFilter = tab === 'runs' && ['in-progress', 'reconcile'].includes(query.get('runs') ?? '') ? query.get('runs')! : ''
  const allInputs = tab === 'pending' && query.get('inputs') === 'all'
  const executionFilterKey = JSON.stringify([target, targetKind, runFilter, allInputs])
  function selectTab(value: string) {
    const params = new URLSearchParams({ tab: value })
    if (target) params.set('target', target)
    if (targetKind && executionTabs.includes(value)) params.set('target_kind', targetKind)
    navigate('activity', params)
  }
  function setExecutionFilter(filter: string, value?: string) {
    const next = new URLSearchParams(query)
    if (value) next.set(filter, value)
    else next.delete(filter)
    navigate('activity', next)
  }
  function clearTargetFilter() {
    const next = new URLSearchParams(query)
    next.delete('target')
    next.delete('object_id')
    next.delete('target_kind')
    navigate('activity', next)
  }
  return <>
    <PageHeader title="动态与执行" subtitle="重要业务变化和共享事实；运行记录按需查看，不占据日常注意力。">
      <button className="btn" type="button" onClick={() => navigate('settings')}><Icon name="settings" size={15} /> 系统设置</button>
    </PageHeader>
    <nav className="tabs" aria-label="动态与执行分类">
      {activityTabs.map(([value, label]) => <button className={`tab ${value === tab ? 'active' : ''}`} type="button" key={value}
        aria-current={value === tab ? 'page' : undefined} onClick={() => selectTab(value)}>{label}</button>)}
    </nav>
    {(target || targetKind) && <div className="toolbar"><Tag>{target || (targetKind === 'manager' ? 'Manager' : targetKind)}</Tag>
      <button className="link" type="button" onClick={clearTargetFilter}>清除关联筛选</button></div>}
    {tab === 'runs' ? <RunsList key={executionFilterKey} target={target} targetKind={targetKind} filter={runFilter}
      clearFilter={() => setExecutionFilter('runs')} />
      : tab === 'pending' ? <PendingList key={executionFilterKey} target={target} targetKind={targetKind} allInputs={allInputs}
        toggleInputFilter={() => setExecutionFilter('inputs', allInputs ? undefined : 'all')} />
      : tab === 'diagnostics' ? <Diagnostics key={executionFilterKey} target={target} targetKind={targetKind} />
      : <ActivityFeed key={JSON.stringify([category, target, kind])} category={category} target={target} filter={kind} />}
  </>
}

function useRunRefresh(active: boolean, reload: () => void) {
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => { if (document.visibilityState === 'visible') reload() }, 5000)
    return () => window.clearInterval(timer)
  }, [active, reload])
}

type HistoricalRunReview = {
  projects_created: { id: string; title: string; recorded_at: string }[]
  cause?: { attempt: number; command: string; endpoint: string; reason: string; source: string }
}

const historicalChannelReasons: Record<string, string> = {
  'operation not permitted': '系统拒绝网络操作',
  'permission denied': '没有网络操作权限',
  'connection refused': '连接被拒绝',
  'network is unreachable': '网络不可达',
  'no route to host': '没有到主机的路由',
  'connection timed out': '连接超时',
  'i/o timeout': '连接超时',
}

function projectSearchHint(prompt: string | undefined) {
  return prompt?.trim().match(/^(?:(?:请(?:帮我)?|帮我)\s*)?(?:创建|新建)\s*(?:一个\s*(?:叫(?:做)?\s*)?)?[「“"']?([^「」“”"'\n，,。；;？！!?]{1,80}?)[」”"']?\s*的?\s*项目(?:吧)?[。！!]?$/)?.[1]?.trim()
}

function HistoricalRunFacts({ review, run }: { review: HistoricalRunReview; run: Row }) {
  const { open, navigate } = useApp()
  const cause = review.cause
  const projectName = projectSearchHint(run.prompt)
  const projectPath = withQuery('/missions', { kind: 'project', q: projectName })
  const current = useData(projectPath, signal => listAll(projectPath, signal), Boolean(projectName))
  const matches = current.data?.filter(project => project.title.trim().toLowerCase() === projectName?.toLowerCase())
  const attributable = new Set(review.projects_created.map(project => project.id))
  return <>
    <Section title="执行失败原因"><div className="note">
      <p>进程已退出，PMC 没有收到 Checkpoint。</p>
      {cause ? <><p>第 {cause.attempt} 次尝试中的 <code>pmc {cause.command}</code> 未能连接 {cause.endpoint}，{historicalChannelReasons[cause.reason] ?? cause.reason}。</p>
        {cause.command === 'context' && <p>现存记录不足以确定 Checkpoint 的提交情况。</p>}
        <p className="source-note">来源 · Codex 原生会话中的命令结果</p></> :
        <p>未收到 Checkpoint 的具体原因未知。现存记录不足以确定命令是否失败或交接为何遗漏。</p>}
    </div></Section>
    <Section title="业务结果"><div className="note">
      <p>{run.needs_review ? '本轮缺少交接，业务结果待核对。' : '本轮缺少交接，业务结果仍未确认。'}</p>
      {review.projects_created.length ? <>
        <p>PMC 记录了本轮创建、目前为项目的条目。</p>
        {review.projects_created.map(project => <div className="operations-targets" key={project.id}>
          <button className="link" type="button" onClick={() => open('mission', project.id)}>{project.title || project.id}</button>
          <span className="source-note">创建记录 · {stamp(project.recorded_at)}</span>
        </div>)}
      </> : projectName && <p>PMC 没有可归于本轮的项目创建记录。</p>}
    </div></Section>
    {(projectName || review.projects_created.length > 0) && <Section title="当前项目"><div className="note">
      {projectName && <>
        <State loading={current.loading && !current.data} error={current.error} retry={current.reload} />
        {!current.error && matches?.length === 0 && <p>当前项目清单没有名为「{projectName}」的项目。</p>}
        {!current.error && Boolean(matches?.length) && <>
          <p>当前项目清单有同名项目。创建归属请查阅上方的创建记录。</p>
          {matches?.map(project => <div key={project.id}>
            {attributable.has(project.id) ? project.title :
              <button className="link" type="button" onClick={() => open('mission', project.id)}>{project.title}</button>}
            <span className="source-note"> · {project.id}</span>
          </div>)}
        </>}
      </>}
      <button className="link" type="button" onClick={() => navigate('missions', new URLSearchParams({ kind: 'project', ...(projectName ? { q: projectName } : {}) }))}>查看项目清单</button>
    </div></Section>}
    {run.target_kind === 'work' && <Section title="关联工作"><div className="note">
      <p>如果这项工作是误派发的，请在工作详情将业务状态改为「已取消」。</p>
      <button className="link" type="button" onClick={() => open('work', run.target)}>打开关联工作</button>
    </div></Section>}
  </>
}

type CodexUsage = {
  input_tokens?: number
  cached_input_tokens?: number
  output_tokens?: number
  reasoning_output_tokens?: number
}

const tokenCountFormat = new Intl.NumberFormat('zh-CN')

function CodexUsageSummary({ usage }: { usage: CodexUsage }) {
  const { input_tokens: input, cached_input_tokens: cached, output_tokens: output, reasoning_output_tokens: reasoning } = usage
  const total = input === undefined || output === undefined ? undefined : input + output
  return <>
    <div className="small muted">Codex 本次尝试上报</div>
    <div>输入 {input === undefined ? '未知' : tokenCountFormat.format(input)}{cached !== undefined && `（含缓存 ${tokenCountFormat.format(cached)}）`}
      {' · '}输出 {output === undefined ? '未知' : tokenCountFormat.format(output)}{reasoning !== undefined && `（含推理 ${tokenCountFormat.format(reasoning)}）`}
      {total !== undefined && Number.isSafeInteger(total) && ` · 合计 ${tokenCountFormat.format(total)}`}</div>
  </>
}

export function RunDetail({ id }: { id: string }) {
  const { open, notify } = useApp()
  const path = `/runs/${encodeURIComponent(id)}`
  const runRecord = useData<Row>(path, (signal) => api(path, { signal }))
  const run = runRecord.data
  const model = run?.model_selection
  const sessionID: string | undefined = run?.session_id
  const sessionRecord = useData<Row | undefined>(`run-session:${sessionID}`, () =>
    sessionID ? api<Row>(`/sessions/${encodeURIComponent(sessionID)}`) : Promise.resolve(undefined))
  const { act, busy, error } = useOperationAction(runRecord.reload)
  const [control, setControl] = useState<'cancel' | 'reconcile' | 'retry' | ''>('')
  const [inactive, setInactive] = useState(false)
  const [retry, setRetry] = useState(false)
  useRunRefresh(Boolean(run && !run.location_reason && ['queued', 'starting', 'running'].includes(run.status)), runRecord.reload)
  if (!run) return <State loading={runRecord.loading} error={runRecord.error} retry={runRecord.reload} />
  const session = sessionRecord.data
  const ended = Boolean(run.ended_at)
  const canCancel = run.status === 'queued' || runtimeActive(run)
  const canReconcile = Boolean(run.needs_review || run.status === 'unknown' || (run.waiting?.code === 'reconcile' && run.waiting.run_id === run.id))
  const retryableInputs = run.retryable_parked_inputs ?? 0
  const canRetry = !canReconcile && retryableInputs > 0
  const retryingInputs = control === 'retry'
  const canTakeOver = !run.manual_hold && ['queued', 'starting', 'running'].includes(run.status)
  const canResume = run.manual_hold && !run.needs_review && run.status !== 'unknown' && !run.error?.startsWith('cancellation requested')
  const instruction = run.checkpoint
  const readOnly = run.profile === 'pmc-readonly'
  const duration = runDuration(run)
  const role = runRole(run)
  const waiting = run.waiting
  const waitLabel = queueLabels[waiting?.code]?.[0]
  const historical: HistoricalRunReview | undefined = run.historical_review
  const visibleRunError = run.status === 'queued' && waitLabel ? undefined : run.error
  const modelFacts: [string, ReactNode][] = [
    ['已选模型与推理力度', model?.model ? <>{model.preset_id ? `${model.preset_id} · ` : ''}<code>{model.model}</code>{model.effort ? ` · ${model.effort}` : ''}{model.locked ? ' · 已锁定' : ''}</> : '未记录具体模型选择'],
    ['实际模型与推理力度', '本次执行记录未上报'],
    ['Token 用量', run.codex_usage ? <CodexUsageSummary usage={run.codex_usage} />
      : run.profile === 'codex' && run.role === 'worker' && !ended && ['queued', 'starting', 'running'].includes(run.status)
        ? <><div>暂无用量或账单记录</div><div className="small muted">Codex 用量在执行结束后可见（如有上报）</div></>
        : '暂无用量或账单记录'],
  ]
  const runtimeFacts: [string, ReactNode][] = []
  if (model) {
    if (model.model_role) runtimeFacts.push(['请求的模型用途', model.model_role])
    runtimeFacts.push(['模型选择来源', modelSelectionSources[model.source] ?? model.source], ['模型选择理由', model.reason])
    if (model.selected_by_run_id) runtimeFacts.push(['选择来源 Run', <button className="link mono" type="button"
      onClick={() => open('run', model.selected_by_run_id)}>{model.selected_by_run_id}</button>])
  }
  runtimeFacts.push(
    ['归属工作', run.work_id ? <button type="button" className="link" onClick={() => open('work', run.work_id)}>{run.work_id}</button> : '未关联具体工作'],
    ['原执行主机', run.execution_host || session?.host], ['工作目录', run.cwd || session?.cwd],
    ['本机接续', run.location_reason === 'foreign_host' ? '历史记录 · 原会话位于其他主机' : run.location_reason === 'missing_directory' ? '历史记录 · 原工作目录不可用' : run.attach ? '可打开本机执行入口' : run.status === 'queued' ? '已排队，尚未启动' : '暂无已确认的本机执行入口'],
    ['原生会话', session?.native_id ? <code>{session.native_id}</code> : sessionID ? '尚未获取原生 Session ID' : undefined],
  )
  const copyAttach = async () => {
    try {
      await navigator.clipboard.writeText(run.attach)
      notify('已复制 Attach 指令')
    } catch {
      notify('可在原生执行入口手动复制指令')
    }
  }
  return <>
    <div className="eyebrow">{!readOnly && role && `${role} · `}{profileOf(run)}{run.independent ? ' · 独立委托' : ''}</div>
    <h1>{runTitle(run)}</h1>
    <div className="row operations-targets"><RunTag run={run} showStatus />{run.location_reason && <Tag>历史 · 本机不可接续</Tag>}</div>
    {duration && <p className="small">{duration}</p>}
    {!readOnly && <Facts entries={modelFacts} />}
    {runRecord.error && <ErrorNote>{runRecord.error}</ErrorNote>}
    {historical && <HistoricalRunFacts review={historical} run={run} />}
    {visibleRunError && (!historical || visibleRunError.includes('reminder unavailable:')) && <ErrorNote>{visibleRunError}</ErrorNote>}
    {error && <ErrorNote>{error}</ErrorNote>}
    {waitLabel && !historical && <Section title={waitLabel}><div className="note">
      <QueueExplanation reason={waiting} runID={run.id} shownMessage={visibleRunError} />
    </div></Section>}
    {(control === 'reconcile' || retryingInputs) && <Section title={retryingInputs ? '重新入队保留输入' : '核对执行'}>
      <div className="note"><p>确认进程实际已结束，并对照外部结果检查未处理的输入。</p>
        {retryingInputs && <p className="source-note">当前有 {retryableInputs} 项保留输入可重新入队。</p>}
        <label className="operations-check"><input className="check" type="checkbox" checked={inactive} onChange={event => setInactive(event.target.checked)} /> 我已确认原执行不再运行</label>
        {!retryingInputs && <>
          <label className="operations-check"><input className="check" type="checkbox" checked={retry} onChange={event => setRetry(event.target.checked)} /> 将未处理的输入重新入队</label>
          {historical && <p className="source-note">默认保留输入供查阅。仅在确认仍需执行时勾选重新入队。</p>}
        </>}
      </div>
      <div className="modal-actions">
        <button className="btn" type="button" onClick={() => { setControl(''); setInactive(false); setRetry(false) }}>取消</button>
        <button className="btn primary" type="button" disabled={!inactive || Boolean(busy)} onClick={async () => {
          const requeue = retry || retryingInputs
          if (await act(`${path}/reconcile`, result => {
            if (!requeue || result.requeued_inputs === undefined) return '已登记核对结果'
            return result.requeued_inputs > 0 ? `已重新入队 ${result.requeued_inputs} 项输入` : '没有仍可重新入队的输入'
          }, { confirmed_inactive: inactive, retry: requeue })) {
            setControl(''); setInactive(false); setRetry(false)
          }
        }}>{retryingInputs ? '确认重新入队' : '登记核对'}</button>
      </div>
    </Section>}
    {control === 'cancel' && <Section title={run.status === 'queued' ? '取消排队' : '停止执行'}>
      <div className="note">{run.status === 'queued' ? '确认后撤销此执行请求。' : '确认后请求原生 Runtime 停止进程。已经发生的外部动作需要核对。'}</div>
      <div className="modal-actions">
        <button className="btn" type="button" onClick={() => setControl('')}>返回</button>
        <button className="btn primary" type="button" disabled={Boolean(busy)} onClick={async () => {
          if (await act(`${path}/cancel`, run.status === 'queued' ? '已取消排队' : '已确认执行停止')) setControl('')
        }}>{run.status === 'queued' ? '取消执行请求' : '确认停止'}</button>
      </div>
    </Section>}
    {!control && !run.location_reason && <div className="modal-actions operations-actions">
      <button className="btn" type="button" onClick={runRecord.reload}><Icon name="refresh" size={14} /> 刷新</button>
      {canCancel && <button className="btn" type="button" disabled={Boolean(busy)} onClick={() => setControl('cancel')}>{run.status === 'queued' ? '取消排队' : '停止执行'}</button>}
      {canTakeOver && <button className="btn" type="button" disabled={Boolean(busy)} onClick={() => void act(`${path}/takeover`, '已暂停自动处理')}>手动接管</button>}
      {canResume && <button className="btn" type="button" disabled={Boolean(busy)} onClick={() => void act(`${path}/resume`, '已恢复自动处理')}>恢复自动处理</button>}
      {canReconcile && <button className="btn primary" type="button" disabled={Boolean(busy)} onClick={() => setControl('reconcile')}><Icon name="checkcircle" size={14} /> 核对执行</button>}
      {canRetry && <button className="btn primary" type="button" disabled={Boolean(busy)} onClick={() => setControl('retry')}>重新入队保留输入</button>}
    </div>}
    {instruction && <Section title={readOnly ? '核对回执' : '本轮交接'}><div className="note">
      <div className="operations-preserve">{instruction.summary}</div>
      {instruction.next && <p className="source-note operations-preserve">{readOnly ? '核对时原工作已记录的交接' : '下一步'} · {instruction.next}</p>}
      {!!instruction.unprocessed?.length && <p className="source-note">保留 {instruction.unprocessed.length} 项未处理输入</p>}
      {run.handoff_schedule_id && <button className="link" type="button" onClick={() => open('schedule', run.handoff_schedule_id)}>查看关联安排 <Icon name="chevron" size={13} /></button>}
    </div></Section>}
    {run.prompt && <p className="desc operations-preserve">{run.prompt}</p>}
    <Facts entries={[
      ['Run', <code>{run.id}</code>], ['关联责任', historical && run.target_kind === 'work' ? undefined : <TargetLink row={run} />],
      ['执行载体', readOnly ? profileOf(run) : run.execution_ref || undefined],
      ...(readOnly ? [] : runtimeFacts),
      ['请求时间', stamp(run.requested_at || run.created_at)], ['提交时间', stamp(run.submitted_at)],
      ['开始时间', stamp(run.started_at)], ['结束时间', stamp(run.ended_at)],
      ['Checkpoint', instruction ? <Tag tone={run.status === 'finished' ? 'green' : 'blue'}>{run.status === 'finished' ? '已结算' : '已登记交接'}</Tag>
        : run.status === 'queued' ? '尚未执行' : ended || canReconcile ? <Tag tone="amber">未结算</Tag> : '本轮尚未提交'],
    ]} />
    {sessionRecord.error && <ErrorNote>{sessionRecord.error}</ErrorNote>}
    {!readOnly && <Section title="原生执行入口">
      <div className="note">
        {run.attach ? <>
          <p className="operations-native">{run.execution_host && <span className="muted">{run.execution_host} · </span>}<code>{run.attach}</code></p>
          <button className="link" type="button" onClick={() => void copyAttach()}><Icon name="copy" size={14} /> 复制 Attach 指令</button>
        </> : <>
          <div>{run.status === 'queued' ? '尚未启动原生执行。' : '当前没有已确认的原生执行入口。'}</div>
          <p className="source-note">查询执行事实 · <code>pmc run get {run.id}</code></p>
        </>}
      </div>
    </Section>}
  </>
}

function SettingsRow({ label, desc, children }: { label: string; desc?: ReactNode; children: ReactNode }) {
  return <div className="settings-row"><div className="operations-min"><div className="label">{label}</div>{desc && <div className="desc">{desc}</div>}</div>{children}</div>
}

function RuntimeTag({ runtime }: { runtime: Row | undefined }) {
  if (!runtime) return <Tag>未知</Tag>
  return runtime.available ? <Tag tone="green">程序可用</Tag> : <Tag tone="amber">不可用</Tag>
}

type Concurrency = { work: number; urgent: number; manager: number; revision: number; source: string }

function ConcurrencyForm({ current, changed, reload }: { current: Concurrency; changed: () => void; reload: () => void }) {
  const { notify } = useApp()
  const [work, setWork] = useState(String(current.work))
  const [urgent, setUrgent] = useState(String(current.urgent))
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState('')
  const locked = current.source === 'disabled'
  const dirty = String(current.work) !== work || String(current.urgent) !== urgent
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!dirty || saving || locked) return
    setSaving(true)
    setError('')
    try {
      await write('PATCH', '/runtime/concurrency', { work: Number(work), urgent: Number(urgent), revision: current.revision })
      notify('已保存并发配置')
      changed()
    } catch (cause) {
      setError(textError(cause))
    } finally {
      setSaving(false)
    }
  }
  return <form className="operations-concurrency" onSubmit={submit}>
    <SettingsRow label="普通执行槽" desc="Work Agent 的常规容量">
      <input aria-label="普通执行槽" type="number" min={1} max={100} step={1} disabled={locked} value={work} onChange={event => setWork(event.target.value)} required />
    </SettingsRow>
    <SettingsRow label="加急执行槽" desc="普通容量用尽时的额外槽">
      <input aria-label="加急执行槽" type="number" min={0} max={50} step={1} disabled={locked} value={urgent} onChange={event => setUrgent(event.target.value)} required />
    </SettingsRow>
    <SettingsRow label="自动 Manager" desc="独立执行容量"><Tag>{current.manager} 个</Tag></SettingsRow>
    {error && <div className="panel-row"><ErrorNote>{error}</ErrorNote><button className="link" type="button" onClick={reload}>重新读取配置</button></div>}
    <div className="settings-row">
      <span className="small muted">{locked ? '当前运行环境暂停' : current.source === 'database' ? '工作区配置' : '服务器配置'}</span>
      <button className="btn small primary" type="submit" disabled={!dirty || saving || locked}>{saving ? '正在保存…' : '保存配置'}</button>
    </div>
  </form>
}

export function Settings() {
  const { theme, toggleTheme, authorize, signOut, signingOut, authenticated, refresh, authRevision, query } = useApp()
  const system = useData<Doctor>('/doctor', () => api<Doctor>('/doctor'))
  const concurrency = useData<Concurrency>('/runtime/concurrency', () => api<Concurrency>('/runtime/concurrency'))
  const doctor = system.data
  const panel = query.get('panel')
  useEffect(() => {
    if (panel) document.getElementById(`settings-panel-${panel}`)?.scrollIntoView({ block: 'start' })
  }, [panel])
  return <>
    <PageHeader title="设置" subtitle="独立控制面与可选执行能力。">
      <button className="btn" type="button" onClick={refresh}><Icon name="refresh" size={14} /> 刷新状态</button>
    </PageHeader>
    <State loading={system.loading && !doctor} error={system.error} />
    {doctor?.restore_pending && <ErrorNote>备份恢复完成后，自动运行处于暂停状态，等待服务器管理员完成核对。</ErrorNote>}
    <div className="settings-grid">
      <section className="panel" id="settings-panel-environment">
        <div className="panel-head"><h3>工作环境</h3><Icon name="server" /></div>
        <SettingsRow label="PMC Server" desc={doctor ? `Go · Chi · SQLite ${doctor.database?.sqlite_version || ''} / WAL` : 'Go · Chi · SQLite / WAL'}>
          <Tag tone={doctor?.status === 'ok' ? 'green' : ''}>{doctor?.status === 'ok' ? '健康' : '未知'}</Tag>
        </SettingsRow>
        {doctor?.scm_error && <div className="panel-row"><ErrorNote>{doctor.scm_error}</ErrorNote></div>}
        {['gitlab', 'gerrit'].map(provider => {
          const binding = doctor?.scm?.find(source => source.provider === provider)
          return <SettingsRow key={provider} label={`${discoveryProviderName(provider)} 列表检查`}
            desc={binding && <ScmSourceFacts source={binding} />}>
            {binding ? <ScmTag source={binding} /> : <Tag>未知</Tag>}
          </SettingsRow>
        })}
      </section>
      <section className="panel" id="settings-panel-concurrency">
        <div className="panel-head"><h3>调度与并发</h3><Icon name="clock" /></div>
        <State loading={concurrency.loading && !concurrency.data} error={concurrency.error} retry={concurrency.reload} />
        {concurrency.data && <ConcurrencyForm current={concurrency.data} key={concurrency.data.revision}
          changed={refresh} reload={concurrency.reload} />}
      </section>
      <section className="panel" id="settings-panel-runtime">
        <div className="panel-head"><h3>Runtime</h3><Icon name="terminal" /></div>
        <SettingsRow label="Herdr Core · Codex" desc={doctor?.runtime?.worker?.reason || 'Work Agent · 本机可选执行程序'}><RuntimeTag runtime={doctor?.runtime?.worker} /></SettingsRow>
        <SettingsRow label="DSH Headless" desc={doctor?.runtime?.manager?.reason || '自动 Manager · 单次执行'}><RuntimeTag runtime={doctor?.runtime?.manager} /></SettingsRow>
      </section>
      <ModelSettings key={`model:${authRevision}`} />
      <section className="panel" id="settings-panel-appearance">
        <div className="panel-head"><h3>界面</h3><Icon name="sun" /></div>
        <SettingsRow label="外观" desc="适合长期使用的明暗主题">
          <button className="btn" type="button" onClick={toggleTheme}><Icon name={theme === 'dark' ? 'sun' : 'moon'} size={14} /> {theme === 'dark' ? '切换浅色' : '切换深色'}</button>
        </SettingsRow>
        <SettingsRow label="浏览器登录" desc={authenticated ? '此站点的标签页共享登录状态' : '需要时使用 API 令牌连接'}>
          <div className="row"><button className="btn small" type="button" disabled={signingOut} onClick={authorize}>{authenticated ? '更换令牌' : '设置令牌'}</button>
            {authenticated && <button className="link" type="button" disabled={signingOut} onClick={signOut}>{signingOut ? '正在退出…' : '退出登录'}</button>}</div>
        </SettingsRow>
      </section>
      <SCMSettings key={`scm:${authRevision}`} />
      <FeishuSettings key={`feishu:${authRevision}`} />
      {panel === 'feishu-pairing' && <FeishuPairing key={authRevision} />}
    </div>
  </>
}

function useManagerSession(enabled: boolean, visible: boolean, watchUnread: boolean, workID?: string) {
  const { authRevision, refresh } = useApp()
  const history = useManagerConversation(enabled, visible, watchUnread, workID)
  const projects = useExecutionProjects(enabled && !workID)
  const modelSettings = useModelSettings(enabled && !workID)
  const [draft, setDraft] = useState('')
  const [replyTo, setReplyTo] = useState<ManagerTurn>()
  const [profile, setProfile] = useState<ModelProfile | ''>('')
  const [model, setModel] = useState(() => modelDraftFrom())
  const [projectID, setProjectID] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [optionsOpen, setOptionsOpen] = useState(false)
  const [submissionRevision, setSubmissionRevision] = useState(0)
  const [confirmation, setConfirmation] = useState<{ id: string; error?: string }>()
  const [confirmed, setConfirmed] = useState<ReadonlySet<string>>(new Set())
  const [browserActions, setBrowserActions] = useState<BrowserAction[]>([])
  const attempts = useRef(new Map<string, string>())
  const localRequests = useRef(new Set<string>())
  const activeAuth = useRef(authRevision)
  activeAuth.current = authRevision

  const launcherPreset = !workID ? modelSettings.data?.presets.find(preset => preset.id === model.model_preset && preset.launcher) : undefined
  const presetRole = launcherPreset ? 'worker' as const : undefined
  let modelConflict = ''
  if (launcherPreset && model.model_role === 'manager') {
    modelConflict = 'Manager 不能使用此 Worker 入口预设。'
  } else if (launcherPreset && profile && profile !== launcherPreset.profile) {
    modelConflict = `该预设要求 ${modelProfileLabels[launcherPreset.profile]} Runtime。`
  }

  useEffect(() => {
    setReplyTo(undefined)
    localRequests.current.clear()
    setBrowserActions([])
    setConfirmation(undefined)
    setConfirmed(new Set())
    setBusy(false)
  }, [authRevision])

  useEffect(() => {
    const ready: BrowserAction[] = []
    let changedWorkspace = false
    for (const turn of history.turns) {
      if (turn.state === 'queued' || turn.state === 'thinking' || !localRequests.current.delete(turn.request_id)) continue
      if (turn.project_id || (turn.action?.status === 'completed' && !turn.action.ui)) changedWorkspace = true
      const action = turn.action?.ui
      if (visible && action && action.kind !== 'copy_reference') ready.push(action)
    }
    if (ready.length > 0) setBrowserActions(previous => [...previous, ...ready])
    if (!visible) setBrowserActions(previous => previous.length ? [] : previous)
    if (changedWorkspace) refresh()
  }, [history.turns, refresh, visible])

  async function submit(event: FormEvent<HTMLFormElement>, focus?: ManagerFocus) {
    event.preventDefault()
    const text = draft.trim()
    if (!text || busy || modelConflict) return
    if ([...text].length > 8000) {
      setError('消息最多 8,000 字符。')
      return
    }
    const body = {
      text, profile,
      ...modelDispatchFields({ ...model, model_role: model.model_role || presetRole || '' }),
      ...(replyTo?.project_delegation
        ? { reply_to_turn: replyTo.id, project_id: replyTo.project_delegation.project_id }
        : { ...(focus ? { focus } : {}), ...(projectID ? { project_id: projectID } : {}) }),
    }
    const payload = JSON.stringify(body)
    const id = attempts.current.get(payload) ?? requestID()
    attempts.current.set(payload, id)
    setBusy(true)
    setError('')
    try {
      const turn = await write<ManagerTurn>('POST', managerMessagesPath, { ...body, request_id: id })
      if (authRevision !== activeAuth.current) return
      localRequests.current.add(id)
      history.record(turn)
      setDraft('')
      setReplyTo(undefined)
      setModel(previous => ({ ...previous, model_reason: '' }))
      attempts.current.delete(payload)
      setSubmissionRevision(count => count + 1)
    } catch (cause) {
      if (authRevision === activeAuth.current) setError(textError(cause))
    } finally {
      if (authRevision === activeAuth.current) setBusy(false)
    }
  }

  async function confirm(id: string, stop?: ManagerTurn['project_delegation']) {
    if (busy || (!stop && confirmed.has(id))) return
    const body = stop ? { text: '停止此回执对应的持续委托。', confirm_turn_id: stop.accepted_turn, project_id: stop.project_id,
      stop_delegation_revision: stop.revision } : { text: '确认执行已预览的操作。', confirm_turn_id: id }
    const payload = JSON.stringify(body)
    const request = attempts.current.get(payload) ?? requestID()
    attempts.current.set(payload, request)
    setBusy(true)
    setConfirmation({ id })
    try {
      const turn = await write<ManagerTurn>('POST', managerMessagesPath, { ...body, request_id: request })
      if (authRevision !== activeAuth.current) return
      localRequests.current.add(request)
      history.record(turn)
      attempts.current.delete(payload)
      if (stop) {
        const source = await api<ManagerTurn>(`${managerMessagesPath}/${encodeURIComponent(id)}`)
        if (authRevision !== activeAuth.current) return
        history.record(source)
      } else setConfirmed(previous => new Set(previous).add(id))
      setConfirmation(undefined)
      setSubmissionRevision(count => count + 1)
    } catch (cause) {
      if (authRevision === activeAuth.current) setConfirmation({ id, error: textError(cause) })
    } finally {
      if (authRevision === activeAuth.current) setBusy(false)
    }
  }

  return { history, projects, projectID, setProjectID, draft, setDraft, replyTo, setReplyTo, profile, setProfile, modelSettings, model, setModel, presetRole, modelConflict,
    busy, error, optionsOpen, setOptionsOpen, submit, submissionRevision, confirmation, confirm, confirmed, browserActions, setBrowserActions }
}

const ManagerContext = createContext<ReturnType<typeof useManagerSession> | null>(null)

export function ManagerSession({ enabled, visible, watchUnread, workID, children }: { workID?: string; enabled: boolean; visible: boolean; watchUnread: boolean; children: ReactNode }) {
  const session = useManagerSession(enabled, visible, watchUnread, workID)
  return <ManagerContext.Provider value={session}>{children}</ManagerContext.Provider>
}

export function ManagerLauncher({ drawer, buttonRef, onOpen }: {
  drawer?: boolean; buttonRef: Ref<HTMLButtonElement>; onOpen(opener: HTMLButtonElement): void
}) {
  const session = useContext(ManagerContext)
  if (!session) throw new Error('Manager session is missing')
  const { unread } = session.history
  return <button className={drawer ? 'iconbtn drawer-chat-launcher' : 'manager-launcher btn'} type="button"
    aria-label="打开 Manager Chat" aria-description={unread.item ? '有未读结果或待处理事项' : undefined}
    title={drawer ? 'Manager Chat' : undefined} aria-haspopup="dialog" ref={buttonRef}
    onClick={event => onOpen(event.currentTarget)}>
    <span className="manager-launcher-icon" aria-hidden="true"><Icon name="chat" />
      {unread.item && <span className="manager-unread-dot" />}
    </span>
    {!drawer && 'Manager Chat'}
  </button>
}

export function Manager({ floating = false, workID, focus, onRemoveFocus, onOpenDetail, onMinimize }: {
  floating?: boolean
  workID?: string
  focus?: ManagerFocus
  onRemoveFocus?(): void
  onOpenDetail(kind: ManagerDetailKind, id: string, tab?: DetailTab): void
  onMinimize(): void
}) {
  const { navigate } = useApp()
  const session = useContext(ManagerContext)
  if (!session) throw new Error('Manager session is missing')
  const { history, projects, projectID, setProjectID, draft, setDraft, replyTo, setReplyTo, profile, setProfile, modelSettings, model, setModel, presetRole, modelConflict,
    busy, error, optionsOpen, setOptionsOpen, submit, submissionRevision, confirmation, confirm, confirmed, browserActions, setBrowserActions } = session
  const composerInput = useRef<HTMLTextAreaElement>(null)
  const openedWorkTitle = useWorkChatTitle(workID)
  const receiptWorkTitle = workID ? history.head.data?.items.filter(turn => turn.work_id === workID && turn.work_title).at(-1)?.work_title : undefined
  const workTitle = workDisplayName(receiptWorkTitle || openedWorkTitle, '')
  const applyBrowserAction = useBrowserAction(onOpenDetail)
  useEffect(() => {
    const browserAction = browserActions[0]
    if (!browserAction || !history.visible) return
    setBrowserActions(previous => previous.slice(1))
    applyBrowserAction(browserAction)
  }, [applyBrowserAction, browserActions, history.visible, setBrowserActions])
  const selectedProjectID = replyTo?.project_delegation?.project_id ?? projectID
  const project = projects.data?.find(item => item.id === selectedProjectID)
  const focusComposer = floating && !busy && !window.matchMedia('(pointer: coarse)').matches
  const unreadItem = history.unread.item
  const retryRead = history.unread.readError
  const conversation = <>
    {unreadItem && (retryRead || history.unread.selection?.item.id !== unreadItem.id) &&
      <div className="manager-unread-jump"><button className="btn small" type="button" onClick={retryRead
        ? () => void history.unread.markViewed(unreadItem.id, true) : history.unread.openUnread}>
        <span className="manager-unread-dot" aria-hidden="true" />{retryRead ? '重试标记已读' : '查看未读事项'}
      </button></div>}
    <ManagerHistory history={history} floating={floating} submissionRevision={submissionRevision} onOpenDetail={onOpenDetail}
      onReplyToDelegation={turn => {
        setReplyTo(turn)
        composerInput.current?.focus()
      }} onConfirm={confirm} confirmation={confirmation} confirmed={confirmed} busy={busy} applyBrowserAction={applyBrowserAction} />
  </>
  const options = <>
    <div className="operations-fields operations-manager-options">
      <label className="form-row"><span>执行 Runtime</span>
        <select aria-label="执行 Runtime" value={profile} onChange={event => setProfile(event.target.value as ModelProfile | '')} disabled={busy}>
          <option value="">使用角色默认或 Runtime 配置</option>
          <option value="dsh">DSH Headless</option>
          <option value="codex">Codex · Herdr Core</option>
        </select>
      </label>
      <label className="form-row"><span>关联项目</span>
        <ProjectSelect value={selectedProjectID} onChange={setProjectID} projects={projects.data} disabled={busy || Boolean(replyTo)} />
      </label>
      {projects.error && <div className="operations-field-wide"><State error={projects.error} retry={projects.reload} /></div>}
    </div>
    <ModelOptions draft={model} change={setModel} settings={modelSettings} profile={profile || 'dsh'} disabled={busy} presetRole={presetRole} />
  </>
  const composer = <form className="chat-composer" onSubmit={event => void submit(event, focus)}>
    {replyTo && <div className="tag manager-focus-chip"><span>回复原项目委托{project?.title && ` · ${project.title}`}</span>
      <button className="link" type="button" aria-label="取消引用委托" onClick={() => setReplyTo(undefined)} disabled={busy}><Icon name="x" size={13} /></button>
    </div>}
    {!replyTo && focus && <div className="tag manager-focus-chip"><span>关联{managerFocusLabel[focus.kind]} · <code>{focus.id}</code></span>
      <button className="link" type="button" aria-label="移除当前关联" onClick={onRemoveFocus} disabled={busy}><Icon name="x" size={13} /></button>
    </div>}
    <textarea ref={composerInput} aria-label="Manager 消息" data-autofocus={focusComposer || undefined} placeholder="查询记录、操作工作区或发起委托…"
      value={draft} onChange={event => setDraft(event.target.value)} disabled={busy} required
      onKeyDown={event => managerComposerKey(event, setDraft, () => event.currentTarget.form?.requestSubmit())} />
    {floating ? <details className="manager-float-options" open={optionsOpen}
      onToggle={event => setOptionsOpen(event.currentTarget.open)}>
      <summary>执行选项{profile && <span className="muted"> · {profileOf({ profile })}</span>}
        {selectedProjectID && <span className="muted"> · {project?.title ?? selectedProjectID}</span>}
        {(model.model_preset || model.model) && <span className="muted"> · {model.model_preset || model.model}</span>}
      </summary>
      <div className="manager-float-options-fields">{options}</div>
    </details> : options}
    {(modelConflict || error) && <ErrorNote>{modelConflict || error}</ErrorNote>}
    <footer>
      <button className="btn primary" type="submit" disabled={busy || !draft.trim() || Boolean(modelConflict)}><Icon name="send" size={14} /> {busy ? '正在发送…' : '发送消息'}</button>
    </footer>
  </form>

  const minimize = <button className="iconbtn" type="button" aria-label="最小化 Manager Chat" title="最小化 Manager Chat"
    data-autofocus={(floating && !focusComposer) || undefined} onClick={onMinimize}>
    <span className="manager-minimize-mark" aria-hidden="true" />
  </button>
  const runHistory = () => navigate('activity', new URLSearchParams({ tab: 'runs', target_kind: 'manager' }))
  if (floating) return <>
    <header className="manager-float-header">
      <h2 id="manager-float-title"><Icon name="chat" size={18} /> Manager Chat</h2>
      <div className="row">
        <button className="btn small manager-float-history-link" type="button" onClick={runHistory}>执行记录</button>
        <button className="btn small" type="button" onClick={() => navigate('manager')}>完整页面</button>
        {minimize}
      </div>
    </header>
    {conversation}
    {composer}
  </>

  return <>
    <PageHeader title="Manager Chat" subtitle="用自然语言操作 PMC 工作区，跟进项目、工作和执行。">
      <button className="btn optional" type="button" onClick={() => navigate('activity', new URLSearchParams({ tab: 'pending', target_kind: 'manager' }))}><Icon name="clock" size={15} /> 待执行委托</button>
      <button className="btn" type="button" onClick={runHistory}><Icon name="activity" size={15} /> 执行记录</button>
      {minimize}
    </PageHeader>
    <div className="chat-layout">
      {workID && <button className="link" onClick={() => onOpenDetail('work', workID)}>关联工作{workTitle && ` · ${workTitle}`}</button>}
      {conversation}
      {workID ? <WorkInstruction key={workID} workID={workID} visible={history.visible} onRecord={history.record} /> : composer}
    </div>
  </>
}
