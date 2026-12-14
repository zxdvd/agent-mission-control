import {test} from 'node:test'
import {openChanges} from './changes.ts'
import {checkTargets} from './inventory.ts'
import assert from 'node:assert/strict'
import {mkdtempSync,writeFileSync,rmSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {execFileSync} from 'node:child_process'

test('按需查本人的全部开放变更，跨页补足窗口外记录，单个来源故障不把缺项误判成合入',t=>{
  const dir=mkdtempSync(join(tmpdir(),'pmc-inventory-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true}))
  const stub=(cmd:string,src:string)=>writeFileSync(join(dir,cmd),'#!'+process.execPath+'\nconst args=process.argv.slice(2);'+src,{mode:0o700})
  stub('pmc',`
    if(args[0]==='settings') console.log(JSON.stringify({active:{
      gitlab:{enabled:true,url:'https://lab.example',user:'me'},
      gerrit:{enabled:true,url:'https://review.example',ssh_alias:'review',user:'me'}}}))
    else if(args[0]==='delivery')console.log(JSON.stringify({coverage:{state:'confirmed'},items:[{
      id:'a',kind:'gitlab_mr',uri:'https://lab.example/club/app/-/merge_requests/1',
      title:'第一项',project:'club/app',snapshot:{revision:'v1'},delivery:{merge:'open',freshness:'fresh'}
    }]}))
    else process.exit(1)
  `)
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
      "import {inventory} from './inventory.ts'; console.log(JSON.stringify(await inventory([],true)))"],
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
