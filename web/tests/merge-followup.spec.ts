import { expect, test } from '@playwright/test'
import type { APIRequestContext, Page } from '@playwright/test'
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

async function mergeFixture(request: APIRequestContext, provider: 'gitlab' | 'gerrit' = 'gitlab', { disableDispatch = false } = {}) {
  const root = fileURLToPath(new URL('../../', import.meta.url))
  const dir = await mkdtemp(join(tmpdir(), 'pmc-merge-followup-'))
  const token = 'merge-followup-test-token'
  const headers = { Authorization: 'Bearer ' + token }
  const conversation = await startConversationFixture(dir)
  const openedAt = new Date(Date.now() - 3600_000).toISOString()
  let mergedAt = ''
  let updatedAt = ''
  let includePatchset = true
  const scm = createServer((req, res) => {
    const path = new URL(req.url!, 'http://localhost').pathname
    res.setHeader('Content-Type', 'application/json')
    if (req.method !== 'GET') { res.writeHead(405).end(); return }
    if (provider === 'gerrit') {
      if (path === '/changes/8/comments') { res.end('{}'); return }
      if (path === '/changes/8/detail') {
        res.end(JSON.stringify({ _number: 8, project: 'team/release', branch: 'main', subject: 'Release review',
          change_id: 'I6f1a035da42bd70a948a5471c2b486d80b234567', status: mergedAt ? 'MERGED' : 'NEW',
          created: openedAt, updated: updatedAt || openedAt, submitted: mergedAt || undefined,
          messages: [{ id: 'rest-message', author: { name: 'REST Reviewer' }, message: 'Record the verified scope.', date: '2026-01-20 06:12:36.123456789' }],
          current_revision: 'abcd', revisions: includePatchset ? { abcd: { _number: 1, ref: 'refs/changes/08/8/1' } } : undefined }))
        return
      }
      res.writeHead(404).end()
      return
    }
    if (path.endsWith('/discussions')) { res.end('[]'); return }
    if (path.endsWith('/approvals')) { res.end('{}'); return }
    if (path.endsWith('/merge_requests/8')) {
      res.end(JSON.stringify({ iid: 8, project_id: 64, web_url: mrURL, title: 'Release review',
        state: mergedAt ? 'merged' : 'opened', updated_at: mergedAt || openedAt, merged_at: mergedAt || null, sha: 'abcd' }))
      return
    }
    res.writeHead(404).end()
  })
  scm.listen(0, '127.0.0.1')
  await once(scm, 'listening')
  const source = 'http://127.0.0.1:' + (scm.address() as AddressInfo).port
  const mrURL = source + '/team/release/-/merge_requests/8'
  const crURL = source + '/c/team/release/+/8'
  const sourceEnv = provider === 'gerrit' ? { PMC_GERRIT_URL: source, PMC_GERRIT_DISCOVERY: 'false', PMC_GERRIT_TRANSPORT: 'http' }
    : { PMC_GITLAB_URL: source, PMC_GITLAB_DISCOVERY: 'false' }
  const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('PMC_')))
  const app = spawn(join(root, 'bin/pmc-server'), ['--listen', '127.0.0.1:0', '--db', join(dir, 'pmc.db'), '--web-dir', join(root, 'web/dist')], {
    env: { ...env, ...conversation.env, ...sourceEnv, PMC_API_TOKEN: token, PMC_RUNTIME_DISABLED: disableDispatch ? '1' : '0',
      PMC_SCM_WATCH_INTERVAL: '1h', PMC_HC_BIN: join(dir, 'unavailable-hc') },
    stdio: ['ignore', 'ignore', 'pipe'],
  })
  const exited = once(app, 'exit')
  async function close() {
    app.kill('SIGTERM')
    await exited
    conversation.close()
    scm.close()
    await rm(dir, { recursive: true, force: true })
  }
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
    async function login(page: Page, path: string) {
      await page.goto(base + path)
      const dialog = page.getByRole('dialog', { name: '连接 PMC 服务' })
      await dialog.getByLabel('API 令牌').fill(token)
      await dialog.getByRole('button', { name: /连接|保存|登录/ }).click()
    }
    const turnResult = async (turnID: string) => (await get('/manager/chat')).items.find((item: { id: string }) => item.id === turnID)
    async function managerReads(scheduleID: string, expected: string[], id: string) {
      const turn = await post('/manager/chat/messages', { text: '这项合入跟进的核对回执是什么？', request_id: id, focus: { kind: 'schedule', id: scheduleID } })
      await expect.poll(async () => (await turnResult(turn.id))?.state).toBe('answered')
      const { reply } = await turnResult(turn.id)
      for (const fact of expected) expect(reply).toContain(fact)
      expect(reply).toContain(scheduleID)
    }
    return {
      base, mrURL, crURL, openedAt, get, post, cli, login, turnResult, managerReads, close,
      merge(at: string, updated = at) { mergedAt = at; updatedAt = updated },
      setPatchset(included: boolean) { includePatchset = included },
    }
  } catch (error) {
    await close()
    throw error
  }
}

