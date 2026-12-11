import { Fragment, useEffect, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { api, Icon, State, useApp, useData, write } from './shared'
import {
  applicabilityLabel, observedApplicability, artifactRef, ReviewNext, deliveryEnvironment, DeliveryLabel, deploymentVerdicts, errorText, externalLabels, externalURL,
  Facts, formatDate, Freshness, independenceOptions, optionLabel, Options, platformName,
  relations, Section, Tag, verificationKinds, verificationVerdicts,
} from './delivery-ui'
import type { Artifact, Page, Verification } from './delivery-ui'

type Submit = (data: FormData) => Promise<unknown>
type Activity = { id: number; kind: string; summary: string; actor?: string; created_at: string }
type Run = { id: string; status: string; role: string; prompt?: string; created_at: string }
const runStates: Record<string, string> = {
  queued: '等待执行', starting: '正在启动', running: '执行中', completed: '已结束', failed: '执行异常',
  cancelled: '已取消', unknown: '待核对', interrupted: '已中断',
}

const encoded = encodeURIComponent
const artifactPath = (id: string) => `/artifacts/${encoded(id)}`
const verificationPath = (id: string) => `/verifications/${encoded(id)}`
const splitLines = (value: string) => value.split(/\r?\n/).map(part => part.trim()).filter(Boolean)
const field = (data: FormData, name: string) => String(data.get(name) ?? '').trim()

function useSave() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function perform(action: () => Promise<unknown>) {
    if (busy) return
    setBusy(true)
    setError('')
    try { await action() }
    catch (failure) { setError(errorText(failure)) }
    finally { setBusy(false) }
  }
  return { busy, error, perform }
}

function FormRow({ label, children }: { label: string; children: ReactNode }) {
  return <div className="form-row"><label>{label}{children}</label></div>
}

function EditForm({ children, submit, onClose, onSubmit, className = '' }: {
  children: ReactNode; submit: string; onClose: () => void; onSubmit: Submit; className?: string
}) {
  const save = useSave()
  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    void save.perform(() => onSubmit(form))
  }
  return <form className={className} onSubmit={handleSubmit}>
    {children}
    <State error={save.error} />
    <div className="modal-actions">
      <button className="btn" type="button" onClick={onClose} disabled={save.busy}>取消</button>
      <button className="btn primary" type="submit" disabled={save.busy}>{save.busy ? '正在保存…' : submit}</button>
    </div>
  </form>
}

export function ArtifactCreate() {
  const { close, open, notify, refresh } = useApp()
  const [mode, setMode] = useState('tracked')
  const [destination, setDestination] = useState('self')
  const [work, setWork] = useState('')
  return <EditForm submit="登记产物" onClose={close} onSubmit={async data => {
    const title = field(data, 'title')
    const target = field(data, 'followup_work')
    const artifact = await write<Artifact>('POST', '/artifacts', {
      uri: field(data, 'uri'), ...(title ? { title } : {}),
      ...(work.trim() ? { work_id: work.trim(), relation: field(data, 'relation') } : {}),
      ...(mode === 'managed' ? { management_mode: 'managed', primary_followup_ref: destination === 'self' ? 'self' : target, primary_followup_kind: destination === 'self' ? 'artifact' : 'work' } : {}),
    })
    refresh()
    notify('已登记产物')
    open('artifact', artifact.id)
  }}>
    <FormRow label="外部 URL"><input name="uri" aria-label="外部 URL" type="url" placeholder="https://gitlab.example.org/…" required data-autofocus /></FormRow>
    <FormRow label="标题（可选）"><input name="title" aria-label="产物标题" placeholder="例如：修复接口超时" /></FormRow>
    <FormRow label="管理方式"><select name="mode" value={mode} onChange={event => setMode(event.target.value)}>
      <option value="tracked">仅观察</option><option value="managed">持续跟进</option>
    </select></FormRow>
    {mode === 'managed' && <>
      <FormRow label="主要接续目标"><select value={destination} onChange={event => setDestination(event.target.value)}>
        <option value="self">产物自身</option><option value="work">工作事项</option>
      </select></FormRow>
      {destination === 'work' && <FormRow label="接续工作 ID"><input name="followup_work" required defaultValue={work} /></FormRow>}
    </>}
    <FormRow label="关联工作 ID（可选）"><input name="work" value={work} onChange={event => setWork(event.target.value)} /></FormRow>
    {work.trim() && <FormRow label="关系"><select name="relation"><Options values={relations} /></select></FormRow>}
  </EditForm>
}

