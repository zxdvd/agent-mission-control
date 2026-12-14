import {openStore} from './store.ts'
export function writeProjects(dir:string,json:string){openStore(dir).put('projects',JSON.parse(json))}
export function readProjects(dir:string){return JSON.stringify(openStore(dir).get('projects',[]))}
