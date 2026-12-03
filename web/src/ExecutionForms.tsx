import { useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { Icon, State, useApp, write } from './shared'
import type { Row } from './shared'
import { ErrorNote, ProjectSelect, requestID, textError, useExecutionProjects } from './operations-ui'
import { ModelOptions, modelDispatchFields, modelDraftFrom, useModelSettings } from './model-options'
import type { ModelProfile } from './model-options'

const timingOptions = [
  ['after', '相对延时'],
  ['at', '一次性时间'],
  ['every', '固定间隔'],
  ['cron', 'Cron / 日历'],
]

const timingPlaceholders: Record<string, string> = {
  at: '2026-12-01T21:00',
  after: '例如 10m',
  every: '例如 30m',
  cron: '例如 0 9 * * 1',
}

function Field({ title, children }: { title: string; children: ReactNode }) {
  return <label className="form-row"><span>{title}</span>{children}</label>
}

export function ExecutionForm({ mode, record, onSaved, onCancel }: {
  mode: 'schedule' | 'run'; record?: Row; onSaved: (saved: Row) => void; onCancel: () => void
}) {
  const { query } = useApp()
  const preset = ['work', 'artifact', 'mission'].find(kind => query.has(`${kind}_id`)) || ''
  const [kind, setKind] = useState(record?.target_kind ?? query.get('target_kind') ?? preset)
  const [target, setTarget] = useState(record?.target ?? query.get('target') ?? query.get(`${preset}_id`) ?? '')
  const managerTarget = kind === 'manager'
  const [projectID, setProjectID] = useState(record?.project_id ?? '')
  const projects = useExecutionProjects(managerTarget)
  const [role, setRole] = useState(record?.role || query.get('role') || 'worker')
  const managerRun = managerTarget || role === 'manager'
  const [profile, setProfile] = useState<ModelProfile | ''>(record?.profile || '')
  const [initialModel] = useState(() => modelDraftFrom(record?.model_request ?? record))
  const [model, setModel] = useState(initialModel)
  const modelSettings = useModelSettings()
  const [timingKind, setTimingKind] = useState(record?.timing_kind || 'after')
  const [initialTimingKind] = useState(timingKind)
  const [error, setError] = useState('')
  const [saving, setSaving] = useState(false)
  const key = useRef({ body: '', id: '' })

  const schedule = mode === 'schedule'
  const editing = Boolean(record)
  const requiredTarget = Boolean(kind) && kind !== 'manager'
  const defaultTiming = record?.timing_spec || '10m'

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (saving) return
    const form = new FormData(event.currentTarget)
    const get = (field: string) => String(form.get(field) ?? '').trim()
    const prompt = get('prompt')
    const skill = get('skill')
    if (!prompt && (!schedule || !skill)) {
      setError(schedule ? '请填写指令或 Skill。' : '请填写执行指令。')
      return
    }
    const body: Row = {
      target_kind: kind, target: kind ? target.trim() : '',
      role: managerTarget ? 'manager' : role,
      profile: get('profile'), session_id: get('session_id'), cwd: get('cwd'), prompt,
      ...modelDispatchFields(model, initialModel),
    }
    if (projectID || record?.project_id) body.project_id = managerTarget ? projectID : ''
    if (schedule) {
      const zone = get('timezone')
      const value = get('timing')
      body.timezone = zone || 'UTC'
      body.skill = skill
      if (!editing || record?.timing_kind !== timingKind || record?.timing_spec !== value) body[timingKind] = value
    } else {
      body.urgent = body.role === 'worker' && form.has('urgent')
    }
    if (editing) body.revision = record?.revision
    else {
      const payload = JSON.stringify(body)
      if (key.current.body !== payload) key.current = { body: payload, id: requestID() }
      body.request_id = key.current.id
    }
    setSaving(true)
    setError('')
    try {
      const path = schedule ? '/schedules' : '/runs'
      const saved = await write<Row>(editing ? 'PATCH' : 'POST', record ? `${path}/${encodeURIComponent(record.id)}` : path, body)
      onSaved(saved)
    } catch (cause) {
      setError(textError(cause))
    } finally {
      setSaving(false)
    }
  }

  return <form className={editing ? 'operations-edit' : ''} onSubmit={submit}>
    <Field title={schedule ? '执行指令' : '指令'}>
      <textarea name="prompt" aria-label={schedule ? '执行指令' : '指令'} placeholder={schedule ? '例如 检查发布后的错误率与关键日志' : '描述要推进的实际工作'} defaultValue={record?.prompt || ''} required={!schedule} />
    </Field>
    {schedule && <Field title="Skill"><input name="skill" aria-label="Skill" placeholder="可选，例如 manager-check" defaultValue={record?.skill || ''} /></Field>}
    <div className="operations-fields">
      <Field title="关联责任">
        <select aria-label="关联责任" value={kind} onChange={event => {
          const nextKind = event.target.value
          setKind(nextKind)
          setTarget('')
          if (nextKind !== 'manager') setProjectID('')
        }}>
          <option value="">独立执行</option><option value="work">工作事项</option><option value="artifact">产物</option>
          <option value="mission">目标 / 项目</option><option value="manager">Manager</option>
        </select>
      </Field>
      {kind && <Field title={kind === 'manager' ? 'Manager 标识' : '关联对象 ID'}>
        <input aria-label={kind === 'manager' ? 'Manager 标识' : '关联对象 ID'} autoComplete="off" value={target} onChange={event => setTarget(event.target.value)}
          placeholder={kind === 'manager' ? '留空使用默认 Manager' : '从对象详情复制 ID'} required={requiredTarget} />
      </Field>}
      {managerTarget && <div className="operations-field-wide">
        <Field title="关联项目"><ProjectSelect value={projectID} onChange={setProjectID} projects={projects.data} disabled={saving} /></Field>
        <State error={projects.error} retry={projects.reload} />
      </div>}
    </div>
    {schedule && <div className="operations-fields">
      <Field title="定时方式"><select aria-label="定时方式" value={timingKind} onChange={event => setTimingKind(event.target.value)}>
        {timingOptions.map(([value, label]) => <option value={value} key={value}>{label}</option>)}
      </select></Field>
      <Field title="时间表达式"><input key={timingKind} aria-label="时间表达式" name="timing" defaultValue={timingKind === initialTimingKind ? defaultTiming : ''} placeholder={timingPlaceholders[timingKind]} required /></Field>
      <Field title="时区"><input name="timezone" aria-label="时区" defaultValue={record?.timezone || Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'} placeholder="Asia/Shanghai" /></Field>
    </div>}
    <details className="operations-options" open={record?.profile || record?.session_id || record?.cwd ||
      Object.values(initialModel).some(Boolean) ? true : undefined}>
      <summary>运行选项</summary>
      <div className="operations-fields">
        <Field title="执行角色"><select aria-label="执行角色" value={kind === 'manager' ? 'manager' : role} disabled={kind === 'manager'} onChange={event => setRole(event.target.value)}>
          <option value="worker">Work Agent</option><option value="manager">自动 Manager</option>
        </select></Field>
        <Field title="执行 Runtime"><select name="profile" aria-label="执行 Runtime" value={profile}
          onChange={event => setProfile(event.target.value as ModelProfile | '')}>
          <option value="">沿用责任或服务器默认配置</option><option value="codex">Codex · Herdr Core</option><option value="dsh">DSH Headless · Herdr Core</option>
        </select></Field>
        <Field title="Session ID"><input name="session_id" aria-label="Session ID" placeholder="可选，使用 PMC Session ID" defaultValue={record?.session_id || ''} /></Field>
        <Field title="运行主机目录"><input name="cwd" aria-label="运行主机目录" placeholder="可留空，使用默认目录" defaultValue={record?.cwd || ''} /></Field>
      </div>
      <ModelOptions draft={model} change={setModel} settings={modelSettings} disabled={saving} managerRun={managerRun}
        profile={profile || (managerRun ? 'dsh' : 'codex')} />
      {!schedule && !managerRun && <label className="operations-check"><input className="check" name="urgent" type="checkbox" /> 加急执行</label>}
    </details>
    {error && <ErrorNote>{error}</ErrorNote>}
    <div className="modal-actions">
      <button className="btn" type="button" onClick={onCancel} disabled={saving}>取消</button>
      <button className="btn primary" type="submit" disabled={saving}>
        <Icon name={schedule ? 'clock' : 'play'} size={14} /> {saving ? '正在提交…' : editing ? '保存安排' : schedule ? '创建安排' : '提交执行'}
      </button>
    </div>
  </form>
}

export function ScheduleCreate() {
  const { close, notify, refresh, open } = useApp()
  return <ExecutionForm mode="schedule" onCancel={close} onSaved={record => {
    notify('定时安排已保存')
    refresh()
    open('schedule', record.id)
  }} />
}

export function RunCreate() {
  const { close, notify, refresh, open } = useApp()
  return <ExecutionForm mode="run" onCancel={close} onSaved={record => {
    notify('执行请求已登记')
    refresh()
    open('run', record.id)
  }} />
}
