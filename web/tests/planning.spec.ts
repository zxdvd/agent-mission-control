import { expect, test, type APIRequestContext, type Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

async function create(request: APIRequestContext, path: string, data: Record<string, unknown>) {
  const response = await request.post('/api/v1' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function connect(page: Page, route: string) {
  await page.goto('/' + route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: /连接|保存|登录/ }).click()
}

test('Goals and Projects has one labeled create action, and the existing create link still works', async ({ page, request }) => {
  await connect(page, '#/missions')
  const createProject = page.getByRole('button', { name: '新建项目', exact: true })
  await expect(createProject).toHaveCount(1)
  await expect(createProject).toHaveText('新建项目', { useInnerText: true })
  await page.setViewportSize({ width: 390, height: 740 })
  await expect(createProject).toHaveCount(1)
  await expect(createProject).toHaveText('新建项目', { useInnerText: true })
  await expect(createProject).toBeInViewport()
  await createProject.click()
  const form = page.getByRole('dialog', { name: '新建项目' })
  const kind = form.getByRole('combobox', { name: '类型', exact: true })
  await expect(kind).toHaveValue('project')
  await expect(kind.getByRole('option', { name: '长期目标' })).toHaveCount(1)
  await form.getByLabel('名称', { exact: true }).fill('演练项目入口')
  await form.getByRole('button', { name: '创建', exact: true }).click()
  await expect(page.getByRole('heading', { name: '演练项目入口', exact: true })).toBeVisible()
  const projectID = page.url().match(/\/mission\/([^?]+)/)?.[1]
  expect(projectID).toBeTruthy()
  const project = await request.get(`/api/v1/missions/${projectID}`, { headers })
  expect(await project.json()).toMatchObject({ kind: 'project' })

  await page.goto('/#/missions/create/mission')
  await kind.selectOption('service')
  await form.getByLabel('名称', { exact: true }).fill('旧链接创建持续服务')
  await form.getByRole('button', { name: '创建', exact: true }).click()
  await expect(page.getByRole('heading', { name: '旧链接创建持续服务', exact: true })).toBeVisible()
  const serviceID = page.url().match(/\/mission\/([^?]+)/)?.[1]
  expect(serviceID).toBeTruthy()
  const service = await request.get(`/api/v1/missions/${serviceID}`, { headers })
  expect(await service.json()).toMatchObject({ kind: 'service' })
})

test('a project directory can be set, changed, read after reload, and cleared', async ({ page, request }) => {
  await connect(page, '#/missions/create/mission')
  const form = page.getByRole('dialog', { name: '新建项目' })
  await form.getByLabel('名称', { exact: true }).fill('按项目配置工作目录')
  const directory = '项目默认目录'
  const initial = '/workspace/browser-fixtures/project'
  await expect(form.getByRole('textbox', { name: directory })).toBeVisible()
  await form.getByRole('textbox', { name: directory }).fill(initial)
  await form.getByRole('button', { name: '创建', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '目标与项目详情' })
  await expect(drawer.getByText(initial, { exact: true })).toBeVisible()
  const projectID = page.url().match(/\/mission\/([^?]+)/)?.[1]
  expect(projectID).toBeTruthy()
  const path = `/api/v1/missions/${projectID}`

  await drawer.getByRole('button', { name: '编辑项目' }).click()
  const editor = drawer.getByRole('textbox', { name: directory })
  await expect(editor).toHaveValue(initial)
  const updated = '/workspace/browser-fixtures/project-v2'
  await editor.fill(updated)
  await drawer.getByRole('button', { name: '保存修改' }).click()
  await expect(drawer.getByText(updated, { exact: true })).toBeVisible()
  await page.reload()
  await expect(drawer.getByText(updated, { exact: true })).toBeVisible()

  await drawer.getByRole('button', { name: '筛选此项目的工作' }).click()
  const main = page.getByRole('main')
  await expect(main.getByRole('combobox', { name: '筛选所属项目、目标或服务' })).toHaveValue(projectID!)
  await main.locator('.page').getByRole('button', { name: '新建工作', exact: true }).click()
  const newWork = page.getByRole('dialog', { name: '新建工作' })
  const ownership = newWork.getByRole('combobox', { name: '所属项目、目标或服务' })
  await expect(ownership.getByRole('option', { name: '按项目配置工作目录' })).toHaveCount(1)
  await expect(ownership).toHaveValue(projectID!)
  await newWork.getByRole('textbox', { name: '工作标题' }).fill('使用项目设置的执行目录')
  await newWork.getByRole('button', { name: '新建工作', exact: true }).click()
  const work = page.getByRole('dialog', { name: '工作详情' })
  await expect(work.getByRole('heading', { name: '使用项目设置的执行目录' })).toBeVisible()
  await expect(work.getByRole('button', { name: '按项目配置工作目录' })).toBeVisible()

  await page.goto(`/#/missions/mission/${projectID}`)
  await drawer.getByRole('button', { name: '编辑项目' }).click()
  await editor.clear()
  await drawer.getByRole('button', { name: '保存修改' }).click()
  await expect(drawer.getByText('未设置', { exact: true })).toBeVisible()
  expect(await (await request.get(path, { headers })).json()).toMatchObject({ kind: 'project', default_cwd: '' })
})

test('a rolling plan carries forward an entry with its related mission and outcome', async ({ page, request }) => {
  const mission = await create(request, '/missions', { title: '减少交付接续遗漏', kind: 'goal' })
  const oldPlan = await create(request, '/plans', { title: '上一周期', period_start: '2024-02-05', period_end: '2024-02-11', status: 'closed' })
  const earlier = await create(request, '/plans/' + oldPlan.id + '/entries', { title: '核对重启后的待办', target_type: 'mission', target_id: mission.id })
  const today = new Date()
  const day = (offset: number) => new Date(today.getTime() + offset * 86400000).toISOString().slice(0, 10)
  const plan = await create(request, '/plans', { title: '接续验证周期', period_start: day(-1), period_end: day(5), scope: 'week' })

  await connect(page, '#/plans/plan/' + plan.id + '?period=week')
  const drawer = page.getByRole('dialog', { name: '规划详情' })
  await drawer.getByRole('button', { name: '添加条目', exact: true }).click()
  await drawer.getByLabel('条目标题').fill('实测重启接续')
  await drawer.getByLabel('关联类型').selectOption('mission')
  await drawer.getByLabel('关联对象 ID').fill(mission.id)
  await drawer.getByLabel('预期结果').fill('重启后仍能读到未处理输入')
  await drawer.getByLabel('条目状态').selectOption('committed')
  await drawer.getByLabel('上一时间窗口的计划条目 ID').fill(earlier.id)
  await drawer.getByLabel('调整原因').fill('上次没有可用的测试环境')
  await drawer.getByRole('button', { name: '添加条目', exact: true }).click()
  await expect(drawer.getByRole('button', { name: '实测重启接续' })).toBeVisible()
  await expect(drawer).toContainText('重启后仍能读到未处理输入')

  const response = await request.get('/api/v1/plans/' + plan.id + '?include_related_missions=true', { headers })
  expect(response.ok(), await response.text()).toBeTruthy()
  const saved = await response.json()
  expect(saved.entries).toEqual([expect.objectContaining({ status: 'committed', carryover_from: earlier.id, target_id: mission.id })])
  expect(saved.related_missions).toEqual([expect.objectContaining({ id: mission.id })])
  await drawer.getByRole('button', { name: '关闭详情' }).click()
  const main = page.getByRole('main')
  await expect(main.getByRole('button', { name: '减少交付接续遗漏' })).toBeVisible()
})

test('work details show deployment evidence for each linked output and mark an unknown merge', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '逐项核对交付' })
  const deployed = await create(request, '/artifacts', {
    uri: 'https://example.test/team/service/-/merge_requests/2001', title: '已记录生产事实', work_id: work.id,
  })
  await create(request, '/artifacts', {
    uri: 'https://example.test/team/service/-/merge_requests/2002', title: '等待外部反馈', work_id: work.id,
  })
  await create(request, '/verifications', {
    kind: 'deployment', target_refs: [deployed.id], environment: 'production', verdict: 'confirmed',
    summary: '确认已覆盖首个产物', evidence_refs: ['https://example.test/pipelines/2001'],
  })

  await connect(page, '#/work/work/' + work.id)
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  await expect(drawer).toContainText('1/2 确认部署')
  const rows = drawer.locator('.planning-artifact-row')
  await expect(rows.filter({ hasText: '已记录生产事实' })).toContainText('已确认部署')
  const unconfirmed = rows.filter({ hasText: '等待外部反馈' })
  await expect(unconfirmed).toContainText('合并 未知')
  await expect(unconfirmed).toContainText('部署未确认')
  await expect(unconfirmed).toContainText('等待首次同步')
})

