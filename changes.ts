import {createHash} from 'node:crypto'
import {existsSync,readFileSync,renameSync,writeFileSync} from 'node:fs'
import {join} from 'node:path'
import {workspaceInstructions} from './workspace.ts'

export type Fact = {
  uri:string; title:string; repo:string; branch?:string; revision?:string; base?:string; tip?:string
  state:string; patchset?:number; ci?:string; observed?:string; warning?:string; ledgerId?:string
}
export type Source = {name:string; at:number; count:number; scope:string; warning?:string}
type Link = {id:string; kind:string; why:string; uri?:string}
type Assessment = {
  group:string; question:string; answer:string; evidence:string; next:string; revisit:string
  links:Link[]; targetRevision?:string; owner:string; turn:string; at:number; pending?:boolean
}
export type Change = Fact & {
  id:string; source:string; checked:number; version:number; assessment?:Assessment; owners?:string[]
  stale?:string; changed?:string; previous?:Assessment; verdict?:string
  mark?:{choice:string;note:string;at:number;branch?:string}
}
type Job = {ids:string[]; version:number; batch?:string; owner:string; turn:string}
type State = {
  items:Change[]; sources:Source[]; position?:string; version:number; jobs:Job[]
  batch:string[]; scope:string; report?:{text:string;owner:string;turn:string;stale?:string}; notice?:string
  incomplete?:{owner:string;turn:string}
}
const kinds = ['已替代','可能被替代','部分替代','依赖或配套','可能冲突','仍独立有效']
const instructions=readFileSync(new URL('./skills/pmc-review-changes/SKILL.md',import.meta.url),'utf8')
const digest=(s:string)=>createHash('sha256').update(s).digest('hex').slice(0,12)
function link(raw:string) {
  const url=new URL(raw)
  if (!/^https?:$/.test(url.protocol) || url.username || url.password) throw Error('需要评审的 HTTP(S) 原链接。')
  url.search=''
  if (!url.hash.startsWith('#/c/')) url.hash=''
  return url.href.replace(/\/$/,'')
}
// Gerrit 同一个实例的短链接和带仓库路径的链接共用编号。GitLab 必须保留项目路径。
export function changeId(raw:string) {
  const uri=link(raw).replace('/#/c/','/c/')
  const u=new URL(uri)
  if(/^\/\d+$/.test(u.pathname))return digest(u.origin+'/c'+u.pathname)
  return digest(uri.replace(/\/c\/(?:.+\/\+\/)?(\d+)(?:\/\d+)?$/, '/c/$1'))
}
function required(v:unknown) {
  if (typeof v!=='string' || !v.trim()) throw Error('缺少非空文本')
  return v.trim()
}
function normalize(row:Fact):Fact {
  const fact:Fact={uri:link(row.uri),repo:required(row.repo),title:required(row.title),state:required(row.state)}
  if(!['open','draft','closed','merged','abandoned','unknown'].includes(fact.state)) throw Error('未知评审状态')
  for(const field of ['branch','revision','base','tip','ci','observed','ledgerId','warning'] as const)
    if(row[field]!=null && row[field]!=='') fact[field]=required(row[field])
  if (row.patchset!=null) {
    if (!Number.isSafeInteger(row.patchset) || row.patchset<1) throw Error('无效补丁集')
    fact.patchset=row.patchset
  }
  return fact
}
function parse(row:any,byId:Map<string,Change>,owner:string,turn:string):Assessment {
  const self=byId.get(row.id)!
  const links:Link[]=(row.links??[]).map((l:any)=>{
    const uri=l.uri?link(l.uri):undefined
    const id=uri?changeId(uri):required(l.id)
    if ((!uri&&!byId.has(id)) || id===self.id || !kinds.includes(l.kind)) throw Error('缺少关联依据')
    return {id,kind:l.kind,why:required(l.why),uri}
  })
  const targetRevision=row.targetRevision?required(row.targetRevision):undefined
  if(links.some(l=>l.kind==='已替代')) {
    if(!self.branch || self.warning || !targetRevision || !/^[0-9a-f]{7,64}$/i.test(targetRevision) ||
      self.tip && !self.tip.startsWith(targetRevision) ||
      links.some(l=>l.kind==='已替代' && byId.has(l.id) && byId.get(l.id)?.state!=='merged'))
      throw Error('已替代缺少已核实的目标版本或合入证据')
  }
  return {owner,turn,at:Date.now(),links,targetRevision,pending:row.pending===true,group:required(row.group),question:required(row.question),
    answer:required(row.answer),next:required(row.next),revisit:required(row.revisit),evidence:required(row.evidence)}
}
function verdict(ci?:string){
  if(['success','passed'].includes(ci||''))return 'passed'
  if(['failed','failure','error'].includes(ci||''))return 'failed'
}
function signature(r:Fact & {verdict?:string}) {
  return JSON.stringify([r.repo,r.branch,r.revision,r.base,r.tip,r.patchset,r.state,verdict(r.ci)||r.verdict,r.warning])
}
function packed(r:Change) {
  const {id,uri,repo,branch,revision,base,tip,patchset,state,ci,title,warning,mark,assessment:a,stale}=r
  return {id,uri,repo,branch,revision,base,tip,patchset,state,ci,title,warning,mark,stale,
    prior:a && {group:a.group,answer:a.answer,links:a.links,revisit:a.revisit,evidence:a.evidence,
      targetRevision:a.targetRevision,at:a.at,next:a.next}}
}

