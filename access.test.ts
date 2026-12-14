import test from 'node:test'
import {strict as assert} from 'node:assert'
import {spawn,execFile} from 'node:child_process'
import {promisify} from 'node:util'
import {once} from 'node:events'
import {mkdtempSync,readFileSync,rmSync,statSync,existsSync,writeFileSync} from 'node:fs'
import {join} from 'node:path'
import {tmpdir} from 'node:os'
import {createRequire} from 'node:module'

const WebSocket=createRequire(import.meta.url)('./vendor/ws.cjs')
const exec=promisify(execFile)
async function setup(t:test.TestContext,token?:string){
  const root=mkdtempSync(join(tmpdir(),'pmc-access-'))
  const env:NodeJS.ProcessEnv={PMC_DIR:root,CODEX_HOME:root,PATH:root,PORT:'0',PMC_HOST:'127.0.0.1',PMC_TOKEN:token}
  const server=spawn(process.execPath,['web.ts'],{env})
  t.after(()=>{server.kill();rmSync(root,{recursive:true,force:true})})
  const line=String((await once(server.stdout,'data'))[0]).trim()
  const base=line.split(' ').at(-1)!
  const cli=(envToken?:string,...args:string[])=>exec(process.execPath,['cli.ts',...args],
    {env:{...env,PMC_URL:base,PMC_TOKEN:envToken},timeout:10000})
  return {root,base,line,cli}
}

test('默认生成一份本机 Token，所有数据和写接口均需认证，公开页面不含 Token',async t=>{
  const {root,base,line,cli}=await setup(t)
  for(const path of ['/api','/api?queue=x','/history','/workspace','/changes','/reviews','/sources','/audit','/evidence']){
    const res=await fetch(base+path)
    assert.equal(res.status,401,path)
    assert.match((await res.json()).error,/Token/)
  }
  const file=join(root,'token')
  const token=readFileSync(file,'utf8').trim()
  assert.ok(token.length>=40)
  assert.equal(statSync(file).mode&0o077,0)
  assert.ok(!line.includes(token))
  for(const path of ['/','/app.js','/style.css']){
    const res=await fetch(base+path)
    assert.equal(res.status,200)
    assert.ok(!(await res.text()).includes(token))
  }
  const post=(value:string)=>fetch(base+'/workspace',{method:'POST',
    headers:{Authorization:'Bearer '+value,'content-type':'application/json'},body:JSON.stringify({action:'backup',request:'one'})})
  assert.equal((await post('invalid')).status,401)
  assert.equal((await fetch(base+'/workspace?token='+token)).status,401)
  assert.equal((await fetch(base+'/workspace',{headers:{Authorization:'Bearer '+token,Origin:'https://elsewhere.example'}})).status,403)
  assert.equal((await post(token)).status,200)
  assert.deepEqual(JSON.parse((await cli(undefined,'list')).stdout).devices,['server'])
})

test('环境变量覆盖文件，CLI 和设备握手使用同一 Token，认证失败不反复重连',async t=>{
  const token=crypto.randomUUID()
  const {root,base,line,cli}=await setup(t,token)
  assert.ok(!line.includes(token))
  assert.equal(existsSync(join(root,'token')),false)
  writeFileSync(join(root,'token'),'not-the-server-token')
  const denied=(e:any)=>e.code===1&&/Token/.test(e.stderr)&&!e.stderr.includes(token)
  await assert.rejects(cli(undefined,'list'),denied)
  await assert.rejects(cli('wrong','device','notebook'),denied)
  const ws=new WebSocket(base.replace('http:','ws:')+'/device?name=notebook')
  const [error]=await once(ws,'error')
  assert.match(error.message,/401/)
  assert.deepEqual(JSON.parse((await cli(token,'list')).stdout).devices,['server'])
})
