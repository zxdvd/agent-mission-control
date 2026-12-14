import {test} from 'node:test'
import assert from 'node:assert/strict'
import {mkdtempSync,rmSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {openChanges,reviewHistory} from './changes.ts'

const sample=(n:number, repo='hall', branch='develop')=>({
  uri:'https://git.example.org/'+repo+'/-/merge_requests/'+n,title:'报名表 '+n,
  repo,branch,revision:'version'+n,state:'open',ci:'passed'
})
function setup(t:import('node:test').TestContext) {
  const root=mkdtempSync(join(tmpdir(),'pmc-changes-'))
  t.after(()=>rmSync(root,{recursive:true,force:true}))
  return {root,store:openChanges(root)}
}

test('首条可见末尾的配套项。同版重跑不扰动，合入只撤下受影响的建议，保留决定和位置', t=>{
  const {root,store}=setup(t)
  const entries=[sample(1),sample(1,'other'),sample(2,'hall','main'),sample(3)]
  store.ingest(entries,'导入')
  const [first,other,main,last]=store.view().items
  assert.equal(store.view().items.length,4)
  const review=store.prepare([first.id,other.id,main.id])
  assert.ok(review.text.includes(last.uri))
  store.expect(review,'owner','round')
  const result=[first,other,main].map((r,i)=>'【盘点】'+JSON.stringify({
    id:r.id,group:'名册',question:'能否只导出选中行？',answer:'仍需修复',next:'核对空选',
    evidence:'试验记录 https://example.org/evidence',revisit:'导出入口变动',
    links:i?[]:[{id:last.id,kind:'可能被替代',why:'新入口也做筛选'}]
  })).join('\n')
  store.receive('owner','round',result)
  store.edit({action:'mark',id:first.id,choice:'保留现状',note:'本场不启用'})
  store.edit({action:'position',id:first.id})
  store.ingest([{...entries[3],observed:'2026-12-14T11:00:00Z'}],'导入')
  assert.ok(!store.view().items.find(x=>x.id===first.id)?.stale)
  store.ingest([{...entries[3],state:'merged'}],'导入')
  const again=openChanges(root).view()
  assert.equal(again.position,first.id)
  assert.deepEqual(again.items.filter(x=>x.stale).map(x=>x.id),[first.id])
  const original=again.items.find(x=>x.id===first.id)!
  assert.equal(original.mark?.note,'本场不启用')
  assert.equal(original.assessment?.links[0].why,'新入口也做筛选')
  assert.equal(again.items.find(x=>x.id===other.id)?.assessment?.answer,'仍需修复')
})

test('原会话独立核对。新入口可能覆盖旧方案，撤销和晚到的旧答复不会恢复过期结论', t=>{
  const {store}=setup(t)
  const patch=sample(21),newer={...sample(46),state:'merged',tip:'a123456d'}
  store.ingest([{...patch,tip:newer.tip},newer],'导入')
  const [a,b]=store.view().items
  const answer='【盘点】'+JSON.stringify({id:a.id,group:'导出',question:'筛选生效吗',answer:'已覆盖',
    next:'略过',revisit:'切换入口',targetRevision:newer.tip,evidence:'3、0、20 人通过',links:[{id:b.id,kind:'已替代',why:'新路径正确筛选'}]})
  store.expect(store.prepare([a.id]),'original','r1')
  store.receive('other','r1',answer)
  assert.equal(store.view().jobs.length,1)
  store.receive('original','r1',answer)
  assert.equal(a.assessment?.answer,'已覆盖')
  store.expect(store.prepare([a.id]),'original','r2')
  store.ingest([{...newer,tip:'fff323bc'}],'导入')
  store.receive('original','r2',answer)
  assert.ok(a.stale)
  assert.equal(a.assessment?.turn,'r1')
  assert.match(store.view().notice!,/变化/)
  store.ingest([sample(70)],'导入')
  assert.ok(a.stale)
})

test('复用多项目发布依据。只要批内状态改变，验收结论就需要重查',t=>{
  const {store}=setup(t)
  const rows=[sample(1),sample(1,'another','main')]
  store.ingest(rows,'导入')
  const ids=store.view().items.map(row=>row.id)
  for(const id of ids)store.edit({id,action:'batch'})
  store.edit({action:'scope',note:'线上 4.2 到 4.3'})
  const review=store.prepare([],true)
  assert.ok(review.text.includes('线上 4.2 到 4.3'))
  store.expect(review,'one','batch')
  const reply=ids.map(id=>'【盘点】'+JSON.stringify({id,group:'联合导出',question:'兼容吗',answer:'已核',
    evidence:'两版定向回归',next:'检查灰度',revisit:'版本改变',links:[]})).join('\n')
  store.receive('one','batch',reply+'\n【发布复核】待核实操作参数')
  assert.equal(store.view().report?.text,'待核实操作参数')
  store.ingest([{...rows[1],revision:'updated'}],'导入')
  assert.ok(store.view().report?.stale)
  assert.equal(store.view().items.length,2)
  assert.throws(()=>store.ingest([sample(5),{...sample(6),uri:'javascript:void(0)'}],'导入'))
  assert.equal(store.view().items.length,2)
})

test('只在已有跟进的那次评审中带回同一负责人的关联判断，过期事件不能复活结论',t=>{
  const {store,root}=setup(t)
  const rows=[sample(1),sample(2),sample(1,'other')]
  store.ingest(rows,'导入')
  const [first,last,other]=store.view().items
  const answer=(id:string,next:string)=>'【盘点】'+JSON.stringify({
    id,group:'补录',question:'补录未入库？',answer:'仍有缺口',evidence:'回放',next,revisit:'换版',
    links:[{id:last.id,kind:'依赖或配套',why:'写入依赖校验'}]})
  store.expect(store.prepare([first.id]),'one','r1')
  store.receive('one','r1',answer(first.id,'核对接口'))
  store.expect(store.prepare([other.id]),'two','r2')
  store.receive('two','r2',answer(other.id,'核对接口'))
  store.observe({...rows[1],state:'merged'})
  assert.ok(first.stale && other.stale)
  assert.equal(store.accompany('three','[PMC-review-3]',[last.uri]),'')
  const marker='[PMC-review-1]',text=store.accompany('one',marker,[last.uri])
  assert.ok(text.includes(first.id)&&!text.includes(other.id))
  const again=openChanges(root)
  again.receive('one',marker,answer(first.id,'核对上线版本'),'r3')
  assert.equal(again.view().items[0].assessment?.turn,'r3')
  assert.equal(again.view().items[0].stale,undefined)
  assert.ok(again.view().items[2].stale)
  again.observe(sample(17))
  assert.equal(again.view().items.length,3)
})

test('关联只记录在末项时也要撤下首条旧建议，发布核对能沿用原始证据且不移走原项目',t=>{
  const {store}=setup(t)
  const rows=[sample(4),sample(9,'other')]
  store.ingest(rows,'导入')
  const [a,b]=store.view().items
  const ids=[a.id,b.id]
  const pair=ids.map((id,i)=>'【盘点】'+JSON.stringify({id,group:'签到',question:'可以分开发吗',answer:'分期生效',
    evidence:'回放 https://example.org/old-test',next:'确认部署次序',revisit:'协议改变',
    links:i?[{id:a.id,kind:'依赖或配套',why:'服务端必须先发'}]:[]})).join('\n')
  store.expect(store.prepare(ids),'project','base')
  store.receive('project','base',pair)
  ids.forEach(id=>store.edit({action:'batch',id}))
  const draft=store.prepare([],true)
  assert.match(draft.text,/old-test/)
  store.expect(draft,'release','release-1')
  store.receive('release','release-1',pair+'\n【发布复核】先服务端')
  assert.deepEqual(a.owners,['project','release'])
  store.ingest([{...rows[1],revision:'v2'}],'导入')
  assert.ok(a.stale && b.stale)
  assert.ok(store.view().report?.stale)
  assert.match(store.accompany('project','[PMC-review-abc]',[b.uri]),new RegExp(a.id))
})

test('分支未核实不能宣布已替代；同一 Gerrit 变更用不同原链接只记一次',t=>{
  const {store}=setup(t)
  const old={...sample(5),branch:'',uri:'https://review.example.org/c/team/tool/+/42'}
  store.ingest([old,sample(2)],'导入')
  store.ingest([{...old,uri:'https://review.example.org/42'}],'第二次')
  store.ingest([{...old,uri:'https://review.example.org/#/c/42/2'}],'第三次')
  assert.equal(store.view().items.length,2)
  const [a,b]=store.view().items
  store.expect(store.prepare([a.id]),'one','r1')
  store.receive('one','r1','【盘点】'+JSON.stringify({id:a.id,group:'介绍',question:'有重复吗',answer:'重复',
    evidence:'标题一样',next:'跳过',revisit:'入口改变',links:[{id:b.id,kind:'已替代',why:'相似'}]}))
  assert.ok(!a.assessment)
  assert.match(store.view().notice!,/已替代缺少/)
})

test('同版流水线重跑后仍通过不会重新提问。新结论在复核后仍可单独看到，不替用户表态',t=>{
  const {store,root}=setup(t)
  const r=sample(31)
  store.ingest([r],'导入')
  const [item]=store.view().items
  const check=(result:string,turn:string)=>{
    store.expect(store.prepare([item.id]),'author',turn)
    store.receive('author',turn,'【盘点】'+JSON.stringify({id:item.id,group:'名单',question:'要额外补丁吗',
      answer:result,next:'发布前回放',evidence:'报告',revisit:'入口改变',links:[]}))
  }
  check('先补丁','first')
  store.ingest([{...r,ci:'running'}],'复查')
  store.ingest([{...r,ci:'success'}],'复查')
  assert.equal(item.stale,undefined)
  store.ingest([{...r,ci:'failed'}],'复查')
  assert.ok(item.stale)
  check('先修复验证','recheck')
  assert.equal(item.stale,undefined)
  assert.ok(openChanges(root).view().items[0].changed)
  store.edit({action:'position',id:item.id})
  assert.ok(item.changed)
  store.edit({action:'ack',id:item.id})
  assert.ok(!item.changed&&!item.mark)
})

test('先核前半批，末项后来才查出配套关系，首页原建议必须重看',t=>{
  const {store}=setup(t)
  store.ingest([sample(5),sample(6,'external')],'导入')
  const [first,last]=store.view().items
  for(const item of [first,last]){
    store.expect(store.prepare([item.id]),'one',item.id)
    store.receive('one',item.id,'【盘点】'+JSON.stringify({
      id:item.id,group:'导出',question:'可单独发布吗',answer:'按原计划',next:'列入发布',revisit:'变更顺序',
      evidence:'接口回放',links:item===first?[]:[{id:first.id,kind:'可能冲突',why:'双方同时写入同一字段'}]}))
  }
  assert.match(first.stale!,/关联/)
  assert.ok(!last.stale)
})

test('平台查询失败不刷新旧项时间，也不把历史判断当成本次核实',t=>{
  const {store}=setup(t)
  const original=sample(7)
  store.ingest([original],'平台开放项')
  const r=store.view().items[0]
  const checked=r.checked
  store.ingest([],'补查',[
    {name:'GitLab',scope:'本人开放项',at:Date.now(),count:null,warning:'身份核验返回 401'},
    {name:'Gerrit',scope:'本人开放项',at:Date.now(),count:1}])
  assert.equal(r.checked,checked)
  assert.equal(r.state,'open')
  const prompt=store.prepare([r.id]).text
  assert.match(prompt,/身份核验返回 401/)
  assert.ok(prompt.includes(String(checked)))
})

test('核实旧项时找回跨会话的调用方与范围，按评审原链接定位，同号、旧请求和盘点回声不算依据',async t=>{
  const {store}=setup(t)
  store.ingest([sample(4),sample(4,'other'),{...sample(40),uri:'https://review.example.org/c/shared/+/25'}],'导入')
  const [action,other,caller]=store.view().items
  const document={id:'recent',name:'接待安排',past:['old']}
  const archive=await reviewHistory([action.id,caller.id],[document,{id:'missing',name:'不可读'}],async source=>{
    if(source==='missing')throw Error('不可用')
    const row=(turn:string,text:string,kind='回复')=>({turn,text,kind,time:'2026-12-10T00:00:00Z'})
    return {history:source==='old'?[
      row('start','明天请帮忙查 '+action.uri,'委托'),
      row('evidence','[邀请页]('+action.uri+'?tab=changes) 只定义了入口。调用方 https://review.example.org/25，旧名单仍有效。'),
      row('other','无关仓库 '+other.uri),
      row('duplicate','【盘点】'+JSON.stringify({evidence:action.uri,answer:'不应回传'}))
    ]:[row('end','仅按标题提到 !4，不能算作证明'),
      {...row('new','这版仍缺撤回后的提示。'),request:'不要转发这句话 '+action.uri}]}
  })
  assert.deepEqual(archive.missing,['不可读'])
  assert.equal(archive.matches.length,2)
  assert.ok(archive.matches.some(m=>m.inRequest&&m.turn==='new'))
  assert.deepEqual(archive.matches.find(m=>m.source==='old')?.ids,[action.id,caller.id])
  const prompt=store.prepare([action.id,caller.id],false,archive).text
  assert.match(prompt,/调用方.*旧名单仍有效/)
  assert.match(prompt,/这版仍缺撤回后的提示/)
  assert.doesNotMatch(prompt,/无关仓库|不应回传|明天请帮忙查|不要转发这句话/)
  assert.deepEqual(store.view().jobs,[])
})

test('同一长回复里相隔很远的评审各自带回链接附近的依据',async t=>{
  const {store}=setup(t)
  store.ingest([sample(1),sample(2)],'导入')
  const [first,last]=store.view().items
  const {matches}=await reviewHistory([first.id,last.id],[{id:'owner',name:'报名'}],async()=>({history:[
    {kind:'回复',turn:'read',time:'2026-10-01',text:'仅改入口 '+first.uri+'。\n'+'无关说明。'.repeat(180)+'名单撤回仍要提示 '+last.uri}
  ]}))
  const hit=matches.find(m=>m.ids.includes(last.id))!
  assert.match(hit.excerpt,/名单撤回仍要提示/)
  assert.doesNotMatch(hit.excerpt,/仅改入口/)
  assert.equal(matches.filter(m=>m.ids.includes(first.id)).length,1)
})

test('接力关系穿过中间项，仍独立有效的项留在原处，发布判断和旧回复同时失效',t=>{
  const {store}=setup(t)
  const rows=['web','service','data','unrelated'].map((r,i)=>sample(i+1,r))
  store.ingest(rows,'导入')
  const [a,b,c,d]=store.view().items
  const answer=(id:string,peer:string,kind='依赖或配套')=>'【盘点】'+JSON.stringify({id,group:'名单',
    question:'能否单独发版',answer:'依赖已核实',evidence:'核对响应',next:'按顺序更新',revisit:'接口变化',
    links:[{id:peer,kind,why:'检查实际字段'}]})
  store.expect(store.prepare([a.id,b.id,d.id]),'owner','one')
  store.receive('owner','one',[answer(a.id,b.id),answer(b.id,c.id),answer(d.id,c.id,'仍独立有效')].join('\n'))
  store.edit({action:'batch',id:a.id})
  store.expect(store.prepare([],true),'owner','release')
  store.receive('owner','release',answer(a.id,b.id)+'\n【发布复核】依赖已核对')
  store.expect(store.prepare([a.id]),'owner','old')
  store.ingest([{...rows[2],state:'merged'}],'读取')
  assert.ok(a.stale && b.stale)
  assert.ok(store.view().report?.stale)
  assert.ok(!d.stale)
  store.receive('owner','old',answer(a.id,b.id))
  assert.ok(a.stale)
  const follow=store.accompany('owner','[PMC-review-9]',[c.uri])
  assert.ok(follow.includes(a.id)&&follow.includes(b.id)&&!follow.includes(d.id))
})

test('开发分支合入不能自动折叠正式分支，部分替代和未核实项要保留',t=>{
  const {store}=setup(t)
  store.ingest([sample(61,'hall','stable'),{...sample(62),state:'merged'}],'导入')
  const [first,last]=store.view().items
  store.expect(store.prepare([first.id]),'owner','wrong')
  store.receive('owner','wrong','【盘点】'+JSON.stringify({id:first.id,group:'名单',question:'已解决？',answer:'解决',
    evidence:'只在开发分支验过',targetRevision:'1234567',next:'跳过',revisit:'回退',links:[{id:last.id,kind:'已替代',why:'已合入'}]}))
  assert.ok(!first.assessment)
  assert.match(store.view().notice!,/目标|分支/)
})

test('单独复核末项发现新配套，跨仓首项和发布依据同步撤下，确认独立的一项不受影响',t=>{
  const {store}=setup(t)
  store.ingest(['ui','api','base','misc'].map((repo,i)=>sample(i+1,repo)),'导入')
  const [a,b,c,d]=store.view().items
  const line=(id:string,peer?:string,kind='依赖或配套')=>'【盘点】'+JSON.stringify({
    id,group:'导出',question:'能否单独启用',answer:'按证据核实',evidence:'接口样本',next:'核对环境',revisit:'字段变化',
    links:peer?[{id:peer,kind,why:'读取同一字段'}]:[]})
  store.expect(store.prepare([a.id,b.id,c.id,d.id]),'owner','init')
  store.receive('owner','init',[line(a.id,b.id),line(b.id),line(c.id),line(d.id,b.id,'仍独立有效')].join('\n'))
  store.edit({action:'batch',id:a.id})
  store.expect(store.prepare([],true),'owner','release')
  store.receive('owner','release',line(a.id,b.id)+'\n【发布复核】已核对')
  store.expect(store.prepare([c.id]),'owner','new')
  store.receive('owner','new',line(c.id,b.id))
  assert.ok(a.stale && b.stale && store.view().report?.stale)
  assert.ok(!c.stale && !d.stale)
})
