import { expect, test, type APIRequestContext, type Page } from '@playwright/test'

const token = 'browser-test-token'
const heading = '建议安排后续验证'
const review = '**/api/v1/overview/proactive-review'

async function create(request: APIRequestContext, path: string, data: Record<string, string>) {
  const response = await request.post('/api/v1/' + path, { headers: { Authorization: 'Bearer ' + token }, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function openOverview(page: Page) {
  await page.addInitScript(credential => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview')
}

test('a verification suggestion shows its evidence and opens the original Work until withdrawn', async ({ page, request, context }, info) => {
  const title = 'SDK 示例发布验证'
  const work = await create(request, 'work', { title, continuation_md: '等待示例 MR 合入。' })
  await create(request, 'work', { title })
  const url = 'https://gitlab.example.test/demo/sdk/-/merge_requests/47'
  const artifact = await create(request, 'artifacts', { title: 'SDK 示例更新', uri: url, work_id: work.id })
  const reason = 'MR !47 已合入，原工作仍在等合入，后续验证尚无人接手。'
  const item = { id: 'suggestion-47', kind: 'gitlab_merge_wait_satisfied', work_id: work.id, work_title: title,
    schedule_id: 'wait-47', artifact_id: artifact.id, evidence_url: url, merged_at: '2026-12-01T12:30:00Z', reason }
  let suggestions = [item, item, { ...item, id: 'other', kind: 'other' }]
  await page.route(review, route => route.fulfill({ json: { items: suggestions } }))
  await context.route(url, route => route.fulfill({ contentType: 'text/plain', body: 'Synthetic MR !47' }))
  const writes: string[] = []
  page.on('request', request => {
    const { pathname } = new URL(request.url())
    if (pathname.startsWith('/api/v1/') && pathname !== '/api/v1/web-session' && request.method() !== 'GET') writes.push(pathname)
  })
  await page.clock.install()
  await openOverview(page)

  const section = page.getByRole('region', { name: heading })
  const row = section.getByRole('listitem')
  await expect(row).toHaveCount(1)
  await expect(row.getByText(reason, { exact: true })).toBeVisible()
  await expect(row.locator('time')).toHaveAttribute('datetime', item.merged_at)
  await expect(row.getByRole('button')).toHaveCount(1)
  await expect(row.getByRole('link')).toHaveCount(1)
  await expect(section).not.toContainText('批准')
  await info.attach('overview-suggestion', { body: await section.screenshot(), contentType: 'image/png' })
  await page.setViewportSize({ width: 390, height: 844 })
  await section.scrollIntoViewIfNeeded()
  await expect(row.getByRole('link')).toBeInViewport()
  await expect(row.getByRole('button')).toBeInViewport()
  await info.attach('overview-suggestion-mobile', { body: await section.screenshot(), contentType: 'image/png' })

  const popup = context.waitForEvent('page')
  await row.getByRole('link', { name: '查看 MR · ' + title }).click()
  const mr = await popup
  await expect(mr).toHaveURL(url)
  await expect(mr.locator('body')).toHaveText('Synthetic MR !47')
  await mr.close()
  await row.getByRole('button', { name: '打开原工作 · ' + title }).click()
  await expect(page).toHaveURL('/#/overview/work/' + work.id)
  await expect(page.getByRole('dialog', { name: '工作详情' }).getByRole('heading', { name: title })).toBeVisible()
  await page.getByRole('button', { name: '关闭详情' }).click()

  await expect(row).toHaveCount(1)
  suggestions = []
  await page.clock.fastForward(10_100)
  await expect(section).toHaveCount(0)
  expect(writes).toEqual([])
})

test('the overview has no suggestion section with an existing arrangement or an unsupported endpoint', async ({ page, request }) => {
  const work = await create(request, 'work', { title: '已有验证安排的示例', continuation_md: '等待 MR 合入。' })
  await create(request, 'schedules', { target_kind: 'work', target: work.id, prompt: '核对示例验证结果', after: '24h' })
  let legacy = false
  let missingRequests = 0
  await page.route(review, route => {
    if (!legacy) return route.fulfill({ json: { items: [] } })
    missingRequests++
    return route.fulfill({ status: 404, json: { error: { code: 'not_found', message: 'route not found' } } })
  })
  await page.clock.install()
  await openOverview(page)
  const firstWorkCard = page.getByRole('region', { name: '当前工作列表' }).locator('button[data-work-id]').first()
  const section = page.getByRole('region', { name: heading })
  await expect(firstWorkCard).toBeVisible()
  await expect(section).toHaveCount(0)
  legacy = true
  await page.reload()
  await expect(firstWorkCard).toBeVisible()
  await expect.poll(() => missingRequests).toBe(1)
  await page.clock.fastForward(20_100)
  expect(missingRequests).toBe(1)
  await expect(section).toHaveCount(0)
  await expect(page.getByText('route not found', { exact: true })).toHaveCount(0)
})
