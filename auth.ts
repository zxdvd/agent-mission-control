import {randomBytes,timingSafeEqual} from 'node:crypto'
import {existsSync,readFileSync,writeFileSync} from 'node:fs'
import {join} from 'node:path'
import {dataDir} from './workspace.ts'

export const invalidToken='工作区 Token 无效或已更换，请核对 PMC_TOKEN 或工作区的 token 文件。'

// 只有中心首次启动时创建密钥。客户端缺少配置时不能另造一个。
export function authorization(create=false){
  let token=process.env.PMC_TOKEN
  if(token===undefined){
    const file=join(dataDir,'token')
    if(!existsSync(file)){
      if(!create)throw Error('未找到工作区 Token，请设置 PMC_TOKEN 或保存到 '+file)
      writeFileSync(file,randomBytes(32).toString('base64url')+'\n',{flag:'wx',mode:0o600})
    }
    token=readFileSync(file,'utf8')
  }
  const value=token.trim()
  if(!/^[!-~]+$/.test(value))throw Error('工作区 Token 不能为空，请使用不含空格的可打印 ASCII 字符。')
  return 'Bearer '+value
}

export function workspaceAuth(){
  const expected=Buffer.from(authorization(true))
  return (header?:string)=>{
    const supplied=Buffer.from(header||'')
    return supplied.length===expected.length&&timingSafeEqual(supplied,expected)
  }
}
