import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

test('registers an artifact, filters Delivery, and records linked verification through the UI', async ({ page, request }) => {
  await page.goto('/#/delivery')
  const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await connection.getByLabel('API 令牌').fill(token)
  await connection.getByRole('button', { name: /连接|保存|登录/ }).click()
  await page.getByRole('button', { name: '登记产物', exact: true }).click()
  const create = page.getByRole('dialog', { name: '登记产物' })
  await create.getByLabel('外部 URL').fill('https://delivery-ui.example.org/notes/validation')
  await create.getByLabel('产物标题').fill('真实交付的验证说明')
  await create.getByRole('button', { name: '登记产物', exact: true }).click()
  await expect(create).toBeHidden()

  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer).toContainText('真实交付的验证说明')
  await drawer.getByRole('button', { name: '验证证据', exact: true }).click()
  await drawer.getByRole('button', { name: '登记验证', exact: true }).click()
  await drawer.getByLabel('结论摘要').fill('已核对实际交付文档')
  await drawer.getByRole('button', { name: '保存验证', exact: true }).click()
  await expect(drawer).toContainText('已核对实际交付文档')
  await drawer.getByRole('button', { name: '关闭详情' }).click()

  const main = page.getByRole('main')
  await main.getByRole('button', { name: '筛选', exact: true }).click()
  await main.getByLabel('来源筛选').selectOption('other')
  await expect(page).toHaveURL(/platform=other/)
  await expect(main.getByText('真实交付的验证说明', { exact: true })).toBeVisible()
  const saved = await request.get('/api/v1/verifications', { headers, params: { q: '已核对实际交付文档' } })
  expect(saved.ok()).toBeTruthy()
  expect((await saved.json()).items).toHaveLength(1)
})
