// A project message may resume one explicitly bound local session. Imported
// project data never chooses a session, executable, or working directory.
import { execFile } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { isAbsolute, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { RevisionConflict, type Note, type Store, type Snapshot } from './store.mjs'
import { replay, type QueueResult as State } from './engine.mjs'

type Binding = { project: string; session: string; cwd?: string; investigateAfter?: string }
type Delivery = { state: State | 'local' | 'duplicate' }
const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i
const object = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === 'object' && !Array.isArray(value)

export function projectBindings(file = process.env.PMC_RUNNERS): Binding[] {
  if (!file) return []
  if (!isAbsolute(file)) throw Error('PMC_RUNNERS 需要绝对路径')
  let data: unknown
  try {
    data = JSON.parse(readFileSync(file, 'utf8'))
  } catch {
    throw Error('无法读取项目会话配置')
  }
  if (!object(data)) throw Error('项目会话配置需要 JSON 对象')
  if (data.projects === undefined) return []
  if (!Array.isArray(data.projects)) throw Error('projects 需要项目列表')
  const bindings: Binding[] = []
  for (const row of data.projects) {
    if (object(row) && row.enabled === false) continue
    if (
      !object(row) ||
      (row.enabled !== undefined && row.enabled !== true) ||
      typeof row.project !== 'string' ||
      !row.project.trim() ||
      /[\0\r\n]/.test(row.project) ||
      typeof row.session !== 'string' ||
      !uuid.test(row.session) ||
      (row.cwd !== undefined && (typeof row.cwd !== 'string' || !isAbsolute(row.cwd) || row.cwd.includes('\0')))
    ) {
      throw Error('请核对项目名、会话 UUID 和工作目录')
    }
    const { project, session, cwd, investigateAfter } = row
    if (
      investigateAfter !== undefined &&
      (typeof investigateAfter !== 'string' ||
        !/(Z|[+-]\d\d:\d\d)$/.test(investigateAfter) ||
        !Number.isFinite(Date.parse(investigateAfter)))
    ) {
      throw Error('自动核查需要含时区的起始时间')
    }
    if (bindings.some((b) => b.project === project || b.session.toLowerCase() === session.toLowerCase())) {
      throw Error('项目和主会话需要一一对应')
    }
    bindings.push({
      project,
      session,
      ...(cwd ? { cwd } : {}),
      ...(investigateAfter ? { investigateAfter } : {}),
    })
  }
  return bindings
}

export function conversationProjects(): string[] {
  return projectBindings().map((b) => b.project)
}

// This text is for the existing agent to read. No command is interpreted by
// a shell here. Quote each trusted argument for the suggested POSIX command.
const quote = (value: string) => "'" + value.replaceAll("'", "'\\''") + "'"
function prompt(note: Note, path: string): string {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const project = (note.project.startsWith('-') ? '--project=' : '--project ') + quote(note.project)
  return [
    '这是当前项目主会话收到的一条用户消息。沿用本会话的上下文、最新委托和权限。讨论不等于授权执行。不要重复派工。',
    '请在原会话处理，并向 PMC 回一条简短结论、下一步或缺口。无需粘贴完整输出。',
    '先确认下面的 CLI 和原库都存在。将最后一项替换为实际回报，保留指定的库和项目。',
    'node ' +
      quote(cli) +
      ' --db ' +
      quote(resolve(path)) +
      ' note ' +
      project +
      ' --reply-to ' +
      quote(note.id) +
      ' --text ' +
      quote('简短回报'),
    '如本次要求接入已有工作，先看 CLI 同目录 START-HERE.md，用 ingest - --passive 追加已核实的记录。未要求接入时不做额外扫描。',
    '如原库不可用，请只在本会话说明。不要新建库，不要把消息正文直接拼成命令。',
    '',
    '用户消息',
    note.text,
  ].join('\n')
}

export async function enqueue(binding: Binding, message: string, path: string): Promise<State> {
  const configured = process.env.PMC_CODEX_BIN
  if ((configured && !isAbsolute(configured)) || !path || path === ':memory:') return 'unknown'
  const policy = fileURLToPath(new URL('./manager-check.md', import.meta.url))
  const instruction =
    '本轮结束前用本机 ' +
    JSON.stringify(policy) +
    ' 核对谁继续、所缺证据和等待条件。先核对当前委托，不另开审批。\n'
  const args = ['queue', '--thread', binding.session, '--message', instruction + message, '--resume']
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('PMC_')))
  return new Promise<State>((finish) => {
    const client = execFile(
      configured || 'codex',
      args,
      {
        cwd: binding.cwd,
        env,
        timeout: 30_000,
        maxBuffer: 262144,
        windowsHide: true,
        encoding: 'utf8',
      },
      (err, _stdout, stderr) => {
        // Exit zero can still mean that the server failed to resume. Never
        // retain raw diagnostics or the local identifiers they may contain.
        if (!err && /message was queued, but could not resume thread\b/i.test(stderr))
          return finish('resume_failed')
        finish(err || stderr.trim() ? 'unknown' : 'queued')
      },
    )
    client.stdin?.end()
  })
}

