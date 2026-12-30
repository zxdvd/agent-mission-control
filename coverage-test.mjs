import test from 'node:test'
import assert from 'node:assert/strict'
import { attachCoverage } from './coverage.mjs'
import { replay } from './engine.mjs'

const at = (n) => new Date(Date.UTC(2026, 3, 1, 0, n)).toISOString()
const origin = 'gitlab_' + 'a'.repeat(64)
const other = 'gerrit_' + 'b'.repeat(64)
const work = { id: 'mr', project: 'Atlas', goal: 'test', env: 'staging2', title: '增量查询', owner: '原会话' }
const link = {
  ref: work.id,
  project: work.project,
  goal: work.goal,
  origin,
  enabled: true,
  after: at(1),
  session: '00000000-0000-4000-8000-000000000014',
}
const ev = (kind, n, extra = {}) => ({ ref: work.id, kind, id: kind + n, at: at(n), ...extra })
const comment = (n, from = origin) => ev('comment', n, { origin: from, note: '新意见' })
const build = { rev: 'r52', origin }
const ci = { ...build, result: 'ok' }
const stage = { ...ci, env: work.env }
const proof = [ev('revision', 2, build), ev('ci', 3, ci), ev('stage', 4, stage)]
function inspect(events, inputs = [link], definition = work, chats = []) {
  const result = replay({ schema: 1, asOf: at(9 * 1440), work: [definition], events })
  const before = structuredClone(result)
  attachCoverage(result.items, result.timeline, inputs, chats)
  const [{ coverage, ...item }] = result.items
  assert.deepEqual({ ...result, items: [item] }, before)
  return result.items[0]
}

test('被动接入的已部署事项，按发生时间区分未连接、早于连接、来源不符与尚无接手', () => {
  const events = [...proof.slice(0, 2), { ...proof[2], seenAt: at(15) }]
  for (const links of [[], [{ ...link, project: '另一个项目' }], [{ ...link, goal: 'analysis' }]])
    assert.match(inspect(events, links).coverage, /未连接/)
  assert.match(inspect(events, [{ ...link, after: at(5) }]).coverage, /早于连接/)
  assert.match(inspect(events, [{ ...link, origin: other }]).coverage, /来源/)
  assert.match(inspect(events, [{ ...link, after: at(4) }]).coverage, /接手回执/)
})

test('评审处理期间部署已到，评论解决后剩下待接手的部署步骤，一周后仍可见', () => {
  const events = [comment(1), ev('started', 2, { for: 'comment1', note: '原会话已接手' }), ...proof]
  assert.equal(inspect(events).coverage, undefined)
  events.push(ev('resolved', 5, { for: 'comment1' }))
  const item = inspect(events)
  assert.equal(item.checkpoint, 'stage4')
  assert.match(item.coverage, /接手回执/)
  for (const receipt of [
    ev('delivery', 6, { for: 'stage4', state: 'queued' }),
    ev('started', 6, { for: 'stage4', note: '已接手实测' }),
    ev('test', 6, stage),
    ev('stop', 6, { note: '停止' }),
  ])
    assert.equal(inspect([...events, receipt]).coverage, undefined)
})

test('只看当前仍待接手的评论，已解决、已投递、已接手无须再派，缺少来源需明示', () => {
  const analysis = { ...work, goal: 'analysis' }
  const links = [{ ...link, goal: 'analysis' }]
  const events = [
    comment(1, other),
    comment(2, other),
    comment(3, other),
    ev('resolved', 4, { for: 'comment1' }),
    ev('delivery', 5, { for: 'comment2', state: 'unknown' }),
    ev('started', 6, { for: 'comment3', note: '已接手' }),
  ]
  assert.equal(inspect(events, links, analysis).coverage, undefined)
  assert.equal(inspect([...events, comment(7)], links, analysis).coverage, '尚未收到接手回执')
  assert.match(inspect([...events, ev('comment', 7, { note: '来自旧记录' })], links, analysis).coverage, /来源/)
})

test('同一事项多个待处理评论仅标一次，已叫停验证仍保留评论，忽略错误环境及旧构建', () => {
  const events = [
    ...proof,
    ev('stage', 5, { ...stage, env: 'preview', origin: other }),
    ev('ci', 6, { rev: 'old', origin: other, result: 'ok' }),
  ]
  assert.equal(inspect(events).coverage, '尚未收到接手回执')
  const narrowed = [...events, ev('stop', 7, { scope: 'verification', note: '不验证了' })]
  assert.equal(inspect(narrowed).coverage, undefined)
  assert.equal(inspect([...narrowed, comment(8), comment(9)]).coverage, '尚未收到接手回执')
  assert.equal(inspect([], []).coverage, undefined)
  assert.equal(inspect([], [], { ...work, goal: 'task' }).coverage, undefined)
})

test('失败的 CI、部署和实测也能标记待核查，成功证据与已接手状态不误标', () => {
  const steps = [...proof, ev('test', 5, stage)]
  for (let n = 1; n < steps.length; n++) {
    const failure = { ...steps[n], result: 'failed' }
    const events = [...steps.slice(0, n), failure]
    assert.match(inspect(events).coverage, /接手回执/)
    assert.equal(
      inspect([...events, ev('started', 6, { for: failure.id, note: '开始核查' })]).coverage,
      undefined,
    )
  }
  assert.equal(inspect(steps).coverage, undefined)
})

test('越出原委托的风险明确指出项目主会话和原评审的连接缺口', () => {
  const evidenceUrl = 'https://fixture.example.invalid/core/18'
  const finding = ev('review', 5, {
    origin,
    signal: 'snapshot',
    patch: 'd'.repeat(40),
    open: [],
    evidenceUrl,
    handled: [{ id: 'A', outcome: 'needs_decision', note: '还缺范围确认', evidenceUrl }],
  })
  assert.equal(inspect([finding], []).coverage, '未连接项目主会话和原评审会话')
  assert.equal(inspect([finding]).coverage, '未连接项目主会话')
  assert.equal(inspect([finding], [], work, ['Atlas']).coverage, '未连接原评审会话')
  assert.equal(inspect([finding], [link], work, ['Atlas']).coverage, '项目主会话尚无接手回执')
})
