import { expect, test, type Page } from '@playwright/test'

const headers = { Authorization: 'Bearer browser-test-token' }

async function connect(page: Page, route = '/#/manager') {
  await page.goto(route)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill('browser-test-token')
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('a normal chat reply is shared across the full and floating views and survives refresh without resending', async ({ page, request }) => {
  const greeting = '你好，持久会话验收。'
  const reply = '你好，可以继续说明你想处理什么。'
  const archived = '切换对话前的历史执行'
  const run = await request.post('/api/v1/runs', { headers, data: { target_kind: 'manager', prompt: archived, independent: true } })
  expect(run.ok(), await run.text()).toBeTruthy()
  let posts = 0
  page.on('request', outgoing => {
    if (outgoing.url().endsWith('/manager/chat/messages') && outgoing.method() === 'POST') posts++
  })
  await connect(page)
  const composer = page.getByRole('textbox', { name: 'Manager 消息' })
  await expect(composer).toBeVisible()
  await expect(page.getByRole('article', { name: archived })).toHaveCount(0)
  await composer.fill(greeting)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: greeting, exact: true })
  await expect(turn.getByText(reply, { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(turn.getByRole('button', { name: '查看工作' })).toHaveCount(0)
  await expect(turn.getByRole('button', { name: '查看执行' })).toHaveCount(0)

  await page.reload()
  await expect(turn.getByText(reply, { exact: true })).toBeVisible()
  await page.getByRole('navigation', { name: '主导航' }).getByText('总览', { exact: true }).click()
  await page.getByRole('button', { name: '打开 Manager Chat' }).click()
  const float = page.getByRole('dialog', { name: 'Manager Chat' })
  await expect(float.getByRole('article', { name: greeting, exact: true })).toHaveCount(1)
  await expect(float.getByText(reply, { exact: true })).toBeVisible()
  expect(posts).toBe(1)
})

test('a project confirmation links to the selected project instead of the previous Work', async ({ page, request }) => {
  async function create(path: string, data: Record<string, unknown>) {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const earlier = await create('missions', { kind: 'project', title: '归档项目' })
  const selected = await create('missions', { kind: 'project', title: '试点项目' })
  const work = await create('work', { title: '核对归档清单', outcome: '核对归档样单的状态。', mission_id: earlier.id })
  const first = await create('manager/chat/messages', {
    request_id: 'review-prior-project-work', text: '查看刚打开的交接清单。', focus: { kind: 'work', id: work.id },
  })

  await connect(page)
  const prior = page.getByRole('article', { name: first.text, exact: true })
  await expect(prior.getByRole('button', { name: '查看关联工作', exact: true })).toBeVisible()
  await page.getByRole('combobox', { name: '关联项目' }).selectOption(selected.id)
  const message = '请持续核对这个项目的样单，先确认委托范围。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
  const sent = page.waitForRequest(outgoing => outgoing.method() === 'POST' && outgoing.url().endsWith('/manager/chat/messages'))
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const body = (await sent).postDataJSON()
  expect(body.project_id).toBe(selected.id)
  expect(body).not.toHaveProperty('focus')

  const receipt = page.getByRole('article', { name: message, exact: true })
  await expect(receipt.getByRole('button', { name: '确认执行', exact: true })).toBeVisible()
  await expect(receipt.getByRole('button', { name: /^查看关联(?:工作|项目)$/ })).toHaveCount(0)
  await receipt.getByRole('button', { name: selected.title, exact: true }).click()
  await expect(page).toHaveURL(new RegExp('/mission/' + selected.id + '$'))
})

test('the original project receipt addresses a follow-up and stops its delegation only after confirmation', async ({ page }) => {
  await connect(page, '/#/overview')
  const grant = { accepted_turn: 'MC_confirmation', project_id: 'M_sample', active: true, revision: 1 }
  const source = { id: 'MC_original', request_id: 'original', text: '持续核对样本，只在原卡记录。', reply: '请确认范围。',
    state: 'answered', sequence: 1, project_delegation: grant, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    run_id: 'R_original', run_status: 'finished', run_summary: '独立样本的数值已核对。',
    project_handoff: { phase: 'waiting', waiting_on: 'review', summary: '独立样本的数值已核对。',
      source_run_id: 'R_original',
      next_review_at: '2026-01-02T00:00:00Z', review: '核对新样本回执', review_condition: '样本服务返回当前批次的测量记录',
      question: { id: 'AT_sample', text: '可以公开第一份样本吗？' } } }
  const instruction = "保留原等待，在原范围内核对另一份样本。"
  let replies = 0
  let stops = 0
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [source] } }))
  await page.route('**/api/v1/manager/chat/messages/MC_original', route => route.fulfill({ json: source }))
  await page.route('**/api/v1/manager/chat/messages', async route => {
    const body = route.request().postDataJSON()
    if (body.text === instruction) {
      expect(body).toMatchObject({ reply_to_turn: source.id, project_id: grant.project_id })
      expect(body).not.toHaveProperty('confirm_turn_id')
      replies++
      return route.fulfill({ status: 202, json: { ...source, project_delegation: undefined, id: 'MC_order', request_id: body.request_id,
        sequence: 2, text: instruction, reply: '已排入原 Manager 会话。' } })
    }
    expect(body).toMatchObject({ confirm_turn_id: grant.accepted_turn, project_id: grant.project_id, stop_delegation_revision: 1 })
    stops++
    grant.revision++
    grant.active = false
    await route.fulfill({ status: 202, json: { ...source, project_delegation: undefined, id: 'MC_stop', request_id: body.request_id,
      sequence: 2, text: body.text, reply: '持续委托已停止。' } })
  })
  await page.goto('/#/manager')
  const card = page.getByRole('article', { name: source.text })
  await expect(card.getByText('独立样本的数值已核对。')).toBeVisible()
  await expect(card.getByText('独立样本的数值已核对。')).toHaveCount(1)
  await expect(card.getByText('已登记复查', { exact: true })).toBeVisible()
  await expect(card.getByText(/核对新样本回执/)).toBeVisible()
  await expect(card.getByText(/样本服务返回当前批次的测量记录/)).toBeVisible()
  await expect(card.getByText('可以公开第一份样本吗？')).toBeVisible()
  await card.getByRole('button', { name: '需要你决定', exact: true }).click()
  await expect(page).toHaveURL(/\/attention\/AT_sample$/)
  await page.goto('/#/manager')
  await card.getByRole('button', { name: '回复此委托' }).click()
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(instruction)
  await page.getByRole('button', { name: '发送消息' }).click()
  await expect(page.getByText('已排入原 Manager 会话。')).toBeVisible()
  await expect(page.getByRole('button', { name: '取消引用委托' })).toHaveCount(0)
  expect(replies).toBe(1)
  expect(stops).toBe(0)
  const button = card.getByRole('button', { name: '停止持续委托' })
  page.once('dialog', dialog => dialog.dismiss())
  await button.click()
  expect(stops).toBe(0)
  page.once('dialog', dialog => dialog.accept())
  await button.click()
  await expect(card.getByText('持续委托已停止')).toBeVisible()
  await page.reload()
  await expect(card.getByText('持续委托已停止')).toBeVisible()
  await expect(button).toHaveCount(0)
  expect(stops).toBe(1)
})

