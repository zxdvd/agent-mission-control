import { useCallback } from 'react'
import { Icon, useApp } from './shared'
import { ErrorNote, Tag } from './operations-ui'
import { createTitles, details, isCreateKind, isDetailKind, isPage, navItems, routeHash } from './navigation'
import type { DetailKind, DetailTab } from './navigation'

type ActionReference = { kind: string; id: string; label?: string }

export type BrowserAction =
  | { kind: 'navigate'; page: string; query?: Record<string, string> }
  | { kind: 'search'; text?: string }
  | { kind: 'theme'; theme: string }
  | { kind: 'refresh' }
  | { kind: 'create'; form: string }
  | { kind: 'detail'; ref: ActionReference; tab?: DetailTab }
  | { kind: 'copy_reference'; ref: ActionReference; format: 'id' | 'link'; tab?: DetailTab }

export type ManagerAction = {
  name: string
  status: 'confirmation_required' | 'completed' | 'rejected' | 'handoff' | 'unknown'
  form?: 'api-token' | 'scm-settings' | 'feishu-settings' | 'feishu-pairing'
  assignments?: { label: string; message: string; settled_summary?: string; work_id?: string; run_id?: string; blocking_run_id?: string }[]
  refs?: ActionReference[]
  confirmation_pending?: boolean
  ui?: BrowserAction
}

const actionStatus: Record<ManagerAction['status'], [string, string]> = {
  confirmation_required: ['需确认', 'amber'],
  completed: ['已处理', 'green'],
  rejected: ['未执行', 'amber'],
  handoff: ['在网页继续', ''],
  unknown: ['结果待核对', 'amber'],
}

function ActionForm({ form }: { form: ManagerAction['form'] }) {
  const { authorize, navigate } = useApp()
  switch (form) {
    case 'api-token': return <button className="btn small" type="button" onClick={authorize}>打开安全令牌表单 <Icon name="chevron" size={13} /></button>
    case 'scm-settings': return <button className="btn small" type="button"
      onClick={() => navigate('settings', new URLSearchParams({ panel: 'scm', edit: '1' }))}>打开 SCM 配置 <Icon name="chevron" size={13} /></button>
    case 'feishu-settings': return <button className="btn small" type="button"
      onClick={() => navigate('settings', new URLSearchParams({ panel: 'feishu', edit: '1' }))}>打开飞书配置 <Icon name="chevron" size={13} /></button>
    case 'feishu-pairing': return <button className="btn small" type="button"
      onClick={() => navigate('settings', new URLSearchParams({ panel: 'feishu-pairing' }))}>打开飞书配对表单 <Icon name="chevron" size={13} /></button>
  }
  return null
}

function referenceDetail(ref: ActionReference | undefined) {
  if (!ref?.id) return
  const kind = ref.kind === 'project' ? 'mission' : ref.kind
  if (isDetailKind(kind)) return { kind, id: ref.id }
}

function browserActionLabel(action: BrowserAction) {
  switch (action.kind) {
    case 'navigate': {
      const page = navItems.find(item => item.page === action.page)
      return page && `打开${page.title}`
    }
    case 'search': return '打开全局搜索'
    case 'theme': return action.theme === 'dark' ? '切换深色主题' : action.theme === 'light' ? '切换浅色主题' : action.theme === 'toggle' ? '切换主题' : ''
    case 'refresh': return '刷新当前页面'
    case 'create': return isCreateKind(action.form) ? `打开${createTitles[action.form]}表单` : ''
    case 'detail': {
      const detail = referenceDetail(action.ref)
      return detail && `查看${action.ref.label || details[detail.kind].label}`
    }
    case 'copy_reference': return referenceDetail(action.ref) && (action.format === 'link' ? '复制详情链接' : '复制记录 ID')
  }
}

