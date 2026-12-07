import { useEffect, useId, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { api, APIError, Icon, State, useApp, useData, write } from './shared'
import type { Row } from './shared'
import { executionMilestones, workDisplayName } from './work-continuation'

const targets: [string, string][] = [
  ['work', '工作事项'], ['artifact', '产物'], ['mission', '目标与项目'], ['plan', '计划'],
  ['attention', '待决定问题'], ['schedule', '定时安排'], ['run', '执行'], ['update', '更新'],
]
const evidenceKinds: Record<string, string> = {
  W: 'work', A: 'artifact', M: 'mission', P: 'plan', AT: 'attention', S: 'schedule', R: 'run', U: 'update', V: 'verification',
}
const updateKinds: [string, string][] = [
  ['progress', '进展'], ['fact', '事实'], ['finding', '发现'], ['evidence', '证据'], ['result', '结果'],
  ['decision', '决定'], ['highlight', '重要成果'],
]
const states: Record<string, [string, string]> = {
  open: ['待决定', 'amber'], resolved: ['决定已记录', 'green'], withdrawn: ['已撤回', ''],
}
type DecisionState = 'resolved' | 'withdrawn'
type Draft = { state: DecisionState; text: string; revision: number }
type Drafts = Record<string, Draft>
type Decision = { attention_id: string; expected_revision: number; state: DecisionState; answer?: string; reason?: string }

const rootActor = 'user'

function outcome(decision: Draft, id: string): Decision {
  const item: Decision = { attention_id: id, expected_revision: decision.revision, state: decision.state }
  if (decision.state === 'resolved') item.answer = decision.text.trim()
  else item.reason = decision.text.trim()
  return item
}

function recordIDs(raw: string) {
  return [...new Set(raw.split(/[\s,，]+/).filter(Boolean))]
}

function useAction() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [conflict, setConflict] = useState(false)
  const inFlight = useRef(false)
  async function perform(task: () => Promise<void>) {
    if (inFlight.current) return
    inFlight.current = true
    setBusy(true)
    setError('')
    setConflict(false)
    try {
      await task()
    } catch (e) {
      setError(e instanceof Error ? e.message : '无法保存，请重试')
      setConflict(e instanceof APIError && e.status === 409)
    } finally {
      inFlight.current = false
      setBusy(false)
    }
  }
  return { busy, error, conflict, perform }
}

function useDecisionReceipt() {
  const receipt = useRef({ fingerprint: '', key: '' })
  function apply(decisions: Decision[]) {
    const fingerprint = JSON.stringify(decisions)
    if (receipt.current.fingerprint !== fingerprint) {
      const key = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('')
      receipt.current = { fingerprint, key }
    }
    return write('POST', '/decisions/batch', { request_id: receipt.current.key, actor: rootActor, decisions })
  }
  return apply
}

function ErrorLine({ message }: { message: string }) {
  return message ? <div className="inline-alert overview-form-error" role="alert"><Icon name="alert" size="sm" />{message}</div> : null
}

function DetailSection({ title, children }: { title: string; children: ReactNode }) {
  return <section className="drawer-section"><h3>{title}</h3>{children}</section>
}

function ObjectLink({ kind, id, label }: { kind?: string; id: string; label?: string }) {
  const { open } = useApp()
  const type = kind || evidenceKinds[id.split('_', 1)[0]]
  if (!type || (!evidenceKinds[id.split('_', 1)[0]] && !targets.some(([key]) => key === type))) {
    return <span className="mono">{id}</span>
  }
  const name = targets.find(([key]) => key === type)?.[1] || '验证记录'
  return <button type="button" className="link" onClick={() => open(type, id)}>{label || workDisplayName(id, '查看' + name)} <Icon name="chevron" size="sm" /></button>
}

function RecordFacts({ row }: { row: Row }) {
  if (!(row.target_id || row.actor || row.created_at || row.run_id || row.evidence_refs?.length)) return null
  const time = row.created_at ? new Date(row.created_at) : undefined
  return <div className="drawer-facts overview-record-facts">
    {row.target_id && <div className="fact-row"><span>关联对象</span><ObjectLink kind={row.target_type} id={row.target_id} label={row.target_type === 'work' ? '查看原工作' : undefined} /></div>}
    {row.actor && <div className="fact-row"><span>记录人</span><span>{row.actor}</span></div>}
    {time && Number.isFinite(time.getTime()) && <div className="fact-row"><span>登记时间</span><time dateTime={row.created_at}>{time.toLocaleString('zh-CN')}</time></div>}
    {row.run_id && <div className="fact-row"><span>关联执行</span><ObjectLink kind="run" id={row.run_id} label="查看执行记录" /></div>}
    {row.evidence_refs?.length > 0 && <div className="fact-row"><span>关联证据</span>
      <div className="overview-ref-links">{row.evidence_refs.map((id: string) => <ObjectLink key={id} id={id} />)}</div>
    </div>}
  </div>
}

