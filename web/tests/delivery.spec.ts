import { expect, test, type Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function connect(page: Page) {
  await page.goto('/#/delivery')
  const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await connection.getByLabel('API 令牌').fill(token)
  await connection.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(connection).toBeHidden()
}

test('distinguishes absent SCM coverage from a confirmed empty list', async ({ page }) => {
  await connect(page)
  const main = page.getByRole('main')
  await expect(main.getByText('尚未配置 SCM', { exact: true })).toBeVisible()
  await expect(main.getByText('pmc artifact add <URL>', { exact: true })).toBeVisible()
  await expect(main.getByText('当前数量未知', { exact: true })).toBeVisible()
  await main.getByRole('button', { name: '前往设置' }).click()
  await expect(page).toHaveURL(/#\/settings$/)
})

test('Gerrit review details show a partial snapshot without guessing discussion state or conflicts', async ({ page }) => {
  const review = {
    id: 'A_gerrit-partial', title: '检查批量查询边界', uri: 'https://reviews.example.invalid/c/sandbox/+/42',
    kind: 'gerrit_change', project: 'sandbox', observation_supported: true, labels: [], discovery_reasons: ['manual'],
    management_mode: 'tracked', observed_at: '2026-12-06T06:30:00Z',
    snapshot: {
      revision: 'test-head', transport: 'ssh', feedback_coverage: 'partial',
      comments: {
        '': [{ id: 'note-1', author: { name: 'Reviewer One' }, message: 'Please attach the scope of the load test.', updated: '2026-12-06T06:12:36Z' }, { id: 'sparse' }, null],
        'empty.go': null,
        'query.go': [
          { author: { name: 'Reviewer Two' }, message: 'Can this read race with a refresh?', line: 24, patch_set: 2 },
          { id: 'stable-comment', message: 'Check the previous read consistency report.', line: 30, patch_set: 2, last_known_unresolved: true },
          { id: 'seen-before', message: 'Previously observed inline note.', line: 36, patch_set: 2, last_known: true, unresolved: true },
        ],
      },
      feedback: [{ key: 'old-feedback', body: 'A prior review observation' }],
    },
    delivery: {
      merge: 'open', mergeability: 'blocked', freshness: 'fresh', review: 'pending',
      review_steps: ['waiting_review', 'waiting_checks', 'merge_conflict_unknown'],
      verification: 'unknown', deployment: 'unconfirmed', environment: 'production',
    },
  }
  const conflicted = {
    ...review, id: 'A_gerrit-conflict', title: '已确认冲突的另一条评审', uri: 'https://reviews.example.invalid/c/sandbox/+/43',
    delivery: { ...review.delivery, review_steps: ['merge_conflict'] },
  }
  await page.route(/\/api\/v1\/delivery\?/, route => route.fulfill({ json: {
    items: [review, conflicted], next_cursor: '', coverage: { state: 'confirmed' },
  } }))
  await page.route('**/api/v1/artifacts/' + review.id, route => route.fulfill({ json: review }))

  await connect(page)
  const row = page.getByRole('row', { name: new RegExp(review.title) })
  await expect(row).toContainText('冲突状态未确认')
  await expect(row).toContainText('Code-Review')
  await expect(row).toContainText('Verified')
  await expect(row).not.toContainText('合并冲突')
  await expect(row.getByRole('link', { name: '打开 CR 42 外部链接' })).toHaveAttribute('href', review.uri)
  await expect(page.getByRole('row', { name: new RegExp(conflicted.title) })).toContainText('合并冲突')
  await row.getByText(review.title, { exact: true }).click()

  const drawer = page.getByRole('dialog', { name: '产物详情' })
  const comments = drawer.locator('section').filter({ has: page.getByRole('heading', { name: 'Gerrit 评审记录' }) })
  await expect(comments).toContainText('评审覆盖不全')
  await comments.getByText('查看评审原文', { exact: true }).click()
  const message = comments.getByRole('listitem').filter({ hasText: 'Please attach the scope of the load test.' })
  await expect(message).toContainText('Reviewer One')
  await expect(message.locator('time')).toHaveAttribute('datetime', '2026-12-06T06:12:36Z')
  const inline = comments.getByRole('listitem').filter({ hasText: 'Can this read race with a refresh?' })
  await expect(inline).toContainText('query.go:24')
  await expect(inline).toContainText('Reviewer Two')
  await expect(inline).toContainText('解决状态未知')
  await expect(inline).not.toContainText('已解决')
  const prior = comments.getByRole('listitem').filter({ hasText: 'Check the previous read consistency report.' })
  await expect(prior).toContainText('当前解决状态未知')
  await expect(prior).toContainText('上次明确记录为未解决')
  const retained = comments.getByRole('listitem').filter({ hasText: 'Previously observed inline note.' })
  await expect(retained).toContainText('上次记录 · 记录时未解决')
  await expect(comments).not.toContainText('A prior review observation')
})

test('Delivery keeps the deployment evidence environment across the list, drawer, and evidence form', async ({ page, request }) => {
  const title = '部署证据环境验收产物'
  const created = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://fixture.invalid/deployment/evidence/-/merge_requests/8014', title,
  } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const { id } = await created.json()
  for (const [environment, verdict] of [['staging', 'confirmed'], ['production', 'rolled_back']]) {
    const evidence = await request.post('/api/v1/verifications', { headers, data: {
      target: id, kind: 'deployment', environment, verdict, summary: `${environment} 部署记录`,
      evidence_refs: [`https://fixture.invalid/deployment/evidence/${environment}`],
    } })
    expect(evidence.ok(), await evidence.text()).toBeTruthy()
  }

  await connect(page)
  await page.goto('/#/delivery?' + new URLSearchParams({ audience: 'all', view: 'all', environment: ' STAGING ', deployment: 'confirmed', q: title }))
  const row = page.getByRole('row', { name: new RegExp(title) })
  await expect(row.getByText('已确认部署', { exact: true })).toBeVisible()
  await row.getByText(title, { exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '产物详情' })
  const staging = drawer.getByText('staging · 最近确认部署', { exact: true })
  await expect(staging).toBeVisible()
  await expect(staging.locator('..')).toContainText('已确认部署')
  await page.reload()
  await expect(staging.locator('..')).toContainText('已确认部署')

  await drawer.getByRole('tab', { name: '验证证据' }).click()
  await drawer.getByRole('button', { name: '登记验证' }).click()
  await drawer.getByLabel('证据类型').selectOption('deployment')
  await expect(drawer.getByLabel('环境')).toHaveValue('staging')
  await drawer.getByRole('button', { name: '关闭详情' }).click()
  await expect(page.getByRole('columnheader', { name: 'staging 部署' })).toBeVisible()
  await page.getByRole('button', { name: /^筛选/ }).click()
  await expect(page.getByLabel('staging 部署筛选')).toHaveValue('confirmed')

  await page.goto(`/#/delivery/artifact/${id}`)
  await expect(drawer.getByText('production · 最近确认部署', { exact: true }).locator('..')).toContainText('已知回滚')
})

test('artifact overview finds the environment observation beyond the mixed evidence page', async ({ page, request }) => {
  const created = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://fixture.invalid/deployment/evidence/-/merge_requests/8015', title: '环境观察范围验收产物',
  } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const { id } = await created.json()
  const summary = '较早登记的 staging 环境检查'
  const response = await request.post('/api/v1/verifications/bulk', { headers, data: [
    { target: id, kind: 'production_check', environment: 'staging', verdict: 'passed', summary,
      subject: { revision: 'unverified-head', scope: 'health endpoint' }, observed_at: '2026-01-01T00:00:00Z' },
    ...Array.from({ length: 26 }, (_, index) => ({
      target: id, kind: index % 2 ? 'test' : 'production_check', environment: index % 2 ? 'staging' : 'production',
      verdict: 'passed', summary: `其他验证 ${index}`, observed_at: '2026-01-02T00:00:00Z',
    })),
  ] })
  expect(response.ok(), await response.text()).toBeTruthy()
  const saved = await response.json()
  expect(saved.items).toHaveLength(27)
  expect(saved.items.every((item: { ok: boolean }) => item.ok)).toBeTruthy()

  await connect(page)
  await page.goto(`/#/delivery/artifact/${id}?environment=staging`)
  const drawer = page.getByRole('dialog', { name: '产物详情' })
  const observation = drawer.getByText('staging 环境观察', { exact: true }).locator('..')
  await expect(observation.getByText('适用性未确认', { exact: true })).toBeVisible()
  await expect(observation.locator('time')).toHaveAttribute('datetime', /^2026-01-01T00:00:00/)
  await observation.getByRole('button', { name: '记录结论：通过', exact: true }).click()
  const detail = page.getByRole('dialog', { name: '验证详情' })
  await expect(detail.getByRole('heading', { name: summary })).toBeVisible()
  await expect(detail.getByText('记录结论：通过', { exact: true })).toBeVisible()
})

