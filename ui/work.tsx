import {useLayoutEffect,useRef} from 'preact/hooks'
import type {Board} from '../board.ts'
import type {Change} from '../changes.ts'
import type {ProjectView} from '../web.ts'
import {ThreadLink,Copy,when} from './shared'

export type Item=Board['items'][number]
type Review=Pick<Change,keyof Board['changes'][number]>
export const states:Record<string,string>={open:'开放',closed:'已关闭',draft:'草稿',merged:'已合入',abandoned:'已撤回',unknown:'未核实'}
export const direction=(name:string)=>'#directions/'+encodeURIComponent(name)

export function reviewNumber(uri:string){
  const url=new URL(uri)
  const path=(url.hash.startsWith('#/c/')?url.hash.slice(1):url.pathname).replace(/\/$/,'')
  const mr=path.match(/\/-\/merge_requests\/(\d+)/)
  const cr=path.match(/^\/(?:c\/(?:.+\/\+\/)?)?(\d+)(?:\/\d+)?$/)
  return mr?'MR !'+mr[1]:cr?'CR '+cr[1]:'评审'
}

export function ReviewLink({uri,label,title}:{uri:string;label?:string;title?:string}){
  return <a class="review-link" href={uri} title={title} target="_blank" rel="noopener noreferrer">
    {label||reviewNumber(uri)} ↗
  </a>
}

function RecordLink({row,uri,batch}:{row?:Review;uri:string;batch?:string}){
  const link=row?.uri||uri
  return <div class="fact">
    <ReviewLink uri={link} label={row?.title||uri}/> {row&&<ReviewLink uri={link}/>}
    {row?<small>{[row.repo,batch&&'批次 '+batch,states[row.state],row.patchset&&'PS '+row.patchset,row.revision?.slice(0,8),row.review,row.ci&&'CI '+row.ci,row.warning].filter(Boolean).join(' · ')}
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
    {p&&<a href={'#'+p.id}>查看记录</a>}
    {msg&&<small>对话最近交代 · {stage}{msg.warning?' · '+msg.warning:''} · {msg.title}</small>}
  </div>
}


export function WorkDrawer({item:w,directions,changes,projects,offline,close}:{
  item:Item;directions:Board['directions'];changes:Review[];projects:ProjectView[];offline:boolean;close:()=>void
}){
  const dialog=useRef<HTMLDialogElement>(null)
  useLayoutEffect(()=>{
    const opener=document.activeElement
    const node=dialog.current!
    node.showModal()
    return ()=>{
      node.close()
      if(opener instanceof HTMLElement&&opener.isConnected)opener.focus({preventScroll:true})
    }
  },[])
  const brief=directions.find(d=>d.name===w.direction)
  const reviews=new Map(changes.map(r=>[r.id,r]))
  const merged=w.changes.filter(r=>reviews.get(r.id)?.state==='merged')
  const record=(r:Item['changes'][number])=><RecordLink key={r.id} row={reviews.get(r.id)} uri={r.uri} batch={r.batch}/>
  return <dialog id="work-drawer" ref={dialog} aria-labelledby="work-title" onCancel={close}
    onClick={e=>{if(e.target===dialog.current&&e.clientX<e.currentTarget.getBoundingClientRect().left)close()}}>
    <div class="drawer-head row">
      <h2 id="work-title">{w.title}</h2>
      <button type="button" onClick={close}>关闭 ×</button>
    </div>
    <div class="drawer-body">
      <a href={direction(w.direction)} onClick={close}>{w.direction} ›</a>
      <small> · 更新于 {when(w.updated)}</small>
      <h3>目标与阶段</h3>
      <p>{brief?.goal||'目标未知'}</p><p>{brief?.phase||'当前阶段未知'}</p>
      <h3>最新结果与证据</h3>
      <Copy rich value={w.result||'结果未知'}/>
      <p>验收 · {w.acceptance||'未知'}</p>
      <Copy rich value={w.evidence||'依据未知'}/>
      <h3>谁在跟 / 下一步</h3>
      <p>{w.owner||'负责人未知'}{w.device&&' · '+w.device}</p>
      {w.decision&&<p class="decide">需要你判断 · {w.decision}</p>}
      {w.waiting&&<p>等待 · {w.waiting}</p>}
      <Copy value={w.next||'下一步未知'}/>
      <h3>相关评审</h3>
      {!w.changes.length&&<small>尚无已确认关联</small>}
      {w.changes.filter(r=>reviews.get(r.id)?.state!=='merged').map(record)}
      {!!merged.length&&<details><summary>已合入 {merged.length} 条 · 合入不等于验收</summary>{merged.map(record)}</details>}
      <h3>原会话</h3>
      {!w.sessions.length&&<small>原会话未知</small>}
      {w.sessions.map(id=><Session key={id} id={id} p={projects.find(p=>p.id===id||p.past?.includes(id))} offline={offline}/>)}
    </div>
  </dialog>
}
