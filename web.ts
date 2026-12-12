import { choices, reviewAvailable } from './review-source.ts'
import { checks, remember, recoveryRequest } from './followups.ts'
import { checkpoint, checkDue, checkReviews, pending, reconcile, watch, type Project } from './reviews.ts'
import { createServer } from 'node:http'
import { existsSync, mkdirSync, readFileSync, writeFileSync, renameSync } from 'node:fs'
import { join } from 'node:path'
import { nativeGoal, nativeSession, queueEmpty, readSession, sessionFile, threadId } from './pmc.ts'
import { brief } from './brief.ts'
import { runGoal } from './goal.ts'

import { dataDir as dir } from './workspace.ts'
mkdirSync(dir, { recursive: true })
const file = join(dir, 'projects.json')
const projects: Project[] = existsSync(file) ? JSON.parse(readFileSync(file,'utf8')) : []
function save(){
  writeFileSync(file+'.tmp', JSON.stringify(projects,null,2))
  renameSync(file+'.tmp',file)
}
const runs = new Map<string,ReturnType<typeof runGoal>>()
type Snapshot = Awaited<ReturnType<typeof nativeSession>>
const cache = new Map<string, (display?:boolean)=>Promise<Snapshot>>()
async function snapshot(id: string, display=false) {
  try {
    if (!cache.has(id)) {
      const file=sessionFile(id)
      let pending:ReturnType<typeof nativeSession>|undefined
      let last:Snapshot|undefined
      let until=0
      cache.set(id,file?readSession(file):(display)=>{
        if(display && last && Date.now()<until && !pending) return Promise.resolve(last)
        return pending??=nativeSession(id).then(s=>{
          last=s
          until=Date.now()+(s.busy?0:15000)
          return s
        }).finally(()=>{pending=undefined})
      })
    }
    return await cache.get(id)!(display)
  } catch (e) { cache.delete(id); throw e }
}

// 原生目标独立于 Web 进程。只读计数，不恢复线程，也不让每次页面刷新都启动 CLI。
const goals=new Map<string,{turn:string,at:number,read:ReturnType<typeof nativeGoal>}>()
async function observedGoal(id:string,s:Awaited<ReturnType<typeof snapshot>>) {
  if (s.busy || !s.checkGoal) return
  let entry=goals.get(id)
  if (!entry || entry.turn!==s.turn || Date.now()-entry.at>=60000) {
    entry={turn:s.turn,at:Date.now(),read:nativeGoal(id).catch(()=>undefined)}
    goals.set(id,entry)
  }
  return entry.read
}
const stopped=(status?:string)=>status==='paused'||status==='budgetLimited'||status==='usageLimited'

// 只读取 PMC 实际接手的回合。回复以原生结束记录为准，重启后也能补收一次。
function collect(p:Project, s:Snapshot) {
  if (!p.awaiting?.length) return
  const left=p.awaiting.filter(({turn,blockedGoal,noSchedule})=>{
    const item=s.history.findLast(h=>h.turn===turn && h.kind==='回复')
    if (!item) return !s.recent.some(row=>row.turn===turn && row.phase!=='running')
    const reply={turn,result:item.text}
    remember(p,reply,Date.parse(item.time)||Date.now(),!noSchedule)
    if (turn===s.turn) {
      if (!noSchedule && !p.checkpoint?.marker) p.checkpoint=checkpoint(reply)
      if (blockedGoal && blockedGoal===p.managedGoal) {
        const request=recoveryRequest(reply,'用户反馈')
        if (request) p.recovery=request
      }
    }
    return false
  })
  if (left.length===p.awaiting.length) return
  p.awaiting=left.length?left:undefined
  save()
}

