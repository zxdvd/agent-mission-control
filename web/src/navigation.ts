export const workspaceNav = [
  { page: 'overview', title: '总览', icon: 'home' },
  { page: 'missions', title: '目标与项目', icon: 'target' },
  { page: 'delivery', title: '代码交付', icon: 'git' },
] as const

const secondaryPages = [
  { page: 'work', title: '工作事项', icon: 'list' },
  { page: 'plans', title: '滚动规划', icon: 'calendar' },
  { page: 'schedules', title: '定时接续', icon: 'clock' },
  { page: 'activity', title: '动态与执行', icon: 'activity' },
] as const

export const otherNav = [
  { page: 'settings', title: '设置', icon: 'settings' },
  { page: 'manager', title: 'Manager', icon: 'chat' },
] as const

export const navItems = [...workspaceNav, ...secondaryPages, ...otherNav]

export const details = {
  artifact: { title: '产物详情', label: '产物', icon: 'git', page: 'delivery' },
  verification: { title: '验证详情', label: '验证', icon: 'shield', page: 'delivery' },
  work: { title: '工作详情', label: '工作', icon: 'list', page: 'work' },
  mission: { title: '目标与项目详情', label: '项目或目标', icon: 'target', page: 'missions' },
  plan: { title: '规划详情', label: '规划', icon: 'calendar', page: 'plans' },
  attention: { title: '关注事项详情', label: '待处理决定', icon: 'alert', page: 'overview' },
  update: { title: '进展详情', label: '进展', icon: 'file', page: 'overview' },
  schedule: { title: '定时安排详情', label: '定时安排', icon: 'clock', page: 'schedules' },
  run: { title: '执行详情', label: '执行', icon: 'terminal', page: 'activity' },
} as const

export const createTitles = {
  artifact: '登记产物',
  work: '新建工作',
  mission: '新建项目',
  plan: '新建规划',
  attention: '新建关注事项',
  update: '补充进展',
  schedule: '新建定时安排',
  run: '派发执行',
} as const

export type Page = typeof navItems[number]['page']
export type DetailKind = keyof typeof details
export type CreateKind = keyof typeof createTitles
export type DetailTab = 'overview' | 'verification' | 'history'
export type Detail = { kind: DetailKind; id: string; tab?: DetailTab }
export type Route = { page: Page; query: URLSearchParams; detail?: Detail; create?: CreateKind }

export const activityTabs = [
  ['all', '全部动态'], ['results', '重要成果'], ['external', '外部事实'], ['operations', 'Manager 经营'],
  ['runs', '执行记录'], ['pending', '待执行'], ['diagnostics', '诊断'],
] as const

const activityTabAliases: Record<string, string> = { '成果': 'results', '外部事实': 'external', '经营': 'operations', updates: 'operations' }

export function readActivityView(query: URLSearchParams) {
  const requested = query.get('tab') || query.get('view') || 'all'
  const chosen = activityTabAliases[requested] ?? requested
  const tab = activityTabs.find(([value]) => value === chosen)?.[0] ?? 'all'
  return { tab, requested }
}

export type CreateAction = { kind: CreateKind; placement: 'topbar' | 'pageHeader'; label?: string }

const pageCreateActions: Record<Page, CreateAction | ((query: URLSearchParams) => CreateAction)> = {
  overview: { kind: 'work', placement: 'topbar', label: '新建' },
  delivery: { kind: 'artifact', placement: 'topbar' },
  work: { kind: 'work', placement: 'pageHeader' },
  missions: { kind: 'mission', placement: 'pageHeader' },
  plans: { kind: 'plan', placement: 'pageHeader', label: '新建计划' },
  schedules: { kind: 'schedule', placement: 'pageHeader', label: '新建安排' },
  activity: query => readActivityView(query).tab === 'runs'
    ? { kind: 'run', placement: 'pageHeader', label: '新建执行' }
    : { kind: 'run', placement: 'topbar' },
  settings: { kind: 'work', placement: 'topbar', label: '新建' },
  manager: { kind: 'work', placement: 'topbar', label: '新建' },
}

export function getPageCreateAction({ page, query }: Route): CreateAction {
  const action = pageCreateActions[page]
  return typeof action === 'function' ? action(query) : action
}

export function isPage(value: string): value is Page {
  return navItems.some(({ page }) => value === page)
}

export function isDetailKind(value: string): value is DetailKind {
  return Object.hasOwn(details, value)
}

export function isCreateKind(value: string): value is CreateKind {
  return Object.hasOwn(createTitles, value)
}

