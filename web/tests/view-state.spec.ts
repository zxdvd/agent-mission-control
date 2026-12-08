import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

test('Delivery density and drawer tabs survive copied links, reload and history', async ({ page, context, request }) => {
  const workResponse = await request.post('/api/v1/work', { headers, data: { title: '可从产物打开的接续工作' } })
  expect(workResponse.ok(), await workResponse.text()).toBeTruthy()
  const work = await workResponse.json()
  const artifactResponse = await request.post('/api/v1/artifacts', {
    headers, data: { title: '可复制验证子页的产物', uri: 'https://fixture.example/verification/view-state', work_id: work.id },
  })
  expect(artifactResponse.ok(), await artifactResponse.text()).toBeTruthy()
  const artifact = await artifactResponse.json()
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  const deliveryQuery = new URLSearchParams({ audience: 'all', q: artifact.title })
  await page.goto('/#/delivery?' + deliveryQuery)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()

  const main = page.getByRole('main')
  await main.getByRole('button', { name: '紧凑', exact: true }).click()
  await expect(page).toHaveURL(/compact=1/)
  await expect(main.getByRole('table')).toHaveClass(/\bcompact\b/)
  const listURL = page.url()
  await main.getByText(artifact.title, { exact: true }).click()

  const artifactDrawer = page.getByRole('dialog', { name: '产物详情' })
  const evidence = artifactDrawer.getByRole('tab', { name: '验证证据' })
  await evidence.click()
  await expect(page).toHaveURL(/detailTab=verification/)
  await artifactDrawer.getByRole('button', { name: '复制详情链接' }).click()
  await expect(page.getByText('已复制详情链接')).toBeVisible()
  const copied = await page.evaluate(() => navigator.clipboard.readText())
  await page.goto(copied)
  await page.reload()
  await expect(evidence).toHaveAttribute('aria-selected', 'true')

  await artifactDrawer.getByRole('button', { name: new RegExp(work.title) }).click()
  const workDrawer = page.getByRole('dialog', { name: '工作详情' })
  await expect(workDrawer.getByRole('button', { name: '概况' })).toHaveAttribute('aria-pressed', 'true')
  await expect(page).not.toHaveURL(/detailTab=/)
  await workDrawer.getByRole('button', { name: '产物与证据' }).click()
  await expect(page).toHaveURL(/detailTab=verification/)
  await page.goBack()
  await expect(evidence).toHaveAttribute('aria-selected', 'true')

  await artifactDrawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(page).toHaveURL(listURL)
  await expect(main.getByRole('table')).toHaveClass(/\bcompact\b/)
})

test('Work history and Run details copy the IDs used by assignment forms', async ({ page, context, request }) => {
  const workResponse = await request.post('/api/v1/work', { headers, data: { title: '用于复制 ID 的工作' } })
  expect(workResponse.ok(), await workResponse.text()).toBeTruthy()
  const work = await workResponse.json()
  const runResponse = await request.post('/api/v1/runs', {
    headers, data: { target_kind: 'work', target: work.id, prompt: '用于复制 ID 的执行' },
  })
  expect(runResponse.ok(), await runResponse.text()).toBeTruthy()
  const run = await runResponse.json()
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.goto('/#/work/work/' + work.id)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()

  const workDrawer = page.getByRole('dialog', { name: '工作详情' })
  await expect(workDrawer.getByRole('button', { name: /复制工作 ID/ })).toHaveCount(0)
  await workDrawer.getByRole('button', { name: '动态与运行' }).click()
  await workDrawer.getByRole('button', { name: /复制工作 ID/ }).click()
  await expect(page.getByText('已复制工作 ID', { exact: true })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(work.id)

  await page.goto('/#/activity/run/' + run.id + '?tab=runs')
  const runDrawer = page.getByRole('dialog', { name: '执行详情' })
  await runDrawer.getByRole('button', { name: /复制 Run ID/ }).click()
  await expect(page.getByText('已复制 Run ID', { exact: true })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(run.id)
})
