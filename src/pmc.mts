#!/usr/bin/env node
import { randomUUID } from 'node:crypto'
import { existsSync, mkdirSync, readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { parseArgs } from 'node:util'
import { replay, labels, names, type ReplayItem, type ReplayResult, type Status } from './engine.mjs'
import type { AppendResult, LiveInput, Snapshot } from './store.mjs'
import { dispatch, liveRoute, routeReview } from './dispatch.mjs'
import { bindings, connectExisting, describeReview, projectBindings } from './link.mjs'
import { attachCoverage } from './coverage.mjs'
import { acceptRework, conversationProjects, taskRoute, taskChecks } from './conversation.mjs'
import { checkIncidents, runRoute } from './incident.mjs'
import { readReviews } from './review.mjs'
import { routines, held } from './routines.mjs'

process.umask(0o077)

const help = `PMC · 项目工作台
用法  node pmc.mjs [--db 路径] [--json] 命令
数据库优先使用 --db，其次 PMC_DB，默认 ~/.pmc/pmc.sqlite。

  serve [--host IP] [--port 4317]          启动工作台，默认本机。内网直连需设置 PMC_WEB_TOKEN
  doctor [dsh]                           检查 Codex 队列与本机服务，或检查 DSH 投递程序，不启动会话
  claim 文件.json|- [--passive]             外部执行端按当前时间窗和容量领取一轮，--passive 只预检
  connect 文件.json|- [--passive]           一次接入同项目的原会话，--passive 只预检
  projects                               列出项目
  project add 名称                        登记项目
  work add ID --project 名称 --title 标题 --owner 原负责人 --goal 目标
           [--env 环境] [--rev 版本] [--windows 次数] [--party 接收方 ...] [--explore-until 停止条件] [--link 原始依据]
  note --project 名称 --text 文字 [--reply-to 消息ID [--rework]] 回复或确认接手修改
  ingest 文件.json|- [--passive]            从文件或标准输入追加整组记录
  event '单个事件的 JSON'|- [--passive]     追加一条原工具记录，--passive 只记录不派工
  receive gitlab|gerrit 文件|- [--host 实例名]    按绑定匹配单条评审事件，--passive 可批量接入历史
  turn-end 文件.json|- [--passive]          由执行器在一轮结束时检查该线程的缺口
  dispatch [ID]                          主动检查本机已绑定的委托并尝试接续
  status [--project 名称] [--at ISO时间]   查看当前判断和需要关注的事项
  routines [--project 名称] [--at ISO时间] 查看长期委托、原端安排与近七天产出
  show ID [--at ISO时间]                   展开事项或批次的关联记录
  export                                 输出可重新导入的完整 JSON
  help                                   显示本说明

目标  task 一般委托，analysis 只读评审和送审，test 跟至实测（需 --env），follow 等结果，
      schedule 跟原调度，watch 看生产（需 --rev），shared 共用决定
      （每个接收方各加一次 --party），background 仅作背景。
      production 需与 batches 一起通过 ingest 导入。
时间  --at 需带时区，只使用该时刻可见的事件。定义和负责人沿用当前记录。
示例  node pmc.mjs work add mr17 --project Atlas --title 周报评审 --owner Codex --goal analysis
      node pmc.mjs event '{"id":"git1","ref":"mr17","kind":"comment","at":"2026-12-01T08:00:00+08:00","note":"补查增量查询"}'
      node pmc.mjs status --project Atlas --json
      node pmc.mjs show mr17

默认使用库旁的 .runners.json，或通过 PMC_RUNNERS 指定。无绑定时只更新所选 PMC 库。
带 revision 的整库快照和 --passive 不派工。轮末检查只接续已绑定时实时收到的验证信号。
完整导出包含项目笔记。需要保存为私有文件时，在当前 shell 中先执行 umask 077。`

function fail(message: string): never {
  throw new Error(message)
}
function required(value: string | undefined, title: string): string {
  if (!value?.trim()) fail('请提供 ' + title)
  return value.trim()
}
function number(text: string, label: string, max = Number.MAX_SAFE_INTEGER) {
  if (!/^[1-9]\d*$/.test(text) || Number(text) > max) fail(label + ' 需要有效的正整数')
  return Number(text)
}
type Payload = Record<string, unknown>
function input(source: string, single: boolean): Payload {
  const body = source === '-' ? readFileSync(0, 'utf8') : single ? source : readFileSync(source, 'utf8')
  let data: unknown
  try {
    data = JSON.parse(body.replace(/^\uFEFF/, ''))
  } catch {
    fail('无法解析 JSON，请检查输入内容。标准输入请用 -')
  }
  if (!data || typeof data !== 'object' || Array.isArray(data)) fail('需要一个 JSON 对象')
  return single ? { events: [data] } : (data as Payload)
}

function commandLine() {
  const string = { type: 'string' } as const
  const {
    values: opt,
    positionals,
    tokens,
  } = parseArgs({
    options: {
      db: string,
      port: string,
      host: string,
      project: string,
      at: string,
      title: string,
      owner: string,
      goal: string,
      env: string,
      rev: string,
      windows: string,
      'explore-until': string,
      link: string,
      text: string,
      'reply-to': string,
      rework: { type: 'boolean' },
      party: { type: 'string', multiple: true },
      passive: { type: 'boolean' },
      json: { type: 'boolean' },
      help: { type: 'boolean', short: 'h' },
    },
    allowPositionals: true,
    tokens: true,
  })
  const command = opt.help ? 'help' : positionals.shift() || 'help'
  const usage: Record<string, [number, ...string[]]> = {
    dispatch: [0],
    doctor: [0],
    claim: [1, 'passive'],
    connect: [1, 'passive'],
    'turn-end': [1, 'passive'],
    receive: [2, 'host', 'passive'],
    serve: [0, 'port', 'host'],
    projects: [0],
    project: [2],
    work: [2, 'project', 'title', 'owner', 'goal', 'env', 'rev', 'windows', 'party', 'explore-until', 'link'],
    note: [0, 'project', 'text', 'reply-to', 'rework'],
    ingest: [1, 'passive'],
    event: [1, 'passive'],
    status: [0, 'project', 'at'],
    routines: [0, 'project', 'at'],
    show: [1, 'at'],
    export: [0],
    help: [0],
  }
  if (!Object.hasOwn(usage, command)) fail('未知命令。运行 node pmc.mjs help 查看用法')
  const [length, ...flags] = usage[command]
  if (command !== 'help') {
    const used = new Set<string>()
    for (const token of tokens) {
      if (token.kind !== 'option') continue
      const name = token.name
      if (!['db', 'json', ...flags].includes(name)) fail(command + ' 不接受 --' + name)
      if (used.has(name) && name !== 'party') fail('重复选项 --' + name)
      used.add(name)
    }
    const badCount =
      command === 'dispatch'
        ? positionals.length > 1
        : command === 'doctor'
          ? positionals.length > 1 || (positionals.length === 1 && positionals[0] !== 'dsh')
          : positionals.length !== length
    if (badCount || (['work', 'project'].includes(command) && positionals[0] !== 'add')) {
      fail('请检查 ' + command + ' 的参数。运行 node pmc.mjs help 查看用法')
    }
  }
  if (opt.project !== undefined) opt.project = required(opt.project, '--project')
  const path =
    opt.db === undefined
      ? process.env.PMC_DB || join(homedir(), '.pmc', 'pmc.sqlite')
      : required(opt.db, '--db')
  return { command, opt, args: positionals, path }
}

type Options = ReturnType<typeof commandLine>['opt']
function writePayload(command: string, args: string[], opt: Options): Payload | null {
  if (command === 'event' || command === 'ingest') return input(args[0], command === 'event')
  if (command === 'project') return { projects: [{ name: required(args[1], '项目名') }] }
  if (command === 'note')
    return {
      notes: [
        {
          id: randomUUID(),
          project: required(opt.project, '--project'),
          text: required(opt.text, '--text'),
          at: new Date().toISOString(),
          ...(opt['reply-to'] !== undefined
            ? { author: 'agent', replyTo: required(opt['reply-to'], '--reply-to') }
            : {}),
        },
      ],
    }
  if (command !== 'work') return null
  const item: Record<string, unknown> = { id: required(args[1], 'ID') }
  for (const field of ['project', 'title', 'owner', 'goal'] as const)
    item[field] = required(opt[field], '--' + field)
  if (item.goal === 'production' || item.goal === 'batch') fail('请用 ingest 一并导入生产事项和发布批次')
  if (item.goal === 'watch' && !opt.rev) fail('watch 需要 --rev 生产版本')
  if (item.goal === 'test' && !opt.env) fail('test 需要 --env 测试环境')
  if (item.goal === 'shared' && !opt.party) fail('shared 需要 --party 接收方')
  if (opt.env !== undefined) item.env = required(opt.env, '--env')
  if (opt.rev !== undefined) item.rev = required(opt.rev, '--rev')
  if (opt.windows !== undefined) item.windows = number(opt.windows, '--windows')
  if (opt['explore-until'] !== undefined) item.exploreUntil = required(opt['explore-until'], '停止条件')
  if (opt.link !== undefined) item.evidenceUrl = required(opt.link, '原始依据链接')
  if (opt.party) item.parties = opt.party.map((p) => required(p, '--party'))
  return { work: [item] }
}

function summary(data: Snapshot, result: ReplayResult, project?: string) {
  if (project && !data.projects.some((p) => p.name === project)) fail('项目不存在，请用 projects 查看名称')
  const items = result.items.filter((i) => !project || i.project === project)
  const ids = new Set(items.map((i) => i.id))
  const timeline = result.timeline.filter((e) => ids.has(e.ref))
  const stats = { ...result.stats, projects: project ? 1 : data.projects.length }
  if (project) {
    stats.batches = items.filter((i) => i.kind === 'batch').length
    stats.authorReviews = items.filter((i) => i.review?.offer).length
    stats.work = items.length - stats.batches
    stats.visible = stats.distinct = timeline.length
    stats.duplicates = 0 // The store retains one copy per source event.
    stats.ignored = timeline.filter((e) => e.reason).length
    for (const status of Object.keys(labels) as Status[])
      stats[status] = items.filter((i) => i.status === status).length
  }
  return { asOf: result.asOf, revision: data.revision, stats, items }
}

function detailText(i: ReplayItem) {
  const review = i.review
  const offer = review?.offer
  const proof =
    review &&
    [
      '代码评审 ' + review.patch + (review.evidenceUrl ? '　' + review.evidenceUrl : ''),
      review.readAt && '最近核对平台　' + review.readAt,
      review.eligibleAt && '原端最早可执行　' + review.eligibleAt,
      review.closed && '平台已关闭',
      review.hold && '暂缓递交　' + review.hold,
      review.reviewed && '本版作者评审凭据　' + review.reviewed.evidenceUrl,
      offer && ['待你评审', offer.suggestion, offer.why, offer.change, offer.tests, offer.risk].join(' · '),
      review.votes?.length && '平台分项　' + review.votes.join('、'),
      review.open.length && '未结讨论　' + review.open.join('、'),
      review.missing.length && '待补依据　' + review.missing.join('、'),
      ...review.handled.map(
        (x) =>
          x.id +
          (x.outcome === 'changed'
            ? ' 已改　'
            : x.outcome === 'needs_decision'
              ? ' 风险仍在　'
              : ' 未采纳　') +
          x.note +
          '　' +
          x.evidenceUrl,
      ),
    ]
      .filter(Boolean)
      .join('\n  ')
  return (
    '[' +
    i.id +
    '] ' +
    i.project +
    ' · ' +
    i.title +
    ' · ' +
    i.owner +
    '\n  ' +
    i.detail +
    '\n  ' +
    i.next +
    (i.routine?.terms
      ? '\n  长期约定　' +
        [i.routine.terms.source, i.routine.terms.cadence, i.routine.terms.scope].filter(Boolean).join(' · ')
      : '') +
    (i.routine?.pause ? '\n  PMC 已暂停新派发　' + i.routine.pause.id : '') +
    (i.routine?.external
      ? '\n  原端回报　' +
        (i.routine.external.state === 'paused' ? '已暂停' : '已启用') +
        ' · ' +
        i.routine.external.at
      : '') +
    (proof ? '\n  ' + proof : '') +
    (i.coverage ? '\n  本机接续　' + i.coverage : '') +
    (i.evidenceUrl ? '\n  原始依据　' + i.evidenceUrl : '') +
    (i.overduePlan ? '\n  最早缺失的回执　' + i.overduePlan.id + ' · ' + i.overduePlan.due : '') +
    (i.nextPlan
      ? '\n  下一轮　' +
        i.nextPlan.id +
        (i.nextPlan.startAt ? ' · 约定启动 ' + i.nextPlan.startAt : '') +
        (i.nextPlan.due ? ' · 最晚回执 ' + i.nextPlan.due : ' · 未约定最晚回执')
      : '') +
    (i.taskCheck
      ? '\n  单次复查　' +
        i.taskCheck.at +
        (i.taskCheck.armed === true
          ? ' · 已登记到本机'
          : i.taskCheck.armed === false
            ? ' · 未启用自动复查'
            : '')
      : '') +
    (i.exploreUntil ? '\n  持续改进的停止条件　' + i.exploreUntil : '') +
    (i.pendingReviews
      ? '\n  待本人评审 ' + i.pendingReviews + ' 份，暂缓新增可选改动。已交办工作、线上异常和补证照常。'
      : '') +
    (i.reviewOnly && i.stopNotice ? '\n  停止验证通知　' + i.stopNotice : '') +
    (i.lastEvidenceAt ? '\n  最近依据 ' + i.lastEvidenceAt : '')
  )
}
function summaryText({ asOf, stats: s, items }: ReturnType<typeof summary>) {
  const lines = [
    '截至 ' + asOf + '　' + s.projects + ' 个项目　' + s.work + ' 件事　' + s.batches + ' 个批次',
  ]
  lines.push(
    Object.entries(labels)
      .map(([k, label]) => label + ' ' + s[k as Status])
      .join('　'),
  )
  const offers = items.filter((i) => i.review?.offer)
  if (offers.length) lines.push('', '待你评审 · ' + offers.length, ...offers.map(detailText))
  for (const status of ['risk', 'ask', 'gap', 'go'] as const) {
    const group = items.filter((i) => i.status === status && !i.review?.offer)
    if (group.length)
      lines.push(
        '',
        labels[status] + ' · ' + group.length,
        ...group.map((i) => (i.urgent ? '时限紧迫　' : '') + detailText(i)),
      )
  }
  const silent = items.filter((i) => i.silentDays)
  if (silent.length)
    lines.push('', '已接手但一周以上没有新回报 · ' + silent.length, ...silent.map(detailText))
  const plans = items.filter(
    (i) => i.kind === 'schedule' && i.status === 'done' && !i.nextPlan && !held(i.routine),
  )
  if (plans.length)
    lines.push(
      '',
      '只核对到本轮，后续安排未登记 · ' + plans.length,
      ...plans.map((i) => i.project + ' · ' + i.title + '　' + (i.lastEvidenceAt || '')),
    )
  if (!items.length) lines.push('当前范围没有事项。用 work add 登记，或用 ingest 追加已有记录。')
  return lines.join('\n')
}
function show(data: Snapshot, result: ReplayResult, id: string, historical: boolean) {
  const item = result.items.find((i) => i.id === id)
  if (!item) fail('未找到对应的事项或批次')
  const refs = new Set([id, item.parent, ...item.related])
  const events = result.timeline.filter((e) => refs.has(e.ref))
  const definition = data.work.find((w) => w.id === id)
  let link: { after: string; origin?: string; review?: string } | undefined
  let issue: string | undefined
  try {
    const dest =
      !historical &&
      bindings().find((b) => b.ref === id && b.project === item.project && b.goal === definition?.goal)
    if (dest)
      link = {
        after: dest.after,
        ...(dest.origin ? { origin: dest.origin } : {}),
        ...(dest.review ? { review: describeReview(dest.review) } : {}),
      }
  } catch {
    issue = '本机会话配置不可读，未能核实接续路径'
  }
  return { asOf: result.asOf, revision: data.revision, item, definition, events, link, issue }
}
function showText({ asOf, item, definition, events, link, issue }: ReturnType<typeof show>) {
  const lines = [
    asOf + '　' + labels[item.status],
    detailText(item),
    ...(definition && 'env' in definition ? ['  目标测试环境 ' + definition.env] : []),
    '',
    '有关记录 · ' + events.length,
  ]
  if (link)
    lines.splice(
      -2,
      0,
      '  已绑定原会话，接收起点 ' + link.after,
      ...(link.review ? ['  原评审 ' + link.review] : []),
      ...(link.origin ? ['  评审来源 ' + link.origin] : []),
    )
  if (issue) lines.splice(-2, 0, '  ' + issue)
  for (const e of events) {
    const { at, id, ref, kind, seenAt, reason, ...facts } = e
    const seen = Date.parse(at) !== Date.parse(seenAt) ? '　收到于 ' + seenAt : ''
    lines.push(at + '　' + ref + ' / ' + id + '　' + names[kind] + seen)
    if (Object.keys(facts).length) lines.push('  ' + JSON.stringify(facts))
    if (reason) lines.push('  未采信　' + reason)
  }
  return lines.join('\n')
}

async function main() {
  const { command, args, opt, path } = commandLine()
  const output = (data: unknown, text: string) => console.log(opt.json ? JSON.stringify(data) : text)
  if (command === 'help') return output({ help }, help)
  if (command === 'doctor') {
    const { checkClient, checkDsh } = await import('./sessions.mjs')
    if (args[0] === 'dsh') {
      const info = checkDsh()
      return output(info, info.message)
    }
    const info = await checkClient()
    return output(info, (info.version ? 'Codex ' + info.version + '　' : '') + info.message)
  }
  const local = resolve(path) + '.runners.json'
  if (!process.env.PMC_RUNNERS && existsSync(local)) process.env.PMC_RUNNERS = local
  const runners = Boolean(process.env.PMC_RUNNERS?.trim())
  if (command === 'claim') {
    const { claimPlan } = await import('./claim.mjs')
    const { openExistingStore } = await import('./store.mjs')
    const db = openExistingStore(path)
    try {
      const report = claimPlan(db, input(args[0], false), opt.passive)
      return output(report, JSON.stringify(report, null, 2))
    } finally {
      db.close()
    }
  }
  if (command === 'connect') {
    if (!existsSync(path)) fail('请先确认已有 PMC 工作库的路径，或先登记项目和事项')
    const { openStore } = await import('./store.mjs')
    const db = openStore(path)
    try {
      const report = connectExisting(path, db.read(), input(args[0], false), opt.passive)
      return output(report, JSON.stringify(report, null, 2))
    } finally {
      db.close()
    }
  }
  if (command === 'turn-end') {
    const { checkTurn } = await import('./turn-end.mjs')
    const report = await checkTurn(path, input(args[0], false), opt.passive)
    return output(report, JSON.stringify(report, null, 2))
  }
  if (command === 'dispatch') {
    if (!runners) fail('请先从界面连接原会话，或设置 PMC_RUNNERS 指定可用的本机执行者')
    mkdirSync(dirname(path), { recursive: true, mode: 0o700 })
    const value = args.length ? await dispatch(path, [required(args[0], 'ID')]) : await dispatch(path)
    return output(value, JSON.stringify(value, null, 2))
  }
  if (command === 'serve') {
    const port = number(opt.port ?? '4317', '--port', 65535)
    const { serve } = await import('./server.mjs')
    mkdirSync(dirname(path), { recursive: true, mode: 0o700 })
    return serve({ path, port, host: opt.host })
  }
  let payload: Payload | null
  let skipped = 0
  if (command === 'receive') {
    // Only passive import accepts a file spanning several review threads.
    // Pin the binding snapshot for the entire file, then commit once.
    const raw = opt.passive ? readReviews(args[1]) : [input(args[1], false)]
    const known = bindings()
    const events = []
    for (const record of raw) {
      const mapped = routeReview(args[0], record, opt.host || process.env.PMC_REVIEW_HOST, undefined, known)
      if (mapped) events.push(mapped.event)
      else skipped++
    }
    if (!events.length)
      return output({ ignored: true, skipped }, '未匹配可接续的评审事件，已略过 ' + skipped + ' 条')
    payload = { events }
  } else payload = writePayload(command, args, opt)
  const { openStore } = await import('./store.mjs')
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 })
  const store = openStore(path)
  if (payload) {
    let result: AppendResult
    const testing = process.env.NODE_ENV === 'test' || !!process.env.NODE_TEST_CONTEXT
    const live: LiveInput | undefined =
      runners &&
      !testing &&
      !opt.passive &&
      !('revision' in payload) &&
      Array.isArray(payload.events) &&
      payload.events.length
        ? { fresh: [] }
        : undefined
    try {
      let version: number | undefined
      if (command === 'note' && (opt['reply-to'] !== undefined || opt.rework)) {
        const data = store.read()
        const parent = data.notes.find(
          (n) =>
            n.project === opt.project && n.id === opt['reply-to'] && 'author' in n && n.author === 'user',
        )
        if (!parent) fail('请核对回复的项目和原始消息 ID')
        if (opt.rework) {
          version = data.revision
          payload.events = [acceptRework(store, data, parent, required(opt.text, '--text'))]
        }
      }
      if (live) {
        try {
          const review = liveRoute(bindings())
          live.route = review
          const projects = projectBindings()
          const run = runRoute(projects)
          const check = taskRoute(projects)
          live.route = (event, work) => check(event, work) || run(event, work) || review(event)
        } catch {
          // Record the facts first. Delivery will report the binding error.
        }
      }
      result = store.append(payload, version, live)
    } finally {
      store.close()
    }

    const receipt =
      '新增 ' + result.added + ' 条，已有 ' + result.duplicates + ' 条。当前版本 ' + result.revision
    if (live) {
      // Identities of new events are established inside the writer transaction.
      // The external process is only started once the transaction has committed.
      const refs = (payload.events as { ref: string }[]).map((e) => e.ref)
      const arrivals = live.fresh.filter((e) => e.kind === 'sample').map((e) => e.id)
      const plans = live.fresh.flatMap((e) =>
        e.kind === 'scheduled'
          ? [e.id]
          : e.kind === 'run' && !e.observed && e.result === 'failed'
            ? [e.for]
            : [],
      )
      const signals = live.fresh
        .filter((e) =>
          ['comment', 'review', 'resolved', 'ci', 'stage', 'test', 'released', 'deployed'].includes(e.kind),
        )
        .map((e) => e.id)
      const revisit = live.fresh
        .filter((e) => ['review', 'resolved', 'revision', 'ci', 'stage', 'test'].includes(e.kind))
        .map((e) => e.ref)
      try {
        const value = [
          ...(await dispatch(path, refs, signals, revisit)),
          ...(await checkIncidents(path, arrivals, plans)),
        ]
        return output({ ...result, dispatch: value }, receipt + '\n' + JSON.stringify(value, null, 2))
      } catch (error) {
        const message = error instanceof Error ? error.message : '无法联系执行者'
        process.exitCode = 1
        return output(
          { ...result, dispatch: { error: message } },
          receipt + '\n已保存记录，接续失败。' + message,
        )
      }
    }
    return skipped
      ? output({ ...result, skipped }, receipt + '。另有 ' + skipped + ' 条未匹配或不在接入范围，已略过')
      : output(result, receipt)
  }
  try {
    const data = store.read()
    if (command === 'export') return console.log(JSON.stringify(data, null, opt.json ? 0 : 2))
    if (command === 'projects') {
      const lines = data.projects.map((p) => p.name + '　[' + p.id + ']')
      return output({ revision: data.revision, projects: data.projects }, lines.join('\n') || '未登记项目。')
    }
    // Current machine bindings do not describe a historical cutoff.
    let links: ReturnType<typeof bindings> | undefined
    let chats: string[] = []
    if (!opt.at) {
      try {
        links = bindings()
        chats = conversationProjects()
      } catch {
        // The saved history remains available when the local binding file is invalid.
      }
    }
    const replayed = replay(data, opt.at ?? data.asOf, links)
    if (!opt.at) {
      try {
        taskChecks(store, data, replayed.items)
      } catch {
        for (const i of replayed.items) if (i.taskCheck && !i.taskCheck.delivery) i.taskCheck.armed = false
      }
    }
    if (links) attachCoverage(replayed.items, replayed.timeline, links, chats)
    else if (!opt.at)
      for (const item of replayed.items)
        if (item.status === 'go' && ['test', 'analysis'].includes(item.kind))
          item.coverage = '本机连接配置不可读，请核对原会话'
    if (command === 'show') {
      const row = show(data, replayed, args[0], !!opt.at)
      return output(row, showText(row))
    }
    const row = summary(data, replayed, opt.project)
    if (command === 'routines') {
      const entries = routines({ ...replayed, items: row.items })
      const current = entries.filter((e) => !e.finished)
      const paused = current.filter((e) => e.paused).length
      const lines = [
        '长期委托 ' +
          current.length +
          ' 项　其中暂停 ' +
          paused +
          ' 项　已结束 ' +
          (entries.length - current.length) +
          ' 项',
      ]
      for (const e of current) {
        lines.push(
          '',
          detailText(e.item),
          '  近 7 天　' +
            (e.item.kind === 'schedule' ? e.rounds + ' 轮回执 · ' : '') +
            (e.production || '未登记产出'),
        )
      }
      // Keep the cross-project query independent of the lifetime of each
      // schedule. The full trail, outputs and retries are in show <id>.
      const brief = entries.map(({ item: { trail, related, ...item }, recent, outputs, ...entry }) => ({
        item,
        ...entry,
        outputCount: outputs.length,
      }))
      return output(
        { asOf: row.asOf, revision: row.revision, current: current.length, paused, entries: brief },
        lines.join('\n'),
      )
    }
    output(row, summaryText(row))
  } finally {
    store.close()
  }
}

main().catch((error: unknown) => {
  const message = error instanceof Error ? error.message : '无法完成操作'
  console.error(process.argv.slice(2).includes('--json') ? JSON.stringify({ error: message }) : message)
  process.exitCode = 1
})
