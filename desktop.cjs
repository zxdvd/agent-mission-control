// Package-level smoke test. Always use a fresh home and a disposable local DB.
const { chromium } = require('playwright')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const { randomUUID } = require('node:crypto')
const { execFileSync, spawn } = require('node:child_process')
const path = require('node:path')
const os = require('node:os')
const net = require('node:net')
const { once } = require('node:events')
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'pmc-accept-'))
const app = path.join(dir, 'app')
const shot = process.env.PMC_SCREENSHOTS || path.join(__dirname, 'tmp', 'screens')
fs.mkdirSync(shot, { recursive: true })
fs.cpSync(process.argv[2] || path.join(__dirname, 'release'), app, { recursive: true })
const db = path.join(dir, 'test.sqlite')
const bin = path.join(dir, 'fake-codex.mjs')
const log = path.join(dir, 'queue.jsonl')
const sessionId = '00000000-0000-4000-8000-000000000015'
fs.writeFileSync(
  bin,
  `#!${process.execPath}
import {appendFileSync} from 'node:fs'
import {createInterface} from 'node:readline'
if(process.argv[2]==='queue' && process.argv[3]==='--help'){
  console.log('--thread --message --resume')
}else if(process.argv[2]==='app-server' && process.argv[3]==='daemon' && process.argv[4]==='version'){
  console.log(JSON.stringify({status:'running',cliVersion:'0.172.0-alpha.2'}))
}else if(process.argv[2]==='app-server'){
  for await(const line of createInterface({input:process.stdin})){
    const msg=JSON.parse(line)
    if(msg.id===1)console.log(JSON.stringify({id:1,result:{}}))
    if(msg.id===2&&msg.method==='thread/turns/list'){
      console.log(JSON.stringify({id:2,result:{data:[{itemsView:'notLoaded',items:[],status:'completed',completedAt:Math.floor(Date.now()/1000)}]}}))
    }else if(msg.id===2)console.log(JSON.stringify({id:2,result:{data:[{id:'${sessionId}',cwd:msg.params.cwd,source:'cli',name:'Atlas · 本周交付',status:{type:'idle'},updatedAt:Math.floor(Date.now()/1000),preview:'never expose this'}]}}))
  }
}else appendFileSync(${JSON.stringify(log)},JSON.stringify(process.argv.slice(2))+'\\n')
`,
  { mode: 0o700 },
)
const calls = () =>
  fs.existsSync(log)
    ? fs
        .readFileSync(log, 'utf8')
        .trim()
        .split('\n')
        .map((line) => JSON.parse(line))
    : []
const env = {
  HOME: dir,
  PATH: path.dirname(process.execPath),
  PMC_DB: db,
  PMC_CODEX_BIN: bin,
  LANG: 'C.UTF-8',
}
const cli = (...args) =>
  execFileSync(process.execPath, ['pmc.mjs', ...args], { env, cwd: app, encoding: 'utf8' })
const add = (data) =>
  execFileSync(process.execPath, ['pmc.mjs', 'ingest', '-'], {
    env,
    cwd: app,
    input: JSON.stringify(data),
    encoding: 'utf8',
  })
