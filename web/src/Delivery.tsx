import { useEffect, useState } from 'react'
import { api, Icon, State, useApp, useData, write } from './shared'
import { artifactRef, coverageFor, ReviewNext, deliveryEnvironment, DeliveryLabel, deliveryViewOptions, errorText, externalURL, formatDate, Freshness, Options, platformName, reviewOptions } from './delivery-ui'
import type { Artifact, Coverage, DeliveryScope, Option, Page } from './delivery-ui'
import { discoveryProviderName, useDiscoveryStatus } from './delivery-sources'
import './delivery.css'

export { ArtifactCreate, ArtifactDetail, VerificationDetail } from './Artifact'

type DiscoveryRequest = { accepted_at: string; providers: string[] }
type PendingDiscovery = DiscoveryRequest & { timedOut: boolean }
type DeliveryList = Page<Artifact> & { coverage?: Coverage }
type BatchResult = { items: { index: number; ok: boolean; error?: { message: string } }[] }

const scopes: Option[] = [['mine', '我的交付'], ['review', '指派给我评审'], ['all', '全部纳管'], ['hidden', '已隐藏']]
const quickViews: Option[] = [['open', '进行中'], ['all', '全部'], ['ready', '待合并'], ['unrequested', '未请求 Review'], ['feedback', '有意见'], ['unconfirmed', '部署未确认']]
const personalReviewShortcuts: Option[] = [['awaiting_review', '待我审'], ['re_review', '待我重审']]
const extraViews: Option[] = [['pending', '评审中'], ['merged', '已合并'], ['unknown', '状态未知'], ['sync', '同步待核对'], ['rollback', '已知回滚']]
const sorts: Option[] = [['attention', '按关注顺序'], ['observed', '最近确认'], ['repo', '仓库'], ['title', '标题']]
const filterFields: [string, string, Option[]][] = [
  ['platform', '来源', [['', '全部来源'], ['gitlab', 'GitLab'], ['gerrit', 'Gerrit'], ['other', '其他']]],
  ['management_mode', '纳管', [['', '全部方式'], ['tracked', '仅观察'], ['managed', '持续跟进']]],
  ['verification', '独立审查', [['', '全部证据'], ['passed', '有通过记录'], ['historical', '旧版本'], ['none', '未确认'], ['failed', '有未解决发现']]],
  ['freshness', '同步', [['', '全部状态'], ['fresh', '最近确认'], ['issues', '待核对'], ['unsupported', '不支持观察']]],
  ['personal_review', '我的评审', [['', '默认范围'], ['awaiting_review', '当前版本待我评审'], ['re_review', '新版本待我重审'], ['reviewed', '我已审过此版本'], ['review_satisfied', '外部评审已满足']]],
  ['review', '外部评审', [['', '全部评审'], ...reviewOptions]],
  ['merge', '合并', [['', '全部'], ['open', 'Open'], ['merged', 'Merged'], ['unknown', '未知']]],
]
const deploymentFilters: Option[] = [['', '全部'], ['confirmed', '已确认部署'], ['unconfirmed', '部署未确认'], ['rolled_back', '已知回滚'], ['na', '无记录 / 不适用']]
const filterKeys = ['project', 'q', ...filterFields.map(([field]) => field), 'deployment']
const clearedFilters = Object.fromEntries([...filterKeys, 'view'].map(key => [key, '']))

const freshOpen = { merge: ['open'], freshness: ['fresh'] }
const facetValuesByView: Record<string, Record<string, string[]>> = {
  open: { merge: ['open'] },
  ready: freshOpen,
  unrequested: { ...freshOpen, review: ['not_requested', 'unrequested'] },
  feedback: { ...freshOpen, review: ['feedback'] },
  pending: { ...freshOpen, review: ['pending'] },
  merged: { merge: ['merged'] },
  unconfirmed: { merge: ['merged'], freshness: ['fresh'], deployment: ['unconfirmed'] },
  unknown: { merge: ['open', 'unknown'] },
  sync: { freshness: ['issues', 'stale', 'initial'] },
  rollback: { deployment: ['rolled_back', 'rollback'] },
}
const viewFacets = ['merge', 'review', 'deployment', 'freshness']

