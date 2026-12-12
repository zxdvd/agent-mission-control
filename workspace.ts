import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

export const dataDir = process.env.PMC_DIR || join(import.meta.dirname, '.pmc')
const file = join(dataDir, 'instructions.md')
export const workspaceInstructions = existsSync(file) ? readFileSync(file, 'utf8').trim() : ''
