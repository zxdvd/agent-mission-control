import { connectCodex } from './native.ts'
import { report } from './followups.ts'
import { workspaceInstructions } from './workspace.ts'
import { spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { createReadStream, globSync, readFileSync, statSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { once } from 'node:events'

function stop(message: string): never {
  console.error(message)
  process.exit(1)
}

export function threadId(link: string) {
  const id = link.trim().replace(/^codex:\/\/threads\//i, '').replace(/\/$/, '').toLowerCase()
  if (!/^[\da-f]{8}(-[\da-f]{4}){3}-[\da-f]{12}$/.test(id))
    throw Error('请输入 Codex 会话链接或 UUID。')
  return id
}

export const wrapUp='请就当前进展收尾，做完最关键的验证，交付结果、证据与未完成项，并如实更新目标状态，不再扩展范围。'

export const skill = () => readFileSync(new URL('./skills/pmc-owner/SKILL.md', import.meta.url), 'utf8') + '\n' + workspaceInstructions

// 只读取原会话，缺少记录时不自动换人或另开会话。
export function sessionFile(id: string) {
  const home = process.env.CODEX_HOME || join(homedir(), '.codex')
  const files = globSync(`sessions/**/rollout-*-${threadId(id)}.jsonl`, { cwd: home })
  if (files.length === 0) return undefined
  if (files.length !== 1) throw Error('无法定位唯一的本机 Codex 会话，请检查当前账号和会话链接。')
  return join(home, files[0])
}

export async function latest(id: string, file = sessionFile(id)) {
  return file ? readSession(file)() : nativeSession(threadId(id))
}

// 会话可能很长。只追加解析已完整落盘的记录，不把工具上下文送到网页。
export function readSession(file: string) {
  let offset = 0, inode = -1, mtime = -1
  let view = sessionView()
  async function update() {
    const stat = statSync(file)
    if (stat.ino !== inode || stat.size < offset || (stat.size === offset && mtime !== stat.mtimeMs)) {
      view = sessionView()
      offset = 0
    }
    inode = stat.ino
    mtime = stat.mtimeMs
    if (stat.size > offset) {
      let tail = ''
      const stream = createReadStream(file, {start: offset, end:stat.size-1, encoding:'utf8'})
      for await (const part of stream) {
        const lines = (tail + part).split('\n')
        tail = lines.pop()!
        for (const line of lines) {
          if (line.trim()) view.consume(line)
          offset += Buffer.byteLength(line) + 1
        }
      }
    }
    return view.snapshot()
  }
  let reading: ReturnType<typeof update> | undefined
  return () => reading ??= update().finally(() => { reading = undefined })
}

// 桌面端、归档或分页存储可能没有标准路径。只读原生记录，不 resume 或另建项目。
async function readNative<T>(read:(rpc:(method:string,params:object)=>Promise<any>)=>Promise<T>) {
  const connection=connectCodex()
  const timeout=setTimeout(()=>connection.close(Error('读取原会话超时。')),30000)
  try {
    await connection.ready
    return await read(async (method,params)=>{
      try { return await connection.rpc(method,params) }
      catch (e) {
        if (/missing source rollout/i.test((e as Error).message)) throw Error('Codex 能看到会话，但缺少原始记录，无法读取历史。请在原设备核实或连接接续会话。')
        throw Error('本机 Codex 无法读取该会话的历史，请核对账号、设备和链接。')
      }
    })
  } finally {clearTimeout(timeout); connection.close()}
}

// 目标身份不受用量和状态更新影响。缺少依据时不允许自动恢复。
export function goalKey(goal?: {threadId: string, objective: string, createdAt: number} | null) {
  if (!goal?.threadId || !goal.objective || !Number.isFinite(goal.createdAt)) return
  const identity = JSON.stringify([goal.threadId, goal.createdAt, goal.objective])
  return createHash('sha256').update(identity).digest('hex')
}

export function nativeGoal(id:string, emptyTurn?:string) {
  return readNative(async rpc=>{
    const {goal}=await rpc('thread/goal/get',{threadId:id})
    if (goal===null) return null
    if (goal?.threadId!==id || !goal.status) throw Error('无法核实原生目标。')
    // 服务重启后，日志里的 task_complete 可能只有结束时间。按同一回合核实原生失败，不能用空白推断失败。
    let failure:string|undefined
    if (emptyTurn && goal.status==='blocked') {
      const page=await rpc('thread/turns/list',{threadId:id,itemsView:'summary',sortDirection:'desc',limit:1}).catch(()=>null)
      const turn=page?.data?.[0]
      if (turn?.id===emptyTurn && turn.status==='failed') failure=turn.error?.message || '本轮执行失败，请查看原会话。'
    }
    return {key:goalKey(goal),status:goal.status as string, used:goal.tokensUsed as number, budget:goal.tokenBudget as number|null, failure}
  })
}

// 只认一条已知的 PMC 消息。队列里还有其他工作时不代用户启动。
export function soleMarker(page: {data?:{input?:{type:string,text?:string}[]}[],nextCursor?:string|null}) {
  if (page.nextCursor!==null || page.data?.length!==1) return
  const input=page.data[0].input
  if (input?.length===1 && input[0].type==='text') return input[0].text?.match(/^(\[PMC-(?:review|check|job)-[a-f0-9]+\]) /)?.[1]
}

export async function queuedMarker(id:string) {
  if (process.env.PMC_CODEX_REMOTE) return
  return readNative(async rpc=>soleMarker(await rpc('thread/queue/list',{threadId:id,limit:1}))).catch(()=>undefined)
}

// 只看有无排队消息。远端的队列不能用本机列表代替。
export async function queueEmpty(id:string) {
  if (process.env.PMC_CODEX_REMOTE) return undefined
  return readNative(async rpc=>{
    const page=await rpc('thread/queue/list',{threadId:id,limit:1})
    if (!Array.isArray(page.data)) return undefined
    if (page.data.length) return false
    return page.nextCursor===null ? true : undefined
  }).catch(()=>undefined)
}

export function nativeSession(id:string) {
  return readNative(async rpc=>{
    const {thread}=await rpc('thread/read',{threadId:id,includeTurns:false})
    if(thread.id!==id)throw Error('原会话标识不一致。')
    const view=sessionView()
    const log=(type:string,payload:object,ms?:number)=>view.consume(JSON.stringify({type,payload,timestamp:ms?new Date(ms).toISOString():''}))
    log('session_meta',{cwd:thread.cwd,model_provider:thread.modelProvider})
    const emptyCandidate = thread.status?.type === 'idle' && !thread.preview
    let cursor=null
    do {
      let page
      try {
        page=await rpc('thread/turns/list',{threadId:id,itemsView:'summary',sortDirection:'asc',limit:50,cursor})
      } catch (error) {
        // 刚创建的会话可能还没有可分页的记录。只接受原生服务明确核实的空会话。
        if (cursor || !emptyCandidate) throw error
        const {thread:check}=await rpc('thread/read',{threadId:id,includeTurns:true})
        if (check.id!==id || check.status?.type!=='idle' || check.preview ||
            !Array.isArray(check.turns) || check.turns.length) throw error
        break
      }
      for(const t of page.data){
        const event=(type:string,data:object,ms:number)=>log('event_msg',{type,turn_id:t.id,...data},ms)
        event('task_started',{},t.startedAt*1000)
        let answer=''
        for(const item of t.items){
          if(item.type==='userMessage')event('item_completed',{item:{...item,type:'UserMessage'}},item.completedAtMs||t.startedAt*1000)
          if(item.type==='agentMessage' && item.text){
            event('item_completed',{item:{type:'AgentMessage',content:[{text:item.text}]}},item.completedAtMs)
            if(item.phase!=='commentary')answer=item.text
          }
        }
        if(t.status==='completed')event('task_complete',{last_agent_message:answer,duration_ms:t.durationMs},t.completedAt*1000)
        else if(['interrupted','failed'].includes(t.status))event('turn_aborted',{},t.completedAt*1000)
      }
      cursor=page.nextCursor
    }while(cursor)
    const last=view.snapshot()
    if (!last.turn && !emptyCandidate)
      throw Error('本机 Codex 仅返回会话信息，未读到回合。')
    last.modelId=thread.model||''
    last.checkGoal=true
    last.summary=last.turn ? 'Codex 原生历史 · '+last.summary : '新会话 · 可以直接交代第一项工作'
    last.busy=last.busy||thread.status?.type==='active'
    return last
  })
}

// 识别负责人约定的首行标记，界面文案不参与分类。
export function handoffKind(result:string):'action'|'waiting'|'done'|'unmarked' {
  result=result.trimStart()
  if (result.startsWith('【需要你】')) return 'action'
  if (/^【等待(?:外部|作业)】/.test(result)) return 'waiting'
  if (result.startsWith('【无需你】')) return 'done'
  return 'unmarked'
}

const phases = { unknown:'', running:'未完成', aborted:'已中断', completed:'本轮已结束' }

// 队列原消息留给核销。回看只展示当时送到负责人的材料，不用今天的评审详情覆盖旧版本。
export function visibleInput(text: string) {
  if (text.startsWith('---\nname: pmc-review-changes\n')) return text.split('\n## 本次盘点\n').at(-1)?.split('\n')[0]||'只读核对变更'
  const match = /^\[PMC-(review|check|job)-[a-f0-9]+\] ([^\n]*)/.exec(text)
  if (!match) return text
  if (match[1] !== 'review') return match[2]
  const fallback = match[2] + '（回执摘录不完整）'
  try {
    const changes = JSON.parse(text.slice(text.lastIndexOf('\n') + 1))
    if (!Array.isArray(changes) || !changes.length) return fallback
    return changes.map(change => {
      const { uri, revision, base_revision, patchset, 摘录: notes } = change
      if (!uri || !Array.isArray(notes)) return fallback
      const version = [revision && '提交 ' + revision, base_revision && '基线 ' + base_revision,
        patchset && '补丁集 ' + patchset].filter(Boolean).join(' · ')
      const kind = notes[0]?.key === 'merged' ? '合入后委托' : '评审摘录'
      const quotes = notes.map(n => {
        const location = n.path && (n.path + (n.line ? ':' + n.line : ''))
        return [location, n.body, n.url].filter(Boolean).join(' ')
      })
      return [kind + ' · ' + quotes.join('\n'), change.提示, uri, version].filter(Boolean).join('\n')
    }).join('\n\n')
  } catch {
    return fallback
  }
}

// 轮次保留启动依据，包括没有最终回复的中断。工作台常规刷新只取最后五轮。
type TurnRecord = {
  turn: string
  trigger: string
  goalStart?: 'activation' | 'continuation'
  continuedFrom?: string
  started: string
  ended?: string
  phase: keyof typeof phases
  feedback: boolean
  input?: string
  excerpt: string
}

function excerpt(text: string) {
  return text.length > 160 ? text.slice(0,160) + '…' : text
}

function sessionView() {
  const turns: TurnRecord[] = []
  let current: TurnRecord | undefined
  // 只有读到目标激活记录，后续的连续 goal 回合才有归属依据。
  let goalRevision=0
  let nextGoal: TurnRecord['goalStart']
  let activeGoal: {objective:string, created?:number, id?:string} | undefined
  let phase:keyof typeof phases='unknown'
  const history: {
    kind:string, text:string, time:string, turn:string, trigger:string,
    cwd?:string, request?:string, deliveries?:string[], goalStart?:TurnRecord['goalStart'], continuedFrom?:string, feedback?:boolean
  }[] = []
  let pendingGoal: typeof history[number] | undefined
  const outcomes: {items:string[],turn:string,time:string,trigger:string,goalStart?:TurnRecord['goalStart'],feedback?:boolean}[] = []
  let next=''
  let request = '', objective = '', updated = '', previousTime = '', previousTurn = ''
  const priorInputs: string[] = []
  let cwd = '', provider = '', time = ''
  let turn = '', modelId = '', model = '', result = '', usage = '', duration = ''
  let trigger = '', progress = '', progressTime = '', previous = '', final = ''
  const responses = new Set<string>()
  let totals:{input_tokens:number,cached_input_tokens:number,output_tokens:number}|undefined
  function consume(line: string) {
    const { type, payload: p, timestamp = '' } = JSON.parse(line)
    if (type === 'event_msg' && (p.type === 'thread_goal_updated' || p.type === 'thread_goal_cleared')) goalRevision++
    if (type === 'event_msg' && p.type === 'thread_goal_cleared') {
      objective = ''
      pendingGoal = undefined
      activeGoal = undefined
      nextGoal = undefined
    }
    if ((type === 'event_msg' && p.type === 'thread_goal_updated') ||
        (type === 'response_item' && p.type === 'function_call_output' && p.name === 'goal_objective')) {
      const raw = p.goal?.objective ?? p.output
      if (type === 'event_msg') {
        // 用量快照也走 updated，只有目标身份变化或重新激活才开始一段新记录。
        const goal = p.goal
        if (goal?.status === 'active' && typeof raw === 'string' && raw.trim()) {
          const created = goal.createdAt ?? goal.created_at
          const id = goal.id ?? goal.goalId ?? goal.goal_id
          const changed = !activeGoal || activeGoal.objective !== raw ||
            (created != null && activeGoal.created != null && activeGoal.created !== created) ||
            (id != null && activeGoal.id != null && activeGoal.id !== id)
          // CLI 有时只落盘恢复时的 active 快照，没有之前的 blocked 快照。
          // 回执打断了原生续轮。它结束后重新激活相同目标，也要从一次启动算起。
          const afterFeedback = current?.phase==='completed' && ['review','check','job','message','queue'].includes(current.trigger)
          if (changed || afterFeedback) nextGoal = 'activation'
          activeGoal = changed ? {objective:raw, created, id}
            : {objective:raw, created:created ?? activeGoal?.created, id:id ?? activeGoal?.id}
        } else if (goal?.status != null && goal.status !== 'active') {
          activeGoal = undefined
          nextGoal = undefined
        }
      }
      if (typeof raw === 'string') {
        // 原生激活事件保存全文，模型上下文里的节选不能反过来覆盖原委托。
        if (type === 'response_item' && objective && /…[\d,]+ tokens? truncated…/.test(raw)) return
        const task = raw.split('\n\n---\nname: pmc-owner')[0].trim()
        if (task !== objective) {
          if (type === 'response_item') {
            nextGoal = undefined
            if (current && phase === 'running') current.goalStart = undefined
          }
          // 目标可以在两轮之间设定。保留设定时间，等下一轮真正启动再确定归属。
          const running = phase === 'running'
          const entry = {kind:'目标', text:task, time:timestamp, turn:running ? turn : '', trigger:running ? trigger : ''}
          if (task) history.push(entry)
          pendingGoal = running || !task ? undefined : entry
        }
        objective = task
        if (trigger === 'goal' && phase === 'running' && !current?.feedback) {
          request = task
          if (current && current.goalStart !== 'continuation') current.input = excerpt(task)
        }
      }
    }
    if (type === 'session_meta') {
      nextGoal = undefined
      cwd = p.cwd
      provider = p.model_provider
    }
    if (type === 'event_msg' && p.type === 'task_started') {
      if (turn && turn === p.turn_id) return
      if (result) { previous = result; previousTime = time; previousTurn = turn }
      turn = p.turn_id
      updated = time = timestamp
      trigger = p.turn_attribution?.turn_trigger ?? ''
      if (pendingGoal && trigger === 'goal' && pendingGoal.text === objective)
        Object.assign(pendingGoal, {turn, trigger})
      pendingGoal = undefined
      const eligible = nextGoal === 'activation' || (current?.phase === 'completed' && !current.feedback)
      const goalStart: TurnRecord['goalStart'] = trigger === 'goal' && eligible ? nextGoal : undefined
      const continuedFrom=goalStart==='continuation'?current?.turn:undefined
      current = {turn, trigger, goalStart, continuedFrom, started:timestamp, phase:'running', feedback:false, excerpt:''}
      nextGoal = goalStart ? 'continuation' : undefined
      turns.push(current)
      request = trigger === 'goal' ? objective : ''
      if (request && goalStart !== 'continuation') current.input = excerpt(request)
      priorInputs.length = 0
      progress = progressTime = final = next = ''
      responses.clear()
      totals=undefined
      phase = 'running'
      model = result = usage = duration = ''
    }
    if (!turn || (p.turn_id && p.turn_id !== turn)) return
    const message = type === 'response_item' && p.type === 'message'
    const completed = type === 'event_msg' && p.type === 'item_completed'
    const content = (item: any) => item.content?.map((c: any) => c.text || '').join(' ').trim() || ''
    if ((message && p.role === 'user') || (completed && p.item?.type === 'UserMessage') ||
        (type === 'event_msg' && p.type === 'user_message')) {
      const raw = (p.message ?? content(completed ? p.item : p)).trim()
      if (!raw || raw===wrapUp || /^<(environment_context|codex_internal_context|turn_aborted|permissions instructions|skills_instructions|subagent_notification|user_instructions)\b|^# AGENTS\.md instructions/.test(raw)) return
      const text = raw.startsWith('---\nname: pmc-owner') ? raw.split('\n## 本次委托\n').at(-1).trim() : raw
      if (phase !== 'running') nextGoal = undefined
      if (text && text !== request) {
        if (current && phase === 'running') {
          if (trigger === 'goal' || request) current.feedback = true
          if (!current.trigger && raw.startsWith('---\nname: pmc-owner') && raw.includes('\n## 本次委托\n'))
            current.trigger = 'message'
          if (current.trigger === 'queue' && !request) {
            if (/^\[PMC-review-[a-f0-9]+\] /.test(raw)) current.trigger = 'review'
            if (/^\[PMC-check-[a-f0-9]+\] /.test(raw)) current.trigger = 'check'
            if (/^\[PMC-job-[a-f0-9]+\] /.test(raw)) current.trigger = 'job'
          }
          // 多次补充时突出最后一条，完整输入仍在该轮原文中。
          current.input = excerpt(visibleInput(text))
        }
        if (request && phase === 'running') priorInputs.push(visibleInput(request))
        request = text
        history.push({kind:'委托', text, time:timestamp, turn, trigger})
      }
    }
    if ((message && p.role === 'assistant') || (completed && p.item?.type === 'AgentMessage')) {
      const item = message ? p : p.item
      const text = content(item)
      if (item.phase === 'final_answer') final = text
      if (text && progress !== text) { progress = text; progressTime = timestamp }
    }
    if (type === 'turn_context') {
      modelId = p.model || ''
      model = [p.model, p.effort].filter(Boolean).join(' ')
      cwd = p.cwd || cwd
    }
    if (type === 'token_usage_record' || type === 'event_msg' && p.type === 'item_completed') updated = timestamp
    if (type === 'token_usage_record' && p.response_id) responses.add(p.response_id)
    if (type==='token_usage_record' && p.turn_token_usage) totals=p.turn_token_usage
    if (type === 'event_msg' && (p.type === 'task_complete' || p.type === 'turn_aborted')) {
      if(totals){
        const {input_tokens:i,cached_input_tokens:c,output_tokens:o}=totals
        if([i,c,o].every(Number.isFinite) && c<=i)
          usage = `输入 ${i}（缓存 ${c}，未缓存 ${i-c}），输出 ${o}`
      }
      updated = time = timestamp
      const aborted = p.type === 'turn_aborted'
      phase = aborted ? 'aborted' : 'completed'
      result = aborted ? '' : p.last_agent_message || final
      if (current) {
        current.phase = phase
        current.ended = timestamp
        current.excerpt = excerpt(result)
      }
      if (result) {
        const summary=report(result)
        next=summary.next
        const deliveries=summary.deliveries.length?summary.deliveries:undefined
        const source = current?.trigger || trigger
        if (deliveries) {
          outcomes.unshift({items:deliveries,turn,time,trigger:source,goalStart:current?.goalStart,feedback:current?.feedback})
          if (outcomes.length > 3) outcomes.pop()
        }
        // 保留当时的输入。后续回合可能已换题，不能拿当前目标解释以前的结论。
        const input = [...priorInputs, visibleInput(request)].filter(Boolean).join('\n\n本轮补充 · ')
        history.push({kind:'回复',text:result,time,turn,trigger:source,cwd,request:input || undefined,
          goalStart:current?.goalStart,continuedFrom:current?.continuedFrom,feedback:current?.feedback,deliveries})
      }
      if (p.duration_ms != null) duration = `${p.duration_ms / 1000} 秒`
    }
  }
  function snapshot() {
    const source = trigger && `触发 ${trigger}`
    const count = responses.size ? `记录到 ${responses.size} 个响应` : ''
    const busy = phase === 'running'
    const [delivery, ...earlierDeliveries] = outcomes
    const state = phases[phase]
    const summary = busy ? [model,source,state] : [model, source, state, duration, count, usage || '本轮用量未知']
    return { turn, result, goalRevision, objective, delivery, earlierDeliveries, next, turns, turnCount:turns.length,
      recent:turns.slice(-5).reverse().map(r=>({...r})), handoff:handoffKind(result), request:visibleInput(request), history, time, updated, cwd, provider, busy, phase, state, model, modelId, checkGoal:!!goalRevision||!!objective||trigger==='goal',
      previous: result ? '' : previous, previousTurn, previousTime, progressTime, progress: busy ? progress : '',
      summary: summary.filter(Boolean).join(' · ') }
  }
  return {consume, snapshot}
}

async function main() {
  const [link, ...words] = process.argv.slice(2)
  const id = threadId(link || '')
  let last = await latest(id)
  const task = words.join(' ').trim()
  if (task) {
    if (last.busy) stop('原会话有未结束的回合，请先查看原会话。')
    const codex = spawn('codex', ['exec', 'resume', '--json', id.toLowerCase(), '-'], { stdio: ['pipe', 'pipe', 'inherit'] })
    const done = once(codex, 'close')
    codex.stdin.end(`${skill()}\n\n## 本次委托\n\n${task}\n`)
    for await (const line of createInterface({ input: codex.stdout })) {
      const event = JSON.parse(line)
      if (event.type === 'thread.started') console.error('已接入原会话', event.thread_id)
      if (event.type === 'error') console.error(event.message)
    }
    const [code] = await done
    if (code !== 0) stop('Codex 未正常结束，请核对原会话。')
    const next = await latest(id)
    if (next.turn === last.turn) stop('未找到新一轮记录，请核对原会话。')
    last = next
  }
  if (!last.turn) stop('未找到回合记录。')
  console.error(last.summary)
  if (last.result) console.log(last.result)
  else if (task) stop('本轮没有可读取的最终回复，请核对原会话。')
}

if (import.meta.main) main().catch(err => stop(err.message))