test('Work continuation links open only active records from the top of the drawer', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '直接接续本地演练', continuation_md: '按当前记录核对接续' })
  const target = { target_kind: 'work', target: work.id }
  const stopped = await create(request, '/runs', { ...target, prompt: '已取消的执行' })
  await create(request, `/runs/${stopped.id}/cancel`, {})
  const run = await create(request, '/runs', { ...target, prompt: '排队中的演练执行' })
  const schedule = await create(request, '/schedules', { ...target, after: '2h', prompt: '已启用的后续演练' })
  const paused = await create(request, '/schedules', { ...target, after: '24h', prompt: '已暂停的安排' })
  await create(request, `/schedules/${paused.id}/pause`, {})
  const binding = { management_mode: 'managed', primary_followup_kind: 'work', primary_followup_ref: work.id }
  const artifact = await create(request, '/artifacts', {
    ...binding, title: '绑定事件接续的产物', uri: 'https://fixture.invalid/work-continuation/managed',
  })
  await create(request, '/artifacts', {
    ...binding, hidden: true, title: '已隐藏的跟进产物', uri: 'https://fixture.invalid/work-continuation/hidden',
  })
  await create(request, '/artifacts', {
    work_id: work.id, title: '仅观察的关联产物', uri: 'https://fixture.invalid/work-continuation/tracked',
  })
  const scope = { target_type: 'work', target_id: work.id }
  const attention = await create(request, '/attentions', { ...scope, question: '是否继续演练？' })
  const withdrawn = await create(request, '/attentions', { ...scope, question: '已撤回的问题' })
  const withdrawal = await request.patch(`/api/v1/attentions/${withdrawn.id}`, { headers, data: {
    state: 'withdrawn', reason: '演练结束', expected_revision: withdrawn.revision,
  } })
  expect(withdrawal.ok(), await withdrawal.text()).toBeTruthy()

  await connect(page, '#/work/work/' + work.id)
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  const continuation = drawer.locator('section').filter({ has: page.getByRole('heading', { name: '实际接续安排' }) })
  const records = [
    { title: run.prompt, kind: 'run', id: run.id, dialog: '执行详情' },
    { title: schedule.prompt, kind: 'schedule', id: schedule.id, dialog: '定时安排详情' },
    { title: artifact.title, kind: 'artifact', id: artifact.id, dialog: '产物详情' },
    { title: attention.question, kind: 'attention', id: attention.id, dialog: '关注事项详情' },
  ]
  for (const record of records) await expect(continuation.getByRole('button', { name: record.title, exact: false })).toBeVisible()
  for (const title of ['已取消的执行', '已暂停的安排', '已隐藏的跟进产物', '仅观察的关联产物', '已撤回的问题']) {
    await expect(continuation.getByRole('button', { name: title, exact: false })).toHaveCount(0)
  }
  for (const record of records) {
    await continuation.getByRole('button', { name: record.title, exact: false }).click()
    await expect(page).toHaveURL(new RegExp(`/${record.kind}/${record.id}$`))
    await expect(page.getByRole('dialog', { name: record.dialog })).toContainText(record.title)
    await page.goBack()
    await expect(drawer.getByRole('button', { name: '概况' })).toHaveAttribute('aria-pressed', 'true')
  }
})

