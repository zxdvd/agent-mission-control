import { expect, test } from '@playwright/test'

test('reading the same Work survives a late suggestion after reloading the overview', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  const items = Array.from({ length: 24 }, (_, i) => ({
    id: 'W_sample_' + i, title: '回归核对 ' + i, state: 'running', reason: 'run', band: 'running',
  }))
  const counts = { current: items.length, running: items.length }
  await page.route('**/api/v1/overview/desk*', route => route.fulfill({ json:
    new URL(route.request().url()).searchParams.has('state') ? { items, counts, order_version: '1' } :
      { resume: items.slice(0, 3), focus: [], focus_count: 0, attention_count: 0, operations: {}, counts },
  }))
  await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: { items: [] } }))
  const reviewURL = '**/api/v1/overview/proactive-review'
  await page.route(reviewURL, route => route.fulfill({ json: { items: [] } }))
  await page.goto('/#/overview')
  const list = page.getByRole('region', { name: '当前工作列表' })
  const row = list.getByRole('button', { name: /回归核对 18/ })
  await expect(row).toBeAttached()
  await expect(page.getByRole('heading', { name: '当前工作', exact: true })).toBeVisible()
  await list.evaluate(el => { el.scrollTop = 900 })
  const offset = () => row.evaluate(el => el.getBoundingClientRect().top)
  const before = await offset()
  await expect.poll(() => page.evaluate(() => history.state?.overviewWorkPosition?.id)).toBeTruthy()

  let release!: () => void
  const held = new Promise<void>(resolve => { release = resolve })
  await page.route(reviewURL, async route => {
    await held
    await route.fulfill({ json: { items: [{ kind: 'gitlab_merge_wait_satisfied', id: 'suggestion', work_id: items[0].id,
      work_title: items[0].title, reason: '合入后核对回归', evidence_url: 'https://example.invalid/mr/42', merged_at: '2026-12-03T08:00:00Z' }] } })
  })
  await page.route('**/api/v1/delivery/summary', async route => {
    await held
    const coverage = { state: 'confirmed', confirmed_zero: false }
    await route.fulfill({ json: {
      mine: { counts: { ready: 0 }, coverage }, review: { counts: { open: 2 }, coverage }, all: { counts: {}, coverage },
    } })
  })
  await page.reload()
  await expect(row).toBeAttached()
  try {
    await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThan(3)
  } finally { release() }
  await expect(page.getByRole('region', { name: '建议安排后续验证' })).toBeVisible()
  await expect(page.getByRole('region', { name: '需要你处理' }).getByRole('button', { name: /2 指派给我评审/ })).toBeVisible()
  expect(Math.abs(await offset() - before)).toBeLessThan(3)
})