test('a scheduled review is attributed to the system and links to its original Work', async ({ page, request }) => {
  const title = '样例交接复查'
  const work = await request.post('/api/v1/work', { headers, data: { title } })
  expect(work.ok(), await work.text()).toBeTruthy()
  const { id } = await work.json()
  const text = `约定复查 Work ${id} 的时间已到。`
  const reply = '复查已完成，样本记录一致。'
  const due = '2026-12-08T09:00:00Z'
  const answered = { state: 'answered', decision: 'reply', created_at: due, updated_at: due }
  await connect(page, '/#/overview')
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [
    { ...answered, id: 'MC_review_user', sequence: 1, request_id: 'global-schedule:human-fixture', text, reply: '已收到这条消息。' },
    { ...answered, id: 'MC_review_due', sequence: 2, request_id: `global-schedule/schedule:S_fixture:1:${due}`, text, reply, focus: { kind: 'work', id } },
  ] } }))
  await page.goto('/#/manager')

  const turns = page.getByRole('article', { name: text, exact: true })
  const userTurn = turns.filter({ hasText: '已收到这条消息。' })
  const review = turns.filter({ hasText: reply })
  await expect(userTurn.locator('.chat-msg.user').getByText('你', { exact: true })).toBeVisible()
  await expect(review.getByText('系统 · 预约复查', { exact: true })).toBeVisible()
  await expect(review.locator('.chat-msg.user')).toHaveCount(0)
  await expect(review.getByText(reply, { exact: true })).toBeVisible()

  await review.getByRole('button', { name: '查看关联工作', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '工作详情' }).getByRole('heading', { name: title, exact: true })).toBeVisible()
  await expect(page).toHaveURL(new RegExp('#/manager/work/' + id + '$'))
})

test('a reference read keeps later notes on the selected Work and an explicit switch changes the selection', async ({ page, browser, request }) => {
  const northMR = 'https://gitlab.example.invalid/north/paper/-/merge_requests/41'
  const southCR = 'https://gerrit.example.invalid/c/south/paper/+/73'
  async function seed(outcome: string, uri: string) {
    const work = await request.post('/api/v1/work', { headers, data: { title: '同名交接清单', outcome } })
    expect(work.ok(), await work.text()).toBeTruthy()
    const { id } = await work.json()
    const artifact = await request.post('/api/v1/artifacts', { headers, data: { work_id: id, relation: 'produces', title: outcome, uri } })
    expect(artifact.ok(), await artifact.text()).toBeTruthy()
    // An earlier conversation on each card leaves the south drawer as the last selection.
    const message = await request.post('/api/v1/manager/chat/messages', { headers, data: {
      request_id: 'work-history-' + id, text: '查看刚打开的交接清单。', focus: { kind: 'work', id },
    } })
    expect(message.ok(), await message.text()).toBeTruthy()
    const turn = await message.json()
    await expect.poll(async () => {
      const response = await request.get('/api/v1/manager/chat/messages/' + turn.id, { headers })
      return (await response.json()).state
    }).toBe('answered')
    return id
  }
  const north = await seed('复核北库封存样单', northMR)
  const south = await seed('复核南库扫码回执', southCR)
  await connect(page)
  const comparison = '保留当前南库这张工作。只读另一张同名的北库原卡作为对照，下一句仍记南库。'
  async function ask(view: Page, text: string, expected: string) {
    await view.getByRole('textbox', { name: 'Manager 消息' }).fill(text)
    await view.getByRole('button', { name: '发送消息', exact: true }).click()
    await expect(view.getByRole('article', { name: text, exact: true }).last()).toContainText(expected)
  }
  await ask(page, comparison, '复核北库封存样单')
  await page.reload()
  const get = async (path: string) => {
    const response = await request.get('/api/v1' + path, { headers })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const kept = await get('/manager/chat')
  expect(kept.current_focus).toEqual({ kind: 'work', id: south })
  const receipt = kept.items.find((item: { text: string }) => item.text === comparison)
  expect(receipt.action.refs).toContainEqual(expect.objectContaining({ kind: 'work', id: north }))
  const resumed = await browser.newContext({ baseURL: new URL(page.url()).origin })
  try {
    const next = await resumed.newPage()
    await connect(next)
    await ask(next, '这张原来交付的 MR/CR 是哪个？', southCR)
    await ask(next, '我接着补一句：南库回执已封存。', '南库回执已封存。 (U_')
  } finally {
    await resumed.close()
  }
  const notes = async (id: string) => (await get('/updates?target_type=work&target_id=' + id)).items.map((row: { summary: string }) => row.summary)
  expect(await notes(south)).toEqual(['南库回执已封存。'])
  expect(await notes(north)).toEqual([])
  for (const id of [south, north]) expect((await get('/runs?target_kind=work&target=' + id)).items).toHaveLength(0)
  expect((await get('/work?q=' + encodeURIComponent('同名交接清单'))).items.map((row: {id: string}) => row.id).sort()).toEqual([south, north].sort())
  const query = '换回北库那张交接清单，读一下原卡。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(query)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const answer = page.getByRole('article', { name: query, exact: true })
  await expect(answer.getByRole('link', { name: '同名交接清单', exact: true })).toHaveAttribute('href', '#/manager/work/' + north)
  await expect(answer.getByText('复核北库封存样单', { exact: true })).toBeVisible()
  await page.reload()
  await answer.getByRole('button', { name: '查看关联工作', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '工作详情' })).toBeVisible()
  expect(new URL(page.url()).hash).toBe('#/manager/work/' + north)

  const fresh = await browser.newContext({ baseURL: new URL(page.url()).origin })
  try {
    const next = await fresh.newPage()
    await connect(next)
    const followup = '这张原来交付的 MR/CR 是哪个？'
    await next.getByRole('textbox', { name: 'Manager 消息' }).fill(followup)
    await next.getByRole('button', { name: '发送消息', exact: true }).click()
    const reply = next.getByRole('article', { name: followup, exact: true }).last()
    await expect(reply).toContainText(northMR)
    await expect(reply).not.toContainText(southCR)
  } finally {
    await fresh.close()
  }
})

