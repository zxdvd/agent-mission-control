// 清单、首页和已选评审共用本机的平台连接。只有明确跟进的评审需要后台读详情。
import {execFile} from 'node:child_process'
import {promisify} from 'node:util'
import {existsSync,readFileSync,writeFileSync,renameSync} from 'node:fs'
import {join} from 'node:path'
import {dataDir} from './workspace.ts'
import {changeId,type Fact,type Source} from './changes.ts'

const exec=promisify(execFile)
const limit={timeout:25000,maxBuffer:16*1024*1024}
type Platform='gitlab'|'gerrit'
type Config={url:string;user?:string;alias?:string;projects?:string}
type Settings=Partial<Record<Platform,Config>>
type Scope='open'|'merged'|'review'
type Candidate=Fact & {ready?:boolean}
const platforms=['gitlab','gerrit'] as const
const settingsFile=()=>join(process.env.PMC_DIR||dataDir,'sources.json')
export function sourceSettings(){
  const file=settingsFile()
  const saved:Settings=existsSync(file)?JSON.parse(readFileSync(file,'utf8')):{}
  const overrides:Settings={}
  for(const platform of platforms){
    const prefix='PMC_'+platform.toUpperCase()+'_'
    const url=process.env[prefix+'URL']
    if(url)overrides[platform]={url,user:process.env[prefix+'USER'],alias:process.env[prefix+'SSH_ALIAS'],projects:process.env[prefix+'PROJECTS']}
  }
  return {saved,overrides}
}
function sources():Settings{
  const {saved,overrides}=sourceSettings()
  return {...saved,...overrides}
}
export function saveSources(settings:Settings) {
  const clean:Settings={}
  for(const name of platforms){
    const input=settings[name]
    if(!input?.url?.trim())continue
    const url=new URL(input.url.trim())
    if(!/^https?:$/.test(url.protocol)||url.username||url.password||url.search||url.hash)
      throw Error('请填写不含账号或密钥的平台网址。')
    const alias=name==='gerrit'?input.alias?.trim():undefined
    if(name==='gerrit'&&(!alias||!/^[\w][\w.-]*$/.test(alias)))throw Error('请填写已配置的 Gerrit SSH 别名。')
    if(name==='gitlab'&&url.pathname!=='/')throw Error('GitLab 请填写站点根地址。')
    clean[name]={url:url.href.replace(/\/$/,''),user:input.user?.trim(),alias,projects:input.projects?.trim()}
  }
  const file=settingsFile()
  writeFileSync(file+'.tmp',JSON.stringify(clean,null,2))
  renameSync(file+'.tmp',file)
}
export const hasSources=()=>Object.values(sources()).some(c=>c.url)
const matches=(c:Config,r:Fact)=>!c.projects?.trim()||c.projects.split(',').some(p=>p.trim()===r.repo)
class SourceProblem extends Error {}
function repository(uri:string){
  return decodeURIComponent(new URL(uri).pathname.split('/-/merge_requests/')[0].replace(/^\/|\/$/g,''))
}
function gitlab(c:Config) {
  const base=new URL(c.url)
  async function api(path:string){
    // glab 按主机名选择账号，有端口时另外给出完整接口地址。
    const endpoint=base.protocol!=='https:'||base.port ? base.origin+'/api/v4/'+path : path
    try {
      const {stdout}=await exec('glab',['api','--hostname',base.hostname,'--method','GET','--',endpoint],limit)
      return JSON.parse(stdout)
    }catch(err){
      const e=err as {stderr?:string;stdout?:string;code?:string}
      if(e.code==='ENOENT')throw new SourceProblem('未找到 glab')
      const code=(e.stderr||e.stdout||'').match(/\b(401|403)\b/)?.[1]
      const step=path==='user'?'身份核验':path.startsWith('merge_requests?')?'读取清单':'读取详情'
      if(code)throw new SourceProblem(step+'返回 HTTP '+code+'，请核对 '+base.hostname+' 的 glab 登录与读取权限')
      throw new SourceProblem(step+'失败，请核对 glab 和平台连接')
    }
  }
  async function account(){
    const me=await api('user')
    if(!me.username||c.user&&![me.username,String(me.id)].includes(c.user))throw new SourceProblem('当前 glab 账号与来源配置不匹配')
    return me
  }
  function path(uri:string){
    const match=uri.match(/\/-\/merge_requests\/(\d+)$/)
    if(!match||new URL(uri).origin!==base.origin)throw Error('请核对 GitLab 原链接')
    return 'projects/'+encodeURIComponent(repository(uri))+'/merge_requests/'+match[1]
  }
  function fact(m:any):Candidate{
    if(new URL(m.web_url).origin!==base.origin||!m.iid)throw Error('无法确认 GitLab 来源')
    const revision=m.sha||m.diff_refs?.head_sha
    return {uri:m.web_url,title:m.title,repo:repository(m.web_url),branch:m.target_branch,revision,
      base:m.diff_refs?.base_sha,observed:m.updated_at,
      ci:revision&&revision===m.head_pipeline?.sha?m.head_pipeline.status:undefined,
      ready:m.detailed_merge_status?m.detailed_merge_status==='mergeable'&&!m.draft&&!m.has_conflicts:undefined,
      state:m.state==='opened'?m.draft?'draft':'open':m.state==='merged'||m.state==='closed'?m.state:'unknown'}
  }
  async function get(uri:string,baseline=false){
    const m=await api(path(uri))
    const row=fact(m)
    if(changeId(row.uri)!==changeId(uri)||!matches(c,row))throw Error('原评审与来源范围不匹配')
    if(baseline&&m.author?.username!==(await account()).username)throw Error('未确认是本人发起的评审')
    return {row,raw:m}
  }
  async function discussions(uri:string){
    const seen=new Set<string>(),rows:any[]=[]
    for(let page=1;;page++){
      const data=await api(path(uri)+'/discussions?per_page=100&page='+page)
      if(!Array.isArray(data))throw Error('讨论未读全')
      for(const d of data){
        if(!Array.isArray(d.notes)||!d.id||seen.has(d.id))throw Error('讨论未读全')
        seen.add(d.id)
        rows.push(...d.notes)
      }
      if(data.length<100)return rows
    }
  }
  async function collect(scope:Scope,add:(f:Candidate)=>void){
    const me=await account()
    if(scope==='review'&&!me.id)throw Error('账号未核实')
    const filter=scope==='review'?'state=opened&scope=all&reviewer_id='+me.id:scope==='merged'?
      'state=merged&scope=created_by_me&updated_after='+encodeURIComponent(new Date(Date.now()-30*86400000).toISOString()):
      'state=opened&scope=created_by_me'
    for(let page=1;;page++){
      const items=await api('merge_requests?'+filter+'&per_page=100&page='+page)
      if(!Array.isArray(items))throw Error('清单不可用')
      for(const m of items){
        if(scope!=='review'&&m.author?.username!==me.username)throw Error('作者不匹配')
        if(scope==='review'&&m.author?.username===me.username)continue
        add(fact(m))
      }
      if(items.length<100)break
    }
    return me.username
  }
  return {collect,get,discussions}
}

