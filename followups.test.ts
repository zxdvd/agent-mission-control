import { strict as assert } from 'node:assert'
import { test } from 'node:test'
import { appendFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { readSession } from './pmc.ts'
import { checks, remember } from './followups.ts'
import { checkDue, reconcile, type Project } from './reviews.ts'

test('独立事项按主题更新，普通进展不清除等待，同名解决不影响其他事项', () => {
  const p: Project = { id: 'local', name: '筹备' }
  const update = (turn: string, result: string) => remember(p, { turn, result })
  update('a', '【需要你】场地｜确认场地 A\n【复查】2099-02-01T12:00:00+08:00 报名｜汇总人数')
  update('b', '【无需你】已完成另一项交付。')
  update('c', '【需要你】场地｜确认备选场地 B')
  assert.equal(p.followups?.length, 2)
  assert.equal(p.followups?.find((x) => x.topic === '场地')?.reason, '确认备选场地 B')
  update('d', '【复查】无时区 报名｜无效\n【复查】2020-01-01T00:00:00Z 报名｜已过期')
  assert.equal(p.followups?.find((x) => x.topic === '报名')?.reason, '汇总人数')
  const example = '~~~\n【已结】场地\n【复查】2099-02-01T00:00:00Z 不采纳\n~~~'
  update('e', example)
  assert.equal(checks(p).length,1)
  update('f', '【已结】报名')
  assert.deepEqual(
    p.followups?.map((x) => x.topic),
    ['场地']
  )
})

test('原会话做完其他事再收到到期复查，重启合批一次，未到期和需用户决定的事项保持原样', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-follow-'))
  const path = process.env.PATH
  t.after(() => {
    process.env.PATH = path
    rmSync(dir, { recursive: true, force: true })
  })
  process.env.PATH = dir + ':' + path
  const calls = join(dir, 'queue')
  writeFileSync(calls, '')
  writeFileSync(join(dir, 'codex'), '#!/bin/sh\necho "$@" >> "' + calls + '"\n', { mode: 0o700 })
  const log = join(dir, 'session')
  const read = readSession(log)
  const event = (type: string, turn_id: string, fields = {}) =>
    appendFileSync(log, JSON.stringify({ type: 'event_msg', payload: { type, turn_id, ...fields } }) + '\n')
  let p: Project = { id: 'original', name: '活动安排' }
  remember(
    p,
    {
      turn: 'one',
      result: [
        '【需要你】封面｜选定设计',
        '【复查】2025-01-01T12:00:00Z 会议室｜查预订结果',
        '【复查】2025-01-01T12:00:00Z 资料｜查印刷回执',
        '【复查】2099-01-01T12:00:00Z 报名｜远期任务'
      ].join('\n')
    },
    Date.parse('2024-01-01')
  )
  const check = (busy = false) =>
    checkDue(
      p,
      read,
      () => busy,
      () => {},
      () => assert.fail('无需恢复')
    )
  event('task_started', 'two')
  await check()
  event('turn_aborted', 'two')
  await check()
  assert.match(p.followups![1].status, /原回合中断/)
  event('task_started', 'second-attempt')
  event('task_complete', 'second-attempt', { last_agent_message: '清单已交付' })
  await check(true)
  assert.equal(readFileSync(calls, 'utf8'), '')
  p = JSON.parse(JSON.stringify(p))
  await check()
  const sent = readFileSync(calls, 'utf8')
  assert.match(sent, /queue --thread original/)
  assert.match(sent, /最新分工/)
  assert.match(sent, /仍列为待决定.*封面/)
  assert.match(sent, /查预订结果/)
  assert.match(sent, /查印刷回执/)
  assert.doesNotMatch(sent, /选定设计|远期任务/)
  assert.equal(sent.split('queue --thread').length, 2)
  const marker = p.followups![1].marker
  assert.ok(marker)
  p = JSON.parse(JSON.stringify(p))
  await check()
  event('task_started', 'three', { turn_attribution: { turn_trigger: 'queue' } })
  event('user_message', 'three', { message: marker + ' 到期复查' })
  event('task_complete', 'three', { last_agent_message: '【复查】2099-02-01T12:00:00Z 自循环｜忽略' })
  await check()
  await check()
  assert.equal(p.followups!.length, 4)
  assert.equal(p.followups!.filter((f) => f.status === '原会话已回复').length, 2)
  assert.equal(readFileSync(calls, 'utf8'), sent)
})