function viewAllowsFacet(view: string, key: string, value: string, scope: string) {
  if (!value || value === 'all') return true
  const allowed = view === 'open' && scope === 'review' && key === 'freshness' ? ['fresh'] : facetValuesByView[view]?.[key]
  return allowed?.includes(value) ?? true
}

function withScope(params: URLSearchParams, scope: string) {
  params.set('audience', scope === 'hidden' ? 'all' : scope)
  if (scope === 'hidden') params.set('hidden', 'true')
  return params
}

function viewCount(summary: DeliveryScope | undefined, view: string, local: boolean, requireConfirmedZero: boolean) {
  if (!summary || summary.counts[view] === undefined) return '—'
  const count = summary.counts[view]
  const coverage = coverageFor(summary, view)
  if (local || ['all', 'sync', 'unknown', 'rollback'].includes(view) ||
    (coverage.state === 'confirmed' && (count > 0 || !requireConfirmedZero || coverage.confirmed_zero))) return String(count)
  return count > 0 ? `≥${count}` : '—'
}

async function repositories(scope: string, signal: AbortSignal) {
  const found = new Set<string>()
  const params = withScope(new URLSearchParams({ limit: '100', sort: 'repo' }), scope)
  let cursor = ''
  do {
    if (cursor) params.set('cursor', cursor)
    const page = await api<DeliveryList>(`/delivery?${params}`, { signal })
    for (const a of page.items) if (a.project) found.add(a.project)
    cursor = page.next_cursor
  } while (cursor)
  return [...found].sort((a, b) => a.localeCompare(b))
}

