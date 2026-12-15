import {openDesk} from './manager.ts'
import {invalidToken,workspaceAuth} from './auth.ts'
import {investigation,uncovered} from './audit.ts'
import {createHub,disconnected} from './bridge.ts'
import {controls,operation,effective,record,submitting} from './control.ts'
import { choices, reviewInbox, reviewPrompt } from './review-source.ts'
import { checks, followUpPrompt, recoveryPrompt } from './followups.ts'
import { evidence } from './evidence.ts'
import { lastReply, checkDue, checkReviews, pending, reconcile, watch, send, routeDelivery, type Project } from './reviews.ts'
import { createServer } from 'node:http'
import { mkdirSync, readFileSync } from 'node:fs'
import { openStore } from './store.ts'
import { nativeGoal as localGoal, nativeSession, queuedMarker as localMarker, queueEmpty as localEmpty, readSession, sessionFile, threadId, visibleInput } from './pmc.ts'
import { runGoal } from './goal.ts'
import { connectCodex, localSocket } from './native.ts'
import { changeId, affectedBy, openChanges, reviewHistory } from './changes.ts'
import { toolEvidence } from './clues.ts'
import { collectChanges, lookupChange, checkTargets, hasSources, saveSources, sourceSettings } from './inventory.ts'

import { dataDir as dir, ownerGuide } from './workspace.ts'
mkdirSync(dir, { recursive: true })
const authorized=workspaceAuth()
const changes=openChanges(dir)
const inspectionKey=Symbol('只读盘点')
const store=openStore(dir)
const projects=store.get<Project[]>('projects',[])
function save(){store.put('projects',projects)}
const desk=openDesk(store,projects,changes.view)
const control=controls(store,projects,save,async body=>body.action==='reviewed'
  ?audit.reviewed(body.token,body.note,body.source):action(body))
const audit=investigation(store,async(id,cursor,limit)=>where(id)?
  hub.call(where(id)!,'uncovered',{id,cursor,limit}):uncovered((await localRead(id,true)).history,cursor,limit))
const hub=createHub(authorized)
const owner=(id:string)=>projects.find(p=>p.id===id||p.past?.includes(id))
const where=(id:string)=>owner(id)?.device
const nativeGoal:typeof localGoal=(id,emptyTurn)=>where(id)?hub.call(where(id)!,'goal',{id,emptyTurn}):localGoal(id,emptyTurn)
const queuedMarker:typeof localMarker=id=>where(id)?hub.call(where(id)!,'marker',{id}):localMarker(id)
const queueEmpty:typeof localEmpty=id=>where(id)?hub.call(where(id)!,'empty',{id}):localEmpty(id)
routeDelivery((device,id,turn,message)=>hub.call(device,'enqueue',{id,turn,message}))
const runs = new Map<string,ReturnType<typeof runGoal>>()
type Snapshot = Awaited<ReturnType<typeof nativeSession>>
const cache = new Map<string, (display?:boolean)=>Promise<Snapshot>>()
async function localRead(id:string,display:boolean) {
    if (!cache.has(id)) {
      const file=sessionFile(id)
      let pending:ReturnType<typeof nativeSession>|undefined
      let last:Snapshot|undefined
      let until=0
      cache.set(id,file?readSession(file):(display)=>{
        if(display && last && Date.now()<until && !pending) return Promise.resolve(last)
        return pending??=nativeSession(id).then(async s=>{
          // 空会话绑定时没有日志。首轮落盘后改读日志，保留原生触发来源与用量。
          if (s.turn && (last?.turn!==s.turn || last.busy && !s.busy)) {
            const path=sessionFile(id)
            if (path) {
              const read=readSession(path)
              const logged=await read()
              // 刚开工时摘要可能暂报中断。托管连接和日志都确认同一轮仍在写，保留其登记资格。
              const writer=runs.get(id)
              const writing=logged.busy && writer?.inTurn && writer.info.turnId===logged.turn
              if (logged.turn===s.turn && (logged.phase===s.phase || writing)) {
                cache.set(id,read)
                return logged
              }
            }
          }
          last=s
          until=Date.now()+(s.busy?0:15000)
          return s
        }).finally(()=>{pending=undefined})
      })
    }
    return cache.get(id)!(display)
}
type Last=Omit<Snapshot,'history'|'turns'|'goalRevision'>
type Confirmed={at:number;last:Last}
function rememberLast(id:string,s:Snapshot){
  const {history,turns,goalRevision,...last}=s
  const before=store.get<Confirmed|undefined>('last:'+id,undefined)
  if(before&&before.last.turn===last.turn&&before.last.updated===last.updated&&before.last.phase===last.phase&&Date.now()-before.at<30000)return
  store.put('last:'+id,{at:Date.now(),last:{...last,cwd:'',progress:'',request:'',result:last.result.slice(0,12000),previous:last.previous.slice(0,12000)}})
}
async function snapshot(id:string,display=false,device=where(id)):Promise<Snapshot>{
  try {
    const p=owner(id)
    const mail=desk.pending(id).map(r=>r.s)
    const jobs=changes.view().jobs.filter(j=>j.owner===id)
    const session=device?await hub.call<Snapshot>(device,'read',{
      id,display,cursor:p?.observedReply,turns:[...mail.flatMap(s=>s.turn?[s.turn]:[]),...p?.messages?.filter(m=>m.state==='已接收').map(m=>m.turn)||[],...p?.awaiting?.map(a=>a.turn)||[],...jobs.map(j=>j.turn)],
      markers:[...mail.flatMap(s=>s.marker?[s.marker]:[]),...(p?pending(p).map(w=>w.marker):[]),...jobs.map(j=>j.turn),...p?.messages?.flatMap(m=>m.marker?[m.marker]:[])||[]]
    }):await localRead(id,display)
    if(p&&p.id===id){
      control.observe(p,session)
      if(desk.observe(p,session))save()
    }
    if(device&&p)rememberLast(id,session)
    for (const job of jobs) {
      const turn=job.turn.startsWith('[PMC-work-')
        ? mail.find(s=>s.marker===job.turn)?.turn
        : job.turn.startsWith('[PMC-review-')
          ? session.history.find(h=>h.kind==='委托'&&h.trigger==='queue'&&h.text.startsWith(job.turn+' '))?.turn
          : job.turn
      if (!turn) continue
      const reply=session.history.find(h=>h.kind==='回复'&&h.turn===turn)
      if (reply) changes.receive(id,job.turn,reply.text,turn)
      else if(session.recent.some(r=>r.turn===turn&&r.phase!=='running'))changes.receive(id,job.turn,'',turn)
    }
    return session
  } catch (e) { cache.delete(id); throw e }
}

