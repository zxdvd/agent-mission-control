import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { createServer } from 'node:http'
import { WebSocketServer } from 'ws'
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync
} from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { chromium } from 'playwright-core'

function openBrowser() {
  return chromium.launch({
    executablePath:
      process.env.CHROME_BIN ||
      [
        '/usr/bin/chromium',
        '/usr/bin/google-chrome',
        '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
      ].find(existsSync)
  })
}

test('普通会话从连接到反馈，无仓库、评审服务或模型调用', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-browser-'))
  mkdirSync(join(root, 'sessions'))
  const browser = await openBrowser()
  writeFileSync(join(root, 'instructions.md'), '仅使用已有日历。')
  const launch = () =>
    spawn(process.execPath, ['web.ts'], {
      env: { PORT: '0', PMC_DIR: root, CODEX_HOME: root, PATH: root }
    })
  let server = launch()
  t.after(async () => {
    server.kill()
    await browser.close()
    rmSync(root, { recursive: true, force: true })
  })
  const [line] = await once(server.stdout, 'data')
  const url = line.toString().trim().split(' ').at(-1)
  const page = await browser.newPage()
  page.setDefaultTimeout(6000)
  const errors = []
  page.on('pageerror', (e) => errors.push(e))
  await page.goto(url)
  await page.click('#connect')
  async function bind(name, result) {
    const id = randomUUID()
    const events = [{ type: 'task_started' }, { type: 'task_complete', last_agent_message: result }]
    writeFileSync(
      join(root, 'sessions', 'rollout-demo-' + id + '.jsonl'),
      events
        .map((e) =>
          JSON.stringify({
            type: 'event_msg',
            timestamp: new Date().toISOString(),
            payload: { ...e, turn_id: 'first' }
          })
        )
        .join('\n') + '\n'
    )
    await page.fill('#name', name)
    await page.fill('#link', 'codex://threads/' + id)
    await page.click('#bind .primary')
    await page.locator('#title', { hasText: name }).waitFor()
    assert.equal(await page.locator('#choose').count(), 0)
    return id
  }
  const id = await bind(
    '搬家计划',
    '【需要你】确认钥匙交接时间。\n【交付】已核验装箱清单 https://example.org/boxes'
  )
  await page.click('#once')
  await page.fill('#task', '周六上午可以交接。')
  await page.click('#add')
  const waiting = await bind('读书会', '【等待外部】等场地回复。')
  assert.equal(await page.inputValue('#task'), '')
  await page.click('nav button:text("工作台")')
  assert.match(await page.innerText('#counts'), /待你回应\s*1/)
  await page.click('#find')
  await page.fill('#query', '钥匙')
  await page.press('#query', 'Enter')
  await page.locator('#total', { hasText: '共 1 条' }).waitFor()
  await page.click('#hits button')
  assert.equal(await page.inputValue('#task'), '周六上午可以交接。')
  assert.equal(await page.getAttribute('#once', 'aria-pressed'), 'true')

  // 仿真本机 app-server，只接受同一个会话的单次委托。
  writeFileSync(
    join(root, 'codex'),
    `#!${process.execPath}
const fs=process.getBuiltinModule('node:fs')
const root=process.env.PMC_DIR
process.getBuiltinModule('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {method,id,params}=JSON.parse(line)
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='initialized')return
  const threadId=params.threadId
  const blocked=threadId==='${waiting}'
  if(method==='thread/goal/get')return reply({goal:blocked?{threadId,status:fs.existsSync(root+'/paused')?'paused':'blocked'}:null})
  if(method==='thread/queue/list')return reply({data:[],nextCursor:null})
  if(method==='thread/resume'){
    if(fs.existsSync(root+'/active-writer'))
      return console.log(JSON.stringify({id,error:{message:'thread already has an active writer'}}))
    return reply({thread:{id:threadId,status:{type:'idle'}}})
  }
  if(method!=='turn/start')process.exit(1)
  fs.writeFileSync(root+'/sent',JSON.stringify(params))
  reply({})
  const result=blocked?'【无需你】已确认场地。':'【无需你】已记录周六交接。\\n【需要你】车辆｜确认货车规格 https://example.org/van\\n【等待外部】电梯｜等物业确认预约后通知搬运人员\\n【复查】2099-02-01T08:30:00+08:00 门禁｜查看通行时间'
  const turn={id:'new',status:'completed'}
  for(const [suffix,payload] of [['started',{}],['completed',{last_agent_message:result}]]){
    fs.appendFileSync(root+'/sessions/rollout-demo-'+threadId+'.jsonl',JSON.stringify({type:'event_msg',payload:{turn_id:turn.id,type:suffix==='started'?'task_started':'task_complete',...payload}})+'\\n')
    console.log(JSON.stringify({method:'turn/'+suffix,params:{threadId,turn}}))
  }
})`,
    { mode: 0o700 }
  )
  await page.click('#long')
  writeFileSync(join(root, 'active-writer'), '')
  await page.click('#start')
  await page.locator('#error', { hasText: '此次委托未发出' }).waitFor()
  assert.equal(await page.inputValue('#task'), '周六上午可以交接。')
  assert.equal(existsSync(join(root, 'sent')), false)
  rmSync(join(root, 'active-writer'))
  await page.click('#once')
  await page.click('#start')
  await page.locator('#output', { hasText: '已记录周六交接' }).waitFor()
  const sent = JSON.parse(readFileSync(join(root, 'sent'), 'utf8'))
  assert.equal(sent.threadId, id)
  assert.match(sent.input[0].text, /周六上午可以交接。/)
  assert.match(sent.input[0].text, /仅使用已有日历。/)
  assert.doesNotMatch(sent.input[0].text, /读书会/)
  // 读书会已有阻塞目标。状态在看完页面之后又变化时，原反馈必须留下。
  const file = join(root, 'sessions', 'rollout-demo-' + waiting + '.jsonl')
  appendFileSync(
    file,
    [
      { type: 'thread_goal_updated', goal: { status: 'active', objective: '筹备读书会' } },
      ...['已核对日期。', '备选地点已确认。', '【等待外部】等场地回复。'].flatMap((result, i) => [
        { type: 'task_started', turn_id: String(i), turn_attribution: { turn_trigger: 'goal' } },
        { type: 'task_complete', turn_id: String(i), last_agent_message: result }
      ])
    ]
      .map((e) => JSON.stringify({ type: 'event_msg', payload: e }))
      .join('\n') + '\n'
  )
  await page.locator('.pending').waitFor()
  await page.click('nav button:text("读书会")')
  assert.equal(await page.locator('.pending').count(), 0)
  await page.locator('#start', { hasText: '发送新进展' }).waitFor()
  assert.match(await page.innerText('#owner'), /未登记.*原会话/)
  assert.equal(await page.locator('#long').count(), 0)
  await page.fill('#task', '场地已开放。')
  writeFileSync(join(root, 'paused'), '')
  await page.click('#start')
  await page.locator('#error', { hasText: 'paused' }).waitFor()
  assert.equal(await page.inputValue('#task'), '场地已开放。')
  assert.equal(JSON.parse(readFileSync(join(root, 'sent'), 'utf8')).threadId, id)
  rmSync(join(root, 'paused'))
  await page.click('#start')
  await page.locator('#output', { hasText: '已确认场地' }).waitFor()
  assert.equal(JSON.parse(readFileSync(join(root, 'sent'), 'utf8')).threadId, waiting)
  assert.equal(await page.inputValue('#task'), '')
  await page.reload()
  await page.locator('.turns summary', { hasText: '目标启动 1 轮 · 自动续接 2 轮' }).click()
  assert.match(await page.innerText('.turns'), /已确认场地/)
  assert.match(await page.innerText('.turns'), /等场地回复/)
  await page.setViewportSize({ width: 375, height: 812 })
  await page.click('nav button:text("工作台")')
  assert.match(await page.innerText('#counts'), /待你回应\s*1/)
  assert.match(await page.innerText('#cards .decision'), /确认货车规格/)
  await page.click('#counts button:text("待你回应")')
  assert.equal(await page.locator('#cards article').count(), 1)
  assert.equal(await page.getAttribute('#cards .outcome a', 'href'), 'https://example.org/boxes')
  const proof = page.locator('#cards .outcome details')
  assert.equal(await proof.count(), 1)
  const sentBefore = readFileSync(join(root, 'sent'), 'utf8')
  await proof.locator('summary').click()
  await proof.getByText(/钥匙交接时间/).waitFor()
  assert.doesNotMatch(await proof.innerText(), /货车规格|已确认场地/)
  assert.equal(readFileSync(join(root, 'sent'), 'utf8'), sentBefore)
  await proof.locator('summary').click()
  await page.click('#counts button:text("全部")')
  await page.click('#outcomes')
  await page.locator('#hits', { hasText: '装箱清单' }).waitFor()
  assert.match(await page.innerText('#hits'), /等场地回复/)
  await page.click('#hits summary')
  assert.match(await page.innerText('#hits'), /钥匙交接/)
  assert.equal(await page.getAttribute('#hits .copy a', 'href'), 'https://example.org/boxes')
  await page.selectOption('#scope', waiting)
  await page.click('button:text("只看交付")')
  await page.locator('#total', { hasText: '共 0 条' }).waitFor()
  await page.click('button:text("负责人回复")')
  await page.selectOption('select[aria-label="时间范围"]', '0')
  await page.locator('#hits', { hasText: '已确认场地' }).waitFor()
  assert.ok(
    await page.evaluate(
      () => document.querySelector('#search').scrollWidth <= document.querySelector('#search').clientWidth + 1
    )
  )
  await page.click('#close')
  // 原会话在复查前补充同一事项，用户随后只取消复查。
  appendFileSync(
    join(root, 'sessions', 'rollout-demo-' + id + '.jsonl'),
    [
      { type: 'task_started', turn_attribution: { turn_trigger: 'exec' } },
      { type: 'user_message', message: '还有新进展吗' },
      { type: 'task_complete', last_agent_message: '【等待外部】门禁｜等物业签发通行证 https://example.org/pass' }
    ].map(payload => JSON.stringify({ type: 'event_msg', payload: { ...payload, turn_id: 'permit' } })).join('\n') + '\n'
  )
  await page.reload()
  await page.locator('#cards', { hasText: '等物业签发通行证' }).waitFor()
  assert.match(await page.innerText('#cards'), /门禁.*复查/)
  await page.click('nav button:text("搬家计划")')
  assert.equal(await page.getAttribute('.pending a', 'href'), 'https://example.org/van')
  assert.match(await page.innerText('.scheduled'), /查看通行时间/)
  assert.equal(await page.getAttribute('.scheduled a', 'href'), 'https://example.org/pass')
  assert.match(await page.innerText('.waiting'), /等物业确认/)
  assert.match(await page.innerText('.waiting'), /尚无自动唤醒安排/)
  await page.click('.pending .primary')
  assert.equal(await page.inputValue('#task'), '车辆，')
  assert.equal(await page.getAttribute('#once', 'aria-pressed'), 'true')
  await page.click('.pending button:text("已处理")')
  await page.locator('.pending').waitFor({ state: 'detached' })
  await page.click('.scheduled button')
  await page.locator('.scheduled').waitFor({ state: 'detached' })
  assert.match(await page.innerText('#detail .waiting'), /等物业签发通行证/)
  await page.locator('#detail .waiting > div', { hasText: '等物业签发通行证' }).getByText('收起等待').click()
  await page.locator('#detail .waiting', { hasText: '等物业签发通行证' }).waitFor({ state: 'detached' })
  await page.reload()
  await page.locator('#title').waitFor()
  await page.click('nav button:text("工作台")')
  assert.match(await page.innerText('#counts'), /待你回应\s*0/)
  assert.match(await page.innerText('#cards .waiting'), /等物业确认/)
  await page.click('#counts button:text("待查看")')
  assert.match(await page.innerText('#cards'), /等物业确认[\s\S]*需要有人把进展带回原会话/)
  await page.click('#counts button:text("全部")')
  assert.doesNotMatch(await page.innerText('#cards'), /门禁|确认货车规格/)
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  // 用户回 Codex 做了决定，随后处理了别的事。工作台保留新决定并撤下旧等待。
  appendFileSync(
    join(root, 'sessions', 'rollout-demo-' + id + '.jsonl'),
    [
      [
        'native',
        '物业确认预约，按约处理',
        '【无需你】已通知搬运人员。\n【已结】电梯\n【需要你】停车｜确认车辆入口\n【复查】2099-05-02T10:00:00Z 仓库｜核对仓库开放时间'
      ],
      ['later', '确认清单', '【无需你】搬家安排已更新。\n【交付】搬运路线 https://example.org/route']
    ]
      .flatMap(([turn_id, message, last_agent_message]) => [
        { type: 'task_started', turn_id, turn_attribution: { turn_trigger: 'exec' } },
        { type: 'user_message', turn_id, message },
        { type: 'task_complete', turn_id, last_agent_message }
      ])
      .map((payload) => JSON.stringify({ type: 'event_msg', payload }))
      .join('\n') + '\n'
  )
  await page.reload()
  await page.locator('#cards .decision', { hasText: '确认车辆入口' }).waitFor()
  await page.locator('#cards .waiting', { hasText: '核对仓库开放时间' }).getByText(/复查未登记/).waitFor()
  assert.deepEqual(await page.locator('#cards .outcome a').allTextContents(), [
    'https://example.org/route', 'https://example.org/boxes'
  ])
  const latest = page.locator('#cards .outcome', { hasText: '搬运路线' })
  assert.match(await latest.innerText(), /命令行/)
  assert.equal(await latest.getByText('已核验装箱清单', { exact: false }).first().isVisible(), false)
  await latest.getByText('更早 1 轮交付').click()
  assert.ok(await latest.getByText(/已核验装箱清单/).first().isVisible())
  assert.doesNotMatch(await page.innerText('#cards'), /等物业确认|确认货车规格/)
  // 模拟在队列返回前退出。核对操作不得引发投递。
  await page.click('nav button:text("搬家计划")')
  assert.match(await page.innerText('#detail .outcome'), /已核验装箱清单/)
  assert.doesNotMatch(await page.innerText('#detail .outcome'), /搬运路线/)
  assert.match(await page.innerText('#output'), /搬运路线/)
  assert.ok(await page.locator('#result').evaluate(r => r.nextElementSibling?.classList.contains('outcome')))
  assert.equal(await page.isVisible('#request'), false)
  await page.locator('#detail .context summary').click()
  assert.match(await page.innerText('#request'), /确认清单/)
  await page.click('.pending button:text("已处理")')
  await page.locator('.pending').waitFor({ state: 'detached' })
  assert.match(await page.innerText('#status'), /接续待查看/)
  assert.equal(await page.locator('.scheduled').count(), 0)
  await page.locator('#detail .waiting', { hasText: '核对仓库开放时间' }).getByText('收起等待').click()
  await page.locator('#detail .waiting').waitFor({ state: 'detached' })
  await page.goto('about:blank')
  server.kill()
  await once(server, 'exit')
  const projects = JSON.parse(readFileSync(join(root, 'projects.json'), 'utf8'))
  projects
    .find((p) => p.id === id)
    .followups.push({
      topic: '搬运',
      reason: '确认费用',
      turn: 'new',
      at: 1,
      sent: true,
      marker: '[PMC-check-abcd]',
      delivery: 'unknown',
      status: '未确认入队'
    })
  const reader = projects.find((p) => p.id === waiting)
  reader.followups = [{
    topic: '书目', reason: '确认藏书是否到馆', turn: 'new',
    at: 1, sent: true, marker: '[PMC-check-dacb]', delivery: 'queued', status: '已入队'
  }, {
    topic: '展品', reason: '确认展品是否到馆 https://example.org/museum', turn: 'new',
    at: 1, sent: true, marker: '[PMC-check-dacb]', delivery: 'queued', status: '已入队'
  }]
  reader.recovery = {
    turn: 'new',
    startedTurn: 'resume',
    reason: '场地已开放 · 核实人数',
    source: '用户反馈',
    state: 'started'
  }
  appendFileSync(
    file,
    [
      { type: 'task_started', turn_id: 'check', turn_attribution: { turn_trigger: 'queue' } },
      { type: 'user_message', turn_id: 'check', message: '[PMC-check-dacb] 到期复查 · 书目' },
      { type: 'task_complete', turn_id: 'check', last_agent_message: '【等待外部】展品｜馆方仍在核对。\n核实了前两件，尚缺第三件。' },
      { type: 'thread_goal_updated', goal: { status: 'active', objective: '筹备读书会' } },
      { type: 'task_started', turn_id: 'resume', turn_attribution: { turn_trigger: 'goal' } },
      { type: 'task_complete', turn_id: 'resume', last_agent_message: '人数已核实' }
    ]
      .map((payload) => JSON.stringify({ type: 'event_msg', payload }))
      .join('\n') + '\n'
  )
  writeFileSync(join(root, 'projects.json'), JSON.stringify(projects))
  server = launch()
  const [restarted] = await once(server.stdout, 'data')
  await page.goto(restarted.toString().trim().split(' ').at(-1) + '/#' + id)
  await page.locator('.deliveries summary').click()
  assert.match(await page.innerText('#status'), /投递待核实/)
  await page.getByText('检查会话和队列').click()
  await page.locator('.deliveries [role=status]', { hasText: '队列为空' }).waitFor()
  page.once('dialog', (dialog) => dialog.accept())
  await page.getByText('结束这批跟踪').click()
  await page.locator('.deliveries').waitFor({ state: 'detached' })
  assert.match(await page.innerText('.scheduled'), /未重发/)
  assert.equal(await page.locator('#detail .pending, #detail .waiting').count(), 0)
  await page.click('nav button:text("读书会")')
  await page.locator('.turns > summary').click()
  assert.match(await page.innerText('.turns'), /用户反馈后恢复原目标/)
  assert.match(await page.innerText('#detail'), /场地已开放 · 核实人数/)
  assert.match(await page.innerText('#detail'), /书目[\s\S]*未确认结案/)
  const exhibit = page.locator('#detail .waiting > div').filter({ hasText: '展品' })
  assert.match(await exhibit.innerText(), /已复查.*尚无自动唤醒安排/)
  assert.equal(await exhibit.locator('a').first().getAttribute('href'), 'https://example.org/museum')
  await exhibit.locator('.original summary').click()
  await exhibit.getByText(/尚缺第三件/).waitFor()
  assert.doesNotMatch(await exhibit.innerText(), /人数已核实/)
  const beforeEdit = readFileSync(join(root, 'sent'), 'utf8')
  await exhibit.getByText('补充进展').click()
  assert.equal(await page.inputValue('#task'), '展品，')
  assert.equal(readFileSync(join(root, 'sent'), 'utf8'), beforeEdit)
  await page.click('nav button:text("工作台")')
  assert.match(await page.innerText('#cards'), /书目[\s\S]*没有后续安排/)
  const gaps = page.locator('#check-gaps button')
  assert.deepEqual((await gaps.allTextContents()).sort(), ['读书会 · 书目', '读书会 · 展品'])
  await gaps.filter({hasText:'展品'}).click()
  assert.match(await page.locator(':focus').innerText(), /馆方仍在核对/)
  assert.equal(readFileSync(join(root, 'sent'), 'utf8'), beforeEdit)
  await page.click('#counts button:text("待你回应")')
  assert.equal(await page.locator('#check-gaps').count(), 0)
  await page.click('#counts button:text("待查看")')
  assert.match(await page.innerText('#cards'), /确认藏书是否到馆/)
  const checked = page.locator('#cards .waiting').filter({ hasText: '馆方仍在核对' })
  await checked.getByText('查看复查原文').click()
  await checked.getByText(/尚缺第三件/).waitFor()
  assert.equal(readFileSync(join(root, 'sent'), 'utf8'), beforeEdit)
  assert.deepEqual(errors, [])
})

