import { expect, test, type APIRequestContext, type Page } from '@playwright/test'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { fileURLToPath } from 'node:url'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page, route = '#/overview') {
  await page.goto('/' + route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(login).toBeHidden()
}

async function seed(request: APIRequestContext, path: string, data: Record<string, unknown>) {
  const response = await request.post('/api/v1' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

test('authenticated shell navigates the workspace without visiting external services', async ({ page, request }) => {
  expect((await request.get('/api/v1/overview')).status()).toBe(401)
  const failures: string[] = []
  page.on('pageerror', error => failures.push(error.message))
  await connect(page)
  const nav = page.getByRole('navigation', { name: '主导航' })
  for (const [label, path] of [
    ['代码交付', 'delivery'], ['总览', 'overview'], ['目标与项目', 'missions'], ['设置', 'settings'],
  ]) {
    await nav.getByText(label, { exact: true }).click()
    await expect(page).toHaveURL(new RegExp('#/' + path + '(?:[/?]|$)'))
    await expect(page.getByRole('main')).toContainText(label)
  }
  await page.reload()
  await expect(page.getByRole('main')).toContainText('设置')
  await expect(page.getByRole('dialog', {name: '连接 PMC 服务'})).toBeHidden()
  expect(failures).toEqual([])
})

test('a work detail link opens the persisted record on mobile and returns to the list', async ({ page, request }) => {
  const work = await seed(request, '/work', { title: '移动端交接记录', outcome: '跨设备查看真实记录' })
  const today = new Date().toISOString().slice(0, 10)
  const plan = await seed(request, '/plans', { title: '移动端交接计划', scope: 'week', period_start: today, period_end: today })
  await seed(request, '/plans/' + plan.id + '/entries', { target_type: 'work', target_id: work.id, status: 'committed' })
  await page.setViewportSize({ width: 390, height: 844 })
  await connect(page, '#/work/work/' + work.id + '?status=open')
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail).toContainText(work.title)
  await expect(detail).toContainText(work.outcome)
  await detail.getByRole('button', { name: '关闭详情' }).click()
  await expect(page).toHaveURL(/#\/work\?status=open$/)
  await expect(page.getByRole('main')).toContainText(work.title)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
  await expect(page.getByRole('button', { name: '新建工作', exact: true })).toBeVisible()
  await page.getByRole('button', { name: '打开导航' }).click()
  const menu = page.getByRole('dialog', { name: '主导航菜单' })
  await menu.getByRole('button', { name: '切换主题' }).click()
  await menu.getByRole('button', { name: '总览', exact: true }).click()
  await page.getByRole('button', { name: '周计划', exact: true }).click()
  await expect(page).toHaveURL(/#\/plans\?period=week$/)
  await page.reload()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
})

test('global search opens a stored artifact and its link survives reload', async ({ page, request }) => {
  const artifact = await seed(request, '/artifacts', {
    uri: 'https://gitlab.example.org/search/frontend/-/merge_requests/103',
    title: '浏览器验证用变更',
  })
  await connect(page)
  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '全局搜索' })
  await search.getByRole('combobox').fill(artifact.title)
  await search.getByText(artifact.title, { exact: true }).click()
  const detail = page.getByRole('dialog', { name: '产物详情' })
  await expect(detail).toContainText(artifact.title)
  await expect(page).toHaveURL(new RegExp('/artifact/' + artifact.id))
  await page.reload()
  await expect(detail).toContainText(artifact.title)
  await expect(detail.getByRole('link').first()).toBeVisible()
  expect(await detail.getByRole('link').evaluateAll(links => links.map(link => link.getAttribute('href')))).toContain(artifact.uri)
})

test('the overview saves separate answers and withdrawal reasons in one batch', async ({ page, request }) => {
  const work = await seed(request, '/work', { title: '批量决策验收' })
  const questions = ['是否保留兼容入口？', '是否继续旧分支巡检？']
  const decisions = await Promise.all(questions.map(question =>
    seed(request, '/attentions', { question, target_type: 'work', target_id: work.id }),
  ))
  await connect(page)
  await page.getByRole('button', { name: '展开待回答问题及操作' }).click()
  await page.getByRole('button', { name: '批量记录', exact: true }).click()
  for (const question of questions) await page.getByRole('checkbox', { name: question }).check()
  const answer = page.locator('.overview-batch-row').filter({ hasText: questions[0] })
  const withdrawal = page.locator('.overview-batch-row').filter({ hasText: questions[1] })
  await answer.getByLabel('你的回复').fill('保留到下一次发布')
  await page.getByRole('button', { name: '收起待回答问题及操作' }).click()
  await page.getByRole('button', { name: '展开待回答问题及操作' }).click()
  await expect(answer.getByLabel('你的回复')).toHaveValue('保留到下一次发布')
  await withdrawal.getByLabel('处理方式').selectOption('withdrawn')
  await withdrawal.getByLabel('撤回原因').fill('旧分支已经归档')
  await page.getByRole('button', { name: '提交 2 项决定' }).click()
  await expect(page.getByRole('button', { name: questions[0] + '，查看详情' })).toBeHidden()
  await expect(page.getByRole('button', { name: questions[1] + '，查看详情' })).toBeHidden()
  const records = await Promise.all(decisions.map(async decision =>
    (await request.get('/api/v1/attentions/' + decision.id, { headers })).json(),
  ))
  expect(records[0]).toMatchObject({ state: 'resolved', answer: '保留到下一次发布' })
  expect(records[1]).toMatchObject({ state: 'withdrawn', reason: '旧分支已经归档' })
})

test('creating a responsibility in the browser makes its outcome available in the CLI', async ({ page, baseURL }) => {
  await connect(page, '#/work')
  await page.getByRole('button', { name: '新建工作', exact: true }).click()
  const form = page.getByRole('dialog').filter({ has: page.getByLabel('工作标题') })
  const title = '浏览器提交的发布跟进'
  await form.getByLabel('工作标题').fill(title)
  await form.getByLabel('预期结果').fill('完成登记并在 CLI 与详情中共享')
  await form.getByRole('button', { name: '新建工作', exact: true }).click()
  await expect(form).toBeHidden()
  const pmc = fileURLToPath(new URL('../../bin/pmc', import.meta.url))
  const { stdout } = await promisify(execFile)(pmc, ['--server', baseURL!, 'work', 'list', '--q', title, '--json'], {
    env: { ...process.env, PMC_API_TOKEN: token },
  })
  expect(JSON.parse(stdout).items).toEqual(expect.arrayContaining([
    expect.objectContaining({ title, outcome: '完成登记并在 CLI 与详情中共享' }),
  ]))
})

test('single-question advice leaves the human draft and original Work decision intact', async ({ page, request }) => {
  const work = await seed(request, '/work', { title: '样册用色', outcome: '样册交印' })
  const question = await seed(request, '/attentions', { target_type: 'work', target_id: work.id, question: '选石青还是琥珀？', recommendation: '石青' })
  await connect(page, '#/overview/attention/' + question.id)
  const detail = page.getByRole('dialog')
  const answer = detail.getByLabel('你的回复')
  await answer.fill('琥珀')
  await detail.getByRole('button', { name: '就本题询问 Manager' }).click()
  await expect(detail.getByText('建议用石青。')).toBeVisible()
  await expect(answer).toHaveValue('琥珀')
  await detail.getByRole('button', { name: '记录回复' }).click()
  await expect(detail.getByText('已记录的回复')).toBeVisible()
  await expect(detail.getByText('琥珀', { exact: true })).toBeVisible()
  await expect(detail.getByRole('button', { name: '就本题询问 Manager' })).toHaveCount(0)
  const saved = await (await request.get('/api/v1/work/' + work.id, { headers })).json()
  expect(saved.progress.latest.filter((f: { id: string }) => f.id === question.id)).toHaveLength(1)
})
