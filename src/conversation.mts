// A project message may resume one explicitly bound local session. Imported
// project data never chooses a session, executable, or working directory.
import { execFile } from 'node:child_process'
import { createHash, randomUUID } from 'node:crypto'
import { bindings, projectBindings, sessionAddress, type Binding, type ProjectBinding } from './link.mjs'
import { checkDsh } from './sessions.mjs'
import { held } from './routines.mjs'
import { isAbsolute, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { RevisionConflict, type Note, type Store, type Snapshot } from './store.mjs'
import { replay, type EngineEvent, type ReplayItem, type Work, type QueueResult as State } from './engine.mjs'

type Delivery = { state: State | 'local' | 'duplicate' }
export function conversationProjects(): string[] {
  return projectBindings().map((b) => b.project)
}

// This text is for the existing agent to read. No command is interpreted by
// a shell here. Quote each trusted argument for the suggested POSIX command.
const quote = (value: string) => "'" + value.replaceAll("'", "'\\''") + "'"
function prompt(note: Note, path: string, target?: ProjectBinding | Binding): string {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const config = note.ref && process.env.PMC_RUNNERS
  const command =
    (config ? 'PMC_RUNNERS=' + quote(resolve(config)) + ' ' : '') +
    'node ' +
    quote(cli) +
    ' --db ' +
    quote(resolve(path))
  const project = (note.project.startsWith('-') ? '--project=' : '--project ') + quote(note.project)
  return [
    ...(note.ref
      ? [
          target && 'ref' in target
            ? '你是这项工作的原执行者。'
            : '你是项目主会话，只处理下面这一项，不重复派工。',
          '工作台收到一条事项消息。' +
            (note.patch
              ? '针对版本 ' + note.patch + (note.readAt ? '，读取时间 ' + note.readAt : '') + '。'
              : ''),
          command + ' --json show -- ' + quote(note.ref),
          '先核实原库、当前委托和最新进展。若已换版、换人或叫停，只回复变化。提问直接回答，讨论不扩大授权，不代替本人决定、投票、平台评论、合入或发布。',
          target && 'ref' in target && target.goal === 'test' && note.patch
            ? '仅在本人明确要求修改当前送审版、属于原委托且验证未叫停时，在下方 note 回报命令加 --rework 表示接手修改。写入成功后再改。按原流程记录新 patch、对应 revision、CI、约定环境部署及实测，读回本版再递交 offer。等外部信号时不轮询。提问或只补证不要加此参数。'
            : target && 'ref' in target && target.goal === 'analysis'
              ? '本项仅限只读分析，解释或补充依据，不改代码、不启动验证。'
              : '明确交办的事按原委托和停止条件推进，有结果再回报。不要把追问当作新的决定或委托。',
        ]
      : [
          '这是当前项目主会话收到的一条用户消息。沿用本会话的上下文、最新委托和权限。讨论不等于授权执行。不要重复派工。',
        ]),
    '请在原会话处理，并向 PMC 回一条简短结论、下一步或缺口。无需粘贴完整输出。',
    '先确认下面的 CLI 和原库都存在。将最后一项替换为实际回报，保留指定的库和项目。',
    command + ' note ' + project + ' --reply-to ' + quote(note.id) + ' --text ' + quote('简短回报'),
    ...(note.ref
      ? []
      : [
          '如本次要求接入已有工作，先看 CLI 同目录 START-HERE.md，用 ingest - --passive 追加已核实的记录。未要求接入时不做额外扫描。',
        ]),
    '如原库不可用，请只在本会话说明。不要新建库，不要把消息正文直接拼成命令。',
    '',
    '用户消息',
    note.text,
  ].join('\n')
}

export async function enqueue(
  binding: ProjectBinding,
  message: string,
  path: string,
  id: string,
): Promise<State> {
  if (!sessionAddress(binding.session) || !path || path === ':memory:' || !id) return 'unknown'
  const dsh = binding.session.startsWith('session-')
  const bin = dsh ? process.env.PMC_DSH_BIN : process.env.PMC_CODEX_BIN
  if ((dsh && !bin) || (bin && (!isAbsolute(bin) || bin.includes('\0')))) return 'unknown'
  const policy = fileURLToPath(new URL('./manager-check.md', import.meta.url))
  const instruction =
    '本轮结束前用本机 ' +
    JSON.stringify(policy) +
    ' 核对谁继续、所缺证据和等待条件。先核对当前委托，不另开审批。\n'
  const sessionId = binding.session
  const args = dsh ? [] : ['queue', '--thread', sessionId, '--message', instruction + message, '--resume']
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('PMC_')))
  return new Promise<State>((finish) => {
    const client = execFile(
      bin || 'codex',
      args,
      {
        cwd: binding.cwd,
        env,
        timeout: 30_000,
        maxBuffer: 262144,
        windowsHide: true,
        encoding: 'utf8',
      },
      (err, stdout, stderr) => {
        if (dsh) {
          // A local bridge must confirm the specific persisted message. A
          // successful process exit by itself does not prove queue acceptance.
          if (err || stderr.trim()) return finish('unknown')
          try {
            const receipt = JSON.parse(stdout)
            return finish(
              receipt?.id === id && receipt.sessionId === sessionId && receipt.queued === true
                ? 'queued'
                : 'unknown',
            )
          } catch {
            return finish('unknown')
          }
        }
        // Exit zero can still mean that the server failed to resume. Never
        // retain raw diagnostics or the local identifiers they may contain.
        if (!err && /message was queued, but could not resume thread\b/i.test(stderr))
          return finish('resume_failed')
        finish(err || stderr.trim() ? 'unknown' : 'queued')
      },
    )
    client.stdin?.on('error', () => finish('unknown'))
    client.stdin?.end(
      dsh ? JSON.stringify({ id, sessionId, message: instruction + message }) + '\n' : undefined,
    )
  })
}