test('重启时沿用本机 Codex，只接续已入队的原消息，不新建线程或补发委托', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-socket-'))
  mkdirSync(join(root, 'sessions'))
  mkdirSync(join(root, 'app-server-control'))
  const server = createServer()
  const wss = new WebSocketServer({ server })
  const socket = join(root, 'app-server-control', 'app-server-control.sock')
  server.listen(socket)
  await once(server, 'listening')
  const ids = ['ready', 'paused', 'other', 'more', 'changed'].map(() => randomUUID())
  const marker = '[PMC-check-abc]'
  const projects = ids.map((id) => {
    const events = [{ type: 'task_started' }, { type: 'task_complete', last_agent_message: '等待回执' }]
    if (id === ids[2])
      events.unshift({ type: 'thread_goal_updated', goal: { status: 'active', objective: '整理名单' } })
    writeFileSync(
      join(root, 'sessions', 'rollout-demo-' + id + '.jsonl'),
      events
        .map((e) =>
          JSON.stringify({
            type: 'event_msg',
            payload: { ...e, turn_id: 'before' }
          })
        )
        .join('\n') + '\n'
    )
    return {
      id,
      name: '筹备',
      followups: [
        {
          topic: '场地',
          turn: 'before',
          queuedFrom: 'before',
          at: 1,
          sent: true,
          marker,
          status: '待核实',
          delivery: 'unknown'
        }
      ]
    }
  })
  writeFileSync(join(root, 'projects.json'), JSON.stringify(projects))
  const calls = []
  const checked = new Set()
  let observed = 'blocked'
  let reads = 0
  wss.on('connection', (client) =>
    client.on('message', (raw) => {
      const { id, method, params: p } = JSON.parse(raw.toString())
      const reply = (result) => client.send(JSON.stringify({ id, result }))
      if (method === 'initialize') return reply({})
      if (method === 'initialized') return
      const i = ids.indexOf(p.threadId)
      if (method === 'thread/queue/list') {
        checked.add(i)
        return reply({
          data: [{ input: [{ type: 'text', text: i === 2 ? '别人的消息' : marker + ' 到期复查' }] }],
          nextCursor: i === 3 ? 'more' : null
        })
      }
      if (method === 'thread/goal/get') {
        if (i === 2) {
          reads++
          return reply({ goal: observed ? { threadId: p.threadId, status: observed } : null })
        }
        return reply({ goal: { threadId: p.threadId, status: i === 1 ? 'paused' : 'blocked' } })
      }
      if (method === 'thread/turns/list')
        return reply({ data: [{ id: i === 4 ? 'later' : 'before', status: 'completed' }] })
      calls.push([method, i])
      reply({})
    })
  )
  // PATH 内没有 CLI。如果尝试另开执行进程，无法通过。
  const web = spawn(process.execPath, ['web.ts'], {
    env: { PORT: '0', CODEX_HOME: root, PMC_DIR: root, PATH: root }
  })
  t.after(async () => {
    web.kill()
    for (const client of wss.clients) client.terminate()
    wss.close()
    server.close()
    rmSync(root, { recursive: true, force: true })
  })
  const [line] = await once(web.stdout, 'data')
  const url = line.toString().trim().split(' ').at(-1)
  for (let i = 0; i < 80; i++) {
    const rows = await (await fetch(url + '/api')).json()
    if (checked.size === ids.length && calls.length && rows[1].state?.error && rows[4].state?.error) break
    await new Promise((r) => setTimeout(r, 30))
  }
  assert.equal(checked.size, 5)
  // 原生入口暂停、清除目标，不产生新回合，日志也没有变化。
  const project = async () => (await (await fetch(url + '/api')).json())[2]
  assert.equal((await project()).goal.status, 'blocked')
  assert.equal(reads, 1)
  for (const status of ['paused', null]) {
    observed = status
    for (const client of wss.clients)
      if (client.readyState === 1)
        client.send(
          JSON.stringify({
            method: status ? 'thread/goal/updated' : 'thread/goal/cleared',
            params: { threadId: ids[2], goal: status && { status } }
          })
        )
    const view = await project()
    assert.equal(view.goal?.status, status || undefined)
    assert.equal(view.last.turn, 'before')
    assert.equal(view.last.objective, status ? '整理名单' : '')
    assert.equal(view.canResume, false)
  }
  assert.equal(reads, 3)
  assert.deepEqual(calls, [['thread/resume', 0]])
})

