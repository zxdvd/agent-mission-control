import { createServer } from 'node:http'
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { readSession, sessionFile, threadId } from './pmc.ts'
import { brief } from './brief.ts'
import { runGoal } from './goal.ts'

const dir = process.env.PMC_DIR || join(import.meta.dirname, '.pmc')
mkdirSync(dir, { recursive: true })
const file = join(dir, 'projects.json')
const projects: {id:string, name:string}[] = existsSync(file) ? JSON.parse(readFileSync(file,'utf8')) : []
const save = () => writeFileSync(file, JSON.stringify(projects, null, 2))
const runs = new Map<string,ReturnType<typeof runGoal>>()
const cache = new Map<string, ReturnType<typeof readSession>>()
async function snapshot(id: string) {
  try {
    if (!cache.has(id)) cache.set(id,readSession(sessionFile(id)))
    return await cache.get(id)!()
  } catch (e) { cache.delete(id); throw e }
}

async function list() {
  return Promise.all(projects.map(async p => {
    const run = runs.get(p.id)
    const state = run && {...run.info, running:run.running, inTurn:run.inTurn}
    try {
      const {history, ...last} = await snapshot(p.id)
      const stale = !state?.running && state?.turnId && state.turnId !== last.turn
      return {...p, error:undefined, state:stale ? undefined : state, last}
    } catch (e) { return {...p, state, last:undefined, error:(e as Error).message} }
  }))
}

async function search(params: URLSearchParams) {
  const query = (params.get('q') || '').trim().toLowerCase()
  const offset = Math.max(0,Number(params.get('offset')) || 0)
  const hits = [], missing = []
  for (const p of projects) {
    if (params.get('id') && params.get('id') !== p.id) continue
    try {
      const {history} = await snapshot(p.id)
      for (const item of history) {
        if (item.text.toLowerCase().includes(query)) hits.push({...item,...p})
      }
    } catch { missing.push(p.name) }
  }
  hits.reverse().sort((a,b)=>b.time.localeCompare(a.time))
  return {total:hits.length, hits:hits.slice(offset,offset+25), missing}
}

let sorting = false
async function plan(direction: string) {
  if (sorting) throw Error('正在排序，请稍候。')
  sorting = true
  try {
    const rows = (await list()).map(({name,last,state,error})=>({
      name, error, approval:!!state?.approvals.length,
      status:state?.status ?? (last?.busy?'仅有日志，没有结束记录，当前状态未知':last?.state),
      time:last?.progress ? last.progressTime : last?.time,
      request:last?.request.slice(0,400), progress:last?.progress.slice(0,500),
      result:last?.result?.slice(0,1400)
    }))
    if (!rows.length) throw Error('请先连接项目。')
    return {text:await brief(rows,direction)}
  } finally { sorting = false }
}

const starting = new Set<string>()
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
    cache.delete(id)
    runs.delete(id)
    save()
    return
  }
  const message = body.action === 'message'
  const resume = body.action === 'resume' && run?.info.status === 'paused'
  const {task,budget} = resume ? run.info : body
  if (!task?.trim() || (!message && ((!resume && body.action !== 'start') || !Number.isSafeInteger(budget) || budget < 1)))
    throw Error('请填写目标和正整数预算')
  starting.add(id)
  try {
    const session = await snapshot(id)
    if (session.busy) throw Error('未读到原回合结束记录，请核对原会话。')
    runs.set(id, runGoal(id,session,task.trim(),message ? 0 : budget,resume,message))
  } finally { starting.delete(id) }
}

const page = readFileSync(new URL('index.html', import.meta.url))
const server = createServer(async (req,res) => {
  res.setHeader('Cache-Control','no-store')
  const host = '127.0.0.1:' + req.socket.localPort
  if (req.headers.host !== host || (req.headers.origin && req.headers.origin !== 'http://' + host))
    return res.writeHead(403).end()
  if (req.url === '/') return res.writeHead(200,{'Content-Type':'text/html; charset=utf-8'}).end(page)
  const url = new URL(req.url!, 'http://' + host)
  if (!['/api','/history','/brief'].includes(url.pathname)) return res.writeHead(404).end()
  res.setHeader('Content-Type','application/json')
  try {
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