export function ArtifactDetail({ id }: { id: string }) {
  const { notify, refresh, open, query, detailTab: tab, setDetailTab: setTab } = useApp()
  const environment = deliveryEnvironment(query)
  const path = artifactPath(id) + (environment === 'production' ? '' : `?${new URLSearchParams({ environment })}`)
  const detail = useData<Artifact>(path, signal => api(path, { signal }))
  const [labelsOpen, setLabelsOpen] = useState(false)
  const [relationshipOpen, setRelationshipOpen] = useState(false)
  const [followupOpen, setFollowupOpen] = useState(false)
  const [verificationOpen, setVerificationOpen] = useState(false)
  const [waiting, setWaiting] = useState<{ previousCheck: string }>()
  const action = useSave()
  const a = detail.data
  const targetID = a?.id || id
  const verification = useData<Page<Verification>>(`artifact:${targetID}:verification`, signal => api(`/verifications?target=${encoded(targetID)}`, { signal }))
  const environmentCheckPath = `/verifications?${new URLSearchParams({ target: targetID, kind: 'production_check', environment, limit: '1' })}`
  const environmentChecks = useData<Page<Verification>>(environmentCheckPath, signal => api(environmentCheckPath, { signal }), tab === 'overview')
  const workFollowup = a?.management_mode === 'managed' && a.primary_followup_kind === 'work' ? a.primary_followup_ref : ''
  const work = useData<{ id: string; title: string; status: string } | undefined>(`artifact:work:${workFollowup}`, signal => workFollowup
    ? api(`/work/${encoded(workFollowup)}`, { signal })
    : Promise.resolve(undefined))

  useEffect(() => {
    if (!waiting) return
    const timer = window.setInterval(detail.reload, 1600)
    const timeout = window.setTimeout(() => setWaiting(undefined), 12000)
    return () => { window.clearInterval(timer); window.clearTimeout(timeout) }
  }, [waiting, detail.reload])
  useEffect(() => {
    if (waiting && a?.checked_at && a.checked_at !== waiting.previousCheck) setWaiting(undefined)
  }, [a?.checked_at, waiting])

  if (!a) return <div className="drawer-main"><State loading={detail.loading} error={detail.error} retry={detail.reload} /></div>

  const artifact = a
  const uri = externalURL(a.uri)
  const managed = a.management_mode === 'managed'
  const stale = a.delivery.freshness === 'stale'
  const followup = a.primary_followup_kind === 'work' ? a.primary_followup_ref : a.id
  const continuation = a.hidden ? '已隐藏 · 停止纳管' : !managed ? '仅观察，不自动修改'
    : work.data?.status === 'paused' ? '目标暂停 · 不自动派发'
    : work.data?.status === 'cancelled' ? '目标已取消 · 需核对后续责任'
    : !a.observation_supported ? '无自动 Observer · 需显式安排' : '已绑定跟进目标 · 等待事件或接续安排'
  const reasons = a.discovery_reasons
  const discovery = [
    a.delivery.mine ? '我的交付' : reasons.includes('owned') ? '曾列入我的交付范围' : '',
    reasons.includes('review_requested') ? '曾列入我的评审范围' : '',
    reasons.includes('manual') ? '手工登记' : reasons.length ? '自动发现' : '',
  ].filter(Boolean).join(' · ')
  const listMerged = a.delivery.merge === 'merged' && a.delivery.merge_source === 'discovery'
  const detailFresh = a.delivery.freshness === 'fresh'
  const externalCondition = !a.observation_supported ? '不适用' : listMerged ? '来源列表显示已合并'
    : a.delivery.merge === 'merged' && !stale ? '已合并'
    : detailFresh && a.delivery.mergeability === 'eligible' ? '已确认具备条件' : detailFresh && a.delivery.mergeability === 'blocked' ? '外部平台报告未满足条件'
    : '尚未确认。评审通过不等于可合并'
  const recorded = verification.data?.items ?? []
  const environmentCheck = environmentChecks.data?.items[0]
  const observationLabel = environment === 'production' ? '生产观察' : `${environment} 环境观察`

  async function update(patch: object, message = '已更新产物') {
    await write('PATCH', artifactPath(artifact.id), { expected_revision: artifact.revision, ...patch })
    refresh()
    notify(message)
  }

  async function copy() {
    try { await navigator.clipboard.writeText(artifact.uri); notify('已复制外部引用') }
    catch { notify('复制失败，可从外部引用手工复制') }
  }

  return <>
    <div className="drawer-main artifact-drawer">
      <div className="eyebrow">{[platformName(a), a.project, artifactRef(a)].filter(Boolean).join(' · ')}</div>
      <h1>{a.title}</h1>
      <div className="tags">
        <DeliveryLabel artifact={a} field="merge" /><DeliveryLabel artifact={a} field="review" />
        <DeliveryLabel artifact={a} field="verification" /><DeliveryLabel artifact={a} field="deployment" />{a.hidden && <Tag>已隐藏</Tag>}
      </div>
      <State error={detail.error || action.error} retry={detail.error ? detail.reload : undefined} />
      {stale ? <div className="inline-alert artifact-sync-alert"><Icon name="alert" size="sm" /><span>{a.last_error || '缓存待核对，保留上次成功快照。'}</span></div>
        : a.delivery.freshness === 'initial' ? <div className="inline-alert artifact-sync-alert"><Icon name="clock" size="sm" /><span>尚未获得首次快照，当前状态未知。</span></div>
        : !a.observation_supported ? <div className="inline-alert artifact-sync-alert"><Icon name="file" size="sm" /><span>普通外部引用可手工记录证据或安排业务 Skill。</span></div> : null}
      <Section title="后续责任">
        <div className="continuation-box"><div className="row"><Icon name="link" size="sm" /><b>{continuation}</b></div>
          <div className="small muted">{managed ? `主要目标：${followup === a.id ? '产物自身' : followup}` : '不会默认派发 Agent'}</div>
        </div>
        {followupOpen && <FollowupForm artifact={a} close={() => setFollowupOpen(false)} save={async (kind, target) => {
          await update({ management_mode: 'managed', primary_followup_kind: kind, primary_followup_ref: target }, '已保存主要接续目标')
          setFollowupOpen(false)
        }} />}
      </Section>
      <Facts entries={[
        ['发现范围', discovery || '—'],
        ['纳管方式', <Tag color={managed && !a.hidden ? 'blue' : ''}>{a.hidden ? '已隐藏' : managed ? '持续跟进' : '仅观察'}</Tag>],
        ['主要接续目标', managed && !a.hidden ? <div className="row">
          {a.primary_followup_kind === 'work' ? <button className="link" onClick={() => open('work', followup)}>{work.data?.title || followup}</button> : <span>产物自身 · {a.id}</span>}
          <button className="btn small ghost" onClick={() => setFollowupOpen(!followupOpen)}>改绑</button>
        </div> : '无自动跟进'],
        ['外部合并条件', <>{externalCondition}<ReviewNext artifact={a} /></>],
        ['最近确认版本', <span className="mono">{a.snapshot.revision || '—'}</span>],
        ['同步状态', <Freshness artifact={a} />],
        ['关联工作', <div className="artifact-relations">
          {(a.work ?? []).map(link => <div className="row" key={`${link.work_id}:${link.relation}`} title={link.note || undefined}>
            <button className="link grow" onClick={() => open('work', link.work_id)}>{link.work_id} {link.title}</button>
            <Tag>{optionLabel(relations, link.relation)}</Tag>
            <button className="iconbtn" aria-label={`解除关联 ${link.work_id}（${optionLabel(relations, link.relation)}）`} disabled={action.busy} onClick={() => action.perform(async () => {
              await write('DELETE', `/work/${encoded(link.work_id)}/artifacts/${encoded(a.id)}?relation=${encoded(link.relation)}`)
              refresh(); notify('已解除关联')
            })}><Icon name="x" size="sm" /></button>
          </div>)}
          <div className="row">{!a.work?.length && <span className="muted">未关联</span>}<button className="btn small ghost" onClick={() => setRelationshipOpen(!relationshipOpen)}>关联工作</button></div>
          {relationshipOpen && <EditForm className="artifact-inline-form" submit="保存关联" onClose={() => setRelationshipOpen(false)} onSubmit={async data => {
            await write('POST', `/work/${encoded(field(data, 'work'))}/artifacts/${encoded(a.id)}`, { relation: field(data, 'relation'), note: field(data, 'note') })
            setRelationshipOpen(false); refresh(); notify('已关联工作')
          }}>
            <FormRow label="工作 ID"><input name="work" required /></FormRow>
            <FormRow label="关系"><select name="relation"><Options values={relations} /></select></FormRow>
            <FormRow label="备注（可选）"><input name="note" /></FormRow>
          </EditForm>}
        </div>],
        ['外部标签', <div className="labelgroup">{externalLabels(a).map(label => <Tag key={label}>{label}</Tag>)}{externalLabels(a).length === 0 && '—'}</div>],
        ['自定义标签', <>
          <div className="labelgroup">{a.labels.map(label => <Tag key={label}>{label}</Tag>)}{a.labels.length === 0 && <span className="muted">—</span>}
            <button className="btn small ghost" onClick={() => setLabelsOpen(!labelsOpen)}>编辑</button></div>
          {labelsOpen && <EditForm className="artifact-inline-form" submit="保存标签" onClose={() => setLabelsOpen(false)} onSubmit={async data => {
            const next = new Set(splitLines(field(data, 'labels')))
            await update({ labels_add: [...next].filter(label => !a.labels.includes(label)), labels_remove: a.labels.filter(label => !next.has(label)) })
            setLabelsOpen(false)
          }}><FormRow label="自定义标签（每行一个）"><textarea name="labels" defaultValue={a.labels.join('\n')} rows={3} /></FormRow></EditForm>}
        </>],
        ['外部引用', <div className="row">
          {uri ? <a className="link grow truncate" href={uri} target="_blank" rel="noopener noreferrer">打开外部引用 <Icon name="external" size="sm" /></a> : <span className="small grow artifact-reference">{a.uri}</span>}
          <button className="iconbtn" aria-label="复制外部引用" onClick={copy}><Icon name="copy" size="sm" /></button>
        </div>],
      ]} />
      <div className="section-tab"><div className="tabs" role="tablist" aria-label="产物详情视图">
        {([['overview', '概况'], ['verification', '验证证据'], ['history', '相关动态']] as const).map(([key, label]) =>
          <button className={`tab ${key === tab ? 'active' : ''}`} key={key} role="tab" aria-selected={key === tab} onClick={() => setTab(key)}>{label}</button>)}
      </div></div>
      {tab === 'history' ? <>
        <ArtifactRuns artifactID={a.id} />
        <ArtifactHistory key={a.id} artifactID={a.id} />
      </> : tab === 'verification' ? <>
        <div className="row artifact-evidence-actions"><button className="btn small" onClick={() => setVerificationOpen(!verificationOpen)}><Icon name="plus" size="sm" />登记验证</button></div>
        {verificationOpen && <VerificationForm artifact={a} onClose={() => setVerificationOpen(false)} />}
        <EvidenceList artifact={a} />
      </> : <>
        <Section title="交付事实"><div className="panel">
          <div className="panel-row row space"><span className="small">外部评审</span><DeliveryLabel artifact={a} field="review" /></div>
          <div className="panel-row row space"><span className="small">合并状态</span><DeliveryLabel artifact={a} field="merge" /></div>
          <div className="panel-row row space"><span className="small">{a.delivery.environment} · 最近确认部署</span><DeliveryLabel artifact={a} field="deployment" /></div>
          <div className="panel-row row space"><span className="small">{observationLabel}</span>
            <State error={environmentChecks.error} retry={environmentChecks.reload} loading={environmentChecks.loading && !environmentChecks.data} />
            {environmentCheck ? <div className="row">
              <time className="tiny muted" dateTime={environmentCheck.observed_at}>{formatDate(environmentCheck.observed_at)}</time>
              <button className="link" onClick={() => open('verification', environmentCheck.id)}>记录结论：{verdictLabel(environmentCheck)}</button>
              <Tag>{applicabilityLabel(observedApplicability(environmentCheck, a)) || '适用性未确认'}</Tag>
            </div> : environmentChecks.data && <Tag>暂无观察记录</Tag>}
          </div>
        </div></Section>
        {a.kind === 'gerrit_change' && <GerritReviewRecords artifact={a} />}
        <Section title="当前跟进"><div className="drawer-note">{continuation}</div></Section>
        <ArtifactRuns artifactID={a.id} />
        <Section title="验证摘要">
          <State loading={verification.loading && !verification.data} error={verification.error} retry={verification.reload} empty={verification.data?.items.length === 0 ? '暂无适用于当前产物的验证记录' : undefined} />
          {recorded.length > 0 && <div className="panel">{recorded.slice(0, 3).map(item => <EvidenceRow key={item.id} item={item} artifact={a} />)}</div>}
          {recorded.length > 3 && <button className="link" onClick={() => setTab('verification')}>查看全部验证证据 <Icon name="chevron" size="sm" /></button>}
        </Section>
      </>}
    </div>
    <div className="drawer-footer">
      <button className="btn small ghost" disabled={action.busy} onClick={() => action.perform(() => update({ hidden: !a.hidden }, a.hidden ? '已恢复纳管' : '已隐藏产物'))}>{a.hidden ? '恢复纳管' : '隐藏'}</button>
      {!a.hidden && <button className="btn" disabled={action.busy} onClick={() => managed ? action.perform(() => update({ management_mode: 'tracked' }, '已设为仅观察')) : setFollowupOpen(true)}>{managed ? '设为仅观察' : '接手跟进'}</button>}
      {a.observation_supported && !a.hidden && <button className="btn" disabled={action.busy || Boolean(waiting)} onClick={() => action.perform(async () => {
        await write('POST', `${artifactPath(a.id)}/refresh`)
        notify('已提交缓存刷新，等待同步')
        setWaiting({ previousCheck: a.checked_at }); detail.reload()
      })}><Icon name="refresh" size="sm" />{waiting ? '同步待核对' : '刷新缓存'}</button>}
      {uri && <a className="btn primary" href={uri} target="_blank" rel="noopener noreferrer"><Icon name="external" size="sm" />打开外部引用</a>}
    </div>
  </>
}

