import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

test('Overview waiting input count opens the same filtered rows across pages and after cancelling', async ({ page, request }) => {
  const before = await (await request.get('/api/v1/overview/desk', { headers })).json()
  async function dispatch(index: number) {
    const response = await request.post('/api/v1/runs', { headers, data: {
      target_kind: 'manager', target: 'queue-count-' + index, prompt: '队列计数输入 ' + index,
    } })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const first = await dispatch(0)
  for (let index = 1; index <= 36; index++) await dispatch(index)
  const total = before.operations.waiting_inputs + 37
  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview')
  const waiting = page.getByRole('button', { name: `${total} 待执行输入`, exact: true })
  await waiting.click()
  await expect(page.getByRole('heading', { name: '待执行输入' })).toBeVisible()
  await expect(page.getByText(`本页 35 / ${total} 项`)).toBeVisible()
  await page.getByRole('button', { name: '下一页' }).click()
  await expect(page.getByText(`本页 ${Math.min(total - 35, 35)} / ${total} 项`)).toBeVisible()
  for (let offset = 70; offset < total; offset += 35) {
    await page.getByRole('button', { name: '下一页' }).click()
    await expect(page.getByText(`本页 ${Math.min(total - offset, 35)} / ${total} 项`)).toBeVisible()
  }
  await expect(page.getByText('队列计数输入 36', { exact: true })).toBeVisible()

  const cancel = await request.post(`/api/v1/runs/${first.id}/cancel`, { headers })
  expect(cancel.ok(), await cancel.text()).toBeTruthy()
  await page.goBack()
  await page.getByRole('button', { name: `${total - 1} 待执行输入`, exact: true }).click()
  await expect(page.getByText(`本页 35 / ${total - 1} 项`)).toBeVisible()
  await expect(page.getByText('队列计数输入 0', { exact: true })).toHaveCount(0)
})

test('Overview distinguishes unanswered questions and review assignments and opens fresh assigned changes', async ({ page, request }) => {
  const response = await request.post('/api/v1/attentions', { headers, data: { question: '是否安排这个发布时段？' } })
  expect(response.ok(), await response.text()).toBeTruthy()
  const confirmed = { state: 'confirmed', confirmed_zero: false }
  const empty = { state: 'confirmed', confirmed_zero: true }
  const counts = { all: 0, open: 0, ready: 0, pending: 0, feedback: 0, unrequested: 0, unconfirmed: 0, sync: 0 }
  const assigned = {
    id: 'A_count-current', title: '新鲜的评审指派', project: 'team/repo', kind: 'gitlab_mr', uri: 'https://fixture.invalid/team/repo/-/merge_requests/1',
    delivery: { freshness: 'fresh', merge: 'open', review: 'pending', review_assignment: 'assigned' },
  }
  const cached = {
    ...assigned, id: 'A_count-cached', title: '过期的评审指派', uri: 'https://fixture.invalid/team/repo/-/merge_requests/2',
    delivery: { ...assigned.delivery, freshness: 'stale' },
  }
  await page.route(/\/api\/v1\/delivery(?:\?|\/summary|$)/, route => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/summary')) {
      const mine = { counts, coverage: empty, ready_coverage: empty }
      const review = { counts: { ...counts, all: 2, open: 1, sync: 1 }, coverage: { state: 'partial' }, ready_coverage: empty }
      return route.fulfill({ json: { mine, review, all: mine } })
    }
    const items = url.searchParams.get('audience') !== 'review' ? [] : url.searchParams.get('view') === 'open' ? [assigned] : [assigned, cached]
    return route.fulfill({ json: { items, next_cursor: '', coverage: confirmed } })
  })
  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview')
  const decisions = page.getByRole('region', { name: /待回答问题/ })
  await expect(decisions.getByRole('button', { name: /是否安排这个发布时段/ })).toBeVisible()
  const review = page.getByRole('button', { name: /1 指派给我评审/ })
  await review.click()
  const delivery = page.getByRole('tabpanel', { name: '代码交付' })
  await expect(delivery.getByRole('button', { name: /新鲜的评审指派/ })).toBeVisible()
  await expect(delivery.getByRole('button', { name: /过期的评审指派/ })).toHaveCount(0)
  await page.getByRole('button', { name: '打开代码交付' }).click()
  await expect(page.getByRole('row', { name: /新鲜的评审指派/ })).toBeVisible()
  await expect(page.getByRole('row', { name: /过期的评审指派/ })).toHaveCount(0)
})

test('Overview weekly count pages through committed entries of current weekly plans', async ({ page, request }) => {
  async function post(path: string, data: object) {
    const response = await request.post('/api/v1/' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const start = new Date().toISOString().slice(0, 10)
  const first = await post('plans', { title: '当前周计划一', scope: 'week', period_start: start, period_end: start })
  const second = await post('plans', { title: '当前周计划二', scope: 'week', period_start: start, period_end: start })
  const month = await post('plans', { title: '活动月度计划', scope: 'month', period_start: start, period_end: start })
  const entry = async (plan: string, title: string, order: number, status = 'committed') =>
    post(`plans/${plan}/entries`, { title, status, focus_order: order })
  await entry(first.id, '已承诺条目一', -100)
  await entry(first.id, '已承诺条目二', -99)
  await entry(second.id, '已承诺条目三', -98)
  const last = await entry(second.id, '已承诺条目四', -97)
  await entry(second.id, '候选条目', -101, 'candidate')
  await entry(month.id, '月计划的承诺条目', -101)

  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview?homeWork=other')
  const focus = page.getByRole('region', { name: '本周已承诺条目' })
  await expect(focus.getByText('已承诺条目一')).toBeVisible()
  await expect(focus.getByText('已承诺条目三')).toBeVisible()
  await expect(focus.getByText('已承诺条目四')).toHaveCount(0)
  await expect(focus.getByText('候选条目')).toHaveCount(0)
  await expect(focus.getByText('月计划的承诺条目')).toHaveCount(0)
  await focus.getByRole('button', { name: /^查看本周已承诺条目/ }).click()
  await expect(page).toHaveURL(/homeWork=other&homeFocusOffset=3/)
  await expect(focus.getByText('已承诺条目四')).toBeVisible()
  await page.reload()
  await expect(focus.getByText('已承诺条目四')).toBeVisible()

  const close = await request.patch(`/api/v1/plans/${second.id}/entries/${last.id}`, {
    headers, data: { expected_revision: last.revision, status: 'done' },
  })
  expect(close.ok(), await close.text()).toBeTruthy()
  await page.goto('/#/overview?homeWork=other')
  await expect(focus.getByText('已承诺条目一')).toBeVisible()
  await expect(focus.getByText('已承诺条目四')).toHaveCount(0)
})
