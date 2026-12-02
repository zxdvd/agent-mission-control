import { useState } from 'react'
import type { FormEvent } from 'react'
import { modelEfforts, modelProfileLabels, modelRoleLabels, modelRoles, modelSettingsPath, presetLabel, useModelSettings } from './model-options'
import type { ModelPreset, ModelProfile, ModelSettingsData } from './model-options'
import { textError } from './operations-ui'
import { APIError, Icon, State, useApp, write } from './shared'
import './model-settings.css'

const guidanceExample = '日常改动优先用 ab，遇到数据库迁移请用 cd 做独立评审。\n我有 ab、cd、ef，可以按任务需要选。'
type ModelFields = Omit<ModelSettingsData, 'revision'>
type ModelSection = keyof ModelFields

function ModelSettingsEditor({ current, reload }: { current: ModelSettingsData; reload(): void }) {
  const { refresh, notify } = useApp()
  const [receipt, setReceipt] = useState<ModelSettingsData>()
  const [draft, setDraft] = useState<{ baseline: ModelSettingsData; fields: Partial<ModelFields> }>()
  const [saving, setSaving] = useState<ModelSection>()
  const [error, setError] = useState<{ section: ModelSection; message: string; conflict: boolean }>()
  const saved = receipt && receipt.revision > current.revision ? receipt : current
  const baseline = draft?.baseline ?? saved
  const fields = { ...baseline, ...draft?.fields }
  const guidanceTooLong = [...fields.guidance].length > 4000

  function change<K extends ModelSection>(section: K, value: ModelFields[K]) {
    setDraft(previous => {
      const origin = previous?.baseline ?? saved
      const changes = { ...previous?.fields, [section]: value }
      if (JSON.stringify(origin[section]) === JSON.stringify(value)) delete changes[section]
      return Object.keys(changes).length ? { baseline: origin, fields: changes } : undefined
    })
  }

  async function save(event: FormEvent<HTMLFormElement>, section: ModelSection, label: string) {
    event.preventDefault()
    if (saving || !draft || draft.fields[section] === undefined || (section === 'guidance' && guidanceTooLong)) return
    setSaving(section)
    setError(undefined)
    try {
      const response = await write<ModelSettingsData>('PATCH', modelSettingsPath, { revision: draft.baseline.revision, [section]: draft.fields[section] })
      setReceipt(response)
      setDraft(previous => {
        const changes = { ...previous?.fields }
        delete changes[section]
        return Object.keys(changes).length ? { baseline: response, fields: changes } : undefined
      })
      refresh()
      notify(`已保存${label}`)
    } catch (cause) {
      const conflict = cause instanceof APIError && cause.status === 409
      setError({ section, conflict, message: conflict ? '模型设置已由其他会话修改。读取最新设置后可重新编辑。' : textError(cause) })
    } finally {
      setSaving(undefined)
    }
  }

  function sectionActions(section: ModelSection, label: string) {
    return <>
      {error?.section === section && <State error={error.message} />}
      <div className="row model-settings-actions">
        {error?.section === section && error.conflict && <button className="btn small" type="button" onClick={() => {
          setError(undefined)
          setDraft(undefined)
          reload()
        }}>放弃草稿并重新读取</button>}
        <button className="btn small primary" type="submit" disabled={Boolean(saving) || draft?.fields[section] === undefined || (section === 'guidance' && guidanceTooLong)}>
          {saving === section ? '正在保存…' : `保存${label}`}
        </button>
      </div>
    </>
  }

  function changePreset(index: number, updated: Partial<ModelPreset>) {
    change('presets', fields.presets.map((preset, row) => row === index ? { ...preset, ...updated } : preset))
  }

  return <>
    <form className="panel-row model-settings-section" onSubmit={event => void save(event, 'guidance', '使用偏好')}>
      <label className="model-field"><span>模型使用偏好</span>
        <textarea rows={3} placeholder={guidanceExample} value={fields.guidance} disabled={Boolean(saving)} aria-invalid={guidanceTooLong || undefined}
          onChange={event => change('guidance', event.target.value)} />
      </label>
      <p className="source-note">可单独保存，供 Manager 选择模型时参考。</p>
      {guidanceTooLong && <State error="模型使用偏好最多 4,000 字符。" />}
      {sectionActions('guidance', '使用偏好')}
    </form>
    <details className="panel-row model-settings-section">
      <summary>模型预设</summary>
      <form className="model-settings-form" onSubmit={event => void save(event, 'presets', '模型预设')}>
        {fields.presets.map((preset, index) => <fieldset className="model-preset" key={index} disabled={Boolean(saving)}>
          <legend>预设 {index + 1}</legend>
          <div className="model-settings-fields">
            <label className="model-field"><span>预设 ID</span><input required maxLength={64} value={preset.id}
              onChange={event => changePreset(index, { id: event.target.value })} /></label>
            <label className="model-field"><span>Runtime</span><select aria-label="Runtime" value={preset.profile}
              onChange={event => {
                const profile = event.target.value as ModelProfile
                changePreset(index, { profile, effort: modelEfforts[profile].includes(preset.effort ?? '') ? preset.effort : undefined })
              }}>
              <option value="codex">{modelProfileLabels.codex}</option><option value="dsh">{modelProfileLabels.dsh}</option>
            </select></label>
            <label className="model-field"><span>模型 ID</span><input required maxLength={128} value={preset.model}
              onChange={event => changePreset(index, { model: event.target.value })} /></label>
            <label className="model-field"><span>推理强度</span><select aria-label="推理强度" value={preset.effort ?? ''}
              onChange={event => changePreset(index, { effort: event.target.value || undefined })}>
              <option value="">Runtime 默认</option>
              {modelEfforts[preset.profile].map(effort => <option key={effort} value={effort}>{effort}</option>)}
            </select></label>
          </div>
          <button className="link" type="button" onClick={() => change('presets', fields.presets.filter((_, row) => row !== index))}>移除此预设</button>
        </fieldset>)}
        <button className="btn small" type="button" disabled={Boolean(saving)}
          onClick={() => change('presets', [...fields.presets, { id: '', profile: 'codex', model: '' }])}>添加模型预设</button>
        {sectionActions('presets', '模型预设')}
      </form>
    </details>
    <details className="panel-row model-settings-section">
      <summary>角色默认预设</summary>
      <form className="model-settings-form" onSubmit={event => void save(event, 'defaults', '角色默认预设')}>
        <div className="model-settings-fields">
          {modelRoles.map(role => <label className="model-field" key={role}><span>{modelRoleLabels[role]}默认预设</span>
            <select aria-label={`${modelRoleLabels[role]}默认预设`} value={fields.defaults[role] ?? ''} disabled={Boolean(saving)}
              onChange={event => {
                const value = event.target.value
                const defaults = { ...fields.defaults }
                if (value) defaults[role] = value
                else delete defaults[role]
                change('defaults', defaults)
              }}>
              <option value="">不指定</option>
              {baseline.presets.map(preset => <option key={preset.id} value={preset.id}>{presetLabel(preset)}</option>)}
            </select>
          </label>)}
        </div>
        {sectionActions('defaults', '角色默认预设')}
      </form>
    </details>
  </>
}

export function ModelSettings() {
  const current = useModelSettings()
  return <section className="panel model-settings" id="settings-panel-models">
    <div className="panel-head"><h3>模型设置</h3><Icon name="terminal" /></div>
    <State loading={current.loading && !current.data} error={current.error} retry={current.reload} />
    {current.data && <ModelSettingsEditor current={current.data} reload={current.reload} />}
  </section>
}