const workLink = (id: string) => `[${id}](#/manager/work/${id})`
const artifactLink = (id: string) => `[${id}](#/manager/artifact/${id})`
const runLink = (id: string) => `[${id}](#/manager/run/${id})`

test('overview shows the exact registered merge wait and substantive finding on its original Work', async ({ page, request }) => {
  const fixture = await mergeFixture(request, 'gitlab', { disableDispatch: true })
  const { base, mrURL, crURL, post, get, login } = fixture
  try {
    const work = await post('/work', { title: '核对新版交付' })
    const artifact = await post('/artifacts', { uri: mrURL, title: '合并新版校验', work_id: work.id, relation: 'produces' })
    await post('/artifacts', { uri: crURL, title: '未登记等待的相关评审', work_id: work.id, relation: 'related' })
    await post(`/artifacts/${artifact.id}/refresh`, {})
    await expect.poll(async () => (await get(`/artifacts/${artifact.id}`)).delivery.merge).toBe('open')
    const schedule = await post('/schedules', { target_kind: 'work', target: work.id, when_gitlab_merged: artifact.id })
    expect(schedule).toMatchObject({ state: 'active', timing_spec: artifact.id })
    expect(schedule.next_due_at).toBeFalsy()
    expect(work.continuation_md).toBe('')
    const finding = '已核对新版样本，三处字段全部对齐。'
    await post('/updates', { target_type: 'work', target_id: work.id, kind: 'progress', summary: '又整理了一次记录。' })
    await post('/updates', { target_type: 'work', target_id: work.id, kind: 'finding', summary: finding })
    await login(page, '/#/overview')
    const row = page.getByRole('region', { name: '当前工作列表' }).getByRole('button', { name: new RegExp(work.title) })
    await expect(row).toContainText('等 GitLab MR「合并新版校验」合入回执')
    await expect(row).toContainText(finding)
    await expect(row).not.toContainText('未登记等待的相关评审')
    await expect(row).not.toContainText('又整理了一次记录')
    const decision = '下一轮扩大到历史样本，现有合入等待照常保留。'
    await post('/updates', { target_type: 'work', target_id: work.id, kind: 'decision', summary: decision })
    await page.reload()
    await expect(row).toContainText(decision)
    await expect(row).not.toContainText(finding)
    await expect(row).toContainText('等 GitLab MR「合并新版校验」合入回执')
    await row.click()
    await expect(page).toHaveURL(base + '/#/overview/work/' + work.id)
    await expect(page.getByRole('dialog', { name: '工作详情' }).getByRole('link', { name: /合并新版校验/ })).toHaveAttribute('href', mrURL)
    expect((await get('/runs')).items).toEqual([])
  } finally {
    await fixture.close()
  }
})

