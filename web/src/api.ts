import type { Row } from './shared'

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
const sessionKey = 'pmc.webSession'
const sessionChangedEvent = 'pmc-web-session-changed'
const signedOut = 'signed-out'

function readSharedSession() {
  try {
    return window.localStorage.getItem(sessionKey)
  } catch {
    return undefined
  }
}

let sharedSession = readSharedSession() ?? null
let useTabSession = false
let session = { authenticated: false, revision: 0 }
let sessionRequests = new AbortController()

export function getWebSession() {
  return session
}

export function subscribeWebSession(callback: () => void) {
  window.addEventListener(sessionChangedEvent, callback)
  return () => window.removeEventListener(sessionChangedEvent, callback)
}

function updateSession(authenticated: boolean, invalidate: boolean) {
  if (!invalidate && authenticated === session.authenticated) return
  if (invalidate) {
    sessionRequests.abort(new DOMException('浏览器登录状态已变更', 'AbortError'))
    sessionRequests = new AbortController()
  }
  session = { authenticated, revision: session.revision + Number(invalidate) }
  window.dispatchEvent(new Event(sessionChangedEvent))
}

function synchronizeSession() {
  if (useTabSession) return
  const stored = readSharedSession()
  if (stored === undefined || stored === sharedSession) return
  sharedSession = stored
  updateSession(false, true)
}

window.addEventListener('storage', (event) => {
  if (event.key === sessionKey || event.key === null) synchronizeSession()
})
window.addEventListener('pageshow', synchronizeSession)

function rememberSession(value: string, authenticated: boolean) {
  try {
    window.localStorage.setItem(sessionKey, value)
    useTabSession = false
  } catch {
    // If storage is unavailable, the origin proof can still be used in this tab.
    useTabSession = true
  }
  sharedSession = value
  updateSession(authenticated, true)
}

function sessionProof() {
  return sharedSession && /^[0-9a-f]{32}$/.test(sharedSession) ? sharedSession : ''
}

type APIRequestInit = RequestInit & { timeoutMs?: number }

async function request<T>(path: string, { timeoutMs = 20_000, ...init }: APIRequestInit, proof: string, token = '') {
  if (!path.startsWith('/') || path.startsWith('//')) {
    throw new Error('API 路径必须以 / 开头')
  }
  const endpoint = new URL('/api/v1' + path, window.location.origin)
  if (!endpoint.pathname.startsWith('/api/v1/') || endpoint.origin !== window.location.origin) {
    throw new Error('无效的 PMC API 路径')
  }
  const headers = new Headers(init.headers)
  headers.set('Accept', 'application/json')
  if (proof) {
    headers.set('X-PMC-Web', proof)
    headers.set('X-PMC-Web-Origin', window.location.origin)
  } else {
    headers.delete('X-PMC-Web')
    headers.delete('X-PMC-Web-Origin')
  }
  if (token) headers.set('Authorization', 'Bearer ' + token)
  else headers.delete('Authorization')

  const timeout = AbortSignal.timeout(timeoutMs)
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

  let payload: Row | undefined
  if (response.status !== 204) {
    try {
      payload = await response.json()
    } catch (error) {
      if (init.signal?.aborted) throw error
      if (timeout.aborted) throw new APIError(0, 'timeout', '等待 PMC 响应超时，请重试')
      if (response.ok) throw new APIError(response.status, 'invalid_response', 'PMC 服务返回了无效响应')
    }
  }

  if (!response.ok) {
    const code = String(payload?.error?.code ?? 'http_error')
    const message = String(payload?.error?.message ?? `PMC 请求失败（HTTP ${response.status}）`)
    throw new APIError(response.status, code, message, payload)
  }
  return { status: response.status, data: payload as T, active: response.headers.get('X-PMC-Web-Session') === 'active' }
}

function withSessionLock(action: () => Promise<void>) {
  return navigator.locks?.request(sessionKey, action) ?? action()
}

async function changeWebSession(method: 'POST' | 'DELETE', proof: string, token?: string) {
  const result = await request('/web-session', { method }, proof, token)
  if (result.status !== 204) throw new APIError(result.status, 'invalid_response', 'PMC 服务返回了无效响应')
}

async function connect(token: string) {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  const proof = Array.from(bytes, (byte) => byte.toString(16).padStart(2, '0')).join('')
  await changeWebSession('POST', proof, token)
  rememberSession(proof, true)
}

export function connectWebSession(token: string) {
  return withSessionLock(() => connect(token))
}

export function disconnectWebSession() {
  return withSessionLock(async () => {
    synchronizeSession()
    const proof = sessionProof()
    if (proof) await changeWebSession('DELETE', proof)
    rememberSession(signedOut, false)
  })
}

async function upgradeLegacySession() {
  try {
    const token = window.sessionStorage.getItem('pmc.apiToken')
    if (!token) return
    window.sessionStorage.removeItem('pmc.apiToken')
    await withSessionLock(async () => {
      synchronizeSession()
      if (sharedSession !== null) return
      // A durable record prevents another old tab from signing in silently after logout.
      window.localStorage.setItem(sessionKey, signedOut)
      sharedSession = signedOut
      await connect(token)
    })
  } catch {
    // An unavailable or invalid legacy token falls back to the normal login flow.
  }
}

const migration = upgradeLegacySession()

async function authorizedRequest<T>(path: string, init: APIRequestInit, promptForToken: boolean): Promise<T> {
  await migration
  synchronizeSession()
  const scope = sessionRequests.signal
  const signal = init.signal ? AbortSignal.any([init.signal, scope]) : scope
  const proof = sessionProof()
  try {
    const result = await request<T>(path, { ...init, signal }, proof)
    synchronizeSession()
    signal.throwIfAborted()
    if (proof && result.active) updateSession(true, false)
    return result.data
  } catch (error) {
    synchronizeSession()
    signal.throwIfAborted()
    if (error instanceof APIError && error.status === 401 && (error.code === 'unauthorized' || error.code === 'http_error')) {
      if (session.authenticated) updateSession(false, true)
      if (promptForToken) window.dispatchEvent(new Event(authRequiredEvent))
    }
    throw error
  }
}

export function api<T = Row>(path: string, init: APIRequestInit = {}): Promise<T> {
  return authorizedRequest<T>(path, init, true)
}

export function readQuietly<T>(path: string, signal: AbortSignal): Promise<T> {
  return authorizedRequest<T>(path, { signal }, false)
}

export function write<T = Row>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method }
  if (body !== undefined) {
    init.headers = { 'Content-Type': 'application/json' }
    init.body = JSON.stringify(body)
  }
  return api<T>(path, init)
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
