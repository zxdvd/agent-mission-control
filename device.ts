import {authorization,invalidToken} from './auth.ts'
import {uncovered} from './audit.ts'
import {createHash} from 'node:crypto'
import {createRequire} from 'node:module'
import {nativeSession,sessionFile,threadId,readSession,nativeGoal,queuedMarker,queueEmpty,visibleInput} from './pmc.ts'
import {runGoal} from './goal.ts'
import {enqueue} from './reviews.ts'
import {evidence} from './evidence.ts'
import {changeId} from './changes.ts'
import {links} from './followups.ts'
import {toolEvidence} from './clues.ts'
import {validDevice} from './bridge.ts'
import {workspaceInstructions} from './workspace.ts'

type Snapshot=Awaited<ReturnType<typeof nativeSession>>
type Run=ReturnType<typeof runGoal>
const readers=new Map<string,ReturnType<typeof readSession>>()
const active=new Map<string,{id:string;run:Run}>()
const nativeCache=new Map<string,{until:number;data:Promise<Snapshot>}>()
async function read(id:string,display=false){
  const path=sessionFile(id)
  if(!path){
    const previous=nativeCache.get(id)
    if(display&&previous&&Date.now()<previous.until)return previous.data
    const data=nativeSession(id)
    const entry={until:Date.now()+15000,data}
    nativeCache.set(id,entry)
    data.then(s=>{if(s.busy)entry.until=0},()=>{entry.until=0})
    return data
  }
  if(!readers.has(path))readers.set(path,readSession(path))
  try{return await readers.get(path)!()}catch(e){readers.delete(path);throw e}
}

// 平时只传当前摘要及上次读回位置之后的回合。完整正文检索和文件读取由用户按需触发。
function select(s:Snapshot,a:any){
  const {history,turns,...view}=s
  const cursor=a.cursor?history.findLastIndex(i=>i.turn===a.cursor&&i.kind==='回复'):-1
  // 正常读回只看游标后的尾部。还有未确认的投递时才回看对应的旧回合。
  const first=cursor>=0?cursor:a.cursor===''?0:Math.max(0,history.findLastIndex(i=>i.kind==='回复'))
  const tail=history.slice(first)
  if(first>0&&(a.turns.length||a.markers.length)){
    const selected=new Set<string>(a.turns)
    const prior=history.slice(0,first)
    for(const h of prior)if(h.kind==='委托'&&a.markers.some((m:string)=>h.text.startsWith(m+' ')))selected.add(h.turn)
    tail.unshift(...prior.filter(h=>selected.has(h.turn)))
  }
  const rows=tail.map(({cwd,request,...h})=>{
    if(h.kind!=='委托')return h
    const marker=/^\[PMC-(?:review|job|check|note|work)-[a-f0-9]+\] /.exec(h.text)
    if(marker)return {...h,text:marker[0]+visibleInput(h.text),queuedDigest:createHash('sha256').update(h.text).digest('hex')}
    return {...h,text:h.text.startsWith('---\nname: pmc-review-changes')?'---\nname: pmc-review-changes\n':visibleInput(h.text)}
  })
  return {...view,cwd:s.cwd?'原机':'',turns:[],history:rows}
}
function historyFor(s:Snapshot,a:any){
  const rows=s.history.filter(h=>{
    if(a.ids){
      if(h.kind!=='回复')return false
      return a.traces.includes(h.turn)||links(h.text+' '+(h.request||'')).some(uri=>{
        try{return a.ids.includes(changeId(uri))}catch{return false}
      })
    }
    return (!a.turn||h.turn===a.turn)&&(!a.since||Date.parse(h.time)>=a.since)&&
      (!a.query||[h.text,h.request,...h.deliveries||[]].some(t=>t?.toLowerCase().includes(a.query)))&&
      (!(a.filter==='replies'||a.filter==='deliveries')||h.kind==='回复')
  })
  return rows.map(({cwd,...row})=>({...row,text:row.kind==='委托'?visibleInput(row.text):row.text}))
}
function state(run:Run){return {info:run.info,key:run.key,inTurn:run.inTurn}}
async function dispatch(op:string,a:any,send:(m:any)=>void){
  if(op==='tools')return toolEvidence(a.projects,a.targets,a.since)
  if(['pause','steer','approve'].includes(op)){
    const run=active.get(a.token)?.run
    if(!run?.running)throw Error('原回合已结束。')
    if(op==='pause')return run.pause()
    if(op==='approve')return run.approve(a.request,a.accept)
    return run.steer(a.text,a.expected)
  }
  const id=threadId(a.id)
  if(op==='goal')return nativeGoal(id,a.emptyTurn)
  if(op==='empty')return queueEmpty(id)
  if(op==='marker')return queuedMarker(id)
  const s=await read(id,a.display)
  if(op==='uncovered')return uncovered(s.history,a.cursor,a.limit)
  if(op==='read'){
    const managed=[...active].find(([,v])=>v.id===id)
    if(managed)send({token:managed[0],event:'state',...state(managed[1].run)})
    return select(s,a)
  }
  if(op==='earlier'){
    const end=s.turns.findLastIndex(t=>t.turn===a.before)
    if(end<0)throw Error('原会话记录已变化，请刷新。')
    return s.turns.slice(Math.max(0,end-20),end).reverse()
  }
  if(op==='history')return historyFor(s,a)
  if(op==='evidence'){
    try{
      const result=await evidence(s.history.find(h=>h.kind==='回复'&&h.turn===a.turn),a.name)
      return {...result,path:a.name}
    }catch{throw Error('无法在原设备核对这个文件，请检查原回复和当前文件。')}
  }
  if(s.busy||a.turn!==s.turn)throw Error('原设备上的会话已有新进展，请核对后再发送。')
  if(op==='enqueue'){
    const goal=await nativeGoal(id)
    if(goal&&!['complete','blocked'].includes(goal.status))throw Error('原目标已变化，未投递。')
    return enqueue(id,a.message)
  }
  if(op!=='launch')throw Error('未知操作')
  const token=a.token
  const emit=(event:string,data:object)=>send({token,event,...state(run),...data})
  const run=runGoal(id,s,a.task,a.budget,{...a.options,
    inspection:a.options.inspection? a.options.inspection+'\n'+workspaceInstructions:undefined,
    onNotSent:()=>emit('notSent',{}),
    onTurnStart:(turn,blocked)=>emit('start',{turn,blocked}),
    onTurnEnd:(id,turn,ok)=>emit('finish',{id,turn,ok}),
    onFirstTurn:turn=>emit('first',{turn})
  })
  active.set(token,{id,run})
  run.finished.then(()=>{active.delete(token);emit('end',{})})
  return {id:await run.ready,...state(run)}
}

