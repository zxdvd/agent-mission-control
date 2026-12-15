import {testToken,authenticatedFetch as fetch} from './test-state.ts'
import {strict as assert} from 'node:assert'
import {test} from 'node:test'
import {spawn,execFile,type ChildProcess} from 'node:child_process'
import {once} from 'node:events'
import {promisify} from 'node:util'
import {setTimeout as sleep} from 'node:timers/promises'
import {appendFileSync,existsSync,mkdirSync,mkdtempSync,readFileSync,rmSync,writeFileSync} from 'node:fs'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import {configure,fixtureURI,putReview} from './test-platform.ts'
import {describe} from './ui/model.ts'

const stub=String.raw`
const fs=require('node:fs'),root=process.env.PMC_DIR
const log=(k,text)=>fs.appendFileSync(root+'/'+k,text+'\n')
if(process.argv[2]==='queue'){
  const threadId=process.argv[4],message=process.argv[6]
  if(!message.startsWith('[PMC-note-'))log('sent',JSON.stringify(process.argv.slice(2)))
  else{
    log('tasks',JSON.stringify({message,threadId}))
    for(const payload of [{type:'task_started',turn_attribution:{turn_trigger:'queue'}},{type:'user_message',message},{type:'task_complete',last_agent_message:
      '【无需你】限定到预览环境\n【交付】[原始依据](proof.md)\n【决定】验证范围｜只核对预览环境'}]){
      log('sessions/rollout-demo-'+threadId+'.jsonl',JSON.stringify({type:'event_msg',timestamp:new Date().toISOString(),payload:{turn_id:'received',...payload}}))
    }
  }
}else require('node:readline').createInterface({input:process.stdin}).on('line',line=>{
  const {id,method,params}=JSON.parse(line)
  if(!id)return
  const threadId=params?.threadId
  const result=method==='thread/goal/get'?{goal:null}:method==='thread/resume'?{thread:{id:threadId,status:{type:'idle'}}}:
    method==='thread/queue/list'?{data:[],nextCursor:null}:{}
  console.log(JSON.stringify({id,result}))
  if(method!=='turn/start')return
  const message=params.input[0].text
  log('tasks',JSON.stringify({message,threadId}))
  const notify=method=>console.log(JSON.stringify({method,params:{threadId,turn:{id:'received',status:'completed'}}}))
  notify('turn/started')
  for(const payload of [{type:'task_started'},{type:'user_message',message},{type:'task_complete',last_agent_message:
    '【无需你】限定到预览环境\n【交付】[原始依据](proof.md)\n【决定】验证范围｜只核对预览环境'}]){
    log('sessions/rollout-demo-'+threadId+'.jsonl',JSON.stringify({type:'event_msg',timestamp:new Date().toISOString(),payload:{turn_id:'received',...payload}}))
  }
  notify('turn/completed')
})
`

