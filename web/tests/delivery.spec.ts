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
    const blockedByMineFilters = params.get('view') !== 'all' || ['q', 'project', 'platform', 'cursor'].some(key => params.has(key))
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
  await main.getByRole('button', { name: /^待我评审/ }).click()

  await expect(main.getByText(assigned.title, { exact: true })).toBeVisible()
  await expect(selection).not.toBeChecked()
  await expect(main.getByLabel('搜索产物')).toHaveValue('')
  await expect(main.getByRole('button', { name: /^全部 / })).toHaveAttribute('aria-pressed', 'true')
  await expect(page).toHaveURL(/#\/delivery\?audience=review&sort=observed&compact=1$/)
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
  await ready.click()
  await expect(main.getByText('正在首次同步，数量尚未确认')).toBeVisible()
  await expect(ready).not.toContainText('0')

  transition('confirmed')
  await expect(ready).toContainText('0', { timeout: 8000 })
  await expect(main.getByText('0 个产物')).toBeVisible()
  await main.getByRole('button', { name: '刷新缓存', exact: true }).click()
  await expect(main.getByText('正在刷新 SCM 缓存，数量待核对')).toBeVisible()
  await expect(ready).not.toContainText('0')

  transition('error')
  await expect(main.getByText('SCM 同步失败，保留缓存产物')).toBeVisible({ timeout: 8000 })
  await expect(ready).not.toContainText('0')
  await expect(main.getByText('当前数量未知')).toBeVisible()

  transition('confirmed')
  await expect(ready).toContainText('0', { timeout: 8000 })
  await expect(main.getByText('0 个产物')).toBeVisible()
  await expect(main.getByText('SCM 同步失败，保留缓存产物')).toBeHidden()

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
  const overviewReady = main.getByRole('button', { name: /待我合并/ })
  await expect(overviewReady).toContainText('0')
  await expect(main.getByRole('button', { name: /待我评审/ })).toContainText('未知')
  await expect(main.getByRole('tabpanel', { name: '代码交付' }).getByText('没有符合当前筛选的产物')).toBeVisible()
})
