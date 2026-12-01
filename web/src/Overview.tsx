import { useId, useState } from 'react'
import type { ReactNode } from 'react'
import { api, Icon, useApp, useData } from './shared'
import type { Row } from './shared'
import { BatchDecisions } from './overview-forms'
import './overview.css'

export { AttentionDetail, UpdateDetail, AttentionCreate, UpdateCreate } from './overview-forms'

type Page<T = Row> = { items: T[]; next_cursor?: string }

type WorkState = 'all' | 'running' | 'waiting' | 'queued' | 'reconcile' | 'other'
type WorkRow = {
  id: string
  title: string
  mission_title: string
  state: Exclude<WorkState, 'all'>
  reason: string
  continuation: string
  next_due_at: string
  run_error?: string
}
type Focus = {
  id: string
  plan_id: string
  title: string
  expected_outcome: string
  target_type: string
  target_id: string
  work_status?: string
}
type Desk = {
  items: WorkRow[]
  counts: Record<WorkState, number>
  focus: Focus[]
  focus_count: number
  attention_count: number
  next_offset?: number
  operations: { active: number; queued: number; reconcile: number; last_dispatch_at: string; next_due_at: string }
}
type Coverage = { state: string; confirmed_zero: boolean }
type DeliveryScope = { counts: Record<string, number>; coverage: Coverage }
type DeliverySummary = { mine: DeliveryScope; review: DeliveryScope; all: DeliveryScope }
type ViewResult<T> = { data: T | undefined; loading: boolean; error: string; reload(): void }