// 原生目标独立于 Web 进程。只读计数，不恢复线程，也不让每次页面刷新都启动 CLI。
type Goal=Awaited<ReturnType<typeof nativeGoal>>
const goals=new Map<string,{turn:string,revision:number,at:number,read:Promise<Goal|undefined>}>()

// 暂停和清除不一定有新回合或落盘日志。共用一个只读通知连接，不恢复任何线程。
let listener: ReturnType<typeof connectCodex> | undefined
function observeChanges() {
  if (!projects.some(p=>!p.device)) return listener?.close()
  if (listener) return
  const socket=localSocket()
  if (!socket) return
  goals.clear()
  const connection=connectCodex(undefined,({method,params})=>{
    if (method==='thread/goal/updated' || method==='thread/goal/cleared') goals.delete(params.threadId)
  },undefined,socket)
  listener=connection
  connection.ready.catch(()=>connection.close())
  connection.finished.then(()=>{listener=undefined; goals.clear()})
}

async function observedGoal(id:string,s:Awaited<ReturnType<typeof snapshot>>) {
  if (s.busy || !s.checkGoal) return
  let entry=goals.get(id)
  if (!entry || entry.turn!==s.turn || entry.revision!==s.goalRevision || Date.now()-entry.at>=60000) {
    entry={turn:s.turn,revision:s.goalRevision,at:Date.now(),read:nativeGoal(id,s.result?undefined:s.turn).catch(()=>undefined)}
    goals.set(id,entry)
  }
  return entry.read
}
const stopped=(status?:string)=>status==='paused'||status==='budgetLimited'||status==='usageLimited'

async function list() {
  observeChanges()
  const reviewAvailable=hasSources()
  const findings=audit.notes()
  return Promise.all(projects.map(async p => {
    const linked=changes.view().items.filter(r=>
      r.owners?.some(owner=>owner===p.id||p.past?.includes(owner))||
      p.reviews?.some(w=>w.id===r.id))
    const changeIds=linked.map(r=>r.id)
    const stale=linked.filter(r=>r.stale||r.changed).length
    const project=(offline=false,lastSeen?:number)=>({
      id:p.id,name:p.name,device:p.device||'server',offline,lastSeen,
      manager:p.id===desk.view().manager,work:desk.view().items.filter(w=>w.manager===p.id),
      findings:findings.filter(r=>r.project===p.id),decisions:p.decisions,reports:p.reports,messages:p.messages,
      reviewAvailable,recovery:p.recovery,past:p.past,reviewRequests:p.reviewRequests,
      followups:p.followups,dismissedTurn:p.dismissedTurn,
      reviews:p.reviews?.map(({id,title,uri,status,checked,warning,bots,followCI,afterMerge,cancelled,scopeVersion,marker,delivery,receipt})=>
        ({id,title,uri,status,checked,warning,bots,followCI,afterMerge,cancelled,scopeVersion,marker,delivery,receipt}))
    })
    const run = runs.get(p.id)
    const state = run && {...run.info, running:run.running, inTurn:run.inTurn}
    try {
      const session = await snapshot(p.id,!state?.running)
      if (reconcile(p,session)) save()
      const {history, turns, goalRevision, ...last} = session
      const observed=state?.running ? undefined : await observedGoal(p.id,session)
      const goal=observed ?? undefined
      // 明确清除目标时只保留历史。读取失败时沿用已有状态。
      if (observed===null) last.objective=''
      const staleGoal=observed!==undefined && !state?.message && !state?.error && state?.status!==goal?.status
      const local=!state?.running && (staleGoal || (state?.turnId && state.turnId!==last.turn)) ? undefined : state
      const canResume = !process.env.PMC_CODEX_REMOTE && !local?.running && !last.busy &&
        !!p.managedGoal && goal?.key===p.managedGoal && (goal.status==='paused' || goal.status==='active') &&
        (last.phase==='aborted' || last.phase==='completed')
      return {...project(),changeIds,stale, error:!last.result && !local?.error ? goal?.failure : undefined, state:local, goal, last, canResume}
    } catch (e) {
      if(p.device){
        const previous=store.get<Confirmed|undefined>('last:'+p.id,undefined)
        const offline=!hub.online(p.device)
        return {...project(offline,previous?.at),changeIds,stale,canResume:false,state:undefined,goal:undefined,
          last:previous?.last,error:offline?undefined:(e as Error).message}
      }
      return {...project(),changeIds,stale,canResume:false,state,goal:undefined,last:undefined,error:(e as Error).message}
    }
  }))
}

// 以已显示的最早一轮为界。读回期间原会话仍可继续，不按页码猜测位置。
async function earlierTurns(params: URLSearchParams) {
  const id = threadId(params.get('id') || '')
  if (!projects.some(p=>p.id === id)) throw Error('未连接这个会话。')
  const before = params.get('before')
  if(where(id))return hub.call<Snapshot['turns']>(where(id)!,'earlier',{id,before})
  const {turns} = await snapshot(id, true)
  const end = turns.findLastIndex(row => row.turn === before)
  if (end < 0) throw Error('原会话记录已变化，请刷新后重试。')
  return turns.slice(Math.max(0,end-20),end).reverse()
}

