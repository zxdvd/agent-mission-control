import {useState} from 'preact/hooks'
import type {ProjectView} from '../web.ts'
import type {Work} from '../manager.ts'
import type {Run} from './client'
import {Copy, Original, ThreadLink, when} from './shared'
import {describe} from './model'

type Props={projects:ProjectView[];run:Run;offline:boolean}

export function Desk({projects,run,offline}:Props){
  const manager=projects.find(p=>p.manager)
  const items=projects.flatMap(p=>p.work).sort((a,b)=>b.updated-a.updated)
  const [busy,setBusy]=useState(false)
  const [draft,setDraft]=useState('')
  const [target,setTarget]=useState<Work>()
  const [error,setError]=useState('')
  const current=items.find(w=>w.id===target?.id)
  const disabled=busy||offline
  const title=(id:string)=>projects.find(p=>p.id===id)?.name||'原会话'
  async function request(cmd:Parameters<Run>[0]){
    setBusy(true);setError('')
    try{return await run(cmd,setError)}finally{setBusy(false)}
  }
  function row(w:Work){
    const pending=w.steps.filter(s=>!s.finished&&!s.cancelled)
    const latest=w.steps.findLast(s=>s.role==='委托')
    const evidence=w.steps.filter(s=>s.to!==w.manager&&s.turn&&s.reply&&s.delivery==='replied')
    const original=evidence.at(-1)
    const follows=w.closed?[]:projects.flatMap(p=>{
      const turns=evidence.filter(s=>s.to===p.id&&!s.obsolete).map(s=>s.turn)
      if(!turns.length)return []
      const {waiting,scheduled}=describe(p)
      return [...waiting.filter(r=>turns.includes(r.turn)).map(r=>({p,topic:r.topic,status:r.source})),
        ...scheduled.filter(r=>turns.includes(r.turn)).map(r=>({p,topic:r.topic,status:r.status+' · '+when(r.at)}))]
    })
    const origin=w.steps.findLast(s=>s.to===w.manager&&s.reply)
    const summary=w.summary?.replace(/^【(?:交办|核对变更|盘点)】.*$/gm,'').trim()
    const status=w.closed?'已收尾':w.warning?'待核对':summary?.includes('【需要你】')?'需要你':
      pending.length?'跟进中':summary?.includes('【等待外部】')?'等待外部':'Manager 已回复'
    return <article key={w.id} class="work-row">
      <div class="row"><h2>{w.goal}</h2><small>{status}</small></div>
      {w.revision>1&&<small>最新补充 · {latest?.text}</small>}
      {summary&&<Copy rich value={summary} origin={origin?.turn?{source:w.manager,turn:origin.turn}:undefined}/>}
      {original?.turn&&<Original id={original.to} key={original.turn} turn={original.turn} label={'原负责人依据 · '+title(original.to)}/>}
      {w.warning&&<p class="caution">{w.warning}</p>}
      {pending.map(s=><div class="work-pending">
        <a href={'#'+s.to}>{title(s.to)}</a> · {s.role} · {s.status}
        {s.role==='交办'&&<small>{s.text}</small>}
      </div>)}
      {follows.map(({p,topic,status})=><div class="work-pending">
        <a href={'#'+p.id}>{p.name}</a> · {topic}<small>{status}</small>
      </div>)}
      {w.closed&&pending.length>0&&<small>已停止新的交办和回传。在途消息仍可能执行。</small>}
      <details>
        <summary>经过和依据 · {w.steps.length} 步 · {when(w.updated)}</summary>
        {w.steps.map((s,i)=><div class="work-step" key={i}>
          <strong>{s.role} · <a href={'#'+s.to}>{title(s.to)}</a></strong>
          <small>{s.cancelled?'未发出，已取消':s.status} · {when(s.at)}</small>
          {s.role!=='回传'&&<Copy value={s.text}/>}
          {s.reply&&<Copy rich value={s.reply.replace(/^【(?:交办|核对变更|盘点)】.*$/gm,'').trim()} origin={s.turn?{source:s.to,turn:s.turn}:undefined}/>}
          {s.turn&&<Original id={s.to} turn={s.turn} label="查看对应回合"/>}
        </div>)}
      </details>
      {!!w.ids?.length&&<a href="#changes">查看变更与取舍 ↗</a>}
      {!w.closed&&<div class="row work-buttons">
        <button onClick={()=>{setTarget(w);document.getElementById('brief')?.focus()}}>补充或改口</button>
        <button disabled={disabled} title="停止这件事后续的交办与回传，不中断原会话或撤销已发出的消息" onClick={()=>void request({
          action:'close',id:w.manager,work:w.id,task:'已停止本次跟进。原会话、独立订阅和已发出的消息保持原状。'
        })}>停止跟进</button>
      </div>}
    </article>
  }
  const closed=items.filter(w=>w.closed)
  return <div class="desk">
    <div class="row">
      <h2>交给 Manager</h2>
      <div>{manager&&<ThreadLink thread={manager.id}>回原对话 ↗</ThreadLink>}
        <select disabled={disabled} aria-label="选择 Manager" value={manager?.id||''} onChange={e=>{
          const id=e.currentTarget.value
          if(id)void request({action:'manager',id})
        }}>
          <option value="" disabled>选择常用会话</option>
          {projects.map(p=><option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
      </div>
    </div>
    {!manager?<p class="meta">选一次日常对话。以后从这里交代，原负责人处理，结果回到该对话。</p>:
      <form onSubmit={async e=>{
        e.preventDefault()
        if(!draft.trim()||disabled||current?.closed)return
        if(await request({action:'ask',id:current?.manager||manager.id,work:current?.id,task:draft.trim()})){
          setDraft('');setTarget(undefined)
        }
      }}>
        {target&&<div class="row"><small>{current?.closed?'已收尾，请另行交代':'补充'} · {target.goal}</small>
          <button type="button" onClick={()=>setTarget(undefined)}>取消补充</button></div>}
        <textarea id="brief" aria-label="交给 Manager" rows={2} disabled={disabled} value={draft}
          placeholder="说一句想得到的结果，或贴上原会话链接…" onInput={e=>setDraft(e.currentTarget.value)}/>
        <div class="row"><small>由 Manager 找回分工、核对证据，必要时交给原负责人。</small>
          <button class="primary" disabled={disabled||!draft.trim()||!!current?.closed}>{target?'补充':'交代'}</button></div>
      </form>}
    {error&&<p role="alert" class="caution">{error}</p>}
    {items.filter(w=>!w.closed).map(row)}
    {closed[0]&&row(closed[0])}
    {closed.length>1&&<details class="closed"><summary>更早收尾 {closed.length-1} 件</summary>{closed.slice(1).map(row)}</details>}
  </div>
}
