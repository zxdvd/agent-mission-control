import { Fragment, useEffect, useId, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { api, APIError, Icon, useApp, useData } from './shared'
import type { Row } from './shared'
import { BatchDecisions } from './overview-forms'
import { artifactRef, coverageFor, ReviewNext, DeliveryLabel, deliveryViewOptions } from './delivery-ui'
import { useDiscoveryStatus } from './delivery-sources'
import { safeExternal } from './RichText'
import type { Artifact, Coverage, DeliveryScope, Option } from './delivery-ui'
import { executionReportLabel, managedWorkLabel, noPendingQuestion, recordedWaitCondition, unknownWaitCondition, workDisplayName, workNextStepText } from './work-continuation'
import { useDeskStream } from './overview-work'
import { recordLine, workPreviewLine, workPreviewText } from './overview-results'
import { ResultRow } from './Operations'
import type { WorkRow, WorkState } from './overview-work'
import './overview.css'

export { AttentionDetail, UpdateDetail, AttentionCreate, UpdateCreate } from './overview-forms'

type Page<T = Row> = { items: T[]; next_cursor?: string }

type Focus = {
  id: string
  plan_id: string
  title: string
  expected_outcome: string
  target_type: string
  target_id: string
  work_status?: string
}
type VerificationSuggestion = {
  id: string
  kind: string
  work_id: string
  work_title: string
  schedule_id: string
  artifact_id: string
  evidence_url: string
  merged_at: string
  reason: string
}
type ProjectOwner = {
  project_id: string
  project_title: string
  phase: 'running' | 'queued' | 'waiting' | 'recorded' | 'unverified' | 'no_action' | 'multiple'
  waiting_on?: 'review' | 'worker' | 'merge' | 'wake' | 'condition'
  next_review_at?: string
  condition?: string
}
type Desk = {
  items: WorkRow[]
  resume: (Pick<WorkRow, 'id'> & Partial<WorkRow>)[]
  counts: Record<WorkState | 'current', number>
  focus: Focus[]
  focus_count: number
  focus_offset: number
  attention_count: number
  project_owners?: ProjectOwner[]
  next_offset?: number
  operations: { active: number; waiting_inputs: number; reconcile: number; last_dispatch_at: string; next_due_at: string }
}
type DeliverySummary = { mine: DeliveryScope; review: DeliveryScope; all: DeliveryScope }
type ViewResult<T> = { data: T | undefined; loading: boolean; error: string; reload(): void }

const workFilters: [WorkState, string][] = [
  ['all', '全部当前'], ['running', '执行中'], ['waiting', '等待'], ['queued', '待执行'], ['reconcile', '待核对'], ['other', '其他'], ['no_followup', '无需后续'],
]
const deliveryFilters: Option[] = [
  ['open', '进行中'], ['all', '全部缓存'], ['unrequested', '未请求 Review'], ['pending', '评审中'],
  ['feedback', '有评审意见'], ['ready', '待合并'], ['unconfirmed', '部署未确认'], ['sync', '同步待核对'],
]
const coverageLabel: Record<string, string> = {
  unconfigured: 'SCM 尚未配置', initial: '等待首次同步，数量未知', error: '同步异常，数量未知',
  partial: '同步范围尚未完整', unknown: '数量未知',
}
const workLabels: Record<string, [string, string, string]> = {
  manual: ['我已开工', 'blue', 'progress'],
  plan: ['已列入计划', '', 'calendar'],
  starting: ['启动中', 'blue', 'clock'],
  run: ['执行中', 'blue', 'progress'],
  reconcile: ['待核对', 'amber', 'alert'],
  queued_run: ['待执行', 'amber', 'clock'],
  pending: ['待执行', 'amber', 'clock'],
  schedule: ['已安排接续', '', 'clock'],
  attention: ['待你决定', 'amber', 'chat'],
  external: [managedWorkLabel, '', 'clock'],
  parked: [`暂搁 · ${noPendingQuestion}`, '', 'clock'],
  no_followup: ['已记录无需后续', '', 'circle'],
  unarranged: ['待安排', '', 'circle'],
}
function params(input: Record<string, string>) {
  return new URLSearchParams(input)
}

function timeText(raw?: string) {
  if (!raw) return ''
  const date = new Date(raw)
  if (!Number.isFinite(date.getTime())) return ''
  const today = new Date().toDateString() === date.toDateString()
  return new Intl.DateTimeFormat('zh-CN', {
    ...(today ? {} : { month: 'numeric', day: 'numeric' }),
    hour: '2-digit', minute: '2-digit', hour12: false,
  }).format(date)
}

function DeskLink({ page, query, children }: { page: string; query?: URLSearchParams; children: ReactNode }) {
  const { navigate } = useApp()
  return <button type="button" className="link" onClick={() => navigate(page, query)}>{children} <Icon name="chevron" size="sm" /></button>
}

function HomeSection({ title, count, countAction, action, className = '', children }: {
  title: string; count?: number; countAction?: () => void; action?: ReactNode; className?: string; children: ReactNode
}) {
  const id = useId()
  return <section className={'home-section ' + className} aria-labelledby={id}>
    <div className="section-title"><div className="home-section-heading">
      <h2 id={id}>{title}</h2>
      {count !== undefined && (countAction ? <button type="button" className="n" aria-label={`查看${title}（共 ${count} 项）`} onClick={countAction}>{count}</button>
        : <span className="n">{count}</span>)}
    </div>
      {action && <div className="right">{action}</div>}
    </div>
    {children}
  </section>
}

function LoadNote({ loading, error, reload }: Pick<ViewResult<unknown>, 'loading' | 'error' | 'reload'>) {
  if (!error && !loading) return null
  return <div className="home-quiet overview-load" role={error ? 'alert' : 'status'}>
    <span>{error || '正在读取…'}</span>
    {error && <button type="button" className="link" onClick={reload}>重试</button>}
  </div>
}

async function readPages<T>(path: string, filter: Record<string, string>, max: number, signal?: AbortSignal): Promise<Page<T>> {
  const items: T[] = []
  let cursor = ''
  do {
    const query = params({ ...filter, limit: String(Math.min(max - items.length, 100)) })
    if (cursor) query.set('cursor', cursor)
    const page = await api<Page<T>>(path + '?' + query, { signal })
    items.push(...page.items)
    const next = page.next_cursor || ''
    if (next && next === cursor) throw new Error('列表分页没有前进')
    cursor = next
  } while (cursor && items.length < max)
  return { items, next_cursor: cursor }
}

function readAttentions(max: number, signal?: AbortSignal) {
  return readPages<Row>('/attentions', { state: 'open' }, max, signal)
}

function OperatorTasks({ count, assignedReviews, onVisibleQuestions }: {
  count?: number; assignedReviews?: ReactNode; onVisibleQuestions(rows: Row[]): void
}) {
  const { open, notify } = useApp()
  const [limit, setLimit] = useState(4)
  const [expanded, setExpanded] = useState(false)
  const panel = useRef<HTMLDivElement>(null)
  const panelID = useId()
  useEffect(() => {
    if (expanded) panel.current?.focus()
  }, [expanded])
  const [batchOpen, setBatchOpen] = useState(false)
  const [copying, setCopying] = useState(false)
  const list = useData('overview-attentions:' + limit, (signal) => readAttentions(limit, signal))
  const rows = list.data?.items ?? []
  const reload = list.reload
  useEffect(() => {
    if (count !== undefined) reload()
  }, [count, reload])
  const items = list.data?.items
  useEffect(() => {
    onVisibleQuestions(expanded ? items ?? [] : !list.error ? items?.slice(0, 1) ?? [] : [])
  }, [expanded, items, list.error, onVisibleQuestions])
  async function copyQuestions() {
    setCopying(true)
    try {
      const { items: all } = await readAttentions(Number.MAX_SAFE_INTEGER)
      const text = all.map((row, index) => [
        (index + 1) + '. ' + row.question + ' [' + row.id + ']',
        row.context && '背景：' + row.context,
        row.recommendation && '建议：' + row.recommendation,
        row.target_id && '关联：' + row.target_id,
      ].filter(Boolean).join('\n')).join('\n\n')
      if (!text) {
        notify('当前没有待回答的问题')
        return
      }
      await navigator.clipboard.writeText(text)
      notify('待回答问题已复制')
    } catch (error) {
      notify(error instanceof Error ? error.message : '无法复制待回答问题')
    } finally {
      setCopying(false)
    }
  }

  const exactTotal = list.data?.next_cursor ? count && count > rows.length ? count : undefined : rows.length
  const total = exactTotal ?? `≥ ${rows.length}`
  return <>
    <section aria-label="需要你处理" hidden={Boolean(!assignedReviews && list.data && !rows.length && !list.error)} className="home-desk-head overview-heading">
      <h2>需要你处理</h2>
      <section hidden={Boolean(list.data && !rows.length && !list.error)} className="overview-attention-summary" aria-label="待回答问题">
        {list.error ? <button className="link" title={list.error} onClick={reload}>待回答读取失败 · 重试</button>
          : !list.data ? <span role="status">正在读取待回答问题…</span>
          : rows.length ? <>
            <button className="overview-question-toggle" aria-expanded={expanded} aria-controls={panelID}
              aria-label={expanded ? '收起待回答问题及操作' : '展开待回答问题及操作'} onClick={() => setExpanded(!expanded)}>
              待回答 {total} <Icon name="down" size="sm" />
            </button>
            {!expanded && <button className="overview-first-question" aria-label={rows[0].question + '，查看详情'}
              title={rows[0].question} onClick={() => open('attention', rows[0].id)}>{rows[0].question}</button>}
          </> : <span>待回答 0</span>}
      </section>
      {assignedReviews}
    </section>
    <div id={panelID} ref={panel} tabIndex={-1} hidden={!expanded || (!rows.length && !batchOpen)}>
      {(expanded || batchOpen) && <HomeSection title="全部待回答问题" count={list.error ? undefined : exactTotal} countAction={list.data?.next_cursor && !list.error ? () => setLimit(limit + 32) : undefined}
        className="home-decisions" action={rows.length > 0 || batchOpen ? <>
        {rows.length > 0 && <button type="button" className="home-copy" onClick={copyQuestions} disabled={copying}>
          <Icon name="copy" size="sm" />{copying ? '正在复制…' : exactTotal === 1 ? '复制问题给 Manager' : '复制全部问题给 Manager'}
        </button>}
        {(batchOpen || (exactTotal ?? rows.length) > 1) && <button type="button" className="home-copy" aria-expanded={batchOpen} onClick={() => setBatchOpen(!batchOpen)}>
          <Icon name={batchOpen ? 'x' : 'check'} size="sm" />{batchOpen ? '关闭批量记录' : '批量记录'}
        </button>}
      </> : undefined}>
        {!list.data ? <LoadNote {...list} /> : rows.length > 0 ? <div className="decision-list">
          {rows.map((row) => <button type="button" key={row.id} className="decision-row" aria-label={row.question + '，查看详情'} onClick={() => open('attention', row.id)}>
            <span className="dec-icon"><Icon name="chat" size="sm" /></span>
            <span className="decision-main"><span className="decision-title">{row.question}</span>
              {row.context && <span className="decision-context" title={row.context}>{row.context}</span>}
            </span>
            <span className="decision-recommend">{row.recommendation && <><span className="decision-inline-label">建议</span>{row.recommendation}</>}</span>
            <Icon name="chevron" size="sm" />
          </button>)}
          {(list.data.next_cursor || limit > 4) && <div className="decision-more">
            <span>{exactTotal === undefined ? '显示 ' + rows.length + ' 项' : rows.length >= exactTotal ? '全部 ' + rows.length + ' 项' : '显示 ' + rows.length + ' / ' + exactTotal + ' 项'}</span>
            <div className="row">
              {limit > 4 && !batchOpen && <button type="button" onClick={() => setLimit(4)}>收起列表</button>}
              {list.data.next_cursor && <button type="button" onClick={() => setLimit(limit + 32)}>
                显示更多问题 <Icon name="down" size="sm" />
              </button>}
            </div>
          </div>}
        </div> : <div className="quiet-empty"><Icon name="checkcircle" size="sm" />当前没有待回答的问题</div>}
        {list.data && list.error && <LoadNote {...list} />}
        {batchOpen && <BatchDecisions rows={rows} loading={list.loading && !list.data} onSaved={() => setBatchOpen(false)} />}
      </HomeSection>}
    </div>
  </>
}

function actionCount(count: number, coverage: Coverage, requireConfirmedZero = false) {
  if (coverage.state === 'confirmed' && (count > 0 || !requireConfirmedZero || coverage.confirmed_zero)) return String(count)
  return count > 0 ? '≥ ' + count : '未知'
}

function DeliveryTitles({ rows, showReview = false }: { rows?: Artifact[]; showReview?: boolean }) {
  const { open } = useApp()
  return rows?.map(row => <button type="button" className="home-preview-row" key={row.id} onClick={() => open('artifact', row.id)}>
    <span>{recordLine(row.title) || '查看交付'}</span>
    {showReview && row.delivery?.verification === 'failed' && <DeliveryLabel artifact={row} field="verification" />}
    {showReview && row.delivery?.review === 'feedback' && <DeliveryLabel artifact={row} field="review" />}
    <Icon name="chevron" size="sm" />
  </button>)
}

function AssignedReviews({ review, rows, selected, show }: {
  review: DeliveryScope; rows?: Artifact[]; selected?: boolean; show(): void
}) {
  return <div className="delivery-action-group">
    <button type="button" className="human-action" aria-pressed={selected}
      title={['近期已确认开放、指派给我且尚未完成评审的变更', coverageLabel[review.coverage.state]].filter(Boolean).join(' · ')}
      onClick={show}>
      <Icon name="git" size="sm" /><b>{actionCount(review.counts.open, review.coverage, true)}</b> 指派给我评审 <Icon name="chevron" size="sm" />
    </button>
    <DeliveryTitles rows={rows} />
  </div>
}

function HumanDelivery({ summary, mergeRows, reviewShortcut, scope, view, show }: {
  summary: ViewResult<DeliverySummary>; mergeRows?: Artifact[]; reviewShortcut?: ReactNode
  scope: string; view: string; show(scope: string, view: string): void
}) {
  const ready = summary.data?.mine
  const review = summary.data?.review
  const readyCoverage = ready && coverageFor(ready, 'ready')
  const unavailable = summary.error || !ready || !review || !readyCoverage
  const hasKnown = Boolean(ready?.counts.ready || review?.counts.open)
  const sameIncompleteState = readyCoverage && review && readyCoverage.state === review.coverage.state &&
    ['unconfigured', 'initial', 'error'].includes(readyCoverage.state)

  return <section className={'human-delivery' + (mergeRows?.length ? ' with-titles' : '')} aria-label="交付与评审">
    <span className="muted small">交付状态</span>
    {unavailable ? <LoadNote {...summary} /> : sameIncompleteState && !hasKnown ?
      <span className="small muted">{coverageLabel[readyCoverage.state]}</span> : <>
        <div className="delivery-action-group">
          <button type="button" className="human-action" aria-pressed={scope ? scope === 'mine' && view === 'ready' : undefined}
            title={['当前活动范围内，我的开放变更中 SCM 已确认可合并的产物', coverageLabel[readyCoverage.state]].filter(Boolean).join(' · ')}
            onClick={() => show('mine', 'ready')}>
            <Icon name="merge" size="sm" /><b>{actionCount(ready.counts.ready, readyCoverage, true)}</b> SCM 可合并的我的交付 <Icon name="chevron" size="sm" />
          </button>
          {ready.counts.ready > 0 && <span className="small muted"> 合入前仍需核对评审意见</span>}
          <DeliveryTitles rows={mergeRows} showReview />
        </div>
        {reviewShortcut}
      </>}
    <span className="grow" />
    <DeskLink page="delivery">代码交付</DeskLink>
  </section>
}

function ReportLine({ report }: { report?: WorkRow['execution_report'] }) {
  if (!report) return null
  return <span className="desk-progress">
    <span className="small muted">{executionReportLabel(report)} · <time dateTime={report.recorded_at}>{timeText(report.recorded_at)}</time></span>
    <span className="desk-report-summary">{workPreviewText(report.summary)}</span>
  </span>
}

function sameVisibleQuestion(item: WorkRow, questions: Row[]) {
  // Match the desk's stored preview length in Unicode code points, as SQLite substr does.
  return Boolean(item.attention_question && questions.some(question => question.target_type === 'work' &&
    question.target_id === item.id && typeof question.question === 'string' &&
    Array.from(question.question).slice(0, 240).join('') === item.attention_question))
}

function scheduledReview(item: WorkRow) {
  const due = timeText(item.next_due_at)
  const wait = item.merge_wait
  const artifactKind = wait?.kind === 'gerrit_change' ? 'Gerrit CR' : 'GitLab MR'
  const title = wait && workDisplayName(workPreviewLine(wait.title), '')
  const merge = wait && `等 ${artifactKind}${title ? `「${title}」` : ''}合入回执${wait.count > 1 ? `（共 ${wait.count} 项）` : ''}`
  return [merge, due && due + ' · 计划接续'].filter(Boolean).join(' · ')
}

function WorkFact({ item, visibleQuestions }: { item: WorkRow; visibleQuestions: Row[] }) {
  const [baseLabel, color, icon] = workLabels[item.reason] ?? workLabels.unarranged
  const label = item.reason === 'unarranged' ? unarrangedStatus(item) : baseLabel
  const statusDetails: Record<string, string> = {
    starting: '等待启动回报',
    manual: '正在手动推进',
    plan: '已承诺的计划条目',
    run: '等待本轮执行结果',
    queued_run: /automatic runtime is disabled|Herdr Core executable is unavailable|runtime profile is unsupported|harness executable is unavailable|harness path cannot be resolved/i.test(item.run_error || '')
      ? '待执行环境 · 请求已保留' : '执行请求已保留',
    pending: '已保留待处理输入',
    schedule: scheduledReview(item) || '已记录接续安排',
    unarranged: '',
  }
  const parked = item.reason === 'parked'
  const explicitWait = parked || item.reason === 'external'
  const progress = workPreviewLine(item.progress)
  const question = workPreviewLine(item.attention_question)
  const action = question ? (sameVisibleQuestion(item, visibleQuestions) ? '' : question) :
    (!parked && item.next_step ? workNextStepText(item.next_step) : '')
  const background = workPreviewLine(item.continuation)
  const statusDetail = statusDetails[item.reason]
  const waitCondition = explicitWait ? workPreviewLine(recordedWaitCondition(item.blocked_reason, item.execution_report)) || unknownWaitCondition : ''
  const reportSummary = workPreviewLine(item.execution_report?.summary)
  return <>
    <span className={'home-work-status ' + color}><Icon name={icon} size="sm" />{label}</span>
    <span className="home-work-next">
      {waitCondition && waitCondition !== reportSummary && <span className="desk-next">{waitCondition}</span>}
      <ReportLine report={item.execution_report} />
      {progress && (!parked || (![background, reportSummary, waitCondition].includes(progress))) && <span className="desk-progress">{progress}</span>}
      {action && action !== progress && <span className="desk-next">下一步 · {action}</span>}
      {!action && statusDetail && statusDetail !== progress && <span className="desk-next">{statusDetail}</span>}
      {!explicitWait && background && ![progress, action, question, statusDetail].includes(background) && <span className="desk-next">{background}</span>}
    </span>
  </>
}

function VerificationSuggestions({ rows }: { rows?: VerificationSuggestion[] }) {
  const { open } = useApp()
  const items = new Map<string, VerificationSuggestion>()
  for (const row of rows ?? []) {
    const href = safeExternal(row.evidence_url)
    if (row.kind === 'gitlab_merge_wait_satisfied' && row.id && row.work_id && row.work_title && row.reason && href && timeText(row.merged_at)) {
      items.set(row.id, { ...row, evidence_url: href })
    }
  }
  if (!items.size) return null
  return <HomeSection title="建议安排后续验证" className="home-verification-suggestions">
    <ul className="panel" role="list">
      {[...items.values()].map(item => <li className="panel-row" key={item.id}>
        <div className="grow">
          <strong className="home-primary">{item.work_title}</strong>
          <div className="small muted">{item.reason}</div>
          <time className="tiny muted" dateTime={item.merged_at}>合入于 {timeText(item.merged_at)}</time>
        </div>
        <div className="row">
          <a className="link" href={item.evidence_url} target="_blank" rel="noreferrer" aria-label={'查看 MR · ' + item.work_title}>查看 MR <Icon name="external" size="sm" /></a>
          <button type="button" className="link" onClick={() => open('work', item.work_id)} aria-label={'打开原工作 · ' + item.work_title}>打开原工作 <Icon name="chevron" size="sm" /></button>
        </div>
      </li>)}
    </ul>
  </HomeSection>
}

function unarrangedStatus(row: WorkRow) {
  if (row.execution_report) return '已记录执行进展'
  if (row.foreign_run && row.last_run === 'finished') return '外部上轮已记录结束 · 当前状态未核实'
  if (row.foreign_run) return '外部状态未核实'
  return row.last_run ? '未安排' : '未安排 · PMC 未登记启动'
}

const bandLabels = { reported: '外部执行方已上报', human: '需要我处理', running: '进行中', scheduled: '已有安排或纳管产物' }

function ProjectOwners({ owners }: { owners: ProjectOwner[] }) {
  const { open } = useApp()
  const waitLabels = { review: '原负责人已登记复查', worker: '原负责人在等执行回执', merge: '原负责人在等已登记的合入回执',
    wake: '已登记后续，待原负责人接续', condition: '原负责人已记录等待条件' }
  return <section aria-label="项目负责人">
    <h3 className="home-work-band">项目负责人</h3>
    {owners.map(owner => {
      const wait = owner.waiting_on ? waitLabels[owner.waiting_on] : ''
      const status = { running: '原负责人正在处理', queued: '待原负责人领取', waiting: wait,
        recorded: '本轮已结束，后续未核实', unverified: '负责人交接未核实', no_action: '原负责人已记录暂无可推进事项',
        multiple: '有多个持续委托' }[owner.phase]
      const details = [owner.phase !== 'waiting' && wait, workPreviewLine(owner.condition), timeText(owner.next_review_at)].filter(Boolean).join(' · ')
      return <button type="button" className="home-preview-row" key={owner.project_id} onClick={() => open('mission', owner.project_id)}>
        <span><span>{recordLine(owner.project_title) || '查看项目'}</span>
          <span className="home-sub">{[status, details].filter(Boolean).join(' · ')}</span></span>
        <Icon name="chevron" size="sm" />
      </button>
    })}
  </section>
}

function WorkDesk({ current, filter, desk, visibleQuestions }: {
  desk?: Desk; current: WorkState; filter(value: WorkState): void; visibleQuestions: Row[]
}) {
  const { open, overviewWorkID } = useApp()
  const { page, error, retry, viewport, sentinel } = useDeskStream(current)
  const counts = page?.counts
  // Current and waiting use the same order with current bands first.
  const shownWaiting = page?.items.filter(row => row.state === 'waiting').length ?? 0
  const showWaiting = current === 'all' && (counts?.waiting ?? 0) > shownWaiting
  const waitingPath = '/overview/desk?state=waiting&limit=2&offset=' + shownWaiting
  const waiting = useData(waitingPath, signal => api<Page<WorkRow>>(waitingPath, { signal }), showWaiting)
  const waitingRows = waiting.data?.items.filter(row => !page?.items.some(shown => shown.id === row.id)) ?? []
  const owners = current === 'all' ? desk?.project_owners ?? [] : []
  return <div className="home-data-panel" aria-labelledby="overview-work-tab">
    <h2 className="overview-continue" id="overview-work-tab">当前工作</h2>
    <div className="home-list-controls" aria-label="开放工作事项">
      {workFilters.filter(([id]) => id === 'all' || id === current || Boolean(counts?.[id])).map(([id, label]) =>
        <button type="button" className={'home-filter ' + (current === id ? 'on' : '')} aria-pressed={current === id} onClick={() => filter(id)} key={id}>
          {label} {counts && <span>{counts[id === 'all' ? 'current' : id] ?? 0}</span>}
        </button>)}
    </div>
    <div className="home-work-scroll" ref={viewport} role="region" aria-label="当前工作列表" tabIndex={0}>
      {page?.items.length ? <>
        {page.items.map((row, i) => <Fragment key={row.id}>
          {row.band && row.band !== page.items[i - 1]?.band && <h3 className="home-work-band">{bandLabels[row.band]}</h3>}
          <button type="button" className="home-work-row" data-work-id={row.id} aria-current={overviewWorkID === row.id || undefined} onClick={() => open('work', row.id)}>
            <span className="home-work-title"><span className="home-primary">{workDisplayName(recordLine(row.title), '工作事项')}</span>
              {row.mission_title && <span className="home-sub">{row.mission_title}</span>}</span>
            <WorkFact item={row.reason === 'parked' ? row : { ...row, ...desk?.resume?.find(item => item.id === row.id), reason: row.reason }}
              visibleQuestions={visibleQuestions} /><Icon name="chevron" size="sm" />
          </button>
        </Fragment>)}
      </> : page && !owners.length && <div className="home-quiet">{current === 'all' ? '暂无当前工作' : '没有匹配的开放工作'}</div>}
      {error ? <LoadNote loading={false} error={error} reload={retry} /> : !page && <LoadNote loading error="" reload={retry} />}
      {page?.next_offset && !error ? <div ref={sentinel} className="home-work-sentinel" aria-hidden="true" /> : null}
    </div>
    {owners.length > 0 && <ProjectOwners owners={owners} />}
    {showWaiting && !waiting.error && waitingRows.length > 0 && <HomeSection title="等待中的工作"
      action={<button type="button" className="link" onClick={() => filter('waiting')}>全部等待 <Icon name="chevron" size="sm" /></button>}>
      {waitingRows.map(row => {
        const details = row.reason === 'attention' ? (sameVisibleQuestion(row, visibleQuestions) ? '' : workPreviewLine(row.attention_question)) :
          [workPreviewLine(recordedWaitCondition(row.blocked_reason, row.execution_report)), row.reason === 'schedule' && scheduledReview(row)]
            .filter(Boolean).join(' · ') || unknownWaitCondition
        return <button type="button" className="home-preview-row" key={row.id} onClick={() => open('work', row.id)}>
          <span><span>{recordLine(row.title) || '工作事项'}</span>{details && <span className="home-sub">{details}</span>}</span>
          <span className="small muted">{workLabels[row.reason]?.[0]}</span><Icon name="chevron" size="sm" />
        </button>
      })}
    </HomeSection>}
  </div>
}

function DeliveryDesk({ result, summary, scope, view, show, expanded, expand, collapse }: {
  result: ViewResult<Page<Artifact>>; summary?: DeliveryScope; scope: string; view: string; show(scope: string, view: string): void
  expanded: boolean; expand(): void; collapse(): void
}) {
  const { open } = useApp()
  const count = summary?.counts[view]
  const rows = result.data?.items
  const filters = deliveryViewOptions(deliveryFilters, scope)
  const label = filters.find(([key]) => view === key)?.[1]
  const coverage = summary && coverageFor(summary, view)
  const shown = '显示 ' + (rows?.length ?? 0)
  const cachedView = view === 'all' || view === 'sync'
  const countLabel = (cachedView || coverage?.state === 'confirmed') && count !== undefined && count >= (rows?.length ?? 0)
    ? shown + ' / ' + count + (cachedView ? ' 项缓存产物' : ' 项') : shown + ' 项缓存产物 · 总数待核对'
  return <div className="home-data-panel" role="tabpanel" aria-labelledby="overview-delivery-tab">
    <div className="home-list-controls home-delivery-controls">
      <span className="home-list-label">{scope === 'review' ? '指派给我评审' : '我的交付'} · {label}</span>
      {filters.map(([id, name]) => <button type="button" className={'home-filter ' + (view === id ? 'on' : '')}
        aria-pressed={view === id} onClick={() => show(scope, id)} key={id}>
        {name} {summary && <span>{['all', 'sync'].includes(id) ? summary.counts[id] : actionCount(summary.counts[id], coverageFor(summary, id), id === 'ready' || (id === 'open' && scope === 'review'))}</span>}
      </button>)}
      {scope !== 'mine' && <button type="button" className="home-filter" onClick={() => show('mine', 'all')}>我的交付</button>}
    </div>
    {!rows || result.error ? <LoadNote {...result} /> : rows.length ? <>
      <div className="home-work-head home-artifact-head"><span>MR / CR</span><span>外部评审</span><span>验证 / 部署</span></div>
      {rows.map((row) => {
        const delivery = row.delivery ?? {}
        const stale = delivery.freshness === 'stale'
        const freshness = stale ? '上次确认 ' + (timeText(row.observed_at) || '时间未知') : delivery.freshness === 'initial' ? '未同步' : ''
        const reference = artifactRef(row)
        return <button type="button" className="home-artifact-row" key={row.id} onClick={() => open('artifact', row.id)}>
          <span className="home-work-title"><span className="home-primary">{row.title}</span>
            <span className="home-sub">{[row.project, reference, freshness].filter(Boolean).join(' · ')}</span></span>
          <span className="home-artifact-review"><DeliveryLabel artifact={row} field="review" /><ReviewNext artifact={row} /></span>
          <span className="home-artifact-state"><DeliveryLabel artifact={row} field={delivery.merge === 'merged' ? 'deployment' : 'verification'} /></span>
          <Icon name="chevron" size="sm" />
        </button>
      })}
      {(result.data?.next_cursor || expanded) && <div className="home-list-footer">
        <span role="status">{countLabel}</span>
        <div className="row">
          {expanded && <button type="button" className="link" onClick={collapse}>收起</button>}
          {result.data?.next_cursor && <button type="button" className="link" onClick={expand}>显示更多产物 <Icon name="down" size="sm" /></button>}
        </div>
      </div>}
    </> : <div className="home-quiet">{coverage && (coverage.state !== 'confirmed' || ((view === 'ready' || (view === 'open' && scope === 'review')) && !coverage.confirmed_zero))
      ? coverageLabel[coverage.state] || '数量尚未确认' : '没有符合当前筛选的产物'}</div>}
  </div>
}

function HomeRail({ desk, preview, tasks, delivery, showFocus }: { desk: ViewResult<Desk>; preview: boolean; tasks?: ReactNode; delivery?: ReactNode; showFocus(offset: number): void }) {
  const { open } = useApp()
  const resultsPath = '/activity?category=results&view=result_summary&group_by=artifact&order=desc&limit=2'
  const results = useData(resultsPath, signal => api<Page>(resultsPath, { signal }), preview)
  const focusOffset = desk.data?.focus_offset ?? 0
  const nextFocus = focusOffset + (desk.data?.focus.length ?? 0)
  const focusCount = desk.error ? undefined : desk.data?.focus_count
  const hasNextFocus = focusCount !== undefined && nextFocus < focusCount
  return <aside className="home-rail">
    {tasks}
    {delivery}
    <HomeSection title="最近成果" className="home-result-preview" action={<DeskLink page="activity" query={params({ tab: 'results' })}>全部成果</DeskLink>}>
      {preview && !results.error && results.data?.items.map(entry => <ResultRow key={entry.id} entry={entry}
        compact completed={entry.kind === 'work.completed' || entry.kind === 'work.updated'} />)}
    </HomeSection>
    {Boolean(focusCount || focusOffset || desk.error) && <HomeSection title="本周已承诺条目" className="home-rail-section" count={focusCount}
      countAction={hasNextFocus || focusOffset > 0 ? () => showFocus(hasNextFocus ? nextFocus : 0) : undefined}
      action={<DeskLink page="plans" query={params({ period: 'week' })}>周计划</DeskLink>}>
      <div className="home-rail-list">
        {!desk.data || desk.error ? <LoadNote {...desk} /> : desk.data.focus.length ? desk.data.focus.map((item, i) =>
          <button type="button" className="home-plan-row" key={item.id}
            onClick={() => item.target_id && ['work', 'mission', 'artifact'].includes(item.target_type) ? open(item.target_type, item.target_id) : open('plan', item.plan_id)}>
            <span className="plan-order">{String(focusOffset + i + 1).padStart(2, '0')}</span>
            <span className="home-result-main"><span className="home-result-title">{item.title}</span>
              {(item.work_status === 'done' || item.expected_outcome) && <span className="home-result-desc">
                {item.work_status === 'done' ? '关联工作已完成' : item.expected_outcome}
              </span>}
            </span>
            <Icon name="chevron" size="sm" />
          </button>) : <div className="home-quiet">本周暂无已承诺条目</div>}
        {(hasNextFocus || focusOffset > 0) && <div className="home-list-footer">
          <span>显示 {focusOffset + 1}–{nextFocus} / {focusCount} 项</span>
          <div className="row">
            {focusOffset > 0 && <button type="button" className="link" onClick={() => showFocus(Math.max(0, focusOffset - 3))}>上一页</button>}
            {hasNextFocus && <button type="button" className="link" onClick={() => showFocus(nextFocus)}>下一页</button>}
          </div>
        </div>}
      </div>
    </HomeSection>}
  </aside>
}

function OpsFooter({ desk, summary }: { desk: ViewResult<Desk>; summary: ViewResult<DeliverySummary> }) {
  const { navigate } = useApp()
  const operations = desk.data?.operations
  const sync = summary.error ? undefined : summary.data?.all.counts.sync
  const diagnostics = params({ view: 'diagnostics' })
  return <div className="ops-strip">
    <div className="row ops-primary">
      <Icon name="activity" size="sm" /><span className="bold">安排与执行</span><span className="ops-sep" />
      {!operations || desk.error ? <LoadNote {...desk} /> : <>
        {operations.last_dispatch_at && <span>最近定时派发 <b>{timeText(operations.last_dispatch_at)}</b></span>}
        {operations.next_due_at && <span className="muted">已登记的下一次安排 {timeText(operations.next_due_at)}</span>}
      </>}
    </div>
    <div className="row ops-secondary">
      {operations && !desk.error && <>
        {operations.active > 0 && <button type="button" onClick={() => navigate('activity', params({ tab: 'runs', runs: 'in-progress' }))}><span className="dot blue" />{operations.active} 个执行进行中</button>}
        {operations.waiting_inputs > 0 && <button type="button" onClick={() => navigate('activity', params({ tab: 'pending' }))}>{operations.waiting_inputs} 待执行输入</button>}
        {operations.reconcile > 0 && <DeskLink page="activity" query={params({ tab: 'runs', runs: 'reconcile' })}>
          查看未核对执行记录（{operations.reconcile}）
        </DeskLink>}
      </>}
      {Boolean(sync) && <button type="button" className="amber" onClick={() => navigate('delivery', params({ audience: 'all', view: 'sync' }))}>{sync} 个产物同步待核对</button>}
      <span className="grow" /><DeskLink page="schedules">定时接续</DeskLink><DeskLink page="activity" query={diagnostics}>运行与诊断</DeskLink>
    </div>
  </div>
}

export function Overview() {
  const { navigate, query, replaceQuery, authRevision } = useApp()
  const isDelivery = query.has('homeScope')
  const scope = query.get('homeScope') === 'review' ? 'review' : 'mine'
  const rawView = query.get('homeDelivery')
  const view = deliveryFilters.some(([id]) => id === rawView) ? rawView! : 'open'
  const rawWork = query.get('homeWork')
  const work = workFilters.find(([id]) => id === rawWork)?.[0] ?? 'all'
  const [visibleQuestions, setVisibleQuestions] = useState<Row[]>([])
  const [expansion, setExpansion] = useState({ key: '', limit: 8 })
  const activeKey = isDelivery ? scope + ':' + view : work
  const limit = activeKey === expansion.key ? expansion.limit : 8
  const expanded = limit > 8
  const rawFocusOffset = query.get('homeFocusOffset') ?? ''
  const focusOffset = /^\d+$/.test(rawFocusOffset) && Number.isSafeInteger(Number(rawFocusOffset)) ? Number(rawFocusOffset) : 0
  const deskPath = focusOffset ? '/overview/desk?focus_offset=' + focusOffset : '/overview/desk'
  const desk = useData(deskPath, (signal) => api<Desk>(deskPath, { signal }))
  const reviewPath = '/overview/proactive-review'
  const review = useData(reviewPath, async signal => {
    try {
      return await api<Page<VerificationSuggestion>>(reviewPath, { signal })
    } catch (error) {
      if (error instanceof APIError && error.status === 404) return null
      throw error
    }
  })
  const summary = useData('overview-delivery-summary', (signal) => api<DeliverySummary>('/delivery/summary', { signal }))
  const delivery = useData('overview-delivery:' + activeKey + ':' + limit, (signal) => isDelivery ?
    readPages<Artifact>('/delivery', { audience: scope, view, sort: 'attention' }, limit, signal) : Promise.resolve(undefined))
  const preview = !isDelivery && work === 'all'
  const previewMine = preview && Boolean(summary.data?.mine?.counts.ready)
  const previewReview = preview && Boolean(summary.data?.review?.counts.open)
  const minePath = '/delivery?audience=mine&view=ready&sort=attention&limit=2'
  const reviewDeliveryPath = '/delivery?audience=review&view=open&sort=attention&limit=2'
  const mine = useData(minePath, signal => api<Page<Artifact>>(minePath, { signal }), previewMine)
  const assigned = useData(reviewDeliveryPath, signal => api<Page<Artifact>>(reviewDeliveryPath, { signal }), previewReview)
  useDiscoveryStatus(() => {
    summary.reload()
    if (isDelivery) delivery.reload()
    if (previewMine) mine.reload()
    if (previewReview) assigned.reload()
  })
  const reloadDesk = desk.reload
  const reloadReview = review.reload
  const supportsReview = review.data !== null
  const effectiveFocusOffset = desk.data?.focus_offset
  useEffect(() => {
    if (effectiveFocusOffset !== 0 || focusOffset === 0) return
    const next = new URLSearchParams(query)
    next.delete('homeFocusOffset')
    replaceQuery(next)
  }, [effectiveFocusOffset, focusOffset, query, replaceQuery])
  useEffect(() => {
    const timer = window.setInterval(() => {
      if (document.visibilityState !== 'visible') return
      reloadDesk()
      if (supportsReview) reloadReview()
    }, 10000)
    return () => window.clearInterval(timer)
  }, [reloadDesk, reloadReview, supportsReview])

  function showWork(filter: WorkState) {
    setExpansion({ key: '', limit: 8 })
    const next = new URLSearchParams(query)
    next.delete('homeScope')
    next.delete('homeDelivery')
    if (filter === 'all') next.delete('homeWork')
    else next.set('homeWork', filter)
    navigate('overview', next)
  }

  function showDelivery(audience: string, selectedView: string) {
    if (!isDelivery) {
      navigate('delivery', params({ audience, view: selectedView }))
      return
    }
    setExpansion({ key: '', limit: 8 })
    const next = new URLSearchParams(query)
    next.delete('homeWork')
    next.set('homeScope', audience)
    next.set('homeDelivery', selectedView)
    navigate('overview', next)
  }

  function showFocus(offset: number) {
    const next = new URLSearchParams(query)
    if (offset > 0) next.set('homeFocusOffset', String(offset))
    else next.delete('homeFocusOffset')
    navigate('overview', next)
  }

  function expand() {
    setExpansion({ key: activeKey, limit: limit + 32 })
  }

  function collapse() {
    setExpansion({ key: '', limit: 8 })
  }

  const hasDeliveryActions = Boolean(summary.data?.mine?.counts.ready || summary.data?.review?.counts.open)
  const reviewScope = !summary.error && summary.data?.review
  const hasAssigned = Boolean(reviewScope && reviewScope.counts.open > 0)
  const reviewShortcut = reviewScope && <AssignedReviews review={reviewScope} rows={previewReview && !assigned.error ? assigned.data?.items : undefined}
    selected={isDelivery ? scope === 'review' && view === 'open' : undefined} show={() => showDelivery('review', 'open')} />
  const tasks = <OperatorTasks assignedReviews={hasAssigned && reviewShortcut} count={desk.error ? undefined : desk.data?.attention_count}
    onVisibleQuestions={setVisibleQuestions} />
  const deliveryLinks = <HumanDelivery summary={summary} mergeRows={previewMine && !mine.error ? mine.data?.items : undefined}
    reviewShortcut={!hasAssigned && reviewShortcut} scope={isDelivery ? scope : ''} view={view} show={showDelivery} />
  return <>
    <header className="desk-title"><time>{new Intl.DateTimeFormat('zh-CN', { year: 'numeric', month: 'long', day: 'numeric', weekday: 'long' }).format(new Date())}</time>
      <h1>工作总览</h1></header>
    <div className={'overview-single-column' + (preview ? ' overview-with-previews' : '')}
      data-tasks-first={preview && desk.data?.counts?.current === 0 && (hasAssigned || Boolean(desk.data.attention_count)) || undefined}>
      <section className="home-section home-desk" aria-label="首页工作视图">
        {!preview && tasks}
        {!preview && (hasDeliveryActions || isDelivery) && deliveryLinks}
        {isDelivery ? <div role="tablist" className="home-desk-tabs" aria-label="首页工作视图">
          <button type="button" id="overview-work-tab" role="tab" aria-selected={!isDelivery} className={'home-desk-tab ' + (!isDelivery ? 'on' : '')} onClick={() => showWork(work)}>当前工作</button>
          <button type="button" id="overview-delivery-tab" role="tab" aria-selected={isDelivery} className={'home-desk-tab ' + (isDelivery ? 'on' : '')} onClick={() => showDelivery('mine', 'all')}>代码交付</button>
        </div> : null}
        {isDelivery ? <DeliveryDesk result={delivery} summary={summary.error ? undefined : summary.data?.[scope]} scope={scope} view={view}
          show={showDelivery} expanded={expanded} expand={expand} collapse={collapse} /> :
          !desk.data && !desk.error ? <LoadNote {...desk} /> : <WorkDesk key={authRevision + ':' + work} desk={desk.data} current={work} filter={showWork}
            visibleQuestions={visibleQuestions} />}
        <div className="overview-work-links">
          {isDelivery ? <DeskLink page="delivery" query={params({ audience: scope, view })}>打开代码交付</DeskLink> : <div className="row">
            <DeskLink page="work" query={work === 'all' ? params({ status: 'open' }) : params({ status: 'open', operational: work })}>
              {work === 'all' ? '开放工作列表' : '筛选工作列表'}
            </DeskLink>
            <DeskLink page="work">全部工作</DeskLink>
          </div>}
        </div>
      </section>
      <HomeRail desk={desk} preview={preview} tasks={preview && tasks} delivery={preview && hasDeliveryActions && deliveryLinks} showFocus={showFocus} />
    </div>
    <VerificationSuggestions rows={review.error ? undefined : review.data?.items} />
    {!hasDeliveryActions && !isDelivery && deliveryLinks}
    <OpsFooter desk={desk} summary={summary} />
  </>
}
