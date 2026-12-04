import { useEffect, useId, useState } from 'react'
import type { FormEvent } from 'react'
import { api, Icon, State, useApp, useData, write } from './shared'
import { Tag, stamp, textError } from './operations-ui'

type Status = { configured: boolean; enabled: boolean; connected?: boolean; error?: string; app_id?: string; last_message_at?: string }
type Profile = 'codex' | 'dsh'
type Binding = {
  id: string
  label: string
  digest?: boolean
  chat_type: string
  enabled: boolean
  profile: Profile
  cwd?: string
  revision: number
}
type Pairing = { command: string; expires_at: string; known: Set<string> }

function profileName(profile: Profile) {
  return profile === 'codex' ? 'Codex · Herdr Core' : 'DSH Headless'
}

export function useFeishuStatus() {
  return useData('/feishu/status', signal => api<Status>('/feishu/status', { signal }))
}

export function FeishuStatusTag({ status }: { status?: Status }) {
  if (!status) return <Tag>状态未知</Tag>
  if (status.error) return <Tag tone="amber">配置异常</Tag>
  if (status.enabled) {
    if (status.connected === false) return <Tag tone="amber">长连接未就绪</Tag>
    return <Tag tone="green">{status.connected ? '长连接已就绪' : '接入已启用'}</Tag>
  }
  return <Tag>{status.configured ? '接入已停用' : '接入未配置'}</Tag>
}