async function list() {
  return Promise.all(projects.map(async p => {
    const project = ()=>({id:p.id,name:p.name,reviewAvailable,recovery:p.recovery,past:p.past,checkpoint:p.checkpoint,followups:p.followups,dismissedTurn:p.dismissedTurn,reviews:p.reviews?.map(({id,title,uri,status,checked,followCI,afterMerge,marker,delivery})=>({id,title,uri,status,checked,followCI,afterMerge,marker,delivery}))})
    const run = runs.get(p.id)
    const state = run && {...run.info, running:run.running, inTurn:run.inTurn}
    try {
      const session = await snapshot(p.id,!state?.running)
      collect(p,session)
      if (p.checkpoint && !p.checkpoint.sent && p.checkpoint.turn!==session.turn) {
        delete p.checkpoint
        save()
      }
      if (reconcile(p,session)) save()
      const {history, ...last} = session
      const stale = !state?.running && state?.turnId && state.turnId !== last.turn
      const local=stale?undefined:state
      const goal=local?.running?undefined:await observedGoal(p.id,session)
      const canResume = !process.env.PMC_CODEX_REMOTE && !local?.running && !last.busy &&
        !!p.managedGoal && goal?.key===p.managedGoal && (goal.status==='paused' || goal.status==='active') &&
        (last.phase==='aborted' || last.phase==='completed')
      return {...project(), error:undefined, state:local, goal, last, canResume}
    } catch (e) { return {...project(), canResume:false, state, goal:undefined, last:undefined, error:(e as Error).message} }
  }))
}

async function search(params: URLSearchParams) {
  const query = (params.get('q') || '').trim().toLowerCase()
  const offset = Math.max(0,Number(params.get('offset')) || 0)
  const filter=params.get('kind')
  const since=Number(params.get('since'))
  const hits = [], missing = []
  for (const p of projects) {
    if (params.get('id') && params.get('id') !== p.id) continue
    for (const source of [...p.past||[],p.id]) {
      try {
        const {history} = await snapshot(source)
        for (const item of history) {
          if (since>0 && !(Date.parse(item.time)>=since)) continue
          if (filter==='replies' && item.kind!=='回复') continue
          const recoveredBy=p.recovery?.startedTurn===item.turn?p.recovery.source:undefined
          if (filter==='deliveries') {
            for(const text of item.deliveries?.toReversed()||[]) if (text.toLowerCase().includes(query))
              hits.push({...item,kind:'交付',text,reply:item.text,name:p.name,id:p.id,source,recoveredBy})
          } else if (item.text.toLowerCase().includes(query))
            hits.push({...item,name:p.name,id:p.id,source,recoveredBy,reply:undefined})
        }
      } catch { missing.push(p.name) }
    }
  }
  hits.reverse().sort((a,b)=>(Date.parse(b.time)||0)-(Date.parse(a.time)||0))
  const limit=25
  return {total:hits.length, hits:hits.slice(offset,offset+limit), missing, limit}
}