function GerritReviewRecords({ artifact }: { artifact: Artifact }) {
  const { comments, messages, feedback_coverage, transport } = artifact.snapshot
  const partial = feedback_coverage === 'partial'
  const notes = {
    ...comments,
    '': transport === 'http' ? messages ?? [] : comments?.[''] ?? [],
  }
  const records = Object.entries(notes).flatMap(([path, entries]) =>
    (entries ?? []).flatMap(comment => comment?.message?.trim() ? [{ path, comment }] : []))
  if (!partial && !records.length) return null
  const source = { ssh: 'Gerrit SSH', http: 'Gerrit REST' }[transport ?? ''] ?? 'Gerrit'
  return <Section title="Gerrit 评审记录">
    <div className="small muted">{[source, artifact.delivery.freshness === 'stale' && '缓存记录', partial && '评审覆盖不全'].filter(Boolean).join(' · ')}</div>
    {records.length > 0 ? <details className="artifact-review-records">
      <summary>查看评审原文</summary>
      <ul className="panel" role="list">{records.map(({ path, comment }, index) => {
        const author = comment.author?.name || comment.author?.username || comment.author?.email || '作者未上报'
        const patchset = comment.patch_set || comment._revision_number
        const location = path ? (comment.line ? `${path}:${comment.line}` : path) : '变更消息'
        const recordedAt = comment.date || comment.updated
        const lastKnown = comment.last_known && '上次记录'
        const stateKnown = comment.id && typeof comment.unresolved === 'boolean'
        const state = path && (stateKnown ? (comment.unresolved ? '记录时未解决' : '记录时已解决')
          : comment.last_known ? '记录时解决状态未知' : '当前解决状态未知')
        const previousState = path && comment.id && !stateKnown && typeof comment.last_known_unresolved === 'boolean' &&
          (comment.last_known_unresolved ? '上次明确记录为未解决' : '上次明确记录为已解决')
        return <li className="panel-row" key={index}>
          <div className="small muted">{[location, patchset && `PS ${patchset}`, author, lastKnown, state, previousState].filter(Boolean).join(' · ')}
            {recordedAt && <> · <time dateTime={recordedAt}>{formatDate(recordedAt)}</time></>}
          </div>
          <div className="artifact-review-body">{comment.message}</div>
        </li>
      })}</ul>
    </details> : <div className="small muted">未取得可显示的评审原文</div>}
  </Section>
}

