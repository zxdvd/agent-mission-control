import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { chromium } from 'playwright-core'

test('普通会话从连接到反馈，无仓库、评审服务或模型调用', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-browser-'))
  mkdirSync(join(root, 'sessions'))
  const browser = await chromium.launch({
    executablePath:
      process.env.CHROME_BIN ||
      [
        '/usr/bin/chromium',
        '/usr/bin/google-chrome',
        '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
      ].find(existsSync)
  })
  writeFileSync(join(root, 'instructions.md'), '仅使用已有日历。')
  const server = spawn(process.execPath, ['web.ts'], {
    env: { PORT: '0', PMC_DIR: root, CODEX_HOME: root, PATH: root }
  })
  t.after(async () => {
    server.kill()
    await browser.close()
    rmSync(root, { recursive: true, force: true })
  })
  const [line] = await once(server.stdout, 'data')
  const url = line.toString().trim().split(' ').at(-1)
  const page = await browser.newPage()
  page.setDefaultTimeout(6000)
  const errors = []
  page.on('pageerror', (e) => errors.push(e))
  await page.goto(url)
  await page.click('#connect')
  async function bind(name, result) {
    const id = randomUUID()
    const events = [{ type: 'task_started' }, { type: 'task_complete', last_agent_message: result }]
    writeFileSync(
      join(root, 'sessions', 'rollout-demo-' + id + '.jsonl'),
      events
        .map((e) => JSON.stringify({ type: 'event_msg', payload: { ...e, turn_id: 'first' } }))
        .join('\n') + '\n'
    )
    await page.fill('#name', name)
    await page.fill('#link', 'codex://threads/' + id)
    await page.click('#bind .primary')
    await page.locator('#title', { hasText: name }).waitFor()
    assert.equal(await page.locator('#choose').count(), 0)
    return id
  }
  const id = await bind('搬家计划', '【需要你】确认钥匙交接时间。')
  await page.click('#once')
  await page.fill('#task', '周六上午可以交接。')
  await page.click('#add')
  await bind('读书会', '【等待外部】等场地回复。')
  assert.equal(await page.inputValue('#task'), '')
  await page.click('nav button:text("工作台")')
  assert.match(await page.innerText('#counts'), /1 项明确需要你/)
  await page.click('#find')
  await page.fill('#query', '钥匙')
  await page.press('#query', 'Enter')
  await page.locator('#total', { hasText: '共 1 条' }).waitFor()
  await page.click('#hits button')
  assert.equal(await page.inputValue('#task'), '周六上午可以交接。')
  assert.equal(await page.getAttribute('#once', 'aria-pressed'), 'true')

  // 仿真本机 app-server，只接受同一个会话的单次委托。
  writeFileSync(
    join(root, 'codex'),
    `#!${process.execPath}
const fs=require('node:fs')
const root=process.env.PMC_DIR
require('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {method,id,params}=JSON.parse(line)
  const reply=result=>console.log(JSON.stringify({id,result}))
  if(method==='initialize')return reply({})
  if(method==='initialized')return
  if(method==='thread/goal/get')return reply({goal:null})
  const threadId=params.threadId
  if(method==='thread/resume')return reply({thread:{id:threadId,status:{type:'idle'}}})
  if(method!=='turn/start')process.exit(1)
  fs.writeFileSync(root+'/sent',JSON.stringify(params))
  const turn={id:'new',status:'completed'}
  for(const [suffix,payload] of [['started',{}],['completed',{last_agent_message:'【无需你】已记录周六交接。'}]]){
    fs.appendFileSync(root+'/sessions/rollout-demo-'+threadId+'.jsonl',JSON.stringify({type:'event_msg',payload:{turn_id:turn.id,type:suffix==='started'?'task_started':'task_complete',...payload}})+'\\n')
    console.log(JSON.stringify({method:'turn/'+suffix,params:{threadId,turn}}))
  }
  reply({})
})`,
    { mode: 0o700 }
  )
  await page.click('#start')
  await page.locator('#output', { hasText: '已记录周六交接' }).waitFor()
  const sent = JSON.parse(readFileSync(join(root, 'sent'), 'utf8'))
  assert.equal(sent.threadId, id)
  assert.match(sent.input[0].text, /周六上午可以交接。/)
  assert.match(sent.input[0].text, /仅使用已有日历。/)
  assert.doesNotMatch(sent.input[0].text, /读书会/)
  await page.setViewportSize({ width: 375, height: 812 })
  await page.click('nav button:text("工作台")')
  assert.match(await page.innerText('#counts'), /0 项明确需要你/)
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
  assert.deepEqual(errors, [])
})