test('只读 V3 评审和历史，来源未知不显示零，查询不连接项目或派工', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-ledger-'))
  const browser = await openBrowser()
  const fixture = join(root, 'fixture')
  const row = (id) => ({
    id, kind: 'gitlab_mr', title: '修订稿 ' + id, uri: 'https://example.org/' + id,
    delivery: { verification: 'historical' }, snapshot: { revision: 'abcdef1234' }
  })
  const empty = { items: [], coverage: { state: 'confirmed', confirmed_zero: true } }
  const data = {
    discovery: { items: [
      { provider: 'gitlab', configured: true, discovery_coverage: 'confirmed', last_success_at: '2026-02-01T03:04:00Z' },
      { provider: 'gerrit', configured: true, discovery_coverage: 'error', last_success_at: '2026-01-15T05:13:00Z',
        last_error: 'server debug text', status: 'error' }
    ] },
    review: { items: [row('first')], next_cursor: 'more', coverage: { state: 'partial' } },
    more: { items: [row('second')], coverage: { state: 'partial' } },
    ready: { ...empty, coverage: { state: 'confirmed', confirmed_zero: false } },
    config: { server: 'http://127.0.0.1:8080' },
    search: { items: [{ kind: 'work', id: 'W_1', title: '展览手册' }], next_cursor: 'next' },
    next: { items: [{ kind: 'update', id: 'U_2', status: 'decision', title: '保留纸质版' }] }
  }
  writeFileSync(fixture, JSON.stringify(data))
  writeFileSync(join(root, 'pmc'), '#!' + process.execPath + `
const fs=process.getBuiltinModule('node:fs'), args=process.argv.slice(2), root=process.env.PMC_DIR
const get=(name)=>args[args.indexOf(name)+1]
const key=args.includes('--cursor')?get('--cursor'):args[0]==='delivery'?
  get('--audience')==='review' && get('--view')==='open'?'review':get('--view'):args[0]
const result=JSON.parse(fs.readFileSync(root+'/fixture','utf8'))[key]
if(!result) process.exit(1)
console.log(JSON.stringify(result))`, { mode: 0o700 })
  writeFileSync(join(root, 'codex'), '#!' + process.execPath +
    '\nprocess.getBuiltinModule("node:fs").writeFileSync(process.env.PMC_DIR+"/called","")', { mode: 0o700 })
  const server = spawn(process.execPath, ['web.ts'], {
    env: { PMC_DIR: root, CODEX_HOME: root, PATH: root, PORT: '0' }
  })
  t.after(async () => {
    server.kill()
    await browser.close()
    rmSync(root, { recursive: true, force: true })
  })
  const [line] = await once(server.stdout, 'data')
  const page = await browser.newPage({ viewport: { width: 375, height: 812 } })
  page.setDefaultTimeout(6000)
  await page.goto(line.toString().trim().split(' ').at(-1))
  const inbox = page.locator('#review-actions')
  assert.match(await inbox.innerText(), /待我评审\s*已知 2/)
  assert.match(await inbox.innerText(), /可合入\s*待核实/)
  assert.match(await inbox.innerText(), /旧评审仅供参考/)
  assert.match(await inbox.innerText(), /GitLab.*已同步/)
  assert.match(await inbox.innerText(), /Gerrit.*同步失败.*2026\/1\/15/)
  assert.doesNotMatch(await inbox.innerText(), /server debug text/)
  assert.equal(await inbox.locator('a').last().getAttribute('href'), 'https://example.org/second')
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  writeFileSync(fixture, JSON.stringify({ ...data, discovery: null, ready: empty, review: null }))
  await inbox.getByText('刷新评审').click()
  await inbox.getByText('读取失败').waitFor()
  assert.match(await inbox.innerText(), /可合入\s*台账 0.*来源待核实/)
  assert.doesNotMatch(await inbox.innerText(), /Gerrit/)
  writeFileSync(fixture, JSON.stringify({ ...data, review: empty, ready: empty }))
  await inbox.getByText('刷新评审').click()
  await inbox.getByText(/Gerrit.*同步失败/).waitFor()
  assert.doesNotMatch(await inbox.innerText(), /待我评审\s*0|可合入\s*0/)
  writeFileSync(fixture, JSON.stringify({ ...data, review: empty, ready: empty,
    discovery: { items: [{ ...data.discovery.items[0], status: 'disabled' }] } }))
  await inbox.getByText('刷新评审').click()
  await inbox.getByText(/GitLab.*自动同步已停/).waitFor()
  assert.doesNotMatch(await inbox.innerText(), /待我评审\s*0|可合入\s*0/)
  writeFileSync(fixture, JSON.stringify({ ...data, review: empty, ready: empty,
    discovery: { items: [data.discovery.items[0]] } }))
  await inbox.getByText('刷新评审').click()
  await inbox.getByText(/待我评审\s*0/).waitFor()
  assert.match(await inbox.innerText(), /可合入\s*0/)
  await page.click('#find')
  await page.fill('#query', '纸质版')
  await page.press('#query', 'Enter')
  await page.getByText('更多台账记录').click()
  const results = page.locator('#ledger-results')
  await results.getByText('决定').waitFor()
  assert.match(await results.innerText(), /展览手册/)
  assert.equal(await results.locator('a').last().getAttribute('href'), 'http://127.0.0.1:8080/#overview/update/U_2')
  assert.equal(existsSync(join(root, 'projects.json')), false)
  assert.equal(existsSync(join(root, 'called')), false)
})

