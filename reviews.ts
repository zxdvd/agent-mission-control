import { checks, jobPrompt, links, remember, recoveryPrompt, recoveryRequest, replyLines, type Recovery, type Delivery, type FollowUp } from './followups.ts'
import { readJob } from './inventory.ts'
import { bindAcceptance, rememberDecisions, type Decision } from './decisions.ts'
import {dataDir, continuationGuide, workspaceInstructions, scopeHint } from './workspace.ts'
import {join} from 'node:path'
import { detail, reviewLookup, type Review, type Feedback } from './review-source.ts'
import { createHash } from 'node:crypto'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import type { latest } from './pmc.ts'
import { changeId, type Fact } from './changes.ts'

const exec = promisify(execFile)
type Session = Awaited<ReturnType<typeof latest>>
type Scope={cancelled?:boolean;scopeVersion?:number;scopeAt?:number}
export type Watch = Review & Delivery & Scope & {
  seen: string[]
  bots?: string[]
  warning?: string
  followCI?: boolean
  afterMerge?: string
  checked?: string
  receipt?: { summary: string; revision?: string; patchset?: number; merged?: boolean; turn?: string }
}
export type ReviewRequest = Scope & {
  uri: string
  followCI?: boolean
  afterMerge?: string
  error?: string
}
export type Project = {
  messages?:import('./control.ts').Notice[]
  device?:string;decisions?:Decision[];reports?:{title:string;text:string;version?:string;at:number;source:string}[]
  id:string, name:string, past?:string[], reviews?:Watch[], followups?:FollowUp[],
  observedReply?:string, dismissedTurn?:string, managedGoal?:string, recovery?:Recovery,
  reviewRequests?:ReviewRequest[],
  awaiting?:{turn:string, blockedGoal?:string, noSchedule?:boolean, reviewRegistration?:boolean}[]
}

const digest=(s:string)=>createHash('sha256').update(s).digest('hex')
const identity=(n:Feedback)=>digest(JSON.stringify([n.key,n.body]))
function describe(notes:Feedback[]){
  if(notes[0].kind==='merged')return '已合入'
  const ci=notes.some(n=>n.kind==='ci')
  const count=notes.length-Number(ci)
  return [ci&&'CI 失败',count&&count+' 条新评论'].filter(Boolean).join('、')
}
export async function watch(link:string,afterMerge?:string,followCI=false):Promise<Watch>{
  const {title,uri,notes,warning,bots}=await detail(link,{followCI},true)
  return {id:changeId(uri),followCI,warning,bots,afterMerge:afterMerge?.trim(),title,uri,seen:notes.map(identity),status:followCI?'等待新评论或 CI 失败':'等待新评论',checked:new Date().toISOString()}
}

export async function enqueue(id:string, message:string) {
  const remote=process.env.PMC_CODEX_REMOTE
  const local=[workspaceInstructions,message.includes('【核对生效范围】')?scopeHint(id):''].filter(Boolean)
  if(message.startsWith('[PMC-work-')){
    local.push('需要查证时使用本机工作区 CLI。以下命令只读，按需将 list 换成 search 关键词、show 会话UUID、history 会话UUID --turn 回合、evidence 会话UUID 回合 文件名、work、changes 或 changes --refresh。'+
      ' PMC_URL='+JSON.stringify(process.env.PMC_URL||'http://127.0.0.1:4317')+' PMC_DIR='+JSON.stringify(dataDir)+
      ' node '+JSON.stringify(join(import.meta.dirname,'cli.ts'))+' list')
  }
  if(local.length)message=message.replace('\n',()=> '\n'+local.join('\n')+'\n')
  const {stderr}=await exec('codex',['queue','--thread',id,'--message',message,'--resume',...(remote?['--remote',remote]:[])],
    {timeout:30000,maxBuffer:1024*1024})
  return {hash:digest(message.trim()),noDaemon:!remote && /start a local daemon/i.test(stderr),
    status:/could not resume|failed to resume/i.test(stderr)?'已入队，唤起失败，请打开原会话':'已入队，等待原会话接收'}
}

