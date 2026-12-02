import { expect, test } from '@playwright/test'
import type { Page } from '@playwright/test'

const token = 'browser-test-token'

function prompt(page: Page) {
  return page.getByRole('dialog', { name: '连接 PMC 服务' })
}

async function connect(page: Page) {
  const login = prompt(page)
  await login.getByLabel('API 令牌').fill(token)
  await login.getByRole('button', { name: '连接', exact: true }).click()
  await expect(login).toBeHidden()
}

test('a directly opened tab shares browser login and restores its deep link', async ({ page, context, browser, baseURL, request }) => {
  const response = await request.post('/api/v1/work', {
    headers: { Authorization: `Bearer ${token}` }, data: { title: '新标签直接打开的工作' },
  })
  expect(response.ok(), await response.text()).toBeTruthy()
  const work = await response.json()
  const link = `${baseURL}/#/work/work/${work.id}`

  await page.goto('/#/settings')
  await connect(page)

  const newTab = await context.newPage()
  await newTab.goto(link)
  await expect(newTab.getByRole('dialog', { name: '工作详情' }).getByRole('heading', { name: work.title })).toBeVisible()
  await expect(prompt(newTab)).toBeHidden()

  const otherProfile = await browser.newContext()
  try {
    const otherTab = await otherProfile.newPage()
    await otherTab.goto(link)
    await expect(prompt(otherTab)).toBeVisible()
  } finally {
    await otherProfile.close()
  }
})

test('open tabs follow login and logout without losing an unfinished work form', async ({ page, context, baseURL }) => {
  await page.goto('/#/settings')
  const workTab = await context.newPage()
  await workTab.goto(`${baseURL}/#/work`)
  await expect(prompt(workTab)).toBeVisible()
  await connect(page)
  await expect(prompt(workTab)).toBeHidden()

  await workTab.locator('#topbar').getByRole('button', { name: '新建工作' }).click()
  const draft = workTab.getByLabel('工作标题')
  await draft.fill('跨标签重新登录后应保留的草稿')
  const createLink = workTab.url()

  await page.getByRole('button', { name: '退出登录' }).click()
  await expect(prompt(workTab)).toBeVisible()
  await expect(workTab).toHaveURL(createLink)
  await connect(page)
  await expect(prompt(workTab)).toBeHidden()
  await expect(draft).toHaveValue('跨标签重新登录后应保留的草稿')
})

test('a legacy tab token upgrades once and cannot restore a logged-out browser session', async ({ page, context, baseURL }) => {
  const setLegacyToken = (credential: string) => window.sessionStorage.setItem('pmc.apiToken', credential)
  await page.addInitScript(setLegacyToken, token)
  await page.goto('/#/settings')
  const logout = page.getByRole('button', { name: '退出登录' })
  await expect(logout).toBeVisible()
  await expect(prompt(page)).toBeHidden()
  expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toContain(token)

  await logout.click()
  await expect(prompt(page)).toBeVisible()
  const staleTab = await context.newPage()
  await staleTab.addInitScript(setLegacyToken, token)
  await staleTab.goto(`${baseURL}/#/settings`)
  await expect(prompt(staleTab)).toBeVisible()
  expect(await staleTab.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toContain(token)
})
