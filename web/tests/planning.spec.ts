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

test('work details show recorded deployment once and omit unevidenced states', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '逐项核对交付' })
  const deployed = await create(request, '/artifacts', {
    uri: 'https://example.test/team/service/-/merge_requests/2001', title: '已记录生产事实', work_id: work.id,
  })
  const awaiting = await create(request, '/artifacts', {
    uri: 'https://example.test/team/service/-/merge_requests/2002', title: '等待外部反馈', work_id: work.id,
  })
  const pending = await create(request, '/verifications', {
    kind: 'deployment', target_refs: [awaiting.id], environment: 'preview', verdict: 'unconfirmed',
    summary: '尚未收到预览环境的回单',
  })
  await create(request, '/verifications', {
    kind: 'deployment', target_refs: [deployed.id], environment: 'production', verdict: 'confirmed',
    summary: '确认已覆盖首个产物', evidence_refs: ['https://example.test/pipelines/2001'],
  })

  await connect(page, '#/work/work/' + work.id)
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  const release = drawer.getByRole('button', { name: /环境发布 · production · 已确认部署/ })
  await expect(release).toBeVisible()
  await expect(drawer.getByText('确认已覆盖首个产物')).toBeVisible()
  const unknown = drawer.locator('.planning-artifact-row').filter({ hasText: '等待外部反馈' })
  await expect(unknown.getByRole('link', { name: /MR !2002/ })).toBeVisible()
  await expect(unknown.locator('.tag')).toHaveCount(0)
  await expect(drawer).not.toContainText('部署未确认')
  await expect(drawer).not.toContainText('1/2 确认部署')
  await drawer.getByRole('button', { name: '产物与证据' }).click()
  await expect(unknown.getByRole('button', { name: new RegExp(pending.summary) })).toContainText('记录结论 · 部署未确认')
  await drawer.getByRole('button', { name: new RegExp(pending.summary) }).click()
  await expect(page).toHaveURL(new RegExp('/verification/' + pending.id + '$'))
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
    ...binding, title: '持续跟进的样本产物', uri: 'https://fixture.invalid/work-continuation/managed',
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
  const continuation = drawer.locator('section').filter({ has: page.getByRole('heading', { name: '需要我处理', exact: true }) })
  const records = [
    { title: run.prompt, kind: 'run', id: run.id, dialog: '执行详情' },
    { title: schedule.prompt, kind: 'schedule', id: schedule.id, dialog: '定时安排详情' },
    { title: artifact.title, kind: 'artifact', id: artifact.id, dialog: '产物详情' },
    { title: attention.question, kind: 'attention', id: attention.id, dialog: '关注事项详情' },
  ]
  const current = drawer.getByRole('group', { name: '当前执行' })
  const recordButton = (record: typeof records[number]) =>
    (record.kind === 'run' ? current : continuation).getByRole('button', { name: record.title, exact: false })
  for (const record of records) await expect(recordButton(record)).toBeVisible()
  await expect(current.getByText(stopped.prompt)).toHaveCount(0)
  for (const title of ['已取消的执行', '已暂停的安排', '已隐藏的跟进产物', '仅观察的关联产物', '已撤回的问题']) {
    await expect(continuation.getByRole('button', { name: title, exact: false })).toHaveCount(0)
  }
  for (const record of records) {
    await recordButton(record).click()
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
  await page.getByRole('button', { name: '全部工作', exact: true }).click()
  const search = page.getByRole('searchbox', { name: '搜索工作事项' })
  await search.fill(work.title)
  await search.press('Enter')
  await page.getByRole('button').filter({ has: page.getByText(work.title, { exact: true }) }).click()
  await expect(page).toHaveURL(url => url.hash.split('?')[0] === '#/work/work/' + work.id)
  const workDrawer = page.getByRole('dialog', { name: '工作详情' })
  await workDrawer.getByRole('button', { name: '动态与运行' }).click()
  await workDrawer.getByRole('button', { name: /Manager 草稿/ }).click()
  await expect(page.getByRole('dialog', { name: '进展详情' })).toContainText('记录当班未结事项、下一班负责人和接手时间')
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
  await expect(detail.getByText('上次等待确认 Artifact 权限')).toHaveCount(0)
  await expect(detail.getByText(/Artifact 权限范围？ → public，继续/)).toBeVisible()
  await expect(detail.getByText('前后端灰度已就绪')).toBeVisible()
  await expect(detail.getByText('未同步到对应记录', { exact: true })).toHaveCount(0)
  await expect(detail.getByText(/未同步到与这项工作关联的原 Agent/)).toHaveCount(0)
  const next = detail.getByRole('button', { name: '用团队账号完成回跳并运行一条真实任务' })
  await expect(next).toBeVisible()
  await next.click()
  await expect(page).toHaveURL(/\/verification\//)
  const acceptance = await create(request, '/verifications', { kind: 'acceptance', target_refs: [work.id], verdict: 'passed',
    summary: '演练账号回跳成功', evidence_refs: ['https://evidence.example.test/acceptance/6'] })
  await page.goto('/#/work/work/' + work.id)
  const result = detail.getByRole('button', { name: /场景验收.*通过/ })
  await expect(result).toBeVisible()
  await result.click()
  await expect(page).toHaveURL(new RegExp('/verification/' + acceptance.id + '$'))
})