function DecisionEditor({ value, onChange }: { value: Draft; onChange(value: Draft): void }) {
  const stateID = useId()
  const textID = useId()
  return <div className="overview-decision-fields">
    <label className="form-row" htmlFor={stateID}>处理方式
      <select id={stateID} value={value.state} onChange={(event) => onChange({ ...value, state: event.target.value as DecisionState })}>
        <option value="resolved">记录回复</option><option value="withdrawn">撤回问题</option>
      </select>
    </label>
    <label className="form-row" htmlFor={textID}>{value.state === 'withdrawn' ? '撤回原因' : '你的回复'}
      <textarea id={textID} value={value.text} rows={3} required
        placeholder={value.state === 'withdrawn' ? '说明问题为何不再需要回答' : '记录决定或下一步'}
        onChange={(event) => onChange({ ...value, text: event.target.value })} />
    </label>
  </div>
}

export function BatchDecisions({ rows, loading, onSaved }: { rows: Row[]; loading?: boolean; onSaved(): void }) {
  const { refresh, notify } = useApp()
  const [drafts, setDrafts] = useState<Drafts>({})
  const action = useAction()
  const apply = useDecisionReceipt()
  const selected = rows.filter((row) => drafts[row.id])
  const missingDrafts = Object.keys(drafts).length - selected.length
  const canSave = !loading && selected.length > 0 && selected.length <= 100 && !missingDrafts && selected.every((row) => drafts[row.id].text.trim())
  function toggle(row: Row, checked: boolean) {
    setDrafts((previous) => {
      if (checked) return { ...previous, [row.id]: { state: 'resolved', text: '', revision: row.revision } }
      const next = { ...previous }
      delete next[row.id]
      return next
    })
  }
  function save(event: FormEvent) {
    event.preventDefault()
    if (!canSave) return
    void action.perform(async () => {
      const decisions = selected.map((row) => outcome(drafts[row.id], row.id))
      await apply(decisions)
      refresh()
      notify('已记录 ' + decisions.length + ' 项决定')
      onSaved()
    })
  }
  return <form className="overview-batch" onSubmit={save} aria-busy={Boolean(loading)}>
    <h3>批量记录决定</h3>
    {loading ? <p className="muted small" role="status">正在读取问题…</p> : rows.length > 0 ? rows.map((row) => <div className="overview-batch-row" key={row.id}>
      <label className="row overview-batch-check">
        <input type="checkbox" className="check" checked={Boolean(drafts[row.id])} disabled={!drafts[row.id] && selected.length >= 100} onChange={(event) => toggle(row, event.target.checked)} />
        <span>{row.question}</span>
      </label>
      {drafts[row.id] && <DecisionEditor value={drafts[row.id]} onChange={(value) => setDrafts((previous) => ({ ...previous, [row.id]: value }))} />}
    </div>) : <p className="muted small">当前没有待回答的问题</p>}
    {!loading && missingDrafts > 0 && <ErrorLine message="已选问题发生变化，请重新读取后核对决定。" />}
    <ErrorLine message={action.error} />
    <div className="overview-form-actions">
      {(action.conflict || (!loading && missingDrafts > 0)) && <button type="button" className="btn" onClick={() => { setDrafts({}); refresh() }}>清除草稿并重新读取</button>}
      <button type="submit" className="btn primary" disabled={action.busy || !canSave}>
        {action.busy ? '正在保存…' : selected.length ? '提交 ' + selected.length + ' 项决定' : '提交决定'}
      </button>
    </div>
  </form>
}

