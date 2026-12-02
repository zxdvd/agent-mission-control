import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page, route: string) {
  await page.goto(`/#/${route}`)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(login).toBeHidden()
}

test('creates a real schedule and pauses and resumes it', async ({ page, request }) => {
  const title = '两小时后核对浏览器发布'
  await connect(page, 'schedules')
  await page.locator('.page').getByRole('button', { name: '新建安排' }).click()
  const form = page.getByRole('dialog', { name: '新建定时安排' })
  await form.getByLabel('执行指令').fill(title)
  await form.getByLabel('时间表达式').fill('2h')
  await form.getByRole('button', { name: '创建安排' }).click()

  const drawer = page.getByRole('dialog', { name: '定时安排详情' })
  await expect(drawer.getByRole('heading', { name: title })).toBeVisible()
  await drawer.getByRole('button', { name: '暂停安排' }).click()
  await expect(drawer.getByText('已暂停', { exact: true })).toHaveCount(2)
  const id = page.url().match(/\/schedule\/([^?]+)/)?.[1]
  expect(id).toBeTruthy()

  const paused = await request.get(`/api/v1/schedules/${id}`, { headers })
  expect((await paused.json()).state).toBe('paused')
  await drawer.getByRole('button', { name: '恢复安排' }).click()
  await expect(drawer.getByText('已启用', { exact: true })).toBeVisible()
  const active = await request.get(`/api/v1/schedules/${id}`, { headers })
  expect((await active.json()).state).toBe('active')
})

test('keeps Manager execution options and reuses the message receipt across a connection failure', async ({ page, request }) => {
  const message = '核对今日日志并登记实际结果'
  const directory = '/workspace/pmc-manager-test'
  const submissions: { text: string; profile: string; cwd?: string; request_id: string }[] = []
  const failure = '暂时无法保存消息'
  await page.route('**/api/v1/manager/chat/messages', async route => {
    submissions.push(route.request().postDataJSON())
    if (submissions.length === 1) {
      const accepted = await route.fetch()
      expect(accepted.status(), await accepted.text()).toBe(202)
      await route.fulfill({ status: 503, json: { error: { message: failure } } })
      return
    }
    await route.continue()
  })

  await connect(page, 'manager')
  const profile = page.getByLabel('执行 Runtime', { exact: true })
  const draft = page.getByLabel('Manager 消息')
  const cwd = page.getByLabel('运行主机目录', { exact: true })
  const send = page.getByRole('button', { name: '发送消息' })
  await expect(profile).toHaveValue('')
  await draft.fill(message)
  await profile.selectOption('codex')
  await cwd.fill('relative/project')
  await send.click()
  await expect(page.getByText('请填写运行主机上的绝对目录，或留空使用默认目录。')).toBeVisible()
  expect(submissions).toHaveLength(0)
  await cwd.fill(directory)
  await send.click()
  await expect(page.getByText(failure, { exact: true })).toBeVisible()
  await expect(draft).toHaveValue(message)
  await expect(profile).toHaveValue('codex')
  await expect(cwd).toHaveValue(directory)
  await send.click()
  await expect(draft).toHaveValue('')
  await expect(page.getByRole('article', { name: message, exact: true })).toHaveCount(1)
  expect(submissions).toHaveLength(2)
  expect(submissions[0]).toMatchObject({ text: message, profile: 'codex', cwd: directory })
  expect(submissions[1].request_id).toBe(submissions[0].request_id)
  expect(submissions[0]).not.toHaveProperty('project_id')
  const history = await request.get('/api/v1/manager/chat?limit=30', { headers })
  expect((await history.json()).items.filter((turn: { text: string }) => turn.text === message)).toHaveLength(1)
})