test('artifact history reaches older recorded changes and returns to the latest page', async ({ page, request }) => {
  const first = '产物动态翻页验收首条'
  const created = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://fixture.invalid/deployment/history', title: first,
  } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const { id, revision } = await created.json()
  let expectedRevision = revision
  const newest = '产物动态翻页验收更新 26'
  for (let index = 1; index <= 26; index++) {
    const changed = await request.patch(`/api/v1/artifacts/${id}`, { headers, data: {
      title: `产物动态翻页验收更新 ${index}`, expected_revision: expectedRevision,
    } })
    expect(changed.ok(), await changed.text()).toBeTruthy()
    expectedRevision = (await changed.json()).revision
  }

  await connect(page)
  await page.goto(`/#/delivery/artifact/${id}?detailTab=history`)
  const drawer = page.getByRole('dialog', { name: '产物详情' })
  const history = drawer.locator('section').filter({ has: page.getByRole('heading', { name: '相关动态', exact: true }) })
  await expect(history.getByText(newest, { exact: true })).toBeVisible()
  await expect(history.getByText(first, { exact: true })).toHaveCount(0)
  await history.getByRole('button', { name: '查看更早动态' }).click()
  await expect(history.getByText(first, { exact: true })).toBeVisible()
  await expect(history.getByText(newest, { exact: true })).toHaveCount(0)
  await expect(history.getByRole('button', { name: '查看更早动态' })).toHaveCount(0)
  await history.getByRole('button', { name: '回到最新动态' }).click()
  await expect(history.getByText(newest, { exact: true })).toBeVisible()
})