// Mounted inside the decision form keyed by the question ID and revision.
function QuestionAdvice({ row, reload }: { row: Row; reload(): void }) {
  const action = useAction()
  const [reply, setReply] = useState('')
  const pending = useRef<AbortController | null>(null)
  useEffect(() => () => pending.current?.abort(), [])
  function ask() {
    void action.perform(async () => {
      const controller = new AbortController()
      pending.current = controller
      const advice = await api<{ reply: string }>('/manager/chat/attentions/' + encodeURIComponent(row.id) + '/advice', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ expected_revision: row.revision }), signal: controller.signal, timeoutMs: 65_000,
      })
      setReply(advice.reply)
    })
  }
  return <div>
    {reply ? <div className="note overview-long-text" role="status"><strong>Manager 建议</strong><p>{reply}</p></div> :
      <button className="btn small" type="button" disabled={action.busy || action.conflict} onClick={ask}>
        {action.busy ? '正在询问 Manager…' : '就本题询问 Manager'}
      </button>}
    <ErrorLine message={action.error} />
    {action.conflict && <button type="button" className="link" onClick={reload}>重新读取问题</button>}
  </div>
}

function OneDecision({ row, reload }: { row: Row; reload(): void }) {
  const { refresh, notify } = useApp()
  const [draft, setDraft] = useState<Draft>({ state: 'resolved', text: '', revision: row.revision })
  const action = useAction()
  const apply = useDecisionReceipt()
  function submit(event: FormEvent) {
    event.preventDefault()
    if (!draft.text.trim()) return
    void action.perform(async () => {
      await apply([outcome(draft, row.id)])
      refresh()
      notify(draft.state === 'withdrawn' ? '问题已撤回' : '决定已记录')
    })
  }
  return <DetailSection title="记录决定">
    <form className="overview-record-form" onSubmit={submit}>
      {row.target_type === 'work' && <QuestionAdvice row={row} reload={reload} />}
      <DecisionEditor value={draft} onChange={setDraft} />
      <ErrorLine message={action.error} />
      <div className="overview-form-actions">
        {action.conflict && <button type="button" className="btn" onClick={reload}>重新读取问题</button>}
        <button type="submit" className="btn primary" disabled={action.busy || !draft.text.trim()}>
          <Icon name="chat" size="sm" />{action.busy ? '正在保存…' : draft.state === 'withdrawn' ? '确认撤回' : '记录回复'}
        </button>
      </div>
    </form>
  </DetailSection>
}

export function AttentionDetail({ id }: { id: string }) {
  const { refresh, notify } = useApp()
  const source = useData('attention-detail:' + id, (signal) => api('/attentions/' + encodeURIComponent(id), { signal }))
  const action = useAction()
  const row = source.data
  if (!row || source.error) return <State loading={source.loading} error={source.error} retry={source.reload} />
  const [state, color] = states[row.state] ?? [String(row.state), '']
  function reopen() {
    void action.perform(async () => {
      await write('PATCH', '/attentions/' + encodeURIComponent(id), { state: 'open', expected_revision: row?.revision, actor: rootActor })
      refresh()
      notify('问题已重新打开')
    })
  }
  return <>
    <div className="eyebrow">问题与决定</div>
    <h1>{row.question}</h1>
    <div className="tags"><span className={'tag ' + color}>{state}</span></div>
    {row.context && <p className="desc overview-long-text">{row.context}</p>}
    {row.recommendation && <DetailSection title="建议"><div className="note overview-long-text">{row.recommendation}</div></DetailSection>}
    {row.impact && <DetailSection title="影响与取舍"><div className="note overview-long-text">{row.impact}</div></DetailSection>}
    <RecordFacts row={row} />
    {row.answer && <DetailSection title="已记录的回复"><div className="note overview-long-text">{row.answer}</div></DetailSection>}
    {row.reason && <DetailSection title="撤回原因"><div className="note overview-long-text">{row.reason}</div></DetailSection>}
    {row.state === 'open'
      ? <OneDecision key={row.id + ':' + row.revision} row={row} reload={source.reload} />
      : <DetailSection title="后续">
        <ErrorLine message={action.error} />
        <div className="overview-form-actions">
          {action.conflict && <button type="button" className="btn" onClick={source.reload}>重新读取问题</button>}
          <button type="button" className="btn" onClick={reopen} disabled={action.busy}><Icon name="refresh" size="sm" />重新打开问题</button>
        </div>
      </DetailSection>}
  </>
}

