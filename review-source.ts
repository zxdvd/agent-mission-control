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
  return { items: [...rows.values()], complete: confirmed && (!!rows.size || empty), confirmedZero: confirmed && empty, failed: false }
}

export async function choices(): Promise<Review[]> {
  return (await delivery('authored')).items.map(({id, title, uri}) => ({id, title, uri}))
}

type Discovery = {
  provider: string
  discovery_coverage: string
  last_success_at?: string
  status?: string
}

async function discovery() {
  const { items } = await pmc('discovery', 'status')
  return (items as Discovery[])
    .filter(row => row.discovery_coverage !== 'unconfigured')
    .map(row => ({
      provider: row.provider === 'gitlab' ? 'GitLab' : row.provider === 'gerrit' ? 'Gerrit' : row.provider,
      coverage: row.discovery_coverage,
      disabled: row.status === 'disabled',
      observed: row.last_success_at
    }))
}

// 沿用 V3 当前账号、评审资格和合入资格。两项分别读取，缺失覆盖时不能声称为零。
export async function reviewInbox() {
  if (!ledgerAvailable) return null
  const read = (scope: Scope) => delivery(scope).catch(() => ({ items: [], complete: false, confirmedZero: false, failed: true }))
  const [review, ready, sources] = await Promise.all([
    read('review'), read('ready'), discovery().catch(() => undefined)
  ])
  // 读取列表与来源之间可能恰逢同步失败。来源状态只能收窄结论，不能替列表确认空白。
  if (!sources?.length || sources.some(s => s.disabled || s.coverage !== 'confirmed')) {
    review.complete = ready.complete = false
  }
  return { review, ready, sources, readAt: Date.now() }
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

export const reviewPrompt = `
用户明确交代持续跟进评审时，从项目已有材料核实原链接。在最终回复另写一行「【跟进评审】https://评审原链接」，多个评审分行。PMC 会用台账登记并显示结果，你无需调用本机 PMC 接口。只跟进本项目负责的评审。普通链接或等待不会自动登记。
只有用户也交代跟进当前提交的 CI 失败、或合入后有具体动作，才分别在链接后追加「｜CI」或「｜合入后 用户交代的动作」。若已有跟进安排，PMC 会保留。
自动接续从 PMC 登记后开始。已有意见按当前可查证的材料处理。继续做独立工作。若只剩外部回执，在结束当前回合前将原目标标记 blocked，说明等待条件和原链接。把新增成果和待登记的评审一起交回。PMC 会在读到最终回复后登记，无需另起一轮检查登记。`
