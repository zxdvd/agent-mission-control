import {configure, fixtureURI, putReview} from './test-platform.ts'
import { strict as assert } from 'node:assert'
import { mkdtempSync, writeFileSync, readFileSync, rmSync, appendFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { test } from 'node:test'
import { reconcile, checkDue, watch, checkReviews, type Project } from './reviews.ts'
import { remember } from './followups.ts'
import { readSession } from './pmc.ts'

test('两份评审合并唤起，旧评、投票、未结束回合和重复采集不触发，重启后认同轮回复',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'reviews-'))
  const path=process.env.PATH
  t.after(()=>{ process.env.PATH=path;rmSync(dir,{recursive:true,force:true}) })
  process.env.PATH=dir+':'+path
  const file=join(dir,'session')
  const read=readSession(file)
  const event=(type:string,turn_id:string,data={})=>appendFileSync(file,
    JSON.stringify({type:'event_msg',payload:{type,turn_id,...data}})+'\n')
  const sent=join(dir,'sent')
  writeFileSync(sent,'')
  configure(dir,t)
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$@" >> "'+sent+'"\necho "Warning: message was queued, but could not resume thread" >&2\n',{mode:0o700})
  const calls=()=>readFileSync(sent,'utf8')
  const data=(id:string,body:string,state='open',missing=false)=>
    putReview(dir,id,{state,comments:['旧建议',body],failDetail:missing})
  data('mr','之前');data('cr','之前')
  let project:Project={id:'thread',name:'示例',reviews:[await watch(fixtureURI('mr')),await watch(fixtureURI('cr'))]}
  const check=()=>checkReviews(project,read,()=>false,()=>{})
  event('task_started','1')
  await check()
  data('mr','新行评');data('cr','新总评')
  await check()
  assert.equal(calls(),'')
  event('task_complete','1',{last_agent_message:'已收尾'})
  await check()
  const initial=calls()
  assert.match(initial,/queue --thread thread/)
  assert.match(initial,/最新分工/)
  assert.doesNotMatch(initial,/仍列为待决定/)
  assert.match(initial,/新行评/)
  assert.match(initial,/新总评/)
  assert.doesNotMatch(initial,/vote-|旧建议/)
  assert.equal(initial.split('queue --thread').length,2)
  assert.match(project.reviews![0].status,/入队，唤起失败/)
  project=JSON.parse(JSON.stringify(project))
  await check()
  const marker=project.reviews![0].marker
  assert.ok(marker)
  event('task_started','2',{turn_attribution:{turn_trigger:'queue'}})
  event('user_message','2',{message:marker+' 收到评审'})
  await check()
  assert.match(project.reviews![0].status,/已接收/)
  event('task_complete','2',{last_agent_message:'已处理'})
  await check()
  assert.equal(project.reviews![0].status,'原会话已回复')
  await check()
  assert.equal(calls(),initial)
  const action='【等待外部】迁移｜等合入 '+fixtureURI('mr')+'\n【跟进评审】'+fixtureURI('mr')+'｜合入后 核验迁移结果'
  event('task_started','ordinary')
  event('user_message','ordinary',{message:'看一下原约定'})
  event('task_complete','ordinary',{last_agent_message:action})
  reconcile(project,await read())
  assert.equal(project.reviews![0].afterMerge,undefined)
  data('cr','已关闭的反馈','merged')
  await check()
  assert.equal(calls(),initial)
  const prior=structuredClone(project.reviews![0])
  project.awaiting=[{turn:'scope',reviewRegistration:true}]
  event('task_started','scope')
  event('user_message','scope',{message:'合入后也交给你验收'})
  event('task_complete','scope',{last_agent_message:action})
  reconcile(project,await read())
  assert.deepEqual(project.reviews![0],{...prior,afterMerge:'核验迁移结果',scopeVersion:1})
  assert.equal(project.reviews?.length,2)
  assert.equal(project.reviews?.[1].afterMerge,undefined)
  data('mr','旧反馈','merged',true)
  await check()
  assert.equal(calls(),initial)
  data('mr','旧反馈','merged')
  data('cr','修订后的建议')
  await check()
  assert.match(calls().slice(initial.length),/修订后的建议/)
  assert.match(calls().slice(initial.length),/核验迁移结果/)
  assert.doesNotMatch(calls().slice(initial.length),/旧反馈/)
})

