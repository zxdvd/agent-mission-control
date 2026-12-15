import {Lexer,type Token,type Tokens} from 'marked'
import {h,type ComponentChildren} from 'preact'

// 只渲染结构；原始 HTML 始终作为文本，链接和本地报告沿用工作台的证据入口。
export function markdown(source:string,inline:(text:string)=>ComponentChildren){
  function render(items:Token[]=[]):ComponentChildren{
    return items.map((t):ComponentChildren=>{
      switch(t.type){
        case 'heading':return h('h'+t.depth,{},render(t.tokens))
        case 'paragraph':return <p>{render(t.tokens)}</p>
        case 'strong':return <strong>{render(t.tokens)}</strong>
        case 'em':return <em>{render(t.tokens)}</em>
        case 'del':return <del>{render(t.tokens)}</del>
        case 'hr':return <hr/>
        case 'br':return <br/>
        case 'code':return <pre><code>{t.text}</code></pre>
        case 'codespan':return <code>{t.text}</code>
        case 'blockquote':return <blockquote>{render(t.tokens)}</blockquote>
        case 'list':return h(t.ordered?'ol':'ul',{},t.items.map((i:Tokens.ListItem)=><li>{render(i.tokens)}</li>))
        case 'table':{
          const table=t as Tokens.Table
          const cells=(row:Tokens.TableCell[])=>row.map((cell,i)=>
            h(cell.header?'th':'td',{style:{textAlign:table.align[i]||'left'}},render(cell.tokens)))
          return <div class="table-scroll"><table><thead><tr>{cells(table.header)}</tr></thead>
            <tbody>{table.rows.map(row=><tr>{cells(row)}</tr>)}</tbody></table></div>
        }
        case 'text':return t.tokens?render(t.tokens):inline(t.text)
        case 'link':return inline(t.raw)
        case 'space':case 'def':return null
        default:return t.raw
      }
    })
  }
  return render(Lexer.lex(source,{gfm:true,breaks:true}))
}