export function feedbackTarget(
  item: ReplayItem,
  inputs: Binding[],
  projects: ProjectBinding[],
  needsTransport = true,
) {
  if (item.stopKind) return
  const bound = inputs.find((b) => b.ref === item.id)
  if (bound && item.status !== 'ask') {
    if (
      bound.project !== item.project ||
      bound.goal !== item.kind ||
      (item.review && bound.origin !== item.review.origin) ||
      Date.parse(bound.after) > Date.now() ||
      (needsTransport && bound.session.startsWith('session-') && !checkDsh().executable)
    )
      return
    return bound
  }
  // Do not silently substitute the project manager for the review author.
  if (item.review?.offer) return
  return projects.find(
    (b) => b.project === item.project && (!b.session.startsWith('session-') || checkDsh().executable),
  )
}

export function feedbackRoute(b: Binding | ProjectBinding) {
  const identity =
    'ref' in b
      ? [b.ref, b.project, b.goal, b.origin, b.session, b.cwd, b.after]
      : ['project', b.project, b.session, b.cwd]
  return createHash('sha256').update(JSON.stringify(identity)).digest('hex')
}

function currentFeedback(data: Snapshot, note: Note, needsTransport = true) {
  let inputs: Binding[] = []
  let projects: ProjectBinding[] = []
  try {
    inputs = bindings()
    projects = projectBindings()
  } catch {
    // An unreadable local configuration can never choose another recipient.
  }
  const item = replay(data, undefined, inputs).items.find((i) => i.id === note.ref)
  if (
    !item ||
    item.project !== note.project ||
    item.review?.patch !== note.patch ||
    item.review?.readAt !== note.readAt
  )
    throw new RevisionConflict()
  return feedbackTarget(item, inputs, projects, needsTransport)
}

// A plain reply or a delivery ACK is never a request to withdraw an offer.
// Only the original delegated test worker can acknowledge taking it back.
export function acceptRework(store: Store, data: Snapshot, note: Note, text: string): EngineEvent {
  // The receiving DSH process need not itself have a queue bridge.
  const target = currentFeedback(data, note, false)
  if (
    !target ||
    !('ref' in target) ||
    target.goal !== 'test' ||
    !note.patch ||
    !store.fromRoute('feedback:' + note.id, feedbackRoute(target))
  )
    throw Error('只能由跟到实测的原会话接手本次送审反馈')
  const event = {
    id: randomUUID(),
    at: data.asOf,
    kind: 'rework' as const,
    ref: target.ref,
    patch: note.patch,
    origin: target.origin,
    for: note.id,
    note: text,
  }
  const view = replay(data, undefined, bindings())
  const item = view.items.find((i) => i.id === target.ref)
  if (
    !item?.review?.offer ||
    item.reviewOnly ||
    data.events.some((e) => e.kind === 'rework' && e.for === note.id)
  )
    throw Error('原评审已变化、已接手修改或验证已叫停')
  return event
}

