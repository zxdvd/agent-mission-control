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

test('直接交给已有对话，只有约定的新反馈才触发。撤掉合入后验收仍接收评论，合入不再唤醒',async t=>{
  const {root,owner,lead,cli,sent,append,check}=await setup(t)
  configure(root)
  const uri=fixtureURI('entry')
  putReview(root,'entry',{comments:['已读的旧意见']})
  await cli('tell',owner,'跟进新评论与合入后验收')
  append(owner,'registered',sent()[0].text,'【跟进评审】'+uri+'｜CI｜合入后 验证导出')
  await check(owner);await check(lead)
  await check(lead)
  const scope=(await cli('show',owner)).scope[0]
  assert.equal(scope.afterMerge,'验证导出')
  await cli('cancel-merge',owner,uri,'验收交还原团队','--version',String(scope.version))
  await check(lead)
  putReview(root,'entry',{comments:['已读的旧意见','补零校验是否覆盖空集']})
  await check(owner)
  const event=sent()[1]
  assert.equal(event.to,owner)
  assert.match(event.text,/补零校验/)
  append(owner,'addressed',event.text,'【交付】空集合回归已补，见测试报告。')
  await check(owner);await check(lead)
  assert.equal(sent().length,2)
  assert.equal((await cli('show',owner)).last.turn,'addressed')
  putReview(root,'entry',{state:'merged'})
  await check(owner);await check(lead)
  assert.equal(sent().length,2)
})
