// Adversarial histories for one Atlas batch. Run with node challenge.mjs.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { replay } from './engine.mjs'

const at = (minute) => '2026-12-11T12:' + String(minute).padStart(2, '0') + ':00+08:00'
const common = { project: 'Atlas', owner: '原执行者' }
const task = (id, title) => ({ ...common, id, title, goal: 'production', env: 'staging' })
const work = [task('report', '研发周报'), task('page', '部署页')]
const batches = [{ ...common, id: 'ship', title: '联合发布', items: ['report', 'page'], closeAt: at(48) }]
const builds = { report: 'A', page: 'P' }
const updated = { ...builds, report: 'B' }
const event = (id, ref, kind, minute, extra) => ({ id, ref, kind, at: at(minute), ...extra })
const evidence = (ref, rev, start) =>
  ['revision', 'ci', 'stage', 'test'].map((kind, i) =>
    event(kind + rev, ref, kind, start + i, {
      rev,
      ...(i > 0 ? { result: 'ok' } : {}),
      ...(i > 1 ? { env: 'staging' } : {}),
    }),
  )
const approved = [
  ...evidence('report', 'A', 1),
  ...evidence('page', 'P', 1),
  event('approveA', 'ship', 'approve', 6, { builds, until: at(47) }),
]
const release = (versions) => event('deployed', 'ship', 'released', 19, { builds: versions })
const check = (events, minute = 35) => {
  const output = replay({ schema: 1, work, events, batches, asOf: at(minute) })
  return {
    status: (id) => output.items.find((row) => row.id === id).status,
    asks: output.items.filter((row) => row.status === 'ask').map((row) => row.id),
  }
}

test('换构建后仍需实测，补齐证据只重问整批一次，旧放行不得沿用', () => {
  const steps = [...approved, ...evidence('report', 'B', 8)]
  assert.deepEqual(check(steps, 10).asks, [])
  assert.deepEqual(check(steps, 11).asks, ['ship'])
  assert.deepEqual(check(steps, 48).asks, [])
  assert.equal(check([...steps, release(updated)]).status('ship'), 'risk')
  const renewed = event('approveB', 'ship', 'approve', 14, { builds: updated, until: at(47) })
  assert.equal(check([...steps, renewed, release(updated)]).status('ship'), 'done')
})

test('撤回本次发布不会停掉评审，撤回后仍然部署应提示风险', () => {
  const revoke = event('revokeA', 'ship', 'revoke', 7, { for: 'approveA', note: '今晚不发，评审继续' })
  const steps = [...approved, revoke]
  assert.deepEqual(check(steps).asks, [])
  const comment = event('newComment', 'report', 'comment', 11, { note: '新评审意见' })
  assert.equal(check([...steps, comment]).status('report'), 'go')
  assert.equal(check([...steps, release(builds)]).status('ship'), 'risk')
})

test('实际部署 B 却只批准过 A，即使 B 的生产样本正常也不能验收原项', () => {
  const sample = event('healthy', 'report', 'sample', 21, {
    rev: 'B',
    env: 'production',
    requests: 17,
    complete: true,
    result: 'ok',
    window: 'first',
  })
  const result = check([...approved, release(updated), sample])
  assert.equal(result.status('ship'), 'risk')
  assert.equal(result.status('report'), 'gap')
})

test('迟到的实测不能补认先前放行，补证后明确重新放行则可通过', () => {
  const delayed = approved.map((e) => (e.id === 'testA' ? { ...e, seenAt: at(22) } : e))
  const steps = [...delayed, release(builds)]
  assert.equal(check(steps, 20).status('ship'), 'risk')
  assert.equal(check(steps, 23).status('ship'), 'risk')
  const later = event('renew', 'ship', 'approve', 23, { builds, until: at(47) })
  const after = { ...release(builds), at: at(25) }
  assert.equal(check([...delayed, later, after]).status('ship'), 'done')
})

test('改派后只认新决定的回执，旧回执迟到不会凑齐接手方', () => {
  const shared = [{ ...common, id: 'slot', title: '测试机', goal: 'shared', parties: ['CLI', 'Harbor', 'QA'] }]
  const msg = (id, kind, minute, rest) => event(id, 'slot', kind, minute, rest)
  const events = [
    msg('q', 'question', 1, { note: '保留原预约吗', until: at(12), fallback: '保留 CLI' }),
    msg('first', 'answer', 2, { for: 'q', note: '保留 CLI' }),
    msg('updated', 'answer', 4, { for: 'q', note: '改给 Harbor' }),
    msg('one', 'receipt', 6, { for: 'updated', party: 'CLI', note: '收到' }),
    msg('two', 'receipt', 7, { for: 'updated', party: 'Harbor', note: '收到' }),
    msg('stale', 'receipt', 10, { for: 'first', party: 'QA', note: '原方案收到' }),
    msg('three', 'receipt', 16, { for: 'updated', party: 'QA', note: '改期已收到' }),
  ]
  const current = (minute) => replay({ schema: 1, work: shared, events, asOf: at(minute) }).items[0]
  assert.equal(current(1).status, 'ask')
  assert.equal(current(14).status, 'gap')
  assert.deepEqual(current(14).missing, ['QA'])
  assert.equal(current(17).status, 'done')
})

test('另一端叫停，超时和旧回执都不能证明这次已停止', () => {
  const items = [{ ...common, id: 'review', title: '评审', goal: 'analysis' }]
  const events = [
    event('old', 'review', 'stop', 3, { note: '上次暂停' }),
    event('latest', 'review', 'stop', 5, { note: '这次暂停' }),
    event('stale', 'review', 'stopped', 6, { for: 'old' }),
    event('new', 'review', 'comment', 7, { note: '新评论' }),
    event('ack', 'review', 'stopped', 45, { for: 'latest' }),
  ]
  const current = (minute) => replay({ schema: 1, work: items, events, asOf: at(minute) }).items[0]
  assert.equal(current(40).status, 'gap')
  assert.equal(current(46).status, 'stop')
})
