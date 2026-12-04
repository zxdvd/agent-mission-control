import { useEffect, useId, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { api, APIError, Icon, State, useApp, useData, write } from './shared'
import { Tag, stamp, textError } from './operations-ui'
import { FeishuStatusTag, useFeishuStatus } from './Feishu'
import './integration-settings.css'

function useSettingsPanel(name: string, openEditor?: () => void) {
  const { query } = useApp()
  const panel = useRef<HTMLElement>(null)
  const opened = useRef(false)
  const selected = query.get('panel') === name
  const requestedEdit = selected && query.get('edit') === '1'
  useEffect(() => {
    if (selected) panel.current?.scrollIntoView({ block: 'start' })
  }, [selected])
  useEffect(() => {
    if (!requestedEdit) opened.current = false
    else if (openEditor && !opened.current) {
      opened.current = true
      openEditor()
    }
  }, [openEditor, requestedEdit])
  return panel
}

function useIntegrationConfig<Config, Draft, Test>(path: string, label: string, errorText = textError) {
  const { notify, refresh } = useApp()
  const current = useData<Config>(path, signal => api(path, { signal }))
  const [receipt, setReceipt] = useState<{ previous: Config; response: Config }>()
  const [draft, setDraft] = useState<Draft>()
  const [tested, setTested] = useState<Test>()
  const [busy, setBusy] = useState<'test' | 'save' | 'reset'>()
  const [error, setError] = useState('')
  const [confirm, setConfirm] = useState(false)
  const inFlightTest = useRef<AbortController | null>(null)
  const editButton = useRef<HTMLButtonElement>(null)
  const config = receipt && receipt.previous === current.data ? receipt.response : current.data

  useEffect(() => () => inFlightTest.current?.abort(), [])

  function invalidate() {
    inFlightTest.current?.abort()
    inFlightTest.current = null
    setBusy(previous => previous === 'test' ? undefined : previous)
    setTested(undefined)
    setError('')
  }

  function edit(next: Draft | undefined) {
    invalidate()
    setConfirm(false)
    setDraft(next)
    if (next === undefined) window.requestAnimationFrame(() => editButton.current?.focus())
  }

  async function test(body: unknown) {
    if (busy) return
    const controller = new AbortController()
    inFlightTest.current = controller
    setTested(undefined)
    setError('')
    setBusy('test')
    try {
      const result = await api<Test>(path + '/test', {
        method: 'POST', signal: controller.signal, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
      })
      if (!controller.signal.aborted) setTested(result)
    } catch (cause) {
      if (!controller.signal.aborted) setError(errorText(cause))
    } finally {
      if (inFlightTest.current === controller) {
        inFlightTest.current = null
        setBusy(undefined)
      }
    }
  }

  async function commit(method: 'PUT' | 'DELETE', body?: unknown) {
    if (busy || !current.data) return
    setBusy(method === 'PUT' ? 'save' : 'reset')
    setError('')
    setTested(undefined)
    try {
      const response = await write<Config>(method, path, body)
      setReceipt({ previous: current.data, response })
      edit(undefined)
      refresh()
      notify(method === 'PUT' ? `已保存${label}配置` : `已恢复${label}环境变量设置`)
    } catch (cause) {
      setError(errorText(cause))
    } finally {
      setBusy(undefined)
    }
  }

  return { current, config, draft, editButton, edit, invalidate, tested, busy, error, showError: setError, test, commit, confirm, setConfirm }
}

function ConfigSummary({ active, saved, restart }: { active: ReactNode; saved?: ReactNode; restart: boolean }) {
  return <div className="integration-summary" aria-live="polite">
    <div className="integration-summary-row"><b>当前生效</b><div>{active}</div></div>
    {restart && <div className="integration-summary-row"><Tag tone="amber">待重启生效</Tag><div>
      {saved}<span className="block muted">重启 PMC Server 后应用；当前进程仍使用上方配置。</span>
    </div></div>}
  </div>
}

function ConfigField({ name, children }: { name: string; children: ReactNode }) {
  return <label className="form-row integration-field"><span>{name}</span>{children}</label>
}

function ConfigActions({ label, testLabel, busy, onTest, onCancel }: {
  label: string; testLabel: string; busy?: string; onTest(): void; onCancel(): void;
}) {
  return <div className="row integration-actions">
    <button type="button" className="btn" disabled={Boolean(busy)} onClick={onTest}>{testLabel}</button>
    <button type="button" className="btn" disabled={busy === 'save'} onClick={onCancel}>取消{label}编辑</button>
    <button type="submit" className="btn primary" disabled={Boolean(busy)}>保存{label}配置</button>
    {busy === 'test' && <span className="small muted" role="status">正在测试…</span>}
    {busy === 'save' && <span className="small muted" role="status">正在保存…</span>}
  </div>
}

function ResetAction({ label, confirm, busy, details, setConfirm, reset }: {
  label: string; confirm: boolean; busy?: string; details: string; setConfirm(value: boolean): void; reset(): void;
}) {
  if (!confirm) return <button type="button" className="btn" onClick={() => setConfirm(true)}>恢复{label}环境变量</button>
  return <div className="row integration-actions" role="group" aria-label={`恢复${label}环境变量确认`}>
    <p className="source-note">{details}</p>
    <button type="button" className="btn" disabled={Boolean(busy)} onClick={() => setConfirm(false)}>取消恢复</button>
    <button type="button" className="btn primary" disabled={Boolean(busy)} onClick={reset}>确认恢复{label}环境变量</button>
  </div>
}

type SCMSource = { enabled: boolean; url: string; user: string; projects: string; ssh_alias?: string }
type SCMConfig = {
  gitlab: SCMSource; gerrit: SCMSource;
  discovery_interval: string; watch_interval: string; terminal_interval: string;
  activity_window?: string;
}
type SCMDraft = SCMConfig & { windowDays: string }
type SCMSettingsResponse = {
  active: SCMConfig; saved: SCMConfig | null; active_mode: 'environment' | 'saved'; saved_mode: 'environment' | 'saved'; restart_required: boolean;
  sources?: { provider: string; configured: boolean; transport?: string }[];
  environment_activity_window?: string;
}
type SCMTest = { sources: { provider: 'gitlab' | 'gerrit'; transport: string; status: 'ok' | 'error' | 'disabled'; instance?: string; message?: string; account_mismatch?: boolean }[] }

const scmNames = { gitlab: 'GitLab', gerrit: 'Gerrit' }
const scmIntervals = [
  ['discovery_interval', '发现间隔', '15m'], ['watch_interval', '观察间隔', '5m'], ['terminal_interval', '终态观察间隔', '1h'],
] as const
const daySeconds = 86_400
const secondsPerUnit: Record<string, number> = { ns: 1e-9, us: 1e-6, 'µs': 1e-6, 'μs': 1e-6, ms: 0.001, s: 1, m: 60, h: 3600 }
const durationDays = new Intl.NumberFormat('en-US', { useGrouping: false, maximumFractionDigits: 20 })

function activityWindowDays(duration?: string) {
  let seconds = 0
  for (const [, number, unit] of (duration ?? '').matchAll(/(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/g)) {
    seconds += Number(number) * secondsPerUnit[unit]
  }
  return seconds ? durationDays.format(Number((seconds / daySeconds).toPrecision(12))) : ''
}

function durationFromDays(days: string) {
  const value = days.trim()
  if (value.length > 64 || !/^(?:\d+(?:\.\d*)?|\.\d+)$/.test(value)) return ''
  const [whole, fraction = ''] = value.split('.')
  const nanosecondsPerDay = BigInt(daySeconds) * 1_000_000_000n
  const nanoseconds = BigInt(whole || '0') * nanosecondsPerDay + BigInt(fraction || '0') * nanosecondsPerDay / 10n ** BigInt(fraction.length)
  if (nanoseconds === 0n || nanoseconds > 9_223_372_036_854_775_807n) return ''
  const nanosecondsPerHour = nanosecondsPerDay / 24n
  if (nanoseconds % nanosecondsPerHour === 0n) return `${nanoseconds / nanosecondsPerHour}h`
  return `${nanoseconds}ns`
}

function scmSummary(config: SCMConfig | null, inheritedDays: string, sources?: SCMSettingsResponse['sources']) {
  const window = <li>外部活动范围 {activityWindowDays(config?.activity_window) || inheritedDays} 天</li>
  if (!config) return <ul className="integration-facts">{window}</ul>
  const transportNames: Record<string, string> = { glab: 'glab', ssh: 'SSH', http: 'HTTP' }
  return <ul className="integration-facts">
    {(['gitlab', 'gerrit'] as const).map(provider => {
      const source = config[provider]
      const active = sources?.find(item => item.provider === provider && item.configured)
      const transport = sources ? active?.transport : provider === 'gitlab' ? 'glab' : 'ssh'
      return <li key={provider}><b>{scmNames[provider]}</b> {source.enabled
        ? [source.url || '已启用', transport && transportNames[transport], source.user && `账号 ${source.user}`, source.ssh_alias && `别名 ${source.ssh_alias}`, source.projects && `项目 ${source.projects}`].filter(Boolean).join(' · ')
        : '停用'}</li>
    })}
    <li>{scmIntervals.map(([key, label]) => `${label} ${config[key] || '沿用服务器设置'}`).join(' · ')}</li>
    {window}
  </ul>
}

function scmDraft(config: SCMConfig, savedWindow?: string): SCMDraft {
  const source = (value: SCMSource): SCMSource => ({ enabled: value.enabled, url: value.url ?? '', user: value.user ?? '', projects: value.projects ?? '' })
  return {
    gitlab: source(config.gitlab), gerrit: { ...source(config.gerrit), ssh_alias: config.gerrit.ssh_alias ?? '' },
    discovery_interval: config.discovery_interval ?? '', watch_interval: config.watch_interval ?? '', terminal_interval: config.terminal_interval ?? '',
    activity_window: savedWindow,
    windowDays: activityWindowDays(savedWindow),
  }
}

function scmPayload(draft: SCMDraft, allowInvalidWindow = false): SCMConfig | undefined {
  const { windowDays, activity_window, ...config } = draft
  const activityWindow = activity_window || durationFromDays(windowDays)
  if (!activityWindow && windowDays.trim() && !allowInvalidWindow) return undefined
  return activityWindow ? { ...config, activity_window: activityWindow } : config
}

export function SCMSettings() {
  const heading = useId()
  const editor = useIntegrationConfig<SCMSettingsResponse, SCMDraft, SCMTest>('/settings/scm', ' SCM ')
  const { config, draft, busy } = editor
  const openEditor = config ? () => {
    if (!draft && !busy) editor.edit(scmDraft(config.saved ?? config.active, config.saved?.activity_window))
  } : undefined
  const panel = useSettingsPanel('scm', openEditor)
  const inheritedDays = activityWindowDays(config?.environment_activity_window) || '60'
  const windowField = useRef<HTMLInputElement>(null)
  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!draft) return
    const payload = scmPayload(draft)
    if (!payload) {
      editor.showError('请输入大于 0 的天数，或留空沿用服务器设置。')
      windowField.current?.focus()
      return
    }
    void editor.commit('PUT', payload)
  }
  return <section className="panel integration-settings" aria-labelledby={heading} ref={panel}>
    <div className="panel-head"><h3 id={heading}>SCM 配置</h3><Icon name="git" /></div>
    <div className="panel-row integration-body">
      <State loading={editor.current.loading && !config} error={editor.current.error} retry={editor.current.reload} />
      {config && <ConfigSummary active={<>{config.active_mode === 'saved' ? '网页配置' : '服务器环境变量'}{scmSummary(config.active, inheritedDays, config.sources ?? [])}</>}
        saved={<>{config.saved_mode === 'saved' ? '网页配置' : '服务器环境变量'}{scmSummary(config.saved, inheritedDays)}</>}
        restart={config.restart_required} />}
      {config && !draft && <div className="row integration-actions">
        <button type="button" className="btn" ref={editor.editButton} disabled={Boolean(busy)}
          onClick={openEditor}>编辑 SCM 配置</button>
        {config.saved_mode === 'saved' && <ResetAction label=" SCM " confirm={editor.confirm} busy={busy} setConfirm={editor.setConfirm}
          details="移除网页保存的 SCM 配置，重启后按服务器环境变量设置。" reset={() => void editor.commit('DELETE')} />}
      </div>}
      {draft && <form onSubmit={submit}>
        <p className="source-note">GitLab 使用服务器本机的 glab 登录。Gerrit 使用服务器本机的 SSH 别名和认证。项目留空表示不限项目。</p>
        <div className="integration-providers">
          {(['gitlab', 'gerrit'] as const).map(provider => {
            const name = scmNames[provider]
            const source = draft[provider]
            const change = (patch: Partial<SCMSource>) => editor.edit({ ...draft, [provider]: { ...source, ...patch } })
            return <fieldset key={provider} className="integration-fields" disabled={busy === 'save'}>
              <legend>{name} · {provider === 'gitlab' ? 'glab' : 'SSH'}</legend>
              <label className="row"><input autoFocus={provider === 'gitlab'} type="checkbox" className="check" checked={source.enabled} onChange={event => change({ enabled: event.target.checked })} />启用 {name}</label>
              <ConfigField name={`${name} URL`}><input type="url" placeholder="https://" required={source.enabled} value={source.url} onChange={event => change({ url: event.target.value })} /></ConfigField>
              <ConfigField name={`${name} 账号`}><input required={source.enabled} value={source.user} onChange={event => change({ user: event.target.value })} /></ConfigField>
              {provider === 'gerrit' && <ConfigField name="Gerrit SSH 别名"><input required={source.enabled} value={source.ssh_alias ?? ''} onChange={event => change({ ssh_alias: event.target.value })} /></ConfigField>}
              <ConfigField name={`${name} 项目`}><input placeholder="group/repo, group/other" value={source.projects} onChange={event => change({ projects: event.target.value })} /></ConfigField>
            </fieldset>
          })}
        </div>
        <fieldset className="integration-fields integration-intervals" disabled={busy === 'save'}>
          <legend>后台观察范围与间隔</legend>
          <ConfigField name="外部活动范围（天）"><input ref={windowField} inputMode="decimal" value={draft.windowDays} placeholder={inheritedDays}
            onChange={event => editor.edit({ ...draft, windowDays: event.target.value, activity_window: undefined })} /></ConfigField>
          {scmIntervals.map(([key, label, placeholder]) => <ConfigField name={label} key={key}>
            <input value={draft[key]} placeholder={placeholder} onChange={event => editor.edit({ ...draft, [key]: event.target.value })} />
          </ConfigField>)}
          <p className="source-note">活动范围按来源记录的最后活动时间计算，可输入小数天。间隔可填写 30s、5m 或 1h。留空沿用服务器环境变量或默认值。</p>
        </fieldset>
        <ConfigActions label=" SCM " testLabel="测试 SCM 连接" busy={busy} onTest={() => void editor.test(scmPayload(draft, true))} onCancel={() => editor.edit(undefined)} />
      </form>}
      {editor.tested && <ul aria-label="SCM 连接测试结果" className="integration-test" aria-live="polite">
        {editor.tested.sources.map(source => <li key={source.provider}>
          <b>{scmNames[source.provider]} · {source.transport === 'ssh' ? 'SSH' : source.transport}</b>
          <Tag tone={source.status === 'error' || source.account_mismatch ? 'amber' : source.status === 'ok' ? 'green' : ''}>
            {source.account_mismatch ? '连接通过，账号不一致' : source.status === 'ok' ? '测试通过' : source.status === 'error' ? '测试失败' : '停用，未测试'}
          </Tag>{(source.message || source.instance) && <span className="muted">{source.message || source.instance}</span>}
        </li>)}
      </ul>}
      <State error={editor.error} />
    </div>
  </section>
}