// 连接程序只接原机调用。掉线期间原生会话继续，重新上线由中心按已知回合核对。
export function connectDevice(base:string,name:string){
  if(!validDevice(name))throw Error('请指定简短、唯一的设备名，server 留给中心。')
  const WebSocket=createRequire(import.meta.url)('./vendor/ws.cjs')
  const url=new URL('/device',base)
  url.protocol=url.protocol==='https:'?'wss:':'ws:'
  url.searchParams.set('name',name)
  const headers={Authorization:authorization()}
  let delay=1000
  function connect(){
    const ws=new WebSocket(url.href,{headers,handshakeTimeout:12000})
    let denied=false
    let timer:NodeJS.Timeout
    const ping=()=>{clearTimeout(timer);timer=setTimeout(()=>ws.terminate(),30000)}
    ws.on('open',()=>{delay=1000;ping();console.log(name+' 已连接 PMC')})
    ws.on('ping',ping)
    ws.on('close',()=>{
      clearTimeout(timer)
      if(denied){process.exitCode=1;return}
      setTimeout(connect,delay)
      delay=Math.min(30000,delay*2)
    })
    ws.on('error',(e:Error)=>{
      denied=e.message==='Unexpected server response: 401'
      console.error(denied?invalidToken:'设备暂未连接 '+e.message)
    })
    const send=(m:any)=>{if(ws.readyState===1)ws.send(JSON.stringify(m))}
    ws.on('message',async(raw:Buffer)=>{
      let seq
      try{
        const m=JSON.parse(raw.toString())
        seq=m.seq
        send({seq,result:await dispatch(m.op,m.args,send)})
      }catch(e){send({seq,error:(e as Error).message,code:(e as NodeJS.ErrnoException).code})}
    })
  }
  connect()
}