test('离开后只读核实旧结论，普通回复和交付不混算，原会话仍能忙别的', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-return-'))
  mkdirSync(join(root, 'sessions'))
  const id = randomUUID()
  const past = randomUUID()
  const names = [{ id, past: [past], name: '展会' }]
  writeFileSync(join(root, 'projects.json'), JSON.stringify(names))
  const evidence = join(root, 'counts.json')
  writeFileSync(evidence, '{"south":27}')
  const write = (thread, events) => writeFileSync(join(root, 'sessions', 'rollout-demo-' + thread + '.jsonl'),
    JSON.stringify({ type: 'session_meta', payload: { cwd: root } }) + '\n' +
    events.map(payload => JSON.stringify({
      type: 'event_msg', timestamp: new Date().toISOString(), payload
    })).join('\n') + '\n')
  write(past, [
    { type: 'task_started', turn_id: 'old' },
    { type: 'user_message', turn_id: 'old', message: '哪些入口的计数可以对外公布？' },
    { type: 'task_complete', turn_id: 'old', last_agent_message: '只核对了南门两批样本，不能推算总人数。见 [样本](counts.json)' }
  ])
  write(id, [
    { type: 'task_started', turn_id: 'checked' },
    { type: 'user_message', turn_id: 'checked', message: '核实东门的设备。' },
    { type: 'task_complete', turn_id: 'checked', last_agent_message: '尚缺夜间样本。\n【交付】东门手工记录已核实，见 east.csv' },
    { type: 'task_started', turn_id: 'busy' },
    { type: 'user_message', turn_id: 'busy', message: '整理明天的安排。' }
  ])
  const browser = await openBrowser()
  const server = spawn(process.execPath, ['web.ts'], {
    env: { PORT: '0', PMC_DIR: root, CODEX_HOME: root, PATH: root }
  })
  t.after(async () => {
    server.kill()
    await browser.close()
    rmSync(root, { recursive: true, force: true })
  })
  const [line] = await once(server.stdout, 'data')
  const page = await browser.newPage({ viewport: { width: 390, height: 844 } })
  page.setDefaultTimeout(4000)
  const writes = []
  page.on('request', req => { if (req.method() !== 'GET') writes.push(req.url()) })
  await page.goto(line.toString().trim().split(' ').at(-1))
  await page.click('#outcomes')
  await page.locator('#total', { hasText: '共 2 条' }).waitFor()
  const search = async query => {
    await page.fill('#query', query)
    await page.press('#query', 'Enter')
    await page.locator('#hits', { hasText: query }).waitFor()
  }
  await search('夜间样本')
  await page.locator('#total', { hasText: '共 1 条' }).waitFor()
  assert.match(await page.innerText('#hits'), /东门手工记录/)
  await search('对外公布')
  assert.match(await page.innerText('#hits'), /南门两批样本，不能推算总人数/)
  assert.match(await page.innerText('#hits'), /未标明交付/)
  assert.doesNotMatch(await page.innerText('#hits'), /明天的安排|核实东门/)
  assert.equal(await page.getAttribute('#hits a', 'href'), 'codex://threads/' + past)
  const report = page.locator('#hits .file-link', { hasText: '样本' })
  assert.equal(await report.getAttribute('title'), 'counts.json')
  await report.click()
  await page.locator('#evidence pre', { hasText: '"south":27' }).waitFor()
  assert.match(await page.innerText('#evidence'), /当前文件/)
  await page.keyboard.press('Escape')
  writeFileSync(evidence, '{"south":31}')
  await report.click()
  await page.locator('#evidence pre', { hasText: '"south":31' }).waitFor()
  assert.match(await page.innerText('#evidence'), /回复后有修改/)
  assert.ok(await page.locator('#evidence').evaluate(el => el.scrollWidth <= el.clientWidth + 1))
  await page.keyboard.press('Escape')
  await page.click('button:text("只看交付")')
  await page.locator('#total', { hasText: '共 0 条' }).waitFor()
  await page.click('#close')
  await page.locator('.outcome button', { hasText: 'east.csv' }).click()
  await page.locator('#evidence', { hasText: '无法读取' }).waitFor()
  await page.keyboard.press('Escape')
  await page.locator('.outcome summary').click()
  await page.locator('.outcome .original', { hasText: '核实东门的设备' }).waitFor()
  assert.doesNotMatch(await page.innerText('.outcome .original'), /明天的安排/)

  // 日常结论和补样分散在两轮普通回复中。全程不用搜关键词或另开会话。
  mkdirSync(join(root, 'proof'))
  const repo = join(root, 'repo')
  mkdirSync(repo)
  const reportPath = join(root, 'proof', 'sample.md')
  const dataPath = join(root, 'proof', 'sample.json')
  writeFileSync(reportPath, '只计白天入场')
  writeFileSync(dataPath, '{"window":"day"}')
  writeFileSync(join(root, 'sample.md'), '旧版全天统计')
  writeFileSync(join(repo, 'sample.json'), '{"window":"other"}')
  const sources = '[sample.md](<' + reportPath + '>) · [分时结果](<' + dataPath + '>)'
  appendFileSync(join(root, 'sessions', 'rollout-demo-' + id + '.jsonl'), [
    { type: 'task_complete', turn_id: 'busy', last_agent_message: '已对照分时段的入场记录。'.repeat(18) + '补了九个边界样本，明细见 counts.json' },
    { type: 'task_started', turn_id: 'summary' },
    { type: 'user_message', turn_id: 'summary', message: '是否可以合计？' },
    // 命令在项目子目录执行，两份材料仍按会话工作目录核对。
    { type: 'exec_command_end', turn_id: 'summary', cwd: repo, exit_code: 0 },
    { type: 'task_complete', turn_id: 'summary', last_agent_message: '【无需你】建议先分开。东门已经完成两批样本的复核，南门只有部分手工数据。白天的入场数可用，夜间仍缺记录。不能公布全天总数。\n\n' + sources }
  ].map(payload => JSON.stringify({ type: 'event_msg', timestamp: new Date().toISOString(), payload }) + '\n').join(''))
  await page.reload()
  await page.locator('#cards', { hasText: '建议先分开' }).waitFor()
  const links = page.locator('#cards article > .copy .file-link')
  assert.deepEqual(await links.allTextContents(), ['sample.md', '分时结果'])
  assert.ok(await links.last().evaluate(el => el.getBoundingClientRect().bottom <= el.parentElement.getBoundingClientRect().bottom + 1),
    '窄屏不能截去结论的适用范围和报告入口')
  for (const [link, file] of [[links.first(), reportPath], [links.last(), dataPath]]) {
    await link.click()
    assert.equal(await page.locator('#evidence pre').textContent(), readFileSync(file, 'utf8'))
    await page.keyboard.press('Escape')
  }
  await page.click('#cards button:text("展会")')
  await page.click('#result summary:text("上一条回复")')
  await page.locator('#result .original', { hasText: '九个边界样本' }).waitFor()
  await page.locator('#result .original .file-link').click()
  await page.locator('#evidence pre', { hasText: '"south":31' }).waitFor()
  assert.deepEqual(writes, [])
})