function ArtifactHistory({ artifactID }: { artifactID: string }) {
  const [cursor, setCursor] = useState('')
  const path = `/activity?${new URLSearchParams({ object_id: artifactID, order: 'desc', limit: '25', ...(cursor ? { cursor } : {}) })}`
  const history = useData<Page<Activity>>(path, signal => api(path, { signal }))
  const items = history.data?.items ?? []
  const next = history.data?.next_cursor
  return <Section title="相关动态">
    <State loading={history.loading && !history.data} error={history.error} retry={history.reload}
      empty={history.data && !items.length ? '暂无相关动态' : undefined} />
    {items.length > 0 && <div className="panel activity-list">{items.map(item => <div key={item.id} className="panel-row row">
      <Icon name="activity" size="sm" />
      <div className="grow"><div className="small bold">{item.summary}</div><div className="tiny muted">{[item.actor, item.kind].filter(Boolean).join(' · ')}</div></div>
      <time className="tiny muted" dateTime={item.created_at}>{formatDate(item.created_at)}</time>
    </div>)}</div>}
    {(cursor || next) && <div className="artifact-pagination row">
      {cursor && <button className="link" onClick={() => setCursor('')}>回到最新动态</button>}
      {next && <button className="link" onClick={() => setCursor(next)}>查看更早动态 <Icon name="chevron" size="sm" /></button>}
    </div>}
  </Section>
}

