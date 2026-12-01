import { expect, test } from '@playwright/test'
import type { APIRequestContext } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function record(request: APIRequestContext, path: string, data: Record<string, string>) {
  const response = await request.post('/api/v1/' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

test('sidebar counts open records and marks unavailable SCM coverage as unknown', async ({ page, request }) => {
  const before = await (await request.get('/api/v1/navigation/counts', { headers })).json()
  const work = await record(request, 'work', { title: '侧栏计入的工作', status: 'open' })
  await record(request, 'work', { title: '侧栏未计入的工作', status: 'backlog' })
  await record(request, 'attentions', { question: '侧栏待决定事项', target_type: 'work', target_id: work.id })

  await page.goto('/#/overview')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()

  const nav = page.getByRole('navigation', { name: '主导航' })
  await expect(nav.getByRole('button', { name: '总览', exact: true }).getByText(String(before.attentions + 1), { exact: true })).toBeVisible()
  await expect(nav.getByRole('button', { name: '工作事项', exact: true }).getByText(String(before.work + 1), { exact: true })).toBeVisible()
  await expect(nav.getByRole('button', { name: '代码交付', exact: true }).getByText('—', { exact: true })).toBeVisible()
})
