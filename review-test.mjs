import assert from 'node:assert/strict'
import test from 'node:test'
import { spawnSync } from 'node:child_process'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createHash } from 'node:crypto'
import { replay } from './engine.mjs'

const script = fileURLToPath(new URL('./review.mjs', import.meta.url))
const gl = {
  object_kind: 'note',
  event_type: 'note',
  user: { username: 'fake-user', name: 'fake-name' },
  project: { id: 77, web_url: 'https://forge.example.invalid/private-repo' },
  object_attributes: {
    id: 500,
    note: 'test-private-comment https://sample.example.invalid/path',
    noteable_type: 'MergeRequest',
    noteable_id: 810,
    project_id: 77,
    type: 'DiffNote',
    created_at: '2026-12-21 09:30:22 UTC',
    updated_at: '2026-12-21 10:30:22 UTC',
    system: false,
    action: 'create',
  },
  merge_request: { id: 810, iid: 18, target_project_id: 77, source_project_id: 86 },
}
const cr = {
  type: 'comment-added',
  change: { project: 'private-repo', number: '209', url: 'https://review.example.invalid/c/project/+/209' },
  patchSet: { number: '2', revision: '1'.repeat(40) },
  author: { username: 'fake-user', email: 'fake-user@example.invalid', name: 'fake-name' },
  approvals: [{ type: 'Code-Review', value: '1' }],
  comment: 'Patch Set 2: Code-Review+1\n\ntest-private-comment',
  eventCreatedOn: 1750000000,
}
const attr = (obj) => ({ ...gl, object_attributes: { ...gl.object_attributes, ...obj } })
function invoke(args, body) {
  const input = typeof body === 'string' ? body : JSON.stringify(body)
  const r = spawnSync(process.execPath, [script, ...args], { input, encoding: 'utf8', timeout: 5000 })
  assert.ifError(r.error)
  assert.doesNotMatch(
    r.stdout + r.stderr,
    /test-private-comment|private-repo|fake-user|fake-name|example\.invalid|https?:\/\//,
  )
  return r
}
function ok(source, body, ...extra) {
  const r = invoke([source, '--work', 'lc18', ...extra], body)
  assert.equal(r.status, 0, r.stderr)
  const parsed = JSON.parse(r.stdout)
  assert.deepEqual(Object.keys(parsed), ['events'])
  assert.ok(Array.isArray(parsed.events))
  for (const e of parsed.events) {
    assert.deepEqual(Object.keys(e).sort(), ['at', 'id', 'kind', 'note', 'origin', 'ref'])
    assert.match(e.id, /^[a-zA-Z0-9_-]{1,80}$/)
    assert.match(e.origin, /^(gitlab|gerrit)_[0-9a-f]{64}$/)
    assert.equal(e.ref, 'lc18')
    assert.equal(e.kind, 'comment')
    assert.equal(e.at, new Date(e.at).toISOString())
  }
  return { ...parsed, warning: r.stderr }
}
function reject(source, body) {
  const r = invoke([source, '--work', 'lc18'], body)
  assert.notEqual(r.status, 0)
  assert.equal(r.stdout, '')
  assert.ok(r.stderr.trim())
}

