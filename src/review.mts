// Offline adapter. Input is an event body, a JSON array of bodies, or JSON Lines.
// All records from one invocation are explicitly assigned to the same work ID.
import { readFileSync } from 'node:fs'
import { createHash } from 'node:crypto'
import { fileURLToPath } from 'node:url'
import { basename, resolve } from 'node:path'

type JsonObject = Record<string, unknown>
type Source = 'gitlab' | 'gerrit'
export type ReviewComment = {
  id: string
  ref: string
  at: string
  kind: 'comment'
  note: string
  origin: string
}
type CommentInfo = Omit<ReviewComment, 'ref' | 'kind'>

const usage = `node review.mjs gitlab|gerrit --work lc18 [--host 实例代号] [文件.json 或 -]
从文件或标准输入读取同一评审的原始事件，输出 JSON。导入历史可接到 node pmc.mjs ingest - --passive。
多条已绑定评审的历史请用 node pmc.mjs receive gitlab|gerrit 文件 --passive。
GitLab 仅收 MR 新评论。Gerrit 仅收 comment-added，缺少评论编号时会在标准错误提示近似去重。
默认从事件 URL 读取实例。缺少 URL 时须提供 --host。同一实例请始终使用同一代号，不同实例用不同代号。
支持单条 JSON、数组或每行一个 JSON。仅作离线格式转换，不验证投递签名，不保存评论原文。`

class InputError extends Error {}
function check(ok: unknown, message: string): asserts ok {
  if (!ok) throw new InputError(message)
}
const object = (v: unknown): v is JsonObject => v !== null && typeof v === 'object' && !Array.isArray(v)
const nonempty = (v: unknown): v is string => typeof v === 'string' && v.trim().length > 0
const decimal = (v: unknown): v is string | number =>
  (typeof v === 'string' && /^[1-9][0-9]{0,19}$/.test(v)) ||
  (typeof v === 'number' && Number.isSafeInteger(v) && v > 0)
const digest = (fields: readonly string[]) => createHash('sha256').update(JSON.stringify(fields)).digest('hex')

function checkArgs(source: unknown, work: unknown, host: unknown): void {
  check(source === 'gitlab' || source === 'gerrit', '仅支持 gitlab 或 gerrit')
  check(nonempty(work) && /^[A-Za-z0-9_-]{1,80}$/.test(work), '请提供有效的 --work 事项代号')
  check(
    host === undefined || (nonempty(host) && /^[\p{L}\p{N}._:-]{1,160}$/u.test(host)),
    '--host 应为简短的固定实例代号',
  )
}

function options(args: string[]): { source: Source; work: string; host?: string; file: string } {
  const [source, ...rest] = args
  check(source === 'gitlab' || source === 'gerrit', usage)
  let work: string | undefined, host: string | undefined, file: string | undefined
  while (rest.length) {
    const arg = rest.shift()
    check(arg !== undefined, usage)
    if (arg === '--work') {
      check(work === undefined && rest.length, usage)
      work = rest.shift()
    } else if (arg === '--host') {
      check(host === undefined && rest.length, usage)
      host = rest.shift()
    } else {
      check(file === undefined && (arg === '-' || !arg.startsWith('-')), usage)
      file = arg
    }
  }
  check(work !== undefined, '请提供有效的 --work 事项代号')
  checkArgs(source, work, host)
  return { source, work, ...(host === undefined ? {} : { host }), file: file ?? '-' }
}

export function readReviews(file: string): unknown[] {
  let raw: string
  try {
    raw = readFileSync(file === '-' ? 0 : file, 'utf8')
      .replace(/^\uFEFF/, '')
      .trim()
  } catch {
    throw new InputError('无法读取输入文件或标准输入')
  }
  check(raw, '输入为空')
  try {
    const value: unknown = JSON.parse(raw)
    return Array.isArray(value) ? value : [value]
  } catch {
    try {
      return raw
        .split(/\r?\n/)
        .filter(nonempty)
        .map((line) => JSON.parse(line))
    } catch {
      throw new InputError('需要合法的 JSON 事件、数组或 JSON Lines')
    }
  }
}

function instance(host: string | undefined, ...urls: unknown[]): string {
  if (host !== undefined) return host.toLowerCase()
  for (const text of urls) {
    if (!nonempty(text)) continue
    try {
      const u = new URL(text)
      if (['http:', 'https:'].includes(u.protocol) && u.host) return u.host
    } catch {
      /* A partially populated webhook may include another URL. */
    }
  }
  throw new InputError('没有可靠的实例标识，请传 --host')
}