test('switching Delivery scope clears previous filters and selection while preserving sort and density', async ({ page }) => {
  const coverage = { state: 'confirmed', confirmed_zero: true }
  const shared = {
    id: 'A_shared-scope', title: '可在两个范围中显示的产物', uri: 'https://fixture.invalid/team/repo/-/merge_requests/3',
    project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked', discovery_reasons: ['owned'], observation_supported: true,
    delivery: { freshness: 'fresh', merge: 'open', review: 'approved', verification: 'unknown', deployment: 'unconfirmed' },
  }
  const assigned = {
    ...shared, id: 'A_review-scope', title: '待我评审的产物', uri: 'https://fixture.invalid/team/other/-/merge_requests/9',
    project: 'team/other', discovery_reasons: ['review_requested'],
    delivery: { ...shared.delivery, review_assignment: 'assigned' },
  }
  await page.route(/\/api\/v1\/delivery\?/, route => {
    const params = new URL(route.request().url()).searchParams
    const review = params.get('audience') === 'review'
    const blockedByMineFilters = params.get('view') !== 'open' || ['q', 'project', 'platform', 'cursor'].some(key => params.has(key))
    const items = review ? blockedByMineFilters ? [] : [shared, assigned] : [shared]
    return route.fulfill({ json: { items, next_cursor: '', coverage } })
  })
  await connect(page)
  await page.goto('/#/delivery?audience=mine&view=ready&q=我的项目&project=team%2Frepo&platform=gitlab&cursor=mine-cursor&sort=observed&compact=1')
  const main = page.getByRole('main')
  const sharedRow = main.getByRole('row', { name: /可在两个范围中显示的产物/ })
  const selection = sharedRow.getByRole('checkbox')
  await selection.check()
  await expect(main.getByText('已选 1 项可见产物')).toBeVisible()
  await main.getByRole('button', { name: /^指派给我评审/ }).click()

  await expect(main.getByText(assigned.title, { exact: true })).toBeVisible()
  await expect(selection).not.toBeChecked()
  await expect(main.getByLabel('搜索产物')).toHaveValue('')
  await expect(main.getByRole('button', { name: /^进行中/ })).toHaveAttribute('aria-pressed', 'true')
  await expect(page).toHaveURL(/#\/delivery\?audience=review&sort=observed&compact=1$/)
})

test('offers one way to clear all filters when Delivery has no matches', async ({ page }) => {
  const artifact = {
    id: 'A_clear-filters', title: '清除筛选后可见的产物', uri: 'https://fixture.invalid/team/repo/-/merge_requests/6',
    project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked',
    delivery: { freshness: 'fresh', merge: 'open', review: 'approved', verification: 'unknown', deployment: 'unconfirmed' },
  }
  await page.route(/\/api\/v1\/delivery\?/, route => {
    const params = new URL(route.request().url()).searchParams
    const filtered = ['q', 'platform', 'management_mode'].some(key => params.has(key))
    return route.fulfill({ json: { items: filtered ? [] : [artifact], next_cursor: '', coverage: { state: 'confirmed' } } })
  })
  await connect(page)
  await page.goto('/#/delivery?platform=gitlab&management_mode=managed&q=missing&sort=observed&compact=1')

  const main = page.getByRole('main')
  const clear = main.getByRole('button', { name: /^清除(筛选|条件)$/ })
  await expect(main.getByText('未找到匹配产物', { exact: true })).toBeVisible()
  await expect(clear).toHaveCount(1)
  await expect(clear).toHaveText('清除筛选')
  await expect(clear).toBeEnabled()

  await main.getByRole('button', { name: '来源：GitLab' }).click()
  await expect(main.getByRole('button', { name: '纳管：持续跟进' })).toBeVisible()
  await main.getByRole('button', { name: /^筛选/ }).click()
  await expect(main.getByLabel('纳管筛选')).toHaveValue('managed')
  await expect(main.getByLabel('来源筛选')).toHaveValue('')
  await expect(clear).toHaveCount(1)
  await expect(clear).toHaveText('清除条件')
  await clear.click()

  await expect(page).toHaveURL(/#\/delivery\?sort=observed&compact=1$/)
  await expect(main.getByLabel('搜索产物')).toHaveValue('')
  await expect(main.getByLabel('纳管筛选')).toHaveValue('')
  await expect(main.getByText(artifact.title, { exact: true })).toBeVisible()
})

test.describe('current Delivery and creation time', () => {
  test.use({ timezoneId: 'Asia/Shanghai' })

  test('defaults to known open work and preserves explicit All and Merged links', async ({ page }) => {
    const providerCreatedAt = '2026-12-01T23:35:00-05:00'
    const base = {
      project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked', observation_supported: true,
      discovery_reasons: ['owned'], labels: [], created_at: '2026-12-02T12:00:00Z',
      delivery: {
        freshness: 'initial', merge: 'open', merge_source: 'discovery', mergeability: 'unknown',
        review: 'unknown', verification: 'unknown', deployment: 'unconfirmed',
      },
    }
    const current = {
      ...base, id: 'A_fixture-open', title: '列表已确认开放的产物', uri: 'https://fixture.invalid/team/repo/-/merge_requests/301',
      snapshot: { external_created_at: providerCreatedAt },
    }
    const old = {
      ...base, id: 'A_fixture-old', title: '没有外部创建时间的旧产物', uri: 'https://fixture.invalid/team/repo/-/merge_requests/302', snapshot: {},
    }
    const merged = {
      ...base, id: 'A_fixture-merged', title: '列表已确认合并的产物', uri: 'https://fixture.invalid/team/repo/-/merge_requests/303',
      snapshot: {}, delivery: { ...base.delivery, merge: 'merged', mergeability: 'blocked', freshness: 'stale' },
    }
    await page.route(/\/api\/v1\/delivery\?/, route => {
      const view = new URL(route.request().url()).searchParams.get('view')
      const items = view === 'open' ? [current, old] : view === 'merged' ? [merged] : [current, old, merged]
      return route.fulfill({ json: { items, next_cursor: '', coverage: { state: 'confirmed', confirmed_zero: false } } })
    })
    for (const artifact of [current, merged]) {
      await page.route('**/api/v1/artifacts/' + artifact.id, route => route.fulfill({ json: artifact }))
    }
    await connect(page)
    const main = page.getByRole('main')
    await expect(main.getByRole('button', { name: /^我的交付/ })).toHaveAttribute('aria-pressed', 'true')
    await expect(main.getByRole('button', { name: /^进行中/ })).toHaveAttribute('aria-pressed', 'true')
    const currentRow = main.getByRole('row', { name: new RegExp(current.title) })
    const oldRow = main.getByRole('row', { name: new RegExp(old.title) })
    const mergedRow = main.getByRole('row', { name: new RegExp(merged.title) })
    await expect(currentRow.getByText('Open', { exact: true })).toBeVisible()
    await expect(currentRow.getByText('Open', { exact: true })).toHaveAttribute('title', '来源列表确认的合并状态')
    await expect(currentRow.locator('[data-label="外部评审"]')).toHaveText('未确认')
    await expect(currentRow.getByText('详情状态待核对')).toBeVisible()
    await expect(mergedRow).toBeHidden()
    await expect(main.getByRole('columnheader', { name: '创建时间' })).toBeVisible()
    await expect(currentRow.locator('time')).toHaveAttribute('datetime', providerCreatedAt)
    await expect(currentRow.locator('time')).toHaveText('2026年12月2日 12:35')
    await expect(oldRow.getByRole('cell', { name: '创建时间未知' })).toHaveText('创建时间—')

    await main.getByRole('button', { name: /^全部 / }).click()
    await expect(page).toHaveURL(/view=all/)
    await expect(mergedRow.getByText('Merged', { exact: true })).toBeVisible()
    await page.reload()
    await expect(mergedRow).toBeVisible()
    await main.getByLabel('更多快捷视图').selectOption('merged')
    await expect(page).toHaveURL(/view=merged/)
    await expect(mergedRow).toBeVisible()
    await expect(currentRow).toBeHidden()
    await page.goBack()
    await expect(page).toHaveURL(/view=all/)
    await expect(currentRow).toBeVisible()
    await page.goBack()
    await expect(main.getByRole('button', { name: /^进行中/ })).toHaveAttribute('aria-pressed', 'true')
    await expect(mergedRow).toBeHidden()

    await page.setViewportSize({ width: 390, height: 840 })
    await expect(currentRow.getByText('创建时间', { exact: true })).toBeVisible()
    await expect(currentRow.locator('time')).toHaveText('2026年12月2日 12:35')
    await expect(oldRow.getByRole('cell', { name: '创建时间未知' })).toBeVisible()

    await page.setViewportSize({ width: 1440, height: 1000 })
    await page.goto('/#/overview?homeScope=mine&homeDelivery=all')
    await main.getByRole('button', { name: '打开代码交付' }).click()
    await expect(page).toHaveURL(/audience=mine&view=all/)
    await expect(mergedRow).toBeVisible()
    await currentRow.getByText(current.title, { exact: true }).click()
    const drawer = page.getByRole('dialog', { name: '产物详情' })
    await expect(drawer.getByText('尚未确认。评审通过不等于可合并', { exact: true })).toBeVisible()
    await drawer.getByRole('button', { name: '关闭详情' }).click()
    await mergedRow.getByText(merged.title, { exact: true }).click()
    await expect(drawer.getByText('来源列表显示已合并', { exact: true })).toBeVisible()
  })
})

test('registers an artifact, filters Delivery, and records linked verification through the UI', async ({ page, request }) => {
  await connect(page)
  await page.getByRole('button', { name: '登记产物', exact: true }).click()
  const create = page.getByRole('dialog', { name: '登记产物' })
  await create.getByLabel('外部 URL').fill('https://delivery-ui.example.org/notes/validation')
  await create.getByLabel('产物标题').fill('真实交付的验证说明')
  await create.getByRole('button', { name: '登记产物', exact: true }).click()
  await expect(create).toBeHidden()

  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer).toContainText('真实交付的验证说明')
  await drawer.getByRole('tab', { name: '验证证据', exact: true }).click()
  await drawer.getByRole('button', { name: '登记验证', exact: true }).click()
  await drawer.getByLabel('结论摘要').fill('已核对实际交付文档')
  await drawer.getByRole('button', { name: '保存验证', exact: true }).click()
  await expect(drawer).toContainText('已核对实际交付文档')
  await drawer.getByRole('button', { name: '关闭详情' }).click()

  const main = page.getByRole('main')
  await main.getByRole('button', { name: /^全部 / }).click()
  await main.getByRole('button', { name: '筛选', exact: true }).click()
  await main.getByLabel('来源筛选').selectOption('other')
  await expect(page).toHaveURL(/platform=other/)
  await expect(main.getByText('真实交付的验证说明', { exact: true })).toBeVisible()
  const saved = await request.get('/api/v1/verifications', { headers, params: { q: '已核对实际交付文档' } })
  expect(saved.ok()).toBeTruthy()
  expect((await saved.json()).items).toHaveLength(1)
})


test('re-registering a managed artifact keeps its continuation binding', async ({ page, request }) => {
  const uri = 'https://delivery-ui.example.org/notes/managed'
  const result = await request.post('/api/v1/artifacts', {
    headers,
    data: { uri, title: '持续跟进的真实产物', management_mode: 'managed', primary_followup_ref: 'self' },
  })
  expect(result.ok()).toBeTruthy()
  const artifact = await result.json()
  const run = await request.post('/api/v1/runs', { headers, data: {
    target_kind: 'artifact', target: artifact.id, prompt: '继续检查这份说明',
  } })
  expect(run.ok()).toBeTruthy()
  await connect(page)
  await page.getByRole('button', { name: '登记产物', exact: true }).click()
  const create = page.getByRole('dialog', { name: '登记产物' })
  await create.getByLabel('外部 URL').fill(uri)
  await create.getByRole('button', { name: '登记产物', exact: true }).click()
  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer).toContainText('持续跟进的真实产物')
  await expect(drawer.getByRole('button', { name: '设为仅观察' })).toBeVisible()
  await expect(drawer.getByRole('button', { name: '继续检查这份说明' })).toBeVisible()
  const detail = await request.get(`/api/v1/artifacts/${artifact.id}`, { headers })
  expect(await detail.json()).toMatchObject({ management_mode: 'managed', primary_followup_ref: artifact.id })
})

