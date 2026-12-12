import { choices, reviewAvailable } from './review-source.ts'
import { checks, remember } from './followups.ts'
import { checkpoint, checkDue, checkReviews, receipt, watch, type Project } from './reviews.ts'
import { createServer } from 'node:http'
import { existsSync, mkdirSync, readFileSync, writeFileSync, renameSync } from 'node:fs'
import { join } from 'node:path'
import { nativeGoal, nativeSession, readSession, sessionFile, threadId } from './pmc.ts'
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
const cache = new Map<string, ReturnType<typeof readSession>>()
async function snapshot(id: string) {
  try {
    if (!cache.has(id)) {
      const file=sessionFile(id)
      let pending:ReturnType<typeof nativeSession>|undefined
      cache.set(id,file?readSession(file):()=>pending??=nativeSession(id).finally(()=>{pending=undefined}))
    }
    return await cache.get(id)!()
  } catch (e) { cache.delete(id); throw e }
}

// 原生目标独立于 Web 进程。只读计数，不恢复线程，也不让每次页面刷新都启动 CLI。
const goals=new Map<string,{turn:string,read:ReturnType<typeof nativeGoal>}>()
async function observedGoal(id:string,s:Awaited<ReturnType<typeof snapshot>>) {
  if (s.busy || !s.checkGoal) return
  let entry=goals.get(id)
  if (!entry || entry.turn!==s.turn) {
    entry={turn:s.turn,read:nativeGoal(id).catch(()=>undefined)}
    goals.set(id,entry)
  }
  return entry.read
}
const stopped=(status?:string)=>status==='paused'||status==='budgetLimited'||status==='usageLimited'

// 只消费本次托管中已正常结束的回合。一次目标可能跨多轮，末轮不能覆盖前面的承诺。
function collect(p:Project, s:Awaited<ReturnType<typeof snapshot>>) {
  const run=runs.get(p.id)
  if (!run?.completed.size) return
  let changed=false
  for (const item of s.history) {
    if (item.kind!=='回复') continue
    const at=run.completed.get(item.turn)
    if (!at) continue
    run.completed.delete(item.turn)
    remember(p,{turn:item.turn,result:item.text}, Date.parse(item.time)||at)
    changed=true
  }
  if (changed) save()
}

async function list() {
  return Promise.all(projects.map(async p => {
    const project = ()=>({id:p.id,name:p.name,reviewAvailable,past:p.past,checkpoint:p.checkpoint,followups:p.followups,dismissedTurn:p.dismissedTurn,reviews:p.reviews?.map(({id,title,uri,status,checked,followCI,afterMerge})=>({id,title,uri,status,checked,followCI,afterMerge}))})
    const run = runs.get(p.id)
    const state = run && {...run.info, running:run.running, inTurn:run.inTurn}
    try {
      const session = await snapshot(p.id)
      collect(p,session)
      if (p.checkpoint && !p.checkpoint.sent && p.checkpoint.turn!==session.turn) {
        delete p.checkpoint
        save()
      }
      for (const c of checks(p)) if(c.marker) receipt(c,session)
      for(const w of p.reviews||[]) if(w.marker)receipt(w,session)
      const {history, ...last} = session
      const stale = !state?.running && state?.turnId && state.turnId !== last.turn
      const local=stale?undefined:state
      const goal=local?.running?undefined:await observedGoal(p.id,session)
      return {...project(), error:undefined, state:local, goal, last}
    } catch (e) { return {...project(), state, goal:undefined, last:undefined, error:(e as Error).message} }
  }))
}

async function search(params: URLSearchParams) {
  const query = (params.get('q') || '').trim().toLowerCase()
  const offset = Math.max(0,Number(params.get('offset')) || 0)
  const hits = [], missing = []
  for (const p of projects) {
    if (params.get('id') && params.get('id') !== p.id) continue
    for (const source of [...p.past||[],p.id]) {
      try {
        const {history} = await snapshot(source)
        for (const item of history) {
          if (item.text.toLowerCase().includes(query)) hits.push({...item,name:p.name,id:p.id,source})
        }
      } catch { missing.push(p.name) }
    }
  }
  hits.reverse().sort((a,b)=>b.time.localeCompare(a.time))
  const limit=25
  return {total:hits.length, hits:hits.slice(offset,offset+limit), missing, limit}
}

