import { randomUUID } from 'node:crypto'
import { resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { isDeepStrictEqual } from 'node:util'
import { enqueue } from './conversation.mjs'
import { bindings, type Binding } from './link.mjs'
import { replay, type QueueResult } from './engine.mjs'
import { RevisionConflict, type Snapshot, type Store } from './store.mjs'

type Notice = { state: QueueResult | 'local' | 'duplicate' | 'received' }
type Target = { binding: Binding; verification: boolean }

function current(db: Snapshot, ref: string, stopId: string, ownClaim?: string): Target | Notice {
  const work = db.work.find((w) => w.id === ref)
  if (!work || !['analysis', 'test', 'production', 'follow'].includes(work.goal)) return { state: 'local' }
  const history = replay(db).timeline.filter((e) => e.ref === ref && !e.reason)
  const stop = history.findLast((e) => e.kind === 'stop')
  if (!stop || stop.id !== stopId || stop.for !== undefined) return { state: 'local' }
  if (history.some((e) => e.kind === 'stopped' && e.for === stopId)) return { state: 'received' }
  if (db.events.some((e) => e.ref === ref && e.kind === 'delivery' && e.for === stopId && e.id !== ownClaim))
    return { state: 'duplicate' }
  const binding = bindings().find(
    (b) =>
      b.ref === ref &&
      b.project === work.project &&
      b.goal === work.goal &&
      Date.parse(b.after) <= Date.parse(stop.at),
  )
  return binding ? { binding, verification: stop.scope === 'verification' } : { state: 'local' }
}

const quote = (s: string) => "'" + s.replaceAll("'", "'\\''") + "'"
function message(path: string, ref: string, stopId: string, verification: boolean) {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const command = 'node ' + quote(cli) + ' --db ' + quote(resolve(path))
  return [
    '仅核对这次停止请求。先确认本机 CLI 和原工作库都存在，再核对原会话最新指令和以下记录。',
    command + ' show -- ' + quote(ref),
    '请求编号 ' + stopId + '。已有更新指令、已确认或范围不明时，不执行旧请求。原库不可用时不另建库。',
    verification
      ? '仅停止本项后续验证，评审评论仍按原委托照常跟进。'
      : '停止本事项全部后续工作，包括本项的评审评论跟进和验证。',
    '其他事项照常。不强杀进程、不回滚、不重开工作。不要把收到通知当成已经停止。',
    '核实该范围实际停止后，才向以下命令的标准输入提交一条 JSON 回执。',
    command + ' event - --passive',
    JSON.stringify({ ref, kind: 'stopped', for: stopId }) +
      '，另填新 UUID 作为 id、带时区的实际时间 at 和依据 note。',
  ].join('\n')
}

// Only an explicit desktop action calls this. Keep the same destination across
// retries and claim the notice before invoking the existing queue client.
export async function notifyStop(path: string, store: Store, ref: string, stopId: string): Promise<Notice> {
  let target: Target | undefined
  for (let attempt = 0; attempt < 4; attempt++) {
    const db = store.read()
    const next = current(db, ref, stopId)
    if ('state' in next) return next
    if (target && !isDeepStrictEqual(target, next)) return { state: 'local' }
    target = next
    const at = new Date().toISOString()
    const claim = { id: randomUUID(), ref, for: stopId, kind: 'delivery', state: 'claimed', at }
    try {
      store.append({ events: [claim] }, db.revision)
    } catch (error) {
      if (error instanceof RevisionConflict) continue
      throw error
    }
    let state: QueueResult = 'unknown'
    let received = false
    try {
      const latest = current(store.read(), ref, stopId, claim.id)
      if ('state' in latest) received = latest.state === 'received'
      else if (isDeepStrictEqual(target, latest))
        state = await enqueue(target.binding, message(path, ref, stopId, target.verification), path, claim.id)
    } catch {
      // A claim with an uncertain outcome must never trigger an automatic retry.
    }
    const finished = new Date(Math.max(Date.now(), Date.parse(at))).toISOString()
    store.append({ events: [{ ...claim, id: claim.id + '_out', state, at: finished }] })
    return { state: received ? 'received' : state }
  }
  return { state: 'unknown' }
}