test('explicit Run details retain their blocker and distinguish an unstarted execution', async ({ page }) => {
  const blocker = {
    id: 'R_manager_fixture_a', role: 'manager', target_kind: 'manager', target: 'default', profile: 'dsh',
    prompt: '先前委托 A', status: 'failed', needs_review: true,
    ended_at: '2026-12-01T09:01:00Z', created_at: '2026-12-01T09:00:00Z',
    error: 'Harness completed without a checkpoint', waiting: { code: 'reconcile', run_id: 'R_manager_fixture_a' },
    historical_review: { projects_created: [] },
  }
  const waiting = {
    id: 'R_manager_fixture_b', role: 'manager', target_kind: 'manager', target: 'default', profile: 'dsh',
    prompt: '后续委托 B', status: 'queued', created_at: '2026-12-01T09:02:00Z',
    waiting: { code: 'reconcile', run_id: blocker.id },
  }
  const launchFailure = {
    ...blocker, id: 'R_manager_fixture_launch_failure', prompt: '尚未启动的委托',
    error: 'Runtime preparation failed: working directory is not available on this host',
    historical_review: undefined,
  }
  for (const run of [blocker, waiting, launchFailure]) {
    await page.route('**/api/v1/runs/' + run.id, route => route.fulfill({ json: run }))
  }
  await connect(page, 'activity/run/' + waiting.id)
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await drawer.getByRole('button', { name: '查看阻塞执行' }).click()
  await expect(drawer.getByRole('heading', { name: blocker.prompt })).toBeVisible()
  await expect(drawer.getByText('进程已退出，PMC 没有收到 Checkpoint。')).toBeVisible()
  await expect(drawer.getByText(/未收到 Checkpoint 的具体原因未知/)).toBeVisible()
  await expect(drawer.getByRole('heading', { name: '当前项目', exact: true })).toHaveCount(0)
  await page.goto('/#/activity/run/' + launchFailure.id)
  await expect(drawer.getByText(launchFailure.error)).toBeVisible()
  await expect(drawer.getByText('进程已退出，PMC 没有收到 Checkpoint。')).toHaveCount(0)
})

test('checks an existing project separately and cancels mistakenly delegated Work', async ({ page, request }) => {
  const title = '创建 LegacyReview 项目'
  const createdWork = await request.post('/api/v1/work', { headers, data: { title } })
  expect(createdWork.status(), await createdWork.text()).toBe(201)
  const existingProject = await request.post('/api/v1/missions', { headers, data: { kind: 'project', title: 'LegacyReview' } })
  expect(existingProject.status(), await existingProject.text()).toBe(201)
  const work = await createdWork.json()
  const run = {
    id: 'R_historical_fixture', role: 'worker', target_kind: 'work', target: work.id, profile: 'codex',
    prompt: title, status: 'failed', needs_review: true,
    ended_at: '2026-12-01T09:01:00Z', created_at: '2026-12-01T09:00:00Z',
    error: 'Harness completed without a checkpoint',
    historical_review: { projects_created: [], cause: { attempt: 2, command: 'checkpoint', endpoint: '127.0.0.1:8080',
      reason: 'operation not permitted', source: 'codex_rollout' } },
  }
  await page.route('**/api/v1/runs/' + run.id, route => route.fulfill({ json: run }))
  await connect(page, 'activity/run/' + run.id)
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await expect(drawer.getByText(/未能连接 127.0.0.1:8080，系统拒绝网络操作/)).toBeVisible()
  await expect(drawer.getByText('PMC 没有可归于本轮的项目创建记录。')).toBeVisible()
  await expect(drawer.getByRole('heading', { name: '当前项目', exact: true })).toBeVisible()
  await expect(drawer.getByRole('button', { name: 'LegacyReview', exact: true })).toBeVisible()
  await drawer.getByRole('button', { name: '核对执行', exact: true }).click()
  await expect(drawer.getByRole('button', { name: '登记核对' })).toBeDisabled()
  await expect(drawer.getByLabel('将未处理的输入重新入队')).not.toBeChecked()
  await drawer.getByRole('button', { name: '取消', exact: true }).click()
  await drawer.getByRole('button', { name: '打开关联工作' }).click()
  const workDrawer = page.getByRole('dialog', { name: '工作详情' })
  await workDrawer.getByLabel('业务状态').selectOption('cancelled')
  const workEndpoint = '/api/v1/work/' + work.id
  await expect.poll(async () => (await (await request.get(workEndpoint, { headers })).json()).status).toBe('cancelled')
  const desk = await request.get('/api/v1/overview/desk', { headers })
  expect(desk.ok(), await desk.text()).toBeTruthy()
  expect((await desk.json()).items.some((item: { id: string }) => item.id === work.id)).toBeFalsy()
})

