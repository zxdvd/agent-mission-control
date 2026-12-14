import test from 'node:test'
import {strict as assert} from 'node:assert'
import {mkdtempSync,rmSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {openStore} from './store.ts'
import {controls} from './control.ts'
import {changeId,type Change} from './changes.ts'
import {mergeScope,rememberDecisions} from './decisions.ts'
import {investigation,uncovered} from './audit.ts'
import {type Project} from './reviews.ts'
import {fixtureURI} from './test-platform.ts'

const uri=fixtureURI('cr')
function fixture(t:test.TestContext){
  const dir=mkdtempSync(join(tmpdir(),'workspace-control-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const store=openStore(dir)
  const p:Project={id:crypto.randomUUID(),name:'展会',observedReply:'',reviews:[{
    id:changeId(uri),uri,title:'入口',afterMerge:'核对入口',followCI:true,seen:[],status:'等待'
  }]}
  return {store,p}
}
test('确认范围与请求分开读回。改口只影响指定的合入动作，旧请求不能覆盖后来的新约定',async t=>{
  const {store,p}=fixture(t)
  const id=p.id
  const noLaunch=async()=>assert.fail('更改范围无需启动模型')
  const client=()=>controls(store,[p],()=>store.put('projects',[p]),noLaunch)
  const cancel={request:'cancel',id,action:'scope',uri:'https://review.example.org/42',afterMerge:null,reason:'交还',version:0}
  const [first,duplicate]=await Promise.all([client().submit(cancel),client().submit(cancel)])
  assert.deepEqual(first,duplicate)
  const w=first.current!.scope[0]
  assert.ok(w.comments&&w.ci&&w.cancelled&&!w.afterMerge)
  assert.equal(p.decisions!.length,1)
  assert.equal((await client().submit({...cancel,request:'late'})).receipt.state,'未执行')
  await assert.rejects(client().submit({...cancel,reason:'其他'}),/请求号/)
  const next=await client().submit({...cancel,request:'next',afterMerge:'仅核实预览环境',version:1})
  assert.equal(next.current!.scope[0].version,2)
  assert.equal((await client().submit(cancel)).current!.scope[0].afterMerge,'仅核实预览环境')
  assert.equal(p.decisions!.length,2)
  rememberDecisions(p,'older','【取消合入后】'+uri+'｜迟到的旧回复',1)
  assert.equal(p.reviews![0].afterMerge,'仅核实预览环境')
})
test('撤销时不虚报已收回在途消息，保留无关等待及原回合依据',t=>{
  const {p}=fixture(t)
  const w=p.reviews![0]
  w.marker='old'
  w.receipt={merged:true,summary:'已合入',revision:'a'}
  p.followups=[
    {turn:'a',topic:'入口',reason:'原定复查',status:'已排队',at:1,review:w.id,marker:'q',sent:true},
    {turn:'b',topic:'门禁',reason:'其他依赖',status:'等对方',external:true}
  ]
  mergeScope(p,uri,'','停止验收',{source:'工作台'})
  assert.equal(p.decisions![0].inFlight,true)
  assert.ok(p.followups![0].cancelled)
  assert.equal(p.followups![1].topic,'门禁')
  assert.equal(w.marker,'old')
  assert.equal(w.receipt.revision,'a')
})
test('调查按版本与回合增量推进，漏项有出处，重复读回与调查自身不产生新工作',async t=>{
  const {store,p}=fixture(t)
  const history=[{turn:'old',text:'材料只说明如何登记',kind:'回复',trigger:'exec',time:'2026-01-01'}]
  const c={id:changeId(uri),repo:'demo',title:'入口',uri,revision:'r1',state:'open'} as Change
  const open=()=>investigation(store,async(id,cursor,n)=>uncovered(history,cursor,n))
  const read=()=>open().candidates([p],[c],5)
  const first=await read()
  assert.equal(first.pending.length,2)
  assert.deepEqual(first,await read())
  assert.throws(()=>open().reviewed(first.pending[0].token,'猜测'),/出处/)
  open().reviewed(first.pending[0].token,'只查过材料',p.id+' / old')
  open().reviewed(first.pending[0].token,'重复','已读')
  open().reviewed(first.pending[1].token)
  history.push({...history[0],turn:'audit',text:'【盘点】线索核实'})
  assert.equal((await read()).pending.length,0)
  assert.equal(open().notes().length,1)
  assert.equal(p.reviews![0].afterMerge,'核对入口')
  c.revision='r2'
  assert.equal((await read()).pending.length,1)
  const gap=investigation(store,async()=>{throw Error('设备离线')})
  assert.equal((await gap.candidates([p],[],5)).gaps.length,1)
})
