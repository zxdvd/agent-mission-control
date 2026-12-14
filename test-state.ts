import {openStore} from './store.ts'
export function writeProjects(dir:string,json:string){openStore(dir).put('projects',JSON.parse(json))}
export function readProjects(dir:string){return JSON.stringify(openStore(dir).get('projects',[]))}

// 旧场景也走实际认证。单独的登录试验从空浏览器开始。
export const testToken=crypto.randomUUID()
export function authenticatedFetch(url:string|URL,init:RequestInit={}){
  const headers=new Headers(init.headers)
  headers.set('Authorization','Bearer '+testToken)
  return fetch(url,{...init,headers})
}
export function signIn(page:import('playwright-core').Page){
  return page.addInitScript(value=>{if(location.protocol==='http:')localStorage.setItem('pmc.token',value)},testToken)
}
