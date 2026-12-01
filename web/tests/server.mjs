// Run the built application with its own SQLite database and no external integrations.
import { spawn } from 'node:child_process'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('../../', import.meta.url))
const dir = await mkdtemp(join(tmpdir(), 'pmc-browser-'))
const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !key.startsWith('PMC_')))
const server = spawn(join(root, 'bin/pmc-server'), [
  '--listen', '127.0.0.1:18971',
  '--db', join(dir, 'browser.db'),
  '--web-dir', join(root, 'web/dist'),
], {
  env: { ...env, PMC_HC_BIN: join(dir, 'hc-unavailable'), PMC_API_TOKEN: 'browser-test-token' },
  stdio: 'inherit',
})
process.on('SIGINT', () => server.kill('SIGTERM'))
process.on('SIGTERM', () => server.kill('SIGTERM'))
server.on('error', async error => {
  console.error(error.message)
  await rm(dir, { recursive: true, force: true })
  process.exitCode = 1
})
server.on('exit', async code => {
  await rm(dir, { recursive: true, force: true })
  process.exitCode = code ?? 0
})