function ArtifactRuns({ artifactID }: { artifactID: string }) {
  const { open } = useApp()
  const [cursor, setCursor] = useState('')
  const path = `/runs?${new URLSearchParams({ target_kind: 'artifact', target: artifactID, limit: '10', ...(cursor ? { cursor } : {}) })}`
  const runs = useData<Page<Run>>(path, signal => api(path, { signal }))
  const items = runs.data?.items ?? []
  return <Section title="关联运行">
    <State loading={runs.loading && !runs.data} error={runs.error} retry={runs.reload} empty={runs.data && items.length === 0 ? '暂无关联运行' : undefined} />
    {items.length > 0 && <div className="panel">{items.map(run => <div className="panel-row row" key={run.id}>
      <Icon name="terminal" size="sm" />
      <div className="grow"><button className="link small" onClick={() => open('run', run.id)}>{run.prompt || run.id}</button>
        <div className="tiny muted">{[run.id, formatDate(run.created_at)].join(' · ')}</div>
      </div>
      <Tag>{runStates[run.status] || run.status}</Tag>
    </div>)}</div>}
    {(cursor || runs.data?.next_cursor) && <div className="artifact-pagination row">
      {cursor && <button className="link" onClick={() => setCursor('')}>回到首页</button>}
      {runs.data?.next_cursor && <button className="link" onClick={() => setCursor(runs.data?.next_cursor || '')}>下一页 <Icon name="chevron" size="sm" /></button>}
    </div>}
  </Section>
}

