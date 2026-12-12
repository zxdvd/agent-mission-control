import { spawn } from 'node:child_process'
import { existsSync } from 'node:fs'
import { createRequire } from 'node:module'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

export function localSocket() {
  const home = process.env.CODEX_HOME || join(homedir(), '.codex')
  const socket = join(home, 'app-server-control', 'app-server-control.sock')
  return existsSync(socket) ? socket : undefined
}

// 与 codex queue --resume 使用同一个本机服务。已连接时，关闭客户端不停止原会话。
export function connectCodex(
  cwd?: string,
  notify?: (message: any) => void,
  disconnected?: (error: Error) => void,
  socket = localSocket()
) {
  let write: (line: string) => void, stop: () => void
  let seq = 0,
    closed = false
  const pending = new Map<number, { resolve: (r: any) => void; reject: (e: Error) => void }>()
  const { promise: finished, resolve: done } = Promise.withResolvers<void>()
  function close(error?: Error) {
    if (closed) return
    closed = true
    for (const p of pending.values()) p.reject(error || Error('连接已关闭'))
    pending.clear()
    if (error) disconnected?.(error)
    stop()
  }
  const lost = () => {
    close(Error('Codex 已断开，请到原会话核对目标状态。'))
    done()
  }
  function receive(line: string) {
    if (closed) return
    let message
    try {
      message = JSON.parse(line)
    } catch {
      return close(Error('本机 Codex 返回了无法解析的消息。'))
    }
    if (message.method) return notify?.(message)
    const { id, result, error } = message
    const ack = pending.get(id)
    pending.delete(id)
    if (error) ack?.reject(Error(error.message))
    else ack?.resolve(result)
  }
  if (socket) {
    const WS: typeof WebSocket = createRequire(import.meta.url)('./vendor/ws.cjs')
    const client = new WS('ws+unix://' + socket + ':/')
    client.onmessage = (e) => receive(String(e.data))
    client.onerror = () => close(Error('本机 Codex 常驻服务连接失败，请检查原会话。'))
    client.onclose = lost
    write = (line) => {
      if (client.readyState === WS.CONNECTING)
        client.addEventListener('open', () => client.send(line), { once: true })
      else client.send(line)
    }
    stop = () => client.close()
  } else {
    const proc = spawn('codex', ['app-server'], {
      cwd,
      stdio: ['pipe', 'pipe', notify ? 'inherit' : 'ignore']
    })
    createInterface({ input: proc.stdout }).on('line', receive)
    proc.on('error', close)
    proc.stdin.on('error', close)
    proc.on('close', lost)
    write = (line) => proc.stdin.write(line + '\n')
    stop = () => {
      proc.stdin.end()
      proc.kill()
    }
  }
  function send(message: object) {
    if (!closed) write(JSON.stringify(message))
  }
  function rpc(method: string, params: object) {
    return new Promise<any>((resolve, reject) => {
      if (closed) return reject(Error('连接已关闭'))
      pending.set(++seq, { resolve, reject })
      send({ id: seq, method, params })
    })
  }
  const timeout = setTimeout(() => close(Error('连接本机 Codex 超时。')), 15000).unref()
  const ready = rpc('initialize', {
    clientInfo: { name: 'pmc_v4', version: '0.1' },
    capabilities: { experimentalApi: true }
  })
    .then(() => send({ method: 'initialized', params: {} }))
    .finally(() => clearTimeout(timeout))
  return { ready, rpc, send, close, finished }
}
