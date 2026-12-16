import {test} from 'node:test'
import {strict as assert} from 'node:assert'
import {execFile,spawn} from 'node:child_process'
import {once} from 'node:events'
import {existsSync,mkdtempSync,rmSync,writeFileSync} from 'node:fs'
import {tmpdir} from 'node:os'
import {join} from 'node:path'
import {promisify} from 'node:util'
import {authenticatedFetch as fetch,testToken} from './test-state.ts'
import {saveItem,workContext,type Board} from './board.ts'
import {openStore} from './store.ts'
import {openChanges} from './changes.ts'
import {indexChanges} from './ui/change-groups.ts'

test('一次维护跨会话事项，重复、迟到和离线采集保持验收与原链接，不启动模型',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-board-'))
  const env={PMC_DIR:root,CODEX_HOME:root,HOME:root,PMC_TOKEN:testToken,PATH:root,PORT:'0'}
  writeFileSync(join(root,'codex'),'#!/bin/sh\necho invoked >> "$PMC_DIR/calls"\nexit 1\n',{mode:0o755})
  const launch=()=>spawn(process.execPath,['web.ts'],{env})
  let server=launch()
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const address=async()=>String((await once(server.stdout,'data'))[0]).trim().split(' ').at(-1)!
  let url=await address()
  const cli=async(...args:string[])=>JSON.parse((await promisify(execFile)(process.execPath,['cli.ts',...args],{env:{...env,PMC_URL:url}})).stdout)
  const board=async():Promise<Board>=>cli('board')
  const mr='https://example.org/a/-/merge_requests/1',cr='https://review.example.org/c/app/+/7'
  const sessions=[crypto.randomUUID(),crypto.randomUUID()]
  const item={title:'同步汇总',direction:'数据迁移',acceptance:'待验收',next:'等预览就绪',device:'bench',
    sessions:sessions.map(id=>'codex://threads/'+id),changes:[mr,cr,cr+'/3']}
  const args=['item','summary',JSON.stringify(item),'--request','first']
  assert.equal((await cli(...args)).receipt.state,'已生效')
  const post=async(path:string,body:object)=>fetch(url+path,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})
  const ingest=async(rows:object[])=>{
    const r=await post('/changes',{action:'import',rows})
    assert.equal(r.status,200,await r.text())
  }
  const open={uri:mr,repo:'a',title:'样本',state:'open',observed:'2026-05-01',revision:'111'}
  const merged={...open,state:'merged',observed:'2026-05-02',revision:'222',review:'已通过'}
  await ingest([open,{...open,uri:cr,patchset:5}])
  await ingest([merged,open,merged])
  await ingest([open,{...open,observed:undefined},{...open,uri:cr,patchset:4,observed:'2026-05-03'}])
  await cli('item','summary',JSON.stringify({owner:'原负责人',decision:'是否发布'}))
  await cli(...args)
  await assert.rejects(cli('item','summary',JSON.stringify({state:'open'})))
  assert.equal((await post('/workspace',{action:'ask',task:'不要另开管理者',request:'disabled'})).ok,false)
  server.kill()
  await once(server,'exit')
  server=launch()
  url=await address()
  const view=await board()
  assert.equal(view.items.length,1)
  const w=view.items[0]
  assert.deepEqual(w.sessions,sessions)
  assert.equal(w.owner,'原负责人')
  assert.equal(w.acceptance,'待验收')
  assert.equal(w.changes.length,2)
  assert.equal(view.changes.length,2)
  assert.equal(view.changes.find(c=>c.uri===mr)?.review,'已通过')
  assert.equal(view.changes.find(c=>c.uri===mr)?.state,'merged')
  assert.equal(view.changes.find(c=>c.uri===cr)?.patchset,5)
  assert.equal(view.devices.find(d=>d.name==='bench')?.status,'未接入')
  assert.equal(view.configured,false)
  assert.ok(view.sources.some(s=>s.name==='Gerrit'&&s.warning?.includes('未接入')))
  assert.equal(existsSync(join(root,'calls')),false)
})

test('方向共用目标和阶段，按已确认事项与批次跨仓归组，拒绝同号冲突',t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-work-'))
  t.after(()=>rmSync(root,{recursive:true,force:true}))
  const db=openStore(root)
  const changes=openChanges(root)
  const uris=['https://example.org/a/-/merge_requests/1','https://review.example.org/c/b/+/2',
    'https://example.org/b/-/merge_requests/1','https://example.org/a/-/merge_requests/3',
    'https://review.example.org/c/c/+/4','https://example.org/c/-/merge_requests/1']
  changes.ingest(uris.map((uri,i)=>({uri,repo:i%2?'beta':'alpha',title:'同名',state:'open'})),'测试')
  const refs=uris.map(uri=>({uri,batch:'一'}))
  const base={direction:'样本',title:'同名'}
  saveItem(db,'a',{...base,goal:'仅已选行',phase:'联调',stage:'进行中',result:'已提交',
    changes:[refs[0],refs[1],{...refs[2],batch:'二'},uris[3],uris[4]]})
  saveItem(db,'b',{...base,changes:[refs[5]]})
  saveItem(db,'b',{phase:'复测'})
  assert.throws(()=>saveItem(db,'a',{changes:[refs[1],{uri:uris[1]+'/3',batch:'另批'}]}))
  assert.throws(()=>saveItem(db,'a',{changes:[{uri:uris[0],batch:1}]}))
  assert.throws(()=>saveItem(db,'a',{stage:'已合入'}))
  const {work,directions}=workContext(db)
  assert.deepEqual(directions,[{name:'样本',goal:'仅已选行',phase:'复测'}])
  assert.equal(work.find(w=>w.key==='a')?.result,'已提交')
  const rows=uris.map(uri=>changes.view().items.find(r=>r.uri===uri)!)
  const groups=indexChanges(work,[])
  assert.equal(groups.key(rows[0]),groups.key(rows[1]))
  assert.notEqual(groups.key(rows[0]),groups.key(rows[2]))
  assert.notEqual(groups.key(rows[0]),groups.key(rows[5]))
  assert.equal(groups.label(rows[3]),'beta')
  assert.equal(groups.label(rows[4]),'alpha')
  const selected=indexChanges(work,rows.map(r=>r.id))
  assert.equal(selected.key(rows[3]),selected.key(rows[4]))
  assert.notEqual(selected.key(rows[0]),selected.key(rows[3]))
  saveItem(db,'b',{goal:null,changes:[refs[5],refs[1]]})
  const updated=workContext(db)
  assert.equal(updated.directions[0].goal,undefined)
  assert.equal(indexChanges(updated.work,[]).label(rows[1]),'beta')
})
