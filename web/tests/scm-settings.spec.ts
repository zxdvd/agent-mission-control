import { expect, test } from '@playwright/test'

test('Settings shows the selected SCM transport with the configured instance', async ({ page }) => {
  let gerritTransport = 'ssh'
  await page.route('**/api/v1/doctor', async route => {
    const response = await route.fetch()
    if (!response.ok()) return route.fulfill({ response })
    const doctor = await response.json()
    return route.fulfill({ response, json: { ...doctor, scm: [
      { provider: 'gitlab', instance: 'https://gitlab.fixture.invalid', configured: true, status: 'synced', transport: 'glab' },
      { provider: 'gerrit', instance: 'https://gerrit.fixture.invalid', configured: true, status: 'synced', transport: gerritTransport },
    ] } })
  })
  await page.goto('/#/settings')
  const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await connection.getByLabel('API 令牌').fill('browser-test-token')
  await connection.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(connection).toBeHidden()

  const main = page.getByRole('main')
  await expect(main.getByText('https://gitlab.fixture.invalid · glab', { exact: true })).toBeVisible()
  await expect(main.getByText('https://gerrit.fixture.invalid · SSH', { exact: true })).toBeVisible()
  gerritTransport = 'http'
  await main.getByRole('button', { name: '刷新状态' }).click()
  await expect(main.getByText('https://gerrit.fixture.invalid · HTTP', { exact: true })).toBeVisible()
})
