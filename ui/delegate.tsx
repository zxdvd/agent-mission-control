import type { Ref } from 'preact'
import { useState } from 'preact/hooks'
import type { ProjectView } from '../web.ts'
import type { Run } from './client'
import { describe } from './model'

type Props = { project: ProjectView; run: Run }
export type Draft = { text: string; mode: 'start' | 'message'; target: string }
const actions = {
  start: { button: '开始推进 →', help: '由原会话持续推进，可随时暂停或补充方向。' },
  message: { button: '发送一次', help: '在原会话发起一轮。若约定了明确的复查时点，到时另起一轮。' },
  steer: { button: '发给当前回合', help: '只发给当前回合，换轮后不会自动转发。' }
}

export function Delegate({
  project: p,
  input,
  run,
  draft,
  change
}: Props & { input: Ref<HTMLTextAreaElement>; draft: Draft; change: (draft: Draft) => void }) {
  const [receipt, setReceipt] = useState('')
  const [sending, setSending] = useState(false)
  const { state: g, last, id } = p
  const { busy, limited, blocked, kind } = describe(p)
  if (!last || kind === 'external' || limited) return null
  if (p.canResume && (p.goal?.status === 'paused' || p.goal?.status === 'active')) {
    const status = p.goal.status
    return (
      <article id="restart">
        <div class="row">
          <h2>{status === 'paused' ? '原目标已暂停' : '原目标仍在，未见新回合'}</h2>
          <button
            class="primary"
            id="resume"
            disabled={sending}
            onClick={async () => {
              setSending(true)
              await run({ id, action: 'resume', turn: last.turn, status })
              setSending(false)
            }}
          >
            继续原目标
          </button>
        </div>
        <p class="meta">
          {last.phase === 'aborted' ? '上一轮已中断。' : ''}沿用原会话、目标和累计用量，不重复发送委托。
        </p>
      </article>
    )
  }
  const active = g?.running && g.status === 'active'
  const steer = active && g.inTurn
  if (!busy && ['active', 'paused'].includes(p.goal?.status || g?.status || ''))
    return <p class="meta">原会话已有目标，请在原会话中查看或继续。</p>
  const turn = last.turn
  const target = steer ? g.turnId : (blocked ? 'blocked:' : 'idle:') + turn
  const action = steer ? 'steer' : blocked ? 'message' : draft.mode
  const request = last.request || g?.task

  function heading() {
    if (steer) return '补充方向'
    if (busy) return '当前委托'
    if (blocked) return '向原会话补充新进展'
    return '交给原会话'
  }

  async function submit() {
    if (sending || !draft.text.trim()) return
    if (draft.target && draft.target !== target) {
      change({ ...draft, target })
      setReceipt('原回合已变化。请核对进展和发送方式，再决定是否发送。')
      return
    }
    setSending(true)
    const ok = await run(
      action === 'steer'
        ? { id, action, turnId: target, task: draft.text }
        : { id, action, turn, task: draft.text }
    )
    if (ok) {
      change({ ...draft, text: '', target: '' })
      setReceipt(action === 'steer' ? 'Codex 已接收补充，是否采纳请看后续结果。' : '')
    }
    setSending(false)
  }

  return (
    <form
      id="delegate"
      onSubmit={(e) => {
        e.preventDefault()
        submit()
      }}
    >
      <div class="row">
        <h2 id="label">{heading()}</h2>
        {active && (!g.message || g.inTurn) && (
          <button type="button" id="pause" onClick={() => run({ id, action: 'pause' })}>
            {g.message ? '停止本轮' : '暂停目标'}
          </button>
        )}
      </div>
      <p id="goal">{g?.error || (g?.running && g?.task !== request ? g?.task : '')}</p>
      {(steer || !busy) && (
        <>
          {!steer && !blocked && (
            <div class="row tabs" id="modes">
              <button
                id="long"
                disabled={sending}
                type="button"
                aria-pressed={action === 'start'}
                onClick={() => change({ ...draft, mode: 'start' })}
              >
                持续推进
              </button>
              <button
                id="once"
                disabled={sending}
                type="button"
                aria-pressed={action === 'message'}
                onClick={() => change({ ...draft, mode: 'message' })}
              >
                单次反馈
              </button>
            </div>
          )}
          <textarea
            ref={input}
            id="task"
            title="Enter 发送，Ctrl+Enter 换行"
            onKeyDown={e=>{
              if(e.key!=='Enter'||e.isComposing)return
              e.preventDefault()
              const input=e.currentTarget
              if(e.ctrlKey){
                input.setRangeText('\n',input.selectionStart,input.selectionEnd,'end')
                input.dispatchEvent(new Event('input',{bubbles:true}))
              }else if(!e.repeat)input.form?.requestSubmit()
            }}
            value={draft.text}
            required
            disabled={sending}
            aria-label="给原会话的消息"
            placeholder={
              action === 'start' ? '优先解决什么？做到哪一步可以交付？' : '补充回执、约束或纠偏信息…'
            }
            onInput={(e) => {
              const text = e.currentTarget.value
              change({ ...draft, text, target: text ? draft.target || target : '' })
              setReceipt('')
            }}
          />
          <div class="row">
            <small id="help">
              {blocked
                ? '原目标遇到阻塞。原会话先核实新信息。阻塞解除后，负责人可请求恢复由 PMC 托管的原目标。'
                : actions[action].help}
            </small>
            <button class="primary" id="start" disabled={sending}>
              {blocked ? '发送新进展' : actions[action].button}
            </button>
          </div>
        </>
      )}
      <small id="receipt" role="status">
        {receipt}
      </small>
    </form>
  )
}

export function Handoff({ project: p, run }: Props) {
  const request = p.last?.objective || p.last?.request || p.state?.task
  const unfinished = p.followups
    ?.filter((row) => !row.sent || row.marker)
    .map((row) => row.topic + ' · ' + row.status + ' · ' + row.reason)
    .join('\n')
  const delivery = p.last?.delivery?.items.join('\n')
  const seed = [
    request && '原目标 · ' + request.slice(0, 650),
    delivery && '最近交付 · ' + delivery.slice(0, 350),
    unfinished && '未决事项（PMC 保留安排，勿重复预约）\n' + unfinished.slice(0, 400),
    p.last?.result &&
      '上轮记录 · ' + p.last.result.slice(0, 1050 - (delivery ? 350 : 0) - (unfinished ? 400 : 0)),
    '优先复用已准备的环境与证据，先完成一项可复现的验证，再继续。'
  ]
    .filter(Boolean)
    .join('\n\n')
  const [task, setTask] = useState(seed)
  const [sending, setSending] = useState(false)
  async function submit() {
    if (sending || !p.last) return
    setSending(true)
    await run({ action: 'handoff', id: p.id, turn: p.last.turn, task })
    setSending(false)
  }
  return (
    <details id="handoff">
      <summary>用短交接在新会话继续</summary>
      <form
        id="continueForm"
        onSubmit={(e) => {
          e.preventDefault()
          submit()
        }}
      >
        <p class="meta">
          下方节选了原目标、交付、未决事项和末轮回复，可直接编辑。新会话在同一目录工作，沿用项目的评审跟进。旧线程保持停止，历史仍可搜索。
        </p>
        <textarea
          id="transfer"
          maxLength={2000}
          value={task}
          onInput={(e) => setTask(e.currentTarget.value)}
          required
          aria-label="交接内容"
        />
        <button class="primary" id="continueButton" disabled={sending}>
          新建会话并推进
        </button>
        <p class="meta">只传入交接内容和负责人指令。工作区自身的上下文仍会占用额度。</p>
      </form>
    </details>
  )
}
