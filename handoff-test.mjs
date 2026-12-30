// All events below are fictional. A platform readback is distinct from a webhook.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

const at = (n) => new Date(Date.UTC(2026, 5, 1, 7, n)).toISOString()
const ref = 'review8'
const work = [
  { id: ref, title: '边界页重复请求', project: 'Atlas', goal: 'test', env: 'stage', owner: '原会话' },
]
const origin = 'gerrit_' + 'a'.repeat(64)
const evidenceUrl = 'https://review.example.invalid/c/8/2'
const offer = {
  why: '翻到末页后仍有一次请求',
  change: '以服务端游标为准',
  tests: '本地已覆盖末页和空页，CI 尚未回报',
  risk: '旧客户端仍需兼容',
  suggestion: '请看旧游标的兼容分支',
}
const event = (n, kind, fields = {}) => ({ id: 'ev' + n, at: at(n), kind, ref, ...fields })
const review = (n, fields = {}) =>
  event(n, 'review', { origin, patch: 'PS2', signal: 'snapshot', evidenceUrl, open: [], ...fields })
const ready = review(1, { offer, votes: ['Code-Review +2'] })
const otherPatch = event(9, 'review', { origin, patch: 'PS3', signal: 'patch', note: '新补丁' })
const proof = (id, outcome = 'changed') => ({
  id,
  outcome,
  note: outcome === 'changed' ? '空页用例已覆盖' : '旧协议仍要求空游标，保留此分支',
  evidenceUrl: 'https://review.example.invalid/c/8/2#' + id,
})
const run = (events, minute = 60) => replay({ schema: 1, work, events, asOf: at(minute) })
const item = (...events) => run(events).items[0]

const analysis = { id: ref, project: 'Atlas', goal: 'analysis', title: '只读评审', owner: '原会话' }
const readOnly = (events, links = []) =>
  replay({ schema: 1, work: [analysis], events, asOf: at(60) }, undefined, links)

test('六项只读评审只递交一项。本人同版已评后，其他项目可以继续可选改进', () => {
  const reviews = Array.from({ length: 6 }, (_, i) => ({ ...analysis, id: 'cr' + i }))
  const extra = { ...analysis, id: 'perf', project: 'Orbit', goal: 'task', exploreUntil: '对照无收益时停' }
  const checked = { patch: 'PS2', evidenceUrl: evidenceUrl + '#own-vote' }
  const snapshot = (i, n, fields) =>
    review(n, {
      ref: reviews[i].id,
      origin: 'gerrit_' + 'abcdef'[i].repeat(64),
      authored: true,
      ...fields,
    })
  const history = [
    snapshot(0, 1, { offer, votes: ['Code-Review +1'], reviewed: { ...checked, patch: 'PS1' } }),
    snapshot(1, 2, { hold: '等对照数据' }),
    snapshot(2, 3, { closed: true }),
    snapshot(3, 4, { reviewed: checked }),
    snapshot(4, 5, { open: ['A'] }),
    snapshot(4, 6, { offer }),
    snapshot(5, 7, { authored: false }),
  ]
  const show = () => replay({ schema: 1, work: [...reviews, extra], events: history, asOf: at(60) })
  const first = show()
  assert.equal(first.stats.authorReviews, 1)
  assert.deepEqual(
    first.items.filter((i) => i.review?.offer).map((i) => i.id),
    ['cr0'],
  )
  assert.deepEqual(first.items.find((i) => i.id === 'cr4').review.missing, ['A'])
  assert.ok(first.items.every((i) => !i.review?.step && !i.checkpoint))
  assert.equal(first.items.find((i) => i.id === extra.id).pendingReviews, 1)
  history.push(snapshot(0, 8, { reviewed: checked }), snapshot(0, 9, { offer }))
  const seen = show()
  assert.equal(seen.stats.authorReviews, 0)
  assert.equal(seen.items.find((i) => i.id === extra.id).pendingReviews, undefined)
})