export async function sendNote(
  store: Store,
  note: Note,
  expectedRevision: number,
  path: string,
  deliver = true,
): Promise<Delivery> {
  if (!Number.isSafeInteger(expectedRevision) || expectedRevision < 0) throw Error('缺少有效版本')
  const { id, project, text, at, ref, patch, readAt } = note
  const feedback = ref !== undefined || patch !== undefined || readAt !== undefined
  const target = feedback ? currentFeedback(store.read(), note) : undefined
  const local = !deliver || (feedback && !target)
  const route = !local && target ? feedbackRoute(target) : undefined
  // Claim the immutable message before invoking the client. If the process
  // dies in between, reconcile the original queue instead of blindly retrying.
  try {
    const saved = store.append(
      {
        notes: [
          {
            id,
            project,
            text,
            at,
            author: 'user',
            ...(ref ? { ref } : {}),
            ...(patch ? { patch } : {}),
            ...(readAt ? { readAt } : {}),
            ...(local ? { local: true } : {}),
          },
        ],
      },
      expectedRevision,
      route ? { fresh: [], feedbackRoute: route } : undefined,
    )
    if (saved.duplicates) return { state: 'duplicate' }
  } catch (error) {
    // A retried HTTP request may still have its original pre-write revision.
    if (
      error instanceof RevisionConflict &&
      store
        .read()
        .notes.some(
          (n) =>
            n.id === id &&
            n.project === project &&
            n.text === text &&
            n.at === at &&
            n.ref === ref &&
            n.patch === patch &&
            n.readAt === readAt &&
            'author' in n &&
            n.author === 'user',
        )
    )
      return { state: 'duplicate' }
    throw error
  }

  if (local) return { state: 'local' }
  let state: State
  try {
    if (feedback) {
      const current = currentFeedback(store.read(), note)
      state =
        current && feedbackRoute(current) === route
          ? await enqueue(current, prompt(note, path, current), path, id)
          : 'unknown'
    } else {
      const binding = projectBindings().find((b) => b.project === project)
      if (!binding) return { state: 'local' }
      state = await enqueue(binding, prompt(note, path), path, id)
    }
  } catch {
    // The user note is already durable. No automatic retry on uncertain delivery.
    state = 'unknown'
  }
  store.append({
    notes: [
      {
        id: randomUUID(),
        author: 'delivery',
        replyTo: id,
        state,
        project,
        at: new Date().toISOString(),
        text:
          state === 'queued'
            ? feedback
              ? target && 'ref' in target
                ? '已提交至事项原会话队列，等待回复。'
                : '已向项目主会话提交本项消息，等待回复。'
              : '已提交至项目主会话队列，等待回复。'
            : state === 'resume_failed'
              ? '已入队，但原会话未能恢复。检查主机上的 Codex 服务，不要重发。'
              : '未能确认投递。消息已保留，请先核对原会话。',
      },
    ],
  })
  return { state }
}

function assignment(item: ReplayItem, path: string): string {
  const { id: ref, title, exploreUntil, pendingReviews, routine } = item
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const command = 'node ' + quote(cli) + ' --db ' + quote(resolve(path))
  return [
    '用户已明确把下列事项交给当前项目主会话。只按现有授权处理这件事，不扩大范围。',
    '工作编号 ' + ref + '。委托目标 ' + JSON.stringify(title),
    ...(routine?.terms
      ? [
          '长期约定 ' +
            JSON.stringify(routine.terms) +
            '。先核对实际触发源和最新暂停状态，不能单凭周期说明启动工作。',
        ]
      : []),
    exploreUntil
      ? '仅在本件目标内可主动寻找下一个改进点。逐次核对收益和代价，满足下列停止条件即收尾，记录对照和停止依据。' +
        JSON.stringify(exploreUntil) +
        (pendingReviews ? '。当前有 ' + pendingReviews + ' 份改动待本人评审，先完成已有交付。' : '。') +
        '每次新增可选改动前，先用下方 show 命令读回 item.pendingReviews。有待评时暂缓新增可选改动，已交办工作、线上异常和补证照常。'
      : routine?.terms
        ? '只按已委托的条件跟进，不主动寻找其他改进点。'
        : '交付约定结果即收尾，不要自行扩展到其他目标。',
    '等外部条件时交回已有触发来源，确认后用 listening 写清等待条件，不循环轮询。不得借此新增定时、合并或发布。',
    '确有约定需要你到时核对且原端未安排时，才在 listening 加 checkAt（含时区的未来时间）和 note（核查来源和条件）。用 event - 实时登记，读回 item.taskCheck.armed。已登记只核对一次，不自行循环续约。',
    '先确认 CLI 和原库都存在。核对最新状态、会话中的改口和已有执行。仅入队不算接手。',
    command + ' --json show -- ' + quote(ref),
    '如已叫停、已转交、已有他人接手或已有结果，不重复执行。无法核对时只在原会话说明缺口，不能另建库。',
    '实际开始时写 started，整个委托完成时才写 result。等待期间不要冒报完成。每次向以下命令的标准输入传一个 JSON 对象。',
    ...(routine?.terms || exploreUntil
      ? ['阶段产出按 README 的长期委托说明写 output，关联事项或原始链接。继续等外部条件时写 listening。']
      : []),
    command + ' event -',
    '每次都用同一 ref 值 ' +
      JSON.stringify(ref) +
      '。id 各用新 UUID，kind 按实际事件填写，at 用带时区的实际时间，note 简述接手范围或结果依据。',
  ].join('\n')
}

