import { expect, test } from '@playwright/test'

const headers = { Authorization: 'Bearer browser-test-token' }
const unreadDescription = '有未读结果或待处理事项'

test('the unread action in chat opens an older work question and remembers the item viewed', async ({ page, request }) => {
  const prompt = '请安排工作并关注是否需要我决定。'
  const initial = await request.post('/api/v1/manager/chat/messages', { headers,
    data: { request_id: 'unread-work', text: prompt, independent: true } })
  expect(initial.ok(), await initial.text()).toBeTruthy()
  const { id } = await initial.json()
  const turn = async () => (await request.get(`/api/v1/manager/chat/messages/${id}`, { headers })).json()
  await expect.poll(async () => (await turn()).work_id ?? '', { timeout: 15_000 }).toMatch(/^W_/)
  const { work_id: workID } = await turn()
  for (let index = 0; index < 31; index++) {
    const added = await request.post('/api/v1/manager/chat/messages', { headers,
      data: { request_id: `unread-note-${index}`, text: `普通对话记录 ${index}` } })
    expect(added.ok(), await added.text()).toBeTruthy()
  }
  const head = await (await request.get('/api/v1/manager/chat?limit=30', { headers })).json()
  expect(head.items.map((item: { id: string }) => item.id)).not.toContain(id)

  await page.clock.install()
  await page.goto('/#/overview')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
  const launcher = page.getByRole('button', { name: '打开 Manager Chat', exact: true })
  await expect(launcher).not.toHaveAccessibleDescription(unreadDescription)

  const question = '这次发布采用哪条变更路线？'
  const attention = await request.post('/api/v1/attentions', { headers, data: { target_type: 'work', target_id: workID, question } })
  expect(attention.ok(), await attention.text()).toBeTruthy()
  const { id: attentionID } = await attention.json()
  await page.clock.fastForward(5100)
  await expect(launcher).toHaveAccessibleDescription(unreadDescription)

  await page.setViewportSize({ width: 390, height: 740 })
  await page.goto(`/#/work/work/${workID}?status=open`)
  const workDrawer = page.getByRole('dialog', { name: '工作详情' })
  const drawerLauncher = workDrawer.getByRole('button', { name: '打开 Manager Chat', exact: true })
  await expect(drawerLauncher).toHaveAccessibleDescription(unreadDescription)
  await drawerLauncher.click()
  const chat = page.getByRole('dialog', { name: 'Manager Chat' })
  await chat.getByRole('button', { name: '查看未读事项' }).click()
  const original = chat.getByRole('article', { name: prompt, exact: true })
  await expect(original.getByText(question, { exact: true })).toBeInViewport()
  await original.getByRole('button', { name: '查看待决定事项' }).click()
  const questionDrawer = page.getByRole('dialog', { name: '关注事项详情' })
  await expect(questionDrawer.getByRole('heading', { name: question, exact: true })).toBeVisible()
  await expect(page).toHaveURL(new RegExp(`/attention/${attentionID}(?:\\?|$)`))
  await questionDrawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(chat).toBeVisible()
  await chat.getByRole('button', { name: '最小化 Manager Chat' }).click()
  await page.clock.fastForward(5100)
  await expect(drawerLauncher).not.toHaveAccessibleDescription(unreadDescription)
  await expect(drawerLauncher).toBeFocused()
  await page.reload()
  await page.clock.fastForward(5100)
  await expect(drawerLauncher).toBeVisible()
  await expect(drawerLauncher).not.toHaveAccessibleDescription(unreadDescription)
})