test('a Manager project request opens the saved project and replay still points to the same record', async ({ page, request }) => {
  await connect(page)
  const message = '请帮我创建一个叫 LiCode 的项目。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
  const accepted = page.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const response = await accepted
  expect(response.ok(), await response.text()).toBeTruthy()
  const original = await response.json()
  const turn = page.getByRole('article', { name: message, exact: true })
  const project = turn.getByRole('button', { name: '查看项目', exact: true })
  await expect(project).toBeVisible({ timeout: 10_000 })
  await expect(turn.getByRole('button', { name: /查看工作|查看执行/ })).toHaveCount(0)

  const replay = await request.post('/api/v1/manager/chat/messages', { headers, data: response.request().postDataJSON() })
  expect(replay.ok(), await replay.text()).toBeTruthy()
  const saved = await replay.json()
  expect(saved).toMatchObject({ id: original.id, decision: 'create_project', project_id: expect.stringMatching(/^M_/), project_title: 'LiCode' })
  expect(saved).not.toHaveProperty('work_id')
  expect(saved).not.toHaveProperty('run_id')

  await page.reload()
  await expect(turn).toHaveCount(1)
  await expect(project).toBeVisible()
  await page.getByRole('navigation', { name: '主导航' }).getByText('目标与项目', { exact: true }).click()
  await expect(page.getByRole('button', { name: /LiCode.*项目/ })).toBeVisible()
  await page.getByRole('button', { name: '打开 Manager Chat' }).click()
  const floating = page.getByRole('dialog', { name: 'Manager Chat' })
  await floating.getByRole('article', { name: message, exact: true }).getByRole('button', { name: '查看项目', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/mission/${saved.project_id}$`))
  const drawer = page.getByRole('dialog', { name: '目标与项目详情' })
  await expect(drawer.getByRole('heading', { name: 'LiCode', exact: true })).toBeVisible()
  await expect(drawer.getByText('暂无关联工作', { exact: true })).toBeVisible()
  const records = await request.get('/api/v1/missions?kind=project', { headers })
  expect(records.ok(), await records.text()).toBeTruthy()
  expect((await records.json()).items.filter((item: { title: string }) => item.title === 'LiCode')).toMatchObject([
    { id: saved.project_id, kind: 'project' },
  ])
})

test('after a credential request, Manager opens the existing secure entry form on click', async ({ page }) => {
  const message = '帮我更换 API 令牌。'
  await connect(page)
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: message })
  const form = turn.getByRole('button', { name: '打开安全令牌表单' })
  await expect(form).toBeVisible({ timeout: 10_000 })
  const auth = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await expect(auth).toBeHidden()
  await form.click()
  await expect(auth.getByLabel('API 令牌')).toHaveAttribute('type', 'password')
  await auth.getByRole('button', { name: '取消' }).click()
  await expect(form).toBeVisible()

  await page.getByRole('textbox', { name: 'Manager 消息' }).fill('打开飞书字段表单。')
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  await page.getByRole('button', { name: '打开飞书配置' }).click({ timeout: 10_000 })
  await expect(page.getByRole('region', { name: '飞书配置' }).getByLabel('App Secret')).toHaveAttribute('type', 'password')
})

test('a Manager operation preview is passive until confirmed and the receipt opens the resulting record', async ({ page, request }) => {
  const prompt = '执行回执导航验收'
  const response = await request.post('/api/v1/runs', { headers, data: { target_kind: 'manager', prompt, independent: true } })
  expect(response.ok(), await response.text()).toBeTruthy()
  const run = await response.json()
  const message = '请取消执行回执导航验收。'
  await connect(page)
  const draft = page.getByRole('textbox', { name: 'Manager 消息' })
  await draft.fill(message)
  const submission = page.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const preview = await (await submission).json()
  const confirm = page.getByRole('article', { name: message, exact: true }).getByRole('button', { name: '确认执行', exact: true })
  await expect(confirm).toBeVisible({ timeout: 10_000 })
  const readRun = async () => (await request.get('/api/v1/runs/' + run.id, { headers })).json()
  expect((await readRun()).status).toBe('queued')
  await draft.fill('保留正在撰写的下一条消息。')
  const confirmation = page.waitForRequest(outgoing => outgoing.url().endsWith('/manager/chat/messages') && outgoing.method() === 'POST')
  await confirm.click()
  expect((await confirmation).postDataJSON()).toMatchObject({ confirm_turn_id: preview.id, request_id: expect.any(String) })
  await expect(draft).toHaveValue('保留正在撰写的下一条消息。')
  await expect(confirm).toHaveCount(0)
  const result = page.getByRole('article', { name: '确认执行已预览的操作。' })
  await result.getByRole('button', { name: prompt, exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await expect(drawer.getByRole('heading', { name: prompt })).toBeVisible()
  await expect(drawer.getByText('已取消', { exact: true })).toBeVisible()
  expect((await readRun()).status).toBe('cancelled')
})

test('Manager applies a fresh typed filter in this tab and leaves saved browser actions passive', async ({ page, request }) => {
  const themeRequest = '切换深色主题。'
  const seed = await request.post('/api/v1/manager/chat/messages', {
    headers, data: { text: themeRequest, request_id: 'fixture-saved-theme-request' },
  })
  expect(seed.ok(), await seed.text()).toBeTruthy()
  const previous = await seed.json()
  await expect.poll(async () => {
    const response = await request.get('/api/v1/manager/chat/messages/' + previous.id, { headers })
    return (await response.json()).action?.ui?.kind
  }).toBe('theme')

  await page.emulateMedia({ colorScheme: 'light' })
  await page.clock.install()
  await connect(page)
  const saved = page.getByRole('article', { name: themeRequest })
  await expect(saved).toBeVisible()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await saved.getByRole('button', { name: '切换深色主题' }).click()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill('切换主题。')
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await page.clock.fastForward(5100)
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill('打开待执行工作。')
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  await expect(page).toHaveURL(/#\/work\?/, { timeout: 10_000 })
  expect(Object.fromEntries(new URLSearchParams(new URL(page.url()).hash.split('?')[1]))).toMatchObject({ status: 'open', operational: 'queued' })
  await expect(page.getByRole('button', { name: '待执行', exact: true })).toHaveAttribute('aria-pressed', 'true')
})

test('Manager opens the requested Overview, run and input views', async ({ page, request }) => {
  const day = new Date().toISOString().slice(0, 10)
  const plan = await request.post('/api/v1/plans', { headers, data: {
    title: 'Manager 导航验收周计划', scope: 'week', period_start: day, period_end: day,
  } })
  expect(plan.ok(), await plan.text()).toBeTruthy()
  const { id, revision } = await plan.json()
  await connect(page)
  const navigate = async (message: string, destination: string, filters: Record<string, string>) => {
    await page.goto('/#/manager')
    await page.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
    await page.getByRole('button', { name: '发送消息', exact: true }).click()
    await expect(page).toHaveURL(new RegExp(`#/${destination}\\?`), { timeout: 10_000 })
    expect(Object.fromEntries(new URLSearchParams(new URL(page.url()).hash.split('?')[1]))).toEqual(filters)
  }

  try {
    await navigate('打开总览里指派给我的开放评审。', 'overview', { homeScope: 'review', homeDelivery: 'open' })
    const delivery = page.getByRole('tabpanel', { name: '代码交付' })
    await expect(delivery.getByRole('button', { name: /^进行中/ })).toHaveAttribute('aria-pressed', 'true')

    await navigate('打开进行中的执行。', 'activity', { tab: 'runs', runs: 'in-progress' })
    await expect(page.getByRole('heading', { name: '执行中（含启动中）' })).toBeVisible()
    await navigate('打开待核对的执行。', 'activity', { tab: 'runs', runs: 'reconcile' })
    await expect(page.getByRole('heading', { name: '待核对的执行' })).toBeVisible()

    await navigate('查看全部未结算输入。', 'activity', { tab: 'pending', inputs: 'all' })
    await expect(page.getByRole('heading', { name: '未结算执行输入' })).toBeVisible()
    await page.getByRole('button', { name: '仅查看待执行输入' }).click()
    await expect(page.getByRole('heading', { name: '待执行输入' })).toBeVisible()

    for (let index = 1; index <= 4; index++) {
      const entry = await request.post(`/api/v1/plans/${id}/entries`, { headers, data: {
        title: `Manager 导航验收周条目 ${index}`, status: 'committed', focus_order: -1000 + index,
      } })
      expect(entry.ok(), await entry.text()).toBeTruthy()
    }
    await navigate('打开第二页本周已承诺条目。', 'overview', { homeFocusOffset: '3' })
    const focus = page.getByRole('region', { name: '本周已承诺条目' })
    await expect(focus.getByText('Manager 导航验收周条目 4', { exact: true })).toBeVisible()
    await expect(focus.getByText('Manager 导航验收周条目 1', { exact: true })).toHaveCount(0)
  } finally {
    const later = await request.get(`/api/v1/plans/${id}`, { headers })
    const current = later.ok() ? await later.json() : { revision }
    const archived = await request.patch(`/api/v1/plans/${id}`, { headers, data: { status: 'archived', expected_revision: current.revision } })
    expect(archived.ok(), await archived.text()).toBeTruthy()
  }
})

test('Manager offers a canonical workspace link without writing to the clipboard before a click', async ({ page, context, request }) => {
  const response = await request.post('/api/v1/work', { headers, data: { title: '剪贴板验收事项' } })
  expect(response.ok(), await response.text()).toBeTruthy()
  const work = await response.json()
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await connect(page)
  await page.evaluate(() => navigator.clipboard.writeText('clipboard-before-manager'))
  const message = '请复制剪贴板验收事项的详情链接。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const action = page.getByRole('article', { name: message }).getByRole('button', { name: '复制详情链接' })
  await expect(action).toBeVisible({ timeout: 10_000 })
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('clipboard-before-manager')
  await action.click()
  await expect(page.getByText('已复制详情链接', { exact: true })).toBeVisible()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(new URL(`/#/work/work/${work.id}`, page.url()).href)
})

test('follow-ups and corrections keep one Work card and permit sends while its Run is outstanding', async ({ page, request }) => {
  await connect(page)
  const composer = page.getByRole('textbox', { name: 'Manager 消息' })
  const send = page.getByRole('button', { name: '发送消息', exact: true })
  const title = '浏览器会话夹具 CR 42'
  async function message(text: string) {
    await composer.fill(text)
    await send.click()
    return page.getByRole('article', { name: text, exact: true })
  }
  const initial = await message('请跟进浏览器会话夹具 CR 42。')
  await expect(initial.getByText(/已创建工作.*并排队执行/)).toBeVisible({ timeout: 15_000 })
  await expect(initial.getByText('Manager · 提交回执', { exact: true })).toBeVisible()
  const card = page.getByRole('region', { name: title, exact: true })
  const workStatus = card.getByRole('group', { name: '工作状态' })
  await expect(workStatus.getByText('开放', { exact: true })).toBeVisible()
  const runStatus = card.getByRole('group', { name: '关联执行状态' })
  await expect(runStatus.getByText('待执行', { exact: true })).toBeVisible()
  await expect(runStatus.getByText('执行中', { exact: true })).toHaveCount(0)
  const historyPath = '/api/v1/manager/chat?limit=30'
  const read = async () => (await request.get(historyPath, { headers })).json()
  const active = await read()
  expect(active).toMatchObject({ current_work_id: expect.stringMatching(/^W_/), current_run_id: expect.stringMatching(/^R_/) })

  const status = await message('CR 42 作业运行时，告诉我当前状态。')
  await expect(status.getByText('已收到，在原工作中继续核对。', { exact: true })).toBeVisible({ timeout: 15_000 })
  await expect(status.getByRole('region', { name: title })).toHaveCount(0)
  const correction = await message('更正浏览器会话夹具 CR 42，请在原工作里继续。')
  await expect(correction.getByText(/已在原工作下安排执行|已保存新的执行范围并排队/)).toBeVisible({ timeout: 15_000 })
  await expect(card).toHaveCount(1)

  await card.getByRole('button', { name: '查看工作' }).click()
  const work = page.getByRole('dialog', { name: '工作详情' })
  await expect(work.getByRole('heading', { name: title, exact: true })).toBeVisible()
  await expect(page).toHaveURL(new RegExp(`/work/${active.current_work_id}$`))
  await work.getByRole('button', { name: '关闭详情' }).click()
  const updated = await read()
  expect(updated.current_work_id).toBe(active.current_work_id)
  await card.getByRole('button', { name: '查看执行', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/run/${updated.current_run_id}$`))
  await expect(page.getByRole('dialog', { name: '执行详情' })).toBeVisible()
})

test('the latest linked Work retains its conversation reference after cancellation', async ({ page }) => {
  const turn = { id: 'MC_cancelled_reference', sequence: 1, request_id: 'cancelled-reference',
    text: '继续核对发布工作', state: 'answered', work_id: 'W_cancelled_reference', work_title: '已关闭的发布工作', work_status: 'cancelled',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [turn], current_work_id: turn.work_id } }))
  await connect(page)
  const card = page.getByRole('region', { name: turn.work_title })
  await expect(card.getByRole('group', { name: '工作状态' }).getByText('已取消', { exact: true })).toBeVisible()
  await expect(card.getByText('最近关联', { exact: true })).toBeVisible()
  await expect(card.getByText('当前工作', { exact: true })).toHaveCount(0)
  await expect(card.getByRole('button', { name: '查看工作' })).toBeVisible()
})

test('the linked Run shows its current stage and reports a Worker PMC failure in chat and Run detail', async ({ page }) => {
  const failure = "Codex sandbox blocked pmc context from reaching the PMC server at 127.0.0.1:18135 (socket: operation not permitted). Check the Worker's sandbox access to the configured PMC endpoint, then reconcile the Run."
  const work = { id: 'W_pmc_channel', title: '核对 Worker 接入 PMC', status: 'open' }
  const run = { id: 'R_pmc_channel', role: 'worker', target_kind: 'work', target: work.id,
    prompt: '通过 PMC CLI 读取工作上下文', created_at: '2026-01-01T00:00:00Z' }
  const turn = { id: 'MC_pmc_channel', request_id: 'pmc-channel-fixture', text: '请核对 Worker 接入 PMC。',
    state: 'dispatched', reply: '已创建工作「核对 Worker 接入 PMC」，并排队执行。', work_id: work.id, work_title: work.title,
    work_status: work.status, run_id: run.id, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:01Z' }
  let phase = 'queued'
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: {
    items: [{ ...turn, run_status: phase, run_needs_review: phase === 'failed', run_error: phase === 'failed' ? failure : undefined }],
    current_work_id: work.id, current_run_id: run.id,
  } }))
  await page.route(`**/api/v1/runs/${run.id}`, route => route.fulfill({ json: {
    ...run, status: phase, ended_at: '2026-01-01T00:00:02Z', needs_review: true, error: failure,
  } }))
  await page.clock.install()
  await connect(page)

  const chatTurn = page.getByRole('article', { name: turn.text })
  const card = chatTurn.getByRole('region', { name: work.title })
  const status = card.getByRole('group', { name: '关联执行状态' })
  await expect(status.getByText('待执行', { exact: true })).toBeVisible()
  await expect(status.getByText('执行中', { exact: true })).toHaveCount(0)
  phase = 'starting'
  await page.clock.fastForward(5100)
  await expect(status.getByText('启动中', { exact: true })).toBeVisible()
  phase = 'running'
  await page.clock.fastForward(5100)
  await expect(status.getByText('执行中', { exact: true })).toBeVisible()
  phase = 'failed'
  await page.clock.fastForward(5100)
  await expect(status.getByText('执行异常', { exact: true })).toBeVisible()
  await expect(status.getByText('待核对', { exact: true })).toBeVisible()
  await expect(status.getByText('执行中', { exact: true })).toHaveCount(0)
  await expect(card.getByRole('group', { name: '工作状态' }).getByText('开放', { exact: true })).toBeVisible()
  await expect(chatTurn.getByText(turn.reply, { exact: true })).toBeVisible()
  await expect(card.getByRole('alert')).toHaveText(failure)

  await card.getByRole('button', { name: '查看执行', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '执行详情' })
  await expect(drawer.getByText('执行异常', { exact: true })).toBeVisible()
  await expect(drawer.getByText('待核对', { exact: true })).toBeVisible()
  await expect(drawer.getByRole('alert')).toHaveText(failure)
  await expect(drawer.getByText('进程已退出，业务结果待核对。')).toHaveCount(0)
})

test('an open artifact appears as a removable message attachment and the next turn can follow its saved reference', async ({ page, request }) => {
  const created = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://conversation-fixture.invalid/team/checkout/-/merge_requests/560', title: '对话关联的浏览器产物',
  } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const artifact = await created.json()
  await connect(page, `/#/delivery/artifact/${artifact.id}`)
  await page.getByRole('button', { name: '打开 Manager Chat' }).click()
  const float = page.getByRole('dialog', { name: 'Manager Chat' })
  const remove = float.getByRole('button', { name: '移除当前关联' })
  await expect(remove).toBeVisible()
  await expect(float.getByText(artifact.id, { exact: true })).toBeVisible()

  async function send(text: string) {
    await float.getByRole('textbox', { name: 'Manager 消息' }).fill(text)
    const accepted = page.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
    await float.getByRole('button', { name: '发送消息', exact: true }).click()
    const response = await accepted
    expect(response.status(), await response.text()).toBe(202)
    await expect(float.getByRole('article', { name: text }).getByRole('button', { name: '查看关联产物' })).toBeVisible({ timeout: 15_000 })
    return response.request().postDataJSON()
  }
  const first = await send('请记住当前关联产物。')
  expect(first).toMatchObject({ focus: { kind: 'artifact', id: artifact.id } })
  expect(first).not.toHaveProperty('project_id')
  await remove.click()
  await expect(remove).toHaveCount(0)
  const followup = await send('补充刚才提及产物的背景。')
  expect(followup).not.toHaveProperty('focus')
})

test('recording a Work from the delivery drawer opens the card linked to that CR', async ({ page, request }) => {
  const project = await request.post('/api/v1/missions', { headers, data: { kind: 'project', title: '纸带项目' } })
  expect(project.ok(), await project.text()).toBeTruthy()
  const projectID = (await project.json()).id
  const uri = 'https://gerrit.example.invalid/c/paper/+/136'
  const source = await request.post('/api/v1/artifacts', { headers, data: { title: '纸带提交', uri } })
  expect(source.ok(), await source.text()).toBeTruthy()
  const artifactID = (await source.json()).id
  await connect(page, `/#/delivery/artifact/${artifactID}`)
  await page.getByRole('dialog', { name: '产物详情' }).getByRole('button', { name: '打开 Manager Chat' }).click()
  const chat = page.getByRole('dialog', { name: 'Manager Chat' })
  await expect(chat.getByText(artifactID, { exact: true })).toBeVisible()
  const message = '在纸带项目创建一张 Work，关联当前 CR，保存下一步核对门禁，不派 Worker。'
  await chat.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
  await chat.getByRole('button', { name: '发送消息', exact: true }).click()
  const receipt = chat.getByRole('article', { name: message })
  await expect(receipt).toContainText('下一步：核对门禁')
  const sourceAfter = await request.get('/api/v1/artifacts/' + artifactID, { headers })
  const { work } = await sourceAfter.json()
  expect(work).toHaveLength(1)
  expect(work[0].relation).toBe('reference')
  const workID = work[0].work_id
  await receipt.getByRole('button', { name: '查看工作', exact: true }).click()
  await expect(page.getByRole('dialog', { name: '工作详情' })).toBeVisible()
  expect(new URL(page.url()).hash).toContain('/work/' + workID)
  const card = await request.get('/api/v1/work/' + workID, { headers })
  expect(await card.json()).toMatchObject({ id: workID, mission_id: projectID, continuation_md: '核对门禁',
    artifacts: [expect.objectContaining({ artifact_id: artifactID, uri })] })
  await page.goto(`/#/delivery/artifact/${artifactID}`)
  await expect(chat.getByText(artifactID, { exact: true })).toBeVisible()
  const conditional = '有 Work 就复用，没有就在纸带项目新建一张，关联当前 CR 并保存下一步核对门禁。仅观察，不派 Worker。'
  await chat.getByRole('textbox', { name: 'Manager 消息' }).fill(conditional)
  await chat.getByRole('button', { name: '发送消息', exact: true }).click()
  await expect(chat.getByRole('article', { name: conditional })).toContainText('已复用工作「纸带门禁核对」')
  const updated = await request.get('/api/v1/artifacts/' + artifactID, { headers })
  expect((await updated.json()).work).toEqual(work)
  const projectWork = await request.get('/api/v1/work?mission_id=' + projectID, { headers })
  expect((await projectWork.json()).items.map((row: {id: string}) => row.id)).toEqual([workID])
  const runs = await request.get('/api/v1/runs?target_kind=work&target=' + workID, { headers })
  expect((await runs.json()).items).toHaveLength(0)
})

test('earlier pages prepend once and their live Work card updates without resending', async ({ page, request }) => {
  const work = await request.post('/api/v1/work', { headers, data: { title: '分页后的后台工作' } })
  expect(work.ok(), await work.text()).toBeTruthy()
  const { id: workID } = await work.json()
  const run = await request.post('/api/v1/runs', { headers, data: { target_kind: 'work', target: workID, prompt: '离线分页状态夹具' } })
  expect(run.ok(), await run.text()).toBeTruthy()
  const { id: runID } = await run.json()
  const older = { id: 'MC_older', request_id: 'test-older', text: '加载历史工作', state: 'dispatched',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
    work_id: workID, work_title: '分页后的后台工作', run_id: runID, run_status: 'running' }
  const recent = { id: 'MC_recent', request_id: 'test-recent', text: '最近一条普通消息', state: 'answered', reply: '最近的普通回复。',
    created_at: '2026-01-01T00:00:00.0001Z', updated_at: '2026-01-01T00:00:00.0001Z' }
  let queries = 0
  let olderQueries = 0
  let runQueries = 0
  let finished = false
  await page.route('**/api/v1/manager/chat?*', async route => {
    queries++
    const cursor = new URL(route.request().url()).searchParams.get('cursor')
    if (cursor) olderQueries++
    await route.fulfill({ json: {
      items: cursor ? [older, recent] : [recent], next_cursor: cursor ? undefined : '27',
      current_run_id: runID, current_work_id: workID,
    } })
  })
  await page.route('**/api/v1/runs/' + runID, async route => {
    runQueries++
    await route.fulfill({ json: { id: runID, status: finished ? 'finished' : 'running',
      checkpoint: finished ? { summary: '分页前排队的事项已核对。' } : undefined } })
  })
  await page.clock.install()
  await connect(page)
  const log = page.getByRole('region', { name: 'Manager 对话记录' })
  const earlier = log.getByRole('button', { name: '加载更早消息' })
  await earlier.click()
  const card = log.getByRole('region', { name: older.work_title })
  await expect(card.getByText('执行中', { exact: true })).toBeVisible()
  await expect.poll(() => runQueries).toBeGreaterThan(0)
  expect(await log.getByRole('article').evaluateAll(items => items.map(item => item.getAttribute('aria-label')))).toEqual([older.text, recent.text])
  expect(olderQueries).toBe(1)
  await expect(earlier).toHaveCount(0)

  finished = true
  await page.clock.fastForward(5100)
  await expect(card.getByText('分页前排队的事项已核对。', { exact: true })).toBeVisible()
  await expect(card.getByText('已结算', { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '最小化 Manager Chat' }).click()
  const after = queries
  await page.clock.fastForward(16000)
  expect(queries).toBe(after)
})

test('a loaded message that leaves the newest page still receives its saved reply and work receipt', async ({ page }) => {
  const conclusion = '后台执行已核对并记录结果。'
  const mr = 'https://gitlab.example.test/demo/sdk/-/merge_requests/42'
  const pr = 'https://github.example.test/demo/sdk/pull/17?view=changes'
  const diagnostic = 'Worker Run R_1122334455667788 attempt 1 finished'
  const summary = `${conclusion.slice(0, -1)}（${diagnostic}）。证据 ${'a'.repeat(40)} 和 ${'b'.repeat(40)}，/workspace/demo/check.go，更新 U_0123456789abcdef。[MR !42](${mr}) ${pr}。`
  const initial = { id: 'MC_paged_thinking', sequence: 1, request_id: 'paged-thinking', text: '跨标签继续原来的工作', state: 'thinking',
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
  const newer = Array.from({ length: 30 }, (_, index) => ({ id: `MC_newer_${index}`, sequence: index + 2,
    request_id: index === 29 ? 'global-work-result/PE_fixture' : `newer-${index}`, text: `另一标签发送的消息 ${index + 1}`, state: 'answered',
    decision: 'reply', reply: index >= 28 ? summary : undefined,
    created_at: '2026-01-01T00:00:01Z', updated_at: '2026-01-01T00:00:01Z' }))
  const saved = { ...initial, state: 'dispatched', updated_at: '2026-01-01T00:00:02Z', reply: '已在原工作下保存执行回执。',
    work_id: 'W_paged_thinking', work_title: '后台接续工作', run_id: 'R_paged_thinking', run_status: 'finished',
    run_summary: summary }
  let newestPageMoved = false
  let ready = false
  let newSends = 0
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: newestPageMoved
    ? { items: newer, next_cursor: '2' } : { items: [initial] } }))
  await page.route(`**/api/v1/manager/chat/messages/${initial.id}`, route => ready
    ? route.fulfill({ json: saved }) : route.fulfill({ status: 503, json: { error: { message: '暂时无法读取' } } }))
  page.on('request', outgoing => {
    if (outgoing.url().endsWith('/manager/chat/messages') && outgoing.method() === 'POST') newSends++
  })
  await page.clock.install()
  await connect(page)
  const turn = page.getByRole('article', { name: initial.text })
  await expect(turn.getByText('Manager 正在处理')).toBeVisible()
  newestPageMoved = true
  await page.clock.fastForward(750)
  await expect(page.getByRole('article', { name: '另一标签发送的消息 30' })).toBeVisible()
  await expect(turn.getByText('Manager 正在处理')).toBeVisible()

  ready = true
  await page.clock.fastForward(5200)
  await expect(turn.getByText(saved.reply)).toBeVisible()
  const completion = page.getByRole('article', { name: '另一标签发送的消息 30', exact: true })
  const evidence = /\/workspace\/demo\/check\.go/
  for (const result of [turn, completion]) {
    await expect(result.getByText(conclusion, { exact: true })).toBeVisible()
    await expect(result.getByText(evidence)).toBeHidden()
    await result.getByText('查看完整结果', { exact: true }).press('Enter')
    await expect(result.getByText(evidence)).toBeVisible()
    await expect(result.getByText(diagnostic, { exact: false })).toBeVisible()
    await expect(result.getByRole('link', { name: 'MR !42' })).toHaveAttribute('href', mr)
    await expect(result.getByRole('link', { name: pr, exact: true })).toHaveAttribute('href', pr)
  }
  await expect(page.getByRole('article', { name: '另一标签发送的消息 29', exact: true }).getByText(evidence)).toBeVisible()
  await expect(turn.getByRole('button', { name: '查看工作' })).toBeVisible()
  await expect(turn.getByText('Manager 正在处理')).toHaveCount(0)
  expect(newSends).toBe(0)
})

test('new activity beyond one page allows the missing history to be loaded without rereading the old tail', async ({ page }) => {
  const turns = (first: number, last: number) => Array.from({ length: last - first + 1 }, (_, index) => {
    const sequence = first + index
    return { id: `MC_gap_${sequence}`, sequence, request_id: `gap-${sequence}`, text: `连续消息 ${sequence}`, state: 'answered',
      created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
  })
  let phase: 'empty' | 'first' | 'advanced' = 'empty'
  const olderCursors: string[] = []
  await page.route('**/api/v1/manager/chat?*', route => {
    const cursor = new URL(route.request().url()).searchParams.get('cursor')
    if (cursor) olderCursors.push(cursor)
    switch (cursor) {
      case '20': return route.fulfill({ json: { items: turns(1, 19) } })
      case '85': return route.fulfill({ json: { items: turns(55, 84), next_cursor: '55' } })
      case '55': return route.fulfill({ json: { items: turns(25, 54), next_cursor: '25' } })
      default: return route.fulfill({ json: phase === 'empty' ? { items: [] } : phase === 'advanced'
        ? { items: turns(85, 114), next_cursor: '85' } : { items: turns(20, 49), next_cursor: '20' } })
    }
  })
  await page.clock.install()
  await connect(page)
  await expect(page.getByText('暂无对话消息', { exact: true })).toBeVisible()
  phase = 'first'
  await page.clock.fastForward(5100)
  await expect(page.getByRole('article', { name: '连续消息 49', exact: true })).toBeVisible()
  const earlier = page.getByRole('button', { name: '加载更早消息' })
  await expect(earlier).toBeVisible()
  await earlier.click()
  await expect(page.getByRole('article', { name: '连续消息 1', exact: true })).toBeVisible()
  await expect(earlier).toHaveCount(0)

  phase = 'advanced'
  await page.clock.fastForward(5100)
  await expect(page.getByRole('article', { name: '连续消息 114', exact: true })).toBeVisible()
  await expect(page.getByRole('article', { name: '连续消息 54', exact: true })).toHaveCount(0)
  expect(olderCursors).toEqual(['20'])
  await expect(earlier).toBeVisible()
  await earlier.click()
  await expect(page.getByRole('article', { name: '连续消息 55', exact: true })).toBeVisible()
  await earlier.click()
  await expect(page.getByRole('article', { name: '连续消息 54', exact: true })).toBeVisible()
  await expect(page.getByRole('article', { name: '连续消息 49', exact: true })).toHaveCount(1)
  await expect(earlier).toHaveCount(0)
  expect(olderCursors).toEqual(['20', '85', '55'])
})

test('opening a conversation with a failed turn does not send again, and explicit retry updates the same turn', async ({ page }) => {
  const initial = { id: 'MC_retry', sequence: 40, request_id: 'retry-fixture', text: '重试失败后的消息', state: 'failed',
    error: { code: 'runtime_unavailable', message: '模型暂时不可用。' },
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
  const older = { ...initial, id: 'MC_previous', sequence: 39, text: '之前失败的消息' }
  const complete = { ...initial, state: 'answered', error: undefined, reply: '已在显式重试后回复。', updated_at: '2026-01-01T00:00:01Z' }
  let attempts = 0
  let newSends = 0
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [older, attempts ? complete : initial] } }))
  await page.route('**/api/v1/manager/chat/messages/MC_retry/retry', route => {
    attempts++
    return route.fulfill({ status: 202, json: complete })
  })
  page.on('request', outgoing => {
    if (outgoing.url().endsWith('/manager/chat/messages') && outgoing.method() === 'POST') newSends++
  })
  await connect(page)
  await page.reload()
  const current = page.getByRole('article', { name: initial.text })
  await expect(current.getByText('模型暂时不可用。')).toBeVisible()
  await expect(page.getByRole('article', { name: older.text }).getByRole('button', { name: '重试处理' })).toHaveCount(0)
  expect(attempts).toBe(0)
  await current.getByRole('button', { name: '重试处理' }).click()
  await expect(current.getByText(complete.reply, { exact: true })).toBeVisible()
  await expect(current).toHaveCount(1)
  expect(attempts).toBe(1)
  expect(newSends).toBe(0)
})

