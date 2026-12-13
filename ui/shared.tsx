import type { HistoryPage, ProjectView } from '../web.ts'
import type { ComponentChildren } from 'preact'
import { useEffect, useRef, useState } from 'preact/hooks'
import { api } from './client'
import { turnSource } from './model'
import { references } from '../references.ts'

export const when = (time?: string | number) =>
  time ? new Date(time).toLocaleString('zh-CN', { hour12: false }) : ''

export function ThreadLink({
  thread,
  id,
  children
}: {
  thread: string
  id?: string
  children?: ComponentChildren
}) {
  return (
    <a id={id} href={'codex://threads/' + thread}>
      {children || '打开原会话 ↗'}
    </a>
  )
}

type Origin = { source: string; turn: string }

function shortenVersions(text: string) {
  return text.split(/\b([a-f0-9]{40}|[a-f0-9]{64})\b/gi).map((part, i) =>
    i % 2 ? <abbr key={i} title={part}>{part.slice(0, 10)}</abbr> : part
  )
}

function Evidence({ origin, name, close }: { origin: Origin; name: string; close: () => void }) {
  const [file, setFile] = useState<Awaited<ReturnType<typeof api.evidence>>>()
  const [error, setError] = useState('')
  useEffect(() => {
    api.evidence(origin.source, origin.turn, name).then(setFile, e => setError(e.message))
  }, [origin.source, origin.turn, name])
  return (
    <Modal id="evidence" title={name} close={close}>
      {!file ? <p role="status">{error || '读取中…'}</p> : (
        <>
          <p>当前文件 · 修改于 {when(file.modified)}</p>
          <small>{file.path}</small>
          <p class="meta">
            {file.modified > Date.parse(file.replied) ? '回复后有修改，不能用它确认当时的结果。' : '原回复未保存文件快照。'}
            {file.replied && ' 回复于 ' + when(file.replied)}
          </p>
          <pre>{file.text}</pre>
        </>
      )}
    </Modal>
  )
}

export function Copy({ id, value = '', reviews, origin, compact }: {
  id?: string; value?: string; reviews?: ProjectView['reviews']; origin?: Origin; compact?: boolean
}) {
  const [opened, setOpened] = useState<{ origin: Origin; name: string }>()
  const text = /^\[PMC-(review|check)-/.test(value)
    ? value.split('\n')[0].replace(/^\[PMC-(review|check)-[a-f0-9]+\] /, '')
    : value
  function linkLabel(url: string) {
    const title = reviews?.find(w => w.uri === url)?.title
    return title && !reviews?.some(w => w.title === title && w.uri !== url) ? title : url
  }
  const parts = references(text)
  return (
    <>
      <div class="copy" id={id}>
        {parts.map((part, i) =>
          !(i % 2) ? (compact ? shortenVersions(part) : part) : /^https?:/.test(part) ? (
            <a key={i} href={part} target="_blank" rel="noreferrer" title={part}>
              {linkLabel(part)}
            </a>
          ) : origin ? (
            <button key={i} class="file-link" onClick={() => setOpened({ origin, name: part })} title="查看当前文件">{part}</button>
          ) : part
        )}
      </div>
      {opened && <Evidence {...opened} close={() => setOpened(undefined)} />}
    </>
  )
}

type Hit = HistoryPage['hits'][number]

export function Reply({ row }: { row: Hit }) {
  return (
    <>
      <Copy value={row.reply || row.text} origin={row} />
      {row.request && <div class="prompt"><small>当时的输入</small><Copy value={row.request} compact={row.trigger === 'review'} /></div>}
    </>
  )
}

// 原文仅在展开时读取。按项目和回合查找，不能误用后续回复。
export function Original({ id, turn, label = '查看本轮原文' }: { id: string; turn: string; label?: string }) {
  const [source, setSource] = useState<Hit>()
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  async function load() {
    if (loading || source) return
    setLoading(true)
    setError('')
    try {
      const page = await api.history(new URLSearchParams({ id, turn, kind: 'replies' }))
      const row = page.hits[0]
      if (page.total !== 1 || row?.turn !== turn) setError('未能定位这一轮原文，请核对原会话。')
      else setSource(row)
    } catch {
      setError('读取失败，重新展开可重试。')
    } finally {
      setLoading(false)
    }
  }
  return (
    <details class="original" onToggle={event => { if (event.currentTarget.open) void load() }}>
      <summary>{label}</summary>
      <small>{source ? [turnSource(source, source.recoveredBy), when(source.time)].filter(Boolean).join(' · ') : error || '读取中…'}</small>
      {source && <Reply row={source} />}
    </details>
  )
}

export function RecentDeliveries({
  project,
  omitCurrent = false
}: {
  project: ProjectView
  omitCurrent?: boolean
}) {
  const { id, last, reviews } = project
  if (!last?.delivery) return null
  const entries = omitCurrent && last.delivery.turn === last.turn
    ? last.earlierDeliveries
    : [last.delivery, ...last.earlierDeliveries]
  if (!entries.length) return null
  return (
    <div class="outcome">
      <strong>{omitCurrent ? '此前交付' : '最近交付'}</strong>
      {entries.map((entry) => (
        <div class="delivery" key={entry.turn}>
          <div>
            {entry.items.map((text, i) => (
              <Copy key={i} value={text} reviews={reviews} origin={{ source: id, turn: entry.turn }} />
            ))}
          </div>
          <small>
            {[entry.trigger === 'review' && '评审反馈', entry.trigger === 'check' && '到期复查', when(entry.time)]
              .filter(Boolean)
              .join(' · ')}
          </small>
          <Original id={id} turn={entry.turn} />
        </div>
      ))}
    </div>
  )
}

export function Modal({
  id,
  title,
  close,
  children
}: {
  id: string
  title: string
  close: () => void
  children: ComponentChildren
}) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    ref.current?.showModal()
  }, [])
  return (
    <dialog id={id} ref={ref} onCancel={close} aria-label={title}>
      <div class="row">
        <h2>{title}</h2>
        <button id={id === 'search' ? 'close' : 'dismiss'} onClick={close}>
          关闭
        </button>
      </div>
      {children}
    </dialog>
  )
}
