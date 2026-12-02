import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

async function post(request: APIRequestContext, path: string, data: object) {
  const response = await request.post('/api/v1' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function open(page: Page, route: string) {
  await page.addInitScript((credential) => window.sessionStorage.setItem('pmc.apiToken', credential), token)
  await page.goto(route)
}

test('rolling plans can open all related goals without including unrelated goals', async ({ page, request }) => {
  const today = new Date().toISOString().slice(0, 10)
  const plan = await post(request, '/plans', {
    title: '关联目标分页计划', scope: 'week', status: 'active', period_start: today, period_end: today,
  })
  const entries = '/plans/' + plan.id + '/entries'
  const oldest = await post(request, '/missions', { title: 'Zulu 通过工作关联的项目', kind: 'project' })
  const work = await post(request, '/work', { title: '间接关联的工作', mission_id: oldest.id })
  await post(request, entries, { target_type: 'work', target_id: work.id })
  for (let index = 0; index < 30; index++) {
    const mission = await post(request, '/missions', { title: `关联目标 ${index}` })
    await post(request, entries, { target_type: 'mission', target_id: mission.id })
    if (index === 29) await post(request, entries, { target_type: 'mission', target_id: mission.id })
  }
  const unrelated = await post(request, '/missions', { title: '不属于该计划的目标' })

  await open(page, '/#/plans')
  const main = page.getByRole('main')
  await expect(main.getByRole('heading', { name: '关联目标分页计划' })).toBeVisible()
  await main.locator('.panel').filter({ has: page.getByRole('heading', { name: '关联目标', exact: true }) }).getByRole('button', { name: '全部', exact: true }).click()
  await expect(page).toHaveURL(new RegExp(`/missions\\?plan_id=${plan.id}$`))
  await expect(main.getByRole('button', { name: new RegExp(unrelated.title) })).toHaveCount(0)
  await expect(main.getByRole('button', { name: new RegExp(oldest.title) })).toHaveCount(0)
  await main.getByRole('button', { name: '下一页' }).click()
  await expect(main.locator('.mission-list').getByRole('button')).toHaveCount(1)
  await expect(main.getByRole('button', { name: new RegExp(oldest.title) })).toHaveCount(1)
  await expect(main.getByRole('button', { name: new RegExp(unrelated.title) })).toHaveCount(0)
  await page.reload()
  await expect(main.getByRole('button', { name: new RegExp(oldest.title) })).toBeVisible()
  await main.getByRole('button', { name: '清除关联计划筛选' }).click()
  await expect(main.getByRole('button', { name: new RegExp(unrelated.title) })).toBeVisible()
})

test('a project can browse and open children beyond the first page', async ({ page, request }) => {
  const project = await post(request, '/missions', { title: '下级目标分页项目', kind: 'project' })
  const oldest = await post(request, '/missions', { title: '首个下级目标', parent_id: project.id })
  for (let index = 0; index < 30; index++) {
    await post(request, '/missions', { title: `下级目标 ${index}`, parent_id: project.id })
  }
  await post(request, '/missions', { title: '孙级目标', parent_id: oldest.id })
  await post(request, '/missions', { title: '无关目标' })

  await open(page, '/#/missions/mission/' + project.id)
  const drawer = page.getByRole('dialog', { name: '目标与项目详情' })
  const children = drawer.locator('section').filter({ has: page.getByRole('heading', { name: '下级目标', exact: true }) })
  const oldestLink = children.getByRole('button', { name: oldest.title })
  await expect(children.getByRole('button', { name: '下级目标 29' })).toBeVisible()
  await expect(oldestLink).toHaveCount(0)
  await children.getByRole('button', { name: '下一页' }).click()
  await expect(oldestLink).toBeVisible()
  await expect(children.getByRole('button', { name: /孙级目标|无关目标/ })).toHaveCount(0)
  await oldestLink.click()
  await expect(drawer.getByRole('heading', { name: oldest.title })).toBeVisible()
  await drawer.getByRole('button', { name: /返回 下级目标分页项目/ }).click()
  await expect(oldestLink).toBeVisible()
})