test('a Manager instruction from the schedule drawer pauses that schedule', async ({ page, request }) => {
  const response = await request.post('/api/v1/schedules', { headers, data: {
    target_kind: 'manager', target: 'drawer-fixture', role: 'manager', every: '24h', prompt: '定时安排抽屉验收',
  } })
  expect(response.ok(), await response.text()).toBeTruthy()
  const schedule = await response.json()
  await connect(page, `/#/schedules/schedule/${schedule.id}`)
  const drawer = page.getByRole('dialog', { name: '定时安排详情' })
  await expect(drawer.getByRole('heading', { name: '定时安排抽屉验收' })).toBeVisible()
  await drawer.getByRole('button', { name: '打开 Manager Chat' }).click()
  const chat = page.getByRole('dialog', { name: 'Manager Chat' })
  await expect(chat.getByText(`关联定时安排 · ${schedule.id}`)).toBeVisible()
  const message = '暂停这个安排。'
  await chat.getByRole('textbox', { name: 'Manager 消息' }).fill(message)
  const sent = page.waitForResponse(response => response.url().endsWith('/manager/chat/messages') && response.request().method() === 'POST')
  await chat.getByRole('button', { name: '发送消息', exact: true }).click()
  const submission = await sent
  expect(submission.ok(), await submission.text()).toBeTruthy()
  expect(submission.request().postDataJSON().focus).toEqual({ kind: 'schedule', id: schedule.id })
  const result = chat.getByRole('article', { name: message, exact: true })
  await expect(result.getByRole('region', { name: '操作回执' })).toBeVisible({ timeout: 10000 })
  const updated = await request.get(`/api/v1/schedules/${schedule.id}`, { headers })
  expect(updated.ok(), await updated.text()).toBeTruthy()
  expect(await updated.json()).toMatchObject({ id: schedule.id, state: 'paused' })
})