test('the real proactive review endpoint shows a merged MR on its Work until a human records the next arrangement', async ({ page, request }) => {
  test.setTimeout(45_000)
  // Keep the existing merge-receipt dispatcher idle while testing the independent read path.
  const fixture = await mergeFixture(request, 'gitlab', { disableDispatch: true })
  const { base, mrURL, post, get, login } = fixture
  const path = '/overview/proactive-review'
  const readOnRefresh = () => page.waitForResponse(response =>
    response.url() === base + '/api/v1' + path && response.request().method() === 'GET' && response.ok())
  try {
    const work = await post('/work', { title: '合入后的示例验证', continuation_md: '等待 MR 合入：' + mrURL })
    const artifact = await post('/artifacts', { uri: mrURL, title: '示例 MR', work_id: work.id, relation: 'produces' })
    const detail = '/artifacts/' + artifact.id
    await post(detail + '/refresh', {})
    await expect.poll(async () => (await get(detail)).delivery.merge, { timeout: 12_000 }).toBe('open')
    const schedule = await post('/schedules', { target_kind: 'work', target: work.id, when_gitlab_merged: artifact.id })
    expect(await get('/schedules/' + schedule.id)).toMatchObject({
      state: 'active', timing_kind: 'gitlab_merged', timing_spec: artifact.id, target_kind: 'work', target: work.id,
    })
    const mergedAt = new Date().toISOString()
    fixture.merge(mergedAt)
    await post(detail + '/refresh', {})
    await expect.poll(async () => {
      const mr = await get(detail)
      return [mr.sync_status, mr.delivery.merge, Date.parse(mr.snapshot.merged_at)]
    }, { timeout: 12_000 }).toEqual(['synced', 'merged', Date.parse(mergedAt)])

    async function expectOriginalWorkOnly() {
      expect((await get('/work')).items.map((item: { id: string }) => item.id)).toEqual([work.id])
      expect((await get('/runs')).items).toEqual([])
    }
    await expectOriginalWorkOnly()
    await login(page, '/#/overview')
    await expect(page.getByRole('region', { name: '首页工作视图' }).getByText(work.title, { exact: true })).toBeVisible()
    await expect.poll(async () => (await get(path)).items, { timeout: 12_000 }).toHaveLength(1)
    const expected = await get(path)
    const [suggestion] = expected.items
    expect(suggestion).toMatchObject({ kind: 'gitlab_merge_wait_satisfied', id: expect.stringMatching(/\S/),
      work_id: work.id, work_title: work.title, schedule_id: schedule.id, artifact_id: artifact.id,
      evidence_url: mrURL, reason: expect.stringMatching(/\S/) })
    expect(Date.parse(suggestion.merged_at)).toBe(Date.parse(mergedAt))
    const shown = readOnRefresh()
    await page.reload()
    expect((await (await shown).json()).items).toEqual(expected.items)
    const section = page.getByRole('region', { name: '建议安排后续验证' })
    await expect(section.getByRole('listitem')).toHaveCount(1)
    await expect(section.getByText(suggestion.reason, { exact: true })).toBeVisible()
    await expect(section.locator('time')).toHaveAttribute('datetime', suggestion.merged_at)
    await expect(section.getByRole('link', { name: /查看 MR/ })).toHaveAttribute('href', mrURL)
    await section.getByRole('button', { name: /打开原工作/ }).click()
    await expect(page).toHaveURL(base + '/#/overview/work/' + work.id)
    const card = page.getByRole('dialog', { name: '工作详情' })
    await expect(card.getByRole('heading', { name: work.title, exact: true })).toBeVisible()
    await card.getByRole('button', { name: '编辑工作', exact: true }).click()
    const arrangement = '验证负责人已接手，将在预览环境核对示例。'
    await card.getByLabel('接续摘要').fill(arrangement)
    await card.getByRole('button', { name: '保存修改', exact: true }).click()
    await expect.poll(async () => (await get('/work/' + work.id)).continuation_md).toBe(arrangement)
    await page.getByRole('button', { name: '关闭详情' }).click()
    const withdrawn = readOnRefresh()
    await page.reload()
    expect((await (await withdrawn).json()).items).toEqual([])
    await expect(page.getByRole('region', { name: '首页工作视图' }).getByText(work.title, { exact: true })).toBeVisible()
    await expect(section).toHaveCount(0)
    await expectOriginalWorkOnly()
  } finally {
    await fixture.close()
  }
})