test('open Delivery observes source sync, a failed refresh and recovery without claiming a false zero', async ({ page }) => {
  let state: 'initial' | 'confirmed' | 'error' = 'initial'
  let checkedAt = ''
  let successAt = ''
  let queued = false
  let acceptedAt = ''
  let watchConfirmed = false
  function transition(next: typeof state) {
    state = next
    checkedAt = new Date().toISOString()
    if (next === 'confirmed') { successAt = checkedAt; queued = false }
  }
  const coverage = () => ({ state, scope: 'configured_discovery', confirmed_zero: state === 'confirmed' && !watchConfirmed })
  const watched = {
    id: 'A_synthetic', title: 'Watch confirmed this merge request', uri: 'https://fixture.invalid/team/repo/-/merge_requests/7',
    project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked', discovery_reasons: ['owned'], observation_supported: true,
    delivery: { freshness: 'fresh', merge: 'open', review: 'approved', verification: 'unknown', deployment: 'unconfirmed' },
  }
  await page.clock.install()
  await page.route('**/api/v1/discovery/refresh', async route => {
    queued = true
    acceptedAt = new Date().toISOString()
    await route.fulfill({ status: 202, json: { status: 'accepted', accepted_at: acceptedAt, providers: ['gitlab'] } })
  })
  await page.route('**/api/v1/discovery', route => route.fulfill({ json: { items: [{
    provider: 'gitlab', configured: true, discovery_enabled: true, checked_at: checkedAt,
    last_success_at: successAt, refresh_queued: queued, status: state === 'error' ? 'error'
      : queued ? 'queued' : state === 'initial' ? 'pending_initial_sync' : 'synced',
  }] } }))
  await page.route(/\/api\/v1\/delivery\?/, route => route.fulfill({ json: { items: watchConfirmed ? [watched] : [], next_cursor: '', coverage: coverage() } }))
  await page.route(/\/api\/v1\/delivery\/summary\?/, route => route.fulfill({ json: {
    mine: { counts: { all: Number(watchConfirmed), ready: Number(watchConfirmed) }, coverage: coverage() },
  } }))
  await connect(page)
  const main = page.getByRole('main')
  const ready = main.getByRole('button', { name: /^待合并/ })
  const refresh = main.getByRole('button', { name: /^(刷新缓存|重试列表检查)$/ })
  await ready.click()
  await expect(main.getByText('等待首次列表检查，数量尚未确认')).toBeVisible()
  await expect(ready).not.toContainText('0')

  transition('confirmed')
  await expect(ready).toContainText('0', { timeout: 8000 })
  await expect(main.getByText('0 个产物')).toBeVisible()
  await expect(refresh).toHaveText('刷新缓存')
  await refresh.click()
  await expect(main.getByText('正在检查 SCM 列表，数量待核对')).toBeVisible()
  await expect(refresh).toBeDisabled()
  await expect(ready).not.toContainText('0')

  transition('error')
  await expect(main.getByText('SCM 列表状态异常，保留缓存产物')).toBeVisible({ timeout: 8000 })
  await expect(ready).not.toContainText('0')
  await expect(main.getByText('当前数量未知')).toBeVisible()
  await expect(refresh).toHaveCount(1)
  await expect(refresh).toHaveText('重试列表检查')
  await refresh.click()
  await expect(main.getByText('正在检查 SCM 列表，数量待核对')).toBeVisible()

  await page.clock.fastForward(15_000)
  await expect(main.getByText('SCM 列表检查尚未完成，数量待核对')).toBeVisible()
  await expect(refresh).toHaveCount(1)
  await expect(refresh).toHaveText('重试列表检查')
  await refresh.click()
  await expect(main.getByText('正在检查 SCM 列表，数量待核对')).toBeVisible()

  transition('confirmed')
  await expect(ready).toContainText('0', { timeout: 8000 })
  await expect(main.getByText('0 个产物')).toBeVisible()
  await expect(main.getByText('SCM 列表状态异常，保留缓存产物')).toBeHidden()
  await expect(refresh).toHaveText('刷新缓存')
  await expect(refresh).toBeEnabled()

  // A Watch completion changes readiness without another Discovery status transition.
  watchConfirmed = true
  await expect(main.getByText(watched.title, { exact: true })).toBeVisible({ timeout: 8000 })
  await expect(ready).toContainText('1')
})