test('复查只接受有主题、未来时间和明确时区的约定，不能因为另一件事有进展就丢失',()=>{
  const p:Project={name:'示例',id:'thread'}
  for(const text of ['过会再看','2099-01-01T10:00 导出｜没有时区','2099-01-01T12:00:00Z 没有主题','2020-01-01T12:00:00Z 导出｜已过期']){
    remember(p,{turn:'a',result:'【复查】'+text})
    assert.equal(p.followups,undefined)
  }
  remember(p,{turn:'a',result:'【复查】2099-01-01T12:00:00+08:00 导出｜核验报告'})
  remember(p,{turn:'b',result:'【交付】完成其他事项'})
  assert.equal(p.followups?.[0].reason,'核验报告')
})

test('只跟进已选评审的当前提交失败，等候中恢复则跳过，同一提交不重复',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-ci-'))
  const path=process.env.PATH
  t.after(()=>{ process.env.PATH=path;rmSync(root,{recursive:true,force:true}) })
  process.env.PATH=root+':'+path
  const calls=join(root,'calls')
  writeFileSync(calls,'')
  configure(root,t)
  writeFileSync(join(root,'codex'),'#!/bin/sh\necho "$@" >> "'+calls+'"\n',{mode:0o700})
  const data=(id:string,revision:string,status:string,head=revision,build=1)=>
    putReview(root,id,{revision,ci:status,head,build})
  data('mr','a','failed');data('cr','a','passed');data('old','a','passed')
  const project:Project={id:'thread',name:'例子',reviews:[
    await watch(fixtureURI('mr'),undefined,true),await watch(fixtureURI('cr'),undefined,true),await watch(fixtureURI('old'))
  ]}
  const log=join(root,'log')
  writeFileSync(log,'')
  const s=await readSession(log)()
  s.phase='completed'
  s.state='已完成（自定义显示名称）'
  const check=()=>checkReviews(project,async()=>s,()=>false,()=>{})
  const sent=()=>readFileSync(calls,'utf8')
  data('old','a','failed')
  await check()
  data('mr','b','failed','a');data('cr','b','unknown')
  await check()
  data('mr','b','canceled')
  await check()
  s.busy=true
  data('mr','b','failed')
  await check()
  data('mr','b','success')
  s.busy=false
  await check()
  assert.equal(sent(),'')
  data('mr','c','failed');data('cr','c','failed')
  await check()
  const first=sent()
  assert.match(first,/mr CI 失败、cr CI 失败/)
  assert.match(first,/jobs\/1/)
  assert.equal(first.split('queue --thread').length,2)
  for(const w of project.reviews!)delete w.marker
  data('mr','c','failed','c',2)
  await check()
  assert.equal(sent(),first)
  data('mr','d','failed','d',3)
  await check()
  assert.match(sent().slice(first.length),/jobs\/3/)
})