test('Web, CLI and Manager can wait once for a linked GitLab MR and trace the receipt to its Work', async ({ page, request }) => {
  const fixture = await mergeFixture(request)
  const { base, mrURL, get, post, cli, login, turnResult, managerReads } = fixture
  try {
    const work = await post('/work', { title: 'Waiting for release review', continuation_md: '核对当前发布清单' })
    const artifact = await post('/artifacts', { uri: mrURL, title: 'Release review', work_id: work.id })
    await post('/artifacts/' + artifact.id + '/refresh', {})
    await expect.poll(async () => (await get('/artifacts/' + artifact.id)).delivery.freshness).toBe('fresh')

    await login(page, '/#/work/work/' + work.id)
    const workDetail = page.getByRole('dialog', { name: '工作详情' })
    const row = workDetail.locator('.planning-artifact-row').filter({ hasText: artifact.title })
    await workDetail.getByRole('button', { name: /产物与证据/ }).click()
    await row.getByRole('button', { name: '合入后核对工作' }).click()
    const detail = page.getByRole('dialog', { name: '定时安排详情' })
    await expect(detail.getByRole('heading', { name: '等待 GitLab MR 合入' })).toBeVisible()
    await expect(detail.getByRole('button', { name: work.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: artifact.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '编辑安排' })).toHaveCount(0)
    const waitURL = page.url()
    await detail.getByRole('button', { name: work.id, exact: true }).click()
    await workDetail.getByRole('button', { name: /产物与证据/ }).click()
    await row.getByRole('button', { name: '已安排合入后核对' }).click()
    await expect(page).toHaveURL(waitURL)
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
    await expect.poll(async () => (await turnResult(turn.id)).action?.status).toBe('completed')
    expect((await turnResult(turn.id)).reply).toContain('已安排合入后核对')
    const waiting = (await get('/schedules?state=active&target=' + work.id)).items
    expect(waiting).toHaveLength(1)
    expect(waiting[0]).toMatchObject({ timing_kind: 'gitlab_merged', timing_spec: artifact.id, target: work.id })
    expect((await get('/runs?target=' + work.id)).items).toHaveLength(0)
    await page.goto(base + '/#/schedules')
    const armed = page.getByRole('group').filter({ hasText: held.id }).filter({ has: page.getByRole('switch', { checked: true }) })
    await armed.getByRole('button', { name: '等待 GitLab MR 合入' }).click()
    await expect(detail.getByRole('button', { name: '暂停安排' })).toBeVisible()
    const cancelTurn = await post('/manager/chat/messages', { text: '取消这项合入跟进。', request_id: 'pre-trigger-cancel', focus: { kind: 'schedule', id: viaCLI.id } })
    await expect.poll(async () => (await turnResult(cancelTurn.id)).action?.status).toBe('confirmation_required')
    expect((await turnResult(cancelTurn.id)).reply).toContain('确认取消这项安排并停止后续调度')
    fixture.merge(new Date().toISOString())
    await post('/artifacts/' + artifact.id + '/refresh', {})
    await expect.poll(async () => (await get('/schedules/' + viaCLI.id)).merge_followup_state).toBe('queued')
    const queuedReceipt = await get('/schedules/' + viaCLI.id)
    expect(queuedReceipt.revision).toBeGreaterThan(viaCLI.revision)
    await expect(detail.getByRole('button', { name: '暂停安排' })).toBeVisible()
    const stalePause = page.waitForResponse(response => response.url().endsWith('/api/v1/schedules/' + viaCLI.id) && response.request().method() === 'PATCH')
    await detail.getByRole('button', { name: '暂停安排' }).click()
    const conflict = await stalePause
    expect(conflict.request().postDataJSON()).toEqual({ state: 'paused', revision: viaCLI.revision })
    expect(conflict.status()).toBe(409)
    await expect(detail.getByRole('alert')).toContainText('安排已变更，请查看最新回执后再选择操作')
    await expect(detail.getByText('已触发，等待原工作接续', { exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '暂停安排' })).toHaveCount(0)
    await expect(detail.getByRole('button', { name: '撤销已入队的核对' })).toBeVisible()
    const confirmation = await post('/manager/chat/messages', { text: '确认', confirm_turn_id: cancelTurn.id, request_id: 'confirm-old-cancel' })
    await expect.poll(async () => (await turnResult(confirmation.id)).action?.status).toBe('rejected')
    expect(await get('/schedules/' + viaCLI.id)).toEqual(queuedReceipt)
    await expect.poll(async () => (await get('/schedules/' + waiting[0].id)).latest_run?.status).toBe('finished')
    const receipt = await get('/schedules/' + waiting[0].id)
    await managerReads(viaCLI.id, [workLink(held.id), artifactLink(artifact.id), '等待原工作接续'], 'read-queued')
    await managerReads(waiting[0].id, [workLink(work.id), artifactLink(artifact.id), runLink(receipt.latest_run.id), '已只读核对'], 'read-finished')
    await page.goto(base + '/#/schedules/schedule/' + waiting[0].id)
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
    await expect(queued.getByRole('switch')).toHaveCount(0)
    await expect(page.getByText('已只读核对', { exact: true })).toBeVisible()
    await queued.getByRole('button', { name: '等待 GitLab MR 合入' }).click()
    const withdrawTurn = await post('/manager/chat/messages', { text: '取消这项合入跟进。', request_id: 'withdraw-queued', focus: { kind: 'schedule', id: viaCLI.id } })
    await expect.poll(async () => (await turnResult(withdrawTurn.id)).action?.status).toBe('confirmation_required')
    expect((await turnResult(withdrawTurn.id)).reply).toContain('确认撤销已入队的 GitLab 合入核对')
    await detail.getByRole('button', { name: '撤销已入队的核对', exact: true }).click()
    const withdraw = page.waitForResponse(response => response.url().endsWith('/api/v1/schedules/' + viaCLI.id) && response.request().method() === 'PATCH')
    await detail.getByRole('button', { name: '确认撤销已入队的核对' }).click()
    const accepted = await withdraw
    expect(accepted.request().postDataJSON()).toEqual({ state: 'cancelled', revision: queuedReceipt.revision })
    expect(accepted.status()).toBe(200)
    await expect(detail.getByText('已取消', { exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '恢复安排' })).toHaveCount(0)
    expect(await cli('schedule', 'get', viaCLI.id)).toMatchObject({ id: viaCLI.id, state: 'cancelled', merge_followup_state: 'cancelled' })
  } finally {
    await fixture.close()
  }
})

