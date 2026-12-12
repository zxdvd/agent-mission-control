import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

export const dataDir = process.env.PMC_DIR || join(import.meta.dirname, '.pmc')
const file = join(dataDir, 'instructions.md')
const local = existsSync(file) ? readFileSync(file, 'utf8').trim() : ''
export const workspaceInstructions = [local, '在公司工作机上只拉取，禁止 push。'].filter(Boolean).join('\n')
