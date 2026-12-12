import { strict as assert } from 'node:assert'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { appendFileSync, mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import type { latest } from './pmc.ts'

type Projects = {last: Awaited<ReturnType<typeof latest>>}[]

test('粘贴链接只读绑定，已有目标运行中不插话，原会话交付后可读', async t => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-web-'))
  const id = '019f8888-5555-7711-b333-888899991111'
  mkdirSync(join(root, 'sessions'))
  const log = join(root, 'sessions', 'rollout-test-' + id + '.jsonl')
  const event = (type: string, fields = {}) => appendFileSync(log,
    JSON.stringify({type:'event_msg', payload:{turn_id:'one', type, ...fields}}) + '\n')
  event('task_started', {turn_attribution:{turn_trigger:'goal'}})
  const server = spawn(process.execPath, [join(import.meta.dirname,'web.ts')], {
    env: { PATH: '', CODEX_HOME:root, PMC_DIR:root, PORT:'0' }
  })
  t.after(() => { server.kill(); rmSync(root,{recursive:true,force:true}) })
  const [line] = await once(server.stdout,'data')
  const url = line.toString().trim().split(' ').at(-1) + '/api'
  const post = (body:object, origin = new URL(url).origin) => fetch(url,{
    method:'POST', headers:{'Content-Type':'application/json',origin}, body:JSON.stringify({id,...body})
  })
  const bind = {action:'bind',id:'codex://threads/'+id,name:'示例'}
  assert.equal((await post(bind, 'https://example.org')).status,403)
  assert.equal((await post(bind)).status,200)
  const [p] = await (await post(bind)).json() as Projects
  assert.equal(p.last.busy,true)
  assert.match(p.last.summary,/触发 goal/)
  assert.equal((await post({action:'start',task:'推进',budget:10})).status,400)
  assert.equal((await post({action:'message',task:'收到回执'})).status,400)
  assert.equal((await post({action:'steer',task:'纠偏',turnId:'one'})).status,400)
  event('task_complete', {last_agent_message:'本轮证据已保存'})
  const projects = await (await fetch(url)).json() as Projects
  assert.equal(projects.length,1)
  assert.equal(projects[0].last.result,'本轮证据已保存')
  assert.equal(projects[0].last.busy,false)
  assert.ok(!('history' in projects[0].last))
  const search = async (params:string) => await (await fetch(new URL('/history?'+params,url))).json() as
    {total:number,hits:{id:string,text:string}[]}
  const result=await search('q=证据')
  assert.equal(result.total,1)
  assert.equal(result.hits[0].id,id)
  assert.equal(result.hits[0].text,'本轮证据已保存')
  assert.equal((await search('id=other')).total,0)
  assert.equal((await search('offset=1')).hits.length,0)
  assert.deepEqual(await (await post({action:'remove'})).json(),[])
  assert.equal((await search('')).total,0)
})