test('a merge between open Watch and registration leaves a durable non-dispatch receipt', async ({ page, request }) => {
  const fixture = await mergeFixture(request)
  const { base, mrURL, openedAt, get, post, login, managerReads } = fixture
  try {
    const work = await post('/work', { title: 'Review merged before registration', continuation_md: '核对发布窗口' })
    const artifact = await post('/artifacts', { uri: mrURL, title: 'Release review', work_id: work.id })
    const refreshPath = '/artifacts/' + artifact.id + '/refresh'
    await post(refreshPath, {})
    await expect.poll(async () => (await get('/artifacts/' + artifact.id)).delivery.freshness).toBe('fresh')
    await login(page, '/#/work/work/' + work.id)
    const workDetail = page.getByRole('dialog', { name: '工作详情' })
    const row = workDetail.locator('.planning-artifact-row').filter({ hasText: artifact.title })
    await workDetail.getByRole('button', { name: /产物与证据/ }).click()
    const wait = row.getByRole('button', { name: '合入后核对工作' })
    await expect(wait).toBeEnabled()

    const mergedAt = new Date(Date.now() - 1_000).toISOString()
    fixture.merge(mergedAt)
    const create = page.waitForResponse(response => response.url().endsWith('/api/v1/schedules') && response.request().method() === 'POST')
    await wait.click()
    const created = await create
    expect(created.status()).toBe(201)
    const schedule = await created.json()
    expect(schedule).toMatchObject({ state: 'active', target: work.id, timing_spec: artifact.id })
    const detail = page.getByRole('dialog', { name: '定时安排详情' })
    await expect(detail.getByRole('heading', { name: '等待 GitLab MR 合入' })).toBeVisible()

    await post(refreshPath, {})
    const schedulePath = '/schedules/' + schedule.id
    await expect.poll(async () => (await get(schedulePath)).merge_wait_outcome?.reason).toBe('merged_before_arm')
    const receipt = await get(schedulePath)
    expect(receipt).toMatchObject({ state: 'completed', merge_wait_outcome: { reason: 'merged_before_arm', artifact_id: artifact.id, work_id: work.id } })
    expect(receipt).not.toHaveProperty('last_dispatch_at')
    expect(receipt).not.toHaveProperty('merge_followup_state')
    expect(receipt).not.toHaveProperty('latest_run')
    const outcome = receipt.merge_wait_outcome
    expect(Date.parse(outcome.baseline_at)).toBe(Date.parse(openedAt))
    expect(Date.parse(outcome.merged_at)).toBe(Date.parse(mergedAt))
    expect(outcome.armed_at).toBe(schedule.created_at)
    expect(Date.parse(outcome.observed_at)).toBeGreaterThan(Date.parse(outcome.armed_at))
    expect((await get('/runs?target=' + work.id)).items).toHaveLength(0)
    expect((await get('/schedules?target=' + work.id + '&timing_kind=gitlab_merged')).items).toEqual([receipt])
    await managerReads(schedule.id, [workLink(work.id), artifactLink(artifact.id), '登记时已合入，未派工', '合入时间 ' + outcome.merged_at, '等待登记时间 ' + outcome.armed_at, 'PMC 观察时间 ' + outcome.observed_at], 'read-before-arm')

    await page.reload()
    await expect(detail.getByRole('heading', { name: 'GitLab MR 合入等待回执' })).toBeVisible()
    await expect(detail.getByText('登记时已合入，未派工', { exact: true })).toBeVisible()
    await expect(detail.getByText('GitLab 确认的合入时间未晚于本次等待的登记时间。')).toBeVisible()
    for (const time of [outcome.merged_at, outcome.armed_at, outcome.observed_at]) {
      await expect(detail.locator(`time[datetime="${time}"]`).first()).toBeVisible()
    }
    await expect(detail.getByRole('button', { name: work.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: artifact.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: /暂停安排|恢复安排|取消安排|撤销已入队|查看核对回执/ })).toHaveCount(0)

    await detail.getByRole('button', { name: work.id, exact: true }).click()
    await expect(row.getByRole('button', { name: '登记时已合入，未派工' })).toBeVisible()
    await expect(wait).toHaveCount(0)
    await page.goto(base + '/#/schedules')
    const saved = page.getByRole('group').filter({ hasText: artifact.id })
    await expect(saved.getByText('登记时已合入，未派工')).toBeVisible()
    await expect(saved.getByRole('switch')).toHaveCount(0)
    await saved.getByRole('button', { name: 'GitLab MR 合入等待回执' }).click()
    await expect(detail.getByText('登记时已合入，未派工', { exact: true })).toBeVisible()
    expect((await get('/runs?target=' + work.id)).items).toHaveLength(0)
  } finally {
    await fixture.close()
  }
})

