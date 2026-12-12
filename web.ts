import { createServer } from 'node:http'
import { existsSync, mkdirSync, readFileSync, writeFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { latest, sessionFile, threadId } from './pmc.ts'
import { runGoal } from './goal.ts'

const dir = process.env.PMC_DIR || join(import.meta.dirname, '.pmc')
mkdirSync(dir, { recursive: true })
const file = join(dir, 'projects.json')
const projects: {id:string, name:string}[] = existsSync(file) ? JSON.parse(readFileSync(file,'utf8')) : []
const save = () => writeFileSync(file, JSON.stringify(projects, null, 2))
const runs = new Map<string,ReturnType<typeof runGoal>>()
const cache = new Map<string,{path:string,mtime:number,data:ReturnType<typeof latest>}>()
function snapshot(id: string) {
  const old = cache.get(id)
  const path = old?.path || sessionFile(id)
  const mtime = statSync(path).mtimeMs
  if (mtime === old?.mtime) return old.data
  const data = latest(id,path)
  cache.set(id,{path,mtime,data})
  return data
}

async function list() {
  return Promise.all(projects.map(async p => {
    const run = runs.get(p.id)
    const state = run && {...run.info, running:run.running, inTurn:run.inTurn}
    try { return {...p, state, last:await snapshot(p.id)} }
    catch (e) { cache.delete(p.id); return {...p, state, error:(e as Error).message} }
  }))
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
    if (body.action === 'pause') return run.pause()
    if (body.action === 'approve') return run.approve(body.request,body.accept===true)
    throw Error('项目已有运行中的委托')
  }
  if (body.action === 'remove') {
    projects.splice(index,1)
    cache.delete(id)
    runs.delete(id)
    save()
    return
  }
  const resume = body.action === 'resume' && run?.info.status === 'paused'
  const {task,budget} = resume ? run.info : body
  if ((!resume && body.action !== 'start') || !task?.trim() || !Number.isSafeInteger(budget) || budget < 1)
    throw Error('请填写目标和正整数预算')
  starting.add(id)
  try {
    const session = await snapshot(id)
    if (session.busy) throw Error('原会话仍在工作，未发送委托')
    runs.set(id, runGoal(id,session,task.trim(),budget,resume))
  } finally { starting.delete(id) }
}

const page = readFileSync(new URL('index.html', import.meta.url))
const server = createServer(async (req,res) => {
  res.setHeader('Cache-Control','no-store')
  const host = '127.0.0.1:' + req.socket.localPort
  if (req.headers.host !== host || (req.headers.origin && req.headers.origin !== 'http://' + host))
    return res.writeHead(403).end()
  if (req.url === '/') return res.writeHead(200,{'Content-Type':'text/html; charset=utf-8'}).end(page)
  if (req.url !== '/api') return res.writeHead(404).end()
  res.setHeader('Content-Type','application/json')
  try {
    if (req.method === 'POST' && req.headers['content-type'] === 'application/json') {
      let raw = ''
      for await (const c of req.setEncoding('utf8')) raw += c
      await action(JSON.parse(raw))
    } else if (req.method !== 'GET') return res.writeHead(405).end()
    res.end(JSON.stringify(await list()))
  } catch (e) { res.writeHead(400).end(JSON.stringify({error:(e as Error).message})) }
})
server.listen(Number(process.env.PORT || 4317), '127.0.0.1', () => {
  const address = server.address()
  if (address && typeof address !== 'string') console.log('PMC V4  http://127.0.0.1:' + address.port)
})