function FollowupForm({ artifact, close, save }: { artifact: Artifact; close: () => void; save: (kind: string, id: string) => Promise<unknown> }) {
  const [selected, setSelected] = useState(artifact.primary_followup_kind === 'work' ? artifact.primary_followup_ref : 'self')
  const linked = new Map((artifact.work ?? []).map(item => [item.work_id, item.title || item.work_id]))
  if (artifact.primary_followup_kind === 'work' && !linked.has(artifact.primary_followup_ref)) linked.set(artifact.primary_followup_ref, artifact.primary_followup_ref)
  return <EditForm className="artifact-inline-form" submit="保存接续目标" onClose={close} onSubmit={data =>
    save(selected === 'self' ? 'artifact' : 'work', selected === 'custom' ? field(data, 'work') : selected)
  }>
    <FormRow label="主要接续目标"><select value={selected} onChange={event => setSelected(event.target.value)}>
      <option value="self">产物自身 · {artifact.id}</option>
      {[...linked].map(([id, label]) => <option key={id} value={id}>{id} · {label}</option>)}
      <option value="custom">其他工作事项</option>
    </select></FormRow>
    {selected === 'custom' && <FormRow label="接续工作 ID"><input name="work" required /></FormRow>}
  </EditForm>
}

function VerificationForm({ artifact, onClose }: { artifact: Artifact; onClose: () => void }) {
  const { notify, refresh } = useApp()
  const [kind, setKind] = useState('test')
  const [requestID] = useState(() => globalThis.crypto?.randomUUID?.() ?? `web-verification-${Date.now()}-${Math.random().toString(36).slice(2)}`)
  return <EditForm className="artifact-inline-form artifact-verification-form" submit="保存验证" onClose={onClose} onSubmit={async data => {
    const localDate = field(data, 'observed_at')
    const reviewer = field(data, 'reviewer')
    await write('POST', '/verifications', {
      request_id: requestID, target: artifact.id, kind, verdict: field(data, 'verdict'), summary: field(data, 'summary'),
      subject: { uri: artifact.uri, revision: field(data, 'revision'), base_revision: field(data, 'base_revision'), scope: field(data, 'scope') },
      ...(localDate ? { observed_at: new Date(localDate).toISOString() } : {}),
      ...(reviewer ? { reviewer: { name: reviewer } } : {}),
      independence: field(data, 'independence') || 'unknown',
      environment: field(data, 'environment'), source_work: field(data, 'source_work'),
      findings: splitLines(field(data, 'findings')), evidence_refs: splitLines(field(data, 'evidence')),
    })
    onClose(); refresh(); notify('已登记验证证据')
  }}>
    <FormRow label="证据类型"><select value={kind} onChange={event => setKind(event.target.value)}><Options values={verificationKinds} /></select></FormRow>
    <FormRow label="结论"><select key={kind} name="verdict" defaultValue={kind === 'deployment' ? 'unconfirmed' : 'passed'}><Options values={kind === 'deployment' ? deploymentVerdicts : verificationVerdicts} /></select></FormRow>
    <FormRow label="结论摘要"><textarea name="summary" required rows={3} /></FormRow>
    <div className="artifact-form-grid">
      <FormRow label="版本"><input name="revision" defaultValue={artifact.delivery.freshness === 'fresh' ? artifact.snapshot.revision : ''} /></FormRow>
      <FormRow label="基准版本"><input name="base_revision" defaultValue={artifact.delivery.freshness === 'fresh' ? artifact.snapshot.base_revision : ''} /></FormRow>
    </div>
    <FormRow label="覆盖范围"><input name="scope" placeholder={kind === 'independent_review' ? '例如 full_diff、module:search' : '例如：期望行为、生产检查范围'} /></FormRow>
    {kind === 'independent_review' && <>
      <FormRow label="来源"><input name="reviewer" /></FormRow>
      <FormRow label="独立性"><select name="independence"><Options values={independenceOptions} /></select></FormRow>
    </>}
    {['deployment', 'production_check'].includes(kind) && <>
      <FormRow label="环境"><input name="environment" defaultValue={artifact.delivery.environment || 'production'} required /></FormRow>
      <FormRow label="关联发布工作 ID（可选）"><input name="source_work" /></FormRow>
    </>}
    <FormRow label="观察时间（可选）"><input name="observed_at" type="datetime-local" /></FormRow>
    <FormRow label="发现（每行一个）"><textarea name="findings" rows={2} /></FormRow>
    <FormRow label="证据链接或引用（每行一个）"><textarea name="evidence" rows={2} required={false} /></FormRow>
  </EditForm>
}

