import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

test('overview handoff opens the current work and its linked CR', async ({ page, request }) => {
  const workResponse = await request.post('/api/v1/work', { headers, data: {
    title: '继续核对发布验证', continuation_md: '从预发布环境的验证记录开始',
  } })
  expect(workResponse.ok(), await workResponse.text()).toBeTruthy()
  const work = await workResponse.json()
  const changeResponse = await request.post('/api/v1/artifacts', { headers, data: {
    title: '发布验证代码变更', uri: 'https://gerrit.example.org/c/release/service/+/30941', work_id: work.id,
  } })
  expect(changeResponse.ok(), await changeResponse.text()).toBeTruthy()
  const change = await changeResponse.json()
  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview')

  const resume = page.getByRole('region', { name: '今天从哪里接着做' })
  await expect(resume).toContainText('从预发布环境的验证记录开始')
  await resume.getByRole('button', { name: /继续核对发布验证/ }).click()
  await expect(page.getByRole('dialog', { name: '工作详情' }).getByRole('heading', { name: '继续核对发布验证' })).toBeVisible()
  await expect(page).toHaveURL(new RegExp('/overview/work/' + work.id + '$'))
  await page.getByRole('button', { name: '关闭详情' }).click()
  await resume.getByRole('button', { name: /发布验证代码变更/ }).click()
  await expect(page.getByRole('dialog', { name: '产物详情' }).getByRole('heading', { name: '发布验证代码变更' })).toBeVisible()
  await expect(page).toHaveURL(new RegExp('/overview/artifact/' + change.id + '$'))
})

test('overview lists reach records past the first hundred and retain batch selections while paging', async ({ page, request }) => {
  test.setTimeout(60_000)
  const today = new Date().toISOString().slice(0, 10)
  const plan = await request.post('/api/v1/plans', { headers, data: { title: '跨页计划', period_start: today, period_end: today } })
  expect(plan.ok()).toBeTruthy()
  const { id: planID } = await plan.json()
  const seed = async (index: number) => {
    const suffix = index.toString().padStart(3, '0')
    const rows = [
      ['/attentions', { question: '分页问题 ' + suffix }],
      ['/work', { title: '分页工作 ' + suffix, status: 'open' }],
      ['/artifacts', { uri: 'https://gitlab.example.org/pagination/demo/-/merge_requests/' + (index + 31000), title: '分页产物 ' + suffix }],
    ] as const
    await Promise.all(rows.map(async ([path, data]) => {
      const response = await request.post('/api/v1' + path, { data, headers })
      expect(response.ok(), await response.text()).toBeTruthy()
      if (path === '/work') {
        const { id } = await response.json()
        const entry = await request.post('/api/v1/plans/' + planID + '/entries', { headers, data: {
          target_type: 'work', target_id: id, status: 'committed',
        } })
        expect(entry.ok(), await entry.text()).toBeTruthy()
      }
    }))
  }
  await seed(0)
  for (let index = 1; index <= 103; index += 12) {
    await Promise.all(Array.from({ length: Math.min(12, 104 - index) }, (_, offset) => seed(index + offset)))
  }
  await seed(104)
  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview')

  const oldestQuestion = page.getByRole('button', { name: '分页问题 000，查看详情' })
  await expect(oldestQuestion).toHaveCount(0)
  await page.getByRole('button', { name: '展开待回答问题及操作' }).click()
  await page.getByRole('button', { name: '批量记录', exact: true }).click()
  const latest = page.getByRole('checkbox', { name: '分页问题 104' })
  await latest.check()
  for (let index = 0; index < 4; index++) await page.getByRole('button', { name: '显示更多问题' }).click()
  await expect(oldestQuestion).toBeVisible()
  await expect(latest).toBeChecked()
  await page.getByRole('checkbox', { name: '分页问题 000' }).check()
  await expect(page.getByRole('button', { name: '提交 2 项决定' })).toBeVisible()
  await page.getByRole('button', { name: '关闭批量记录' }).click()

  const stream = page.getByRole('region', { name: '当前工作列表' })
  const targetWork = stream.getByRole('button', { name: /分页工作 104/ })
  await expect(targetWork).toHaveCount(0)
  await expect(stream.getByRole('button', { name: /显示更多/ })).toHaveCount(0)
  await stream.focus()
  await expect.poll(async () => {
    await page.keyboard.press('End')
    return targetWork.count()
  }, { timeout: 15000 }).toBe(1)
  await expect(targetWork).toBeVisible()

  await page.goto('/#/overview?homeScope=mine&homeDelivery=all')
  // Equal attention ranks use artifact IDs as a tie-breaker, independently of seed order.
  const query = new URLSearchParams({ audience: 'mine', view: 'all', sort: 'attention', limit: '100' })
  const firstPage = await request.get('/api/v1/delivery?' + query, { headers })
  expect(firstPage.ok()).toBeTruthy()
  const { next_cursor: cursor } = await firstPage.json()
  expect(cursor).toBeTruthy()
  query.set('cursor', cursor)
  query.set('limit', '1')
  const nextPage = await request.get('/api/v1/delivery?' + query, { headers })
  expect(nextPage.ok()).toBeTruthy()
  const { items: [beyondFirstPage] } = await nextPage.json()
  const target = page.getByRole('tabpanel').getByRole('button').filter({ has: page.getByText(beyondFirstPage.title, { exact: true }) })
  await expect(target).toHaveCount(0)
  for (let index = 0; index < 4; index++) await page.getByRole('button', { name: '显示更多产物' }).click()
  await expect(target).toBeVisible()
})

test('a merge check leads a multi-delivery Work while its saved instructions remain readable', async ({ page }) => {
  const continuation = '在原卡核对 A 的生产发布回执'
  await page.route('**/api/v1/overview/desk', async route => {
    const response = await route.fetch()
    const desk = await response.json()
    await route.fulfill({ response, json: { ...desk, resume: [{
      id: 'W_release', title: '核对两项交付', continuation,
      next_step: { kind: 'merged', artifact_id: 'A_b', artifact_title: '变更 B', source: 'detail',
        recorded_at: '2026-12-01T12:00:00Z', merged: 2, open: 0, closed: 0, unknown: 0 },
    }] } })
  })
  await page.addInitScript(credential => sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/overview')
  const resume = page.getByRole('region', { name: '今天从哪里接着做' })
  await expect(resume.getByRole('button', { name: /核对两项交付/ })).toContainText('关联代码已合并 · 核对后续安排')
  await expect(resume.getByText(continuation, { exact: true })).toBeHidden()
  await resume.getByText('查看原交接', { exact: true }).click()
  await expect(resume.getByText(continuation, { exact: true })).toBeVisible()
  await resume.getByRole('button', { name: /变更 B/ }).click()
  await expect(page).toHaveURL(/\/overview\/artifact\/A_b$/)
})
