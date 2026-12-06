import { useState } from 'react'
import { api, State, useData } from './shared'

export const modelSelectionSources: Record<string, string> = {
  explicit: '本次指定', explicit_model: '本次指定', role_default: '角色默认预设',
  inherited_lock: '继承委托的模型锁定', pinned_session: '沿用固定会话', work_continuation: '沿用原工作选择',
}

export const modelSettingsPath = '/settings/models'
export const modelRoles = ['manager', 'worker', 'reviewer'] as const
export type ModelRole = typeof modelRoles[number]
export type ModelProfile = 'codex' | 'dsh'
export type ModelPreset = { id: string; profile: ModelProfile; model: string; effort?: string; launcher?: string }
export type CustomModelRole = { id: string; preset_id: string; description?: string }
export type ModelSettingsData = {
  revision: number
  guidance: string
  presets: ModelPreset[]
  roles: CustomModelRole[]
  defaults: Partial<Record<ModelRole, string>>
}

export const modelRoleLabels: Record<ModelRole, string> = { manager: 'Manager', worker: 'Work Agent', reviewer: '独立评审' }
export const modelProfileLabels: Record<ModelProfile, string> = { codex: 'Codex', dsh: 'DSH Headless' }
export const modelEfforts: Record<ModelProfile, string[]> = {
  codex: ['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra', 'persistent'],
  dsh: ['off', 'low', 'high', 'max'],
}

export function presetLabel(preset: ModelPreset) {
  return [preset.id, modelProfileLabels[preset.profile], preset.model, preset.effort, preset.launcher && `Worker 入口 ${preset.launcher}`].filter(Boolean).join(' · ')
}

export function useModelSettings(enabled = true) {
  return useData<ModelSettingsData>(modelSettingsPath, signal => api(modelSettingsPath, { signal }), enabled)
}

export type ModelDraft = {
  model_preset: string
  model: string
  model_effort: string
  model_reason: string
  model_locked: boolean
  model_role: string
}

export function modelDraftFrom(record?: Partial<ModelDraft>): ModelDraft {
  return {
    model_preset: record?.model_preset ?? '', model: record?.model ?? '', model_effort: record?.model_effort ?? '',
    model_reason: record?.model_reason ?? '', model_locked: record?.model_locked ?? false,
    model_role: record?.model_role ?? '',
  }
}

export function modelDispatchFields(draft: ModelDraft, previous?: ModelDraft) {
  const normalized = { ...draft, model: draft.model.trim(), model_reason: draft.model_reason.trim() }
  const keys = Object.keys(normalized) as (keyof ModelDraft)[]
  return Object.fromEntries(keys.filter(key => previous ? normalized[key] !== previous[key] : normalized[key]).map(key => [key, normalized[key]]))
}

export function ModelOptions({ draft, change, settings, profile, disabled, managerRun, presetRole }: {
  draft: ModelDraft; change(value: ModelDraft): void; settings: ReturnType<typeof useModelSettings>
  profile: ModelProfile; disabled: boolean; managerRun?: boolean; presetRole?: ModelRole
}) {
  const presets = settings.data?.presets ?? []
  const purposes = [
    ...modelRoles.map(id => ({ id, label: modelRoleLabels[id] })),
    ...(settings.data?.roles ?? []).map(role => ({ id: role.id, label: role.description ? `${role.id} · ${role.description}` : role.id })),
  ]
  const showPreset = presets.length > 0 || Boolean(draft.model_preset)
  const showNative = Boolean(draft.model || (settings.data && presets.length === 0))
  const efforts = modelEfforts[profile]
  const [open, setOpen] = useState(Boolean(draft.model_preset || draft.model || draft.model_reason || draft.model_locked || draft.model_role))
  return <details className="model-execution-options" open={open} onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>模型选项</summary>
    <State loading={settings.loading && !settings.data} error={settings.error} retry={settings.reload} />
    <div className="model-settings-fields">
      <label className="model-field"><span>模型用途</span>
        <select aria-label="模型用途" value={draft.model_role} disabled={disabled}
          onChange={event => change({ ...draft, model_role: event.target.value })}>
          <option value="">{presetRole ? `${modelRoleLabels[presetRole]}（随预设）` : '沿用执行角色'}</option>
          {draft.model_role && !purposes.some(role => role.id === draft.model_role) && <option value={draft.model_role}>{draft.model_role}（用途不可用）</option>}
          {purposes.map(role => <option key={role.id} value={role.id}>{role.label}</option>)}
        </select>
      </label>
      {showPreset && <label className="model-field"><span>模型预设</span>
        <select aria-label="模型预设" value={draft.model_preset} disabled={disabled}
          onChange={event => change({ ...draft, model_preset: event.target.value, model: '', model_effort: '' })}>
          <option value="">使用角色默认或 Runtime 配置</option>
          {draft.model_preset && !presets.some(preset => preset.id === draft.model_preset) && <option value={draft.model_preset}>{draft.model_preset}（预设不可用）</option>}
          {presets.map(preset => <option key={preset.id} value={preset.id} disabled={managerRun && Boolean(preset.launcher)}>{presetLabel(preset)}</option>)}
        </select>
      </label>}
      {showNative && <>
        <label className="model-field"><span>模型 ID</span>
          <input value={draft.model} disabled={disabled} autoComplete="off" maxLength={128} placeholder="可选，填写 Runtime 的实际模型 ID"
            onChange={event => change({ ...draft, model: event.target.value, model_preset: '', model_effort: event.target.value.trim() ? draft.model_effort : '' })} />
        </label>
        <label className="model-field"><span>推理强度</span>
          <select aria-label="推理强度" value={draft.model_effort} disabled={disabled || !draft.model.trim()}
            onChange={event => change({ ...draft, model_effort: event.target.value })}>
            <option value="">Runtime 默认</option>
            {draft.model_effort && !efforts.includes(draft.model_effort) && <option value={draft.model_effort}>{draft.model_effort}（当前 Runtime 不支持）</option>}
            {efforts.map(effort => <option key={effort} value={effort}>{effort}</option>)}
          </select>
        </label>
      </>}
      <label className="model-field model-wide"><span>模型选择理由</span>
        <input value={draft.model_reason} disabled={disabled} onChange={event => change({ ...draft, model_reason: event.target.value })} />
      </label>
    </div>
    <label className="operations-check"><input className="check" type="checkbox" checked={draft.model_locked} disabled={disabled}
      onChange={event => change({ ...draft, model_locked: event.target.checked })} /> 锁定模型</label>
    <p className="source-note">锁定后，本次执行发起的委托须使用同一模型和 Runtime。</p>
  </details>
}
