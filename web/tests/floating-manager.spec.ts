import { expect, test, type Page } from '@playwright/test'

const launcherName = '打开 Manager Chat'
const panelName = 'Manager Chat'
const minimizeName = '最小化 Manager Chat'
const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page, route = '/#/overview') {
  await page.goto(route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('Manager uses an explicitly selected project across both chat surfaces and accepts a cwd override', async ({ page, request }) => {
  async function mission(kind: string, title: string, default_cwd?: string) {
    const response = await request.post('/api/v1/missions', { headers, data: { kind, title, default_cwd } })
    expect(response.ok(), await response.text()).toBeTruthy()
    return await response.json()
  }
  const current = await mission('project', '正在浏览的项目')
  const directory = '/workspace/browser-fixtures/manager-project'
  const selected = await mission('project', '显式选择的项目', directory)
  const goal = await mission('goal', '不可作为执行目录的长期目标')
  await connect(page, `/#/missions/mission/${current.id}`)
  await page.getByRole('button', { name: launcherName, exact: true }).click()
  const chat = page.getByRole('dialog', { name: panelName, exact: true })
  await chat.locator('summary').getByText('执行选项').click()
  const picker = chat.getByRole('combobox', { name: '关联项目' })
  await expect(picker).toHaveValue('')
  await expect(picker.getByRole('option', { name: current.title })).toHaveCount(1)
  await expect(picker.getByRole('option', { name: goal.title })).toHaveCount(0)
  await picker.selectOption(selected.id)
  const draft = '沿用显式项目的默认目录'
  await chat.getByRole('textbox', { name: 'Manager 消息' }).fill(draft)
  await chat.getByRole('button', { name: minimizeName, exact: true }).click()
  await page.getByRole('button', { name: '关闭详情' }).click()
  await page.getByRole('button', { name: launcherName, exact: true }).click()
  await chat.getByRole('button', { name: '完整页面', exact: true }).click()

  const manager = page.getByRole('main')
  const composer = manager.getByRole('textbox', { name: 'Manager 消息' })
  const cwd = manager.getByRole('textbox', { name: '运行主机目录' })
  await expect(manager.getByRole('combobox', { name: '关联项目' })).toHaveValue(selected.id)
  await expect(composer).toHaveValue(draft)
  await expect(cwd).toHaveValue('')
  await expect(cwd).toHaveAccessibleDescription(new RegExp(directory))

  async function submit(text: string, override = '') {
    await composer.fill(text)
    await cwd.fill(override)
    await manager.getByRole('checkbox', { name: '新建独立委托' }).check()
    const accepted = page.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
    await manager.getByRole('button', { name: '发送消息', exact: true }).click()
    const response = await accepted
    expect(response.status(), await response.text()).toBe(202)
    expect(response.request().postDataJSON()).toMatchObject({ text, project_id: selected.id, cwd: override })
    const turn = await response.json()
    const saved = await request.get('/api/v1/manager/chat', { headers })
    expect(saved.ok(), await saved.text()).toBeTruthy()
    expect((await saved.json()).items).toEqual(expect.arrayContaining([expect.objectContaining({ id: turn.id, text })]))
    await expect(composer).toHaveValue('')
  }

  await submit(draft)
  await submit('本次委托覆盖项目默认目录', '/workspace/browser-fixtures/override')
})

test('keyboard opens and minimizes Manager Chat and its draft survives workspace navigation', async ({ page }) => {
  await connect(page)
  const launcher = page.getByRole('button', { name: launcherName, exact: true })
  const chat = page.getByRole('dialog', { name: panelName, exact: true })
  const composer = chat.getByRole('textbox', { name: 'Manager 消息' })
  await expect(launcher).toBeVisible()
  await expect(chat).toBeHidden()
  await launcher.focus()
  await page.keyboard.press('Enter')
  await expect(chat).toBeVisible()
  await expect(composer).toBeFocused()
  await expect(page).toHaveURL(/#\/overview$/)
  await composer.fill('切换页面时应保留的草稿')
  await chat.getByText('执行选项', { exact: true }).click()
  await chat.getByLabel('执行 Runtime').selectOption('codex')
  await chat.getByLabel('运行主机目录').fill('/workspace/local-project-fixture')
  await chat.getByRole('checkbox', { name: '新建独立委托' }).check()

  const nav = page.getByRole('navigation', { name: '主导航' })
  await nav.getByText('工作事项', { exact: true }).click()
  await expect(page).toHaveURL(/#\/work\?status=open$/)
  await expect(chat).toBeVisible()
  await expect(composer).toHaveValue('切换页面时应保留的草稿')
  await composer.focus()
  await page.keyboard.press('Escape')
  await expect(chat).toBeHidden()
  await expect(launcher).toBeFocused()

  await nav.getByText('滚动规划', { exact: true }).click()
  await expect(page).toHaveURL(/#\/plans$/)
  await launcher.click()
  await expect(composer).toHaveValue('切换页面时应保留的草稿')
  await expect(chat.getByLabel('执行 Runtime')).toHaveValue('codex')
  await expect(chat.getByLabel('运行主机目录')).toHaveValue('/workspace/local-project-fixture')
  await expect(chat.getByRole('checkbox', { name: '新建独立委托' })).toBeChecked()
  await chat.getByRole('button', { name: minimizeName, exact: true }).click()
  await expect(chat).toBeHidden()
  await expect(page).toHaveURL(/#\/plans$/)
})

test('a sending message survives minimizing and navigating and is registered once', async ({ page, request }) => {
  const prompt = '浏览器在途委托跨页面登记夹具'
  const submissions: { text: string; request_id: string }[] = []
  let turnID = ''
  let releaseReceipt!: () => void
  const holdReceipt = new Promise<void>(resolve => { releaseReceipt = resolve })
  await page.route('**/api/v1/manager/chat/messages', async route => {
    if (route.request().method() !== 'POST') return route.continue()
    submissions.push(route.request().postDataJSON())
    const receipt = await route.fetch()
    if (receipt.ok()) turnID = (await receipt.json()).id
    await holdReceipt
    await route.fulfill({ response: receipt })
  })

  try {
    await connect(page, '/#/delivery')
    const launcher = page.getByRole('button', { name: launcherName, exact: true })
    const chat = page.getByRole('dialog', { name: panelName, exact: true })
    const composer = chat.getByRole('textbox', { name: 'Manager 消息' })
    await expect(launcher).toBeVisible()
    await launcher.click()
    await chat.getByText('执行选项', { exact: true }).click()
    await chat.getByRole('checkbox', { name: '新建独立委托' }).check()
    await composer.fill(prompt)
    await chat.getByRole('button', { name: '发送消息', exact: true }).click()
    await expect.poll(() => turnID).toMatch(/^MC_/)
    await expect(composer).toBeDisabled()

    await chat.getByRole('button', { name: minimizeName, exact: true }).click()
    const nav = page.getByRole('navigation', { name: '主导航' })
    await nav.getByText('工作事项', { exact: true }).click()
    await expect(page).toHaveURL(/#\/work\?status=open$/)
    await launcher.click()
    await expect(composer).toHaveValue(prompt)
    await expect(composer).toBeDisabled()
    await expect(chat.getByRole('button', { name: '正在发送…', exact: true })).toBeDisabled()

    releaseReceipt()
    await expect(composer).toBeEnabled()
    await expect(composer).toHaveValue('')
    await expect(chat.getByRole('article', { name: prompt, exact: true })).toBeVisible()
    await nav.getByText('目标与项目', { exact: true }).click()
    await expect(page).toHaveURL(/#\/missions$/)
    await expect(chat.getByRole('article', { name: prompt, exact: true })).toHaveCount(1)
    expect(submissions).toHaveLength(1)
    expect(submissions[0]).toMatchObject({ text: prompt, request_id: expect.any(String), independent: true })
    const saved = await request.get('/api/v1/manager/chat', { headers })
    expect(saved.ok(), await saved.text()).toBeTruthy()
    expect((await saved.json()).items.filter((turn: { id: string }) => turn.id === turnID)).toHaveLength(1)
  } finally {
    releaseReceipt()
  }
})

test('the mobile chat launcher works over a deep-linked Work drawer and restores it on minimization', async ({ page, request }) => {
  const result = await request.post('/api/v1/work', { headers, data: { title: '打开 Manager 前查看的原工作' } })
  expect(result.ok(), await result.text()).toBeTruthy()
  const work = await result.json()
  const prompt = '请发起移动端抽屉验收工作。'
  const created = await request.post('/api/v1/manager/chat/messages', { headers, data: { request_id: 'mobile-drawer-fixture', text: prompt, independent: true } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const sent = await created.json()
  let runID = ''
  await expect.poll(async () => {
    const history = await (await request.get('/api/v1/manager/chat', { headers })).json()
    runID = history.items.find((turn: { id: string }) => turn.id === sent.id)?.run_id
    return runID
  }, { timeout: 15_000 }).toMatch(/^R_/)
  const width = 390
  const height = 740
  await page.setViewportSize({ width, height })
  await connect(page, `/#/work/work/${work.id}?status=open`)
  const workURL = page.url()
  const workDrawer = page.getByRole('dialog', { name: '工作详情', exact: true })
  const launcher = page.getByRole('button', { name: launcherName, exact: true })
  const chat = page.getByRole('dialog', { name: panelName, exact: true })
  const composer = chat.getByRole('textbox', { name: 'Manager 消息' })
  await expect(workDrawer.getByRole('heading', { name: work.title })).toBeVisible()
  await expect(launcher).toBeVisible()
  await launcher.click()
  await expect(chat).toBeVisible()
  await expect(page).toHaveURL(workURL)
  const box = (await chat.boundingBox())!
  expect(box.x).toBeGreaterThanOrEqual(0)
  expect(box.y).toBeGreaterThanOrEqual(0)
  expect(box.x + box.width).toBeLessThanOrEqual(width + 1)
  expect(box.y + box.height).toBeLessThanOrEqual(height + 1)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
  await composer.fill('在手机上与详情并存的草稿')
  await expect(composer).toBeInViewport()
  await chat.getByRole('article', { name: prompt, exact: true }).getByRole('button', { name: '查看执行', exact: true }).click()
  const runDrawer = page.getByRole('dialog', { name: '执行详情', exact: true })
  await expect(page).toHaveURL(new RegExp(`/run/${runID}(?:\\?|$)`))
  await expect(runDrawer).toBeVisible()
  await expect(chat).toBeHidden()
  await runDrawer.getByRole('button', { name: '关闭详情', exact: true }).click()
  await expect(page).toHaveURL(workURL)
  await expect(chat).toBeVisible()
  await expect(composer).toHaveValue('在手机上与详情并存的草稿')
  await chat.getByRole('button', { name: minimizeName, exact: true }).click()
  await expect(chat).toBeHidden()
  await expect(page).toHaveURL(workURL)
  await expect(workDrawer.getByRole('heading', { name: work.title })).toBeVisible()
  await expect(launcher).toBeFocused()

  await launcher.click()
  await expect(composer).toHaveValue('在手机上与详情并存的草稿')
  await composer.focus()
  await page.keyboard.press('Escape')
  await expect(chat).toBeHidden()
  await expect(workDrawer.getByRole('heading', { name: work.title })).toBeVisible()
  await workDrawer.getByRole('button', { name: '关闭详情', exact: true }).click()
  await expect(page).toHaveURL(/#\/work\?status=open$/)
  await launcher.click()
  await expect(composer).toHaveValue('在手机上与详情并存的草稿')
})

test('Manager opens from the floating chat and existing Run deep links', async ({ page, request }) => {
  const prompt = '旧 Manager 链接打开的本地 Run'
  const created = await request.post('/api/v1/runs', { headers, data: { target_kind: 'manager', prompt, independent: true } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const run = await created.json()
  await connect(page, `/#/manager/run/${run.id}`)
  const drawer = page.getByRole('dialog', { name: '执行详情', exact: true })
  await expect(drawer.getByRole('heading', { name: prompt, exact: true })).toBeVisible()
  await expect(page).toHaveURL(new RegExp(`/#/manager/run/${run.id}$`))
  await drawer.getByRole('button', { name: '关闭详情', exact: true }).click()
  await expect(page).toHaveURL(/#\/manager$/)
  await expect(page.getByRole('article', { name: prompt, exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: '执行记录', exact: true }).click()
  await expect(page.getByRole('main').getByRole('button', { name: new RegExp(prompt) })).toBeVisible()

  const nav = page.getByRole('navigation', { name: '主导航' })
  await nav.getByText('总览', { exact: true }).click()
  await expect(nav.getByRole('button', { name: 'Manager', exact: true })).toHaveCount(0)
  const launcher = page.getByRole('button', { name: launcherName, exact: true })
  await launcher.click()
  await page.getByRole('dialog', { name: panelName, exact: true }).getByRole('button', { name: '完整页面', exact: true }).click()
  await expect(page).toHaveURL(/#\/manager$/)
  await expect(page.getByRole('textbox', { name: 'Manager 消息' })).toHaveCount(1)
  await expect(page.getByRole('article', { name: prompt, exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: minimizeName, exact: true }).click()
  await expect(page).toHaveURL(/#\/overview$/)
  await expect(page.getByRole('dialog', { name: panelName, exact: true })).toBeHidden()
  await expect(launcher).toBeFocused()
})
