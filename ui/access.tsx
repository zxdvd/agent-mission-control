import type {ComponentChildren} from 'preact'
import {useLayoutEffect, useState} from 'preact/hooks'

const key='pmc.token'
const changed='pmc-access'
function stored(){
  try{return localStorage.getItem(key)||''}catch{return ''}
}

export function signOut(){
  localStorage.removeItem(key)
  window.dispatchEvent(new Event(changed))
}

// 只给工作区请求加 Token。过期的请求不能清掉另一页刚保存的新 Token。
export async function workspaceFetch(path:string,init:RequestInit={}){
  const token=stored()
  const headers=new Headers(init.headers)
  headers.set('Authorization','Bearer '+token)
  const response=await fetch(path,{...init,headers,mode:'same-origin',redirect:'error'})
  if(response.status===401&&token===stored())signOut()
  return response
}

export function Brand(){
  return <div class="brand">
    <svg viewBox="0 0 32 32" fill="none" aria-hidden="true">
      <rect width="32" height="32" rx="9" fill="#096953" />
      <path d="M8 10h16M8 16h10M8 22h5" stroke="white" stroke-width="2.7" stroke-linecap="round" />
      <circle cx="23" cy="21" r="3.3" fill="#aceda7" />
    </svg>
    PMC <small>V4</small>
  </div>
}

function Login(){
  const [error,setError]=useState('')
  const [busy,setBusy]=useState(false)
  useLayoutEffect(()=>{document.title='连接工作区 · PMC'},[])
  async function login(form:HTMLFormElement){
    if(busy)return
    const token=String(new FormData(form).get('token')||'').trim()
    if(!/^[!-~]+$/.test(token))return setError('请粘贴完整的工作区 Token。')
    setBusy(true)
    setError('')
    try{
      const response=await fetch('/workspace',{headers:{Authorization:'Bearer '+token},redirect:'error',mode:'same-origin'})
      if(response.status===401)return setError('Token 无效，请检查后重试。')
      if(!response.ok||!Array.isArray((await response.json()).devices))throw Error()
      try{localStorage.setItem(key,token)}
      catch{return setError('浏览器禁止本地存储，请允许本站保存数据。')}
      window.dispatchEvent(new Event(changed))
    }catch{setError('暂时连不上工作区，请检查服务和网络后重试。')}
    finally{setBusy(false)}
  }
  return <div class="access">
    <form onSubmit={e=>{e.preventDefault();void login(e.currentTarget)}}>
      <Brand/>
      <h1>连接工作区</h1>
      <p>输入一次，同一浏览器的其他标签页也能直接打开。</p>
      <label for="workspace-token">工作区 Token</label>
      <input id="workspace-token" name="token" type="password" autoComplete="off" autoFocus
        required spellcheck={false} placeholder="粘贴 Token" onInput={()=>setError('')}/>
      {error&&<div role="alert">{error}</div>}
      <button type="submit" class="primary" disabled={busy}>{busy?'正在验证…':'进入工作台'}</button>
      <small>默认在服务器的 <code>.pmc/token</code> 中查看。若已设置 <code>PMC_TOKEN</code>，请用配置的值。</small>
    </form>
  </div>
}

export function Access({children}:{children:ComponentChildren}){
  const [ready,setReady]=useState(()=>!!stored())
  useLayoutEffect(()=>{
    const sync=()=>setReady(!!stored())
    window.addEventListener('storage',sync)
    window.addEventListener(changed,sync)
    sync()
    return ()=>{
      window.removeEventListener('storage',sync)
      window.removeEventListener(changed,sync)
    }
  },[])
  return ready?<>{children}</>:<Login/>
}