test('a linked Gerrit CR exposes versioned controls and a built-in merge receipt on its original Work', async ({ page, request }) => {
  const fixture = await mergeFixture(request, 'gerrit')
  const { base, crURL, get, post, cli, login, turnResult, managerReads } = fixture
  try {
    fixture.setPatchset(false)
    const work = await post('/work', { title: 'Gerrit release review', continuation_md: '核对当前发布清单' })
    const artifact = await post('/artifacts', { uri: crURL, title: 'Release review', work_id: work.id })
    const artifactPath = `/artifacts/${artifact.id}`
    const refreshPath = `${artifactPath}/refresh`
    await post(refreshPath, {})
    await expect.poll(async () => (await get(artifactPath)).delivery.freshness).toBe('fresh')

    const workURL = `/#/work/work/${work.id}`
    await login(page, workURL)
    const workDetail = page.getByRole('dialog', { name: '工作详情' })
    const row = workDetail.locator('.planning-artifact-row').filter({ hasText: artifact.title })
    const waitButton = row.getByRole('button', { name: '合入后核对工作' })
    await expect(row.getByRole('link', { name: /CR .*Release review/ })).toHaveAttribute('href', crURL)
    await expect(row.getByRole('button', { name: /移除产物关系/ })).toHaveCount(0)
    await workDetail.getByRole('button', { name: /产物与证据/ }).click()
    await expect(row.getByText('登记合入等待需要 Gerrit Watch 确认当前开放的补丁集。')).toBeVisible()
    await expect(waitButton).toHaveCount(0)
    await row.getByRole('button', { name: 'PMC 记录', exact: true }).click()
    const artifactDetail = page.getByRole('dialog', { name: '产物详情' })
    await artifactDetail.getByText('查看评审原文', { exact: true }).click()
    const message = artifactDetail.getByRole('listitem').filter({ hasText: 'Record the verified scope.' })
    await expect(message).toContainText('REST Reviewer')
    await expect(message.locator('time')).toHaveAttribute('datetime', '2026-01-20T06:12:36.123456789Z')
    await page.goBack()
    fixture.setPatchset(true)
    await post(refreshPath, {})
    await expect.poll(async () => (await get(`/artifacts?work_id=${work.id}`)).items[0]?.delivery.gerrit_watch_baseline).toBe(true)
    await page.reload()
    await expect(waitButton).toBeEnabled()
    await expect(row.getByRole('button', { name: /移除产物关系/ })).toBeVisible()
    const create = page.waitForResponse(response => response.url().endsWith('/api/v1/schedules') && response.request().method() === 'POST')
    await waitButton.click()
    const created = await create
    expect(created.status()).toBe(201)
    expect(created.request().postDataJSON()).toEqual({ target_kind: 'work', target: work.id, when_gerrit_merged: artifact.id, request_id: expect.any(String) })
    const schedule = await created.json()
    expect(schedule).toMatchObject({ timing_kind: 'gerrit_merged', timing_spec: artifact.id, target: work.id, state: 'active' })
    const detail = page.getByRole('dialog', { name: '定时安排详情' })
    await expect(detail.getByRole('heading', { name: '等待 Gerrit CR 合入证据', exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: artifact.id, exact: true })).toBeVisible()
    await expect(detail.getByRole('button', { name: '编辑安排' })).toHaveCount(0)
    await detail.getByRole('button', { name: '取消安排' }).click()
    const cancel = page.waitForResponse(response => response.url().endsWith(`/api/v1/schedules/${schedule.id}`) && response.request().method() === 'PATCH')
    await detail.getByRole('button', { name: '确认取消安排' }).click()
    const cancelled = await cancel
    expect(cancelled.status()).toBe(200)
    expect(cancelled.request().postDataJSON()).toEqual({ state: 'cancelled', revision: schedule.revision })
    await expect(detail.getByText('已取消', { exact: true })).toBeVisible()

    const otherWork = await post('/work', { title: 'Separate Gerrit responsibility' })
    await post(`/work/${otherWork.id}/artifacts/${artifact.id}`, { relation: 'related' })
    const viaCLI = await cli('schedule', 'add', '--work', otherWork.id, '--when-gerrit-merged', artifact.id)
    expect(viaCLI).toMatchObject({ timing_kind: 'gerrit_merged', timing_spec: artifact.id, target: otherWork.id, state: 'active' })
    expect((await cli('schedule', 'list', '--timing-kind', 'gerrit_merged', '--target', otherWork.id)).items).toMatchObject([{ id: viaCLI.id, timing_kind: 'gerrit_merged' }])
    const paused = await cli('schedule', 'pause', viaCLI.id, '--expected-revision', String(viaCLI.revision))
    expect(paused.state).toBe('paused')
    const resumed = await cli('schedule', 'resume', viaCLI.id, '--expected-revision', String(paused.revision))
    expect(resumed.state).toBe('active')
    expect(await cli('schedule', 'cancel', viaCLI.id, '--expected-revision', String(resumed.revision))).toMatchObject({ state: 'cancelled' })

    const turn = await post('/manager/chat/messages', { text: `请在 Gerrit CR ${artifact.id} 合入后核对 ${work.id}`, request_id: 'gerrit-wait' })
    await expect.poll(async () => (await turnResult(turn.id))?.action?.status).toBe('completed')
    const creationReply = (await turnResult(turn.id)).reply
    expect(creationReply).toContain('已登记 Gerrit CR 合入等待')
    expect(creationReply).toContain('等待可核实的合入时间证据')
    const waiting = (await get(`/schedules?target=${work.id}&timing_kind=gerrit_merged&state=active`)).items
    expect(waiting).toHaveLength(1)
    expect((await get(`/runs?target=${work.id}`)).items).toHaveLength(0)

    const submittedAt = Math.floor(Date.parse(waiting[0].created_at) / 1000) * 1000 + 1000
    await expect.poll(() => Date.now()).toBeGreaterThan(submittedAt)
    fixture.merge(new Date(submittedAt).toISOString(), new Date().toISOString())
    await post(refreshPath, {})
    const savedPath = `/schedules/${waiting[0].id}`
    await expect.poll(async () => (await get(savedPath)).latest_run?.status).toBe('finished')
    const saved = await get(savedPath)
    const receipt = await get(`/runs/${saved.latest_run.id}`)
    expect(receipt).toMatchObject({ target: work.id, profile: 'pmc-readonly', status: 'finished' })
    expect(receipt).not.toHaveProperty('attach')
    expect(receipt).not.toHaveProperty('session_id')
    expect((await get(`/runs?target=${work.id}`)).items).toHaveLength(1)
    expect((await get(`/runs?target=${otherWork.id}`)).items).toHaveLength(0)
    await managerReads(saved.id, [workLink(work.id), artifactLink(artifact.id), runLink(receipt.id), '已只读核对'], 'gerrit-read-finished')

    await page.goto(base + workURL)
    await row.getByRole('button', { name: '已只读核对' }).click()
    await expect(detail.getByRole('heading', { name: 'Gerrit CR 合入核对回执', exact: true })).toBeVisible()
    await detail.getByRole('button', { name: '查看核对回执' }).click()
    const run = page.getByRole('dialog', { name: '执行详情' })
    await expect(run.getByRole('heading', { name: '核对回执' })).toBeVisible()
    await expect(run).toContainText(crURL)
    await expect(run).toContainText('Gerrit REST submitted')
    await expect(run).toContainText('核对时原工作已记录的交接 · 核对当前发布清单')
    await expect(run.getByText('原生执行入口', { exact: true })).toHaveCount(0)
    await page.goto(base + workURL)
    await workDetail.getByLabel('执行选项').click()
    const instruction = page.getByRole('region', { name: '补充指令' })
    await instruction.getByRole('textbox').fill('按已批准的范围核对样单。')
    await instruction.getByRole('button', { name: '请 Worker 执行' }).click()
    await expect(instruction.getByRole('status')).toContainText('已安排')
    const queued = (await get('/runs?active=true&target=' + work.id)).items[0]
    expect(queued.id).not.toBe(receipt.id)
    expect(queued.status).toBe('queued')
    const recorded = workDetail.locator('section').filter({ has: page.getByRole('heading', { name: '已记录的进展' }) })
    const preview = receipt.checkpoint.summary.replace(`（${artifact.id}，`, '（')
    await expect(recorded).toContainText(preview)
    await expect(recorded).not.toContainText(artifact.id)
    await expect(recorded.getByRole('link', { name: crURL, exact: true })).toHaveAttribute('href', crURL)
    await recorded.getByRole('button', { name: /PMC 只读核对/ }).click()
    await expect(page).toHaveURL(new RegExp('/run/' + receipt.id + '$'))
    await expect(run).toContainText(receipt.checkpoint.summary)
  } finally {
    await fixture.close()
  }
})

