import {authorization} from './auth.ts'
import {parseArgs} from 'node:util'
import {readFileSync} from 'node:fs'

const base=process.env.PMC_URL||'http://127.0.0.1:4317'
const {positionals:[cmd,id,a,b],values:v}=parseArgs({allowPositionals:true,options:{
  refresh:{type:'boolean'},work:{type:'string'},device:{type:'string'},request:{type:'string'},ci:{type:'boolean'},after:{type:'string'},
  version:{type:'string'},turn:{type:'string'},reason:{type:'string'},source:{type:'string'},limit:{type:'string'}
}})
async function api(path:string,body?:object){
  const r=await fetch(new URL(path,base),{
    method:body?'POST':'GET',redirect:'error',
    headers:{Authorization:authorization(),...(body?{'Content-Type':'application/json'}:{})},
    body:body?JSON.stringify(body):undefined
  })
  const data=await r.json()
  if(!r.ok)throw Error(data.error||'工作区暂不可用。')
  return data
}
async function main(){
  if(cmd==='device')return (await import('./device.ts')).connectDevice(base,id)
  if(cmd==='list')return api('/workspace')
  if(cmd==='show')return api('/workspace?project='+encodeURIComponent(id))
  if(cmd==='receipt')return api('/workspace?receipt='+encodeURIComponent(id))
  if(cmd==='findings')return api('/workspace?findings')
  if(cmd==='changes')return api('/changes',v.refresh?{action:'refresh'}:undefined)
  if(cmd==='search')return api('/history?'+new URLSearchParams({q:id||''}))
  if(cmd==='evidence')return api('/evidence?'+new URLSearchParams({source:id,turn:a,name:b}))
  if(cmd==='history')return api('/history?'+new URLSearchParams({id,q:a||'',turn:v.turn||''}))
  if(cmd==='audit')return api('/audit?'+new URLSearchParams({id:id||'',limit:v.limit||'10'}))
  const request=v.request||crypto.randomUUID()
  if(cmd==='work')return api('/workspace?work='+encodeURIComponent(id||''))
  if(cmd==='manager')return api('/workspace',{action:cmd,id})
  if(cmd==='ask'||cmd==='delegate'||cmd==='close')return api('/workspace',{action:cmd,request,
    id:cmd==='delegate'?id:undefined,task:cmd==='ask'?id:a,work:cmd==='close'?id:v.work})
  let change
  switch(cmd){
    case 'bind':change={action:cmd,id,name:a,device:v.device||'auto'};break
    case 'tell':case 'start':change={action:cmd==='tell'?'message':'start',id,task:a,turn:v.turn};break
    case 'watch':change={action:cmd,id,reviews:[a],afterMerge:v.after,followCI:v.ci};break
    case 'cancel-merge':case 'after-merge':
      change={action:'scope',id,uri:a,afterMerge:cmd==='cancel-merge'?null:b,version:Number(v.version),reason:v.reason||(cmd==='cancel-merge'?b:'更新合入后约定')};break
    case 'decide':change={action:cmd,id,topic:a,reason:b};break
    case 'report':change={action:cmd,id,title:a,text:b==='-'?readFileSync(0,'utf8'):b,version:v.version};break
    case 'check':change={action:cmd,id};break
    case 'backup':change={action:cmd};break
    case 'reviewed':change={action:cmd,token:id,note:a,source:v.source};break
    default:
      console.log('PMC_URL='+base+'\n'+[
        '使用 PMC_TOKEN 或本机 PMC_DIR/token 连接工作区。',
        'list | show 会话 | history 会话 [关键词] | search 关键词 | evidence 会话 回合 文件名 | changes [--refresh] | receipt 请求号',
        'manager 会话 | ask 一句话 [--work 委托号] | work [委托号] | close 委托号 原因',
        'delegate 原负责人会话 要求 [--work 委托号]  从日常 Manager 对话直接交办',
        'device 设备名 | bind 会话 [名称] [--device 设备名]',
        'tell 会话 补充 [--turn 回合] | start 会话 目标 | check 会话',
        'watch 会话 链接 [--ci] [--after 合入后动作]',
        'cancel-merge 会话 链接 原因 --version 版本号 | after-merge 会话 链接 动作 --version 版本号',
        'decide 会话 决定 理由 | report 会话 标题 正文或- [--version 版本]',
        'audit [会话] [--limit 条数] | reviewed 线索号 [补充 --source 出处] | findings | backup',
        '写入可指定 --request 唯一请求号。回执不明时查 receipt，切勿换号补发。'
      ].join('\n'))
      if(cmd&&cmd!=='help')process.exitCode=1
      return
  }
  console.error('request '+request)
  const data=await api('/workspace',{request,...change})
  if(data.receipt.error||['未执行','待确认'].includes(data.receipt.state))process.exitCode=1
  return data
}
try{
  const result=await main()
  if(result)console.log(JSON.stringify(result,null,2))
}catch(e){
  console.error((e as Error).message)
  process.exitCode=1
}
