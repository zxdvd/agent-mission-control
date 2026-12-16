import {useEffect,useState} from 'preact/hooks'
import type {Board} from '../board.ts'
import type {ProjectView} from '../web.ts'
import {when} from './shared'
import {api} from './client'
import {direction,ReviewLink,states,WorkDrawer,type Item} from './work'

type Change=Board['changes'][number]
const sections=['需要你判断','进行中 / 等待','最近交付','下一步']
function section(w:Item){
  if(w.decision)return 0
  if(w.waiting)return 1
  if(w.stage==='已交付'||w.acceptance==='已验收')return 2
  return w.stage==='下一步'?3:1
}

function Work({w,byId,open,overview}:{w:Item;byId:Map<string,Change>;open:()=>void;overview:boolean}){
  const visible=w.changes.filter(r=>byId.get(r.id)?.state!=='merged')
  const merged=w.changes.length-visible.length
  const status=w.acceptance||(w.decision?'待你决定':w.waiting?'等待中':w.stage||'状态未知')
  return <div class="work-item">
    <div class="work-tags">
      {overview&&<a class="route-link" href={direction(w.direction)}>{w.direction} ›</a>}
      <button type="button" class="text-link" onClick={open}>{w.title}</button>
      <span class={w.decision?'tag attention':'tag'}>{status}</span>
    </div>
    <div class="work-result">
      {w.decision&&<p class="decide">{w.decision}</p>}
      <p class={w.result?'':'meta'}>{w.result||'结果未知'}</p>
      {w.waiting&&<p class="meta">等待 · {w.waiting}</p>}
    </div>
    <div class="work-owner"><b>{w.owner||'负责人未知'}</b><p>{w.next||'下一步未知'}</p></div>
    <div class="work-links">
      {visible.map(r=>{
        const row=byId.get(r.id)
        return <span key={r.id}><ReviewLink uri={row?.uri||r.uri} title={row?.title}/>
          {row?.state!=='open'&&<small> {row?states[row.state]:'未覆盖'}</small>}</span>
      })}
      {!!merged&&<button class="text-link" onClick={open}>已合入 {merged}</button>}
      {!w.changes.length&&<small>尚无已确认关联</small>}
    </div>
  </div>
}

