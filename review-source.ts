import { ledgerAvailable, pmc } from './ledger.ts'

export type Review = { id: string; title: string; uri: string }
export type Feedback = {
  key: string
  kind: string
  body: string
  url?: string
  path?: string
  line?: number
  patchset?: number
  position?: { head_sha?: string }
  actor?: string
  last_known?: boolean
  observed_comment_at?: string
}
type Artifact = Review & {
  kind: string
  project?: string
  observed_at?: string
  delivery: { freshness: string; merge: string; merge_source?: string; personal_review?: string; verification?: string }
  snapshot: {
    feedback?: Feedback[]
    revision?: string
    base_revision?: string
    patchset?: number
    feedback_coverage?: string
    discussion_coverage?: string
    ci?: { revision?: string; status: string; id?: number; url?: string }
  }
}
type Scope = 'authored' | 'review' | 'ready'

async function delivery(scope: Scope) {
  const rows = new Map<string, Review & {
    project?: string; observed?: string; revision?: string; verification?: string; again: boolean
  }>()
  let cursor = ''
  let confirmed = true
  let empty = false
  do {
    const page = await pmc(
      'delivery', '--audience', scope === 'review' ? 'review' : 'mine',
      '--view', scope === 'ready' ? 'ready' : 'open', '--limit', '100',
      ...(cursor ? ['--cursor', cursor] : [])
    )
    confirmed &&= page.coverage?.state === 'confirmed'
    empty = !cursor && page.items.length === 0 && page.coverage?.confirmed_zero === true
    for (const a of page.items as Artifact[]) {
      if (!['gitlab_mr', 'gerrit_change'].includes(a.kind)) continue
      rows.set(a.id, {
        id: a.id, title: a.title, uri: a.uri, project: a.project, observed: a.observed_at,
        revision: a.snapshot?.revision, verification: a.delivery?.verification,
        again: a.delivery?.personal_review === 're_review'
      })
    }
    if (cursor && page.next_cursor === cursor) throw Error('台账分页未前进')
    cursor = page.next_cursor
  } while (cursor)
  return { items: [...rows.values()], complete: confirmed && (!!rows.size || empty), failed: false }
}

export async function choices(): Promise<Review[]> {
  return (await delivery('authored')).items.map(({id, title, uri}) => ({id, title, uri}))
}

// 沿用 V3 当前账号、评审资格和合入资格。两项分别读取，缺失覆盖时不能声称为零。
export async function reviewInbox() {
  if (!ledgerAvailable) return null
  const read = (scope: Scope) => delivery(scope).catch(() => ({ items: [], complete: false, failed: true }))
  const [review, ready] = await Promise.all([read('review'), read('ready')])
  return { review, ready, readAt: Date.now() }
}

// V3 部分同步时会保留上次可见的评论。历史仍用于建立去重基线，不能当作本次新证据。
type Subscription = { followCI?: boolean; afterMerge?: string; since?: string }

function currentNote(n: Feedback, a: Artifact, since?: string) {
  if (n.last_known) return false
  const { revision, patchset } = a.snapshot
  if (n.position && (!revision || n.position.head_sha !== revision)) return false
  if (a.kind !== 'gerrit_change') return true
  if ((patchset || n.patchset) && n.patchset !== patchset) return false
  if (a.snapshot.feedback_coverage === 'partial') {
    const prefix = 'gerrit:' + n.kind + ':'
    const id = n.key.startsWith(prefix) && n.key.slice(prefix.length)
    if (!id || /^ssh-[a-f0-9]{64}$/i.test(id) || !patchset || !n.actor || !n.observed_comment_at) return false
  }
  if (!n.observed_comment_at) return true
  const at = Date.parse(n.observed_comment_at)
  return Number.isFinite(at) && (!since || at > Date.parse(since)) &&
    (!a.observed_at || at <= Date.parse(a.observed_at))
}

export async function detail(id: string, options: Subscription, baseline = false) {
  const { followCI, afterMerge, since } = options
  const a: Artifact = await pmc('artifact', 'get', id)
  if (a.id !== id || !['gitlab_mr', 'gerrit_change'].includes(a.kind))
    throw Error('评审标识已变化，请重新选择。')
  if (a.delivery?.freshness !== 'fresh') throw Error('V3 数据未更新，等待同步')
  const { revision, base_revision, patchset, ci, feedback, feedback_coverage, discussion_coverage } = a.snapshot
  const source = { title: a.title, uri: a.uri, revision, base_revision, patchset, observed: a.observed_at }
  if (afterMerge && a.delivery.merge === 'merged' && a.delivery.merge_source === 'detail') {
    return {
      ...source,
      warning: undefined,
      notes: [{ kind: 'merged', key: 'merged', body: afterMerge }] as Feedback[]
    }
  }
  if (a.delivery.merge !== 'open') throw Error('评审未处于开放状态，暂停跟进')
  const unavailable = !Array.isArray(feedback) || (!!discussion_coverage && discussion_coverage !== 'complete')
  if (baseline && unavailable) throw Error('评论数据不完整，等待同步后再登记')
  const warning = unavailable ? '暂时读不到评论，等待同步'
    : feedback_coverage === 'partial' ? '评论仅部分同步，已保留可核实的意见' : undefined
  const notes: Feedback[] = unavailable ? [] : feedback.filter((n) =>
    typeof n?.key === 'string' && n.key && typeof n.body === 'string' && n.body.trim() && ['comment', 'message'].includes(n.kind) &&
    (baseline || currentNote(n, a, since))
  )
  if (followCI && revision && ci?.revision === revision && ['failed', 'failure', 'error'].includes(ci.status))
    notes.unshift({ kind: 'ci', key: 'ci:' + revision, body: '当前提交 CI 失败', url: ci.url })
  return { ...source, warning, notes }
}

export const reviewLookup = '用 pmc artifact get <id> --json 和原评审核对当前提交、基线或补丁集、完整讨论与本地改动。部分同步和历史快照不能证明已解决。'

export function reviewPrompt(threadId: string, port: number) {
  return `
用户明确委托持续跟进评审时，自己登记本项目负责的开放 MR/CR 的新评论。仅提到链接不登记。
下列本机查询和登记用于日后的接续。先交付本轮能独立完成的成果。按当前权限正常调用，遇到本机限制就记录仍待登记的原链接，继续做其余可行工作。不要为这项辅助操作请求额外权限。
用 curl -fsS http://127.0.0.1:${port}/reviews 获取开放评审，按原链接 uri 核实 id，不能只凭标题。把示例换成这些 id，一次登记本次委托的评审。同项目已登记的会保留原安排。
curl -fsS -o /dev/null --json '{"action":"watch","id":"${threadId}","reviews":["<台账 ID>"]}' http://127.0.0.1:${port}/api
用户还要求跟进当前提交的 CI 失败或合入后有具体动作时，新登记项按需增加 JSON 字段 "followCI":true 或 "afterMerge":"用户交代的动作"，不同安排分开登记。已登记项不会被覆盖。
登记前的意见不会自动送回，登记后用原评审核对并处理已有意见。每个等待单独写明主题和原链接。登记结果不明时核对跟进记录，勿声称已安排。等待时继续其他工作。`
}