type Forward=(device:string,id:string,turn:string,message:string)=>ReturnType<typeof enqueue>
let forward:Forward|undefined
export function routeDelivery(deliver:Forward){forward=deliver}
// 工作区入队的每条消息只认原线程的精确标记。分页历史没有触发信息时还要核对投递全文。
export function queuedInput(s:Session,m:Pick<Delivery,'marker'|'queuedFrom'|'queuedHash'>){
  if(!m.marker)return
  return s.history.find(h=>h.kind==='委托' && h.turn!==m.queuedFrom && h.text.startsWith(m.marker+' ') &&
    (h.trigger==='queue'||(!h.trigger&&m.queuedHash&&m.queuedHash===(h.queuedDigest||digest(h.text)))))
}
export function pending(p:Project) {
  return [...checks(p),...p.reviews||[]].filter(row=>row.marker)
}

type Receipt = { merges: string[]; check: boolean }

// 同一批可能对应多个事项。先核销整批，再应用同轮的最终回复，避免清除同名事项时漏项。
export function reconcile(p:Project, session:Session) {
  let changed=false
  const replies=new Map<string,Receipt>()
  for (const row of pending(p)) {
    const input=session.history.find(h=>h.kind==='委托' && h.text.startsWith(row.marker+' ') &&
      (!h.trigger || h.trigger==='queue'))
    if (!input) continue
    const reply=session.history.find(h=>h.kind==='回复' && h.turn===input.turn)
    const running=session.busy && session.turn===input.turn
    const status=reply?'原会话已回复':running?'原会话已接收，尚未结束':'已接收，未见同轮回复'
    if (row.status!==status || !row.received || !running) changed=true
    Object.assign(row,{status,received:true,delivery:reply?'replied':'received'})
    if (!(row.cancelled&&('topic' in row||row.receipt?.merged))&&reply && reply.turn===session.turn && input.trigger==='queue' &&
        row.blockedGoal && row.blockedGoal===p.managedGoal) {
      const request=recoveryRequest({turn:reply.turn,result:reply.text}, 'topic' in row?row.job?'作业回执':'到期复查':'评审动态')
      if (request) p.recovery=request
    }
    // 分页可能没有触发来源。此时只接受本机确认入队、全文吻合且确实进入新回合的消息。
    const verified=input.trigger==='queue' || (!input.trigger && !!row.queuedHash &&
      row.queuedHash===(input.queuedDigest||digest(input.text)) && !!row.queuedFrom && input.turn!==row.queuedFrom)
    if (reply || !running) {
      delete row.queuedHash
      delete row.marker
      delete row.queuedFrom
      delete row.blockedGoal
    }
    if (reply) {
      const source:Receipt=replies.get(reply.turn) || {merges:[],check:false}
      if ('topic' in row && row.at && !row.cancelled) {
        row.checked={turn:reply.turn,reason:row.reason}
        source.check ||= verified
      }
      if ('receipt' in row && row.receipt) {
        row.receipt.turn=reply.turn
        if (row.receipt.merged && row.afterMerge) {
          if (verified) source.merges.push(row.uri)
          else if (reply.text.includes('【复查】')) row.status='原会话已回复，无法核对投递来源，复查未登记'
        }
      }
      replies.set(reply.turn,source)
    }
  }
  if(changed)p.followups=p.followups?.filter(f=>!f.cancelled||f.marker)
  return collectReplies(p,session,replies) || changed
}

export function lastReply(session:Session) {
  return session.history.findLast(item=>item.kind==='回复')?.turn || ''
}

