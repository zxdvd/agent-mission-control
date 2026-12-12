import type { ProjectView } from '../web.ts'
import type { ComponentChildren } from 'preact'
import { useEffect, useRef } from 'preact/hooks'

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

export function Copy({ id, value = '' }: { id?: string; value?: string }) {
  const text = /^\[PMC-(review|check)-/.test(value)
    ? value.split('\n')[0].replace(/^\[PMC-(review|check)-[a-f0-9]+\] /, '')
    : value
  const parts = text.split(/(https?:\/\/[^\s<>"'）)\]，。；、]+)/g)
  return (
    <div class="copy" id={id}>
      {parts.map((part, i) =>
        i % 2 ? (
          <a key={i} href={part} target="_blank" rel="noreferrer">
            {part}
          </a>
        ) : (
          part
        )
      )}
    </div>
  )
}

export function RecentDeliveries({
  last,
  omitCurrent = false
}: {
  last: ProjectView['last']
  omitCurrent?: boolean
}) {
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
              <Copy key={i} value={text} />
            ))}
          </div>
          <small>
            {[entry.trigger === 'review' && '评审反馈', entry.trigger === 'check' && '到期复查', when(entry.time)]
              .filter(Boolean)
              .join(' · ')}
          </small>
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
