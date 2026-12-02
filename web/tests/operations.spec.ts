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

test('persists the selected Manager runtime and host directory across retries', async ({ page, request }) => {
  const prompt = '核对今日日志并登记实际结果'
  const cwd = '/workspace/pmc-manager-test'
  const submissions: { profile: string; cwd?: string; request_id: string }[] = []
  const failure = '暂时无法保存委托'
  await page.route('**/api/v1/runtime', async route => {
    const response = await route.fetch()
    const status = await response.json()
    status.worker = { profile: 'codex', available: true, reason: '' }
    await route.fulfill({ response, json: status })
  })
  await page.route('**/api/v1/runs', async route => {
    if (route.request().method() !== 'POST') {
      await route.continue()
      return
    }
    submissions.push(route.request().postDataJSON())
    if (submissions.length <= 2) {
      await route.fulfill({ status: 503, json: { error: { message: failure } } })
      return
    }
    await route.continue()
  })

  await connect(page, 'manager')
  await expect(page.getByText('网页委托和已配对的飞书测试对话共用 Manager 执行记录。')).toBeVisible()
  const profile = page.getByLabel('执行 Runtime', { exact: true })
  const draft = page.getByLabel('Manager 委托')
  const submit = page.getByRole('button', { name: '提交委托' })
  await expect(profile).toHaveValue('dsh')
  await expect(page.getByText('DSH Headless 当前不可用，委托会保留在队列中。')).toBeVisible()
  await draft.fill(prompt)
  await submit.click()
  await expect(page.getByText(failure, { exact: true })).toBeVisible()

  await profile.selectOption('codex')
  await expect(draft).toHaveValue(prompt)
  await expect(page.getByText(failure, { exact: true })).toBeVisible()
  await expect(page.getByText('Codex 程序可用，提交后可查看执行状态和交接。')).toBeVisible()
  const directory = page.getByLabel('运行主机目录', { exact: true })
  await directory.fill('relative/project')
  await submit.click()
  await expect(page.getByText('请填写运行主机上的绝对目录，或留空使用默认目录。')).toBeVisible()
  expect(submissions).toHaveLength(1)
  await directory.fill(cwd)
  await submit.click()
  await expect(page.getByText(failure, { exact: true })).toBeVisible()
  await submit.click()

  const runCard = page.getByRole('article', { name: prompt, exact: true })
  await expect(runCard.getByText(prompt, { exact: true })).toBeVisible()
  await expect(runCard.getByText('待执行', { exact: true })).toBeVisible()
  expect(submissions).toHaveLength(3)
  expect(submissions[0].profile).toBe('dsh')
  expect(submissions[0]).not.toHaveProperty('project_id')
  expect(submissions[1]).toMatchObject({ profile: 'codex', cwd })
  expect(submissions[1].request_id).not.toBe(submissions[0].request_id)
  expect(submissions[2].request_id).toBe(submissions[1].request_id)

  const pending = await request.get('/api/v1/pending?target=default', { headers })
  const items = (await pending.json()).items
  expect(items).toEqual(expect.arrayContaining([expect.objectContaining({
    state: 'queued',
    payload: expect.objectContaining({ prompt, profile: 'codex', cwd }),
  })]))
  const runs = await request.get('/api/v1/runs?target=default', { headers })
  expect((await runs.json()).items).toEqual(expect.arrayContaining([
    expect.objectContaining({ prompt, profile: 'codex', cwd, role: 'manager' }),
  ]))

  await page.getByRole('button', { name: '待执行委托' }).click()
  const pendingRow = page.getByRole('main').locator('.panel-row').filter({ hasText: prompt })
  await expect(pendingRow.getByText('执行环境不可用', { exact: true })).toBeVisible()
  await expect(pendingRow.getByText(prompt, { exact: true })).toBeVisible()
  await page.goBack()
  await runCard.getByRole('button', { name: '查看执行', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await expect(drawer).toContainText(prompt)
  await expect(drawer.getByRole('heading', { name: '执行环境不可用' })).toBeVisible()
  await expect(drawer.locator('code').filter({ hasText: /pmc run get R_/ })).toBeVisible()
  await drawer.getByRole('button', { name: '取消排队' }).click()
  await drawer.getByRole('button', { name: '取消执行请求' }).click()
  await expect(drawer.getByText('已取消', { exact: true })).toBeVisible()
})

test('shows which Run blocks a queued delegation and can submit an independent delegation', async ({ page, request }) => {
  const blocker = {
    id: 'R_manager_fixture_a', role: 'manager', target_kind: 'manager', target: 'default', profile: 'dsh',
    prompt: '先前委托 A', status: 'failed', needs_review: true,
    ended_at: '2026-12-01T09:01:00Z', created_at: '2026-12-01T09:00:00Z',
    error: 'Harness completed without a checkpoint', waiting: { code: 'reconcile', run_id: 'R_manager_fixture_a' },
  }
  const waiting = {
    id: 'R_manager_fixture_b', role: 'manager', target_kind: 'manager', target: 'default', profile: 'dsh',
    prompt: '后续委托 B', status: 'queued', created_at: '2026-12-01T09:02:00Z',
    waiting: { code: 'reconcile', run_id: blocker.id },
  }
  const launchFailure = {
    ...blocker, id: 'R_manager_fixture_launch_failure', prompt: '尚未启动的委托',
    error: 'Runtime preparation failed: working directory is not available on this host',
  }

  await page.route('**/api/v1/runs?*target_kind=manager*', async route => {
    const response = await route.fetch()
    if (!response.ok()) {
      await route.fulfill({ response })
      return
    }
    const body = await response.json()
    await route.fulfill({ response, json: { ...body, items: [...body.items, waiting, blocker, launchFailure] } })
  })
  await page.route('**/api/v1/runs/' + blocker.id, route => route.fulfill({ json: blocker }))
  await connect(page, 'manager')
  const cardA = page.getByRole('article', { name: blocker.prompt })
  const cardB = page.getByRole('article', { name: waiting.prompt })
  await expect(cardA.getByText('进程已退出，业务结果待核对。')).toBeVisible()
  const neverStarted = page.getByRole('article', { name: launchFailure.prompt })
  await expect(neverStarted.getByText(launchFailure.error)).toBeVisible()
  await expect(neverStarted.getByText('进程已退出，业务结果待核对。')).toHaveCount(0)
  await expect(cardB.getByText('待核对', { exact: true })).toBeVisible()
  await cardB.getByRole('button', { name: '查看阻塞执行' }).click()
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await expect(drawer.getByRole('heading', { name: blocker.prompt })).toBeVisible()
  await expect(drawer.getByText('进程已退出，业务结果待核对。')).toBeVisible()
  await drawer.getByRole('button', { name: '关闭详情' }).click()

  const independent = page.getByRole('checkbox', { name: '新建独立委托' })
  await expect(independent).not.toBeChecked()
  await independent.check()
  await expect(independent).toHaveAccessibleDescription('我确认这项委托与待核对的执行在操作和外部影响上彼此独立。')
  const prompt = '不共用原委托会话的新任务'
  await page.getByLabel('Manager 委托').fill(prompt)
  const accepted = page.waitForResponse(response => response.url().endsWith('/api/v1/runs') && response.request().method() === 'POST')
  await page.getByRole('button', { name: '提交委托' }).click()
  const response = await accepted
  expect(response.status(), await response.text()).toBe(202)
  expect(response.request().postDataJSON()).toMatchObject({ target_kind: 'manager', role: 'manager', prompt, independent: true })
  const saved = await response.json()
  const persisted = await request.get('/api/v1/runs/' + saved.id, { headers })
  expect(await persisted.json()).toMatchObject({ id: saved.id, prompt, independent: true })
  await expect(page.getByRole('article', { name: prompt }).getByText('独立委托', { exact: true })).toBeVisible()
})

test('persists concurrency settings and rejects a stale editor', async ({ page, context, request }) => {
  await connect(page, 'settings')
  const stale = await context.newPage()
  await connect(stale, 'settings')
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

test('an open Manager page observes work promoted from a legacy pending request', async ({ page }) => {
  const previousRun = {
    id: 'R_legacy_a', role: 'manager', target_kind: 'manager', target: 'default', profile: 'codex',
    prompt: '旧版本执行 A', status: 'failed', needs_review: true,
    ended_at: '2026-12-01T09:01:00Z', created_at: '2026-12-01T09:00:00Z',
    error: 'Harness completed without a checkpoint',
  }
  const finishedRun = {
    id: 'R_legacy_b', role: 'manager', target_kind: 'manager', target: 'default', profile: 'codex',
    prompt: '旧版本保留的委托 B', status: 'finished',
    created_at: '2026-12-01T09:04:00Z', checkpoint: { summary: '已处理旧版本保留的委托' },
  }
  const reconciled = { ...previousRun, needs_review: false }
  let records: (typeof previousRun | typeof finishedRun)[] = [previousRun]
  let navigations = 0
  page.on('framenavigated', frame => {
    if (frame === page.mainFrame()) navigations++
  })
  await page.route('**/api/v1/runs?*target_kind=manager*', async route => {
    const response = await route.fetch()
    if (!response.ok()) {
      await route.fulfill({ response })
      return
    }
    await route.fulfill({ response, json: { items: records, next_cursor: '' } })
  })
  await page.clock.install()
  await connect(page, 'manager')

  const a = page.getByRole('article', { name: previousRun.prompt })
  const b = page.getByRole('article', { name: finishedRun.prompt })
  await expect(a.getByText('待核对', { exact: true })).toBeVisible()
  await expect(b).toHaveCount(0)

  // A is reconciled externally while the old Pending request has no Run yet.
  records = [reconciled]
  await page.clock.fastForward(5100)
  await expect(a.getByText('执行异常', { exact: true })).toBeVisible()
  await expect(b).toHaveCount(0)

  records = [finishedRun, reconciled]
  await page.clock.fastForward(5100)
  await expect(b.getByText(finishedRun.checkpoint.summary, { exact: true })).toBeVisible()
  await expect(b.getByText('已结算', { exact: true })).toBeVisible()
  expect(navigations).toBe(1)
})
