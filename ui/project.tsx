import { useRef, useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import { api, type Run } from './client'
import { Delegate, Handoff, type Draft } from './delegate'
import { Reviews } from './reviews'
import { describe, turnSource } from './model'
import { Copy, Original, ThreadLink, when, RecentDeliveries } from './shared'

interface Props {
  project: ProjectView
  offline: boolean
  projects: ProjectView[]
  run: Run
  draft: Draft
  change: (draft: Draft) => void
}

function Shared({project:p,run}:Pick<Props,'project'|'run'>){
  const latest=p.messages?.at(-1)
  const decision=p.decisions?.at(-1)
  const report=p.reports?.at(-1)
  const pending=p.messages?.filter(m=>m.state==='待确认'&&m!==latest)||[]
  return <section class="common">
    {latest&&<div class="last-operation">
      <strong>最近交代 · {latest.state==='已入队'?'已入队，未见开跑':latest.state==='已接收'?'原会话已接收并开跑':latest.state==='未执行'?'未送达':latest.state}</strong> {latest.title}
      {latest.warning&&<small>{latest.warning}，请先核对原会话，勿重发。</small>}
      {latest.error&&<small>{latest.error} · {latest.state==='未执行'?'未发出，可重新提交':'核对原会话，勿换入口重发'}</small>}
      {p.reviews?.some(w=>w.afterMerge&&!w.receipt?.merged)&&
        !p.decisions?.some(d=>d.uri&&d.at>=latest.at)&&
        <small>合入后验收仍按下方登记执行。若本次要求更改，变更待确认。</small>}
      {latest.turn&&<Original id={p.id} turn={latest.turn}/>}
    </div>}
    {pending.map(m=><small key={m.key}>此前交代待确认 · {m.title} · {when(m.at)}</small>)}
    {(report||decision)&&<details>
      <summary>{decision?.topic||report?.title} · {p.decisions?.length||0} 项决定 · {p.reports?.length||0} 份短报告</summary>
      {p.decisions?.toReversed().map((d,i)=><div key={i}>
        <strong>{d.topic}</strong> · {d.reason}
        <small>{d.source} · {when(d.at)}{d.prior&&' · 原约定 '+d.prior}</small>
        {d.uri&&<Copy value={d.uri} reviews={p.reviews}/>}
        {d.turn&&<Original id={p.id} turn={d.turn}/>}
        {d.inFlight&&<small>此前消息可能已经发出，无法撤回。请按最新范围核实原会话。</small>}
      </div>)}
      {p.reports?.toReversed().map((r,i)=><div key={i}>
        <strong>{r.title}</strong> · {r.version} <small>{r.source} · {when(r.at)}</small>
        <Copy value={r.text} />
      </div>)}
    </details>}
    {!!p.findings?.length&&<details>
      <summary>调查线索 · {p.findings.length} 条，未改变原约定</summary>
      {p.findings.toReversed().map((r,i)=><div key={i}><Copy value={r.note}/><small>出处 · {r.source} · {when(r.at)}</small></div>)}
    </details>}
    <details>
      <summary>记录决定或保存短报告</summary>
      <form onSubmit={async e=>{
        e.preventDefault()
        const form=e.currentTarget, data=new FormData(form)
        const title=String(data.get('title')).trim(),text=String(data.get('text')).trim()
        const ok=data.get('kind')==='report'?await run({id:p.id,action:'report',title,text,version:String(data.get('version')||'')}):
          await run({id:p.id,action:'decide',topic:title,reason:text})
        if(ok)form.reset()
      }}>
        <select name="kind" aria-label="记录类型"><option value="decide">决定</option><option value="report">短报告</option></select>
        <input name="title" required maxLength={120} placeholder="决定或报告标题"/>
        <textarea name="text" required placeholder="理由和依据，或短报告正文" maxLength={12000}/>
        <input name="version" placeholder="报告适用版本（可选）"/>
        <small>仅保存到工作区。更改评审安排请在「评审跟进」中操作。</small>
        <button>保存记录</button>
      </form>
    </details>
  </section>
}

function RecentTurns({ project: { id, last, recovery, reviews } }: { project: ProjectView }) {
  type View = { rows: NonNullable<ProjectView['last']>['recent']; total: number; loading?: boolean; error?: string }
  const [opened, setOpened] = useState<View>()
  if (!last || last.recent.length < 2) return null
  // 展开时固定阅读位置。原会话可以继续工作，不能把正在读的旧回合顶走。
  const latest = { rows: last.recent, total: last.turnCount }
  const { rows, total, loading, error }: View = opened || latest
  const changed = opened && (last.turn !== rows[0].turn || last.phase !== rows[0].phase)
  const more = rows.length < total
  async function load(view: View) {
    if (view.rows.length >= view.total) return setOpened(view)
    const pending = { ...view, loading: true, error: '' }
    setOpened(pending)
    try {
      const batch = await api.earlier(id, view.rows.at(-1)!.turn)
      if (!batch.length) throw Error('原会话记录已变化，请重新展开。')
      setOpened(current => current === pending ? { rows: [...view.rows, ...batch], total: view.total } : current)
    } catch (e) {
      const error = e instanceof Error ? e.message : '读取失败'
      setOpened(current => current === pending ? { ...view, error } : current)
    }
  }
  const starts = rows.filter((row) => row.goalStart === 'activation').length
  const continuations = rows.filter((row) => row.goalStart === 'continuation' && !row.feedback).length
  const other = rows.filter((row) => row.trigger === 'goal').length - starts - continuations
  return (
    <details class="turns" onToggle={event => {
      if (event.target !== event.currentTarget) return
      if (event.currentTarget.open) void load(latest)
      else setOpened(undefined)
    }}>
      <summary>
        回看推进经过 · {more ? '最近 ' + rows.length + ' / ' + total : '共 ' + rows.length} 轮{starts > 0 && ' · 目标启动 ' + starts + ' 轮'}
        {continuations > 0 && ' · 自动续接 ' + continuations + ' 轮'}
        {other > 0 && ' · 仅知目标触发 ' + other + ' 轮'}
      </summary>
      {changed && <button onClick={() => load(latest)}>有新进展，更新经过</button>}
      <p class="meta">原会话从新到旧。记录能看出收到过什么，未必知道是谁发送的。</p>
      {rows.map((row) => (
        <div key={row.turn}>
          <div class="row">
            <strong>
              {turnSource(row, row.turn === recovery?.startedTurn ? recovery.source : undefined)}
            </strong>
            <small>{when(row.started)}</small>
          </div>
          {row.input && <div class="meta">
            <Copy reviews={reviews} value={(row.feedback ? '最后补充' : '当时输入') + ' · ' +
              (row.trigger === 'review' && !row.feedback ? row.input.split('\n')[0] : row.input)} />
          </div>}
          <Copy reviews={reviews} value={row.phase === 'running' ? '未见结束记录'
            : row.phase === 'aborted' ? '已中断' : row.excerpt || '未记录回复'} />
          {row.excerpt && <Original id={id} turn={row.turn} />}
        </div>
      ))}
      {error && <p role="alert">{error}</p>}
      {more && <button disabled={loading} onClick={() => load({ rows, total })}>{loading ? '读取中…' : '查看更早的经过'}</button>}
    </details>
  )
}

function QueueCheck({ id }: { id: string }) {
  const [note, setNote] = useState('')
  async function inspect() {
    setNote('正在读取…')
    try {
      const { busy, empty } = await api.queue(id)
      const state =
        empty === undefined ? '无法读取，请在 Codex 核对队列' : empty ? '队列为空' : '队列中有消息'
      setNote(when(Date.now()) + ' · ' + (busy ? '原会话忙' : '未见运行中回合') + ' · ' + state)
    } catch (e) {
      setNote((e as Error).message)
    }
  }
  return (
    <>
      <button onClick={inspect}>检查会话和队列</button>
      {note && <small role="status">{note}</small>}
    </>
  )
}

export function Project({ project: p, offline, projects, run, draft, change }: Props) {
  const { state, last, id } = p
  const input = useRef<HTMLTextAreaElement>(null)
  function respond(topic: string) {
    if (!draft.text) change({ ...draft, mode: 'message', text: topic + '，', target: '' })
    input.current?.focus()
  }
  const { kind, details, decisions, scheduled, waiting, batches, recoveryNote, recoveryIssue, blockNotice } = describe(p)
  const canRespond = !p.offline && last && !['external', 'budgetLimited', 'usageLimited'].includes(kind) &&
    (state?.inTurn || (!state?.running && !['paused', 'active'].includes(p.goal?.status || state?.status || '')))
  const prior = p.past?.at(-1)
  const approval = state?.approvals[0]
  const request = last?.request || state?.task
  const result = p.error || last?.result || last?.previous
  const previous = !p.error && last?.result && last.previousTurn
  const shownAsDelivery = previous && [last.delivery, ...last.earlierDeliveries].some(d => d?.turn === previous)
  function remove() {
    if (confirm('仅移除项目连接，保留 Codex 原会话。')) run({ id, action: 'remove' })
  }
  return (
    <div id="detail">
      <div class="row">
        <h1 id="title">{p.name}</h1>
        <ThreadLink id="thread" thread={id} />
      </div>
      <div class="meta origin">{p.device==='server'?'中心服务器':p.device} · 原会话负责
        {p.offline && <> · 上次确认 {when(p.lastSeen)}，上线后核对变化</>}
      </div>
      <div id="status" role="status">
        {offline ? '上次记录 · 当前状态未知' : details}
        {!!p.changeIds?.length&&<a class="change-link" href={'#changes/'+p.id}>本项目变更 {p.changeIds.length}{p.stale?' · '+p.stale+' 条变化':''} ›</a>}
      </div>
      <Shared project={p} run={run} />
      {recoveryNote && <p class={recoveryIssue ? 'decision' : 'meta'}>{recoveryNote}</p>}
      {approval && !offline && (
        <div id="ask">
          <h2>Codex 需要确认</h2>
          <p id="question">{approval.text}</p>
          <footer>
            <button
              id="deny"
              onClick={() => run({ id, action: 'approve', accept: false, request: approval.id })}
            >
              拒绝
            </button>
            <button
              id="allow"
              class="primary"
              onClick={() => run({ id, action: 'approve', accept: true, request: approval.id })}
            >
              允许这一次
            </button>
          </footer>
        </div>
      )}
      {kind === 'external' && (
        <p id="owner" class="meta">
          仅观察日志，无法确认正在执行、等待谁或是否需要你。请到原会话核对。
        </p>
      )}
      {blockNotice ? <p id="owner" class="meta">{blockNotice}</p> : kind === 'unmarked' && (
        <p id="owner" class="meta">
          原回复未标明是否需要你，请查看结果。
        </p>
      )}
      {prior && (
        <div id="lineage">
          <ThreadLink thread={prior}>查看上一会话 ↗</ThreadLink>
        </div>
      )}
      {decisions.length > 0 && (
        <article class="pending">
          <h2>需要你处理</h2>
          {decisions.map((d) => (
            <div key={d.topic} class="decision">
              <div class="row">
                <strong>{d.topic}</strong>
                <div hidden={offline || p.offline}>
                  <button onClick={() => run({ id, action: 'dismiss', turn: d.turn, topic: d.topic })}>
                    已处理
                  </button>
                  {canRespond && (
                      <button class="primary" onClick={() => respond(d.topic)}>
                        {draft.text ? '继续编辑' : '回复'}
                      </button>
                    )}
                </div>
              </div>
              <Copy value={d.reason} reviews={p.reviews} origin={{source:id,turn:d.turn}} />
              <Original key={d.turn} id={id} turn={d.turn} />
            </div>
          ))}
          <small>“已处理”只收起提醒。需要告诉负责人时，在下方补充或回原会话。</small>
        </article>
      )}
      {waiting.length > 0 && (
        <article class="waiting">
          <h2>{waiting.some(w => w.sent) ? '未结等待与复查' : '等待外部'}</h2>
          {waiting.map((w) => (
            <div key={w.topic}>
              <div class="row">
                <strong>{w.topic}</strong>
                <div hidden={offline || p.offline}>
                  <button disabled={!!w.marker} onClick={() => run({ id, action: 'dismiss', turn: w.turn, topic: w.topic })}>
                    {w.job && !w.sent ? '停止跟进作业' : w.sent ? '收起记录' : '收起等待'}
                  </button>
                  {canRespond && w.untracked && (
                    <button onClick={() => respond(w.topic)}>{draft.text ? '继续编辑' : '补充进展'}</button>
                  )}
                </div>
              </div>
              <Copy value={w.reason} reviews={p.reviews} origin={{source:id,turn:w.turn}} />
              <small>{w.sent && w.at && when(w.at) + ' · '}{w.source}</small>
              {w.checkTurn && (
                <div class="meta">
                  {!w.sent && w.checked && <Copy value={'原复查 · ' + w.checked.reason} reviews={p.reviews} />}
                  <Original key={w.checkTurn} id={id} turn={w.checkTurn} label="查看复查原文" />
                </div>
              )}
            </div>
          ))}
        </article>
      )}
      {batches.size > 0 && (
        <article class="deliveries">
          <h2>自动消息</h2>
          {[...batches].map(([marker, batch]) => (
            <div key={marker}>
              <strong>{batch.labels.join('、')}</strong>
              <p>{batch.status}</p>
              <details hidden={offline}>
                <summary>核对投递</summary>
                <small>在原会话和 Codex 队列中查找 {marker}。结束跟踪只保留记录，不撤销、不重发。</small>
                <QueueCheck id={id} />
                <button
                  onClick={() => {
                    if (confirm('已核实原会话和 Codex 队列，结束这批消息的跟踪？不会重发或撤回。'))
                      run({ id, action: 'retire', marker, verified: true })
                  }}
                >
                  结束这批跟踪
                </button>
              </details>
            </div>
          ))}
        </article>
      )}
      {kind === 'budgetLimited' && <Handoff key={last?.turn} project={p} run={run} />}
      <article class="timeline">
        {last?.progress && (
          <div id="update">
            <div class="row">
              <h2>最新进展</h2>
              <small id="progressTime">{when(last.progressTime)}</small>
            </div>
            <Copy id="progress" value={last.progress} />
          </div>
        )}
        <div id="result">
          <div class="row">
            <h2 id="heading">{p.error ? '未能推进' : last?.result ? '本轮结果' : last?.previous ? '上轮结果' : '会话记录'}</h2>
            <small id="stamp">{when(p.error || last?.result ? last?.time : last?.previousTime)}</small>
          </div>
          <Copy rich id="output" value={result?.replace(/^【盘点】.*$/gm,'').trim() || '尚无已完成的回复。'}
            origin={last && !p.error ? { source: id, turn: last.result ? last.turn : last.previousTurn } : undefined} />
          {previous && !shownAsDelivery && (
            <Original key={previous} id={id} turn={previous} label="查看上一条回复" />
          )}
        </div>
        <RecentDeliveries project={p} omitCurrent />
        {(last?.objective || request) && (
          <details class="context" key={last?.turn} open={!last?.result}>
            <summary>{last?.objective && request && last.objective !== request ? '原目标与这次交代' : '这次交代'}</summary>
            {last?.objective && last.objective !== request && <Copy value={last.objective} />}
            {request && <Copy id="request" value={request} />}
          </details>
        )}
        {last && (
          <div class="meta" id="summary">
            {last.summary}
          </div>
        )}
        {last && !p.offline && <RecentTurns key={id} project={p} />}
      </article>
      <div hidden={offline || p.offline}>
        <Delegate input={input} project={p} run={run} draft={draft} change={change} />
      </div>
      {scheduled.length > 0 && (
        <article class="scheduled">
          <h2>复查安排</h2>
          {scheduled.map((d) => (
            <div key={d.topic}>
              <div class="row">
                <strong>{d.topic}</strong>
                {!offline && !d.marker && (
                  <button onClick={() => run({ id, action: 'dismiss', turn: d.turn, topic: d.topic })}>
                    {d.sent ? '收起记录' : '取消复查'}
                  </button>
                )}
              </div>
              <Copy value={d.reason} reviews={p.reviews} />
              {d.wait && <Copy value={'仍在等 · ' + d.wait.reason} reviews={p.reviews} />}
              <small>
                {when(d.at)} · {d.status}
              </small>
            </div>
          ))}
        </article>
      )}
      {(p.reviewAvailable || !!p.reviews?.length || !!p.reviewRequests?.length) && <Reviews project={p} projects={projects} run={run} />}
      <footer>
        <small>评审、作业和到期复查需要本地服务运行</small>
        <button id="remove" disabled={offline || state?.running} onClick={remove}>
          移除连接
        </button>
      </footer>
    </div>
  )
}
