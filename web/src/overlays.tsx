import { useEffect, useId, useRef, useState } from 'react'
import type { FormEvent, KeyboardEvent, ReactNode, Ref } from 'react'
import { details, isDetailKind, navItems } from './navigation'
import type { DetailKind, Page } from './navigation'
import { api, APIError, checkSessionToken, Icon, State, useData } from './shared'
import type { Row } from './shared'

export function Modal({ title, panelRef, hidden, onClose, children }: {
  title: string
  panelRef: Ref<HTMLDivElement>
  hidden: boolean
  onClose(): void
  children: ReactNode
}) {
  const headingID = useId()
  return <div className="modal open" ref={panelRef} role="dialog" aria-modal="true" aria-labelledby={headingID} inert={hidden} aria-hidden={hidden} tabIndex={-1}>
    <div className="modal-head">
      <h2 id={headingID}>{title}</h2>
      <button type="button" className="iconbtn" onClick={onClose} aria-label="关闭窗口"><Icon name="x" /></button>
    </div>
    <div className="modal-body">{children}</div>
  </div>
}

type SearchResult = {
  key: string
  name: string
  description: string
  label: string
  icon: string
  page: Page
  detail?: { kind: DetailKind; id: string }
}

export function Search({ panelRef, hidden, initialText, onClose, onSelect }: {
  panelRef: Ref<HTMLDivElement>
  hidden: boolean
  initialText: string
  onClose(): void
  onSelect(result: SearchResult): void
}) {
  const listID = useId()
  const [term, setTerm] = useState(initialText)
  const [query, setQuery] = useState(initialText.trim())
  const [index, setIndex] = useState(0)
  const trimmed = term.trim()

  useEffect(() => {
    const timer = window.setTimeout(() => setQuery(trimmed), 160)
    return () => window.clearTimeout(timer)
  }, [trimmed])

  const result = useData('global-search:' + query, (signal) => {
    if (!query) return Promise.resolve({ items: [] })
    const params = new URLSearchParams({ limit: '12', q: query })
    return api<{ items: Row[] }>('/search?' + params.toString(), { signal })
  })

  const pageResults: SearchResult[] = navItems
    .filter(({ title, page }) => title.toLocaleLowerCase().includes(trimmed.toLocaleLowerCase()) ||
      page.includes(trimmed.toLocaleLowerCase()))
    .map(({ page, title, icon }) => ({
      key: page, name: title, description: '', label: '页面', page, icon,
    }))

  const objectResults: SearchResult[] = []
  if (trimmed === query) {
    for (const item of result.data?.items ?? []) {
      const kind = String(item.kind)
      const id = String(item.id ?? '')
      if (!isDetailKind(kind) || !id) continue
      const info = details[kind]
      objectResults.push({
        key: kind + ':' + id,
        name: String(item.title || id),
        description: String(item.summary || ''),
        label: info.label,
        page: info.page,
        icon: info.icon,
        detail: { kind, id },
      })
    }
  }
  const suggestions = [...objectResults, ...pageResults]
  const selected = Math.min(index, Math.max(suggestions.length - 1, 0))

  function searchKeys(event: KeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing || suggestions.length === 0) return
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      const offset = event.key === 'ArrowDown' ? 1 : -1
      const next = (selected + offset + suggestions.length) % suggestions.length
      setIndex(next)
      document.getElementById(listID + '-' + next)?.scrollIntoView({ block: 'nearest' })
    }
    if (event.key === 'Enter') {
      event.preventDefault()
      onSelect(suggestions[selected])
    }
  }

  return <div className="modal open" ref={panelRef} role="dialog" aria-modal="true" aria-label="全局搜索" aria-hidden={hidden} inert={hidden} tabIndex={-1}>
    <div className="searchline">
      <Icon name="search" size="lg" />
      <input role="combobox" data-autofocus aria-label="全局搜索" aria-autocomplete="list"
        aria-controls={listID} aria-expanded={suggestions.length > 0}
        aria-activedescendant={suggestions.length > 0 ? listID + '-' + selected : undefined}
        placeholder="搜索工作、MR / CR、目标或页面…" autoComplete="off" value={term} onKeyDown={searchKeys}
        onChange={(event) => { setTerm(event.target.value); setIndex(0) }} />
      <button className="iconbtn" type="button" aria-label="关闭搜索" onClick={onClose}><Icon name="x" /></button>
    </div>
    <div className="search-results">
      <div id={listID} role="listbox" aria-label="搜索结果">
        {suggestions.map((item, position) => <button key={item.key} id={listID + '-' + position}
          type="button" className={`result-row ${position === selected ? 'selected' : ''}`}
          role="option" aria-selected={position === selected} tabIndex={-1}
          onMouseMove={() => { if (selected !== position) setIndex(position) }} onClick={() => onSelect(item)}>
          <Icon name={item.icon} />
          <span className="grow search-match">
            <strong>{item.name}</strong>
            {item.description && <small className="muted">{item.description}</small>}
          </span>
          <span className="tag">{item.label}</span>
        </button>)}
      </div>
      <State loading={trimmed !== query || result.loading} error={trimmed === query ? result.error : ''}
        empty={suggestions.length === 0 && '未找到匹配项'} retry={result.reload} />
    </div>
    <div className="search-foot"><span>↑ ↓ 选择 · Enter 打开</span><span>Esc 关闭</span></div>
  </div>
}

export function AuthPrompt({ panelRef, onClose, onAuthenticated }: {
  panelRef: Ref<HTMLDivElement>
  onClose(): void
  onAuthenticated(token: string): void
}) {
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const controller = useRef<AbortController>(null)

  useEffect(() => () => controller.current?.abort(), [])

  async function connect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const value = token.trim()
    if (!value || busy) return
    setBusy(true)
    setError('')
    const connection = new AbortController()
    controller.current = connection
    try {
      await checkSessionToken(value, connection.signal)
      if (!connection.signal.aborted) onAuthenticated(value)
    } catch (problem) {
      if (connection.signal.aborted) return
      setError(problem instanceof APIError && problem.status === 401
        ? '令牌无效。请检查服务配置中的 PMC_API_TOKEN。'
        : problem instanceof Error ? problem.message : '连接失败')
    } finally {
      if (!connection.signal.aborted) setBusy(false)
    }
  }

  return <Modal title="连接 PMC 服务" panelRef={panelRef} hidden={false} onClose={onClose}>
    <form onSubmit={connect}>
      <p className="muted auth-copy">使用服务配置中的 API 令牌连接。令牌保留在当前浏览器标签页的会话内。</p>
      <label className="form-row">
        <span>API 令牌</span>
        <input value={token} onChange={(event) => setToken(event.target.value)} data-autofocus
          type="password" autoComplete="off" required placeholder="PMC_API_TOKEN" />
      </label>
      <State error={error} />
      <div className="modal-actions">
        <button className="btn" type="button" onClick={onClose}>取消</button>
        <button className="btn primary" disabled={busy} type="submit">{busy ? '正在验证…' : '连接'}</button>
      </div>
    </form>
  </Modal>
}
