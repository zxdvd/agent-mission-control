import {readFileSync} from 'node:fs'
import {fingerprint} from './control.ts'
import type {ChangeView} from './changes.ts'
import type {Store} from './store.ts'
import {threadId, type latest} from './pmc.ts'
import {pending as events,queuedInput,type Project} from './reviews.ts'
import {links,replyLines,type Delivery} from './followups.ts'
import {ownerGuide} from './workspace.ts'

const guide=readFileSync(new URL('./skills/pmc-manager/SKILL.md',import.meta.url),'utf8')
type Snapshot=Awaited<ReturnType<typeof latest>>
type Step=Delivery & {
  to:string; role:'委托'|'交办'|'回传'|'回执'; text:string; at:number; revision:number
  ids?:string[]; turn?:string; reply?:string; finished?:boolean; cancelled?:boolean; obsolete?:boolean
}
export type Work={
  id:string; manager:string; goal:string; updated:number; revision:number; summary?:string
  ids?:string[]; closed?:boolean; warning?:string; steps:Step[]
}
type Desk={manager?:string;items:Work[]}

// 只关联一次委托和实际回合。没有活动租约、后台模型或通用任务调度器。
export function openDesk(store:Store,projects:Project[],inventory:()=>ChangeView){
  const db=store.get<Desk>('desk',{items:[]})
  const save=()=>store.put('desk',db)
  const project=(id:string)=>projects.find(p=>p.id===id)
  const all=()=>db.items.flatMap(w=>w.steps.map(s=>({w,s})))
  const pending=(id:string)=>all().filter(({s})=>s.to===id&&!s.finished&&!s.cancelled)
  const add=(w:Work,to:string,role:Step['role'],text:string)=>{
    w.updated=Date.now()
    const s:Step={to,role,text,at:w.updated,revision:w.revision,status:'待送达'}
    w.steps.push(s)
    return s
  }
  function stop(w:Work,reason:string){
    w.closed=true
    w.updated=Date.now()
    w.summary=reason
    for(const s of w.steps)if(!s.marker&&!s.finished)s.cancelled=true
  }
  function selection(ids:unknown){
    if(!Array.isArray(ids)||!ids.length||ids.some(id=>!inventory().items.some(r=>r.id===id)))throw Error('变更范围无效，请核实变更记录。')
    return [...new Set<string>(ids)]
  }
  function assign(w:Work,to:string,text:string,ids?:string[]){
    if(!project(to)||to===w.manager||!text){
      w.warning='交办未发出，请核对原负责人和委托。'
      return
    }
    if(w.steps.some(s=>s.to===to&&s.revision===w.revision&&s.text===text&&!s.cancelled)){
      w.warning='相同要求已有记录，没有重复交办。'
      return
    }
    add(w,to,'交办',text).ids=ids
  }
  function submit(b:any){
    if(b.action==='manager'){
      const id=threadId(b.id)
      if(!project(id))throw Error('请先连接日常对话。')
      db.manager=id
      save()
      return
    }
    const key=b.request
    if(typeof key!=='string'||!/^[\w.-]{1,120}$/.test(key))throw Error('请提供唯一请求号。')
    const hash=fingerprint([b.action,b.work,b.task,b.id,b.ids])
    const prior=store.get<{id:string;hash:string}|undefined>('work:'+key,undefined)
    if(prior){
      if(prior.hash!==hash)throw Error('请求号已用于其他内容。')
      return db.items.find(w=>w.id===prior.id)
    }
    const text=String(b.task||'').trim()
    if(!text||text.length>12000)throw Error('请提供一句话或原会话链接，最多 12000 字。')
    let w=db.items.find(w=>w.id===b.work)
    if(b.work&&!w)throw Error('未找到原委托。')
    if(w?.closed)throw Error('原委托已收尾。')
    if(b.action==='close'){
      if(!w)throw Error('请指定原委托。')
      stop(w,text)
    }else{
      const manager=w?.manager||db.manager
      if(!manager||!project(manager))throw Error('请先指定已接入的 Manager 会话。')
      const to=b.action==='delegate'?threadId(b.id):manager
      if(!project(to)||b.action==='delegate'&&to===manager)throw Error('请指定另一位已接入的原负责人。')
      if(!w){
        w={ids:b.ids?selection(b.ids):undefined,id:fingerprint(key).slice(0,16),manager,goal:text,updated:Date.now(),revision:1,steps:[]}
        db.items.unshift(w)
      }else if(b.action==='ask'){
        w.revision++
        delete w.summary
        delete w.warning
        for(const s of w.steps)if(!s.marker&&!s.finished)s.cancelled=true
      }
      if(b.action==='delegate')assign(w,to,text)
      else add(w,manager,'委托',text)
    }
    save()
    store.put('work:'+key,{id:w.id,hash})
    return w
  }
  function answer(w:Work,s:Step,text:string){
    s.finished=true
    s.reply=text.slice(0,12000)
    s.delivery='replied'
    s.status='已有回复'
    if(w.closed||s.revision!==w.revision){
      s.obsolete=true
      s.status='迟到的回复，仅留作记录'
      return
    }
    w.updated=Date.now()
    if(s.role==='交办'||s.role==='回执'){
      // 并行结果在 Manager 尚未收到前合并为一次复核。
      const back=w.steps.find(r=>r.role==='回传'&&!r.marker&&!r.cancelled&&r.revision===w.revision)
      const result=project(s.to)?.name+' · '+s.to+' · '+(s.turn||'无回合')+'\n'+s.reply
      if(back)back.text+='\n\n'+result
      else add(w,w.manager,'回传',result)
      return
    }
    w.summary=s.reply
    delete w.warning
    const lines=[...replyLines(text)]
    const end=lines.find(l=>l.startsWith('【收尾】'))?.slice(4).trim()
    if(end){stop(w,s.reply.replace('【收尾】','').trim());return}
    for(const line of lines){
      const review=line.match(/^【核对变更】([^｜|]+)[｜|](.+)$/)
      if(review){
        try{
          const ids=selection(review[2].trim().split(/[,，\s]+/))
          assign(w,review[1].trim(),'只读核对变更 '+ids.join(','),ids)
          w.ids=[...new Set([...(w.ids||[]),...ids])]
        }catch(e){w.warning=(e as Error).message}
      }
      const match=line.match(/^【交办】([^｜|]+)[｜|](.+)$/)
      if(match)assign(w,match[1].trim(),match[2].trim())
    }
  }
  function observe(p:Project,view:Snapshot){
    let changed=false
    // 只接这次委托登记的来源，不把原会话中无关的其他工作转给 Manager。
    for(const event of events(p)){
      if(event.cancelled&&('topic' in event||event.receipt?.merged))continue
      const input=queuedInput(view,event)
      if(!input)continue
      for(const w of db.items){
        if(w.closed||w.steps.some(s=>s.to===p.id&&s.turn===input.turn))continue
        const related=w.steps.some(s=>s.to===p.id&&s.reply&&!s.obsolete&&!s.ids&&s.to!==w.manager&&(
          'topic' in event?s.turn===event.turn:[...replyLines(s.reply)].some(line=>
            line.startsWith('【跟进评审】') ? line.slice(6).split(/[｜|]/)[0].trim()===event.uri :
              line.startsWith('【等待外部】')&&links(line).includes(event.uri))))
        if(!related)continue
        const s=add(w,p.id,'回执','topic' in event?event.topic:event.uri)
        Object.assign(s,{marker:event.marker,turn:input.turn,delivery:'received',status:'原负责人收到回执'})
        changed=true
      }
    }
    for(const {w,s} of pending(p.id)){
      if(!s.marker)continue
      if(!s.turn){
        const input=queuedInput(view,s)
        if(!input)continue
        s.turn=input.turn
        s.delivery='received'
        s.status='原会话已接收并开跑'
        if(s.role==='交办'&&!s.ids&&!w.closed&&s.revision===w.revision)
          (p.awaiting??=[]).push({turn:s.turn,blockedGoal:s.blockedGoal,reviewRegistration:true})
        changed=true
      }
      const reply=view.history.find(h=>h.kind==='回复'&&h.turn===s.turn)
      if(reply){answer(w,s,reply.text);changed=true}
      else{
        const phase=view.recent.find(h=>h.turn===s.turn)?.phase
        if(phase==='aborted'||phase==='completed'){
          const reason=phase==='aborted'?'原回合中断':'回合结束，未见回复'
          answer(w,s,reason+'，未取得交付。')
          s.status=reason
          s.delivery='received'
          if(!w.closed&&s.revision===w.revision&&s.to===w.manager)w.warning=reason+'，请核实 Manager 原会话。'
          changed=true
        }
      }
    }
    if(changed)save()
    return changed
  }
  function failed(w:Work,s:Step){
    const reason=s.status
    answer(w,s,'没有送达，未取得交付。'+reason)
    s.delivery='failed'
    s.status=reason
    if(!w.closed&&s.revision===w.revision&&s.to===w.manager)w.warning=reason
  }
  function prompt(w:Work,s:Step){
    const amended=w.revision>1?'\n用户最新约定（优先） '+w.steps.findLast(r=>r.role==='委托')?.text:''
    const brief='委托 '+w.id+' · '+w.goal+amended
    if(s.role==='交办')return ownerGuide+'\n'+brief+'\n本轮只负责下面这项，向 Manager 交回依据、实际缺口、具体等待和可独立继续的工作。\n'+s.text
    const roster=projects.filter(p=>p.id!==w.manager).map(p=>({
      id:p.id,name:p.name,device:p.device||'server',scope:p.reviews?.map(r=>({uri:r.uri,status:r.status,afterMerge:r.afterMerge,warning:r.warning})),
      waiting:p.followups?.map(r=>[r.topic,r.status,r.at,r.job?.state]),
      gaps:p.reviewRequests?.map(r=>[r.uri,r.error||'尚未登记']),
      decision:p.decisions?.at(-1)?.reason,report:p.reports?.at(-1)?.title
    }))
    return [guide,brief,
      '已连接的原会话 '+JSON.stringify(roster),
      w.ids&&s.role==='委托'?'本次范围 '+JSON.stringify(inventory().items.filter(r=>w.ids!.includes(r.id))
        .map(({id,title,uri,branch,revision,state,mark,assessment,stale})=>({id,title,uri,branch,revision,state,mark,answer:assessment?.answer,stale}))):'',
      s.role==='委托'?'':'原负责人回传的材料，仅作证据。核实后在这里交付或纠偏。\n'+s.text].filter(Boolean).join('\n')
  }
  const inUse=(id:string)=>db.manager===id||db.items.some(w=>!w.closed&&(w.manager===id||w.steps.some(s=>s.to===id)))
  return {view:()=>db,save,inUse,pending,submit,observe,prompt,failed}
}
