// Exercise the executor's CLI across processes. No real runner or inherited config.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const cli = fileURLToPath(new URL('./pmc.mjs', import.meta.url))
const at = (minutes = 0) => new Date(Date.now() + minutes * 60000).toISOString()
const slot = (ref, plan, minutes = 10) => ({ ref, plan, from: at(-10), until: at(minutes) })
const receipt = ({ ref, plan }, id, kind, extra) => ({ id, ref, kind, for: plan, at: at(), ...extra })

async function fixture(t, plans, times = {}, extra = []) {
  const cwd = mkdtempSync(join(tmpdir(), 'pmc-claim-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  const env = { HOME: cwd, USERPROFILE: cwd, PATH: cwd }
  const args = [cli, '--db', join(cwd, 'desk.sqlite'), '--json']
  const run = async (command, input) => {
    const output = await new Promise((resolve, reject) => {
      const child = execFile(
        process.execPath,
        [...args, ...command],
        { cwd, env, timeout: 15000 },
        (err, out) => (err ? reject(err) : resolve(out)),
      )
      child.stdin.on('error', reject)
      child.stdin.end(JSON.stringify(input))
    })
    return JSON.parse(output)
  }
  const work = [...new Set(plans.map((p) => p.ref))].map((id) => ({
    id,
    title: id,
    project: id,
    goal: 'schedule',
    owner: 'DSH',
  }))
  const events = plans.map(({ ref, plan }) => ({
    ref,
    id: plan,
    kind: 'scheduled',
    at: at(-60),
    due: at(90),
    ...times[plan],
  }))
  await run(['ingest', '-', '--passive'], { work, events: [...events, ...extra] })
  return {
    claim: (plans, options = {}, passive = false) =>
      run(['claim', '-', ...(passive ? ['--passive'] : [])], {
        capacity: 1,
        validUntil: at(60),
        plans,
        ...options,
      }),
    read: () => run(['export']),
    show: (ref) => run(['show', ref]),
    import: (data) => run(['ingest', '-', '--passive'], data),
    report: (...events) => run(['ingest', '-'], { events }),
  }
}

test('两台桌面和执行器共用暂停。外部已启用也不能覆盖本地改口，过期轮次不补跑', async (t) => {
  const old = slot('night', 'earlier')
  const next = slot('night', 'next')
  const f = await fixture(t, [old, next], { earlier: { startAt: at(-5) } })
  const setting = (id, action, fields = {}) => ({
    ref: 'night',
    kind: 'routine',
    at: at(),
    id,
    action,
    ...fields,
  })
  await f.report(setting('desk', 'pause'))
  await f.report(setting('host', 'external', { state: 'enabled' }))
  assert.equal((await f.claim([old])).checks[0].reason, 'paused')
  await f.report(setting('stale', 'resume', { for: 'wrong' }))
  assert.equal((await f.claim([next])).claimed, false)
  await f.report(setting('unhold', 'resume', { for: 'desk' }))
  assert.equal((await f.claim([old])).checks[0].reason, 'expired')
  const result = await f.claim([old, next])
  assert.equal(result.claimed, true)
  assert.equal(result.plan, 'next')
  assert.equal((await f.read()).events.filter((e) => e.kind === 'delivery').length, 1)
})

for (const same of [true, false]) {
  test(same ? '多进程抢同一轮只授权一次' : '不同项目同时争最后一个名额只授权一项', async (t) => {
    const slots = [slot('logs', 'a'), slot('perf', 'b')]
    const f = await fixture(t, slots)
    const options = { capacity: same ? 5 : 1 }
    const responses = await Promise.all(slots.map((s) => f.claim([same ? slots[0] : s], options)))
    assert.deepEqual(responses.map((r) => r.claimed).sort(), [false, true])
    const winner = responses.find((r) => r.claimed)
    const selected = slots.find((s) => s.plan === winner.plan)
    assert.equal(winner.ref, selected.ref)
    assert.equal(winner.until, selected.until)
    const rows = (await f.read()).events.filter((e) => e.kind === 'delivery')
    assert.equal(rows.length, 1)
    assert.deepEqual(
      [rows[0].ref, rows[0].for, rows[0].id, rows[0].state],
      [winner.ref, winner.plan, winner.id, 'claimed'],
    )
    assert.equal((await f.claim([selected], options)).claimed, false)
  })
}

test('预检、暂停、跳过、叫停、窗外及失效授权都不占位，整批参数无效时也不派第一条', async (t) => {
  const open = slot('ready', 'ok')
  const skip = slot('skip', 's')
  const blocked = [
    skip,
    slot('stop', 't'),
    { ...slot('pause', 'p'), paused: true },
    slot('fixed', 'early'),
    slot('late', 'due'),
    slot('past', 'closed', -1),
    { ...slot('future', 'later'), from: at(5) },
  ]
  const f = await fixture(t, [...blocked, open], { early: { startAt: at(5) }, due: { due: at(-1) } }, [
    receipt(skip, 'skipOne', 'stop', { note: '今晚跳过' }),
    { id: 'halt', ref: 'stop', at: at(), kind: 'stop', note: '停全部' },
  ])
  const before = await f.read()
  assert.equal(
    before.events.some((e) => e.kind === 'delivery'),
    false,
  )
  const validUntil = at(2)
  const preview = await f.claim([open], { validUntil }, true)
  assert.equal(preview.claimed, false)
  assert.deepEqual(preview.inFlight, [])
  assert.deepEqual(preview.selected, { ref: open.ref, plan: open.plan, until: validUntil })
  assert.equal((await f.claim([open], { validUntil: at(-1) })).claimed, false)
  const held = await f.claim(blocked)
  assert.equal(held.claimed, false)
  assert.deepEqual(
    held.checks.map((c) => c.reason),
    ['stopped', 'stopped', 'paused', 'early', 'expired', 'expired', 'early'],
  )
  await assert.rejects(f.claim([open, { ...skip, from: '2026-12-21T22:00' }]), { code: 1 })
  await assert.rejects(f.claim([open], { capacity: -1 }), { code: 1 })
  const after = await f.read()
  assert.equal(after.revision, before.revision)
  assert.deepEqual(after.events, before.events)
  const accepted = await f.claim([open], { validUntil })
  assert.equal(accepted.claimed, true)
  assert.equal(accepted.until, validUntil)
})

test('先领最早关窗的一轮，同项接手后仍占名额，实际失败释放名额，调查独立跟进', async (t) => {
  const first = slot('perf', 'fast', 3)
  const next = slot('perf', 'next', 12)
  const other = slot('logs', 'logs1', 7)
  const plans = [next, other, first]
  const f = await fixture(t, plans)
  const overlap = await f.claim([first, next])
  assert.equal(overlap.claimed, false)
  assert.deepEqual(
    overlap.checks.map((c) => c.reason),
    ['overlap', 'overlap'],
  )
  const claim = await f.claim([other, first], { capacity: 5 })
  assert.equal(claim.plan, first.plan)
  assert.equal((await f.claim([next], { capacity: 5 })).claimed, false)
  await f.report(
    receipt(first, 'accepted', 'delivery', { state: 'queued' }),
    receipt(first, 'taking', 'started', { note: '正在取样' }),
  )
  const active = await f.show('perf')
  assert.equal(active.item.status, 'active')
  assert.ok(active.events.every((e) => !e.reason))
  assert.equal((await f.claim([other])).claimed, false)
  const failure = receipt(first, 'failed', 'run', { result: 'failed' })
  await f.report(failure)
  assert.equal((await f.show('perf')).item.incident, failure.id)
  await f.report(receipt(first, 'inspect', 'delivery', { for: failure.id, state: 'queued' }))
  assert.equal((await f.show('perf')).item.incident, undefined)
  const following = await f.claim([first, next])
  assert.equal(following.claimed, true)
  assert.equal(following.plan, next.plan)
  await f.report(receipt(next, 'finished', 'run', { result: 'ok' }))
  assert.equal((await f.claim(plans)).plan, other.plan)
})

test('回执不明或只发出叫停要求仍占容量，原端确认停止后才让出', async (t) => {
  const a = slot('perf', 'night')
  const b = slot('logs', 'batch')
  const f = await fixture(t, [a, b])
  assert.equal((await f.claim([a])).claimed, true)
  await f.report(receipt(a, 'lost', 'delivery', { state: 'unknown' }))
  assert.equal((await f.claim([a], { capacity: 5 })).claimed, false)
  await f.report(receipt(a, 'skip', 'stop', { note: '撤回本次' }))
  const held = await f.claim([b])
  assert.equal(held.claimed, false)
  assert.deepEqual(held.inFlight, [a.plan])
  await f.report(receipt(a, 'ack', 'stopped', { for: 'skip' }))
  assert.equal((await f.claim([a, b])).plan, b.plan)
})

test('已有运行记录时，重试来源不明或时钟早于登记也不重新领取', async (t) => {
  const disputed = slot('perf', 'night')
  const skewed = slot('logs', 'before')
  const f = await fixture(t, [disputed, skewed])
  await f.report(
    receipt(disputed, 'retry', 'run', { result: 'ok', retryOf: 'absent' }),
    receipt(skewed, 'earlyRun', 'run', { result: 'ok', at: at(-61) }),
  )
  assert.equal((await f.claim([disputed, skewed])).claimed, false)
})

test('其他委托的接手或撤回用了相同编号，不会误挡本轮', async (t) => {
  const separate = slot('logs', 'daily')
  const unrelated = slot('perf', 'night')
  const f = await fixture(t, [separate, unrelated])
  await f.import({
    work: [{ id: 'daily', title: '整理日报', project: 'Docs', owner: 'A', goal: 'task' }],
    events: [
      { id: 'draft', ref: 'daily', for: 'daily', kind: 'started', at: at(), note: '开始撰写' },
      receipt(unrelated, 'wrongStop', 'stop', { for: 'daily', note: '误指向另一事项' }),
    ],
  })
  const mismatched = { ...separate, ref: unrelated.ref }
  assert.equal((await f.claim([mismatched])).claimed, false)
  assert.equal((await f.claim([separate])).claimed, true)
})
