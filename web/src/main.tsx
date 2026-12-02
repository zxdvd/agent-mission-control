import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { ComponentType, ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { Overview, AttentionDetail, UpdateDetail, AttentionCreate, UpdateCreate } from './Overview'
import { Delivery, ArtifactDetail, ArtifactCreate, VerificationDetail } from './Delivery'
import { Work, Missions, Plans, WorkDetail, MissionDetail, PlanDetail, WorkCreate, MissionCreate, PlanCreate } from './Planning'
import { Schedules, Activity, Settings, Manager, RunDetail, ScheduleDetail, ScheduleCreate, RunCreate } from './Operations'
import { automaticNav, createTitles, details, isCreateKind, isDetailKind, isPage, navItems, otherNav, readRoute, routeHash, workspaceNav } from './navigation'
import type { CreateKind, DetailKind, DetailTab, Page, Route } from './navigation'
import { AppContext, api, authRequiredEvent, hasSessionToken, Icon, setSessionToken, useData } from './shared'
import type { Theme } from './shared'
import { AuthPrompt, Modal, Search } from './overlays'
import './styles.css'

const pages: Record<Page, ComponentType> = {
  overview: Overview,
  delivery: Delivery,
  work: Work,
  missions: Missions,
  plans: Plans,
  schedules: Schedules,
  activity: Activity,
  settings: Settings,
  manager: Manager,
}

const detailComponents: Record<DetailKind, ComponentType<{ id: string }>> = {
  artifact: ArtifactDetail,
  verification: VerificationDetail,
  work: WorkDetail,
  mission: MissionDetail,
  plan: PlanDetail,
  attention: AttentionDetail,
  update: UpdateDetail,
  schedule: ScheduleDetail,
  run: RunDetail,
}

const createComponents: Record<CreateKind, ComponentType> = {
  artifact: ArtifactCreate,
  work: WorkCreate,
  mission: MissionCreate,
  plan: PlanCreate,
  attention: AttentionCreate,
  update: UpdateCreate,
  schedule: ScheduleCreate,
  run: RunCreate,
}

const defaultCreate: Record<Page, CreateKind> = {
  overview: 'work', delivery: 'artifact', work: 'work', missions: 'mission', plans: 'plan',
  schedules: 'schedule', activity: 'run', settings: 'work', manager: 'work',
}

type OpenModal = { kind: 'search' } | { kind: 'create'; entity: CreateKind }

function startTheme(): Theme {
  try {
    const saved = localStorage.getItem('pmc.theme')
    if (saved === 'dark' || saved === 'light') return saved
  } catch {
    // The current tab can switch themes even if storage is disabled.
  }
  return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
}

function focusableElements(panel: HTMLElement): HTMLElement[] {
  return Array.from(panel.querySelectorAll<HTMLElement>(
    'button:not([disabled]), a[href], input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), [tabindex]',
  )).filter((element) => element.tabIndex >= 0 && element.getClientRects().length > 0)
}

function canRestoreFocus(element: HTMLElement | null | undefined): element is HTMLElement {
  return Boolean(element?.isConnected && !element.closest('[inert]') && !element.matches(':disabled') && element.getClientRects().length > 0)
}

function useOverlayFocus(active: HTMLElement | null, enabled: boolean, focusKey: string, returnFocus: React.RefObject<HTMLElement | null>) {
  const savedFocus = useRef(new WeakMap<HTMLElement, { key: string; element: HTMLElement }>())
  const hadOverlay = useRef(false)

  useEffect(() => {
    if (!enabled || !active) return
    function remember(event: FocusEvent) {
      if (active && event.target instanceof HTMLElement) {
        savedFocus.current.set(active, { key: focusKey, element: event.target })
      }
    }
    active.addEventListener('focusin', remember)
    const saved = savedFocus.current.get(active)
    const restored = saved?.key === focusKey && active.contains(saved.element) && canRestoreFocus(saved.element) ? saved.element : undefined
    const preferred = active.querySelector<HTMLElement>('[data-autofocus], .modal-body form input:not([type=hidden]):not([disabled])')
    const first = restored ?? preferred ?? focusableElements(active)[0] ?? active
    first.focus({ preventScroll: true })

    function trapTab(event: globalThis.KeyboardEvent) {
      if (event.key !== 'Tab' || event.defaultPrevented || !active) return
      const controls = focusableElements(active)
      const start = controls[0] ?? active
      const end = controls.at(-1) ?? active
      const outside = !active.contains(document.activeElement)
      if (event.shiftKey && (document.activeElement === start || document.activeElement === active || outside)) {
        event.preventDefault()
        end.focus()
      } else if (!event.shiftKey && (document.activeElement === end || outside)) {
        event.preventDefault()
        start.focus()
      }
    }
    document.addEventListener('keydown', trapTab)
    return () => {
      active.removeEventListener('focusin', remember)
      document.removeEventListener('keydown', trapTab)
    }
  }, [active, enabled, focusKey])

  useLayoutEffect(() => {
    if (enabled) {
      hadOverlay.current = true
      return
    }
    if (!hadOverlay.current) return
    hadOverlay.current = false
    const previous = returnFocus.current
    returnFocus.current = null
    const target = canRestoreFocus(previous) ? previous : document.getElementById('content')
    target?.focus({ preventScroll: true })
  }, [enabled, returnFocus])
}

function App() {
  const [route, setRoute] = useState(readRoute)
  const [theme, setTheme] = useState(startTheme)
  const [ephemeralModal, setModal] = useState<OpenModal>()
  const modal = ephemeralModal ?? (route.create ? { kind: 'create' as const, entity: route.create } : undefined)
  const [authOpen, setAuthOpen] = useState(false)
  const [menuOpen, setMenuOpen] = useState(false)
  const [drawerPanel, setDrawerPanel] = useState<HTMLElement | null>(null)
  const [modalPanel, setModalPanel] = useState<HTMLDivElement | null>(null)
  const [authPanel, setAuthPanel] = useState<HTMLDivElement | null>(null)
  const [menuPanel, setMenuPanel] = useState<HTMLElement | null>(null)
  const [toast, setToast] = useState<{ text: string; sequence: number }>()
  const [revision, setRevision] = useState(0)
  const [authRevision, setAuthRevision] = useState(0)
  const contentRef = useRef<HTMLDivElement>(null)
  const returnFocus = useRef<HTMLElement>(null)

  const blocked = Boolean(authOpen || modal || route.detail)
  const layered = blocked || menuOpen
  const panel = authOpen ? authPanel : modal ? modalPanel : route.detail ? drawerPanel : menuOpen ? menuPanel : null

  const rememberFocus = useCallback(() => {
    if (returnFocus.current === null && document.activeElement instanceof HTMLElement &&
        document.activeElement !== document.body) {
      returnFocus.current = document.activeElement
    }
  }, [])

  const focusKey = authOpen ? 'auth' : modal ? (modal.kind === 'create' ? modal.entity : modal.kind) :
    route.detail ? route.detail.kind + ':' + route.detail.id : 'menu'
  useOverlayFocus(panel, layered, focusKey, returnFocus)

  useEffect(() => {
    const sync = () => {
      setRoute(readRoute())
      setModal(undefined)
      setMenuOpen(false)
    }
    window.addEventListener('popstate', sync)
    window.addEventListener('hashchange', sync)
    return () => {
      window.removeEventListener('popstate', sync)
      window.removeEventListener('hashchange', sync)
    }
  }, [])

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    try {
      localStorage.setItem('pmc.theme', theme)
    } catch {
      // Storage can be blocked. The visible theme is still updated.
    }
  }, [theme])

  useEffect(() => {
    if (!toast) return
    const timer = window.setTimeout(() => setToast(undefined), 3600)
    return () => window.clearTimeout(timer)
  }, [toast])

  useLayoutEffect(() => {
    if (contentRef.current) contentRef.current.scrollTop = 0
  }, [route.page])

  const navigateTo = useCallback((next: Route, replace = false) => {
    const hash = routeHash(next)
    if (hash !== window.location.hash) {
      if (replace) window.history.replaceState(null, '', hash)
      else window.history.pushState(null, '', hash)
    }
    setRoute(next)
    setMenuOpen(false)
  }, [])

  const navigate = useCallback((page: string, query = new URLSearchParams()) => {
    setModal(undefined)
    navigateTo({ page: isPage(page) ? page : 'overview', query: new URLSearchParams(query) })
  }, [navigateTo])

  const replaceQuery = useCallback((query: URLSearchParams) => {
    navigateTo({ ...route, query: new URLSearchParams(query) }, true)
  }, [navigateTo, route])

  const setDetailTab = useCallback((tab: DetailTab) => {
    if (route.detail) navigateTo({ ...route, detail: { ...route.detail, tab } }, true)
  }, [navigateTo, route])

  const open = useCallback((kind: string, id: string) => {
    if (kind === 'create' && isCreateKind(id)) {
      rememberFocus()
      if (route.detail) {
        setModal({ kind: 'create', entity: id })
      } else {
        setModal(undefined)
        navigateTo({ page: route.page, query: route.query, create: id })
      }
      return
    }
    if (!isDetailKind(kind) || !id) return
    rememberFocus()
    setModal(undefined)
    navigateTo({ page: route.page, query: route.query, detail: { kind, id } })
  }, [navigateTo, rememberFocus, route])

  const close = useCallback(() => {
    if (authOpen) setAuthOpen(false)
    else if (ephemeralModal) setModal(undefined)
    else if (route.create || route.detail) navigateTo({ page: route.page, query: route.query }, true)
    else setMenuOpen(false)
  }, [authOpen, ephemeralModal, navigateTo, route])

  const notify = useCallback((text: string) => {
    setToast((previous) => ({ text, sequence: (previous?.sequence ?? 0) + 1 }))
  }, [])

  const refresh = useCallback(() => setRevision((count) => count + 1), [])
  const lastFocusRefresh = useRef(0)
  useEffect(() => {
    function refreshOnReturn() {
      if (document.visibilityState !== 'visible' || layered) return
      if (document.activeElement?.closest('input, select, textarea, [contenteditable], form, [data-pmc-editing]')) return
      const now = Date.now()
      if (now - lastFocusRefresh.current < 1000) return
      lastFocusRefresh.current = now
      refresh()
    }
    document.addEventListener('visibilitychange', refreshOnReturn)
    window.addEventListener('focus', refreshOnReturn)
    return () => {
      document.removeEventListener('visibilitychange', refreshOnReturn)
      window.removeEventListener('focus', refreshOnReturn)
    }
  }, [layered, refresh])
  const toggleTheme = useCallback(() => setTheme((current) => current === 'dark' ? 'light' : 'dark'), [])
  const authorize = useCallback(() => {
    rememberFocus()
    setAuthOpen(true)
    setMenuOpen(false)
  }, [rememberFocus])
  const applyToken = useCallback((value: string) => {
    setSessionToken(value)
    setAuthRevision((previous) => previous + 1)
    setAuthOpen(false)
    if (value) notify('已连接 PMC 服务')
  }, [notify])
  const signOut = useCallback(() => {
    applyToken('')
    notify('已清除本标签页的 API 令牌')
  }, [applyToken, notify])

  useEffect(() => {
    window.addEventListener(authRequiredEvent, authorize)
    return () => window.removeEventListener(authRequiredEvent, authorize)
  }, [authorize])

  const showSearch = useCallback(() => {
    rememberFocus()
    setModal({ kind: 'search' })
    setMenuOpen(false)
  }, [rememberFocus])

  useEffect(() => {
    const keydown = (event: globalThis.KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k' && !authOpen && modal?.kind !== 'create') {
        event.preventDefault()
        showSearch()
      } else if (event.key === 'Escape' && layered) {
        event.preventDefault()
        close()
      }
    }
    window.addEventListener('keydown', keydown)
    return () => window.removeEventListener('keydown', keydown)
  }, [authOpen, close, layered, modal?.kind, showSearch])

  useEffect(() => {
    const phone = window.matchMedia('(max-width: 600px)')
    const sync = () => { if (!phone.matches) setMenuOpen(false) }
    phone.addEventListener('change', sync)
    return () => phone.removeEventListener('change', sync)
  }, [])

  const detailTab: DetailTab = route.detail?.tab ?? 'overview'
  const context = {
    navigate, open, close, notify, refresh, query: route.query, replaceQuery, theme, toggleTheme, detailTab, setDetailTab,
    authenticate: authorize, authorize, signOut, authenticated: hasSessionToken(), revision, authRevision,
  }

  const View = pages[route.page]
  const detail = route.detail
  const copyIDLabel = detail?.kind === 'work' ? '复制工作 ID' : detail?.kind === 'run' ? '复制 Run ID' : ''
  const DetailView = detail ? detailComponents[detail.kind] : null
  const Create = modal?.kind === 'create' ? createComponents[modal.entity] : null

  async function copyText(value: string, copied: string, unavailable: string) {
    try {
      await navigator.clipboard.writeText(value)
      notify(copied)
    } catch {
      notify(unavailable)
    }
  }

  return <AppContext.Provider value={context}>
    <div className="app" inert={blocked}>
      <aside id="sidebar" className={`sidebar ${menuOpen ? 'mobile-open' : ''}`} ref={setMenuPanel}
        aria-label={menuOpen ? '主导航菜单' : undefined} aria-modal={menuOpen ? true : undefined}
        role={menuOpen ? 'dialog' : undefined} tabIndex={-1}>
        <Sidebar page={route.page} navigate={navigate} onSearch={showSearch} theme={theme} toggleTheme={toggleTheme} />
      </aside>
      <main className="main" inert={menuOpen}>
        <Topbar page={route.page} onMenu={() => { rememberFocus(); setMenuOpen(true) }}
          onSearch={showSearch} onCreate={() => open('create', defaultCreate[route.page])} />
        <div id="content" className="content" tabIndex={-1} ref={contentRef}>
          <div className={route.page === 'overview' ? 'page overview-page' : 'page'}><View /></div>
        </div>
      </main>
    </div>
    {layered && <div className="overlay open" onClick={close} aria-hidden="true" />}
    {detail && DetailView && <aside className="drawer open" role="dialog" aria-modal="true"
      aria-label={details[detail.kind].title} aria-hidden={Boolean(modal || authOpen)}
      inert={Boolean(modal || authOpen)} ref={setDrawerPanel} tabIndex={-1}>
      <div className="drawer-top">
        <div className="row"><span className="small bold">{details[detail.kind].title}</span>
          {copyIDLabel ? <button className="link mono muted drawer-id-copy" type="button"
            aria-label={`${copyIDLabel} ${detail.id}`} title={copyIDLabel}
            onClick={() => void copyText(detail.id, `已${copyIDLabel}`, '可从详情标题手工复制 ID')}>
            {detail.id}<Icon name="copy" size="sm" />
          </button> : <span className="mono muted">{detail.id}</span>}</div>
        <div className="row">
          <button className="iconbtn" type="button" aria-label="复制详情链接" title="复制详情链接"
            onClick={() => void copyText(window.location.href, '已复制详情链接', '可从地址栏复制详情链接')}><Icon name="copy" size="sm" /></button>
          <button className="iconbtn" type="button" data-autofocus aria-label="关闭详情" onClick={close}><Icon name="x" /></button>
        </div>
      </div>
      {detail.kind === 'artifact'
        ? <DetailView key={detail.id} id={detail.id} />
        : <div className="drawer-main" key={detail.kind + ':' + detail.id}><DetailView id={detail.id} /></div>}
    </aside>}
    {modal?.kind === 'search' && <Search panelRef={setModalPanel} hidden={authOpen} onClose={close}
      onSelect={(result) => {
        setModal(undefined)
        navigateTo({ page: result.page, query: new URLSearchParams(), detail: result.detail })
      }} />}
    {modal?.kind === 'create' && Create && <Modal key={modal.entity} title={createTitles[modal.entity]} panelRef={setModalPanel}
      hidden={authOpen} onClose={close}><Create /></Modal>}
    {authOpen && <AuthPrompt panelRef={setAuthPanel} onClose={close} onAuthenticated={applyToken} />}
    <div className={`toast ${toast ? 'open' : ''}`} role="status" aria-atomic="true">{toast?.text}</div>
  </AppContext.Provider>
}

