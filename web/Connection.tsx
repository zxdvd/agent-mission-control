import { useEffect, useState, type FormEvent } from 'react'
import { Check, Search } from 'lucide-react'
import type { Review } from '../src/link.mjs'

type Candidate = { id: string; name: string; updatedAt: string }
type Session = {
  session: string
  cwd?: string
  project: string
  investigateAfter?: string
  review?: Review
  ref?: string
}
type Links = { version: string; projects: Session[]; reviews: Session[] }
type Options = {
  project: string
  workId?: string
  production?: boolean
  finish: (text: string) => void
  request: (path: string, body?: unknown) => Promise<any>
}
export function Connection({ project, workId, production, finish, request }: Options) {
  const [info, setInfo] = useState<Links>()
  const [session, setSession] = useState('')
  const [dir, setDir] = useState('')
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [hostStatus, setHostStatus] = useState<{ dsh: boolean; text: string }>()
  const [checking, setChecking] = useState(false)
  const dsh = session.trim().startsWith('session-')
  async function checkHost() {
    setChecking(true)
    try {
      const status = await request(dsh ? '/api/client?runner=dsh' : '/api/client', {})
      setHostStatus({ dsh, text: (status.version ? 'Codex ' + status.version + ' · ' : '') + status.message })
    } catch {
      setHostStatus({
        dsh,
        text: '暂时无法确认主机状态。可在主机运行 node pmc.mjs doctor' + (dsh ? ' dsh' : '') + '。',
      })
    } finally {
      setChecking(false)
    }
  }
  const [list, setList] = useState<Candidate[]>()
  const [source, setSource] = useState('gitlab')
  const [investigate, setInvestigate] = useState(false)
  const find = (all: Links) =>
    workId ? all.reviews.find((r) => r.ref === workId) : all.projects.find((p) => p.project === project)
  const current = info && find(info)
  const fail = (error: unknown) =>
    setMessage(error instanceof Error ? error.message : '暂时无法获取主机上的配置。')
  useEffect(() => {
    let open = true
    request('/api/links')
      .then((d: Links) => {
        if (!open) return
        const c = find(d)
        setInfo(d)
        setSession(c?.session || '')
        setDir(c?.cwd || d.projects.find((p) => p.project === project)?.cwd || '')
        setInvestigate(!!c?.investigateAfter)
        if (c?.review) setSource(c.review.source)
      })
      .catch(fail)
    return () => {
      open = false
    }
  }, [project, workId, request])
  async function query() {
    setBusy(true)
    setMessage('')
    setList(undefined)
    try {
      const { candidates } = await request('/api/sessions', { cwd: dir.trim() })
      setList(candidates)
      if (!candidates.length) setMessage('该目录没有可选会话。可以手动填写会话 ID。')
    } catch (err) {
      fail(err)
    } finally {
      setBusy(false)
    }
  }
  async function submit(form?: FormData) {
    if (busy || !info) return
    setBusy(true)
    setMessage('')
    const field = (k: string) => String(form?.get(k) || '').trim()
    try {
      const review =
        workId && !production && form
          ? { source, host: field('host'), project: field('repo'), number: field('number') }
          : undefined
      await request('/api/links', {
        version: info.version,
        project,
        ref: workId,
        session,
        cwd: dir,
        review,
        remove: !form,
        investigate,
      })
      finish(
        !form
          ? '已解除绑定，原会话和记录保留'
          : production
            ? '已连接原执行者，等待实际发布记录'
            : workId
              ? '评审已连接，从新到的事件开始跟进'
              : '已连接项目主会话',
      )
    } catch (err) {
      fail(err)
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <p className="muted">
        {production
          ? project +
            ' · ' +
            workId +
            '。确认本项实际部署到生产后，由原会话只读核查。它登记等待后，观察期内第一次可信异常也交回同一会话。'
          : workId
            ? project + ' · ' + workId + '。从接入后发生的评审事件开始，历史记录不会重新派发。'
            : project + ' 的两台桌面共用这个会话。可按目录查找，也可以直接填写本机会话 ID。'}
      </p>
      {info && (
        <form
          onSubmit={(e: FormEvent<HTMLFormElement>) => {
            e.preventDefault()
            void submit(new FormData(e.currentTarget))
          }}
        >
          {workId && !production && (
            <>
              <div className="fieldrow">
                <label>
                  评审来源
                  <select name="source" value={source} onChange={(e) => setSource(e.target.value)}>
                    <option value="gitlab">GitLab MR</option>
                    <option value="gerrit">Gerrit CR</option>
                  </select>
                </label>
                <label>
                  实例名
                  <input
                    name="host"
                    placeholder="git.example.invalid"
                    defaultValue={current?.review?.host}
                    required
                  />
                </label>
              </div>
              <div className="fieldrow">
                <label>
                  {source === 'gitlab' ? 'GitLab 项目数字 ID' : 'Gerrit 项目路径'}
                  <input
                    name="repo"
                    placeholder={source === 'gitlab' ? '88' : 'apps/atlas'}
                    defaultValue={current?.review?.project}
                    required
                  />
                </label>
                <label>
                  {source === 'gitlab' ? 'MR 编号' : 'CR 编号'}
                  <input
                    name="number"
                    inputMode="numeric"
                    placeholder="18"
                    defaultValue={current?.review?.number}
                    required
                  />
                </label>
              </div>
            </>
          )}
          <label>
            常在线主机上的项目目录
            <div className="picker">
              <input
                name="cwd"
                placeholder="/srv/engineering/atlas"
                value={dir}
                disabled={busy}
                onChange={(e) => {
                  setDir(e.target.value)
                  setList(undefined)
                }}
              />
              <button className="secondary" type="button" onClick={query} disabled={!dir.trim() || busy}>
                <Search size={15} />
                查找会话
              </button>
            </div>
          </label>
          {list && !!list.length && (
            <div className="candidateList">
              {list.map((c) => (
                <button
                  type="button"
                  key={c.id}
                  className={'hit ' + (session === c.id ? 'selected' : '')}
                  onClick={() => {
                    setHostStatus(undefined)
                    setSession(c.id)
                  }}
                >
                  <span>
                    {c.name}
                    <small>
                      {new Date(c.updatedAt).toLocaleString('zh-CN')} · …{c.id.slice(-8)}
                    </small>
                  </span>
                  {session === c.id && <Check size={16} />}
                </button>
              ))}
            </div>
          )}
          <label>
            原会话 ID
            <input
              name="session"
              value={session}
              onChange={(e) => {
                setHostStatus(undefined)
                setSession(e.target.value)
              }}
              required
              placeholder="Codex 填 UUID，DSH 填 session-UUID"
            />
            <small>查找只列出 Codex 会话。DSH 请粘贴完整的 session-UUID。</small>
          </label>
          {!workId && (
            <label className="toggle">
              <input
                type="checkbox"
                name="investigate"
                checked={investigate}
                onChange={(e) => setInvestigate(e.target.checked)}
              />
              当原定时明确失败或线上出现异常时，让项目会话核查原因
            </label>
          )}
          {workId && !production && (
            <p className="muted">仍需原系统转入评论和验证事件。这里不创建平台 Webhook。</p>
          )}
          {hostStatus?.dsh === dsh && (
            <p className="muted" role="status">
              {hostStatus.text}
            </p>
          )}
          {message && (
            <p className="failure" role="alert">
              {message}
            </p>
          )}
          <div className="actions">
            <button className="primary" disabled={busy}>
              {current ? '更新连接' : '连接原会话'}
            </button>
            <button className="quiet" type="button" disabled={checking} onClick={checkHost}>
              {checking ? '检查中…' : '检查主机'}
            </button>
            {current && (
              <button type="button" className="quiet" disabled={busy} onClick={() => submit()}>
                解除绑定
              </button>
            )}
          </div>
        </form>
      )}
      {!info && <p>{message || '正在读取本机配置…'}</p>}
    </>
  )
}
