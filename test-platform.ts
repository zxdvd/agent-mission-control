import type {TestContext} from 'node:test'
import {writeFileSync} from 'node:fs'
import {join} from 'node:path'

export function fixtureURI(key:string) {
  return key==='cr'?'https://review.example.org/c/events/+/42':'https://git.example.org/events/'+key+'/-/merge_requests/1'
}

// 只在进程边界替代 glab 与 ssh，产品按各自的真实输出格式读取。
export function configure(root:string,t?:TestContext){
  if(t){
    const prior=process.env.PMC_DIR
    process.env.PMC_DIR=root
    t.after(()=>{if(prior==null)delete process.env.PMC_DIR;else process.env.PMC_DIR=prior})
  }
  writeFileSync(join(root,'sources.json'),JSON.stringify({
    gitlab:{url:'https://git.example.org'},gerrit:{url:'https://review.example.org',alias:'review'}
  }))
  const stub=(cmd:string,src:string)=>writeFileSync(join(root,cmd),'#!'+process.execPath+'\n'+`
    const read=key=>JSON.parse(require('node:fs').readFileSync(process.env.PMC_DIR+'/scm-'+key))
    const target=process.argv.at(-1)
    const emit=obj=>console.log(JSON.stringify(obj))
  `+src,{mode:0o700})
  stub('glab',String.raw`
    if(target==='user')emit({id:1,username:'me'})
    else{
      const key=decodeURIComponent(target).match(/^projects\/events\/([^/]+)\/merge_requests\/1/)[1]
      const data=read(key)
      const discussion=target.includes('/discussions?')
      if(data.failDetail||discussion&&data.failDiscussion)process.exit(1)
      emit(discussion?data.discussions:data.mr)
    }
  `)
  stub('ssh',`
    if(!target.includes('owner:self change:42')||!target.includes('--comments'))process.exit(1)
    emit(read('cr'))
    emit({type:'stats',rowCount:1,moreChanges:false})
  `)
}
type Fixture={
  revision?:string;state?:string;title?:string;comments?:string[];notes?:object[];ci?:string;head?:string;build?:number
  patchset?:number;inline?:object[];messages?:object[];failDiscussion?:boolean;failDetail?:boolean
}
export function putReview(root:string,key:string,o:Fixture={}){
  const {revision='first',patchset=2,comments=[],title=key,state='open',ci,build=1}=o
  const url=fixtureURI(key)
  const owner={username:'me'},peer={username:'peer'}
  const row=key==='cr'?{
    number:42,project:'events',url,subject:title,owner,branch:'main',status:state==='merged'?'MERGED':'NEW',
    currentPatchSet:{number:patchset,revision,approvals:ci?[{type:'Verified',value:ci==='failed'?-1:1}]:[],
      comments:o.inline??comments.map((message,i)=>({patchSet:patchset,reviewer:peer,timestamp:400+i,message}))},
    comments:o.messages||[]
  }:{
    mr:{iid:1,web_url:url,title,author:owner,sha:revision,state:state==='merged'?'merged':'opened',target_branch:'main',
      head_pipeline:{sha:o.head??revision,status:ci,web_url:'https://example.org/jobs/'+build}},
    discussions:[{id:'a',notes:o.notes??comments.map((body,i)=>({id:i+1,author:peer,body}))}],
    failDetail:o.failDetail,failDiscussion:o.failDiscussion
  }
  writeFileSync(join(root,'scm-'+key),JSON.stringify(row))
}
