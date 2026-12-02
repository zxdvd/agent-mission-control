import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: `Bearer ${token}` }

async function record(request: APIRequestContext, path: string, data: Record<string, string>) {
  const response = await request.post('/api/v1/' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function connect(page: Page) {
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('sidebar counts open records and marks unavailable SCM coverage as unknown', async ({ page, request }) => {
  const before = await (await request.get('/api/v1/navigation/counts', { headers })).json()
  const work = await record(request, 'work', { title: '侧栏计入的工作', status: 'open' })
  await record(request, 'work', { title: '侧栏未计入的工作', status: 'backlog' })
  await record(request, 'attentions', { question: '侧栏待决定事项', target_type: 'work', target_id: work.id })

  await page.goto('/#/overview')
  await connect(page)

  const nav = page.getByRole('navigation', { name: '主导航' })
  await expect(nav.getByRole('button', { name: '总览', exact: true }).getByText(String(before.attentions + 1), { exact: true })).toBeVisible()
  await expect(nav.getByRole('button', { name: '工作事项', exact: true }).getByText(String(before.work + 1), { exact: true })).toBeVisible()
  await expect(nav.getByRole('button', { name: '代码交付', exact: true }).getByText('—', { exact: true })).toBeVisible()
})

test('a preview-format delivery link restores its scope, filter and drawer tab', async ({ page, request }) => {
  const artifact = await record(request, 'artifacts', { title: '预览链接里的产物', uri: 'https://example.invalid/preview-link' })
  const query = new URLSearchParams({ repo: 'stale', verify: 'stale', reviewFilter: 'ready', platform: 'GitLab', sort: 'recent', compact: '1', detailTab: 'verification' })
  await page.goto(`/#delivery/review%3Afeedback/artifact:${artifact.id}?${query}`)
  await connect(page)

  const drawer = page.getByRole('dialog', { name: '产物详情' })
  await expect(drawer.getByRole('tab', { name: '验证证据' })).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  const params = new URLSearchParams(new URL(page.url()).hash.split('?')[1])
  expect(Object.fromEntries(params)).toMatchObject({
    scope: 'review', view: 'feedback', project: 'stale', verification: 'historical', review: 'approved',
    platform: 'gitlab', sort: 'observed', compact: '1',
  })
  await expect(page.getByRole('button', { name: '待我评审', exact: false }).first()).toHaveAttribute('aria-pressed', 'true')
})

test('a preview merged-review link adds a historical merge filter unless one was supplied', async ({ page }) => {
  await page.goto('/#delivery/all?reviewFilter=merged')
  await connect(page)
  await page.getByRole('button', { name: '紧凑', exact: true }).click()
  let params = new URLSearchParams(new URL(page.url()).hash.split('?')[1])
  expect(Object.fromEntries(params)).toMatchObject({ merge: 'merged', review: 'unknown' })

  await page.goto('/#delivery/all?reviewFilter=merged&mergeFilter=open')
  await page.getByRole('button', { name: '紧凑', exact: true }).click()
  params = new URLSearchParams(new URL(page.url()).hash.split('?')[1])
  expect(Object.fromEntries(params)).toMatchObject({ merge: 'open', review: 'unknown' })
})

test('one global search launcher is available in each navigation layout', async ({ page }) => {
  await page.goto('/#/work')
  await connect(page)
  const search = page.getByRole('button', { name: /^(打开)?全局搜索$/ })
  const dialog = page.getByRole('dialog', { name: '全局搜索' })
  for (const width of [1280, 800, 390]) {
    await page.setViewportSize({ width, height: 840 })
    await expect(search).toHaveCount(1)
    await search.click()
    await expect(dialog.getByRole('combobox')).toBeFocused()
    await page.keyboard.press('Escape')
    await expect(dialog).toBeHidden()
  }
  await page.getByRole('button', { name: '打开导航' }).click()
  const menu = page.getByRole('dialog', { name: '主导航菜单' })
  await expect(page.locator('main')).toHaveAttribute('inert', '')
  await menu.getByRole('button', { name: '全局搜索', exact: true }).click()
  await expect(dialog.getByRole('combobox')).toBeFocused()
})

test('Escape restores focus through a search overlay and a directly linked drawer', async ({ page, request }) => {
  const work = await record(request, 'work', { title: '详情覆盖层的键盘焦点' })
  await page.goto(`/#/work/work/${work.id}`)
  await connect(page)
  const drawer = page.getByRole('dialog', { name: '工作详情' })
  const opener = drawer.getByRole('button', { name: /复制工作 ID/ })
  await opener.focus()
  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '全局搜索' })
  const input = search.getByRole('combobox')
  await expect(input).toBeFocused()
  await input.blur()
  await page.keyboard.press('Shift+Tab')
  await expect(search.getByRole('button', { name: '关闭搜索' })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(search).toBeHidden()
  await expect(opener).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(drawer).toBeHidden()
  await expect(page.locator('#content')).toBeFocused()
})
