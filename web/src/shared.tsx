import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { icons } from './icon-names'
import type { DetailTab } from './navigation'

export type Row = Record<string, any>
export type Theme = 'light' | 'dark'

const tokenKey = 'pmc.apiToken'
let sessionToken = ''
try {
  sessionToken = window.sessionStorage.getItem(tokenKey) ?? ''
} catch {
  // Private browsing may disable storage. This tab can still hold its token in memory.
}

export function setSessionToken(token: string) {
  sessionToken = token
  try {
    if (token) window.sessionStorage.setItem(tokenKey, token)
    else window.sessionStorage.removeItem(tokenKey)
  } catch {
    // The in-memory credential remains available for this page.
  }
}

export function hasSessionToken() {
  return sessionToken !== ''
}

export class APIError extends Error {
  readonly status: number
  readonly code: string
  readonly payload: unknown

  constructor(status: number, code: string, message: string, payload?: unknown) {
    super(message)
    this.name = 'APIError'
    this.status = status
    this.code = code
    this.payload = payload
  }
}

export const authRequiredEvent = 'pmc-auth-required'

async function request<T>(path: string, init: RequestInit, token: string, promptForToken: boolean): Promise<T> {
  if (!path.startsWith('/') || path.startsWith('//')) {
    throw new Error('API 路径必须以 / 开头')
  }
  const endpoint = new URL('/api/v1' + path, window.location.origin)
  if (!endpoint.pathname.startsWith('/api/v1/') || endpoint.origin !== window.location.origin) {
    throw new Error('无效的 PMC API 路径')
  }
  const headers = new Headers(init.headers)
  headers.set('Accept', 'application/json')
  if (token) headers.set('Authorization', 'Bearer ' + token)
  else headers.delete('Authorization')

  const timeout = AbortSignal.timeout(20_000)
  const signal = init.signal ? AbortSignal.any([init.signal, timeout]) : timeout
  let response: Response
  try {
    response = await fetch(endpoint, {
      ...init,
      headers,
      signal,
      credentials: 'same-origin',
      redirect: 'error',
      cache: 'no-store',
    })
  } catch (error) {
    if (init.signal?.aborted) throw error
    if (timeout.aborted) throw new APIError(0, 'timeout', '等待 PMC 响应超时，请重试')
    throw new APIError(0, 'network_error', '无法连接 PMC 服务，请检查连接后重试')
  }

  if (response.status === 204) return undefined as T
  let payload: Row | undefined
  try {
    payload = await response.json()
  } catch (error) {
    if (init.signal?.aborted) throw error
    if (timeout.aborted) throw new APIError(0, 'timeout', '等待 PMC 响应超时，请重试')
    if (response.ok) throw new APIError(response.status, 'invalid_response', 'PMC 服务返回了无效响应')
  }

  if (!response.ok) {
    const code = String(payload?.error?.code ?? 'http_error')
    const message = String(payload?.error?.message ?? `PMC 请求失败（HTTP ${response.status}）`)
    if (response.status === 401 && promptForToken && token === sessionToken &&
        (code === 'unauthorized' || code === 'http_error')) {
      window.dispatchEvent(new Event(authRequiredEvent))
    }
    throw new APIError(response.status, code, message, payload)
  }
  return payload as T
}

export function api<T = Row>(path: string, init: RequestInit = {}): Promise<T> {
  return request<T>(path, init, sessionToken, true)
}

export function readQuietly<T>(path: string, signal: AbortSignal): Promise<T> {
  return request<T>(path, { signal }, sessionToken, false)
}

export function write<T = Row>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method }
  if (body !== undefined) {
    init.headers = { 'Content-Type': 'application/json' }
    init.body = JSON.stringify(body)
  }
  return api<T>(path, init)
}

export function checkSessionToken(token: string, signal: AbortSignal) {
  return request('/doctor', { signal }, token, false)
}

export async function listAll<T = Row>(path: string, signal: AbortSignal): Promise<T[]> {
  const [base, search] = path.split('?')
  const params = new URLSearchParams(search)
  params.set('limit', '100')
  const rows: T[] = []
  const seen = new Set<string>()
  for (;;) {
    const page = await api<{ items: T[]; next_cursor?: string }>(`${base}?${params}`, { signal })
    rows.push(...page.items)
    if (!page.next_cursor || seen.has(page.next_cursor)) return rows
    seen.add(page.next_cursor)
    params.set('cursor', page.next_cursor)
  }
}