test('a persisted entry adjustment appears in both Planning and Activity and opens its plan', async ({ page, request }) => {
  const today = new Date()
  const day = (offset: number) => new Date(today.getTime() + offset * 86400000).toISOString().slice(0, 10)
  const plan = await create(request, '/plans', { title: '延期有原因的本周规划', scope: 'week', period_start: day(-1), period_end: day(5) })
  const entry = await create(request, `/plans/${plan.id}/entries`, { title: '核对演练环境', status: 'committed' })
  const reason = '测试数据尚未准备，顺延到下期'
  const patch = await request.patch(`/api/v1/plans/${plan.id}/entries/${entry.id}`, { headers, data: {
    status: 'deferred', reason, expected_revision: entry.revision,
  } })
  expect(patch.ok(), await patch.text()).toBeTruthy()

  await connect(page, '#/plans')
  const main = page.getByRole('main')
  const adjustment = main.getByRole('button', { name: new RegExp(reason) })
  await expect(adjustment).toBeVisible()
  await adjustment.click()
  const detail = page.getByRole('dialog', { name: '规划详情' })
  await expect(page).toHaveURL(new RegExp(`/plan/${plan.id}$`))
  await expect(detail).toContainText(reason)
  await page.goBack()
  await main.getByRole('button', { name: '查看动态', exact: true }).click()
  await expect(main.getByRole('heading', { name: '计划调整', exact: true })).toBeVisible()
  await main.getByRole('button', { name: new RegExp(reason) }).click()
  await expect(page).toHaveURL(new RegExp(`/plan/${plan.id}\\?`))
  await expect(detail).toContainText(reason)
})