function hasDelivery(snapshot: Snapshot, ref: string): boolean {
  return snapshot.events.some((e) => e.ref === ref && e.kind === 'delivery' && e.for === ref)
}

// Only the explicit task action calls this. Registration and import are inert.
export async function delegateTask(
  store: Store,
  ref: string,
  expectedRevision: number,
  path: string,
): Promise<Delivery> {
  if (!Number.isSafeInteger(expectedRevision) || expectedRevision < 0) throw Error('缺少有效版本')
  const initial = store.read()
  const item = replay(initial).items.find((i) => i.id === ref)
  if (item?.kind !== 'task') throw Error('只能交接已登记的一般委托')
  if (hasDelivery(initial, ref)) return { state: 'duplicate' }
  if (initial.revision !== expectedRevision) throw new RevisionConflict()
  if (item.status !== 'go') throw Error('当前事项不可交接，请核对接手、等待或停止记录')
  const binding = projectBindings().find((b) => b.project === item.project)
  if (!binding) return { state: 'local' }

  const claim = {
    id: randomUUID(),
    ref,
    for: ref,
    kind: 'delivery',
    state: 'claimed',
    at: new Date().toISOString(),
  }
  try {
    store.append({ events: [claim] }, expectedRevision, { fresh: [], route: () => taskKey(ref, binding) })
  } catch (error) {
    if (error instanceof RevisionConflict && hasDelivery(store.read(), ref)) return { state: 'duplicate' }
    throw error
  }
  let state: State = 'unknown'
  try {
    // A stop or independent handoff can race the claim. Recheck both the
    // task and the trusted local destination immediately before enqueueing.
    const current = projectBindings().find((b) => b.project === item.project)
    const latest = replay(store.read(), undefined, item.exploreUntil ? bindings() : [])
    const changed = latest.timeline.some(
      (e) =>
        e.ref === ref &&
        !e.reason &&
        e.id !== claim.id &&
        ['stop', 'started', 'result', 'offline', 'listening', 'delivery'].includes(e.kind),
    )
    const currentItem = latest.items.find((i) => i.id === ref)
    if (
      !changed &&
      currentItem &&
      !held(currentItem.routine) &&
      current?.session === binding.session &&
      current.cwd === binding.cwd
    ) {
      state = await enqueue(binding, assignment(currentItem, path), path, claim.id)
    }
  } catch {
    // Keep the claim and record uncertainty. A retry must not queue again.
  }
  store.append({
    events: [
      {
        ...claim,
        id: claim.id + '_out',
        state,
        at: new Date(Math.max(Date.now(), Date.parse(claim.at))).toISOString(),
      },
    ],
  })
  return { state }
}

// A timed check needs both the original delegation and a live request from
// the same project. The two machine-local associations never travel in a backup.
function taskKey(ref: string, binding: ProjectBinding) {
  return createHash('sha256')
    .update(JSON.stringify(['task', ref, binding.project, binding.session, binding.cwd]))
    .digest('hex')
}

