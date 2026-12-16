import {useEffect,useState} from 'preact/hooks'
import type {Board} from '../board.ts'
import type {ProjectView} from '../web.ts'
import {ThreadLink,Copy,when} from './shared'
import {api} from './client'

type Item=Board['items'][number]
type Change=Board['changes'][number]
const state:Record<string,string>={open:'开放',closed:'已关闭',draft:'草稿',merged:'已合入',abandoned:'已撤回',unknown:'未核实'}
const direction=(name:string)=>'#directions/'+encodeURIComponent(name)
function RecordLink({row,uri}:{row?:Change;uri:string}){
  return <div class="fact">
    <a href={row?.uri||uri} target="_blank" rel="noreferrer">{row?.title||uri} ↗</a>
    {row?<small>{[row.repo,state[row.state],row.patchset&&'PS '+row.patchset,row.revision?.slice(0,8),row.review,row.ci&&'CI '+row.ci,row.warning].filter(Boolean).join(' · ')}
      {' · 核对于 '+when(row.checked)}</small>:<small>尚未采集 · 未覆盖</small>}
  </div>
}

function Session({id,p,offline}:{id:string;p?:ProjectView;offline:boolean}){
  const msg=p?.messages?.at(-1)
  const status=!p?'未接入':offline?'连接待核':p.offline?'已断线':p.error?'未读到':p.state?.running||p.last?.busy?'运行中':'已连接'
  const stage=msg?.state==='已入队'?'已入队，未见开跑':msg?.state==='已接收'?'已开跑':
    msg?.state==='已有回复'?(msg.delivered?'已交付':'已有回复，未确认交付'):msg?.state==='未执行'?'未送达':msg?.state
  return <div class="session-line">
    <ThreadLink thread={id}>打开 Codex 对话 · {p?.name||id.slice(0,8)} ↗</ThreadLink>
    <small>{[p?.device==='server'?'中心':p?.device,status,p?.offline&&when(p.lastSeen)].filter(Boolean).join(' · ')}</small>
    {p&&<a href={'#'+id}>查看记录</a>}
    {msg&&<small>对话最近交代 · {stage}{msg.warning?' · '+msg.warning:''} · {msg.title}</small>}
  </div>
}

function Work({w,byId,projects,offline}:{w:Item;byId:Map<string,Change>;projects:ProjectView[];offline:boolean}){
  const states=w.changes.map(r=>state[byId.get(r.id)?.state||'']||'未覆盖')
  const tags=Array.from(new Set(states)).map(s=>states.filter(t=>t===s).length+' '+s)
  return <article class="work-item">
    <div class="row"><a class="route-link" href={direction(w.direction)}>{w.direction} ›</a>
      <small>跟进人 · {w.owner||'未确认'}</small></div>
    <h2>{w.title}</h2>
    {w.decision&&<p class="decide"><b>需要我决定</b>　{w.decision}</p>}
    {w.next&&<p><b>下一步</b>　{w.next}</p>}
    {w.waiting&&<p><b>等待</b>　{w.waiting}</p>}
    <div class="work-tags">
      {w.acceptance&&<strong>{w.acceptance}</strong>}
      {tags.map(s=><span key={s}>{s}</span>)}
      {w.device&&<span>{w.device}</span>}
    </div>
    {w.evidence&&<div class="work-proof"><b>依据</b><Copy value={w.evidence}/></div>}
    <details>
      <summary>查看详情　<small>事项更新于 {when(w.updated)}</small></summary>
      {w.sessions.map(id=><Session key={id} id={id} p={projects.find(p=>p.id===id||p.past?.includes(id))} offline={offline}/>)}
      {w.changes.map(r=><RecordLink key={r.id} row={byId.get(r.id)} uri={r.uri}/>)}
    </details>
  </article>
}

const filters:[string,(w:Item)=>boolean][]=[
  ['需要我决定',w=>!!w.decision],['有人跟进',w=>!!w.owner&&w.acceptance!=='已验收'],['待验收',w=>w.acceptance==='待验收']
]
export function WorkBoard({route,projects,offline}:{route:string;projects:ProjectView[];offline:boolean}){
  const [data,setData]=useState<Board>()
  const [error,setError]=useState('')
  const [busy,setBusy]=useState(false)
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
  async function refresh(){
    setBusy(true)
    try{await api.changes({action:'refresh'});setReload(v=>v+1)}
    catch(e){setError((e as Error).message)}
    finally{setBusy(false)}
  }
  if(!data)return <div role="status">{error||'正在读取工作事项…'}</div>
  const byId=new Map(data.changes.map(r=>[r.id,r]))
  const linked=new Set(data.items.flatMap(i=>i.changes.map(r=>r.id)))
  const other=data.changes.filter(r=>!linked.has(r.id))
  const gaps=offline||error||!data.configured||data.sources.some(s=>s.warning)||data.devices.some(d=>d.status!=='在线')||
    data.items.some(w=>w.changes.some(r=>!byId.has(r.id))||w.sessions.some(id=>!projects.some(p=>p.id===id&&!p.error&&!p.offline)))
  const grouped=route.startsWith('directions')
  const groups=Array.from(new Set(data.items.map(w=>w.direction)))
  const group=groups.find(g=>direction(g)==='#'+route)
  const active=filters.find(([name])=>name===filter)
  const work=(w:Item)=><Work key={w.key} w={w} byId={byId} projects={projects} offline={offline}/>
  return <div id="work-board">
    <div class="row">
      <h1>{group||(grouped?'按方向':'工作台')}</h1>
      <div class="switch-view">
        <a href={grouped?'#':'#directions'}>{grouped?'返回工作台':'按方向查看'} ›</a>
        <a href="#changes">我的变更 ›</a>
      </div>
    </div>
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
    {!grouped&&<>
      <div class="work-filters">{filters.map(([name,test])=>
        <button key={name} aria-pressed={name===filter} onClick={()=>setFilter(name===filter?'':name)}>
          {name}<b>{data.items.filter(test).length||(gaps?'—':0)}</b>
        </button>)}</div>
      <div class="row"><h2>{filter||'全部事项'}</h2>{filter&&<button onClick={()=>setFilter('')}>查看全部</button>}</div>
      {data.items.filter(active?.[1]||(()=>true)).map(work)}
      {active&&!data.items.some(active[1])&&<p>已核实的事项中没有这一类记录。</p>}
    </>}
    {grouped&&<>
      <div class="work-directions"><a href="#directions">全部方向</a>{groups.map(g=><a key={g} aria-current={group===g?'page':undefined} href={direction(g)}>{g}</a>)}</div>
      {groups.filter(g=>!group||group===g).map(g=><div key={g}>
        {!group&&<h2>{g}</h2>}{data.items.filter(w=>w.direction===g).map(work)}
      </div>)}
      {route.includes('/')&&!group&&<p>未找到这个方向，已列出全部方向。</p>}
    </>}
    {!data.items.length&&<article><h2>尚无已确认的工作事项</h2>
      <p>可先查看<a href="#sessions">已连接的对话</a>或<a href="#changes">已采集的变更</a>。</p></article>}
    {!!other.length&&!group&&<details class="unlinked">
      <summary>未关联的变更 · 已知 {other.length} 条 · 跟进人未确认</summary>
      {other.map(row=><RecordLink key={row.id} row={row} uri={row.uri}/>)}
    </details>}
  </div>
}