async function toolsFor(selected:Project[],targets:Parameters<typeof toolEvidence>[1],since=0){
  const result=await toolEvidence(selected.filter(p=>!p.device),targets,since)
  if(!targets)return result
  for(const device of new Set(selected.map(p=>p.device))){
    if(!device)continue
    const group=selected.filter(p=>p.device===device).map(({id,past,name})=>({id,past,name}))
    try{
      const remote=await hub.call<typeof result>(device,'tools',{projects:group,targets,since})
      result.clues.push(...remote.clues)
      result.unavailable.push(...remote.unavailable)
    }catch{result.unavailable.push(...group.map(p=>p.name))}
  }
  return result
}
async function search(params: URLSearchParams) {
  const raw=(params.get('q')||'').trim()
  const query=raw.toLowerCase()
  const offset = Math.max(0,Number(params.get('offset')) || 0)
  const filter=params.get('kind')
  const turn=params.get('turn')
  const since=Number(params.get('since'))
  const hits = [], missing = []
  for (const p of projects) {
    if (params.get('id') && params.get('id') !== p.id) continue
    // 决定和明确保存的短报告在原设备离线时仍可检索。不计作原生交付。
    if(!turn&&(!filter||filter==='all')){
      const records=[
        ...p.decisions?.map(d=>({kind:'决定',at:d.at,text:[d.topic,d.reason,d.uri,d.source].filter(Boolean).join(' · ')}))||[],
        ...p.reports?.map(r=>({kind:'短报告',at:r.at,text:[r.title,r.version,r.text].filter(Boolean).join(' · ')}))||[]
      ]
      for(const r of records){
        if(r.at<since||!r.text.toLowerCase().includes(query))continue
        const item:Snapshot['history'][number]={...r,turn:'',time:new Date(r.at).toISOString(),trigger:'workspace'}
        hits.push({...item,reply:undefined,name:p.name,id:p.id,source:p.id,recoveredBy:undefined})
      }
    }
    for (const source of [...p.past||[],p.id]) {
      try {
        const history=p.device?await hub.call<Snapshot['history']>(p.device,'history',{id:source,turn,since,query,filter}):(await snapshot(source)).history
        for (const item of history) {
          if (turn && turn!==item.turn) continue
          if (since>0 && !(Date.parse(item.time)>=since)) continue
          if (filter==='replies' && item.kind!=='回复') continue
          const recoveredBy=p.recovery?.startedTurn===item.turn?p.recovery.source:undefined
          if (filter==='deliveries') {
            for(const text of item.deliveries?.toReversed()||[]) if (text.toLowerCase().includes(query))
              hits.push({...item,kind:'交付',text,reply:item.text,name:p.name,id:p.id,source,recoveredBy})
          } else {
            const text = item.kind === '委托' ? visibleInput(item.text) : item.text
            if (text.toLowerCase().includes(query) || item.request?.toLowerCase().includes(query))
              hits.push({...item,text,name:p.name,id:p.id,source,recoveredBy,reply:undefined})
          }
        }
      } catch { missing.push(p.name) }
    }
  }
  hits.reverse().sort((a,b)=>(Date.parse(b.time)||0)-(Date.parse(a.time)||0))
  const limit=25
  const selected=projects.filter(p=>!params.get('id')||params.get('id')===p.id)
  const tools=await toolsFor(selected,!turn&&!offset&&(!filter||filter==='all')?raw:'',since)
  return {total:hits.length, hits:hits.slice(offset,offset+limit), missing, limit,...tools}
}

async function preview(params: URLSearchParams) {
  const source = threadId(params.get('source') || '')
  if (!projects.some(p => p.id === source || p.past?.includes(source))) throw Error('未连接这个会话。')
  if(where(source))return hub.call<Awaited<ReturnType<typeof evidence>>>(where(source)!,'evidence',{id:source,turn:params.get('turn'),name:params.get('name')})
  if (process.env.PMC_CODEX_REMOTE) throw Error('远端会话请在原设备查看文件。')
  const { history } = await snapshot(source, true)
  const reply = history.find(item => item.kind === '回复' && item.turn === params.get('turn'))
  try {
    return await evidence(reply, params.get('name') || '')
  } catch (e) {
    if (e instanceof Error && 'code' in e) throw Error('无法读取当前文件，请核对原工作目录和路径。')
    throw e
  }
}

const starting = new Set<string>()
const checking=new Map<string, Promise<void>>()
function launch(p:Project, s:Snapshot, task:string, budget:number|null, options:Parameters<typeof runGoal>[4] & {key?:string;review?:ReturnType<typeof changes.prepare>}) {
  const reviewEnabled = hasSources() && !process.env.PMC_CODEX_REMOTE &&
    (options.mode === 'goal' || options.mode === 'message')
  const start:typeof runGoal=p.device?(id,s,task,budget,options)=>hub.launch(p.device!,id,s.turn,task,budget,options):runGoal
  const run=start(p.id,s,task,budget,{
    ...options, managedGoal:p.managedGoal, inspection:options.review?.text,
    reviewPrompt: reviewEnabled && !options.resume ? reviewPrompt : undefined,
    onTurnStart(turn,blockedGoal){
      if(options.key)control.receive(options.key,turn)
      if (options.review) return changes.expect(options.review,p.id,turn)
      p.awaiting??=[]
      if (!p.awaiting.some(item=>item.turn===turn)) {
        const reviewRegistration = reviewEnabled && (options.mode === 'goal' || !!blockedGoal)
        p.awaiting.push({turn,blockedGoal,noSchedule:options.mode==='unblock'||undefined,reviewRegistration:reviewRegistration||undefined})
        save()
      }
    },
    onTurnEnd(active,turn,ok){
      if (!ok) {
        if (options.review) return changes.receive(active,turn,'')
        p.awaiting=p.awaiting?.filter(item=>item.turn!==turn)
        save()
        return
      }
      if (runs.get(active)!==run) return
      snapshot(active).then(last=>{
        if (runs.get(active)!==run) return
        if (reconcile(p,last)) save()
        if (p.reviewRequests?.some(row=>!row.error)) void check(p)
      }).catch(e=>console.error('本轮交代读取失败',e.message))
    }
  })
  return run
}