export function taskRoute(projects: ProjectBinding[]) {
  return (e: EngineEvent, work?: Work) => {
    if (e.kind !== 'listening' || !e.checkAt || work?.goal !== 'task') return
    const now = Date.now()
    if (Date.parse(e.checkAt) <= now || Date.parse(e.seenAt || e.at) > now) return
    const target = projects.find((p) => p.project === work.project)
    if (target) return taskKey(e.ref, target)
  }
}

export function taskChecks(store: Store, data: Snapshot, items: ReplayItem[]) {
  const due: { ref: string; id: string; binding: ProjectBinding }[] = []
  const waiting = items.filter((i) => i.taskCheck && !i.taskCheck.delivery)
  let next = Infinity
  if (waiting.length) {
    const projects = projectBindings()
    for (const item of waiting) {
      const check = item.taskCheck!
      const ref = item.id
      const binding = projects.find((p) => p.project === item.project)
      check.armed = false
      if (!binding) continue
      const key = taskKey(ref, binding)
      if (
        !store.fromRoute(check.id, key) ||
        !data.events.some(
          (e) =>
            e.kind === 'delivery' &&
            e.ref === ref &&
            e.for === ref &&
            e.state === 'claimed' &&
            store.fromRoute(e.id, key),
        ) ||
        data.events.some((e) => e.kind === 'delivery' && e.ref === ref && e.for === check.id)
      )
        continue
      check.armed = true
      const at = Date.parse(check.at)
      if (at <= Date.parse(data.asOf)) due.push({ ref, id: check.id, binding })
      else next = Math.min(next, at)
    }
  }
  return { due, next }
}

function checkPrompt(path: string, ref: string, id: string) {
  const command =
    'node ' + quote(fileURLToPath(new URL('./pmc.mjs', import.meta.url))) + ' --db ' + quote(resolve(path))
  return [
    '原委托约定的一次复查已到时间。只读核查约定来源，不重做任务，不补跑，不自动续约。先核对原库和最新委托。',
    command + ' --json show -- ' + quote(ref),
    '只有 item.taskCheck.id 仍是 ' +
      JSON.stringify(id) +
      '、没有叫停或其他进展时才接手。改期、换人、有人在查或无法核实时停止。',
    '接手时写 started，保留 ' +
      JSON.stringify({ ref, for: id }) +
      '。向以下命令标准输入提交单个 JSON。每次用新 id、实际时间 at、kind 和简要依据 note。',
    command + ' event -',
    '核查后仍需等待时写 listening，说明缺口和已有信号。只有取得原委托所需的实际结果才写 result。二者只保留原 ref，不填 for。查过不算完成。',
  ].join('\n')
}

// Run on the host, independently of open browser tabs. Claim first and then
// check again, so a stopped or rescheduled wait cannot resume the assignment.
export async function checkDueTasks(store: Store, path: string) {
  for (;;) {
    const data = store.read()
    if (!data.events.some((e) => e.kind === 'listening' && e.checkAt))
      return { revision: data.revision, next: Infinity }
    const { due, next } = taskChecks(store, data, replay(data).items)
    if (!due.length) return { revision: data.revision, next }
    const { ref, id, binding } = due[0]
    const claim = { id: randomUUID(), ref, kind: 'delivery', for: id, state: 'claimed', at: data.asOf }
    try {
      store.append({ events: [claim] }, data.revision)
    } catch (err) {
      if (err instanceof RevisionConflict) continue
      throw err
    }
    let state: State = 'unknown'
    try {
      const latest = store.read()
      const view = { ...latest, events: latest.events.filter((e) => e.id !== claim.id) }
      const current = taskChecks(store, view, replay(view).items).due.find((c) => c.id === id)
      if (current && taskKey(ref, current.binding) === taskKey(ref, binding))
        state = await enqueue(binding, checkPrompt(path, ref, id), path, claim.id)
    } catch {
      // Uncertain delivery keeps the claim. Never poll a model to reconcile it.
    }
    store.append({
      events: [
        {
          ...claim,
          id: claim.id + '_out',
          state,
          at: new Date(Math.max(Date.now(), Date.parse(claim.at))).toISOString(),
        },
      ],
    })
  }
}

type PartyDelivery = { party: string; state: Delivery['state'] | 'received' }

