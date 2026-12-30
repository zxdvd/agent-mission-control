// Offline evidence only. No sessions or deployment systems are contacted.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

const at = (minute) => new Date(Date.UTC(2026, 11, 17, 13, minute)).toISOString()
const origin = 'gitlab_' + 'a'.repeat(64)
const ref = 'mr17',
  rev = 'r17',
  env = 'staging'
const common = { project: 'Atlas', owner: '原会话', title: '周报' }
const event = (kind, minute, extra) => ({ id: kind + minute, ref, kind, at: at(minute), ...extra })
const steps = ['ci', 'stage', 'test']
const proof = (kind, minute, extra) =>
  event(kind, minute, {
    rev,
    origin,
    result: 'ok',
    ...(kind === 'ci' ? {} : { env }),
    ...extra,
  })
const revision = event('revision', 0, { rev })
const passed = [revision, ...steps.map((step, i) => proof(step, i + 1))]
const builds = { [ref]: rev }
const permit = (minute) => event('approve', minute, { ref: 'batch', builds, until: at(55) })
const release = event('released', 20, { ref: 'batch', builds })

test('同刻构建冲突使旧证据和旧放行失效。后续读回同名构建仍须重新核验', () => {
  const same = event('revision', 5, { rev })
  const different = { ...same, id: 'other', rev: 'r18', seenAt: at(8) }
  const history = [...passed, same, different, proof('ci', 6)]
  assert.equal(read(history, 'test', 7).item.status, 'done')
  const clash = read(history)
  assert.equal(clash.item.status, 'gap')
  assert.match(clash.item.detail, /不同候选/)
  assert.equal(clash.item.checkpoint, undefined)
  assert.equal(clash.timeline.filter((e) => e.kind === 'revision' && e.reason).length, 2)
  const clarified = [...history, event('revision', 9, { rev })]
  assert.notEqual(read(clarified).item.status, 'done')
  const fresh = [...clarified, ...steps.map((kind, i) => proof(kind, i + 10))]
  assert.equal(read(fresh).item.status, 'done')
  assert.equal(read([...fresh, permit(4), release], 'production').batch.status, 'risk')
  assert.equal(read([...fresh, permit(4), permit(15), release], 'production').batch.status, 'done')
})

test('同刻另一评审的候选构建不影响已绑定的原来源', () => {
  const work = [{ ...common, goal: 'test', id: ref, env }]
  const wrong = { ...revision, id: 'wrong', rev: 'r18', origin: 'gitlab_' + 'b'.repeat(64) }
  const events = [wrong, { ...revision, origin }, ...passed.slice(1)]
  const report = replay({ schema: 1, work, events, asOf: at(6) }, undefined, [
    { ref, project: common.project, goal: 'test', origin },
  ])
  assert.equal(report.items[0].status, 'done')
  assert.match(report.timeline.find((e) => e.id === wrong.id).reason, /来源/)
})

test('不同评审的同名构建和环境不能拼成实测结果，也不能拿来放行', () => {
  const other = 'gitlab_' + 'b'.repeat(64)
  const history = [...passed.slice(0, -1), proof('test', 4, { origin: other })]
  assert.notEqual(read(history).item.status, 'done')
  assert.match(read(history).timeline.at(-1).reason, /来源/)
  assert.notEqual(read([...history, permit(5)], 'production').batch.status, 'wait')
  assert.equal(read([...history, proof('test', 6)]).item.status, 'done')
})

test('已连接的评审按确切来源补齐同一构建，先到的无关 CI 不能抢占它', () => {
  const wrong = proof('ci', 1, { origin: 'gitlab_' + 'b'.repeat(64) })
  const work = [{ ...common, id: ref, env, goal: 'test' }]
  const check = (events) =>
    replay({ schema: 1, asOf: at(10), work, events }, undefined, [
      { ref, goal: 'test', project: common.project, origin },
    ])
  assert.equal(check([revision, wrong]).timeline.at(-1).reason.includes('来源'), true)
  assert.equal(
    check([revision, wrong, proof('ci', 2), proof('stage', 3), proof('test', 4)]).items[0].status,
    'done',
  )
})

test('过期或其他评审的回复不能关闭在新版仍待处理的意见', () => {
  const comment = event('comment', -1, { origin, note: '增加边界用例' })
  const history = [event('revision', -2, { rev: 'r16' }), comment, ...passed]
  for (const extra of [
    { rev: 'r16', origin },
    { rev, origin: 'gitlab_' + 'b'.repeat(64) },
  ]) {
    const receipt = event('resolved', 5, { for: comment.id, note: '已回复', ...extra })
    const { item, timeline } = read([...history, receipt])
    assert.equal(item.status, 'go')
    assert.match(timeline.at(-1).reason, /版本|来源/)
  }
})
function read(events, goal = 'test', minute = 50) {
  const work = [{ ...common, goal, id: ref, env }]
  const batches = goal === 'production' ? [{ ...common, id: 'batch', items: [ref], closeAt: at(60) }] : []
  const result = replay({ schema: 1, work, batches, events, asOf: at(minute) })
  return {
    item: result.items.find((i) => i.id === ref),
    batch: result.items.find((i) => i.id === 'batch'),
    timeline: result.timeline,
  }
}

