import { expect, test } from '@playwright/test'

test('Work detail isolates questions, drafts, approvals and retry receipts on the original cards', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  async function get(path: string) {
    const res = await request.get('/api/v1' + path, { headers })
    expect(res.ok(), await res.text()).toBeTruthy()
    return res.json()
  }
  async function post(path: string, data: object) {
    const res = await request.post('/api/v1' + path, { headers, data })
    expect(res.ok(), await res.text()).toBeTruthy()
    return res.json()
  }
  const a = await post('/work', { title: '补充验收甲卡', outcome: '清点甲库样单' })
  const b = await post('/work', { title: '补充验收乙卡', outcome: '清点乙库样单' })
  const global = await post('/manager/chat/messages', {
    request_id: 'global-' + b.id, focus: { kind: 'work', id: b.id }, text: '查看刚打开的交接清单。',
  })
  await expect.poll(async () => (await get('/manager/chat/messages/' + global.id)).state).toBe('answered')
  const before = await get('/manager/chat')
  const runs = async (id: string) => (await get('/runs?target_kind=work&target=' + id)).items
  const pending = async (id: string) => (await get('/pending?target_kind=work&target=' + id)).items
  await page.goto('/#/work?q=补充验收')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()

  const section = page.getByRole('region', { name: '补充指令' })
  const input = section.getByRole('textbox', { name: '补充指令' })
  const receipt = section.getByRole('status')
  const close = page.getByRole('button', { name: '关闭详情' })
  async function open(title: string) {
    await page.getByRole('button', { name: new RegExp(title) }).click()
    await expect(page.getByRole('heading', { name: title })).toBeVisible()
  }

  await open(a.title)
  await input.fill('仅甲卡的草稿')
  await close.click()
  await open(b.title)
  await expect(input).toBeEmpty()
  await input.fill('这张卡要交付什么？')
  await section.getByRole('button', { name: '询问 Manager' }).click()
  await expect(receipt).toContainText('清点乙库样单')
  await input.fill('仅乙卡的草稿')
  await close.click()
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
  await section.getByRole('button', { name: '询问 Manager' }).click()
  await close.click()
  await open(b.title)
  await expect(input).toHaveValue('仅乙卡的草稿')
  await expect(receipt).toContainText('清点乙库样单')
  await close.click()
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
  const execute = section.getByRole('button', { name: '请 Worker 执行' })
  await execute.click()
  await expect(execute).toBeEnabled()
  await execute.click()
  await expect(receipt.getByRole('button', { name: 'Worker · 已安排' })).toBeVisible()
  expect(ids).toHaveLength(2)
  expect(ids[0]).toBe(ids[1])
  await expect(receipt).not.toContainText('原生会话')
  const [run] = await runs(a.id)
  expect(run).toMatchObject({ target: a.id, role: 'worker', status: 'queued' })
  expect(run.prompt).toContain(instruction)
  await input.fill(instruction)
  await execute.click()
  await expect(receipt).toContainText('没有重复派发')
  expect(await runs(a.id)).toHaveLength(1)
  expect(await pending(a.id)).toHaveLength(1)
  expect(await runs(b.id)).toHaveLength(0)
  await close.click()
  await open(b.title)
  await expect(input).toHaveValue('仅乙卡的草稿')
  await expect(receipt).toContainText('清点乙库样单')
  await page.reload()
  await expect(receipt).toContainText('清点乙库样单')
  expect((await get('/work?q=补充验收')).items.map((work: { id: string }) => work.id).sort()).toEqual([a.id, b.id].sort())
  await input.fill(instruction)
  await section.getByRole('button', { name: '仅沿用原会话执行' }).click()
  await expect(receipt).toContainText('没有已完成的 Worker 执行可供续用')
  expect(await runs(b.id)).toHaveLength(0)
  expect(await pending(b.id)).toHaveLength(0)
  const after = await get('/manager/chat')
  expect(after.current_focus).toEqual({ kind: 'work', id: b.id })
  expect(after.items.map((t: { id: string }) => t.id)).toEqual(before.items.map((t: { id: string }) => t.id))
})
