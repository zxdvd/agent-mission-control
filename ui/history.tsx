import { useEffect, useState } from 'preact/hooks'
import type { HistoryPage, ProjectView } from '../web.ts'
import { LedgerResults } from './ledger'
import { turnSource } from './model'
import { api } from './client'
import { Modal, Copy, Reply, ThreadLink, when } from './shared'

interface Props {
  review: boolean
  projects: ProjectView[]
  current: string
  select: (id: string) => void
  close: () => void
}
export function History({ review, projects, current, select, close }: Props) {
  const [query, setQuery] = useState('')
  const [params, setParams] = useState({
    id: current,
    q: '',
    offset: 0,
    kind: review ? 'replies' : 'all',
    days: review ? '7' : '0'
  })
  const [page, setPage] = useState<HistoryPage>()
  const [error, setError] = useState('')
  const { offset, id } = params
  useEffect(() => {
    let active = true
    setPage(undefined)
    setError('')
    api
      .history(
        new URLSearchParams({
          ...params,
          offset: String(offset),
          since: params.days === '0' ? '' : String(Date.now() - Number(params.days) * 86400000)
        })
      )
      .then((data) => {
        if (active) setPage(data)
      })
      .catch((e) => {
        if (active) setError(e.message)
      })
    return () => {
      active = false
    }
  }, [params])
  const search = (scope: string, change: Partial<typeof params> = {}) =>
    setParams({ ...params, id: scope, q: query.trim(), offset: 0, ...change })
  return (
    <Modal id="search" title={review ? '交付回顾' : '搜索历史'} close={close}>
      <form
        id="lookup"
        class="row"
        onSubmit={(e) => {
          e.preventDefault()
          search(id)
        }}
      >
        <input
          type="search"
          autoFocus
          value={query}
          onInput={(e) => setQuery(e.currentTarget.value)}
          id="query"
          placeholder="搜索委托、决定或产物"
          aria-label="关键词"
        />
        <select id="scope" value={id} onChange={(e) => search(e.currentTarget.value)} aria-label="所在项目">
          <option value="">所有项目</option>
          {projects.map((p) => (
            <option key={p.id} value={p.id}>
              {p.name}
            </option>
          ))}
        </select>
        <button class="primary">搜索</button>
      </form>
      <div class="row history-filters">
        <div class="row tabs">
          {Object.entries({ all: '全部记录', replies: '负责人回复', deliveries: '只看交付' }).map(
            ([kind, title]) => (
              <button key={kind} aria-pressed={params.kind === kind} onClick={() => search(id, { kind })}>
                {title}
              </button>
            )
          )}
        </div>
        <select
          aria-label="时间范围"
          value={params.days}
          onChange={(e) => search(id, { days: e.currentTarget.value })}
        >
          <option value="0">不限时间</option>
          <option value="1">最近 24 小时</option>
          <option value="7">最近 7 天</option>
          <option value="30">最近 30 天</option>
        </select>
      </div>
      {!id && !offset && params.q && params.kind === 'all' && params.days === '0' && (
        <LedgerResults key={params.q} query={params.q} />
      )}
      {!page ? (
        <small role="status">{error || '正在查找…'}</small>
      ) : (
        <>
          <small id="total">
            原会话共 {page.total} 条
            {page.total > 0 && ' · 当前 ' + (offset + 1) + '–' + (offset + page.hits.length)}
            {!!page.missing.length && ' · 未读到 ' + page.missing.join('、')}
          </small>
          {params.kind === 'deliveries' && <p class="meta">只检索明确标出的交付行。要查验收条件和限制，请选「负责人回复」。</p>}
          {params.kind === 'replies' && <p class="meta">按当时的输入和完整回复查找。仅负责人明确标出的成果计入交付。</p>}
          <div id="hits">
            {page.hits.map((hit, i) => {
              const summary = hit.reply ? hit.text : !params.q && hit.deliveries?.join('\n')
              const isReply = hit.kind === '回复'
              return (
                <article key={hit.source + hit.turn + i}>
                  <div class="row">
                    <button
                      onClick={() => {
                        close()
                        select(hit.id)
                      }}
                    >
                      {hit.name} · {summary ? '交付' : hit.kind} ›
                    </button>
                    <small>
                      {[isReply && !hit.deliveries && '未标明交付', hit.kind !== '目标' && turnSource(hit, hit.recoveredBy), when(hit.time)]
                        .filter(Boolean)
                        .join(' · ')}
                    </small>
                  </div>
                  {summary || (isReply && !params.q)
                    ? <Copy value={summary || hit.text} origin={hit} />
                    : isReply ? <Reply row={hit} /> : <Copy value={hit.text} />}
                  <div class="row">
                    <ThreadLink thread={hit.source} />
                    {hit.source !== hit.id && <small>交接前的会话</small>}
                  </div>
                  {summary && (
                    <details>
                      <summary>查看本轮原文</summary>
                      <Reply row={hit} />
                    </details>
                  )}
                  {!summary && !params.q && hit.request && (
                    <details>
                      <summary>查看当时的输入</summary>
                      <Copy value={hit.request} />
                    </details>
                  )}
                </article>
              )
            })}
          </div>
          <footer>
            {offset > 0 && (
              <button
                id="prev"
                onClick={() => setParams({ ...params, offset: Math.max(0, offset - page.limit) })}
              >
                上一页
              </button>
            )}
            {offset + page.hits.length < page.total && (
              <button id="next" onClick={() => setParams({ ...params, offset: offset + page.limit })}>
                下一页
              </button>
            )}
          </footer>
        </>
      )}
    </Modal>
  )
}