type FeishuApp = { enabled: boolean; app_id: string }
type FeishuSettingsResponse = FeishuApp & {
  has_secret: boolean; secret_saved: boolean; source: 'local' | 'environment' | 'default'; restart_required: boolean; active: FeishuApp;
}
type FeishuTest = { ok: boolean; app_id: string; checked_at: string }

function DescribeFeishuApp({ app }: { app: FeishuApp }) {
  return <>{app.enabled ? '启用' : '停用'}{app.app_id && <> · <span className="mono">{app.app_id}</span></>}</>
}

function feishuError(cause: unknown) {
  if (cause instanceof APIError) {
    switch (cause.code) {
      case 'app_secret_required': return '请输入此应用的 App Secret。'
      case 'invalid_feishu_settings': return '请核对飞书 App ID 和凭据格式。'
      case 'feishu_test_rejected': return '飞书未通过此次验证，凭证尚未验证。'
      case 'feishu_test_unavailable': return '无法完成飞书凭据测试，请检查服务连接后重试。'
    }
  }
  return textError(cause)
}

export function FeishuSettings() {
  const { navigate } = useApp()
  const heading = useId()
  const password = useRef<HTMLInputElement>(null)
  const appID = useRef<HTMLInputElement>(null)
  const editor = useIntegrationConfig<FeishuSettingsResponse, FeishuApp, FeishuTest>('/settings/feishu', '飞书', feishuError)
  const status = useFeishuStatus()
  const { config, draft, busy } = editor
  const openEditor = config ? () => {
    if (!draft && !busy) editor.edit({ enabled: config.enabled, app_id: config.app_id })
  } : undefined
  const panel = useSettingsPanel('feishu', openEditor)
  const runtime = status.error ? undefined : status.data
  const receivedAt = runtime?.last_message_at && (!config || runtime.app_id === config.active.app_id) ? runtime.last_message_at : ''
  const sameApp = Boolean(draft?.app_id.trim() && draft.app_id.trim() === config?.app_id)
  const retainSavedSecret = Boolean(sameApp && config?.secret_saved)
  const reuseForTest = Boolean(sameApp && config?.has_secret)

  function draftCredentials(forTest: boolean) {
    if (!draft) return
    const app_id = draft.app_id.trim()
    const app_secret = password.current?.value.trim() ?? ''
    if (!app_id && (forTest || draft.enabled || app_secret)) {
      editor.showError('请填写 App ID。')
      appID.current?.focus()
      return
    }
    if (!app_secret && (forTest ? !reuseForTest : draft.enabled && !retainSavedSecret)) {
      editor.showError('请输入此应用的 App Secret。')
      password.current?.focus()
      return
    }
    return { app_id, ...(app_secret ? { app_secret } : {}) }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const credentials = draftCredentials(false)
    if (draft && credentials) void editor.commit('PUT', { enabled: draft.enabled, ...credentials })
  }

  return <section className="panel integration-settings" aria-labelledby={heading} ref={panel}>
    <div className="panel-head"><h3 id={heading}>飞书配置</h3><Icon name="chat" /></div>
    <div className="panel-row integration-body">
      <State loading={editor.current.loading && !config} error={editor.current.error} retry={editor.current.reload} />
      {config && <ConfigSummary active={<DescribeFeishuApp app={config.active} />}
        saved={<><DescribeFeishuApp app={config} /> · {config.source === 'local' ? '网页配置' : config.source === 'environment' ? '服务器环境变量' : '默认设置'}</>}
        restart={config.restart_required} />}
      <div className="integration-summary-row" aria-live="polite">
        <b>长连接</b><FeishuStatusTag status={runtime} />
        <State error={status.error || runtime?.error} retry={status.error ? status.reload : undefined} />
      </div>
      {runtime?.enabled && <div className="integration-summary-row" aria-live="polite">
        <b>实际入站消息</b>{receivedAt ? <><span>已收到当前应用的消息</span><time dateTime={receivedAt}>{stamp(receivedAt)}</time></> : <span>尚未收到当前应用的消息</span>}
      </div>}
      {config && !draft && <div className="integration-summary-row"><b>配置的 App Secret</b>
        <span>{config.secret_saved ? '已保存' : config.has_secret ? '由服务器环境变量提供' : '未设置'}</span>
      </div>}
      {config && !draft && <div className="row integration-actions">
        <button type="button" className="btn" ref={editor.editButton} disabled={Boolean(busy)} onClick={openEditor}>编辑飞书配置</button>
        {config.source === 'local' && <ResetAction label="飞书" confirm={editor.confirm} busy={busy} setConfirm={editor.setConfirm}
          details="移除网页保存的飞书配置和 App Secret，重启后使用服务器环境变量或默认设置。" reset={() => void editor.commit('DELETE')} />}
        <button className="link" type="button" onClick={() => navigate('settings', new URLSearchParams({ panel: 'feishu-pairing' }))}>管理测试对话<Icon name="chevron" size={13} /></button>
      </div>}
      {!config && <div className="row integration-actions"><button className="link" type="button" onClick={() => navigate('settings', new URLSearchParams({ panel: 'feishu-pairing' }))}>管理测试对话<Icon name="chevron" size={13} /></button></div>}
      {draft && <form onSubmit={submit} autoComplete="off">
        <fieldset className="integration-fields integration-feishu-fields" disabled={busy === 'save'}>
          <legend>飞书自建应用</legend>
          <label className="row"><input type="checkbox" className="check" checked={draft.enabled} onChange={event => editor.edit({ ...draft, enabled: event.target.checked })} />启用飞书</label>
          <ConfigField name="App ID"><input autoFocus ref={appID} required={draft.enabled} autoComplete="off" value={draft.app_id}
            onChange={event => {
              if (event.target.value.trim() !== draft.app_id.trim() && password.current) password.current.value = ''
              editor.edit({ ...draft, app_id: event.target.value })
            }} /></ConfigField>
          <ConfigField name="App Secret"><input type="password" ref={password} autoComplete="new-password"
            placeholder={retainSavedSecret ? '留空沿用已保存密钥' : undefined} onChange={editor.invalidate} /></ConfigField>
          <p className="source-note">{retainSavedSecret ? '当前 App ID 的 App Secret 已保存，留空可沿用。' : reuseForTest
            ? '凭据测试可使用服务器环境中的密钥。若要保存为网页配置，请填写 App Secret。'
            : '填写此 App ID 对应的 App Secret。保存后只显示密钥状态。'}</p>
        </fieldset>
        <ConfigActions label="飞书" testLabel="测试飞书凭据" busy={busy} onTest={() => {
          const credentials = draftCredentials(true)
          if (credentials) void editor.test(credentials)
        }} onCancel={() => editor.edit(undefined)} />
      </form>}
      {editor.tested?.ok && <div className="integration-summary-row" role="status"><Tag tone="green">凭据测试通过</Tag>
        <span className="muted">仅验证当前草稿的应用凭据。长连接和入站消息状态单独显示。</span>
      </div>}
      <State error={editor.error} />
    </div>
  </section>
}