test('只读送审每次都须确认本人归属，不授予验证、放行或加入生产批次的权限', () => {
  const own = review(1, { authored: true, offer })
  assert.deepEqual(readOnly([own]).items[0].review.offer, offer)
  for (const update of [review(2, { offer }), review(2, { authored: false, offer })])
    assert.throws(() => readOnly([own, update]), /authored/)
  const build = { rev: 'build1', origin }
  for (const update of [
    event(2, 'revision', build),
    event(2, 'ci', { ...build, result: 'ok' }),
    event(2, 'stage', { ...build, env: 'stage', result: 'ok' }),
    event(2, 'test', { ...build, env: 'stage', result: 'ok' }),
    event(2, 'approve', { builds: { [ref]: build.rev }, until: at(20) }),
  ]) {
    assert.throws(() => readOnly([own, update]), /事件与委托不匹配/)
  }
  const batch = { id: 'batch', project: 'Atlas', title: '一批', owner: '负责人', items: [ref], closeAt: at(20) }
  assert.throws(() => replay({ schema: 1, work: [analysis], batches: [batch], events: [own], asOf: at(60) }))
})

test('只读评审按真实来源保留连接前读回，换版、旧票、重开和叫停不能复活过期建议', () => {
  const own = review(1, { authored: true, offer })
  const foreign = review(2, { origin: 'gerrit_' + 'b'.repeat(64), reviewed: { patch: 'PS2', evidenceUrl } })
  const link = { ref, origin, project: analysis.project, goal: analysis.goal, after: at(20) }
  assert.equal(readOnly([own, foreign]).stats.authorReviews, 0)
  assert.equal(readOnly([own, foreign], [link]).stats.authorReviews, 1)
  assert.equal(readOnly([own], [{ ...link, origin: foreign.origin }]).stats.authorReviews, 0)
  const stale = review(10, { authored: true, offer, votes: ['Code-Review +2'] })
  const changed = readOnly([own, otherPatch, stale])
  assert.equal(changed.stats.authorReviews, 0)
  assert.equal(changed.items[0].review.patch, 'PS3')
  assert.equal(changed.items[0].review.step, undefined)
  const refreshed = review(11, { patch: 'PS3', authored: true, offer, reviewed: { patch: 'PS2', evidenceUrl } })
  assert.equal(readOnly([own, otherPatch, stale, refreshed]).stats.authorReviews, 1)
  for (const update of [
    review(2, { hold: '待核对' }),
    review(2, { closed: true }),
    event(2, 'comment', { origin, note: '需复核' }),
    event(2, 'stop', { note: '不再跟进' }),
  ])
    assert.equal(readOnly([own, update]).stats.authorReviews, 0)
})

test('作者评审和实测分开，其他人投票不代表作者看过。读回本人同版凭据才撤卡', () => {
  const events = [
    event(0, 'listening'),
    ready,
    event(2, 'revision', { rev: 'build9', origin }),
    event(3, 'ci', { origin, rev: 'build9', result: 'ok' }),
    event(4, 'stage', { origin, rev: 'build9', env: 'stage', result: 'ok' }),
    event(5, 'test', { origin, rev: 'build9', env: 'stage', result: 'ok' }),
  ]
  const beforeCI = run(events, 2).items[0]
  assert.equal(beforeCI.status, 'wait')
  assert.deepEqual(beforeCI.review.offer, offer)
  assert.equal(beforeCI.review.evidenceUrl, evidenceUrl)
  assert.deepEqual(beforeCI.review.votes, ['Code-Review +2'])
  assert.equal(item(...events.slice(0, 4)).checkpoint, 'ev3')
  assert.equal(item(...events).status, 'done')
  assert.deepEqual(item(...events).review.offer, offer)
  const checked = review(6, { reviewed: { patch: 'PS2', evidenceUrl: evidenceUrl + '#vote' } })
  const done = item(...events, checked)
  assert.equal(done.review.offer, undefined)
  assert.equal(done.review.reviewed.evidenceUrl, evidenceUrl + '#vote')
  assert.equal(done.status, 'done')
  const changed = item(...events, checked, otherPatch)
  assert.equal(changed.review.patch, 'PS3')
  assert.equal(changed.review.reviewed, undefined)
  assert.equal(changed.review.step, 'ev9')
  assert.notEqual(changed.status, 'done')
  const fresh = review(10, { patch: 'PS3', offer, reviewed: { patch: 'PS2', evidenceUrl } })
  assert.deepEqual(item(...events, checked, otherPatch, fresh).review.offer, offer)
})