// 原委托、回执和恢复后的原生目标都沿用同一套收尾，页面关闭时也读取结果。
function track(p:Project, run:ReturnType<typeof runGoal>) {
  const id=p.id
  goals.delete(id)
  runs.set(id,run)
  run.finished.then(async()=>{
    const last=await snapshot(id)
    if (runs.get(id)!==run || p.id!==id) return
    if (reconcile(p,last)) save()
    await recover(p)
  }).catch(e=>console.error('本轮结果读取失败',e.message))
}

async function recover(p:Project) {
  const {id,recovery}=p
  if (recovery?.state!=='pending' || !projects.includes(p) || starting.has(id) || runs.get(id)?.running) return
  starting.add(id)
  try {
    const s=await snapshot(id)
    if (p.recovery!==recovery || !projects.includes(p)) return
    if (s.turn!==recovery.turn || s.phase!=='completed' || s.busy || !p.managedGoal)
      throw Error('会话已有变化，未自动恢复。')
    recovery.state='submitted'
    save() // 先消费请求。进程中断不重发。
    const run=launch(p,s,'恢复原目标',null,{
      mode:'unblock',reminded:runs.get(id)?.info.reminded,
      onFirstTurn(turn){
        recovery.state='started'
        recovery.startedTurn=turn
        save()
      }
    })
    track(p,run)
    await run.ready
  } catch (e) {
    recovery.state='failed'
    recovery.error=(e as Error).message
  } finally {
    save()
    starting.delete(id)
  }
}

// 登记写入沿用同一处归属、冲突和去重判断。
function registerWatches(p:Project, thread:string, rows:NonNullable<Project['reviews']>) {
  if (!projects.includes(p) || p.id!==thread) throw Error('项目负责人已变化，请重新核对。')
  const ids=new Set(rows.map(w=>w.id))
  if (projects.some(other=>other!==p && other.reviews?.some(w=>ids.has(w.id))))
    throw Error('评审已有其他跟进会话，请重新选择。')
  const added=rows.filter(row=>!p.reviews?.some(w=>w.id===row.id))
  if (added.length) p.reviews=[...(p.reviews || []), ...added]
  p.reviewRequests=p.reviewRequests?.filter(row=>!p.reviews?.some(w=>w.uri===row.uri))
  save()
}

async function registerRequested(p:Project, id:string, retry:boolean) {
  const requests=p.reviewRequests?.filter(row=>retry || !row.error) || []
  if (!requests.length) return
  for (const row of requests) {
    if (!projects.includes(p) || p.id!==id || !p.reviewRequests?.includes(row)) continue
    try {
      if (p.reviews?.some(w=>w.uri===row.uri)) {
        p.reviewRequests=p.reviewRequests.filter(request=>request!==row)
        continue
      }
      const registered=await watch(row.uri,row.afterMerge,row.followCI)
      if (!p.reviewRequests?.includes(row)) continue
      if (registered.uri!==row.uri) throw Error('评审原链接已变化，请核对。')
      Object.assign(registered,{cancelled:row.cancelled,scopeAt:row.scopeAt,scopeVersion:row.scopeVersion,afterMerge:row.afterMerge})
      registerWatches(p,id,[registered])
    } catch (e) {
      row.error=(e as Error).message
    }
  }
  save()
}

async function check(p:Project, startup=false, retry=false){
  const id=p.id
  // 页面要求立即检查时，先等正在进行的后台读取结束，再按最新来源与暂停状态核实。
  if (retry) await checking.get(id)
  if (!projects.includes(p) || p.id!==id) return
  const current=checking.get(id)
  if (current) return current
  const task=checkProject(p,startup,retry).finally(()=>checking.delete(id))
  checking.set(id,task)
  return task
}

