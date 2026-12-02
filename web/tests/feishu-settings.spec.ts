import { expect, test } from '@playwright/test'

test('Feishu test follows the current draft, preserves same-app secrets, and distinguishes real messages', async ({ page }) => {
  const active = { enabled: true, app_id: 'cli_env_fixture' }
  const environment = { ...active, has_secret: true, secret_saved: false, source: 'environment', restart_required: false, active }
  let settings: Omit<typeof environment, 'source'> & { source: string } = environment
  let status = { ...active, configured: true, connected: true, last_message_at: '' }
  const initialMessage = '尚未收到当前应用的消息'
  const pass = '凭据测试通过'
  const secret = 'synthetic-credential-never-stored-in-browser'
  const tests: Record<string, unknown>[] = []
  const saves: Record<string, unknown>[] = []
  let allowTest: (() => void) | undefined
  let held = false
  await page.route('**/api/v1/settings/feishu', route => {
    if (route.request().method() === 'PUT') {
      const body = route.request().postDataJSON()
      saves.push(body)
      settings = {
        enabled: body.enabled, app_id: body.app_id, has_secret: true, secret_saved: true,
        source: 'local', restart_required: true, active,
      }
    }
    if (route.request().method() === 'DELETE') settings = environment
    return route.fulfill({ json: settings })
  })
  await page.route('**/api/v1/settings/feishu/test', async route => {
    const body = route.request().postDataJSON()
    tests.push(body)
    if (held) await new Promise<void>(resolve => { allowTest = resolve })
    try { await route.fulfill({ json: { ok: true, app_id: body.app_id, checked_at: '2026-11-28T05:10:00Z' } }) }
    catch (error) { if (!held) throw error }
  })
  await page.route('**/api/v1/feishu/status', route => route.fulfill({ json: status }))
  await page.goto('/#/settings')
  const auth = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await auth.getByLabel('API 令牌').fill('browser-test-token')
  await auth.getByRole('button', { name: '连接' }).click()
  const panel = page.getByRole('region', { name: '飞书配置' })
  const edit = panel.getByRole('button', { name: '编辑飞书配置' })
  const testButton = panel.getByRole('button', { name: '测试飞书凭据' })
  const save = panel.getByRole('button', { name: '保存飞书配置' })
  const id = panel.getByLabel('App ID', { exact: true })
  const password = panel.getByLabel('App Secret', { exact: true })
  await expect(panel.getByText('长连接已就绪', { exact: true })).toBeVisible()
  await expect(panel.getByText(initialMessage, { exact: true })).toBeVisible()
  await edit.click()
  await testButton.click()
  await expect(panel.getByText(pass, { exact: true })).toBeVisible()
  expect(tests[0]).toEqual({ app_id: active.app_id })
  await expect(panel.getByText(initialMessage, { exact: true })).toBeVisible()
  expect(saves).toEqual([])

  await id.fill('cli_new_fixture')
  await expect(panel.getByText(pass, { exact: true })).toBeHidden()
  await password.fill(secret)
  held = true
  await testButton.click()
  await expect.poll(() => tests.length).toBe(2)
  await id.fill('cli_other_fixture')
  await expect(password).toHaveValue('')
  allowTest?.()
  await expect(testButton).toBeEnabled()
  await expect(panel.getByText(pass, { exact: true })).toBeHidden()
  held = false
  await panel.getByRole('button', { name: '取消飞书编辑' }).click()
  await edit.click()
  await expect(id).toHaveValue(active.app_id)
  await expect(password).toHaveValue('')

  await id.fill('cli_new_fixture')
  await password.fill(secret)
  await save.click()
  await expect(panel.getByText('待重启生效', { exact: true })).toBeVisible()
  await expect(panel.getByText(initialMessage, { exact: true })).toBeVisible()
  await edit.click()
  await expect(id).toHaveValue('cli_new_fixture')
  await expect(password).toHaveValue('')
  await testButton.click()
  await expect(panel.getByText(pass, { exact: true })).toBeVisible()
  expect(tests.at(-1)).toEqual({ app_id: 'cli_new_fixture' })
  await panel.getByLabel('启用飞书', { exact: true }).uncheck()
  await save.click()
  await expect(panel.getByText('待重启生效', { exact: true })).toBeVisible()
  expect(saves).toEqual([
    { enabled: true, app_id: 'cli_new_fixture', app_secret: secret }, { enabled: false, app_id: 'cli_new_fixture' },
  ])
  await expect(page.locator('body')).not.toContainText(secret)
  expect(await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))).not.toContain(secret)
  expect(page.url()).not.toContain(secret)

  status = { ...status, last_message_at: '2026-11-28T05:12:00Z' }
  await page.getByRole('button', { name: '刷新状态' }).click()
  await expect(panel.getByText('已收到当前应用的消息', { exact: true })).toBeVisible()
  await expect(panel.getByText(initialMessage, { exact: true })).toBeHidden()
  await panel.getByRole('button', { name: '恢复飞书环境变量' }).click()
  await panel.getByRole('button', { name: '确认恢复飞书环境变量' }).click()
  await expect(panel.getByText('待重启生效', { exact: true })).toBeHidden()
})