test('an imported SCM read answers with clickable source links and discloses missing dates', async ({ page, request }) => {
  const changes = [
    ['双平台来源验收 MR', 'https://gitlab.corp.invalid/team/search/-/merge_requests/89'],
    ['双平台来源验收 CR', 'https://gerrit.corp.invalid/c/team/search/+/98'],
  ]
  for (const [title, uri] of changes) {
    const result = await request.post('/api/v1/artifacts', { headers, data: { title, uri } })
    expect(result.ok()).toBeTruthy()
  }
  await connect(page)
  const question = '给我两条已导入的双平台测试变更链接，说明能否判断它们最近 30 天没有活动。只读。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(question)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: question, exact: true })
  await expect(turn.getByText('证据不足，以下变更缺少 SCM 活动日期。')).toBeVisible({ timeout: 15000 })
  for (const [title, uri] of changes) {
    await expect(turn.getByRole('link', { name: title, exact: true })).toHaveAttribute('href', uri)
  }
  await expect(turn.getByRole('region', { name: '操作回执' })).toBeHidden()
  await turn.getByText('查看查询回执').click()
  await expect(turn.getByRole('region', { name: '操作回执' })).toBeVisible()
})

test('a personal handoff links directly to the open decision in its read-only answer', async ({ page, request }) => {
  const create = await request.post('/api/v1/missions', { headers, data: { kind: 'project', title: '接手快照验收' } })
  expect(create.ok()).toBeTruthy()
  const project = await create.json()
  const title = '何时切换验收窗口？'
  const response = await request.post('/api/v1/attentions', { headers,
    data: { target_type: 'mission', target_id: project.id, question: title } })
  expect(response.ok()).toBeTruthy()
  const attention = await response.json()
  await connect(page)
  const question = '给我接手快照，只列一条待我决定的切换窗口和链接。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(question)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: question, exact: true })
  const link = turn.getByRole('link', { name: title, exact: true })
  await expect(link).toHaveAttribute('href', '#/overview/attention/' + attention.id, { timeout: 15000 })
  await expect(turn.getByRole('region', { name: '操作回执' })).toBeHidden()
  await link.click()
  await expect(page.getByRole('dialog', { name: '关注事项详情' })).toContainText(title)
})