async function checkProject(p:Project, startup:boolean, retry:boolean) {
  const id=p.id
  try {
    if(!runs.get(id)?.running&&(!p.device||hub.online(p.device))&&reconcile(p,await snapshot(id)))save()
    await registerRequested(p,id,retry)
    if(p.device&&!hub.online(p.device)){
      for(const {s} of desk.pending(id))if(!s.marker)s.status='原设备离线，待重新核实'
      desk.save()
      await checkReviews(p,async()=>{throw Error(disconnected)},()=>disconnected,save,undefined,changes,true)
      save()
      return
    }
    let hold=''
    const busy=()=>hold||p.recovery?.state==='pending'||p.id!==id||!projects.includes(p)||starting.has(id)||!!runs.get(id)?.running
    const read=async(delivering=false):Promise<Snapshot & {blockedGoal?:string}>=>{
      hold=''
      const s=await snapshot(id)
      if (!delivering || busy() || s.busy || (s.turn && s.phase!=='completed')) return s
      if (reconcile(p,s)) save()
      // 只在有新消息时查原生状态。旧标记仅约束对应事项，不能凭超时认定已出队。
      if ((pending(p).some(row=>row.delivery!=='failed') || desk.pending(id).some(({s})=>s.marker&&!s.turn) ||
           p.messages?.some(m=>m.marker&&!m.turn)) && await queueEmpty(id)!==true)
        hold='上一条消息仍在队列或无法核实，请到项目中检查'
      let blockedGoal:string|undefined
      if (!hold) {
        try {
          const goal=await nativeGoal(id)
          goals.set(id,{turn:s.turn,revision:s.goalRevision,at:Date.now(),read:Promise.resolve(goal)})
          if (!process.env.PMC_CODEX_REMOTE && goal?.status==='blocked' && goal.key===p.managedGoal) blockedGoal=goal.key
          if (stopped(goal?.status)) hold='原目标已暂停或用量受限'
          else if (goal && !['complete','blocked'].includes(goal.status)) hold='等待原生目标空闲'
        } catch { hold='无法核实原生目标，暂缓投递' }
      }
      const latest=await snapshot(id)
      if (latest.turn!==s.turn) hold='原会话已有新进展，稍后核对'
      return {...latest,blockedGoal}
    }
    const mail=desk.pending(id).filter(({w,s})=>!w.closed&&s.revision===w.revision).map(r=>r.s)
    const markers=(s:Snapshot)=>[...pending(p),...p.messages||[],...mail]
      .filter(row=>!('cancelled' in row&&row.cancelled&&(!('receipt' in row)||row.receipt?.merged))&&row.queuedFrom===s.turn && !row.received && row.delivery!=='failed')
      .flatMap(row=>row.marker?[row.marker]:[])
    const resume=(s:Snapshot)=>track(p,launch(p,s,'自动接续',0,{mode:'queue',queueMarkers:markers(s)}))
    // 进程可能停在入队与唤起之间。只在启动时核对一次，沿用已有消息。
    if (startup && [...pending(p),...p.messages||[],...mail].some(row=>row.marker&&row.queuedFrom!==undefined)) {
      const s=await read()
      if (reconcile(p,s)) save()
      if (!s.busy && (!s.turn||s.phase==='completed') && markers(s).length) {
        const marker=await queuedMarker(id)
        if (marker && markers(s).includes(marker) && !busy()) resume(s)
      }
    }
    const outstanding=desk.pending(id)
    const next=outstanding.find(({s,w})=>!s.marker&&!w.closed)
    if(next){
      const {s,w}=next
      const current=await read(true)
      if(!busy()&&!current.busy&&!s.cancelled&&!w.closed&&(!current.turn||current.phase==='completed')){
        const marker='[PMC-work-'+crypto.randomUUID().replaceAll('-','')+']'
        let inspection
        if(s.ids){
          try{
            const archive=await priorReplies(s.ids,true)
            inspection=changes.prepare(s.ids,false,archive,!!p.device)
          }catch(e){
            s.cancelled=true
            s.status=w.warning='未启动复核 · '+(e as Error).message
            desk.save()
            return
          }
          if(s.cancelled||w.closed)return
          changes.expect(inspection,p.id,marker)
        }
        const body=inspection?inspection.text:desk.prompt(w,s)+
          (s.role==='交办'?followUpPrompt+(hasSources()?reviewPrompt:'')+(current.blockedGoal?recoveryPrompt:''):'')
        const payload=marker+' '+s.role+' · '+w.goal.split('\n')[0].slice(0,180)+'\n'+body
        Object.assign(s,{marker,queuedFrom:current.turn,blockedGoal:current.blockedGoal,delivery:'unknown',status:'投递待核实'})
        desk.save()
        const result=await send(p,current,payload,()=>snapshot(id),()=>!w.closed&&!s.turn,
          after=>track(p,launch(p,after,'接收委托',null,{mode:'queue',queueMarkers:[marker]})))
        if(!s.turn)Object.assign(s,result)
        if(!s.turn&&result.delivery==='failed'){
          desk.failed(w,s)
          if(inspection)changes.receive(id,marker,'')
        }
        desk.save()
        return
      }
      if(!s.cancelled)s.status=hold||(current.phase==='aborted'?'原回合已中断，请核对原会话':'等待原会话空闲')
      desk.save()
    }
    await checkReviews(p,read,busy,save,resume,changes)
    await checkDue(p,read,busy,save,resume)
    save()
    await recover(p)
  } catch (e) { console.error('评审跟进未完成', (e as Error).message) }
}
// 只检查已选评审、到期事项和指明的作业。无事时不调用模型。
async function scan(startup=false){
  const started=Date.now()
  await Promise.all(projects.map(async p=>{
    const work=desk.pending(p.id).length||p.messages?.some(m=>m.marker)||p.awaiting?.length||p.recovery?.state==='pending'||p.reviewRequests?.some(row=>!row.error)||
      p.reviews?.some(w=>w.marker||!w.receipt?.merged)||checks(p).some(c=>c.marker||!c.sent&&(c.job||c.at!<=Date.now()))
    if(work||p.device&&hub.online(p.device))await check(p,startup)
    else if(!p.device&&!runs.get(p.id)?.running){
      // 没有待办时只补查可增量读取的原生日志，避免定时重读分页历史。
      try{if(sessionFile(p.id))await check(p,startup)}catch(e){console.error((e as Error).message)}
    }
  }))
  // 这次核对新产生的交办或回传，合并后就交给接收方，不额外等一轮。
  for(const p of projects)
    if(desk.pending(p.id).some(({s})=>!s.marker&&s.at>=started&&s.status==='待送达'))void check(p)
}
setInterval(scan,60000).unref()
scan(true)

