// 每次委托只设置一次原生目标。后续回合由 Codex 启动。
import { spawn } from 'node:child_process'
import { createInterface } from 'node:readline'
import { followUpPrompt, recoveryPrompt } from './followups.ts'
import { goalKey, skill, latest, wrapUp } from './pmc.ts'

type Snapshot = Awaited<ReturnType<typeof latest>>
type Approval = { id: string | number, text: string }
type Options = {
  mode: 'goal' | 'message' | 'queue' | 'handoff' | 'unblock'
  managedGoal?: string
  resume?: boolean
  reminded?: boolean
  onFirstTurn?: (turn:string)=>void
  onTurnEnd?: (id:string)=>void
}
export function runGoal(threadId: string, session: Snapshot, task: string, budget: number|null, options:Options) {
  const {mode, managedGoal, resume, reminded=false, onTurnEnd}=options
  const unblock=mode==='unblock'
  let key:string|undefined, blockedGoal:string|undefined
  const message = mode === 'message' || mode === 'queue'
  const handoff = mode === 'handoff'
  const proc = spawn('codex', ['app-server'], { cwd: session.cwd, stdio: ['pipe','pipe','inherit'] })
  const finished = new Promise<void>(resolve=>proc.once('close',()=>resolve()))
  const info = { reminded, message, turnId: '', status: 'connecting', rounds: 0, used: 0, budget, task, error: '', approvals: [] as Approval[] }
  const completed = new Map<string, number>()
  let seq = 0, turn = '', stopped = false, submitted = false
  const pending = new Map<number, {resolve: (r: any) => void, reject: (e: Error) => void}>()
  const send = (obj: object) => proc.stdin.write(JSON.stringify(obj) + '\n')
  function rpc(method: string, params: object) {
    return new Promise<any>((resolve, reject) => {
      pending.set(++seq, {resolve,reject})
      send({ id: seq, method, params })
    })
  }
  function close(error?: Error) {
    if (stopped) return
    stopped = true
    if (error) { info.error = error.message; info.status = 'error' }
    info.approvals = []
    for (const p of pending.values()) p.reject(error ?? Error('连接已关闭'))
    pending.clear()
    proc.stdin.end()
    proc.kill()
  }
  proc.on('error', close)
  proc.stdin.on('error', close)
  proc.on('exit', () => close(Error('Codex 已断开，请到原会话核对目标状态。')))
  const terminal = () => !['active','connecting'].includes(info.status)
  // 只消费原生目标上报的累计值。最多送达一次，不另开回合或强停。
  let attemptedTurn=''
  const wrapAt = Number(process.env.PMC_WRAP_TOKENS || 300000)
  function suggestWrap() {
    if (!turn || attemptedTurn===turn || message || info.status!=='active' || info.reminded || !(wrapAt>0 && info.used>=wrapAt)) return
    attemptedTurn=turn
    info.reminded=true
    rpc('turn/steer',{threadId,expectedTurnId:turn,input:[{type:'text',text:wrapUp}]}).catch(()=>{
      // 回合恰好结束时，可交给该目标自然启动的下一轮。
      info.reminded=false
    })
  }
  const lines = createInterface({input: proc.stdout})
  lines.on('line', line => {
    const {id, method, params: p, result, error} = JSON.parse(line)
    if (!method) {
      const ack = pending.get(id)
      pending.delete(id)
      if (error) ack?.reject(Error(error.message))
      else ack?.resolve(result)
      return
    }
    if (id != null) {
      if (['item/commandExecution/requestApproval','item/fileChange/requestApproval'].includes(method))
        info.approvals.push({id, text: [p.reason, p.command || p.grantRoot || p.itemId, p.cwd].filter(Boolean).join('\n')})
      else send({id, error:{code:-32601, message:'请在原生 Codex 中处理 ' + method}})
      return
    }
    if (!submitted || p?.threadId !== threadId) return
    if (method === 'turn/started') {
      turn = info.turnId = p.turn.id
      if (++info.rounds===1) options.onFirstTurn?.(turn)
      suggestWrap()
    }
    if (!message && method === 'thread/goal/updated') {
      // resume 可能晚到一条旧目标快照，不能据此关闭新委托。
      if (info.status === 'connecting' && !turn && p.goal.status !== 'active') return
      info.status = p.goal.status
      info.used = p.goal.tokensUsed
      if (!p.turnId || p.turnId===turn) suggestWrap()
      if (!turn && terminal()) close()
    }
    if (method === 'turn/completed' && turn === p.turn.id) {
      if (mode!=='queue' && p.turn.status==='completed') {
        completed.set(turn,Date.now())
        onTurnEnd?.(threadId)
      }
      turn = ''
      info.approvals = []
      if (p.turn.status === 'failed') close(Error(p.turn.error?.message || '回合失败'))
      else if (p.turn.status === 'interrupted' && !terminal()) close(Error('回合已中断，请核对原生目标。'))
      else if (message) { info.status = 'replied'; close() }
      else if (terminal()) close()
    }
  })
  async function begin() {
    await rpc('initialize', {clientInfo:{name:'pmc_v4',version:'0.1'},capabilities:{experimentalApi:true}})
    send({method:'initialized',params:{}})
    const owner=skill()+'\n当前在 PMC 网页。'+followUpPrompt
    const objective = task + '\n\n' + owner + '\n达到验收条件后更新原生目标。无需用户处理时明确说明。'
    const {goal} = await rpc('thread/goal/get',{threadId})
    if (resume && (goal?.status !== 'paused' || goal.objective !== objective))
      throw Error('暂停的目标已改变，请到原会话核对。')
    if (handoff && goal?.status!=='budgetLimited') throw Error('原目标状态已变化，请重新核对。')
    // 新证据可以交给已阻塞的原会话，保留目标，不重设或另开线程。
    const feedback = message && goal?.status === 'blocked'
    if (!process.env.PMC_CODEX_REMOTE && feedback && managedGoal && goalKey(goal)===managedGoal) blockedGoal=managedGoal
    const sameBlocked=(g:typeof goal)=>g?.status==='blocked' && managedGoal && goalKey(g)===managedGoal
    if (unblock) {
      if (!sameBlocked(goal)) throw Error('目标已变化或已暂停，未自动恢复。')
      if (process.env.PMC_CODEX_REMOTE) throw Error('请在远端原会话核实目标并继续。')
      const queue=await rpc('thread/queue/list',{threadId,limit:1})
      if (queue.data?.length!==0 || queue.nextCursor!==null) throw Error('队列未清空，未自动恢复。')
      info.task=goal.objective.split('\n\n---\nname: pmc-owner')[0].trim()
      info.budget=goal.tokenBudget
    }
    if (!unblock && !handoff && !resume && !feedback && goal && goal.status !== 'complete') throw Error('已有目标（' + goal.status + '），请先在原会话处理。')
    // CLI 无本地 daemon 时，恢复原线程就能消费队列，不再发一次 turn/start。
    if (mode === 'queue') {
      submitted = true
      info.status = 'active'
      await rpc('thread/resume',{threadId,excludeTurns:true})
      setTimeout(()=>{
        if (!info.turnId) close(Error('未看到队列启动，请核对原会话。'))
      },15000).unref()
      return
    }
    const r = handoff
      ? await rpc('thread/start',{cwd:session.cwd,modelProvider:session.provider||undefined,model:session.modelId||undefined})
      : await rpc('thread/resume',{threadId,excludeTurns:true})
    if ((handoff ? r.thread.id===threadId : r.thread.id!==threadId) || r.thread.status.type !== 'idle' ||
        (session.provider && session.provider !== r.modelProvider))
      throw Error('原会话未空闲或提供方不一致，未提交。')
    threadId = r.thread.id
    if (unblock) {
      // 目标恢复由系统发起。只改原目标状态，不重写目标、预算，也不追加“继续”。
      const {data}=await rpc('thread/turns/list',{threadId,sortDirection:'desc',limit:1,itemsView:'summary'})
      if (data?.[0]?.id!==session.turn || data[0].status!=='completed' ||
          !sameBlocked((await rpc('thread/goal/get',{threadId})).goal))
        throw Error('原会话或目标已有变化，未自动恢复。')
    }
    submitted = true
    if (message) {
      info.status = 'active'
      const context = feedback ? '\n原目标曾被阻塞。核实新信息是否解除了阻塞，能继续就直接做，按实际结果更新原目标。' : ''
      const text = owner + context + (blockedGoal?recoveryPrompt:'') + '\n\n## 本次委托\n\n' + task
      await rpc('turn/start', {threadId, input:[{type:'text', text}]})
      return
    }
    const params = resume || unblock ? {} : {objective,tokenBudget:budget}
    const set = await rpc('thread/goal/set',{threadId,...params,status:'active',origin:unblock?'automatic':'user'})
    key=goalKey(set.goal)
    if (info.status === 'connecting') {
      info.status = set.goal.status
      info.used = set.goal.tokensUsed
      if (terminal() && !turn) close()
    }
  }
  const ready=begin().then(()=>threadId)
  ready.catch(close)
  return {
    ready, mode, get key(){return key}, get blockedGoal(){return blockedGoal},
    info, finished, completed, get running() { return !stopped }, get inTurn() { return !!turn && !stopped },
    async steer(text: string, expectedTurnId: string) {
      if (!text || !turn || expectedTurnId !== turn || info.status !== 'active')
        throw Error('原回合已经变化，请核对进展后再发送。')
      await rpc('turn/steer', {threadId, expectedTurnId, input:[{type:'text',text}]})
    },
    approve(id: string | number, accept: boolean) {
      if (!info.approvals.some(a=>a.id===id)) throw Error('请求已结束')
      info.approvals = info.approvals.filter(a=>a.id!==id)
      send({id,result:{decision:accept?'accept':'decline'}})
    },
    async pause() {
      if (!message && info.status === 'active') await rpc('thread/goal/set',{threadId,status:'paused',origin:'user'})
      if (turn && !stopped) await rpc('turn/interrupt',{threadId,turnId:turn})
    }
  }
}