test('uses merge readiness coverage independently of incomplete review coverage', async ({ page }) => {
  const confirmed = { state: 'confirmed', confirmed_zero: true }
  const partial = { state: 'partial', confirmed_zero: false }
  await page.route(/\/api\/v1\/delivery(?:\?|\/summary|$)/, route => {
    if (new URL(route.request().url()).pathname.endsWith('/summary')) {
      const counts = { all: 1, open: 1, ready: 0, pending: 0, feedback: 0, unrequested: 0, unconfirmed: 0, sync: 0 }
      return route.fulfill({ json: {
        mine: { counts, coverage: partial, ready_coverage: confirmed },
        review: { counts: { ...counts, open: 0 }, coverage: partial, ready_coverage: confirmed },
        all: { counts, coverage: partial, ready_coverage: confirmed },
      } })
    }
    return route.fulfill({ json: { items: [], next_cursor: '', coverage: confirmed } })
  })
  await connect(page)
  const main = page.getByRole('main')
  const ready = main.getByRole('button', { name: /^待合并/ })
  await ready.click()
  await expect(ready).toContainText('0')
  await expect(main.getByText('0 个产物')).toBeVisible()
  await expect(main.getByRole('button', { name: /^未请求 Review/ })).not.toContainText('0')

  await page.goto('/#/overview?homeScope=mine&homeDelivery=ready')
  const overviewReady = main.getByRole('button', { name: /可合并的我的交付/ })
  await expect(overviewReady).toContainText('0')
  await expect(main.getByRole('button', { name: /指派给我评审/ })).toContainText('未知')
  await expect(main.getByRole('tabpanel', { name: '代码交付' }).getByText('没有符合当前筛选的产物')).toBeVisible()
})