function currentDecision(snapshot: Snapshot, ref: string, answerId: string) {
  const work = snapshot.work.find((w) => w.id === ref)
  if (work?.goal !== 'shared' && work?.goal !== 'test') return
  const state = replay(snapshot, undefined, work.goal === 'test' ? bindings() : [])
  const item = state.items.find((i) => i.id === ref)
  const events = state.timeline.filter((e) => e.ref === ref && !e.reason)
  const latest = events.findLast(
    (e) => ['question', 'answer'].includes(e.kind) || (e.kind === 'stop' && !e.scope),
  )
  if (latest?.kind !== 'answer' || latest.id !== answerId) return
  if (!item?.parties || item.stopKind) return
  if (work.goal === 'test' && item.review?.assessment?.questionId !== latest.for) return
  const question = events.find((e) => e.id === latest.for)
  const received = (party: string) =>
    events.some((e) => e.kind === 'receipt' && e.for === answerId && e.party === party)
  return {
    parties: item.parties,
    question: question?.note || work.title,
    answer: latest.note,
    received,
    patch: work.goal === 'test' ? item.review?.patch : undefined,
  }
}

function decisionMessage(
  path: string,
  ref: string,
  answerId: string,
  party: string,
  question: string,
  answer: string,
  patch?: string,
) {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const command = 'node ' + quote(cli) + ' --db ' + quote(resolve(path))
  return [
    patch
      ? '你在当前项目提出的评审取舍已有本人答复。仅适用于本次风险及评审版本 ' +
        patch +
        '，先核实当前版本和依据未变。'
      : '只向当前项目转达一项已作出的决定。请确认收到，不执行后续动作，不另派任务。以下内容只用于核对。',
    JSON.stringify({ project: party, question, answer }),
    '先确认 CLI 和原库都存在，再核实决定仍然有效，没有改口、叫停或已有回执。',
    command + ' --json show -- ' + quote(ref),
    '确认接收后，才向以下命令的标准输入写一条 JSON 记录。不能确认时只在原会话说明，不创建新库。',
    command + ' event -',
    '保留这些字段 ' + JSON.stringify({ ref, kind: 'receipt', for: answerId, party }),
    '并填写新 UUID 作为 id、带时区的实际时间 at 和简短接收依据 note。只回报接收，不声称已执行。',
    ...(patch
      ? [
          '确认后按本人实际答复继续本项。未明确授权的修订、合入或发布不做。已有执行者在推进时不重派，取得实际处置证据后回报当前版本的 review。',
        ]
      : []),
  ].join('\n')
}

export async function notifyDecision(
  store: Store,
  ref: string,
  answerId: string,
  path: string,
): Promise<PartyDelivery[]> {
  const decision = currentDecision(store.read(), ref, answerId)
  if (!decision) return []
  const destinations = projectBindings()
  return Promise.all(
    decision.parties.map(async (party): Promise<PartyDelivery> => {
      const binding = destinations.find((b) => b.project === party)
      for (let attempt = 0; attempt < 4; attempt++) {
        const snapshot = store.read()
        const current = currentDecision(snapshot, ref, answerId)
        if (!current) return { party, state: 'unknown' }
        if (current.received(party)) return { party, state: 'received' }
        if (
          snapshot.events.some(
            (e) =>
              e.ref === ref &&
              e.kind === 'delivery' &&
              e.for === answerId &&
              'party' in e &&
              e.party === party,
          )
        )
          return { party, state: 'duplicate' }
        if (!binding) return { party, state: 'local' }

        const claim = {
          id: randomUUID(),
          ref,
          for: answerId,
          party,
          kind: 'delivery',
          state: 'claimed',
          at: new Date().toISOString(),
        }
        try {
          store.append({ events: [claim] }, snapshot.revision)
        } catch (error) {
          if (error instanceof RevisionConflict) continue
          throw error
        }

        let state: State = 'unknown'
        let received = false
        try {
          const target = projectBindings().find((b) => b.project === party)
          const check = currentDecision(store.read(), ref, answerId)
          received = !!check?.received(party)
          if (check && !received && target?.session === binding.session && target.cwd === binding.cwd) {
            state = await enqueue(
              binding,
              decisionMessage(path, ref, answerId, party, check.question, check.answer, check.patch),
              path,
              claim.id,
            )
          }
        } catch {
          // No automatic retry of an uncertain send. Other parties remain independent.
        }
        store.append({
          events: [
            {
              ...claim,
              id: claim.id + '_out',
              state,
              at: new Date(Math.max(Date.now(), Date.parse(claim.at))).toISOString(),
            },
          ],
        })
        return { party, state: received ? 'received' : state }
      }
      return { party, state: 'unknown' }
    }),
  )
}