type AppContextValue = {
  navigate(page: string, query?: URLSearchParams): void
  open(kind: string, id: string, tab?: DetailTab): void
  close(): void
  notify(text: string): void
  refresh(): void
  query: URLSearchParams
  replaceQuery(query: URLSearchParams): void
  detailTab: DetailTab
  setDetailTab(tab: DetailTab): void
  theme: Theme
  setTheme(theme: Theme): void
  toggleTheme(): void
  search(text: string): void
  authenticate(): void
  authorize(): void
  signOut(): void
  authenticated: boolean
  revision: number
  authRevision: number
}

export const AppContext = createContext<AppContextValue | null>(null)

export function useApp(): AppContextValue {
  const app = useContext(AppContext)
  if (!app) throw new Error('PMC application context is unavailable')
  return app
}

type LoadState<T> = {
  key: string
  authRevision: number
  data?: T
  loading: boolean
  error: string
}

export function useData<T>(key: string, load: (signal: AbortSignal) => Promise<T>, enabled = true) {
  const { revision, authRevision } = useApp()
  const [reloads, setReloads] = useState(0)
  const [state, setState] = useState<LoadState<T>>({ key, authRevision, loading: true, error: '' })
  const latestLoad = useRef(load)
  latestLoad.current = load

  const reload = useCallback(() => setReloads((count) => count + 1), [])
  useEffect(() => {
    if (!enabled) return
    const controller = new AbortController()
    const signal = controller.signal
    setState((previous) => ({
      key,
      authRevision,
      data: previous.key === key && previous.authRevision === authRevision ? previous.data : undefined,
      loading: previous.key !== key || previous.authRevision !== authRevision || previous.data === undefined,
      error: '',
    }))
    const fetchData = latestLoad.current
    Promise.resolve().then(() => {
      if (signal.aborted) return
      return fetchData(signal)
    }).then((data) => {
      if (!signal.aborted) setState({ key, authRevision, data, loading: false, error: '' })
    }).catch((error: unknown) => {
      if (signal.aborted) return
      setState((previous) => ({
        key,
        authRevision,
        data: previous.key === key && previous.authRevision === authRevision ? previous.data : undefined,
        loading: false,
        error: error instanceof Error ? error.message : '读取失败',
      }))
    })
    return () => controller.abort()
  }, [key, revision, authRevision, reloads, enabled])

  if (state.key !== key || state.authRevision !== authRevision) {
    return { data: undefined, loading: true, error: '', reload }
  }
  return { data: state.data, loading: state.loading, error: state.error, reload }
}

const iconAliases: Record<string, string> = {
  'chevron-down': 'down',
  'chevron-right': 'chevron',
  deploy: 'rocket',
  docs: 'file',
  folder: 'box',
  github: 'git',
  gitlab: 'git',
  gerrit: 'git',
  info: 'alert',
  lock: 'shield',
  minus: 'x',
  note: 'file',
  redo: 'refresh',
  run: 'play',
  schedule: 'clock',
  stop: 'pause',
}

export function Icon({ name, size }: { name: string; size?: number | string }) {
  const icon = icons.has(name) ? name : iconAliases[name] ?? 'circle'
  const modifier = typeof size === 'string' ? size : ''
  const dimension = typeof size === 'number' ? { width: size, height: size } : undefined
  return <span className={`ic ${modifier}`.trim()} aria-hidden="true">
    <svg viewBox="0 0 24 24" style={dimension} focusable="false"><use href={`#i-${icon}`} /></svg>
  </span>
}

export function PageHeader({ title, subtitle, children }: { title: ReactNode; subtitle?: ReactNode; children?: ReactNode }) {
  return <header className="pagehead">
    <div><h1>{title}</h1>{subtitle && <p>{subtitle}</p>}</div>
    {children && <div className="row">{children}</div>}
  </header>
}

export function State({ loading, error, empty, retry }: {
  loading?: boolean
  error?: string | null
  empty?: ReactNode
  retry?: () => void
}) {
  if (error) {
    return <div className="inline-alert request-state" role="alert">
      <Icon name="alert" /><span className="grow">{error}</span>
      {retry && <button type="button" className="btn" onClick={retry}>重试</button>}
    </div>
  }
  if (loading) return <div className="empty request-state" role="status">正在加载…</div>
  if (empty) return <div className="empty request-state">{empty === true ? '没有可显示的记录' : empty}</div>
  return null
}