test('looking up a GitLab IID without its repository offers both imported candidates', async ({ page, request }) => {
  const mr = (repo: string, iid: number) => `https://gitlab.example.test/team/${repo}/-/merge_requests/${iid}`
  for (const [uri, title] of [
    [mr('billing', 645), 'Invoice totals'], [mr('payments', 645), 'Payment totals'],
    [mr('billing', 1645), 'Follow-up to !645'], [mr('payments', 6450), 'Cleanup'],
  ]) {
    expect((await request.post('/api/v1/artifacts', { headers, data: { uri, title } })).ok()).toBeTruthy()
  }
  await connect(page)
  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '全局搜索' })
  await search.getByRole('combobox').fill('!645')
  await expect(search.getByRole('option')).toHaveCount(2)
  await expect(search.getByRole('option', { name: /Invoice totals/ })).toContainText(mr('billing', 645))
  await expect(search.getByRole('option', { name: /Payment totals/ })).toContainText(mr('payments', 645))
  await page.keyboard.press('Escape')
  const question = 'GitLab !645 到哪一步了？我不确定是哪个仓库。'
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(question)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: question, exact: true })
  for (const repo of ['billing', 'payments']) {
    await expect(turn.getByRole('link', { name: `team/${repo} !645` })).toHaveAttribute('href', mr(repo, 645))
  }
  await expect(turn).toContainText('你指的是哪个仓库？')
})

