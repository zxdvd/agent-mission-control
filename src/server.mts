import {
  checkDueTasks,
  delegateTask,
  feedbackTarget,
  notifyDecision,
  sendNote,
  taskChecks,
} from './conversation.mjs'
import { candidates, latestTurn, checkClient, checkDsh } from './sessions.mjs'
import {
  bindings,
  changeLink,
  describeReview,
  isObserver,
  loadLinks,
  projectBindings,
  type LinkUpdate,
} from './link.mjs'
import { Hono } from 'hono'
import { deleteCookie, getSignedCookie, setSignedCookie } from 'hono/cookie'
import { createAdaptorServer } from '@hono/node-server'
import { createHash, randomUUID, timingSafeEqual } from 'node:crypto'
import { isIP } from 'node:net'
import { compress } from 'hono/compress'
import { bodyLimit } from 'hono/body-limit'
import { readFileSync, existsSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { join, resolve } from 'node:path'
import { openStore, RevisionConflict, type Note, type Snapshot } from './store.mjs'
import { deploymentFor, names, labels, replay } from './engine.mjs'
import { dispatch, liveRoute, routeReview, SourceMismatch } from './dispatch.mjs'
import { attachCoverage } from './coverage.mjs'
import { notifyStop } from './stop.mjs'
import { longTerm } from './routines.mjs'

const root = fileURLToPath(new URL('./dist/', import.meta.url))
const mime: Record<string, string> = {
  js: 'text/javascript',
  css: 'text/css',
  svg: 'image/svg+xml',
  woff2: 'font/woff2',
  html: 'text/html',
}
// A tiny read of the revision is sufficient between changes, provided no
// deadline, delayed receipt, or stale-work boundary passed.
function nextBoundary(data: Snapshot, items: ReturnType<typeof replay>['items']) {
  const now = Date.parse(data.asOf),
    day = 86400000
  let next = now + day
  const at = (t: number) => {
    if (t > now && t < next) next = t
  }
  for (const b of data.batches) at(Date.parse(b.closeAt))
  for (const e of data.events) {
    at(Date.parse(e.seenAt || e.at))
    if (e.kind === 'scheduled') {
      if (e.startAt) at(Date.parse(e.startAt))
      if (e.due) at(Date.parse(e.due))
    }
    if (e.kind === 'listening' && e.checkAt) at(Date.parse(e.checkAt))
    if (e.kind === 'review' && e.signal === 'evidence' && e.eligibleAt) at(Date.parse(e.eligibleAt))
    if ((e.kind === 'question' || e.kind === 'approve') && e.until) at(Date.parse(e.until))
  }
  for (const i of items)
    if (i.status === 'active' && i.lastEvidenceAt)
      at(Date.parse(i.lastEvidenceAt) + (i.silentDays ? i.silentDays + 1 : 7) * day)
  return next
}
function configKey() {
  if (!process.env.PMC_RUNNERS) return ''
  try {
    return createHash('sha256').update(readFileSync(process.env.PMC_RUNNERS)).digest('hex')
  } catch {
    return 'unavailable'
  }
}
function accessToken() {
  const token = process.env.PMC_WEB_TOKEN?.trim()
  if (token === '') throw Error('PMC_WEB_TOKEN 不能是空值')
  return token
}
const cookie = 'pmc_desk'
function matchesToken(value: unknown, token: string) {
  if (typeof value !== 'string') return false
  const expected = Buffer.from(token)
  const supplied = Buffer.from(value)
  return expected.length === supplied.length && timingSafeEqual(expected, supplied)
}
export function createApp(path: string) {
  const token = accessToken()
  const store = openStore(path)
  const app = new Hono()
  app.use('*', async (c, next) => {
    const host = c.req.header('Host') || ''
    const origin = c.req.header('Origin')
    const allowed = token
      ? /^(?:[a-z0-9._-]+|\[[0-9a-f:]+\])(:\d{1,5})?$/i
      : /^(localhost|127\.0\.0\.1|\[::1\])(:\d{1,5})?$/
    if (!allowed.test(host) || (origin && origin !== 'http://' + host && origin !== 'https://' + host))
      return c.text('请从工作台所在地址访问', 403)
    // A local CLI can attach the first set of threads while the desk is open.
    if (!process.env.PMC_RUNNERS && path !== ':memory:' && existsSync(resolve(path) + '.runners.json'))
      process.env.PMC_RUNNERS = resolve(path) + '.runners.json'
    await next()
    c.header('Cache-Control', 'no-store')
    c.header('X-Content-Type-Options', 'nosniff')
    c.header('Referrer-Policy', 'no-referrer')
    c.header(
      'Content-Security-Policy',
      "default-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'",
    )
  })
  app.use('*', bodyLimit({ maxSize: 4 * 1024 * 1024 }))
  // Only the static sign-in screen and the separately authenticated review
  // callbacks are public. The same check covers exports and both local and LAN clients.
  if (token) {
    app.post('/api/login', async (c) => {
      if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台登录' }, 403)
      const body = await c.req.json<{ token?: unknown }>()
      if (!matchesToken(body?.token, token)) return c.json({ error: '访问令牌不正确，请检查后重试。' }, 401)
      await setSignedCookie(c, cookie, 'desk:' + c.req.header('Host'), token, {
        path: '/api',
        sameSite: 'Strict',
        httpOnly: true,
        secure: c.req.header('Origin')?.startsWith('https://') ?? false,
        maxAge: 365 * 24 * 3600,
      })
      return c.json({ ok: true })
    })
    app.use('/api/*', async (c, next) => {
      const auth = c.req.header('Authorization')
      const valid = auth
        ? matchesToken(auth, 'Bearer ' + token)
        : (await getSignedCookie(c, token, cookie)) === 'desk:' + c.req.header('Host')
      if (!valid) return c.json({ error: '请用工作台访问令牌登录' }, 401)
      await next()
    })
    app.post('/api/logout', (c) => {
      if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台退出' }, 403)
      deleteCookie(c, cookie, { path: '/api' })
      return c.json({ ok: true })
    })
  }
  let checkpoint: { revision: number; config: string; sync: string; from: number; until: number } | undefined
  app.use('/api/state', compress())
  app.get('/api/state', (c) => {
    const now = Date.now(),
      config = configKey()
    const current =
      checkpoint &&
      checkpoint.config === config &&
      checkpoint.revision === store.version() &&
      now >= checkpoint.from &&
      now < checkpoint.until
        ? checkpoint
        : undefined
    if (current && current.sync === c.req.query('sync'))
      return c.json({ same: true, asOf: new Date(now).toISOString() })
    const data = store.read()
    let inputs: ReturnType<typeof bindings> = []
    let issue = ''
    try {
      inputs = bindings()
    } catch {
      issue = '事项会话配置不可读，已保留原记录'
    }
    const { items, stats, timeline, asOf } = replay(data, undefined, inputs)
    if (!current || current.revision !== data.revision || Date.parse(asOf) >= current.until) {
      checkpoint = {
        revision: data.revision,
        config,
        sync: randomUUID(),
        from: Date.parse(asOf),
        until: nextBoundary(data, items),
      }
    }
    let projects: ReturnType<typeof projectBindings> = []
    let linked: string[] = [],
      chats: string[] = []
    const dsh = { projects: [] as string[], items: [] as string[], ready: checkDsh().executable }
    const signals: Record<string, string> = Object.create(null)
    const reviews: Record<string, string> = Object.create(null)
    try {
      for (const b of inputs) {
        const work = data.work.find((w) => w.id === b.ref)
        if (!work || work.project !== b.project || work.goal !== b.goal) {
          issue = '部分连接与工作库不匹配，请核对本机配置'
          continue
        }
        linked.push(b.ref)
        if (b.session.startsWith('session-')) dsh.items.push(b.ref)
        if (b.review) reviews[b.ref] = describeReview(b.review)
        const item = items.find((i) => i.id === b.ref)
        const match = timeline.findLast(
          (e) =>
            !e.reason &&
            (isObserver(b.goal)
              ? Date.parse(e.at) > Date.parse(b.after) &&
                ((item && deploymentFor(e, item)) || (e.kind === 'sample' && e.ref === b.ref))
              : Date.parse(e.at) >= Date.parse(b.after) &&
                e.ref === b.ref &&
                'origin' in e &&
                e.origin === b.origin),
        )
        if (match) signals[b.ref] = match.seenAt
      }
    } catch {
      issue = '事项会话配置不可读，已保留原记录'
    }
    try {
      projects = projectBindings()
      chats = projects.map((b) => b.project)
      dsh.projects = projects.filter((b) => b.session.startsWith('session-')).map((b) => b.project)
      taskChecks(store, data, items)
    } catch {
      issue = '项目会话配置不可读，已保留原记录'
    }
    attachCoverage(items, timeline, inputs, chats)
    const feedback: Record<string, 'item' | 'project'> = Object.create(null)
    for (const item of items) {
      const target = feedbackTarget(item, inputs, projects)
      if (target) feedback[item.id] = 'ref' in target ? 'item' : 'project'
    }
    return c.json({
      asOf,
      sync: checkpoint!.sync,
      requiresToken: !!token,
      revision: data.revision,
      projects: data.projects,
      notes: data.notes,
      feedback,
      items,
      stats: { ...stats, projects: data.projects.length },
      timeline,
      labels,
      names,
      linked,
      chats,
      dsh,
      signals,
      reviews,
      issue,
      batches: data.batches,
    })
  })
  app.get('/api/links', (c) => {
    try {
      return c.json(loadLinks(path))
    } catch {
      return c.json({ error: '请先核对本机的会话配置文件' }, 400)
    }
  })
  app.post('/api/client', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    if (c.req.query('runner') === 'dsh') return c.json(checkDsh())
    return c.json(await checkClient())
  })
  app.post('/api/sessions', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    const { cwd } = await c.req.json<{ cwd: string }>()
    try {
      return c.json({ candidates: await candidates(cwd) })
    } catch (e) {
      return c.json({ error: e instanceof Error ? e.message : '请手动输入会话 ID' }, 400)
    }
  })
  // An optional read-only cross-check. Never turn an unrelated completed
  // turn into a work receipt, and never accept a raw thread ID from the page.
  app.post('/api/turn', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    const { ref, project } = await c.req.json<{ ref?: string; project?: string }>()
    try {
      const data = store.read()
      const item = ref ? data.work.find((w) => w.id === ref) : undefined
      const binding = ref
        ? bindings().find((b) => b.ref === ref && b.project === item?.project && b.goal === item?.goal)
        : data.projects.some((p) => p.name === project) &&
          projectBindings().find((b) => b.project === project)
      if (!binding) return c.json({ error: '请先连接该会话' }, 404)
      if (binding.session.startsWith('session-'))
        return c.json({ error: '请在 DSH 原会话中核对最近一轮。' }, 400)
      return c.json({ turn: await latestTurn(binding.session) })
    } catch (e) {
      return c.json({ error: e instanceof Error ? e.message : '请到原会话核对' }, 400)
    }
  })
  app.post('/api/links', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    const body = await c.req.json<LinkUpdate>()
    try {
      return c.json(changeLink(path, store.read(), body))
    } catch (e) {
      return c.json(
        { error: e instanceof Error ? e.message : '无法更新绑定' },
        e instanceof RevisionConflict ? 409 : 400,
      )
    }
  })
  app.post('/api/note', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    const { note, revision, send, sync } = await c.req.json<{
      send?: boolean
      sync?: string
      note: Note
      revision: number
    }>()
    if (
      !Number.isInteger(revision) ||
      typeof note?.id !== 'string' ||
      !note.id ||
      typeof note.text !== 'string' ||
      !note.text.trim() ||
      note.text.length > 8000 ||
      typeof note.project !== 'string' ||
      !note.project.trim() ||
      (note.ref !== undefined && (typeof note.ref !== 'string' || !note.ref.trim()))
    )
      return c.json({ error: '请检查项目与内容，最多 8000 字' }, 400)
    try {
      // Replacing a local binding does not change the database revision.
      if (
        note.ref !== undefined &&
        send === true &&
        (!checkpoint || sync !== checkpoint.sync || checkpoint.config !== configKey())
      )
        throw new RevisionConflict()
      return c.json(await sendNote(store, note, revision, path, send === true))
    } catch (e) {
      return c.json(
        { error: e instanceof Error ? e.message : '无法保存消息' },
        e instanceof RevisionConflict ? 409 : 400,
      )
    }
  })
  app.post('/api/delegate', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    const { ref, revision } = await c.req.json<{ ref: string; revision: number }>()
    try {
      return c.json(await delegateTask(store, ref, revision, path))
    } catch (e) {
      return c.json(
        { error: e instanceof Error ? e.message : '请核对项目会话' },
        e instanceof RevisionConflict ? 409 : 400,
      )
    }
  })
  app.get('/api/export', (c) => {
    c.header('Content-Disposition', 'attachment; filename="pmc-export.json"')
    return c.json(store.read())
  })
  app.post('/api/write', async (c) => {
    if (c.req.header('X-PMC') !== 'desk') return c.json({ error: '请从工作台操作' }, 403)
    const body = await c.req.json<{
      revision: number
      changes: { events?: import('./engine.mjs').EngineEvent[] }
      interactive?: boolean
      notify?: boolean
    }>()
    if (!Number.isInteger(body?.revision) || !body.changes)
      return c.json({ error: '缺少待保存内容或版本' }, 400)
    if (body.interactive && body.changes.events?.length) {
      const current = store.read()
      if (body.revision !== current.revision)
        return c.json({ error: '工作台状态已变化，请刷新后再操作' }, 409)
      let inputs: ReturnType<typeof bindings> = []
      if (
        body.changes.events.some(
          (e) => e.kind === 'answer' && current.work.some((w) => w.id === e.ref && w.goal === 'test'),
        )
      ) {
        try {
          inputs = bindings()
        } catch {
          return c.json({ error: '无法核对当前评审来源，请先检查会话连接' }, 409)
        }
      }
      const before = replay(current, undefined, inputs)
      for (const e of body.changes.events) {
        e.at = current.asOf
        const existing = before.items.find((i) => i.id === e.ref)
        if (e.kind === 'routine') {
          if (existing?.stopKind || (existing?.kind === 'task' && existing.status === 'done'))
            return c.json({ error: '本项已结束或正在停止，请查看最新记录' }, 409)
          if (e.action !== 'describe' && (!existing || !longTerm(existing)))
            return c.json({ error: '没有对应的长期委托' }, 409)
          if (
            (e.action === 'resume' && existing?.routine?.pause?.id !== e.for) ||
            (e.action === 'pause' && existing?.routine?.pause)
          )
            return c.json({ error: '暂停状态已变化，请重新核对' }, 409)
        }
        if (e.kind === 'stop') {
          if (!existing || existing.stopKind || existing.kind === 'batch' || existing.kind === 'background')
            return c.json({ error: '本项已经停止或不可操作，请核对当前状态' }, 409)
          if (e.for && existing.nextPlan?.id !== e.for)
            return c.json({ error: '原计划已变化，未停止下一轮。请重新核对。' }, 409)
          if (e.scope === 'verification' && (existing.reviewOnly || existing.kind !== 'test'))
            return c.json({ error: '原委托已变化，请核对当前范围' }, 409)
        }
        if (e.kind === 'scheduled' && Date.parse(e.startAt ?? e.due ?? '') <= Date.parse(current.asOf))
          return c.json({ error: '请选择未来的启动或最晚回执时间' }, 400)
        if (['answer', 'approve', 'decline'].includes(e.kind) && existing?.status !== 'ask')
          return c.json({ error: '原问题已过期或已有结果，请检查最新状态' }, 409)
        if (
          e.kind === 'answer' &&
          before.timeline.findLast((t) => t.ref === e.ref && t.kind === 'question' && !t.reason)?.id !== e.for
        )
          return c.json({ error: '问题已变化，请核对最新决定' }, 409)
      }
    }
    try {
      const saved = store.append(body.changes, body.revision)
      const answer = body.changes.events?.[0]
      if (
        body.interactive &&
        body.notify &&
        body.changes.events?.length === 1 &&
        answer?.kind === 'stop' &&
        saved.added
      ) {
        try {
          const stopNotice = await notifyStop(path, store, answer.ref, answer.id)
          return c.json({ ...saved, stopNotice })
        } catch {
          return c.json({ ...saved, warning: '叫停已保存，通知未确认。请核对原会话。' }, 202)
        }
      }
      if (
        body.interactive &&
        body.notify &&
        body.changes.events?.length === 1 &&
        answer?.kind === 'answer' &&
        saved.added
      ) {
        try {
          const notices = await notifyDecision(store, answer.ref, answer.id, path)
          return c.json({ ...saved, notices })
        } catch {
          return c.json({ ...saved, warning: '决定已保存，请核对各方投递结果' }, 202)
        }
      }
      return c.json(saved)
    } catch (e) {
      if (e instanceof RevisionConflict) return c.json({ error: e.message }, 409)
      return c.json({ error: e instanceof Error ? e.message : '写入失败' }, 400)
    }
  })
  // A trusted existing relay can post one event here. Native MR/CR text does
  // not enter the database or the Codex queue. No workspaces are scanned.
  app.post('/hooks/:source/:ref?', async (c) => {
    const { source, ref } = c.req.param()
    if (!['gitlab', 'gerrit'].includes(source)) return c.json({ error: '未知来源' }, 404)
    const token = process.env.PMC_HOOK_TOKEN
    if (!token || token !== (c.req.header('X-Gitlab-Token') || c.req.header('X-PMC-Token')))
      return c.json({ error: '未配置接收或令牌不匹配' }, 403)
    const data = await c.req.json()
    const configured = bindings()
    let input
    try {
      input = routeReview(source, data, process.env.PMC_REVIEW_HOST, ref, configured)
    } catch (e) {
      if (e instanceof SourceMismatch) return c.json({ error: e.message }, 409)
      throw e
    }
    if (!input) return c.json({ ignored: true })
    const { event, matched } = input
    const saved = store.append({ events: [event] }, undefined, { fresh: [], route: liveRoute(configured) })
    if (!matched) return c.json(saved)
    try {
      return c.json({
        ...saved,
        ref: event.ref,
        dispatch: await dispatch(path, [event.ref], saved.added ? [event.id] : []),
      })
    } catch {
      return c.json({ ...saved, warning: '评审动态已记录，投递状态请查原会话' }, 202)
    }
  })
  app.get('*', (c) => {
    const file = c.req.path === '/' ? 'index.html' : c.req.path.slice(1)
    if (file !== 'index.html' && !/^assets\/[\w-]+\.(js|css|svg|woff2)$/.test(file)) return c.notFound()
    const dest = join(root, file)
    if (!existsSync(dest)) return c.text('缺少桌面资源，请使用构建好的运行包或执行 npm run build', 404)
    const type = mime[file.split('.').pop()!]
    return new Response(new Uint8Array(readFileSync(dest)), {
      headers: { 'content-type': type + (type === 'text/html' ? '; charset=utf-8' : '') },
    })
  })
  app.onError((_err, c) => c.json({ error: '请求格式或内容不适用，请检查项目和来源记录' }, 400))
  return { app, close: () => store.close(), sweep: () => checkDueTasks(store, path), version: store.version }
}
export function serve({
  path,
  port,
  host = process.env.PMC_HOST ?? '127.0.0.1',
}: {
  path: string
  port: number
  host?: string
}) {
  if (host === 'localhost') host = '127.0.0.1'
  if (!isIP(host)) throw Error('请用 --host 或 PMC_HOST 指定监听 IP 地址')
  if (host !== '127.0.0.1' && host !== '::1' && !accessToken())
    throw Error('对其他设备开放工作台前，请先设置 PMC_WEB_TOKEN')
  const { app, close, sweep, version } = createApp(path)
  const server = createAdaptorServer({ fetch: app.fetch, hostname: host })
  // Check one integer while idle. Only a new database revision or a due
  // check requires reading the log. Restart picks up any elapsed checks.
  let pending: { revision: number; next: number } | undefined
  let timer: NodeJS.Timeout | undefined
  let checking = false
  let reported = false
  async function tick() {
    checking = true
    try {
      if (!pending || pending.revision !== version() || pending.next <= Date.now()) {
        if (!process.env.PMC_RUNNERS && existsSync(resolve(path) + '.runners.json'))
          process.env.PMC_RUNNERS = resolve(path) + '.runners.json'
        pending = await sweep()
        reported = false
      }
    } catch {
      if (!reported) console.error('单次复查未能完成，请核对项目主会话和工作库')
      reported = true
      pending = undefined
    } finally {
      checking = false
      if (server.listening)
        timer = setTimeout(
          tick,
          Math.max(50, Math.min(10000, (pending?.next ?? Infinity) - Date.now())),
        ).unref()
      else close()
    }
  }
  server.on('close', () => {
    clearTimeout(timer)
    if (!checking) close()
  })
  server.on('error', (err: NodeJS.ErrnoException) => {
    console.error(
      err.code === 'EADDRINUSE'
        ? '端口已占用，请改用 --port 指定其他端口'
        : '工作台启动失败，请检查地址及端口',
    )
    close()
    process.exitCode = 1
  })
  server.listen(port, host, () => {
    const bound = server.address()
    const address = isIP(host) === 6 ? '[' + host + ']' : host
    console.log('PMC  http://' + address + ':' + (bound && typeof bound !== 'string' ? bound.port : port))
    void tick()
  })
  return server
}