test('原会话已用普通回复确认改分工，到期只交给负责人核对，按它的结论收回旧提醒', async t => {
  const dir=mkdtempSync(join(tmpdir(),'pmc-terms-'))
  const path=process.env.PATH
  process.env.PATH=dir+':'+path
  t.after(()=>{process.env.PATH=path;rmSync(dir,{recursive:true,force:true})})
  const out=join(dir,'message'), log=join(dir,'session')
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$5" >> "'+out+'"\n',{mode:0o700})
  const read=readSession(log)
  const p: Project={id:'thread',name:'手册',observedReply:''}
  remember(p,{turn:'first',result:[
    '【需要你】封面｜选 A 或 B','【等待外部】插图｜等作者回复',
    '【复查】2024-02-01T00:00:00Z 印样｜校样','【复查】2024-02-01T00:00:00Z 排期｜核对刊发时间'
  ].join('\n')},0)
  function turn(turn_id:string, message:string, last_agent_message:string, turn_trigger:string) {
    for(const payload of [{type:'task_started',turn_attribution:{turn_trigger}},
      {type:'user_message',message},{type:'task_complete',last_agent_message}])
      appendFileSync(log,JSON.stringify({type:'event_msg',payload:{...payload,turn_id}})+'\n')
  }
  turn('approved','用 B。印样交还编辑，排期照旧。','已用 B，印样归编辑。','exec')
  const due=()=>checkDue(p,read,()=>false,()=>{},()=>assert.fail('不能另启一轮'))
  await due()
  const sent=readFileSync(out,'utf8').trim()
  assert.match(sent,/仍列为待决定.*封面/)
  assert.match(sent,/已取消或交还他人的动作不再执行/)
  assert.doesNotMatch(sent,/选 A 或 B|等作者回复/)
  assert.equal(p.followups?.length,4)
  turn('due',sent,'【无需你】已核对刊发时间\n【已结】封面\n【已结】印样\n【等待外部】印样｜编辑确认后归档\n【已结】排期','queue')
  await due()
  await due()
  assert.deepEqual(p.followups?.map(w=>[w.topic,w.reason]),[['插图','等作者回复'],['印样','编辑确认后归档']])
  assert.equal(readFileSync(out,'utf8').trim(),sent)
})

test('外部等待、用户决定和复查可按同一主题转换，自动回复不能自行续约', () => {
  const p: Project = { id: 'local', name: '示例' }
  remember(p, { turn: 'a', result: '【等待外部】确认｜等场地方报价\n【等待外部】名单｜等报名结束' })
  remember(p, { turn: 'b', result: '【无需你】已完成其他交付' })
  const restored: Project = JSON.parse(JSON.stringify(p))
  remember(
    restored,
    {
      turn: 'c',
      result: '【需要你】确认｜等场地方报价\n【已结】名单\n【复查】2099-12-01T00:00:00Z 新增｜禁止'
    },
    Date.now(),
    false
  )
  assert.deepEqual(
    restored.followups?.map((x) => [x.topic, x.status]),
    [['确认', '需要你']]
  )
  remember(restored, { turn: 'd', result: '【复查】2099-12-01T00:00:00Z 确认｜核实合同' })
  assert.ok(restored.followups?.[0].at)
})

test('命令无法启动时明确记为未发送，不反复重试', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'pmc-no-cli-'))
  const path = process.env.PATH
  t.after(() => {
    process.env.PATH = path
    rmSync(dir, { recursive: true, force: true })
  })
  process.env.PATH = dir
  const log = join(dir, 'log')
  writeFileSync(log, '')
  const s = await readSession(log)()
  s.turn = 't'
  s.phase = 'completed'
  const p: Project = {
    id: 'local',
    name: '项目',
    followups: [{topic:'交付', at: 1, turn: 't', reason: '核实', status: '' }]
  }
  const check = () =>
    checkDue(
      p,
      async () => s,
      () => false,
      () => {},
      () => assert.fail('不应恢复')
    )
  await check()
  assert.equal(p.followups?.[0].delivery, 'failed')
  assert.match(p.followups![0].status, /未发送/)
  writeFileSync(join(dir, 'codex'), '#!/bin/sh\nexit 0\n', { mode: 0o700 })
  await check()
  assert.equal(p.followups?.[0].delivery, 'failed')
})

