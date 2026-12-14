import {createRequire} from 'node:module'
import type {Server} from 'node:http'
import type {runGoal} from './goal.ts'

const {WebSocketServer}=createRequire(import.meta.url)('./vendor/ws.cjs')
type Run=ReturnType<typeof runGoal>
type Pending={resolve:(v:any)=>void;reject:(e:Error)=>void}
type Connection={socket:any;alive:boolean;pending:Map<number,Pending>;events:Map<string,(event:any)=>void>}
export const validDevice=(name:string)=>/^[\p{L}\p{N}_.-]{1,60}$/u.test(name)&&name!=='server'
export const disconnected='原设备离线，当前状态未知，恢复连接后先核对原会话。'

// 一条设备主动建立的连接。连接断开只释放等待中的调用，绝不重放写请求。
export function createHub(authorized:(header?:string)=>boolean){
  const peers=new Map<string,Connection>()
  let serial=0
  function attach(server:Server,connected:(name:string)=>void){
    const ws=new WebSocketServer({noServer:true,maxPayload:16*1024*1024})
    server.on('upgrade',(req,socket,head)=>{
      if(!authorized(req.headers.authorization)){
        socket.end('HTTP/1.1 401 Unauthorized\r\nConnection: close\r\n\r\n')
        return
      }
      const url=URL.parse(req.url!,'http://localhost')
      if(!url){socket.destroy();return}
      const name=url.searchParams.get('name')||''
      if(req.headers.origin||!req.headers.host||
        url.pathname!=='/device'||!validDevice(name)||peers.has(name)){
        socket.end('HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n')
        return
      }
      ws.handleUpgrade(req,socket,head,(socket:any)=>{
        const peer:Connection={socket,alive:true,pending:new Map(),events:new Map()}
        peers.set(name,peer)
        socket.on('error',()=>socket.terminate())
        socket.on('pong',()=>peer.alive=true)
        socket.on('message',(data:Buffer)=>{
          if(peers.get(name)!==peer)return
          try{
            const m=JSON.parse(data.toString())
            if(m.event)return peer.events.get(m.token)?.(m)
            const job=peer.pending.get(m.seq)
            if(m.error)job?.reject(Object.assign(Error(m.error),{code:m.code}))
            else job?.resolve(m.result)
          }catch{socket.terminate()}
        })
        socket.on('close',()=>{
          peers.delete(name)
          for(const p of peer.pending.values())p.reject(Error(disconnected))
          for(const emit of peer.events.values())emit({event:'end'})
        })
        connected(name)
      })
    })
    const timer=setInterval(()=>{
      for(const peer of peers.values()){
        if(!peer.alive)peer.socket.terminate()
        else {peer.alive=false;peer.socket.ping()}
      }
    },10000).unref()
    server.on('close',()=>clearInterval(timer))
  }
  async function call<T=any>(name:string,op:string,args:object):Promise<T>{
    const peer=peers.get(name)
    if(!peer)throw Error(disconnected)
    const seq=++serial
    const pending=Promise.withResolvers<T>()
    const timeout=setTimeout(()=>pending.reject(Error('原设备未确认，请先核实原会话。')),45000)
    peer.pending.set(seq,pending)
    try{
      peer.socket.send(JSON.stringify({seq,op,args}))
      return await pending.promise
    }finally{clearTimeout(timeout);peer.pending.delete(seq)}
  }
  function launch(name:string,id:string,turn:string,task:string,budget:number|null,options:Parameters<typeof runGoal>[4]):Run{
    const peer=peers.get(name)
    if(!peer)throw Error(disconnected)
    const token=crypto.randomUUID()
    const info:Run['info']={approvals:[],task,used:0,budget,turnId:'',status:'connecting',rounds:0,error:'',message:options.mode==='message',reminded:false}
    const done=Promise.withResolvers<void>()
    let running=true,inTurn=false,key:string|undefined
    const end=()=>{running=inTurn=false;peer.events.delete(token);done.resolve()}
    function update(m:any){
      if(m.info)Object.assign(info,m.info)
      inTurn=!!m.inTurn
      key=m.key??key
      if(m.event==='notSent')options.onNotSent?.()
      if(m.event==='start')options.onTurnStart?.(m.turn,m.blocked)
      if(m.event==='first')options.onFirstTurn?.(m.turn)
      if(m.event==='finish')options.onTurnEnd?.(m.id,m.turn,m.ok)
      if(m.event==='end')end()
    }
    peer.events.set(token,update)
    const ready=call(name,'launch',{token,id,turn,task,budget,options}).then(m=>{
      if(running)update(m)
      key=m.key
      return String(m.id)
    })
    ready.catch(e=>{info.error=e.message;info.status='error';end()})
    const proxy={info,ready,finished:done.promise,submitted:true,get key(){return key},get running(){return running},get inTurn(){return inTurn},
      steer:(text:string,expected:string)=>call<void>(name,'steer',{token,text,expected}),
      pause:()=>call<void>(name,'pause',{token}),
      approve:(request:string|number,accept:boolean)=>call<void>(name,'approve',{token,request,accept})}
    return proxy
  }
  return {attach,call,launch,online:(name:string)=>peers.has(name),names:()=>[...peers.keys()]}
}