test('评论重开撤回旧建议，回复不能代替平台读回，已改和不采纳依据按当前版本逐条保留', () => {
  const history = [
    ready,
    event(2, 'comment', { note: '补边界条件', origin }),
    event(3, 'resolved', { for: 'ev2', origin, note: '已回复' }),
  ]
  assert.equal(item(...history).review.offer, undefined)
  assert.equal(item(...history).review.action, 'refresh')
  history.push(review(4, { open: ['A', 'B'], offer }))
  assert.equal(item(...history).review.action, 'resolve')
  assert.equal(item(...history).review.offer, undefined)
  history.push(review(5, { open: ['B'], handled: [proof('A')] }))
  assert.deepEqual(item(...history).review.open, ['B'])
  history.push(review(6, { offer }))
  const partial = item(...history)
  assert.equal(partial.review.action, 'proof')
  assert.deepEqual(partial.review.missing, ['B'])
  assert.equal(partial.review.offer, undefined)
  assert.equal(partial.review.step, 'ev6')
  assert.equal(
    item(...history, event(8, 'delivery', { for: 'ev6', state: 'queued' }), review(7)).review.step,
    'ev6',
  )
  history.push(review(7, { handled: [proof('B', 'declined')], offer }))
  const both = item(...history)
  assert.deepEqual(both.review.handled, [proof('A'), proof('B', 'declined')])
  assert.deepEqual(both.review.offer, offer)
  assert.equal(both.review.step, undefined)
  assert.deepEqual(item(...[...history, ready].reverse()), both)
  const reopened = review(8, { open: ['B'] })
  const after = item(...history, reopened)
  assert.equal(after.review.offer, undefined)
  assert.deepEqual(after.review.handled, [proof('A')])
  assert.deepEqual(item(...history, reopened, review(9, { offer })).review.missing, ['B'])
  const next = item(...history, otherPatch, review(10, { patch: 'PS3', offer }))
  assert.equal(next.review.offer, undefined)
  assert.deepEqual(next.review.handled, [])
  assert.deepEqual(next.review.missing, ['A', 'B'])
})

test('旧版快照、重试、暂缓与叫停均不能留下过期的作者请求', () => {
  const old = review(11, { offer })
  const history = [ready, otherPatch, old]
  assert.equal(item(...history).review.offer, undefined)
  assert.ok(run(history).timeline.at(-1).reason)
  assert.equal(item(ready, review(2, { hold: '等待独立复核' })).review.offer, undefined)
  assert.equal(item(ready, review(2, { closed: true })).review.offer, undefined)
  assert.equal(item(ready, event(2, 'stop', { note: '先停' })).review?.offer, undefined)
  const again = event(10, 'review', { ...otherPatch, id: 'another', at: at(10) })
  assert.equal(item(...history, again).review.step, 'ev9')
  const later = { ...otherPatch, seenAt: at(24) }
  assert.deepEqual(run([ready, later], 20).items[0].review.offer, offer)
  assert.equal(run([ready, later], 25).items[0].review.offer, undefined)
})

test('不完整的平台记录不能作为有效递交或处置凭据', () => {
  for (const fields of [
    { open: undefined },
    { open: ['a', 'a'] },
    { open: ['a'], handled: [proof('a')] },
    { handled: [{ ...proof('a'), outcome: 'replied' }] },
    { handled: [{ ...proof('a'), evidenceUrl: undefined }] },
    { evidenceUrl: 'data:text/plain,invalid' },
    { reviewed: true },
    { origin: 'other' },
    { eligibleAt: at(9) },
    { missing: ['A'] },
    { signal: 'checks', note: '分项变化', offer },
    { offer: { ...offer, risk: '' } },
  ])
    assert.throws(() => item(review(1, fields)))
})

