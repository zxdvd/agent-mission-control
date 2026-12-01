import { expect, test, type Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page) {
  await page.goto('/#/delivery')
  const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await connection.getByLabel('API 令牌').fill(token)
  await connection.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(connection).toBeHidden()
}

test('distinguishes absent SCM coverage from a confirmed empty list', async ({ page }) => {
  await connect(page)
  const main = page.getByRole('main')
  await expect(main.getByText('尚未配置 SCM', { exact: true })).toBeVisible()
  await expect(main.getByText('pmc artifact add <URL>', { exact: true })).toBeVisible()
  await expect(main.getByText('当前数量未知', { exact: true })).toBeVisible()
  await main.getByRole('button', { name: '前往设置' }).click()
  await expect(page).toHaveURL(/#\/settings$/)
})

test('registers an artifact, filters Delivery, and records linked verification through the UI', async ({ page, request }) => {
  await connect(page)
  await page.getByRole('button', { name: '登记产物', exact: true }).click()
  const create = page.getByRole('dialog', { name: '登记产物' })
  await create.getByLabel('外部 URL').fill('https://delivery-ui.example.org/notes/validation')
  await create.getByLabel('产物标题').fill('真实交付的验证说明')
  await create.getByRole('button', { name: '登记产物', exact: true }).click()
  await expect(create).toBeHidden()

  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer).toContainText('真实交付的验证说明')
  await drawer.getByRole('tab', { name: '验证证据', exact: true }).click()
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


test('re-registering a managed artifact keeps its continuation binding', async ({ page, request }) => {
  const uri = 'https://delivery-ui.example.org/notes/managed'
  const result = await request.post('/api/v1/artifacts', {
    headers,
    data: { uri, title: '持续跟进的真实产物', management_mode: 'managed', primary_followup_ref: 'self' },
  })
  expect(result.ok()).toBeTruthy()
  const artifact = await result.json()
  const run = await request.post('/api/v1/runs', { headers, data: {
    target_kind: 'artifact', target: artifact.id, prompt: '继续检查这份说明',
  } })
  expect(run.ok()).toBeTruthy()
  await connect(page)
  await page.getByRole('button', { name: '登记产物', exact: true }).click()
  const create = page.getByRole('dialog', { name: '登记产物' })
  await create.getByLabel('外部 URL').fill(uri)
  await create.getByRole('button', { name: '登记产物', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer).toContainText('持续跟进的真实产物')
  await expect(drawer.getByRole('button', { name: '设为仅观察' })).toBeVisible()
  await expect(drawer.getByRole('button', { name: '继续检查这份说明' })).toBeVisible()
  const detail = await request.get(`/api/v1/artifacts/${artifact.id}`, { headers })
  expect(await detail.json()).toMatchObject({ management_mode: 'managed', primary_followup_ref: artifact.id })
})
