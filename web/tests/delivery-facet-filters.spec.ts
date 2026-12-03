import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }
const cases = [
  { view: 'feedback', shortcut: /有意见/, field: 'review', label: '外部评审筛选', preset: 'feedback', choice: 'pending' },
  { view: 'unconfirmed', shortcut: /部署未确认/, field: 'deployment', label: 'staging 部署筛选', preset: 'unconfirmed', choice: 'confirmed' },
  { view: 'sync', shortcut: /同步待核对/, field: 'freshness', label: '同步筛选', preset: 'issues', choice: 'fresh' },
]

for (const { view, shortcut, field, label, preset, choice } of cases) {
  test(`${field} selections replace only a conflicting shortcut or facet`, async ({ page }) => {
    const record = {
      project: 'team/repo', kind: 'gitlab_mr', management_mode: 'tracked', observation_supported: true,
      delivery: { merge: view === 'unconfirmed' ? 'merged' : 'open', review: 'approved', freshness: 'fresh', verification: 'unknown', deployment: 'unconfirmed' },
    }
    const items = [preset, choice].map(value => ({
      ...record, id: `A_facet-${value}`, title: `Facet patch ${value}`, uri: `https://fixture.invalid/team/repo/${value}`,
      delivery: { ...record.delivery, [field]: value === 'issues' ? 'stale' : value },
    }))
    await page.route(/\/api\/v1\/delivery\?/, route => {
      const params = new URL(route.request().url()).searchParams
      const matching = items.filter((item, index) => {
        const value = index === 0 ? preset : choice
        const selected = params.get('view')
        return (!params.has(field) || value === params.get(field)) && (selected !== view || value === preset) &&
          (selected !== 'open' || item.delivery.merge === 'open')
      })
      return route.fulfill({ json: { items: matching, next_cursor: '', coverage: { state: 'confirmed' } } })
    })

    const bookmark = `/#/delivery?audience=mine&view=${view}&platform=gitlab&q=patch&sort=title&environment=staging`
    await page.goto(bookmark)
    const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
    await login.getByLabel('API 令牌').fill(token)
    await login.getByRole('button', { name: '连接', exact: true }).click()
    const main = page.getByRole('main')
    const rows = main.getByRole('row').filter({ hasText: /Facet patch/ })
    const facet = main.getByLabel(label)
    await expect(rows).toHaveText([new RegExp(`Facet patch ${preset}`)])
    await main.getByRole('button', { name: /^筛选/ }).click()
    await facet.selectOption(choice)
    await expect(rows).toHaveText([new RegExp(`Facet patch ${choice}`)])
    await expect(main.getByLabel('来源筛选')).toHaveValue('gitlab')
    await expect(main.getByLabel('搜索产物')).toHaveValue('patch')
    await expect(main.getByLabel('排序')).toHaveValue('title')

    if (view === 'sync') await main.getByLabel('更多快捷视图').selectOption(view)
    else await main.getByRole('button', { name: shortcut }).click()
    await expect(facet).toHaveValue('')
    await expect(rows).toHaveText([new RegExp(`Facet patch ${preset}`)])

    await facet.selectOption(preset)
    await expect(facet).toHaveValue(preset)
    await expect(page).toHaveURL(new RegExp(`view=${view}`))
    await expect(rows).toHaveText([new RegExp(`Facet patch ${preset}`)])

    await page.goto(`${bookmark}&${field}=${choice}`)
    await expect(rows).toHaveText([new RegExp(`Facet patch ${choice}`)])
  })
}