test('初接入恰逢同秒换版，未见过的旧快照也不能抢走新版', () => {
  const old = { ...ready, at: otherPatch.at, id: 'z-old' }
  const current = review(10, { patch: 'PS3', open: ['case'] })
  for (const events of [
    [otherPatch, old, current],
    [current, old, otherPatch],
  ]) {
    assert.equal(item(...events).review.patch, 'PS3')
    assert.equal(item(...events).review.offer, undefined)
    assert.deepEqual(item(...events).review.open, ['case'])
  }
  assert.equal(item(otherPatch, old).review.offer, undefined)
  assert.equal(
    item(ready, review(3, { patch: 'PS10' }), review(4, { patch: 'PS7', offer })).review.patch,
    'PS10',
  )
})

test('同版漏传作者凭据不重催，原平台明确撤销后可再次递交', () => {
  const reviewed = { patch: 'PS2', evidenceUrl: evidenceUrl + '#author' }
  const first = review(2, { reviewed })
  const signal = event(3, 'review', { origin, patch: 'PS2', signal: 'checks', note: '分项有变' })
  for (const events of [[first], [first, signal]]) {
    const latest = item(...events, review(4, { offer }))
    assert.equal(latest.review.offer, undefined)
    assert.deepEqual(latest.review.reviewed, reviewed)
  }
  assert.deepEqual(item(first, review(4, { reviewed: null, offer })).review.offer, offer)
})

test('确认是自己的产出却漏了递交时，先让原会话补判断，有暂缓理由就等', () => {
  const mine = review(1, { authored: true })
  const pending = item(mine)
  assert.equal(pending.review.action, 'prepare')
  assert.equal(pending.review.offer, undefined)
  assert.equal(pending.status, 'go')
  assert.match(pending.next, /原会话.*递交/)
  const hold = review(2, { hold: '旧客户端还缺一次对照' })
  assert.equal(item(mine, hold).review.action, undefined)
  assert.equal(item(mine, hold).review.offer, undefined)
  assert.deepEqual(item(mine, hold, review(3, { offer })).review.offer, offer)
  assert.equal(item(review(1)).review.action, undefined)
  assert.equal(item(mine, review(2, { closed: true })).review.action, undefined)
  assert.equal(item(mine, review(2, { authored: false, offer })).review.offer, undefined)
})

test('GitLab 提交号没有大小关系，不同提交须先核对来源，不再催旧版', () => {
  const common = { origin: 'gitlab_' + 'a'.repeat(64), patch: 'a'.repeat(40) }
  const first = review(1, { ...common, offer })
  const other = { ...common, patch: 'b'.repeat(40) }
  const uncertain = item(first, review(2, { ...other, offer }))
  assert.equal(uncertain.review.offer, undefined)
  assert.equal(uncertain.review.action, 'refresh')
  const updated = event(3, 'review', { ...other, signal: 'patch', note: '新提交' })
  const current = item(first, updated, review(4, { ...other, offer }), review(5, { ...common, offer }))
  assert.deepEqual(current.review.offer, offer)
  assert.equal(current.review.patch, other.patch)
})

