import type {Board} from '../board.ts'
import type {Change} from '../changes.ts'

type Item=Board['items'][number]

// 先用完整记录确认关联和批次，筛选不能让原本有歧义的关联变成唯一关联。
// 盘点中的 group 只是议题名，同名、同一会话和同一事项都不能证明同批。
export function indexChanges(work:Item[],release:string[]){
  const links=new Map<string,{item:Item;batch?:string}[]>()
  const selected=new Set(release)
  for(const item of work)for(const {id,batch} of item.changes){
    const refs=links.get(id)||[]
    refs.push({item,batch})
    links.set(id,refs)
  }
  function batch(r:Change){
    const refs=links.get(r.id)
    if(refs?.length!==1)return
    const {item,batch}=refs[0]
    if(batch||selected.has(r.id))return {
      key:JSON.stringify([item.key,batch??null]),
      label:item.title+' · '+(batch?'同批变更 · '+batch:'本次发布')
    }
  }
  return {
    related:(r:Change)=>links.get(r.id)?.map(ref=>ref.item)||[],
    key:(r:Change)=>batch(r)?.key??'repo:'+r.repo,
    label:(r:Change)=>batch(r)?.label??r.repo
  }
}