function gitlabTime(value: unknown): string {
  // GitLab sends both "2015-05-17 21:55:05 UTC" and zoned ISO timestamps.
  const m =
    typeof value === 'string' &&
    /^(\d{4}-\d\d-\d\d)[ T](\d\d:\d\d:\d\d)(?:\.(\d{1,9}))? ?(UTC|Z|[+-]\d\d:?\d\d)$/.exec(value)
  check(m, 'GitLab created_at 缺失或没有有效时区')
  const [, date, clock, fraction = '', zone] = m
  check(date && clock && zone, 'GitLab created_at 缺失或没有有效时区')
  const local = date + 'T' + clock + '.' + (fraction + '000').slice(0, 3)
  const valid = new Date(local + 'Z')
  check(Number.isFinite(+valid) && valid.toISOString() === local + 'Z', 'GitLab created_at 日期或时间无效')
  const at = new Date(local + (zone === 'UTC' ? 'Z' : zone))
  check(
    Number.isFinite(+at) && at.getUTCFullYear() >= 0 && at.getUTCFullYear() <= 9999,
    'GitLab created_at 时区无效',
  )
  return at.toISOString()
}

function hasBody(body: unknown): body is string {
  check(body == null || typeof body === 'string', '评论正文类型无效')
  return nonempty(body)
}

function gitlab(event: JsonObject, host: string | undefined): CommentInfo | null {
  const a = event.object_attributes
  const mr = event.merge_request
  check(
    event.object_kind === 'note' &&
      (event.event_type === undefined || event.event_type === 'note') &&
      object(a) &&
      a.noteable_type === 'MergeRequest' &&
      object(mr),
    '仅接受 GitLab MergeRequest note 事件',
  )
  check(a.system === undefined || typeof a.system === 'boolean', 'GitLab system 应为布尔值')
  if (a.system || a.action === 'update' || !hasBody(a.note)) return null
  check(a.action == null || a.action === 'create', '不支持的 GitLab 评论动作')
  const source = object(event.project) ? event.project : undefined
  const repo = object(event.repository) ? event.repository : undefined
  const project = source?.id ?? event.project_id ?? a.project_id
  check([project, mr.iid, a.id].every(decimal), 'GitLab 需要有效的项目、MR 和评论编号')
  for (const id of [event.project_id, a.project_id, mr.target_project_id]) {
    check(id == null || (decimal(id) && String(id) === String(project)), 'GitLab 项目编号不一致')
  }
  if (a.noteable_id != null && mr.id != null) {
    check(
      decimal(a.noteable_id) && decimal(mr.id) && String(a.noteable_id) === String(mr.id),
      'GitLab MR 编号不一致',
    )
  }
  const scope = [
    instance(host, source?.web_url, a.url, mr.url, repo?.homepage),
    String(project),
    String(mr.iid),
  ]
  const origin = 'gitlab_' + digest(scope)
  const id = 'gitlab_' + digest([...scope, String(a.id)])
  return { id, origin, at: gitlabTime(a.created_at), note: 'GitLab MR !' + mr.iid + ' 有新评论' }
}

function gerrit(event: JsonObject, host: string | undefined): CommentInfo | null {
  const c = event.change
  check(event.type === 'comment-added' && object(c), '仅接受 Gerrit comment-added 事件')
  check(
    [event.system, event.isSystem].every((v) => v === undefined || typeof v === 'boolean'),
    'Gerrit 系统标记类型无效',
  )
  const author = object(event.author) ? event.author : undefined
  if (
    event.system ||
    event.isSystem ||
    author?.type === 'SYSTEM' ||
    /^autogenerated:gerrit:/.test(typeof event.tag === 'string' ? event.tag : '') ||
    !hasBody(event.comment)
  )
    return null
  const body = event.comment.trim()
  // Label-only headers are generated even when the reviewer did not write a comment.
  if (/^Patch Set \d+:(?:[ \t]+[\w.-]+[+-]\d+)*[ \t]*$/i.test(body)) return null
  check(nonempty(c.project) && decimal(c.number), 'Gerrit 需要项目名和 CR 编号')
  check(
    decimal(event.eventCreatedOn) && Number(event.eventCreatedOn) <= 253402300799,
    'Gerrit eventCreatedOn 需要 Unix 秒时间戳',
  )
  const at = new Date(Number(event.eventCreatedOn) * 1000).toISOString()
  const scope = [instance(host, c.url), c.project, String(c.number)]
  const origin = 'gerrit_' + digest(scope)
  // Native stream-events usually has no stable message ID. A patch-set ID alone
  // would conflate every comment posted to that revision.
  const message = event.commentId ?? event.commentUuid ?? event.changeMessageId
  let id: string
  if (message != null) {
    check(nonempty(message) || decimal(message), 'Gerrit 评论编号无效')
    id = 'gerrit_' + digest([...scope, String(message)])
  } else {
    const authorId = author?._account_id ?? author?.accountId ?? author?.username ?? author?.email
    const patch = object(event.patchSet) ? event.patchSet.number : undefined
    check(
      object(author) && (decimal(authorId) || nonempty(authorId)) && decimal(patch),
      'Gerrit 缺少评论编号，近似去重至少还需要作者标识及补丁集编号',
    )
    id = 'gerrit_approx_' + digest([...scope, String(patch), String(authorId), at, body])
  }
  return { id, origin, at, note: 'Gerrit CR ' + c.number + ' 有新评论' }
}