const port = async () => {
  const temp = net.createServer()
  temp.listen(0, '127.0.0.1')
  await once(temp, 'listening')
  const val = temp.address().port
  temp.close()
  await once(temp, 'close')
  return val
}
const output = () => JSON.parse(cli('export'))
async function boot(originalPort) {
  const p = originalPort || (await port())
  const srv = spawn(process.execPath, ['pmc.mjs', 'serve', '--port', String(p)], {
    env,
    cwd: app,
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  srv.stderr.on('data', (x) => process.stderr.write(x))
  await new Promise((resolve, reject) => {
    const timeout = setTimeout(() => {
      srv.kill()
      reject(new Error('Startup timeout'))
    }, 8000)
    srv.stdout.on('data', (buf) => {
      if (String(buf).includes('127.0.0.1:')) {
        clearTimeout(timeout)
        resolve()
      }
    })
    srv.once('exit', () => {
      clearTimeout(timeout)
      reject(new Error('Server exited'))
    })
  })
  return { srv, url: 'http://127.0.0.1:' + p }
}
;(async () => {
  let session,
    b,
    plannedOutage = false
  const errors = [],
    outside = []
  const stop = async () => {
    if (session?.srv?.exitCode === null && !session.srv.killed) {
      session.srv.kill()
      await once(session.srv, 'exit')
    }
  }
  try {
    assert.equal(fs.existsSync(path.join(app, 'node_modules')), false)
    assert.equal(fs.existsSync(path.join(app, 'src')), false)
    session = await boot()
    b = await chromium.launch({
      executablePath: process.env.BROWSER_PATH || '/usr/bin/chromium',
      headless: true,
      args: [
        '--no-sandbox',
        '--disable-dev-shm-usage',
        '--no-proxy-server',
        '--host-resolver-rules=MAP pmc.example.invalid 127.0.0.1',
      ],
    })
    const page = async (width, height, lan = false) => {
      const origin = lan ? session.url.replace('127.0.0.1', 'pmc.example.invalid') : session.url
      const ctx = await b.newContext({ viewport: { width, height }, timezoneId: 'Asia/Shanghai' })
      const pg = await ctx.newPage()
      pg.setDefaultTimeout(4600)
      pg.on('pageerror', (e) => errors.push(e.message))
      pg.on('console', (c) => {
        if (plannedOutage && c.text().includes('net::ERR_CONNECTION_REFUSED')) return
        if (lan && c.text().includes('401') && /\/api\/(state|login|export)\b/.test(c.location().url)) return
        if (c.type() === 'error' && !c.text().includes('409')) errors.push(c.text())
      })
      pg.on('request', (r) => {
        if (lan && r.url().includes(env.PMC_WEB_TOKEN)) errors.push('访问令牌出现在 URL 中')
        if (!r.url().startsWith(origin + '/') && !r.url().startsWith('data:'))
          outside.push(new URL(r.url()).origin)
      })
      await pg.goto(origin)
      await (lan ? pg.getByLabel('访问令牌') : pg.locator('.shell')).waitFor()
      return pg
    }
    const a = await page(1440, 913),
      c = await page(1230, 780)
    const hit = (p, name) => p.getByRole('button', { name, exact: true }).first().click()
    const snap = (p, file) => p.screenshot({ path: path.join(shot, file + '.png'), animations: 'disabled' })
    const ready = async (p) => p.locator('dialog').waitFor({ state: 'hidden' })
    const find = async (p, t) => p.getByText(t, { exact: false }).first().waitFor()
    const inboxDesk = (p) => p.locator('main.inbox')
    const inboxRows = (p) => inboxDesk(p).locator('.project-row')
    const openRequest = async (p, title) => {
      await inboxRows(p).filter({ hasText: title }).click()
      await p.locator('.info h2').filter({ hasText: title }).waitFor()
    }
    const backToInbox = async (p) => {
      await p.locator('.item-action').waitFor({ state: 'detached' })
      await hit(p, '返回')
      await inboxDesk(p).waitFor()
    }
    const openInbox = async (p) => {
      await p.locator('.main-link').click()
      await inboxDesk(p).waitFor()
      assert.equal(await p.locator('dialog[open]').count(), 0)
    }
    const project = (p, name) => p.locator('.project-link').filter({ hasText: name }).first().click()
    const item = async (p, title) => {
      // The document load event can precede React startup after reload.
      await p.locator('.search-link').waitFor()
      await p.keyboard.press('Control+k')
      await p.fill('.query', title)
      await p.locator('.hit').filter({ hasText: title }).first().click()
      await p.locator('.info h2').filter({ hasText: title }).waitFor()
    }
    await snap(a, 'empty')
    await hit(a, '新建项目')
    await a.fill('dialog [name="project"]', 'Atlas')
    await hit(a, '建立项目')
    await ready(a)
    await hit(a, '登记工作')
    await a.fill('[name="title"]', '研发周报增量查询')
    await a.fill('[name="owner"]', '周报 Agent')
    await a.fill('[name="id"]', 'report')
    await a.selectOption('[name="goal"]', 'test')
    await a.fill('[name="env"]', 'staging2')
    await hit(a, '登记事项')
    await ready(a)
    assert.equal(output().work[0].goal, 'test')
    await c.reload()
    await project(c, 'Atlas')
    await find(c, '研发周报增量查询')
    await hit(c, '登记工作')
    await c.fill('[name="title"]', '核对增量查询的旧记录')
    await c.fill('[name="id"]', 'second')
    await hit(a, '项目')
    await a.fill('.composer textarea', '纳入增量核对，要在 staging2 实测。')
    await hit(a, '保存笔记')
    await find(a, '纳入增量核对，要在 staging2 实测。')
    await hit(c, '登记事项')
    await find(c, '工作台状态已变化')
    assert.equal(await c.inputValue('dialog [name="title"]'), '核对增量查询的旧记录')
    await c.locator('.failure button').click()
    await hit(c, '登记事项')
    await ready(c)
    await hit(c, '项目')
    await find(c, '纳入增量核对，要在 staging2 实测。')
    await c.fill('.composer textarea', '手边没写完的草稿')
    await openInbox(c)
    assert.equal(await inboxRows(c).count(), 0)
    await project(c, 'Atlas')
    assert.equal(await c.inputValue('.composer textarea'), '手边没写完的草稿')
    const tm = (n) => new Date(Date.now() - 86400000 + n * 60000).toISOString()
    const event = (id, ref, kind, n, x = {}) => ({ id, ref, kind, at: tm(n), ...x })
    const row = (id, project, goal, title, owner, extra = {}) => ({
      id,
      title,
      project,
      goal,
      owner,
      ...extra,
    })
    const lc = 'Atlas',
      po = 'Harbor 性能',
      qa = '工程质量',
      bu = 'Orbit Chat',
      cliP = 'Orbit CLI',
      ai = '模型治理'
    const work = [
      row('buddy', bu, 'shared', '下一轮试点开放到哪个组？', '试点负责人', { parties: ['试点负责人'] }),
      row('alert', po, 'schedule', '夜间 P99 采样', 'DSH · 原计划'),
      row('alert2', po, 'watch', '慢请求现场留样', '现场分析 Agent', { rev: 'p2', windows: 2 }),
      row('cli2', cliP, 'task', 'Linux 安装升级和回退验证', '原发版会话'),
      row('quality', qa, 'analysis', '核对回退报告中的一条新评论', '质量负责人'),
      row('model', ai, 'follow', '按有效交付重算单件成本', '成本核算 Agent'),
      row('stable', lc, 'watch', '低频运行服务的 503 观察', '线上观察 Agent', { rev: 'p2', windows: 2 }),
      row('night', lc, 'schedule', '部署回执例行核查', '原 DSH 任务'),
      row('deprecated', lc, 'analysis', '已停用的旧入口', '原评审会话'),
    ]
    const ci = 'r52'
    const sample = {
      env: 'production',
      requests: 0,
      complete: true,
      result: 'ok',
      window: 'first',
      rev: 'p2',
    }
    const events = [
      event('q', 'buddy', 'question', 1, {
        until: new Date(Date.now() + 3600000).toISOString(),
        fallback: '维持当前试点范围',
        note: '只做双人内测，还是邀请第二组？',
      }),
      event('s', 'alert', 'scheduled', 1, { due: tm(42) }),
      event('l', 'alert2', 'listening', 1),
      event('s1', 'alert2', 'sample', 4, sample),
      event('r', 'cli2', 'started', 1, { note: '已拿到新包，正在核对用户配置能否完整回退。' }),
      event('mr', 'quality', 'comment', 1, { note: '请核对是否在目标环境实际回退。' }),
      event('cost', 'model', 'result', 1, { note: '验收清单已重核，单件成本改为 20 元。' }),
      event('listen', 'stable', 'listening', 1),
      event('win', 'stable', 'sample', 1, { ...sample, requests: 23 }),
      event('win2', 'stable', 'sample', 2, { ...sample, window: 'second' }),
      event('t', 'night', 'scheduled', 1, { due: tm(15) }),
      event('done', 'night', 'run', 11, { for: 't', result: 'ok' }),
      event('old', 'deprecated', 'stop', 1, { note: '入口已下线，停止该评审' }),
      event('ack', 'deprecated', 'stopped', 2, { for: 'old' }),
      event('late', 'deprecated', 'comment', 3, { note: '旧评审的迟到消息' }),
      event('note', 'report', 'comment', 2, { note: '新评论要求对照全量结果。' }),
      event('solved', 'report', 'resolved', 4, { for: 'note' }),
      event('rev', 'report', 'revision', 6, { rev: ci }),
      event('ci', 'report', 'ci', 8, { rev: ci, result: 'ok' }),
      event('stage', 'report', 'stage', 9, {
        rev: ci,
        result: 'ok',
        env: 'staging2',
        evidenceUrl: 'https://ci.example.invalid/build/52',
      }),
    ]
    // Keep the same 148 names as the replay. All progress here is synthetic.
    const fixtures = JSON.parse(fs.readFileSync(path.join(__dirname, 'sample.json'), 'utf8')).work
    const progress = {
      lc03: '已定位到两个同名制品，正比对来源仓库和构建号。',
      lc04: '已取到网关请求编号，正在和后端日志逐条对齐。',
      lc10: '正在检查超时后再试一次会不会产生重复写入。',
      lc11: '正用跨周需求核对父项与子项的工时合计。',
      lc16: '已分开统计缓存命中时的查询，正采集高峰期对照。',
      lc17: '正在复核跨项目拆分的计量口径。',
      lc24: '已拿到首批试点记录，正在核对次周是否仍在使用。',
      lc25: '按失败原因归类后，正在排除已重新提审的记录。',
    }
    for (const name of [lc, po, qa, bu, cliP, ai]) {
      const group = fixtures
        .filter((it) => it.project === name)
        .sort(
          (a, b) =>
            Number(/增量查询|未合评审|低频运行服务|旧项目历史/.test(b.title)) -
            Number(/增量查询|未合评审|低频运行服务|旧项目历史/.test(a.title)),
        )
      const skip = work.filter((it) => it.project === name).length + (name === lc ? 2 : 0)
      for (const [i, t] of group.slice(skip).entries()) {
        const goal = i % 6 < 2 ? 'task' : 'follow'
        work.push({ ...t, goal })
        const kind = i % 6 < 2 ? 'started' : i % 6 === 2 ? 'listening' : 'result'
        const at = new Date(Date.now() - (i + 4) * 8 * 3600000).toISOString()
        const note =
          kind === 'started'
            ? progress[t.id] || '正在核对「' + t.title + '」的原始记录。'
            : kind === 'result'
              ? '本轮核对已有结果，沿用约定的范围。'
              : undefined
        events.push({ ref: t.id, id: 'evt-' + t.id, kind, at, note })
      }
    }
    add({ work, events })
    add({ events })
    assert.equal(output().work.length, 148)
    assert.equal(output().events.length, events.length)
    await a.reload()
    await openInbox(a)
    assert.equal(await inboxRows(a).count(), 1)
    assert.match(await inboxRows(a).innerText(), /维持当前试点范围/)
    assert.equal(await a.locator('.project-link').count(), 6)
    await project(a, po)
    await a.locator('.subtabs button').filter({ hasText: '跟进缺口' }).click()
    await a.locator('.project-row').filter({ hasText: '夜间 P99 采样' }).click()
    assert.equal(await a.locator('.item-action').count(), 0)
    await snap(a, 'followup-gaps')
    await project(a, qa)
    await find(a, '未连接原评审会话')
    await project(a, lc)
    await a.locator('.project-row').filter({ hasText: '研发周报增量查询' }).click()
    assert.equal(
      await a.locator('.info .proofLink').first().getAttribute('href'),
      'https://ci.example.invalid/build/52',
    )
    await snap(a, 'six')
    await openInbox(a)
    assert.equal(await inboxRows(a).count(), 1)
    assert.match(await inboxRows(a).innerText(), /下一轮试点开放到哪个组/)
    assert.doesNotMatch(await inboxDesk(a).innerText(), /夜间 P99 采样/)
    await openRequest(a, '下一轮试点开放到哪个组')
    await hit(a, '写决定')
    await a.getByLabel('决定', { exact: true }).fill('只试两个人')
    await hit(a, '记录决定')
    await backToInbox(a)
    await find(a, '暂时没有需要你处理的事')
    await hit(a, '处理记录')
    await find(a, '只试两个人')
    await a.locator('dialog .hit').first().click()
    await a.locator('.info h2').filter({ hasText: '下一轮试点开放到哪个组' }).waitFor()
    assert.equal(output().events.at(-1).kind, 'answer')
    await a.keyboard.press('Control+k')
    await a.fill('.query', '旧入口')
    await a.locator('.hit').filter({ hasText: '已停用的旧入口' }).first().click()
    await find(a, '停止决定之后的信号')
    await a.keyboard.press('Control+k')
    await a.fill('.query', '研发周报')
    await a.locator('.hit').filter({ hasText: 'report' }).first().click()
    await hit(a, '停止跟进')
    await a.selectOption('dialog [name="scope"]', 'verification')
    await hit(a, '只停止验证')
    await ready(a)
    assert.equal(output().events.at(-1).scope, 'verification')
    await find(a, '评审评论照常跟进')
    await hit(a, '停止跟进')
    await hit(a, '只停止本项')
    await ready(a)
    await a
      .locator('.info')
      .getByText(/未确认|尚未确认/)
      .first()
      .waitFor()
    for (const width of [1024, 1280, 1500]) {
      await a.setViewportSize({ width, height: 760 })
      const overflow = await a.evaluate(() =>
        [...document.querySelectorAll('.shell,main,.project-top,.subtabs,.nav,.conversation-pane,.composer')]
          .filter((el) => el.scrollWidth > el.clientWidth + 2)
          .map((el) => el.className),
      )
      assert.deepEqual(overflow, [])
    }
    await project(a, lc)
    await a.locator('.project-row').filter({ hasText: '核对增量查询的旧记录' }).click()
    await hit(a, '返回')
    await hit(a, '连接项目主会话')
    await hit(a, '检查主机')
    await find(a, '本机服务正在运行')
    assert.equal(calls().length, 0)
    await a.fill('dialog [name="cwd"]', dir)
    await hit(a, '查找会话')
    await a.locator('.candidateList button').click()
    assert.equal(await a.inputValue('dialog [name="session"]'), sessionId)
    assert.ok(!(await a.locator('dialog').innerText()).includes('never expose this'))
    await a.check('dialog [name="investigate"]')
    await a.locator('dialog .primary').click()
    await ready(a)
    await find(a, '管理连接')
    assert.equal(calls().length, 0)
    await hit(a, '帮我接入已有工作')
    assert.match(await a.inputValue('.composer textarea'), /不要另开会话/)
    await a.fill('.composer textarea', '核对下本周的实测情况，先说缺口。')
    await hit(a, '发送')
    await find(a, '已入队，尚需原会话接手')
    const savedAfterMessage = output().revision
    await hit(a, '查看会话最近一轮')
    await find(a, '本项仍以回执为准')
    assert.equal(output().revision, savedAfterMessage)
    await find(a, '已入队，尚需原会话接手')
    const noteId = output().notes.find((n) => n.text === '核对下本周的实测情况，先说缺口。').id
    const reply =
      '增量查询的 r52 已部署到 staging2，还缺实测结果。工作台已停止续派，原会话还没确认停下。低频服务的 503 观察照常，两个时段里只有一个有请求。'
    cli('note', '--project', 'Atlas', '--reply-to', noteId, '--text', reply)
    assert.equal(calls().length, 1)
    assert.equal(calls()[0][2], sessionId)
    await a.reload()
    await project(a, lc)
    await find(a, reply)
    await find(a, '项目会话已回复')
    await a.setViewportSize({ width: 1460, height: 898 })
    await snap(a, 'chat')
    await a.locator('.project-row').filter({ hasText: '核对增量查询的旧记录' }).click()
    await hit(a, '交给项目会话')
    await find(a, '已入队，原会话接手未确认')
    assert.equal(calls().length, 2)
    assert.equal(output().events.at(-1).state, 'queued')
    await c.reload()
    await project(c, lc)
    await find(c, '管理连接')
    await c.locator('.project-row').filter({ hasText: '核对增量查询的旧记录' }).click()
    assert.equal(await c.getByRole('button', { name: '交给项目会话' }).count(), 0)
    assert.equal(await c.inputValue('.composer textarea'), '')
    await hit(c, '项目')
    assert.equal(await c.inputValue('.composer textarea'), '手边没写完的草稿')
    const assigned = output().events.at(-1).ref
    const took = new Date().toISOString()
    add({
      events: [
        { ref: assigned, id: 'began-check', kind: 'started', at: took, note: '已核对查询结果' },
        {
          ref: assigned,
          id: 'night-check',
          kind: 'listening',
          at: took,
          checkAt: new Date(Date.now() + 3600000).toISOString(),
          note: '核对早高峰报表中的请求量',
        },
      ],
    })
    for (const p of [a, c]) {
      await p.locator('.sync').click()
      await find(p, '由本机唤起原项目会话')
      await find(p, '核对早高峰报表中的请求量')
    }
    assert.equal(await c.inputValue('.composer textarea'), '手边没写完的草稿')
    assert.equal(calls().length, 2)
    await a.locator('.toast').waitFor({ state: 'detached' })
    await snap(a, 'one-check')
    const startAt = new Date().toISOString()
    add({
      events: [1, 2].map((n) => ({
        id: 'night-plan-' + n,
        kind: 'scheduled',
        ref: 'night',
        at: startAt,
        [n === 1 ? 'startAt' : 'due']: new Date(Date.now() + n * 3600000).toISOString(),
      })),
    })
    await a.reload()
    await project(a, lc)
    await a.locator('.project-row').filter({ hasText: '部署回执例行核查' }).click()
    await find(a, '下一轮约定启动')
    await find(a, '未约定最晚回执')
    await hit(a, '停止跟进')
    await hit(a, '只跳过这一次')
    await ready(a)
    const cancellation = output().events.at(-1)
    assert.equal(cancellation.kind, 'stop')
    assert.equal(cancellation.for, 'night-plan-1')
    add({
      events: [
        {
          id: 'confirm-skip',
          ref: 'night',
          kind: 'stopped',
          for: cancellation.id,
          at: new Date().toISOString(),
        },
      ],
    })
    const plan = JSON.parse(cli('show', 'night', '--json')).item
    assert.equal(plan.status, 'wait')
    assert.equal(plan.nextPlan.id, 'night-plan-2')
    const take = ['launch', 'timing']
    const deadline = new Date(Date.now() + 3600000).toISOString()
    add({
      work: take.map((id, n) =>
        row(id, n ? qa : po, 'shared', n ? '是否扩大验证范围？' : '是否保留高峰期现场？', '原负责人', {
          parties: ['原负责人'],
        }),
      ),
      events: take.map((ref, n) => ({
        id: 'question-' + n,
        ref,
        kind: 'question',
        note: n ? '当前有两名试点用户。' : '现场还有一个小时。',
        fallback: '沿用原安排',
        at: new Date().toISOString(),
        until: deadline,
        options: ['沿用原安排', '推迟一轮'],
        recommended: '沿用原安排',
      })),
    })
    await c.locator('.sync').click()
    await c.locator('.main-link .badge').filter({ hasText: '2' }).waitFor()
    await openInbox(c)
    assert.equal(await inboxRows(c).count(), 2)
    const answers = output().events.filter((e) => e.kind === 'answer').length
    await snap(c, 'decisions')
    await openRequest(c, '是否扩大验证范围？')
    await hit(c, '另答')
    const decision = c.getByLabel('决定', { exact: true })
    await decision.fill('只核对前两名')
    await hit(c, '返回')
    await openRequest(c, '是否保留高峰期现场？')
    await hit(c, '推迟一轮')
    await backToInbox(c)
    assert.equal(await inboxRows(c).count(), 1)
    await openRequest(c, '是否扩大验证范围？')
    assert.equal(await decision.inputValue(), '只核对前两名')
    await hit(c, '记录决定')
    await backToInbox(c)
    await find(c, '暂时没有需要你处理的事')
    await project(c, lc)
    assert.equal(await c.inputValue('.composer textarea'), '手边没写完的草稿')
    const recorded = output().events.filter((e) => e.kind === 'answer')
    assert.equal(recorded.length, answers + 2)
    assert.deepEqual(
      recorded.slice(-2).map((e) => [e.for, e.note]),
      [
        ['question-0', '推迟一轮'],
        ['question-1', '只核对前两名'],
      ],
    )
    const prior = output()
    const portBefore = Number(new URL(session.url).port)
    plannedOutage = true
    await stop()
    await c.locator('.sync').click()
    await find(c, '连接中断')
    assert.equal(await c.inputValue('.composer textarea'), '手边没写完的草稿')
    session = await boot(portBefore)
    await c.locator('.sync').click()
    await find(c, '已同步')
    await a.locator('.sync').click()
    await find(a, '已同步')
    plannedOutage = false
    assert.deepEqual(output().events, prior.events)
    assert.equal(await c.inputValue('.composer textarea'), '手边没写完的草稿')
    // The importer is a separate process and the desk stays open throughout.
    const ref = 'handoff'
    add({ work: [row(ref, lc, 'test', '原会话收到只停止实测的要求', '验收会话', { env: 'staging2' })] })
    const batchFile = path.join(dir, 'connections.json')
    fs.writeFileSync(
      batchFile,
      JSON.stringify({
        project: lc,
        items: [
          {
            ref,
            session: sessionId,
            cwd: dir,
            review: { source: 'gitlab', host: 'gitlab.example.invalid', project: '88', number: '25' },
          },
        ],
      }),
    )
    assert.equal(JSON.parse(cli('connect', batchFile, '--json')).added, 1)
    await a.locator('.sync').click()
    await a.keyboard.press('Control+k')
    await a.fill('.query', ref)
    await a.locator('.hit').filter({ hasText: '只停止实测' }).click()
    await find(a, '管理评审连接')
    await find(a, 'GitLab MR !25')
    await hit(a, '停止跟进')
    await a.selectOption('dialog [name="scope"]', 'verification')
    await a.check('dialog [name="notifyStop"]')
    const beforeStop = calls().length
    await hit(a, '只停止验证')
    await ready(a)
    await find(a, '停止验证的要求已入队')
    assert.equal(calls().length, beforeStop + 1)
    const stopSent = output().events.find((e) => e.ref === ref && e.kind === 'stop')
    assert.ok(calls().at(-1)[4].includes(stopSent.id))
    assert.equal(JSON.parse(cli('show', ref, '--json')).item.reviewOnly, 'requested')
    cli(
      'event',
      JSON.stringify({ id: 'ack-now', kind: 'stopped', at: new Date().toISOString(), ref, for: stopSent.id }),
      '--passive',
    )
    await c.locator('.sync').click()
    await c.keyboard.press('Control+k')
    await c.fill('.query', ref)
    await c.locator('.hit').filter({ hasText: '只停止实测' }).click()
    await find(c, '原端已停止验证')
    assert.equal(calls().length, beforeStop + 1)
    await project(a, lc)
    await a.locator('.sync').click()
    const until = '连续两轮都没有稳定提速就停'
    await hit(a, '登记工作')
    await a.fill('dialog [name="title"]', '改善部署页面首屏')
    await a.check('dialog [name="explore"]')
    await a.fill('dialog [name="exploreUntil"]', until)
    await a.fill('dialog [name="id"]', 'perf')
    await hit(a, '登记事项')
    await ready(a)
    await find(a, until)
    assert.equal(output().work.find((w) => w.id === 'perf').exploreUntil, until)
    assert.equal(calls().length, beforeStop + 1)
    // A decision in a different project's Inbox never deploys code. The real
    // release signal arrives independently and its observers report separately.
    const titles = [
      '低频服务网关超时',
      '项目筛选条件',
      '成本报表汇总',
      '构建号展示',
      '空结果分页',
      '检索缓存',
      '表格导出',
      '日志去重',
      '部署记录查询',
      '重复提交保护',
    ]
    const children = titles.map((title, i) =>
      row('change-' + i, lc, 'production', title, '核查会话 ' + (i + 1), {
        env: 'staging2',
        windows: i === 0 ? 2 : 1,
      }),
    )
    const items = children.map((w) => w.id)
    const builds = Object.fromEntries(items.map((k, i) => [k, 'r' + (70 + i)]))
    const batchId = 'evening'
    const trialTime = () => new Date().toISOString()
    const beforeBatch = calls().length
    add({
      work: children,
      batches: [
        {
          id: batchId,
          project: lc,
          title: '今晚的 Atlas 变更',
          owner: '发布负责人',
          items,
          closeAt: deadline,
        },
      ],
      events: items.flatMap((ref) =>
        ['revision', 'ci', 'stage', 'test'].map((kind, i) =>
          event(ref + '-' + kind, ref, kind, 355 + i, {
            rev: builds[ref],
            ...(i > 0 ? { result: 'ok' } : {}),
            ...(i >= 2 ? { env: 'staging2' } : {}),
            ...(i === 3 ? { evidenceUrl: 'https://checks.example.invalid/' + builds[ref] } : {}),
          }),
        ),
      ),
    })
    const observers = items.map((ref, i) => ({
      ref,
      session: sessionId.slice(0, -3) + String(400 + i),
      cwd: dir,
    }))
    fs.writeFileSync(batchFile, JSON.stringify({ project: lc, items: observers }))
    assert.equal(JSON.parse(cli('connect', batchFile, '--json')).added, 10)
    await project(c, bu)
    await c.fill('.composer textarea', '留在这个项目的讨论里')
    await c.locator('.sync').click()
    await c.locator('.main-link .badge').filter({ hasText: '1' }).waitFor()
    await openInbox(c)
    await openRequest(c, '今晚的 Atlas 变更')
    assert.equal(await c.locator('.release-actions').count(), 1)
    assert.equal(await c.locator('.release-actions li').count(), 10)
    await c.locator('.toast').waitFor({ state: 'hidden', timeout: 8500 })
    await c.locator('.release-actions summary').click()
    await c
      .locator('.release-actions .included')
      .getByText(/staging2/)
      .first()
      .waitFor()
    assert.equal(await c.locator('.release-actions .included a').count(), 10)
    assert.equal(
      await c.locator('.release-actions .included a').first().getAttribute('href'),
      'https://checks.example.invalid/r70',
    )
    await snap(c, 'batch')
    await c.locator('.release-actions summary').click()
    await hit(c, '只放行这 10 项')
    await backToInbox(c)
    await find(c, '暂时没有需要你处理的事')
    await project(c, bu)
    assert.equal(await c.inputValue('.composer textarea'), '留在这个项目的讨论里')
    const approvals = output().events.filter((e) => e.ref === batchId && e.kind === 'approve')
    assert.equal(approvals.length, 1)
    assert.deepEqual(approvals[0].builds, builds)
    assert.equal(calls().length, beforeBatch)
    assert.equal(JSON.parse(cli('show', batchId, '--json')).item.status, 'wait')
    const released = {
      id: 'actual-batch',
      ref: batchId,
      kind: 'released',
      at: trialTime(),
      builds,
      evidenceUrl: 'https://deployment.example.invalid/42',
    }
    add({ events: [released] })
    add({ events: [released] })
    const probes = calls().slice(beforeBatch)
    assert.equal(probes.length, 10)
    assert.deepEqual(probes.map((p) => p[2]).sort(), observers.map((x) => x.session).sort())
    const seen = trialTime()
    add({
      events: items.flatMap((ref, i) => [
        { id: ref + '-began', ref, kind: 'started', for: released.id, at: seen, note: '已开始核对本项' },
        { id: ref + '-watch', ref, kind: 'listening', at: seen, note: '已在原处等采样' },
        {
          id: ref + '-check',
          ref,
          kind: 'sample',
          at: seen,
          ...sample,
          rev: builds[ref],
          requests: i ? 60 : 0,
        },
      ]),
    })
    const afterBatch = JSON.parse(cli('status', '--json')).items.filter((i) => items.includes(i.id))
    assert.equal(afterBatch.filter((i) => i.status === 'done').length, 9)
    assert.equal(afterBatch.find((i) => i.id === items[0]).status, 'wait')
    await a.locator('.sync').click()
    await a.keyboard.press('Control+k')
    await a.fill('.query', titles[0])
    await a.locator('.hit').filter({ hasText: titles[0] }).first().click()
    await a
      .locator('.info')
      .getByText(/有效时段 0 \/ 2/)
      .first()
      .waitFor()
    const record = a.locator('.info .fact').filter({ hasText: '生产实际部署' }).first()
    assert.equal(await record.locator('a').getAttribute('href'), released.evidenceUrl)
    assert.match(await record.innerText(), /r70/)
    assert.doesNotMatch(await record.innerText(), /r71/)
    assert.equal(calls().length, beforeBatch + 10)
    await a.context().close()
    await c.context().close()

    {
      // One author request, two desks. Check the actual open Inbox, not just
      // a new render after switching tabs or a successful API response.
      await stop()
      env.PMC_DB = path.join(dir, 'review.sqlite')
      const origin = 'gerrit_' + 'd'.repeat(64)
      const ref = 'cursor'
      const reviewWork = {
        id: ref,
        project: 'Atlas',
        owner: '原会话',
        goal: 'test',
        title: '修正末页的重复请求',
        env: 'stage',
      }
      const reviewTime = Date.now() - 3600000
      const changed = (n, fields) => ({
        ref,
        origin,
        id: 'signal' + n,
        at: new Date(reviewTime + n * 1000).toISOString(),
        kind: 'review',
        patch: 'PS2',
        signal: 'snapshot',
        open: [],
        evidenceUrl: 'https://review.example.invalid/c/8/2',
        ...fields,
      })
      const offer = {
        why: '列表到末页后仍会多发一次请求',
        change: '仅在服务端返回下一页游标时继续请求',
        tests: '覆盖空页和末页，目标环境还未部署',
        risk: '旧版客户端也会传入空游标',
        suggestion: '请看旧客户端的兼容分支',
      }
      const proposal = changed(2, { offer, votes: ['Code-Review +1'] })
      add({
        work: [reviewWork],
        events: [
          proposal,
          {
            id: 'build',
            at: new Date(reviewTime + 1000).toISOString(),
            ref,
            origin,
            kind: 'revision',
            rev: 'build2',
          },
          { kind: 'listening', id: 'watch', ref, at: new Date(reviewTime).toISOString() },
          proposal,
        ],
      })
      session = await boot()
      const left = await page(1380, 880),
        right = await page(1150, 770)
      await openInbox(left)
      const reviewRow = inboxRows(left)
      await reviewRow.waitFor()
      assert.equal(await reviewRow.count(), 1)
      for (const text of [reviewWork.title, 'PS2', offer.suggestion, '待我评审'])
        assert.ok((await reviewRow.innerText()).includes(text), 'missing from review row ' + text)
      assert.equal(await reviewRow.locator('a, form, button').count(), 0)
      await snap(left, 'author-inbox')
      await reviewRow.click()
      const action = left.locator('.item-action')
      for (const text of [offer.tests, offer.change, offer.risk, offer.suggestion])
        assert.ok((await action.innerText()).includes(text), 'missing from item detail ' + text)
      assert.equal(await action.getByRole('link').getAttribute('href'), proposal.evidenceUrl)
      assert.equal(await action.getByRole('link').getAttribute('target'), '_blank')
      await hit(left, '反馈')
      await left.fill('.composer textarea', '这次兼容测试测了什么？')
      await find(left, reviewWork.owner)
      await find(left, offer.why)
      await find(left, '尚无 CI')
      assert.equal(await left.inputValue('.composer textarea'), '这次兼容测试测了什么？')
      await hit(left, '项目')
      assert.equal(await left.inputValue('.composer textarea'), '')
      await hit(left, '返回')
      await openRequest(left, reviewWork.title)
      assert.equal(await left.inputValue('.composer textarea'), '这次兼容测试测了什么？')
      await hit(left, '保存笔记')
      await find(left, '已保存笔记')
      await hit(left, '返回')
      assert.equal(await reviewRow.count(), 1)
      const reopened = changed(3, { open: ['case-7'] })
      await right.reload()
      await hit(right, '接入与备份')
      await hit(right, '从 JSON 接续')
      await right.getByLabel('选择 JSON 文件').setInputFiles({
        name: 'feedback.json',
        mimeType: 'application/json',
        buffer: Buffer.from(JSON.stringify({ events: [reopened, reopened] })),
      })
      await hit(right, '导入记录')
      await ready(right)
      await item(right, reviewWork.title)
      await find(right, '1 条讨论仍未解决')
      await reviewRow.waitFor({ state: 'detached', timeout: 12000 })
      assert.doesNotMatch(await inboxDesk(left).innerText(), /请看旧客户端|到原平台评审/)
      await snap(right, 'author-followup')
      add({ events: [changed(4, { offer })] })
      await right.reload()
      await item(right, reviewWork.title)
      await find(right, '缺本版处理依据')
      await find(right, '原会话只补')
      await find(right, 'case-7')
      const corrected = { ...offer, suggestion: '请核对新增的兼容性测试' }
      const answer = {
        id: 'case-7',
        outcome: 'declined',
        note: '旧协议允许空游标，保留兼容逻辑',
        evidenceUrl: proposal.evidenceUrl + '#test',
      }
      add({ events: [changed(5, { offer: corrected, handled: [answer] })] })
      await left.reload()
      await openInbox(left)
      await find(left, corrected.suggestion)
      await reviewRow.click()
      await find(left, answer.note)
      assert.equal(await left.locator('.info .reviewEvidence a').getAttribute('href'), answer.evidenceUrl)
      assert.ok(!(await left.locator('.item-action').innerText()).includes(offer.suggestion))
      await snap(left, 'author-evidence')
      add({
        events: [changed(6, { reviewed: { patch: 'PS2', evidenceUrl: proposal.evidenceUrl + '#author' } })],
      })
      await right.reload()
      await item(right, reviewWork.title)
      await find(right, '本版已有作者评审凭据')
      await openInbox(right)
      assert.equal(await inboxRows(right).count(), 0)
      add({
        events: [
          changed(8, { offer }),
          changed(7, { open: undefined, patch: 'PS3', signal: 'patch', note: '收到新版本' }),
        ],
      })
      await right.reload()
      await item(right, reviewWork.title)
      await find(right, '需重新核对评审平台')
      await openInbox(right)
      assert.equal(await inboxRows(right).count(), 0)
      // An audit can overturn a prior explanation even after the discussion
      // was closed. Keep the finding on the same item, with no author action.
      const latest = changed(9, {
        patch: 'PS3',
        evidenceUrl: 'https://review.example.invalid/c/8/3',
        offer: corrected,
        handled: [{ ...answer, evidenceUrl: 'https://review.example.invalid/c/8/3#test' }],
      })
      add({ events: [latest] })
      await inboxRows(right).waitFor({ timeout: 12000 })
      const auditUrl = 'https://tests.example.invalid/runs/42'
      const risk = {
        id: 'case-7',
        outcome: 'needs_decision',
        note: '旧客户端会重试空游标，现有用例未覆盖',
        evidenceUrl: auditUrl,
      }
      const report = {
        id: 'examined',
        ref,
        origin,
        at: new Date(reviewTime + 10000).toISOString(),
        kind: 'review',
        signal: 'evidence',
        patch: 'PS3',
        evidenceUrl: auditUrl,
        note: '已补证，修订超出本轮委托',
        handled: [risk],
      }
      add({ events: [report, report] })
      await inboxRows(right).waitFor({ state: 'detached', timeout: 12000 })
      await left.reload()
      await item(left, reviewWork.title)
      for (const message of [
        '风险仍在',
        risk.note,
        '由项目主会话核对',
        '尚未确认后续修订安排',
        '未连接项目主会话和原评审会话',
      ])
        await find(left, message)
      await left.getByRole('button', { name: '连接项目主会话', exact: true }).waitFor()
      assert.match(await left.locator('.info .owner').innerText(), /项目主会话判断/)
      assert.equal(await left.locator('.info .reviewEvidence a').getAttribute('href'), auditUrl)
      assert.equal(await left.locator('.info').getByText('查看送审内容').count(), 0)
      await snap(left, 'author-risk')
      assert.equal(calls().length, beforeBatch + 10)
      const question = {
        id: 'project-choice',
        ref,
        for: report.id,
        at: new Date(reviewTime + 11000).toISOString(),
        kind: 'question',
        note: '已核对空游标会导致重复请求。这次是否连同客户端一并修订？',
        options: ['只修当前服务', '这次也修客户端'],
        recommended: '只修当前服务',
        fallback: '保持这次的服务端范围，不扩大修订',
      }
      add({ events: [question] })
      for (const p of [left, right]) {
        await p.reload()
        await openInbox(p)
        await find(p, question.note)
        assert.equal(await inboxRows(p).count(), 1)
      }
      const choiceRow = inboxRows(left)
      await choiceRow.click()
      assert.equal(await left.locator('.info .reviewEvidence a').getAttribute('href'), auditUrl)
      assert.equal(await left.locator('.item-action button.primary').innerText(), question.recommended)
      assert.equal(output().events.filter((e) => e.kind === 'answer').length, 0)
      await snap(left, 'review-choice')
      await hit(left, '返回')
      await inboxRows(right).click()
      await hit(right, '另答')
      await right.getByLabel('决定').fill('按原范围修，先把用例补齐。')
      await hit(right, '记录决定')
      await choiceRow.waitFor({ state: 'detached', timeout: 12000 })
      const responses = output().events.filter((e) => e.kind === 'answer')
      assert.equal(responses.length, 1)
      assert.equal(responses[0].for, question.id)
      assert.equal(responses[0].note, '按原范围修，先把用例补齐。')
      assert.equal(calls().length, beforeBatch + 10)
      await left.context().close()
      await right.context().close()
    }
    {
      // Jump to the final review from its detail in a mixed, multi-project Inbox.
      await stop()
      env.PMC_DB = path.join(dir, 'many.sqlite')
      const projects = ['Atlas', 'Harbor', 'Orbit', 'Beacon', 'Atlas Web', 'Harbor CLI']
      const work = Array.from({ length: 156 }, (_, n) => ({
        id: 'work' + n,
        title: '核对边界行为 ' + n,
        project: projects[n % 6],
        owner: '原会话',
        ...(n === 34 ? { goal: 'analysis' } : n < 35 ? { goal: 'test', env: 'stage' } : { goal: 'follow' }),
      }))
      const final = work[34]
      final.title = '修正末页的重复请求'
      const watch = work[36]
      watch.title = '核实外部上线后的恢复情况'
      const report = work[42]
      report.title = '整理已经完成的生产观察'
      const titles = [
        '合并相邻的搜索请求',
        '改进切换项目时的加载提示',
        '保留跨页选中的项目',
        '导出列表时保留原排序',
        '核对缓存过期后的重试行为',
      ]
      titles.forEach((title, n) => {
        work[4 + n * 6].title = title
      })
      const now = Date.now()
      const events = work.slice(0, 35).map((w, n) => {
        const evidenceUrl = 'https://review.example.invalid/c/' + (100 + n) + '/2'
        return {
          id: 'read' + n,
          ref: w.id,
          at: new Date(now - 10000).toISOString(),
          kind: 'review',
          signal: 'snapshot',
          origin: 'gerrit_' + (n + 1).toString(16).padStart(64, '0'),
          patch: 'PS2',
          open: [],
          evidenceUrl,
          authored: true,
          ...(n < 23
            ? { reviewed: { patch: 'PS2', evidenceUrl } }
            : {
                offer: {
                  why: '末页后请求仍持续',
                  change: '检查返回的游标',
                  tests: '已覆盖空页、末页',
                  risk: '旧客户端兼容性',
                  suggestion: '请核对旧客户端的兼容性测试',
                },
              }),
        }
      })
      work[35] = { ...work[35], goal: 'shared', parties: [projects[0]], title: '选择本周的试点范围' }
      events.push({
        id: 'scope',
        ref: work[35].id,
        kind: 'question',
        at: new Date(now - 5000).toISOString(),
        until: new Date(now + 86400000).toISOString(),
        note: '是否扩大试点？',
        fallback: '维持当前范围',
      })
      add({ work, events: events.reverse() })
      session = await boot()
      const desk = await page(1440, 900)
      const summary = desk.locator('.project-link').filter({ hasText: 'Harbor CLI' }).locator('.nav-count')
      assert.equal(await summary.innerText(), '3')
      const inbox = inboxDesk(desk)
      const reviewCount = () => inbox.getByText('待我评审', { exact: true }).count()
      assert.equal(await reviewCount(), 12)
      assert.equal(await inbox.getByText('待我决定', { exact: true }).count(), 1)
      await snap(desk, 'many')
      const scope = inbox.getByLabel('按项目筛选待我处理')
      await scope.selectOption('Harbor CLI')
      assert.equal(await inboxRows(desk).count(), 3)
      await scope.blur()
      await desk.keyboard.press('j')
      await desk.keyboard.press('f')
      await desk.getByLabel('事项输入').fill('先查一下范围')
      await hit(desk, '返回')
      assert.equal(await scope.inputValue(), 'Harbor CLI')
      await scope.selectOption('')
      await scope.blur()
      await desk.keyboard.press('j')
      await desk.keyboard.press('Enter')
      await desk.locator('.info').waitFor()
      await hit(desk, '返回')
      await item(desk, final.title)
      const target = events.find((e) => e.ref === final.id)
      assert.equal(await desk.locator('.info h2').innerText(), final.title)
      assert.equal(await desk.locator('.item-action a.review').getAttribute('href'), target.evidenceUrl)
      await snap(desk, 'author-target')
      const { offer, ...read } = target
      add({
        events: [
          {
            ...read,
            id: 'received',
            at: new Date().toISOString(),
            reviewed: { patch: read.patch, evidenceUrl: read.evidenceUrl },
          },
        ],
      })
      await desk.locator('.item-action').waitFor({ state: 'detached', timeout: 12000 })
      await find(desk, '本版已有作者评审凭据')
      await openInbox(desk)
      assert.equal(await reviewCount(), 11)
      assert.equal(await inboxRows(desk).count(), 12)
      // A mixed historical import must withdraw just the disputed row.
      const another = events.find((e) => e.ref === work[33].id)
      const disputed = inbox.locator('[data-row="' + another.ref + '"]')
      await disputed.waitFor()
      add({
        events: [
          {
            id: 'foreign-build',
            kind: 'revision',
            ref: another.ref,
            rev: 'build2',
            at: new Date().toISOString(),
            origin: 'gitlab_' + 'a'.repeat(64),
          },
        ],
      })
      await disputed.waitFor({ state: 'detached', timeout: 12000 })
      assert.equal(await reviewCount(), 10)
      assert.equal(await inboxRows(desk).count(), 11)
      await desk.keyboard.press('Escape')
      const links = path.join(dir, 'follow.json')
      fs.writeFileSync(
        links,
        JSON.stringify({
          project: watch.project,
          items: [
            { ref: watch.id, session: sessionId },
            { ref: report.id, session: 'session-' + sessionId },
          ],
        }),
      )
      assert.equal(JSON.parse(cli('connect', links, '--json')).added, 2)
      const deployment = {
        id: 'prod72',
        ref: watch.id,
        kind: 'deployed',
        at: new Date().toISOString(),
        env: 'production',
        rev: 'app-72',
        change: 'merged-35',
        windows: 2,
        evidenceUrl: 'https://deployment.example.invalid/72',
        note: '生产构建清单已确认包含本项',
      }
      const prior = calls().length
      const started = {
        id: 'reporting',
        ref: report.id,
        kind: 'started',
        at: new Date().toISOString(),
        note: '已核实线上采样，正在整理报告',
      }
      add({ events: [deployment, started] })
      assert.equal(calls().length, prior + 1)
      await desk.locator('.sync').click()
      await desk.keyboard.press('Control+k')
      await desk.fill('.query', watch.title)
      await desk.locator('.hit').filter({ hasText: watch.title }).first().click()
      await find(desk, '观察已入队，原会话尚未确认接手')
      await find(desk, '管理核查连接')
      assert.equal(await desk.locator('.info').getByRole('button', { name: '记录进展' }).count(), 0)
      const receipt = desk.locator('.info .fact').filter({ hasText: '核实外部生产部署' }).first()
      assert.equal(await receipt.locator('a').getAttribute('href'), deployment.evidenceUrl)
      assert.match(await receipt.innerText(), /merged-35.*app-72.*2 个时段/)
      await snap(desk, 'outside-deployment')
      await desk.keyboard.press('Control+k')
      await desk.fill('.query', report.title)
      await desk.locator('.hit').filter({ hasText: report.title }).first().click()
      await find(desk, '最近一轮可在 DSH 原会话核对')
      await desk.locator('.info').getByText(started.note, { exact: true }).first().waitFor()
      assert.equal(await desk.getByRole('button', { name: '查看会话最近一轮' }).count(), 0)
      await hit(desk, '记录进展')
      await desk.selectOption('dialog select[name=kind]', 'listening')
      await desk.fill('dialog [name=note]', '等待发布方回传报告链接')
      await hit(desk, '保存进展')
      await ready(desk)
      await desk.locator('.info').filter({ hasText: '等待发布方回传报告链接' }).first().waitFor()
      assert.equal(calls().length, prior + 1)
      await desk.context().close()
    }
    {
      // Full feedback cycle, with the packaged CLI writing the original worker's
      // reply. Only the local transport and external platform facts are fixtures.
      await stop()
      env.PMC_DB = path.join(dir, 'desk.sqlite')
      const { reviewOrigin } = require(path.join(app, 'link.mjs'))
      const names = ['LiCode', 'EPT Buddy', 'EPT CLI', 'Portal 性能', '工程质量', '模型治理']
      const offers = [
        [0, '限制部署页的缓存占用', '每个环境最多 256 条', '预发切换 3,000 次', '峰值 256 条', '建议通过'],
        [2, '升级回退时保留本地配置', '保留两份冲突配置', '三平台 12 组回退通过', '需手选冲突项', '建议通过'],
        [4, '补齐灰度回滚的版本核对', '补录回滚前后版本', '12 台机器已核对', '有一台曾重试', '请看异常分支'],
        [2, '在终端显示实际安装路径', '支持多版本切换', 'Windows 路径已验证', '旧路径含空格', '建议合入'],
      ]
      const source = { source: 'gerrit', host: 'review.example.invalid', project: 'demo', number: '1869445' }
      const origin = reviewOrigin(source)
      const ref = 'cache'
      const work = offers.map(([p, title], n) =>
        row(n ? 'review-' + n : ref, names[p], 'test', title, '原执行者', { env: 'staging2' }),
      )
      work.push(
        row('peak', names[3], 'shared', '要保留这次卡顿现场吗？', '性能分析', { parties: [names[3]] }),
        row('owner', names[1], 'shared', '两人同时认领，任务归谁？', '项目会话', { parties: [names[1]] }),
        row('cost', names[5], 'schedule', '夜间成本分析', '原定时'),
      )
      const events = offers.map(([, , change, tests, risk, suggestion], n) => {
        const mr = n === 1 || n === 3
        return event('review-read-' + n, work[n].id, 'review', 1, {
          origin: n ? (mr ? 'gitlab_' : 'gerrit_') + String(n).repeat(64) : origin,
          signal: 'snapshot',
          authored: true,
          open: [],
          patch: mr ? String(n).repeat(40) : 'PS3',
          evidenceUrl: mr
            ? 'https://git.example.invalid/group/cli/-/merge_requests/' + (741 + n)
            : 'https://review.example.invalid/c/demo/+/' + (1869445 + n) + '/3',
          offer: { change, tests, risk, suggestion, why: '核对本版调整' },
        })
      })
      events.push(
        event('ask-peak', 'peak', 'question', 2, {
          note: '仅此现场能复现。',
          options: ['保留 1 天', '按时释放'],
          recommended: '保留 1 天',
          fallback: '按时释放',
          until: new Date(Date.now() + 3600000).toISOString(),
        }),
        event('ask-owner', 'owner', 'question', 3, {
          note: '设备时钟有偏差。',
          options: ['按首次写入', '人工协调'],
          recommended: '按首次写入',
          fallback: '暂停复测',
          until: new Date(Date.now() + 86400000).toISOString(),
        }),
        event('check-cost', 'cost', 'scheduled', 4, { due: tm(6) }),
      )
      add({ projects: names.map((name) => ({ name })), work, events })
      fs.writeFileSync(
        batchFile,
        JSON.stringify({ project: names[0], items: [{ ref, session: sessionId, cwd: dir, review: source }] }),
      )
      assert.equal(JSON.parse(cli('connect', batchFile, '--json')).added, 1)
      session = await boot()
      const desk = await page(1440, 900)
      const target = inboxDesk(desk).locator('[data-row="cache"]')
      const chat = desk.locator('.conversation-pane')
      assert.equal(await inboxRows(desk).count(), 6)
      assert.equal(await desk.locator('.project-link').count(), 6)
      assert.equal(await inboxRows(desk).filter({ hasText: '待我决定' }).count(), 2)
      assert.equal(await inboxRows(desk).filter({ hasText: '待我评审' }).count(), 4)
      await find(desk, 'MR !742')
      await find(target, '1869445')
      await snap(desk, 'desk')
      const prior = calls().length
      const title = work[0].title
      const query = desk.getByLabel('筛选待我处理', { exact: true })
      await query.fill('1869445')
      assert.equal(await inboxRows(desk).count(), 1)
      const inboxText = await target.innerText()
      await openRequest(desk, title)
      const detail = desk.locator('.info')
      const content = await detail.innerText()
      await snap(desk, 'inbox-detail')
      await hit(desk, '返回')
      assert.equal(await query.inputValue(), '1869445')
      await query.fill('')
      await project(desk, names[0])
      await desk.locator('.subtabs button').filter({ hasText: '待我处理' }).click()
      const projectRow = desk.locator('.project-row[data-row="cache"]')
      assert.equal(await projectRow.innerText(), inboxText)
      await projectRow.click()
      assert.equal(await detail.innerText(), content)
      await openInbox(desk)
      await openRequest(desk, title)
      await hit(desk, '反馈')
      await desk.getByLabel('事项输入').fill('为什么选 256 条？')
      await desk.keyboard.press('Enter')
      await find(chat, '已入队，尚需原会话接手')
      assert.equal(calls().length, prior + 1)
      assert.equal(calls().at(-1)[2], sessionId)
      const respond = (text, ...args) => {
        const id = output().notes.findLast((n) => n.author === 'user').id
        cli('note', '--project', names[0], '--reply-to', id, '--text', text, ...args)
      }
      respond('预发环境实测 256 条可以覆盖常用页面。')
      await desk.locator('.sync').click()
      await find(chat, '已回复')
      await find(chat, '预发环境实测 256 条可以覆盖常用页面。')
      await hit(desk, '反馈')
      await desk.getByLabel('事项输入').fill('改成 128 条，补齐边界用例，实测完再找我。')
      await desk.locator('.toast').waitFor({ state: 'hidden' })
      await snap(desk, 'feedback')
      await hit(chat, '发送')
      await find(chat, '已入队，尚需原会话接手')
      assert.equal(calls().length, prior + 2)
      respond('接手修改，实测新版后再次递交。', '--rework')
      await desk.locator('.sync').click()
      await backToInbox(desk)
      assert.equal(await target.count(), 0)
      await project(desk, names[0])
      await desk.locator('.subtabs button').filter({ hasText: '全部' }).click()
      await find(desk, '原会话已接手修改')
      await snap(desk, 'project')
      await desk.locator('.project-row[data-row="cache"]').click()
      await find(desk, '接手修改，实测新版后再次递交。')
      await snap(desk, 'item')
      await hit(desk, '返回')
      await openInbox(desk)
      const step = (kind, fields = {}) => ({
        id: randomUUID(),
        ref,
        kind,
        origin,
        at: new Date().toISOString(),
        ...fields,
      })
      const rev = 'build4'
      const snapshot = {
        ...events[0],
        patch: 'PS4',
        at: new Date().toISOString(),
        id: 'new-read',
        evidenceUrl: 'https://review.example.invalid/c/demo/+/1869445/4',
        offer: { ...events[0].offer, change: '每个环境最多 128 条', risk: '峰值 128 条' },
      }
      const revision = step('revision', { rev })
      const ciPassed = step('ci', { rev, result: 'ok' })
      const deployed = step('stage', { rev, env: 'staging2', result: 'ok' })
      add({ events: [snapshot, revision, ciPassed, deployed] })
      // The staging deployment is one real wake-up, even with review suppressed.
      assert.equal(calls().length, prior + 3)
      assert.equal(calls().at(-1)[2], sessionId)
      assert.ok(calls().at(-1)[4].includes(deployed.id))
      add({ events: [deployed] })
      assert.equal(calls().length, prior + 3)
      await desk.reload()
      await inboxDesk(desk).waitFor()
      assert.equal(await inboxRows(desk).count(), 5)
      add({ events: [step('test', { rev, env: 'staging2', result: 'ok' })] })
      await desk.locator('.sync').click()
      await find(target, '新版已实测')
      await find(target, 'PS4')
      await target.click()
      assert.equal(await desk.locator('.item-action .review').getAttribute('href'), snapshot.evidenceUrl)
      assert.equal(calls().length, prior + 3)
      await desk.context().close()
    }
    {
      // One inventory across projects. The source owns real start times.
      await stop()
      env.PMC_DB = path.join(dir, 'long.sqlite')
      const prior = calls().length
      const projects = ['跨项目例行', 'LiCode', 'Portal', '构建平台', '监控中心', '数据服务']
      const plans = [
        ['audit', 0, '研发交付遗漏检查', '每天 18:00', '开放变更快照读取失败'],
        ['night', 0, '夜间增量复查', '低峰期每小时', '在核对上次增量'],
        ['slow', 1, '慢查询持续优化', '每晚低峰期', '合并相同条件的查询'],
        ['cache', 2, '缓存收益跟踪', '工作日 18:00', '等待同等负载样本'],
        ['build', 3, '构建耗时巡检', '每天 20:00', '全量构建耗时下降 8%'],
        ['report', 4, '错误日志汇总', '每周五 10:00', '定位两处重试风暴'],
        ['stale', 5, '过期数据清理', '每晚 23:00', '清理 48 份过期快照'],
        ['old', 2, '页面加载回归', '每天 09:00', '暂无新样本'],
        ['metrics', 1, '编辑器启动性能', '每日低峰期', '采样 320 次'],
        ['review', 3, '评审积压检查', '每晚 21:00', '没有新积压'],
      ]
      const work = plans.map(([ref, n, title]) => row(ref, projects[n], 'schedule', title, 'DSH 原例行'))
      const events = []
      for (const [ref, , , cadence, note] of plans) {
        const addEvent = (id, kind, n, data) => events.push(event(ref + id, ref, kind, n, data))
        addEvent('terms', 'routine', -5500, {
          action: 'describe',
          cadence,
          source: ref === 'report' ? 'DSH 原生定时' : 'DSH 例行',
        })
        if (ref === 'old') {
          addEvent('off', 'routine', 700, { action: 'external', state: 'paused' })
          continue
        }
        const n = { night: 1355, report: -4600, build: 1200, stale: 1380, review: 1260 }[ref] || 1080
        if (ref === 'audit')
          addEvent('run', 'run', n + 6, {
            for: ref + 'last',
            result: 'failed',
            observed: { scheduledAt: tm(n), startedAt: tm(n + 1) },
            seenAt: tm(n + 20),
            note,
          })
        else {
          addEvent('last', 'scheduled', n - 80, { startAt: tm(n) })
          if (ref === 'night') addEvent('started', 'started', n + 1, { for: 'nightlast', note })
          else addEvent('run', 'run', n + 6, { for: ref + 'last', result: 'ok', note })
        }
        if (ref === 'stale') continue
        // tm(1475) is 35 minutes from now, even when the clock has passed :35.
        const next = ref === 'night' ? 1475 : ref === 'report' ? 3480 : n + 1440
        addEvent(
          'next',
          'scheduled',
          n + 8,
          ref === 'slow' || ref === 'metrics'
            ? { due: tm(next + 480) }
            : { startAt: tm(next), due: tm(next + 180) },
        )
      }
      work.push(
        row('perf', projects[1], 'task', '优化大文件渲染', '项目主会话', {
          exploreUntil: '连续两次无收益就停',
        }),
        row('alert', projects[4], 'task', '网关超时排查', '监控回调'),
        row('once', projects[4], 'task', '明天核对一次', '项目主会话'),
        row('cr', projects[1], 'analysis', '查询缓存 · CR 1869450', '原代码会话'),
        row('retired', projects[5], 'schedule', '旧索引巡检', '原例行'),
      )
      events.push(
        event('later', 'night', 'scheduled', 1400, { startAt: tm(1580) }),
        event('ps', 'perf', 'started', 1300, { note: '对比首屏耗时' }),
        event('condition', 'alert', 'routine', 1, {
          action: 'describe',
          cadence: '连续两次超时',
          source: '监控回调',
        }),
        event('as', 'alert', 'started', 2, { note: '已接手告警' }),
        event('al', 'alert', 'listening', 3, { note: '等待网关异常' }),
        event('one', 'once', 'started', 500, { note: '先查一次' }),
        event('oc', 'once', 'listening', 501, { checkAt: tm(2000), note: '一次性检查' }),
        event('stop', 'retired', 'stop', 1, { note: '已终止' }),
        event('ended', 'retired', 'stopped', 2, { for: 'stop' }),
        event('out', 'slow', 'output', 1200, { artifact: 'cr', item: 'cr', note: 'CR 1869450 · 查询缓存' }),
        event('again', 'slow', 'output', 1201, { artifact: 'cr', item: 'cr', note: 'CR 1869450 · 查询缓存' }),
        ...['report', 'build', 'slow'].map((ref) =>
          event(ref + 'doc', ref, 'output', 1350, {
            artifact: 'report',
            evidenceUrl: 'https://example.invalid/' + ref,
            note: '查看对照报告',
          }),
        ),
      )
      add({ work, events })
      const inventory = () => JSON.parse(cli('routines', '--json'))
      assert.equal(inventory().current, 12)
      assert.equal(inventory().paused, 1)
      fs.writeFileSync(
        env.PMC_DB + '.runners.json',
        JSON.stringify({
          projects: [{ project: 'LiCode', session: sessionId, cwd: dir }],
        }),
      )
      session = await boot()
      const left = await page(1480, 964),
        right = await page(1080, 760)
      for (const p of [left, right]) {
        assert.equal(await p.locator('.main-link .badge').textContent(), '0')
        assert.equal(await p.locator('.routine-link .nav-count').textContent(), '12')
        await p.locator('.routine-link').click()
        await p.locator('.routine-row').first().waitFor()
        assert.equal(await p.locator('.routine-row').count(), 12)
        assert.equal(await p.locator('[data-routine=once]').count(), 0)
        assert.ok(await p.locator('.routines').evaluate((el) => el.scrollWidth <= el.clientWidth))
        await find(p.locator('[data-routine=slow]'), '1 CR · 1 报告')
        await find(p.locator('[data-routine=slow]'), '未约定启动时间')
        await find(p.locator('[data-routine=night]'), '执行中')
        await find(p.locator('[data-routine=audit]'), '执行失败')
      }
      await snap(left, 'long-term')
      await snap(right, 'long-narrow')
      await right.locator('[data-routine=audit]').click()
      const observed = right.locator('article.fact').filter({ hasText: '开放变更快照读取失败' })
      await find(observed, '实际启动')
      await find(observed, '收到于')
      await hit(right, '返回长期委托')
      await hit(left, '已暂停 1')
      await find(left, '原端已暂停')
      await hit(left, '已结束 1')
      await find(left, '旧索引巡检')
      await hit(left, '未见下轮 1')
      await find(left, '过期数据清理')
      await hit(left, '当前 12')
      const filter = left.getByLabel('按项目筛选长期委托')
      await filter.selectOption('LiCode')
      assert.equal(await left.locator('.routine-row').count(), 3)
      await left.getByLabel('筛选长期委托', { exact: true }).fill('1869450')
      assert.equal(await left.locator('.routine-row').count(), 1)
      await left.locator('[data-routine=slow]').click()
      await find(left, '调整实际安排')
      await left.locator('.routine-recap summary').click()
      await snap(left, 'long-detail')
      await hit(left, '调整实际安排')
      assert.match(await left.inputValue('.composer textarea'), /原执行端/)
      await left.fill('.composer textarea', '这轮为什么收益高？')
      await hit(left, 'CR 1869450 · 查询缓存')
      await find(left, '查询缓存 · CR 1869450')
      await hit(left, '返回')
      assert.equal(await left.inputValue('.composer textarea'), '这轮为什么收益高？')
      await hit(left, '返回长期委托')
      assert.equal(await filter.inputValue(), 'LiCode')
      assert.equal(await left.locator('.routine-row').count(), 1)
      await left.getByLabel('筛选长期委托', { exact: true }).fill('')
      await filter.selectOption('')
      for (const p of [left, right]) await p.locator('[data-routine=night]').click()
      await hit(right, '跳过下一轮')
      assert.equal(await right.locator('dialog select[name=scope]').count(), 0)
      await hit(left, '暂停 PMC 派发')
      await find(left, '恢复 PMC 派发')
      assert.equal(inventory().paused, 2)
      await hit(right, '只跳过这一次')
      await find(right, '工作台状态已变化')
      assert.equal(
        output().events.some((e) => e.kind === 'stop' && e.ref === 'night'),
        false,
      )
      await right.keyboard.press('Escape')
      await right.locator('.sync').click()
      await hit(right, '恢复 PMC 派发')
      await find(right, '暂停 PMC 派发')
      await hit(right, '跳过下一轮')
      await hit(right, '只跳过这一次')
      await ready(right)
      assert.equal(output().events.at(-1).for, 'nightnext')
      assert.equal(inventory().entries.find((r) => r.item.id === 'night').item.nextPlan.id, 'later')
      await hit(right, '调整记录')
      await right.fill('[name=cadence]', '工作日低峰')
      await right.fill('[name=terms]', '有积压先补证')
      await hit(right, '保存约定')
      await ready(right)
      await left.locator('.sync').click()
      await find(left, '有积压先补证')
      await hit(left, '返回长期委托')
      await find(left.locator('[data-routine=night]'), '工作日低峰')
      await hit(left, '登记委托')
      await left.selectOption('[name=goal]', 'task')
      await left.fill('[name=title]', '依赖不可用时通知')
      await left.fill('[name=cadence]', '三次检测失败')
      await hit(left, '登记事项')
      await ready(left)
      await hit(left, '返回长期委托')
      await find(left, '三次检测失败')
      assert.equal(inventory().current, 13)
      await hit(left, '登记委托')
      await left.fill('[name=title]', '数据库慢日志周巡检')
      await left.fill('[name=cadence]', '每周一凌晨')
      await hit(left, '登记事项')
      await ready(left)
      await find(left, '只登记了执行规则')
      await left.keyboard.press('Escape')
      await find(left, '每周一凌晨')
      assert.equal(inventory().current, 14)
      await project(left, 'LiCode')
      await left.locator('.subtabs button').filter({ hasText: '例行与观察' }).click()
      await hit(left, '查看本项目的长期委托')
      assert.equal(await filter.inputValue(), 'LiCode')
      assert.equal(await left.locator('.routine-row').count(), 3)
      assert.equal(calls().length, prior)
      await left.locator('[data-routine=metrics]').click()
      await hit(left, '核对原端安排')
      await hit(left, '发送')
      await find(left, '已入队，尚需原会话接手')
      assert.equal(calls().length, prior + 1)
      assert.equal(calls().at(-1)[2], sessionId)
      assert.ok(calls().at(-1)[4].includes('metrics'))
      assert.ok(calls().at(-1)[4].includes('不补跑'))
      await left.context().close()
      await right.context().close()
    }
    if (process.env.SELF_RECORDS) {
      const records = JSON.parse(fs.readFileSync(process.env.SELF_RECORDS, 'utf8'))
      const toSel = path.join(dir, 'self.sqlite')
      execFileSync(process.execPath, ['pmc.mjs', '--db', toSel, 'ingest', '-'], {
        cwd: app,
        env,
        input: JSON.stringify(records),
      })
      await stop()
      env.PMC_DB = toSel
      session = await boot()
      const z = await page(1456, 936)
      await z.locator('.project-link').first().click()
      await z.locator('.project-row', { hasText: '把新评论' }).first().click()
      await snap(z, 'self')
      await z.context().close()
    }
    {
      // A plain HTTP LAN origin exercises browser APIs unavailable off localhost.
      await stop()
      env.PMC_DB = path.join(dir, 'lan.sqlite')
      env.PMC_WEB_TOKEN = randomUUID()
      session = await boot()
      const left = await page(1440, 900, true)
      assert.equal(await left.evaluate(() => window.isSecureContext), false)
      assert.equal(await left.getByLabel('访问令牌').getAttribute('type'), 'password')
      await snap(left, 'lan-login')
      const enter = async (p, token) => {
        await p.getByLabel('访问令牌').fill(token)
        await hit(p, '进入工作台')
      }
      const exportStatus = (p) => p.evaluate(async () => (await fetch('/api/export')).status)
      await enter(left, 'wrong-token')
      await find(left, '令牌不正确')
      assert.equal(await exportStatus(left), 401)
      await enter(left, env.PMC_WEB_TOKEN)
      await left.locator('.shell').waitFor()
      await left.reload()
      await left.locator('.shell').waitFor()
      const right = await page(1250, 820, true)
      assert.equal(await exportStatus(right), 401)
      await enter(right, env.PMC_WEB_TOKEN)
      await right.locator('.shell').waitFor()
      await hit(left, '新建项目')
      await left.fill('dialog [name="project"]', 'Atlas')
      await hit(left, '建立项目')
      await ready(left)
      await hit(left, '登记工作')
      const title = '回看昨日的部署验证'
      await left.fill('dialog [name="title"]', title)
      await hit(left, '登记事项')
      await ready(left)
      const workId = output().work[0].id
      assert.match(workId, /^w-[a-f0-9]{8}$/)
      await left.getByTitle('复制事项编号').click()
      await find(left, '已复制事项编号')
      await left.keyboard.press('Control+k')
      await left.locator('.query').press('Control+v')
      assert.equal(await left.inputValue('.query'), workId)
      await left.keyboard.press('Escape')
      await right.locator('.sync').click()
      await project(right, 'Atlas')
      await find(right, title)
      await hit(left, '接入与备份')
      await hit(left, '退出登录')
      await left.getByLabel('访问令牌').waitFor()
      assert.equal(await exportStatus(left), 401)
      assert.equal(await exportStatus(right), 200)
      await right.reload()
      await project(right, 'Atlas')
      await find(right, title)
      await left.context().close()
      plannedOutage = true
      await stop()
      env.PMC_WEB_TOKEN = randomUUID()
      session = await boot(Number(new URL(session.url).port))
      plannedOutage = false
      await right.getByLabel('访问令牌').waitFor({ timeout: 12000 })
      assert.equal(await exportStatus(right), 401)
      await enter(right, env.PMC_WEB_TOKEN)
      await project(right, 'Atlas')
      await find(right, title)
      await right.context().close()
    }
    assert.deepEqual(errors, [])
    assert.deepEqual(outside, [])
    console.log(
      'PASS | unpacked runtime, two desktops, SQLite, version conflict, notes and draft, six projects and 148 work items, direct decisions, original-worker replies and verified rework, stop, 3 widths, local session picker, project reply, explicit delegation, restart, one decision and ten separate post-release checks, author review and withdrawn advice after new evidence, direct access to the 35th of 35 reviews across 156 items, long-term inventory, pause, resume, skip one occurrence, linked outputs, LAN login and independent logout. No non-local requests.',
    )
  } finally {
    if (b) await b.close()
    await stop()
    fs.rmSync(dir, { recursive: true, force: true })
  }
})().catch((e) => {
  console.error(e)
  process.exitCode = 1
})
