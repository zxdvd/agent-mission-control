import { Desk } from './desk'
import { Access, Brand, signOut } from './access'
import { render } from 'preact'
import { useState, useEffect, useMemo } from 'preact/hooks'
import { api, useProjects, type Run } from './client'
import { Modal, when } from './shared'
import { describe } from './model'
import { ReviewActions } from './inbox'
import { Overview } from './overview'
import { Changes } from './changes'
import { Project } from './project'
import { History } from './history'
import type { Draft } from './delegate'

function Connect({ run, close }: { run: Run; close: () => void }) {
  const [error, setError] = useState('')
  const [devices,setDevices] = useState(['server'])
  useEffect(()=>{api.workspace().then(r=>setDevices(r.devices)).catch(e=>setError(e.message))},[])
  async function submit(form: FormData) {
    const success = await run(
      { action: 'bind', id: String(form.get('link')).trim(), name: String(form.get('name')).trim(), device:String(form.get('device')||'auto') },
      setError
    )
    if (success) close()
  }
  return (
    <Modal id="modal" title="接入 Codex 会话" close={close}>
      <form
        id="bind"
        onSubmit={(e) => {
          e.preventDefault()
          submit(new FormData(e.currentTarget))
        }}
      >
        <label for="link">Codex 会话链接或 UUID</label>
        <input id="link" name="link" autoFocus required placeholder="codex://threads/…" autoComplete="off" />
        <small>自动查找在线设备，按原会话内容命名。接入时只读。</small>
        <details>
          <summary>指定设备或名称</summary>
          <label for="device">原会话所在设备</label>
          <select name="device" id="device"><option value="auto">自动查找</option>{devices.map(name=>
            <option key={name} value={name}>{name==='server'?'中心服务器':name}</option>)}</select>
          <label for="name">会话名称</label>
          <input id="name" name="name" placeholder="沿用原会话内容" maxLength={60} />
        </details>
        <p id="problem" role="alert">
          {error}
        </p>
        <footer>
          <button type="button" id="cancel" onClick={close}>
            取消
          </button>
          <button class="primary">接入会话</button>
        </footer>
      </form>
    </Modal>
  )
}

function App() {
  const [current, setCurrent] = useState(location.hash.slice(1))
  const [dialog, setDialog] = useState<'history' | 'deliveries' | 'connect' | null>(null)
  const [drafts, setDrafts] = useState<Record<string, Draft>>({})
  function select(id: string) {
    if (id !== location.hash.slice(1)) location.hash = id
    setCurrent(id)
    window.scrollTo(0, 0)
  }
  useEffect(() => {
    const back = () => setCurrent(location.hash.slice(1))
    window.addEventListener('hashchange', back)
    return () => window.removeEventListener('hashchange', back)
  }, [])
  const { projects, error, loaded, offline, run } = useProjects(select)
  const lastRead = useMemo(() => when(Date.now()), [projects])
  const project = projects.find((p) => p.id === current)
  const changes = current==='changes'||current.startsWith('changes/')
  const count = offline ? 0 : projects.filter((p) => describe(p).attention).length
  const close = () => setDialog(null)
  useEffect(() => {
    document.title = (offline ? '离线 · ' : count ? '(' + count + ') ' : '') + 'PMC · ' + (changes?'我的变更':project?.name || '工作台')
  }, [count, offline, project?.name, changes])
  return (
    <>
      <header>
        <Brand />
        <div>
          <button id="find" disabled={offline} onClick={() => setDialog('history')}>
            搜索历史
          </button>
          <button id="add" disabled={offline} onClick={() => setDialog('connect')}>
            ＋ 接入会话
          </button>
          <button id="logout" title="清除本浏览器保存的 Token" onClick={signOut}>退出</button>
        </div>
      </header>
      <main class={changes?'review-page':''}>
        <aside>
          <div class="meta">已接入的 Codex 会话</div>
          <nav id="projects" aria-label="工作区导航">
            <button class={!project&&!changes ? 'selected' : ''} onClick={() => select('')}>
              工作台
            </button>
            <button class={changes?'selected':''} onClick={()=>select('changes')}>我的变更</button>
            {projects.map((p) => {
              const { label, attention, limited } = describe(p)
              const tone = attention || limited || p.error ? 'warn' : p.state?.running ? 'live' : ''
              return (
                <button key={p.id} class={p.id === current ? 'selected' : ''} onClick={() => select(p.id)}>
                  {p.name}
                  {!offline && <small class={'dot ' + tone}>{label}</small>}
                </button>
              )
            })}
          </nav>
        </aside>
        <section>
          {offline ? (
            <div id="error" role="alert">
              工作区服务未连接。{loaded && '上次读取于 ' + lastRead + '。'}
              原会话可能仍在工作，请先打开原会话核对，避免重复交代。重连后自动刷新。
            </div>
          ) : error && (
            <div id="error" role="alert">
              {error}
            </div>
          )}
          {!loaded && !error && !offline && <p role="status">正在读取工作区记录…</p>}
          {loaded && !projects.length && !offline && !changes && (
            <div id="empty">
              <h1>从一个已有会话开始</h1>
              <p>贴入 Codex 会话链接，就能看到最近进展。连接时只读，不会启动新任务。</p>
              <button class="primary" id="connect" onClick={() => setDialog('connect')}>
                接入第一个会话
              </button>
              <ReviewActions projects={projects} select={select} />
            </div>
          )}
          {changes&&loaded&&<Changes key={current} projects={projects} run={run} projectId={current.split('/')[1]} offline={offline}/>}
          <div hidden={!!project || !projects.length || changes}>
            {!!projects.length&&<Desk projects={projects} run={run} offline={offline}/>}
            <Overview active={!changes && !project && !!projects.length} offline={offline} projects={projects} select={select} review={() => setDialog('deliveries')} />
          </div>
          {project && (
            <Project
              key={project.id}
              project={project}
              offline={offline}
              projects={projects}
              run={run}
              draft={drafts[project.id] || { text: '', mode: 'start', target: '' }}
              change={(d) => setDrafts((prev) => ({ ...prev, [project.id]: d }))}
            />
          )}
        </section>
      </main>
      {dialog === 'connect' && <Connect run={run} close={close} />}
      {(dialog === 'history' || dialog === 'deliveries') && (
        <History
          review={dialog === 'deliveries'}
          projects={projects}
          current={project?.id || ''}
          select={select}
          close={close}
        />
      )}
    </>
  )
}
render(<Access><App /></Access>, document.getElementById('app')!)