const workFilters: [WorkState, string][] = [
  ['all', '全部开放'], ['running', '执行中'], ['waiting', '等待'], ['queued', '待执行'], ['reconcile', '待核对'], ['other', '其他'],
]
const deliveryFilters = [
  ['all', '全部', '全部纳管'], ['unrequested', '未请求', '未请求 Review'], ['pending', '评审中', '评审中'],
  ['feedback', '有意见', '有评审意见'], ['ready', '待合并', '待合并'],
  ['unconfirmed', '部署未确认', '部署未确认'], ['sync', '同步待核对', '同步待核对'],
]
const coverageLabel: Record<string, string> = {
  unconfigured: 'SCM 尚未配置', initial: '等待首次同步，数量未知', error: '同步异常，数量未知',
  partial: '同步范围尚未完整', unknown: '数量未知',
}
const workLabels: Record<string, [string, string, string]> = {
  run: ['执行中', 'blue', 'progress'],
  reconcile: ['待核对', 'amber', 'alert'],
  queued_run: ['待执行', 'amber', 'clock'],
  pending: ['待执行', 'amber', 'clock'],
  schedule: ['已安排巡检', '', 'clock'],
  attention: ['待你决定', 'amber', 'chat'],
  external: ['等待外部事件', '', 'clock'],
  unarranged: ['待安排', '', 'circle'],
}
const reviewLabels: Record<string, [string, string]> = {
  not_requested: ['未请求 Review', ''], pending: ['评审中', 'blue'], feedback: ['有评审意见', 'amber'], approved: ['评审通过', 'green'],
}
const verificationLabels: Record<string, [string, string]> = {
  passed: ['独立审查通过', 'green'], failed: ['有审查发现', 'amber'], partial: ['证据覆盖不足', 'amber'],
  historical: ['历史验证', ''],
}
const deploymentLabels: Record<string, [string, string]> = {
  confirmed: ['已确认部署', 'green'], rolled_back: ['已知回滚', 'amber'], withdrawn: ['部署证据已撤回', 'amber'],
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

function HomeSection({ title, count, action, className = '', children }: {
  title: string; count?: number; action?: ReactNode; className?: string; children: ReactNode
}) {
  const id = useId()
  return <section className={'home-section ' + className} aria-labelledby={id}>
    <div className="section-title"><h2 id={id}>{title}{count !== undefined && <span className="n">{count}</span>}</h2>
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

async function readDeskPages(state: WorkState, max: number, signal: AbortSignal): Promise<Desk> {
  let page = await api<Desk>('/overview/desk?' + params({ state, limit: String(Math.min(max, 100)) }), { signal })
  const items = [...page.items]
  while (page.next_offset && items.length < max) {
    const offset = page.next_offset
    page = await api<Desk>('/overview/desk?' + params({ state, limit: String(Math.min(max - items.length, 100)), offset: String(offset) }), { signal })
    items.push(...page.items)
    if (page.next_offset && page.next_offset <= offset) throw new Error('工作列表分页没有前进')
  }
  return { ...page, items }
}

function AttentionSection({ count, children }: { count?: number; children: ReactNode }) {
  const { open, notify } = useApp()
  const [limit, setLimit] = useState(4)
  const [batchOpen, setBatchOpen] = useState(false)
  const [copying, setCopying] = useState(false)
  const list = useData('overview-attentions:' + limit, (signal) => readAttentions(limit, signal))
  const rows = list.data?.items ?? []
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

  return <HomeSection title="需要你参与" count={count} className="home-decisions" action={rows.length > 0 || batchOpen ? <>
    {rows.length > 0 && <button type="button" className="home-copy" onClick={copyQuestions} disabled={copying}>
      <Icon name="copy" size="sm" />{copying ? '正在复制…' : count === 1 ? '复制问题给 Manager' : '复制全部问题给 Manager'}
    </button>}
    {(batchOpen || (count ?? rows.length) > 1) && <button type="button" className="home-copy" aria-expanded={batchOpen} onClick={() => setBatchOpen(!batchOpen)}>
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
        <span>{count === undefined ? '显示 ' + rows.length + ' 项' : rows.length >= count ? '全部 ' + rows.length + ' 项' : '显示 ' + rows.length + ' / ' + count + ' 项'}</span>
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
    {children}
  </HomeSection>
}

function actionCount(count: number, coverage: Coverage) {
  if (coverage.state === 'confirmed') return String(count)
  return count > 0 ? '≥ ' + count : '未知'
}

function HumanDelivery({ summary, show }: { summary: ViewResult<DeliverySummary>; show(scope: string, view: string): void }) {
  const ready = summary.data?.mine
  const review = summary.data?.review
  const unavailable = summary.error || !ready || !review
  const hasKnown = Boolean(ready?.counts.ready || review?.counts.open)
  const sameIncompleteState = ready && review && ready.coverage.state === review.coverage.state &&
    ['unconfigured', 'initial', 'error'].includes(ready.coverage.state)

  return <div className="human-delivery">
    <span className="muted small">交付操作</span>
    {unavailable ? <LoadNote {...summary} /> : sameIncompleteState && !hasKnown ?
      <span className="small muted">{coverageLabel[ready.coverage.state]}</span> : <>
        <button type="button" className="human-action" title={coverageLabel[ready.coverage.state]} onClick={() => show('mine', 'ready')}>
          <Icon name="merge" size="sm" /><b>{actionCount(ready.counts.ready, ready.coverage)}</b> 待我合并 <Icon name="chevron" size="sm" />
        </button>
        <button type="button" className="human-action" title={coverageLabel[review.coverage.state]} onClick={() => show('review', 'all')}>
          <Icon name="git" size="sm" /><b>{actionCount(review.counts.open, review.coverage)}</b> 待我评审 <Icon name="chevron" size="sm" />
        </button>
      </>}
    <span className="grow" />
    <DeskLink page="delivery">代码交付</DeskLink>
  </div>
}

function WorkFact({ item }: { item: WorkRow }) {
  const [label, color, icon] = workLabels[item.reason] ?? workLabels.unarranged
  const next: Record<string, string> = {
    run: item.continuation || '本轮执行中',
    reconcile: '核对上轮执行与外部事实',
    queued_run: item.run_error || '执行请求已保留',
    pending: '已保留待处理输入',
    schedule: item.next_due_at ? timeText(item.next_due_at) + ' · 计划接续' : '已记录接续安排',
    attention: '等待回复',
    external: '已绑定产物事件接续',
    unarranged: item.continuation || '尚无明确接续安排',
  }
  return <>
    <span className={'home-work-status ' + color}><Icon name={icon} size="sm" />{label}</span>
    <span className="home-work-next" title={next[item.reason]}>{next[item.reason]}</span>
  </>
}

function WorkDesk({ result, counts, current, filter, expanded, expand, collapse }: {
  result: ViewResult<Desk>; counts?: Desk['counts']; current: WorkState; filter(value: WorkState): void
  expanded: boolean; expand(): void; collapse(): void
}) {
  const { open } = useApp()
  const count = counts?.[current]
  const rows = result.data?.items
  return <div className="home-data-panel" role="tabpanel" aria-labelledby="overview-work-tab">
    <div className="home-list-controls">
      {workFilters.filter(([id]) => id === 'all' || id === current || Boolean(counts?.[id])).map(([id, label]) =>
        <button type="button" className={'home-filter ' + (current === id ? 'on' : '')} aria-pressed={current === id} onClick={() => filter(id)} key={id}>
          {label} {counts && <span>{counts[id]}</span>}
        </button>)}
    </div>
    {!rows || result.error ? <LoadNote {...result} /> : rows.length ? <>
      <div className="home-work-head"><span>事项</span><span>当前状态</span><span>下一步</span></div>
      {rows.map((row) => <button type="button" className="home-work-row" key={row.id} onClick={() => open('work', row.id)}>
        <span className="home-work-title"><span className="home-primary">{row.title}</span>
          <span className="home-sub">{[row.mission_title, row.id].filter(Boolean).join(' · ')}</span></span>
        <WorkFact item={row} /><Icon name="chevron" size="sm" />
      </button>)}
      {(result.data?.next_offset || expanded) && <div className="home-list-footer">
        <span>{count === undefined ? '显示 ' + rows.length + ' 项' : '显示 ' + rows.length + ' / ' + count + ' 项'}</span>
        <div className="row">
          {expanded && <button type="button" className="link" onClick={collapse}>收起</button>}
          {Boolean(result.data?.next_offset) && <button type="button" className="link" onClick={expand}>显示更多工作 <Icon name="down" size="sm" /></button>}
        </div>
      </div>}
    </> : <div className="home-quiet">{current === 'all' ? '没有开放工作' : '没有匹配的开放工作'}</div>}
  </div>
}

function DeskTag({ value }: { value: [string, string] }) {
  return <span className={'tag ' + value[1]}>{value[0]}</span>
}

function DeliveryDesk({ result, summary, scope, view, show, expanded, expand, collapse }: {
  result: ViewResult<Page>; summary?: DeliveryScope; scope: string; view: string; show(scope: string, view: string): void
  expanded: boolean; expand(): void; collapse(): void
}) {
  const { open } = useApp()
  const count = summary?.counts[view]
  const rows = result.data?.items
  const label = deliveryFilters.find(([key]) => view === key)?.[2]
  const coverage = summary?.coverage
  return <div className="home-data-panel" role="tabpanel" aria-labelledby="overview-delivery-tab">
    <div className="home-list-controls home-delivery-controls">
      <span className="home-list-label">{scope === 'review' ? '待我评审' : '我的交付'} · {label}</span>
      {deliveryFilters.map(([id, name]) => <button type="button" className={'home-filter ' + (view === id ? 'on' : '')}
        aria-pressed={view === id} onClick={() => show(scope, id)} key={id}>
        {name} {summary && <span>{id === 'sync' ? summary.counts.sync : actionCount(summary.counts[id], summary.coverage)}</span>}
      </button>)}
      {scope !== 'mine' && <button type="button" className="home-filter" onClick={() => show('mine', 'all')}>我的交付</button>}
    </div>
    {!rows || result.error ? <LoadNote {...result} /> : rows.length ? <>
      <div className="home-work-head home-artifact-head"><span>MR / CR</span><span>外部评审</span><span>验证 / 部署</span></div>
      {rows.map((row) => {
        const delivery = row.delivery ?? {}
        const stale = delivery.freshness === 'stale'
        const freshness = stale ? '上次确认 ' + (timeText(row.observed_at) || '时间未知') : delivery.freshness === 'initial' ? '未同步' : ''
        const reference = row.snapshot?.iid ? '!' + row.snapshot.iid : row.snapshot?.change_number ? '#' + row.snapshot.change_number : row.id
        return <button type="button" className="home-artifact-row" key={row.id} onClick={() => open('artifact', row.id)}>
          <span className="home-work-title"><span className="home-primary">{row.title}</span>
            <span className="home-sub">{[row.project, reference, freshness].filter(Boolean).join(' · ')}</span></span>
          <span className="home-artifact-review"><DeskTag value={reviewLabels[delivery.review] ?? ['评审未知', '']} /></span>
          <span className="home-artifact-state"><DeskTag value={delivery.merge === 'merged'
            ? deploymentLabels[delivery.deployment] ?? ['部署未确认', '']
            : verificationLabels[delivery.verification] ?? ['验证未确认', '']} /></span>
          <Icon name="chevron" size="sm" />
        </button>
      })}
      {(result.data?.next_cursor || expanded) && <div className="home-list-footer">
        <span>{count === undefined ? '显示 ' + rows.length + ' 项' : '显示 ' + rows.length + ' / ' + count + ' 项'}</span>
        <div className="row">
          {expanded && <button type="button" className="link" onClick={collapse}>收起</button>}
          {result.data?.next_cursor && <button type="button" className="link" onClick={expand}>显示更多产物 <Icon name="down" size="sm" /></button>}
        </div>
      </div>}
    </> : <div className="home-quiet">{coverage && coverage.state !== 'confirmed' ? coverageLabel[coverage.state] || '数量尚未确认' : '没有符合当前筛选的产物'}</div>}
  </div>
}

function HomeRail({ desk, highlights }: { desk: ViewResult<Desk>; highlights: ViewResult<Page> }) {
  const { open } = useApp()
  return <aside className="home-rail">
    <HomeSection title="近期重要成果" className="home-rail-section" action={<DeskLink page="activity" query={params({ view: 'updates', kind: 'highlight' })}>全部成果</DeskLink>}>
      <div className="home-rail-list">
        {!highlights.data || highlights.error ? <LoadNote {...highlights} /> : highlights.data.items.length ? highlights.data.items.map((row) =>
          <button type="button" className="home-result" key={row.id} onClick={() => open('update', row.id)}>
            <span className="home-result-icon"><Icon name="spark" size="sm" /></span>
            <span className="home-result-main"><span className="home-result-title">{row.summary}</span>
              {(row.target_id || row.actor) && <span className="home-result-desc">{[row.target_id, row.actor].filter(Boolean).join(' · ')}</span>}
            </span>
            <span className="home-result-time">{timeText(row.created_at)}</span>
          </button>) : <div className="home-quiet">暂无重要成果</div>}
      </div>
    </HomeSection>
    <HomeSection title="本周重点" className="home-rail-section" count={desk.data?.focus_count}
      action={<DeskLink page="plans" query={params({ period: 'week' })}>查看周计划</DeskLink>}>
      <div className="home-rail-list">
        {!desk.data || desk.error ? <LoadNote {...desk} /> : desk.data.focus.length ? desk.data.focus.map((item, i) =>
          <button type="button" className="home-plan-row" key={item.id}
            onClick={() => item.target_id && ['work', 'mission', 'artifact'].includes(item.target_type) ? open(item.target_type, item.target_id) : open('plan', item.plan_id)}>
            <span className="plan-order">{String(i + 1).padStart(2, '0')}</span>
            <span className="home-result-main"><span className="home-result-title">{item.title}</span>
              {(item.work_status === 'done' || item.expected_outcome) && <span className="home-result-desc">
                {item.work_status === 'done' ? '关联工作已完成' : item.expected_outcome}
              </span>}
            </span>
            <Icon name="chevron" size="sm" />
          </button>) : <div className="home-quiet">暂无本周重点</div>}
      </div>
    </HomeSection>
  </aside>
}

function OpsFooter({ desk, summary }: { desk: ViewResult<Desk>; summary: ViewResult<DeliverySummary> }) {
  const { navigate } = useApp()
  const operations = desk.data?.operations
  const sync = summary.data?.all.counts.sync
  const diagnostics = params({ view: 'diagnostics' })
  return <div className="ops-strip">
    <div className="row ops-primary">
      <Icon name="activity" size="sm" /><span className="bold">自动经营</span><span className="ops-sep" />
      {!operations || desk.error ? <LoadNote {...desk} /> : <>
        {operations.last_dispatch_at && <span>上次巡检派发 <b>{timeText(operations.last_dispatch_at)}</b></span>}
        <span className="muted">{operations.next_due_at ? '下次 ' + timeText(operations.next_due_at) : '未安排自动巡检'}</span>
      </>}
    </div>
    <div className="row ops-secondary">
      {operations && !desk.error && <>
        <button type="button" onClick={() => navigate('activity', params({ view: 'runs' }))}><span className="dot blue" />{operations.active} 执行中</button>
        <button type="button" onClick={() => navigate('activity', params({ view: 'pending' }))}>{operations.queued} 待执行</button>
        <button type="button" className={operations.reconcile || sync ? 'amber' : undefined} onClick={() => navigate('activity', diagnostics)}>
          {operations.reconcile} 执行待核对{sync ? ' · ' + sync + ' 同步待核对' : ''}
        </button>
      </>}
      <span className="grow" /><DeskLink page="activity" query={diagnostics}>运行与诊断</DeskLink>
    </div>
  </div>
}

export function Overview() {
  const { navigate, query } = useApp()
  const isDelivery = query.has('homeScope')
  const scope = query.get('homeScope') === 'review' ? 'review' : 'mine'
  const rawView = query.get('homeDelivery')
  const view = deliveryFilters.some(([id]) => id === rawView) ? rawView! : 'all'
  const rawWork = query.get('homeWork')
  const work = workFilters.find(([id]) => id === rawWork)?.[0] ?? 'all'
  const [expansion, setExpansion] = useState({ key: '', limit: 8 })
  const activeKey = isDelivery ? scope + ':' + view : work
  const limit = activeKey === expansion.key ? expansion.limit : 8
  const expanded = limit > 8
  const desk = useData('overview-desk', (signal) => api<Desk>('/overview/desk', { signal }))
  const filteredWork = useData('overview-work:' + work + ':' + limit + ':' + isDelivery, (signal) =>
    isDelivery || (work === 'all' && !expanded) ? Promise.resolve(undefined) :
      readDeskPages(work, limit, signal))
  const summary = useData('overview-delivery-summary', (signal) => api<DeliverySummary>('/delivery/summary', { signal }))
  const delivery = useData('overview-delivery:' + activeKey + ':' + limit, (signal) => isDelivery ?
    readPages<Row>('/delivery', { audience: scope, view }, limit, signal) : Promise.resolve(undefined))
  const highlights = useData('overview-highlights', (signal) => api<Page>('/highlights?limit=3', { signal }))

  function showWork(filter: WorkState) {
    setExpansion({ key: '', limit: 8 })
    navigate('overview', filter === 'all' ? undefined : params({ homeWork: filter }))
  }

  function showDelivery(audience: string, selectedView: string) {
    setExpansion({ key: '', limit: 8 })
    navigate('overview', params({ homeScope: audience, homeDelivery: selectedView }))
  }

  function expand() {
    setExpansion({ key: activeKey, limit: limit + 32 })
  }

  function collapse() {
    setExpansion({ key: '', limit: 8 })
  }

  const workList = work === 'all' && !expanded ? desk : filteredWork
  return <>
    <h1 className="overview-sr">工作总览</h1>
    <AttentionSection count={desk.error ? undefined : desk.data?.attention_count}>
      <HumanDelivery summary={summary} show={showDelivery} />
    </AttentionSection>
    <div className="home-desk-layout">
      <section className="home-section home-desk" aria-label="首页工作视图">
        <div className="home-desk-head">
          <div role="tablist" className="home-desk-tabs" aria-label="首页工作视图">
            <button type="button" id="overview-work-tab" role="tab" aria-selected={!isDelivery} className={'home-desk-tab ' + (!isDelivery ? 'on' : '')} onClick={() => showWork(work)}>当前工作</button>
            <button type="button" id="overview-delivery-tab" role="tab" aria-selected={isDelivery} className={'home-desk-tab ' + (isDelivery ? 'on' : '')} onClick={() => showDelivery('mine', 'all')}>代码交付</button>
          </div>
          {isDelivery ? <DeskLink page="delivery" query={params({ audience: scope, view })}>打开 Delivery</DeskLink>
            : <DeskLink page="work" query={work === 'all' ? params({ status: 'open' }) : params({ status: 'open', operational: work })}>工作列表</DeskLink>}
        </div>
        {isDelivery ? <DeliveryDesk result={delivery} summary={summary.error ? undefined : summary.data?.[scope]} scope={scope} view={view}
          show={showDelivery} expanded={expanded} expand={expand} collapse={collapse} /> :
          <WorkDesk result={workList} counts={desk.error ? undefined : desk.data?.counts} current={work} filter={showWork} expanded={expanded} expand={expand} collapse={collapse} />}
      </section>
      <HomeRail desk={desk} highlights={highlights} />
    </div>
    <OpsFooter desk={desk} summary={summary} />
  </>
}
