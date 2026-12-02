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
  await expect(nav.getByRole('button', { name: '工作事项', exact: true }).getByText(String(before.work + 1), { exact: true })).toBeVisible()
  await expect(nav.getByRole('button', { name: '代码交付', exact: true }).getByText('—', { exact: true })).toBeVisible()
  await nav.getByRole('button', { name: '工作事项', exact: true }).click()
  await expect(page.getByRole('button', { name: /侧栏计入的工作/ })).toBeVisible()
  await expect(page.getByText('侧栏未计入的工作')).toHaveCount(0)
  await page.getByRole('main').getByRole('button', { name: '全部', exact: true }).click()
  await expect(page.getByRole('button', { name: /侧栏未计入的工作/ })).toBeVisible()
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
  const opener = drawer.getByRole('button', { name: /复制工作 ID/ })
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
  await expect(workDrawer.getByRole('button', { name: '产物与证据' })).toHaveAttribute('aria-pressed', 'true')
  await workDrawer.getByRole('button', { name: '打开 Manager Chat' }).click()
  const chat = page.getByRole('dialog', { name: 'Manager Chat' })
  await chat.getByRole('button', { name: '完整页面' }).click()
  await expect(page).toHaveURL('/#/manager')
  await page.getByRole('button', { name: '最小化 Manager Chat' }).click()
  await expect(workDrawer.getByRole('button', { name: '产物与证据' })).toHaveAttribute('aria-pressed', 'true')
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
