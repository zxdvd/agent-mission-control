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
  await expect(page.getByRole('region', { name: '今天从哪里接着做' })).toBeVisible()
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
  await page.reload()
  await expect(row).toBeAttached()
  try {
    await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThan(3)
  } finally { release() }
  await expect(page.getByRole('region', { name: '建议安排后续验证' })).toBeVisible()
  expect(Math.abs(await offset() - before)).toBeLessThan(3)
})

test('mixed-link receipts keep both originals, distinguish patch sets and surface a failed check', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const response = await request.post('/api/v1/artifacts', { headers, data: {
    title: '导出时区', uri: 'https://review.example.invalid/c/demo/export/+/42',
  } })
  expect(response.ok()).toBeTruthy()
  const artifact = await response.json()
  const head = 'abc12345'.repeat(5)
  const evidence = '\n- head: ' + head + '\n- 证据: /fixture/reports/result.md\n- Run: R_0000000000000081'
  const upload = '**上传** CR 42 PS 3：修复已上传。' + evidence
  const accepted = '## 验收回执\n**验收** CR 42 PS 3：回归通过。\n范围：仅 Linux。Windows 回归超时。\n下一步：等待代码评审。' +
    '\n- 补丁：https://review.example.invalid/c/demo/export/+/42/3' + evidence
  const failed = '**复核** CR 42 PS 4：完成边界检查。' + evidence + '\n验收失败：跨日样例尚未通过。'
  const records = []
  for (const summary of [upload, accepted, failed]) {
    const saved = await request.post('/api/v1/updates', { headers, data: {
      target_type: 'artifact', target_id: artifact.id, kind: 'result', summary,
    } })
    expect(saved.ok()).toBeTruthy()
    records.unshift(await saved.json())
  }
  await page.route('**/api/v1/highlights?*', route => route.fulfill({ json: { items: records } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const results = page.getByRole('region', { name: '近期重要成果' })
  const patch = results.getByRole('group', { name: 'CR 42 · PS 3' })
  await expect(patch.getByRole('button')).toHaveCount(2)
  await expect(patch).toContainText('修复已上传')
  await expect(patch).toContainText('等待代码评审')
  await expect(patch).toContainText('仅 Linux')
  await expect(patch).toContainText('Windows 回归超时')
  await expect(patch).not.toContainText('PS 4')
  await expect(results).toContainText('验收失败：跨日样例尚未通过。')
  await expect(results).not.toContainText(head)
  await expect(results).not.toContainText('/fixture/')
  await expect(results).not.toContainText('**')
  for (const [label, original] of [['修复已上传', upload], ['回归通过', accepted], ['完成边界检查', failed]]) {
    await results.getByRole('button', { name: new RegExp(label) }).press('Enter')
    await expect(page.getByRole('dialog').getByRole('heading', { name: original })).toBeVisible()
    await page.keyboard.press('Escape')
  }

  // The same Work can reference multiple repositories, and a Work ID cannot disambiguate a bare CR number.
  await page.route('**/api/v1/highlights?*', route => route.fulfill({ json: {
    items: records.map(row => ({ ...row, target_type: 'work', target_id: 'W_sample' })),
  } }))
  await page.reload()
  await expect(results.getByRole('button', { name: /修复已上传/ })).toBeVisible()
  await expect(results.getByRole('group')).toHaveCount(0)
})

test('a keyboard answer from the overview reaches the original decision and Work', async ({ page, request }) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const work = await (await request.post('/api/v1/work', { headers, data: { title: '核对跨日导出' } })).json()
  const question = await (await request.post('/api/v1/attentions', { headers, data: {
    target_type: 'work', target_id: work.id, question: '是否加测跨日边界？',
  } })).json()
  await page.setViewportSize({ width: 390, height: 800 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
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
  await dialog.getByRole('textbox', { name: '补充指令' }).fill('核对夏令时切换样例')
  await expect(dialog.getByRole('textbox', { name: '补充指令' })).toHaveValue('核对夏令时切换样例')
})

test('completed Work shows its recorded outcome and the question count respects the loaded page', async ({ page }) => {
  await page.route('**/api/v1/highlights?*', route => route.fulfill({ json: { items: [{
    id: 'completed-1', kind: 'work.completed', target_id: 'W_sample', summary: '导出核对 moved from open to done',
    completion_note: '已修复跨日导出缺列。', actor: 'sample',
  }] } }))
  await page.route('**/api/v1/overview/desk', route => route.fulfill({ json: {
    attention_count: 0, counts: {}, resume: [], focus: [], focus_count: 0, operations: {},
  } }))
  await page.route('**/api/v1/attentions?*', route => route.fulfill({ json: {
    items: Array.from({ length: 4 }, (_, i) => ({ id: 'AT_' + i, question: '合成问题 ' + i })), next_cursor: 'more',
  } }))
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  await expect(page.getByRole('region', { name: '近期重要成果' })).toContainText('已修复跨日导出缺列。')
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

test('a long result stays compact on the overview and opens the full result on its Work', async ({ page, request }) => {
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
  const tile = page.getByRole('region', { name: '近期重要成果' }).getByRole('button', { name: new RegExp(conclusion) }).first()
  await expect(tile).toBeVisible()
  expect((await tile.boundingBox())!.height).toBeLessThanOrEqual(96)
  await expect(tile).not.toContainText(notes[notes.length - 1])
  await tile.click()
  await expect(page).toHaveURL(new RegExp('/overview/work/' + work.id + '$'))
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await detail.getByRole('button', { name: '动态与运行' }).click()
  await expect(detail.getByRole('button', { name: new RegExp(conclusion) })).toHaveText(summary)
})