test('a keyboard answer from the overview reaches the original decision and Work', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const other = await (await request.post('/api/v1/work', { headers, data: { title: '核对预览样本' } })).json()
  const otherQuestion = await (await request.post('/api/v1/attentions', { headers, data: {
    target_type: 'work', target_id: other.id, question: '要保留哪些预览样本？',
  } })).json()
  const work = await (await request.post('/api/v1/work', { headers, data: { title: '核对跨日导出' } })).json()
  const question = await (await request.post('/api/v1/attentions', { headers, data: {
    target_type: 'work', target_id: work.id, question: '是否加测跨日边界？' + '📄'.repeat(245),
  } })).json()
  await page.setViewportSize({ width: 390, height: 800 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const workRow = page.getByRole('region', { name: '当前工作列表' }).getByRole('button', { name: new RegExp(work.title) })
  const otherRow = page.getByRole('region', { name: '当前工作列表' }).getByRole('button', { name: new RegExp(other.title) })
  await expect(workRow).toContainText('待你决定')
  await expect(page.getByRole('region', { name: '需要你处理' })).toContainText(question.question)
  await expect(workRow).not.toContainText('是否加测跨日边界？')
  await expect(otherRow).toContainText(otherQuestion.question)
  await page.getByRole('button', { name: '展开待回答问题及操作' }).click()
  await expect(page.getByRole('button', { name: otherQuestion.question + '，查看详情' })).toBeVisible()
  await expect(otherRow).not.toContainText(otherQuestion.question)
  await page.getByRole('button', { name: '收起待回答问题及操作' }).click()
  await expect(otherRow).toContainText(otherQuestion.question)
  await page.getByRole('button', { name: question.question + '，查看详情' }).press('Enter')
  const dialog = page.getByRole('dialog')
  await expect(page).toHaveURL(new RegExp('/overview/attention/' + question.id))
  await dialog.getByLabel('你的回复').fill('加测跨日边界。')
  await dialog.getByRole('button', { name: '记录回复' }).press('Enter')
  await expect(dialog.getByText('加测跨日边界。', { exact: true })).toBeVisible()
  await dialog.getByRole('button', { name: '查看原工作' }).press('Enter')
  await expect(page).toHaveURL(new RegExp('/overview/work/' + work.id))
  await page.reload()
  await expect(dialog.getByRole('heading', { name: work.title })).toBeVisible()
  await expect(dialog.getByRole('textbox', { name: '补充指令' })).toBeInViewport()
  await expect(page).toHaveURL(new RegExp('/overview/work/' + work.id))
})

test('the question count respects the loaded page', async ({ page }) => {
  await page.route('**/api/v1/overview/desk', route => route.fulfill({ json: {
    attention_count: 0, counts: {}, resume: [], focus: [], focus_count: 0, operations: {},
  } }))
  await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: {
    items: Array.from({ length: 4 }, (_, i) => ({ id: 'AT_' + i, question: '合成问题 ' + i })), next_cursor: 'more',
  } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  await expect(page.getByRole('button', { name: '全部成果', exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: '展开待回答问题及操作' })).toContainText('≥ 4')
})

test('the unarranged Work tab uses the candidate list and preserves the broader operational bookmark', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const prefix = '筛选回归样本'
  const available = prefix + '待分工'
  const arranged = prefix + '待发布'
  for (const [title, continuation_md] of [[available, ''], [arranged, '评审后发布']]) {
    const response = await request.post('/api/v1/work', { headers, data: { title, continuation_md } })
    expect(response.ok()).toBeTruthy()
  }
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  const list = page.getByRole('main')
  await page.goto('/#/work?q=' + encodeURIComponent(prefix))
  await list.getByRole('button', { name: '待安排', exact: true }).click()
  await expect(list.getByText(available, { exact: true })).toBeVisible()
  await expect(list.getByText(arranged, { exact: true })).toHaveCount(0)
  await expect(page).toHaveURL(/unarranged=true/)
  await page.reload()
  await expect(list.getByRole('button', { name: '待安排', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(list.getByText(available, { exact: true })).toBeVisible()
  await list.getByRole('button', { name: '全部', exact: true }).click()
  await expect(list.getByText(arranged, { exact: true })).toBeVisible()
  await page.goto('/#/work?operational=other&q=' + encodeURIComponent(prefix))
  await expect(list.getByText(arranged, { exact: true })).toBeVisible()
})

test('the overview links to results and the original Work retains the full receipt', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const title = '导出回读复核'
  const conclusion = '已修复导出文件的空行，回读核对通过。'
  const notes = Array.from({ length: 48 }, (_, i) => `probe_${i} returned protocol.frame.ack for sample_${i}`)
  const summary = [conclusion, ...notes].join('\n')
  expect(await (await request.get('/api/v1/feishu/status', { headers })).json()).toMatchObject({ enabled: false, bindings: 0 })
  const response = await request.post('/api/v1/work', { headers, data: { title } })
  expect(response.ok()).toBeTruthy()
  const work = await response.json()
  expect((await request.post('/api/v1/updates', { headers, data: { target_type: 'work', target_id: work.id, kind: 'result', summary } })).ok()).toBeTruthy()
  expect((await request.patch('/api/v1/work/' + work.id, { headers, data: { status: 'done' } })).ok()).toBeTruthy()

  await page.setViewportSize({ width: 1432, height: 767 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const preview = page.getByRole('region', { name: '最近成果' })
  await expect(preview.getByText(conclusion, { exact: true })).toBeVisible()
  await expect(preview).not.toContainText(notes[0])
  await page.getByRole('button', { name: '全部成果', exact: true }).click()
  await page.getByRole('button', { name: new RegExp(conclusion) }).click()
  await expect(page).toHaveURL(new RegExp('/activity/work/' + work.id))
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await detail.getByRole('button', { name: '动态与运行' }).click()
  await expect(detail.getByRole('button', { name: new RegExp(conclusion) })).toHaveText(summary)
})

test('ordinary Work shows its progress and handoff without claiming external execution', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  expect(await (await request.get('/api/v1/feishu/status', { headers })).json()).toMatchObject({ enabled: false, bindings: 0 })
  const post = async (path: string, data: object) => {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const external = await post('work', { title: '外部核对样单' })
  await post('updates', { target_type: 'work', target_id: external.id, actor: 'Codex', kind: 'execution_waiting', summary: '样单已对齐，下一步等同行评审。' })
  await post('updates', { target_type: 'work', target_id: external.id, kind: 'progress', summary: '另存普通备注。' })
  const handoff = await post('work', { title: '普通样单交接', continuation_md: '下次核对边界' })
  await post('updates', { target_type: 'work', target_id: handoff.id, kind: 'progress', summary: '样单回读通过。' })
  const saved = await post('work', { title: '刚保存的样单' })
  await post('attentions', { question: '确认样单范围？' })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const question = page.getByRole('button', { name: '确认样单范围？，查看详情' })
  await expect(question).toBeVisible()
  await expect(page.getByRole('region', { name: '需要你处理' })).toContainText('确认样单范围')
  await expect(page.getByText(saved.title, { exact: true })).toHaveCount(0)
  await page.getByRole('button', { name: /^其他 / }).click()
  const row = page.getByRole('button', { name: /普通样单交接/ })
  await expect(row).not.toContainText('外部')
  await expect(row).not.toContainText('执行中')
  await expect(row).toContainText('样单回读通过')
  await expect(row).toContainText('下次核对边界')
  await expect(page.getByRole('button', { name: /刚保存的样单/ })).toContainText('PMC 未登记启动')
  await page.goto('/#/overview')
  const reported = page.getByRole('button', { name: /外部核对样单/ })
  await expect(reported).toContainText('外部执行方 Codex 上报 · 等待中')
  await expect(reported).toContainText('下一步等同行评审')
  await reported.click()
  await expect(page.locator('.planning-detail').getByRole('button', { name: /外部执行方 Codex 上报 · 等待中/ })).toBeVisible()
})

test('an empty overview keeps both list entries close and omits empty work and plan sections', async ({ page }) => {
  const counts = { current: 0, all: 0 }
  await page.route('**/api/v1/overview/desk*', route => route.fulfill({ json: { items: [], counts, saved: [], focus: [], resume: [], operations: {} } }))
  await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: { items: [] } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.setViewportSize({ width: 1432, height: 767 })
  await page.goto('/#/overview')
  await expect(page.getByText('暂无当前工作')).toBeVisible()
  await expect(page.getByRole('heading', { name: '需要你处理', exact: true })).toBeHidden()
  await expect(page.getByRole('heading', { name: '本周已承诺条目' })).toHaveCount(0)
  const work = page.getByRole('button', { name: '全部工作', exact: true })
  const results = page.getByRole('button', { name: '全部成果', exact: true })
  expect((await results.boundingBox())!.y - (await work.boundingBox())!.y).toBeLessThan(100)
  expect((await results.boundingBox())!.y).toBeLessThan(500)
})

test('a recorded external finish and a historical external running record have distinct receipts', async ({ page }) => {
  const saved = ['finished', 'running'].map(last_run => ({
    id: 'W_' + last_run, title: '合成回执 ' + last_run, continuation: '核对样单', reason: 'unarranged', state: 'other', foreign_run: true, last_run,
  }))
  await page.route('**/api/v1/overview/desk*', route => route.fulfill({ json: {
    items: new URL(route.request().url()).searchParams.get('state') === 'other' ? saved : [], saved, counts: { current: 0, other: 2 }, focus: [], resume: [], operations: {},
  } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview?homeWork=other')
  await expect(page.getByRole('button', { name: /合成回执 finished/ })).toContainText('外部上轮已记录结束')
  const historical = page.getByRole('button', { name: /合成回执 running/ })
  await expect(historical).toContainText('外部状态未核实')
  await expect(historical).not.toContainText('执行中')
})

for (const running of [false, true]) {
  test('overview previews at desktop width with ' + (running ? 'one running Work' : 'zero current Work'), async ({ page }, testInfo) => {
    await page.setViewportSize({ width: 1996, height: 960 })
    await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
    const counts = { current: running ? 2 : 0, running: Number(running), waiting: running ? 4 : 3, reconcile: 1, other: 35, no_followup: 2 }
    const saved = ['整理导出示例', '记录下月归档需求', '保存字段命名讨论'].map((title, i) => ({
      title, id: 'W_saved' + i, reason: 'unarranged', state: 'other',
    }))
    const waiting = ['等待样表回签', '等待译文复核', '等待下次校对'].map((title, i) => ({
      title, id: 'W_wait' + i, reason: 'parked', state: 'waiting',
      blocked_reason: i === 1 ? '等独立复核组回签译文。' : '',
    }))
    const scheduled = { title: '已安排的回看', id: 'W_scheduled', reason: 'schedule', state: 'waiting', band: 'scheduled' }
    const current = running ? [{ title: '核对新版导出格式', id: 'W_current', reason: 'run', state: 'running', band: 'running' }, scheduled] : []
    await page.route('**/api/v1/overview/desk*', route => {
      const q = new URL(route.request().url()).searchParams
      const offset = Number(q.get('offset'))
      const waits = running ? [scheduled, ...waiting] : waiting
      return route.fulfill({ json: { items: q.get('state') === 'waiting' ? waits.slice(offset, offset + Number(q.get('limit'))) : current,
        counts, order_version: '1', saved, resume: [], focus: [], focus_count: 0, attention_count: 0, operations: {} } })
    })
    await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: { items: [] } }))
    await page.route('**/api/v1/overview/proactive-review', route => route.fulfill({ json: { items: [] } }))
    const scope = { counts: { ready: 7, open: 4 }, coverage: { state: 'confirmed' } }
    await page.route('**/api/v1/delivery/summary', route => route.fulfill({ json: { mine: scope, review: scope, all: scope } }))
    await page.route('**/api/v1/delivery?*', route => {
      const q = new URL(route.request().url()).searchParams
      const review = q.get('audience') === 'review' && q.get('view') === 'open'
      const ready = q.get('audience') === 'mine' && q.get('view') === 'ready'
      const titles = review ? ['核对导出字段顺序', '审阅账单日期说明'] : ready ? ['修复跨月汇总', '补齐空表导出'] : []
      return route.fulfill({ json: { items: titles.map((title, i) => ({
        title, id: 'A_' + (review ? 'review' : 'merge') + i, kind: 'gitlab_mr', uri: 'https://example.invalid/demo/-/merge_requests/' + (i + 1), delivery: { freshness: 'fresh' },
      })) } })
    })
    await page.route('**/api/v1/activity?*', route => {
      const q = new URL(route.request().url()).searchParams
      return route.fulfill({ json: { items: q.get('category') === 'results' && q.get('view') === 'result_summary' ? [
        { id: 1, kind: 'update.result', object_id: 'W_result', result: { title: '跨日导出回读' },
          summary: '跨日样本全部通过。\nR_0123456789abcdef', created_at: '2026-12-07T08:00:00Z' },
      ] : [] } })
    })
    await page.goto('/#/overview')
    const main = page.getByRole('main')
    await expect(main.getByRole('button', { name: /指派给我评审/ }).first()).toContainText('4')
    await expect(main.getByText('整理导出示例', { exact: true })).toHaveCount(0)
    const work = main.getByRole('region', { name: '当前工作列表' })
    if (running) {
      const active = work.getByRole('button', { name: /核对新版导出格式/ })
      await expect(active).toBeInViewport({ ratio: 1 })
      expect((await active.boundingBox())!.y).toBeLessThan(480)
      await expect(main.getByText('已安排的回看', { exact: true })).toHaveCount(1)
    } else {
      await expect(work.getByText('暂无当前工作')).toBeVisible()
    }
    await expect(main.getByText('核对导出字段顺序', { exact: true })).toBeInViewport({ ratio: 1 })
    await expect(main.getByText('修复跨月汇总', { exact: true })).toBeInViewport({ ratio: 1 })
    await expect(main.getByText('跨日样本全部通过。', { exact: true })).toBeInViewport({ ratio: 1 })
    await expect(main.getByText('等待样表回签', { exact: true })).toBeInViewport({ ratio: 1 })
    await expect(main.getByRole('button', { name: /等待样表回签/ })).toContainText('具体等待条件未记录')
    await expect(main.getByRole('button', { name: /等待译文复核/ })).toContainText('等独立复核组回签译文。')
    await expect(main.getByText('等待下次校对', { exact: true })).toHaveCount(0)
    if (!running) await expect(work.getByRole('button')).toHaveCount(0)
    await expect(main).not.toContainText('R_0123456789abcdef')
    const screenshot = testInfo.outputPath('overview.png')
    await page.screenshot({ path: screenshot })
    await testInfo.attach('overview', { path: screenshot, contentType: 'image/png' })
    await main.getByText('核对导出字段顺序', { exact: true }).click()
    await expect(page).toHaveURL(/overview\/artifact\/A_review0$/)
  })
}

test('the waiting preview shows the recorded review time and external condition', async ({ page }) => {
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  const running = Array.from({ length: 24 }, (_, i) => ({
    id: 'W_run' + i, title: '正在核对样本 ' + i, state: 'running', reason: 'run', band: 'running',
  }))
  const schedule = { id: 'W_review', title: '复查已约定的样本', state: 'waiting', reason: 'schedule', band: 'scheduled', next_due_at: '2026-12-11T17:30:00Z' }
  const external = {
    id: 'W_external', title: '跟进原评审', state: 'waiting', reason: 'external', band: 'scheduled',
    execution_report: { kind: 'execution_waiting', actor: '原执行方', summary: '等维护组核对新修订后回执。' },
  }
  const counts = { current: 26, running: 24, waiting: 2 }
  await page.route('**/api/v1/overview/desk*', route => {
    const params = new URL(route.request().url()).searchParams
    const items = params.get('state') === 'waiting' || params.get('offset') === '24' ? [schedule, external] : running
    return route.fulfill({ json: { items, next_offset: items === running ? 24 : undefined, counts,
      order_version: '1', resume: [], focus: [], focus_count: 0, attention_count: 0, operations: {} } })
  })
  await page.goto('/#/overview')
  const preview = page.getByRole('region', { name: '等待中的工作' })
  await expect(preview.getByRole('button', { name: /复查已约定的样本/ })).toContainText(/\d+.*计划接续/)
  await expect(preview.getByRole('button', { name: /跟进原评审/ })).toContainText(external.execution_report.summary)
  await expect(preview).not.toContainText('需要你')
})

test('the overview shows the original project owner and only recorded wait conditions', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const project = await (await request.post('/api/v1/missions', { headers, data: { kind: 'project', title: '独立样表核验项目' } })).json()
  const owner = { project_id: project.id, project_title: project.title, phase: 'waiting', waiting_on: 'review',
    next_review_at: '2026-12-11T17:30:00Z', condition: '收到当前批次的独立核验记录。' }
  await page.route('**/api/v1/overview/desk*', route => route.fulfill({ json: {
    items: [], counts: { current: 0 }, resume: [], focus: [], focus_count: 0, attention_count: 0, operations: {},
    project_owners: [owner, { ...owner, project_id: 'M_other', project_title: '其他样本项目', phase: 'recorded',
      waiting_on: undefined, next_review_at: undefined, condition: undefined }],
  } }))
  await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: { items: [] } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const owners = page.getByRole('region', { name: '项目负责人' })
  const waiting = owners.getByRole('button', { name: new RegExp(project.title) })
  await expect(waiting).toContainText('原负责人已登记复查')
  await expect(waiting).toContainText(owner.condition)
  await expect(owners.getByRole('button', { name: /其他样本项目/ })).toContainText('本轮已结束，后续未核实')
  await expect(page.getByRole('region', { name: '需要你处理' })).toBeHidden()
  await waiting.click()
  await expect(page.getByRole('dialog')).toContainText(project.title)
  await expect(page).toHaveURL(new RegExp('/overview/mission/' + project.id + '$'))
})

test('assigned reviews and recorded artifact conclusions have distinct places on the overview', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  async function post(path: string, data: object) {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const reviewed = await post('artifacts', { uri: 'https://example.invalid/demo/-/merge_requests/321', title: '复核样表导入' })
  const ready = await post('artifacts', { uri: 'https://example.invalid/demo/-/merge_requests/322', title: '保留空列' })
  const checked = await post('artifacts', { uri: 'https://example.invalid/demo/-/merge_requests/323', title: '跨页导入' })
  const deployed = await post('artifacts', { uri: 'https://example.invalid/demo/-/merge_requests/324', title: '核对导入版本' })
  const deploymentFact = await post('updates', { target_type: 'artifact', target_id: deployed.id, kind: 'fact', summary: '预发布实际版本已对齐构建清单。' })
  const externalFact = await post('updates', { target_type: 'artifact', target_id: checked.id, kind: 'fact', summary: '外部执行者已提交跨页复测回执。' })
  const result = '发布负责人核对预发布两端版本均已更新，无需操作。'
  const conclusion = '外部执行者实测跨页样本没有遗漏，无需操作。'
  await post('updates', { target_type: 'artifact', target_id: deployed.id, kind: 'result', summary: result, evidence_refs: [deploymentFact.id] })
  for (const summary of ['首页样本通过。', '末页样本通过。']) {
    await post('updates', { target_type: 'artifact', target_id: checked.id, kind: 'finding', summary })
  }
  await post('updates', { target_type: 'artifact', target_id: checked.id, kind: 'progress', summary: '已开始整理交接材料。' })
  const coverage = { state: 'confirmed', confirmed_zero: true }
  await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: { items: [] } }))
  let assignedCount = 3
  await page.route('**/api/v1/delivery/summary', route => route.fulfill({ json: {
    mine: { counts: { ready: 1 }, coverage }, review: { counts: { open: assignedCount }, coverage }, all: { counts: {}, coverage },
  } }))
  await page.route('**/api/v1/delivery?*', route => {
    const mine = new URL(route.request().url()).searchParams.get('audience') === 'mine'
    return route.fulfill({ json: { items: mine ? [{ ...ready, delivery: { merge: 'open', mergeability: 'eligible',
      freshness: 'fresh', verification: 'failed', review_steps: ['ready'] } }] : [reviewed], coverage } })
  })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const needsYou = page.getByRole('region', { name: '需要你处理', exact: true })
  await expect(needsYou.getByRole('button', { name: /3 指派给我评审/ })).toBeVisible()
  await expect(needsYou.getByRole('button', { name: reviewed.title })).toBeVisible()
  await expect(needsYou).not.toContainText(ready.title)
  await expect(page.getByText('合入前仍需核对评审意见')).toBeVisible()
  await expect(page.getByRole('button', { name: new RegExp(ready.title) })).toContainText('有未解决发现')
  const results = page.getByRole('region', { name: '最近成果' })
  await expect(results.getByText('末页样本通过。', { exact: true })).toBeVisible()
  await expect(results.getByText('首页样本通过。', { exact: true })).toHaveCount(0)
  await expect(results.getByText(result, { exact: true })).toBeVisible()
  const milestone = await post('updates', { target_type: 'artifact', target_id: checked.id, kind: 'highlight', actor: 'PMC',
    summary: conclusion, evidence_refs: [externalFact.id] })
  expect(milestone.evidence_refs).toEqual([externalFact.id])
  await page.reload()
  await expect(results.getByRole('button')).toHaveCount(3) // two original records and the full results list
  await expect(results).not.toContainText('已开始整理交接材料')
  await expect(results).not.toContainText(externalFact.summary)
  for (const [artifact, summary, fact] of [[deployed, result, deploymentFact], [checked, conclusion, externalFact]] as const) {
    await results.getByRole('button', { name: new RegExp(summary) }).click()
    const drawer = page.getByRole('dialog', { name: '产物详情' })
    await expect(drawer.getByRole('tab', { name: '相关动态' })).toHaveAttribute('aria-selected', 'true')
    await expect(drawer.getByText(summary, { exact: true })).toBeVisible()
    await expect(drawer.getByText(fact.summary, { exact: true })).toBeVisible()
    await expect(drawer.getByRole('link', { name: '打开外部引用' }).first()).toHaveAttribute('href', artifact.uri)
    await drawer.getByRole('button', { name: '关闭详情' }).click()
  }
  assignedCount = 0
  await page.goto('/#/overview')
  await page.reload()
  await expect(results.getByText(conclusion, { exact: true })).toBeVisible()
  await expect(page.getByRole('button', { name: /0 指派给我评审/ })).toBeVisible()
  await expect(needsYou).toHaveCount(0)
})

