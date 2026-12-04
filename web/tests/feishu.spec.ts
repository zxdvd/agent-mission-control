import { expect, test } from '@playwright/test'

const token = 'browser-test-token'

test('pairs a dedicated test chat to the chosen Manager runtime and can pause and unbind it', async ({ page, context }) => {
  const label = '本地飞书测试会话'
  const directory = '/workspace/fixture-project'
  const command = '/pmc pair synthetic-fixture-code'
  const startupError = '模拟配置提示：需要提供专用应用凭证'
  let status: { configured: boolean; enabled: boolean; connected?: boolean; error?: string } = { configured: false, enabled: false, error: startupError }
  let binding: { id: string; label: string; chat_type: string; digest?: boolean; enabled: boolean; profile: string; cwd: string; revision: number } | undefined
  const writes: unknown[] = []
  await page.route('**/api/v1/feishu/**', async route => {
    const { pathname, searchParams } = new URL(route.request().url())
    const method = route.request().method()
    if (pathname === '/api/v1/feishu/status' && method === 'GET') return route.fulfill({ json: status })
    if (pathname === '/api/v1/feishu/bindings' && method === 'GET') return route.fulfill({ json: { items: binding ? [binding] : [] } })
    if (pathname === '/api/v1/feishu/pairing' && method === 'POST') {
      writes.push(route.request().postDataJSON())
      return route.fulfill({
        status: 201, json: { code: 'synthetic-fixture-code', command, expires_at: new Date(Date.now() + 60_000).toISOString() },
      })
    }
    if (pathname === '/api/v1/feishu/bindings/F_fixture/digest' && method === 'PUT' && binding) {
      const patch = route.request().postDataJSON()
      writes.push(patch)
      binding = { ...binding, digest: patch.enabled, revision: binding.revision + 1 }
      return route.fulfill({ json: binding })
    }
    if (pathname === '/api/v1/feishu/bindings/F_fixture' && method === 'PATCH' && binding) {
      const patch = route.request().postDataJSON()
      writes.push(patch)
      binding = { ...binding, enabled: patch.enabled, revision: binding.revision + 1 }
      return route.fulfill({ json: binding })
    }
    if (pathname === '/api/v1/feishu/bindings/F_fixture' && method === 'DELETE') {
      writes.push(searchParams.get('revision'))
      binding = undefined
      return route.fulfill({ status: 204 })
    }
    return route.fulfill({ status: 404, json: { error: { message: 'Unexpected test request' } } })
  })

  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.goto('/#/settings')
  const auth = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await auth.getByLabel('API 令牌').fill(token)
  await auth.getByRole('button', { name: '连接', exact: true }).click()
  await expect(auth).toBeHidden()
  await expect(page.getByText('配置异常', { exact: true })).toBeVisible()
  await expect(page.getByText(startupError, { exact: true })).toBeVisible()
  status = { configured: true, enabled: true, connected: false }
  await page.getByRole('button', { name: '管理测试对话', exact: true }).click()

  await expect(page).toHaveURL(/#\/settings\?panel=feishu-pairing$/)
  await page.getByRole('combobox', { name: '执行 Runtime', exact: true }).selectOption('codex')
  await page.getByLabel('运行主机目录', { exact: true }).fill(directory)
  const pairing = page.getByRole('region', { name: '飞书测试对话' })
  await expect(pairing.getByText('长连接未就绪', { exact: true })).toBeVisible()
  await pairing.getByLabel('测试对话名称', { exact: true }).fill(label)
  await pairing.getByRole('button', { name: '生成配对命令', exact: true }).click()
  await expect(pairing.getByText(command, { exact: true })).toBeVisible()
  await pairing.getByRole('button', { name: '复制配对命令', exact: true }).click()
  await expect(page.getByText('已复制配对命令', { exact: true })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(command)
  expect(page.url()).not.toContain('synthetic-fixture-code')
  expect(writes[0]).toEqual({ label, profile: 'codex', cwd: directory })

  binding = { id: 'F_fixture', label, chat_type: 'group', enabled: true, profile: 'codex', cwd: directory, revision: 5 }
  await expect(pairing.getByText(label, { exact: true })).toBeVisible({ timeout: 8000 })
  await expect(pairing.getByText('已绑定', { exact: true })).toBeVisible()
  await expect(pairing.getByText(command, { exact: true })).toHaveCount(0)
  status = { configured: true, enabled: true, connected: true }
  await pairing.getByRole('button', { name: '刷新绑定状态', exact: true }).click()
  await expect(pairing.getByText('长连接已就绪', { exact: true })).toBeVisible()
  await pairing.getByRole('button', { name: '将本群设为工作台提醒群' }).click()
  await expect(pairing.getByRole('button', { name: '关闭本群工作台提醒' })).toHaveAttribute('aria-pressed', 'true')
  expect(writes[1]).toEqual({ enabled: true, revision: 5 })
  await pairing.getByRole('button', { name: '暂停绑定', exact: true }).click()
  await expect(pairing.getByText('绑定已停用', { exact: true })).toBeVisible()
  expect(writes[2]).toEqual({ enabled: false, revision: 6 })

  status = { configured: true, enabled: false }
  await pairing.getByRole('button', { name: '刷新绑定状态', exact: true }).click()
  await expect(pairing.getByText('接入已停用', { exact: true })).toBeVisible()
  await expect(pairing.getByRole('button', { name: '生成配对命令', exact: true })).toBeDisabled()
  await expect(pairing.getByRole('button', { name: '恢复绑定', exact: true })).toBeDisabled()
  await pairing.getByRole('button', { name: '解除绑定', exact: true }).click()
  await pairing.getByRole('button', { name: '确认解除绑定', exact: true }).click()
  await expect(pairing.getByText('暂无绑定的测试对话', { exact: true })).toBeVisible()
  expect(writes[3]).toBe('7')
  await page.goto('/#/manager?panel=feishu')
  await expect(page).toHaveURL(/#\/settings\?panel=feishu-pairing$/)
  await expect(pairing).toBeVisible()
})
