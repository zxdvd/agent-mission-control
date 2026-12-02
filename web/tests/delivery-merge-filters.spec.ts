import { expect, test, type Page } from '@playwright/test'

const token = 'browser-test-token'

function artifact(name: string, merge: string, platform = 'gitlab', historical = false) {
  return {
    id: `A_${name}`, title: name, uri: `https://fixture.invalid/team/repo/${name}`, historical, platform,
    project: 'team/repo', kind: platform === 'gitlab' ? 'gitlab_mr' : 'gerrit_change',
    management_mode: 'tracked', observation_supported: true,
    delivery: { freshness: 'fresh', merge, review: 'approved', verification: 'unknown', deployment: 'unconfirmed' },
  }
}

async function connect(page: Page, path: string) {
  await page.goto(path)
  const connection = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await connection.getByLabel('API 令牌').fill(token)
  await connection.getByRole('button', { name: /连接|保存|登录/ }).click()
  await expect(connection).toBeHidden()
}

async function deliveryFixture(page: Page) {
  const items = [artifact('Open patch', 'open'), artifact('Merged patch', 'merged'), artifact('Unknown patch', 'unknown'),
    artifact('Merged Gerrit patch', 'merged', 'gerrit'), artifact('Other merge', 'merged'),
    artifact('Archived merge patch', 'merged', 'gitlab', true)]
  await page.route(/\/api\/v1\/delivery\?/, route => {
    const params = new URL(route.request().url()).searchParams
    const view = params.get('view') || 'all'
    const requiredState = ({ open: 'open', ready: 'open', merged: 'merged', unconfirmed: 'merged' } as Record<string, string>)[view]
    const merge = params.get('merge')
    const platform = params.get('platform')
    const term = params.get('q')
    const matching = items.filter(item =>
      (!item.historical || (view === 'all' && params.get('audience') === 'all')) &&
      (!requiredState || item.delivery.merge === requiredState) &&
      (!merge || item.delivery.merge === merge) &&
      (!platform || item.platform === platform) &&
      (!term || item.title.includes(term)))
    return route.fulfill({ json: { items: matching, next_cursor: '', coverage: { state: 'confirmed' } } })
  })
}

test('Advanced Merged and the Merged shortcut find the same scoped artifacts', async ({ page }) => {
  await deliveryFixture(page)
  const path = '/#/delivery?audience=mine&platform=gitlab&q=patch&sort=title&compact=1'
  await connect(page, path)

  const main = page.getByRole('main')
  const rows = main.getByRole('row').filter({ hasText: /patch|merge/i })
  const more = main.getByLabel('更多快捷视图')
  await expect(rows).toHaveText([/Open patch/])
  await main.getByRole('button', { name: /^筛选/ }).click()
  await main.getByLabel('合并筛选').selectOption('merged')
  await expect(rows).toHaveText([/Merged patch/])
  await expect(more).toHaveValue('merged')
  await expect(main.getByLabel('来源筛选')).toHaveValue('gitlab')
  await expect(main.getByLabel('搜索产物')).toHaveValue('patch')

  await page.goto(path)
  await more.selectOption('merged')
  await expect(rows).toHaveText([/Merged patch/])
  await expect(more).toHaveValue('merged')
  await expect(main.getByRole('button', { name: /^我的交付/ })).toHaveAttribute('aria-pressed', 'true')
  await expect(main.getByLabel('搜索产物')).toHaveValue('patch')
  await expect(main.getByLabel('排序')).toHaveValue('title')
  await expect(main.getByRole('button', { name: '舒适' })).toBeVisible()
})

test('the most recent lifecycle selection clears a conflicting shortcut or filter', async ({ page }) => {
  await deliveryFixture(page)
  await connect(page, '/#/delivery?audience=mine&view=ready&platform=gitlab&q=patch')

  const main = page.getByRole('main')
  const rows = main.getByRole('row').filter({ hasText: 'patch' })
  const ready = main.getByRole('button', { name: /^待合并/ })
  const merge = main.getByLabel('合并筛选')
  await expect(rows).toHaveText([/Open patch/])
  await expect(ready).toHaveAttribute('aria-pressed', 'true')
  await main.getByRole('button', { name: /^筛选/ }).click()

  await merge.selectOption('merged')
  await expect(rows).toHaveText([/Merged patch/])
  await expect(page).not.toHaveURL(/view=ready/)

  await ready.click()
  await expect(rows).toHaveText([/Open patch/])
  await expect(merge).toHaveValue('')
  await expect(main.getByLabel('来源筛选')).toHaveValue('gitlab')

  await merge.selectOption('unknown')
  await expect(rows).toHaveText([/Unknown patch/])
  await expect(ready).toHaveAttribute('aria-pressed', 'false')

  await main.getByLabel('更多快捷视图').selectOption('merged')
  await expect(rows).toHaveText([/Merged patch/])
  await expect(merge).toHaveValue('')
})

test('Delivery bookmarks recover a conflicting lifecycle view and preserve an explicit history filter', async ({ page }) => {
  await deliveryFixture(page)
  const path = '/#/delivery?audience=all&platform=gitlab&q=patch&merge=merged'
  await connect(page, `${path}&view=open`)

  const main = page.getByRole('main')
  const rows = main.getByRole('row').filter({ hasText: 'patch' })
  const more = main.getByLabel('更多快捷视图')
  await expect(rows).toHaveText([/Merged patch/])
  await expect(more).toHaveValue('merged')
  await page.reload()
  await expect(rows).toHaveText([/Merged patch/])

  await page.goto(`${path}&view=all`)
  await expect(rows).toHaveText([/Merged patch/, /Archived merge patch/])
  await expect(main.getByRole('button', { name: '全部', exact: true })).toHaveAttribute('aria-pressed', 'true')

  await page.goto(`${path}&view=unconfirmed`)
  await expect(rows).toHaveText([/Merged patch/])
  await expect(main.getByRole('button', { name: /^部署未确认/ })).toHaveAttribute('aria-pressed', 'true')
})
