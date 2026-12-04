import type { Row } from './shared'

type Patch = { change: string; number: string; head: string; artifact: string; link: string }

function onlyValue(values: string[]) {
  const distinct = new Set(values)
  return distinct.size === 1 ? values[0] : ''
}

// Highlights have no revision field. Only accept an unambiguous, explicitly named patch and full commit.
function receiptPatch(row: Row): Patch | undefined {
  if (row.kind !== 'result' && row.kind !== 'highlight') return
  const text = String(row.summary || '')
  const change = onlyValue(Array.from(text.matchAll(/\bCR\s*#?\s*(\d+)\b/gi), m => m[1]))
  const number = onlyValue(Array.from(text.matchAll(/(?:\bPS|\bpatch\s*set|补丁)\s*#?\s*(\d+)\b/gi), m => m[1]))
  const commits = Array.from(text.matchAll(/\b[0-9a-f]{40}\b/gi), m => m[0].toLowerCase())
  const head = onlyValue(commits)
  if (!change || !number || !head || !/(?:\bhead|\bcommit|\bsha|提交)\s*[:：=]\s*`?[0-9a-f]{40}\b/i.test(text)) return
  const urls = Array.from(text.matchAll(/https?:\/\/[^\s<>()\[\]`，。；]+/gi), m => m[0]).filter(url => url.includes('/+/'))
  const link = onlyValue(urls)
  if (urls.length && (!link || !link.endsWith('/+/' + change + '/' + number))) return
  const artifact = row.target_type === 'artifact' ? row.target_id : ''
  if (artifact || link) return { change, number, head, artifact, link }
}

function samePatch(a: Patch, b: Patch) {
  if (a.change !== b.change || a.number !== b.number || a.head !== b.head) return false
  if (a.link && b.link && a.link !== b.link) return false
  if (a.artifact && b.artifact) return a.artifact === b.artifact
  return Boolean(a.link && a.link === b.link)
}

export function resultGroups(rows: Row[]) {
  const groups: { rows: Row[]; patches: Patch[] }[] = []
  for (const row of rows) {
    const patch = receiptPatch(row)
    const last = groups.at(-1)
    if (patch && last?.patches.length && last.patches.every(previous => samePatch(previous, patch))) {
      last.rows.push(row)
      last.patches.push(patch)
    } else {
      groups.push({ rows: [row], patches: patch ? [patch] : [] })
    }
  }
  return groups
}

// Remove machine-only lines, not business prose: scope and negative results can use any wording.
export function resultPreview(row: Row) {
  const { first, note } = textPreview([row.completion_note, row.summary].filter(Boolean).join('\n'))
  return { first: first || '查看成果原文', note }
}

export function recordLine(text: string | undefined) {
  const prose = (text || '').split(/^[ \t]*```[^\n]*$/m)
    .filter((_, index) => index % 2 === 0).join('\n')
    .replace(/^[ \t]*(?:=== (?:RUN|PAUSE|CONT)\s|--- (?:PASS|FAIL|SKIP):|(?:ok|FAIL)\s+\S+\s+\d+(?:\.\d+)?s\b).*$/gm, '')
    .replace(/\b(?:[A-Za-z]+_[0-9a-f]{16}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})\b/gi, '标识')
  return textPreview(prose).first
}

function textPreview(text: string) {
  const sentences = text.split(/\r?\n|(?<=[。！？])\s*/u)
    .map(line => line.trim().replace(/^(?:#{1,6}|[-*])\s+/, '')
      .replace(/\[([^\]]+)\]\(https?:\/\/[^)]+\)/g, '$1').replace(/\*\*|`/g, '')
      .replace(/https?:\/\/[^\s，。；）)]+/g, '链接')
      .replace(/\b[0-9a-f]{40}\b|\bR_[0-9a-f]{16}\b/gi, '标识')
      .replace(/(?:^|\s)\/(?:[^\s/，。；]+\/)+[^\s，。；]*/g, ' 文件').trim())
    .filter(line => line && !/^(?:(?:head|commit|sha|run|执行|提交|补丁|证据|路径)\s*[:：]?\s*)?(?:标识|链接|文件)$/i.test(line))
  const cleaned = [...new Set(sentences)].join('\n')
  const characters = Array.from(cleaned)
  const limit = 120
  const preview = characters.length > limit ? characters.slice(0, limit - 1).join('').trimEnd() + '…' : cleaned
  const [first, ...notes] = preview.split('\n')
  return { first, note: notes.join(' ') }
}
