import { expect, test, type APIRequestContext, type Page } from '@playwright/test'

const headers = { Authorization: 'Bearer browser-test-token' }

async function post(request: APIRequestContext, path: string, data: object) {
  const response = await request.post('/api/v1' + path, { headers, data })
  expect(response.ok(), await response.text()).toBeTruthy()
  return response.json()
}

async function openProject(page: Page, id: string) {
  await page.addInitScript(() => sessionStorage.setItem('pmc.apiToken', 'browser-test-token'))
  await page.goto('/#/missions/mission/' + id)
  return page.getByRole('dialog', { name: '目标与项目详情' })
}

test('project categories collapse and move the existing Work at either level or directly under the project', async ({ page, request }) => {
  const project = await post(request, '/missions', { kind: 'project', title: '工作分类验收' })
  const work = await post(request, '/work', { mission_id: project.id, title: '私聊交付样单' })
  const drawer = await openProject(page, project.id)
  const direct = drawer.getByRole('region', { name: '项目直属' })
  await expect(direct.getByText(work.title)).toBeVisible()
  for (const [title, parent] of [['飞书接入', '项目'], ['连接配置', '飞书接入']]) {
    await drawer.getByRole('button', { name: '新建分类' }).click()
    await drawer.getByLabel('上级', { exact: true }).selectOption({ label: parent })
    await drawer.getByLabel('分类名称').fill(title)
    await drawer.getByRole('button', { name: '保存分类' }).click()
    await expect(drawer.locator('summary').filter({ hasText: title })).toBeVisible()
  }
  const major = drawer.locator('details').filter({ has: page.locator('summary', { hasText: '飞书接入' }) })
  const minor = major.locator('details')
  async function move(label: string) {
    await drawer.getByRole('group', { name: work.title + ' ' + work.id, exact: true }).getByRole('button', { name: '移动', exact: true }).click()
    await drawer.getByLabel('移至').selectOption({ label })
    await drawer.getByRole('button', { name: '保存归属' }).click()
  }
  await move('飞书接入')
  await expect(major.getByText(work.title)).toBeVisible()
  await expect(minor.getByText(work.title)).toHaveCount(0)
  await move('飞书接入 → 连接配置')
  await expect(minor.getByText(work.title)).toBeVisible()
  await minor.locator('summary').click()
  await expect(minor.getByText(work.title)).toBeHidden()
  await minor.locator('summary').click()
  await move('项目直属')
  await expect(direct.getByText(work.title)).toBeVisible()
  await direct.getByRole('button', { name: new RegExp(work.title + '.*' + work.id) }).first().click()
  await expect(page).toHaveURL(new RegExp('/work/' + work.id + '$'))
})

test('Manager moves the original Work inside the selected project and can move it back after refresh', async ({ page, request }) => {
  const project = await post(request, '/missions', { kind: 'project', title: '消息接入试点' })
  const other = await post(request, '/missions', { kind: 'project', title: '另一个接入项目' })
  const title = '私聊收发'
  const item = await post(request, '/work', { mission_id: project.id, title })
  const namesake = await post(request, '/work', { mission_id: other.id, title })
  const groupPath = (id: string) => '/missions/' + id + '/work-groups'
  const major = await post(request, groupPath(project.id), { title: '飞书接入' })
  const minor = await post(request, groupPath(project.id), { title: '连接配置', parent_id: major.id })
  const mr = await post(request, '/artifacts', { title: '收发回执', uri: 'https://gitlab.example.invalid/chat/-/merge_requests/46', work_id: item.id, relation: 'produces' })
  const note = await post(request, '/updates', { target_type: 'work', target_id: item.id, kind: 'fact', summary: '原卡交付回执' })
  const read = async (path: string) => {
    const result = await request.get('/api/v1' + path, { headers })
    expect(result.ok(), await result.text()).toBeTruthy()
    return result.json()
  }
  const drawer = await openProject(page, project.id)
  await expect(drawer.getByText(title, { exact: true })).toBeVisible()
  await page.getByRole('button', { name: '打开 Manager Chat', exact: true }).last().click()
  const floating = page.getByRole('dialog', { name: 'Manager Chat', exact: true })
  async function say(where: typeof floating, text: string, reply: string) {
    await where.getByRole('textbox', { name: 'Manager 消息' }).fill(text)
    await where.getByRole('button', { name: '发送消息', exact: true }).click()
    await expect(where.getByRole('article', { name: text, exact: true }).last()).toContainText(reply, { timeout: 10000 })
  }
  await say(floating, '这个项目怎么整理？先给一条可应用的建议。', '建议将「私聊收发」(' + item.id + ')')
  const suggestion = (await read('/manager/chat')).items.at(-1)
  expect(suggestion.action.group_proposal).toEqual({ work_id: item.id, group_id: minor.id })
  expect((await read(groupPath(project.id))).work[0].group_id).toBe('')
  await say(floating, '把私聊收发移到飞书接入→连接配置', '(' + item.id + ') 的归属已保存为 飞书接入 → 连接配置')
  await floating.getByRole('button', { name: '最小化 Manager Chat' }).click()
  const sub = drawer.locator('details').filter({ has: page.locator('summary', { hasText: '飞书接入' }) }).locator('details')
  await expect(sub.getByText(title)).toBeVisible()
  const moved = await read(groupPath(project.id))
  expect(moved.work.map((row: {id: string; group_id: string}) => [row.id, row.group_id])).toEqual([[item.id, minor.id]])
  await sub.getByRole('button', { name: new RegExp('^私聊收发.*' + item.id) }).click()
  await expect(page).toHaveURL(new RegExp('/work/' + item.id + '$'))
  const original = await read('/work/' + item.id)
  expect(original.artifacts.map((a: { artifact_id: string }) => a.artifact_id)).toContain(mr.id)
  expect((await read('/updates?target_type=work&target_id=' + item.id)).items.map((row: { id: string }) => row.id)).toEqual([note.id])
  await page.goto('/#/manager')
  await page.reload()
  await say(page.getByRole('main'), '这条移回项目', '(' + item.id + ') 的归属已保存为 项目直属')
  await page.goto('/#/missions/mission/' + project.id)
  await expect(drawer.getByRole('region', { name: '项目直属' }).getByText(title)).toBeVisible()
  expect((await read(groupPath(other.id))).work[0]).toMatchObject({ id: namesake.id, group_id: '' })
  await page.getByRole('button', { name: '打开 Manager Chat', exact: true }).last().click()
  await say(floating, '这个项目怎么整理？先给一条可应用的建议。', '建议将「私聊收发」(' + item.id + ')')
  await say(floating, '应用刚才那一条归类建议。', '(' + item.id + ') 的归属已保存为 飞书接入 → 连接配置')
  expect((await read(groupPath(project.id))).work[0]).toMatchObject({ id: item.id, group_id: minor.id })
  expect((await read('/runs?target_kind=work&target=' + item.id)).items).toHaveLength(0)
})
