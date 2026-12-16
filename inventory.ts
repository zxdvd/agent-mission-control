// 清单、首页和已选评审共用本机的平台连接。只有明确跟进的评审需要后台读详情。
import {execFile} from 'node:child_process'
import {promisify} from 'node:util'
import {existsSync,readFileSync,writeFileSync,renameSync} from 'node:fs'
import {join} from 'node:path'
import {dataDir} from './workspace.ts'
import {changeId,olderFact,type Fact,type Source} from './changes.ts'

const exec=promisify(execFile)
const limit={timeout:25000,maxBuffer:16*1024*1024}
type Platform='gitlab'|'gerrit'
type Config={url:string;user?:string;alias?:string;projects?:string}
type Settings=Partial<Record<Platform,Config>>
type Scope='open'|'history'|'review'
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
export const connectedPlatforms=()=>Object.entries(sources()).filter(([,c])=>c.url).map(([name])=>name==='gitlab'?'GitLab':'Gerrit')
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
    if(!me.username)throw new SourceProblem('未读到 '+base.host+' 的 glab 用户名')
    if(c.user&&![me.username,String(me.id)].includes(c.user))
      throw new SourceProblem(base.host+' 当前 glab 账号 '+me.username+' 与来源配置不匹配。请在「设置来源」检查「核对账号」是否为用户名或用户 ID，并确认 glab 登录的是预期账号')
    return me
  }
  function path(uri:string){
    const match=uri.match(/\/-\/merge_requests\/(\d+)$/)
    if(!match||new URL(uri).origin!==base.origin)throw Error('请核对 GitLab 原链接')
    return 'projects/'+encodeURIComponent(repository(uri))+'/merge_requests/'+match[1]
  }
  function fact(m:any):Fact{
    if(new URL(m.web_url).origin!==base.origin||!m.iid)throw Error('无法确认 GitLab 来源')
    const revision=m.sha||m.diff_refs?.head_sha
    return {uri:m.web_url,title:m.title,author:m.author?.username,conflict:m.has_conflicts||m.detailed_merge_status==='conflict'?true:m.has_conflicts,repo:repository(m.web_url),branch:m.target_branch,revision,
      review:m.blocking_discussions_resolved===false?'有未解决讨论':m.detailed_merge_status==='not_approved'?'待批准':m.detailed_merge_status==='discussions_not_resolved'?'讨论未解决':undefined,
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
  async function collect(scope:Scope,add:(f:Fact)=>void){
    const me=await account()
    if(scope==='review'&&!me.id)throw Error('账号未核实')
    const filter=scope==='review'?'state=opened&scope=all&reviewer_id='+me.id:scope==='history'?
      'state=all&scope=created_by_me&updated_after='+encodeURIComponent(new Date(Date.now()-30*86400000).toISOString()):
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
  return {collect,get,discussions,api}
}

// 只读受托的这一次作业。分支最近一次成功或同名重跑都不能替它交回结果。
export async function readJob(uri:string){
  const c=sources().gitlab
  const url=new URL(uri)
  const match=url.pathname.match(/^\/(.+)\/-\/jobs\/(\d+)$/)
  if(!match||url.username||url.password||!c||url.origin!==new URL(c.url).origin)
    throw Error('需要已设置的 GitLab 作业原链接')
  const repo=decodeURIComponent(match[1])
  if(c.projects&&!c.projects.split(',').some(p=>p.trim()===repo))throw Error('作业不在已设置的仓库范围内')
  const row=await gitlab(c).api('projects/'+encodeURIComponent(repo)+'/jobs/'+match[2])
  if(String(row.id)!==match[2]||row.web_url!==url.origin+url.pathname||!row.status)
    throw Error('无法核实作业身份或状态')
  const state=String(row.status),revision=row.commit?.id||row.pipeline?.sha
  const finished=['success','failed','canceled','skipped','manual'].includes(state)
  if(!finished&&!['created','waiting_for_resource','preparing','pending','running','scheduled','canceling'].includes(state))
    throw Error('无法核实作业状态')
  return {state,revision,finished}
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
  function fact(r:any):Fact{
    if(!Number.isSafeInteger(+r.number)||+r.number<=0||!r.project)throw Error('无效 CR')
    const uri=r.url&&new URL(r.url).origin===new URL(base).origin?r.url:base+'/c/'+r.project+'/+/'+r.number
    const votes=(r.currentPatchSet?.approvals||[]).filter((a:any)=>a.type==='Verified')
    return {uri,title:r.subject,author:r.owner?.username||r.owner?.email,conflict:typeof r.mergeable==='boolean'?!r.mergeable:undefined,repo:r.project,branch:r.branch,patchset:Number(r.currentPatchSet?.number)||undefined,
      review:r.currentPatchSet?.approvals?.filter((a:any)=>a.type==='Code-Review').map((a:any)=>'CR '+a.value).join(' / ')||undefined,
      revision:r.currentPatchSet?.revision,observed:r.lastUpdated?new Date(+r.lastUpdated*1000).toISOString():undefined,
      ci:votes.some((a:any)=>+a.value<0)?'failed':votes.some((a:any)=>+a.value>0)?'success':undefined,
      ready:r.submitRecords?.length&&r.mergeable!=null?r.mergeable&&!r.wip&&r.submitRecords.every((s:any)=>s.status==='OK'):undefined,
      state:r.status==='MERGED'?'merged':r.status==='ABANDONED'?'abandoned':r.wip||r.status==='DRAFT'?'draft':r.status==='NEW'?'open':'unknown'}
  }
  function verify(r:any){
    if(c.user&&![r.owner?.username,r.owner?.email,String(r.owner?._account_id)].includes(c.user))throw new SourceProblem('当前 SSH 账号与来源配置不匹配')
  }
  async function get(uri:string,mine=true,detail=false){
    const n=uri.match(/\/(?:\+|c)\/(\d+)(?:\/\d+)?\/?$/)?.[1]??uri.match(/\/(\d+)\/?$/)?.[1]
    if(!n||new URL(uri).origin!==new URL(base).origin)throw Error('请核对 Gerrit 原链接')
    const {rows}=await query((mine?'owner:self ':'')+'change:'+n,0,detail)
    if(rows.length!==1)throw Error('未找到对应评审')
    if(mine) verify(rows[0])
    const row=fact(rows[0])
    if(changeId(row.uri)!==changeId(uri)||!matches(c,row))throw Error('原评审与来源范围不匹配')
    return {row,raw:rows[0]}
  }
  async function collect(scope:Scope,add:(f:Fact)=>void){
    const filter=scope==='review'?'reviewer:self -owner:self status:open':scope==='history'?
      'owner:self status:closed -age:30d':'owner:self status:open'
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
  if(name==='gerrit')return {...await gerrit(c).get(uri,true,true),discussions:undefined}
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
  const seen=new Map<string,Fact>()
  const configured=sources()
  for(const name of platforms){
    const c=configured[name]
    if(!c?.url)continue
    const info:Source={name:(name==='gitlab'?'GitLab':'Gerrit')+(scope==='history'?' 近期完结':''),
      at,count:null,scope:scope==='history'?'近 30 天更新的本人合入、关闭与撤回项':scope==='review'?'指定我评审':'本人开放项 · 不限活动时间'}
    coverage.push(info)
    try{
      const provider=name==='gitlab'?gitlab(c):gerrit(c)
      const ids=new Set<string>()
      const account=await provider.collect(scope,f=>{
        if(scope==='history'&&!['merged','closed','abandoned'].includes(f.state))return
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
          // 补入的配套项可能来自其他账号。仍按原链接核对，不计入本人的开放数。
          const {row}=await provider.get(old.uri,!old.author||old.author===account)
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

// 集中整理才补齐近期完结的变更。首页和已选评审不做这次查询。
export async function collectChanges(previous:Fact[]){
  const [open,history]=await Promise.all([inventory(previous),inventory([],'history')])
  const all=new Map(open.rows.map(r=>[changeId(r.uri),r]))
  for(const row of history.rows){
    const key=changeId(row.uri),prior=all.get(key)
    if(!prior||!olderFact(prior,row))all.set(key,row)
  }
  return {rows:[...all.values()],coverage:[...open.coverage,...history.coverage]}
}

export async function lookupChange(raw:string){
  const url=new URL(raw.trim())
  if(url.username||url.password)throw Error('请提供不含账号凭据的原链接。')
  const uri=(url.origin+(url.hash.startsWith('#/c/')?url.hash.slice(1):url.pathname)).replace(/\/$/,'')
  const config=sources()
  const name=uri.includes('/-/merge_requests/')?'gitlab':'gerrit'
  const source=config[name]
  if(!source||url.origin!==new URL(source.url).origin)throw Error('请先设置原链接对应的平台。')
  const {row}=await (name==='gitlab'?gitlab(source):gerrit(source)).get(uri,false)
  await checkTargets([row])
  return row
}
