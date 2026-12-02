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

test('Settings tests SCM draft without saving, stages both sources, and can restore server environment', async ({ page }) => {
  const active = {
    gitlab: { enabled: false, url: '', user: '', projects: '' },
    gerrit: { enabled: true, url: 'https://current-gerrit.fixture.invalid', user: 'local-user', projects: '', ssh_alias: 'current-review' },
    discovery_interval: '15m', watch_interval: '5m', terminal_interval: '1h',
    activity_window: '90m',
  }
  let saved: typeof active | null = null
  const mutations: { method: string; body?: Record<string, unknown> }[] = []
  await page.route('**/api/v1/settings/scm', route => {
    const method = route.request().method()
    if (method === 'PUT') {
      const body = route.request().postDataJSON()
      mutations.push({ method, body })
      saved = body
    } else if (method === 'DELETE') {
      mutations.push({ method })
      saved = null
    }
    return route.fulfill({ json: { active, saved, restart_required: Boolean(saved), active_mode: 'environment', saved_mode: saved ? 'saved' : 'environment', sources: [], environment_activity_window: '90m' } })
  })
  let tested: unknown
  await page.route('**/api/v1/settings/scm/test', route => {
    tested = route.request().postDataJSON()
    return route.fulfill({ json: { sources: [
      { provider: 'gitlab', transport: 'glab', status: 'ok' },
      { provider: 'gerrit', transport: 'ssh', status: 'error', message: 'SSH 别名不可用（本地夹具）' },
    ] } })
  })
  await page.goto('/#/settings')
  const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await connection.getByLabel('API 令牌').fill('browser-test-token')
  await connection.getByRole('button', { name: '连接' }).click()

  const scm = page.getByRole('region', { name: 'SCM 配置' })
  const edit = scm.getByRole('button', { name: '编辑 SCM 配置' })
  await expect(scm.getByText('外部活动范围 0.0625 天', { exact: true })).toBeVisible()
  await edit.click()
  await expect(scm.getByLabel('外部活动范围（天）')).toHaveAttribute('placeholder', '0.0625')
  await expect(scm.getByLabel('外部活动范围（天）')).toHaveValue('')
  await scm.getByLabel('启用 GitLab').check()
  await scm.getByLabel('GitLab URL').fill('https://gitlab.fixture.invalid')
  await scm.getByLabel('GitLab 账号').fill('local-user')
  await scm.getByLabel('GitLab 项目').fill('team/one, team/two')
  await scm.getByLabel('Gerrit SSH 别名').fill('review-fixture')
  await scm.getByLabel('发现间隔').fill('2m')
  await scm.getByLabel('观察间隔', { exact: true }).fill('4m')
  await scm.getByLabel('终态观察间隔').fill('12m')
  await scm.getByRole('button', { name: '测试 SCM 连接' }).click()
  await expect(scm.getByText('SSH 别名不可用（本地夹具）')).toBeVisible()
  expect(mutations).toEqual([])
  expect(tested).toEqual({
    gitlab: { enabled: true, url: 'https://gitlab.fixture.invalid', user: 'local-user', projects: 'team/one, team/two' },
    gerrit: { ...active.gerrit, ssh_alias: 'review-fixture' },
    discovery_interval: '2m', watch_interval: '4m', terminal_interval: '12m',
  })

  await scm.getByLabel('启用 Gerrit').uncheck()
  await expect(scm.getByText('SSH 别名不可用（本地夹具）')).toBeHidden()
  await scm.getByRole('button', { name: '保存 SCM 配置' }).click()
  await expect(scm.getByText('待重启生效', { exact: true })).toBeVisible()
  expect(mutations).toEqual([{ method: 'PUT', body: { ...(tested as object), gerrit: { ...active.gerrit, enabled: false, ssh_alias: 'review-fixture' } } }])
  await edit.click()
  await expect(scm.getByLabel('GitLab URL')).toHaveValue('https://gitlab.fixture.invalid')
  await scm.getByLabel('GitLab URL').fill('https://discard.fixture.invalid')
  await scm.getByRole('button', { name: '取消 SCM 编辑' }).click()
  await edit.click()
  await expect(scm.getByLabel('GitLab URL')).toHaveValue('https://gitlab.fixture.invalid')
  await scm.getByRole('button', { name: '取消 SCM 编辑' }).click()
  await scm.getByRole('button', { name: '恢复 SCM 环境变量' }).click()
  await scm.getByRole('button', { name: '确认恢复 SCM 环境变量' }).click()
  await expect(scm.getByText('待重启生效', { exact: true })).toBeHidden()
  expect(mutations.at(-1)).toEqual({ method: 'DELETE' })
})

test('Settings stages draft intervals and an activity window through the real SCM API', async ({ page, request }) => {
  const endpoint = '/api/v1/settings/scm'
  const headers = { Authorization: 'Bearer browser-test-token' }
  const initialResponse = await request.get(endpoint, { headers })
  expect(initialResponse.ok(), await initialResponse.text()).toBeTruthy()
  const initial = await initialResponse.json()
  expect(initial.saved).toBeNull()

  try {
    await page.goto('/#/settings')
    const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
    await connection.getByLabel('API 令牌').fill('browser-test-token')
    await connection.getByRole('button', { name: '连接' }).click()
    const scm = page.getByRole('region', { name: 'SCM 配置' })
    const edit = scm.getByRole('button', { name: '编辑 SCM 配置' })
    const cadence = scm.getByLabel('发现间隔', { exact: true })
    const window = scm.getByLabel('外部活动范围（天）', { exact: true })
    await expect(scm.getByText('外部活动范围 60 天', { exact: true })).toBeVisible()
    await edit.click()
    await expect(cadence).toHaveValue(initial.active.discovery_interval)
    await expect(window).toHaveAttribute('placeholder', '60')
    await expect(window).toHaveValue('')
    await cadence.fill('19m')
    await window.fill('7')
    await scm.getByRole('button', { name: '取消 SCM 编辑' }).click()
    expect((await (await request.get(endpoint, { headers })).json()).saved).toBeNull()

    await edit.click()
    await expect(cadence).toHaveValue(initial.active.discovery_interval)
    await cadence.fill('17m')
    await expect(window).toHaveValue('')
    await window.fill('0')
    await scm.getByRole('button', { name: '保存 SCM 配置' }).click()
    await expect(scm.getByText(/请输入大于 0 的天数/)).toBeVisible()
    expect((await (await request.get(endpoint, { headers })).json()).saved).toBeNull()
    await window.fill('1.5')
    await scm.getByRole('button', { name: '保存 SCM 配置' }).click()
    await expect(scm.getByText('待重启生效', { exact: true })).toBeVisible()
    await expect(scm.getByText(/发现间隔 17m/)).toBeVisible()
    await expect(scm.getByText('外部活动范围 60 天', { exact: true })).toBeVisible()
    await expect(scm.getByText('外部活动范围 1.5 天', { exact: true })).toBeVisible()
    const persisted = await (await request.get(endpoint, { headers })).json()
    expect(persisted).toMatchObject({ saved: { discovery_interval: '17m', activity_window: '36h' }, active: initial.active, restart_required: true })
    await edit.click()
    await expect(cadence).toHaveValue('17m')
    await expect(window).toHaveValue('1.5')
  } finally {
    const cleanup = await request.delete(endpoint, { headers })
    expect(cleanup.ok(), await cleanup.text()).toBeTruthy()
  }
})