test('同一工作区跨端交代、回执、断线、改口、中心重启与重新上线',async t=>{
  const base=mkdtempSync(join(tmpdir(),'pmc-two-')),center=join(base,'host'),book=join(base,'book')
  const id=crypto.randomUUID(),other=crypto.randomUUID(),uri=fixtureURI('registration')
  const children:ChildProcess[]=[]
  const env=(dir:string)=>({PMC_TOKEN:testToken,HOME:dir,CODEX_HOME:dir,PMC_DIR:dir,PATH:dir})
  const file=(dir:string,id:string)=>join(dir,'sessions','rollout-demo-'+id+'.jsonl')
  function turn(dir:string,id:string,turn_id:string,message:string,result:string,trigger='exec'){
    for(const payload of [{type:'task_started',turn_attribution:{turn_trigger:trigger}},{type:'user_message',message},{type:'task_complete',last_agent_message:result}])
      appendFileSync(file(dir,id),JSON.stringify({type:'event_msg',payload:{turn_id,...payload},timestamp:new Date().toISOString()})+'\n')
  }
  for(const dir of [center,book]){
    mkdirSync(join(dir,'sessions'),{recursive:true})
    writeFileSync(join(dir,'instructions.md'),dir===book?'笔记本本地约定':'服务器约定')
    writeFileSync(join(dir,'codex'),'#!'+process.execPath+'\n'+stub,{mode:0o700})
    writeFileSync(join(dir,'sent'),'')
    const key=dir===center?other:id
    appendFileSync(file(dir,key),JSON.stringify({type:'session_meta',payload:{cwd:dir}})+'\n')
    turn(dir,key,'initial','起点','【无需你】原始样本')
  }
  turn(center,id,'shadow','重名','不可读取的同名会话')
  configure(center)
  putReview(center,'registration',{comments:['旧评论']})
  putReview(center,'host')
  writeFileSync(join(book,'proof.md'),'抽样 23 条')
  const stop=async(c:ChildProcess)=>{
    if(c.exitCode!==null||c.signalCode)return
    const done=once(c,'exit')
    c.kill()
    await done
  }
  t.after(async()=>{await Promise.all(children.map(stop));rmSync(base,{recursive:true,force:true})})
  let url='',port='0'
  async function start(server:boolean){
    const c=spawn(process.execPath,server?['web.ts']:['cli.ts','device','book'],{
      env:server?{...env(center),PORT:port}:{...env(book),PMC_URL:url}
    })
    children.push(c)
    let errors=''
    c.stderr.on('data',r=>errors+=r)
    const [line]=await Promise.race([once(c.stdout,'data'),once(c,'exit').then(()=>{throw Error(errors)})])
    if(server){url=line.toString().trim().split(' ').at(-1);port=new URL(url).port}
    return c
  }
  async function api(path:string,body?:object){
    const r=await fetch(url+path,body?{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}:{})
    const data=await r.json()
    if(!r.ok)throw Error(data.error)
    return data
  }
  const cli=async(...args:string[])=>JSON.parse((await promisify(execFile)(process.execPath,['cli.ts',...args],{env:{...env(book),PMC_URL:url}})).stdout)
  const view=async(key:string=id)=>(await api('/api')).find((p:any)=>p.id===key)
  async function until(fn:()=>Promise<boolean>){
    for(let i=0;i<100;i++){if(await fn())return;await sleep(80)}
    assert.fail('未等到预期状态')
  }
  const sent=(d:string)=>readFileSync(join(d,'sent'),'utf8').trim().split('\n').filter(Boolean).map(v=>JSON.parse(v)[4])
  let srv=await start(true),device=await start(false)
  assert.deepEqual((await cli('list')).devices,['server','book'])
  await api('/api',{action:'bind',name:'中心任务',id:other})
  await cli('bind',id,'样本整理','--device','book')
  assert.equal((await view()).device,'book')
  await assert.rejects(api('/api',{action:'bind',id,name:'抢占'}),/不能更换/)
  const cmd=['tell',id,'只核对预览环境','--request','once']
  await cli(...cmd)
  await until(async()=>(await view()).messages[0].state==='已有回复')
  const receipt=await cli('receipt','once')
  assert.equal(receipt.receipt.turn,'received')
  assert.equal(receipt.current.decisions.length,1)
  const task=readFileSync(join(book,'tasks'),'utf8')
  assert.match(task,/笔记本本地约定/)
  assert.doesNotMatch(task,/服务器约定/)
  assert.ok(!existsSync(join(center,'tasks')))
  const proof='/evidence?source='+id+'&turn=received&name=proof.md'
  assert.equal((await api(proof)).text,'抽样 23 条')
  assert.ok((await api('/history?id='+id+'&q=预览环境')).hits.length)
  await cli('report',id,'结论','23 条样本一致','--version','r3')
  await cli('watch',id,uri,'--after','验证正式站','--ci')
  await cli('watch',other,fixtureURI('host'))
  await stop(device)
  await until(async()=>(await view()).offline)
  const cached=await view()
  assert.ok(cached.lastSeen)
  assert.equal(cached.reports[0].version,'r3')
  const offlineHit=await api('/history?id='+id+'&q=23')
  assert.equal(offlineHit.hits[0].kind,'短报告')
  assert.equal(offlineHit.hits.length,1)
  assert.equal((await api('/history?id='+id+'&kind=deliveries&q=23')).total,0)
  assert.match(cached.last.result,/原始依据/)
  assert.equal(describe(cached).attention,false)
  await assert.rejects(api(proof),/离线/)
  putReview(center,'registration',{comments:['旧评论','离线期间已解决']})
  putReview(center,'host',{comments:['中心仍在推进']})
  await cli('check',id)
  assert.match((await view()).reviews[0].status,/离线/)
  await cli('check',other)
  assert.match(sent(center)[0],/中心仍在推进/)
  assert.equal(sent(book).length,0)
  await stop(srv)
  turn(book,id,'cancel','评论继续跟，合入后不用验了','【无需你】已改\n【取消合入后】'+uri+'｜测试站交还')
  putReview(center,'registration',{notes:[
    {id:2,body:'离线期间已解决',author:{username:'r'},resolved:true},
    {id:3,body:'仅新问题',author:{username:'r'}}]})
  srv=await start(true)
  assert.equal((await view()).decisions.length,1)
  await cli(...cmd)
  assert.equal(readFileSync(join(book,'tasks'),'utf8'),task)
  assert.equal((await view()).offline,true)
  device=await start(false)
  await until(async()=>sent(book).length===1)
  const message=sent(book)[0]
  assert.match(message,/仅新问题/)
  assert.doesNotMatch(message,/离线期间已解决|服务器约定/)
  const current=await cli('show',id)
  assert.equal(current.scope[0].afterMerge,null)
  assert.equal(current.scope[0].comments,true)
  assert.equal(current.scope[0].ci,true)
  assert.equal(current.decisions.length,2)
  turn(book,id,'reply',message,'【无需你】新问题已解决','queue')
  putReview(center,'registration',{state:'merged'})
  await cli('check',id)
  assert.match((await view()).reviews[0].status,/已合入/)
  await stop(device)
  await start(false)
  await cli('check',id)
  assert.equal(sent(book).length,1)
  assert.equal(sent(center).length,1)
  assert.equal(existsSync(join(book,'workspace.sqlite')),false)
  putReview(center,'secondary')
  const second=fixtureURI('secondary')
  await cli('watch',id,second,'--after','复核预览站')
  const cancel=await cli('cancel-merge',id,second,'已交还','--version','0','--request','revise')
  assert.ok(cancel.current.scope.find((w:any)=>w.uri===second).cancelled)
  await cli('after-merge',id,second,'只看测试环境','--version','1')
  const earlier=await cli('receipt','revise')
  assert.equal(earlier.current.scope.find((w:any)=>w.uri===second).afterMerge,'只看测试环境')
  const decision=await cli('decide',id,'兼容性','保留已有入口','--request','choice')
  assert.equal(decision.receipt.state,'已生效')
  turn(book,id,'plain','请查一下','只讨论了备选方案')
  const audit=await cli('audit',id)
  const window=audit.pending.find((x:any)=>x.rows?.some((h:any)=>h.turn==='plain'))
  assert.ok(window)
  await cli('reviewed',window.token,'仍需核对适用版本','--source',id+'/plain')
  const follow=await cli('audit',id)
  assert.equal(follow.pending.some((x:any)=>x.rows?.length),false)
  assert.equal((await cli('show',id)).findings.length,1)
  assert.equal(sent(book).length,1)
  const backup=await cli('backup')
  assert.ok(existsSync(join(center,backup.receipt.backup)))
})
