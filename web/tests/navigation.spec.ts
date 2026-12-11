import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function record(request: APIRequestContext, path: string, data: Record<string, string>) {
  const response = await request.post('/api/v1/' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function connect(page: Page) {
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('sidebar counts open records and marks unavailable SCM coverage as unknown', async ({ page, request }) => {
  const before = await (await request.get('/api/v1/navigation/counts', { headers })).json()
  const work = await record(request, 'work', { title: '侧栏计入的工作', status: 'open' })
  await record(request, 'work', { title: '侧栏未计入的工作', status: 'backlog' })
  await record(request, 'attentions', { question: '侧栏待决定事项', target_type: 'work', target_id: work.id })

  await page.goto('/#/overview')
  await connect(page)

  const nav = page.getByRole('navigation', { name: '主导航' })
  await expect(nav.getByRole('button', { name: '总览', exact: true }).getByText(String(before.attentions + 1), { exact: true })).toBeVisible()
  for (const name of ['工作事项', '滚动规划', '定时接续', '动态与执行']) await expect(nav.getByRole('button', { name, exact: true })).toHaveCount(0)
  await expect(nav.getByRole('button', { name: '代码交付', exact: true }).getByText('—', { exact: true })).toBeVisible()
  await page.getByRole('main').getByRole('button', { name: '工作列表' }).click()
  await expect(page.getByRole('button', { name: /侧栏计入的工作/ })).toBeVisible()
  await expect(page.getByText('侧栏未计入的工作')).toHaveCount(0)
  await page.getByRole('main').getByRole('button', { name: '全部', exact: true }).click()
  await expect(page.getByRole('button', { name: /侧栏未计入的工作/ })).toBeVisible()
})

test('Overview links to schedules and execution diagnostics without adding primary entries', async ({ page }) => {
  const question = '是否批准采用第二批样本？'
  const background = '旧记录：上一次测量的延迟基线为 200ms。'
  const nextSchedule = '2030-07-03T08:30:00Z'
  const decide = { id: 'W_decision_fixture', title: '等待决定', state: 'waiting', reason: 'attention', band: 'human', attention_question: question }
  const technical = { id: 'W_reconcile_fixture', title: '内部执行核对', state: 'reconcile', reason: 'reconcile', continuation: background }
  await page.route('**/api/v1/overview/desk*', route => {
    const state = new URL(route.request().url()).searchParams.get('state')
    return route.fulfill({ json: {
      items: state === 'reconcile' ? [technical] : [decide],
      counts: { current: 1, reconcile: 1 }, resume: [], focus: [], operations: { reconcile: 2, next_due_at: nextSchedule },
    } })
  })
  await page.goto('/#/overview')
  await connect(page)
  const main = page.getByRole('main')
  const work = main.getByRole('region', { name: '当前工作列表' })
  await expect(main.getByText(/^已登记的下一次安排 /)).toBeVisible()
  await expect(work.getByText('已登记的下一次安排', { exact: false })).toHaveCount(0)
  await expect(work.getByRole('heading', { name: '需要我处理' })).toBeVisible()
  await expect(work.getByRole('button', { name: /等待决定/ })).toContainText('下一步 · ' + question)
  await expect(work.getByRole('button', { name: /内部执行核对/ })).toHaveCount(0)
  await main.getByRole('button', { name: '待核对 1', exact: true }).click()
  const technicalRow = work.getByRole('button', { name: /内部执行核对/ })
  await expect(technicalRow).toContainText(background)
  await expect(technicalRow).not.toContainText('下一步')
  await expect(work.getByRole('heading', { name: '需要我处理' })).toHaveCount(0)
  const reconcile = main.getByRole('button', { name: '查看未核对执行记录（2）', exact: true })
  await expect(reconcile).toBeVisible()
  await reconcile.click()
  await expect(page).toHaveURL('/#/activity?tab=runs&runs=reconcile')
  await page.goBack()
  await main.getByRole('button', { name: '定时接续', exact: true }).click()
  await expect(page).toHaveURL('/#/schedules')
  await expect(main.getByRole('button', { name: '新建安排' })).toBeVisible()
  await page.goBack()
  await main.getByRole('button', { name: '运行与诊断' }).click()
  await expect(page).toHaveURL('/#/activity?view=diagnostics')
  await expect(main.getByRole('button', { name: '诊断', exact: true })).toHaveAttribute('aria-current', 'page')
})

test('the Overview Work evidence bookmark opens the original card on direct load and refresh', async ({ page, request }) => {
  const work = await record(request, 'work', { title: '收藏中的原工作' })
  const proof = await record(request, 'verifications', {
    kind: 'self_check', target: work.id, verdict: 'passed', summary: '原卡的书签核对记录',
  })
  const bookmark = `/#/overview/work/${work.id}?detailTab=verification`
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  async function expectWorkEvidence() {
    await expect(drawer.getByRole('heading', { name: work.title, exact: true })).toBeVisible()
    await expect(drawer.getByRole('button', { name: /产物与证据/ })).toHaveAttribute('aria-expanded', 'true')
    await expect(drawer.getByRole('button', { name: proof.summary, exact: true })).toBeVisible()
    await expect(page).toHaveURL(bookmark)
  }

  await page.goto(bookmark)
  await connect(page)
  await expectWorkEvidence()
  await page.reload()
  await expectWorkEvidence()
})

test('an already shared short Work link opens the card and rejects path suffixes', async ({ page, request }) => {
  const work = await record(request, 'work', { title: '分享链接原卡样本' })
  const shortLink = `/#/work/${work.id}`
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  const heading = drawer.getByRole('heading', { name: work.title, exact: true })
  await page.goto(shortLink)
  await connect(page)
  await expect(heading).toBeVisible()
  await page.reload()
  await expect(heading).toBeVisible()

  for (const invalid of [`${shortLink}/extra`, `${shortLink}%2Fextra`, `/#/work/work/${work.id}/extra`, `/#/work/work/${work.id}%2Fextra`]) {
    await page.goto(invalid)
    await expect(drawer).toHaveCount(0)
    await expect(page.getByRole('heading', { name: '工作事项', exact: true })).toBeVisible()
  }
})

test('the Work Runs bookmark retains its tab and target kind on direct load and refresh', async ({ page, request }) => {
  const work = await record(request, 'work', { title: '执行记录筛选样本' })
  const workRun = await record(request, 'runs', { target_kind: 'work', target: work.id, prompt: '工作执行筛选样本' })
  const managerRun = await record(request, 'runs', { target_kind: 'manager', prompt: '管理执行筛选对照' })
  const bookmark = '/#/activity?tab=runs&target_kind=work'
  const main = page.getByRole('main')
  async function expectWorkRuns() {
    await expect(main.getByRole('button', { name: '执行记录', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(main.getByText(workRun.prompt, { exact: true })).toBeVisible()
    await expect(main.getByText(managerRun.prompt, { exact: true })).toHaveCount(0)
    await expect(page).toHaveURL(bookmark)
  }

  await page.goto(bookmark)
  await connect(page)
  await expectWorkRuns()
  await page.reload()
  await expectWorkRuns()
})

test('a preview-format delivery link restores its scope, filter and drawer tab', async ({ page, request }) => {
  const artifact = await record(request, 'artifacts', { title: '预览链接里的产物', uri: 'https://example.invalid/preview-link' })
  const query = new URLSearchParams({ repo: 'stale', verify: 'stale', reviewFilter: 'ready', platform: 'GitLab', sort: 'recent', compact: '1', detailTab: 'verification' })
  await page.goto(`/#delivery/review%3Afeedback/artifact:${artifact.id}?${query}`)
  await connect(page)

  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer.getByRole('tab', { name: '验证证据' })).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  const params = new URLSearchParams(new URL(page.url()).hash.split('?')[1])
  expect(Object.fromEntries(params)).toMatchObject({
    scope: 'review', view: 'feedback', project: 'stale', verification: 'historical', review: 'approved',
    platform: 'gitlab', sort: 'observed', compact: '1',
  })
  await expect(page.getByRole('button', { name: '指派给我评审', exact: false }).first()).toHaveAttribute('aria-pressed', 'true')
})

test('a preview merged-review link adds a historical merge filter unless one was supplied', async ({ page }) => {
  await page.goto('/#delivery/all?reviewFilter=merged')
  await connect(page)
  await page.getByRole('button', { name: '紧凑', exact: true }).click()
  let params = new URLSearchParams(new URL(page.url()).hash.split('?')[1])
  expect(Object.fromEntries(params)).toMatchObject({ merge: 'merged', review: 'unknown' })

  await page.goto('/#delivery/all?reviewFilter=merged&mergeFilter=open')
  await page.getByRole('button', { name: '紧凑', exact: true }).click()
  params = new URLSearchParams(new URL(page.url()).hash.split('?')[1])
  expect(Object.fromEntries(params)).toMatchObject({ merge: 'open', review: 'unknown' })
})

test('one global search launcher is available in each navigation layout', async ({ page }) => {
  await page.goto('/#/work')
  await connect(page)
  const search = page.getByRole('button', { name: /^(打开)?全局搜索$/ })
  const dialog = page.getByRole('dialog', { name: '全局搜索' })
  for (const width of [1280, 800, 390]) {
    await page.setViewportSize({ width, height: 840 })
    await expect(search).toHaveCount(1)
    await search.click()
    await expect(dialog.getByRole('combobox')).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
  }
  await page.getByRole('button', { name: '打开导航' }).click()
  const menu = page.getByRole('dialog', { name: '主导航菜单' })
  await expect(page.locator('main')).toHaveAttribute('inert', '')
  await menu.getByRole('button', { name: '全局搜索', exact: true }).click()
  await expect(dialog.getByRole('combobox')).toBeFocused()
})

test('Escape restores focus through a search overlay and a directly linked drawer', async ({ page, request }) => {
  const work = await record(request, 'work', { title: '详情覆盖层的键盘焦点' })
  await page.goto(`/#/work/work/${work.id}`)
  await connect(page)
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  const opener = drawer.getByRole('button', { name: '复制详情链接', exact: true })
  await opener.focus()
  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '全局搜索' })
  const input = search.getByRole('combobox')
  await expect(input).toBeFocused()
  await input.blur()
  await page.keyboard.press('Shift+Tab')
  await expect(search.getByRole('button', { name: '关闭搜索' })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(search).toBeHidden()
  await expect(opener).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  await expect(page.locator('#content')).toBeFocused()
})

test('closing related work returns to its project and restores the originating row', async ({ page, request }) => {
  const background = Array.from({ length: 45 }, (_, index) => `项目背景第 ${index + 1} 段`).join('\n\n')
  const project = await record(request, 'missions', { title: '关联工作导航项目', kind: 'project', context_md: background })
  const first = await record(request, 'work', { title: '关联工作的第一项', mission_id: project.id })
  const second = await record(request, 'work', { title: '关联工作的第二项', mission_id: project.id })
  const query = new URLSearchParams({ kind: 'project', q: project.title })
  const list = `/#/missions?${query}`
  await page.goto(list)
  await connect(page)

  const projectRow = page.getByRole('main').getByRole('button', { name: new RegExp(project.title) })
  await projectRow.focus()
  await page.keyboard.press('Enter')
  const projectDrawer = page.getByRole('dialog', { name: '目标与项目详情' })
  await expect(projectDrawer.getByRole('heading', { name: project.title })).toBeVisible()
  const projectURL = page.url()
  const firstRow = projectDrawer.getByRole('button', { name: new RegExp(first.title) })
  const secondRow = projectDrawer.getByRole('button', { name: new RegExp(second.title) })
  const workDrawer = page.getByRole('dialog', { name: '工作详情' })

  await firstRow.focus()
  await expect(firstRow).toBeInViewport()
  await page.keyboard.press('Enter')
  await expect(workDrawer.getByRole('heading', { name: first.title })).toBeVisible()
  await workDrawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(page).toHaveURL(projectURL)
  await expect(firstRow).toBeFocused()
  await expect(firstRow).toBeInViewport()

  await secondRow.focus()
  await page.keyboard.press('Enter')
  await expect(workDrawer.getByRole('heading', { name: second.title })).toBeVisible()
  await expect(workDrawer.getByRole('button', { name: `返回 ${project.title}` })).toBeVisible()
  const linkedProject = workDrawer.getByRole('button', { name: project.title, exact: true })
  await linkedProject.click()
  await projectDrawer.getByRole('button', { name: `返回 ${second.title}` }).click()
  await expect(linkedProject).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(secondRow).toBeFocused()

  await page.goForward()
  await expect(workDrawer.getByRole('heading', { name: second.title })).toBeVisible()
  await page.goBack()
  await expect(secondRow).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(page).toHaveURL(list)
  await expect(projectRow).toBeFocused()
  await expect(page.getByRole('searchbox', { name: '搜索目标与项目' })).toHaveValue(project.title)
  await expect(page.getByRole('combobox', { name: '筛选目标类型' })).toHaveValue('project')
})

test('a reloaded nested detail keeps its return history and a standalone link closes to its list', async ({ page, context, request }) => {
  const project = await record(request, 'missions', { title: '刷新后返回的项目', kind: 'project' })
  const work = await record(request, 'work', { title: '刷新后可返回的工作', mission_id: project.id })
  const list = '/#/missions?kind=project'
  const projectLink = `/#/missions/mission/${project.id}?kind=project`
  await page.goto(projectLink)
  await connect(page)

  const projectDrawer = page.getByRole('dialog', { name: '目标与项目详情' })
  await projectDrawer.getByRole('button', { name: new RegExp(work.title) }).click()
  const workDrawer = page.getByRole('dialog', { name: '工作详情' })
  await workDrawer.getByRole('button', { name: '产物与证据' }).click()
  await expect(page).toHaveURL(/detailTab=verification/)
  const standaloneLink = page.url()

  await page.reload()
  await expect(workDrawer.getByRole('button', { name: '产物与证据' })).toHaveAttribute('aria-expanded', 'true')
  await workDrawer.getByRole('button', { name: '打开 Manager Chat' }).click()
  const chat = page.getByRole('dialog', { name: 'Manager Chat' })
  await chat.getByRole('button', { name: '完整页面' }).click()
  await expect(page).toHaveURL('/#/manager')
  await page.getByRole('button', { name: '最小化 Manager Chat' }).click()
  await expect(workDrawer.getByRole('button', { name: '产物与证据' })).toHaveAttribute('aria-expanded', 'true')
  await workDrawer.getByRole('button', { name: `返回 ${project.title}` }).click()
  await expect(page).toHaveURL(projectLink)
  await expect(projectDrawer.getByRole('heading', { name: project.title })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(page).toHaveURL(list)

  const standalone = await context.newPage()
  await standalone.goto(standaloneLink)
  const standaloneDrawer = standalone.getByRole('dialog', { name: '工作详情' })
  await expect(standaloneDrawer.getByRole('heading', { name: work.title })).toBeVisible()
  await standaloneDrawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(standalone).toHaveURL(list)
})

test('canceling a create form keeps browser Back pointed at the originating project', async ({ page, request }) => {
  const project = await record(request, 'missions', { title: '取消创建后返回的项目', kind: 'project' })
  const projectURL = `/#/missions/mission/${project.id}?kind=project`
  const workURL = `/#/work?mission_id=${project.id}`
  await page.goto(projectURL)
  await connect(page)

  const projectDrawer = page.getByRole('dialog', { name: '目标与项目详情' })
  await projectDrawer.getByRole('button', { name: '筛选此项目的工作' }).click()
  await expect(page).toHaveURL(workURL)
  const launcher = page.getByRole('button', { name: '新建工作', exact: true })
  await launcher.click()
  const form = page.getByRole('dialog', { name: '新建工作' })
  await form.getByRole('textbox', { name: '工作标题' }).fill('取消的草稿')
  await form.getByRole('button', { name: '取消', exact: true }).click()
  await expect(page).toHaveURL(workURL)
  await expect(launcher).toBeFocused()
  await page.goBack()
  await expect(page).toHaveURL(projectURL)
  await expect(projectDrawer.getByRole('heading', { name: project.title })).toBeVisible()
})

test('browser Back from a saved record returns to the filtered list without reopening the form', async ({ page, request }) => {
  const project = await record(request, 'missions', { title: '保存创建时关联的项目', kind: 'project' })
  const workURL = `/#/work?mission_id=${project.id}`
  await page.goto(workURL)
  await connect(page)

  const launcher = page.getByRole('button', { name: '新建工作', exact: true })
  await launcher.click()
  const form = page.getByRole('dialog', { name: '新建工作' })
  await expect(form.getByRole('combobox', { name: '所属项目、目标或服务' })).toHaveValue(project.id)
  const title = '已提交的新工作'
  await form.getByRole('textbox', { name: '工作标题' }).fill(title)
  await form.getByRole('button', { name: '新建工作', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  await expect(drawer.getByRole('heading', { name: title })).toBeVisible()

  await page.goBack()
  await expect(page).toHaveURL(workURL)
  await expect(form).toBeHidden()
  await expect(launcher).toBeFocused()
  await expect(page.getByRole('main').getByRole('button', { name: new RegExp(title) })).toBeVisible()

  await page.goForward()
  await expect(drawer.getByRole('heading', { name: title })).toBeVisible()
  await drawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(page).toHaveURL(workURL)
  await expect(launcher).toBeFocused()
})

test('saving a directly linked create form leaves a detail link with a list fallback', async ({ page }) => {
  const list = '/#/overview?homeScope=review'
  await page.goto('/#/work')
  await connect(page)
  await page.goto('/#/overview/create/update?homeScope=review')

  const form = page.getByRole('dialog', { name: '补充进展' })
  const summary = '从独立表单链接补充发布进展'
  await form.getByRole('textbox', { name: '摘要' }).fill(summary)
  await form.getByRole('button', { name: '记录更新' }).click()
  const drawer = page.getByRole('dialog', { name: '进展详情' })
  await expect(drawer.getByRole('heading', { name: summary })).toBeVisible()

  await drawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(page).toHaveURL(list)
  await page.goBack()
  await expect(page).toHaveURL('/#/work')
})

async function holdWorkCreation(page: Page) {
  let release!: () => void
  const allowSave = new Promise<void>(resolve => { release = resolve })
  await page.route('**/api/v1/work', async route => {
    if (route.request().method() === 'POST') await allowSave
    await route.continue()
  })
  const submitted = page.waitForRequest(request => request.method() === 'POST' && request.url().endsWith('/api/v1/work'))
  return { submitted, release }
}

test('a pending save cannot replace a newly opened copy of the same form', async ({ page }) => {
  const list = '/#/work?status=open'
  await page.goto(list)
  await connect(page)
  const launcher = page.getByRole('main').getByRole('button', { name: '新建工作', exact: true })
  await launcher.click()
  const form = page.getByRole('dialog', { name: '新建工作' })
  const draft = form.getByRole('textbox', { name: '工作标题' })
  const formURL = page.url()
  const title = '离开表单后保存的工作'
  await draft.fill(title)

  const save = await holdWorkCreation(page)
  try {
    await form.getByRole('button', { name: '新建工作', exact: true }).click()
    await save.submitted
    await page.goBack()
    await expect(page).toHaveURL(list)
    await launcher.click()
    await expect(page).toHaveURL(formURL)
    await draft.fill('第二张表单的草稿')
  } finally {
    save.release()
  }
  await expect(page.getByText('已创建记录', { exact: true })).toBeVisible()
  await expect(draft).toHaveValue('第二张表单的草稿')
  await form.getByRole('button', { name: '取消', exact: true }).click()
  await expect(page.getByRole('main').getByRole('button', { name: new RegExp(title) })).toBeVisible()
  await expect(page).toHaveURL(list)
})

for (const goToProject of [false, true]) {
  test(`a pending save from a dismissed related form preserves the ${goToProject ? 'project' : 'work'} detail`, async ({ page, request }) => {
    const project = await record(request, 'missions', { title: '从临时表单返回的项目', kind: 'project' })
    const work = await record(request, 'work', { title: '打开临时表单的工作', mission_id: project.id })
    const projectURL = `/#/missions/mission/${project.id}`
    const workURL = `/#/missions/work/${work.id}`
    await page.goto(projectURL)
    await connect(page)
    const projectDrawer = page.getByRole('dialog', { name: '目标与项目详情' })
    await projectDrawer.getByRole('button', { name: new RegExp(work.title) }).click()
    const drawer = page.getByRole('dialog', { name: '工作详情' })
    await drawer.getByRole('button', { name: '打开 Manager Chat' }).click()
    const chat = page.getByRole('dialog', { name: 'Manager Chat' })
    await chat.getByRole('textbox', { name: 'Manager 消息' }).fill('展示新建工作表单。')
    await chat.getByRole('button', { name: '发送消息', exact: true }).click()
    const form = page.getByRole('dialog', { name: '新建工作' })
    await expect(form).toBeVisible({ timeout: 15_000 })
    await expect(page).toHaveURL(workURL)
    await form.getByRole('textbox', { name: '工作标题' }).fill('临时表单迟到的保存')

    const expectedURL = goToProject ? projectURL : workURL
    const save = await holdWorkCreation(page)
    try {
      await form.getByRole('button', { name: '新建工作', exact: true }).click()
      await save.submitted
      await page.keyboard.press('Escape')
      await expect(form).toBeHidden()
      await chat.getByRole('button', { name: '最小化 Manager Chat' }).click()
      if (goToProject) await page.goBack()
      await expect(page).toHaveURL(expectedURL)
    } finally {
      save.release()
    }
    await expect(page.getByText('已创建记录', { exact: true })).toBeVisible()
    await expect(page).toHaveURL(expectedURL)
    const expectedDrawer = goToProject ? projectDrawer : drawer
    await expect(expectedDrawer.getByRole('heading', { name: goToProject ? project.title : work.title })).toBeVisible()
  })
}
