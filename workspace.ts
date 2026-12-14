import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

export const dataDir = process.env.PMC_DIR || join(import.meta.dirname, '.pmc')
const file = join(dataDir, 'instructions.md')
export const workspaceInstructions = existsSync(file) ? readFileSync(file, 'utf8').trim() : ''

export const ownerGuide=readFileSync(new URL('./skills/pmc-owner/SKILL.md',import.meta.url),'utf8')
// 原目标和独立接续共用判断标准。接续只带等待、验收和交付段落。
export const continuationGuide=ownerGuide.split('## 等待和接续')[1].split('## 直接在原生客户端工作')[0].trim()

export function scopeHint(id:string){
  const cli=JSON.stringify(join(import.meta.dirname,'cli.ts'))
  const endpoint=process.env.PMC_URL||'http://127.0.0.1:4317'
  return '消息可能早于用户改口。执行合入后验收前只查一次当前约定，取消或未能确认就跳过该动作。命令 PMC_URL='+JSON.stringify(endpoint)+' node '+cli+' show '+id
}
