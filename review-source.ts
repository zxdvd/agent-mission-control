import { ledgerAvailable, pmc } from './ledger.ts'
import type { Fact } from './changes.ts'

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
  external_updated_at?: string
  delivery: { freshness: string; merge: string; merge_source?: string; personal_review?: string; verification?: string }
  snapshot: {
    owner_assignment?: string
    branch?: string
    target_branch?: string
    draft?: boolean
    feedback?: Feedback[]
    revision?: string
    base_revision?: string
    patchset?: number
    feedback_coverage?: string
    discussion_coverage?: string
    discussions?: {notes?:{id:number;author?:{username:string;bot?:boolean};body:string;resolved?:boolean;system?:boolean;position?:Feedback['position']}[]}[]
    ci?: { revision?: string; status: string; id?: number; url?: string }
  }
}
type Scope = 'authored' | 'review' | 'ready' | 'merged'

function fact(a:Artifact):Fact {
  const s=a.snapshot || {}
  const state=a.delivery?.merge
  const unconfirmed=state==='merged'&&a.delivery.merge_source!=='detail'
  return {
    uri:a.uri, repo:a.kind==='gitlab_mr'&&a.uri.includes('/-/')?a.uri.split('/-/')[0].replace(/^https?:\/\/[^/]+\//,''):a.project||a.uri, title:a.title||a.uri, ledgerId:a.id,
    state:unconfirmed||!['open','closed','merged','abandoned'].includes(state)?'unknown':state==='open'&&s.draft?'draft':state,
    branch:s.target_branch||s.branch, revision:s.revision,base:s.base_revision,patchset:s.patchset||undefined,
    ci:s.revision&&s.ci?.revision===s.revision?s.ci?.status:undefined,observed:a.external_updated_at||undefined,
    warning:unconfirmed?'仅列表提示合入，待查详情':a.delivery?.freshness!=='fresh'?'台账详情新鲜度待核':
      s.owner_assignment&&s.owner_assignment!=='owned'?'原台账未核实作者':undefined
  }
}

export async function delivery(scope: Scope) {
  const rows = new Map<string, Review & {
    project?: string; observed?: string; revision?: string; verification?: string; again: boolean; fact?: Fact
  }>()
  let cursor = ''
  let confirmed = true
  let empty = false
  do {
    const page = await pmc(
      'delivery', '--audience', scope === 'review' ? 'review' : 'mine',
      '--view', scope === 'ready'||scope==='merged' ? scope : 'open', '--limit', '100',
      ...(cursor ? ['--cursor', cursor] : [])
    )
    confirmed &&= page.coverage?.state === 'confirmed'
    empty = !cursor && page.items.length === 0 && page.coverage?.confirmed_zero === true
    for (const a of page.items as Artifact[]) {
      if (!['gitlab_mr', 'gerrit_change'].includes(a.kind)) continue
      rows.set(a.id, {
        id: a.id, title: a.title, uri: a.uri, project: a.project, observed: a.observed_at,
        revision: a.snapshot?.revision, verification: a.delivery?.verification,
        again: a.delivery?.personal_review === 're_review', fact:scope==='authored'||scope==='merged'?fact(a):undefined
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
type Subscription = { followCI?: boolean; afterMerge?: string; since?: string; bots?:string[] }

function reviewBots(){
  return (process.env.PMC_GITLAB_REVIEW_BOTS||'').split(',').map(s=>s.trim()).filter(Boolean)
}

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

export async function detail(id: string, options: Subscription, baseline = false, observe?:(f:Fact)=>void) {
  const { followCI, afterMerge, since } = options
  const a: Artifact = await pmc('artifact', 'get', id)
  if (a.id !== id || !['gitlab_mr', 'gerrit_change'].includes(a.kind))
    throw Error('评审标识已变化，请重新选择。')
  if (a.delivery?.freshness !== 'fresh') throw Error('V3 数据未更新，等待同步')
  const { revision, base_revision, patchset, ci, feedback, feedback_coverage, discussion_coverage } = a.snapshot
  observe?.(fact(a))
  const bots=a.kind==='gitlab_mr'?reviewBots().filter(name=>baseline||options.bots?.includes(name)):[]
  const source = { title: a.title, uri: a.uri, revision, base_revision, patchset, observed: a.observed_at, bots:bots.length?bots:undefined }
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
  // V3 的普通反馈会过滤机器人。只从可核实的原始讨论中补入明确选定的当前版本行评。
  if(bots.length&&!unavailable&&revision&&discussion_coverage==='complete'){
    for(const discussion of a.snapshot.discussions||[])for(const n of discussion.notes||[]){
      if(!n.author?.bot||!bots.includes(n.author.username)||!n.id||n.system||n.resolved||!n.body?.trim()||
          n.position?.head_sha!==revision)continue
      const key='gitlab:note:'+n.id
      if(!notes.some(old=>old.key===key))notes.push({kind:'comment',key,body:n.body,actor:n.author.username,position:n.position})
    }
  }
  if (followCI && revision && ci?.revision === revision && ['failed', 'failure', 'error'].includes(ci.status))
    notes.unshift({ kind: 'ci', key: 'ci:' + revision, body: '当前提交 CI 失败', url: ci.url })
  return { ...source, warning, notes }
}

export const reviewLookup = '用 pmc artifact get <id> --json 和原评审核对当前提交、基线或补丁集、完整讨论与本地改动。部分同步和历史快照不能证明已解决。'

export const reviewPrompt = `
按委托的终点判断。只问当前评审意见就交出判断。已交代持续跟进，或受托做到合入后的验收，就从项目材料核实本项目负责的评审，主动安排接续，无需用户再列一遍步骤。
已有意见现在核实。未来要跟进的评审，在最终回复中逐条写「【跟进评审】https://评审原链接」。按原委托范围追加「｜CI」跟进当前提交的 CI 失败，或「｜合入后 具体动作」接回合入，两项可并用。普通链接或等待不会登记。
原先只跟评论，后来受托验收，也要用原链接写明合入后的动作。已合入就直接核实。先做独立工作。只剩外部回执就把原目标标记 blocked，说明条件和链接。PMC 读到最终回复后登记并展示结果，已有安排保留。无需另起一轮确认登记。`
