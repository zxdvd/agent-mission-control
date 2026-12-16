import { WorkBoard } from './board'
import { Access, Brand, signOut } from './access'
import { render } from 'preact'
import { useState, useEffect, useMemo } from 'preact/hooks'
import { useProjects } from './client'
import { when } from './shared'
import { ReviewActions } from './inbox'
import { Overview } from './overview'
import { Changes } from './changes'
import { Project } from './project'
import { History } from './history'
import type { Draft } from './delegate'

function App() {
  const [current, setCurrent] = useState(location.hash.slice(1))
  const [dialog, setDialog] = useState<'history' | 'deliveries' | null>(null)
  const [drafts, setDrafts] = useState<Record<string, Draft>>({})
  function select(id: string) {
    if (id !== location.hash.slice(1)) location.hash = id
    setCurrent(id)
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
  const sessions=current==='sessions'
  const home=!changes&&!project&&!sessions
  const directions=current==='directions'||current.startsWith('directions/')
  const close = () => setDialog(null)
  useEffect(() => { window.scrollTo(0, 0) }, [current])
  useEffect(() => {
    document.title = (offline ? '离线 · ' : '') + 'PMC · ' + (changes?'我的变更':directions?'工作方向':project?.name || (sessions?'已连接的对话':'总览'))
  }, [offline, project?.name, changes, directions, sessions])
  return (
    <div class="workspace">
      <aside class="rail">
        <a class="home-link" href="#" aria-label="工作台"><Brand /></a>
        <nav aria-label="主导航">
          <a href="#" aria-current={home&&!directions?'page':undefined}>总览</a>
          <a href="#directions" aria-current={directions?'page':undefined}>工作方向</a>
          <a href="#changes" aria-current={changes?'page':undefined}>我的变更</a>
        </nav>
        <div class="rail-actions">
          <button id="find" aria-label="搜索历史" title="搜索历史" disabled={offline} onClick={() => setDialog('history')}>
            <svg aria-hidden="true" viewBox="0 0 24 24"><circle cx="10" cy="10" r="7"/><path d="m15 15 6 6"/></svg>
            <span>搜索历史</span>
          </button>
          <button id="logout" aria-label="退出" title="清除本浏览器保存的 Token" onClick={signOut}>
            <svg aria-hidden="true" viewBox="0 0 24 24"><path d="M10 3H4v18h6M9 12h12m-5-5 5 5-5 5"/></svg>
            <span>退出</span>
          </button>
        </div>
      </aside>
      <main class={changes||home?'desk-page':''}>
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
          {home&&<WorkBoard route={current} projects={projects} offline={offline}/>}
          {sessions&&loaded&&!projects.length&&<div id="empty">
            <h1>尚未连接 Codex 对话</h1>
            <p>连接后可在这里核对进展和回执。</p>
            {!offline&&<ReviewActions projects={projects} select={select} />}
          </div>}
          {changes&&loaded&&<Changes key={current} projects={projects} projectId={current.split('/')[1]} offline={offline}/>}
          <div hidden={!sessions || !projects.length}>
            <Overview active={sessions && !!projects.length} offline={offline} projects={projects} select={select} review={() => setDialog('deliveries')} />
          </div>
          {project&&<a class="return-link" href="#sessions">‹ 已连接的对话</a>}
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
      {(dialog === 'history' || dialog === 'deliveries') && (
        <History
          review={dialog === 'deliveries'}
          projects={projects}
          current={project?.id || ''}
          select={select}
          close={close}
        />
      )}
    </div>
  )
}
render(<Access><App /></Access>, document.getElementById('app')!)
