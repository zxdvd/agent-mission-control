import { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { icons } from './icon-names'
import { createTitles } from './navigation'
import type { CreateAction, DetailTab } from './navigation'

export type Row = Record<string, any>
export type Theme = 'light' | 'dark'

export { api, APIError, listAll, readQuietly, write } from './api'

type AppContextValue = {
  navigate(page: string, query?: URLSearchParams): void
  open(kind: string, id: string, tab?: DetailTab): void
  close(): void
  notify(text: string): void
  refresh(): void
  query: URLSearchParams
  replaceQuery(query: URLSearchParams): void
  pageCreate: CreateAction | undefined
  overviewWorkID?: string
  detailTab: DetailTab
  setDetailTab(tab: DetailTab): void
  theme: Theme
  setTheme(theme: Theme): void
  toggleTheme(): void
  search(text: string): void
  authorize(): void
  signOut(): Promise<void>
  signingOut: boolean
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

export function useData<T>(key: string, load: (signal: AbortSignal) => Promise<T>, enabled = true, refreshAfter?: (data?: T) => number | undefined) {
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
    let timer: number | undefined
    const scheduleRefresh = (data?: T) => {
      const delay = refreshAfter?.(data)
      if (delay) timer = window.setTimeout(reload, delay)
    }
    const fetchData = latestLoad.current
    Promise.resolve().then(() => {
      if (signal.aborted) return
      return fetchData(signal)
    }).then((data) => {
      if (signal.aborted) return
      setState({ key, authRevision, data, loading: false, error: '' })
      scheduleRefresh(data)
    }).catch((error: unknown) => {
      if (signal.aborted) return
      setState((previous) => ({
        key,
        authRevision,
        data: previous.key === key && previous.authRevision === authRevision ? previous.data : undefined,
        loading: false,
        error: error instanceof Error ? error.message : '读取失败',
      }))
      scheduleRefresh()
    })
    return () => {
      controller.abort()
      window.clearTimeout(timer)
    }
  }, [key, revision, authRevision, reloads, enabled, reload, refreshAfter])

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

export function CreateActionButton({ action }: { action: CreateAction }) {
  const { open } = useApp()
  const title = createTitles[action.kind]
  const inTopbar = action.placement === 'topbar'
  return <button className="btn primary" type="button" aria-label={inTopbar ? title : undefined}
    onClick={() => open('create', action.kind)}>
    <Icon name="plus" size={inTopbar ? 'sm' : undefined} />
    <span className={inTopbar ? 'new-label' : undefined}>{action.label ?? title}</span>
  </button>
}

export function PageHeader({ title, subtitle, children }: { title: ReactNode; subtitle?: ReactNode; children?: ReactNode }) {
  const { pageCreate } = useApp()
  return <header className="pagehead">
    <div><h1>{title}</h1>{subtitle && <p>{subtitle}</p>}</div>
    {(children || pageCreate) && <div className="row">
      {children}{pageCreate && <CreateActionButton action={pageCreate} />}
    </div>}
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