test('the overview review shortcut opens the filtered ledger with its coverage intact', async ({ page }) => {
  let coverage = { state: 'partial', confirmed_zero: false }
  const counts = { all: 9, open: 9, ready: 0, pending: 9, feedback: 0, unrequested: 0, unconfirmed: 0, sync: 0 }
  const artifacts = Array.from({ length: counts.all }, (_, index) => ({
    id: 'A_count-' + index, title: '已缓存的评审 ' + index, uri: 'https://fixture.invalid/team/repo/-/merge_requests/' + (index + 1),
    project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked', observation_supported: true,
    delivery: { freshness: 'fresh', merge: 'open', review: 'pending', review_assignment: 'assigned', verification: 'unknown', deployment: 'unconfirmed' },
  }))
  await page.route('**/api/v1/discovery', route => route.fulfill({ json: { items: [
    { provider: 'gitlab', configured: true, discovery_enabled: true, status: 'synced', last_success_at: new Date().toISOString() },
  ] } }))
  await page.route(/\/api\/v1\/delivery(?:\?|\/summary|$)/, route => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/summary')) {
      const scope = { counts, coverage }
      return route.fulfill({ json: { mine: scope, review: scope, all: scope } })
    }
    const limit = Number(url.searchParams.get('limit')) || 25
    return route.fulfill({ json: { items: artifacts.slice(0, limit), next_cursor: limit < artifacts.length ? 'next' : '', coverage } })
  })
  await connect(page)
  await page.goto('/#/overview')
  const main = page.getByRole('main')
  const review = main.getByRole('button', { name: /指派给我评审/ })
  await review.click()
  await expect(page).toHaveURL('/#/delivery?audience=review&view=open')
  await expect(main.getByRole('button', { name: /^指派给我评审/ })).toHaveAttribute('aria-pressed', 'true')
  await expect(main.getByText('9 项缓存产物 · 总数待核对', { exact: true })).toBeVisible()

  coverage = { state: 'confirmed', confirmed_zero: false }
  await page.reload()
  await expect(main.getByText('9 个产物', { exact: true })).toBeVisible()
})