test('changing a rollback shortcut to confirmed deployment finds the saved environment evidence', async ({ page, request }) => {
  const term = 'Deployment filter parity'
  for (const [id, verdict] of [[8031, 'rolled_back'], [8032, 'confirmed']]) {
    const added = await request.post('/api/v1/artifacts', { headers, data: {
      uri: `https://fixture.invalid/team/repo/-/merge_requests/${id}`, title: `${term} ${verdict}`,
    } })
    expect(added.ok(), await added.text()).toBeTruthy()
    const artifact = await added.json()
    const recorded = await request.post('/api/v1/verifications', { headers, data: {
      target: artifact.id, kind: 'deployment', verdict, environment: 'staging', summary: `${term} ${verdict}`,
      evidence_refs: [`https://fixture.invalid/${id}/deployment`],
    } })
    expect(recorded.ok(), await recorded.text()).toBeTruthy()
  }

  const params = new URLSearchParams({ audience: 'mine', view: 'rollback', platform: 'gitlab', environment: 'staging', q: term })
  await page.goto(`/#/delivery?${params}`)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  const main = page.getByRole('main')
  const rows = main.getByRole('row').filter({ hasText: term })
  await expect(rows).toHaveText([/rolled_back/])
  await main.getByRole('button', { name: /^筛选/ }).click()
  const deployment = main.getByLabel('staging 部署筛选')
  await deployment.selectOption('confirmed')
  await expect(rows).toHaveText([/confirmed/])
  await main.getByLabel('更多快捷视图').selectOption('rollback')
  await expect(deployment).toHaveValue('')
  await expect(rows).toHaveText([/rolled_back/])
})

test('personal review shortcuts replace a previous external review restriction', async ({ page }) => {
  const items = [
    ['A', 'feedback', 'awaiting_review'], ['B', 'pending', 'awaiting_review'],
    ['C', 'feedback', 're_review'], ['F', 'pending', 'unknown'],
  ].map(([id, review, personal_review]) => ({
    id, title: `Patch ${id}`, project: 'team/repo', kind: 'gitlab_mr', uri: `https://fixture.invalid/${id}`,
    delivery: { merge: 'open', review, personal_review, review_assignment: 'assigned', freshness: 'fresh' },
  }))
  await page.route(/\/api\/v1\/delivery\?/, route => {
    const query = new URL(route.request().url()).searchParams
    const matches = items.filter(({ delivery }) =>
      (query.get('view') !== 'pending' || delivery.review === 'pending') &&
      (!query.has('review') || query.get('review') === delivery.review) &&
      (!query.has('personal_review') || query.get('personal_review') === delivery.personal_review))
    return route.fulfill({ json: { items: matches, next_cursor: '' } })
  })
  const bookmark = '/#/delivery?audience=review&view=pending&review=pending&project=team%2Frepo&q=patch&sort=title'
  await page.goto(bookmark)
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()

  const main = page.getByRole('main')
  const awaiting = main.getByRole('button', { name: '待我审', exact: true })
  const rereview = main.getByRole('button', { name: '待我重审', exact: true })
  const rows = main.getByRole('row').filter({ hasText: 'Patch ' })
  await expect(rows).toHaveText([/Patch B/, /Patch F/])
  await expect(awaiting).toBeVisible()
  await awaiting.click()
  await expect(awaiting).toHaveAttribute('aria-pressed', 'true')
  await expect(rows).toHaveText([/Patch A/, /Patch B/])
  const afterClick = new URLSearchParams(page.url().split('?')[1])
  expect(Object.fromEntries(afterClick)).toEqual({
    audience: 'review', view: 'open', personal_review: 'awaiting_review', project: 'team/repo', q: 'patch', sort: 'title',
  })
  await main.getByRole('button', { name: /^筛选/ }).click()
  const external = main.getByLabel('外部评审筛选')
  await expect(external).toHaveValue('')
  await external.selectOption('feedback')
  await expect(main.getByLabel('我的评审筛选')).toHaveValue('awaiting_review')
  await expect(rows).toHaveText([/Patch A/])
  await rereview.click()
  await expect(external).toHaveValue('')
  await expect(main.getByLabel('我的评审筛选')).toHaveValue('re_review')
  await page.reload()
  await expect(rereview).toHaveAttribute('aria-pressed', 'true')
  await expect(rows).toHaveText([/Patch C/])
  await page.goBack()
  await expect(awaiting).toHaveAttribute('aria-pressed', 'true')
  await main.getByRole('button', { name: /^筛选/ }).click()
  await expect(rows).toHaveText([/Patch A/])
  await expect(external).toHaveValue('feedback')
  await expect(main.getByLabel('我的评审筛选')).toHaveValue('awaiting_review')
})
