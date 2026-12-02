import { expect, test, type Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page, route: string) {
  await page.goto('/#/' + route)
  const dialog = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await dialog.getByLabel('API 令牌').fill(token)
  await dialog.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(dialog).toBeHidden()
}

test('a Manager schedule can set, replace and remove a project in the execution form', async ({ page, request }) => {
  async function project(title: string) {
    const response = await request.post('/api/v1/missions', { headers, data: { kind: 'project', title } })
    expect(response.ok(), await response.text()).toBeTruthy()
    return await response.json()
  }
  const previous = await project('即将停用的安排项目')
  const next = await project('替换后的安排项目')
  const work = await request.post('/api/v1/work', { headers, data: { title: '接收改派的工作' } })
  expect(work.ok(), await work.text()).toBeTruthy()
  const workID = (await work.json()).id
  await connect(page, 'schedules')
  await page.locator('.page').getByRole('button', { name: '新建安排' }).click()
  const form = page.getByRole('dialog', { name: '新建定时安排' })
  await form.getByRole('textbox', { name: '执行指令' }).fill('两小时后核对项目安排')
  await form.getByRole('combobox', { name: '关联责任' }).selectOption('manager')
  await form.getByRole('textbox', { name: '时间表达式' }).fill('2h')
  await expect(form.getByRole('combobox', { name: '关联项目' })).toBeVisible()
  await form.getByRole('combobox', { name: '关联项目' }).selectOption(previous.id)
  await form.getByRole('button', { name: '创建安排' }).click()

  const detail = page.getByRole('dialog', { name: '定时安排详情' })
  const edit = detail.getByRole('button', { name: '编辑安排' })
  await expect(edit).toBeVisible()
  const id = page.url().match(/\/schedule\/([^?]+)/)?.[1]
  expect(id).toBeTruthy()
  const saved = () => request.get(`/api/v1/schedules/${id}`, { headers }).then(response => response.json())
  expect(await saved()).toMatchObject({ target_kind: 'manager', project_id: previous.id })
  const reclassified = await request.patch(`/api/v1/missions/${previous.id}`, {
    headers, data: { kind: 'goal', expected_revision: previous.revision },
  })
  expect(reclassified.ok(), await reclassified.text()).toBeTruthy()
  await page.reload()
  await expect(detail.getByText('关联项目已不可用，暂不派发')).toBeVisible()

  const picker = detail.getByRole('combobox', { name: '关联项目' })
  const save = detail.getByRole('button', { name: '保存安排' })
  async function updateProject(current: string, value: string) {
    await edit.click()
    await expect(picker).toHaveValue(current)
    await picker.selectOption(value)
    await save.click()
    await expect(edit).toBeVisible()
  }
  await updateProject(previous.id, next.id)
  expect(await saved()).toMatchObject({ target_kind: 'manager', project_id: next.id })
  await updateProject(next.id, '')
  expect((await saved()).project_id || '').toBe('')
  await updateProject('', next.id)
  await edit.click()
  await expect(picker).toHaveValue(next.id)
  await detail.getByRole('combobox', { name: '关联责任' }).selectOption('work')
  await detail.getByRole('textbox', { name: '关联对象 ID' }).fill(workID)
  await expect(picker).toHaveCount(0)
  await save.click()
  await expect(edit).toBeVisible()
  const unlinked = await saved()
  expect(unlinked).toMatchObject({ target_kind: 'work', target: workID })
  expect(unlinked.project_id || '').toBe('')
})

test('shows paused Work as the dispatch blocker in Schedules and the drawer', async ({ page, request }) => {
  const work = await request.post('/api/v1/work', { headers, data: { title: '等待恢复的检查责任' } })
  expect(work.ok()).toBeTruthy()
  const { id } = await work.json()
  const title = '两小时后检查暂停的责任'
  const schedule = await request.post('/api/v1/schedules', { headers, data: { target_kind: 'work', target: id, prompt: title, after: '2h' } })
  expect(schedule.ok()).toBeTruthy()
  const paused = await request.patch('/api/v1/work/' + id, { headers, data: { status: 'paused' } })
  expect(paused.ok()).toBeTruthy()
  await connect(page, 'schedules')
  const row = page.getByRole('group').filter({ has: page.getByRole('button', { name: title }) })
  await expect(row.getByText('目标已暂停', { exact: true })).toBeVisible()
  await row.getByRole('button', { name: title }).click()
  const detail = page.getByRole('dialog', { name: '定时安排详情' })
  await expect(detail.getByText('目标已暂停，暂不派发', { exact: true })).toBeVisible()
  await expect(detail.getByText('最近实际执行', { exact: true })).toBeVisible()
  await expect(detail.getByText('暂无确认记录', { exact: true })).toBeVisible()
  await expect(detail.getByText('最近登记派发', { exact: true })).toBeVisible()
})

test('lists out-of-sync artifacts in Activity Diagnostics with real detail links', async ({ page, request }) => {
  const title = '需要确认的产物缓存'
  const artifact = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://fixture.invalid/team/project/-/merge_requests/803', title,
  } })
  expect(artifact.ok()).toBeTruthy()
  await connect(page, 'activity?tab=diagnostics')
  const issue = page.getByRole('button', { name: new RegExp(title) })
  await expect(issue).toContainText('等待首次同步')
  await issue.click()
  const detail = page.getByRole('dialog', { name: '产物详情' })
  await expect(detail.getByRole('heading', { name: title })).toBeVisible()
})

test('Activity Diagnostics offers one settings action on desktop and mobile', async ({ page }) => {
  await connect(page, 'activity?tab=diagnostics')
  const main = page.getByRole('main')
  await expect(main.getByRole('heading', { name: '运行环境' })).toBeVisible()
  const settings = main.getByRole('button', { name: '系统设置', exact: true })
  await expect(settings).toHaveCount(1)

  await page.setViewportSize({ width: 390, height: 844 })
  await expect(settings).toHaveCount(1)
  await settings.click()
  await expect(main.getByRole('heading', { name: '设置', exact: true })).toBeVisible()
})

test('Activity Diagnostics offers one action to retry loading runs to reconcile', async ({ page }) => {
  await connect(page, 'activity?tab=diagnostics')
  const main = page.getByRole('main')
  const refresh = main.getByRole('button', { name: '刷新', exact: true })

  const path = (url: URL) => url.pathname === '/api/v1/runs' && url.searchParams.get('reconcile') === 'true'
  const failure = '暂时无法读取待核对的执行'
  await page.route(path, route => route.fulfill({ status: 503, json: { error: { message: failure } } }))
  await refresh.click()
  const alert = main.getByRole('alert').filter({ hasText: failure })
  await expect(alert).toBeVisible()
  await expect(refresh.or(alert.getByRole('button', { name: '重试', exact: true }))).toHaveCount(1)

  await page.unroute(path)
  const recovered = page.waitForResponse(response => path(new URL(response.url())) && response.ok())
  await refresh.click()
  await recovered
  await expect(alert).toBeHidden()
})