test('补证可以推翻本版不采纳。核查已交付、风险仍在、尚无后续修订是三个事实', () => {
  const first = review(1, { authored: true, open: ['A', 'B'] })
  const cleared = review(2, { hold: '核对边界', handled: [proof('A', 'declined')] })
  const blocked = {
    ...proof('B'),
    outcome: 'needs_decision',
    note: '现有用例未覆盖空游标，修改超出本次核对范围',
  }
  const found = review(3, { handled: [blocked], offer })
  assert.equal(item(first, cleared).review.action, 'proof')
  const now = item(first, cleared, found)
  assert.equal(now.review.action, 'assess')
  assert.equal(now.review.step, 'ev3')
  assert.equal(now.review.offer, undefined)
  assert.match(now.detail, /补证.*风险/)
  assert.match(now.next, /项目.*判断/)
  assert.deepEqual(now.review.handled, [proof('A', 'declined'), blocked])
  const receiving = event(4, 'delivery', { party: 'Atlas', for: 'ev3', state: 'queued' })
  const receipt = event(5, 'started', { for: 'ev3', note: '评估原委托范围' })
  const recommendation = event(6, 'result', { for: 'ev3', note: '建议下一版补空游标处理，待确认修订范围' })
  const events = [first, cleared, found, receiving, receipt, recommendation]
  assert.equal(item(...events.slice(0, 4)).status, 'gap')
  assert.equal(item(...events.slice(0, 5)).status, 'active')
  const last = item(...events, review(7, { offer }))
  assert.equal(last.status, 'gap')
  assert.equal(last.review.assessment.note, recommendation.note)
  assert.equal(last.review.offer, undefined)
  assert.match(last.next, /没有.*修订.*回执/)
  assert.equal(item(...events, review(8, { handled: [proof('B')], offer })).review.assessment, undefined)
  assert.equal(item(...events, otherPatch).review.assessment, undefined)
  assert.equal(item(...events, otherPatch).review.offer, undefined)
  assert.equal(item(...events, event(8, 'stop', { note: '停下' })).review, undefined)
  assert.equal(item(first, cleared, found, { ...recommendation, for: 'ev2' }).review.assessment, undefined)
})

test('同一条已解释的意见后来证实存在遗漏，平台清零不能复活旧送审', () => {
  const reasons = review(1, { handled: [proof('A', 'declined')], offer })
  const conflict = review(2, {
    handled: [{ ...proof('A'), outcome: 'needs_decision', note: '复验未覆盖空页，原理由不成立' }],
  })
  const row = item(reasons, conflict, review(3, { offer }))
  assert.equal(row.review.offer, undefined)
  assert.equal(row.review.handled[0].note, '复验未覆盖空页，原理由不成立')
  assert.equal(row.review.action, 'assess')
})

test('平台清零后补证发现缺口，不能伪造一次平台读取或替另一条讨论作结', () => {
  const snapshot = review(1, { offer, votes: ['Verified +1'] })
  const evidence = (n, fields) =>
    event(n, 'review', {
      origin,
      patch: 'PS2',
      signal: 'evidence',
      evidenceUrl: 'https://tests.example.invalid/attempt/' + n,
      note: '本轮只核对证据，尚未委托修改',
      ...fields,
    })
  const missing = evidence(2, { missing: ['D1', 'D2'] })
  const start = event(3, 'started', { for: 'ev2', note: '开始核对实际范围' })
  const risk = { ...proof('D2'), outcome: 'needs_decision', note: '现有用例未覆盖空游标' }
  const outcome = evidence(4, { handled: [risk] })
  const events = [snapshot, missing, start, outcome]
  assert.equal(run(events, 1).items[0].review.offer.why, offer.why)
  assert.equal(run(events, 2).items[0].review.action, 'proof')
  assert.equal(run(events, 3).items[0].status, 'active')
  const final = item(...events)
  assert.equal(final.review.action, 'assess')
  assert.equal(final.review.offer, undefined)
  assert.equal(final.review.readAt, at(1))
  assert.equal(final.review.evidenceUrl, snapshot.evidenceUrl)
  assert.deepEqual(final.review.open, [])
  assert.deepEqual(final.review.votes, snapshot.votes)
  assert.deepEqual(final.review.missing, ['D1'])
  assert.equal(final.lastEvidenceAt, at(4))
  assert.deepEqual(item(...[...events, missing, outcome].reverse()), final)
  assert.ok(run([otherPatch, { ...outcome, at: at(10) }]).timeline.at(-1).reason)
  assert.throws(() => item(snapshot, { ...outcome, open: [] }))
  assert.throws(() => item(snapshot, { ...outcome, offer }))
})