let sorting = false
async function plan(direction: string) {
  if (sorting) throw Error('正在排序，请稍候。')
  sorting = true
  try {
    const rows = (await list()).map(({name,last,state,error,goal,followups,checkpoint,dismissedTurn})=>({
      name, error, checkpoint, followups:followups?.filter(f=>!f.sent).map(({topic,reason,at})=>({topic,reason,at:at?new Date(at).toISOString():'需要用户'})),
      approval:!!state?.approvals.length,
      status:goal?.status ?? state?.status ?? (last?.busy?'仅有日志，没有结束记录，当前状态未知':last?.state),
      time:last?.progress ? last.progressTime : last?.time,
      request:last?.request.slice(0,400), progress:last?.progress.slice(0,500),
      result:last && dismissedTurn===last.turn ? '用户已处理本轮提醒' : last?.result?.slice(0,1400)
    }))
    if (!rows.length) throw Error('请先连接项目。')
    return {text:await brief(rows,direction)}
  } finally { sorting = false }
}

const starting = new Set<string>()
const checking=new Set<string>()
async function check(p:Project){
  if (checking.has(p.id)) return
  const id = p.id
  checking.add(id)
  try {
    let limited=false
    const read=async()=>{
      const s=await snapshot(p.id)
      const goal=await observedGoal(p.id,s)
      const local=runs.get(p.id)?.info
      limited=stopped(goal?.status ?? (local?.turnId===s.turn?local.status:undefined))
      return s
    }
    const busy=()=>{
      const run=runs.get(p.id)
      return limited||p.id!==id||!projects.includes(p)||starting.has(p.id)||!!run?.running
    }
    const resume=(s:Awaited<ReturnType<typeof read>>)=>runs.set(p.id,runGoal(p.id,s,'自动接续',0,false,'queue'))
    await checkReviews(p,read,busy,save,resume)
    await checkDue(p,read,busy,save,resume)
    save()
  } catch (e) { console.error('评审跟进未完成', (e as Error).message) }
  finally { checking.delete(id) }
}
// 只检查已选评审和待复查时间。无事时不调用模型。
function scan(){
  for (const p of projects) if (p.reviews?.length || checks(p).some(c=>c.marker || !c.sent && c.at <= Date.now())) void check(p)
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
  if(body.action==='dismiss'){
    const row=project.followups?.find(f=>f.turn===body.turn && f.topic===body.topic)
    if(!row || row.marker) throw Error('事项有新进展，请刷新后再处理。')
    project.followups=project.followups!.filter(f=>f!==row)
    if (!row.at) project.dismissedTurn=row.turn
    save()
    return
  }
  if(body.action==='cancelCheck'){delete project.checkpoint;save();return}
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
  const resume = body.action === 'resume' && run?.info.status === 'paused'
  const {task,budget=null} = resume ? run.info : body
  if (!task?.trim() || (!message && !resume && !handoff && body.action !== 'start')) throw Error('请填写目标')
  if (budget!=null && (!Number.isSafeInteger(budget)||budget<1)) throw Error('指定的目标上限应为正整数')
  starting.add(id)
  try {
    const session = await snapshot(id)
    if (checks(project).some(c=>c.marker) || project.reviews?.some(w=>w.marker)) throw Error('自动消息正在交接，请先核对原会话。')
    if (session.busy) throw Error('未读到原回合结束记录，请核对原会话。')
    if((message || body.action==='start') && body.turn && session.turn!==body.turn) throw Error('原会话已有新进展，请核对后再发送。')
    if(handoff && (session.turn!==body.turn||!session.cwd))throw Error('原会话已变化或缺少工作目录，请重新核对。')
    const onTurnEnd=(active:string)=>{
      if (runs.get(active)!==run) return
      snapshot(active).then(s=>{
        if (runs.get(active)===run) collect(project,s)
      }).catch(e=>console.error('本轮交代读取失败',e.message))
    }
    const run=runGoal(id,session,task.trim(),budget,resume,handoff?'handoff':message?'message':'goal',resume&&runs.get(id)?.info.reminded,onTurnEnd)
    // 单次反馈等到 Codex 接受消息再清空页面草稿。失败时保留先前的目标。
    if (message) await run.ready
    if(handoff){
      const next=await run.ready
      project.past=[...project.past||[],id]
      project.id=next
      delete project.checkpoint
      runs.delete(id)
      save()
    }
    goals.delete(id)
    const active=project.id
    runs.set(active,run)
    run.finished.then(async()=>{
      const last=await snapshot(active)
      if (runs.get(active)!==run || project.id!==active) return
      collect(project,last)
      if (!['complete','replied','blocked'].includes(run.info.status) || last.turn!==run.info.turnId) return
      project.checkpoint=checkpoint(last)
      save()
    }).catch(e=>console.error('复查安排读取失败',e.message))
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
