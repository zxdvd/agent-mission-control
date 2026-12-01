import { expect, test } from '@playwright/test'

const token = 'browser-test-token'
const headers = { Authorization: 'Bearer ' + token }

test('a rolling plan carries forward an entry with its related mission and outcome', async ({ page, request }) => {
  const create = async (path: string, data: Record<string, unknown>) => {
    const response = await request.post('/api/v1' + path, { headers, data })
    expect(response.ok(), await response.text()).toBeTruthy()
    return response.json()
  }
  const mission = await create('/missions', { title: '减少交付接续遗漏', kind: 'goal' })
  const oldPlan = await create('/plans', { title: '上一周期', period_start: '2024-02-05', period_end: '2024-02-11', status: 'closed' })
  const earlier = await create('/plans/' + oldPlan.id + '/entries', { title: '核对重启后的待办', target_type: 'mission', target_id: mission.id })
  const today = new Date()
  const day = (offset: number) => new Date(today.getTime() + offset * 86400000).toISOString().slice(0, 10)
  const plan = await create('/plans', { title: '接续验证周期', period_start: day(-1), period_end: day(5), scope: 'week' })

  await page.goto('/#/plans/plan/' + plan.id + '?period=week')
  const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: /连接|保存|登录/ }).click()
  const drawer = page.getByRole('dialog', { name: '规划详情' })
  await drawer.getByRole('button', { name: '添加条目', exact: true }).click()
  await drawer.getByLabel('条目标题').fill('实测重启接续')
  await drawer.getByLabel('关联类型').selectOption('mission')
  await drawer.getByLabel('关联对象 ID').fill(mission.id)
  await drawer.getByLabel('预期结果').fill('重启后仍能读到未处理输入')
  await drawer.getByLabel('条目状态').selectOption('committed')
  await drawer.getByLabel('上一时间窗口的计划条目 ID').fill(earlier.id)
  await drawer.getByLabel('调整原因').fill('上次没有可用的测试环境')
  await drawer.getByRole('button', { name: '添加条目', exact: true }).click()
  await expect(drawer.getByRole('button', { name: '实测重启接续' })).toBeVisible()
  await expect(drawer).toContainText('重启后仍能读到未处理输入')

  const response = await request.get('/api/v1/plans/' + plan.id + '?include_related_missions=true', { headers })
  expect(response.ok(), await response.text()).toBeTruthy()
  const saved = await response.json()
  expect(saved.entries).toEqual([expect.objectContaining({ status: 'committed', carryover_from: earlier.id, target_id: mission.id })])
  expect(saved.related_missions).toEqual([expect.objectContaining({ id: mission.id })])
  await drawer.getByRole('button', { name: '关闭详情' }).click()
  const main = page.getByRole('main')
  await expect(main.getByRole('button', { name: '减少交付接续遗漏' })).toBeVisible()
})
