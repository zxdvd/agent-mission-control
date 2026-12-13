import assert from 'node:assert/strict'
import { test } from 'node:test'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { evidence } from './evidence.ts'
import { readSession } from './pmc.ts'

test('原回复引用的本机文本按回合目录读取，不跟随下一轮目录、外部链接或同名文件', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-proof-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const cwd = join(root, 'old')
  mkdirSync(cwd)
  writeFileSync(join(root, 'sample.csv'), 'other')
  writeFileSync(join(cwd, 'sample.csv'), 'first')
  symlinkSync(join(root, 'sample.csv'), join(cwd, 'outside.csv'))
  const log = join(root, 'session.jsonl')
  const answer = '见 sample.csv 和 https://example.org/detail.json，另有 outside.csv'
  writeFileSync(log, [
    ['event_msg', { type: 'task_started', turn_id: 'first' }],
    ['turn_context', { cwd }],
    ['event_msg', { type: 'task_complete', last_agent_message: answer }],
    ['event_msg', { type: 'task_started', turn_id: 'second' }],
    ['turn_context', { cwd: root }]
  ].map(([type, payload]) => JSON.stringify({ type, payload })).join('\n') + '\n')
  const s = await readSession(log)()
  assert.equal(s.previousTurn, 'first')
  assert.equal(s.cwd, root)
  const reply = s.history[0]
  assert.equal((await evidence(reply, 'sample.csv')).text, 'first')
  await assert.rejects(evidence(reply, 'outside.csv'), /工作目录/)
  await assert.rejects(evidence(reply, 'detail.json'), /原回复/)
  await assert.rejects(evidence(reply, '../sample.csv'), /原回复/)
  await assert.rejects(evidence({ ...reply, kind: '委托' }, 'sample.csv'), /原回复/)
})

test('Markdown 的文件名只作标题，预览只认链接目标', async t => {
  const cwd = mkdtempSync(join(tmpdir(), 'pmc-link-'))
  t.after(() => rmSync(cwd, { recursive: true, force: true }))
  mkdirSync(join(cwd, 'proof'))
  writeFileSync(join(cwd, 'sample.md'), '同名旧稿')
  writeFileSync(join(cwd, 'proof', 'sample.md'), '复核稿')
  const reply = { kind: '回复', cwd, time: '', text: '[sample.md](proof/sample.md) 和 [sample.md](https://example.org/report)' }
  assert.equal((await evidence(reply, 'proof/sample.md')).text, '复核稿')
  await assert.rejects(evidence(reply, 'sample.md'), /原回复/)
})
