import { useEffect, useState } from 'preact/hooks'
import type { HistoryPage, ProjectView } from '../web.ts'
import { api } from './client'
import { Modal, Copy, ThreadLink, when } from './shared'

interface Props {
  projects: ProjectView[]
  current: string
  select: (id: string) => void
  close: () => void
}
export function History({ projects, current, select, close }: Props) {
  const [query, setQuery] = useState('')
  const [params, setParams] = useState({ id: current, q: '', offset: 0 })
  const [page, setPage] = useState<HistoryPage>()
  const [error, setError] = useState('')
  const { offset, id } = params
  useEffect(() => {
    let active = true
    setPage(undefined)
    setError('')
    api
      .history(new URLSearchParams({ ...params, offset: String(offset) }))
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
  const search = (scope: string) => setParams({ id: scope, q: query.trim(), offset: 0 })
  return (
    <Modal id="search" title="搜索历史" close={close}>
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
      {!page ? (
        <small role="status">{error || '正在查找…'}</small>
      ) : (
        <>
          <small id="total">
            共 {page.total} 条
            {page.total > 0 && ' · 当前 ' + (offset + 1) + '–' + (offset + page.hits.length)}
            {!!page.missing.length && ' · 未读到 ' + page.missing.join('、')}
          </small>
          <div id="hits">
            {page.hits.map((hit, i) => (
              <article key={hit.source + hit.turn + i}>
                <div class="row">
                  <button
                    onClick={() => {
                      close()
                      select(hit.id)
                    }}
                  >
                    {hit.name} · {hit.kind} ›
                  </button>
                  <small>
                    {[hit.kind !== '目标' && hit.trigger && '触发 ' + hit.trigger, when(hit.time)]
                      .filter(Boolean)
                      .join(' · ')}
                  </small>
                </div>
                <Copy value={hit.text} />
                <ThreadLink thread={hit.source} />
              </article>
            ))}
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