type NavigationCounts = {
  attentions: number
  work: number
  delivery: number | null
  delivery_coverage: string
}

function Sidebar({ page, navigate, onSearch, theme, toggleTheme }: {
  page: Page
  navigate(page: string): void
  onSearch(): void
  theme: Theme
  toggleTheme(): void
}) {
  const { data: counts } = useData('navigation-counts', (signal) => api<NavigationCounts>('/navigation/counts', { signal }))
  const badges = {
    overview: { count: counts?.attentions, description: '待处理决定', partial: false },
    work: { count: counts?.work, description: '开放工作', partial: false },
    delivery: { count: counts?.delivery, description: '我的开放产物（已同步）', partial: counts?.delivery_coverage !== 'confirmed' },
  }

  function button(item: typeof navItems[number]): ReactNode {
    const badge = item.page === 'overview' || item.page === 'work' || item.page === 'delivery' ? badges[item.page] : undefined
    const hint = badge && (badge.count == null ? `${badge.description}数量未知` :
      `${badge.description} ${badge.partial ? '至少 ' : ''}${badge.count} 项`)
    const count = badge?.count == null ? '—' : `${badge.count}${badge.partial ? '+' : ''}`
    return <button key={item.page} type="button" className={`nav-item ${page === item.page ? 'active' : ''}`}
      aria-current={page === item.page ? 'page' : undefined} aria-label={item.title}
      aria-description={hint} title={item.title} onClick={() => navigate(item.page)}>
      <Icon name={item.icon} /><span className="nav-label">{item.title}</span>
      {badge && <span className="count" title={hint} aria-hidden="true">{count}</span>}
    </button>
  }

  return <>
    <button type="button" aria-label="Mission Control 总览" className="brand" onClick={() => navigate('overview')}>
      <div className="logo"><Icon name="logo" /></div>
      <div className="brandtext"><div className="brand-name">Mission Control</div><div className="brand-sub">Personal workspace</div></div>
    </button>
    <button type="button" className="side-search" aria-label="全局搜索" onClick={onSearch}>
      <Icon name="search" size="sm" /><span className="search-label grow">搜索工作与产物</span><span className="key">⌘ K</span>
    </button>
    <nav aria-label="主导航" className="primary-nav">
      <div className="nav-group"><div className="nav-heading">工作空间</div>{workspaceNav.map(button)}</div>
      <div className="nav-group"><div className="nav-heading">自动化</div>{automaticNav.map(button)}{button(otherNav[1])}</div>
      <div className="side-bottom">{button(otherNav[0])}
        <div className="side-foot row">
          <div className="avatar" aria-hidden="true">P</div>
          <div className="grow"><div className="small bold">个人工作区</div></div>
          <button className="iconbtn" type="button" aria-label="切换主题" title="切换主题" aria-pressed={theme === 'dark'} onClick={toggleTheme}>
            <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
          </button>
        </div>
      </div>
    </nav>
  </>
}

