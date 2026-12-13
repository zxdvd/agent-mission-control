// 只把回复明确引用的文本材料做成入口。HTTP 原链接优先，网页和服务使用同一分词。
export function references(text: string) {
  return text.split(/(https?:\/\/[^\s<>"'）)\]，。；、]+|(?<![\w./~:-])(?:\.\.?\/|\/)?(?:[\p{L}\p{N}_.+-]+\/)*[\p{L}\p{N}_.+-]+\.(?:jsonl?|csv|tsv|md|txt|log|diff|patch)(?![\w/.-]))/gu)
}