const filters:[string,(w:Item)=>boolean][]=[
  ['需要我决定',w=>!!w.decision],['有人跟进',w=>!!w.owner&&w.acceptance!=='已验收'],['待验收',w=>w.acceptance==='待验收']
]
export function WorkBoard({route,projects,offline}:{route:string;projects:ProjectView[];offline:boolean}){
  const [data,setData]=useState<Board>()
  const [error,setError]=useState('')
  const [busy,setBusy]=useState(false)
  const [detail,setDetail]=useState('')
  const [filter,setFilter]=useState('')
  const [reload,setReload]=useState(0)
  useEffect(()=>{
    let active=true,reading=false
    async function load(){
      if(reading||document.hidden)return
      reading=true
      try{const result=await api.board();if(active){setData(result);setError('')}}
      catch{if(active)setError('工作台未连上，仅保留上次读到的内容。')}
      finally{reading=false}
    }
    load()
    const timer=setInterval(load,5000)
    document.addEventListener('visibilitychange',load)
    return ()=>{active=false;clearInterval(timer);document.removeEventListener('visibilitychange',load)}
  },[reload])
  // 默认打开的方向也写入地址，避免其他方向更新把当前页切走。
  useEffect(()=>{
    if(route==='directions'&&data?.directions.length&&location.hash==='#directions')
      location.replace(direction(data.directions[0].name))
  },[route,data])
  async function refresh(){
    setBusy(true)
    try{await api.changes({action:'refresh'});setReload(v=>v+1)}
    catch(e){setError((e as Error).message)}
    finally{setBusy(false)}
  }
  if(!data)return <div role="status">{error||'正在读取工作事项…'}</div>
  const byId=new Map(data.changes.map(r=>[r.id,r]))
  const linked=new Set(data.items.flatMap(i=>i.changes.map(r=>r.id)))
  const other=data.changes.filter(r=>!linked.has(r.id)&&r.state!=='merged')
  const gaps=offline||error||!data.configured||data.sources.some(s=>s.warning)||data.devices.some(d=>d.status!=='在线')||
    data.items.some(w=>w.changes.some(r=>!byId.has(r.id))||w.sessions.some(id=>!projects.some(p=>(p.id===id||p.past?.includes(id))&&!p.error&&!p.offline)))
  const grouped=route.startsWith('directions')
  const group=grouped?(data.directions.find(g=>direction(g.name)==='#'+route)||data.directions[0]):undefined
  const active=!grouped&&filters.find(([name])=>name===filter)
  const rows=data.items.filter(w=>group?w.direction===group.name:!active||active[1](w))
  const detailItem=data.items.find(w=>w.key===detail)
  return <div id="work-board">
    <h1>{grouped?'工作方向'+(group?' / '+group.name:''):'总览'}</h1>
    {error&&<p role="alert">{error}</p>}
    <details class={'coverage-panel'+(gaps?' incomplete':'')}>
      <summary>{gaps?'部分未覆盖':'设备与来源'} · {data.devices.map(d=>(d.name==='server'?'中心':d.name)+' '+(offline||error?'状态待核':d.status)).join('、')}
        {!data.configured?' · 未接入评审来源':data.sources.some(s=>s.warning)?' · 来源未查全':' · 查看采集时间'}</summary>
      {data.devices.map(d=><p key={d.name}>{d.name==='server'?'中心':d.name} · {offline||error?'上次记录为':''}{d.status}{d.connectedAt?' · 最近连接于 '+when(d.connectedAt):''}</p>)}
      {data.sources.map(s=><p key={s.name}>{s.name} · {s.warning||s.scope} {s.at?when(s.at):''}</p>)}
      <p>断线或未查全时保留上次记录。</p>
      <a href="#sessions">查看已连接的对话</a>
      {data.configured?<button onClick={refresh} disabled={busy||offline}>{busy?'正在读取…':'刷新变更'}</button>:<a href="#changes">设置来源</a>}
    </details>
    {group&&<>
      <div class="work-directions" aria-label="切换工作方向">
        {data.directions.map(g=><a key={g.name} aria-current={g===group?'page':undefined} href={direction(g.name)}>{g.name}</a>)}
      </div>
      {route.includes('/')&&direction(group.name)!=='#'+route&&<p>未找到这个方向，已显示 {group.name}。</p>}
      <div class="brief">
        <p><b>目标</b>{group.goal||'未知'}</p><p><b>当前阶段</b>{group.phase||'未知'}</p>
      </div>
    </>}
    {!grouped&&<div class="work-filters">{filters.map(([name,test])=>
      <button key={name} aria-pressed={name===filter} onClick={()=>setFilter(name===filter?'':name)}>
        {name} <b>{data.items.filter(test).length||(gaps?'—':0)}</b>
      </button>)}
      {filter&&<button onClick={()=>setFilter('')}>查看全部</button>}
    </div>}
    {!!data.items.length&&sections.map((label,i)=>{
      const subset=rows.filter(w=>section(w)===i)
      if(!subset.length&&(!grouped||active))return null
      return <div class="work-section" key={label}>
        <h2>{label} <span>{subset.length|| (gaps?'—':0)}</span></h2>
        {subset.map(w=><Work key={w.key} w={w} byId={byId} open={()=>setDetail(w.key)} overview={!grouped}/>)}
        {!subset.length&&<p class="empty-row">{gaps?'暂无已确认记录，覆盖不完整。':i===0?'暂无必须由你决定的事项。':'暂无已确认记录。'}</p>}
      </div>
    })}
    {active&&!rows.length&&<p>已核实的事项中没有这一类记录。</p>}
    {!data.items.length&&<article><h2>尚无已确认的工作事项</h2>
      <p>可先查看<a href="#sessions">已连接的对话</a>或<a href="#changes">已采集的变更</a>。</p></article>}
    {!!other.length&&!grouped&&<details class="unlinked">
      <summary>未关联的变更 · 已知 {other.length} 条 · 跟进人未确认</summary>
      {other.map(row=><div class="fact" key={row.id}><ReviewLink uri={row.uri} label={row.title}/> <ReviewLink uri={row.uri}/>
        <small>{row.repo} · {states[row.state]}</small></div>)}
    </details>}
    {detailItem&&<WorkDrawer item={detailItem} directions={data.directions} changes={data.changes} projects={projects}
      offline={offline||!!error} close={()=>setDetail('')}/>}
  </div>
}
