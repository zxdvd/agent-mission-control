import type { ProjectView } from '../web.ts'
import { type Run } from './client'
import { when, Original } from './shared'

interface Props {
  project: ProjectView
  projects: ProjectView[]
  run: Run
}

export function Reviews(props: Props) {
  const { project: p, run } = props
  function scope(w:{uri:string;scopeVersion?:number;afterMerge?:string;cancelled?:boolean},merged=false) {
    const update=(afterMerge:string|null)=>run({action:'scope',id:p.id,uri:w.uri,afterMerge,
      reason:afterMerge?'工作台更新约定':'仅撤回验收，保留评审跟进',version:w.scopeVersion||0})
    return <div class="scope">
      {!!w.scopeVersion&&<small>跟进范围第 {w.scopeVersion} 版</small>}
      {w.afterMerge && <button onClick={()=>update(null)}>取消合入后验收</button>}
      {w.cancelled && <small>{merged?'验收已取消':'status' in w?'验收已取消，评论跟进保留':'验收已取消，评论尚待登记'}</small>}
    </div>
  }
  if(!p.reviews?.length&&!p.reviewRequests?.length)return null
  return (
    <article>
      <div class="row">
        <h2>评审跟进</h2>
      </div>
      <p class="meta" id="reviewNote">
        只跟进登记后的新反馈。GitLab 机器人需指定账号，只接当前版本行评。
      </p>
      <div id="watches">
        {p.reviews?.map((w) => (
          <div key={w.id} class="row">
            <div>
              <a href={/^https?:\/\//i.test(w.uri) ? w.uri : undefined} target="_blank" rel="noreferrer">
                {w.title || w.uri}
              </a>
              {w.warning && w.warning !== w.status && <small>{w.warning}</small>}
              {w.receipt && (
                <small>
                  {[w.receipt.summary, w.receipt.patchset && 'PS' + w.receipt.patchset,
                    w.receipt.revision?.slice(0, 12)].filter(Boolean).join(' · ')}
                </small>
              )}
              {!w.receipt?.merged && w.followCI && <small>跟进评论和 CI 失败</small>}
              {!w.receipt?.merged && w.bots?.length ? <small>已选自动评审账号的当前版本行评 · {w.bots.join('、')}</small> : null}
              {w.afterMerge && <small>合入后 · {w.afterMerge}</small>}
              <small>
                {w.status} · {when(w.checked)}
              </small>
              {scope(w,w.receipt?.merged)}
              {w.receipt?.turn && <Original key={w.receipt.turn} id={p.id} turn={w.receipt.turn} />}
            </div>
            <button disabled={!!w.marker} onClick={() => run({ id: p.id, action: 'unwatch', review: w.id })}>
              {w.receipt?.merged ? '移除记录' : '停止跟进'}
            </button>
          </div>
        ))}
      </div>
      {!!p.reviewRequests?.length && (
        <div id="review-requests">
          {p.reviewRequests.map((row) => (
            <div class="review-item row" key={row.uri}>
              <div>
                <a href={row.uri} target="_blank" rel="noreferrer">{row.uri}</a>
                {scope(row)}
                <small>{row.error ? '尚未登记 · ' + row.error : '负责人已交给 PMC 登记'}</small>
              </div>
              <button onClick={() => run({ id: p.id, action: 'dismissReviewRequest', uri: row.uri })}>
                取消登记
              </button>
            </div>
          ))}
        </div>
      )}
      {!!(p.reviews?.length || p.reviewRequests?.length) && (
        <button id="check" onClick={() => run({ id: p.id, action: 'check' })}>
          立即检查
        </button>
      )}
    </article>
  )
}
