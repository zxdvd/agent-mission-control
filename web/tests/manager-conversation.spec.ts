import { expect, test, type Page } from '@playwright/test'

const headers = { Authorization: 'Bearer browser-test-token' }

async function connect(page: Page, route = '/#/manager') {
  await page.goto(route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('a normal chat reply is shared across the full and floating views and survives refresh without resending', async ({ page, request }) => {
  const greeting = '你好，持久会话验收。'
  const reply = '你好，可以继续说明你想处理什么。'
  const archived = '切换对话前的历史执行'
  const run = await request.post('/api/v1/runs', { headers, data: { target_kind: 'manager', prompt: archived, independent: true } })
  expect(run.ok(), await run.text()).toBeTruthy()
  let posts = 0
  page.on('request', outgoing => {
    if (outgoing.url().endsWith('/manager/chat/messages') && outgoing.method() === 'POST') posts++
  })
  await connect(page)
  const composer = page.getByRole('textbox', { name: 'Manager 消息' })
  await expect(composer).toBeVisible()
  await expect(page.getByRole('article', { name: archived })).toHaveCount(0)
  await composer.fill(greeting)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: greeting, exact: true })
  await expect(turn.getByText(reply, { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(turn.getByRole('button', { name: '查看工作' })).toHaveCount(0)
  await expect(turn.getByRole('button', { name: '查看执行' })).toHaveCount(0)

  await page.reload()
  await expect(turn.getByText(reply, { exact: true })).toBeVisible()
  await page.getByRole('navigation', { name: '主导航' }).getByText('总览', { exact: true }).click()
  await page.getByRole('button', { name: '打开 Manager Chat' }).click()
  const float = page.getByRole('dialog', { name: 'Manager Chat' })
  await expect(float.getByRole('article', { name: greeting, exact: true })).toHaveCount(1)
  await expect(float.getByText(reply, { exact: true })).toBeVisible()
  expect(posts).toBe(1)
})

test('follow-ups and corrections keep one Work card and permit sends while its Run is outstanding', async ({ page, request }) => {
  await connect(page)
  const composer = page.getByRole('textbox', { name: 'Manager 消息' })
  const send = page.getByRole('button', { name: '发送消息', exact: true })
  const title = '浏览器会话夹具 CR 42'
  async function message(text: string) {
    await composer.fill(text)
    await send.click()
    return page.getByRole('article', { name: text, exact: true })
  }
  const initial = await message('请跟进浏览器会话夹具 CR 42。')
  await expect(initial.getByText(/已创建工作.*并排队执行/)).toBeVisible({ timeout: 15_000 })
  const card = page.getByRole('region', { name: title, exact: true })
  await expect(card.getByText('待执行', { exact: true })).toBeVisible()
  const historyPath = '/api/v1/manager/chat?limit=30'
  const read = async () => (await request.get(historyPath, { headers })).json()
  const active = await read()
  expect(active).toMatchObject({ current_work_id: expect.stringMatching(/^W_/), current_run_id: expect.stringMatching(/^R_/) })

  const status = await message('CR 42 作业运行时，告诉我当前状态。')
  await expect(status.getByText('已收到，在原工作中继续核对。', { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(status.getByRole('region', { name: title })).toHaveCount(0)
  const correction = await message('更正浏览器会话夹具 CR 42，请在原工作里继续。')
  await expect(correction.getByText(/已在原工作下安排执行|已保存新的执行范围并排队/)).toBeVisible({ timeout: 15_000 })
  await expect(card).toHaveCount(1)

  await card.getByRole('button', { name: '查看工作' }).click()
  const work = page.getByRole('dialog', { name: '工作详情' })
  await expect(work.getByRole('heading', { name: title, exact: true })).toBeVisible()
  await expect(page).toHaveURL(new RegExp(`/work/${active.current_work_id}$`))
  await work.getByRole('button', { name: '关闭详情' }).click()
  const updated = await read()
  expect(updated.current_work_id).toBe(active.current_work_id)
  await card.getByRole('button', { name: '查看执行', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/run/${updated.current_run_id}$`))
  await expect(page.getByRole('dialog', { name: '执行详情' })).toBeVisible()
})

test('an open artifact appears as a removable message attachment and the next turn can follow its saved reference', async ({ page, request }) => {
  const created = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://conversation-fixture.invalid/team/checkout/-/merge_requests/560', title: '对话关联的浏览器产物',
  } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const artifact = await created.json()
  await connect(page, `/#/delivery/artifact/${artifact.id}`)
  await page.getByRole('button', { name: '打开 Manager Chat' }).click()
  const float = page.getByRole('dialog', { name: 'Manager Chat' })
  const remove = float.getByRole('button', { name: '移除当前关联' })
  await expect(remove).toBeVisible()
  await expect(float.getByText(artifact.id, { exact: true })).toBeVisible()

  async function send(text: string) {
    await float.getByRole('textbox', { name: 'Manager 消息' }).fill(text)
    const accepted = page.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
    await float.getByRole('button', { name: '发送消息', exact: true }).click()
    const response = await accepted
    expect(response.status(), await response.text()).toBe(202)
    await expect(float.getByRole('article', { name: text }).getByRole('button', { name: '查看关联产物' })).toBeVisible({ timeout: 15_000 })
    return response.request().postDataJSON()
  }
  const first = await send('请记住当前关联产物。')
  expect(first).toMatchObject({ focus: { kind: 'artifact', id: artifact.id }, cwd: '' })
  expect(first).not.toHaveProperty('project_id')
  await remove.click()
  await expect(remove).toHaveCount(0)
  const followup = await send('补充刚才提及产物的背景。')
  expect(followup).not.toHaveProperty('focus')
})

test('earlier pages prepend once and their live Work card updates without resending', async ({ page, request }) => {
  const work = await request.post('/api/v1/work', { headers, data: { title: '分页后的后台工作' } })
  expect(work.ok(), await work.text()).toBeTruthy()
  const { id: workID } = await work.json()
  const run = await request.post('/api/v1/runs', { headers, data: { target_kind: 'work', target: workID, prompt: '离线分页状态夹具' } })
  expect(run.ok(), await run.text()).toBeTruthy()
  const { id: runID } = await run.json()
  const older = { id: 'MC_older', request_id: 'test-older', text: '加载历史工作', state: 'dispatched',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    work_id: workID, work_title: '分页后的后台工作', run_id: runID, run_status: 'running' }
  const recent = { id: 'MC_recent', request_id: 'test-recent', text: '最近一条普通消息', state: 'answered', reply: '最近的普通回复。',
    created_at: '2026-01-01T00:00:00.0001Z', updated_at: '2026-01-01T00:00:00.0001Z' }
  let queries = 0
  let olderQueries = 0
  let runQueries = 0
  let finished = false
  await page.route('**/api/v1/manager/chat?*', async route => {
    queries++
    const cursor = new URL(route.request().url()).searchParams.get('cursor')
    if (cursor) olderQueries++
    await route.fulfill({ json: {
      items: cursor ? [older, recent] : [recent], next_cursor: cursor ? undefined : '27',
      current_run_id: runID, current_work_id: workID,
    } })
  })
  await page.route('**/api/v1/runs/' + runID, async route => {
    runQueries++
    await route.fulfill({ json: { id: runID, status: finished ? 'finished' : 'running',
      checkpoint: finished ? { summary: '分页前排队的事项已核对。' } : undefined } })
  })
  await page.clock.install()
  await connect(page)
  const log = page.getByRole('region', { name: 'Manager 对话记录' })
  const earlier = log.getByRole('button', { name: '加载更早消息' })
  await earlier.click()
  const card = log.getByRole('region', { name: older.work_title })
  await expect(card.getByText('执行中', { exact: true })).toBeVisible()
  await expect.poll(() => runQueries).toBeGreaterThan(0)
  expect(await log.getByRole('article').evaluateAll(items => items.map(item => item.getAttribute('aria-label')))).toEqual([older.text, recent.text])
  expect(olderQueries).toBe(1)
  await expect(earlier).toHaveCount(0)

  finished = true
  await page.clock.fastForward(5100)
  await expect(card.getByText('分页前排队的事项已核对。', { exact: true })).toBeVisible()
  await expect(card.getByText('已结算', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '最小化 Manager Chat' }).click()
  const after = queries
  await page.clock.fastForward(16000)
  expect(queries).toBe(after)
})

test('opening a conversation with a failed turn does not send again, and explicit retry updates the same turn', async ({ page }) => {
  const initial = { id: 'MC_retry', sequence: 40, request_id: 'retry-fixture', text: '重试失败后的消息', state: 'failed',
    error: { code: 'runtime_unavailable', message: '模型暂时不可用。' },
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
  const older = { ...initial, id: 'MC_previous', sequence: 39, text: '之前失败的消息' }
  const complete = { ...initial, state: 'answered', error: undefined, reply: '已在显式重试后回复。', updated_at: '2026-01-01T00:00:01Z' }
  let attempts = 0
  let newSends = 0
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [older, attempts ? complete : initial] } }))
  await page.route('**/api/v1/manager/chat/messages/MC_retry/retry', route => {
    attempts++
    return route.fulfill({ status: 202, json: complete })
  })
  page.on('request', outgoing => {
    if (outgoing.url().endsWith('/manager/chat/messages') && outgoing.method() === 'POST') newSends++
  })
  await connect(page)
  await page.reload()
  const current = page.getByRole('article', { name: initial.text })
  await expect(current.getByText('模型暂时不可用。')).toBeVisible()
  await expect(page.getByRole('article', { name: older.text }).getByRole('button', { name: '重试处理' })).toHaveCount(0)
  expect(attempts).toBe(0)
  await current.getByRole('button', { name: '重试处理' }).click()
  await expect(current.getByText(complete.reply, { exact: true })).toBeVisible()
  await expect(current).toHaveCount(1)
  expect(attempts).toBe(1)
  expect(newSends).toBe(0)
})