function gerrit(c:Config) {
  const base=c.url.replace(/\/$/,'')
  async function query(q:string,start=0,detail=false){
    if(!c.alias||!/^[\w][\w.-]*$/.test(c.alias))throw new SourceProblem('请配置 Gerrit SSH 别名')
    const flags=detail?' --comments --all-approvals':''
    const {stdout}=await exec('ssh',['-T','-o','BatchMode=yes','-o','ConnectTimeout=10','--',c.alias,
      "gerrit query --format=JSON --start "+start+" --current-patch-set --submit-records"+flags+" '"+q+" limit:100'"],limit)
      .catch(()=>{throw new SourceProblem('Gerrit 查询失败，请核对 SSH 别名和连接')})
    const rows=stdout.trim().split(/\r?\n/).map(line=>JSON.parse(line))
    const stats=rows.pop()
    if(stats?.type!=='stats'||stats.rowCount!==rows.length||(!rows.length&&stats.moreChanges))throw Error('分页不完整')
    return {rows,more:stats.moreChanges??!!rows.length}
  }
  function fact(r:any):Candidate{
    if(!Number.isSafeInteger(+r.number)||+r.number<=0||!r.project)throw Error('无效 CR')
    const uri=r.url&&new URL(r.url).origin===new URL(base).origin?r.url:base+'/c/'+r.project+'/+/'+r.number
    const votes=(r.currentPatchSet?.approvals||[]).filter((a:any)=>a.type==='Verified')
    return {uri,title:r.subject,repo:r.project,branch:r.branch,patchset:Number(r.currentPatchSet?.number)||undefined,
      revision:r.currentPatchSet?.revision,observed:r.lastUpdated?new Date(+r.lastUpdated*1000).toISOString():undefined,
      ci:votes.some((a:any)=>+a.value<0)?'failed':votes.some((a:any)=>+a.value>0)?'success':undefined,
      ready:r.submitRecords?.length&&r.mergeable!=null?r.mergeable&&!r.wip&&r.submitRecords.every((s:any)=>s.status==='OK'):undefined,
      state:r.status==='MERGED'?'merged':r.status==='ABANDONED'?'abandoned':r.wip||r.status==='DRAFT'?'draft':r.status==='NEW'?'open':'unknown'}
  }
  function verify(r:any){
    if(c.user&&![r.owner?.username,r.owner?.email,String(r.owner?._account_id)].includes(c.user))throw new SourceProblem('当前 SSH 账号与来源配置不匹配')
  }
  async function get(uri:string,_baseline=false,detail=false){
    const n=uri.match(/\/(?:\+|c)\/(\d+)(?:\/\d+)?\/?$/)?.[1]??uri.match(/\/(\d+)\/?$/)?.[1]
    if(!n||new URL(uri).origin!==new URL(base).origin)throw Error('请核对 Gerrit 原链接')
    const {rows}=await query('owner:self change:'+n,0,detail)
    if(rows.length!==1)throw Error('未找到对应的本人评审')
    verify(rows[0])
    const row=fact(rows[0])
    if(changeId(row.uri)!==changeId(uri)||!matches(c,row))throw Error('原评审与来源范围不匹配')
    return {row,raw:rows[0]}
  }
  async function collect(scope:Scope,add:(f:Candidate)=>void){
    const filter=scope==='review'?'reviewer:self -owner:self status:open':scope==='merged'?
      'owner:self status:merged -age:30d':'owner:self status:open'
    let start=0,user=''
    do{
      const {rows,more}=await query(filter,start)
      for(const r of rows){
        if(scope!=='review'){
          verify(r)
          user=r.owner?.username||r.owner?.email||user
        }
        add(fact(r))
      }
      if(!more)break
      start+=rows.length
    }while(true)
    return user||'SSH 当前账号'
  }
  return {collect,get}
}

