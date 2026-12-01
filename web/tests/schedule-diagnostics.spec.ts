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
