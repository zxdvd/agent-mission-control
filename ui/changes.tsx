import {useEffect, useRef, useState} from 'preact/hooks'
import type {ProjectView} from '../web.ts'
import type {Change, ChangeView, ReviewHistory} from '../changes.ts'
import {Copy, Original, ToolClues, when} from './shared'
import {api,type Sources} from './client'
import {ReviewLink,WorkDrawer,reviewNumber,states} from './work'
import {indexChanges} from './change-groups'

type Desk=Awaited<ReturnType<typeof api.changes>>
type Write = (body:{action:string;[key:string]:unknown})=>Promise<boolean>
const short=(r:Change)=>reviewNumber(r.uri)
const target=(r:Change)=>r.branch||'目标待核'
const background=(r:Change)=>!r.assessment&&['merged','closed','abandoned'].includes(r.state)
const pending=(r:Change)=>!r.assessment||r.assessment.pending||r.warning
function covered(r:Change){
  const a=r.assessment
  return !r.stale&&!r.changed&&!r.warning&&!a?.pending&&a?.targetRevision&&a.links.length&&
    a.links.every(l=>l.kind==='已替代')
}

// 展开第一条也要能看见同组末项给出的依赖和冲突。点击时仍保留原始判断和版本。
function GroupFindings({item,db,jump,write,busy}:{item:Change;db:ChangeView;jump:(r:Change)=>void;write:Write;busy:boolean}){
  const name=item.assessment?.group
  const [reason,setReason]=useState('')
  if(!name)return null
  const members=db.items.filter(r=>r.assessment?.group===name)
  if(members.length<2)return null
  const untouched=members.filter(r=>!r.mark)
  const others=members.filter(r=>r!==item).flatMap(r=>r.assessment!.links
    .filter(l=>l.id!==item.id && l.kind!=='仍独立有效').map(l=>({r,l})))
  return <div class="group-findings">
    <div class="line"><strong>盘点主题 · {name} · {members.length} 项</strong>
      {untouched.length>0&&<details>
        <summary>暂放本组未表态的 {untouched.length} 项</summary>
        <p>{untouched.map(r=>short(r)+' '+r.title).join('、')}</p>
        <div class="line">
          <input aria-label="整组暂放理由" placeholder="可选，说明重看的条件" value={reason} onInput={e=>setReason(e.currentTarget.value)}/>
          <button disabled={busy} onClick={()=>write({action:'defer',id:item.id,ids:untouched.map(r=>r.id),note:reason})}>记为暂放</button>
        </div>
      </details>}
    </div>
    {others.map(({r,l})=><div class="peer" key={r.id+l.id}>
      <ReviewLink uri={r.uri} label={short(r)+' '+r.title}/>
      <button onClick={()=>jump(r)}>{r.stale?'待复核 · ':''}{l.kind} · 查看判断 ›</button>
      <Copy value={l.why}/>
    </div>)}
  </div>
}

function SourceSettings({write,busy,close}:{write:Write;busy:boolean;close:()=>void}){
  const [config,setConfig]=useState<Sources>()
  const [error,setError]=useState('')
  useEffect(()=>{api.sources().then(setConfig).catch(()=>setError('来源设置未能读取。'))},[])
  if(!config)return <small>{error||'读取工作区设置…'}</small>
  async function submit(form:FormData){
    const settings:Sources['saved']={}
    for(const name of ['gitlab','gerrit'] as const){
      const value=(key:string)=>String(form.get(name+key)||'').trim()
      if(value('url'))settings[name]={url:value('url'),user:value('user'),alias:value('alias'),projects:value('projects')}
    }
    if(await write({action:'sources',settings}))close()
  }
  return <form id="source-settings" onSubmit={e=>{e.preventDefault();void submit(new FormData(e.currentTarget))}}>
    <h2>工作区评审来源</h2>
    <p class="meta">使用 glab 已登录的账号和 SSH 别名。只需设置使用的平台，留空网址即可停用该来源。</p>
    {Object.entries(config.overrides).map(([name,c])=>
      <p class="caution" key={name}>{name==='gitlab'?'GitLab':'Gerrit'} 当前由环境变量指定为 {c.url}。移除变量后才使用下方设置。</p>)}
    {(['gitlab','gerrit'] as const).map(name=><div key={name} class="line">
      <label>{name==='gitlab'?'GitLab':'Gerrit'} 网址<input type="url" name={name+'url'} defaultValue={config.saved[name]?.url} placeholder="https://…"/></label>
      {name==='gerrit'&&<label>SSH 别名<input name="gerritalias" defaultValue={config.saved[name]?.alias}/></label>}
      <label>核对账号（可选）<input name={name+'user'} placeholder={name==='gitlab'?'用户名或用户 ID':'用户名、邮箱或用户 ID'} defaultValue={config.saved[name]?.user}/></label>
      <label>限定仓库（可选）<input name={name+'projects'} defaultValue={config.saved[name]?.projects} placeholder="用逗号分隔"/></label>
    </div>)}
    <div class="line"><button class="primary" disabled={busy}>保存来源</button><button type="button" onClick={close}>取消</button></div>
  </form>
}