for (const [index, step] of steps.entries()) {
  const failure = proof(step, 6, { result: 'failed', note: 'HTTP 500' })
  const recovery = steps.slice(index).map((kind, i) => proof(kind, 10 + i, { result: 'ok' }))
  test(step + ' 失败使这一步及后续证据失效，补齐后才能通过', () => {
    const history = [...passed, failure]
    const { item, timeline } = read(history)
    assert.equal(item.status, 'go')
    assert.equal(item.failedStep, step)
    assert.equal(item.checkpoint, failure.id)
    assert.match(item.detail, /失败.*HTTP 500/)
    assert.equal(timeline.at(-1).reason, '')
    assert.equal(timeline.at(-1).origin, origin)
    if (step !== 'test') {
      assert.notEqual(read([...history, proof('test', 7)]).item.status, 'done')
      assert.notEqual(read([...history, ...recovery.slice(0, -1)]).item.status, 'done')
    } else {
      assert.equal(read([...history, proof('ci', 7)]).item.failedStep, step)
    }
    const after = read([...history, ...recovery].reverse()).item
    assert.equal(after.status, 'done')
    assert.equal(after.failedStep, undefined)
    assert.equal(after.checkpoint, undefined)
  })

  test(step + ' 失败使原批次放行失效，重新通过不自动恢复授权', () => {
    const history = [...passed, permit(4), failure]
    const failed = read(history, 'production')
    assert.equal(failed.item.failedStep, step)
    assert.equal(failed.item.checkpoint, undefined)
    assert.equal(failed.batch.status, 'gap')
    const fresh = [...history, ...recovery]
    assert.equal(read(fresh, 'production').batch.status, 'ask')
    assert.equal(read([...fresh, release], 'production').batch.status, 'risk')
    assert.equal(read([...fresh, permit(16), release], 'production').batch.status, 'done')
    const late = read([...passed, permit(4), release, { ...failure, seenAt: at(25) }], 'production')
    assert.equal(late.batch.status, 'risk')
    assert.equal(late.item.releaseCheck, undefined)
  })
}

test('CI、部署和实测必须逐一回报明确结果，缺失、含糊和矛盾的状态字段不能冒充成功', () => {
  assert.equal(read(passed).item.status, 'done')
  for (const kind of steps) {
    const missing = structuredClone(passed)
    delete missing.find((e) => e.kind === kind).result
    assert.throws(() => read(missing), /result/)
    assert.throws(() => read([...missing, permit(4), release], 'production'), /result/)
    for (const extra of [
      { result: undefined },
      { result: '' },
      { result: 'error' },
      { result: false },
      { result: null },
      { status: 'failed' },
      { success: false },
      { ok: false },
      { result: 'ok', failed: true },
      { result: 'failed', success: true },
      { result: 'ok', hasFailed: true },
      { passed: false },
    ])
      assert.throws(() => read([...passed, proof(kind, 5, extra)]), /result/)
  }
})

test('旧构建、其他环境和已停止的验证仅留档，同一时刻的冲突不能判成功', () => {
  const failed = proof('test', 6, { result: 'failed' })
  for (const extra of [{ rev: 'old' }, { env: 'preview' }]) {
    const check = read([...passed, { ...failed, ...extra }])
    assert.equal(check.item.status, 'done')
    assert.ok(check.timeline.at(-1).reason)
  }
  const stop = event('stop', 5, { scope: 'verification', note: '只跟评审' })
  const halted = read([...passed, stop, failed]).item
  assert.equal(halted.failedStep, undefined)
  assert.equal(halted.checkpoint, undefined)
  const other = { ...failed, id: 'z-pass', result: 'ok' }
  assert.equal(read([...passed, other, failed]).item.failedStep, 'test')
  const moved = read([...passed, failed, event('revision', 8, { rev: 'new' })]).item
  assert.equal(moved.failedStep, undefined)
  assert.equal(moved.checkpoint, undefined)
})

test('重复、迟到的失败不能重派已接手的工作，也不能重新打开已通过的实测', () => {
  const fail = proof('test', 6, { result: 'failed' })
  const older = proof('test', 5, { result: 'failed', seenAt: at(14) })
  const history = [...passed, older, fail, fail, event('delivery', 7, { for: fail.id, state: 'queued' })]
  assert.equal(read(history).item.status, 'gap')
  history.push(event('started', 8, { for: fail.id, note: '开始核对' }), { ...fail, id: 'copy', at: at(10) })
  const current = read(history).item
  assert.equal(current.checkpoint, fail.id)
  assert.equal(current.status, 'active')
  const missingSeenAt = read(
    history.map((e) => (e.id === older.id ? proof('test', 5, { result: 'failed' }) : e)),
  )
  assert.equal(missingSeenAt.item.checkpoint, fail.id)
  assert.equal(missingSeenAt.item.status, 'active')
  const after = read([...history, proof('test', 12, { result: 'ok' })])
  assert.equal(after.item.status, 'done')
  assert.equal(after.item.checkpoint, undefined)
})

test('CI 已接手后交还监听，等待时不算沉默，真实部署再触发实测', () => {
  const history = [
    revision,
    passed[1],
    event('started', 3, { for: 'ci1', note: '已接手' }),
    event('listening', 4, { note: '等待原部署任务 52' }),
  ]
  const waiting = read(history, 'test', 15000).item
  assert.equal(waiting.status, 'wait')
  assert.equal(waiting.silentDays, undefined)
  assert.match(waiting.next, /部署任务 52/)
  history.push(proof('stage', 5))
  const fresh = read(history).item
  assert.equal(fresh.status, 'go')
  assert.equal(fresh.checkpoint, 'stage5')
  assert.equal(fresh.failedStep, undefined)
  history.push(event('started', 6, { for: 'stage5', note: '核对部署版本' }))
  assert.equal(read(history).item.status, 'active')
})
