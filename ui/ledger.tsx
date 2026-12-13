import { useEffect, useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import { api, type LedgerPage, type ReviewInbox } from './client'
import { Copy, when } from './shared'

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
      setError('无法刷新评审，请检查本机连接。')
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
  if (inbox === null) return <small>本机未接入评审台账，项目计数不含待评审和可合入项。</small>
  if (!inbox && !error) return <small role="status">正在核对评审来源…</small>
  function group(title: string, list: Inbox['review']) {
    const count = list.items.length
    const label = list.failed ? '读取失败' : list.complete ? count : count ? '已知 ' + count
      : list.confirmedZero ? '台账 0 · 来源待核实' : '待核实'
    return (
      <div class="action-group">
        <h2>{title} <span class={list.complete ? '' : 'uncertain'}>{label}</span></h2>
        {list.items.map((item) => {
          const owner = projects.find((p) => p.reviews?.some((w) => w.id === item.id))
          const evidence = item.verification === 'failed' ? '独立评审未通过'
            : item.verification === 'historical' ? '旧评审仅供参考'
            : item.verification === 'partial' ? '独立评审未覆盖全部' : ''
          return (
            <div class="ledger-item" key={item.id}>
              <a href={/^https?:\/\//i.test(item.uri) ? item.uri : undefined} target="_blank" rel="noreferrer">
                {item.title || item.uri} ↗
              </a>
              <small>
                {[item.project, item.again && '需复审', evidence, item.revision?.slice(0, 8),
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
          {group('待我评审', inbox.review)}
          {group('我的变更可合入', inbox.ready)}
        </div>
      )}
      {inbox && (
        <div class="sources">
          {inbox.sources?.map((s) => {
            const status = s.disabled ? '自动同步已停' : s.coverage === 'confirmed' ? '已同步'
              : s.coverage === 'error' ? '同步失败' : s.coverage === 'initial' ? '等待首次同步' : '覆盖不全'
            return (
              <small key={s.provider} class={s.coverage === 'confirmed' ? '' : 'uncertain'}>
                {s.provider} {status}{s.observed && ' · 上次成功 ' + when(s.observed)}
              </small>
            )
          })}
          {!inbox.sources?.length && <small>{inbox.sources ? '尚未配置评审来源' : '未取得各来源同步时间'}</small>}
        </div>
      )}
      <div class="row">
        <small>
          {error || (inbox && [
            'V3 台账 · 读取于 ' + when(inbox.readAt),
            (!inbox.review.complete || !inbox.ready.complete) && '覆盖待核实，仅列已知项'
          ].filter(Boolean).join(' · '))}
        </small>
        <button onClick={refresh} disabled={busy}>{busy ? '读取中…' : '刷新评审'}</button>
      </div>
    </article>
  )
}

const labels: Record<string, string> = {
  work: '事项', mission: '项目', update: '进展', artifact: '产物', verification: '验证',
  attention: '待办', run: '执行', schedule: '复查', plan: '计划'
}

// 原台账有独立的项目和时间范围，保持来源与链接，不混入原生会话的分页。
export function LedgerResults({ query }: { query: string }) {
  const [result, setResult] = useState<LedgerPage>()
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  async function more() {
    setLoading(true)
    setError('')
    try {
      const page = await api.ledger(query, result?.next || '')
      setResult(page && { ...page, items: [...(result?.items || []), ...page.items] })
    } catch {
      setError('未能读取 V3 台账')
    } finally {
      setLoading(false)
    }
  }
  useEffect(() => { void more() }, [])
  if (!result && !error) return loading ? <small role="status">正在查找旧记录…</small> : null
  return (
    <details id="ledger-results" open>
      <summary>V3 台账 · {error || (result?.items.length ? '匹配记录' : '没有匹配记录')}</summary>
      {result?.items.map((hit) => (
        <div class="ledger-item" key={hit.kind + hit.id}>
          <small>{hit.status === 'decision' ? '决定' : labels[hit.kind] || hit.kind} · {when(hit.updated_at)}</small>
          <a href={hit.href} target="_blank" rel="noreferrer">{hit.title || hit.id}{hit.href && ' ↗'}</a>
          {hit.summary && <Copy value={hit.summary} />}
        </div>
      ))}
      {(result?.next || error) && (
        <button disabled={loading} onClick={more}>{error ? '重试' : '更多台账记录'}</button>
      )}
    </details>
  )
}
