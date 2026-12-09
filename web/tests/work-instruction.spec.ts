import { expect, test, type APIRequestContext, type Locator, type Page } from '@playwright/test'

function workAPI(request: APIRequestContext) {
  const headers = { Authorization: 'Bearer browser-test-token' }
  async function get(path: string) {
    const response = await request.get('/api/v1' + path, { headers })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  async function post(path: string, data: object) {
    const response = await request.post('/api/v1' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  return { get, post }
}

async function connect(page: Page, route: string) {
  await page.goto(route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
}

async function openRun(page: Page, button: Locator, id: string) {
  await expect(button).toBeVisible()
  await button.click()
  await expect(page).toHaveURL(new RegExp('/run/' + id + '$'))
  await expect(page.getByRole('dialog').getByText(id, { exact: true }).first()).toBeVisible()
  await page.getByRole('button', { name: '关闭详情' }).click()
}

async function showExecutionOptions(section: Locator) {
  if (!await section.getByRole('button', { name: '请 Worker 执行' }).isVisible()) {
    await section.getByLabel('执行选项').click()
  }
}

test('Work detail isolates questions, drafts, approvals and retry receipts on the original cards', async ({ page, request }) => {
  const { get, post } = workAPI(request)
  const a = await post('/work', { title: '补充验收甲卡', outcome: '清点甲库样单' })
  const b = await post('/work', { title: '补充验收乙卡', outcome: '清点乙库样单' })
  const global = await post('/manager/chat/messages', {
    request_id: 'global-' + b.id, focus: { kind: 'work', id: b.id }, text: '查看刚打开的交接清单。',
  })
  await expect.poll(async () => (await get('/manager/chat/messages/' + global.id)).state).toBe('answered')
  const before = await get('/manager/chat')
  const runs = async (id: string) => (await get('/runs?target_kind=work&target=' + id)).items
  const pending = async (id: string) => (await get('/pending?target_kind=work&target=' + id)).items
  await connect(page, '/#/work?q=补充验收')

  const section = page.getByRole('region', { name: '补充指令' })
  const input = section.getByRole('textbox', { name: '补充指令' })
  const receipt = section.getByRole('status')
  const close = async () => {
    await page.getByRole('button', { name: '关闭详情' }).click()
  }
  async function open(title: string) {
    await page.getByRole('button', { name: new RegExp(title) }).click()
    await expect(page.getByRole('heading', { name: title })).toBeVisible()
  }

  await open(a.title)
  await input.fill('仅甲卡的草稿')
  await close()
  await open(b.title)
  await expect(input).toBeEmpty()
  await input.fill('这张卡要交付什么？')
  await section.getByRole('button', { name: '发送', exact: true }).click()
  await expect(receipt).toContainText('清点乙库样单')
  await input.fill('仅乙卡的草稿')
  await close()
  await open(a.title)
  await expect(input).toHaveValue('仅甲卡的草稿')
  await expect(receipt).toHaveCount(0)
  let release!: () => void
  const delayed = new Promise<void>(resolve => { release = resolve })
  await page.route('**/manager/chat/messages', async route => {
    const accepted = await route.fetch()
    await delayed
    await route.fulfill({ response: accepted })
  }, { times: 1 })
  await input.fill('这张卡要交付什么？')
  await section.getByRole('button', { name: '发送', exact: true }).click()
  await close()
  await open(b.title)
  await expect(input).toHaveValue('仅乙卡的草稿')
  await expect(receipt).toContainText('清点乙库样单')
  await close()
  await open(a.title)
  await expect(input).toBeDisabled()
  release()
  await expect(input).toBeEmpty()
  await expect(receipt).toContainText('清点甲库样单')
  expect(await runs(a.id)).toHaveLength(0)
  expect(await runs(b.id)).toHaveLength(0)
  expect(await pending(a.id)).toHaveLength(0)
  expect(await pending(b.id)).toHaveLength(0)

  const instruction = '按已批准的范围核对样单。'
  await input.fill(instruction)
  const ids: string[] = []
  page.on('request', req => {
    if (req.method() === 'POST' && req.url().endsWith('/manager/chat/messages')) ids.push(req.postDataJSON().request_id)
  })
  // The Go service commits the first POST but the browser loses its response.
  await page.route('**/manager/chat/messages', async route => {
    expect((await route.fetch()).status()).toBe(202)
    await route.abort()
  }, { times: 1 })
  await showExecutionOptions(section)
  const execute = section.getByRole('button', { name: '请 Worker 执行' })
  await execute.click()
  await showExecutionOptions(section)
  await expect(execute).toBeEnabled()
  await execute.click()
  await expect(receipt.getByRole('button', { name: '本条安排的执行 · 已安排' })).toBeVisible()
  expect(ids).toHaveLength(2)
  expect(ids[0]).toBe(ids[1])
  await expect(receipt).not.toContainText('原生会话')
  await expect(receipt).toContainText('原卡未显示实际模型')
  const [run] = await runs(a.id)
  expect(run).toMatchObject({ target: a.id, role: 'worker', status: 'queued' })
  expect(run.prompt).toContain(instruction)
  await input.fill(instruction)
  await showExecutionOptions(section)
  await execute.click()
  await expect(receipt).toContainText('没有重复派发')
  expect(await runs(a.id)).toHaveLength(1)
  expect(await pending(a.id)).toHaveLength(1)
  expect(await runs(b.id)).toHaveLength(0)
  await close()
  await open(b.title)
  await expect(input).toHaveValue('仅乙卡的草稿')
  await expect(receipt).toContainText('清点乙库样单')
  await page.reload()
  await expect(receipt).toContainText('清点乙库样单')
  expect((await get('/work?q=补充验收')).items.map((work: { id: string }) => work.id).sort()).toEqual([a.id, b.id].sort())
  await input.fill(instruction)
  await showExecutionOptions(section)
  await section.getByRole('button', { name: '仅沿用原会话执行' }).click()
  await expect(receipt).toContainText('没有已完成的 Worker 执行可供续用')
  expect(await runs(b.id)).toHaveLength(0)
  expect(await pending(b.id)).toHaveLength(0)
  const after = await get('/manager/chat')
  expect(after.current_focus).toEqual({ kind: 'work', id: b.id })
  expect(after.items.map((t: { id: string }) => t.id)).toEqual(before.items.map((t: { id: string }) => t.id))
})

test('A Work keeps the instruction receipt and current execution linked to their own Runs', async ({ page, request }) => {
  test.setTimeout(60000)
  const { get, post } = workAPI(request)
  const work = await post('/work', { title: '执行入口验收', outcome: '核对执行入口' })
  await connect(page, '/#/work/work/' + work.id)
  const instruction = page.getByRole('region', { name: '补充指令' })
  const receipt = instruction.getByRole('status')
  const current = page.getByRole('group', { name: '当前执行' })
  const dispatch = async () => {
    await instruction.getByRole('textbox').fill('按已批准的范围核对样单。')
    await showExecutionOptions(instruction)
    await instruction.getByRole('button', { name: '请 Worker 执行' }).click()
    await expect(instruction.getByRole('textbox')).toBeEmpty()
  }
  await dispatch()
  await expect(receipt).toContainText('已安排')
  const [original] = (await get('/runs?target_kind=work&target=' + work.id)).items
  await post('/runs/' + original.id + '/cancel', {})
  const other = await post('/runs', { target_kind: 'work', target: work.id, prompt: '从另一入口核对样单' })
  const currentRun = current.getByRole('button', { name: /从另一入口核对样单/ })
  await expect(currentRun).toBeVisible({ timeout: 10000 })
  await expect(receipt).toContainText('本条指令回执')
  await openRun(page, receipt.getByRole('button', { name: /本条安排的执行/ }), original.id)
  await openRun(page, currentRun, other.id)

  await dispatch()
  await expect(receipt).toContainText('没有重复派发')
  await openRun(page, receipt.getByRole('button', { name: /已有执行/ }), other.id)
  await instruction.getByRole('textbox').fill('这张卡要交付什么？')
  await instruction.getByRole('button', { name: '发送', exact: true }).click()
  await expect(receipt).toContainText('本卡验收目标')
  await expect(receipt.getByRole('button')).toHaveCount(0)
  await openRun(page, currentRun, other.id)
  await post('/runs/' + other.id + '/cancel', {})
  await expect(currentRun).toHaveCount(0, { timeout: 10000 })
  const later = await post('/runs', { target_kind: 'work', target: work.id, prompt: '空列表后新安排' })
  const restored = current.getByRole('button', { name: /空列表后新安排/ })
  await expect(restored).toBeVisible({ timeout: 10000 })
  await openRun(page, restored, later.id)
  await post('/runs/' + later.id + '/takeover', {})
  await dispatch()
  await expect(receipt).toContainText('先前执行尚未核对')
  await openRun(page, receipt.getByRole('button', { name: /查看阻塞执行/ }), later.id)
})

test('A queued replacement and its blocking Run each open the corresponding detail', async ({ page, request }) => {
  const { post } = workAPI(request)
  const work = await post('/work', { title: '原卡等待回执' })
  const target = { target_kind: 'work', target: work.id }
  const prior = await post('/runs', { ...target, prompt: '先前的执行', cwd: '/tmp' })
  const replacement = await post('/runs', { ...target, prompt: '替换后等待的执行', cwd: '/' })
  expect(prior.id).not.toBe(replacement.id)
  await page.clock.setFixedTime(new Date('2026-01-02T10:20:00Z'))
  const created_at = '2026-01-02T10:00:00Z'
  const started_at = '2026-01-02T10:08:00Z'
  const waiting = { code: 'active_scope', run_id: prior.id }
  const queued = { ...replacement, created_at, waiting, model_selection: null }
  const running = { ...prior, status: 'running', started_at, manual_hold: true, model_selection: { model: 'fixture-selected', effort: 'high' } }
  await page.route(url => url.pathname.endsWith('/runs') && url.searchParams.get('active') === 'true' && url.searchParams.get('target') === work.id,
    route => route.fulfill({ json: { items: [queued, running] } }))
  await page.route(url => url.pathname.endsWith('/runs/' + replacement.id), route => route.fulfill({ json: queued }))
  await page.route(url => url.pathname.endsWith('/manager/chat') && url.searchParams.get('detail_work_id') === work.id,
    route => route.fulfill({ json: { items: [{
      state: 'dispatched', text: '按新要求继续', reply: '新执行等待先前执行收尾。', disposition: 'waiting_previous_attempt',
      run_id: replacement.id, blocking_run_id: prior.id, worker: { status: 'queued', started: false },
    }] } }))
  await connect(page, '/#/work/work/' + work.id)
  const current = page.getByRole('group', { name: '当前执行' })
  await expect(current).toContainText('等待当前执行收尾')
  await expect(current).toContainText('已选 fixture-selected · high')
  await expect(current).toContainText('模型未上报')
  await expect(current).toContainText('排队 20 分钟')
  await expect(current).toContainText('本次执行 12 分钟')
  await page.clock.setFixedTime(new Date('2026-01-02T10:21:00Z'))
  await expect(current).toContainText('排队 21 分钟', { timeout: 10_000 })
  await expect(current).toContainText('本次执行 13 分钟')
  const held = current.getByRole('button', { name: /先前的执行/ })
  await expect(held).toContainText('执行中')
  await expect(held).toContainText('手动接管')
  await current.getByRole('button', { name: /替换后等待的执行/ }).click()
  await expect(page).toHaveURL(new RegExp('/run/' + replacement.id + '$'))
  const detail = page.getByRole('dialog', { name: '执行详情' })
  await expect(detail.getByText('排队 21 分钟', { exact: true })).toBeVisible()
  await page.clock.setFixedTime(new Date('2026-01-02T10:22:00Z'))
  await expect(detail.getByText('排队 22 分钟', { exact: true })).toBeVisible({ timeout: 10_000 })
  await page.getByRole('button', { name: '关闭详情' }).click()
  await openRun(page, current.getByRole('button', { name: /查看阻塞执行/ }), prior.id)
  const receipt = page.getByRole('region', { name: '补充指令' }).getByRole('status')
  await openRun(page, receipt.getByRole('button', { name: /本条安排的执行/ }), replacement.id)
  await openRun(page, receipt.getByRole('button', { name: /阻塞执行/ }), prior.id)
})

test('Work asks for the optional display wording and shows it on the original card', async ({ page, request }) => {
  const work = await workAPI(request).post('/work', { title: '表达偏好验收' })
  await page.route(url => url.pathname.endsWith('/manager/chat') && url.searchParams.get('detail_work_id') === work.id, route => {
    const display = new URL(route.request().url()).searchParams.get('include_display') === 'true'
    return route.fulfill({ json: { items: [{
      id: 'MC_wording', state: 'answered', text: '请简述', reply: '原始事实答复',
      display_reply: display ? '先给结论的答复' : undefined,
    }] } })
  })
  await connect(page, '/#/work/work/' + work.id)
  const card = page.getByRole('region', { name: '补充指令' })
  await expect(card.getByText('先给结论的答复', { exact: true })).toBeVisible()
  await expect(card.getByText('原始事实答复', { exact: true })).toHaveCount(0)
})

test('a settled Work receipt stays idle and refreshes when its drawer returns to the foreground', async ({ page, context, request }) => {
  const { get, post } = workAPI(request)
  const work = await post('/work', { title: '原卡继续核对回执' })
  // Supply only the historical receipt. Both tabs submit and read the new Run from PMC.
  let release!: () => void
  const delayed = new Promise<void>(resolve => { release = resolve })
  const isReceipt = (url: URL) => url.pathname.endsWith('/manager/chat') && url.searchParams.get('detail_work_id') === work.id && url.searchParams.get('limit') === '1'
  let reads = 0
  page.on('request', req => { if (isReceipt(new URL(req.url()))) reads++ })
  await page.clock.install()
  await context.route(isReceipt,
    async route => {
      const response = await route.fetch()
      const history = await response.json()
      if (history.items.length) {
        if (route.request().frame().page() !== page) await delayed
        return route.fulfill({ response })
      }
      return route.fulfill({ json: { ...history, items: [{
        id: 'MC_prior', text: '上次已完成的核对', reply: '已记录上次的交接', state: 'dispatched',
        run_id: 'R_prior', worker: { status: 'finished', started: true },
      }] } })
    })
  const path = '/#/work/work/' + work.id
  await connect(page, path)
  const receipt = page.getByRole('region', { name: '补充指令' }).getByRole('status')
  await expect(receipt).toContainText('已结算')
  const settledReads = reads
  const activeRunPoll = page.waitForResponse(res => {
    const url = new URL(res.url())
    return url.pathname.endsWith('/runs') && url.searchParams.get('active') === 'true' && url.searchParams.get('target') === work.id
  })
  await page.clock.fastForward(12000)
  await activeRunPoll
  expect(reads).toBe(settledReads)
  await page.getByRole('dialog', { name: '工作详情' }).getByRole('button', { name: '打开 Manager Chat' }).click()

  const other = await context.newPage()
  await other.goto(path)
  const instruction = other.getByRole('region', { name: '补充指令' })
  await expect(instruction.getByRole('status')).toContainText('已结算')
  await instruction.getByRole('textbox').fill('按已批准的范围核对样单。')
  await showExecutionOptions(instruction)
  await instruction.getByRole('button', { name: '请 Worker 执行' }).click()
  try {
    await expect(instruction.getByRole('status')).toContainText('按已批准的范围核对样单。')
    await expect(instruction.getByRole('status')).not.toContainText('已结算')
  } finally {
    release()
  }
  await expect(instruction.getByRole('status')).toContainText('已安排')
  const [run] = (await get('/runs?target_kind=work&target=' + work.id)).items
  expect(run.status).toBe('queued')
  await other.close()
  await page.getByRole('button', { name: '最小化 Manager Chat' }).click()
  await expect(page.getByRole('group', { name: '当前执行' })).toContainText('核对样单', { timeout: 10000 })
  await expect(receipt).toContainText('按已批准的范围核对样单。', { timeout: 10000 })
  await expect(receipt).not.toContainText('已结算')
  await expect(receipt).toContainText('排队中')
  await openRun(page, receipt.getByRole('button', { name: /本条安排的执行/ }), run.id)
})

test('the Work receipt labels the selected Worker default and links to execution details', async ({ page, request }) => {
  const { get, post } = workAPI(request)
  const work = await post('/work', { title: '原卡模型来源' })
  const settings = '/settings/models'
  const original = await get(settings)
  const headers = { Authorization: 'Bearer browser-test-token' }
  const preset = { id: 'receipt-worker', profile: 'codex', model: 'fixture-selected' }
  const saved = await request.patch('/api/v1' + settings, { headers, data: {
    revision: original.revision, presets: [preset], defaults: { worker: preset.id },
  } })
  expect(saved.ok(), await saved.text()).toBeTruthy()
  try {
    await connect(page, '/#/work/work/' + work.id)
    const section = page.getByRole('region', { name: '补充指令' })
    await section.getByRole('textbox').fill('按已批准的范围核对样单。')
    await showExecutionOptions(section)
    await section.getByRole('button', { name: '请 Worker 执行' }).click()
    const receipt = section.getByRole('status')
    await expect(receipt).toContainText('已安排')
    const [run] = (await get('/runs?target_kind=work&target=' + work.id)).items
    expect(run.model_selection).toMatchObject({ model: preset.model, source: 'role_default' })
    await expect(receipt).toContainText('已选 fixture-selected（角色默认预设）')
    await expect(receipt).toContainText('原卡未显示实际模型')
    await receipt.getByRole('button', { name: /本条安排的执行/ }).click()
    await expect(page).toHaveURL(new RegExp('/run/' + run.id + '(?:[?]|$)'))
    const detail = page.getByRole('dialog', { name: '执行详情' })
    await expect(detail.getByText(preset.model, { exact: true })).toBeVisible()
    await expect(detail.getByText('本次执行记录未上报', { exact: true })).toBeVisible()
    await expect(detail.getByText('暂无用量或账单记录', { exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '取消排队', exact: true })).toBeVisible()
  } finally {
    const { revision } = await get(settings)
    const restored = await request.patch('/api/v1' + settings, { headers, data: { ...original, revision } })
    expect(restored.ok(), await restored.text()).toBeTruthy()
  }
})

test('the Work drawer keeps its composer on the original card and submits once after composition', async ({ page, context, request }) => {
  const { post, get } = workAPI(request)
  const work = await post('/work', { title: '核对文档目录', outcome: '检查样本文档。\n'.repeat(80) })
  const sends: object[] = []
  page.on('request', req => {
    if (req.method() === 'POST' && req.url().endsWith('/manager/chat/messages')) sends.push(req.postDataJSON())
  })
  await page.setViewportSize({ width: 390, height: 750 })
  await connect(page, '/#/work/work/' + work.id)
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  const instruction = drawer.getByRole('textbox', { name: '补充指令' })
  await expect(instruction).toBeInViewport()
  const path = page.url()
  await instruction.fill('仅限本次登录的草稿')
  const settings = await context.newPage()
  await settings.goto('/#/settings')
  await settings.getByRole('button', { name: '退出登录' }).click()
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await expect(login).toBeVisible()
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
  await expect(instruction).toHaveValue('')
  expect(sends).toEqual([])
  const body = drawer.locator('.drawer-main')
  const scroll = await body.evaluate(el => { el.scrollTop = 80; return el.scrollTop })
  expect(scroll).toBeGreaterThan(0)
  await instruction.fill('这张卡')
  await instruction.dispatchEvent('keydown', { key: 'Enter', isComposing: true })
  await instruction.press('Control+Enter')
  await expect(instruction).toHaveValue('这张卡\n')
  expect(sends).toEqual([])
  await instruction.press('End')
  await page.keyboard.insertText('要交付什么？')
  let release!: () => void
  const delayed = new Promise<void>(resolve => { release = resolve })
  await page.route('**/manager/chat/messages', async route => {
    await delayed
    await route.continue()
  }, { times: 1 })
  await instruction.press('Enter')
  try {
    await expect(instruction).toBeDisabled()
    await expect(drawer.getByRole('button', { name: '发送中…' })).toBeDisabled()
    await instruction.dispatchEvent('keydown', { key: 'Enter', repeat: true })
  } finally {
    release()
  }
  await expect(drawer.getByRole('status')).toContainText('本条指令回执')
  expect(sends).toHaveLength(1)
  expect(sends[0]).toMatchObject({ text: '这张卡\n要交付什么？', detail_work_id: work.id, allow_dispatch: false })
  await expect(page).toHaveURL(path)
  expect(await body.evaluate(el => el.scrollTop)).toBe(scroll)
  expect((await get('/runs?target=' + work.id)).items).toHaveLength(0)
})

test('execution details show Codex token counts for one attempt, with cache and reasoning as subsets', async ({ page, request }) => {
  const { post } = workAPI(request)
  const work = await post('/work', { title: '用量回执样本' })
  const run = await post('/runs', { target_kind: 'work', target: work.id, prompt: '核对样本' })
  let usage: Record<string, number> | undefined
  await page.route(url => url.pathname.endsWith('/runs/' + run.id), route => route.fulfill({ json: {
    ...run, profile: 'codex', status: usage ? 'finished' : 'running',
    ended_at: usage ? '2026-01-02T10:00:00Z' : undefined, codex_usage: usage,
  } }))
  await connect(page, '/#/work/run/' + run.id)
  const detail = page.getByRole('dialog', { name: '执行详情' })
  await expect(detail.getByText('Codex 用量在执行结束后可见（如有上报）')).toBeVisible()

  usage = { input_tokens: 12_345_678, cached_input_tokens: 9_876_543, output_tokens: 32_100, reasoning_output_tokens: 4_321 }
  await detail.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(detail.getByText('Codex 本次尝试上报')).toBeVisible()
  await expect(detail.getByText('输入 12,345,678（含缓存 9,876,543） · 输出 32,100（含推理 4,321） · 合计 12,377,778')).toBeVisible()

  usage = { input_tokens: 0 }
  await detail.getByRole('button', { name: '刷新', exact: true }).click()
  await expect(detail.getByText('输入 0 · 输出 未知', { exact: true })).toBeVisible()
  await expect(detail.getByText(/合计/)).toHaveCount(0)
})