function EvidenceList({ artifact }: { artifact: Artifact }) {
  const [cursor, setCursor] = useState('')
  const path = `/verifications?${new URLSearchParams({ target: artifact.id, ...(cursor ? { cursor } : {}) })}`
  const list = useData<Page<Verification>>(path, signal => api(path, { signal }))
  const records = list.data?.items ?? []
  return <>
    <State loading={list.loading && !list.data} error={list.error} retry={list.reload} empty={list.data && !records.length ? '暂无验证证据' : undefined} />
    {records.length > 0 && <div className="panel">{records.map(item => <EvidenceRow key={item.id} item={item} artifact={artifact} />)}</div>}
    <div className="artifact-pagination row">
      {cursor && <button className="link" onClick={() => setCursor('')}>回到首页</button>}
      {list.data?.next_cursor && <button className="link" onClick={() => setCursor(list.data?.next_cursor || '')}>下一页 <Icon name="chevron" size="sm" /></button>}
    </div>
  </>
}

function verdictLabel(item: Verification) {
  return optionLabel(item.kind === 'deployment' ? deploymentVerdicts : verificationVerdicts, item.verdict)
}

function EvidenceRow({ item, artifact }: { item: Verification; artifact: Artifact }) {
  const { open } = useApp()
  const applicability = observedApplicability(item, artifact)
  const applies = applicabilityLabel(applicability)
  const observation = item.kind === 'production_check'
  const label = observation ? `记录结论：${verdictLabel(item)}` : applies || verdictLabel(item)
  const color = !observation && ['passed', 'confirmed'].includes(item.verdict) && ['current', undefined].includes(applicability) && artifact.delivery.freshness !== 'stale' ? 'green' : 'amber'
  const kind = item.kind === 'deployment' && item.target_refs.length > 1 ? '共享部署记录' : optionLabel(verificationKinds, item.kind)
  return <div className="panel-row">
    <div className="row space"><button className="link small bold" onClick={() => open('verification', item.id)}>{kind} · {item.id}</button>
      <div className="row"><Tag color={color}>{label}</Tag>{observation && applies && <Tag>{applies}</Tag>}</div>
    </div>
    <div className="source-note artifact-evidence-summary">{item.summary}</div>
    <div className="tiny muted">{[item.environment, item.subject.revision && `版本：${item.subject.revision}`, item.subject.scope && `范围：${item.subject.scope}`, formatDate(item.observed_at)].filter(Boolean).join(' · ')}</div>
    {item.kind === 'independent_review' && <div className="tiny muted">{optionLabel(independenceOptions, item.independence)}</div>}
    {item.source_work && <button className="link small" onClick={() => open('work', item.source_work)}>查看关联发布责任 <Icon name="chevron" size="sm" /></button>}
  </div>
}