for (const requeued of [1, 0]) {
  test(`retries retained execution inputs explicitly and reports ${requeued} requeued`, async ({ page }) => {
    const id = 'R_retained_inputs'
    const path = `**/api/v1/runs/${id}`
    const submitted: { confirmed_inactive: boolean; retry: boolean }[] = []
    const record = {
      id, target_kind: 'manager', target: 'default', role: 'manager', profile: 'dsh',
      prompt: '核对尚未结算的输入', status: 'failed', needs_review: true,
      ended_at: '2026-12-01T09:01:00Z', created_at: '2026-12-01T09:00:00Z',
    }
    await page.route(path, route => route.fulfill({ json: {
      ...record, needs_review: submitted.length === 0,
      retryable_parked_inputs: submitted.length === 1 ? 1 : undefined,
    } }))
    await page.route(`${path}/reconcile`, route => {
      const body = route.request().postDataJSON()
      submitted.push(body)
      return route.fulfill({ json: { ...record, needs_review: false, requeued_inputs: body.retry ? requeued : undefined } })
    })

    await connect(page, `activity/run/${id}`)
    const drawer = page.getByRole('dialog', { name: '执行详情' })
    const startRetry = drawer.getByRole('button', { name: '重新入队保留输入', exact: true })
    await drawer.getByRole('button', { name: '核对执行', exact: true }).click()
    await expect(drawer.getByLabel('将未处理的输入重新入队')).not.toBeChecked()
    await expect(startRetry).toBeHidden()
    await drawer.getByLabel('我已确认原执行不再运行').check()
    await drawer.getByRole('button', { name: '登记核对' }).click()

    await startRetry.click()
    await expect(drawer.getByText('当前有 1 项保留输入可重新入队。')).toBeVisible()
    const confirm = drawer.getByRole('button', { name: '确认重新入队' })
    await expect(confirm).toBeDisabled()
    await drawer.getByLabel('我已确认原执行不再运行').check()
    await confirm.click()
    await expect(page.getByText(requeued ? '已重新入队 1 项输入' : '没有仍可重新入队的输入', { exact: true })).toBeVisible()
    await expect(startRetry).toBeHidden()
    expect(submitted).toEqual([
      { confirmed_inactive: true, retry: false },
      { confirmed_inactive: true, retry: true },
    ])
  })
}

test('persists concurrency settings and rejects a stale editor', async ({ page, context, request }) => {
  await connect(page, 'settings')
  const stale = await context.newPage()
  await stale.goto('/#/settings')
  await expect(stale.getByLabel('普通执行槽')).toBeEnabled()
  const work = page.getByLabel('普通执行槽')
  const urgent = page.getByLabel('加急执行槽')
  await expect(work).toBeEnabled()
  await work.fill('11')
  await urgent.fill('2')
  await page.getByRole('button', { name: '保存配置' }).click()
  await expect(page.getByText('工作区配置', { exact: true })).toBeVisible()
  await stale.getByLabel('普通执行槽').fill('12')
  await stale.getByRole('button', { name: '保存配置' }).click()
  await expect(stale.getByRole('button', { name: '重新读取配置' })).toBeVisible()
  const response = await request.get('/api/v1/runtime/concurrency', { headers })
  expect(await response.json()).toMatchObject({ work: 11, urgent: 2, source: 'database' })
  await stale.getByRole('button', { name: '重新读取配置' }).click()
  await expect(stale.getByLabel('普通执行槽')).toHaveValue('11')
  await expect(stale.getByLabel('加急执行槽')).toHaveValue('2')
  await page.reload()
  await expect(work).toHaveValue('11')
  await expect(urgent).toHaveValue('2')
})

test('Settings offers one action to recover from a failed status request', async ({ page }) => {
  await connect(page, 'settings')
  const main = page.getByRole('main')
  const refresh = main.getByRole('button', { name: '刷新状态', exact: true })
  const healthy = main.getByText('健康', { exact: true })
  await expect(healthy).toBeVisible()

  const path = '**/api/v1/doctor'
  const failure = '暂时无法读取 PMC 状态'
  await page.route(path, route => route.fulfill({ status: 503, json: { error: { message: failure } } }))
  await refresh.click()
  const alert = main.getByRole('alert').filter({ hasText: failure })
  await expect(alert).toBeVisible()
  await expect(refresh.or(alert.getByRole('button', { name: '重试', exact: true }))).toHaveCount(1)

  await page.unroute(path)
  await refresh.click()
  await expect(alert).toBeHidden()
  await expect(healthy).toBeVisible()
})
