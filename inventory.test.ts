import {test} from 'node:test'
import {openChanges} from './changes.ts'
import {checkTargets} from './inventory.ts'
import assert from 'node:assert/strict'
import {mkdtempSync,writeFileSync,rmSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {execFileSync} from 'node:child_process'

test('按需查本人的全部开放变更，完整翻页，单个来源故障不把缺项误判成合入',t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-inventory-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const stub=(cmd:string,src:string)=>writeFileSync(join(dir,cmd),'#!'+process.execPath+'\nconst args=process.argv.slice(2);'+src,{mode:0o700})
  writeFileSync(join(dir,'sources.json'),JSON.stringify({
    gitlab:{url:'https://lab.example',user:'me'},gerrit:{url:'https://review.example',alias:'review',user:'me'}
  }))
  stub('glab',`
    const target=args.at(-1)
    if(target==='user')console.log(JSON.stringify({username:'me'}))
    else if(target.includes('scope=created_by_me')&&!target.includes('updated_after')){
      const count=target.includes('&page=1')?100:1
      console.log(JSON.stringify(Array.from({length:count},(_,i)=>{
        const iid=count===1?101:i+1
        return {iid,title:'展项'+iid,web_url:'https://lab.example/club/app/-/merge_requests/'+iid,
          target_branch:'main',state:'opened',sha:'v'+iid,author:{username:'me'}}
      })))
    }else process.exit(1)
  `)
  stub('ssh',`
    if(process.env.FAIL||!args.at(-1).includes('owner:self')||!args.at(-1).includes('status:open'))process.exit(1)
    console.log(JSON.stringify({number:'1',url:'https://review.example/c/backend/+/1',project:'backend',subject:'旧项',
      branch:'develop',owner:{username:'me'},status:'NEW',currentPatchSet:{number:'2',revision:'abcd'}}))
    console.log(JSON.stringify({type:'stats',moreChanges:false,rowCount:1}))
  `)
  function read(fail:string) {
    return JSON.parse(execFileSync(process.execPath,['--input-type=module','-e',
      "import {inventory} from './inventory.ts'; console.log(JSON.stringify(await inventory([])))"],
      {env:{PATH:dir,PMC_DIR:dir,FAIL:fail},encoding:'utf8'}))
  }
  const ok=read('')
  assert.equal(ok.rows.length,102)
  assert.equal(ok.rows.find((r:any)=>r.uri.endsWith('/101')).branch,'main')
  assert.equal(ok.rows.find((r:any)=>r.repo==='backend').patchset,2)
  const partial=read('yes')
  assert.equal(partial.rows.length,101)
  assert.ok(partial.coverage.some((s:any)=>s.name.includes('Gerrit')&&s.warning))
})

test('目标分支包含合入提交，回退后仍要撤下旧结论，另一分支不受影响',async t=>{
  const root=mkdtempSync(join(tmpdir(),'pmc-revert-'))
  t.after(()=>rmSync(root,{recursive:true,force:true}))
  const git=(...args:string[])=>execFileSync('git',['-C',root,'-c','user.name=Example','-c','user.email=test@example.org',
    '-c','commit.gpgsign=false',...args],{encoding:'utf8'}).trim()
  git('init','-q','-b','stable')
  const snapshot=(value:string)=>{
    writeFileSync(join(root,'entry.txt'),value)
    git('add','entry.txt')
    git('commit','-qm',value)
    return git('rev-parse','HEAD')
  }
  snapshot('original')
  git('switch','-qc','develop')
  const merged=snapshot('new')
  writeFileSync(join(root,'repositories.json'),JSON.stringify({'https://example.org/show':root}))
  const store=openChanges(root)
  const rows=['develop','stable'].map((branch,i)=>({branch,state:'open',title:'名单',repo:'show',
    uri:'https://example.org/show/-/merge_requests/'+(i+1)}))
  await checkTargets(rows,root)
  store.ingest(rows,'导入')
  const items=store.view().items
  store.expect(store.prepare(items.map(r=>r.id)),'owner','t1')
  store.receive('owner','t1',items.map((r,i)=>'【盘点】'+JSON.stringify({
    id:r.id,group:'登记',question:'已经切换吗',answer:i?'旧版':'已覆盖',targetRevision:r.tip,
    evidence:'读取实际入口',next:'留意回退',revisit:'分支变动',
    links:i?[]:[{uri:'https://example.org/show/-/merge_requests/3',kind:'已替代',why:'新入口已生效'}]
  })).join('\n'))
  assert.equal(items[0].assessment?.targetRevision,merged)
  git('revert','--no-edit',merged)
  git('merge-base','--is-ancestor',merged,'HEAD')
  await checkTargets(rows,root)
  store.ingest(rows,'复查')
  const after=openChanges(root).view().items
  assert.equal(after[0].tip,git('rev-parse','HEAD'))
  assert.ok(after[0].stale)
  assert.ok(!after[1].stale)
})

