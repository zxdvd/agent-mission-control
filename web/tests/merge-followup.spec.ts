import { expect, test } from '@playwright/test'
import { execFile, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, rm } from 'node:fs/promises'
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import { startConversationFixture } from './conversation-fixture.mjs'

test('Web, CLI and Manager can wait once for a linked GitLab MR and trace the receipt to its Work', async ({ page, request }) => {
  const root = fileURLToPath(new URL('../../', import.meta.url))
  const dir = await mkdtemp(join(tmpdir(), 'pmc-merge-followup-'))
  const token = 'merge-followup-test-token'
  const headers = { Authorization: 'Bearer ' + token }
  const conversation = await startConversationFixture(dir)
  const openedAt = new Date(Date.now() - 3600_000).toISOString()
  let mergedAt = ''
  const gitlab = createServer((req, res) => {
    const path = new URL(req.url!, 'http://localhost').pathname
    res.setHeader('Content-Type', 'application/json')
    if (req.method !== 'GET') { res.writeHead(405).end(); return }
    if (path.endsWith('/discussions')) { res.end('[]'); return }
    if (path.endsWith('/approvals')) { res.end('{}'); return }
    if (path.endsWith('/merge_requests/8')) {
      res.end(JSON.stringify({ iid: 8, project_id: 64, web_url: mrURL, title: 'Release review',
        state: mergedAt ? 'merged' : 'opened', updated_at: mergedAt || openedAt, merged_at: mergedAt || null, sha: 'abcd' }))
      return
    }
    res.writeHead(404).end()
  })
  gitlab.listen(0, '127.0.0.1')
  await once(gitlab, 'listening')
  const source = 'http://127.0.0.1:' + (gitlab.address() as AddressInfo).port
  const mrURL = source + '/team/release/-/merge_requests/8'
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('PMC_')))
  const app = spawn(join(root, 'bin/pmc-server'), ['--listen', '127.0.0.1:0', '--db', join(dir, 'pmc.db'), '--web-dir', join(root, 'web/dist')], {
    env: { ...env, ...conversation.env, PMC_API_TOKEN: token, PMC_GITLAB_URL: source, PMC_GITLAB_DISCOVERY: 'false', PMC_HC_BIN: join(dir, 'unavailable-hc') },
    stdio: ['ignore', 'ignore', 'pipe'],
  })
  const exited = once(app, 'exit')
  try {
    let base = ''
    for await (const line of createInterface({ input: app.stderr })) {
      const address = line.match(/server listening.*"address":"(127\.0\.0\.1:\d+)"/)?.[1]
      if (address) { base = 'http://' + address; break }
    }
    expect(base).toBeTruthy()
    async function get(path: string) {
      const res = await request.get(base + '/api/v1' + path, { headers })
      expect(res.ok(), await res.text()).toBeTruthy()
      return res.json()
    }
    async function post(path: string, data: object) {
      const res = await request.post(base + '/api/v1' + path, { headers, data })
      expect(res.ok(), await res.text()).toBeTruthy()
      return res.json()
    }
    async function cli(...args: string[]) {
      const { stdout } = await promisify(execFile)(join(root, 'bin/pmc'), ['--server', base, '--json', ...args], {
        env: { ...env, PMC_API_TOKEN: token },
      })
      return JSON.parse(stdout)
    }

    const work = await post('/work', { title: 'Waiting for release review', continuation_md: '核对当前发布清单' })
    const artifact = await post('/artifacts', { uri: mrURL, title: 'Release review', work_id: work.id })
    await post('/artifacts/' + artifact.id + '/refresh', {})
    await expect.poll(async () => (await get('/artifacts/' + artifact.id)).delivery.freshness).toBe('fresh')

    await page.goto(base + '/#/work/work/' + work.id)
    const login = page.getByRole('dialog', { name: '连接 PMC 服务' })
    await login.getByLabel('API 令牌').fill(token)
    await login.getByRole('button', { name: /连接|保存|登录/ }).click()
    const workDetail = page.getByRole('dialog', { name: '工作详情' })
    const row = workDetail.locator('.planning-artifact-row').filter({ hasText: artifact.id })
    await row.getByRole('button', { name: '合入后核对工作' }).click()
    const detail = page.getByRole('dialog', { name: '定时安排详情' })
    await expect(detail.getByRole('heading', { name: '等待 GitLab MR 合入' })).toBeVisible()
    await expect(detail.getByRole('button', { name: work.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: artifact.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '编辑安排' })).toHaveCount(0)
    await detail.getByRole('button', { name: '暂停安排' }).click()
    await detail.getByRole('button', { name: '恢复安排' }).click()
    await detail.getByRole('button', { name: '取消安排' }).click()
    await detail.getByRole('button', { name: '确认取消安排' }).click()
    await expect(detail.getByText('已取消', { exact: true })).toBeVisible()

    const held = await post('/work', { title: 'Separate release responsibility' })
    await post(`/work/${held.id}/artifacts/${artifact.id}`, { relation: 'related' })
    const viaCLI = await cli('schedule', 'add', '--work', held.id, '--when-gitlab-merged', artifact.id)
    expect(viaCLI).toMatchObject({ timing_kind: 'gitlab_merged', timing_spec: artifact.id, target: held.id, state: 'active' })
    const existing = await post('/runs', { target_kind: 'work', target: held.id, prompt: 'Existing manual review' })
    await post('/runs/' + existing.id + '/takeover', {})
    const turn = await post('/manager/chat/messages', { text: '请在 ' + artifact.id + ' 合入后核对 ' + work.id, request_id: 'wait-after-merge' })
    const turnResult = async () => (await get('/manager/chat')).items.find((item: { id: string }) => item.id === turn.id)
    await expect.poll(async () => (await turnResult()).action?.status).toBe('completed')
    expect((await turnResult()).reply).toContain('已安排合入后核对')
    const waiting = (await get('/schedules?state=active&target=' + work.id)).items
    expect(waiting).toHaveLength(1)
    expect(waiting[0]).toMatchObject({ timing_kind: 'gitlab_merged', timing_spec: artifact.id, target: work.id })
    expect((await get('/runs?target=' + work.id)).items).toHaveLength(0)
    await page.goto(base + '/#/schedules')
    const armed = page.getByRole('group').filter({ hasText: work.id }).filter({ has: page.getByRole('switch', { checked: true }) })
    await armed.getByRole('button', { name: '等待 GitLab MR 合入' }).click()
    mergedAt = new Date().toISOString()
    await post('/artifacts/' + artifact.id + '/refresh', {})
    await expect.poll(async () => (await get('/schedules/' + waiting[0].id)).latest_run?.status).toBe('finished')
    const receipt = await get('/schedules/' + waiting[0].id)
    async function managerReads(scheduleID: string, expected: string, id: string) {
      const turn = await post('/manager/chat/messages', { text: '这项合入跟进的核对回执是什么？', request_id: id, focus: { kind: 'schedule', id: scheduleID } })
      await expect.poll(async () => (await get('/manager/chat')).items.find((item: { id: string }) => item.id === turn.id)?.reply).toBe(expected)
    }
    await managerReads(viaCLI.id, held.id + ' · ' + artifact.id + ' · 等待原工作接续', 'read-queued')
    await managerReads(waiting[0].id, work.id + ' · ' + artifact.id + ' · ' + receipt.latest_run.id, 'read-finished')
    await page.reload()
    await expect(detail.getByText('已只读核对', { exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '取消安排' })).toHaveCount(0)
    await detail.getByRole('button', { name: '查看核对回执' }).click()
    const run = page.getByRole('dialog', { name: '执行详情' })
    await expect(run.getByRole('heading', { name: '核对回执' })).toBeVisible()
    await expect(run).toContainText(mrURL)
    await expect(run).toContainText('核对时原工作已记录的交接 · 核对当前发布清单')
    await expect(run.getByText('原生执行入口', { exact: true })).toHaveCount(0)
    await run.getByRole('button', { name: work.id, exact: true }).click()
    await expect(workDetail.getByRole('heading', { name: work.title })).toBeVisible()
    await expect(workDetail).toContainText('PMC 只读核对')
    await expect(workDetail).toContainText(mrURL)

    await page.goto(base + '/#/schedules')
    await page.setViewportSize({ width: 390, height: 844 })
    const queued = page.getByRole('group').filter({ hasText: held.id })
    await expect(queued.getByText('已触发，等待原工作接续', { exact: true })).toBeVisible()
    await expect(page.getByText('已只读核对', { exact: true })).toBeVisible()
    await queued.getByRole('button', { name: '等待 GitLab MR 合入' }).click()
    await expect(detail.getByRole('button', { name: '取消安排' })).toBeVisible()
    await detail.getByRole('button', { name: '暂停安排' }).click()
    await expect(detail.getByText('已暂停', { exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '恢复安排' })).toHaveCount(0)
    expect(await cli('schedule', 'cancel', viaCLI.id)).toMatchObject({ id: viaCLI.id, state: 'cancelled' })
  } finally {
    app.kill('SIGTERM')
    await exited
    conversation.close()
    gitlab.close()
    await rm(dir, { recursive: true, force: true })
  }
})