test('opening a long Manager conversation starts at the latest reply', async ({ page }) => {
  const turns = Array.from({ length: 30 }, (_, i) => ({
    id: 'MC_fixture_' + i, sequence: i + 1, text: '验收问题 ' + i, state: 'answered',
    reply: '已记录本次核对结果 ' + i, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }))
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: turns } }))
  const first = { ...turns[0], decision: 'clarify' }
  turns[0] = first
  const item = { id: 'fixture-clarify', kind: 'clarify', turn_id: first.id }
  await page.route('**/api/v1/manager/chat/unread', route => route.fulfill({ json: { item } }))
  await page.route('**/api/v1/manager/chat/messages/' + first.id, route => route.fulfill({ json: first }))
  await connect(page, '/#/overview')
  await expect(page.getByRole('button', { name: '打开 Manager Chat' })).toHaveAccessibleDescription('有未读结果或待处理事项')
  await page.getByRole('button', { name: '打开 Manager Chat' }).click()
  const log = page.getByRole('region', { name: 'Manager 对话记录' })
  async function expectLatest() {
    await expect(log.getByRole('article')).toHaveCount(30)
    await expect.poll(() => log.evaluate(el => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThan(2)
  }
  await expectLatest()
  await expect(page.getByRole('button', { name: '查看未读事项' })).toBeVisible()
  await page.getByRole('button', { name: '完整页面' }).click()
  await expectLatest()
  await page.reload()
  await expectLatest()
  await page.getByRole('button', { name: '执行记录', exact: true }).click()
  await page.goBack()
  await expectLatest()
})

test('Manager composer sends with Enter and inserts a newline with Control+Enter', async ({ page }) => {
  const posts: string[] = []
  page.on('request', req => {
    if (req.method() === 'POST' && req.url().endsWith('/manager/chat/messages')) posts.push(req.postDataJSON().text)
  })
  await connect(page)
  const input = page.getByRole('textbox', { name: 'Manager 消息' })
  await input.fill('第一段第二段')
  await input.evaluate(el => (el as HTMLTextAreaElement).setSelectionRange(3, 3))
  await input.press('Control+Enter')
  await expect(input).toHaveValue('第一段\n第二段')
  expect(await input.evaluate(el => el.dispatchEvent(new KeyboardEvent('keydown', {
    key: 'Enter', bubbles: true, cancelable: true, isComposing: true,
  })))).toBe(true)
  await input.press('Enter')
  await expect(input).toHaveValue('')
  expect(posts).toEqual(['第一段\n第二段'])
})

test('a deferred Worker result opens its original Work from the original Web request', async ({ page, request }) => {
  const work = await request.post('/api/v1/work', { headers, data: { title: '核对两份清单' } })
  expect(work.ok(), await work.text()).toBeTruthy()
  const { id } = await work.json()
  const base = { state: 'answered', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' }
  const original = { ...base, id: 'MC_original', sequence: 1, text: '可以稍后核对清单的差异', reply: '已核对版本。',
    deferred_results: [{ work_id: id, run_id: 'R_comparison', summary: '第二份清单多一项。' }] }
  const wake = { ...base, id: 'MC_wake', sequence: 2, text: '星期一之后是哪天？', reply: '星期二。' }
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [original, wake] } }))
  await connect(page)
  const origin = page.getByRole('article', { name: original.text })
  await expect(origin.getByText('第二份清单多一项。')).toBeVisible()
  await expect(page.getByRole('article', { name: wake.text }).getByText('第二份清单多一项。')).toHaveCount(0)
  await origin.getByRole('button', { name: '查看原工作' }).click()
  await expect(page.getByRole('heading', { name: '核对两份清单', exact: true }).first()).toBeVisible()
})

