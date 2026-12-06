import { expect, test, type Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page, route = 'settings') {
  await page.goto(`/#/${route}`)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('saves multiline model guidance independently of presets and clears it after reload', async ({ page, request }) => {
  await connect(page)
  const note = page.getByRole('textbox', { name: '模型使用偏好' })
  await expect(note).toBeVisible()
  const guidance = '日常改动优先用 ab。\n\n遇到数据库迁移请用 cd 做独立评审。'
  await note.fill(guidance)
  const save = page.getByRole('button', { name: '保存使用偏好' })
  await save.click()
  await expect(save).toBeDisabled()
  await page.reload()
  await expect(note).toHaveValue(guidance)
  const read = () => request.get('/api/v1/settings/models', { headers }).then(response => response.json())
  expect(await read()).toMatchObject({ guidance, presets: [], defaults: {} })

  await note.clear()
  await save.click()
  await expect(save).toBeDisabled()
  await page.reload()
  await expect(note).toHaveValue('')
  expect(await read()).toMatchObject({ guidance: '' })
})

test('preset drafts survive a guidance save and reviewer defaults can be edited independently', async ({ page, request }) => {
  await connect(page)
  const settings = page.locator('section').filter({ has: page.getByRole('heading', { name: '模型设置', exact: true }) })
  const note = settings.getByRole('textbox', { name: '模型使用偏好' })
  await settings.getByText('模型预设', { exact: true }).click()
  await settings.getByRole('button', { name: '添加模型预设' }).click()
  await settings.getByRole('textbox', { name: '预设 ID' }).fill('deep-review')
  await settings.getByRole('textbox', { name: '模型 ID' }).fill('codex-fixture')
  await settings.getByRole('combobox', { name: '推理强度' }).selectOption('high')
  await note.fill('代码变更完成后，先核对再汇报。')
  const saveNote = settings.getByRole('button', { name: '保存使用偏好' })
  await saveNote.click()
  await expect(saveNote).toBeDisabled()
  await expect(settings.getByRole('textbox', { name: '模型 ID' })).toHaveValue('codex-fixture')
  const savePresets = settings.getByRole('button', { name: '保存模型预设' })
  await savePresets.click()
  await expect(savePresets).toBeDisabled()

  await settings.getByText('角色默认预设', { exact: true }).click()
  const defaultReview = settings.getByRole('combobox', { name: '独立评审默认预设' })
  await defaultReview.selectOption('deep-review')
  const saveDefaults = settings.getByRole('button', { name: '保存角色默认预设' })
  await saveDefaults.click()
  await expect(saveDefaults).toBeDisabled()
  await page.reload()
  await settings.getByText('角色默认预设', { exact: true }).click()
  await expect(defaultReview).toHaveValue('deep-review')
  await defaultReview.selectOption('')
  await saveDefaults.click()
  await expect(saveDefaults).toBeDisabled()
  const response = await request.get('/api/v1/settings/models', { headers })
  expect(response.ok(), await response.text()).toBeTruthy()
  expect(await response.json()).toMatchObject({
    guidance: '代码变更完成后，先核对再汇报。',
    presets: [{ id: 'deep-review', profile: 'codex', model: 'codex-fixture', effort: 'high' }],
    defaults: {},
  })

  await settings.getByText('模型预设', { exact: true }).click()
  await settings.getByRole('button', { name: '移除此预设' }).click()
  await savePresets.click()
  await expect(savePresets).toBeDisabled()
  const removed = await request.get('/api/v1/settings/models', { headers })
  expect(await removed.json()).toMatchObject({ guidance: '代码变更完成后，先核对再汇报。', presets: [] })
})

test('a Codex Worker preset saves its host launcher without changing the Manager default', async ({ page, request }) => {
  const path = '/api/v1/settings/models'
  const read = () => request.get(path, { headers }).then(response => response.json())
  const original = await read()
  const standard = { id: 'standard', profile: 'codex', model: 'fixture-model' }
  const seeded = await request.patch(path, { headers, data: {
    revision: original.revision, presets: [standard], defaults: { manager: standard.id },
  } })
  expect(seeded.ok(), await seeded.text()).toBeTruthy()
  try {
    await connect(page)
    await page.getByText('模型预设', { exact: true }).click()
    await page.getByRole('button', { name: '添加模型预设' }).click()
    const row = page.getByRole('group', { name: '预设 2' })
    await row.getByLabel('预设 ID').fill('batch')
    await row.getByLabel('模型 ID').fill(standard.model)
    const launcher = row.getByLabel('Worker 入口别名')
    await expect(launcher).toBeVisible()
    await launcher.fill('/tmp/example')
    expect(await launcher.evaluate(input => (input as HTMLInputElement).validity.patternMismatch)).toBe(true)
    await launcher.fill('worker-local')
    const save = page.getByRole('button', { name: '保存模型预设' })
    await save.click()
    await expect(save).toBeDisabled()
    await page.reload()
    await page.getByText('模型预设', { exact: true }).click()
    await expect(launcher).toHaveValue('worker-local')
    await page.getByText('角色默认预设', { exact: true }).click()
    const worker = page.getByLabel('Work Agent默认预设')
    await expect(worker.locator('option[value="batch"]')).toContainText('worker-local')
    const manager = page.getByLabel('Manager默认预设')
    await expect(manager).toHaveValue(standard.id)
    await expect(manager.locator('option[value="batch"]')).toBeDisabled()

    const dispatch = await page.context().newPage()
    await dispatch.goto('/#/activity/create/run')
    const form = dispatch.getByRole('dialog', { name: '派发执行' })
    await form.getByText('运行选项', { exact: true }).click()
    await form.getByText('模型选项', { exact: true }).click()
    const batch = form.getByLabel('模型预设').locator('option[value="batch"]')
    await expect(batch).toBeEnabled()
    await form.getByLabel('执行角色').selectOption('manager')
    await expect(batch).toBeDisabled()

    // The browser ACP fixture uses its native default and exposes no model selector.
    await manager.selectOption('')
    await page.getByRole('button', { name: '保存角色默认预设' }).click()
    await expect.poll(async () => (await read()).defaults.manager).toBeUndefined()
    await dispatch.goto('/#/manager')
    await dispatch.getByText('模型选项', { exact: true }).click()
    const preset = dispatch.getByLabel('模型预设')
    const purpose = dispatch.getByLabel('模型用途')
    const runtime = dispatch.getByLabel('执行 Runtime')
    const send = dispatch.getByRole('button', { name: '发送消息' })
    await preset.selectOption('batch')
    await expect(purpose.locator('option:checked')).toHaveText('Work Agent（随预设）')
    await preset.selectOption(standard.id)
    await expect(purpose.locator('option:checked')).toHaveText('沿用执行角色')

    await dispatch.getByLabel('Manager 消息').fill('模型用途表单验收。')
    await purpose.selectOption('manager')
    await preset.selectOption('batch')
    await expect(purpose).toHaveValue('manager')
    await expect(dispatch.getByText('Manager 不能使用此 Worker 入口预设。', { exact: true })).toBeVisible()
    await expect(send).toBeDisabled()

    await purpose.selectOption('')
    await runtime.selectOption('dsh')
    await expect(runtime).toHaveValue('dsh')
    await expect(dispatch.getByText('该预设要求 Codex Runtime。', { exact: true })).toBeVisible()
    await expect(send).toBeDisabled()

    await runtime.selectOption('')
    const accepted = dispatch.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
    await send.click()
    const reply = await accepted
    expect(reply.status(), await reply.text()).toBe(202)
    expect(reply.request().postDataJSON()).toMatchObject({ profile: '', model_preset: 'batch', model_role: 'worker' })
    await expect(dispatch.getByRole('article', { name: '模型用途表单验收。' })).toContainText('收到这条测试消息。')
    await dispatch.close()

    await row.getByLabel('Runtime').selectOption('dsh')
    await expect(launcher).toHaveCount(0)
    await save.click()
    await expect(save).toBeDisabled()
    expect((await read()).presets).toEqual([standard, { id: 'batch', profile: 'dsh', model: standard.model }])
  } finally {
    const latest = await read()
    const restored = await request.patch(path, { headers, data: { ...original, revision: latest.revision } })
    expect(restored.ok(), await restored.text()).toBeTruthy()
  }
})

test('a stale model settings draft keeps the edit until the operator reloads', async ({ page, request }) => {
  await connect(page)
  const note = page.getByRole('textbox', { name: '模型使用偏好' })
  await note.fill('尚未提交的草稿')
  const path = '/api/v1/settings/models'
  const before = await (await request.get(path, { headers })).json()
  const updated = await request.patch(path, { headers, data: { revision: before.revision, guidance: '另一个会话的最新偏好' } })
  expect(updated.ok(), await updated.text()).toBeTruthy()
  await page.getByRole('button', { name: '保存使用偏好' }).click()
  await expect(page.getByText('模型设置已由其他会话修改。读取最新设置后可重新编辑。')).toBeVisible()
  await expect(note).toHaveValue('尚未提交的草稿')
  await page.getByRole('button', { name: '放弃草稿并重新读取' }).click()
  await expect(note).toHaveValue('另一个会话的最新偏好')
})

test('a Manager role default chooses its runtime until the operator selects a runtime explicitly', async ({ page, request }) => {
  const path = '/api/v1/settings/models'
  const original = await (await request.get(path, { headers })).json()
  const preset = { id: 'routine', model: 'codex-model-fixture', profile: 'codex', effort: 'high' }
  const configured = await request.patch(path, { headers, data: {
    revision: original.revision, presets: [preset], defaults: { manager: preset.id },
  } })
  expect(configured.ok(), await configured.text()).toBeTruthy()

  try {
    const route = 'activity/create/run?target_kind=manager'
    await connect(page, route)
    const form = page.getByRole('dialog', { name: '派发执行' })
    const runtime = form.getByRole('combobox', { name: '执行 Runtime', exact: true })
    async function submit(prompt: string, manager: string, profile = '') {
      await form.getByRole('textbox', { name: '指令' }).fill(prompt)
      await form.getByRole('textbox', { name: 'Manager 标识' }).fill(manager)
      await form.getByText('运行选项', { exact: true }).click()
      await expect(runtime).toHaveValue('')
      if (profile) await runtime.selectOption(profile)
      const accepted = page.waitForResponse(response => response.url().endsWith('/api/v1/runs') && response.request().method() === 'POST')
      await form.getByRole('button', { name: '提交执行' }).click()
      const response = await accepted
      expect(response.status(), await response.text()).toBe(202)
      await expect(form).toBeHidden()
      return response.json()
    }
    const prompt = '检查采用角色默认模型的委托'
    const resolved = await submit(prompt, 'model-default-fixture')
    expect(resolved.profile).toBe('codex')
    expect(resolved.model_selection).toMatchObject({ model: preset.model, source: 'role_default', effort: preset.effort })
    const detail = page.getByRole('dialog', { name: '执行详情' })
    await expect(detail.getByText('角色默认预设', { exact: true })).toBeVisible()
    await expect(detail.getByText('未知（Runtime 未报告）', { exact: true })).toBeVisible()
    await page.goto('/#/' + route)
    const explicit = await submit('显式使用 DSH 运行时', 'model-explicit-fixture', 'dsh')
    expect(explicit.profile).toBe('dsh')
    expect(explicit.model_selection).toBeUndefined()
  } finally {
    const latest = await (await request.get(path, { headers })).json()
    const restored = await request.patch(path, { headers, data: { ...original, revision: latest.revision } })
    expect(restored.ok(), await restored.text()).toBeTruthy()
  }
})

test('the generic Run form can lock an explicit native model without a catalog', async ({ page, request }) => {
  const path = '/api/v1/settings/models'
  const original = await (await request.get(path, { headers })).json()
  const cleared = await request.patch(path, { headers, data: { revision: original.revision, presets: [], defaults: {} } })
  expect(cleared.ok(), await cleared.text()).toBeTruthy()

  try {
    await connect(page, 'activity/create/run')
    const form = page.getByRole('dialog', { name: '派发执行' })
    await form.getByRole('textbox', { name: '指令' }).fill('独立核对迁移计划')
    await form.getByText('运行选项', { exact: true }).click()
    await form.getByText('模型选项', { exact: true }).click()
    await form.getByRole('combobox', { name: '模型用途' }).selectOption('reviewer')
    const modelID = form.getByRole('textbox', { name: '模型 ID' })
    const effort = form.getByRole('combobox', { name: '推理强度' })
    await modelID.fill('fixture-review')
    await effort.selectOption('high')
    await modelID.fill(' ')
    await expect(effort).toHaveValue('')
    await modelID.fill('fixture-review')
    await effort.selectOption('high')
    const reason = '迁移风险需要独立评审。'
    await form.getByRole('textbox', { name: '模型选择理由' }).fill(reason)
    await form.getByRole('checkbox', { name: '锁定模型' }).check()
    const accepted = page.waitForResponse(response => response.url().endsWith('/api/v1/runs') && response.request().method() === 'POST')
    await form.getByRole('button', { name: '提交执行' }).click()
    const response = await accepted
    expect(response.status(), await response.text()).toBe(202)
    expect(response.request().postDataJSON()).toMatchObject({ model: 'fixture-review', model_effort: 'high', model_role: 'reviewer', model_locked: true })
    expect((await response.json()).model_selection).toMatchObject({ model: 'fixture-review', source: 'explicit_model', reason, effort: 'high', locked: true })
    const detail = page.getByRole('dialog', { name: '执行详情' })
    await expect(detail.getByText('本次指定', { exact: true })).toBeVisible()
    await expect(detail.getByText(reason, { exact: true })).toBeVisible()
    await expect(detail.getByText('未知（Runtime 未报告）', { exact: true })).toBeVisible()
  } finally {
    const latest = await (await request.get(path, { headers })).json()
    const restored = await request.patch(path, { headers, data: { ...original, revision: latest.revision } })
    expect(restored.ok(), await restored.text()).toBeTruthy()
  }
})

test('a saved Schedule can clear its model selection and lock independently of its timing', async ({ page, request }) => {
  const path = '/api/v1/settings/models'
  const original = await (await request.get(path, { headers })).json()
  const preset = { id: 'scheduled-review', model: 'schedule-model-fixture', profile: 'codex' }
  const configured = await request.patch(path, { headers, data: { revision: original.revision, presets: [preset] } })
  expect(configured.ok(), await configured.text()).toBeTruthy()

  try {
    await connect(page, 'schedules/create/schedule')
    const form = page.getByRole('dialog', { name: '新建定时安排' })
    await form.getByRole('textbox', { name: '执行指令' }).fill('下一次巡检采用登记的模型')
    await form.getByRole('textbox', { name: '时间表达式' }).fill('2h')
    await form.getByText('运行选项', { exact: true }).click()
    await form.getByText('模型选项', { exact: true }).click()
    await form.getByRole('combobox', { name: '模型预设' }).selectOption(preset.id)
    await form.getByRole('textbox', { name: '模型选择理由' }).fill('按计划核对')
    await form.getByRole('checkbox', { name: '锁定模型' }).check()
    const accepted = page.waitForResponse(response => response.url().endsWith('/api/v1/schedules') && response.request().method() === 'POST')
    await form.getByRole('button', { name: '创建安排' }).click()
    const response = await accepted
    expect(response.ok(), await response.text()).toBeTruthy()
    const scheduled = await response.json()
    expect(scheduled).toMatchObject({ model_preset: preset.id, model_selection: { model: preset.model, locked: true } })

    const detail = page.getByRole('dialog', { name: '定时安排详情' })
    await detail.getByRole('button', { name: '编辑安排' }).click()
    const picker = detail.getByRole('combobox', { name: '模型预设' })
    await expect(picker).toHaveValue(preset.id)
    await picker.selectOption('')
    await detail.getByRole('textbox', { name: '模型选择理由' }).clear()
    await detail.getByRole('checkbox', { name: '锁定模型' }).uncheck()
    await detail.getByRole('button', { name: '保存安排' }).click()
    await expect(detail.getByRole('button', { name: '编辑安排' })).toBeVisible()
    const saved = await (await request.get(`/api/v1/schedules/${scheduled.id}`, { headers })).json()
    expect(saved).toMatchObject({ timing_spec: '2h', next_due_at: scheduled.next_due_at })
    expect(saved.model_selection).toBeUndefined()
    expect(saved.model_preset).toBeUndefined()
    expect(saved.model_locked).toBeUndefined()
  } finally {
    const latest = await (await request.get(path, { headers })).json()
    const restored = await request.patch(path, { headers, data: { ...original, revision: latest.revision } })
    expect(restored.ok(), await restored.text()).toBeTruthy()
  }
})

test('saves a named model purpose and dispatches it through the existing Run form', async ({ page, request }) => {
  const path = '/api/v1/settings/models'
  const original = await (await request.get(path, { headers })).json()
  const preset = { id: 'reader-preset', model: 'fixture-reader', profile: 'codex' }
  const configured = await request.patch(path, { headers, data: {
    revision: original.revision, presets: [...original.presets, preset],
  } })
  expect(configured.ok(), await configured.text()).toBeTruthy()

  try {
    await connect(page)
    await page.getByText('自定义模型用途', { exact: true }).click()
    await page.getByRole('button', { name: '添加模型用途' }).click()
    await page.getByLabel('用途 ID').fill('night-reader')
    await page.getByLabel('绑定预设').selectOption(preset.id)
    const save = page.getByRole('button', { name: '保存模型用途' })
    await save.click()
    await expect(save).toBeDisabled()

    await page.goto('/#/activity/create/run?target_kind=manager')
    const form = page.getByRole('dialog', { name: '派发执行' })
    await form.getByRole('textbox', { name: '指令' }).fill('Read the saved context')
    await form.getByRole('textbox', { name: 'Manager 标识' }).fill('named-purpose-fixture')
    await form.getByText('运行选项', { exact: true }).click()
    await form.getByText('模型选项', { exact: true }).click()
    await form.getByLabel('模型用途', { exact: true }).selectOption('night-reader')
    await form.getByRole('button', { name: '提交执行' }).click()
    const detail = page.getByRole('dialog', { name: '执行详情' })
    await expect(detail.getByText('night-reader', { exact: true })).toBeVisible()
    await expect(detail.getByText(preset.model, { exact: true })).toBeVisible()
    await expect(detail.getByText('未知（Runtime 未报告）', { exact: true })).toBeVisible()
  } finally {
    const latest = await (await request.get(path, { headers })).json()
    const restored = await request.patch(path, { headers, data: { ...original, revision: latest.revision } })
    expect(restored.ok(), await restored.text()).toBeTruthy()
  }
})