export function UpdateDetail({ id }: { id: string }) {
  const source = useData('update-detail:' + id, (signal) => api('/updates/' + encodeURIComponent(id), { signal }))
  const row = source.data
  if (!row || source.error) return <State loading={source.loading} error={source.error} retry={source.reload} />
  const caption = executionMilestones[row.kind] ?? updateKinds.find(([key]) => key === row.kind)?.[1] ?? '更新'
  return <>
    <div className="eyebrow">{caption}</div>
    <h1 className="overview-long-text">{row.summary}</h1>
    <RecordFacts row={row} />
  </>
}

type TargetValue = { type: string; id: string }
function TargetFields({ value, change }: { value: TargetValue; change(value: TargetValue): void }) {
  const typeID = useId()
  const targetID = useId()
  return <div className="overview-target-fields">
    <label className="form-row" htmlFor={typeID}>关联对象
      <select id={typeID} value={value.type} onChange={(event) => change({ type: event.target.value, id: value.id })}>
        <option value="">无关联</option>{targets.map(([type, label]) => <option key={type} value={type}>{label}</option>)}
      </select>
    </label>
    {value.type && <label className="form-row" htmlFor={targetID}>对象 ID
      <input type="text" id={targetID} value={value.id} required onChange={(event) => change({ ...value, id: event.target.value })} />
    </label>}
  </div>
}

function CreateFooter({ busy, disabled, label }: { busy: boolean; disabled: boolean; label: string }) {
  const { close } = useApp()
  return <div className="modal-actions">
    <button type="button" className="btn" onClick={close}>取消</button>
    <button type="submit" className="btn primary" disabled={busy || disabled}>{busy ? '正在保存…' : label}</button>
  </div>
}

export function AttentionCreate() {
  const { open, refresh, notify } = useApp()
  const [target, setTarget] = useState<TargetValue>({ type: '', id: '' })
  const action = useAction()
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const question = String(form.get('question') ?? '').trim()
    if (!question) return
    void action.perform(async () => {
      const row = await write('POST', '/attentions', {
        question, target_type: target.type, target_id: target.type ? target.id.trim() : '',
        context: String(form.get('context') ?? ''), recommendation: String(form.get('recommendation') ?? ''),
        impact: String(form.get('impact') ?? ''), evidence_refs: recordIDs(String(form.get('evidence') ?? '')), actor: rootActor,
      })
      refresh()
      open('attention', row.id)
      notify('待决定问题已登记')
    })
  }
  return <form className="overview-record-form" onSubmit={submit}>
    <label className="form-row">问题<input name="question" type="text" autoFocus required /></label>
    <label className="form-row">背景<textarea name="context" rows={3} /></label>
    <label className="form-row">建议<textarea name="recommendation" rows={2} /></label>
    <label className="form-row">影响与取舍<textarea name="impact" rows={2} /></label>
    <TargetFields value={target} change={setTarget} />
    <label className="form-row">证据 ID<input type="text" name="evidence" placeholder="用空格或逗号分隔" /></label>
    <ErrorLine message={action.error} />
    <CreateFooter busy={action.busy} disabled={Boolean(target.type && !target.id.trim())} label="登记问题" />
  </form>
}

export function UpdateCreate() {
  const { open, refresh, notify } = useApp()
  const [target, setTarget] = useState<TargetValue>({ type: '', id: '' })
  const action = useAction()
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const summary = String(form.get('summary') ?? '').trim()
    if (!summary) return
    void action.perform(async () => {
      const row = await write('POST', '/updates', {
        kind: String(form.get('kind')), summary, target_type: target.type, target_id: target.type ? target.id.trim() : '',
        evidence_refs: recordIDs(String(form.get('evidence') ?? '')), actor: rootActor,
      })
      refresh()
      open('update', row.id)
      notify('更新已记录')
    })
  }
  return <form className="overview-record-form" onSubmit={submit}>
    <label className="form-row">更新类型
      <select name="kind" defaultValue="progress">{updateKinds.map(([key, label]) => <option key={key} value={key}>{label}</option>)}</select>
    </label>
    <label className="form-row">摘要<textarea name="summary" rows={4} autoFocus required /></label>
    <TargetFields value={target} change={setTarget} />
    <label className="form-row">证据 ID<input type="text" name="evidence" placeholder="用空格或逗号分隔" /></label>
    <ErrorLine message={action.error} />
    <CreateFooter busy={action.busy} disabled={Boolean(target.type && !target.id.trim())} label="记录更新" />
  </form>
}