async function action(body: any) {
  const id = threadId(body.id)
  if(body.request){
    const {receipt}=await control.submit(body)
    if(receipt.error||receipt.state==='待确认')throw Error(receipt.error||'原请求仍待确认，请查看交代记录。')
    return
  }
  if (body.action === 'bind') {
    const project=owner(id)
    let device=body.device&&body.device!=='server'?String(body.device):undefined
    let baseline:Snapshot
    if(device==='auto'&&!project){
      const matches=await Promise.allSettled([undefined,...hub.names()].map(async d=>({device:d,session:await snapshot(id,false,d)})))
      const hits=matches.flatMap(r=>r.status==='fulfilled'?[r.value]:[])
      if(!hits.length)throw Error('在线设备未读到这个会话，请核对链接或接入原设备。')
      if(hits.length>1)throw Error('多台设备都有此会话，请展开「指定设备」选择原机。')
      device=hits[0].device
      baseline=hits[0].session
    }else{
      if(device==='auto')device=project?.device
      baseline=await snapshot(id,false,device)
    }
    const name=body.name?.trim()||project?.name||
      (baseline.objective||baseline.request||baseline.result).replace(/^【[^】]+】/,'').split('\n')[0].slice(0,38).trim()||'Codex · '+id.slice(0,8)
    if(project&&(project.device!==device||project.id!==id))throw Error('原会话已绑定，不能更换设备或重复接管。')
    if(device)rememberLast(id,baseline)
    if (project) project.name = name
    else projects.push({id,name,device,observedReply:lastReply(baseline)})
    save()
    return
  }
  const index = projects.findIndex(p=>p.id===id)
  if (index < 0) throw Error('未绑定这个会话')
  const project=projects[index]
  if(record(project,body,'工作台')){save();return}
  if(body.action==='retire'){
    if(!body.marker || checking.has(id) || starting.has(id)) throw Error('正在检查消息，请稍后重试。')
    starting.add(id)
    try {
      const empty=await queueEmpty(id)
      const s=await snapshot(id)
      if (reconcile(project,s)) save()
      const batch=pending(project).filter(row=>row.marker===body.marker)
      if (!batch.length) throw Error('这批消息已有变化，请刷新。')
      if (runs.get(id)?.running || s.busy || empty===false) throw Error('原会话忙或队列还有消息，请先到 Codex 核对。')
      if (empty===undefined && !body.verified && batch.some(row=>row.delivery!=='failed'))
        throw Error('无法读取本机队列，请先核对原会话和实际队列。')
      for (const row of batch) {
        row.status='已结束跟踪，未重发。此前记录 · '+row.status
        row.delivery='retired'
        delete row.marker
        delete row.queuedFrom
      }
      save()
      return
    } finally { starting.delete(id) }
  }
  if(body.action==='dismiss'){
    const row=project.followups?.find(f=>f.turn===body.turn && f.topic===body.topic)
    if(!row || row.marker) throw Error('事项有新进展，请刷新后再处理。')
    project.followups=project.followups!.filter(f=>f!==row)
    if (row.wait && !row.sent) {
      project.followups.push({...row.wait,topic:row.topic,external:true,status:'等待外部'})
    }
    if (!row.at && !row.external) project.dismissedTurn=row.turn
    save()
    return
  }
  if(body.action==='watch'){
    if(!Array.isArray(body.reviews)||!body.reviews.length)throw Error('请选择要跟进的评审。')
    // 清单、工作台和负责人用同一份变更身份。Gerrit 长短链接共享基线。
    const seen=new Set(project.reviews?.map(w=>w.id))
    const rows=[]
    for (const uri of body.reviews) {
      const key=changeId(uri)
      if(seen.has(key))continue
      seen.add(key)
      rows.push(await watch(uri,body.afterMerge,body.followCI===true))
    }
    registerWatches(project,id,rows)
    return
  }
  if(body.action==='dismissReviewRequest'){
    project.reviewRequests=project.reviewRequests?.filter(row=>row.uri!==body.uri)
    save()
    return
  }
  if(body.action==='unwatch'){
    if(project.reviews?.some(w=>w.id===body.review && w.marker)) throw Error('请先核对这批消息。')
    project.reviews=project.reviews?.filter(w=>w.id!==body.review)
    save()
    return
  }
  if(body.action==='check') return check(project,false,true)
  const previousRun = runs.get(id)
  if (starting.has(id)) throw Error('正在连接原会话')
  if (previousRun?.running) {
    if (body.action === 'steer') return previousRun.steer(body.task.trim(),body.turnId)
    if (body.action === 'pause') return previousRun.pause()
    if (body.action === 'approve') return previousRun.approve(body.request,body.accept===true)
    throw Error('项目已有运行中的委托')
  }
  if (body.action === 'steer') throw Error('原回合已结束，请核对进展后再发送。')
  if (body.action === 'remove') {
    if(desk.inUse(id))throw Error('仍有委托交由这个会话负责，请先核对待办。')
    projects.splice(index,1)
    for(const source of project.past||[])cache.delete(source)
    cache.delete(id)
    goals.delete(id)
    runs.delete(id)
    save()
    return
  }
  const handoff=body.action==='handoff'
  if(handoff&&desk.inUse(id))throw Error('尚有未结委托，请先核对原会话。')
  if(handoff && (body.task?.length>2000||!body.turn))throw Error('请把交接控制在 2000 字符内并核对原回合。')
  const message = body.action === 'message'
  const resume = body.action==='resume' ? body.status : undefined
  if (body.action==='resume' && (!['active','paused'].includes(resume) || !body.turn || !project.managedGoal))
    throw Error('无法确认原目标，请刷新。')
  const {task,budget=null} = resume ? {task:'继续原目标'} : body
  if (!task?.trim() || (!message && !resume && !handoff && body.action !== 'start')) throw Error('请填写目标')
  if (budget!=null && (!Number.isSafeInteger(budget)||budget<1)) throw Error('指定的目标上限应为正整数')
  starting.add(id)
  try {
    const session = await snapshot(id)
    if (reconcile(project,session)) save()
    if (pending(project).length) {
      if (handoff || checking.has(id)) throw Error('自动消息正在交接，请先核对原会话。')
      if (pending(project).some(row=>row.delivery!=='failed') && await queueEmpty(id)!==true)
        throw Error('队列仍有消息或状态不明，请先核对自动消息。')
      const latest=await snapshot(id)
      if (latest.busy || latest.turn!==session.turn) throw Error('原会话已有新进展，请核对。')
    }
    if (session.busy) throw Error('未读到原回合结束记录，请核对原会话。')
    if((resume || message || body.action==='start') && body.turn && session.turn!==body.turn) throw Error('原会话已有新进展，请核对后再发送。')
    if(handoff && (session.turn!==body.turn||!session.cwd))throw Error('原会话已变化或缺少工作目录，请重新核对。')
    // 普通追加不争抢 App 的写入权。唯有队列中那一条消息进入了原线程，才能改为已接收。
    if(message&&body[operation]){
      const goal=await nativeGoal(id)
      if(goal&&!['complete','blocked'].includes(goal.status))throw Error('原目标状态为 '+goal.status+'，未发送。')
      const note=project.messages!.find(m=>m.key===body[operation])!
      const marker='[PMC-note-'+crypto.randomUUID().replaceAll('-','')+']'
      const blockedGoal=goal?.status==='blocked'&&goal.key===project.managedGoal?goal.key:undefined
      const payload=marker+' '+task.trim()+'\n'+ownerGuide+followUpPrompt+(hasSources()?reviewPrompt:'')+
        (blockedGoal?recoveryPrompt:'')+'\n## 本次委托\n'+task.trim()
      Object.assign(note,{marker,queuedFrom:session.turn,blockedGoal})
      save()
      body[submitting](true)
      const result=await send(project,session,payload,()=>snapshot(id),()=>!!note.marker,
        s=>track(project,launch(project,s,'接收补充',null,{mode:'queue',queueMarkers:[marker]})))
      if(result.delivery==='queued'&&previousRun?.info.error&&runs.get(id)===previousRun)runs.delete(id)
      if(result.delivery==='failed')delete note.marker
      Object.assign(note,result)
      control.queued(note.key,result)
      return
    }
    const run=launch(project,session,task.trim(),budget,{
      review:body[inspectionKey],key:body[operation],onNotSent:()=>body[submitting]?.(false),
      mode:handoff?'handoff':message?'message':'goal',resume,reminded:resume && runs.get(id)?.info.reminded
    })
    body[submitting]?.(true)
    // 单次反馈等到 Codex 接受消息再清空页面草稿。失败时保留先前的目标。
    if (message || resume) {
      goals.delete(id)
      await run.ready
    }
    if(handoff){
      const next=await run.ready
      project.past=[...project.past||[],id]
      project.id=next
      project.observedReply=''
      runs.delete(id)
      save()
    }
    track(project,run)
    if (!message && !resume) {
      // 等原生服务确认接受目标后再让网页清空委托草稿。
      await run.ready
      if (runs.get(project.id)!==run) return
      project.managedGoal=run.key
      delete project.recovery
      save()
    }
  } finally { starting.delete(id) }
}