function decode(value: string | undefined): string {
  if (!value) return ''
  try {
    return decodeURIComponent(value)
  } catch {
    return ''
  }
}

function restorePreviewFilter(page: Page, filter: string, query: URLSearchParams) {
  function defaultParam(key: string, value: string) {
    if (value && !query.has(key)) query.set(key, value)
  }

  if (page === 'delivery') {
    const [scope, view] = filter.includes(':') ? filter.split(':', 2) : ['mine', filter]
    if (!query.has('audience') && !query.has('hidden') && ['mine', 'review', 'all', 'hidden'].includes(scope)) {
      defaultParam('scope', scope)
    }
    if (['all', 'ready', 'unrequested', 'pending', 'feedback', 'unconfirmed', 'merged', 'unknown', 'sync', 'rollback'].includes(view)) {
      defaultParam('view', view)
    }
    const filters: [string, string, Record<string, string>?][] = [
      ['repo', 'project'], ['mode', 'management_mode'], ['verify', 'verification', { stale: 'historical' }],
      ['mergeFilter', 'merge'], ['deployFilter', 'deployment', { deployed: 'confirmed', rollback: 'rolled_back' }],
      ['reviewFilter', 'review', { unrequested: 'not_requested', ready: 'approved', merged: 'unknown' }],
    ]
    for (const [from, to, aliases] of filters) {
      const value = query.get(from)
      if (value && value !== 'all' && !query.has(to)) {
        query.set(to, aliases && Object.hasOwn(aliases, value) ? aliases[value] : value)
        if (from === 'reviewFilter' && value === 'merged') defaultParam('merge', 'merged')
      }
      query.delete(from)
    }
    const platform = query.get('platform')
    if (platform) query.set('platform', platform.toLowerCase())
    if (query.get('sort') === 'recent') query.set('sort', 'observed')
  } else if (page === 'work') {
    const operation = filter === 'waiting' ? 'waiting' : filter.startsWith('op:') ? filter.slice(3) : ''
    if (['reconcile', 'queued', 'running', 'waiting', 'other'].includes(operation) && !query.has('status')) {
      defaultParam('operational', operation)
      defaultParam('status', 'open')
    } else if (['open', 'done', 'paused', 'backlog', 'cancelled'].includes(filter) && !query.has('operational')) {
      defaultParam('status', filter)
    }
  } else if (page === 'plans' && ['week', 'month', 'half'].includes(filter)) {
    defaultParam('period', filter)
  } else if (page === 'activity' && !query.has('view')) {
    if (['all', '成果', '外部事实', '经营', 'runs', 'pending', 'diagnostics'].includes(filter)) defaultParam('tab', filter)
  }
}

export function readRoute(hash = window.location.hash): Route {
  const location = hash.replace(/^#\/?/, '')
  const queryIndex = location.indexOf('?')
  const path = queryIndex === -1 ? location : location.slice(0, queryIndex)
  const query = new URLSearchParams(queryIndex === -1 ? '' : location.slice(queryIndex + 1))
  const [pageName, secondSegment, thirdSegment, extraSegment] = path.split('/')
  const page = isPage(pageName) ? pageName : 'overview'

  let kind = decode(secondSegment)
  let id = decode(thirdSegment)
  if (pageName === 'work' && thirdSegment === undefined && /^W_[0-9a-f]{16}$/.test(kind)) {
    id = kind
    kind = 'work'
  } else if (kind && kind !== 'create' && !isDetailKind(kind)) {
    restorePreviewFilter(page, kind, query)
    if (id.includes(':')) {
      const delimiter = id.indexOf(':')
      kind = id.slice(0, delimiter)
      id = id.slice(delimiter + 1)
    }
  }
  const detailTab = query.get('detailTab')
  const tab = detailTab === 'verification' || detailTab === 'history' ? detailTab : undefined
  query.delete('detailTab')
  const validWorkPath = kind !== 'work' || (extraSegment === undefined && !id.includes('/'))
  const detail: Detail | undefined = validWorkPath && isDetailKind(kind) && id ? { kind, id, tab } : undefined
  const create = kind === 'create' && isCreateKind(id) ? id : undefined
  return { page, query, detail, create }
}

export function routeHash(route: Route): string {
  let hash = '#/' + route.page
  if (route.detail) hash += '/' + route.detail.kind + '/' + encodeURIComponent(route.detail.id)
  else if (route.create) hash += '/create/' + route.create
  const query = new URLSearchParams(route.query)
  if (route.detail?.tab && route.detail.tab !== 'overview') query.set('detailTab', route.detail.tab)
  const queryString = query.toString()
  return queryString ? hash + '?' + queryString : hash
}
