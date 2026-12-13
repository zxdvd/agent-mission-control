import { readFile, realpath, stat } from 'node:fs/promises'
import { isAbsolute, relative, resolve, sep } from 'node:path'
import { references } from './references.ts'

type Reply = { kind: string; text: string; cwd?: string; time: string }

// 点击时才读取原回合目录中的当前文件。保留原回复，不从文件内容推断当时是否通过验收。
export async function evidence(reply: Reply | undefined, name: string) {
  const quoted = reply?.kind === '回复' && references(reply.text).some((part, i) =>
    i % 2 && part === name && !part.startsWith('http:') && !part.startsWith('https:'))
  if (!quoted || !reply?.cwd || !isAbsolute(reply.cwd)) throw Error('无法核对原回复中的文件和工作目录。')
  const root = await realpath(reply.cwd)
  const path = await realpath(resolve(reply.cwd, name))
  const file = relative(root, path)
  if (isAbsolute(file) || file.startsWith('..' + sep) || file === '..') throw Error('仅预览原工作目录内的文件。')
  const info = await stat(path)
  if (!info.isFile() || info.size > 512 * 1024) throw Error('请在原工作目录查看。只预览不超过 512 KB 的文本文件。')
  const text = await readFile(path, 'utf8')
  if (text.includes('\0')) throw Error('仅支持预览文本文件。')
  return { path, text, modified: info.mtimeMs, replied: reply.time }
}