test('project Manager results and full progress are reachable from the originating message', async ({ page, request }) => {
  const work = await request.post('/api/v1/work', { headers, data: { title: '核对样本范围' } })
  expect(work.ok(), await work.text()).toBeTruthy()
  const { id: workID, title } = await work.json()
  const other = await request.post('/api/v1/work', { headers, data: { title: '核对剩余样本' } })
  expect(other.ok(), await other.text()).toBeTruthy()
  const { id: otherID, title: otherTitle } = await other.json()
  const conclusion = '在同一取样范围内，当前 14 项通过，基线 11 项通过。'
  const preview = '已核对原委托范围和执行状态。'
  const summary = preview + '已登记原始样本、核对过程和证据来源。'.repeat(16) + '\n\n' + conclusion
  const update = await request.post('/api/v1/updates', { headers, data: {
    kind: 'finding', target_type: 'work', target_id: workID, summary,
  } })
  expect(update.ok(), await update.text()).toBeTruthy()
  const { id: updateID } = await update.json()
  const base = { state: 'answered', decision: 'domain_action', reply: '已接受执行请求', action: { name: 'create_run', status: 'completed' },
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:01Z' }
  const failed = { ...base, id: 'MC_first', sequence: 1, text: '核对样本项目', run_id: 'R_failed', run_status: 'failed',
    run_error: 'DSH 返回错误码 FIXTURE_ADAPTER_ERROR (exit 1)' }
  const success = { ...base, id: 'MC_second', sequence: 2, text: '核对另一组样本', run_id: 'R_done', run_status: 'finished',
    run_summary: '等待 Worker 返回。' }
  const result = { work_id: workID, work_title: title, run_id: 'R_followup', update_id: updateID, summary: preview + '…' }
  const workRefs = [{ kind: 'work', id: workID, label: title }, { kind: 'work', id: otherID, label: otherTitle }]
  // Two accepted requests can point to the same project Manager execution.
  const follow = { ...failed, id: 'MC_follow', sequence: 3, text: '请保持只读' }
  let returned = false
  await page.clock.install()
  await connect(page, '/#/overview')
  await page.route('**/api/v1/manager/chat?*', route => route.fulfill({ json: { items: [failed,
    returned ? { ...success, manager_followup: result, reply_refs: workRefs } : success, follow,
  ] } }))
  await page.goto('/#/manager')
  const first = page.getByRole('article', { name: failed.text }).getByRole('region', { name: '关联执行', exact: true })
  await expect(first.getByRole('alert')).toHaveText(failed.run_error)
  await expect(first.getByRole('button', { name: '查看执行' })).toBeVisible()
  const second = page.getByRole('article', { name: success.text })
  await expect(second.getByText(success.run_summary, { exact: true })).toBeVisible()
  await expect(second.getByRole('button', { name: '查看工作' })).toHaveCount(0)
  returned = true
  await page.clock.fastForward(5000)
  await expect(second.getByText(result.summary, { exact: true })).toBeVisible()
  await expect(second.getByText(success.run_summary, { exact: true })).toHaveCount(0)
  await expect(second.getByRole('button', { name: title, exact: true })).toHaveCount(0)
  const otherCard = second.getByRole('button', { name: otherTitle, exact: true })
  await otherCard.click()
  await expect(page).toHaveURL(new RegExp('/work/' + otherID + '$'))
  await page.goBack()
  await expect(page.getByRole('article', { name: follow.text }).getByText(result.summary, { exact: true })).toHaveCount(0)
  await expect(second.getByText(conclusion)).toHaveCount(0)
  await second.getByRole('button', { name: '查看进展记录' }).click()
  await expect(page.getByRole('dialog', { name: '进展详情' }).getByRole('heading', { name: new RegExp(conclusion) })).toBeVisible()
  await page.goBack()
  await second.getByRole('button', { name: '查看原工作', exact: true }).click()
  await expect(page).toHaveURL(new RegExp('/work/' + workID + '$'))
})

test('ordinary Web advice opens each verified original Work by name', async ({ page, request }) => {
  const titles = ['样本复核', '库存对照']
  const ids: string[] = []
  for (const title of titles) {
    const project = await request.post('/api/v1/missions', { headers, data: { kind: 'project', title: title + '组' } })
    expect(project.ok()).toBeTruthy()
    const work = await request.post('/api/v1/work', { headers, data: { title, mission_id: (await project.json()).id } })
    expect(work.ok()).toBeTruthy()
    ids.push((await work.json()).id)
  }
  await connect(page)
  const question = '这两张原卡先接哪张？' + ids.join('、')
  await page.getByRole('textbox', { name: 'Manager 消息' }).fill(question)
  await page.getByRole('button', { name: '发送消息', exact: true }).click()
  const turn = page.getByRole('article', { name: question, exact: true })
  await expect(turn.getByText('先复核样本，再对照库存。', { exact: true })).toBeVisible({ timeout: 15_000 })
  for (const title of titles) {
    await turn.getByRole('button', { name: title, exact: true }).click()
    await expect(page.getByRole('dialog', { name: '工作详情' }).getByRole('heading', { name: title, exact: true })).toBeVisible()
    await page.keyboard.press('Escape')
  }
  await page.reload()
  await expect(turn.getByRole('button', { name: titles[0], exact: true })).toHaveCount(1)
  await expect(turn.getByRole('button', { name: titles[1], exact: true })).toHaveCount(1)
  await expect(turn.getByText('W_0000000000000000')).toHaveCount(0)
})

test('named project reads span an inherited focus and respect an explicit project selection', async ({ page, request }) => {
  const seed = async (project: string, title: string) => {
    const created = await request.post('/api/v1/missions', { headers, data: { kind: 'project', title: project } })
    expect(created.ok()).toBeTruthy()
    const { id } = await created.json()
    const work = await request.post('/api/v1/work', { headers, data: { mission_id: id, title } })
    expect(work.ok()).toBeTruthy()
    return id
  }
  const first = '巡检清单 · 岛岸'
  const second = '巡检清单 · 林地'
  const a = await seed('青屿样本组', first)
  await seed('秋林样本组', second)
  const anchor = await request.post('/api/v1/manager/chat/messages', { headers, data: {
    request_id: 'sample-project-focus', text: '先看青屿样本组。', focus: { kind: 'project', id: a },
  } })
  expect(anchor.ok()).toBeTruthy()
  await connect(page)
  await expect(page.getByRole('article', { name: '先看青屿样本组。', exact: true }).getByText('收到这条测试消息。')).toBeVisible()
  const ask = async (question: string) => {
    await page.getByRole('textbox', { name: 'Manager 消息' }).fill(question)
    await page.getByRole('button', { name: '发送消息', exact: true }).click()
    const turn = page.getByRole('article', { name: question, exact: true })
    await expect(turn.getByText('已核对本轮可读的原卡。')).toBeVisible({ timeout: 15_000 })
    return turn
  }
  const question = '分别查看青屿样本组和秋林样本组的巡检清单，给我原卡入口。'
  const both = await ask(question)
  for (const title of [first, second]) {
    await both.getByRole('button', { name: title, exact: true }).click()
    await expect(page.getByRole('dialog', { name: '工作详情' }).getByRole('heading', { name: title, exact: true })).toBeVisible()
    await page.keyboard.press('Escape')
  }
  await page.getByRole('combobox', { name: '关联项目' }).selectOption(a)
  const selected = await ask(question + '沿用已选择的范围。')
  await expect(selected.getByRole('button', { name: first, exact: true })).toBeVisible()
  await expect(selected.getByRole('button', { name: second, exact: true })).toHaveCount(0)
})