test('原端已安排补证时等原回执。到可执行时间不等于接手，也不能再派一次', () => {
  const scheduled = event(2, 'review', {
    signal: 'evidence',
    origin,
    patch: 'PS2',
    evidenceUrl,
    missing: ['A'],
    eligibleAt: at(10),
    note: '由原端交付',
  })
  const history = [ready, scheduled, review(4)]
  assert.equal(run(history, 9).items[0].status, 'wait')
  const due = run(history, 10).items[0]
  assert.equal(due.status, 'gap')
  assert.match(due.detail, /尚无接手/)
  assert.equal(due.review.step, 'ev2')
  const take = event(11, 'started', { for: 'ev2', note: '本轮检查开始' })
  assert.equal(item(...history, take).status, 'active')
  const finding = event(12, 'review', {
    signal: 'evidence',
    origin,
    patch: 'PS2',
    evidenceUrl,
    note: '不改代码',
    handled: [{ ...proof('A'), outcome: 'needs_decision' }],
  })
  const next = item(...history, take, finding)
  assert.equal(next.review.action, 'assess')
  assert.equal(next.review.eligibleAt, undefined)
  assert.equal(next.status, 'go')
})

test('同版的分项变化或插入评论不能取消原端补证安排，也不能重复要项目会话判断', () => {
  const scheduled = event(2, 'review', {
    signal: 'evidence',
    origin,
    patch: 'PS2',
    evidenceUrl,
    missing: ['A'],
    eligibleAt: at(20),
    note: '原端已安排核查',
  })
  const checks = (n) => event(n, 'review', { signal: 'checks', origin, patch: 'PS2', note: '分项变化' })
  const comment = event(6, 'comment', { origin, note: '备注' })
  const reply = event(7, 'resolved', { origin, patch: 'PS2', for: comment.id, note: '已核实' })
  for (const added of [[checks(6)], [comment, reply]]) {
    const history = [ready, scheduled, ...added, review(8)]
    assert.equal(run(history, 9).items[0].status, 'wait')
    assert.equal(item(...history).review.step, scheduled.id)
    assert.equal(item(...history).review.eligibleAt, scheduled.eligibleAt)
    const issue = event(3, 'review', {
      signal: 'evidence',
      origin,
      patch: 'PS2',
      evidenceUrl,
      note: '只补证',
      handled: [{ ...proof('A'), outcome: 'needs_decision' }],
    })
    const sent = event(4, 'delivery', { for: issue.id, party: 'Atlas', state: 'queued' })
    const active = [ready, issue, sent, ...added, review(8, { offer })]
    assert.equal(item(...active).review.step, issue.id)
    assert.equal(item(...active).status, 'gap')
    const result = event(9, 'result', { for: issue.id, note: '建议新修订，尚未安排' })
    const done = item(...active, result, checks(10), review(11, { offer }))
    assert.equal(done.review.step, undefined)
    assert.equal(done.review.assessment.note, result.note)
    assert.equal(done.review.offer, undefined)
  }
})

test('未确认的另一提交只要求重读，不抹去真实实测。确认换版后才清掉原验证', () => {
  const source = 'gitlab_' + 'a'.repeat(64)
  const original = 'a'.repeat(40)
  const other = 'b'.repeat(40)
  const read = (n, patch) => review(n, { patch, origin: source, offer })
  const passed = [
    read(1, original),
    ...['revision', 'ci', 'stage', 'test'].map((kind, i) =>
      event(2 + i, kind, {
        origin: source,
        rev: 'candidate',
        ...(i ? { result: 'ok' } : {}),
        ...(i > 1 ? { env: 'stage' } : {}),
      }),
    ),
  ]
  const unexpected = read(6, other)
  const next = event(7, 'review', { origin: source, signal: 'patch', patch: other, note: '已核对当前提交' })
  assert.equal(item(...passed).status, 'done')
  assert.equal(item(...passed, unexpected).review.action, 'refresh')
  assert.equal(item(...passed, unexpected).review.offer, undefined)
  assert.equal(item(...passed, unexpected, read(7, original)).status, 'done')
  assert.notEqual(item(...passed, unexpected, next, read(8, other)).status, 'done')
})