test('verification detail distinguishes a historical observation from current applicability', async ({ page }) => {
  let freshness = 'stale'
  const id = 'A_cached-proof'
  const artifact = {
    id, title: '保留上次版本证明的交付', uri: 'https://fixture.invalid/team/repo/-/merge_requests/12',
    snapshot: { revision: 'cached-head' }, labels: [], discovery_reasons: ['owned'],
    project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked', observation_supported: true,
    delivery: { merge: 'open', review: 'approved', verification: 'passed', deployment: 'unconfirmed' },
  }
  const record = {
    id: 'V_cached-proof', target: id, target_refs: [id], kind: 'independent_review', applicability: 'current',
    verdict: 'passed', summary: '已核对上次确认版本', independence: 'reported',
    subject: { uri: artifact.uri, revision: artifact.snapshot.revision, scope: 'full_diff' },
    reviewer: {}, details: {}, evidence: [], evidence_refs: [], findings: [],
  }
  const cached = () => ({ ...artifact, delivery: { ...artifact.delivery, freshness } })
  await page.route(/\/api\/v1\/delivery\?/, route => route.fulfill({ json: { items: [cached()], next_cursor: '' } }))
  await page.route('**/api/v1/artifacts/' + id, route => route.fulfill({ json: cached() }))
  await page.route(/\/api\/v1\/verifications\?target=/, route => route.fulfill({ json: {
    items: new URL(route.request().url()).searchParams.has('kind') ? [] : [record], next_cursor: '',
  } }))
  await page.route('**/api/v1/verifications/' + record.id, route => route.fulfill({ json: record }))
  await connect(page)
  const row = page.getByRole('row', { name: new RegExp(artifact.title) })
  await row.getByText(artifact.title).click()
  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer.getByText('历史证据 · 待核对', { exact: true })).toBeVisible()
  await drawer.getByRole('button', { name: /独立代码 Review/ }).click()
  const verification = page.getByRole('dialog').filter({ hasText: record.summary })
  await expect(verification.getByText('历史证据 · 待核对', { exact: true })).toBeVisible()
  await expect(verification.getByText('当前版本适用', { exact: true })).toHaveCount(0)
  await expect(verification.getByText('记录结论：通过', { exact: true })).toBeVisible()

  freshness = 'fresh'
  await page.reload()
  await expect(verification.getByText('当前版本适用', { exact: true })).toBeVisible()
})

