import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { api, useApp } from './shared'
import type { ExecutionReport, WorkNextStep } from './work-continuation'

export type WorkState = 'all' | 'running' | 'waiting' | 'queued' | 'reconcile' | 'other' | 'no_followup'
export type WorkRow = {
  id: string
  title: string
  mission_title: string
  state: Exclude<WorkState, 'all'>
  band?: 'human' | 'reported' | 'running' | 'scheduled' | ''
  reason: string
  continuation: string
  next_due_at: string
  created_at?: string
  execution_report?: ExecutionReport
  progress?: string
  last_run?: string
  foreign_run?: boolean
  run_error?: string
  blocked_reason?: string
  attention_question?: string
  next_step?: WorkNextStep
  merge_wait?: { kind: 'gitlab_mr' | 'gerrit_change'; title: string; count: number }
}

type WorkPage = {
  items: WorkRow[]
  counts: Record<WorkState | 'current', number>
  next_offset?: number
  order_version: string
}
type Position = { filter: WorkState; id: string; top: number; listTop?: number; focused: boolean; depth: number }
const batch = 24

function position(view: HTMLDivElement | null, filter: WorkState, depth: number): Position | null {
  if (!view || !view.scrollTop) return null
  const bounds = view.getBoundingClientRect()
  const top = bounds.top
  const content = view.closest('#content')?.getBoundingClientRect()
  const listTop = content && bounds.bottom > content.top && top < content.bottom ? top - content.top : undefined
  const active = document.activeElement
  const focused = active instanceof HTMLButtonElement && active.dataset.workId && view.contains(active) &&
    active.getBoundingClientRect().bottom > top && active.getBoundingClientRect().top < bounds.bottom
  const node = focused ? active : Array.from(view.querySelectorAll<HTMLElement>('[data-work-id]'))
    .find(row => row.getBoundingClientRect().bottom > top)
  return node ? { filter, id: node.dataset.workId!, top: node.getBoundingClientRect().top - top,
    listTop, focused: Boolean(focused), depth } : null
}

function readPage(filter: WorkState, offset: number, limit: number, signal: AbortSignal) {
  const query = new URLSearchParams({ state: filter === 'all' ? 'current' : filter, limit: String(limit), offset: String(offset) })
  return api<WorkPage>('/overview/desk?' + query, { signal })
}

// A changed membership invalidates offsets. Rebuild one consistent prefix before showing it.
async function readWindow(filter: WorkState, depth: number, anchor: string | undefined, signal: AbortSignal) {
  for (let attempt = 0; attempt < 3; attempt++) {
    let page = await readPage(filter, 0, Math.min(depth, 100), signal)
    const version = page.order_version
    const items = [...page.items]
    let found = !anchor || items.some(row => row.id === anchor)
    while (page.next_offset && (items.length < depth || !found)) {
      const offset = page.next_offset
      page = await readPage(filter, offset, Math.min(100, Math.max(batch, depth - items.length)), signal)
      if (version !== page.order_version) break
      if (page.next_offset && page.next_offset <= offset) throw new Error('工作列表分页没有前进')
      items.push(...page.items)
      found ||= page.items.some(row => row.id === anchor)
    }
    if (page.order_version === version) return { ...page, items }
  }
  throw new Error('当前工作顺序正在变化，请重试')
}

export function useDeskStream(filter: WorkState) {
  const { revision } = useApp()
  const viewport = useRef<HTMLDivElement>(null)
  const sentinel = useRef<HTMLDivElement>(null)
  const displayed = useRef<WorkPage | undefined>(undefined)
  const request = useRef<AbortController | null>(null)
  const saved = useRef<Position | null>(null)
  const restore = useRef<Position | null>(null)
  const [page, setPage] = useState<WorkPage>()
  const [error, setError] = useState('')

  const load = useCallback(async (append = false) => {
    if (request.current) return
    const controller = new AbortController()
    request.current = controller
    const previous = displayed.current
    const before = previous ? position(viewport.current, filter, previous.items.length) : saved.current
    try {
      let next: WorkPage | undefined
      if (append && previous?.next_offset) {
        const tail = await readPage(filter, previous.next_offset, batch, controller.signal)
        if (tail.order_version === previous.order_version) next = { ...tail, items: [...previous.items, ...tail.items] }
      }
      const depth = (previous?.items.length || before?.depth || batch) + (append ? batch : 0)
      next ??= await readWindow(filter, depth, before?.id, controller.signal)
      if (controller.signal.aborted) return
      restore.current = previous ? position(viewport.current, filter, previous.items.length) : saved.current
      displayed.current = next
      saved.current = null
      setPage(next)
      setError('')
    } catch (e) {
      if (!controller.signal.aborted) setError(e instanceof Error ? e.message : '读取失败')
    } finally {
      if (request.current === controller) request.current = null
    }
  }, [filter])

  useEffect(() => {
    const entry = window.history.state?.overviewWorkPosition
    if (!displayed.current && entry?.filter === filter && Number.isSafeInteger(entry.depth) && entry.depth > 0) saved.current = entry
    void load()
    const timer = window.setInterval(() => { if (document.visibilityState === 'visible') void load() }, 10000)
    return () => {
      clearInterval(timer)
      request.current?.abort()
      request.current = null
    }
  }, [filter, load, revision])

  useLayoutEffect(() => {
    const anchor = restore.current
    const view = viewport.current
    if (!anchor || !view) return
    restore.current = null
    const row = view.querySelector<HTMLElement>('[data-work-id="' + CSS.escape(anchor.id) + '"]')
    if (!row) return
    if (anchor.focused && document.activeElement === document.body) row.focus({ preventScroll: true })
    view.scrollTop += row.getBoundingClientRect().top - view.getBoundingClientRect().top - anchor.top
    const content = view.closest('#content')
    if (content && anchor.listTop !== undefined) {
      content.scrollTop += view.getBoundingClientRect().top - content.getBoundingClientRect().top - anchor.listTop
    }
  }, [page])

  useEffect(() => {
    const end = sentinel.current
    if (!end || !viewport.current) return
    const observer = new IntersectionObserver(([entry]) => {
      if (entry.isIntersecting) void load(true)
    }, { root: viewport.current, rootMargin: '0px 0px 48px' })
    observer.observe(end)
    return () => observer.disconnect()
  }, [page, error, load])

  useEffect(() => {
    const view = viewport.current
    if (!view) return
    const hash = location.hash
    let timer = 0
    const save = () => {
      if (location.hash !== hash || !displayed.current) return
      const anchor = position(view, filter, displayed.current.items.length)
      window.history.replaceState({ ...window.history.state, overviewWorkPosition: anchor }, '')
    }
    const onScroll = () => {
      clearTimeout(timer)
      timer = window.setTimeout(save, 120)
    }
    view.addEventListener('scroll', onScroll, { passive: true })
    window.addEventListener('pagehide', save)
    return () => {
      clearTimeout(timer)
      view.removeEventListener('scroll', onScroll)
      window.removeEventListener('pagehide', save)
    }
  }, [filter])

  return { page, error, viewport, sentinel, retry: () => { void load() } }
}
