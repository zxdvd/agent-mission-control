import { readFileSync } from 'node:fs'

export const name = 'pmc-conversation'
export const inject = ['agentDefaultModel', 'llm']

export function apply(ctx) {
  void requestDecision(ctx).then(
    text => process.stdout.write('PMC_CONVERSATION ' + JSON.stringify(text) + '\n', () => process.exit(0)),
    () => process.exit(70),
  )
}

async function requestDecision(ctx) {
  await ctx.get('loader')?.await()
  const input = JSON.parse(readFileSync(0, 'utf8'))
  const selection = ctx.agentDefaultModel.currentSelection()
  let text = ''
  let completed = false
  // Call the authenticated model service directly. This code never creates or
  // resumes an Agent, assembles tool definitions, or handles tool calls.
  for await (const part of ctx.llm.stream({
    ...selection,
    ...(input.model ? { model: input.model } : {}),
    ...(input.effort ? { reasoningEffort: input.effort } : {}),
    system: input.system,
    messages: [{ role: 'user', content: [{ type: 'text', text: input.user }] }],
    maxTokens: 4096,
  })) {
    if (part.type === 'text-delta') {
      text += part.text
      if (Buffer.byteLength(text, 'utf8') > 64 * 1024) throw new Error('output too long')
    }
    if (part.type === 'tool-call-delta' || (part.type === 'block-start' && part.blockType === 'tool-call') ||
        (part.type === 'block-end' && part.block?.type === 'tool-call')) {
      throw new Error('tool output rejected')
    }
    if (part.type === 'finish') {
      if (part.reason.kind !== 'stop') throw new Error('request did not finish')
      completed = true
    }
  }
  if (!completed) throw new Error('missing completion')
  return text
}