test('Work overview gives the recorded result priority over a long background', async ({ page, request }) => {
  const opening = '本次只核对演练版本的发布说明。'
  const tail = '背景后半段的原始核对范围'
  const url = 'https://evidence.example.test/background/42'
  const long = `${opening}\n\n${'逐项对照预览版的接续记录和原始要求。'.repeat(16)}\n\n**${tail}**\n\n[背景原始引用](${url})`
  const short = '只需核对公开清单。'
  const settled = await create(request, '/work', { title: '有结果的长背景', context_md: long })
  const concise = await create(request, '/work', { title: '有结果的短背景', context_md: short })
  const pending = await create(request, '/work', { title: '待执行的长背景', context_md: long })
  const summary = '演练版的三项检查全部通过。'
  for (const card of [settled, concise]) {
    await create(request, '/updates', { target_type: 'work', target_id: card.id, kind: 'result', summary })
  }

  await connect(page, '#/work/work/' + settled.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  const disclosure = detail.getByText('查看完整背景', { exact: true })
  const tailText = detail.getByText(tail, { exact: true })
  const originalLink = detail.getByRole('link', { name: '背景原始引用', exact: true })
  await expect(detail.getByText(summary, { exact: true })).toBeInViewport()
  await expect(detail.getByText(opening).filter({ visible: true })).toBeVisible()
  await expect(tailText).toBeHidden()
  await expect(originalLink).toHaveCount(0)
  await detail.getByRole('button', { name: '产物与证据' }).focus()
  await page.keyboard.press('Tab')
  await expect(disclosure).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(tailText).toBeVisible()
  await expect(originalLink).toHaveAttribute('href', url)

  await page.goto('/#/work/work/' + concise.id)
  await expect(detail.getByText(summary, { exact: true })).toBeVisible()
  await expect(detail.getByText(short, { exact: true })).toBeVisible()
  await expect(disclosure).toHaveCount(0)

  await page.goto('/#/work/work/' + pending.id)
  await expect(detail.getByRole('heading', { name: pending.title })).toBeVisible()
  await expect(tailText).toBeVisible()
  await expect(detail.getByText(summary, { exact: true })).toHaveCount(0)
  await expect(disclosure).toHaveCount(0)
})

test('Work overview keeps business results and evidence ahead of diagnostic references', async ({ page, context, request }) => {
  const mr = 'https://gitlab.example.test/demo/sdk/-/merge_requests/853'
  const ci = 'https://gitlab.example.test/demo/sdk/-/pipelines/771'
  const artifact = await create(request, '/artifacts', { uri: mr, title: '检查样例发布' })
  const worker = 'R_1122334455667788'
  const manager = 'R_0102030405060708'
  const input = 'P_2233445566778899'
  const head = 'b123456789012345678901234567890123456789'
  const handoff = `!853 核验已完成 (Worker Run ${worker} attempt 1 finished)`
  const work = await create(request, '/work', { title: '核验发布风险', continuation_md: handoff,
    outcome: `核对风险和修订建议（Artifact ${artifact.id}）`,
    context_md: `核对预览环境的发布范围。\n\nhead: ${head} · pipeline #771` })
  await create(request, `/work/${work.id}/artifacts/${artifact.id}`, { relation: 'produces' })
  await create(request, '/updates', { target_type: 'work', target_id: work.id, kind: 'progress',
    summary: `!853 核对通过（Manager Run ${manager}、Worker Run ${worker} attempt 1 finished、输入 ${input}）。\n\n[查看 CI 证据](${ci})` })
  const evidence = await (await request.get(`/api/v1/artifacts/${artifact.id}`, { headers })).json()
  await page.route('**/api/v1/artifacts/' + artifact.id + '?*', route => route.fulfill({ json: {
    ...evidence, observation_supported: true, delivery: { ...evidence.delivery, merge: 'merged', freshness: 'fresh' },
  } }))
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await connect(page, '#/work/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByText('!853 核对通过。', { exact: true })).toBeVisible()
  await expect(detail.getByText('核对风险和修订建议', { exact: true })).toBeVisible()
  await expect(detail.getByRole('link', { name: /MR !853/ })).toHaveAttribute('href', mr)
  await expect(detail.getByText('Merged', { exact: true })).toBeVisible()
  await expect(detail.getByRole('link', { name: '查看 CI 证据' })).toHaveAttribute('href', ci)
  await expect(detail.getByRole('heading', { name: '下一步', exact: true })).toBeHidden()
  await expect(detail.getByRole('button', { name: '复制工作 ID' })).toHaveCount(0)
  for (const diagnostic of [worker, manager, input, artifact.id, head, 'pipeline #771']) {
    await expect(detail.getByText(diagnostic, { exact: false }).filter({ visible: true })).toHaveCount(0)
  }
  await detail.getByText('查看完整背景', { exact: true }).click()
  await expect(detail.getByText(head, { exact: false })).toBeVisible()
  await detail.getByRole('button', { name: '动态与运行' }).click()
  await expect(detail.getByText(handoff, { exact: true })).toBeVisible()
  await expect(detail.getByRole('button', { name: new RegExp(manager) })).toBeVisible()
  await detail.getByRole('button', { name: '复制工作 ID' }).click()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(work.id)

  const decision = await create(request, '/attentions', { target_type: 'work', target_id: work.id, question: '请确认是否启用预览入口。' })
  await page.goto('/#/work/work/' + work.id)
  await page.reload()
  await expect(detail.getByText('需要我处理', { exact: true })).toBeVisible()
  await detail.getByRole('button', { name: decision.question, exact: true }).click()
  await expect(page).toHaveURL(new RegExp('/attention/' + decision.id + '$'))
})

test('a sparse Work keeps its links and editing controls without invented progress', async ({ page, context, request }, info) => {
  const work = await create(request, '/work', { title: 'DOC-218 · 整理发布说明' })
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await connect(page, '#/work/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByRole('heading', { name: work.title })).toBeVisible()
  await expect(detail).not.toContainText(work.id)
  for (const empty of ['未归属', '未登记', '未同步', '暂无', '环境发布', '场景验收']) await expect(detail).not.toContainText(empty)
  for (const name of ['下一步', '当前进展', '关联产物']) await expect(detail.getByRole('heading', { name })).toBeHidden()
  await expect(detail.getByRole('button', { name: '补充进展' })).toBeInViewport()
  await info.attach('sparse-work', { body: await detail.screenshot(), contentType: 'image/png' })
  await detail.getByRole('button', { name: '复制详情链接' }).click()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(page.url())
  await detail.getByRole('button', { name: '编辑工作' }).click()
  await expect(detail.getByLabel('接续摘要')).toBeVisible()
  await detail.getByRole('button', { name: '取消', exact: true }).click()
  await detail.getByRole('button', { name: '补充进展' }).click()
  await detail.getByLabel('进展', { exact: true }).fill('发布说明已整理完成')
  await detail.getByRole('button', { name: '保存进展' }).click()
  await expect(detail.getByText('发布说明已整理完成')).toBeVisible()
  const saved = await (await request.get('/api/v1/work/' + work.id, { headers })).json()
  const renamed = await request.patch('/api/v1/work/' + work.id, { headers, data: { expected_revision: saved.revision, title: work.id } })
  expect(renamed.ok()).toBeTruthy()
  await page.reload()
  await expect(detail.getByRole('heading', { name: '工作事项', exact: true })).toBeVisible()
  await expect(detail).not.toContainText(work.id)
})

test('Work overview preserves scoped evidence, provider links and a human decision', async ({ page, context, request }, info) => {
  const handoff = '沿用发布清单中的验收步骤。'
  const work = await create(request, '/work', { title: 'SDK-416 · 核对试用版交付', continuation_md: handoff })
  const refs = [
    { label: 'MR !123', title: '补齐示例配置', uri: 'https://gitlab.example.test/demo/sdk/-/merge_requests/123', merge: 'merged' },
    { label: 'CR 204', title: '更新 CR 2048 的使用说明', uri: 'https://review.example.test/c/demo/sdk/+/204', merge: 'open' },
    { label: 'PR #37', title: '整理示例脚本', uri: 'https://github.example.test/demo/sdk/pull/37', merge: 'unknown' },
  ]
  const artifacts = []
  for (const ref of refs) artifacts.push(await create(request, '/artifacts', { uri: ref.uri, title: ref.title, work_id: work.id }))
  await create(request, '/verifications', { kind: 'deployment', target_refs: [artifacts[0].id], source_work: work.id, environment: 'preview',
    verdict: 'rolled_back', summary: '预览环境已回滚到前一版。', evidence_refs: ['https://evidence.example.test/preview/8'] })
  const decision = await create(request, '/attentions', { target_type: 'work', target_id: work.id, question: '是否重新开放预览？' })
  const workPath = '/api/v1/work/' + work.id
  await page.route('**' + workPath, async route => {
    const response = await route.fetch()
    if (!response.ok()) return route.fulfill({ response })
    const snapshot = await response.json()
    await route.fulfill({ response, json: { ...snapshot, next_step: {
      kind: 'merged', artifact_id: artifacts[0].id, artifact_title: refs[0].title, source: 'discovery',
      recorded_at: '2026-12-06T09:00:00Z', handoff_at: '2026-12-06T08:00:00Z', merged: 1, open: 1, closed: 0, unknown: 0,
    } } })
  })
  // Supply the two recorded SCM lifecycle states on the local artifact detail reads.
  for (const [i, ref] of refs.entries()) {
    if (ref.merge === 'unknown') continue
    await page.route('**/api/v1/artifacts/' + artifacts[i].id + '?*', async route => {
      const response = await route.fetch()
      const data = await response.json()
      Object.assign(data.delivery, { merge: ref.merge, freshness: 'fresh' })
      await route.fulfill({ response, json: data })
    })
  }
  await context.route('https://*.example.test/**', route => route.fulfill({ contentType: 'text/plain', body: 'Synthetic delivery' }))
  await connect(page, '#/overview/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail).not.toHaveAttribute('aria-modal', 'true')
  const question = detail.getByRole('button', { name: decision.question, exact: true })
  await expect(question).toHaveCount(1)
  await expect(detail.getByText('需要我处理')).toBeVisible()
  await expect(detail).not.toContainText('核对后续安排')
  const merged = detail.locator('.planning-artifact-row').filter({ hasText: refs[0].title })
  await expect(detail.locator('.work-next')).not.toContainText(refs[0].title)
  await expect(merged).toHaveCount(1)
  await expect(merged).toContainText('来源列表')
  await expect(merged.getByRole('button', { name: 'PMC 记录' })).toHaveCount(0)
  await expect(detail.getByRole('button', { name: /preview.*已知回滚/ })).toBeVisible()
  await expect(detail.getByText(handoff, { exact: true })).toHaveCount(0)
  for (const ref of refs) {
    const row = detail.locator('.planning-artifact-row').filter({ hasText: ref.label })
    const link = row.getByRole('link', { name: ref.label + ' · ' + ref.title, exact: true })
    await expect(link).toHaveAttribute('href', ref.uri)
    if (ref.merge === 'unknown') await expect(row.locator('.tag')).toHaveCount(0)
    else await expect(row.locator('.tag')).toHaveText(ref.merge === 'merged' ? 'Merged' : 'Open')
    const popup = context.waitForEvent('page')
    await link.click()
    const external = await popup
    await expect(external).toHaveURL(ref.uri)
    await expect(external.locator('body')).toHaveText('Synthetic delivery')
    await external.close()
    await expect(page).toHaveURL(new RegExp('/work/' + work.id + '$'))
  }
  await expect(detail).not.toContainText('工作产出')
  await expect(detail).not.toContainText('部署未确认')
  await expect(detail).not.toContainText(work.id)
  await expect(page.getByText('已连接 PMC 服务', { exact: true })).toBeHidden()
  await page.mouse.move(0, 0)
  await info.attach('delivery-work', { body: await detail.screenshot(), contentType: 'image/png' })
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(question).toBeInViewport()
  await expect(detail).toHaveAttribute('aria-modal', 'true')
  const mobilePR = detail.getByRole('link', { name: 'PR #37 · 整理示例脚本', exact: true })
  await expect(mobilePR).toBeInViewport()
  const popup = page.waitForEvent('popup')
  await mobilePR.click()
  const original = await popup
  await expect(original).toHaveURL(refs[2].uri)
  await original.close()
  await expect(page).toHaveURL(new RegExp('/work/' + work.id + '$'))
  await info.attach('mobile-work', { body: await detail.screenshot(), contentType: 'image/png' })
  await question.click()
  await expect(page).toHaveURL(new RegExp('/attention/' + decision.id + '$'))
})

test('an overview decision leads to its Work, all linked evidence and original Run', async ({ page, request }, info) => {
  const handoff = '对照预览记录。\n\n保留这段交接原文和换行。'
  const work = await create(request, '/work', { title: 'DOC-471 · 核对示例发布', continuation_md: handoff })
  const question = await create(request, '/attentions', { target_type: 'work', target_id: work.id, question: '示例发布可以交给文档组了吗？' })
  const run = await create(request, '/runs', { target_kind: 'work', target: work.id, prompt: '检查示例渲染' })
  const items = []
  for (const [i, title] of ['更新示例', '补齐文档', '同步索引', '参考模板', '讨论笔记'].entries()) {
    items.push(await create(request, '/artifacts', { work_id: work.id, relation: i < 3 ? 'produces' : 'reference',
      uri: 'https://gitlab.example.test/docs/demo/-/merge_requests/' + (701 + i), title }))
  }
  await create(request, '/work/' + work.id + '/artifacts/' + items[0].id, { relation: 'covers', note: '预览范围' })
  const proof = await create(request, '/verifications', { kind: 'deployment', target_refs: [items[0].id],
    environment: 'preview', verdict: 'confirmed', summary: '示例已在预览环境打开', evidence_refs: ['https://evidence.example.test/docs/1'] })
  await connect(page, '#/overview')
  const decision = page.getByRole('region', { name: /待回答问题/ }).getByRole('button', { name: question.question + '，查看详情' })
  await expect(decision).toBeVisible()
  await info.attach('workspace-overview', { body: await page.screenshot(), contentType: 'image/png' })
  await decision.click()
  await page.getByRole('dialog', { name: '关注事项详情' }).getByRole('button', { name: '查看原工作' }).click()
  const card = page.getByRole('dialog', { name: '工作详情' })
  await expect(page).toHaveURL(new RegExp('/work/' + work.id + '$'))
  await expect(card.getByRole('heading', { name: work.title })).toBeVisible()
  const rows = card.locator('.planning-artifact-row')
  await expect(rows).toHaveCount(3)
  await expect(card.getByRole('link', { name: /MR !701 · 更新示例/ })).toBeVisible()
  await expect(card.getByText('讨论笔记', { exact: false })).toHaveCount(0)
  await expect(card).not.toContainText('保留这段交接原文')
  await info.attach('work-preview', { body: await card.screenshot(), contentType: 'image/png' })
  await card.getByRole('button', { name: /产物与证据.*5 项产物/ }).click()
  await expect(rows).toHaveCount(5)
  const output = rows.filter({ hasText: 'MR !701' })
  await expect(output).toHaveCount(1)
  await expect(output.getByText('工作产出', { exact: true })).toBeVisible()
  await expect(output.getByText(/预览范围/).filter({ visible: true })).toBeVisible()
  await expect(output.getByRole('button', { name: new RegExp(proof.summary) })).toBeVisible()
  await expect(output.getByRole('button', { name: /移除产物关系/ })).toHaveCount(2)
  await output.getByRole('button', { name: /移除产物关系.*覆盖范围/ }).click()
  await expect(output.getByRole('button', { name: /移除产物关系.*覆盖范围/ })).toHaveCount(0)
  await expect(output.getByRole('button', { name: /移除产物关系.*工作产出/ })).toBeVisible()
  await expect(output.getByRole('button', { name: new RegExp(proof.summary) })).toBeVisible()
  await info.attach('work-evidence', { body: await card.screenshot(), contentType: 'image/png' })
  await output.getByRole('button', { name: new RegExp(proof.summary) }).click()
  await expect(page).toHaveURL(new RegExp('/verification/' + proof.id + '$'))
  await page.goBack()
  await expect(card.getByRole('button', { name: '产物与证据' })).toHaveAttribute('aria-expanded', 'true')
  await output.getByRole('button', { name: 'PMC 记录', exact: true }).click()
  const artifact = page.getByRole('dialog', { name: '产物详情' })
  await artifact.getByRole('tab', { name: '验证证据' }).click()
  await expect(artifact).toContainText(proof.summary)
  await page.goBack()
  await card.getByRole('button', { name: '动态与运行' }).click()
  await expect(card.getByText('保留这段交接原文和换行。')).toBeVisible()
  await expect(card.locator('.planning-artifact-row')).toHaveCount(0)
  await card.getByRole('button', { name: new RegExp(run.prompt) }).click()
  await expect(page).toHaveURL(new RegExp('/run/' + run.id + '$'))
  await page.reload()
  await expect(page.getByRole('dialog', { name: '执行详情' })).toContainText(run.prompt)
})

test('a Work artifact without a web review URL keeps its PMC record reachable', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '查阅历史评审记录' })
  const legacy = await create(request, '/artifacts', { title: '历史 PR #22', uri: 'urn:sample:review:22', work_id: work.id })
  const missing = await create(request, '/artifacts', { title: '旧版合入记录', uri: 'https://gitlab.example.test/demo/sdk/-/merge_requests/22', work_id: work.id })
  // Legacy read fixture: neither the Work relation nor the artifact supplies a browser URL.
  const snapshot = await (await request.get('/api/v1/work/' + work.id, { headers })).json()
  delete snapshot.artifacts.find((link: { artifact_id: string }) => link.artifact_id === missing.id).uri
  const artifact = await (await request.get('/api/v1/artifacts/' + missing.id, { headers })).json()
  await page.route('**/api/v1/work/' + work.id, route => route.fulfill({ json: snapshot }))
  await page.route('**/api/v1/artifacts/' + missing.id + '?*', route => route.fulfill({ json: { ...artifact, uri: '' } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  for (const item of [legacy, missing]) {
    const row = detail.locator('.planning-artifact-row').filter({ hasText: item.title })
    const record = row.getByRole('button', { name: item.title, exact: true })
    await expect(record).toBeVisible()
    await expect(row.getByRole('link')).toHaveCount(0)
    await record.click()
    await expect(page).toHaveURL(new RegExp('/artifact/' + item.id + '$'))
    await page.goBack()
  }
})

test('the full Work evidence tab separates external gates, independent review and manual records', async ({ page, request }) => {
  const phase = '已送审，等待评审与发布验证'
  const work = await create(request, '/work', { title: '核对示例发布', phase })
  const cr = await create(request, '/artifacts', { work_id: work.id, title: '补齐发布前检查', uri: 'https://review.example.test/c/' + work.id + '/docs/+/204' })
  const manual = await create(request, '/artifacts', { work_id: work.id, title: '浏览器验收记录', uri: 'https://evidence.example.test/' + work.id + '/browser/31' })
  const mr = await create(request, '/artifacts', { work_id: work.id, title: '更新发布说明', uri: 'https://gitlab.example.test/' + work.id + '/docs/-/merge_requests/71' })
  const proof = await create(request, '/verifications', { kind: 'acceptance', target_refs: [manual.id], verdict: 'inconclusive',
    summary: '浏览器走查记录', evidence_refs: [manual.uri] })
  await page.route('**/api/v1/artifacts?work_id=' + work.id + '&*', async route => {
    const response = await route.fetch()
    const data = await response.json()
    for (const item of data.items) {
      if (item.id !== cr.id && item.id !== mr.id) continue
      item.observed_at = new Date(Date.now() - 180000).toISOString()
      Object.assign(item.delivery, { freshness: 'fresh', merge: 'open', verification: 'none', gerrit_watch_baseline: true,
        review_steps: item.id === cr.id ? ['waiting_review', 'waiting_checks'] : ['ready'] })
    }
    await route.fulfill({ response, json: data })
  })
  await page.setViewportSize({ width: 390, height: 844 })
  await connect(page, '#/work/work/' + work.id + '?detailTab=verification')
  const card = page.getByRole('dialog', { name: '工作详情' })
  const rows = card.locator('.planning-artifact-row')
  await expect(rows).toHaveCount(3)
  const change = rows.filter({ hasText: cr.title })
  const merge = rows.filter({ hasText: mr.title })
  const record = rows.filter({ hasText: manual.title })
  await expect(change.getByText('Gerrit', { exact: true })).toBeVisible()
  await expect(change.getByText('等人评审（Code-Review） · 等必需检查（Verified）', { exact: true })).toBeVisible()
  await expect(merge.getByText('GitLab', { exact: true })).toBeVisible()
  await expect(merge.getByText('已满足合并条件')).toBeVisible()
  for (const row of [change, merge]) {
    await expect(row.getByText('PMC 独立审查')).toBeVisible()
    await expect(row.getByText('未确认', { exact: true })).toBeVisible()
    await expect(row.getByRole('button', { name: '合入后核对工作' })).toBeEnabled()
    await expect(row.getByText('工作产出', { exact: true })).toBeHidden()
  }
  await expect(record.getByText('手工记录', { exact: true })).toBeVisible()
  await expect(record.getByText(/通过|独立审查|不支持自动观察/)).toBeHidden()
  expect(await card.evaluate(el => el.scrollWidth <= el.clientWidth)).toBe(true)
  await record.getByRole('button', { name: manual.title, exact: true }).focus()
  await page.keyboard.press('Tab')
  await expect(record.getByRole('link', { name: /打开原链接/ })).toBeFocused()
  await page.keyboard.press('Tab')
  await expect(record.getByRole('button', { name: /移除产物关系/ })).toBeFocused()
  await expect(record.getByRole('button', { name: new RegExp(proof.summary) })).toBeVisible()
  await page.keyboard.press('Tab')
  await expect(record.getByRole('button', { name: new RegExp(proof.summary) })).toBeFocused()
  await expect(record.getByText('记录结论 · 结论未确认')).toBeVisible()
  await page.keyboard.press('Enter')
  await expect(page).toHaveURL(new RegExp('/verification/' + proof.id + '$'))
  await page.goBack()
  await expect(card.getByRole('button', { name: '产物与证据' })).toHaveAttribute('aria-expanded', 'true')
  await expect(record.getByRole('link', { name: /打开原链接/ })).toHaveAttribute('href', manual.uri)
})

test('actionable review and scoped release failures stay visible alongside evidence', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '核对示例交付异常' })
  const artifact = await create(request, '/artifacts', { work_id: work.id, title: '修复检查', uri: 'https://gitlab.example.test/' + work.id + '/docs/-/merge_requests/72' })
  const failure = await create(request, '/verifications', { kind: 'deployment', target_refs: [artifact.id], environment: 'preview',
    verdict: 'failed', summary: '预览环境启动失败', evidence_refs: ['https://evidence.example.test/release/72'] })
  const oldHead = 'a'.repeat(40)
  const old = await create(request, '/verifications', { kind: 'acceptance', target_refs: [artifact.id], verdict: 'failed',
    subject: { uri: artifact.uri, revision: oldHead, scope: 'browser' }, summary: '旧版浏览器走查',
    details: { next_owner: 'human', next_action: '重新查看旧版走查' } })
  await create(request, '/attentions', { target_type: 'work', target_id: work.id, question: '是否先核对当前版本？' })
  await page.route('**/api/v1/artifacts?work_id=' + work.id + '&*', async route => {
    const response = await route.fetch()
    const data = await response.json()
    data.items[0].snapshot.revision = 'b'.repeat(40)
    Object.assign(data.items[0].delivery, { freshness: 'fresh', merge: 'open', review_steps: ['ci_failed'],
      personal_review: 're_review', verification: 'historical' })
    await route.fulfill({ response, json: data })
  })
  await connect(page, '#/work/work/' + work.id + '?detailTab=verification')
  const row = page.getByRole('dialog', { name: '工作详情' }).locator('.planning-artifact-row')
  await expect(row.getByText(/CI 未通过.*新版本待我重审/)).toBeVisible()
  await expect(row.getByText('旧版本证据')).toBeVisible()
  await expect(row.getByRole('button', { name: /验收记录.*未通过/ })).toBeVisible()
  await expect(row.getByText(/aaaaaaaa/)).toBeVisible()
  await expect(row.getByText(/重新查看旧版走查/)).toBeHidden()
  await row.getByRole('button', { name: /验收记录.*未通过/ }).click()
  await expect(page).toHaveURL(new RegExp('/verification/' + old.id + '$'))
  await page.goBack()
  await row.getByRole('button', { name: /preview.*部署失败/ }).click()
  await expect(page).toHaveURL(new RegExp('/verification/' + failure.id + '$'))
})

test('stale SCM details and superseded evidence retain their qualifiers', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '重新核对示例交付' })
  const artifact = await create(request, '/artifacts', { work_id: work.id, title: '处理版本变更',
    uri: 'https://gitlab.example.test/' + work.id + '/docs/-/merge_requests/73' })
  const acceptance = { kind: 'acceptance', target_refs: [artifact.id], evidence_refs: ['https://evidence.example.test/browser/73'] }
  const earlier = await create(request, '/verifications', { ...acceptance, verdict: 'passed', summary: '此前的走查' })
  await create(request, '/verifications', { ...acceptance, verdict: 'inconclusive', summary: '重新走查', supersedes: earlier.id })
  await page.route('**/api/v1/artifacts?work_id=' + work.id + '&*', async route => {
    const response = await route.fetch()
    const data = await response.json()
    const item = data.items[0]
    item.last_error = 'fixture timeout'
    Object.assign(item.delivery, { freshness: 'stale', merge: 'open', merge_source: 'detail', review_steps: ['unknown'], verification: 'passed' })
    await route.fulfill({ response, json: data })
  })
  await connect(page, '#/work/work/' + work.id + '?detailTab=verification')
  const row = page.getByRole('dialog', { name: '工作详情' }).locator('.planning-artifact-row')
  await expect(row.getByText('同步失败')).toBeVisible()
  await expect(row.getByText('历史通过 · 待核对')).toBeVisible()
  await expect(row.getByText('上次：Open')).toBeVisible()
  await expect(row.getByRole('button', { name: '合入后核对工作' })).toBeHidden()
  const historical = row.getByRole('button', { name: new RegExp(earlier.summary) })
  await expect(historical).toContainText('记录结论 · 通过')
  await expect(historical).toContainText('已被替代')
})