test('直接回原会话作决定，离线回复按顺序结清旧事项，不会激活新复查或恢复目标', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-inbox-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const file = join(root, 'log')
  const read = readSession(file)
  function reply(turn_id: string, message: string, result: string, trigger = 'exec') {
    for (const payload of [
      { type: 'task_started', turn_attribution: { turn_trigger: trigger } },
      { type: 'user_message', message },
      { type: 'task_complete', last_agent_message: result }
    ])
      appendFileSync(file, JSON.stringify({ type: 'event_msg', payload: { turn_id, ...payload } }) + '\n')
  }

  reply('past', '旧委托', '【需要你】旧项目｜不应登记')
  const p: Project = { id: 'local', name: '筹备' }
  reconcile(p, await read())
  assert.deepEqual(p.followups || [], [])
  p.awaiting = [{ turn: 'managed' }]
  reply(
    'managed',
    '确认筹备进度',
    '【需要你】封面｜选择版本\n【等待外部】讲义｜等作者交稿\n【复查】2099-05-01T10:00:00Z 人数｜核实报名'
  )
  reply(
    'direct',
    '用 B 版',
    '【无需你】已按 B 版处理\n【已结】封面\n【需要你】印数｜确定印量\n【复查】2099-05-02T10:00:00Z 另约｜不应登记\n【恢复目标】已选｜不应启动'
  )
  reply('unconfirmed', '[PMC-review-111] 旧投递', '【已结】讲义', 'queue')
  reply('quoted', '请举例', '以下是例子\n【已结】印数')
  reply('ordinary', '【已结】讲义', '【无需你】已核对名单', '')
  const first = await read()
  reconcile(p, first)
  assert.deepEqual(
    p.followups?.map((x) => x.topic),
    ['讲义', '人数', '印数', '另约']
  )
  assert.deepEqual(checks(p).map(item => item.reason), ['核实报名'])
  const proposal = p.followups?.find(row => row.topic === '另约')
  assert.ok(proposal?.external && !proposal.at)
  assert.equal(proposal.proposedAt, Date.parse('2099-05-02T10:00:00Z'))
  assert.equal(p.recovery, undefined)
  assert.equal(p.awaiting, undefined)
  p.followups = p.followups?.filter((x) => x.topic !== '印数')
  const reload: Project = JSON.parse(JSON.stringify(p))
  assert.equal(reconcile(reload, await readSession(file)()), false)
  assert.deepEqual(
    reload.followups?.map((x) => x.topic),
    ['讲义', '人数', '另约']
  )

  // 已在 Codex 确认人数，即使没有打开网页，下一次投递前也要撤掉复查。
  reload.followups!.find((x) => x.topic === '人数')!.at = 1
  reply('later', '最终按 70 人准备', '【已结】人数\n【已结】另约\n【等待外部】回单｜等印厂确认', '')
  await checkDue(
    reload,
    read,
    () => false,
    () => {},
    () => assert.fail('不应唤起')
  )
  assert.deepEqual(
    reload.followups?.map((x) => x.topic),
    ['讲义', '回单']
  )

  // 印厂从已有的通知渠道直接送到原会话。只采纳回执后的明确结果，不代它登记新动作。
  reply('notice', '印厂已发回单', '【无需你】份数已核实\n【已结】回单\n【需要你】取件｜确认时间\n【跟进评审】https://example.org/1\n【复查】2099-05-03T10:00:00Z 收件｜核实签收\n【恢复目标】收到回单｜不应启动', 'queue')
  reconcile(reload, await readSession(file)())
  assert.deepEqual(reload.followups?.map((x) => x.topic), ['讲义', '取件', '收件'])
  assert.deepEqual(checks(reload), [])
  assert.equal(reload.reviewRequests, undefined)
  assert.equal(reload.recovery, undefined)
})