test('平台返回部分评论时只唤醒当前版本的新意见，保留可信回执和独立 CI 失败',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'review-scope-'))
  const path=process.env.PATH
  t.after(()=>{ process.env.PATH=path;rmSync(dir,{recursive:true,force:true}) })
  process.env.PATH=dir+':'+path
  const sent=join(dir,'sent')
  writeFileSync(sent,'')
  configure(dir,t)
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$@" >> "'+sent+'"\n',{mode:0o700})
  const note=(message:string,extra={})=>({file:'a',line:1,author:{username:'peer'},message,timestamp:100,...extra})
  const save=(inline:object[],messages:object[]=[])=>putReview(dir,'cr',{patchset:4,inline,messages})
  save([note('已在基线')])
  putReview(dir,'mr',{revision:'a'})
  const project:Project={id:'original',name:'评审',reviews:[await watch(fixtureURI('cr')),await watch(fixtureURI('mr'),undefined,true)]}
  const s=await readSession(sent)()
  s.phase='completed'
  const check=()=>checkReviews(project,async()=>s,()=>false,()=>{})
  const calls=()=>readFileSync(sent,'utf8')
  const history=[note('旧版',{patchSet:3}),note('已在基线'),note('无时间',{timestamp:undefined}),
    note('无作者',{author:undefined}),note('已解决的检查意见',{unresolved:false}),note('自己的回复',{author:{username:'me'}})]
  const prior={id:1,author:{username:'peer'},body:'换版前行评',position:{head_sha:'old'}}
  const votes=[note('Patch Set 4: Code-Review+2'),note('Patch Set 4:\n\n(2 comments)'),note('Patch Set 3: 旧版总评')]
  save(history,votes)
  putReview(dir,'mr',{revision:'a',notes:[prior]})
  await check()
  assert.equal(calls(),'')
  assert.match(project.reviews![0].warning||'',/部分/)
  const current=note('当前行评',{id:'line',timestamp:105})
  save([...history,current],[...votes,current,note('Patch Set 4: 版本需要修订')])
  putReview(dir,'mr',{revision:'a',ci:'failed',failDiscussion:true})
  await check()
  assert.equal(calls().match(/当前行评/g)?.length,1)
  assert.match(calls(),/版本需要修订/)
  assert.match(calls(),/mr CI 失败/)
  assert.match(project.reviews![1].warning||'',/未读全/)
  assert.doesNotMatch(calls(),/换版前行评|旧版|已解决的检查意见|自己的回复|已在基线|无时间|无作者|Code-Review/)
  assert.equal(calls().split('queue --thread original').length,2)
})