export type ProjectView = Awaited<ReturnType<typeof list>>[number]
export type HistoryPage = Awaited<ReturnType<typeof search>>
export type ReviewOption = Awaited<ReturnType<typeof choices>>['items'][number]

async function priorReplies(ids:string[],includeRelated=false){
  if(!Array.isArray(ids)||!ids.length||ids.some(id=>!changes.view().items.some(r=>r.id===id)))
    throw Error('请选择要核对的变更。')
  if(includeRelated)ids=[...affectedBy(changes.view().items,ids)]
  const evidence=await toolsFor(projects,changes.view().items.filter(r=>ids.includes(r.id)).map(({id,uri})=>({id,uri})))
  return reviewHistory(ids,projects,async id=>where(id)?{history:await hub.call<Snapshot['history']>(where(id)!,'history',{
    id,ids,traces:evidence.clues.filter(c=>c.source===id).map(c=>c.turn)
  })}:snapshot(id,true),evidence)
}

async function changeAction(body:any){
  const version=changes.view().version
  if(body.action==='sources'){
    saveSources(body.settings)
    return
  }
  if(body.action==='refresh'){
    const {rows,coverage}=await collectChanges(changes.view().items)
    if(!coverage.length)throw Error('请先在「设置来源」填写 GitLab 或 Gerrit 地址。')
    changes.ingest(rows,'本人变更',coverage,version)
  }else if(body.action==='lookup'){
    const row=await lookupChange(body.uri)
    changes.ingest([row],'按原链接核对',[],version)
    changes.edit({action:'position',id:changeId(row.uri)})
  }else if(body.action==='import'){
    if(!Array.isArray(body.rows)||!body.rows.length)throw Error('请选择包含评审记录的 JSON 数组。')
    await checkTargets(body.rows)
    changes.ingest(body.rows,'导入清单',undefined,version)
  }else if(body.action==='inspect'){
    const archive=await priorReplies(body.release===true?changes.view().batch:body.ids,true)
    const review=changes.prepare(body.ids,body.release===true,archive,!!where(body.owner))
    await action({action:'message',id:body.owner,turn:body.turn,[inspectionKey]:review,
      task:review.batch?'只读核对发布依据':'只读整理 '+review.ids.length+' 条变更'})
  }else changes.edit(body)
}

