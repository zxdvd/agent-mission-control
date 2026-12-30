import assert from 'node:assert/strict'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Worker, isMainThread, parentPort, workerData } from 'node:worker_threads'
import { openStore } from './store.mjs'
import { replay } from './engine.mjs'

const at = '2026-12-21T10:00:00+08:00'
const early = '2026-12-21T02:02:00Z'
const late = '2026-12-21T02:10:00Z'
const project = '试跑项目'
const job = { id: 'item', project, title: '原评审', owner: '原负责人', goal: 'analysis' }
const event = {
  id: 'review',
  ref: job.id,
  kind: 'comment',
  at,
  seenAt: late,
  note: '只需分析',
  extra: { source: '试验', refs: ['a', { b: 1 }], flag: false, missing: null },
}
const note = { id: 'n1', project, at, text: '第一行\n第二行', extra: { labels: ['a', 'b'] } }
const stable = (store) => {
  const { asOf, ...data } = store.read()
  assert.ok(Number.isFinite(Date.parse(asOf)))
  return data
}

function atomicity(path) {
  const a = openStore(path),
    b = openStore(path)
  try {
    assert.deepEqual(stable(a), {
      schema: 1,
      revision: 0,
      work: [],
      events: [],
      batches: [],
      projects: [],
      notes: [],
    })
    assert.deepEqual(a.append({}), { added: 0, duplicates: 0, revision: 0 })
    assert.equal(b.receipt(event.id), null)
    const seed = { work: [job], events: [event], notes: [note] }
    assert.deepEqual(a.append(seed), { added: 3, duplicates: 0, revision: 1 })
    assert.equal(b.read().projects.length, 1)
    const generated = b.read().projects[0]
    assert.match(generated.id, /^[a-f0-9-]{36}$/)
    assert.deepEqual(b.receipt(event.id), event)
    assert.deepEqual(b.append({ ...seed, projects: [{ name: project }] }), {
      added: 0,
      duplicates: 4,
      revision: 1,
    })
    assert.deepEqual(b.append({ work: [Object.fromEntries(Object.entries(job).reverse())] }), {
      added: 0,
      duplicates: 1,
      revision: 1,
    })

    // An earlier delivery is new information without a new event identity.
    assert.equal(replay(a.read(), early).stats.visible, 0)
    const seenFirst = { ...event, seenAt: early }
    assert.deepEqual(b.append({ events: [seenFirst, event] }), { added: 0, duplicates: 2, revision: 2 })
    assert.deepEqual(a.receipt(event.id), seenFirst)
    assert.equal(replay(a.read(), early).stats.visible, 1)
    assert.equal(b.append({ events: [event] }).revision, 2)
    const initial = stable(a)
    const confidential = 'do-not-echo-record-content'
    const failures = [
      { projects: [{ id: 'p2', name: project }] },
      { projects: [{ ...generated, name: confidential }] },
      { projects: [{ name: 'bad\0key' }] },
      { work: [{ ...job, owner: confidential }] },
      { notes: [{ ...note, text: confidential }] },
      { notes: [{ id: 'bad-at', project, at: 'not-an-instant', text: confidential }] },
      { events: [{ ...event, extra: { ...event.extra, source: confidential } }] },
      { events: [{ ...event, seenAt: '2026-11-05T01:00:00Z' }] },
      { events: [{ ...event, seenAt: 'invalid' }] },
      {
        events: [
          {
            ...event,
            id: 'future',
            ref: confidential,
            at: '2099-01-01T00:00:00Z',
            seenAt: '2099-01-01T00:00:00Z',
          },
        ],
      },
      { events: [{ ...event, id: 'wrong-action', kind: 'test' }] },
      { work: [{ ...job, id: 'no-batch', project: '孤立', goal: 'production', env: 'staging' }] },
      { notes: [{ ...note, id: 'incomplete', extra: undefined }] },
      { schema: 2 },
      { work: null },
      { incompatibleCollection: [] },
    ]
    for (const payload of failures) {
      const staged = { projects: [{ id: 'rollback', name: '撤销测试' }, ...(payload.projects ?? [])] }
      const body = { ...payload, ...staged }
      assert.throws(
        () => a.append(body),
        (error) => error instanceof Error && !String(error).includes(confidential),
      )
      assert.deepEqual(stable(b), initial)
    }
    const noSeen = { ...event }
    delete noSeen.seenAt
    assert.throws(() => a.append({ events: [noSeen], notes: [{ ...note, text: confidential }] }))
    assert.deepEqual(b.receipt(event.id), seenFirst)
    assert.deepEqual(a.append({ events: [noSeen] }), { added: 0, duplicates: 1, revision: 3 })
    assert.deepEqual(b.receipt(event.id), noSeen)
    assert.deepEqual(a.append(b.read()), { added: 0, duplicates: 4, revision: 3 })
    const batchJob = { ...job, id: 'item2', goal: 'production', env: 'test' }
    const batch = {
      id: 'release',
      project,
      title: '一批',
      owner: '原负责人',
      items: [batchJob.id],
      closeAt: late,
    }
    assert.deepEqual(a.append({ work: [batchJob], batches: [batch] }), { added: 2, duplicates: 0, revision: 4 })
    assert.throws(() => b.append({ batches: [{ ...batch, closeAt: early }] }))
    const expected = stable(a)
    assert.deepEqual(expected.notes, [note])
    assert.deepEqual(expected.batches, [batch])
    return expected
  } finally {
    a.close()
    b.close()
  }
}

