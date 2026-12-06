import { Fragment } from 'react'

export function safeExternal(value: string) {
  try {
    const url = new URL(value)
    if (url.protocol === 'https:' || url.protocol === 'http:') return url.href
  } catch {
    return undefined
  }
  return undefined
}
const inlineMarkup = /`[^`\n]+`|\*\*[^*\n]+\*\*|\[[^\]\n]+\]\([^\s)]+\)/
const bareURL = /https?:\/\/[^\s<>"`。，；！？（）)]+/
const inlineTokens = new RegExp(`(${inlineMarkup.source})`, 'g')
const inlineTokensWithURLs = new RegExp(`(${inlineMarkup.source}|${bareURL.source})`, 'g')

function InlineText({ value, linkURLs }: { value: string; linkURLs?: boolean }) {
  const tokens = value.split(linkURLs ? inlineTokensWithURLs : inlineTokens)
  return tokens.map((token, index) => {
    if (token.startsWith('`') && token.endsWith('`') && token.length > 2) return <code key={index}>{token.slice(1, -1)}</code>
    if (token.startsWith('**') && token.endsWith('**') && token.length > 4) return <strong key={index}>{token.slice(2, -2)}</strong>
    const link = /^\[([^\]]+)\]\(([^)]+)\)$/.exec(token)
    if (link?.[2].startsWith('#/')) return <a key={index} className="link" href={link[2]}>{link[1]}</a>
    const plainURL = linkURLs && index % 2 !== 0 && /^https?:\/\//.test(token) ? token.replace(/[.,;!]+$/, '') : ''
    const href = (link || plainURL) && safeExternal(link?.[2] || plainURL)
    if (href) return <Fragment key={index}>
      <a className="link" href={href} target="_blank" rel="noreferrer">{link?.[1] ?? plainURL}</a>
      {plainURL && token.slice(plainURL.length)}
    </Fragment>
    return <Fragment key={index}>{token}</Fragment>
  })
}
export function RichText({ value, linkURLs }: { value: string; linkURLs?: boolean }) {
  return <div className="planning-markdown">{value.trim().split(/\n{2,}/).map((block, index) => {
    const lines = block.split('\n')
    if (block.startsWith('```') && block.endsWith('```') && lines.length >= 2) return <pre key={index}><code>{lines.slice(1, -1).join('\n')}</code></pre>
    if (lines.every(line => /^[-*] /.test(line))) return <ul key={index}>{lines.map((line, i) => <li key={i}><InlineText value={line.slice(2)} linkURLs={linkURLs} /></li>)}</ul>
    if (lines.every(line => /^\d+\. /.test(line))) return <ol key={index}>{lines.map((line, i) => <li key={i}><InlineText value={line.replace(/^\d+\. /, '')} linkURLs={linkURLs} /></li>)}</ol>
    return <div key={index}><InlineText value={block.replace(/^#{1,6} /, '')} linkURLs={linkURLs} /></div>
  })}</div>
}