export async function readReview(uri:string,baseline=false){
  const name=uri.includes('/-/merge_requests/')?'gitlab':'gerrit'
  const c=sources()[name]
  if(!c?.url)throw Error('请先在「我的变更」中设置对应平台')
  if(name==='gerrit')return {...await gerrit(c).get(uri,baseline,true),discussions:undefined}
  const provider=gitlab(c)
  return {...await provider.get(uri,baseline),discussions:()=>provider.discussions(uri)}
}
// 只读本机已有的引用，不 fetch 或切分支。用于发现 MR 合入之后的回退。
export async function checkTargets(rows:Fact[],dir=dataDir) {
  const file=join(dir,'repositories.json')
  if(!existsSync(file))return
  const repos=JSON.parse(readFileSync(file,'utf8'))
  const heads=new Map<string,string>()
  for(const r of rows){
    if(!r.branch)continue
    const path=repos[new URL(r.uri).origin+'/'+r.repo]
    if(typeof path!=='string'||!path)continue
    const key=JSON.stringify([path,r.branch])
    if(!heads.has(key)){
      const result=await exec('git',['-C',path,'rev-parse','--verify','--end-of-options','refs/remotes/origin/'+r.branch+'^{commit}'],limit)
        .catch(()=>exec('git',['-C',path,'rev-parse','--verify','--end-of-options','refs/heads/'+r.branch+'^{commit}'],limit))
        .catch(()=>null)
      heads.set(key,result?.stdout.trim()||'')
    }
    if(heads.get(key))r.tip=heads.get(key)
    else r.warning='无法核对本地目标引用'
  }
}

export async function inventory(previous:Fact[],scope:Scope='open'){
  const at=Date.now(),coverage:Source[]=[]
  const seen=new Map<string,Candidate>()
  const configured=sources()
  for(const name of platforms){
    const c=configured[name]
    if(!c?.url)continue
    const info:Source={name:(name==='gitlab'?'GitLab':'Gerrit')+(scope==='merged'?' 已合入':''),
      at,count:null,scope:scope==='merged'?'近 30 天更新的已合入项':scope==='review'?'指定我评审':'本人开放项 · 不限活动时间'}
    coverage.push(info)
    try{
      const provider=name==='gitlab'?gitlab(c):gerrit(c)
      const ids=new Set<string>()
      const account=await provider.collect(scope,f=>{
        const id=changeId(f.uri)
        if(ids.has(id))throw Error('分页出现重复')
        ids.add(id)
        if(!matches(c,f))return
        info.count=(info.count||0)+1
        seen.set(id,f)
      })
      info.count??=0
      info.scope+=' · '+account+(c.projects?' · 限定项目 '+c.projects:'')
      // 只按详情收口。设备或账号变化和清单缺项都不能证明已合入。
      if(scope==='open')for(const old of previous){
        const id=changeId(old.uri)
        if(ids.has(id)||!matches(c,old)||!['open','draft','unknown'].includes(old.state)||
          new URL(old.uri).origin!==new URL(c.url).origin||old.uri.includes('/-/merge_requests/')!==(name==='gitlab'))continue
        try{
          const {row}=await provider.get(old.uri,true)
          seen.set(id,row)
        }catch(e){info.warning=e instanceof SourceProblem?e.message:'部分旧项状态待核实'}
      }
    }catch(e){
      info.warning=e instanceof SourceProblem?e.message:'读取不完整，请核对账号、分页和 '+(name==='gitlab'?'glab':'SSH 别名')
    }
  }
  const rows=[...seen.values()]
  if(previous.length){
    const refs=previous.filter(r=>!seen.has(changeId(r.uri)))
    const local=refs.map(r=>({...r}))
    await checkTargets([...rows,...local])
    local.forEach((r,i)=>{if(r.tip!==refs[i].tip||r.warning!==refs[i].warning)rows.push(r)})
  }else if(scope!=='review')await checkTargets(rows)
  return {rows,coverage}
}
