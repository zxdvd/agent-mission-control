// 只在展开变更依据或按评审号查历史时读取。工具片段不进入会话摘要、待办或交付。
import {createReadStream} from 'node:fs'
import {createInterface} from 'node:readline'
import {changeId} from './changes.ts'
import {sessionFile} from './pmc.ts'

type Project={id:string;name:string;past?:string[]}
type Clue={
  project:string;name:string;source:string;turn:string;time:string
  part:'工具输入'|'工具输出';match:'原链接'|'仅编号';excerpt:string;number:string;id?:string;answer?:string
}
export type ToolEvidence={clues:Clue[];unavailable:string[]}

function toolText(p:any){
  if(p.name==='goal_objective')return
  const input=p.type==='function_call'||p.type==='custom_tool_call'
  if(!input&&p.type!=='function_call_output'&&p.type!=='custom_tool_call_output')return
  let value=input?p.arguments??p.input:p.output
  if(input&&typeof value==='string'&&value.startsWith('{')){
    try{const args=JSON.parse(value);value=args.cmd??args.command??value}catch{}
  }
  if(Array.isArray(value))value=value.map(x=>x?.text||'').join('\n')
  if(typeof value==='string')return {input,value}
}

// 仅给出命中行的短片段。跳过明显含凭据的片段。
function snippet(text:string,at:number){
  const start=Math.max(text.lastIndexOf('\n',at)+1,at-90)
  const lineEnd=text.indexOf('\n',at)
  const end=Math.min(lineEnd<0?text.length:lineEnd,at+160)
  const excerpt=text.slice(start,end).trim()
  if(/authorization|bearer\s|(?:token|password|secret|api[-_]?key)["']?\s*[:= ]|https?:\/\/[^\s/]*@/i.test(excerpt))return ''
  return (start&&text[start-1]!=='\n'?'…':'')+excerpt.replace(/(https?:\/\/[^\s?#]+)\?[^\s]*/g,'$1')+
    (end<text.length&&text[end]!=='\n'?'…':'')
}

const reviewNumber=(uri:string)=>uri.match(/\/(\d+)(?:\/\d+)?\/?(?:[?#].*)?$/)?.[1]

export async function toolEvidence(projects:Project[],targets:{id:string;uri:string}[]|string,since=0):Promise<ToolEvidence>{
  const clues=new Map<string,Clue>(), unavailable=new Set<string>()
  const exact=new Map<string,string>(),weak=new Set<string>()
  let byNumber=''
  const add=(uri:string,id:string)=>{
    const n=reviewNumber(uri)
    if(!n)return
    exact.set(id,n)
    // GitLab 的短号在不同仓库重复，只有原链接能给指定 MR 关联工具依据。
    if(!uri.includes('/-/merge_requests/')&&n.length>=4)weak.add(n)
  }
  if(typeof targets==='string'){
    const q=targets.trim()
    if(/^https?:\/\/\S+$/i.test(q)){
      try{add(q,changeId(q))}catch{}
    }else{
      const n=/^(?:(?:cr|mr|!)\s*(\d+)|(\d{4,}))$/i.exec(q)
      if(n){byNumber=n[1]||n[2];weak.add(byNumber)}
    }
  }else for(const row of targets)add(row.uri,row.id)
  if(!exact.size&&!byNumber)return {clues:[],unavailable:[]}
  const relevant=new RegExp([...new Set([...exact.values(),...weak])].join('|'))

  for(const p of projects)for(const source of [p.id,...p.past||[]]){
    try{
      const file=sessionFile(source)
      if(!file){unavailable.add(p.name);continue}
      let turn='',start=''
      const lines=createInterface({input:createReadStream(file),crlfDelay:Infinity})
      for await(const line of lines){
        if(!line.includes('task_started')&&!line.includes('turn_context')&&
          (!(line.includes('tool_call')||line.includes('function_call'))||!relevant.test(line)))continue
        let row
        try{row=JSON.parse(line)}catch{continue}
        const {type,payload:data,timestamp}=row
        if((type==='event_msg'&&data?.type==='task_started')||(type==='turn_context'&&data?.turn_id)){
          turn=data.turn_id
          start=timestamp
          continue
        }
        if(!turn||type!=='response_item'||!data||data.turn_id&&data.turn_id!==turn)continue
        const time=timestamp||start||''
        if(since>0&&!(Date.parse(time)>=since))continue
        const tool=toolText(data)
        if(!tool)continue
        const {input,value}=tool
        for(const hit of value.matchAll(/https?:\/\/[^\s<>"'）)\]，。；、]+|(?:\b(?:CR|MR|change:)\s*|!|(?<!\w))(\d+)(?!\w)/gi)){
          const raw=hit[0]
          let number=hit[1],id:string|undefined
          if(!number){
            const uri=raw.replace(/[.,;:}\\]+$/,'')
            number=reviewNumber(uri)||''
            if(!number)continue
            if(!byNumber){
              try{id=changeId(uri)}catch{continue}
              if(!exact.has(id))continue
            }else if(number!==byNumber)continue
          }else if(!weak.has(number)||(number.length<4&&raw===number))continue
          const excerpt=snippet(value,hit.index)
          if(!excerpt)continue
          const part=input?'工具输入':'工具输出'
          const match=id?'原链接':'仅编号'
          // 不同仓库的同号 MR 分开保留。同一轮重复出现的命中只展示一条。
          const key=[source,turn,id||number,part].join('/')
          if(!clues.has(key))clues.set(key,{project:p.id,name:p.name,source,turn,time,part,match,number,id,excerpt})
        }
      }
    }catch{unavailable.add(p.name)}
  }
  const counts=new Map<string,number>()
  const recent=[...clues.values()].reverse().sort((a,b)=>Number(b.match==='原链接')-Number(a.match==='原链接')||
    (Date.parse(b.time)||0)-(Date.parse(a.time)||0)).filter(c=>{
      const key=c.id||c.number
      counts.set(key,(counts.get(key)||0)+1)
      return counts.get(key)!<=3
    })
  return {clues:recent,unavailable:[...unavailable]}
}
