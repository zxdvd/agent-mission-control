import { strict as assert } from 'node:assert'
import { spawnSync } from 'node:child_process'
import { appendFileSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

test('离线查看只显示当前回合的回复和用量', t => {
  const home = mkdtempSync(join(tmpdir(), 'pmc-test-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(home, 'sessions'))
  const log = join(home, 'sessions', 'rollout-test-' + id + '.jsonl')
  const write = (type: string, turn_id: string, data: object) =>
    appendFileSync(log, JSON.stringify({ type, payload: { turn_id, ...data } }) + '\n')
  const read = () => {
    const result = spawnSync(process.execPath, [join(import.meta.dirname, 'pmc.ts'), id], {
      env: { CODEX_HOME: home, PATH: '' }, encoding: 'utf8'
    })
    assert.equal(result.status, 0, result.stderr)
    return result
  }
  write('event_msg', 'a', { type: 'task_started', turn_attribution: { turn_trigger: 'exec' } })
  write('token_usage_record', 'a', { response_id: 'previous' })
  write('event_msg', 'a', { type: 'task_complete', last_agent_message: '旧回复' })
  write('event_msg', 'b', { type: 'task_started', turn_attribution: { turn_trigger: 'goal' } })
  assert.equal(read().stdout, '')
  for (const n of [4, 9, 9]) {
    write('token_usage_record', 'b', {
      response_id: 'response-' + n,
      turn_token_usage: { input_tokens: n, cached_input_tokens: 3, output_tokens: 2 },
      thread_token_usage: { input_tokens: 1000 }
    })
  }
  write('event_msg', 'b', { type: 'task_complete', last_agent_message: '新回复' })
  const result = read()
  assert.equal(result.stdout.trim(), '新回复')
  assert.match(result.stderr, /触发 goal.*2 个响应/)
  assert.match(result.stderr, /输入 9（缓存 3，未缓存 6），输出 2/)
  write('event_msg', 'c', { type: 'task_started' })
  write('event_msg', 'c', { type: 'turn_aborted', duration_ms: 170000 })
  const aborted = read()
  assert.equal(aborted.stdout, '')
  assert.match(aborted.stderr, /已中断.*170 秒.*用量未知/)
  assert.doesNotMatch(aborted.stderr, /触发 goal|2 个响应/)
})
