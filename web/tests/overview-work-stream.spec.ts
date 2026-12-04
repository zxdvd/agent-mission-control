import { expect, test } from '@playwright/test'

test.use({ hasTouch: true })

test('the live current Work stream keeps its place across polling and reload, and an explicit start reuses the original card', async ({ page, request }, testInfo) => {
  test.setTimeout(65000)
  const headers = { Authorization: 'Bearer browser-test-token' }
  const post = async (path: string, data: object) => {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const today = new Date().toISOString().slice(0, 10)
  const plan = await post('plans', { title: '阅读锚点计划', period_start: today, period_end: today })
  const ids = new Set<string>()
  for (let i = 0; i < 54; i++) {
    const work = await post('work', { title: '锚点样本 ' + i })
    ids.add(work.id)
    await post('plans/' + plan.id + '/entries', { target_type: 'work', target_id: work.id, status: 'committed' })
  }
  const original = await post('work', { title: '原卡手动开工样本 ' + testInfo.repeatEachIndex })
  const decide = await post('work', { title: '需要本人决定样本' })
  await post('attentions', { target_type: 'work', target_id: decide.id, question: '由我确认此项？' })
  await page.setViewportSize({ width: 390, height: 800 })
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/overview')
  const stream = page.getByRole('region', { name: '当前工作列表' })
  const rows = stream.locator('[data-work-id]')
  await expect(rows.first()).toBeVisible()
  await expect(stream.getByRole('heading').first()).toHaveText('需要我处理')
  await expect(stream.locator('[data-work-id="' + original.id + '"]')).toHaveCount(0)
  await expect(page.getByRole('button', { name: '显示更多工作' })).toHaveCount(0)
  // Reorder the server population between the first and second page.
  const inserted = await post('work', { title: '翻到下一页前新增决定' })
  await post('attentions', { target_type: 'work', target_id: inserted.id, question: '插入第一页？' })
  await stream.scrollIntoViewIfNeeded()
  const bounds = (await stream.boundingBox())!
  const x = Math.round(bounds.x + bounds.width / 2)
  const y = Math.round(bounds.y + bounds.height * 0.8)
  const cdp = await page.context().newCDPSession(page)
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y }] })
  for (let distance = 25; distance <= 150; distance += 25)
    await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x, y: y - distance }] })
  await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
  await cdp.detach()
  await expect.poll(() => stream.evaluate(e => e.scrollTop)).toBeGreaterThan(0)
  await stream.focus()
  await page.keyboard.press('PageDown')
  await expect.poll(() => stream.evaluate(e => e.scrollTop)).toBeGreaterThan(0)
  await expect.poll(async () => {
    await page.keyboard.press('End')
    return (await rows.evaluateAll(es => es.map(e => e.getAttribute('data-work-id')!))).filter(id => ids.has(id)).length
  }, { timeout: 18000 }).toBe(ids.size)
  const loaded = await rows.evaluateAll(es => es.map(e => e.getAttribute('data-work-id')!))
  expect(loaded).toContain(inserted.id)
  expect(new Set(loaded).size).toBe(loaded.length)
  const target = [...ids][32]
  const row = stream.locator('[data-work-id="' + target + '"]')
  // End scrolls with keyboard momentum. Establish the reading position after it settles.
  const before = await row.evaluate(async e => {
    const view = e.closest('[role="region"]')!
    let last = -1, still = 0
    while (still < 4) {
      await new Promise(requestAnimationFrame)
      still = last === view.scrollTop ? still + 1 : 0
      last = view.scrollTop
    }
    e.scrollIntoView({ block: 'center', behavior: 'instant' })
    return e.getBoundingClientRect().top - view.getBoundingClientRect().top
  })
  const offset = () => row.evaluate(e => e.getBoundingClientRect().top - e.closest('[role="region"]')!.getBoundingClientRect().top)
  const screenY = () => row.evaluate(e => e.getBoundingClientRect().top)
  const readingY = await screenY()
  const update = await post('work', { title: '阅读中插入新决定' })
  await post('attentions', { target_type: 'work', target_id: update.id, question: '新增决定？' })
  await expect(stream.locator('[data-work-id="' + update.id + '"]')).toHaveCount(1, { timeout: 16000 })
  expect(Math.abs(await offset() - before)).toBeLessThan(3)
  expect(Math.abs(await screenY() - readingY)).toBeLessThan(3)
  // Let the Work stream restore before the attention summary switches from loading text to buttons.
  let releaseQuestions!: () => void
  const questionsReady = new Promise<void>(resolve => { releaseQuestions = resolve })
  await page.route('**/api/v1/attentions?**', async route => {
    await questionsReady
    await route.continue()
  })
  await page.reload()
  await expect(row).toHaveCount(1)
  await expect.poll(async () => Math.abs(await offset() - before)).toBeLessThan(3)
  releaseQuestions()
  await expect(page.getByRole('button', { name: '展开待回答问题及操作' })).toBeVisible()
  await expect.poll(async () => Math.abs(await screenY() - readingY)).toBeLessThan(3)
  await page.getByRole('button', { name: '全部工作', exact: true }).click()
  const search = page.getByLabel('搜索工作事项')
  await search.fill(original.title)
  await search.press('Enter')
  await page.getByRole('button', { name: new RegExp(original.title) }).click()
  const card = page.getByRole('dialog', { name: '工作详情' })
  await card.getByRole('button', { name: '开始工作', exact: true }).press('Enter')
  await expect(card.getByText('我已开工', { exact: true })).toBeVisible()
  await page.keyboard.press('Escape')
  await page.goto('/#/overview')
  await expect(stream.locator('[data-work-id="' + original.id + '"]')).toContainText('我已开工')
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
})
