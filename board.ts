import {changeId,type ChangeView} from './changes.ts'
import {threadId} from './pmc.ts'
import type {Store} from './store.ts'

// 事项只记管理者确认的关联。变更状态和会话状态均在读时取，避免两份事实。
type Item={
  key:string;title:string;direction:string;updated:number
  sessions:string[];changes:{id:string;uri:string}[]
  owner?:string;next?:string;waiting?:string;decision?:string;acceptance?:string;evidence?:string;device?:string
}
const items=(store:Store)=>store.get<Item[]>('items',[])
export function saveItem(store:Store,key:string,patch:Record<string,unknown>){
  if(typeof key!=='string'||!key.trim()||key.length>120||!patch||!Object.keys(patch).length)throw Error('需要稳定事项标识和更新内容。')
  const all=items(store)
  const item:Item=all.find(i=>i.key===key)??{key,title:'',direction:'',sessions:[],changes:[],updated:0}
  for(const [field,value] of Object.entries(patch)){
    if(field==='sessions'||field==='changes'){
      if(!Array.isArray(value)||value.some(v=>typeof v!=='string'))throw Error(field+' 应为原链接数组。')
      if(field==='sessions')item.sessions=[...new Set(value.map(v=>threadId(v)))]
      else item.changes=Array.from(new Map(value.map(uri=>[changeId(uri),uri])).entries(),([id,uri])=>({id,uri}))
    }else if(['title','direction','owner','next','waiting','decision','acceptance','evidence','device'].includes(field)){
      if(value!==null&&typeof value!=='string')throw Error(field+' 应为文本或 null。')
      Object.assign(item,{[field]:value?.trim()||undefined})
    }else throw Error('未知事项字段 '+field)
  }
  if(item.owner==='未确认')delete item.owner
  if(!item.title||!item.direction)throw Error('新事项需要 title 和 direction。')
  item.updated=Date.now()
  store.put('items',[item,...all.filter(i=>i.key!==key)])
}

type Project={id:string;name:string;device?:string}
export function board(store:Store,view:ChangeView,projects:Project[],online:string[],platforms:string[]){
  const work=items(store)
  const seen=store.get<Record<string,number>>('connections',{})
  const names=new Set(['server',...online,...Object.keys(seen),...projects.map(p=>p.device),...work.map(i=>i.device)])
  const devices=Array.from(names).filter((n):n is string=>!!n).map(name=>({
    name,connectedAt:seen[name],status:name==='server'||online.includes(name)?'在线':
      seen[name]||projects.some(p=>p.device===name)?'已断线':'未接入'
  }))
  const sources=platforms.flatMap(name=>[name,name+' 近期完结'].map(label=>view.sources.find(s=>s.name===label)??
    {name:label,at:0,scope:'尚未读取',count:null,warning:'未覆盖'}))
  // 停用某个来源后，它以前留下的记录仍可查，但不能被另一来源的成功刷新背书。
  const known=new Set(view.items.map(c=>c.uri.includes('/-/merge_requests/')?'GitLab':'Gerrit'))
  for(const name of known)if(!platforms.includes(name))
    sources.push({name,at:0,scope:'保留上次记录',count:null,warning:'未接入 · 保留上次记录'})
  return {items:work,devices,configured:!!platforms.length,sources,
    sessions:projects.map(({id,name,device})=>({id,name,device:device||'server'})),
    changes:view.items.map(({id,title,uri,state,review,revision,patchset,ci,checked,observed,warning,repo})=>
      ({id,title,uri,state,review,revision,patchset,ci,checked,observed,warning,repo}))}
}
export type Board=ReturnType<typeof board>
