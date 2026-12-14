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
      { action: 'bind', id: String(form.get('link')).trim(), name: String(form.get('name')).trim(), device:String(form.get('device')||'server') },
      setError
    )
    if (success) close()
  }
  return (
    <Modal id="modal" title="连接已有项目" close={close}>
      <form
        id="bind"
        onSubmit={(e) => {
          e.preventDefault()
          submit(new FormData(e.currentTarget))
        }}
      >
        <label for="name">项目名称</label>
        <input id="name" name="name" autoFocus required placeholder="项目名" maxLength={60} />
        <label for="device">原会话所在设备</label>
        <select name="device" id="device">{devices.map(name=>
          <option key={name} value={name}>{name==='server'?'中心服务器':name}</option>)}</select>
        <small>仅列出在线设备。其他设备先接通工作区，再运行 <code>node cli.ts device 设备名</code>。</small>
        <label for="link">Codex 会话链接或 UUID</label>
        <input id="link" name="link" required placeholder="codex://threads/…" autoComplete="off" />
        <p id="problem" role="alert">
          {error}
        </p>
        <footer>
          <button type="button" id="cancel" onClick={close}>
            取消
          </button>
          <button class="primary">连接项目</button>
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
        <div class="brand">
          <svg viewBox="0 0 32 32" fill="none" aria-hidden="true">
            <rect width="32" height="32" rx="9" fill="#096953" />
            <path d="M8 10h16M8 16h10M8 22h5" stroke="white" stroke-width="2.7" stroke-linecap="round" />
            <circle cx="23" cy="21" r="3.3" fill="#aceda7" />
          </svg>{' '}
          PMC <small>V4</small>
        </div>
        <div>
          <button id="find" disabled={offline} onClick={() => setDialog('history')}>
            搜索历史
          </button>
          <button id="add" disabled={offline} onClick={() => setDialog('connect')}>
            ＋ 连接项目
          </button>
        </div>
      </header>
      <main class={changes?'review-page':''}>
        <aside>
          <div class="meta">我的项目</div>
          <nav id="projects" aria-label="项目导航">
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
              <p>选择原设备，贴入 Codex 会话链接，就能看到最近进展。连接时只读，不会启动新任务。</p>
              <button class="primary" id="connect" onClick={() => setDialog('connect')}>
                连接第一个项目
              </button>
              <ReviewActions projects={projects} select={select} />
            </div>
          )}
          {changes&&loaded&&<Changes key={current} projects={projects} projectId={current.split('/')[1]} offline={offline}/>}
          <div hidden={!!project || !projects.length || changes}>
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
render(<App />, document.getElementById('app')!)
