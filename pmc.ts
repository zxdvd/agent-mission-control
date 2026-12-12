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

export function threadId(link: string) {
  const id = link.trim().replace(/^codex:\/\/threads\//i, '').replace(/\/$/, '').toLowerCase()
  if (!/^[\da-f]{8}(-[\da-f]{4}){3}-[\da-f]{12}$/.test(id))
    throw Error('请输入 Codex 会话链接或 UUID。')
  return id
}

export const skill = () => readFileSync(new URL('./skills/pmc-owner/SKILL.md', import.meta.url), 'utf8')

// 只读取原会话，缺少记录时不自动换人或另开会话。
export function sessionFile(id: string) {
  const home = process.env.CODEX_HOME || join(homedir(), '.codex')
  const files = globSync(`sessions/**/rollout-*-${threadId(id)}.jsonl`, { cwd: home })
  if (files.length !== 1) throw Error('无法定位唯一的本机 Codex 会话，请检查当前账号和会话链接。')
  return join(home, files[0])
}

export async function latest(id: string, file = sessionFile(id)) {
  let cwd = '', provider = '', time = ''
  let turn = '', model = '', state = '', result = '', usage = '', duration = ''
  let trigger = '', progress = '', previous = ''
  const responses = new Set<string>()
  for await (const line of createInterface({ input: createReadStream(file) })) {
    if (!line.trim()) continue
    const { type, payload: p, timestamp } = JSON.parse(line)
    if (type === 'session_meta') {
      cwd = p.cwd
      provider = p.model_provider
    }
    if (type === 'event_msg' && p.type === 'task_started') {
      turn = p.turn_id
      time = timestamp
      trigger = p.turn_attribution?.turn_trigger ?? ''
      if (result) previous = result
      progress = ''
      responses.clear()
      state = '未完成'
      model = result = usage = duration = ''
    }
    if (!turn || p.turn_id !== turn) continue
    if (type === 'turn_context') {
      model = [p.model, p.effort].filter(Boolean).join(' ')
      cwd = p.cwd || cwd
    }
    if (type === 'event_msg' && p.type === 'item_completed' && p.item?.type === 'AgentMessage')
      progress = p.item.content?.map((c: any) => c.text).join(' ').trim() || progress
    if (type === 'token_usage_record' && p.response_id) responses.add(p.response_id)
    if (type === 'token_usage_record' && p.turn_token_usage) {
      const { input_tokens: i, cached_input_tokens: c, output_tokens: o } = p.turn_token_usage
      if ([i, c, o].every(Number.isFinite) && c <= i)
        usage = `输入 ${i}（缓存 ${c}，未缓存 ${i - c}），输出 ${o}`
    }
    if (type === 'event_msg' && (p.type === 'task_complete' || p.type === 'turn_aborted')) {
      time = timestamp
      const aborted = p.type === 'turn_aborted'
      state = aborted ? '已中断' : '本轮已结束'
      result = aborted ? '' : p.last_agent_message
      if (p.duration_ms != null) duration = `${p.duration_ms / 1000} 秒`
    }
  }
  const source = trigger && `触发 ${trigger}`
  const count = responses.size ? `记录到 ${responses.size} 个响应` : ''
  const summary = [model, source, state, duration, count, usage || '本轮用量未知']
  return { turn, result, previous: result ? '' : previous, progress: state === '未完成' ? progress : '', time, cwd, provider, busy: state === '未完成', summary: summary.filter(Boolean).join(' · ') }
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
