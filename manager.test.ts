import {configure,fixtureURI,putReview} from './test-platform.ts'
import {test, type TestContext} from 'node:test'
import {strict as assert} from 'node:assert'
import {spawn,execFile} from 'node:child_process'
import {appendFileSync,mkdirSync,mkdtempSync,readFileSync,rmSync,writeFileSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {once} from 'node:events'
import {promisify} from 'node:util'
import {authenticatedFetch as fetch,testToken} from './test-state.ts'

const codex=String.raw`
const fs=require('node:fs'),root=process.env.PMC_DIR
if(process.argv[2]==='queue'){
  if(!process.argv.includes('--resume'))process.exit(2)
  fs.appendFileSync(root+'/queue',JSON.stringify({to:process.argv[4],text:process.argv[6]})+'\n')
  if(fs.existsSync(root+'/uncertain'))process.exit(1)
  console.error('could not resume: already has an active writer')
}else require('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method,params}=JSON.parse(line)
  if(!id)return
  if(method==='thread/resume'||method==='turn/start'){
    fs.appendFileSync(root+'/wrong','1')
    return console.log(JSON.stringify({id,error:{message:'already has an active writer'}}))
  }
  const threadId=params?.threadId
  const goal=fs.existsSync(root+'/pause')?{threadId,status:'paused'}:null
  const result=method==='thread/goal/get'?{goal}:method==='thread/queue/list'?{data:[],nextCursor:null}:{}
  console.log(JSON.stringify({id,result}))
})
`
async function setup(t:TestContext){
  const root=mkdtempSync(join(tmpdir(),'pmc-managed-'))
  const lead=crypto.randomUUID(),owner=crypto.randomUUID()
  const env={PMC_DIR:root,CODEX_HOME:root,HOME:root,PATH:root,PORT:'0',PMC_TOKEN:testToken}
  const append=(id:string,turn:string,message:string,result?:string,trigger='queue')=>{
    const events:any[]=[{type:'task_started',turn_attribution:{turn_trigger:trigger}},{type:'user_message',message}]
    if(result!==undefined)events.push({type:'task_complete',last_agent_message:result})
    for(const payload of events)appendFileSync(join(root,'sessions','rollout-demo-'+id+'.jsonl'),
      JSON.stringify({type:'event_msg',timestamp:new Date().toISOString(),payload:{turn_id:turn,...payload}})+'\n')
  }
  mkdirSync(join(root,'sessions'))
  writeFileSync(join(root,'codex'),'#!'+process.execPath+'\n'+codex,{mode:0o700})
  for(const f of ['queue','wrong'])writeFileSync(join(root,f),'')
  for(const id of [lead,owner])append(id,'initial','初始约定','已有记录','exec')
  let server:ReturnType<typeof spawn>,url=''
  async function launch(){
    if(server){const done=once(server,'exit');server.kill();await done}
    server=spawn(process.execPath,['web.ts'],{env})
    server.stderr?.on('data',s=>process.stderr.write(s))
    url=String((await once(server.stdout!,'data'))[0]).trim().split(' ').at(-1)!
  }
  t.after(()=>{server?.kill();rmSync(root,{recursive:true,force:true})})
  await launch()
  const api=async(path:string,body?:object)=>{
    const r=await fetch(url+path,body?{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}:{})
    const data=await r.json()
    if(!r.ok)throw Error(data.error)
    return data
  }
  const cli=async(...args:string[])=>JSON.parse((await promisify(execFile)(process.execPath,['cli.ts',...args],
    {env:{...env,PMC_URL:url},timeout:15000})).stdout)
  const sent=()=>readFileSync(join(root,'queue'),'utf8').split('\n').filter(Boolean).map(r=>JSON.parse(r))
  const check=(id:string)=>api('/api',{id,action:'check'})
  await api('/api',{action:'bind',id:lead,name:'日常'})
  await api('/api',{action:'bind',id:owner,name:'原始数据'})
  return {api,cli,root,lead,owner,launch,sent,append,check}
}

test('追加消息只入原生队列一次，警告不等于未发送，重启后按原回合确认',async t=>{
  const {cli,root,owner,sent,launch,append,check}=await setup(t)
  const cmd=['tell',owner,'确认样本是否到齐','--request','sample']
  const first=await cli(...cmd)
  assert.equal(first.receipt.state,'已入队')
  assert.match(first.receipt.warning,/唤起/)
  assert.equal(readFileSync(join(root,'wrong'),'utf8'),'')
  assert.equal(sent()[0].to,owner)
  await launch()
  await cli(...cmd)
  append(owner,'noise','另一件事','【无需你】不相关','exec')
  await check(owner)
  assert.equal((await cli('receipt','sample')).receipt.state,'已入队')
  append(owner,'consumed',sent()[0].text,'【无需你】齐备\n【复查】2099-01-01T08:00:00+08:00 移交｜核实签收')
  await check(owner)
  const r=await cli('receipt','sample')
  assert.equal(r.receipt.state,'已有回复')
  assert.equal(r.receipt.turn,'consumed')
  assert.equal(r.current.followups[0].status,'已安排一次复查')
  assert.equal(sent().length,1)
})

test('一句话交办，另一会话补证，首次对话结束后回到同一个 Manager 判断，不把普通聊天当派工',async t=>{
  const {lead,owner,cli,sent,append,check,launch,root}=await setup(t)
  await cli('manager',lead)
  const ask=['ask','核对报名导出有没有漏行，先别发布','--request','once']
  await cli(...ask)
  await cli(...ask)
  await check(lead)
  assert.equal(sent().length,1)
  assert.equal(sent()[0].to,lead)
  assert.match(sent()[0].text,/原始数据/)
  assert.match(sent()[0].text,/先别发布/)
  append(lead,'unrelated','其他讨论','【交办】'+owner+'｜别做这件事','exec')
  await check(lead);await check(owner)
  assert.equal(sent().length,1)
  const task='复现空选和全选的差异'
  append(lead,'assigned',sent()[0].text,'【交办】'+owner+'｜'+task)
  await check(lead);await check(owner)
  assert.equal(sent().length,2)
  assert.equal(sent()[1].to,owner)
  assert.ok(sent()[1].text.includes(task))
  writeFileSync(join(root,'pause'),'')
  append(owner,'results',sent()[1].text,'【交付】样本共 25 行，空选却导出 25 行，见 proof.md')
  await check(owner);await check(lead)
  assert.equal(sent().length,2)
  await launch()
  rmSync(join(root,'pause'))
  await check(lead)
  assert.equal(sent()[2].to,lead)
  assert.match(sent()[2].text,/空选却导出 25 行/)
  append(lead,'again',sent()[2].text,'【交办】'+owner+'｜确认第二个入口是否也有此问题')
  await check(lead);await check(owner)
  append(owner,'second',sent()[3].text,'【交付】另一个入口能正确返回 0 行')
  await check(owner);await check(lead)
  append(lead,'done',sent()[4].text,'【收尾】旧入口仍会漏筛，新入口可用，暂不发布。')
  await check(lead);await check(owner)
  const result=await cli('work')
  assert.equal(result.items.length,1)
  const w=result.items[0]
  assert.equal(w.closed,true)
  assert.match(w.summary,/旧入口仍会漏筛/)
  assert.deepEqual(w.steps.map((s:any)=>s.turn),['assigned','results','again','second','done'])
  assert.equal(sent().length,5)
  assert.equal(readFileSync(join(root,'wrong'),'utf8'),'')
})

test('首次复查仍未就绪，缺口交回 Manager。中途收尾后迟到的补证不能重启旧安排',async t=>{
  const {cli,lead,owner,sent,append,check}=await setup(t)
  await cli('manager',lead)
  const {work}=await cli('delegate',owner,'确认试点版本后给出验证结果')
  const when=new Date(Date.now()+900).toISOString()
  append(owner,'waiting',sent()[0].text,'【复查】'+when+' 试点｜核对版本')
  await check(owner)
  await check(lead)
  const back=sent().find(x=>x.to===lead)
  append(lead,'accept',back.text,'等原负责人收到约定的结果，再看是否需要我介入。')
  await check(lead)
  await new Promise(resolve=>setTimeout(resolve,950))
  await check(owner)
  const due=sent().find(x=>x.text.includes('[PMC-check-'))
  assert.ok(due)
  append(owner,'miss',due.text,'【等待外部】试点｜后台仍是旧版本，未找到下一次通知')
  await check(owner);await check(lead)
  const gap=sent().at(-1)
  assert.equal(gap.to,lead)
  assert.match(gap.text,/后台仍是旧版本/)
  await cli('close',work.id,'本次已交还')
  append(lead,'late',gap.text,'【交办】'+owner+'｜继续检查')
  await check(lead);await check(owner)
  assert.equal(sent().length,4)
  assert.equal((await cli('work',work.id)).summary,'本次已交还')
})

test('Manager 选中原会话复核一组变更，盘点写回同一条记录，结果带回日常对话',async t=>{
  const {api,cli,owner,lead,sent,append,check}=await setup(t)
  const uri='https://git.example.org/club/export/-/merge_requests/18'
  const {items:[row]}=await api('/changes',{action:'import',rows:[{uri,title:'沿用旧入口',repo:'club/export',state:'open'}]})
  await cli('manager',lead)
  await api('/workspace',{action:'ask',request:'review-one',task:'如果不合会少什么？',ids:[row.id]})
  assert.ok(sent()[0].text.includes(row.id)&&sent()[0].text.includes(row.title))
  append(lead,'assign',sent()[0].text,'【核对变更】'+owner+'｜'+row.id)
  await check(lead);await check(owner)
  assert.match(sent()[1].text,/pmc-review-changes/)
  const answer='没有调用方，单独合入无效果'
  append(owner,'judgment',sent()[1].text,'【无需你】只核实了当前入口\n【盘点】'+JSON.stringify({
    id:row.id,group:'报名',question:'是否仍有调用？',answer,next:'先保留现状',evidence:'调用链记录 9c5a130',revisit:'接口启用',links:[]
  }))
  await check(owner);await check(lead)
  const list=await api('/changes')
  assert.equal(list.items[0].assessment.answer,answer)
  assert.equal(list.jobs.length,0)
  assert.ok(sent()[2].text.includes(answer))
  assert.equal(sent()[2].to,lead)
  assert.equal((await cli('show',owner)).scope.length,0)
})

test('改口只发一次。旧投递结果不明，确证原队列空闲后仍可推进新方向，迟到回复不能再交办',async t=>{
  const {cli,lead,owner,root,append,check,sent}=await setup(t)
  await cli('manager',lead)
  writeFileSync(join(root,'uncertain'),'')
  const {work}=await cli('ask','找人制作新样本')
  assert.equal(work.steps[0].delivery,'unknown')
  rmSync(join(root,'uncertain'))
  await cli('ask','暂缓制作，只查依据','--work',work.id,'--request','correction')
  assert.equal(sent().length,2)
  await cli('ask','暂缓制作，只查依据','--work',work.id,'--request','correction')
  append(lead,'old',sent()[0].text,'【交办】'+owner+'｜制作新样本')
  append(lead,'new',sent()[1].text,'【收尾】保留旧版\n\n**依据** 样本齐备。')
  await check(lead);await check(owner)
  assert.equal(sent().length,2)
  const done=await cli('work',work.id)
  assert.ok(done.closed)
  assert.match(done.summary,/依据/)
})
test('只贴原链接，自动关联原机。多个原负责人在同一次交回前合并，缺少实际回答不能算交付',async t=>{
  const {cli,lead,owner,api,append,check,sent}=await setup(t)
  const other=crypto.randomUUID()
  append(other,'old','筹备签到','已安排','exec')
  await cli('manager',lead)
  const {work}=await cli('ask','帮我看看 codex://threads/'+other+' 涉及的两组数据')
  assert.ok((await api('/api')).find((p:any)=>p.id===other&&p.name==='筹备签到'))
  assert.match(sent()[0].text,/筹备签到/)
  append(lead,'assign',sent()[0].text,'【交办】'+owner+'｜核对报名\n【交办】'+other+'｜核对签到')
  await check(lead);await check(owner);await check(other)
  const data=sent()
  append(owner,'first',data.find(m=>m.to===owner).text,'【交付】报名 36 人。')
  append(other,'second',data.find(m=>m.to===other).text,'')
  await check(owner);await check(other);await check(lead)
  assert.equal(sent().length,4)
  const back=sent().at(-1)
  assert.equal(back.to,lead)
  assert.match(back.text,/报名 36 人/)
  assert.match(back.text,/未取得交付/)
  assert.equal((await cli('work',work.id)).steps[2].status,'回合结束，未见回复')
})

test('原负责人登记的评审仅回传自己的结果。撤掉合入后验收仍接收评论，合入不再唤醒',async t=>{
  const {root,owner,lead,cli,sent,append,check}=await setup(t)
  configure(root)
  const uri=fixtureURI('entry')
  putReview(root,'entry',{comments:['已读的旧意见']})
  await cli('manager',lead)
  const {work}=await cli('delegate',owner,'跟进新评论与合入后验收')
  append(owner,'registered',sent()[0].text,'【跟进评审】'+uri+'｜CI｜合入后 验证导出')
  await check(owner);await check(lead)
  append(lead,'wait',sent()[1].text,'【等待外部】等候反馈')
  await check(lead)
  const scope=(await cli('show',owner)).scope[0]
  assert.equal(scope.afterMerge,'验证导出')
  await cli('ask','评论继续跟，合入后不用验了','--work',work.id)
  await cli('cancel-merge',owner,uri,'验收交还原团队','--version',String(scope.version))
  append(lead,'change',sent()[2].text,'【等待外部】已核实，评论跟进保留')
  await check(lead)
  putReview(root,'entry',{comments:['已读的旧意见','补零校验是否覆盖空集']})
  await check(owner)
  const event=sent()[3]
  assert.equal(event.to,owner)
  assert.match(event.text,/补零校验/)
  append(owner,'addressed',event.text,'【交付】空集合回归已补，见测试报告。')
  await check(owner);await check(lead)
  assert.equal(sent().at(-1).to,lead)
  assert.match(sent().at(-1).text,/空集合回归已补/)
  assert.equal((await cli('work',work.id)).steps[3].turn,'addressed')
  putReview(root,'entry',{state:'merged'})
  await check(owner);await check(lead)
  assert.equal(sent().length,5)
})
