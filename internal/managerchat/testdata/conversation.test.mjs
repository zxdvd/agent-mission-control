import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { Readable } from 'node:stream'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { apply } from '../conversation.mjs'

const user = '继续核对发布记录 ' + 'x'.repeat(96_000)
const system = 'synthetic system text'
const response = '发送窗口已核对。'
const privateDiagnostic = 'synthetic-private-provider-detail'
const request = Buffer.from(JSON.stringify({ system, user, model: 'fixture', effort: 'low' }))

if (process.argv[2] === '--fixture') {
  const mode = process.argv[3]
  // Like the installed DSH process, initialize Node's stdio handle before reading.
  void process.stdin
  if (mode === 'input_read_failed') {
    Object.defineProperty(process, 'stdin', { value: Readable.from((async function* () {
      throw new Error(privateDiagnostic)
    })()) })
  }
  apply({
    get: () => ({ await: () => process.stdout.write('FIXTURE_READY\n') }),
    agentDefaultModel: { currentSelection() {
      if (mode === 'model_setup_failed') throw new Error(privateDiagnostic)
      return { model: 'default' }
    } },
    llm: { async *stream(options) {
      if (mode.startsWith('finish-error:')) {
        const failure = JSON.parse(mode.slice('finish-error:'.length))
        yield { type: 'finish', reason: { kind: 'error', failure: { message: privateDiagnostic, ...failure } } }
        return
      }
      switch (mode) {
        case 'provider_error':
          throw Object.assign(new Error(privateDiagnostic), { code: privateDiagnostic })
        case 'provider_aborted':
          yield { type: 'finish', reason: { kind: 'aborted', failure: { code: 'ABORTED', message: privateDiagnostic } } }
          return
        case 'tool_output':
          yield { type: 'finish', reason: { kind: 'tool-calls' } }
          return
        case 'tool_block':
          yield { type: 'block-start', index: 0, blockType: 'tool-call' }
          return
        case 'output_limit':
          yield { type: 'text-delta', text: privateDiagnostic.repeat(5_000) }
          return
        case 'model_token_limit':
          yield { type: 'finish', reason: { kind: 'max-tokens' } }
          return
        case 'model_incomplete':
          yield { type: 'text-delta', text: privateDiagnostic }
          return
      }
      assert.equal(options.system, system)
      assert.deepEqual(options.messages, [{ role: 'user', content: [{ type: 'text', text: user }] }])
      assert.equal(options.model, 'fixture')
      assert.equal(options.reasoningEffort, 'low')
      assert.equal(options.tools, undefined)
      yield { type: 'text-delta', text: response }
      yield { type: 'finish', reason: { kind: 'stop' } }
    } },
  })
} else {
  function fixture(mode, first, rest) {
    return new Promise((resolve, reject) => {
      const child = spawn(process.execPath, [fileURLToPath(import.meta.url), '--fixture', mode], { timeout: 5000 })
      let output = '', diagnostic = '', ready = false
      child.stdout.setEncoding('utf8').on('data', chunk => {
        output += chunk
        if (rest && !ready && output.includes('FIXTURE_READY\n')) {
          ready = true
          setTimeout(() => child.stdin.end(rest), 30)
        }
      })
      child.stderr.setEncoding('utf8').on('data', chunk => { diagnostic += chunk })
      child.stdin.on('error', rejectUnlessEarlyExit)
      function rejectUnlessEarlyExit(error) {
        if (error.code !== 'EPIPE' && error.code !== 'ERR_STREAM_DESTROYED') reject(error)
      }
      child.once('error', reject)
      child.once('close', (code, signal) => resolve({
        code, signal, output: output.replace('FIXTURE_READY\n', ''), diagnostic,
      }))
      if (rest) child.stdin.write(first)
      else child.stdin.end(first)
    })
  }

  test('a delayed second input chunk preserves the first UTF-8 code point and reaches the model', async () => {
    const split = request.indexOf(Buffer.from('继')) + 1
    const result = await fixture('success', request.subarray(0, split), request.subarray(split))
    assert.deepEqual(result, { code: 0, signal: null, output: `PMC_CONVERSATION ${JSON.stringify(response)}\n`, diagnostic: '' })
  })

  for (const code of ['input_read_failed', 'invalid_input', 'model_setup_failed', 'provider_error',
    'provider_aborted', 'tool_output', 'output_limit', 'model_incomplete']) {
    test(`emits only the fixed ${code} category on failure`, async () => {
      const input = code === 'invalid_input' ? `{${privateDiagnostic}` : JSON.stringify({ system, user: 'fixture' })
      const result = await fixture(code, input)
      assert.deepEqual(result, { code: 70, signal: null, output: `PMC_CONVERSATION_ERROR ${JSON.stringify(code)}\n`, diagnostic: '' })
    })
  }

  for (const [mode, code] of [['tool_block', 'tool_output'], ['model_token_limit', 'output_limit']]) {
    test(`rejects the ${mode} stream without emitting model content`, async () => {
      const result = await fixture(mode, JSON.stringify({ system, user: 'fixture' }))
      assert.deepEqual(result, { code: 70, signal: null, output: `PMC_CONVERSATION_ERROR ${JSON.stringify(code)}\n`, diagnostic: '' })
    })
  }

  for (const [failure, code] of [
    [{ status: 401, code: 'AUTH' }, 'provider_auth'],
    [{ status: 403 }, 'provider_auth'],
    [{ status: 429 }, 'provider_rate_limit'],
    [{ status: 503 }, 'provider_server'],
    [{ status: 422 }, 'provider_rejected'],
    [{ code: 'MISSING_CREDENTIAL' }, 'provider_credentials_missing'],
    [{ code: 'CONTEXT_WINDOW_EXCEEDED', status: 400 }, 'provider_context_limit'],
    [{ code: 'AUTH' }, 'provider_auth'],
    [{ code: 'RATE_LIMIT' }, 'provider_rate_limit'],
    [{ code: 'SERVER' }, 'provider_server'],
    [{ code: 'INVALID_REQUEST' }, 'provider_rejected'],
    [{ code: 'OTHER', message: `authentication failure ${privateDiagnostic}` }, 'provider_error'],
    [{ status: '401' }, 'provider_error'],
    [{ status: 601 }, 'provider_error'],
  ]) {
    test(`classifies a structured provider failure ${JSON.stringify(failure)}`, async () => {
      const result = await fixture('finish-error:' + JSON.stringify(failure), JSON.stringify({ system, user: 'fixture' }))
      assert.deepEqual(result, { code: 70, signal: null, output: `PMC_CONVERSATION_ERROR ${JSON.stringify(code)}\n`, diagnostic: '' })
    })
  }
}
