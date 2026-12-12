import { execFile } from 'node:child_process'
import { promisify } from 'node:util'

import { accessSync, constants } from 'node:fs'
import { delimiter, join } from 'node:path'

// 只探测本机入口。没有配置评审时不启动 V3，也不读取台账。
export const reviewAvailable = (process.env.PATH || '').split(delimiter).some((dir) => {
  if (!dir) return false
  try {
    accessSync(join(dir, 'pmc'), constants.X_OK)
    return true
  } catch {
    return false
  }
})

const exec = promisify(execFile)
export type Review = { id: string; title: string; uri: string }
export type Feedback = {
  key: string
  kind: string
  body: string
  url?: string
  path?: string
  line?: number
  patchset?: number
}
type Artifact = Review & {
  kind: string
  delivery: { freshness: string; merge: string; merge_source?: string }
  snapshot: {
    feedback?: Feedback[]
    revision?: string
    ci?: { revision?: string; status: string; id?: number; url?: string }
  }
}
async function pmc(...args: string[]) {
  const { stdout } = await exec('pmc', [...args, '--json'], {
    timeout: 15000,
    maxBuffer: 16 * 1024 * 1024
  }).catch(() => {
    throw Error('读不到 V3 台账，请检查 pmc 命令和服务。')
  })
  return JSON.parse(stdout)
}

export async function choices() {
  let cursor = ''
  const rows: Review[] = []
  do {
    const page = await pmc(
      'delivery',
      '--audience',
      'mine',
      '--view',
      'open',
      '--limit',
      '100',
      ...(cursor ? ['--cursor', cursor] : [])
    )
    for (const { id, kind, title, uri } of page.items)
      if (['gitlab_mr', 'gerrit_change'].includes(kind)) rows.push({ id, title, uri })
    cursor = page.next_cursor
  } while (cursor)
  return rows
}

export async function detail(id: string, afterMerge?: string, followCI = false) {
  const a: Artifact = await pmc('artifact', 'get', id)
  if (a.id !== id || !['gitlab_mr', 'gerrit_change'].includes(a.kind))
    throw Error('评审标识已变化，请重新选择。')
  if (a.delivery?.freshness !== 'fresh') throw Error('V3 数据未更新，等待同步')
  if (afterMerge && a.delivery.merge === 'merged' && a.delivery.merge_source === 'detail') {
    return {
      title: a.title,
      uri: a.uri,
      revision: a.snapshot.revision,
      notes: [{ kind: 'merged', key: 'merged', body: afterMerge }] as Feedback[]
    }
  }
  if (a.delivery.merge !== 'open') throw Error('评审未处于开放状态，暂停跟进')
  const { revision, ci, feedback } = a.snapshot
  if (!Array.isArray(feedback)) throw Error('评论数据不完整，等待同步')
  const notes = feedback.filter((n) => n.key && n.body && ['comment', 'message'].includes(n.kind))
  if (followCI && revision && ci?.revision === revision && ['failed', 'failure', 'error'].includes(ci.status))
    notes.unshift({ kind: 'ci', key: 'ci:' + revision, body: '当前提交 CI 失败', url: ci.url })
  return { title: a.title, uri: a.uri, revision: a.snapshot.revision, notes }
}

export const reviewLookup = '用 pmc artifact get <id> --json 和原评审逐项核实完整讨论、最新版本及本地改动。'

export function reviewPrompt(threadId: string, port: number) {
  return `
用户明确委托持续跟进评审时，自己登记本项目负责的开放 MR/CR 的新评论。仅提到链接不登记。
用 curl -fsS http://127.0.0.1:${port}/reviews 获取开放评审，按原链接 uri 核实 id，不能只凭标题。把示例换成这些 id，一次登记本次委托的评审。同项目已登记的会保留原安排。
curl -fsS -o /dev/null --json '{"action":"watch","id":"${threadId}","reviews":["<台账 ID>"]}' http://127.0.0.1:${port}/api
登记前的意见不会自动送回，登记后用原评审核对并处理已有意见。每个等待单独写明主题和原链接。登记结果不明时核对跟进记录，勿声称已安排。等待时继续其他工作。`
}