test('从交付回看七轮经过，能区分中途补充、评审和复查，查看不发消息', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-path-'))
  const id = randomUUID()
  mkdirSync(join(root, 'sessions'))
  writeFileSync(join(root, 'projects.json'),JSON.stringify([{ id, name: '编校', observedReply:'' }]))
  writeFileSync(join(root,'proof.md'),'彩样还缺封底')
  const events=[{type:'thread_goal_updated',goal:{status:'active',objective:'核对内页和封面，等排版回执'}}]
  for (const [turn_id, trigger, inputs, answer] of [
    ['a','goal',[],'原稿收齐。'],
    ['b','goal',['改用二版样张'],'【交付】改动已标注。'],
    ['c','exec',['等校对意见'],null],
    ['d','queue',['[PMC-review-abc] 有排版意见\n内部提示\n[]'],'【交付】校对完成。'],
    ['e','queue',['[PMC-check-f01] 到期复查 · 印样\n内部提示'],'【等待外部】印样｜排版仍未完成'],
    ['f','queue',['印样已发出。'],'印样已核对。'],
    ['g','exec',['确认格式'],'【无需你】已核对。\n【交付】定稿可用。\n【已结】导言｜修订仍由编辑负责。\n【等待外部】印样｜等封底，见 [校对记录](proof.md)']
  ]) {
    events.push({type:'task_started',turn_id,turn_attribution:{turn_trigger:trigger}},
      ...inputs.map(message=>({type:'user_message',turn_id,message})),
      {type:answer?'task_complete':'turn_aborted',turn_id,last_agent_message:answer})
  }
  const file = join(root, 'sessions', 'rollout-test-' + id + '.jsonl')
  writeFileSync(file,JSON.stringify({type:'session_meta',payload:{cwd:root}})+'\n'+
    events.map(payload=>JSON.stringify({type:'event_msg',timestamp:new Date().toISOString(),payload})).join('\n')+'\n')
  const browser=await openBrowser()
  const server=spawn(process.execPath,['web.ts'],{env:{PORT:'0',PMC_DIR:root,CODEX_HOME:root,PATH:root}})
  t.after(async()=>{server.kill();await browser.close();rmSync(root,{recursive:true,force:true})})
  const base=(await once(server.stdout,'data'))[0].toString().trim().split(' ').at(-1)
  const page=await browser.newPage({viewport:{width:390,height:810}})
  let writes=0
  page.on('request', r=>{if(r.method()!=='GET')writes++})
  page.setDefaultTimeout(3000)
  await page.goto(base)
  await page.locator('#cards').getByText(/修订仍由编辑负责/).waitFor()
  await page.locator('#cards .waiting .file-link').click()
  assert.equal(await page.locator('#evidence pre').innerText(),'彩样还缺封底')
  await page.keyboard.press('Escape')
  await page.click('#cards button:text("编校")')
  const turns=page.locator('.turns')
  await turns.locator(':scope > summary').click()
  await turns.getByText(/改用二版样张/).first().waitFor()
  const text=await turns.innerText()
  for(const item of ['核对内页和封面','轮内有补充','已中断','有排版意见','到期复查 · 印样','印样已发出'])assert.ok(text.includes(item),item)
  assert.doesNotMatch(text,/内部提示|自动续接|人工催/)
  await turns.locator('div').filter({hasText:'改用二版样张'}).first().locator('.original summary').click()
  await turns.getByText('当时的输入').waitFor()
  assert.equal(writes,0)
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth>innerWidth),false)
  const last=(await (await fetch(base+'/api')).json())[0].last
  assert.equal(last.recent.length,5)
  assert.equal(last.turns,undefined)
  assert.equal(last.turnCount,7)
  const earlier = base+'/history?id='+id+'&before=c'
  // 翻页时负责人又有进展，不能把新回复挤入正在回看的那一段。
  appendFileSync(file,JSON.stringify({type:'event_msg',payload:{type:'task_started',turn_id:'h'}})+'\n')
  assert.deepEqual((await (await fetch(earlier)).json()).map(r=>r.turn),['b','a'])
  assert.equal((await fetch(earlier.replace(id,randomUUID()))).status,400)
  const refresh=turns.getByText('有新进展，更新经过')
  await refresh.waitFor({timeout:7000})
  assert.equal(await turns.getByText('当时的输入').isVisible(),true)
  await refresh.click()
  await turns.getByText('未见结束记录').waitFor()

  // 只记得当初目标中的词，也能在默认搜索里找到当时的回复。
  await page.click('#find')
  await page.fill('#query','核对内页')
  await page.press('#query','Enter')
  await page.locator('#hits', {hasText:'核对内页'}).waitFor()
  assert.match(await page.innerText('#hits'),/原稿收齐/)
  assert.doesNotMatch(await page.innerText('#hits'),/定稿可用|内部提示/)
  assert.equal(writes,0)
})

