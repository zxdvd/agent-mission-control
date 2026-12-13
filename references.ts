// 先整体识别 Markdown 链接。标题即使长得像路径，也不代表回复引用了那个文件。
const tokens = /(\[[^\]\n]+\]\([^\n)]+\)|https?:\/\/[^\s<>"'）)\]，。；、]+|(?<![\w./~:-])(?:\.\.?\/|\/)?(?:[\p{L}\p{N}_.+-]+\/)*[\p{L}\p{N}_.+-]+\.\w+(?![\w/.-]))/gu
const report = /\.(?:jsonl?|csv|tsv|md|txt|log|diff|patch)$/i

export function references(text: string) {
  return text.split(tokens).map((raw, i) => {
    if (!(i % 2)) return raw
    const link = raw.match(/^\[([^\]]+)\]\((.+)\)$/)
    const target = (link?.[2] ?? raw).replace(/^<(.+)>$/, '$1')
    const label = link?.[1]
    if (/^https?:\/\//.test(target)) return { url: target, label }
    const file = target.replace(/(?::\d+(?::\d+)?|#L\d+(?:-L\d+)?)$/, '')
    if (!report.test(file) || /^[a-z][\w+.-]*:/i.test(file)) return raw
    return { file, label: label || file, raw }
  })
}