let sorting = false
async function plan(direction: string) {
  if (sorting) throw Error('正在排序，请稍候。')
  sorting = true
  try {
    const rows = (await list()).map(({name,last,state,error,goal,followups,checkpoint,dismissedTurn})=>({
      name, error, checkpoint, followups:followups?.filter(f=>!f.sent || f.marker).map(({topic,reason,at,status})=>({topic,reason,status,at:at?new Date(at).toISOString():undefined})),
      approval:!!state?.approvals.length,
      status:goal?.status ?? state?.status ?? (last?.busy?'仅有日志，没有结束记录，当前状态未知':last?.state),
      time:last?.progress ? last.progressTime : last?.time,
      objective:last?.objective.slice(0,600), latestDelivery:last?.delivery && {
        time:last.delivery.time, evidence:last.delivery.items.join('\n').slice(0,800)
      },
      next:last?.next.slice(0,350), progress:last?.progress.slice(0,500),
      request:last && last.request!==last.objective ? last.request.replace(/^(\[PMC-(?:check|review)-[^\n]+)[\s\S]*/,'$1').slice(0,400) : undefined,
      result:last && dismissedTurn===last.turn ? '用户已处理本轮提醒' : last?.result?.slice(0,1400)
    }))
    if (!rows.length) throw Error('请先连接项目。')
    return {text:await brief(rows,direction)}
  } finally { sorting = false }
}

const starting = new Set<string>()
const checking=new Set<string>()
function launch(p:Project, s:Snapshot, task:string, budget:number|null, options:Parameters<typeof runGoal>[4]) {
  const run=runGoal(p.id,s,task,budget,{
    ...options, managedGoal:p.managedGoal,
    onTurnStart(turn,blockedGoal){
      p.awaiting??=[]
      if (!p.awaiting.some(item=>item.turn===turn)) {
        p.awaiting.push({turn,blockedGoal,noSchedule:options.mode==='unblock'||undefined})
        save()
      }
    },
    onTurnEnd(active,turn,ok){
      if (!ok) {
        p.awaiting=p.awaiting?.filter(item=>item.turn!==turn)
        save()
        return
      }
      if (runs.get(active)!==run) return
      snapshot(active).then(last=>{
        if (runs.get(active)===run) collect(p,last)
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
    collect(p,last)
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

async function check(p:Project){
  if (checking.has(p.id)) return
  const id = p.id
  checking.add(id)
  try {
    if (p.awaiting?.length && !runs.get(id)?.running) collect(p,await snapshot(id))
    let hold=''
    const busy=()=>hold||p.recovery?.state==='pending'||p.id!==id||!projects.includes(p)||starting.has(id)||!!runs.get(id)?.running
    const read=async(delivering=false)=>{
      hold=''
      const s=await snapshot(id)
      if (!delivering || busy() || s.busy || s.phase!=='completed') return s
      if (reconcile(p,s)) save()
      // 只在有新消息时查原生状态。旧标记仅约束对应事项，不能凭超时认定已出队。
      if (pending(p).some(row=>row.delivery!=='failed') && await queueEmpty(id)!==true)
        hold='上一条消息仍在队列或无法核实，请到项目中检查'
      let blockedGoal:string|undefined
      if (!hold) {
        try {
          const goal=await nativeGoal(id)
          goals.set(id,{turn:s.turn,at:Date.now(),read:Promise.resolve(goal)})
          if (!process.env.PMC_CODEX_REMOTE && goal?.status==='blocked' && goal.key===p.managedGoal) blockedGoal=goal.key
          const local=runs.get(id)?.info
          if (stopped(goal?.status ?? (local?.turnId===s.turn ? local.status : undefined))) hold='原目标已暂停或用量受限'
          else if (goal && !['complete','blocked'].includes(goal.status)) hold='等待原生目标空闲'
        } catch { hold='无法核实原生目标，暂缓投递' }
      }
      const latest=await snapshot(id)
      if (latest.turn!==s.turn) hold='原会话已有新进展，稍后核对'
      return {...latest,blockedGoal}
    }
    const resume=(s:Snapshot)=>track(p,launch(p,s,'自动接续',0,{mode:'queue'}))
    await checkReviews(p,read,busy,save,resume)
    await checkDue(p,read,busy,save,resume)
    save()
    await recover(p)
  } catch (e) { console.error('评审跟进未完成', (e as Error).message) }
  finally { checking.delete(id) }
}
// 只检查已选评审和待复查时间。无事时不调用模型。
function scan(){
  for (const p of projects) if ((p.awaiting?.length && !runs.get(p.id)?.running) || p.recovery?.state==='pending' || p.reviews?.length || checks(p).some(c=>c.marker || !c.sent && c.at <= Date.now())) void check(p)
}
setInterval(scan,60000).unref()
scan()

async function action(body: any) {
  const id = threadId(body.id)
  if (body.action === 'bind') {
    const name = body.name.trim()
    if (!name) throw Error('请填写项目名')
    await snapshot(id)
    const project = projects.find(p=>p.id===id)
    if (project) project.name = name
    else projects.push({id,name})
    save()
    return
  }
  const index = projects.findIndex(p=>p.id===id)
  if (index < 0) throw Error('未绑定这个会话')
  const project=projects[index]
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
      }
      save()
      return
    } finally { starting.delete(id) }
  }
  if(body.action==='dismiss'){
    const row=project.followups?.find(f=>f.turn===body.turn && f.topic===body.topic)
    if(!row || row.marker) throw Error('事项有新进展，请刷新后再处理。')
    project.followups=project.followups!.filter(f=>f!==row)
    if (!row.at && !row.external) project.dismissedTurn=row.turn
    save()
    return
  }
  if(body.action==='cancelCheck'){if(project.checkpoint?.marker)throw Error('已在投递中。');delete project.checkpoint;save();return}
  if(body.action==='watch'){
    const ids=new Set<string>(body.reviews??[body.review])
    const rows=[]
    for (const id of ids) rows.push(await watch(id,body.afterMerge,body.followCI===true))
    if(projects.some(p=>p.reviews?.some(w=>ids.has(w.id)))) throw Error('评审已有跟进会话，请重新选择。')
    project.reviews??=[]
    project.reviews.push(...rows)
    save()
    return
  }
  if(body.action==='unwatch'){
    if(project.reviews?.some(w=>w.id===body.review && w.marker)) throw Error('请先核对这批消息。')
    project.reviews=project.reviews?.filter(w=>w.id!==body.review)
    save()
    return
  }
  if(body.action==='check') return check(project)
  const run = runs.get(id)
  if (starting.has(id)) throw Error('正在连接原会话')
  if (run?.running) {
    if (body.action === 'steer') return run.steer(body.task.trim(),body.turnId)
    if (body.action === 'pause') return run.pause()
    if (body.action === 'approve') return run.approve(body.request,body.accept===true)
    throw Error('项目已有运行中的委托')
  }
  if (body.action === 'steer') throw Error('原回合已结束，请核对进展后再发送。')
  if (body.action === 'remove') {
    projects.splice(index,1)
    for(const source of project.past||[])cache.delete(source)
    cache.delete(id)
    goals.delete(id)
    runs.delete(id)
    save()
    return
  }
  const handoff=body.action==='handoff'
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
    const run=launch(project,session,task.trim(),budget,{
      mode:handoff?'handoff':message?'message':'goal',resume,reminded:resume && runs.get(id)?.info.reminded
    })
    // 单次反馈等到 Codex 接受消息再清空页面草稿。失败时保留先前的目标。
    if (message || resume) {
      goals.delete(id)
      await run.ready
    }
    if(handoff){
      const next=await run.ready
      project.past=[...project.past||[],id]
      project.id=next
      delete project.checkpoint
      runs.delete(id)
      save()
    }
    track(project,run)
    if (!message && !resume) run.ready.then(()=>{
      if (runs.get(project.id)!==run) return
      project.managedGoal=run.key
      delete project.recovery
      save()
    }).catch(e=>console.error('未记录本次托管目标',e.message))
  } finally { starting.delete(id) }
}

export type ProjectView = Awaited<ReturnType<typeof list>>[number]
export type HistoryPage = Awaited<ReturnType<typeof search>>
export type ReviewOption = Awaited<ReturnType<typeof choices>>[number]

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
  const host = '127.0.0.1:' + req.socket.localPort
  if (req.headers.host !== host || (req.headers.origin && req.headers.origin !== 'http://' + host))
    return res.writeHead(403).end()
  const url = new URL(req.url!, 'http://' + host)
  const page = assets.get(url.pathname)
  if (page) return res.writeHead(200,{'Content-Type':page.type}).end(page.body)
  if (!['/api','/history','/brief','/reviews'].includes(url.pathname)) return res.writeHead(404).end()
  res.setHeader('Content-Type','application/json')
  try {
    if (url.pathname==='/api' && url.searchParams.has('queue')) {
      const id=threadId(url.searchParams.get('queue')!)
      if (!projects.some(p=>p.id===id)) throw Error('未绑定这个会话')
      const empty=await queueEmpty(id)
      const session=await snapshot(id)
      const busy=session.busy || runs.get(id)?.running
      return res.end(JSON.stringify({busy:!!busy,empty}))
    }
    if (url.pathname === '/reviews') return res.end(JSON.stringify(await choices()))
    if (url.pathname === '/history') return res.end(JSON.stringify(await search(url.searchParams)))
    if (req.method === 'POST' && req.headers['content-type'] === 'application/json') {
      let raw = ''
      for await (const c of req.setEncoding('utf8')) raw += c
      const body = JSON.parse(raw)
      if (url.pathname === '/brief') return res.end(JSON.stringify(await plan(body.direction)))
      await action(body)
    } else if (req.method !== 'GET') return res.writeHead(405).end()
    res.end(JSON.stringify(await list()))
  } catch (e) { res.writeHead(400).end(JSON.stringify({error:(e as Error).message})) }
})
server.listen(Number(process.env.PORT || 4317), '127.0.0.1', () => {
  const address = server.address()
  if (address && typeof address !== 'string') console.log('PMC V4  http://127.0.0.1:' + address.port)
})
