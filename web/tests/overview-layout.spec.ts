import { expect, test } from '@playwright/test'

test('overview separates adjacent work and keeps the list available beside the desktop detail', async ({ page, request }, info) => {
  const headers = { Authorization: 'Bearer browser-test-token' }
  const post = async (path: string, data: object) => {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  expect(await (await request.get('/api/v1/feishu/status', { headers })).json()).toMatchObject({ enabled: false, bindings: 0 })
  const works = []
  for (const [title, progress, next] of [
    ['复核跨日导出的日期边界', '首批样单已回读，日期与原记录一致。', '用跨月样单再核对一次。'],
    ['整理移动端验收记录', '窄屏导航已核对，返回时保留阅读位置。', '补齐最后两张验收截图。'],
    ['核对预发布环境的交付', '修订已合入，预发布样例回读通过。', '核对正式环境发布回执。'],
  ]) {
    const work = await post('work', { title, continuation_md: next })
    await post('updates', { target_type: 'work', target_id: work.id, kind: 'progress', summary: progress })
    expect((await request.patch('/api/v1/work/' + work.id, { headers, data: { start_work: true } })).ok()).toBeTruthy()
    works.push(work)
  }
  await post('artifacts', { title: '预发布样单回执', uri: 'https://example.invalid/evidence/sample', work_id: works[2].id })
  await post('work', { title: '校对下批交付清单' })
  await post('attentions', { question: '本次发布是否包含跨月样单？' })
  await page.setViewportSize({ width: 1440, height: 950 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const row = (index: number) => page.getByRole('button', { name: new RegExp(works[index].title) })
  // The shared browser database can already contain several pages of decisions.
  const stream = page.getByRole('region', { name: '当前工作列表' })
  await expect(stream.locator('button[data-work-id]').first()).toBeVisible()
  await expect.poll(async () => {
    if (await row(1).count()) return true
    await stream.focus()
    await page.keyboard.press('End')
    return false
  }).toBe(true)
  await row(2).scrollIntoViewIfNeeded()
  const first = (await row(2).boundingBox())!
  const second = (await row(1).boundingBox())!
  const sidebar = (await page.locator('.sidebar').boundingBox())!
  expect(sidebar.x).toBe(0)
  expect(sidebar.height).toBe(950)
  expect(sidebar.width).toBeLessThanOrEqual(220)
  expect(first.x - sidebar.width).toBeGreaterThanOrEqual(0)
  expect(first.x - sidebar.width).toBeLessThanOrEqual(40)
  const results = (await page.getByRole('region', { name: '最近成果' }).boundingBox())!
  expect(results.x).toBeGreaterThan(first.x + first.width)
  const rightInset = 1440 - results.x - results.width
  expect(rightInset).toBeGreaterThanOrEqual(0)
  expect(rightInset).toBeLessThanOrEqual(40)
  expect(second.y - first.y - first.height).toBeGreaterThanOrEqual(10)
  expect(second.y - first.y - first.height).toBeLessThanOrEqual(12)
  await expect(page.getByRole('dialog', { name: '工作详情' })).toHaveCount(0)
  await page.screenshot({ path: info.outputPath('overview.png') })
  await info.attach('overview', { path: info.outputPath('overview.png'), contentType: 'image/png' })
  await row(2).click()
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByRole('button', { name: '在 Chat 中继续' })).toBeAttached()
  await expect(detail.getByRole('button', { name: '预发布样单回执', exact: true })).toBeAttached()
  const panel = (await detail.boundingBox())!
  const selected = (await row(2).boundingBox())!
  const gap = panel.x - selected.x - selected.width
  expect(gap).toBeCloseTo(40, 0)
  expect(panel.width).toBeCloseTo(470, 0)
  expect(panel.x + panel.width).toBeLessThanOrEqual(1440)
  expect(selected.x).toBeCloseTo(first.x, 0)
  await info.attach('desktop-measurements', { body: JSON.stringify({ sidebar, unselected: first, selected, panel, gap, rowGap: second.y - first.y - first.height }), contentType: 'application/json' })
  await page.screenshot({ path: info.outputPath('overview-selected.png') })
  await info.attach('overview-selected', { path: info.outputPath('overview-selected.png'), contentType: 'image/png' })
  await row(1).click()
  await expect(detail.getByRole('heading', { name: works[1].title })).toBeVisible()
  await row(2).click()
  await expect(detail.getByRole('heading', { name: works[2].title })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(detail).toHaveCount(0)
  await expect(row(2)).toBeFocused()
  await page.getByRole('button', { name: '切换主题' }).click()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '全局搜索' })
  await expect(search).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(search).toHaveCount(0)
  await page.setViewportSize({ width: 390, height: 844 })
  await row(1).click()
  await expect(detail).toHaveAttribute('aria-modal', 'true')
  await expect(detail.getByRole('button', { name: '在 Chat 中继续' })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(row(1)).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
})
