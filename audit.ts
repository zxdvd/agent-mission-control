import type {Store} from './store.ts'
import type {Change} from './changes.ts'
import type {Project} from './reviews.ts'
import type {latest} from './pmc.ts'
import {fingerprint} from './control.ts'

type History=Awaited<ReturnType<typeof latest>>['history']
// 仅显式调查时在原机取一页漏项。跳过已结构化的交付、自动回执和盘点自身。
export function uncovered(history:History,cursor:string,limit:number){
  const start=cursor?history.findLastIndex(h=>h.kind==='回复'&&h.turn===cursor):-1
  if(cursor&&start<0)throw Error('未找到上次核对的回合，历史覆盖不完整')
  let to=cursor
  const rows=[]
  for(let i=start+1;i<history.length;i++){
    const h=history[i]
    if(h.kind!=='回复')continue
    to=h.turn
    if(!h.text||h.trigger==='queue'||/^【(?:无需你|等待外部|等待作业|已结|决定|取消合入后|需要你|交付|盘点|发布复核)】/m.test(h.text))continue
    rows.push({turn:h.turn,time:h.time,excerpt:h.text.slice(0,240)})
    if(rows.length===limit)break
  }
  return {rows,to}
}

type Window={key:string;from:string;to:string;project?:string;origin:string}
export type Finding={project?:string;origin:string;source:string;note:string;at:number}
type Read=(id:string,cursor:string,limit:number)=>Promise<ReturnType<typeof uncovered>>
export function investigation(store:Store,read:Read){
  const notes=()=>store.get<Finding[]>('findings',[])
  const position=(key:string)=>store.get('checked:'+key,'')
  function ticket(w:Window){
    const token=fingerprint(w).slice(0,24)
    store.put('window:'+token,w)
    return token
  }
  async function candidates(projects:Project[],items:Change[],limit:number){
    const pending=[],gaps=[]
    for(const p of projects){
      for(const id of [...p.past||[],p.id]){
        if(pending.length>=limit)break
        const key='session:'+id,from=position(key)
        try{
          const {rows,to}=await read(id,from,Math.min(5,limit))
          if(!rows.length){
            if(to!==from&&position(key)===from)store.put('checked:'+key,to)
            continue
          }
          const token=ticket({key,from,to,project:p.id,origin:id})
          pending.push({token,session:id,name:p.name,rows})
        }catch(e){gaps.push({id,reason:(e as Error).message})}
      }
      for(const wait of p.followups||[]){
        if(pending.length>=limit)break
        const decided=p.decisions?.findLast(d=>d.topic===wait.topic)
        if(!wait.proposedAt&&!decided)continue
        const key='question:'+p.id+':'+wait.topic,from=position(key),to=fingerprint([wait.turn,decided?.at,wait.proposedAt])
        if(to===from)continue
        const token=ticket({key,from,to,project:p.id,origin:wait.turn})
        pending.push({token,session:p.id,topic:wait.topic,reason:wait.reason,issue:decided?'已有同名决定，原等待仍在':'只提到复查时间，未正式登记'})
      }
    }
    for(const r of items){
      if(pending.length>=limit)break
      if(r.assessment&&!r.stale&&!r.changed)continue
      const key='review:'+r.id,from=position(key),to=fingerprint([r.revision,r.patchset,r.state,r.stale,r.changed])
      if(from===to)continue
      const token=ticket({key,from,to,origin:r.uri})
      pending.push({token,uri:r.uri,revision:r.revision,patchset:r.patchset,state:r.state,issue:r.stale||r.changed||'缺少判断'})
    }
    return {pending,gaps}
  }
  function reviewed(token:string,note?:string,source?:string){
    const w=store.get<Window|undefined>('window:'+token,undefined)
    if(!w)throw Error('没有这一页调查记录。')
    if(position(w.key)===w.to)return
    if(position(w.key)!==w.from)throw Error('已经核对过更新的材料。')
    if(note){
      if(!source?.trim()||note.length>1000||source.length>500)throw Error('补充线索需说明出处，限 1000 字。')
      store.put('findings',[...notes(),{project:w.project,origin:w.origin,source,note,at:Date.now()}])
    }
    store.put('checked:'+w.key,w.to)
  }
  return {candidates,reviewed,notes}
}
