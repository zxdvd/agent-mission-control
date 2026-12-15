import {markdown} from './markdown'
import type { HistoryPage, ProjectView } from '../web.ts'
import type { ToolEvidence } from '../clues.ts'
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

export function Copy({ id, value = '', reviews, origin, rich=false }: {
  id?: string; value?: string; rich?:boolean; reviews?: ProjectView['reviews']; origin?: Origin
}) {
  const [opened, setOpened] = useState<{ origin: Origin; name: string }>()
  const text = /^\[PMC-(review|check|job|note|work)-/.test(value)
    ? value.split('\n')[0].replace(/^\[PMC-(review|check|job|note|work)-[a-f0-9]+\] /, '')
    : value
  function linkLabel(url: string) {
    const title = reviews?.find(w => w.uri === url)?.title
    return title && !reviews?.some(w => w.title === title && w.uri !== url) ? title : url
  }
  const inline=(value:string)=>references(value).map((part, i) =>
          typeof part === 'string' ? part : part.url !== undefined ? (
            <a key={i} href={part.url} target="_blank" rel="noreferrer" title={part.url}>
              {part.label || linkLabel(part.url)}
            </a>
          ) : origin ? (
            <button key={i} class="file-link" onClick={() => setOpened({ origin, name: part.file })} title={part.file}>{part.label}</button>
          ) : part.raw
        )
  return (
    <>
      <div class={rich?'copy prose':'copy'} id={id}>
        {rich?markdown(text,inline):inline(text)}
      </div>
      {opened && <Evidence {...opened} close={() => setOpened(undefined)} />}
    </>
  )
}

type Hit = HistoryPage['hits'][number]

export function Reply({ row }: { row: Hit }) {
  return (
    <>
      <Copy rich value={row.reply || row.text} origin={row} />
      {row.request && <div class="prompt"><small>当时的输入</small><Copy value={row.request} /></div>}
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

export function ToolClues({clues=[],unavailable=[]}:Partial<ToolEvidence>) {
  if(!clues.length&&!unavailable.length)return null
  return <section class="tool-clues">
    {!!clues.length&&<>
      <strong>工具线索 · {clues.length}</strong>
      <p class="meta">查询和当时的读数不能证明谁负责或已经交付。仅编号命中还需核对平台和仓库。</p>
      {clues.map((hit,i)=><div class="clue" key={hit.source+hit.turn+i}>
        <small>{hit.name} · {hit.part} · {hit.match} · {when(hit.time)}</small>
        <div class="copy">{hit.excerpt}</div>
        {hit.answer&&<p class="meta">同轮回复 · {hit.answer}</p>}
        <div class="row">
          <Original id={hit.project} turn={hit.turn} label="核对当时的问答"/>
          <ThreadLink thread={hit.source}/>
        </div>
      </div>)}
    </>}
    {!!unavailable.length&&<small>部分会话缺少可读的本机工具记录 · {unavailable.join('、')}</small>}
  </section>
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
  const [first, ...older] = omitCurrent && last.delivery.turn === last.turn
    ? last.earlierDeliveries
    : [last.delivery, ...last.earlierDeliveries]
  if (!first) return null
  const row = (entry: typeof first) => {
    const recovery = project.recovery
    const source = turnSource(entry, entry.turn === recovery?.startedTurn ? recovery.source : undefined)
    return (
      <div class="delivery" key={entry.turn}>
        <div class="row">
          <strong>{entry.turn === last.turn ? '本轮交付' : '此前交付'}</strong>
          <small>{[source, when(entry.time)].filter(Boolean).join(' · ')}</small>
        </div>
        {entry.items.map((text, i) => (
          <Copy key={i} value={text} reviews={reviews} origin={{ source: id, turn: entry.turn }} />
        ))}
        <Original id={id} turn={entry.turn} />
      </div>
    )
  }
  return (
    <div class={first.turn === last.turn ? 'outcome' : 'outcome previous'}>
      {row(first)}
      {older.length > 0 && (
        <details class="older">
          <summary>更早 {older.length} 轮交付</summary>
          {older.map(row)}
        </details>
      )}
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