function Topbar({ page, onMenu, onSearch, onCreate }: {
  page: Page
  onMenu(): void
  onSearch(): void
  onCreate(): void
}) {
  const { data, loading } = useData('shell-doctor', (signal) => api('/doctor', { signal }))
  const title = page === 'overview' ? '工作总览' : navItems.find((item) => item.page === page)?.title
  const date = new Intl.DateTimeFormat('zh-CN', { month: 'long', day: 'numeric', weekday: 'long' }).format(new Date())
  const status = data?.status === 'ok' ? 'PMC 服务已连接' : loading ? '正在连接 PMC' : 'PMC 服务待连接'
  const action = page === 'overview' || page === 'settings' || page === 'manager' ? '新建' : createTitles[defaultCreate[page]]

  return <header id="topbar" className="topbar">
    <div className="crumb">
      <button className="iconbtn mobile-menu" type="button" aria-label="打开导航" onClick={onMenu}><Icon name="menu" /></button>
      <span className="rootcrumb">个人工作区</span><span className="chev faint"><Icon name="chevron" size="sm" /></span>
      <span className="current">{title}</span>
      {page === 'overview' && <span className="header-date">{date}</span>}
    </div>
    <div className="top-actions">
      <span className="sync">{status}</span>
      <button className="iconbtn" type="button" aria-label="打开全局搜索" title="搜索（⌘/Ctrl + K）" onClick={onSearch}><Icon name="search" /></button>
      <button className="btn primary" type="button" aria-label={createTitles[defaultCreate[page]]} onClick={onCreate}><Icon name="plus" size="sm" /><span className="new-label">{action}</span></button>
    </div>
  </header>
}

const root = document.getElementById('root')
if (!root) throw new Error('PMC application root is missing')
createRoot(root).render(<App />)
