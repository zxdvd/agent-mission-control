import { Activity as DrawerActivity, useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import type { ComponentType, ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { Overview, AttentionDetail, UpdateDetail, AttentionCreate, UpdateCreate } from './Overview'
import { Delivery, ArtifactDetail, ArtifactCreate, VerificationDetail } from './Delivery'
import { Work, Missions, Plans, WorkDetail, MissionDetail, PlanDetail, WorkCreate, MissionCreate, PlanCreate } from './Planning'
import { Schedules, Activity, Settings, Manager, ManagerLauncher, ManagerSession, RunDetail, ScheduleDetail, ScheduleCreate, RunCreate } from './Operations'
import type { ManagerDetailKind } from './ManagerConversation'
import { createTitles, details, getPageCreateAction, isCreateKind, isDetailKind, isPage, navItems, otherNav, readRoute, routeHash, workspaceNav } from './navigation'
import type { CreateAction, CreateKind, Detail, DetailKind, DetailTab, Page, Route } from './navigation'
import { authRequiredEvent, connectWebSession, disconnectWebSession, getWebSession, subscribeWebSession } from './api'
import { AppContext, api, CreateActionButton, Icon, useData } from './shared'
import { WorkInstructionDrafts } from './WorkInstruction'
import type { Theme } from './shared'
import { AuthPrompt, Modal, Search } from './overlays'
import './styles.css'

const pages: Record<Exclude<Page, 'manager'>, ComponentType> = {
  overview: Overview,
  delivery: Delivery,
  work: Work,
  missions: Missions,
  plans: Plans,
  schedules: Schedules,
  activity: Activity,
  settings: Settings,
}

const detailComponents: Record<DetailKind, ComponentType<{ id: string; foreground: boolean }>> = {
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

type OpenModal = { kind: 'search'; text: string } | { kind: 'create'; entity: CreateKind }
type DrawerParent = { detail: Detail; title: string }
type AppRoute = Route & {
  // An empty array means this drawer was opened from a list in this tab.
  drawerParents?: DrawerParent[]
  createFromWorkspace?: boolean
  managerFromDrawer?: boolean
}

function readAppRoute(): AppRoute {
  const route = readRoute()
  const state = window.history.state
  return {
    ...route,
    drawerParents: route.detail && Array.isArray(state?.drawerParents) ? state.drawerParents : undefined,
    createFromWorkspace: Boolean(route.create && state?.createFromWorkspace === true),
    managerFromDrawer: route.page === 'manager' && state?.managerFromDrawer === true,
  }
}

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
    'button:not([disabled]), a[href], input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex]',
  )).filter((element) => element.tabIndex >= 0 && element.getClientRects().length > 0)
}

function canRestoreFocus(element: HTMLElement | null | undefined): element is HTMLElement {
  return Boolean(element?.isConnected && !element.closest('[inert]') && !element.matches(':disabled') && element.getClientRects().length > 0)
}

function useOverlayFocus(active: HTMLElement | null, enabled: boolean, focusKey: string, returnFocus: React.RefObject<HTMLElement | null>, trap: boolean) {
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
      if (!trap || event.key !== 'Tab' || event.defaultPrevented || !active) return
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
  }, [active, enabled, focusKey, trap])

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

const deskWidth = window.matchMedia('(min-width: 1100px)')
function subscribeDeskWidth(notify: () => void) {
  deskWidth.addEventListener('change', notify)
  return () => deskWidth.removeEventListener('change', notify)
}