test('Work opens on its latest recorded conclusion even without an artifact', async ({ page, request }) => {
  const condition = '等独立环境提供本批验证记录。'
  const work = await create(request, '/work', {
    title: '样本查询核对', outcome: '定位耗时操作', context_md: '按指定版本核对日志和测试环境。'.repeat(14),
    health: 'blocked', health_reason: condition, continuation_md: '保留早先的采样步骤。',
  })
  const update = (kind: string, summary: string, evidence_refs: string[] = []) => create(request, '/updates', {
    target_type: 'work', target_id: work.id, kind, summary, evidence_refs,
  })
  await update('result', '前一批样本初步归因到缓存。')
  const summary = '样本对应同一版本，耗时集中在目录查询。代码里有匹配的索引定义，测试环境是否命中仍未验证。'
  const evidence = await update('evidence', '采样日志与版本对照')
  const conclusion = await update('finding', summary, [evidence.id])
  await update('progress', summary) // The execution also copied its conclusion into an ordinary progress note.
  const response = await request.get('/api/v1/work/' + work.id, { headers })
  const card = await response.json()
  const handoff = '已运行工具并阅读 src/private/query.go。'
  await page.route('**/api/v1/work/' + work.id, route => route.fulfill({ json: {
    ...card, operational: 'waiting', operational_reason: 'parked',
    progress: { ...card.progress, latest: [
      { kind: 'run', id: 'R_fixture', summary: handoff, recorded_at: new Date(Date.parse(card.progress.latest[0].recorded_at) + 60_000).toISOString() },
      ...card.progress.latest,
    ] },
  } }))

  await page.setViewportSize({ width: 390, height: 740 })
  await connect(page, '#/work/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  const result = detail.getByRole('heading', { name: '已记录的结论' })
  await expect(result).toBeInViewport()
  await expect(detail.getByText(summary, { exact: true })).toBeInViewport()
  await expect(detail.getByText(summary, { exact: true })).toHaveCount(1)
  await expect(detail.getByText(condition, { exact: true })).toBeVisible()
  await expect(detail).not.toContainText(/前一批样本初步归因|src\/private|需要我处理/)
  const headings = await detail.getByRole('heading', { level: 3 }).allTextContents()
  expect(headings.slice(0, 2)).toEqual(['已记录的结论', '暂搁'])
  await detail.getByRole('button', { name: /查看结论记录/ }).click()
  await expect(page).toHaveURL(new RegExp('/update/' + conclusion.id + '$'))
  await page.getByRole('button', { name: '查看更新' }).click()
  await expect(page).toHaveURL(new RegExp('/update/' + evidence.id + '$'))
})

test('Work with activity alone leaves its conclusion unrecorded', async ({ page, request }) => {
  const work = await create(request, '/work', { title: '只有执行流水的核对', outcome: '确认查询范围' })
  await create(request, '/updates', { target_type: 'work', target_id: work.id, kind: 'progress', summary: '已发起样本采集。' })
  const response = await request.get('/api/v1/work/' + work.id, { headers })
  const card = await response.json()
  await page.route('**/api/v1/work/' + work.id, route => route.fulfill({ json: {
    ...card, progress: { ...card.progress, latest: [
      { kind: 'run', id: 'R_fixture', summary: 'Runner checked src/private/adapter.go', recorded_at: new Date(Date.parse(card.progress.latest[0].recorded_at) + 60_000).toISOString() },
      ...card.progress.latest,
    ] },
  } }))
  await connect(page, '#/work/work/' + work.id)
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByText('尚无已记录的工作结论', { exact: true })).toBeInViewport()
  await expect(detail.getByText('已发起样本采集。', { exact: true })).toBeVisible()
  await expect(detail).not.toContainText('src/private/adapter.go')
  await detail.getByRole('button', { name: '动态与运行' }).click()
  await expect(detail.getByRole('button', { name: '已发起样本采集。' })).toBeVisible()
})
