export function recordLine(text: string | undefined) {
  const prose = (text || '').split(/^[ \t]*```[^\n]*$/m)
    .filter((_, index) => index % 2 === 0).join('\n')
    .replace(/^[ \t]*(?:=== (?:RUN|PAUSE|CONT)\s|--- (?:PASS|FAIL|SKIP):|(?:ok|FAIL)\s+\S+\s+\d+(?:\.\d+)?s\b).*$/gm, '')
    .replace(/\b(?:[A-Za-z]+_[0-9a-f]{16}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})\b/gi, '标识')
  const sentences = prose.split(/\r?\n|(?<=[。！？])\s*/u)
    .map(line => line.trim().replace(/^(?:#{1,6}|[-*])\s+/, '')
      .replace(/\[([^\]]+)\]\(https?:\/\/[^)]+\)/g, '$1').replace(/\*\*|`/g, '')
      .replace(/https?:\/\/[^\s，。；）)]+/g, '链接')
      .replace(/\b[0-9a-f]{40}\b|\bR_[0-9a-f]{16}\b/gi, '标识')
      .replace(/(?:^|\s)\/(?:[^\s/，。；]+\/)+[^\s，。；]*/g, ' 文件').trim())
    .filter(line => line && !/^(?:(?:head|commit|sha|run|执行|提交|补丁|证据|路径)\s*[:：]?\s*)?(?:标识|链接|文件)$/i.test(line))
  const characters = Array.from(sentences[0] || '')
  return characters.length > 120 ? characters.slice(0, 119).join('').trimEnd() + '…' : characters.join('')
}

const evidenceLink = /(\[[^\]\n]+\]\([^\s)]+\)|https?:\/\/[^\s<>"`。，；！？（）)]+)/g
const runReference = /\b(?:(?:Manager|Worker)[ \t]+)?Run(?:[ \t]+ID)?(?:[ \t]*[:：][ \t]*|[ \t]+)`?R_[0-9a-f]{16}\b`?(?:[ \t]+attempt[ \t]+\d+(?:[ \t]+(?:queued|starting|running|finished|failed|cancelled|unknown)\b)?)?/gi
const recordReference = /(?:\b(?:Artifact|Work|Input|Pending|Event|Update|Verification)(?:[ \t]+ID)?[ \t]*[:：]?[ \t]*|(?:产物|输入)[ \t]*[:：]?[ \t]*)?`?\b(?:A|AT|E|M|P|R|S|Ssn|U|V|W)_[0-9a-f]{16}\b`?/gi
const revisionReference = /\b(?:head|base|commit|revision|sha)(?:[ _-]+(?:sha|revision))?[ \t]*[:：=]?[ \t]*`?(?:[0-9a-f]{40}|[0-9a-f]{64})\b`?/gi
const diagnosticOnly = /^[\s,，、;；·|/]*(?:(?:pipeline|流水线)[ \t]*[:：=]?[ \t]*#?\d+)?[\s,，、;；·|/]*$/i

// Work previews elide typed references in prose. The source records and link
// destinations still carry the exact references for evidence and diagnosis.
export function workPreviewText(value: string | undefined) {
  return (value || '').split(/\r?\n/).map(line => {
    const prose = line.split(evidenceLink).map((part, index) => {
      if (index % 2) return part
      const cleaned = part.replace(runReference, '').replace(recordReference, '').replace(revisionReference, '')
      return cleaned === part ? part : cleaned.replace(/([（(])[ \t]*[,，][ \t]*/g, '$1')
    }).join('')
    if (diagnosticOnly.test(prose)) return ''
    if (prose === line) return line
    return prose.replace(/[（(][ \t,，;；、·|/]*(?:[)）]|$)/g, '')
      .replace(/^[ \t]*[·、,，;；|]+[ \t]*|[ \t]+[·、,，;；|]+[ \t]*$/g, '')
      .replace(/[ \t]+(?=[。！？；，、,.!?;：:)）])/g, '').trimEnd()
  }).join('\n').trim()
}

export function workPreviewLine(value: string | undefined) {
  return recordLine(workPreviewText(value))
}

export function workBackgroundPreview(value: string) {
  const [paragraph] = value.split(/\n{2,}/, 1)
  const prefix = [...paragraph].slice(0, 100).join('')
  if (prefix === value) return value
  const crossingLink = [...paragraph.matchAll(evidenceLink)].find(link => link.index < prefix.length && link.index + link[0].length > prefix.length)
  const end = crossingLink ? crossingLink.index + crossingLink[0].length : prefix.length
  return paragraph.slice(0, end).trimEnd() + '…'
}