function deliveryBurst() {
  const db = openStore(':memory:')
  try {
    const work = Array.from({ length: 148 }, (_, i) => ({
      ...job,
      project: 'project' + (i % 6),
      id: 'item' + i,
    }))
    const events = work.map(({ id }, i) => ({ ...event, id: 'record' + i, ref: id }))
    const again = Array.from({ length: 80 }, (_, i) =>
      events.map((e) => ({ ...e, seenAt: i === 79 ? early : late })),
    ).flat()
    assert.deepEqual(db.append({ work, events }), { added: 296, duplicates: 0, revision: 1 })
    assert.equal(replay(db.read(), early).stats.visible, 0)
    assert.deepEqual(db.append({ events: again }), { added: 0, duplicates: 11840, revision: 2 })
    assert.equal(db.read().projects.length, 6)
    assert.equal(db.read().events.length, 148)
    assert.equal(replay(db.read(), early).stats.visible, 148)
    assert.deepEqual(db.append({ events }), { added: 0, duplicates: 148, revision: 2 })
  } finally {
    db.close()
  }
}

// Each worker opens a separate connection before the common start signal.
async function together(path, count, reserve = false) {
  const gate = new SharedArrayBuffer(4)
  const state = new Int32Array(gate)
  const writers = Array.from(
    { length: count },
    (_, i) => new Worker(new URL(import.meta.url), { workerData: { path, i, gate, reserve } }),
  )
  let ready = 0
  const runs = writers.map(
    (w) =>
      new Promise((resolve, reject) => {
        let value
        w.on('message', (message) => {
          if (message !== 'ready') {
            value = message
            return
          }
          if (++ready === count) {
            Atomics.store(state, 0, 1)
            Atomics.notify(state, 0)
          }
        })
        w.on('error', reject)
        w.on('exit', (code) => (code || !value ? reject(new Error('并发写入测试失败')) : resolve(value)))
      }),
  )
  return Promise.all(runs).finally(() => Promise.all(writers.map((w) => w.terminate())))
}

async function simultaneous(path) {
  const count = 6
  const results = await together(path, count)
  assert.deepEqual(results.map((x) => x.revision).sort(), [1, 2, 3, 4, 5, 6])
  assert.equal(
    results.reduce((total, x) => total + x.added, 0),
    count + 2,
  )
  assert.equal(
    results.reduce((total, x) => total + x.duplicates, 0),
    2 * (count - 1),
  )
  const db = openStore(path)
  try {
    const result = db.read()
    assert.equal(result.revision, count)
    assert.equal(result.projects.length, 1)
    assert.deepEqual(result.work, [job])
    assert.equal(result.events.length, 1)
    assert.equal(db.receipt(event.id).seenAt, early)
    assert.deepEqual(
      result.notes.map((n) => n.id).sort(),
      Array.from({ length: count }, (_, i) => 'note-' + i),
    )

    // Workers use different IDs. A UNIQUE constraint alone cannot prevent
    // them from granting the same delivery twice if the read is outside the lock.
    const winners = (await together(path, count, true)).flatMap(({ claim }) => (claim ? [claim] : []))
    assert.equal(winners.length, 1)
    const [winner] = winners
    assert.deepEqual(db.receipt(winner.id), winner)
    assert.equal(db.version(), count + 1)
    const committed = stable(db)
    assert.equal(
      db.reserve(() => undefined),
      undefined,
    )
    assert.equal(
      db.reserve(() => winner),
      undefined,
    )
    assert.throws(() => db.reserve(() => ({ ...winner, state: 'queued' })), /相同 ID/)
    assert.throws(() => db.reserve(() => ({ ...winner, id: 'bad', ref: 'absent' })), /未知事项/)
    assert.throws(() => db.reserve(() => ({ ...winner, id: 'lossy', extra: undefined })))
    assert.deepEqual(stable(db), committed)
  } finally {
    db.close()
  }
}

if (isMainThread) {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-store-check-'))
  try {
    const path = join(dir, 'restart.sqlite')
    const expected = atomicity(path)
    const after = openStore(path)
    const imported = openStore(':memory:')
    try {
      assert.deepEqual(stable(after), expected)
      const backup = JSON.stringify(after.read())
      assert.equal(imported.append(JSON.parse(backup)).revision, 1)
      assert.deepEqual(stable(imported), { ...expected, revision: 1 })
      assert.equal(imported.append(JSON.parse(backup)).added, 0)
    } finally {
      after.close()
      imported.close()
    }
    deliveryBurst()
    await simultaneous(join(dir, 'parallel.sqlite'))
    console.log(
      'SQLite 验证通过。覆盖原子回滚、11,840 次合成重投、最早可见时间、跨连接读写、重启恢复、导出还原及六路并发写入和领取。',
    )
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
} else {
  const { path, i, gate } = workerData
  const db = openStore(path)
  try {
    parentPort.postMessage('ready')
    Atomics.wait(new Int32Array(gate), 0, 0, 15000)
    if (workerData.reserve) {
      const claim = db.reserve(({ events, asOf }) => {
        if (events.some((e) => e.kind === 'delivery' && e.for === event.id)) return
        return { id: 'claim-' + i, ref: job.id, kind: 'delivery', for: event.id, state: 'claimed', at: asOf }
      })
      parentPort.postMessage({ claim })
    } else
      parentPort.postMessage(
        db.append({
          work: [job],
          events: [{ ...event, seenAt: i === 0 ? early : late }],
          notes: [{ ...note, id: 'note-' + i }],
        }),
      )
  } finally {
    db.close()
  }
}
