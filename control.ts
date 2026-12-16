import {saveItem} from './board.ts'
import {queuedInput} from './reviews.ts'
import type {Delivery} from './followups.ts'
import {createHash} from 'node:crypto'
import type {Store} from './store.ts'
import type {Project} from './reviews.ts'
import {mergeScope} from './decisions.ts'
import type {latest} from './pmc.ts'
import {threadId} from './pmc.ts'

export const operation=Symbol('本次操作')
export const submitting=Symbol('向原会话提交')
type Receipt={key:string;id:string;action:string;hash:string;at:number;state:'待确认'|'已生效'|'已提交'|'已入队'|'已接收'|'已有回复'|'未执行';turn?:string;delivered?:boolean;warning?:string;error?:string;backup?:string}
export type Notice=Pick<Receipt,'key'|'state'|'turn'|'at'|'delivered'|'error'|'warning'> & Partial<Delivery> & {title:string}
export const fingerprint=(value:unknown)=>createHash('sha256').update(JSON.stringify(value)).digest('hex')

export function effective(p:Project){
  return {id:p.id,name:p.name,device:p.device||'server',turn:p.observedReply,
    scope:[...p.reviews||[],...p.reviewRequests||[]].map(w=>({
      uri:w.uri,registered:'seen' in w,comments:'seen' in w&&!w.receipt?.merged,
      ci:!!w.followCI,afterMerge:w.afterMerge||null,cancelled:!!w.cancelled,version:w.scopeVersion||0,
      status:'seen' in w?w.status:w.error||'等待登记'
    })),followups:p.followups?.map(({topic,reason,at,external,status,job})=>({topic,reason,at,external,status,job})),
    decisions:p.decisions?.slice(-10),reports:p.reports?.slice(-5),messages:p.messages}
}

export function record(p:Project,b:any,source:string){
  const field=(key:string,limit=1000)=>{
    const value=b[key]?.trim()
    if(!value||value.length>limit)throw Error(key+' 应填写 1 到 '+limit+' 字符。')
    return value
  }
  if(b.action==='scope'){
    if(!Number.isSafeInteger(b.version)||b.version<0)throw Error('请用 show 核对本条评审的 version。')
    const action=b.afterMerge===null?'':field('afterMerge')
    mergeScope(p,field('uri'),action,field('reason'),{source},b.version)
  }else if(b.action==='decide'){
    const topic=field('topic',120),reason=field('reason')
    if(p.decisions?.findLast(d=>d.topic===topic)?.reason!==reason)
      (p.decisions??=[]).push({topic,reason,source,at:Date.now()})
  }else if(b.action==='report'){
    const title=field('title',120),text=field('text',12000),version=b.version?.trim()
    const previous=p.reports?.findLast(r=>r.title===title)
    if(!previous||previous.text!==text||previous.version!==version)
      (p.reports??=[]).push({title,text,source,version,at:Date.now()})
  }else return false
  return true
}

// 先写意图，再交给原生服务。重试只能查询同一份回执，不能给原会话补发一轮。
export function controls(store:Store,projects:Project[],save:()=>void,action:(body:any)=>Promise<unknown>){
  const keyFor=(k:string)=>'request:'+k
  const find=(id:string)=>projects.find(p=>p.id===id||p.past?.includes(id))
  function read(key:string){return store.get<Receipt|undefined>(keyFor(key),undefined)}
  function persist(r:Receipt){
    const msg=find(r.id)?.messages?.find(m=>m.key===r.key)
    if(msg){Object.assign(msg,{state:r.state,turn:r.turn,delivered:r.delivered,error:r.error,warning:r.warning});save()}
    store.put(keyFor(r.key),r)
  }
  function lookup(key:string){
    const r=read(key)
    if(!r)throw Error('未找到该请求。')
    const p=find(r.id)
    const {hash,...receipt}=r
    return {receipt,current:p&&effective(p)}
  }
  async function submit(body:any){
    const {request:key,...b}=body
    if(typeof key!=='string'||!/^[\w.-]{1,120}$/.test(key))throw Error('请提供唯一的 request 标识。')
    const hash=fingerprint(Object.keys(b).sort().map(k=>[k,b[k]]))
    const prior=read(key)
    if(prior){
      if(prior.hash!==hash)throw Error('请求号已用于其他内容，请核对原回执。')
      return lookup(key)
    }
    const id=['backup','reviewed','item'].includes(b.action)?'':threadId(b.id)
    const r:Receipt={key,id,hash,action:b.action,at:Date.now(),state:'待确认'}
    const p=find(id)
    const sending=['message','start','steer'].includes(b.action)
    let uncertain=b.action==='steer'
    persist(r)
    try{
      if(b.action==='backup')r.backup=store.backup()
      else if(b.action==='item')saveItem(store,b.key,b.patch)
      else if(p&&p.id===id&&record(p,b,b.entry==='web'?'工作台':'CLI'))save()
      else {
        if(sending&&p){
          const rows=p.messages??=[]
          rows.push({key,state:r.state,at:r.at,title:String(b.task||'').slice(0,220)})
          if(rows.length>12){
            const done=rows.findIndex(r=>r.state==='已有回复'||r.state==='未执行')
            if(done>=0)rows.splice(done,1)
          }
          save()
        }
        await action({...b,[operation]:key,[submitting]:(value:boolean)=>{uncertain=value}})
      }
      const fresh=read(key)!
      if(fresh.state==='待确认'&&!fresh.error){
        r.state=sending?'已提交':'已生效'
        if(b.action==='steer'){r.turn=b.turnId;r.state='已接收'}
        persist(r)
      }
    }catch(e){
      const latest=read(key)!
      if(latest.state==='待确认'){
        latest.error=(e as Error).message
        if(!uncertain)latest.state='未执行'
        persist(latest)
      }
    }
    return lookup(key)
  }
  function receive(key:string,turn:string){
    const r=read(key)
    if(!r||r.turn)return
    r.turn=turn
    r.state='已接收'
    delete r.error
    delete r.warning
    persist(r)
  }
  function queued(key:string,delivery:Delivery){
    const r=read(key)!
    if(r.turn)return
    if(delivery.delivery==='queued'){
      r.state='已入队'
      if(delivery.status.includes('失败'))r.warning=delivery.status
    }else{
      r.state=delivery.delivery==='failed'?'未执行':'待确认'
      r.error=delivery.status
    }
    persist(r)
  }
  function observe(p:Project,s:Awaited<ReturnType<typeof latest>>){
    for(const m of p.messages||[]){
      if(!m.turn&&m.marker){
        const input=queuedInput(s,m)
        if(input){
          const waiting=p.awaiting??=[]
          waiting.push({turn:input.turn,blockedGoal:m.blockedGoal,reviewRegistration:true})
          delete m.marker
          receive(m.key,input.turn)
        }
      }
      if(!m.turn||m.state!=='已接收')continue
      const reply=s.history.find(h=>h.turn===m.turn&&h.kind==='回复')
      if(!reply)continue
      const r=read(m.key)
      if(r){r.state='已有回复';r.delivered=!!reply.deliveries?.length;persist(r)}
    }
  }
  return {submit,lookup,receive,observe,queued}
}