test('同秒换版、读回、补证按事实依赖核对，不能让编号排序吞掉风险', () => {
  const old = { origin: 'gitlab_' + 'b'.repeat(64), patch: '3'.repeat(40) }
  const latest = { ...old, patch: '4'.repeat(40) }
  const initial = review(1, { ...old, offer })
  const patch = event(2, 'review', { ...latest, id: 'z-signal', signal: 'patch', note: '换版' })
  const read = review(2, { ...latest, id: 'r-read', offer })
  const issue = event(2, 'review', {
    ...latest,
    id: 'a-issue',
    signal: 'evidence',
    evidenceUrl,
    note: '范围待确认',
    handled: [{ ...proof('D'), outcome: 'needs_decision' }],
  })
  for (const history of [
    [initial, patch, read, issue],
    [issue, read, patch, initial],
  ]) {
    const row = item(...history)
    assert.equal(row.review.step, issue.id)
    assert.equal(row.review.action, 'assess')
    assert.equal(row.review.offer, undefined)
  }
})

test('一次补证说明不应成为长期暂缓理由。只有原会话明确暂缓时才等', () => {
  const missing = event(2, 'review', {
    origin,
    patch: 'PS2',
    signal: 'evidence',
    evidenceUrl,
    missing: ['D'],
    note: '需要对照用例',
  })
  const verified = event(3, 'review', {
    origin,
    patch: 'PS2',
    signal: 'evidence',
    evidenceUrl,
    handled: [proof('D')],
    note: '已复核',
  })
  const checked = [ready, missing, verified]
  assert.equal(item(...checked).review.action, 'refresh')
  assert.equal(item(...checked, review(4)).review.action, 'prepare')
  const hold = review(4, { hold: '等目标环境结果' })
  assert.equal(item(...checked, hold, review(5)).review.hold, hold.hold)
  assert.equal(item(...checked, hold, review(5)).review.action, undefined)
})

test('尚未绑定时，不能在甲的送审建议上展示乙的实测。连接后只取对应的证据', () => {
  const other = 'gitlab_' + 'b'.repeat(64)
  const passed = ['revision', 'ci', 'stage', 'test'].map((kind, i) =>
    event(i + 2, kind, {
      origin: other,
      rev: 'same-build',
      ...(i ? { result: 'ok' } : {}),
      ...(i > 1 ? { env: 'stage' } : {}),
    }),
  )
  const show = (events, source) =>
    replay(
      { schema: 1, asOf: at(20), events, work },
      undefined,
      source ? [{ ref, project: work[0].project, goal: 'test', origin: source }] : [],
    )
  for (const history of [
    [ready, ...passed],
    [...passed, review(6, { offer })],
  ]) {
    const mixed = show(history)
    assert.equal(mixed.stats.authorReviews, 0)
    assert.equal(mixed.items[0].status, 'gap')
    assert.match(mixed.items[0].detail, /评审来源/)
    assert.equal(mixed.items[0].review?.offer, undefined)
    const correct = show(history, origin)
    assert.equal(correct.stats.authorReviews, 1)
    assert.notEqual(correct.items[0].status, 'done')
    const another = show(history, other)
    assert.equal(another.items[0].status, 'done')
    assert.equal(another.stats.authorReviews, 0)
  }
  const foreign = event(4, 'comment', { origin: other, note: '来自另一个平台' })
  assert.equal(
    item(ready, foreign, event(5, 'resolved', { origin: other, for: foreign.id })).review?.offer,
    undefined,
  )
  assert.equal(item(ready, foreign, event(5, 'stop', { note: '先停' })).stopKind, 'requested')
})