export function FeishuPairing() {
  const { notify } = useApp()
  const [profile, setProfile] = useState<Profile>('dsh')
  const [cwd, setCwd] = useState('')
  const status = useFeishuStatus()
  const bindings = useData('/feishu/bindings', signal => api<{ items: Binding[] }>('/feishu/bindings', { signal }))
  const [label, setLabel] = useState('')
  const [pairing, setPairing] = useState<Pairing>()
  const [pending, setPending] = useState(false)
  const [confirm, setConfirm] = useState('')
  const [error, setError] = useState('')
  const heading = useId()
  const available = status.data?.configured && status.data.enabled && !status.error
  const { data: bindingPage, reload: reloadBindings } = bindings

  useEffect(() => {
    if (!pairing || !available) return
    const remaining = Date.parse(pairing.expires_at) - Date.now()
    const expiry = window.setTimeout(() => setPairing(undefined), remaining)
    const check = window.setInterval(reloadBindings, 2500)
    return () => { window.clearTimeout(expiry); window.clearInterval(check) }
  }, [pairing, available, reloadBindings])

  useEffect(() => {
    if (pairing && (status.data?.enabled === false || bindingPage?.items.some(binding => !pairing.known.has(binding.id)))) {
      setPairing(undefined)
    }
  }, [bindingPage, pairing, status.data?.enabled])

  function reload() {
    status.reload()
    reloadBindings()
  }

  async function generate(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const name = label.trim()
    const directory = cwd.trim()
    if (!available || !bindingPage || !name || pending) return
    if (directory && !directory.startsWith('/')) {
      setError('请填写运行主机上的绝对目录，或留空使用默认目录。')
      return
    }
    setPending(true)
    setError('')
    try {
      const receipt = await write<{ command: string; expires_at: string }>('POST', '/feishu/pairing', {
        label: name, profile, ...(directory ? { cwd: directory } : {}),
      })
      setPairing({ command: receipt.command, expires_at: receipt.expires_at, known: new Set(bindingPage.items.map(binding => binding.id)) })
      reloadBindings()
    } catch (cause) {
      setError(textError(cause))
    } finally {
      setPending(false)
    }
  }

  async function changeBinding(binding: Binding, enabled?: boolean) {
    if (pending) return
    setPending(true)
    setError('')
    const path = '/feishu/bindings/' + encodeURIComponent(binding.id)
    try {
      if (enabled === undefined) await write('DELETE', path + '?revision=' + encodeURIComponent(binding.revision))
      else await write('PATCH', path, { enabled, revision: binding.revision })
      notify(enabled === undefined ? '已解除绑定' : enabled ? '已恢复绑定' : '已暂停绑定')
    } catch (cause) {
      setError(textError(cause))
    } finally {
      setPending(false)
      setConfirm('')
      reload()
    }
  }

  async function changeDigest(binding: Binding) {
    if (pending) return
    setPending(true)
    setError('')
    try {
      await write('PUT', '/feishu/bindings/' + encodeURIComponent(binding.id) + '/digest', {
        enabled: !binding.digest, revision: binding.revision,
      })
      notify(binding.digest ? '已关闭工作台提醒' : '工作台提醒将发到此群')
    } catch (cause) {
      setError(textError(cause))
    } finally {
      setPending(false)
      reload()
    }
  }

  async function copyCommand(command: string) {
    try {
      await navigator.clipboard.writeText(command)
      notify('已复制配对命令')
    } catch {
      notify('可手工选中并复制配对命令')
    }
  }

  return <section className="panel operations-feishu" aria-labelledby={heading} id="settings-panel-feishu-pairing">
    <div className="panel-head">
      <div className="row"><Icon name="chat" /><h3 id={heading}>飞书测试对话</h3>
        <FeishuStatusTag status={status.error ? undefined : status.data} /></div>
      <button type="button" className="link" onClick={reload}><Icon name="refresh" size={14} />刷新绑定状态</button>
    </div>
    <div className="panel-row">
      <State loading={status.loading} error={error || status.error || status.data?.error} />
      <form className="operations-feishu-pair" onSubmit={generate}>
        <label className="form-row"><span>执行 Runtime</span><select value={profile} onChange={e => setProfile(e.target.value as Profile)}>
          <option value="dsh">DSH Headless</option><option value="codex">Codex · Herdr Core</option>
        </select></label>
        <label className="form-row"><span>运行主机目录</span><input value={cwd} onChange={e => setCwd(e.target.value)} /></label>
        <label className="form-row"><span>测试对话名称</span>
          <input value={label} onChange={event => setLabel(event.target.value)} disabled={!available || pending} required />
        </label>
        <button type="submit" className="btn primary" disabled={!available || !bindingPage || !label.trim() || pending}>生成配对命令</button>
      </form>
      <p className="source-note operations-preserve">默认 Manager · {profileName(profile)} · {cwd.trim() || '执行主机默认目录'}。</p>
      {status.data?.connected === false && <p className="source-note">长连接就绪后，PMC 才能收到配对命令。</p>}
      {pairing && available && <div className="operations-feishu-code">
        <p className="source-note">在专用飞书测试对话中发送一次此命令。有效期至 {stamp(pairing.expires_at)}。</p>
        <div className="row"><code>{pairing.command}</code>
          <button type="button" className="link" onClick={() => void copyCommand(pairing.command)}><Icon name="copy" size={14} />复制配对命令</button>
        </div>
      </div>}
    </div>
    <State loading={bindings.loading && !bindingPage} error={bindings.error} retry={reloadBindings}
      empty={bindingPage?.items.length === 0 && '暂无绑定的测试对话'} />
    {bindingPage?.items.map(binding => <div key={binding.id} className="panel-row operations-feishu-binding">
      <div className="grow operations-min">
        <strong>{binding.label}</strong>
        <p className="source-note operations-preserve">{binding.chat_type === 'group' ? '测试群' : binding.chat_type === 'p2p' ? '测试私聊' : '测试对话'} · {profileName(binding.profile)} · {binding.cwd || '服务器工作目录'}</p>
      </div>
      {binding.chat_type === 'group' && binding.enabled && <button type="button" className="btn" disabled={!available || pending}
        aria-pressed={Boolean(binding.digest)} onClick={() => void changeDigest(binding)}>
        {binding.digest ? '关闭本群工作台提醒' : '将本群设为工作台提醒群'}
      </button>}
      <Tag tone={binding.enabled ? 'green' : ''}>{binding.enabled ? '已绑定' : '绑定已停用'}</Tag>
      {confirm === binding.id ? <>
        <button type="button" className="btn" disabled={pending} onClick={() => setConfirm('')}>取消</button>
        <button type="button" className="btn primary" disabled={pending} onClick={() => void changeBinding(binding)}>确认解除绑定</button>
      </> : <>
        <button type="button" className="btn" disabled={pending || (!binding.enabled && !available)}
          onClick={() => void changeBinding(binding, !binding.enabled)}>{binding.enabled ? '暂停绑定' : '恢复绑定'}</button>
        <button type="button" className="btn" disabled={pending} onClick={() => setConfirm(binding.id)}>解除绑定</button>
      </>}
    </div>)}
  </section>
}
