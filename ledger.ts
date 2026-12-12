// V3 是可选的本机只读来源。未安装 CLI 时，日常工作台只依赖原会话。
import { execFile } from 'node:child_process'
import { accessSync, constants } from 'node:fs'
import { delimiter, join } from 'node:path'
import { promisify } from 'node:util'

export const ledgerAvailable = (process.env.PATH || '').split(delimiter).some((dir) => {
  if (!dir) return false
  try {
    accessSync(join(dir, 'pmc'), constants.X_OK)
    return true
  } catch {
    return false
  }
})

const exec = promisify(execFile)
export async function pmc(...args: string[]) {
  try {
    const { stdout } = await exec('pmc', [...args, '--json'], { timeout: 15000, maxBuffer: 16 * 1024 * 1024 })
    return JSON.parse(stdout)
  } catch {
    throw Error('读不到 V3 台账，请检查 pmc 命令和服务。')
  }
}

type RecordHit = { kind: string; id: string; title: string; status?: string; summary?: string; updated_at?: string }

export async function lookup(query: string, cursor: string) {
  const term = query.trim()
  if (!ledgerAvailable || !term) return null
  const [page, config] = await Promise.all([
    pmc('search', '--q', term, '--limit', '10', ...(cursor ? ['--cursor', cursor] : [])),
    pmc('config', 'get', 'server').catch(() => undefined)
  ])
  const base = config?.server && /^https?:\/\//i.test(config.server) ? config.server.replace(/\/+$/, '') : ''
  const items = (page.items as RecordHit[]).map(({ kind, id, title, summary, status, updated_at }) => ({
    kind, id, title, summary, status, updated_at,
    href: base ? base + '/#overview/' + encodeURIComponent(kind) + '/' + encodeURIComponent(id) : undefined
  }))
  return { items, next: String(page.next_cursor || '') }
}