test('waiting Work explains its condition without inventing an owner or an arrangement', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  async function create(path: string, data: object) {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const condition = '等待有读取权限的执行方核对环境记录。'
  const background = '上一轮只比较了缓存样本。'.repeat(20)
  const continuation = background + ' Run R_0123456789abcdef'
  const parked = await create('work', { title: '暂搁的环境核对', continuation_md: continuation })
  await create('updates', { target_type: 'work', target_id: parked.id, kind: 'progress', summary: continuation })
  await create('updates', { target_type: 'work', target_id: parked.id, kind: 'execution_waiting', actor: '独立核对组', summary: condition })
  const unknown = await create('work', { title: '等待代表样本的核对', continuation_md: '旧交接：先前样本不足。'.repeat(20) })
  const environment = await create('work', { title: '历史环境核对', continuation_md: '原交接提到有权限的同事可核对样本。'.repeat(15) })
  const decision = await create('work', { title: '需要确认的样单核对' })
  const question = await create('attentions', { target_type: 'work', target_id: decision.id, question: '要核对哪个样单？' })
  const external = await create('work', { title: '等待产物回执的样单核对' })
  const artifact = await create('artifacts', {
    title: '样单审核回执', uri: 'https://example.invalid/sample-review',
    management_mode: 'managed', primary_followup_kind: 'work', primary_followup_ref: external.id,
  })

  // Use real Work records and Attention, with the desk and detail classifiers set
  // to the parked shape for these cards. The browser fixture has no runtime.
  const samples = [parked, environment, unknown]
  const rows: Record<string, unknown>[] = []
  for (const work of samples) {
    const response = await request.get('/api/v1/work/' + work.id, { headers })
    const detail = await response.json()
    rows.push({ id: work.id, title: work.title, state: 'waiting', reason: 'parked', continuation: work.continuation_md,
      execution_report: detail.progress.execution_report })
    await page.route('**/api/v1/work/' + work.id, route => route.fulfill({
      json: { ...detail, operational: 'waiting', operational_reason: 'parked' },
    }))
  }
  const response = await request.get('/api/v1/overview/desk?state=waiting', { headers })
  const waiting = await response.json()
  await page.route('**/api/v1/overview/desk?*', route => {
    if (new URL(route.request().url()).searchParams.get('state') !== 'waiting') return route.continue()
    return route.fulfill({ json: { ...waiting, items: [...waiting.items, ...rows] } })
  })
  await page.setViewportSize({ width: 390, height: 800 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  await page.getByRole('button', { name: /^等待 / }).click()
  const list = page.getByRole('region', { name: '当前工作列表' })
  const row = list.getByRole('button', { name: new RegExp(parked.title) })
  await expect(row).toContainText('暂无待你答复的问题')
  await expect(row).toContainText(condition)
  await expect(row).not.toContainText('上一轮只比较了缓存样本')
  await row.click()
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByRole('heading', { name: '暂搁', exact: true })).toBeInViewport()
  await expect(detail.getByText(condition, { exact: true })).toBeInViewport()
  await expect(detail.getByText(condition, { exact: true })).toHaveCount(1)
  await expect(detail).toContainText('暂无待你答复的问题')
  await expect(detail).not.toContainText(/需要我处理|计划接续|R_0123456789abcdef/)
  await page.getByRole('button', { name: '关闭详情' }).click()
  const environmentRow = list.getByRole('button', { name: new RegExp(environment.title) })
  await expect(environmentRow).toContainText('具体等待条件未记录')
  await expect(environmentRow).not.toContainText('有权限的同事')
  await environmentRow.click()
  await expect(detail.getByText('具体等待条件未记录', { exact: true })).toBeInViewport()
  await page.getByRole('button', { name: '关闭详情' }).click()
  const sampleRow = list.getByRole('button', { name: new RegExp(unknown.title) })
  await expect(sampleRow).toContainText('具体等待条件未记录')
  await expect(sampleRow).not.toContainText('旧交接')
  await sampleRow.click()
  await expect(detail.getByText('具体等待条件未记录', { exact: true })).toBeInViewport()
  await expect(detail).not.toContainText('旧交接')
  await detail.getByRole('button', { name: '动态与运行' }).click()
  await expect(detail.getByText(unknown.continuation_md, { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '关闭详情' }).click()
  const managedRow = list.getByRole('button', { name: new RegExp(external.title) })
  await expect(managedRow).toContainText('有纳管产物')
  await expect(managedRow).toContainText('具体等待条件未记录')
  await expect(managedRow).not.toContainText(/外部事件|事件接续/)
  await managedRow.click()
  await expect(detail.getByRole('heading', { name: '有纳管产物' })).toBeInViewport()
  await expect(detail.getByRole('button', { name: artifact.title + ' · 纳管产物' })).toBeVisible()
  await expect(detail.getByText('接续条件未记录', { exact: true })).toBeVisible()
  await expect(detail).not.toContainText(/需要我处理|事件接续/)
  await page.getByRole('button', { name: '关闭详情' }).click()
  await list.getByRole('button', { name: new RegExp(decision.title) }).click()
  await expect(detail.getByRole('heading', { name: '需要我处理' })).toBeInViewport()
  await detail.getByRole('button', { name: question.question }).click()
  await expect(page.getByLabel('你的回复')).toBeVisible()
})