export function Delivery() {
  const { query, navigate, open, refresh, notify, replaceQuery } = useApp()
  const scope = query.get('scope') || (query.get('hidden') === 'true' ? 'hidden' : query.get('audience')) || 'mine'
  const defaultView = scope === 'mine' || scope === 'review' ? 'open' : 'all'
  const incompatible = (view: string) => viewFacets.filter(key => !viewAllowsFacet(view, key, query.get(key) || '', scope))
  const merge = query.get('merge') || ''
  const selectedView = query.get('view') || ''
  const deployment = query.get('deployment') || ''
  const preferredView = merge === 'open' || merge === 'merged' ? merge
    : deployment && deployment !== 'all' ? 'all' : defaultView
  const fallbackView = incompatible(preferredView).length ? 'all' : preferredView
  const view = selectedView && !incompatible(selectedView).length ? selectedView : fallbackView
  const sort = query.get('sort') || 'attention'
  const environment = deliveryEnvironment(query)
  const deploymentLabel = environment === 'production' ? '生产部署' : `${environment} 部署`
  const [advanced, setAdvanced] = useState(false)
  const compact = query.get('compact') === '1'
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [saving, setSaving] = useState(false)
  const [pendingDiscovery, setPendingDiscovery] = useState<PendingDiscovery>()
  const [flashedErrors, setFlashedErrors] = useState<string[]>([])
  const [confirmManage, setConfirmManage] = useState(false)
  const searchQuery = query.get('q') || ''
  const [search, setSearch] = useState(searchQuery)

  function change(entries: Record<string, string>, keepCursor = false) {
    const next = new URLSearchParams(query)
    if (!keepCursor) next.delete('cursor')
    for (const [key, value] of Object.entries(entries)) {
      if (value) next.set(key, value)
      else next.delete(key)
    }
    if (next.toString() !== query.toString()) navigate('delivery', next)
  }

  function changeView(nextView: string, facets: Record<string, string> = {}) {
    const view = nextView || defaultView
    change({ view, ...Object.fromEntries(incompatible(view).map(key => [key, ''])), ...facets })
  }

  function changeFacet(key: string, value: string) {
    change(viewAllowsFacet(selectedView, key, value, scope) ? { [key]: value } : { view: '', [key]: value })
  }

  useEffect(() => { setSearch(searchQuery) }, [searchQuery])
  useEffect(() => {
    if (search === searchQuery) return
    const delay = window.setTimeout(() => change({ q: search.trim() }), 240)
    return () => window.clearTimeout(delay)
  }, [search, searchQuery, query.toString()])

  const params = withScope(new URLSearchParams({ sort, view, environment }), scope)
  for (const key of [...filterKeys, 'cursor']) {
    const value = query.get(key)
    if (value) params.set(key, value)
  }
  const requestPath = `/delivery?${params}`
  const list = useData<DeliveryList>(requestPath, signal => api(requestPath, { signal }))
  const summaryPath = `/delivery/summary?${new URLSearchParams({ environment })}`
  const summary = useData<Record<string, DeliveryScope>>(summaryPath, signal => api(summaryPath, { signal }))
  const sources = useDiscoveryStatus(() => { list.reload(); summary.reload() }, Boolean(pendingDiscovery && !pendingDiscovery.timedOut))
  const sourceItems = sources.data?.items

  useEffect(() => {
    if (!pendingDiscovery || pendingDiscovery.timedOut) return
    const timer = window.setTimeout(() => setPendingDiscovery({ ...pendingDiscovery, timedOut: true }), 15000)
    return () => window.clearTimeout(timer)
  }, [pendingDiscovery])

  useEffect(() => {
    if (!pendingDiscovery || !sourceItems || sources.error) return
    const completed = pendingDiscovery.providers.every(provider => sourceItems.some(source =>
      source.provider === provider && Boolean(source.checked_at && source.checked_at >= pendingDiscovery.accepted_at)))
    if (completed) setPendingDiscovery(undefined)
  }, [pendingDiscovery, sourceItems, sources.error])
  const repoOptions = useData(`delivery:repositories:${scope}:${advanced}`, signal => advanced ? repositories(scope, signal) : Promise.resolve([]))
  const records = list.data?.items ?? []
  const selectedRecords = records.filter(a => selected.has(a.id))
  const selectCount = selectedRecords.length
  const toManage = selectedRecords.filter(a => a.management_mode !== 'managed')
  const newSelfTargets = toManage.filter(a => !a.primary_followup_ref).length

  useEffect(() => {
    if (!list.data) return
    const visible = new Set(list.data.items.map(a => a.id))
    setSelected(previous => {
      const next = new Set([...previous].filter(id => visible.has(id)))
      return next.size === previous.size ? previous : next
    })
  }, [list.data])

  const project = query.get('project') || ''
  const projects = [...new Set([...repoOptions.data ?? [], ...records.map(a => a.project), project])].filter(Boolean).sort((a, b) => a.localeCompare(b))
  const fields: [string, string, Option[]][] = [
    ['project', '仓库', [['', '全部仓库'], ...projects.map(repo => [repo, repo] as const)]],
    ...filterFields, ['deployment', deploymentLabel, deploymentFilters],
  ]
  const active = fields.filter(([field]) => Boolean(query.get(field)))
  const scopeSummary = summary.data?.[scope]
  const coverage = list.data?.coverage?.state
  const requiresConfirmedZero = view === 'ready' || (scope === 'review' && view === 'open')
  const unknownEmpty = requiresConfirmedZero && !query.has('cursor') && !list.data?.coverage?.confirmed_zero
  const provider = query.get('platform')
  const scms = (sourceItems ?? []).filter(source => !provider || source.provider === provider)
  const availability = provider === 'other' || scope === 'hidden' ? undefined
    : pendingDiscovery && (!provider || pendingDiscovery.providers.includes(provider)) ? pendingDiscovery.timedOut ? 'timeout' : 'refreshing'
    : coverage === 'unconfigured' ? 'unconfigured'
    : sources.error || coverage === 'error' || scms.some(source => source.status === 'error' || source.status === 'misconfigured') ? 'error'
    : coverage === 'initial' || scms.some(source => source.configured && !source.last_success_at && ['pending_initial_sync', 'queued'].includes(source.status)) ? 'initial'
    : coverage === 'partial' && (!records.length || !scms.some(source => source.discovery_enabled)) ? 'partial'
    : undefined
  const countUnconfirmed = scope !== 'hidden' && provider !== 'other' && (coverage !== 'confirmed' || Boolean(availability))
  const noCount = Boolean(list.error) || !list.data || (!records.length && (unknownEmpty || countUnconfirmed))
  const pageCount = query.has('cursor') || Boolean(list.data?.next_cursor) ? '本页 ' : ''
  const cachedCount = `${pageCount}${records.length} 项缓存产物 · 总数待核对`
  const refreshLocked = saving || Boolean(pendingDiscovery && !pendingDiscovery.timedOut)
  const retryDiscovery = availability === 'error' || availability === 'timeout'

  function visibleCount(rollup: DeliveryScope | undefined, key: string, local = false, review = scope === 'review') {
    if (availability && !local && rollup?.counts[key] === 0) return '—'
    return viewCount(rollup, key, local, key === 'ready' || (key === 'open' && review))
  }

  function toggleDensity() {
    const next = new URLSearchParams(query)
    if (compact) next.delete('compact')
    else next.set('compact', '1')
    replaceQuery(next)
  }

  function clearFilters() {
    setSearch('')
    change(clearedFilters)
  }

  function changeScope(nextScope: string) {
    const hidden = nextScope === 'hidden'
    setSearch('')
    setSelected(new Set())
    setConfirmManage(false)
    change({ ...clearedFilters, scope: '', hidden: hidden ? 'true' : '', audience: hidden ? 'all' : nextScope })
  }

  function toggle(id: string) {
    setSelected(previous => {
      const next = new Set(previous)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  function selectPage(checked: boolean) {
    setSelected(checked ? new Set(records.map(a => a.id)) : new Set())
  }

  async function editSelected(patch: (a: Artifact) => object, chosen = selectedRecords) {
    if (!chosen.length || saving) return
    setSaving(true)
    setFlashedErrors([])
    try {
      const result = await write<BatchResult>('POST', '/artifacts/bulk', chosen.map(a => ({ id: a.id, expected_revision: a.revision, ...patch(a) })))
      const failures = result.items.filter(item => !item.ok)
      setSelected(new Set(failures.map(item => chosen[item.index].id)))
      setFlashedErrors(failures.map(item => `${chosen[item.index].title} · ${item.error?.message ?? '更新失败'}`))
      if (chosen.length > failures.length) notify(`已更新 ${chosen.length - failures.length} 项产物`)
      setConfirmManage(false)
      refresh()
    } catch (error) { setFlashedErrors([errorText(error)]) }
    finally { setSaving(false) }
  }

  async function refreshCache() {
    if (refreshLocked) return
    setSaving(true)
    setFlashedErrors([])
    try {
      const suffix = provider === 'gitlab' || provider === 'gerrit' ? `?provider=${provider}` : ''
      const receipt = await write<DiscoveryRequest>('POST', `/discovery/refresh${suffix}`)
      setPendingDiscovery({ ...receipt, timedOut: false })
      sources.reload()
      notify('列表检查已排队')
    } catch (error) {
      setFlashedErrors([errorText(error)])
      sources.reload()
    }
    finally { setSaving(false) }
  }

  const filtered = Boolean(active.length || searchQuery || (view !== 'all' && view !== defaultView))
  const hasFacetFilter = Boolean(active.length || searchQuery)
  const empty = availability ? '暂无可显示的缓存产物' : unknownEmpty ? '数量未确认，等待 SCM 同步'
    : filtered ? '未找到匹配产物' : view === 'open' ? '暂无进行中的产物' : '暂无产物'

  return <>
    <div className="scopebar" aria-label="交付范围">
      {scopes.filter(([key]) => key !== 'hidden' || scope === 'hidden' || Boolean(summary.data?.hidden?.counts.all)).map(([key, label]) =>
        <button key={key} className={`scope-option ${scope === key ? 'active' : ''}`} aria-pressed={scope === key}
          onClick={() => changeScope(key)}>
          {label}<span className="scope-count">{viewCount(summary.data?.[key], key === 'mine' || key === 'review' ? 'open' : 'all', key === 'hidden', key === 'review')}</span>
        </button>)}
      <div className="scope-end row tiny muted">
        {Boolean(scopeSummary?.counts.sync) && <button className="scope-sync" onClick={() => changeView('sync')}><Icon name="alert" size="sm" /> {hasFacetFilter ? '同步待核对' : `${scopeSummary?.counts.sync} 条同步待核对`}</button>}
        <span>{environment} · 缓存</span>
      </div>
    </div>
    <div className="status-filterbar">
      {scope === 'review' && personalReviewShortcuts.map(([key, label]) => {
        const selected = query.get('personal_review') === key
        return <button key={key} className={`status-filter ${selected ? 'active' : ''}`} aria-pressed={selected}
          onClick={() => changeView('open', { review: '', personal_review: key })}>{label}</button>
      })}
      {quickViews.map(([key, label]) => <button key={key} className={`status-filter ${view === key ? 'active' : ''}`} aria-pressed={view === key}
        onClick={() => changeView(key)}>{label} {!hasFacetFilter && <span>{visibleCount(scopeSummary, key, scope === 'hidden')}</span>}</button>)}
      <select className="details-field extra-views" aria-label="更多快捷视图" value={extraViews.some(([key]) => key === view) ? view : ''}
        onChange={event => changeView(event.target.value)}>
        <Options values={[[ '', '更多视图' ], ...deliveryViewOptions(extraViews, scope).map(([key, label]) => [key, hasFacetFilter ? label : `${label} ${visibleCount(scopeSummary, key, scope === 'hidden')}`] as const)]} />
      </select>
    </div>
    <div className="toolbar delivery-toolbar">
      <div className="field"><Icon name="search" size="sm" /><input aria-label="搜索产物" placeholder="标题、编号、仓库或标签" value={search} onChange={event => setSearch(event.target.value)} /></div>
      <button className={`btn ${advanced ? 'selected' : ''}`} aria-expanded={advanced} onClick={() => setAdvanced(!advanced)}><Icon name="filter" size="sm" />筛选{active.length ? ` · ${active.length}` : ''}</button>
      <div className="field sort-field"><select aria-label="排序" value={sort} onChange={event => change({ sort: event.target.value })}><Options values={sorts} /></select></div>
      <span className="grow" />
      <span className="tiny muted result-count" role="status">{noCount ? '数量未确认' : countUnconfirmed ? cachedCount : `${pageCount}${records.length} 个产物`}</span>
      <button className="btn density-btn" onClick={toggleDensity}><Icon name="list" size="sm" />{compact ? '舒适' : '紧凑'}</button>
      {!retryDiscovery && <button className="btn small" onClick={refreshCache} disabled={refreshLocked}><Icon name="refresh" size="sm" />刷新缓存</button>}
    </div>
    {advanced ? <div className="advanced-filters">
      {fields.map(([key, label, options]) => <label key={key}><span>{label}</span><select className="details-field" aria-label={`${label}筛选`} value={query.get(key) || ''}
        onChange={event => changeFacet(key, event.target.value)}><Options values={options} /></select></label>)}
      <div className="advanced-actions"><button className="btn small ghost" onClick={clearFilters}>清除条件</button></div>
      <State error={repoOptions.error} retry={repoOptions.reload} />
    </div> : active.length > 0 && <div className="active-filters">
      {active.map(([key, label, options]) => <button className="summary-chip" key={key} onClick={() => change({ [key]: '' })}>
        {label}：{options.find(([value]) => value === query.get(key))?.[1] || query.get(key)} <Icon name="x" size="sm" />
      </button>)}
    </div>}
    {availability && <div className="inline-alert delivery-source-notice" role="status">
      <Icon name={['initial', 'refreshing', 'timeout'].includes(availability) ? 'clock' : 'alert'} size="sm" />
      <div className="grow">
        <div>{{
          unconfigured: '尚未配置 SCM', initial: '等待首次列表检查，数量尚未确认', partial: '交付范围未确认',
          error: 'SCM 列表状态异常，保留缓存产物', refreshing: '正在检查 SCM 列表，数量待核对',
          timeout: 'SCM 列表检查尚未完成，数量待核对',
        }[availability]}</div>
        {scms.map(source => source.last_success_at && <div className="tiny muted" key={source.provider}>
          {discoveryProviderName(source.provider)} 最近成功检查列表 · <time dateTime={source.last_success_at}>{formatDate(source.last_success_at)}</time>
        </div>)}
        {availability === 'unconfigured' && <div className="tiny muted">可手工登记产物，或运行 <code>{'pmc artifact add <URL>'}</code></div>}
      </div>
      {availability === 'unconfigured' && <button className="btn small" onClick={() => navigate('settings')}>前往设置</button>}
      {retryDiscovery && <button className="btn small" disabled={refreshLocked} onClick={refreshCache}>重试列表检查</button>}
    </div>}
    {view === 'sync' && <div className="inline-alert"><Icon name="alert" size="sm" /><span>保留上次成功快照。未知和陈旧状态不计入已确认的可操作数量。</span></div>}
    {flashedErrors.length > 0 && <State error={flashedErrors.join('；')} />}
    {records.length > 0 && <div className="mobile-select-all"><label className="row"><input type="checkbox" className="check" checked={selectCount === records.length} onChange={event => selectPage(event.target.checked)} />选择全部可见产物</label></div>}
    {selectCount > 0 && <div className="selectionbar">
      <b>已选 {selectCount} 项可见产物</b><span className="grow" />
      {!toManage.length ? <span>所选产物均已持续跟进</span> : confirmManage ? <>
        <span>为 {toManage.length} 项启用持续跟进{newSelfTargets > 0 && `，其中 ${newSelfTargets} 项以产物自身为主要接续目标`}</span>
        <button className="btn small primary" disabled={saving} onClick={() => editSelected(a => ({
          management_mode: 'managed',
          ...(a.primary_followup_ref ? {} : { primary_followup_ref: 'self' }),
        }), toManage)}>确认跟进</button>
      </> : <button className="btn small" disabled={saving} onClick={() => setConfirmManage(true)}>设为持续跟进</button>}
      <button className="btn small" disabled={saving} onClick={() => editSelected(() => ({ management_mode: 'tracked' }))}>仅观察</button>
      <button className="btn small" disabled={saving} onClick={() => editSelected(() => ({ hidden: scope !== 'hidden' }))}>{scope === 'hidden' ? '恢复纳管' : '隐藏'}</button>
      <button className="btn small ghost" disabled={saving} onClick={() => { setSelected(new Set()); setConfirmManage(false) }}>取消选择</button>
    </div>}
    <div className="tablewrap">
      <State loading={list.loading && !list.data} error={list.error} retry={list.reload} empty={list.data && !records.length ? empty : undefined} />
      {records.length > 0 && <div className="table-scroll"><table className={`data-table delivery-table ${compact ? 'compact' : ''}`}>
        <thead><tr><th className="select-col"><input type="checkbox" className="check" aria-label="选择全部可见产物" checked={selectCount === records.length} onChange={event => selectPage(event.target.checked)} /></th>
          <th className="title-col">产物</th><th scope="col">创建时间</th><th>外部 Review</th><th>独立审查</th><th>合并</th><th>{deploymentLabel}</th><th>纳管</th><th>最近确认 / 同步</th></tr></thead>
        <tbody>{records.map(a => <ArtifactRow key={a.id} artifact={a} deploymentLabel={deploymentLabel} selected={selected.has(a.id)} onSelect={() => toggle(a.id)} onOpen={() => open('artifact', a.id)} />)}</tbody>
      </table></div>}
      {list.data && !records.length && filtered && !advanced && <div className="row delivery-empty-action"><button className="btn small" onClick={clearFilters}>清除筛选</button></div>}
      <div className="tablefoot"><span>{noCount ? '当前数量未知' : countUnconfirmed ? `显示 ${cachedCount}` : `显示 ${records.length} 项${scopeSummary?.counts.all !== undefined ? ` / ${scopeSummary.counts.all} 项缓存产物` : ''}`}</span>
        <div className="row">
          {query.has('cursor') && <button className="link" onClick={() => change({ cursor: '' }, true)}>回到首页</button>}
          {list.data?.next_cursor && <button className="link" onClick={() => change({ cursor: list.data?.next_cursor || '' }, true)}>下一页 <Icon name="chevron" size="sm" /></button>}
        </div>
      </div>
    </div>
  </>
}

function ArtifactRow({ artifact: a, deploymentLabel, selected, onSelect, onOpen }: {
  artifact: Artifact; deploymentLabel: string; selected: boolean; onSelect: () => void; onOpen: () => void
}) {
  const ref = artifactRef(a)
  const uri = externalURL(a.uri)
  const managed = a.management_mode === 'managed'
  const issue = ['initial', 'stale'].includes(a.delivery.freshness)
  const assignedReview = a.delivery.review_assignment === 'assigned' && a.delivery.merge === 'open'
  const createdAt = a.snapshot?.external_created_at
  const knownCreationTime = createdAt && Number.isFinite(Date.parse(createdAt))
  return <tr className={`${issue ? 'sync-alert' : ''} ${!a.observation_supported ? 'no-deploy' : ''}`} tabIndex={0} onClick={onOpen}
    onKeyDown={event => { if (event.target === event.currentTarget && ['Enter', ' '].includes(event.key)) { event.preventDefault(); onOpen() } }}>
    <td className="select-col"><input type="checkbox" className="check select-artifact" aria-label={`选择 ${ref}`} checked={selected} onClick={event => event.stopPropagation()} onChange={onSelect} /></td>
    <td className="title-cell"><div className="row">
      <div className="platform-icon" title={platformName(a)}><Icon name={a.observation_supported ? 'git' : 'file'} /></div>
      <div className="grow"><strong>{a.title}</strong><div className="sub"><span className="mono">{ref}</span>{a.project && <><span>·</span><span className="truncate">{a.project}</span></>}{assignedReview && <span className="scope-sub">{a.delivery.freshness === 'stale' ? '上次确认指派给我' : ['reviewed', 'review_satisfied'].includes(a.delivery.personal_review ?? '') ? '仍在评审名单' : '指派给我评审'}</span>}</div></div>
      {uri && <a className="external-link" href={uri} target="_blank" rel="noopener noreferrer" onClick={event => event.stopPropagation()} aria-label={`打开 ${ref} 外部链接`}><Icon name="external" size="sm" /></a>}
    </div></td>
    <td className="delivery-created" aria-label={knownCreationTime ? undefined : '创建时间未知'}>
      <span className="delivery-created-label">创建时间</span>
      {knownCreationTime ? <time dateTime={createdAt}>{formatDate(createdAt)}</time> : <span className="faint">—</span>}
    </td>
    <td data-label="外部评审"><DeliveryLabel artifact={a} field="review" /><ReviewNext artifact={a} /></td>
    <td data-label="独立审查"><DeliveryLabel artifact={a} field="verification" /></td>
    <td data-label="合并"><DeliveryLabel artifact={a} field="merge" /></td>
    <td className="deployment-cell" data-label={deploymentLabel}><DeliveryLabel artifact={a} field="deployment" />{a.delivery.deployment === 'confirmed' && <div className="evidence-caption">最近确认 · 非实时</div>}</td>
    <td data-label="纳管"><span className={`mini-state ${managed ? 'managed' : ''}`}>{a.hidden ? '已隐藏' : <><span className={`dot ${managed ? 'blue' : ''}`} />{managed ? '持续跟进' : '仅观察'}</>}</span></td>
    <td data-label="同步"><Freshness artifact={a} /></td>
  </tr>
}
