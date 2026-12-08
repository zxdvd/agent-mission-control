import { expect, test } from '@playwright/test'

const headers = { Authorization: 'Bearer browser-test-token' }

test.beforeEach(async ({ request }) => {
  expect(await (await request.get('/api/v1/feishu/status', { headers })).json()).toMatchObject({ enabled: false, bindings: 0 })
})

test('all work keeps creation order, reports a blocker or recorded progress, and opens the original card', async ({ page, request }) => {
  const create = async (title: string) => (await (await request.post('/api/v1/work', { headers, data: { title } })).json()).id as string
  const older = await create('样单分页 · 较早')
  const newer = await create('样单分页 · 较新')
  await request.post('/api/v1/updates', { headers, data: { target_type: 'work', target_id: newer, kind: 'progress', summary: '=== RUN   TestSampleExport\n--- PASS: TestSampleExport (0.01s)\n已回读样单。\nRun: R_0011223344556677' } })
  await request.patch('/api/v1/work/' + newer, { headers, data: { continuation_md: '核对跨月导出。' } })
  await request.post('/api/v1/updates', { headers, data: { target_type: 'work', target_id: older, kind: 'progress', summary: '样单已送审。' } })
  await request.patch('/api/v1/work/' + older, { headers, data: { health: 'blocked', health_reason: '等待样单复核', continuation_md: '继续准备其他材料' } })
  const details: string[] = []
  page.on('request', req => { if (/\/api\/v1\/work\/W_/.test(req.url())) details.push(req.url()) })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  await page.getByRole('button', { name: '全部工作', exact: true }).click()
  await page.getByRole('searchbox', { name: '搜索工作事项' }).fill('样单分页')
  await page.getByRole('button', { name: '提交搜索' }).click()
  await page.getByRole('button', { name: '开放', exact: true }).click()
  const rows = page.locator('.worklist').getByRole('button', { name: /样单分页/ })
  await expect(rows).toHaveCount(2)
  await expect(rows.nth(0)).toContainText('已回读样单')
  await expect(rows.nth(0)).toContainText('上次交接 · 核对跨月导出。')
  await expect(rows.nth(1)).toContainText(/等待样单复核.*样单已送审。.*上次交接 · 继续准备其他材料/)
  await expect(rows.nth(0)).not.toContainText('R_0011223344556677')
  expect(details).toEqual([])
  const first = await (await request.get('/api/v1/work?q=样单分页&limit=1', { headers })).json()
  expect(first.items[0].id).toBe(newer)
  const second = await (await request.get('/api/v1/work?q=样单分页&limit=1&cursor=' + encodeURIComponent(first.next_cursor), { headers })).json()
  expect(second.items[0].id).toBe(older)
  await rows.nth(1).click()
  await expect(page).toHaveURL(new RegExp('/work/work/' + older + '[?]'))
})

test('all work only displays distinct nonempty summary lines', async ({ page, request }) => {
  for (const [title, progress, next, blocker] of [
    ['摘要样例 · 交接重复', '等待样单回签。', '等待样单回签。', ''],
    ['摘要样例 · 阻塞重复', '等待样单回签。', '等待样单回签。', '等待样单回签。'],
    ['摘要样例 · 仅进展', '样单已归档。', '', ''],
    ['摘要样例 · 仅下一步', '', '抽查第二批。', ''],
    ['摘要样例 · 空', '', '', ''],
  ]) {
    const created = await request.post('/api/v1/work', { headers, data: { title, continuation_md: next,
      ...(blocker && { health: 'blocked', health_reason: blocker }) } })
    expect(created.ok()).toBeTruthy()
    if (progress) {
      const work = await created.json()
      const update = await request.post('/api/v1/updates', { headers, data: { target_type: 'work', target_id: work.id, kind: 'progress', summary: progress } })
      expect(update.ok()).toBeTruthy()
    }
  }
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/work?q=摘要样例')
  const row = (name: string) => page.getByRole('button', { name: new RegExp('摘要样例 · ' + name) })
  await expect(row('阻塞重复')).toContainText('受阻')
  await expect(row('交接重复').locator('.work-list-summary')).toHaveText(['等待样单回签。'])
  await expect(row('阻塞重复').locator('.work-list-summary')).toHaveText(['等待样单回签。'])
  await expect(row('仅进展').locator('.work-list-summary')).toHaveText(['样单已归档。'])
  await expect(row('仅下一步').locator('.work-list-summary')).toHaveText(['上次交接 · 抽查第二批。'])
  await expect(row('空')).toBeVisible()
  await expect(row('空').locator('.work-list-summary')).toHaveCount(0)
})

test('all results distinguishes a recorded staging deployment from a Work result and opens the evidence', async ({ page, request }) => {
  const work = await (await request.post('/api/v1/work', { headers, data: { title: '导出样单交付' } })).json()
  await request.post('/api/v1/updates', { headers, data: { target_type: 'work', target_id: work.id, kind: 'result', summary: '导出格式已核对。' } })
  const artifact = await (await request.post('/api/v1/artifacts', { headers, data: { work_id: work.id, title: '样单导出器', uri: 'https://example.invalid/releases/export' } })).json()
  const verify = await request.post('/api/v1/verifications', { headers, data: { kind: 'deployment', target_refs: [artifact.id], environment: 'staging',
    summary: '暂存环境发布回读', verdict: 'confirmed', evidence_refs: ['https://example.invalid/releases/sample'] } })
  expect(verify.ok(), await verify.text()).toBeTruthy()
  const record = await verify.json()
  const reads: string[] = []
  page.on('request', req => { if (/\/api\/v1\/(work|artifacts|verifications)\/[^/?]+/.test(req.url())) reads.push(req.url()) })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  await page.getByRole('button', { name: '全部成果', exact: true }).click()
  const released = page.getByRole('button', { name: /暂存环境发布回读/ }).first()
  const result = page.getByRole('button', { name: /导出格式已核对/ })
  await expect(result).toContainText('导出样单交付')
  await expect(result).not.toContainText('已确认部署')
  await expect(result).toContainText('部署未核实')
  await expect(released).toContainText('样单导出器')
  await expect(released).toContainText('staging')
  await expect(released).toContainText('已确认部署')
  await expect(result).not.toContainText(work.id)
  expect(reads).toEqual([])
  await page.setViewportSize({ width: 390, height: 844 })
  expect(await released.evaluate(el => el.getBoundingClientRect().right <= innerWidth)).toBeTruthy()
  await page.goto('/#/activity?tab=results&kind=verification.recorded&target=' + record.id)
  await expect(result).toHaveCount(0)
  await expect(released).toHaveCount(1)
  expect(reads).toEqual([])
  await released.click()
  await expect(page).toHaveURL(new RegExp('/activity/verification/' + record.id + '[?]tab=results'))
})