test('one retry recovers both sections that use the current plan detail', async ({ page, request }) => {
  const today = new Date().toISOString().slice(0, 10)
  await create(request, '/plans', { title: '计划详情恢复', scope: 'week', status: 'active', period_start: today, period_end: today })
  const detail = /\/api\/v1\/plans\/[^/?]+\?include_related_missions=true$/
  await page.route(detail, route => route.fulfill({
    status: 503, json: { error: { code: 'unavailable', message: '暂时无法读取本期计划' } },
  }))
  await connect(page, '#/plans')
  const error = page.getByRole('alert').filter({ hasText: '暂时无法读取本期计划' })
  await expect(error).toHaveCount(1)
  await expect(page.getByText('暂无关联目标', { exact: true })).toBeHidden()
  await page.unroute(detail)
  const recovered = page.waitForResponse(response => detail.test(response.url()) && response.ok())
  await error.getByRole('button', { name: '重试' }).click()
  await recovered
  await expect(error).toBeHidden()
})

test('an existing project prepares a draft while the workspace is closed', async ({ page, request }) => {
  const project = await create(request, '/missions', { kind: 'project', title: '值班交接试点' })
  const work = await create(request, '/work', { mission_id: project.id, title: '起草换班表', context_md: '试点只有一位值班员，换班需要纸面交接。' })
  const path = '/api/v1/missions/' + project.id
  await connect(page, '#/missions/mission/' + project.id)
  const drawer = page.getByRole('dialog', { name: '目标与项目详情' })
  await drawer.getByRole('button', { name: '编辑项目' }).click()
  const mode = drawer.getByRole('combobox', { name: '主动跟进', exact: true })
  await expect(mode).toHaveValue('off')
  await mode.selectOption('draft')
  await drawer.getByRole('button', { name: '保存修改' }).click()
  await expect(drawer.getByText('自动准备工作草稿', { exact: true })).toBeVisible()
  await page.goto('about:blank')
  await expect.poll(async () => (await (await request.get(path, { headers })).json()).followup_last_work, { timeout: 18000 }).toBe(work.id)
  await page.goto('/#/overview')
  await page.getByRole('button', { name: /阅读 Manager 草稿/ }).click()
  await expect(page.getByRole('dialog').getByText(/记录当班未结事项、下一班负责人和接手时间/).first()).toBeVisible()
  await page.goto('/#/missions/mission/' + project.id)
  await drawer.getByRole('button', { name: '起草换班表', exact: true }).first().click()
  await expect(page.getByRole('dialog', { name: '工作详情' }).getByText('用一次真实换班核对这三个字段。')).toBeVisible()
  const saved = await (await request.get('/api/v1/work/' + work.id, { headers })).json()
  expect(saved).toMatchObject({ status: 'open', continuation_md: '用一次真实换班核对这三个字段。' })
})

test('Work distinguishes the saved handoff, answered question, release and outstanding acceptance', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '灰度服务交接', continuation_md: '上次等待确认 Artifact 权限' })
  const attention = await create(request, '/attentions', { target_type: 'work', target_id: work.id, question: 'Artifact 权限范围？' })
  const answer = await request.patch('/api/v1/attentions/' + attention.id, { headers, data: { expected_revision: 1, state: 'resolved', answer: 'public，继续' } })
  expect(answer.ok()).toBeTruthy()
  const a = await create(request, '/artifacts', { uri: 'https://example.org/canary-service-release', title: '内部服务灰度', work_id: work.id })
  await create(request, '/verifications', { kind: 'deployment', source_work: work.id, target_refs: [a.id], environment: 'canary', verdict: 'confirmed',
    summary: '前后端灰度已就绪', evidence_refs: ['https://example.org/release/checked'],
    details: { next_owner: 'human', next_action: '用团队账号完成回跳并运行一条真实任务' } })
  await connect(page, '#/work/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByText('上次记录的交接')).toBeVisible()
  await expect(detail.getByText(/Artifact 权限范围？ → public，继续/)).toBeVisible()
  await expect(detail.getByText('前后端灰度已就绪')).toBeVisible()
  await expect(detail.getByText('未同步到对应记录', { exact: true })).toHaveCount(1)
  await expect(detail.getByText(/未同步到与这项工作关联的原 Agent/)).toBeVisible()
  await expect(detail.getByRole('button', { name: '用团队账号完成回跳并运行一条真实任务' })).toBeVisible()
})
