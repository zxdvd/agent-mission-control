import {hasSources,inventory,readReview} from './inventory.ts'
import {changeId, type Fact} from './changes.ts'
import {jobPrompt} from './followups.ts'

export type Review={id:string;title:string;uri:string}
export type Feedback={
  key:string;kind:'comment'|'ci'|'merged';body:string;url?:string;path?:string;line?:number;patchset?:number
}

const review=(r:Fact)=>({id:changeId(r.uri),title:r.title,uri:r.uri,project:r.repo,observed:r.observed,revision:r.revision})

export async function choices(){
  const {rows,coverage}=await inventory([])
  const warnings=coverage.filter(s=>s.warning).map(s=>s.name+' · '+s.warning)
  if(!coverage.length)warnings.push('请先在「我的变更」设置来源。')
  return {items:rows.filter(r=>['open','draft'].includes(r.state)).map(review),warnings}
}

export async function reviewInbox(){
  if(!hasSources())return null
  const [assigned,mine]=await Promise.all([inventory([],'review'),inventory([])])
  const complete=(list:typeof mine)=>list.coverage.length>0&&list.coverage.every(s=>!s.warning)
  const mineOpen=mine.rows.filter(r=>r.state==='open')
  return {
    review:{items:assigned.rows.map(review),complete:complete(assigned)},
    ready:{items:mineOpen.filter(r=>r.ready).map(review),complete:complete(mine)&&mineOpen.every(r=>r.ready!=null)},
    sources:mine.coverage.map(s=>({name:s.name,warning:s.warning||assigned.coverage.find(o=>o.name===s.name)?.warning})),
    readAt:Date.now()
  }
}

type Subscription={followCI?:boolean;afterMerge?:string;bots?:string[]}
function gitlabNotes(notes:any[],author:string,revision:string|undefined,bots:string[]):Feedback[]{
  return notes.flatMap(n=>{
    const actor=n.author?.username
    if(!actor||actor===author||n.system||n.resolved||!n.id||!n.body?.trim())return []
    if(n.position&&(!revision||n.position.head_sha!==revision))return []
    if(n.author.bot&&(!bots.includes(actor)||!n.position))return []
    return [{kind:'comment',key:'note:'+n.id,body:n.body,path:n.position?.new_path,line:n.position?.new_line}]
  })
}
function gerritNotes(r:any,patchset?:number){
  const notes:Feedback[]=[]
  let incomplete=false
  const inline=new Set<any>(r.currentPatchSet?.comments||[])
  const seen=new Set<string>()
  for(const n of [...inline,...r.comments||[]]){
    const body=n?.message?.trim()
    const actor=n?.reviewer?.username||n?.reviewer?.email||n?.author?.username||n?.author?.email
    if(!body||n.unresolved===false||actor&&[r.owner?.username,r.owner?.email].includes(actor))continue
    const number=Number(n.patchSet||n.patchSetNumber||body.match(/^Patch Set (\d+):/)?.[1]||(inline.has(n)&&patchset))
    if(!actor||!number||!patchset||!(+n.timestamp>0)){incomplete=true;continue}
    if(number!==patchset)continue
    const content=body.replace(/^Patch Set \d+:\s*/,'').replace(/^(?:[\w-]+[+-]\d+(?:\s+|$))+/,'').trim()
    if(!content||/^(\(\d+ comments?\)|Uploaded patch set \d+\.?)$/i.test(content))continue
    const key=n.id||n.uuid||JSON.stringify([patchset,actor,n.timestamp,n.file,n.line])
    // SSH 时间精度只有秒。同人、同行、同秒仍可留下不同意见。
    const identity=JSON.stringify([key,content])
    if(seen.has(identity))continue
    seen.add(identity)
    notes.push({kind:'comment',key,body:content,path:n.file,line:n.line,patchset})
  }
  return {notes,warning:incomplete?'部分评论缺少版本、作者或时间，已略过':undefined}
}

export async function detail(uri:string,options:Subscription,baseline=false,observe?:(f:Fact)=>void){
  const {row,raw,discussions}=await readReview(uri,baseline)
  const {revision,patchset,title}=row
  observe?.(row)
  const bots=discussions?(process.env.PMC_GITLAB_REVIEW_BOTS||'').split(',').map(v=>v.trim())
    .filter(name=>name&&(baseline||options.bots?.includes(name))):[]
  const common={uri,revision,patchset,title,base_revision:row.base,bots:bots.length?bots:undefined,merged:row.state==='merged'}
  if(!baseline&&row.state==='merged'&&!options.afterMerge&&'cancelled' in options&&options.cancelled)
    return {...common,warning:undefined,notes:[] as Feedback[]}
  if(!baseline&&options.afterMerge&&row.state==='merged')return {...common,warning:undefined,
    notes:[{kind:'merged',key:'merged',body:options.afterMerge}] as Feedback[]}
  if(!['open','draft'].includes(row.state))throw Error('评审未处于开放状态，暂停跟进')
  let notes:Feedback[]=[],warning:string|undefined
  if(discussions){
    try{notes=gitlabNotes(await discussions(),raw.author?.username,revision,bots)}
    catch(e){
      if(baseline)throw Error('无法建立评论基线。'+(e as Error).message)
      warning='本次未读全评论。'+(e as Error).message
    }
  }else ({notes,warning}=gerritNotes(raw,patchset))
  if(options.followCI&&revision&&['failed','failure','error'].includes(row.ci||''))
    notes.unshift({kind:'ci',key:'ci:'+revision,body:'当前提交 CI 失败',url:raw.head_pipeline?.web_url})
  return {...common,notes,warning}
}

export const reviewLookup='从评审原链接核对当前提交、基线或补丁集、完整讨论与本地改动。读取不完整和历史快照不能证明已解决。'
export const reviewPrompt = `
${jobPrompt}
按委托的终点判断。只问当前评审意见就交出判断。已交代持续跟进，或受托做到合入后的验收，就从项目材料核实本项目负责的评审，主动安排接续，无需用户再列一遍步骤。
已有意见现在核实。未来要跟进的评审，在最终回复中逐条写「【跟进评审】https://评审原链接」。按原委托范围追加「｜CI」跟进当前提交的 CI 失败，或「｜合入后 具体动作」接回合入，两项可并用。普通链接或等待不会登记。
原先只跟评论，后来受托验收，也要用原链接写明合入后的动作。已合入就直接核实。先做独立工作。只剩外部回执就把原目标标记 blocked，说明条件和链接。PMC 读到最终回复后登记并展示结果，已有安排保留。无需另起一轮确认登记。`