function asset(file:string, type:string) {
  return {body:readFileSync(new URL(file,import.meta.url)), type:type+'; charset=utf-8'}
}
const assets = new Map([
  ['/',asset('index.html','text/html')],
  ['/app.js',asset('public/app.js','text/javascript')],
  ['/style.css',asset('ui/style.css','text/css')]
])
const server = createServer(async (req,res) => {
  res.setHeader('Cache-Control','no-store')
  const {host,origin}=req.headers
  if (!host || (origin && origin!=='http://'+host && origin!=='https://'+host))
    return res.writeHead(403).end()
  const url = URL.parse(req.url!,'http://localhost')
  if(!url)return res.writeHead(400).end()
  const page = assets.get(url.pathname)
  if (page && (req.method==='GET'||req.method==='HEAD'))
    return res.writeHead(200,{'Content-Type':page.type}).end(page.body)
  if(!authorized(req.headers.authorization))
    return res.writeHead(401,{'Content-Type':'application/json','WWW-Authenticate':'Bearer'}).end(JSON.stringify({error:invalidToken}))
  if (!['/api','/audit','/workspace','/history','/evidence','/reviews','/sources','/changes'].includes(url.pathname)) return res.writeHead(404).end()
  res.setHeader('Content-Type','application/json')
  try {
    if(url.pathname==='/audit'&&req.method==='GET'){
      const id=url.searchParams.get('id')
      const selected=id?[owner(threadId(id))]:projects
      if(selected.includes(undefined))throw Error('未连接这个会话。')
      const limit=Math.min(30,Math.max(1,Math.floor(Number(url.searchParams.get('limit'))||10)))
      const items=changes.view().items.filter(r=>!id||r.owners?.includes(id)||selected[0]?.reviews?.some(w=>w.id===r.id))
      return res.end(JSON.stringify(await audit.candidates(selected as Project[],items,limit)))
    }
    if(url.pathname==='/workspace'){
      const q=url.searchParams
      if(req.method==='POST'&&req.headers['content-type']==='application/json'){
        let raw=''
        for await(const c of req.setEncoding('utf8'))raw+=c
        const body=JSON.parse(raw)
        if(['manager','ask','delegate','close'].includes(body.action)){
          if(body.action==='ask'&&desk.view().manager&&typeof body.task==='string'){
            const links=new Set(body.task.match(/codex:\/\/threads\/[a-f0-9-]{36}/gi)||[])
            for(const link of links){
              const id=threadId(String(link))
              if(!owner(id))await action({action:'bind',id,device:'auto'})
            }
          }
          const work=desk.submit(body)
          if(work&&!work.closed){
            const target=owner(work.steps.at(-1)!.to)
            if(target)await check(target,false,true)
          }
          return res.end(JSON.stringify({manager:desk.view().manager,work}))
        }
        const result=await control.submit(body)
        return res.end(JSON.stringify(result))
      }
      if(req.method!=='GET')return res.writeHead(405).end()
      if(q.has('work')){
        const key=q.get('work')
        return res.end(JSON.stringify(key?desk.view().items.find(w=>w.id===key)||null:desk.view()))
      }
      if(q.has('findings'))return res.end(JSON.stringify(audit.notes()))
      if(q.has('receipt'))return res.end(JSON.stringify(control.lookup(q.get('receipt')!)))
      if(q.has('project')){
        const p=owner(threadId(q.get('project')!))
        if(!p)throw Error('未连接这个会话。')
        const online=!p.device||hub.online(p.device)
        let last:Last|undefined,at:number|undefined
        if(online){
          const s=await snapshot(p.id,true)
          if(reconcile(p,s))save()
          last=s
          at=Date.now()
        }else{
          const cached=store.get<Confirmed|undefined>('last:'+p.id,undefined)
          last=cached?.last
          at=cached?.at
        }
        return res.end(JSON.stringify({...effective(p),findings:audit.notes().filter(r=>r.project===p.id),online,at,
          last:last&&{turn:last.turn,time:last.time,result:last.result.slice(0,2000),next:last.next,delivery:last.delivery}}))
      }
      return res.end(JSON.stringify({manager:desk.view().manager,devices:['server',...hub.names()],
        projects:projects.map(p=>({id:p.id,name:p.name,device:p.device||'server',online:!p.device||hub.online(p.device)}))}))
    }
    if(url.pathname==='/changes'){
      if(req.method==='GET'&&url.searchParams.has('evidence'))
        return res.end(JSON.stringify(await priorReplies([url.searchParams.get('evidence')!])))
      if(req.method==='POST'&&req.headers['content-type']==='application/json'){
        let raw=''
        for await(const c of req.setEncoding('utf8'))raw+=c
        await changeAction(JSON.parse(raw))
      }else if(req.method!=='GET')return res.writeHead(405).end()
      return res.end(JSON.stringify(changes.view()))
    }
    if (url.pathname==='/api' && url.searchParams.has('queue')) {
      const id=threadId(url.searchParams.get('queue')!)
      if (!projects.some(p=>p.id===id)) throw Error('未绑定这个会话')
      const empty=await queueEmpty(id)
      const session=await snapshot(id)
      const busy=session.busy || runs.get(id)?.running
      return res.end(JSON.stringify({busy:!!busy,empty}))
    }
    if (url.pathname === '/evidence') return res.end(JSON.stringify(await preview(url.searchParams)))
    if (url.pathname === '/sources') return res.end(JSON.stringify(sourceSettings()))
    if (url.pathname === '/reviews') return res.end(JSON.stringify(url.searchParams.has('inbox') ? await reviewInbox() : await choices()))
    if (url.pathname === '/history') {
      const read = url.searchParams.has('before') ? earlierTurns : search
      return res.end(JSON.stringify(await read(url.searchParams)))
    }
    if (req.method === 'POST' && req.headers['content-type'] === 'application/json') {
      let raw = ''
      for await (const c of req.setEncoding('utf8')) raw += c
      const body = JSON.parse(raw)
      await action(body)
    } else if (req.method !== 'GET') return res.writeHead(405).end()
    res.end(JSON.stringify(await list()))
  } catch (e) { res.writeHead(400).end(JSON.stringify({error:(e as Error).message})) }
})
hub.attach(server,name=>{
  for(const p of projects.filter(p=>p.device===name)){
    goals.delete(p.id)
    void check(p,true,true)
  }
})
server.listen(Number(process.env.PORT || 4317),process.env.PMC_HOST||'127.0.0.1',()=>{
  const address=server.address()
  if(!address||typeof address==='string')return
  const ip=address.address==='0.0.0.0'?'127.0.0.1':address.address==='::'?'::1':address.address
  const url='http://'+(ip.includes(':')?'['+ip+']':ip)+':'+address.port
  process.env.PMC_URL=url
  console.log('PMC V4  '+url)
})
