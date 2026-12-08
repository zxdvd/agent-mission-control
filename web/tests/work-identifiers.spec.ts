import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

test('Work searches keep exact external identifiers after the handoff changes', async ({ page, request }) => {
  const created = await request.post('/api/v1/work', { headers, data: {
    title: '内部集成服务的正式交付',
    continuation_md: '原单 LICODE-992801，AR 7493200848。等待旧版灰度。'
  } })
  expect(created.ok(), await created.text()).toBeTruthy()
  const work = await created.json()
  const changed = await request.patch('/api/v1/work/' + work.id, { headers, data: {
    expected_revision: work.revision, continuation_md: '生产账号走完真实任务'
  } })
  expect(changed.ok(), await changed.text()).toBeTruthy()

  await page.goto('/#/work')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()

  await page.keyboard.press('Control+k')
  const search = page.getByRole('dialog', { name: '全局搜索' })
  await search.getByRole('combobox').fill('AR 7493200848')
  await search.getByText(work.title, { exact: true }).click()
  const detail = page.getByRole('dialog', { name: '工作详情' })
  await expect(detail.getByRole('heading', { name: work.title, exact: true })).toBeVisible()
  await expect(detail.getByRole('heading', { name: '下一步', exact: true })).toBeHidden()
  await detail.getByRole('button', { name: '动态与运行', exact: true }).click()
  const handoff = detail.locator('section').filter({ has: page.getByRole('heading', { name: '上次记录的交接', exact: true }) })
  await expect(handoff).toContainText('生产账号走完真实任务')
  await expect(handoff).not.toContainText('等待旧版灰度')
  await detail.getByRole('button', { name: '关闭详情' }).click()

  const workSearch = page.getByLabel('搜索工作事项')
  await workSearch.fill('licode-992801')
  await workSearch.press('Enter')
  await expect(page).toHaveURL(/q=licode-992801/)
  await expect(page.getByRole('main').getByRole('button', { name: new RegExp(work.title) })).toBeVisible()
})
