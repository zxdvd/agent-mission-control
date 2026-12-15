import { workspaceFetch as fetch } from './access'
import { useEffect, useRef, useState } from 'preact/hooks'
import type { ProjectView, HistoryPage, ReviewOption } from '../web.ts'

// 内网 HTTP 下浏览器不提供 randomUUID 和 subtle。请求号仍用系统随机数，
// 本地索引仅负责找回原请求号，服务端另行核对完整命令。
const requestId=()=>Array.from(crypto.getRandomValues(new Uint8Array(16)),b=>b.toString(16).padStart(2,'0')).join('')
async function commandKey(command:object){
  const bytes=new TextEncoder().encode(JSON.stringify(command))
  if(crypto.subtle)return 'pmc:'+Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes))).join('.')
  return 'pmc:'+bytes.length+':'+bytes.reduce((h,b)=>Math.imul(h^b,16777619),2166136261)
}

type Action =
  | { action: 'manager' }
  | { action: 'ask' | 'close'; task:string; work?:string; ids?:string[] }
  | { action: 'retire'; marker: string; verified: boolean }
  | { action: 'dismiss'; topic: string; turn: string }
  | { action: 'bind'; name: string; device?: string }
  | { action: 'scope'; uri: string; afterMerge: string|null; reason: string; version: number }
  | { action: 'decide'; topic: string; reason: string }
  | { action: 'report'; title: string; text: string; version?: string }
  | { action: 'resume'; status: 'active' | 'paused'; turn: string }
  | { action: 'remove' | 'pause' | 'check' }
  | { action: 'message' | 'start'; task: string; turn: string }
  | { action: 'steer'; task: string; turnId: string }
  | { action: 'handoff'; task: string; turn: string }
  | { action: 'approve'; request: string | number; accept: boolean }
  | { action: 'watch'; reviews: string[]; followCI: boolean; afterMerge: string }
  | { action: 'unwatch'; review: string }
  | { action: 'dismissReviewRequest'; uri: string }

type Command = Action & { id: string }
export type Run = (cmd: Command, onError?: (message: string) => void) => Promise<boolean>

async function request<T>(path: string, body?: object): Promise<T> {
  const response = await fetch(
    path,
    body
      ? {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body)
        }
      : {}
  )
  const data = await response.json()
  if (!response.ok) throw Error(data.error || '请求失败')
  return data
}

export type ReviewInbox = Awaited<ReturnType<typeof import('../review-source.ts').reviewInbox>>
export type ReviewChoices = {items:ReviewOption[];warnings:string[]}
export type Sources = ReturnType<typeof import('../inventory.ts').sourceSettings>

export const api = {
  receipt: (key:string) => request<{receipt:{state:string}}>('/workspace?receipt='+encodeURIComponent(key)),
  workspace: () => request<{devices:string[]}>('/workspace'),
  changes: (body?:object) => request<import('../changes.ts').ChangeView>('/changes',body),
  priorReplies: (id:string) => request<import('../changes.ts').ReviewHistory>('/changes?evidence='+encodeURIComponent(id)),
  inbox: () => request<ReviewInbox>('/reviews?inbox'),
  sources: () => request<Sources>('/sources'),
  queue: (id: string) => request<{ busy: boolean; empty?: boolean }>('/api?queue=' + encodeURIComponent(id)),
  history: (params: URLSearchParams) => request<HistoryPage>('/history?' + params),
  earlier: (id:string, before:string) =>
    request<NonNullable<ProjectView['last']>['recent']>('/history?' + new URLSearchParams({ id, before })),
  evidence: (source: string, turn: string, name: string) =>
    request<Awaited<ReturnType<typeof import('../evidence.ts').evidence>>>(
      '/evidence?' + new URLSearchParams({ source, turn, name })
    ),
  reviews: () => request<ReviewChoices>('/reviews')
}

export function useProjects(select: (id: string) => void) {
  const [projects, setProjects] = useState<ProjectView[]>([])
  const [error, setError] = useState('')
  const [offline, setOffline] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const writing = useRef(false)
  const revision = useRef(0)

  useEffect(() => {
    let reading = false
    let disposed = false
    async function refresh() {
      if (writing.current || reading || document.hidden) return
      reading = true
      const version = revision.current
      try {
        const rows = await request<ProjectView[]>('/api')
        if (disposed || version !== revision.current) return
        setOffline(false)
        setLoaded(true)
        setProjects(rows)
      } catch {
        if (!disposed && version === revision.current) setOffline(true)
      } finally {
        reading = false
      }
    }
    refresh()
    const timer = setInterval(refresh, 3000)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      disposed = true
      clearInterval(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [])

  const run: Run = async (cmd, onError = setError) => {
    if (offline) {
      onError('工作区服务未连接，操作未发出。')
      return false
    }
    if (writing.current) {
      onError('正在提交上一项操作，请稍后再试。')
      return false
    }
    writing.current = true
    try {
      if (['start','message','steer'].includes(cmd.action)) {
        // 网络中断后只查这次意图。只有已确认没发出的操作，才允许用户用新请求再次提交。
        const key=await commandKey(cmd)
        let request=sessionStorage.getItem(key)
        if(request && (await api.receipt(request)).receipt.state==='未执行')request=null
        request ||= requestId()
        sessionStorage.setItem(key,request)
        cmd=Object.assign({},cmd,{request,entry:'web'})
      } else if (['scope','decide','report'].includes(cmd.action)) {
        cmd=Object.assign({},cmd,{request:requestId(),entry:'web'})
      }
    } catch (e) {
      writing.current=false
      onError('未能核实请求，未再次提交。'+(e as Error).message)
      return false
    }
    revision.current++
    try {
      const desk=['manager','ask','close'].includes(cmd.action)
      if(desk){
        const key=await commandKey(cmd)
        const token=sessionStorage.getItem(key)||requestId()
        sessionStorage.setItem(key,token)
        await request('/workspace',{...cmd,request:token})
        sessionStorage.removeItem(key)
      }
      const rows = await request<ProjectView[]>('/api',desk?undefined:cmd)
      setProjects(rows)
      setLoaded(true)
      setOffline(false)
      setError('')
      if (cmd.action === 'bind')
        select(
          cmd.id
            .trim()
            .replace(/^codex:\/\/threads\//i, '')
            .replace(/\/$/, '')
            .toLowerCase()
        )
      if (location.hash === '#' + cmd.id) {
        if (cmd.action === 'remove') select('')
        if (cmd.action === 'handoff') select(rows.find((p) => p.past?.at(-1) === cmd.id)?.id || '')
      }
      return true
    } catch (e) {
      onError((e as Error).message)
      return false
    } finally {
      writing.current = false
    }
  }
  return { projects, run, loaded, offline, error }
}
