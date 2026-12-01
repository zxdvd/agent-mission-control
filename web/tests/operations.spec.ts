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

test('shows a Manager delegation as a durable queued request', async ({ page, request }) => {
  const prompt = '核对今日日志并登记实际结果'
  await connect(page, 'manager')
  await expect(page.getByText('原生对话与飞书尚未接入。委托通过持久队列交给自动 Manager。')).toBeVisible()
  await page.getByLabel('Manager 委托').fill(prompt)
  await page.getByRole('button', { name: '提交委托' }).click()
  await expect(page.locator('.operations-preserve').getByText(prompt, { exact: true })).toBeVisible()
  await expect(page.locator('.chat-layout').getByText('待执行', { exact: true })).toBeVisible()
  const pending = await request.get('/api/v1/pending?target=default', { headers })
  const items = (await pending.json()).items
  expect(items.some((entry: { state: string; payload?: { prompt?: string } }) =>
    entry.state === 'queued' && entry.payload?.prompt === prompt)).toBe(true)

  await page.getByRole('button', { name: '待执行委托' }).click()
  await expect(page.locator('.page').getByText('执行环境不可用', { exact: true })).toBeVisible()
  await expect(page.locator('.page').getByText(prompt, { exact: true })).toBeVisible()
  await page.goBack()
  await page.getByRole('button', { name: '查看执行', exact: true }).last().click()
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await expect(drawer).toContainText(prompt)
  await expect(drawer.getByRole('heading', { name: '执行环境不可用' })).toBeVisible()
  await expect(drawer.locator('code').filter({ hasText: /pmc run get R_/ })).toBeVisible()
  await drawer.getByRole('button', { name: '取消排队' }).click()
  await drawer.getByRole('button', { name: '取消执行请求' }).click()
  await expect(drawer.getByText('已取消', { exact: true })).toBeVisible()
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
