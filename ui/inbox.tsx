import { useEffect, useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import { api, type ReviewInbox } from './client'
import { when } from './shared'

type Inbox = NonNullable<ReviewInbox>
type Props = { projects: ProjectView[]; select: (id: string) => void }

export function ReviewActions({ projects, select }: Props) {
  const [inbox, setInbox] = useState<ReviewInbox>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function refresh() {
    setBusy(true)
    setError('')
    try {
      setInbox(await api.inbox())
    } catch {
      setInbox(undefined)
      setError('无法刷新评审，请检查工作区连接。')
    } finally {
      setBusy(false)
    }
  }
  useEffect(() => { void refresh() }, [])
  useEffect(() => {
    if (!inbox || busy) return
    const { readAt } = inbox
    function onReturn() {
      if (!document.hidden && Date.now() - readAt > 60_000) void refresh()
    }
    document.addEventListener('visibilitychange', onReturn)
    return () => document.removeEventListener('visibilitychange', onReturn)
  }, [inbox, busy])
  if (inbox === null) return <small>尚未设置评审来源，项目计数不含待评审和可合入项。<a href="#changes">设置来源</a></small>
  if (!inbox && !error) return <small role="status">正在核对评审来源…</small>
  function group(title: string, list: Inbox['review']) {
    const count = list.items.length
    const label = list.complete ? count : count ? '已知 ' + count : '待核实'
    return (
      <div class="action-group">
        <h2>{title} <span class={list.complete ? '' : 'uncertain'}>{label}</span></h2>
        {list.items.map((item) => {
          const owner = projects.find((p) => p.reviews?.some((w) => w.id === item.id))
          return (
            <div class="review-item" key={item.id}>
              <a href={/^https?:\/\//i.test(item.uri) ? item.uri : undefined} target="_blank" rel="noreferrer">
                {item.title || item.uri} ↗
              </a>
              <small>
                {[item.project, item.revision?.slice(0, 8),
                  when(item.observed)].filter(Boolean).join(' · ')}
              </small>
              {owner && <button onClick={() => select(owner.id)}>跟进项目 · {owner.name} ›</button>}
            </div>
          )
        })}
      </div>
    )
  }
  return (
    <article id="review-actions" aria-label="评审与合入">
      {inbox && (
        <div class="action-lists">
          {group('指定我评审', inbox.review)}
          {group('平台显示可合入', inbox.ready)}
        </div>
      )}
      {inbox && (
        <div class="sources">
          {inbox.sources.map(s=><small key={s.name} class={s.warning?'uncertain':''}>
            {s.name} · {s.warning||'已读取'}
          </small>)}
        </div>
      )}
      <div class="row">
        <small>
          {error || (inbox && [
            '平台读取于 ' + when(inbox.readAt),
            (!inbox.review.complete || !inbox.ready.complete) && '覆盖待核实，仅列已知项'
          ].filter(Boolean).join(' · '))}
        </small>
        <button onClick={refresh} disabled={busy}>{busy ? '读取中…' : '刷新评审'}</button>
      </div>
    </article>
  )
}