function requestReviews(p:Project, result:string, checkTurn?:string) {
  for (const line of replyLines(result)) {
    const prefix='【跟进评审】'
    if (!line.startsWith(prefix)) continue
    const [uri,...options]=line.slice(prefix.length).split(/[｜|]/).map(value=>value.trim())
    if (!/^https?:\/\/[^\s<>"]+$/.test(uri)) continue
    const mergePrefix='合入后'
    const afterMerge=options.find(option=>option.startsWith(mergePrefix))?.slice(mergePrefix.length).trim()
    let key
    try{key=changeId(uri)}catch{continue}
    const existing=p.reviews?.find(row=>row.id===key)
    // 到期才发现依赖时，只补上本次仍在等待、且已经跟进的那条评审的合入动作。
    if (checkTurn && (!existing || !p.followups?.some(w=>
      w.external && w.checked?.turn===checkTurn && links(w.reason).includes(uri)))) continue
    if (existing) {
      // 原先只跟评论，用户后来才委托验收。保留原基线、已读记录和已有约定。
      if (afterMerge && !existing.afterMerge && !existing.receipt?.merged&&!existing.cancelled){
        existing.afterMerge=afterMerge
        existing.scopeVersion=(existing.scopeVersion||0)+1
      }
      continue
    }
    if(p.reviewRequests?.some(r=>changeId(r.uri)===key&&r.cancelled))continue
    p.reviewRequests = [
      ...(p.reviewRequests || []).filter(row=>row.uri!==uri),
      {uri, followCI:options.includes('CI')||undefined, afterMerge:afterMerge||undefined}
    ]
  }
}

// 所有来源按原会话顺序更新同一组事项。连接前的历史仅用于查询。
function collectReplies(p:Project,s:Session,queued:Map<string,Receipt>) {
  const latest=lastReply(s)
  const cursor=p.observedReply
  const advanced=!!latest && cursor!==latest
  if (!advanced && !queued.size && !p.awaiting?.length) return false
  const index=advanced && cursor ? s.history.findLastIndex(row=>row.kind==='回复' && row.turn===cursor) : -1
  // 历史截断后找不到上次位置时，只重建基线。
  const from=advanced && (cursor==='' || index>=0) ? index+1 : s.history.length
  const waiting=new Map(p.awaiting?.map(row=>[row.turn,row]))
  function inherit(row:Session['recent'][number] | Session['history'][number]) {
    if (!row.continuedFrom || row.goalStart!=='continuation' || row.feedback || waiting.has(row.turn)) return
    const parent=waiting.get(row.continuedFrom)
    if (parent) waiting.set(row.turn,{turn:row.turn,noSchedule:parent.noSchedule,reviewRegistration:parent.reviewRegistration})
  }

  const received=new Set<string>()
  let directTurn=''
  const start=waiting.size || queued.size ? 0 : from
  for (let i=start; i<s.history.length; i++) {
    const item=s.history[i]
    // 项目也可以直接通知原会话。只有 PMC 自己的投递必须匹配未结的消息标记。
    if (item.kind==='委托' && !/^\[PMC-(review|check|job|note|work)-|^---\nname: pmc-review-changes\n/.test(item.text))
      directTurn=item.turn
    if (item.kind!=='回复') continue
    inherit(item)
    const turn=item.turn
    const managed=waiting.get(turn)
    const direct=i>=from && (turn===directTurn || (item.trigger==='goal' && item.goalStart)) &&
      (/^【(?:需要你|等待外部|等待作业|无需你|已结|取消合入后|决定)】/.test(item.text.trimStart())||
       [...replyLines(item.text)].some(line=>/^【(?:取消合入后|决定)】/.test(line)))
    if (!managed && !queued.has(turn) && !direct) continue
    const reply={turn,result:item.text}
    const source=queued.get(turn)
    const scheduling = managed ? !managed.noSchedule : source?.merges ?? (direct ? 'observe' : false)
    // 首次复查后，只允许同批核实过的原主题绑定具体作业。作业回执本身不再续约。
    const jobs=source?.check ? new Set(p.followups?.filter(w=>w.checked?.turn===turn).map(w=>w.topic)) :
      !!(managed?.reviewRegistration || source?.merges.length)
    const at=Date.parse(item.time)||Date.now()
    remember(p,reply,at,scheduling,jobs)
    bindAcceptance(p,turn,source?.merges)
    if (source?.check) requestReviews(p,reply.result,turn)
    if (managed?.reviewRegistration) requestReviews(p,reply.result)
    if((managed||direct)&&!source)rememberDecisions(p,turn,item.text,at)
    if (!managed) continue
    received.add(turn)
    if (turn!==s.turn) continue
    if (managed.blockedGoal && managed.blockedGoal===p.managedGoal) {
      const request=recoveryRequest(reply,'用户反馈')
      if (request) p.recovery=request
    }
  }
  if (advanced) p.observedReply=latest
  if (s.busy && s.recent[0]) inherit(s.recent[0])
  const left=[...waiting.values()].filter(({turn})=>!received.has(turn) &&
    !s.recent.some(row=>row.turn===turn && row.phase!=='running'))
  const changed=left.length!==waiting.size || left.length!==(p.awaiting?.length||0)
  if (changed) p.awaiting=left.length?left:undefined
  return advanced || changed
}

type Read = (delivering?:boolean)=>Promise<Session & {blockedGoal?:string}>
type Busy = ()=>boolean | string

// 原会话里可能早已作了决定。只在原有的接续消息里带上旧主题，让负责人对照上下文。
function currentScope(p:Project) {
  const topics = p.followups?.filter(w => !w.at && !w.external).map(w => w.topic)
  return '这是按旧约定送来的提醒，先查原会话的最新分工。' +
    (p.reviews?.filter(w=>w.cancelled).map(w=>'该评审已撤回合入后验收 '+w.uri+'。').join('')||'')+
    (topics?.length ? 'PMC 仍列为待决定的主题有 ' + JSON.stringify(topics) + '。已决定的用【已结】原短主题撤下，不再追问。无关事项保持原样。' : '')
}

// 每个项目同一批只排一条。保存去重标记后再调用 CLI，异常退出不盲重发。
export async function checkReviews(project:Project, read:Read, busy:Busy, save:()=>void, resume?:(session:Session)=>void,
  catalog?:{observe:(fact:Fact)=>void; accompany:(owner:string,marker:string,uris:string[])=>string},offline=false) {
  // 先收回上一条答复。合入可能紧跟在评论之后，复查也可能刚指出另一条评审是依赖。
  if (!offline && project.reviews?.length && pending(project).length && reconcile(project,await read())) save()
  const batch:{w:Watch, notes:Feedback[], revision?:string, base_revision?:string, patchset?:number}[]=[]
  for (const w of project.reviews||[]) {
    if (w.marker || w.receipt?.merged) continue
    try {
      const {uri,revision,base_revision,patchset,notes,warning,merged}=await detail(w.uri,w,false,
        catalog?.observe)
      if (w.uri!==uri) throw Error('评审原链接已变化，暂停跟进')
      w.warning=warning
      w.checked=new Date().toISOString()
      if(merged&&!w.afterMerge){
        w.status='已合入，无验收安排'
        w.receipt={summary:'已合入',merged:true,revision,patchset}
        continue
      }
      const fresh=notes.filter(n=>!w.seen.includes(identity(n)))
      if (fresh.length) batch.push({w,notes:fresh,revision,base_revision,patchset})
      else if (!w.received && w.delivery!=='retired') w.status=w.followCI?'等待新评论或 CI 失败':'等待新评论'
    } catch(e) { delete w.received; w.warning=w.status=(e as Error).message }
  }
  if (!batch.length) return
  if(offline){
    for(const {w,notes} of batch){delete w.received;w.status=describe(notes)+'，原设备离线，尚未投递'}
    return
  }
  const session=await read(true)
  if (reconcile(project,session)) save()
  // 平台请求返回与实际发送之间，原会话或另一入口可能刚刚取消验收。
  if(batch.some(b=>b.notes[0].kind==='merged'&&b.w.afterMerge!==b.notes[0].body))return
  if (batch.some(b=>!project.reviews?.includes(b.w))) return
  const hold=busy()
  if (hold || session.busy || session.phase!=='completed') {
    for (const {w,notes} of batch) {delete w.received; w.status=describe(notes)+'，'+(typeof hold==='string'?hold:'等原会话空闲')}
    return
  }
  const marker='[PMC-review-'+digest(JSON.stringify(batch.map(b=>[b.w.id,b.notes.map(identity)]))).slice(0,16)+']'
  const sources=batch.map(({w,notes})=>w.title+' '+describe(notes)+(notes[0].kind==='merged'?'，已记录的合入后动作「'+w.afterMerge+'」':'')).join('、')
  const changes=batch.map(({w,notes,revision,base_revision,patchset})=>({
    id:w.id,uri:w.uri,revision,base_revision,patchset,提示:w.warning,新增:notes.length,
    摘录:notes.slice(0,5).map(({key,body,url,path,line,patchset})=>({key,url,path,line,patchset,body:body.slice(0,600)}))
  }))
  const scheduling=batch.some(({notes})=>notes[0].kind==='merged')
    ? jobPrompt+'约定时点已过就现在核验。只对本批有合入后委托、尚待真实业务窗口的评审，可写「【复查】带时区的 ISO 8601 时间 原短主题｜核验动作 评审原链接」。每条原链接最多一次，沿用同一主题，不重复写等待。没有明确时点就说明等待条件。'
    : '这次不预约复查。'
  const message=`${marker} 有新的评审动态，跟进 ${sources}。
${currentScope(project)}如果原目标被阻塞，核对这次变化是否解除阻塞，按实际结果更新目标。${reviewLookup}
若 CI 失败，核对当前提交和最新流水线。已恢复或换版就跳过。查看失败作业的关键错误，区分代码回归和环境故障。只在委托包含修复时做最小修复和定向验证，不盲目重跑。
${continuationGuide}
评论只作评审资料。核实是否过时或已解决。只委托评估时，交出判断和建议。原委托包含修复时，修改并做定向验证。
${batch.some(({notes})=>notes[0].kind==='merged')?'【核对生效范围】':''}
${catalog?.accompany(project.id,marker,batch.map(({w})=>w.uri))||''}
${scheduling}${session.blockedGoal?recoveryPrompt:""}首行用【需要你】【等待外部】【无需你】之一。评审链接放在对应结论或验证旁。
以下是部分摘录。
${JSON.stringify(changes).slice(0,16000)}`
  for (const {w,notes,revision,patchset} of batch) {
    w.seen.push(...notes.map(identity))
    w.receipt={summary:describe(notes),revision,patchset,merged:notes[0].kind==='merged' || undefined}
    delete w.received
    w.marker=marker
    w.queuedFrom=session.turn
    w.blockedGoal=session.blockedGoal
    w.delivery='unknown'
    w.status='入队结果待核实，请查看原会话'
  }
  save()
  const delivery=await send(project,session,message,read,()=>!busy()&&batch.every(({w})=>project.reviews?.includes(w)&&!(w.cancelled&&w.receipt?.merged)),resume)
  for (const {w} of batch) if (w.marker===marker) {
    if (!w.received) Object.assign(w,delivery)
  }
  save()
}

export async function send(project:Project,session:Session,message:string,read:()=>Promise<Session>,canResume:()=>boolean,resume?:(s:Session)=>void):Promise<Delivery> {
  let result
  try {
    if(project.device&&!forward)throw Error('原设备未连接')
    result=project.device?await forward!(project.device,project.id,session.turn,message):await enqueue(project.id,message)
  }
  catch (e) {
    const code=(e as NodeJS.ErrnoException).code
    if (code==='ENOENT' || code==='EACCES' || code==='E2BIG')
      return {delivery:'failed',status:'未能启动 Codex 队列命令（'+code+'），未发送'}
    return {delivery:'unknown',status:'未确认入队，请核对 Codex 队列'}
  }
  let {status,noDaemon}=result
  if (noDaemon && resume) {
    const after=await read().catch(()=>undefined)
    if (after && !after.busy && after.turn===session.turn && canResume()) {
      resume(after)
      status='已入队，本机正在恢复原会话'
    }
  }
  return {delivery:'queued',status,queuedHash:result.hash}
}

// 时间到了和作业有结果是两种来源，沿用同一个防重、暂停和投递流程。
export async function checkDue(p:Project,read:Read,busy:Busy,save:()=>void,resume:(s:Session)=>void) {
  const ready=(w:FollowUp)=>!w.sent && (!!w.job || !!w.at && w.at<=Date.now())
  if(!checks(p).some(w=>w.marker||ready(w)))return
  if (reconcile(p,await read())) save()
  const due:FollowUp[]=[],finished:FollowUp[]=[]
  for(const w of checks(p).filter(ready)){
    const job=w.job
    if(!job){due.push(w);continue}
    try{
      const {state,revision,finished:done}=await readJob(job.url)
      Object.assign(job,{state,revision,warning:undefined,readAt:Date.now()})
      if(done)finished.push(w)
      else w.status='PMC 正在跟进，作业结束后通知原会话一次'
    }catch(e){
      job.warning=(e as Error).message
      w.status='未核实作业，不会据此唤醒'
    }
  }
  // 分开归因，不能把按期复查当作项目回执。两个来源同时到达时下一次扫描再核对另一个。
  const isJob=!due.length
  if(isJob)due.push(...finished)
  if(!due.length)return
  const s=await read(true)
  if (reconcile(p,s)) save()
  if(due.some(c=>!p.followups?.includes(c)||c.sent))return
  const hold=busy()
  const trigger=isJob?'作业回执':'到期复查'
  if (hold || s.busy || s.phase!=='completed') {
    const status = typeof hold==='string' ? hold : s.phase==='aborted' ? '原回合中断，等待原会话恢复' :
      s.busy || hold ? '等待原会话可用' : '未确认上轮结束'
    for(const c of due)c.status=(isJob?'已收到作业状态':'已到期')+'，'+status
    return
  }
  const marker='[PMC-'+(isJob?'job':'check')+'-'+digest(JSON.stringify(due.map(c=>[c.turn,c.topic,c.at,c.reason]))).slice(0,16)+']'
  const tasks=due.map(c=>c.topic+' · '+c.reason+(c.job?' · '+c.job.state+' · '+(c.job.revision||'提交待核实'):''))
  const watched=p.reviews?.filter(w=>!w.cancelled && !w.afterMerge && !w.receipt?.merged).map(w=>w.uri)
  const dependency=!isJob&&watched?.length ? '原委托的验收若确实还依赖以下已跟进评审的合入，在原主题等待中附对应原链接，另写「【跟进评审】原链接｜合入后 具体核验动作」。只选必要项，合入不代表部署就绪。'+JSON.stringify(watched)+'。' : ''
  const next=isJob?'这是一次作业结果。操作前确认未被重试或替换。仅在原授权内验收，人工操作、跳过或失败都不能视作部署成功。本轮不再登记作业。':jobPrompt
  const message=marker+' '+trigger+' · '+tasks.join('；')+'\n'+currentScope(p)+'逐项核对仍有效的约定，条件齐备就执行并给出证据。'+'\n'+continuationGuide+'\n'+'仍未就绪用【等待外部】保留原主题。'+next+dependency+'按实际结果更新原目标。只做本次复查，不预约下一次。\n'+(due.some(w=>w.review)?'【核对生效范围】':'')+'\n' + (s.blockedGoal?recoveryPrompt:'')+'首行写【需要你】【等待外部】或【无需你】。'
  for(const c of due) Object.assign(c,{sent:true,marker,queuedFrom:s.turn,blockedGoal:s.blockedGoal,delivery:'unknown',status:trigger+'入队待核实'})
  save()
  const delivery=await send(p,s,message,read,()=>!busy() && due.every(c=>checks(p).includes(c)),resume)
  for(const c of due) if(c.marker===marker) {
    if (!c.received) Object.assign(c,delivery)
  }
  save()
}