// The caller authenticates webhook deliveries and chooses the work and instance.
// Nothing in the source body can select or override that binding.
export function convertReview(
  source: 'gitlab' | 'gerrit',
  raw: unknown,
  workId: string,
  host?: string,
): ReviewComment | null {
  checkArgs(source, workId, host)
  check(object(raw), '输入应为事件对象')
  const item = source === 'gitlab' ? gitlab(raw, host) : gerrit(raw, host)
  if (!item) return null
  const { id, at, note, origin } = item
  return { id, ref: workId, at, kind: 'comment', note, origin }
}

// A change notification carries no authority to approve or merge. Native
// messages frequently omit detail, so only ask the original worker to read it.
export function reviewSignal(source: Source, raw: unknown, host?: string) {
  if (!object(raw)) return null
  checkArgs(source, 'route', host)
  const signal = (scope: string[], patch: string, at: string, kind: 'patch' | 'checks') => ({
    id: source + '_' + digest([...scope, kind, patch, at]),
    origin: source + '_' + digest(scope),
    at,
    kind: 'review' as const,
    signal: kind,
    patch,
    note: kind === 'patch' ? '评审版本有变化' : '评审分项出现负票',
  })
  if (source === 'gitlab') {
    const a = raw.object_attributes
    if (
      raw.object_kind !== 'merge_request' ||
      !object(a) ||
      !(a.action === 'open' || (a.action === 'update' && nonempty(a.oldrev)))
    )
      return null
    const project = object(raw.project) ? raw.project : undefined
    const id = project?.id ?? raw.project_id ?? a.target_project_id
    check(decimal(id) && decimal(a.iid), 'GitLab 需要项目和 MR 编号')
    for (const other of [raw.project_id, a.target_project_id])
      check(other == null || String(other) === String(id), 'GitLab 项目编号不一致')
    const sha = object(a.last_commit) && a.last_commit.id
    if (
      !nonempty(sha) ||
      !/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/i.test(sha) ||
      (nonempty(a.oldrev) && sha.toLowerCase() === a.oldrev.toLowerCase())
    )
      return null
    return signal(
      [instance(host, project?.web_url, a.url), String(id), String(a.iid)],
      sha.toLowerCase(),
      gitlabTime(a.updated_at ?? a.created_at),
      'patch',
    )
  }
  if (raw.type !== 'patchset-created' && raw.type !== 'comment-added') return null
  const c = raw.change
  const patch = object(raw.patchSet) && raw.patchSet.number
  if (!object(c) || !decimal(patch)) return null
  const vote = raw.type === 'comment-added'
  if (vote) {
    // Comments with actual text still use the normal comment path. An
    // incidental "-1" in free text is never treated as a failed check.
    if (nonempty(raw.comment) && !/^Patch Set \d+:(?:[ \t]+[\w.-]+[+-]\d+)*[ \t]*$/i.test(raw.comment.trim()))
      return null
    if (
      !Array.isArray(raw.approvals) ||
      !raw.approvals.some(
        (a) =>
          object(a) &&
          nonempty(a.type) &&
          /^-[1-9]\d*$/.test(String(a.value)) &&
          !(a.type === 'Code-Review' && String(a.value) === '-1'),
      )
    )
      return null
  }
  check(nonempty(c.project) && decimal(c.number), 'Gerrit 需要项目和 CR 编号')
  check(decimal(raw.eventCreatedOn) && Number(raw.eventCreatedOn) <= 253402300799, '缺少 Gerrit 事件时间')
  return signal(
    [instance(host, c.url), c.project, String(c.number)],
    'PS' + patch,
    new Date(Number(raw.eventCreatedOn) * 1000).toISOString(),
    vote ? 'checks' : 'patch',
  )
}

function run(args: string[]): void {
  if (args.length === 1 && (args[0] === '-h' || args[0] === '--help')) return console.log(usage)
  const { source, work, host, file } = options(args)
  const events = new Map<string, ReviewComment>()
  let approximate = false
  let origin: string | undefined
  for (const raw of readReviews(file)) {
    const item = convertReview(source, raw, work, host)
    if (!item) continue
    check(
      !origin || item.origin === origin,
      '一个 --work 只能转换同一实例、项目和编号的评审。已有多项连接时请用 pmc.mjs receive 加 --passive。',
    )
    origin = item.origin
    const { id, at } = item
    approximate ||= id.startsWith('gerrit_approx_')
    const previous = events.get(id)
    check(!previous || previous.at === at, '同一评论编号时间不一致，请核对原始事件')
    events.set(id, item)
  }
  if (approximate)
    console.error(
      'Gerrit 缺少评论编号，使用近似去重。同一作者在同一补丁集同秒发的相同内容可能合并，作者标识变化可能重复。',
    )
  console.log(JSON.stringify({ events: [...events.values()] }))
}

// The review module can be linked into the HTTP server bundle as well.
const main = process.argv[1]
if (
  main &&
  /^review\.m[jt]s$/.test(basename(main)) &&
  (import.meta.main ?? fileURLToPath(import.meta.url) === resolve(main))
) {
  try {
    run(process.argv.slice(2))
  } catch (error) {
    // Never forward exceptions from JSON.parse, URL handling or filesystem calls.
    console.error(error instanceof InputError ? error.message : '无法转换事件，请检查输入格式')
    process.exitCode = 1
  }
}
