import {DatabaseSync} from 'node:sqlite'
import {join} from 'node:path'
import {mkdirSync} from 'node:fs'

// 只有中心进程写共享工作区。一次操作原子替换一个集合，不在设备之间复制或合并文件。
const stores=new Map<string,ReturnType<typeof open>>()
function open(dir:string) {
  mkdirSync(dir,{recursive:true})
  const db=new DatabaseSync(join(dir,'workspace.sqlite'))
  db.exec('PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS records (key TEXT PRIMARY KEY, value TEXT NOT NULL)')
  const read=db.prepare('SELECT value FROM records WHERE key=?')
  const write=db.prepare('INSERT INTO records VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value WHERE value<>excluded.value')
  return {
    get<T>(key:string,fallback:T):T {
      const row=read.get(key)
      return row?JSON.parse(String(row.value)):fallback
    },
    put(key:string,value:unknown){write.run(key,JSON.stringify(value))},
    backup(){
      const name='workspace-'+Date.now()+'.sqlite'
      db.prepare('VACUUM INTO ?').run(join(dir,name))
      return name
    }
  }
}
export function openStore(dir:string){
  if(!stores.has(dir))stores.set(dir,open(dir))
  return stores.get(dir)!
}
export type Store=ReturnType<typeof openStore>