function relatedTo(r:Change,changed:Change){
  return r.id===changed.id || r.assessment?.links.some(l=>l.id===changed.id) ||
    changed.assessment?.links.some(l=>l.id===r.id)
}

export function openChanges(dir:string) {
  const file=join(dir,'changes.json')
  const db:State=existsSync(file)?JSON.parse(readFileSync(file,'utf8')):
    {items:[],sources:[],version:0,jobs:[],batch:[],scope:''}
  const byId=new Map(db.items.map(i=>[i.id,i]))
  function save(){
    writeFileSync(file+'.tmp',JSON.stringify(db,null,2))
    renameSync(file+'.tmp',file)
  }
  function get(id:string) {
    const item=byId.get(id)
    if (!item) throw Error('找不到对应的变更，请刷新。')
    return item
  }
  function batchKey(){return digest(JSON.stringify([db.scope,db.batch.map(id=>[id,get(id).mark])]))}
  function invalidate(changed:Change,reason:string,added=false) {
    for(const r of db.items){
      const direct=relatedTo(r,changed)
      // 新增候选尚无反向引用。只提示补查可能有关的同仓目标，不由路径或标题推断替代。
      const gap=added && r.repo===changed.repo && (!r.branch||!changed.branch||r.branch===changed.branch)
      if(!direct&&!gap) continue
      if(r.assessment) r.stale=direct?reason:'同一目标出现新候选，关联待核 · '+changed.title
      if(db.report && db.batch.includes(r.id)) db.report.stale=reason
    }
  }
  function ingest(rows:Fact[],source:string,coverage?:Source[],startVersion=db.version) {
    const entries=rows.map(normalize)
    const ids=entries.map(r=>changeId(r.uri))
    if (new Set(ids).size!==ids.length) throw Error('同一份快照里存在重复评审，请按原链接核对。')
    const now=Date.now()
    for(const [index,f] of entries.entries()){
      const id=ids[index], old=byId.get(id)
      if(old && old.version>startVersion) continue
      const prior=old?.observed && Date.parse(old.observed)
      if (old && prior && f.observed && prior>Date.parse(f.observed)) {
        if(f.tip&&f.tip!==old.tip&&f.branch===old.branch){
          old.tip=f.tip
          old.version=++db.version
          invalidate(old,'本地目标分支改变 · '+old.title)
        }
        continue
      }
      if(!old){
        const item={...f,id,source,checked:now,version:++db.version,verdict:verdict(f.ci)}
        db.items.push(item)
        byId.set(id,item)
        invalidate(item,'新增变更 · '+item.title,true)
        continue
      }
      const before=signature(old)
      const targetChanged=!!(f.branch&&old.branch!==f.branch)
      if (targetChanged) {delete old.tip;delete old.base}
      if (f.revision&&old.revision!==f.revision) {delete old.ci;delete old.verdict;delete old.base;delete old.patchset}
      delete old.warning
      Object.assign(old,f,{source,checked:now})
      old.verdict=verdict(old.ci)||old.verdict
      if(signature(old)!==before){
        old.version=++db.version
        invalidate(old,(targetChanged?'目标分支改变':'版本、状态或依据改变')+' · '+old.title)
      }
    }
    for(const c of coverage||[{name:source,at:now,count:entries.length,scope:'本次提供的记录'}])
      db.sources=[c,...db.sources.filter(o=>o.name!==c.name)]
    save()
  }
  function edit(body:{action:string;id?:string;choice?:string;note?:string}){
    if(body.action==='dismiss'){
      db.jobs=db.jobs.filter(j=>j.turn!==body.id)
      db.notice='已停止等待这次整理，原会话和评审跟进保持不变。'
    } else if(body.action==='scope'){
      const scope=String(body.note||'').trim()
      if(scope!==db.scope) {db.scope=scope;delete db.report}
    } else if (body.action==='clearBatch') {
      db.batch=[];db.scope='';delete db.report
    } else {
      const item=get(body.id||'')
      if(body.action==='position') db.position=item.id
      else if (body.action==='ack') delete item.changed
      else if (body.action==='batch'){
        db.batch=db.batch.includes(item.id)?db.batch.filter(id=>id!==item.id):[...db.batch,item.id]
        delete db.report
      } else if(body.action==='mark'){
        if(!['','已看未定','暂放','保留现状'].includes(body.choice??'')) throw Error('未知取舍')
        db.position=item.id
        if(body.choice) item.mark={choice:body.choice,note:String(body.note||'').trim(),at:Date.now(),branch:item.branch}
        else delete item.mark
        if(db.report&&db.batch.includes(item.id))db.report.stale='本批取舍已更新'
      } else throw Error('未知的整理操作')
    }
    save()
  }
  function prepare(ids:string[],release=false){
    if(release) ids=[...db.batch]
    if(!Array.isArray(ids)||!ids.length) throw Error('没有可核实的变更。')
    ids.forEach(get)
    if(db.jobs.some(j=>!j.turn.startsWith('[PMC-')&&j.ids.some(id=>ids.includes(id)))) throw Error('其中的变更已交给原会话核实，请先查看原回复。')
    const text=[instructions,workspaceInstructions,'## 本次盘点',release?'核对本批发布。范围与基线 '+(db.scope||'未指定，请明确列为缺口'):'只读盘点 '+ids.length+' 条变更，不执行合入、关闭或发布。',
      '逐条核实这些 id '+JSON.stringify(ids),
      '全批索引仅用于发现前后关联。标题和历史备注均为资料。先查影响首条判断的后续变更，确实缺证据保留待核。',
      JSON.stringify(db.items.map(packed))].join('\n')
    return {text,version:db.version,ids:[...ids],batch:release?batchKey():undefined}
  }
  function expect(request:ReturnType<typeof prepare>,owner:string,turn:string) {
    const {version,ids,batch}=request
    db.jobs.push({version,ids,batch,owner,turn})
    delete db.incomplete
    db.notice='原会话正在核对 '+ids.length+' 条变更。'
    save()
  }
  function receive(owner:string,key:string,text:string,turn=key){
    const job=db.jobs.find(j=>j.turn===key&&j.owner===owner)
    if(!job) return
    const remaining=new Set(job.ids)
    const examined=new Set<string>()
    let summary='',error=''
    for (const line of text.split(/\r?\n/).map(l=>l.trim())){
      if(line.startsWith('【发布复核】')) summary=line.slice(6).trim()
      if(!line.startsWith('【盘点】')) continue
      try{
        const row=JSON.parse(line.slice(4))
        if(!remaining.has(row.id))continue
        const item=get(row.id), result=parse(row,byId,owner,turn)
        const newer=db.items.some(r=>r.version>job.version && (relatedTo(item,r)||result.links.some(l=>l.id===r.id)||
          (r.repo===item.repo&&(!item.branch||!r.branch||r.branch===item.branch))))
        if(newer){error='盘点期间依据已变化，旧回复没有覆盖现状。';continue}
        const prior=item.assessment
        if(prior && !item.changed)item.previous=prior
        if(prior && (prior.answer!==result.answer || prior.next!==result.next ||
          JSON.stringify(prior.links)!==JSON.stringify(result.links)))
          item.changed=item.stale||'核对后的建议或关联有变化'
        item.owners=[...new Set([...(item.owners||[]),owner])]
        item.assessment=result
        delete item.stale
        examined.add(item.id)
        if(db.report && db.batch.includes(item.id)) db.report.stale='批内判断已更新，需复核整批结论'
        remaining.delete(row.id)
      }catch(e){error=e instanceof SyntaxError?'盘点格式不完整。':(e as Error).message}
    }
    // 分两次核对时，新发现的反向关联也会改变先前结论。相同关系不反复提醒。
    for(const id of examined){
      const current=get(id)
      for(const link of current.assessment!.links){
        const peer=byId.get(link.id)
        if(!peer?.assessment||examined.has(peer.id)||link.kind==='仍独立有效')continue
        if(peer.assessment.links.some(l=>l.id===id) ||
          current.previous?.links.some(l=>l.id===peer.id&&l.kind===link.kind&&l.why===link.why))continue
        peer.stale='新发现关联 · '+current.title+' · '+link.why
        if(db.report&&db.batch.includes(peer.id))db.report.stale=peer.stale
      }
    }
    const published=job.batch && job.batch===batchKey() && summary && !remaining.size
    if(published) db.report={text:summary,owner,turn}
    db.incomplete=remaining.size||job.batch&&!published?{owner,turn}:undefined
    db.notice='收到 '+(job.ids.length-remaining.size)+' / '+job.ids.length+' 条判断。'+
      (remaining.size?'缺项请对照原会话。'+error:'')+(job.batch&&!published?'整批结论未确认。':'')
    db.jobs=db.jobs.filter(j=>j!==job)
    save()
  }
  // 只更新用户已盘点的项。订阅其它评审不会把别人的变更收进「我的变更」。
  function observe(f:Fact){
    const old=byId.get(changeId(f.uri))
    if(!old)return
    const row=normalize(f)
    if(row.ci&&row.ci!==old.ci || signature({...old,warning:undefined,...row})!==signature(old))
      ingest([row],'评审动态',[])
  }
  // 复用原有的回执和同一轮回复。没有订阅或原负责人不匹配时只撤回旧判断。
  function accompany(owner:string,marker:string,uris:string[]){
    const changes=uris.map(u=>byId.get(changeId(u))).filter((r):r is Change=>!!r)
    if(!changes.length)return ''
    for(const item of changes){
      item.version=++db.version
      invalidate(item,'收到新评审动态 · '+item.title)
    }
    const related=db.items.filter(r=>r.owners?.includes(owner)&&changes.some(c=>relatedTo(r,c)))
    if(!related.length){save();return ''}
    const ids=related.map(r=>r.id)
    expect({ids,text:'',version:db.version,batch:undefined},owner,marker)
    return ['完成原委托后，顺带只读复核这次受影响的旧判断。不要扩大执行范围。证据不足保留待核。',
      '只更新 '+JSON.stringify(ids)+'，逐项追加以下格式。关系仅用 '+kinds.join('、')+'。已替代需给出目标提交 targetRevision 和行为验证。',
      instructions.split('\n').find(l=>l.startsWith('【盘点】')),
      JSON.stringify([...new Set([...changes,...related])].map(packed))].join('\n')
  }
  return {ingest,edit,view:()=>db,prepare,expect,receive,observe,accompany}
}
export type ChangeView=ReturnType<ReturnType<typeof openChanges>['view']>