test('a Gerrit CR merged in the arm second waits for verifiable merge-time evidence', async ({ page, request }) => {
  const fixture = await mergeFixture(request, 'gerrit')
  const { crURL, get, post, login } = fixture
  try {
    const work = await post('/work', { title: 'Gerrit merged in the arm second' })
    const artifact = await post('/artifacts', { uri: crURL, title: 'Release review', work_id: work.id })
    const artifactPath = `/artifacts/${artifact.id}`
    await post(`${artifactPath}/refresh`, {})
    await expect.poll(async () => (await get(artifactPath)).delivery.gerrit_watch_baseline).toBe(true)
    const baselineSecond = Math.floor(Date.parse((await get(artifactPath)).observed_at) / 1000)
    await expect.poll(() => Math.floor(Date.now() / 1000)).toBeGreaterThan(baselineSecond)
    const arm = await post('/schedules', { target_kind: 'work', target: work.id, when_gerrit_merged: artifact.id })
    const submittedAt = new Date(Date.parse(arm.created_at)).toISOString()
    fixture.merge(submittedAt, new Date().toISOString())
    await post(`${artifactPath}/refresh`, {})
    await expect.poll(async () => (await get(artifactPath)).snapshot.gerrit_merge_source).toBe('rest_submitted')
    const observed = await get(artifactPath)
    expect(observed.delivery.merge).toBe('merged')
    expect(Date.parse(observed.snapshot.gerrit_merged_at)).toBe(Date.parse(submittedAt))
    const saved = await get(`/schedules/${arm.id}`)
    expect(saved).toMatchObject({ state: 'active', revision: arm.revision })
    expect(saved).not.toHaveProperty('last_dispatch_at')
    expect(saved).not.toHaveProperty('merge_wait_outcome')
    expect((await get(`/runs?target=${work.id}`)).items).toHaveLength(0)

    await login(page, '/#/schedules')
    const row = page.getByRole('group').filter({ hasText: work.id })
    await expect(row.getByText('等待可核实的合入时间证据', { exact: true })).toBeVisible()
    await row.getByRole('button', { name: '等待 Gerrit CR 合入证据', exact: true }).click()
    const detail = page.getByRole('dialog', { name: '定时安排详情' })
    await expect(detail.getByRole('heading', { name: '等待 Gerrit CR 合入证据', exact: true })).toBeVisible()
    await expect(detail).toContainText('合入与登记时间落在同一秒时，时间顺序待确认，安排会继续等待。')
    await expect(detail.getByRole('button', { name: '查看核对回执' })).toHaveCount(0)
    expect((await get(`/runs?target=${work.id}`)).items).toHaveLength(0)
  } finally {
    await fixture.close()
  }
})
