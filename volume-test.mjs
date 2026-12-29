// Ninety days of distinct facts. Assert sizes and behavior, not local hardware speed.
import { mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { openStore } from './store.mjs'
import { createApp } from './server.mjs'
import assert from 'node:assert/strict'
const root = mkdtempSync(join(tmpdir(), 'pmc-vol-'))
const db = join(root, 'work.sqlite')
for (const key of Object.keys(process.env)) if (key.startsWith('PMC_')) delete process.env[key]
const day = 86400000
const clock = Date.now()
const time = (offset = 0) => new Date(clock - offset).toISOString()
const work = JSON.parse(readFileSync(new URL('./sample.json', import.meta.url))).work.map((w, i) => ({
  ...w,
  ...(i < 48 ? { goal: 'schedule' } : i < 96 ? { goal: 'watch', rev: 'r52', windows: 120 } : { goal: 'task' }),
}))
const events = []
for (let n = 90; n >= 1; n--)
  for (const { id: ref, goal } of work) {
    const id = ref + '-' + n,
      at = time(n * day)
    if (goal === 'schedule') {
      events.push({ id, ref, at, kind: 'scheduled', due: time(n * day - 480000) })
      events.push({ id: id + '-done', ref, kind: 'run', at: time(n * day - 460000), result: 'ok', for: id })
    } else if (goal === 'watch') {
      events.push({
        id,
        ref,
        at,
        kind: 'sample',
        rev: 'r52',
        env: 'production',
        window: 'w' + n,
        complete: true,
        requests: 200,
        result: 'ok',
      })
    } else events.push({ id, ref, at, kind: 'started', note: '补充一轮核对记录，原会话继续执行' })
  }
let store = openStore(db),
  api = createApp(db)
async function inspect(label) {
  const start = performance.now()
  const res = await api.app.request('http://127.0.0.1/api/state', { headers: { Host: '127.0.0.1' } })
  const response = await res.text()
  const t1 = performance.now()
  const data = JSON.parse(response)
  console.log(
    label,
    JSON.stringify({
      bytes: Buffer.byteLength(response),
      ms: Math.ceil(t1 - start),
      items: data.items?.length,
      recordCount: data.timeline?.length,
      status: res.status,
    }),
  )
  assert.equal(data.items.length, 148)
  assert.equal(res.status, 200)
  return data
}
try {
  const t0 = performance.now()
  console.log('insert', store.append({ events, work }), 'ms', Math.round(performance.now() - t0))
  const d = await inspect('fetch')
  await inspect('repeat')
  assert.equal(d.timeline.length, 17640)
  assert.ok(d.sync)
  {
    const t = performance.now()
    const data = await api.app.request('http://127.0.0.1/api/state?sync=' + encodeURIComponent(d.sync), {
      headers: { Host: '127.0.0.1' },
    })
    const body = await data.text()
    assert.equal(JSON.parse(body).same, true)
    assert.ok(Buffer.byteLength(body) < 100)
    console.log('conditional', Buffer.byteLength(body), 'ms', Math.ceil(performance.now() - t))
  }
  const now = performance.now()
  console.log(
    'new event',
    store.append({
      events: [{ id: 'newest', ref: work.at(-1).id, kind: 'result', at: time(), note: '已核实有结果' }],
    }),
    'ms',
    Math.round(performance.now() - now),
  )
  const changed = await inspect('changed')
  assert.notEqual(d.sync, changed.sync)
  assert.equal(changed.timeline.length, 17641)
  assert.equal(changed.items.find((i) => i.id === work.at(-1).id).status, 'done')
  console.log('resident', Math.round(process.memoryUsage().rss / 1048576), 'MB')
} finally {
  api.close()
  store.close()
  rmSync(root, { recursive: true, force: true })
}