test('GitLab MR comment retains event time, hides payload, deduplicates redelivery', () => {
  const one = ok('gitlab', gl)
  const same = attr({ created_at: '2026-12-21T17:30:22.000000+08:00', updated_at: 'later' })
  assert.deepEqual(one, ok('gitlab', [gl, same], '-'))
  assert.deepEqual(one, ok('gitlab', [gl, gl].map((x) => JSON.stringify(x)).join('\n')))
  assert.equal(one.events.length, 1)
  assert.equal(one.events[0].at, '2026-12-21T09:30:22.000Z')
  assert.equal(one.events[0].note, 'GitLab MR !18 有新评论')
  assert.equal(one.warning, '')
  assert.equal(ok('gitlab', [gl, attr({ id: 501 })]).events.length, 2)
  reject('gitlab', [gl, { ...gl, merge_request: { ...gl.merge_request, iid: 19 } }])
})
test('Pure conversion pins one origin per host/project/review; comments remain distinct', async () => {
  const { convertReview } = await import(pathToFileURL(script).href)
  const digest = (fields) => createHash('sha256').update(JSON.stringify(fields)).digest('hex')
  const a = convertReview('gitlab', gl, 'lc18', 'REVIEW.EXAMPLE.INVALID')
  const b = convertReview('gitlab', attr({ id: 501 }), 'lc18', 'review.example.invalid')
  const other = { ...gl, merge_request: { ...gl.merge_request, iid: 19 } }
  assert.equal(a.origin, 'gitlab_' + digest(['review.example.invalid', '77', '18']))
  assert.equal(a.origin, b.origin)
  assert.notEqual(a.id, b.id)
  assert.notEqual(a.origin, convertReview('gitlab', other, 'lc18', 'review.example.invalid').origin)
  assert.notEqual(a.origin, convertReview('gitlab', gl, 'lc18', 'second.example.invalid').origin)
  assert.equal(a.origin, convertReview('gitlab', gl, 'another_work', 'review.example.invalid').origin)
  assert.deepEqual(a, ok('gitlab', gl, '--host', 'review.example.invalid').events[0])
  const g = convertReview('gerrit', cr, 'lc18', 'review.example.invalid')
  assert.equal(g.origin, 'gerrit_' + digest(['review.example.invalid', 'private-repo', '209']))
  assert.equal(g.origin, convertReview('gerrit', { ...cr, commentId: 'explicit' }, 'lc18', 'review.example.invalid').origin)
  assert.notEqual(
    g.origin,
    convertReview('gerrit', { ...cr, change: { ...cr.change, number: 210 } }, 'lc18', 'review.example.invalid').origin,
  )
  assert.equal(convertReview('gitlab', attr({ system: true }), 'lc18'), null)
  assert.throws(() => convertReview('gitlab', gl, '../bad'))
  assert.throws(() => convertReview('gitlab', gl, 'lc18', 'https://example.invalid/'))
  assert.throws(() => convertReview('not-a-provider', cr, 'lc18'))
})
test('No synthetic host fallback, no collision between instances', () => {
  const noURL = { ...gl, project: { id: 77 } }
  reject('gitlab', noURL)
  const a = ok('gitlab', noURL, '--host', '甲')
  const b = ok('gitlab', noURL, '--host', '乙')
  assert.notEqual(a.events[0].id, b.events[0].id)
  assert.deepEqual(ok('gitlab', gl, '--host', '甲'), a)
  const second = { ...cr, change: { ...cr.change, url: 'https://other.example.invalid/c/p/+/209' } }
  assert.notEqual(ok('gerrit', cr).events[0].id, ok('gerrit', second).events[0].id)
  reject('gerrit', [cr, second])
})
test('固定事项不能误收其他 CR 的历史，整批失败且没有部分输出', () => {
  for (const change of [{ number: 210 }, { project: 'another-repo' }]) {
    const next = { ...cr, change: { ...cr.change, ...change } }
    reject('gerrit', [cr, next].map((e) => JSON.stringify(e)).join('\n'))
  }
})
test('Gerrit common stream-events body warns on approximate identity; receipt is stable', () => {
  const result = ok('gerrit', [cr, cr])
  assert.match(result.warning, /近似去重/)
  assert.deepEqual(result, ok('gerrit', cr))
  assert.equal(result.events.length, 1)
  assert.equal(result.events[0].at, new Date(cr.eventCreatedOn * 1000).toISOString())
  assert.equal(result.events[0].note, 'Gerrit CR 209 有新评论')
  const extra = [
    cr,
    { ...cr, comment: 'another comment' },
    { ...cr, author: { username: 'name2' } },
    { ...cr, patchSet: { number: 3 } },
    { ...cr, eventCreatedOn: cr.eventCreatedOn + 1 },
  ]
  assert.equal(ok('gerrit', extra).events.length, 5)
})
test('Gerrit explicit message identity wins over payload changes', () => {
  const a = { ...cr, commentId: 'first', author: undefined, patchSet: undefined }
  const result = ok('gerrit', [a, { ...a, comment: 'different representation' }, { ...a, commentId: 'second' }])
  assert.equal(result.warning, '')
  assert.equal(result.events.length, 2)
})
test('Empty events, updates, system-only notifications and vote-only headers are ignored', () => {
  assert.deepEqual(
    ok('gitlab', [attr({ note: '\t ' }), attr({ system: true }), attr({ action: 'update' })]).events,
    [],
  )
  assert.deepEqual(
    ok('gerrit', [
      { ...cr, comment: '' },
      { ...cr, author: { type: 'SYSTEM' } },
      { ...cr, tag: 'autogenerated:gerrit:merged' },
      { ...cr, comment: 'Patch Set 2: Code-Review+2 Verified+1' },
    ]).events,
    [],
  )
  assert.equal(ok('gerrit', { ...cr, comment: 'Patch Set 2:\n\n(1 comment)' }).events.length, 1)
})
test('Malformed types, unreliable identities and contradictory time fail the whole batch privately', () => {
  for (const bad of [
    cr,
    [gl, attr({ noteable_type: 'Issue' })],
    attr({ id: undefined }),
    attr({ note: 123 }),
    attr({ created_at: '2026-04-30T00:00:00' }),
    attr({ created_at: '2026-02-30 12:00:00 UTC' }),
    attr({ project_id: 999 }),
    attr({ id: 1e20 }),
    [gl, attr({ created_at: '2026-12-21T09:30:23Z' })],
    '{"text":"test-private-comment"',
    'https://sample.example.invalid/path',
  ])
    reject('gitlab', bad)
  for (const bad of [
    gl,
    { ...cr, type: 'patchset-created' },
    { ...cr, author: { name: 'fake-name' } },
    { ...cr, eventCreatedOn: undefined },
    { ...cr, eventCreatedOn: 1750000000000 },
    { ...cr, patchSet: {} },
  ])
    reject('gerrit', bad)
  assert.notEqual(invoke(['gitlab', '--work', '../bad'], gl).status, 0)
})
test('Engine replay consumes adapter output once; a stopped task remains stopped', () => {
  const first = ok('gitlab', gl).events[0]
  const input = {
    schema: 1,
    asOf: '2026-12-21T10:00:00Z',
    work: [{ id: 'lc18', project: 'Atlas', owner: 'OwnerA', goal: 'analysis', title: 'Review' }],
    events: [first, first],
  }
  const original = replay(input)
  assert.equal(original.stats.duplicates, 1)
  assert.equal(original.items[0].status, 'go')
  const base = { ref: 'lc18', at: '2026-12-21T09:00:00Z' }
  input.events.push(
    { ...base, id: 's0', kind: 'stop', note: '停止' },
    { ...base, id: 's1', kind: 'stopped', for: 's0', at: '2026-12-21T09:05:00Z' },
  )
  const stopped = replay(input)
  assert.equal(stopped.stats.ignored, 1)
  assert.equal(stopped.items[0].status, 'stop')
})

test('Gerrit 单独 Code-Review -1 不唤醒，真实评论照交，混有其他分项负票才需重读', async () => {
  const { reviewSignal, convertReview } = await import('./review.mjs')
  const feedback = {
    ...cr,
    comment: 'Patch Set 2: Code-Review-1',
    approvals: [{ type: 'Code-Review', value: '-1' }],
  }
  const issue = { ...feedback, approvals: [...feedback.approvals, { type: 'Verified', value: -1 }] }
  assert.equal(reviewSignal('gerrit', feedback), null)
  assert.equal(convertReview('gerrit', feedback, 'demo'), null)
  assert.equal(reviewSignal('gerrit', issue).signal, 'checks')
  const human = { ...feedback, comment: feedback.comment + '\n\n需要覆盖空页' }
  assert.equal(reviewSignal('gerrit', human), null)
  assert.equal(convertReview('gerrit', human, 'demo').kind, 'comment')
})