test('同一主题经过排队回执和原会话补充，以最后的明确回复为准', async (t) => {
  const root = mkdtempSync(join(tmpdir(), 'pmc-order-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  const file = join(root, 'log')
  const marker = '[PMC-review-abc]'
  const p: Project = {
    id: 'local',
    name: '资料',
    observedReply: '',
    reviews: [{ id: 'a', uri: 'https://example.com/a', title: '文稿', seen: [], marker, status: '已入队' }]
  }
  for (const [turn_id, turn_trigger, message, last_agent_message] of [
    ['first', 'exec', '核对署名', '【需要你】署名｜选择方案'],
    ['second', 'queue', marker + ' 回执', '【已结】署名\n【需要你】出版｜是否提交'],
    ['third', 'exec', '已提交', '【已结】出版\n【等待外部】确认｜等编辑回复']
  ]) {
    for (const payload of [
      { type: 'task_started', turn_attribution: { turn_trigger } },
      { type: 'user_message', message },
      { type: 'task_complete', last_agent_message }
    ])
      appendFileSync(file, JSON.stringify({ type: 'event_msg', payload: { turn_id, ...payload } }) + '\n')
  }
  reconcile(p, await readSession(file)())
  assert.equal(p.reviews?.[0].delivery, 'replied')
  assert.deepEqual(
    p.followups?.map((r) => r.topic),
    ['确认']
  )
})

test('复查前的同题进展保留原窗口和最新等待，已结或改期按新决定执行', () => {
  const p: Project = { id: 'here', name: '验收' }
  const at = '2099-01-01T12:00:00Z'
  const original = '核对实际版本 https://example.org/12'
  remember(p, { turn: 'merge', result: '【复查】' + at + ' 导出｜' + original })
  const reason = '样例已核对，等后端版本 https://example.org/13'
  remember(p, { turn: 'review', result: '【等待外部】导出｜' + reason +
    '\n【复查】2099-01-01T12:30:00Z 导出｜评论不能改期 https://example.org/13' }, Date.now(), [])
  const restored: Project = JSON.parse(JSON.stringify(p))
  const scheduled = restored.followups![0]
  assert.equal(scheduled.at, Date.parse(at))
  assert.equal(scheduled.reason, original)
  assert.equal(scheduled.turn, 'merge')
  assert.equal(scheduled.wait?.reason, reason)
  assert.equal(restored.followups!.length, 1)

  remember(restored, { turn: 'direct', result: '【等待外部】导出｜灰度已开始' }, Date.now(), false)
  assert.equal(restored.followups![0].wait?.reason, '灰度已开始')
  assert.equal(restored.followups![0].at, Date.parse(at))
  remember(restored, { turn: 'change', result: '【复查】2099-01-01T12:40:00Z 导出｜按新的发布时间核实' })
  assert.equal(restored.followups![0].wait, undefined)
  assert.equal(restored.followups![0].at, Date.parse('2099-01-01T12:40:00Z'))
  remember(restored, { turn: 'cancel', result: '【已结】导出\n【等待外部】导出｜改等通知' })
  assert.equal(restored.followups![0].external, true)
  assert.equal(restored.followups![0].at, undefined)
  remember(p, { turn: 'done', result: '【已结】导出' })
  assert.equal(p.followups!.length, 0)
})

test('原会话直接说在等作业，保留等待却不自动接管，也不覆盖已登记的复查',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-manual-job-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const log=join(dir,'session')
  const message='【等待作业】彩排｜https://git.example.org/hall/-/jobs/17 到时验证'
  const rows=[{type:'task_started'},{type:'user_message',message:'核对展会信息'},{type:'task_complete',last_agent_message:message}]
  writeFileSync(log,rows.map(payload=>JSON.stringify({type:'event_msg',payload:{turn_id:'one',...payload}})).join('\n')+'\n')
  const s=await readSession(log)()
  const p:Project={id:'one',name:'展会',observedReply:''}
  reconcile(p,s)
  assert.equal(s.handoff,'waiting')
  assert.equal(p.followups?.[0].topic,'彩排')
  assert.ok(p.followups?.[0].external)
  assert.deepEqual(checks(p),[])
  remember(p,{turn:'two',result:'【复查】2099-02-01T12:00:00+08:00 彩排｜核对环境'})
  remember(p,{turn:'three',result:message},Date.now(),'observe')
  assert.equal(checks(p)[0].turn,'two')
  assert.ok(!checks(p)[0].job)
})