export function VerificationDetail({ id }: { id: string }) {
  const { open } = useApp()
  const path = verificationPath(id)
  const detail = useData<Verification & { target?: string }>(path, signal => api(path, { signal }))
  const item = detail.data
  const targetID = item?.applicability === 'current' && /^A[_-]/.test(item.target || '') ? item.target : undefined
  const observed = useData<Artifact | undefined>(`verification-artifact:${targetID || ''}`, signal => targetID
    ? api(artifactPath(targetID), { signal }) : Promise.resolve(undefined))
  if (!item) return <State loading={detail.loading} error={detail.error} retry={detail.reload} />
  const uri = externalURL(item.subject.uri)
  const artifact = observed.error ? undefined : observed.data
  const applicability = observedApplicability(item, artifact)
  const applies = applicabilityLabel(applicability)
  const historical = Boolean(applicability && applicability !== 'current')
  const recorded = historical || item.kind === 'production_check'
  const positive = ['passed', 'confirmed'].includes(item.verdict)
  return <>
    <div className="eyebrow">{optionLabel(verificationKinds, item.kind)}</div>
    <h1>{item.summary}</h1>
    <div className="tags"><Tag color={positive && !recorded ? 'green' : ''}>{recorded ? '记录结论：' : ''}{verdictLabel(item)}</Tag>{applies && <Tag color={historical ? 'amber' : ''}>{applies}</Tag>}</div>
    <State error={detail.error} retry={detail.reload} />
    <Facts entries={[
      ['观察时间', formatDate(item.observed_at)],
      ['验证对象', uri ? <a className="link artifact-reference" href={uri} target="_blank" rel="noopener noreferrer">{item.subject.uri} <Icon name="external" size="sm" /></a> : item.subject.uri || '—'],
      ['版本', <span className="mono">{item.subject.revision || '—'}</span>],
      ['基准版本', <span className="mono">{item.subject.base_revision || '—'}</span>],
      ['覆盖范围', item.subject.scope || '—'],
      ['来源与独立性', optionLabel(independenceOptions, item.independence)],
      ...(item.environment ? [['环境', item.environment] as [string, ReactNode]] : []),
      ['关联对象', <div className="labelgroup">{item.target_refs.map(ref => <button className="link" key={ref} onClick={() => open(/^A[_-]/.test(ref) ? 'artifact' : 'work', ref)}>{ref}</button>)}</div>],
      ...(item.source_work ? [['来源工作', <button className="link" onClick={() => open('work', item.source_work)}>{item.source_work}</button>] as [string, ReactNode]] : []),
      ...(item.supersedes ? [['替代记录', <button className="link" onClick={() => open('verification', item.supersedes)}>{item.supersedes}</button>] as [string, ReactNode]] : []),
    ]} />
    {Object.keys(item.reviewer || {}).length > 0 && <Section title="来源记录"><pre className="artifact-json">{JSON.stringify(item.reviewer, null, 2)}</pre></Section>}
    {item.findings.length > 0 && <Section title="发现"><StructuredItems values={item.findings} /></Section>}
    {(item.evidence.length > 0 || item.evidence_refs.length > 0) && <Section title="证据">
      <StructuredItems values={item.evidence} />
      <div className="artifact-evidence-links">{item.evidence_refs.map(ref => {
        const url = externalURL(ref)
        return <Fragment key={ref}>{url ? <a className="link" href={url} target="_blank" rel="noopener noreferrer">{ref} <Icon name="external" size="sm" /></a> : <span>{ref}</span>}</Fragment>
      })}</div>
    </Section>}
    {Object.keys(item.details || {}).length > 0 && <Section title="记录详情"><pre className="artifact-json">{JSON.stringify(item.details, null, 2)}</pre></Section>}
  </>
}

function StructuredItems({ values }: { values: unknown[] }) {
  if (!values.length) return null
  return <ul className="artifact-evidence-links">{values.map((item, i) => <li key={i}>{typeof item === 'string' ? item : <pre className="artifact-json">{JSON.stringify(item, null, 2)}</pre>}</li>)}</ul>
}
