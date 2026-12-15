// 每次委托只设置一次原生目标。后续回合由 Codex 启动。
import { connectCodex } from './native.ts'
import { followUpPrompt, recoveryPrompt } from './followups.ts'
import { goalKey, skill, latest, wrapUp, soleMarker } from './pmc.ts'

type Snapshot = Awaited<ReturnType<typeof latest>>
type Approval = { id: string | number, text: string }
type Options = {
  mode: 'goal' | 'message' | 'queue' | 'handoff' | 'unblock'
  managedGoal?: string
  reviewPrompt?: string
  inspection?: string
  queueMarkers?:string[]
  resume?: 'active' | 'paused'
  reminded?: boolean
  onNotSent?: ()=>void
  onFirstTurn?: (turn:string)=>void
  onTurnStart?: (turn:string, blockedGoal?:string)=>void
  onTurnEnd?: (id:string,turn:string,ok:boolean)=>void
}
export function runGoal(threadId: string, session: Snapshot, task: string, budget: number|null, options:Options) {
  const {mode, managedGoal, resume, reminded=false, onTurnEnd}=options
  const unblock=mode==='unblock'
  let key:string|undefined, blockedGoal:string|undefined
  const message = mode === 'message' || mode === 'queue'
  const handoff = mode === 'handoff'
  const info = { reminded, message, turnId: '', status: 'connecting', rounds: 0, used: 0, budget, task, error: '', approvals: [] as Approval[] }
  let turn = '', stopped = false, submitted = false
  const connection = connectCodex(session.cwd, notify, close)
  const {rpc,send,finished} = connection
  function close(error?: Error) {
    if (stopped) return
    stopped = true
    if (error) { info.error = error.message; info.status = 'error' }
    info.approvals = []
    connection.close()
  }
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
  function notify({id,method,params:p}:any) {
    if (p?.threadId && p.threadId!==threadId) return
    if (id != null) {
      if (['item/commandExecution/requestApproval','item/fileChange/requestApproval'].includes(method))
        info.approvals.push({id, text: [p.reason, p.command || p.grantRoot || p.itemId, p.cwd].filter(Boolean).join('\n')})
      else send({id, error:{code:-32601, message:'请在原生 Codex 中处理 ' + method}})
      return
    }
    if (!submitted || p?.threadId !== threadId) return
    if (method === 'turn/started') {
      turn = info.turnId = p.turn.id
      if (mode!=='queue') options.onTurnStart?.(turn,blockedGoal)
      if (++info.rounds===1) options.onFirstTurn?.(turn)
      suggestWrap()
    }
    // resume 在设置新目标前也可能通知没有旧目标。
    if (!message && info.status==='active' && method === 'thread/goal/cleared') {
      info.status='cleared'
      if (!turn) close()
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
      if (mode!=='queue') onTurnEnd?.(threadId,turn,p.turn.status==='completed')
      turn = ''
      info.approvals = []
      if (p.turn.status === 'failed') close(Error(p.turn.error?.message || '回合失败'))
      else if (p.turn.status === 'interrupted' && !terminal()) close(Error('回合已中断，请核对原生目标。'))
      else if (message) { info.status = 'replied'; close() }
      else if (terminal()) close()
    }
  }
  async function begin() {
    await connection.ready
    const owner=skill()+'\n当前在 PMC 网页。'+followUpPrompt
    const objective = task + '\n\n' + owner + (options.reviewPrompt || '') + '\n达到验收条件后更新原生目标。无需用户处理时明确说明。'
    const {goal} = await rpc('thread/goal/get',{threadId})
    if (handoff && goal?.status!=='budgetLimited') throw Error('原目标状态已变化，请重新核对。')
    // 新证据可以交给已阻塞的原会话，保留目标，不重设或另开线程。
    const feedback = message && goal?.status === 'blocked'
    if (!process.env.PMC_CODEX_REMOTE && feedback && managedGoal && goalKey(goal)===managedGoal) blockedGoal=managedGoal
    const expected = unblock ? 'blocked' : resume
    const sameGoal=(g:typeof goal)=>g?.status===expected && managedGoal && goalKey(g)===managedGoal
    if (expected) {
      if (!sameGoal(goal)) throw Error('原目标或状态已改变，请核对后再继续。')
      if (process.env.PMC_CODEX_REMOTE) throw Error('请在远端原会话核实目标并继续。')
      const queue=await rpc('thread/queue/list',{threadId,limit:1})
      if (queue.data?.length!==0 || queue.nextCursor!==null) throw Error('请先核对原会话的排队消息。')
      info.task=goal.objective.split('\n\n---\nname: pmc-owner')[0].trim()
      info.budget=goal.tokenBudget
      info.used=goal.tokensUsed
      if (resume) {
        const {data}=await rpc('thread/turns/list',{threadId,sortDirection:'desc',limit:1,itemsView:'summary'})
        if (data?.[0]?.id!==session.turn || !['completed','interrupted','failed'].includes(data[0].status))
          throw Error('原会话已有新进展，请刷新。')
      }
    }
    if (!expected && !handoff && !feedback && goal && goal.status !== 'complete') throw Error('已有目标（' + goal.status + '），请先在原会话处理。')
    if (mode==='queue') {
      const {data}=await rpc('thread/turns/list',{threadId,sortDirection:'desc',limit:1,itemsView:'summary'})
      const marker=soleMarker(await rpc('thread/queue/list',{threadId,limit:1}))
      if (!marker || !options.queueMarkers?.includes(marker) ||
          (session.turn ? data?.[0]?.id!==session.turn || data[0].status!=='completed' : data?.length!==0))
        throw Error('原队列或回合已变化，未主动唤起。')
    }
    // active 目标和本机队列都由原生 resume 启动，再 set 或 turn/start 会多跑一轮。
    if (mode==='queue' || resume==='active') {
      submitted=true
      key=managedGoal
      info.status='active'
      await rpc('thread/resume',{threadId,excludeTurns:true})
      setTimeout(()=>{
        if (!info.turnId) close(Error('未看到新回合启动，请核对原会话。'))
      },15000).unref()
      return
    }
    const r = handoff
      ? await rpc('thread/start',{cwd:session.cwd,modelProvider:session.provider||undefined,model:session.modelId||undefined})
      : await rpc('thread/resume',{threadId,excludeTurns:true}).catch(error=>{
          if (error instanceof Error && error.message.includes('already has an active writer'))
            throw Error('原会话由另一个 Codex 入口持有。此次委托未发出，请从原入口继续。',{cause:error})
          throw error
        })
    if ((handoff ? r.thread.id===threadId : r.thread.id!==threadId) || r.thread.status.type !== 'idle' ||
        (session.provider && session.provider !== r.modelProvider))
      throw Error('原会话未空闲或提供方不一致，未提交。')
    threadId = r.thread.id
    if (expected) {
      // 仅改原目标状态，不重写目标、预算，也不追加消息。
      const {data}=await rpc('thread/turns/list',{threadId,sortDirection:'desc',limit:1,itemsView:'summary'})
      if (data?.[0]?.id!==session.turn || (unblock && data[0].status!=='completed') ||
          !sameGoal((await rpc('thread/goal/get',{threadId})).goal))
        throw Error('原会话或目标已有变化，未恢复。')
    }
    submitted = true
    if (message) {
      info.status = 'active'
      const context = feedback ? '\n原目标曾被阻塞。核实新信息是否解除了阻塞，能继续就直接做，按实际结果更新原目标。' : ''
      const continuation = blockedGoal ? recoveryPrompt + (options.reviewPrompt || '') : ''
      const text = owner + context + continuation + '\n\n## 本次委托\n\n' + task
      await rpc('turn/start', {threadId, input:[{type:'text', text:options.inspection||text}]})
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
  ready.catch(error=>{
    if(!submitted)options.onNotSent?.()
    close(error)
  })
  return {
    ready, get key(){return key},
    info, finished, get running() { return !stopped }, get inTurn() { return !!turn && !stopped },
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