function Decision({item,write,busy}:{item:Change;write:Write;busy:boolean}){
  const [note,setNote]=useState(item.mark?.note||'')
  const mark=item.mark
  const save=(choice:string)=>write({action:'mark',id:item.id,choice,note})
  return <div class="pick">
    <div class="line"><h2>我的取舍</h2>
      {mark?<small>{mark.choice} · {mark.branch||'当时分支未明'} · {when(mark.at)}</small>:<small>未表态</small>}
    </div>
    {mark && mark.branch!==item.branch&&<p class="caution">目标分支已改变，原决定仅供回看。</p>}
    <input aria-label="取舍理由" placeholder="可选，记下这次的理由或适用范围" value={note} onInput={e=>setNote(e.currentTarget.value)}/>
    <div class="line">{['已看未定','暂放','保留现状'].map(choice=>
      <button key={choice} aria-pressed={mark?.choice===choice} disabled={busy} onClick={()=>save(choice)}>{mark?.choice===choice&&note!==mark.note?'保存理由':choice}</button>)}
      {mark&&<button disabled={busy} onClick={()=>save('')}>撤销取舍</button>}
    </div>
  </div>
}

function PriorReplies({id}:{id:string}){
  const [archive,setArchive]=useState<ReviewHistory>()
  const [error,setError]=useState('')
  async function read(){
    setError('')
    try{setArchive(await api.priorReplies(id))}
    catch{setError('暂时无法读取，重新展开可重试。')}
  }
  return <details class="prior-replies" onToggle={e=>{if(e.currentTarget.open)void read()}}>
    <summary>查找跨会话依据和工具线索</summary>
    {error?<small>{error}</small>:!archive?<small>正在查找…</small>:<>
      <p class="meta">{archive.matches.length?'按此链接找到的近期回复，仅作历史依据。':'没有找到带这条原链接的问答。'}</p>
      {!!archive.missing.length&&<p class="caution">未能读取 · {archive.missing.join('、')}</p>}
      {archive.matches.map(hit=><div key={hit.source+hit.turn} class="relation">
        <small>{hit.name} · {when(hit.time)} · {hit.inRequest?'提问包含原链接':'回复引用原链接'}</small>
        <Copy value={hit.excerpt} origin={{source:hit.source,turn:hit.turn}}/>
        <Original id={hit.project} turn={hit.turn} label="打开当时的完整回复"/>
      </div>)}
      <ToolClues {...archive}/>
    </>}
  </details>
}