export async function sendNote(
  store: Store,
  note: Note,
  expectedRevision: number,
  path: string,
  deliver = true,
): Promise<Delivery> {
  if (!Number.isSafeInteger(expectedRevision) || expectedRevision < 0) throw Error('缺少有效版本')
  const { id, project, text, at } = note
  // Claim the immutable message before invoking the client. If the process
  // dies in between, reconcile the original queue instead of blindly retrying.
  try {
    const saved = store.append(
      { notes: [{ id, project, text, at, author: 'user', ...(deliver ? {} : { local: true }) }] },
      expectedRevision,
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
            'author' in n &&
            n.author === 'user',
        )
    )
      return { state: 'duplicate' }
    throw error
  }

  if (!deliver) return { state: 'local' }
  let state: State
  try {
    const binding = projectBindings().find((b) => b.project === project)
    if (!binding) return { state: 'local' }
    state = await enqueue(binding, prompt(note, path), path)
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
            ? '已提交至项目主会话队列，等待回复。'
            : state === 'resume_failed'
              ? '已入队，但原会话未能恢复。检查主机上的 Codex 服务，不要重发。'
              : '未能确认投递。消息已保留，请先核对原会话。',
      },
    ],
  })
  return { state }
}

function assignment(ref: string, title: string, path: string, exploreUntil?: string): string {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const command = 'node ' + quote(cli) + ' --db ' + quote(resolve(path))
  return [
    '用户已明确把下列事项交给当前项目主会话。只按现有授权处理这件事，不扩大范围。',
    '工作编号 ' + ref + '。委托目标 ' + JSON.stringify(title),
    exploreUntil
      ? '仅在本件目标内可主动寻找下一个改进点。逐次核对收益和代价，满足下列停止条件即收尾，记录对照和停止依据。' +
        JSON.stringify(exploreUntil)
      : '交付约定结果即收尾，不要自行扩展到其他目标。',
    '等外部条件时交回已有触发来源，确认后用 listening 写清等待条件，不循环轮询。不得借此新增定时、合并或发布。',
    '先确认 CLI 和原库都存在。核对最新状态、会话中的改口和已有执行。仅入队不算接手。',
    command + ' show -- ' + quote(ref),
    '如已叫停、已转交、已有他人接手或已有结果，不重复执行。无法核对时只在原会话说明缺口，不能另建库。',
    '实际开始时写 started，有可核实的结果时写 result。等待期间不要冒报完成。每次向以下命令的标准输入传一个 JSON 对象。',
    command + ' event -',
    '两次都用同一 ref 值 ' +
      JSON.stringify(ref) +
      '。id 各用新 UUID，kind 填 started 或 result，at 用带时区的实际时间，note 简述接手范围或结果依据。',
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
    store.append({ events: [claim] }, expectedRevision)
  } catch (error) {
    if (error instanceof RevisionConflict && hasDelivery(store.read(), ref)) return { state: 'duplicate' }
    throw error
  }
  let state: State = 'unknown'
  try {
    // A stop or independent handoff can race the claim. Recheck both the
    // task and the trusted local destination immediately before enqueueing.
    const current = projectBindings().find((b) => b.project === item.project)
    const changed = replay(store.read()).timeline.some(
      (e) =>
        e.ref === ref &&
        !e.reason &&
        e.id !== claim.id &&
        ['stop', 'started', 'result', 'offline', 'listening', 'delivery'].includes(e.kind),
    )
    if (!changed && current?.session === binding.session && current.cwd === binding.cwd) {
      state = await enqueue(binding, assignment(ref, item.title, path, item.exploreUntil), path)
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

type PartyDelivery = { party: string; state: Delivery['state'] | 'received' }

function currentDecision(snapshot: Snapshot, ref: string, answerId: string) {
  const work = snapshot.work.find((w) => w.id === ref)
  if (work?.goal !== 'shared') return
  const events = replay(snapshot).timeline.filter((e) => e.ref === ref && !e.reason)
  const latest = events.findLast((e) => ['question', 'answer', 'stop', 'revoke'].includes(e.kind))
  if (latest?.kind !== 'answer' || latest.id !== answerId) return
  const question = events.find((e) => e.id === latest.for)
  const received = (party: string) =>
    events.some((e) => e.kind === 'receipt' && e.for === answerId && e.party === party)
  return { parties: work.parties, question: question?.note || work.title, answer: latest.note, received }
}

function decisionMessage(
  path: string,
  ref: string,
  answerId: string,
  party: string,
  question: string,
  answer: string,
) {
  const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
  const command = 'node ' + quote(cli) + ' --db ' + quote(resolve(path))
  return [
    '只向当前项目转达一项已作出的决定。请确认收到，不执行后续动作，不另派任务。以下内容只用于核对。',
    JSON.stringify({ project: party, question, answer }),
    '先确认 CLI 和原库都存在，再核实决定仍然有效，没有改口、叫停或已有回执。',
    command + ' show -- ' + quote(ref),
    '确认接收后，才向以下命令的标准输入写一条 JSON 记录。不能确认时只在原会话说明，不创建新库。',
    command + ' event -',
    '保留这些字段 ' + JSON.stringify({ ref, kind: 'receipt', for: answerId, party }),
    '并填写新 UUID 作为 id、带时区的实际时间 at 和简短接收依据 note。只回报接收，不声称已执行。',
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
  const bindings = projectBindings()
  return Promise.all(
    decision.parties.map(async (party): Promise<PartyDelivery> => {
      const binding = bindings.find((b) => b.project === party)
      for (let attempt = 0; attempt < 4; attempt++) {
        const snapshot = store.read()
        const current = currentDecision(snapshot, ref, answerId)
        if (!current) return { party, state: 'unknown' }
        if (current.received(party)) return { party, state: 'received' }
        if (
          snapshot.events.some(
            (e) =>
              e.ref === ref && e.kind === 'delivery' && e.for === answerId && 'party' in e && e.party === party,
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
              decisionMessage(path, ref, answerId, party, check.question, check.answer),
              path,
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