test('从独立目录读取平台。身份失败标成未知，另一来源照常读取，全程不泄露设置或错误原文',t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-offline-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const stub=(cmd:string,src:string)=>writeFileSync(join(dir,cmd),'#!'+process.execPath+'\nconst args=process.argv.slice(2);'+src,{mode:0o700})
  writeFileSync(join(dir,'sources.json'),JSON.stringify({
    gitlab:{url:'https://lab.example:8443',user:'me'},
    gerrit:{url:'https://review.example',alias:'review',user:'me',projects:'docs'}
  }))
  stub('glab',String.raw`
    if(args[args.indexOf('--hostname')+1]!=='lab.example'||!args.at(-1).startsWith('https://lab.example:8443/api/v4/'))process.exit(2)
    if(process.env.AUTH==='no'){console.error('glab: 401 Unauthorized (HTTP 401) never-forward-me');process.exit(1)}
    if(args.at(-1).endsWith('/user'))console.log(JSON.stringify({username:process.env.ACCOUNT||'me',id:91}))
    else console.log('[]')
  `)
  stub('ssh',String.raw`
    if(!args.includes('review')||!args.at(-1).includes('owner:self'))process.exit(2)
    for(const [i,project] of ['docs','private'].entries())console.log(JSON.stringify({number:i+1,project,subject:'半年以前的变更',
      branch:'main',owner:{username:'me'},status:'NEW',currentPatchSet:{number:2,revision:'abc1234'}}))
    console.log(JSON.stringify({type:'stats',moreChanges:false,rowCount:2}))
  `)
  function read(extra:Record<string,string>) {
    const raw=execFileSync(process.execPath,['--input-type=module','-e',
      "import {inventory} from './inventory.ts';console.log(JSON.stringify(await inventory([])))"],
      {env:{PATH:dir,HOME:dir,PMC_DIR:dir,...extra},encoding:'utf8'})
    assert.doesNotMatch(raw,/never-forward-me/)
    return JSON.parse(raw)
  }
  const result=read({AUTH:'no'})
  assert.equal(result.rows.length,1)
  assert.equal(result.rows[0].repo,'docs')
  const [gitlab,gerrit]=result.coverage
  assert.equal(gitlab.count,null)
  assert.match(gitlab.warning,/身份.*401/)
  assert.equal(gerrit.count,1)
  assert.match(gerrit.scope,/限定项目 docs/)
  const mismatch=read({ACCOUNT:'another'})
  assert.equal(mismatch.coverage[0].count,null)
  assert.match(mismatch.coverage[0].warning,/lab\.example.*another.*核对账号/)
  assert.doesNotMatch(mismatch.coverage[0].warning,/401/)
  assert.equal(mismatch.coverage[1].count,1)
  const empty=read({})
  assert.equal(empty.coverage[0].count,0)
  assert.ok(!empty.coverage[0].warning)
  writeFileSync(join(dir,'sources.json'),'{}')
  assert.deepEqual(read({}),{coverage:[],rows:[]})
})

test('集中整理同时查开放、合入和撤回，按原链接可以补入同事的配套项，不登记跟进',t=>{
  const dir=mkdtempSync(join(tmpdir(),'review-batch-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  writeFileSync(join(dir,'glab'),'#!'+process.execPath+'\n'+`
    const target=process.argv.at(-1)
    const row=(iid,state,user='me')=>({iid,web_url:'https://lab.example/team/export/-/merge_requests/'+iid,title:'导出'+iid,
      author:{username:user},state,sha:'abc1234',target_branch:'develop',has_conflicts:iid===1})
    if(target==='user')console.log(JSON.stringify({id:1,username:'me'}))
    else if(target.includes('updated_after='))console.log(JSON.stringify([row(1,'opened'),row(2,'merged'),row(3,'closed')]))
    else if(target.includes('scope=created_by_me'))console.log(JSON.stringify([row(1,'opened')]))
    else if(target==='projects/team%2Fexport/merge_requests/8')console.log(JSON.stringify(row(8,'closed','peer')))
    else process.exit(1)
  `,{mode:0o700})
  const result=JSON.parse(execFileSync(process.execPath,['--input-type=module','-e',`
    import {collectChanges,lookupChange} from './inventory.ts'
    const batch=await collectChanges([])
    const linked=await lookupChange('https://lab.example/team/export/-/merge_requests/8?tab=changes')
    const refreshed=await collectChanges([{...linked,state:'open'}])
    console.log(JSON.stringify({batch,linked,refreshed}))
  `],{encoding:'utf8',env:{PATH:dir,PMC_DIR:dir,PMC_GITLAB_URL:'https://lab.example'}}))
  assert.deepEqual(result.batch.rows.map((r:any)=>r.state),['open','merged','closed'])
  assert.equal(result.batch.rows[0].conflict,true)
  assert.deepEqual(result.batch.coverage.map((r:any)=>r.count),[1,2])
  assert.equal(result.linked.author,'peer')
  assert.equal(result.linked.state,'closed')
  assert.equal(result.refreshed.coverage[0].count,1)
  assert.ok(!result.refreshed.coverage[0].warning)
  assert.equal(result.refreshed.rows.find((r:any)=>r.author==='peer')?.state,'closed')
})