test('retrying a failed turn opened from the unread launcher replaces its error in place', async ({ page }) => {
  const failed = { id: 'MC_unread_failed', sequence: 41, request_id: 'unread-failed', text: '重新读取失败的任务', state: 'failed',
    error: { code: 'reasoner_failed', message: '暂时无法处理。' }, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:01Z' }
  const answered = { ...failed, state: 'answered', error: undefined, reply: '重试后已重新读取任务。', updated_at: '2026-01-01T00:00:02Z' }
  const item = { id: 'chat_failed.MC_unread_failed.1', turn_id: failed.id, kind: 'chat_failed' }
  let retried = false
  let viewed = false
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [retried ? answered : failed] } }))
  await page.route(`**/api/v1/manager/chat/messages/${failed.id}`, route => route.fulfill({ json: retried ? answered : failed }))
  await page.route(`**/api/v1/manager/chat/messages/${failed.id}/retry`, route => {
    retried = true
    return route.fulfill({ status: 202, json: answered })
  })
  await page.route('**/api/v1/manager/chat/unread', route => route.fulfill({ json: { item: viewed || retried ? null : item } }))
  await page.route(`**/api/v1/manager/chat/unread/${item.id}/read`, route => {
    viewed = true
    return route.fulfill({ status: 204 })
  })
  await page.goto('/#/overview')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
  const launcher = page.getByRole('button', { name: '打开 Manager Chat', exact: true })
  await expect(launcher).toHaveAccessibleDescription(unreadDescription)
  await launcher.click()

  const turn = page.getByRole('article', { name: failed.text, exact: true })
  await expect(turn.getByText(failed.error.message)).toBeInViewport()
  await turn.getByRole('button', { name: '重试处理' }).click()
  await expect(turn.getByText(answered.reply)).toBeVisible()
  await expect(turn.getByText(failed.error.message)).toHaveCount(0)
})

test('the chat opens a settled result for a previously loaded older run', async ({ page }) => {
  const earlier = { id: 'MC_paged_result', sequence: 41, request_id: 'paged-result', text: '核对前一轮批准的变更', state: 'dispatched',
    work_id: 'W_paged_result', work_title: '发布核对工作', run_id: 'R_paged_result', run_status: 'unknown', run_needs_review: true,
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:01Z' }
  const newer = { id: 'MC_later_note', sequence: 42, request_id: 'later-note', text: '记录当前发布环境', state: 'answered',
    reply: '已记录。', created_at: '2026-01-01T00:00:02Z', updated_at: '2026-01-01T00:00:03Z' }
  const item = { id: 'run_finished.R_paged_result.1', turn_id: earlier.id, kind: 'run_finished', object_id: earlier.run_id }
  const summary = '复核已完成，批准的变更全部通过。'
  let settled = false
  let viewed = false
  await page.route('**/api/v1/manager/chat?*', route => {
    const olderPage = new URL(route.request().url()).searchParams.has('cursor')
    return route.fulfill({ json: olderPage ? { items: [earlier] } : { items: [newer], next_cursor: '42' } })
  })
  await page.route(`**/api/v1/manager/chat/messages/${earlier.id}`, route => route.fulfill({ json: earlier }))
  await page.route(`**/api/v1/runs/${earlier.run_id}`, route => route.fulfill({ json: {
    id: earlier.run_id, status: 'finished', needs_review: false, checkpoint: { summary },
  } }))
  await page.route('**/api/v1/manager/chat/unread', route => route.fulfill({ json: { item: settled && !viewed ? item : null } }))
  await page.route(`**/api/v1/manager/chat/unread/${item.id}/read`, route => {
    viewed = true
    return route.fulfill({ status: 204 })
  })
  await page.clock.install()
  await page.goto('/#/overview')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await page.getByRole('button', { name: '打开 Manager Chat', exact: true }).click()

  const chat = page.getByRole('dialog', { name: 'Manager Chat' })
  await chat.getByRole('button', { name: '加载更早消息' }).click()
  const turn = chat.getByRole('article', { name: earlier.text, exact: true })
  await expect(turn.getByRole('region', { name: earlier.work_title, exact: true })).toBeVisible()
  settled = true
  await page.clock.fastForward(5100)
  await chat.getByRole('button', { name: '查看未读事项' }).click()
  await expect(turn.getByText(summary, { exact: true })).toBeInViewport()
  await expect(chat.getByRole('button', { name: '查看未读事项' })).toHaveCount(0)
})
