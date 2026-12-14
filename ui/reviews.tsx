import { useEffect, useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import { api, type ReviewChoices, type Run } from './client'
import { Modal, when, Original } from './shared'

interface Props {
  project: ProjectView
  projects: ProjectView[]
  run: Run
}

function ReviewPicker({ project, projects, run, close }: Props & { close: () => void }) {
  const [rows, setRows] = useState<ReviewChoices>()
  const [error, setError] = useState('')
  const [sending, setSending] = useState(false)
  useEffect(() => {
    api
      .reviews()
      .then(setRows)
      .catch((e) => setError(e.message))
  }, [])
  const existing = new Set(projects.flatMap((p) => p.reviews?.map((w) => w.id) || []))
  const choices = rows?.items.filter((r) => !existing.has(r.id))
  async function submit(data: FormData) {
    const reviews = data.getAll('review').map(String)
    if (!reviews.length) return setError('请勾选要跟进的评审。')
    setSending(true)
    const ok = await run(
      {
        action: 'watch',
        id: project.id,
        reviews,
        afterMerge: String(data.get('afterMerge') || ''),
        followCI: data.has('ci')
      },
      setError
    )
    if (ok) close()
    else setSending(false)
  }
  return (
    <Modal id="reviews" title="把评审动态交给原会话" close={close}>
      <small>选择自己发起的开放评审。新反馈可唤起原会话，使用模型额度。</small>
      {rows?.warnings.map(text=><p key={text} class="caution">{text}</p>)}
      <form
        onSubmit={(e) => {
          e.preventDefault()
          submit(new FormData(e.currentTarget))
        }}
      >
        <div id="options">
          {!choices && !error && '正在读取评审…'}
          {choices?.length === 0 && '当前列表未返回可添加的开放评审，请核对平台账号和范围。'}
          {choices?.map((r) => (
            <label key={r.id}>
              <input name="review" type="checkbox" value={r.uri} />
              <span>
                {r.title}
                {r.uri !== r.title && <small>{r.uri}</small>}
              </span>
            </label>
          ))}
        </div>
        <label>
          <input type="checkbox" name="ci" id="followCI" defaultChecked /> 跟进当前提交的 CI
          失败，每个提交一次
        </label>
        <label for="afterMerge">合入后交给原会话做什么？</label>
        <input
          name="afterMerge"
          id="afterMerge"
          maxLength={240}
          placeholder="例如核对迁移结果，留空不跟进合入"
        />
        <p id="reviewError" role="alert">
          {error}
        </p>
        <footer>
          <small>每分钟核对已选评审</small>
          <button id="watch" class="primary" disabled={!choices?.length || sending}>
            开始跟进
          </button>
        </footer>
      </form>
    </Modal>
  )
}

export function Reviews(props: Props) {
  const { project: p, run } = props
  const [open, setOpen] = useState(false)
  function scope(w:{uri:string;scopeVersion?:number;afterMerge?:string;cancelled?:boolean},merged=false) {
    const update=(afterMerge:string|null)=>run({action:'scope',id:p.id,uri:w.uri,afterMerge,
      reason:afterMerge?'工作台更新约定':'仅撤回验收，保留评审跟进',version:w.scopeVersion||0})
    return <div class="scope">
      {!!w.scopeVersion&&<small>跟进范围第 {w.scopeVersion} 版</small>}
      {w.afterMerge && <button onClick={()=>update(null)}>取消合入后验收</button>}
      {w.cancelled && <small>{merged?'验收已取消':'status' in w?'验收已取消，评论跟进保留':'验收已取消，评论尚待登记'}</small>}
      {!merged && <button onClick={()=>{
        const text=prompt('合入后请原负责人做什么',w.afterMerge||'')?.trim()
        if(text&&text!==w.afterMerge)void update(text)
      }}>{w.afterMerge?'更改约定':'约定合入后动作'}</button>}
    </div>
  }
  return (
    <article>
      <div class="row">
        <h2>评审跟进</h2>
        <button id="choose" onClick={() => setOpen(true)}>
          ＋ 选择 MR / CR
        </button>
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
      {open && <ReviewPicker {...props} close={() => setOpen(false)} />}
    </article>
  )
}
