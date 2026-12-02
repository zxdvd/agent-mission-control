import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'

const token = 'browser-test-token'

async function connect(page: Page, route: string) {
  await page.goto('/#/' + route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
  // Keep the probes read-only, including when a header gains a new action.
  await page.route('**/api/v1/**', route => ['GET', 'HEAD'].includes(route.request().method()) ? route.fallback() : route.abort())
}

async function record(request: APIRequestContext, path: string, data: Record<string, string>) {
  const response = await request.post('/api/v1/' + path, {
    headers: { Authorization: 'Bearer ' + token }, data,
  })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function expectSingleCreateForm(page: Page, { title, label = title, heading, field, defaults = {} }: {
  title: string; label?: string; heading?: string; field: string; defaults?: Record<string, string>
}) {
  const button = (name: string) => page.getByRole('button', { name, exact: true })
  const primary = page.getByRole('main').locator('header').getByRole('button')
    .and(page.locator('button.primary[type="button"]:enabled'))
  const candidates = button(title).or(button(label)).or(primary)
  await expect(candidates.first()).toBeVisible()
  const form = page.getByRole('dialog', { name: title, exact: true })
  let opened = 0
  for (const action of await candidates.all()) {
    const returnURL = page.url()
    await action.click()
    const openedForm = await form.waitFor({ state: 'visible', timeout: 1000 }).then(() => true, () => false)
    if (!openedForm) {
      if (page.url() === returnURL) await page.reload()
      else await page.goto(returnURL)
      continue
    }
    await expect(form.getByLabel(field, { exact: true })).toBeVisible()
    for (const [name, value] of Object.entries(defaults)) {
      await expect(form.getByLabel(name)).toHaveValue(value)
    }
    opened++
    await page.keyboard.press('Escape')
    await expect(form).toBeHidden()
  }
  expect(opened, `Actions opening the ${title} form`).toBe(1)

  if (heading) {
    const action = page.locator('header').filter({ has: page.getByRole('heading', { name: heading, exact: true }) })
      .getByRole('button', { name: label, exact: true })
    await expect(action).toBeInViewport({ ratio: 1 })
    await expect(action).toHaveText(label, { useInnerText: true })
  }
}

for (const [screen, viewport] of [
  ['desktop', { width: 1440, height: 1000 }],
  ['mobile', { width: 390, height: 844 }],
  ['small mobile', { width: 320, height: 740 }],
] as const) {
  test(`Page headings offer a single creation action with contextual defaults on ${screen}`, async ({ page, request }) => {
    const project = await record(request, 'missions', { title: '创建工作时所选的项目', kind: 'project' })
    const work = await record(request, 'work', { title: '安排和执行的关联工作', mission_id: project.id })
    await page.setViewportSize(viewport)

    const workRoute = 'work?mission_id=' + project.id
    await connect(page, workRoute)
    await test.step('Create work in a filtered project', async () => {
      await expectSingleCreateForm(page, {
        title: '新建工作', heading: '工作事项', field: '工作标题', defaults: { '所属项目、目标或服务': project.id },
      })
      await expect(page).toHaveURL('/#/' + workRoute)
    })
    await test.step('Create a plan for the selected period', async () => {
      await page.goto('/#/plans?period=month')
      await expectSingleCreateForm(page, {
        title: '新建规划', label: '新建计划', heading: '滚动规划', field: '计划名称', defaults: { '时间范围': 'month' },
      })
      await expect(page).toHaveURL('/#/plans?period=month')
    })
    await test.step('Create a schedule for linked work', async () => {
      const route = '/#/schedules?work_id=' + work.id
      await page.goto(route)
      await expectSingleCreateForm(page, {
        title: '新建定时安排', label: '新建安排', heading: '定时接续', field: '定时方式',
        defaults: { '关联责任': 'work', '关联对象 ID': work.id },
      })
      await expect(page).toHaveURL(route)
    })
    await test.step('Create a run in filtered execution history', async () => {
      const route = '/#/activity?tab=runs&target_kind=work&target=' + work.id
      await page.goto(route)
      await expectSingleCreateForm(page, {
        title: '派发执行', label: '新建执行', heading: '动态与执行', field: '指令',
        defaults: { '关联责任': 'work', '关联对象 ID': work.id },
      })
      await expect(page).toHaveURL(route)
    })
  })
}

test('Activity keeps one run creation action when switching tabs and restoring execution links', async ({ page }) => {
  await connect(page, 'activity')
  const categories = page.getByRole('navigation', { name: '动态与执行分类' })
  const createRun = { title: '派发执行', label: '新建执行', field: '指令' }
  for (const label of ['全部动态', '重要成果', '外部事实', 'Manager 经营', '执行记录', '待执行', '诊断']) {
    await test.step(label, async () => {
      const tab = categories.getByRole('button', { name: label, exact: true })
      await tab.click()
      await expect(tab).toHaveAttribute('aria-current', 'page')
      await expectSingleCreateForm(page, label === '执行记录' ? { ...createRun, heading: '动态与执行' } : createRun)
    })
  }

  for (const route of ['activity?view=runs', 'activity/runs']) {
    await test.step(route, async () => {
      await page.goto('/#/' + route)
      await expect(categories.getByRole('button', { name: '执行记录', exact: true })).toHaveAttribute('aria-current', 'page')
      await expectSingleCreateForm(page, { ...createRun, heading: '动态与执行' })
    })
  }
})

test('Workspace views without a create action in their page heading keep their default form', async ({ page }) => {
  await connect(page, 'overview')
  const createWork = { title: '新建工作', field: '工作标题' }
  await expectSingleCreateForm(page, createWork)

  for (const [route, form] of [
    ['overview?homeScope=review&homeDelivery=all', createWork],
    ['delivery?scope=review&view=feedback', { title: '登记产物', field: '外部 URL' }],
    ['settings?panel=environment', createWork],
    ['manager', createWork],
  ] as const) {
    await test.step(route, async () => {
      await page.goto('/#/' + route)
      await expectSingleCreateForm(page, form)
      await expect(page).toHaveURL('/#/' + route)
    })
  }
})
