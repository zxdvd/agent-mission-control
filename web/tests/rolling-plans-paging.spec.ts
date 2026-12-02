import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

test('rolling plans keep the current plan in view while paging through upcoming plans', async ({ page, request }) => {
  const today = new Date()
  const day = (offset: number) => new Date(today.getTime() + offset * 86400000).toISOString().slice(0, 10)
  async function addPlan(title: string, scope: string, start: string, end: string, status: string) {
    const response = await request.post('/api/v1/plans', { headers, data: {
      title, scope, period_start: start, period_end: end, status,
    } })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }

  const weekly = await addPlan('当前正在推进的周计划', 'week', day(-1), day(5), 'active')
  const entry = await request.post(`/api/v1/plans/${weekly.id}/entries`, { headers, data: {
    title: '查看本周要验收的成果', status: 'committed',
  } })
  expect(entry.ok(), await entry.text()).toBeTruthy()

  for (let index = 0; index < 16; index++) {
    await addPlan(`晚建的未来周计划 ${index}`, 'week', day(7 + index * 7), day(13 + index * 7), index % 2 ? 'draft' : 'active')
  }
  await addPlan('当前正在推进的月计划', 'month', day(-1), day(25), 'active')

  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto('/#/plans')
  const main = page.getByRole('main')
  const currentWeek = main.getByRole('heading', { name: '当前正在推进的周计划' })
  await expect(currentWeek).toBeVisible()
  await expect(main.getByText('查看本周要验收的成果', { exact: true })).toBeVisible()
  const oldestUpcoming = main.getByText('晚建的未来周计划 0', { exact: true })
  await expect(oldestUpcoming).toHaveCount(0)

  await main.getByRole('button', { name: '下一页' }).click()
  await expect(oldestUpcoming).toBeVisible()
  await expect(currentWeek).toBeVisible()
  await expect(main.getByRole('button', { name: /^当前正在推进的周计划/ })).toHaveCount(0)
  await page.reload()
  await expect(currentWeek).toBeVisible()
  await expect(oldestUpcoming).toBeVisible()

  await main.getByRole('button', { name: '本月', exact: true }).click()
  await expect(main.getByRole('heading', { name: '当前正在推进的月计划' })).toBeVisible()
  await expect(currentWeek).toHaveCount(0)
})