test('工作台失联时能回原会话，重连后只读回交付和待办，不补发草稿', async t => {
  const browser = await openBrowser()
  t.after(() => browser.close())
  const page = await browser.newPage({ viewport: { width: 390, height: 810 } })
  page.setDefaultTimeout(7000)
  const id = randomUUID()
  const project = { id, name: '名册核验', state: { running: true, inTurn: true, turnId: 'a', status: 'active', approvals: [] },
    last: { turn: 'a', busy: true, recent: [], objective: '核实人数', earlierDeliveries: [] } }
  let offline = false, writes = 0
  await page.route('http://127.0.0.1/**', route => {
    const req = route.request()
    if (req.method() !== 'GET') writes++
    if (offline) return route.abort('connectionrefused')
    const path = new URL(req.url()).pathname
    if (path === '/api') return route.fulfill({ json: [project] })
    if (path === '/reviews') return route.fulfill({ body: 'null', contentType: 'application/json' })
    const files = { '/': 'index.html', '/app.js': 'public/app.js', '/style.css': 'ui/style.css' }
    return files[path] ? route.fulfill({ path: files[path] }) : route.abort()
  })
  await page.goto('http://127.0.0.1/')
  await page.locator('#cards').getByText('目标推进中').waitFor()
  await page.locator('#cards button').first().click()
  await page.fill('#task', '核实后再归档')
  offline = true
  await page.locator('#error').waitFor()
  assert.match(await page.innerText('#error'), /原会话/)
  assert.doesNotMatch(await page.innerText('body'), /目标推进中|PMC 托管|本地服务继续运行/)
  assert.equal(await page.getAttribute('#thread', 'href'), 'codex://threads/' + id)
  await page.click('nav button:text("工作台")')
  assert.doesNotMatch(await page.innerText('body'), /目标推进中|PMC 托管|待你回应\s*0/)
  assert.match(await page.innerText('#cards'), /核实人数/)
  delete project.state
  Object.assign(project.last, { busy: false, handoff: 'action', result: '【需要你】请确认四人名单。' })
  offline = false
  await page.locator('#cards').getByText(/请确认四人名单/).waitFor()
  await page.getByText(/本机未接入评审台账/).waitFor()
  assert.match(await page.innerText('#counts'), /待你回应\s*1/)
  await page.locator('#cards button').first().click()
  assert.equal(await page.inputValue('#task'), '核实后再归档')
  assert.equal(writes, 0)
})
