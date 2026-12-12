import { spawn } from 'node:child_process'
import { createReadStream, globSync, readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { once } from 'node:events'

function stop(message: string): never {
  console.error(message)
  process.exit(1)
}

const [id, ...words] = process.argv.slice(2)
if (!/^[\da-f]{8}(-[\da-f]{4}){3}-[\da-f]{12}$/i.test(id ?? ''))
  stop('用法：node pmc.ts 原会话UUID [委托内容]')

const home = process.env.CODEX_HOME || join(homedir(), '.codex')
const files = globSync(`sessions/**/rollout-*-${id.toLowerCase()}.jsonl`, { cwd: home })
if (files.length !== 1) stop('无法定位唯一的本机 Codex 会话，未发送委托。')
const file = join(home, files[0])

// CLI 的 turn.completed 可能是整个会话的累计量。只取本轮最后一条用量快照。
async function latest() {
  let turn = '', model = '', state = '', result = '', usage = '', duration = ''
  let trigger = ''
  const responses = new Set<string>()
  for await (const line of createInterface({ input: createReadStream(file) })) {
    if (!line.trim()) continue
    const { type, payload: p } = JSON.parse(line)
    if (type === 'event_msg' && p.type === 'task_started') {
      turn = p.turn_id
      trigger = p.turn_attribution?.turn_trigger ?? ''
      responses.clear()
      state = '未完成'
      model = result = usage = duration = ''
    }
    if (!turn || p.turn_id !== turn) continue
    if (type === 'turn_context') model = [p.model, p.effort].filter(Boolean).join(' ')
    if (type === 'token_usage_record' && p.response_id) responses.add(p.response_id)
    if (type === 'token_usage_record' && p.turn_token_usage) {
      const { input_tokens: i, cached_input_tokens: c, output_tokens: o } = p.turn_token_usage
      if ([i, c, o].every(Number.isFinite) && c <= i)
        usage = `输入 ${i}（缓存 ${c}，未缓存 ${i - c}），输出 ${o}`
    }
    if (type === 'event_msg' && (p.type === 'task_complete' || p.type === 'turn_aborted')) {
      const aborted = p.type === 'turn_aborted'
      state = aborted ? '已中断' : '本轮已结束'
      result = aborted ? '' : p.last_agent_message
      if (p.duration_ms != null) duration = `${p.duration_ms / 1000} 秒`
    }
  }
  const source = trigger && `触发 ${trigger}`
  const count = responses.size ? `记录到 ${responses.size} 个响应` : ''
  const summary = [model, source, state, duration, count, usage || '本轮用量未知']
  return { turn, result, summary: summary.filter(Boolean).join(' · ') }
}

let last = await latest()
const task = words.join(' ').trim()
if (task) {
  const skill = readFileSync(new URL('./skills/pmc-owner/SKILL.md', import.meta.url), 'utf8')
  const codex = spawn('codex', ['exec', 'resume', '--json', id.toLowerCase(), '-'], { stdio: ['pipe', 'pipe', 'inherit'] })
  const done = once(codex, 'close')
  codex.stdin.end(`${skill}\n\n## 本次委托\n\n${task}\n`)
  for await (const line of createInterface({ input: codex.stdout })) {
    const event = JSON.parse(line)
    if (event.type === 'thread.started') console.error('已接入原会话', event.thread_id)
    if (event.type === 'error') console.error(event.message)
  }
  const [code] = await done
  if (code !== 0) stop('Codex 未正常结束，请核对原会话。')
  const next = await latest()
  if (next.turn === last.turn) stop('未找到新一轮记录，请核对原会话。')
  last = next
}
if (!last.turn) stop('未找到回合记录。')
console.error(last.summary)
if (last.result) console.log(last.result)
else if (task) stop('本轮没有可读取的最终回复，请核对原会话。')
