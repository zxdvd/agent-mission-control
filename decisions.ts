import type {Project} from './reviews.ts'
import {changeId} from './changes.ts'
import {links,replyLines} from './followups.ts'

export type Decision={topic:string;reason:string;source:string;turn?:string;at:number;uri?:string;prior?:string;inFlight?:boolean}
type Origin={source:string;turn?:string;at?:number}

// 页面、CLI 和原回复共用这一个操作。只有显式关联的验收可随合入动作撤销。
export function mergeScope(p:Project,uri:string,action:string,reason:string,origin:Origin,version?:number){
  const key=changeId(uri)
  const w=p.reviews?.find(r=>r.id===key)??p.reviewRequests?.find(r=>changeId(r.uri)===key)
  if(!w)throw Error('没有找到本项目已登记的评审。')
  if(version!==undefined&&version!==(w.scopeVersion||0))throw Error('跟进范围已变化，请先读回当前决定。')
  if(origin.turn&&w.scopeAt&&origin.at&&origin.at<w.scopeAt)throw Error('早于当前约定的回复')
  if(action&&'receipt' in w&&w.receipt?.merged)throw Error('已合入，请直接核实实际状态。')
  if((w.afterMerge||'')===action&&(!action?w.cancelled:true))return w
  const prior=w.afterMerge
  w.afterMerge=action||undefined
  w.cancelled=!action||undefined
  w.scopeVersion=(w.scopeVersion||0)+1
  w.scopeAt=origin.at||Date.now()
  let inFlight=!!('marker' in w&&w.marker&&w.receipt?.merged)
  if(!action){
    p.followups=p.followups?.filter(f=>{
      const urls=links(f.reason)
      if(f.review!==key&&!(f.at&&!f.review&&urls.length===1&&urls[0]===w.uri))return true
      if(f.marker){inFlight=true;f.cancelled=true;return true}
      return false
    })
  }
  const topic=action?'合入后 · '+action:'已取消合入后验收'
  ;(p.decisions??=[]).push({...origin,at:origin.at||Date.now(),topic,reason,prior,uri:w.uri,inFlight})
  return w
}
export function rememberDecisions(p:Project,turn:string,result:string,at:number){
  for(const line of replyLines(result)){
    const m=/^【(取消合入后|决定)】([^｜|]+)[｜|](.+)$/.exec(line)
    if(!m)continue
    const topic=m[2].trim(),reason=m[3].trim()
    if(!topic||!reason||p.decisions?.some(d=>d.turn===turn&&(d.topic===topic||d.uri===topic)))continue
    const origin={source:'原会话',turn,at}
    if(m[1]==='决定'){
      if(p.decisions?.findLast(d=>d.topic===topic)?.reason!==reason)(p.decisions??=[]).push({...origin,topic,reason})
    }
    else {
      try{mergeScope(p,topic,'',reason,origin)}
      catch{(p.decisions??=[]).push({...origin,topic:'变更待确认',reason:topic+' · '+reason})}
    }
  }
}

export function bindAcceptance(p:Project,turn:string,merges:string[]=[]){
  for(const row of p.followups||[]){
    if(row.turn!==turn||!row.at&&!row.job)continue
    const ids=links(row.reason).flatMap(uri=>{try{return [changeId(uri)]}catch{return []}})
    const refs=p.reviews?.filter(w=>ids.includes(w.id))||[]
    if(refs.length===1)row.review=refs[0].id
    if(row.job&&!row.review&&merges.length===1)row.review=changeId(merges[0])
    if(row.review&&p.reviews?.find(w=>w.id===row.review)?.cancelled)row.cancelled=true
  }
  p.followups=p.followups?.filter(f=>!f.cancelled||f.marker)
}