function App() {
  const [route, setRoute] = useState(readAppRoute)
  const [theme, setTheme] = useState(startTheme)
  const [ephemeralModal, setModal] = useState<OpenModal>()
  const modal = ephemeralModal ?? (route.create ? { kind: 'create' as const, entity: route.create } : undefined)
  const [authOpen, setAuthOpen] = useState(false)
  const [connecting, setConnecting] = useState(false)
  const [signingOut, setSigningOut] = useState(false)
  const { authenticated, revision: authRevision } = useSyncExternalStore(subscribeWebSession, getWebSession)
  const [menuOpen, setMenuOpen] = useState(false)
  const [drawerPanel, setDrawerPanel] = useState<HTMLElement | null>(null)
  const [modalPanel, setModalPanel] = useState<HTMLDivElement | null>(null)
  const [authPanel, setAuthPanel] = useState<HTMLDivElement | null>(null)
  const [menuPanel, setMenuPanel] = useState<HTMLElement | null>(null)
  const [chatPanel, setChatPanel] = useState<HTMLElement | null>(null)
  const [chatStarted, setChatStarted] = useState(route.page === 'manager')
  const [chatOpen, setChatOpen] = useState(false)
  const [chatDetailKey, setChatDetailKey] = useState('')
  const [chatFocusDismissed, setChatFocusDismissed] = useState(false)
  const [toast, setToast] = useState<{ text: string; sequence: number }>()
  const [revision, setRevision] = useState(0)
  const contentRef = useRef<HTMLDivElement>(null)
  const returnFocus = useRef<HTMLElement>(null)
  const floatingLauncher = useRef<HTMLButtonElement>(null)
  const drawerLauncher = useRef<HTMLButtonElement>(null)
  const restoreLauncher = useRef(false)
  const lastWorkspace = useRef<Route>({ page: 'overview', query: new URLSearchParams() })
  const goingBack = useRef(false)

  const detailKey = route.detail ? `${route.detail.kind}:${route.detail.id}` : ''
  const chatAllowed = route.page !== 'manager' && !authOpen && !modal && !menuOpen
  const chatVisible = chatAllowed && chatOpen && (!detailKey || detailKey === chatDetailKey)
  const chatOverDrawer = chatVisible && Boolean(detailKey)
  const wide = useSyncExternalStore(subscribeDeskWidth, () => deskWidth.matches)
  const docked = wide && route.page === 'overview' && route.detail?.kind === 'work' && !route.drawerParents?.length
  const blocked = Boolean(authOpen || modal || chatOverDrawer || (route.detail && !docked))
  const layered = blocked || menuOpen || docked
  const panel = authOpen ? authPanel : modal ? modalPanel : chatOverDrawer ? chatPanel : route.detail ? drawerPanel : menuOpen ? menuPanel : null

  const rememberFocus = useCallback(() => {
    if (returnFocus.current === null && document.activeElement instanceof HTMLElement &&
        document.activeElement !== document.body) {
      returnFocus.current = document.activeElement
    }
  }, [])

  const focusKey = authOpen ? 'auth' : modal ? (modal.kind === 'create' ? modal.entity : modal.kind) :
    chatOverDrawer ? 'manager-chat' : detailKey || 'menu'
  useOverlayFocus(panel, layered, focusKey, returnFocus, blocked || menuOpen)

  useLayoutEffect(() => {
    if (chatPanel && !chatOverDrawer) {
      const target = chatPanel.querySelector<HTMLElement>('[data-autofocus]') ?? chatPanel
      target.focus({ preventScroll: true })
    }
  }, [chatPanel, chatOverDrawer])

  useEffect(() => {
    if (!restoreLauncher.current || chatVisible) return
    if (route.detail && (!drawerPanel || panel !== drawerPanel)) return
    restoreLauncher.current = false
    const launcher = route.detail ? drawerLauncher.current : floatingLauncher.current
    launcher?.focus({ preventScroll: true })
  }, [chatVisible, drawerPanel, panel, route.detail, route.page])

  useEffect(() => {
    if (route.page === 'manager') setChatStarted(true)
    else if (!route.create) {
      lastWorkspace.current = { page: route.page, query: route.query, detail: route.detail }
    }
  }, [route])

  useEffect(() => {
    const sync = () => {
      const next = readAppRoute()
      goingBack.current = false
      if (next.detail || next.create) rememberFocus()
      setRoute(next)
      setModal(undefined)
      setMenuOpen(false)
    }
    window.addEventListener('popstate', sync)
    window.addEventListener('hashchange', sync)
    return () => {
      window.removeEventListener('popstate', sync)
      window.removeEventListener('hashchange', sync)
    }
  }, [rememberFocus])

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

  const navigateTo = useCallback((next: AppRoute, replace = false) => {
    const hash = routeHash(next)
    if (hash !== window.location.hash) {
      const state = {
        drawerParents: next.drawerParents,
        createFromWorkspace: next.createFromWorkspace,
        managerFromDrawer: next.managerFromDrawer,
      }
      if (replace) window.history.replaceState(state, '', hash)
      else window.history.pushState(state, '', hash)
    }
    setRoute(next)
    setMenuOpen(false)
  }, [])

  useLayoutEffect(() => {
    if (route.page === 'manager' && !route.detail && route.query.get('panel') === 'feishu') {
      navigateTo({ page: 'settings', query: new URLSearchParams({ panel: 'feishu-pairing' }) }, true)
    }
  }, [navigateTo, route])

  const navigate = useCallback((page: string, query = new URLSearchParams()) => {
    setModal(undefined)
    navigateTo({
      page: isPage(page) ? page : 'overview',
      query: new URLSearchParams(query),
      managerFromDrawer: page === 'manager' && route.page !== 'manager' && Boolean(route.detail),
    })
  }, [navigateTo, route.detail, route.page])

  const goBack = useCallback(() => {
    if (goingBack.current) return
    goingBack.current = true
    window.history.back()
  }, [])

  const replaceQuery = useCallback((query: URLSearchParams) => {
    navigateTo({ ...route, query: new URLSearchParams(query) }, true)
  }, [navigateTo, route])

  const setDetailTab = useCallback((tab: DetailTab) => {
    if (route.detail) navigateTo({ ...route, detail: { ...route.detail, tab } }, true)
  }, [navigateTo, route])

  const open = useCallback((kind: string, id: string, tab?: DetailTab) => {
    if (kind === 'create' && isCreateKind(id)) {
      rememberFocus()
      if (route.detail) {
        setModal({ kind: 'create', entity: id })
      } else {
        setModal(undefined)
        navigateTo({ page: route.page, query: route.query, create: id, createFromWorkspace: true })
      }
      return
    }
    if (!isDetailKind(kind) || !id) return
    const fromCreate = Boolean(route.create || ephemeralModal?.kind === 'create')
    const current = fromCreate ? readRoute() : route
    // Late saves may refresh the data. Only the submitting form can open the created detail.
    if (fromCreate && (goingBack.current || !modalPanel?.isConnected || current.page !== route.page ||
        current.create !== route.create || current.detail?.kind !== route.detail?.kind || current.detail?.id !== route.detail?.id)) return
    rememberFocus()
    setModal(undefined)
    if (detailKey === `${kind}:${id}`) {
      if (tab) setDetailTab(tab)
      return
    }
    // History state belongs to this tab's navigation. Copied detail URLs remain standalone links.
    const drawerParents = route.create && !route.createFromWorkspace ? undefined : [...(route.drawerParents ?? [])]
    if (route.detail && drawerParents) {
      const title = drawerPanel?.querySelector('h1')?.textContent?.trim() || details[route.detail.kind].label
      drawerParents.push({ detail: route.detail, title })
    }
    navigateTo({ page: route.page, query: current.query, detail: { kind, id, tab }, drawerParents }, Boolean(route.create))
  }, [detailKey, drawerPanel, ephemeralModal?.kind, modalPanel, navigateTo, rememberFocus, route, setDetailTab])

  const showChat = useCallback((opener: HTMLButtonElement) => {
    opener.focus({ preventScroll: true })
    setChatStarted(true)
    setChatDetailKey(detailKey)
    setChatFocusDismissed(false)
    setChatOpen(true)
  }, [detailKey])

  const minimizeChat = useCallback(() => {
    restoreLauncher.current = true
    setChatOpen(false)
    setChatDetailKey('')
    if (route.page === 'manager') {
      if (route.managerFromDrawer) goBack()
      else navigateTo(lastWorkspace.current, true)
    }
  }, [goBack, navigateTo, route.managerFromDrawer, route.page])

  const showChatDetail = useCallback((kind: ManagerDetailKind, id: string, tab?: DetailTab) => {
    const target = `${kind}:${id}`
    if (detailKey === target) {
      setChatDetailKey('')
      if (tab) setDetailTab(tab)
      return
    }
    open(kind, id, tab)
  }, [detailKey, open, setDetailTab])

  const close = useCallback(() => {
    if (authOpen) {
      if (!connecting) setAuthOpen(false)
    }
    else if (ephemeralModal) setModal(undefined)
    else if (chatVisible) minimizeChat()
    else if (route.drawerParents || route.createFromWorkspace) goBack()
    else if (route.create || route.detail) navigateTo({ page: route.page, query: route.query }, true)
    else setMenuOpen(false)
  }, [authOpen, chatVisible, connecting, ephemeralModal, goBack, minimizeChat, navigateTo, route])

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
  const connect = useCallback(async (token: string) => {
    setConnecting(true)
    try {
      await connectWebSession(token)
      notify('已连接 PMC 服务')
    } finally {
      setConnecting(false)
    }
  }, [notify])
  const signOut = useCallback(async () => {
    if (signingOut) return
    setSigningOut(true)
    try {
      await disconnectWebSession()
      notify('已退出此站点的浏览器会话')
    } catch (error) {
      notify(error instanceof Error ? error.message : '退出登录失败')
    } finally {
      setSigningOut(false)
    }
  }, [notify, signingOut])

  useEffect(() => {
    window.addEventListener(authRequiredEvent, authorize)
    return () => window.removeEventListener(authRequiredEvent, authorize)
  }, [authorize])

  useEffect(() => {
    if (authenticated) setAuthOpen(false)
  }, [authenticated, authRevision])

  const search = useCallback((text: string) => {
    rememberFocus()
    setModal({ kind: 'search', text })
    setMenuOpen(false)
  }, [rememberFocus])
  const showSearch = useCallback(() => search(''), [search])

  useEffect(() => {
    const keydown = (event: globalThis.KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing) return
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k' && !authOpen && modal?.kind !== 'create') {
        event.preventDefault()
        showSearch()
      } else if (event.key === 'Escape' && (layered || chatVisible)) {
        event.preventDefault()
        close()
      }
    }
    window.addEventListener('keydown', keydown)
    return () => window.removeEventListener('keydown', keydown)
  }, [authOpen, chatVisible, close, layered, modal?.kind, showSearch])

  useEffect(() => {
    const phone = window.matchMedia('(max-width: 600px)')
    const sync = () => { if (!phone.matches) setMenuOpen(false) }
    phone.addEventListener('change', sync)
    return () => phone.removeEventListener('change', sync)
  }, [])

  const detailTab: DetailTab = route.detail?.tab ?? 'overview'
  const createAction = getPageCreateAction(route)
  // Selecting a sibling in the docked overview replaces the selection. Links
  // inside the detail still use open() and preserve their return stack.
  const openFromWorkspace: typeof open = (kind, id, tab) => {
    if (docked && kind === 'work' && !modal) {
      if (document.activeElement instanceof HTMLElement) returnFocus.current = document.activeElement
      navigateTo({ ...route, detail: { kind, id, tab } }, true)
    } else open(kind, id, tab)
  }
  const context = {
    navigate, open: openFromWorkspace, close, notify, refresh, query: route.query, replaceQuery, theme, setTheme, toggleTheme, search, detailTab, setDetailTab,
    authorize, signOut, signingOut, authenticated, revision, authRevision,
    overviewWorkID: docked ? route.detail?.id : undefined,
    pageCreate: createAction.placement === 'pageHeader' ? createAction : undefined,
  }

  const workChatID = route.page === 'manager' && route.query.get('detail_work_id')
  const View = route.page === 'manager' ? null : pages[route.page]
  const detail = route.detail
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
    <WorkInstructionDrafts>
    <ManagerSession enabled={!workChatID && (chatStarted || !View)} visible={!workChatID && (chatVisible || (!View && !layered))} watchUnread={!authOpen && !workChatID}>
    <div className={`app${route.page === 'overview' ? ' desk-shell' : ''}${docked ? ' desk-split' : ''}${chatAllowed && !detail ? ' with-manager-launcher' : ''}`} inert={blocked}>
      <aside id="sidebar" className={`sidebar ${menuOpen ? 'mobile-open' : ''}`} ref={setMenuPanel}
        aria-label={menuOpen ? '主导航菜单' : undefined} aria-modal={menuOpen ? true : undefined}
        role={menuOpen ? 'dialog' : undefined} tabIndex={-1}>
        <Sidebar page={route.page} navigate={navigate} onSearch={showSearch} theme={theme} toggleTheme={toggleTheme} />
      </aside>
      <main className="main" inert={menuOpen}>
        <Topbar page={route.page} onMenu={() => { rememberFocus(); setMenuOpen(true) }}
          onSearch={showSearch} createAction={createAction.placement === 'topbar' ? createAction : undefined} />
        <div id="content" className="content" tabIndex={-1} ref={contentRef}>
          <div className={route.page === 'overview' ? 'page overview-page' : 'page'}>
            {View ? <View /> : workChatID ? <ManagerSession key={`${authRevision}:${workChatID}`} workID={workChatID} enabled visible={!layered} watchUnread={false}>
              <Manager workID={workChatID} onOpenDetail={open} onMinimize={minimizeChat} />
            </ManagerSession> : <Manager onOpenDetail={open} onMinimize={minimizeChat} />}
          </div>
        </div>
      </main>
    </div>
    {(blocked || menuOpen) && <div className="overlay open" onClick={close} aria-hidden="true" />}
    {detail && [...(route.drawerParents ?? []), { detail }].map(({ detail }, index, stack) => {
      const active = index === stack.length - 1
      const parentTitle = route.drawerParents?.[index - 1]?.title
      const DetailView = detailComponents[detail.kind]
      const copyIDLabel = detail.kind === 'run' ? '复制 Run ID' : `复制${details[detail.kind].label} ID`
      const covered = Boolean(modal || authOpen || chatOverDrawer)
      const contents = <DetailView id={detail.id} foreground={active && !covered} />
      return <DrawerActivity key={`${index}:${detail.kind}:${detail.id}`} mode={active ? 'visible' : 'hidden'}>
        <AppContext.Provider value={{ ...context, open, detailTab: detail.tab ?? 'overview' }}>
          <aside className={`drawer open${docked ? ' desk-detail' : ''}${chatOverDrawer ? ' manager-chat-behind' : ''}`} role="dialog" aria-modal={docked ? undefined : true}
            aria-label={details[detail.kind].title} aria-hidden={covered} inert={covered} ref={active ? setDrawerPanel : undefined} tabIndex={-1}>
            <div className="drawer-top">
              <div className="row"><span className="small bold">{details[detail.kind].title}</span>
                {(detail.kind !== 'work' || detail.tab === 'history') && <button className="link muted drawer-id-copy" type="button" aria-label={copyIDLabel} title={copyIDLabel}
                  onClick={() => void copyText(detail.id, `已${copyIDLabel}`, '可从详情链接中复制 ID')}>
                  复制 ID<Icon name="copy" size="sm" />
                </button>}</div>
              <div className="row">
                {View && <ManagerLauncher drawer buttonRef={active ? drawerLauncher : null} onOpen={showChat} />}
                <button className="iconbtn" type="button" aria-label="复制详情链接" title="复制详情链接"
                  onClick={() => void copyText(window.location.href, '已复制详情链接', '可从地址栏复制详情链接')}><Icon name="copy" size="sm" /></button>
                <button className="iconbtn" type="button" data-autofocus aria-label="关闭详情" onClick={close}><Icon name="x" /></button>
              </div>
            </div>
            {parentTitle && <button className="link drawer-return" type="button" title={`返回 ${parentTitle}`} onClick={close}>
              <Icon name="arrow" size="sm" />返回 <span className="truncate">{parentTitle}</span>
            </button>}
            {detail.kind === 'artifact' || detail.kind === 'work' ? contents : <div className="drawer-main">{contents}</div>}
          </aside>
        </AppContext.Provider>
      </DrawerActivity>
    })}
    {chatAllowed && !detail && !chatVisible && <ManagerLauncher buttonRef={floatingLauncher} onOpen={showChat} />}
    {chatVisible && <section className={`manager-float${chatOverDrawer ? ' manager-float-over-drawer' : ''}`} role="dialog"
      aria-labelledby="manager-float-title" aria-modal={chatOverDrawer || undefined} ref={setChatPanel} tabIndex={-1}>
      <Manager floating onOpenDetail={showChatDetail} onMinimize={minimizeChat}
        focus={chatOverDrawer && !chatFocusDismissed && detail
          ? { kind: detail.kind, id: detail.id } : undefined} onRemoveFocus={() => setChatFocusDismissed(true)} />
    </section>}
    {modal?.kind === 'search' && <Search panelRef={setModalPanel} hidden={authOpen} initialText={modal.text} onClose={close}
      onSelect={(result) => {
        setModal(undefined)
        navigateTo({ page: result.page, query: new URLSearchParams(), detail: result.detail })
      }} />}
    {modal?.kind === 'create' && Create && <Modal key={modal.entity} title={createTitles[modal.entity]} panelRef={setModalPanel}
      hidden={authOpen} onClose={close}><Create /></Modal>}
    {authOpen && <AuthPrompt panelRef={setAuthPanel} busy={connecting} onClose={close} onConnect={connect} />}
    <div className={`toast ${toast ? 'open' : ''}`} role="status" aria-atomic="true">{toast?.text}</div>
    </ManagerSession>
    </WorkInstructionDrafts>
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
  navigate(page: string, query?: URLSearchParams): void
  onSearch(): void
  theme: Theme
  toggleTheme(): void
}) {
  const { data: counts } = useData('navigation-counts', (signal) => api<NavigationCounts>('/navigation/counts', { signal }))
  const badges = {
    overview: { count: counts?.attentions, description: '待回答问题', partial: false },
    delivery: { count: counts?.delivery, description: '我的开放产物', partial: counts?.delivery_coverage !== 'confirmed' },
  }

  function button(item: typeof navItems[number]): ReactNode {
    const badge = item.page === 'overview' || item.page === 'delivery' ? badges[item.page] : undefined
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

function Topbar({ page, onMenu, onSearch, createAction }: {
  page: Page
  onMenu(): void
  onSearch(): void
  createAction?: CreateAction
}) {
  const { data, loading } = useData('shell-doctor', (signal) => api('/doctor', { signal }))
  const title = page === 'overview' ? '工作总览' : navItems.find((item) => item.page === page)?.title
  const status = data?.status === 'ok' ? 'PMC 服务已连接' : loading ? '正在连接 PMC' : 'PMC 服务待连接'
  return <header id="topbar" className="topbar">
    <div className="crumb">
      <button className="iconbtn mobile-menu" type="button" aria-label="打开导航" onClick={onMenu}><Icon name="menu" /></button>
      <span className="rootcrumb">个人工作区</span><span className="chev faint"><Icon name="chevron" size="sm" /></span>
      <span className="current">{title}</span>
    </div>
    <div className="top-actions">
      <span className="sync">{status}</span>
      <button className="iconbtn topbar-search" type="button" aria-label="打开全局搜索" title="搜索（⌘/Ctrl + K）" onClick={onSearch}><Icon name="search" /></button>
      {createAction && <CreateActionButton action={createAction} />}
    </div>
  </header>
}

const root = document.getElementById('root')
if (!root) throw new Error('PMC application root is missing')
createRoot(root).render(<App />)