export function useBrowserAction(onOpenDetail: (kind: DetailKind, id: string, tab?: DetailTab) => void) {
  const { navigate, open, search, setTheme, toggleTheme, refresh, notify } = useApp()
  return useCallback((action: BrowserAction) => {
    switch (action.kind) {
      case 'navigate':
        if (isPage(action.page)) navigate(action.page, new URLSearchParams(action.query))
        break
      case 'search': search(action.text ?? ''); break
      case 'theme':
        if (action.theme === 'dark' || action.theme === 'light') setTheme(action.theme)
        else if (action.theme === 'toggle') toggleTheme()
        break
      case 'refresh': refresh(); break
      case 'create':
        if (isCreateKind(action.form)) open('create', action.form)
        break
      case 'detail': {
        const detail = referenceDetail(action.ref)
        if (detail) onOpenDetail(detail.kind, detail.id, action.tab)
        break
      }
      case 'copy_reference': {
        const detail = referenceDetail(action.ref)
        if (!detail) break
        const copy = async () => {
          const link = routeHash({ page: details[detail.kind].page, query: new URLSearchParams(), detail: { ...detail, tab: action.tab } })
          try {
            await navigator.clipboard.writeText(action.format === 'link' ? new URL(link, location.href).href : detail.id)
            notify(action.format === 'link' ? '已复制详情链接' : '已复制记录 ID')
          } catch {
            notify('无法访问剪贴板。可打开详情后手工复制。')
          }
        }
        void copy()
      }
    }
  }, [navigate, notify, onOpenDetail, open, refresh, search, setTheme, toggleTheme])
}

export function ManagerActionReceipt({ action, confirming, error, onConfirm, onOpenDetail, applyBrowserAction }: {
  action: ManagerAction; confirming?: boolean; error?: string
  onConfirm?: () => void; onOpenDetail(kind: DetailKind, id: string): void
  applyBrowserAction(action: BrowserAction): void
}) {
  const [label, tone] = action.ui ? actionStatus.handoff : action.status === 'confirmation_required' && !action.confirmation_pending
    ? ['预览已结束', ''] : actionStatus[action.status] ?? actionStatus.unknown
  const browserAction = action.ui
  const browserButton = browserAction && browserActionLabel(browserAction)
  return <section className="panel manager-task" aria-label="操作回执">
    <div className="row operations-targets">
      <Tag tone={tone}>{label}</Tag>
      {action.status === 'handoff' && <ActionForm form={action.form} />}
      {browserAction && browserButton && <button className="btn small" type="button"
        onClick={() => applyBrowserAction(browserAction)}>{browserButton}<Icon name="chevron" size={13} /></button>}
      {action.status === 'confirmation_required' && action.confirmation_pending &&
        <button className="btn small primary" type="button" disabled={!onConfirm || confirming} onClick={onConfirm}>
          {confirming ? '正在确认…' : '确认执行'}
        </button>}
    </div>
    {action.assignments?.length ? <details open={action.name === 'delegate_work'}>
      <summary>查看逐项派工回执</summary>
      <ul>{action.assignments.map((item, index) => <li key={index}>
        <strong>{item.label}</strong> {item.settled_summary ? <>已交付 · {item.settled_summary}</> : item.message}
        <div className="row operations-targets">
          {item.work_id && <button className="btn small" type="button" onClick={() => onOpenDetail('work', item.work_id!)}>查看原卡</button>}
          {item.run_id && <button className="btn small" type="button" onClick={() => onOpenDetail('run', item.run_id!)}>查看受理执行</button>}
          {item.blocking_run_id && <button className="btn small" type="button" onClick={() => onOpenDetail('run', item.blocking_run_id!)}>查看已有执行</button>}
        </div>
      </li>)}</ul>
    </details> : null}
    {error && <ErrorNote>{error}</ErrorNote>}
    <ManagerReferenceLinks refs={action.refs} onOpenDetail={onOpenDetail} />
  </section>
}

export function ManagerReferenceLinks({ refs, onOpenDetail }: {
  refs?: ActionReference[]; onOpenDetail(kind: DetailKind, id: string): void
}) {
  if (!refs?.length) return null
  return <div className="row operations-targets">
    {refs.flatMap(ref => {
      const detail = referenceDetail(ref)
      return detail ? [<button className="btn small" type="button" key={`${detail.kind}:${detail.id}`}
        onClick={() => onOpenDetail(detail.kind, detail.id)}>{ref.label || details[detail.kind].label + ' ' + detail.id}<Icon name="chevron" size={13} /></button>] : []
    })}
  </div>
}