test('第一次复查才确认另一条已跟评审是依赖，保留原基线，等真实合入再接续', async t => {
  const dir=mkdtempSync(join(tmpdir(),'pmc-dependency-'))
  const path=process.env.PATH
  t.after(()=>{process.env.PATH=path;rmSync(dir,{recursive:true,force:true})})
  process.env.PATH=dir+':'+path
  const log=join(dir,'session'), sent=join(dir,'sent')
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$5" >> "'+sent+'"\n',{mode:0o700})
  configure(dir,t)
  const uri=fixtureURI('back')
  const save=(state:string,comment=false)=>putReview(dir,'back',{state,title:'接口',revision:'r2',
    comments:['登记前的意见',...(comment?['再核对空行']:[])]})
  const turn=(turn_id:string,message:string,last_agent_message:string,turn_trigger='queue')=>{
    for(const payload of [{type:'task_started',turn_attribution:{turn_trigger}},{type:'user_message',message},
      {type:'task_complete',last_agent_message}])
      appendFileSync(log,JSON.stringify({type:'event_msg',payload:{...payload,turn_id}})+'\n')
  }
  const read=readSession(log)
  save('open')
  turn('task','验收导出','【无需你】已完成独立样例','exec')
  const back=await watch(fixtureURI('back'),undefined,true)
  let p:Project={id:'owner',name:'导出',reviews:[back],followups:[
    {topic:'导出',turn:'task',at:1,status:'已安排一次复查',reason:'核对上线版本并验收样例'},
    {topic:'指南',turn:'task',at:1,status:'已安排一次复查',reason:'核对指南'},
    {topic:'译稿',turn:'task',external:true,status:'等待外部',reason:'等回信'}
  ]}
  const check=async()=>{
    await checkReviews(p,read,()=>false,()=>{})
    await checkDue(p,read,()=>false,()=>{},()=>{})
  }
  await check()
  const first=readFileSync(sent,'utf8').trim()
  const queued=JSON.stringify(p)
  turn('late',first,[
    '【等待外部】导出｜接口仍是旧版，等 [依赖评审]('+uri+') 合入',
    '【跟进评审】'+uri+'｜合入后复验导出',
    '【跟进评审】'+uri+'0｜合入后 其他工作',
    '【已结】指南｜按最新分工交还编辑。',
    '【复查】2099-01-01T12:00:00Z 导出｜不得自行续约'
  ].join('\n'))
  const snapshot=await read()
  // 分页历史没有触发来源时，核对本次投递和主题，保留已有约定。
  const replay=(text=first,topic='导出',existing?:string)=>{
    const copy:Project=JSON.parse(queued)
    copy.reviews![0].afterMerge=existing
    const history=structuredClone(snapshot)
    for(const item of history.history) if (item.turn==='late') {
      item.trigger=''
      item.text=item.kind==='委托'?text:item.text.replace('【等待外部】导出','【等待外部】'+topic)
    }
    reconcile(copy,history)
    return copy.reviews![0].afterMerge
  }
  assert.equal(replay(),'复验导出')
  assert.equal(replay(first+' 转述'),undefined)
  assert.equal(replay(first,'其他事项'),undefined)
  assert.equal(replay(first,'导出','按先前约定'),'按先前约定')
  p=JSON.parse(queued)
  reconcile(p,snapshot)
  assert.equal(p.reviews?.[0].afterMerge,'复验导出')
  assert.deepEqual(p.reviews?.[0].seen,back.seen)
  assert.equal(p.reviews?.[0].followCI,true)
  assert.equal(p.reviewRequests,undefined)
  assert.deepEqual(p.followups?.map(w=>w.topic),['译稿','导出'])
  assert.ok(p.followups?.every(w=>w.external && !w.at))
  assert.match(first,/【跟进评审】/)
  assert.ok(first.includes(uri))
  p=JSON.parse(JSON.stringify(p))
  await check()
  assert.equal(readFileSync(sent,'utf8').trim(),first)
  save('open',true)
  await check()
  const note=readFileSync(sent,'utf8').slice(first.length).trim()
  assert.match(note,/再核对空行/)
  turn('note',note,'【无需你】已核实空行。')
  save('merged')
  await check()
  assert.match(readFileSync(sent,'utf8'),/已合入.*复验导出/,'收到前一条答复的本次检查就能接到合入')
  await check()
  const all=readFileSync(sent,'utf8')
  assert.equal(all.match(/^\[PMC-/gm)?.length,3)
  assert.doesNotMatch(all,/登记前的意见/)
})

test('核实合入后，原负责人可就已交代的评审约一次验收，复查不自行续约', async t => {
  const dir = mkdtempSync(join(tmpdir(),'pmc-merge-'))
  const path=process.env.PATH
  t.after(()=>{ process.env.PATH=path; rmSync(dir,{recursive:true,force:true}) })
  process.env.PATH=dir+':'+path
  const log=join(dir,'session'), sent=join(dir,'sent')
  const read=readSession(log)
  const uri=fixtureURI('mr')
  const save=(state:string)=>putReview(dir,'mr',{state,title:'导出',revision:'c903af4'})
  configure(dir,t)
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$5" >> "'+sent+'"\n',{mode:0o700})
  const turn=(turn_id:string, message:string, result:string)=>{
    for (const payload of [
      {type:'task_started',turn_attribution:{turn_trigger:message.startsWith('[PMC-')?'queue':'exec'}},
      {type:'user_message',message},
      {type:'task_complete',last_agent_message:result}
    ]) appendFileSync(log,JSON.stringify({timestamp:'2024-02-01T00:00:00Z',type:'event_msg',payload:{turn_id,...payload}})+'\n')
  }
  save('open')
  let p:Project={id:'original',name:'验收',observedReply:'',reviews:[await watch(fixtureURI('mr'),'测试环境验收')]}
  const check=async()=>{
    await checkReviews(p,read,()=>false,()=>{})
    await checkDue(p,read,()=>false,()=>{},()=>{})
  }
  turn('first','跟进验收','【等待外部】交付｜等待评审 '+uri+'\n【等待外部】名单｜待回信')
  save('merged')
  await check()
  const message=readFileSync(sent,'utf8')
  assert.match(message,/测试环境验收/)
  const dispatched=JSON.stringify(p)
  p=JSON.parse(dispatched)
  turn('merged',message,[
    '【等待外部】交付｜核对目标版本 '+uri,
    '【复查】2024-02-01T00:20:00Z 交付｜部署窗口核实前后端 '+uri,
    '【等待外部】交付｜预计按此窗口再看 '+uri,
    '【复查】2024-02-01T00:21:00Z 重复｜同一个合入回执 '+uri,
    '【复查】2024-02-01T00:20:00Z 别处｜另一条评审 '+uri+'0'
  ].join('\n'))
  await check()
  // 同一笔合入回执走分页读取，保留消息和回合，缺少触发来源。模拟收到回执前重启。
  const paged=await read()
  const replay=(text:string,trigger='',confirmed=true)=>{
    const project:Project=JSON.parse(dispatched)
    const review=project.reviews![0]
    review.blockedGoal=project.managedGoal='same-goal'
    if (!confirmed) delete review.queuedHash
    const snapshot=structuredClone(paged)
    for (const item of snapshot.history) {
      item.trigger=trigger
      if (item.kind==='委托' && item.turn==='merged') item.text=text
      if (item.kind==='回复' && item.turn==='merged') item.text+='\n【恢复目标】已合入｜继续处理'
    }
    reconcile(project,snapshot)
    assert.equal(project.recovery,undefined)
    return {at:project.followups?.find(f=>f.topic==='交付')?.at,status:review.status}
  }
  const exact=message.trim()
  assert.equal(replay(exact).at, Date.parse('2024-02-01T00:20:00Z'))
  assert.equal(replay(exact.split(' ')[0]+' 手动引用').at, undefined)
  assert.equal(replay(exact+' 修改后的内容').at, undefined)
  assert.equal(replay(exact,'exec').at, undefined)
  const unknown=replay(exact,'',false)
  assert.equal(unknown.at,undefined)
  assert.match(unknown.status,/复查未登记/)
  const due=p.followups?.find(f=>f.topic==='交付')
  assert.ok(due?.marker, '已确认的合入回执应能安排这次核验')
  assert.equal(p.followups?.length,2)
  assert.equal(due.at, Date.parse('2024-02-01T00:20:00Z'))
  p=JSON.parse(JSON.stringify(p))
  turn('late',due.marker+' 到期复查','【等待外部】交付｜后端仍是旧版，等发布方回执\n【复查】2099-01-01T00:00:00Z 交付｜不应循环 '+uri)
  await check()
  await check()
  assert.deepEqual(p.followups?.map(f=>[f.topic,f.external]),[['名单',true],['交付',true]])
  assert.deepEqual(p.followups?.[1].checked,{turn:'late',reason:'部署窗口核实前后端 '+uri})
  p=JSON.parse(JSON.stringify(p))
  turn('other','整理样本','【无需你】已整理\n【等待外部】交付｜仍缺后端\n【交付】核实样本')
  reconcile(p,await read())
  assert.equal(p.followups?.[1].checked?.turn,'late')
  turn('complete','发布方已确认','【无需你】验证通过\n【已结】交付')
  reconcile(p,await read())
  assert.deepEqual(p.followups?.map(f=>f.topic),['名单'])
  assert.equal(readFileSync(sent,'utf8').match(/^\[PMC-/gm)?.length,2)
})

test('只补回明确选定的 GitLab 自动评审账号在当前版本的新行评，订阅之前的历史不触发', async t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-bot-'))
  const {PATH,PMC_GITLAB_REVIEW_BOTS}=process.env
  t.after(()=>{
    process.env.PATH=PATH
    if(PMC_GITLAB_REVIEW_BOTS===undefined)delete process.env.PMC_GITLAB_REVIEW_BOTS
    else process.env.PMC_GITLAB_REVIEW_BOTS=PMC_GITLAB_REVIEW_BOTS
    rmSync(dir,{recursive:true,force:true})
  })
  process.env.PATH=dir+':'+PATH
  const file=join(dir,'session'),sent=join(dir,'sent')
  configure(dir,t)
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$@" >> "'+sent+'"\n',{mode:0o700})
  writeFileSync(sent,'')
  writeFileSync(file, ['task_started','task_complete'].map(type=>JSON.stringify({type:'event_msg',payload:{type,turn_id:'1',last_agent_message:'完成'}})).join('\n')+'\n')
  const note=(id:number,body:string)=>({id,body,author:{username:'helper',bot:true},position:{head_sha:'head'}})
  const save=(notes:object[])=>putReview(dir,'mr',{notes,revision:'head',title:'表单'})
  const prior=note(1,'旧意见')
  save([prior])
  delete process.env.PMC_GITLAB_REVIEW_BOTS
  const before=await watch(fixtureURI('mr'))
  process.env.PMC_GITLAB_REVIEW_BOTS='helper'
  const p:Project={id:'test',name:'手册',reviews:[before]}
  const read=readSession(file)
  const check=()=>checkReviews(p,read,()=>false,()=>{})
  await check()
  assert.equal(readFileSync(sent,'utf8'),'')
  p.reviews=[await watch(fixtureURI('mr'))]
  await check()
  assert.equal(readFileSync(sent,'utf8'),'')
  save([prior,{...note(2,'旧版意见'),position:{head_sha:'old'}},{...note(3,'已解决行评'),resolved:true},
    {...note(4,'未知账号'),author:{username:'other',bot:true}},{...note(5,'没有版本'),position:null},note(6,'新核对请求')])
  await check()
  const result=readFileSync(sent,'utf8')
  assert.match(result,/新核对请求/)
  assert.doesNotMatch(result,/旧意见|旧版意见|已解决行评|未知账号|没有版本/)
})

test('约定复查只看到旧版，重启后由指定作业终态接回一次，验收另行结案',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-job-'))
  const path=process.env.PATH
  t.after(()=>{process.env.PATH=path;rmSync(dir,{recursive:true,force:true})})
  process.env.PATH=dir+':'+path
  configure(dir,t)
  const url='https://git.example.org/events/site/-/jobs/725'
  const state=join(dir,'state'),sent=join(dir,'sent'),log=join(dir,'history')
  writeFileSync(join(dir,'glab'),'#!'+process.execPath+'\n'+`
    if(process.argv.at(-1)!=='projects/events%2Fsite/jobs/725')process.exit(1)
    const status=require('node:fs').readFileSync(process.env.PMC_DIR+'/state','utf8')
    if(status==='outage'){console.error('HTTP 401 private-data');process.exit(1)}
    if(status==='replaced'){console.log(JSON.stringify({id:726,web_url:'https://git.example.org/events/site/-/jobs/726',status:'success'}));process.exit(0)}
    console.log(JSON.stringify({id:725,web_url:'https://git.example.org/events/site/-/jobs/725',status,commit:{id:'abc8123'}}))
  `,{mode:0o700})
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$5" >> "'+sent+'"\n',{mode:0o700})
  const read=readSession(log)
  const turn=(turn_id:string,message:string,result:string,trigger='queue')=>{
    for(const payload of [{type:'task_started',turn_attribution:{turn_trigger:trigger}},{type:'user_message',message},
      {type:'task_complete',last_agent_message:result}])
      appendFileSync(log,JSON.stringify({type:'event_msg',payload:{turn_id,...payload}})+'\n')
  }
  turn('start','核实彩排站点','【交付】人员名单','exec')
  let project:Project={id:'owner',name:'彩排',observedReply:'start',followups:[
    {topic:'站点',at:1,turn:'start',reason:'确认上线后的导出行为',status:'已安排一次复查'},
    {topic:'三折页',turn:'start',reason:'等印刷方回信',status:'等待外部',external:true}]}
  let paused=false
  const check=()=>checkDue(project,read,()=>paused?'原目标已暂停':false,()=>{},()=>{})
  await check()
  const first=readFileSync(sent,'utf8').trim()
  turn('early',first,'【等待外部】站点｜仍是旧版\n【等待作业】站点｜'+url+' 实测样例\n【等待作业】其他｜'+url+' 未委托')
  writeFileSync(state,'running')
  await check()
  const site=()=>project.followups?.find(x=>x.topic==='站点')
  assert.equal(site()?.job?.url,url)
  assert.equal(site()?.checked?.turn,'early')
  assert.ok(!project.followups?.find(x=>x.topic==='其他')?.job)
  project=JSON.parse(JSON.stringify(project))
  writeFileSync(state,'outage')
  await check()
  assert.match(site()?.job?.warning||'',/401/)
  assert.doesNotMatch(JSON.stringify(project),/private-data/)
  writeFileSync(state,'replaced')
  await check()
  assert.match(site()?.job?.warning||'',/身份/)
  assert.equal(readFileSync(sent,'utf8').trim(),first)
  writeFileSync(state,'running')
  await check()
  assert.equal(site()?.job?.warning,undefined)
  assert.equal(site()?.job?.state,'running')
  writeFileSync(state,'success')
  paused=true
  await check()
  assert.equal(readFileSync(sent,'utf8').trim(),first)
  paused=false
  await check()
  const message=readFileSync(sent,'utf8').slice(first.length).trim()
  assert.match(message,/^\[PMC-job-/)
  assert.match(message,/725.*success.*abc8123/)
  assert.match(message,/实测样例/)
  assert.ok(site()?.marker)
  project=JSON.parse(JSON.stringify(project))
  await check()
  turn('returned',message,'【交付】从实际站点导出 3 行，校验通过\n【已结】站点\n【等待作业】站点｜'+url+' 不循环')
  await check()
  await check()
  assert.deepEqual(project.followups?.map(f=>f.topic),['三折页'])
  assert.equal((await read()).recent[0].trigger,'job')
  assert.equal(readFileSync(sent,'utf8').match(/^\[PMC-/gm)?.length,2)
})

test('一次决定仅撤回合入验收，新评论照常送达，迟到回复不恢复已撤的验收',async t=>{
  const dir=mkdtempSync(join(tmpdir(),'scope-')),path=process.env.PATH
  t.after(()=>{process.env.PATH=path;rmSync(dir,{recursive:true,force:true})})
  configure(dir,t)
  process.env.PATH=dir+':'+path
  const uri=fixtureURI('mr'),log=join(dir,'history'),sent=join(dir,'sent')
  writeFileSync(sent,'')
  writeFileSync(join(dir,'codex'),'#!/bin/sh\necho "$5" >> "'+sent+'"\n',{mode:0o700})
  putReview(dir,'mr',{comments:['前次已处理']})
  let p:Project={id:'owner',name:'报名',observedReply:'',reviews:[await watch(uri,'验证测试站',true)]}
  const read=readSession(log)
  const turn=(id:string,message:string,last_agent_message:string,trigger='exec')=>{
    for(const payload of [{type:'task_started',turn_attribution:{turn_trigger:trigger}},{type:'user_message',message},{type:'task_complete',last_agent_message}])
      appendFileSync(log,JSON.stringify({type:'event_msg',payload:{turn_id:id,...payload}})+'\n')
  }
  remember(p,{turn:'first',result:'【复查】2099-01-01T12:00:00Z 上线｜验证 '+uri+'\n【复查】2099-01-01T12:00:00Z 性能｜对照原样本'})
  turn('change','评论继续跟，合入后不用验了','【无需你】保留评论\n【取消合入后】'+uri+'｜验收已交还')
  reconcile(p,await read())
  assert.equal(p.reviews![0].afterMerge,undefined)
  assert.equal(p.reviews![0].followCI,true)
  assert.deepEqual(p.followups!.map(x=>x.topic),['性能'])
  p=structuredClone(p)
  turn('late','先前安排','【无需你】原约定\n【跟进评审】'+uri+'｜合入后 恢复验收')
  p.awaiting=[{turn:'late',reviewRegistration:true}]
  const check=()=>checkReviews(p,read,()=>false,()=>{})
  putReview(dir,'mr',{comments:['前次已处理','新问题']})
  await check()
  const msg=readFileSync(sent,'utf8')
  assert.match(msg,/新问题/)
  assert.doesNotMatch(msg,/前次已处理/)
  assert.equal(p.reviews![0].afterMerge,undefined)
  turn('reply',msg,'【无需你】问题已解答','queue')
  putReview(dir,'mr',{state:'merged'})
  await check()
  await check()
  assert.equal(readFileSync(sent,'utf8'),msg)
  assert.match(p.reviews![0].status,/已合入/)
})