function Finding({item,db,jump,projects}:{item:Change;db:ChangeView;jump:(r:Change)=>void;projects:ProjectView[]}){
  const a=item.assessment
  const p=projects.find(p=>p.id===a?.owner||p.past?.includes(a?.owner||''))
  const origins=a&&{source:a.owner,turn:a.turn}
  const back=db.items.flatMap(r=>r.assessment?.links.filter(l=>l.id===item.id).map(link=>({r,link}))||[])
  const forward=(a?.links||[]).map(link=>({r:db.items.find(o=>o.id===link.id),link}))
  return <>
    {item.warning&&<p class="caution">{item.warning}</p>}
    {item.stale&&<p class="caution">原判断待复核 · {item.stale}</p>}
    {a?.pending&&!item.stale&&<p class="caution">证据不全，仍待核实。</p>}
    {a&&!item.stale?<div class="finding">
      <h2>{a.question}</h2><Copy value={a.answer} origin={origins}/>
      <strong>下一步</strong><Copy value={a.next} origin={origins}/>
    </div>:!a&&<p class="meta">尚未核实。合入状态和标题无法说明原问题是否已解决。</p>}
    {(!!back.length||!!forward.length)&&<div class="relations">
      <h2>影响判断的其他变更</h2>
      {[...forward,...back].map(({r,link},i)=>{
        const incoming=i>=forward.length
        return <div class="relation" key={i}>
          <small>{incoming?'对方提到本项':'本项关联'} · {(incoming?r?.stale:item.stale)&&'待复核 · '}{link.kind}</small>
          {r?<><ReviewLink uri={r.uri} label={short(r)+' '+r.title}/><button onClick={()=>jump(r)}>{target(r)} · {states[r.state]} · 查看判断 ›</button></>:
            <a href={link.uri} target="_blank" rel="noreferrer">打开外部依据 ↗</a>}
          <Copy value={link.why} />
        </div>
      })}
    </div>}
    {a&&<div class="basis">
      <details open={!item.stale}>
        <summary>{item.stale?'回看失效前的判断':'核对依据'} · {p?.name||'原会话'} · {when(a.at)}</summary>
        {item.stale&&<Copy value={a.question+'\n'+a.answer+'\n'+a.next} origin={origins}/>}
        <Copy value={a.evidence} origin={origins}/>
        {a.targetRevision&&<small>核对的目标版本 {a.targetRevision}</small>}
        <Copy value={'重看条件 · '+a.revisit}/>
        <Original key={a.turn} id={a.owner} turn={a.turn} label="查看判断原文"/>
      </details>
      {item.previous&&<details><summary>和上一次对照</summary>
        <Copy value={item.previous.answer+'\n'+item.previous.evidence}/>
        <Original id={item.previous.owner} turn={item.previous.turn}/></details>}
    </div>}
  </>
}

function Release({db,write,busy}:{db:ChangeView;write:Write;busy:boolean}){
  const [scope,setScope]=useState(db.scope)
  const report=db.report
  const gaps=db.items.filter(r=>db.batch.includes(r.id)&&(r.stale||pending(r)))
  return <div class="release">
    <div class="line"><h2>发布准备 · {db.batch.length} 项</h2>
      <small>复用同一批变更，只核实依据，不执行发布。</small>
      {!!db.batch.length&&<button disabled={busy} onClick={()=>write({action:'clearBatch'})}>清空批次</button>}
    </div>
    <div class="line">
      <input aria-label="发布范围" placeholder="说明本批范围、环境和当前基线" value={scope} onInput={e=>setScope(e.currentTarget.value)}/>
      <button disabled={busy||scope.trim()===db.scope} onClick={()=>write({action:'scope',note:scope})}>保存范围</button>
    </div>
    {scope.trim()!==db.scope&&<small class="caution">修改尚未保存。复核使用已保存的范围。</small>}
    {!!db.batch.length&&!db.scope&&<p class="caution">未填写发布范围，请核对目标环境和实际线上基线。</p>}
    {!!gaps.length&&<p class="caution">{gaps.length} 项依据待核 · {gaps.map(r=>r.repo+' '+short(r)).join('、')}</p>}
    {report&&<div>
      {report.stale&&<p class="caution">本批需重新核实 · {report.stale}</p>}
      <details open={!report.stale}><summary>{report.stale?'回看上次结论':'整批判断与缺口'}</summary>
        <Copy value={report.text} origin={{source:report.owner,turn:report.turn}}/>
        <Original id={report.owner} turn={report.turn} key={report.turn}/>
      </details>
    </div>}
  </div>
}

