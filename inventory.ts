// 平时用 V3 的窗口。集中盘点才按本机配置查询本人账号，不改变原有的订阅和同步范围。
import {execFile} from 'node:child_process'
import {promisify} from 'node:util'
import {existsSync,readFileSync} from 'node:fs'
import {join} from 'node:path'
import {dataDir} from './workspace.ts'
import {ledgerAvailable,pmc} from './ledger.ts'
import {delivery} from './review-source.ts'
import {changeId,type Fact,type Source} from './changes.ts'

const exec=promisify(execFile)
const limit={timeout:25000,maxBuffer:16*1024*1024}
type Config={enabled?:boolean;url:string;user?:string;ssh_alias?:string;projects?:string}
function config(name:'gitlab'|'gerrit',saved?:Config):Config {
  const prefix='PMC_'+name.toUpperCase()+'_'
  const url=process.env[prefix+'URL']
  return url?{enabled:true,url,user:process.env[prefix+'USER'],ssh_alias:process.env[prefix+'SSH_ALIAS'],
    projects:process.env[prefix+'PROJECTS']}:saved||{url:''}
}
function matches(c:Config,r:Fact){
  return !c.projects?.trim() || c.projects.split(',').some(p=>p.trim()===r.repo)
}
function branchName(uri:string) {
  return decodeURIComponent(new URL(uri).pathname.split('/-/merge_requests/')[0].replace(/^\/|\/$/g,''))
}
function gitlab(c:Config) {
  const host=new URL(c.url).host
  async function api(path:string) {
    const {stdout}=await exec('glab',['api','--hostname',host,'--method','GET','--',path],limit)
    return JSON.parse(stdout)
  }
  function fact(m:any):Fact {
    if(new URL(m.web_url).host!==host || !m.iid) throw Error('无法确认 GitLab 来源')
    const revision=m.sha||m.diff_refs?.head_sha
    return {uri:m.web_url,title:m.title,repo:branchName(m.web_url),branch:m.target_branch,revision,
      base:m.diff_refs?.base_sha,observed:m.updated_at,
      ci:revision&&revision===m.head_pipeline?.sha?m.head_pipeline.status:undefined,
      state:m.state==='opened'?m.draft?'draft':'open':m.state==='merged'||m.state==='closed'?m.state:'unknown'}
  }
  return {
    async collect(add:(f:Fact)=>void){
      const me=await api('user')
      if(!me.username || c.user && ![me.username,String(me.id)].includes(c.user))throw Error('账号未核实')
      for(let page=1;;page++){
        const items=await api('merge_requests?state=opened&scope=created_by_me&per_page=100&page='+page)
        if(!Array.isArray(items))throw Error('开放清单不可用')
        for(const m of items){
          if(m.author?.username && m.author.username!==me.username)throw Error('作者不匹配')
          add(fact(m))
        }
        if(items.length<100)break
      }
      return me.username
    },
    async detail(old:Fact){
      const match=old.uri.match(/\/-\/merge_requests\/(\d+)$/)
      if(!match)throw Error('缺少原编号')
      return fact(await api('projects/'+encodeURIComponent(branchName(old.uri))+'/merge_requests/'+match[1]))
    }
  }
}
function gerrit(c:Config) {
  const base=c.url.replace(/\/$/,'')
  async function query(q:string,start=0){
    if(!c.ssh_alias||!/^[\w][\w.-]*$/.test(c.ssh_alias))throw Error('缺少可用的 SSH 别名')
    const {stdout}=await exec('ssh',['-T','-o','BatchMode=yes','-o','ConnectTimeout=10','--',c.ssh_alias,
      "gerrit query --format=JSON --start "+start+" --current-patch-set '"+q+" limit:100'"],limit)
    const rows=stdout.trim().split(/\r?\n/).map(line=>JSON.parse(line))
    const stats=rows.pop()
    if(stats?.type!=='stats'||stats.rowCount!==rows.length||(!rows.length&&stats.moreChanges))throw Error('分页不完整')
    return {rows,more:stats.moreChanges??!!rows.length}
  }
  function fact(r:any):Fact{
    if(!Number.isSafeInteger(+r.number)||+r.number<=0||!r.project)throw Error('无效 CR')
    const uri=r.url&&new URL(r.url).origin===new URL(base).origin?r.url:base+'/c/'+r.project+'/+/'+r.number
    return {uri,title:r.subject,repo:r.project,branch:r.branch,patchset:Number(r.currentPatchSet?.number)||undefined,
      revision:r.currentPatchSet?.revision,observed:r.lastUpdated?new Date(+r.lastUpdated*1000).toISOString():undefined,
      state:r.status==='MERGED'?'merged':r.status==='ABANDONED'?'abandoned':r.wip||r.status==='DRAFT'?'draft':r.status==='NEW'?'open':'unknown'}
  }
  return {
    async collect(add:(f:Fact)=>void){
      let start=0,user=''
      do{
        const {rows,more}=await query('owner:self status:open',start)
        for(const r of rows){
          user=r.owner?.username||r.owner?.email||user
          if(c.user&&![r.owner?.username,r.owner?.email,String(r.owner?._account_id)].includes(c.user))throw Error('账号未核实')
          add(fact(r))
        }
        if(!more)break
        start+=rows.length
      }while(true)
      return user||'SSH 当前账号'
    },
    async detail(old:Fact){
      const n=old.uri.match(/\/(\d+)\/?$/)?.[1]
      if(!n)throw Error('缺少原编号')
      const {rows}=await query('change:'+n)
      if(rows.length!==1)throw Error('详情不全')
      return fact(rows[0])
    }
  }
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

export async function inventory(previous:Fact[],full:boolean,merged=false){
  const at=Date.now(),coverage:Source[]=[]
  const seen=new Map<string,Fact>()
  const previousById=new Map(previous.map(p=>[changeId(p.uri),p]))
  const ledger=merged?'V3 已合入':'V3 台账'
  if(ledgerAvailable){
    try{
      const page=await delivery(merged?'merged':'authored')
      for(const entry of page.items){
        const f=entry.fact!
        seen.set(changeId(f.uri),f)
      }
      coverage.push({name:ledger,at,count:seen.size,scope:merged?'台账已合入项':'活动窗口内的本人开放项',
        warning:page.complete?undefined:'覆盖待核实'})
    }catch{coverage.push({name:ledger,at,count:0,scope:'活动窗口',warning:'台账未能读回'})}
  }
  if(full){
    const active=ledgerAvailable?(await pmc('settings','scm','get').catch(()=>null))?.active:null
    for(const platform of ['gitlab','gerrit'] as const){
      const c=config(platform,active?.[platform]),name=platform==='gitlab'?'GitLab':'Gerrit'
      const info:Source={name,at,count:0,scope:'本人开放项 · 不限活动时间'}
      coverage.push(info)
      if(!c.enabled||!c.url){info.warning='未接入';continue}
      try{
        const provider=platform==='gitlab'?gitlab(c):gerrit(c)
        const ids=new Set<string>()
        const account=await provider.collect(f=>{
          const id=changeId(f.uri)
          if(ids.has(id))throw Error('分页出现重复')
          ids.add(id)
          if(!matches(c,f))return
          info.count++
          const v3=seen.get(id)
          seen.set(id,{...f,ledgerId:v3?.ledgerId,ci:f.ci||(v3?.revision===f.revision?v3?.ci:undefined)})
        })
        info.scope+=' · '+account+(c.projects?' · 限定项目 '+c.projects:'')
        // 已消失的项必须核实终态。缺页、切账号和列表空白不能当成合入。
        for (const [id,old] of new Map([...previousById,...seen])){
          if(ids.has(id)||!matches(c,old)||!['open','draft','unknown'].includes(old.state)||
              new URL(old.uri).origin!==new URL(c.url).origin||old.uri.includes('/-/merge_requests/')!==(platform==='gitlab'))continue
          try{
            const updated=await provider.detail(old)
            if(changeId(updated.uri)!==id)throw Error('原链接变化')
            seen.set(id,updated)
          }catch{seen.set(id,{...old,warning:'开放清单未见，详情未核实'});info.warning='部分旧项状态待核实'}
        }
      }catch{
        info.warning='读取不完整，请核对本机账号、分页和 '+(platform==='gitlab'?'glab':'SSH 别名')
      }
    }
  }
  for(const [id,old] of previousById){
    const f=seen.get(id)
    if(f){f.branch||=old.branch;continue}
    if(!merged&&!full&&ledgerAvailable&&old.ledgerId&&['open','draft'].includes(old.state)){
      seen.set(id,{...old,warning:'当前活动窗口未见，建议补查来源'})
    }
  }
  const rows=[...seen.values()]
  const refs=previous.filter(r=>!seen.has(changeId(r.uri))).map(r=>({...r}))
  await checkTargets([...rows,...refs])
  for(const r of refs)if(r.tip!==previousById.get(changeId(r.uri))?.tip||r.warning!==previousById.get(changeId(r.uri))?.warning)rows.push(r)
  return {rows,coverage}
}