test('bulk management keeps existing Work bindings while following newly selected artifacts', async ({ page, request }) => {
  const workResponse = await request.post('/api/v1/work', { headers, data: { title: '已有的持续跟进责任' } })
  expect(workResponse.ok()).toBeTruthy()
  const work = await workResponse.json()
  const existingResponse = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://delivery-ui.example.org/bulk-manage/already-managed', title: '批量启用 · 已有接续工作',
    management_mode: 'managed', primary_followup_kind: 'work', primary_followup_ref: work.id,
  } })
  const trackedResponse = await request.post('/api/v1/artifacts', { headers, data: {
    uri: 'https://delivery-ui.example.org/bulk-manage/previously-tracked', title: '批量启用 · 尚未持续跟进',
  } })
  expect(existingResponse.ok()).toBeTruthy()
  expect(trackedResponse.ok()).toBeTruthy()
  const existing = await existingResponse.json()
  const tracked = await trackedResponse.json()
  expect(tracked.primary_followup_ref).toBeFalsy()
  await connect(page)
  await page.goto('/#/delivery?audience=all&q=' + encodeURIComponent('批量启用'))
  const main = page.getByRole('main')
  const choices = await Promise.all([existing, tracked].map(async artifact => {
    const checkbox = main.getByRole('row', { name: new RegExp(artifact.title) }).getByRole('checkbox')
    await expect(checkbox).toBeVisible()
    return checkbox
  }))
  await choices[0].check()
  await choices[1].check()
  await main.getByRole('button', { name: '设为持续跟进' }).click()
  await main.getByRole('button', { name: '确认跟进' }).click()
  await expect(choices[1]).not.toBeChecked()

  const after = await Promise.all([existing, tracked].map(async artifact => {
    const response = await request.get('/api/v1/artifacts/' + artifact.id, { headers })
    return response.json()
  }))
  expect(after[0]).toMatchObject({ revision: existing.revision, primary_followup_kind: 'work', primary_followup_ref: work.id })
  expect(after[1]).toMatchObject({ management_mode: 'managed', primary_followup_kind: 'artifact', primary_followup_ref: tracked.id })
  await choices[0].check()
  await choices[1].check()
  await expect(main.getByText('所选产物均已持续跟进')).toBeVisible()
  await expect(main.getByRole('button', { name: '设为持续跟进' })).toHaveCount(0)
})