export function Changes({projects,projectId,offline}:{projects:ProjectView[];projectId?:string;offline:boolean}){
  const [db,setDb]=useState<Desk>()
  const [error,setError]=useState('')
  const [readError,setReadError]=useState('')
  const [busy,setBusy]=useState('')
  const [tab,setTab]=useState(projectId?'本项目':'全部')
  const [q,setQ]=useState('')
  const [owner,setOwner]=useState(projectId||'')
  const [settings,setSettings]=useState(false)
  const [collapsed,setCollapsed]=useState<string[]>([])
  const [period,setPeriod]=useState('全部时间')
  const [expanded,setExpanded]=useState(false)
  const [scope,setScope]=useState('')
  const [showMerged,setShowMerged]=useState(false)
  const [detail,setDetail]=useState('')
  const detailPanel=useRef<HTMLElement>(null)
  const reading=useRef(0)
  const writing=useRef(false)
  const viewKey=projects.map(p=>[p.id,p.last?.turn,p.last?.phase,p.stale,p.reviews?.map(w=>w.status)]).join('|')
  useEffect(()=>{
    const refresh=()=>{
      if(offline||writing.current||document.hidden)return
      const id=++reading.current
      api.changes().then(d=>{
        if(id===reading.current){setDb(d);setReadError('')}
      }).catch(e=>{if(id===reading.current)setReadError('变更读取失败 · '+e.message)})
    }
    refresh()
    document.addEventListener('visibilitychange',refresh)
    const timer=setInterval(refresh,5000)
    return ()=>{clearInterval(timer);reading.current++;document.removeEventListener('visibilitychange',refresh)}
  },[viewKey,offline])
  async function write(body:{action:string;[key:string]:unknown}){
    if(writing.current||offline)return false
    reading.current++
    writing.current=true
    setBusy(body.action)
    setError('')
    try{setDb(await api.changes(body));return true}
    catch(e){setError((e as Error).message);return false}
    finally{writing.current=false;setBusy('')}
  }
  const project=projects.find(p=>p.id===projectId)
  const selected=projects.find(p=>p.id===owner)
  const disabled=!!busy||offline
  const header=<div class="line inventory-head">
    <h1>我的变更</h1>
    <div class="line">
      <button disabled={disabled} onClick={()=>setSettings(!settings)}>设置来源</button>
      <button class="primary" disabled={disabled} onClick={()=>write({action:'refresh'})}>读取变更</button>
    </div>
  </div>
  const message=error||readError?<p class="caution" role="alert">{error||readError}</p>:busy&&busy!=='position'?<small role="status">{busy==='refresh'?'正在读取来源，保留上次记录…':'正在处理…'}</small>:null
  if(!db)return <div class="inventory">{header}{message}</div>
  const {related,key:group,label}=indexChanges(db.work,db.batch)
  const detailItem=db.work.find(w=>w.key===detail)
  const inScope=(r:Change)=>!scope||(scope==='none'?!related(r).length:related(r).some(w=>'dir:'+w.direction===scope))
  const scoped=db.items.filter(inScope)
  const hidden=Map.groupBy(scoped.filter(r=>r.state==='merged'),group)
  const items=showMerged?scoped:scoped.filter(r=>r.state!=='merged')
  const isBatch=tab==='发布准备'
  const groups:Record<string,Change[]>={全部:items,待核:items.filter(r=>!background(r)&&pending(r)),判断变化:items.filter(r=>r.stale||r.changed),未表态:items.filter(r=>!r.mark&&!background(r)),
    已有取舍:items.filter(r=>r.mark),发布准备:items.filter(r=>db.batch.includes(r.id))}
  if(project)groups['本项目']=items.filter(r=>project.changeIds.includes(r.id))
  const matches=(groups[tab]||items).filter(r=>[r.uri,r.title,short(r),r.repo,r.branch,...related(r).map(w=>w.title),r.assessment?.group,r.assessment?.answer,r.mark?.note,r.mark?.choice].join(' ').toLowerCase().includes(q.trim().toLowerCase()))
  const cutoff=Date.now()-14*86400000
  const age=(r:Change)=>{
    const t=Date.parse(r.observed||'')
    return !Number.isFinite(t)?'时间未知':t>=cutoff?'近期':'久未更新'
  }
  const filtered=period!=='全部时间'?matches.filter(r=>age(r)===period):matches
  const folded=tab==='全部'&&!q.trim()?filtered.filter(covered):[]
  const topics=Map.groupBy(expanded?filtered:filtered.filter(r=>!folded.includes(r)),group)
  const rows=[...topics.values()].flat()
  const item=rows.find(r=>r.id===db.position)||rows[0]
  const watches=projects.flatMap(p=>p.reviews?.filter(w=>item&&w.id===item.id).map(w=>({p,w}))||[])
  const index=rows.indexOf(item)
  const inProgress=!!selected?.offline||!!selected?.state?.running||!!selected?.last?.busy||!selected?.last
  const inspect=(rows:Change[],release=false)=>write({action:'inspect',owner,turn:selected?.last?.turn,ids:rows.map(r=>r.id),release})
  function jump(r:Change){
    setCollapsed(names=>names.filter(n=>n!==group(r)))
    if(!rows.includes(r)){
      setTab('全部');setPeriod('全部时间');setQ('');setExpanded(true);setScope('')
      if(r.state==='merged')setShowMerged(true)
    }
    void write({action:'position',id:r.id}).then(ok=>{
      if(ok)requestAnimationFrame(()=>detailPanel.current?.focus())
    })
  }
  const missing=db.sources.filter(s=>s.warning)
  const countLabel=(s:ChangeView['sources'][number])=>s.count==null||s.count===0&&s.warning?'数量未知':'读回 '+s.count+' 条'
  const open=db.items.filter(r=>['open','draft'].includes(r.state)).length
  // 完结记录作为全批线索。只有主动搜索、选中或加入发布时才要求逐条核对。
  const fresh=rows.filter(r=>r.stale || pending(r)&&(!background(r)||q.trim())&&
    (!r.mark||r.mark.choice==='已看未定'||tab==='已有取舍'))
  const problems=groups.判断变化
  const manual=<div class="line inspect">
        <select aria-label="核对会话" value={owner} onChange={e=>setOwner(e.currentTarget.value)}>
          <option value="">选择已有会话</option>
          {projects.map(p=><option value={p.id} key={p.id}>{p.name}</option>)}
        </select>
        {isBatch?<button disabled={disabled||inProgress||!db.batch.length} onClick={()=>inspect([],true)}>核对整批</button>:
          <button disabled={disabled||inProgress||!fresh.length} onClick={()=>inspect(fresh)}>整理待核与变化 {fresh.length}</button>}
        {item&&<button disabled={disabled||inProgress} onClick={()=>inspect([item])}>复核本条</button>}
        {item&&topics.get(group(item))!.length>1&&<button disabled={disabled||inProgress} onClick={()=>inspect(topics.get(group(item))!)}>复核本组 {topics.get(group(item))!.length}</button>}
        <small>{!projects.length?'可先连接已有项目。浏览无需会话。':owner&&inProgress?'当前会话不可用，可选其他空闲会话只读核对。':'任一空闲会话可只读核对一轮，附历史依据，不改变分工或跟进。'}</small>
      </div>
  return <div class="inventory">
    {header}
    {settings&&<SourceSettings write={write} busy={disabled} close={()=>setSettings(false)}/>}
    {!!missing.length&&<div class="source-gaps" role="status">
      {missing.map(s=><p key={s.name}><strong>{s.name} · {countLabel(s)}</strong>　{s.warning}</p>)}
    </div>}
    <details class={'coverage'+(!db.configured||missing.length?' incomplete':'')}>
      <summary>{!db.configured?'未接入评审来源':missing.length?'部分来源不可读，数量未知':'来源与时间'}
        {db.items.length?' · 已记 '+db.items.length+' 条 · 上次开放或草稿 '+open+' 条':''}</summary>
      {db.sources.map(s=><p key={s.name}>{s.name} · {s.scope} · {countLabel(s)} · {when(s.at)}</p>)}
      <p>读取本人全部开放项及近 30 天更新的合入、关闭与撤回。按原链接合并，先前记录仍保留。</p>
    </details>
    {message}
    {!db.items.length?<article class="start-review">
      <h2>从本人已经提出的 MR 和 CR 开始</h2>
      <p>使用中心配置的 GitLab 和 Gerrit 账号读取本人全部开放项，并核对近 30 天更新的合入、关闭和撤回。</p>
      <small>浏览和读取不会给原会话发消息，也不会订阅评审。</small>
    </article>:<>
      <div class="line change-filters">
        <label>方向 <select aria-label="方向" value={scope} onChange={e=>setScope(e.currentTarget.value)}>
          <option value="">全部</option>
          {db.directions.map(d=><option key={d.name} value={'dir:'+d.name}>{d.name}</option>)}
          <option value="none">未确认关联</option>
        </select></label>
        <label>时间 <select aria-label="更新时间" title="按平台更新时间，近 14 天为近期" value={period} onChange={e=>setPeriod(e.currentTarget.value)}>
          {['全部时间','近期','久未更新','时间未知'].map(name=>
            <option key={name} value={name}>{name==='近期'?'近 14 天':name} {name==='全部时间'?matches.length:matches.filter(r=>age(r)===name).length}</option>)}
        </select></label>
        <label><input type="checkbox" checked={showMerged} onChange={e=>setShowMerged(e.currentTarget.checked)}/> 显示已合入</label>
        <small>{rows.length} 条 · 合入不等于验收</small>
      </div>
      {problems.length>0&&tab!=='判断变化'&&<div class="return-changes">
        <strong>有 {problems.length} 项需要重看</strong>
        <button onClick={()=>{setTab('判断变化');setPeriod('全部时间');setQ('')}}>查看变化 ›</button>
        {problems.slice(0,3).map(r=><div key={r.id}>
          <ReviewLink uri={r.uri} label={short(r)+' '+r.title}/> <button onClick={()=>jump(r)}>查看判断 ›</button>
          <small>{r.stale||r.changed}</small>
        </div>)}
      </div>}
      <div class="line tabs">
        {Object.entries(groups).map(([t,rows])=><button key={t} aria-pressed={tab===t} onClick={()=>{setTab(t);setQ('');setPeriod('全部时间')}}>{t} {rows.length}</button>)}
        <input type="search" aria-label="查找变更" placeholder="标题、仓库、取舍…" value={q} onInput={e=>setQ(e.currentTarget.value)}/>
      </div>
      {folded.length>0&&<button class="covered" onClick={()=>setExpanded(!expanded)}>
        {expanded?'收起':'展开'}已核实替代的 {folded.length} 项
      </button>}
      {isBatch&&<Release key={db.scope} db={db} write={write} busy={disabled}/>}
      <details><summary>按需核对变更</summary>{manual}</details>
      {db.jobs.map(job=><div class="line notice" key={job.turn}>
        <small>等 {projects.find(p=>p.id===job.owner)?.name||'原会话'} 返回 {job.ids.length} 条判断</small>
        <button disabled={disabled} title="不停止原会话" onClick={()=>write({action:'dismiss',id:job.turn})}>停止等待这次整理</button>
      </div>)}
      {db.notice&&!db.jobs.length&&<small class="notice" role="status">{db.notice}</small>}
      {db.incomplete&&!db.jobs.length&&<Original key={db.incomplete.turn} id={db.incomplete.owner} turn={db.incomplete.turn} label="核对未完整读回的回复"/>}
      {!item?<p class="meta">{isBatch&&!db.batch.length?'在变更详情点「加入发布」，可将不同项目放进同一批。':folded.length?'当前范围已全部覆盖，可展开查看依据。':!showMerged&&hidden.size?'当前没有匹配项，可勾选「显示已合入」。':'当前范围没有匹配项。'}</p>:<div class="panes">
        <div class="change-list" aria-label="变更列表">
          {[...topics].map(([name,entries])=>{
            const folded=collapsed.includes(name)
            const merged=!showMerged&&hidden.get(name)?.length
            return <div class="work-section" key={name}>
              <button class="topic" aria-expanded={!folded}
                onClick={()=>setCollapsed(names=>folded?names.filter(n=>n!==name):[...names,name])}>
                <span>{folded?'▸':'▾'} {label(entries[0])}</span>
                <small>{entries.length} 条{merged?' · 另有 '+merged+' 条已合入':''}</small>
              </button>
              {!folded&&entries.map(r=>{
                const linked=related(r)
                return <div class="change-row" aria-current={item===r?'true':undefined} key={r.id}>
                  <div class="review-title">
                    <ReviewLink uri={r.uri} label={r.title}/>
                    {r.stale?<b class="caution">待复核</b>:r.changed?<b class="caution">判断有更新</b>:
                      r.assessment&&!r.assessment.pending&&<small class="impact">{r.assessment.answer}</small>}
                  </div>
                  <div class="review-meta">
                    <small>{r.repo} · </small><ReviewLink uri={r.uri}/><small> → {target(r)}</small>
                    <small> · {age(r)}</small>
                  </div>
                  <div><span class="tag">{states[r.state]}</span>
                    {r.conflict&&<small> 代码冲突</small>}
                    {r.warning&&<small> 来源待核</small>}
                    {r.mark&&<small> {r.mark.choice}</small>}
                    {db.batch.includes(r.id)&&<small> 发布</small>}
                  </div>
                  <div>{linked.length?linked.map(w=>
                    <button key={w.key} class="text-link" title={w.title} onClick={()=>setDetail(w.key)}>
                      关联事项{linked.length>1?' · '+w.title:''}
                    </button>):<small>未确认关联</small>}</div>
                  <button class="inspect-link" disabled={disabled} onClick={()=>jump(r)}>核对详情 ›</button>
                </div>
              })}
            </div>
          })}
        </div>
        <article class="change-detail" ref={detailPanel} tabIndex={-1} key={item.id}>
          <div class="line step">
            <small>第 {index+1} / {rows.length} 条</small>
            <button disabled={disabled||!index} onClick={()=>jump(rows[index-1])}>上一条</button>
            <button disabled={disabled||index===rows.length-1} onClick={()=>jump(rows[index+1])}>下一条</button>
            <button class="batch-add" disabled={disabled} aria-pressed={db.batch.includes(item.id)} onClick={()=>write({action:'batch',id:item.id})}>{db.batch.includes(item.id)?'移出发布':'加入发布'}</button>
          </div>
          <div class="line change-id"><ReviewLink uri={item.uri} label={item.repo+' '+short(item)}/>
            <small>→ {target(item)} · {states[item.state]}</small>
            {item.observed&&Number.isFinite(Date.parse(item.observed))&&<small>平台更新 {when(Date.parse(item.observed))}</small>}
            {item.author&&<small>发起人 {item.author}</small>}
            {item.conflict?<small class="caution">平台报告代码冲突</small>:item.ready&&item.state==='open'&&<small>平台显示可合入</small>}
          </div>
          <h2 class="change-title"><ReviewLink uri={item.uri} label={item.title}/></h2>
          <small>{[item.revision?.slice(0,10),item.patchset&&'补丁集 '+item.patchset,item.ci&&'CI '+item.ci,item.tip&&'目标 '+item.tip.slice(0,10)].filter(Boolean).join(' · ')||'版本待核'}</small>
          {item.changed&&!item.stale&&<div class="updated">
            <strong>判断有更新 · {item.changed}</strong>
            {item.previous&&<Copy value={'上次 · '+item.previous.answer}/>}
            <button disabled={disabled} onClick={()=>write({action:'ack',id:item.id})}>已看过变化</button>
          </div>}
          <GroupFindings key={item.id} item={item} db={db} jump={jump} write={write} busy={disabled}/>
          <Finding key={item.assessment?.turn} item={item} db={db} jump={jump} projects={projects}/>
          {!!projects.length&&<PriorReplies id={item.id}/>}
          <Decision key={item.mark?.at||'new'} item={item} write={write} busy={disabled}/>
          <small>{item.source} · {when(item.checked)}</small>
          {watches.length?watches.map(({p,w})=><p class="meta" key={p.id}>{p.name} · {w.status}{w.afterMerge?' · 合入后 '+w.afterMerge:''}</p>):
            <p class="meta">未在 PMC 登记自动跟进。重新读取后更新。</p>}
          {projects.filter(p=>p.changeIds.includes(item.id)).map(p=><a class="change-link" key={p.id} href={'#'+p.id}>{p.name} ›</a>)}
        </article>
      </div>}
    </>}
    {detailItem&&<WorkDrawer item={detailItem} directions={db.directions} changes={db.items}
      projects={projects} offline={offline} close={()=>setDetail('')}/>}
  </div>
}
