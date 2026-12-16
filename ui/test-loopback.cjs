// 仅由 smoke.mjs 的隔离子进程载入。模拟 Codex 的监听地址，仍使用产品打包的 WebSocket 客户端。
const assert = require('node:assert/strict')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const socket = join(process.env.CODEX_HOME, 'app-server-control', 'app-server-control.sock')
const port = Number(readFileSync(socket, 'utf8'))
assert.ok(Number.isInteger(port) && port > 0 && port <= 65535)
const WS = require('../vendor/ws.cjs')
require.cache[require.resolve('../vendor/ws.cjs')].exports = class extends WS {
  constructor(url, ...options) {
    assert.equal(url, 'ws+unix://' + socket + ':/')
    super('ws://127.0.0.1:' + port + '/', ...options)
  }
}
