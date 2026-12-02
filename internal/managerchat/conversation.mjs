export const name = 'pmc-conversation'
export const inject = ['agentDefaultModel', 'llm']

class ConversationFailure extends Error {
  constructor(code) {
    super(code)
    this.code = code
  }
}

export function apply(ctx) {
  void requestDecision(ctx).then(
    text => process.stdout.write('PMC_CONVERSATION ' + JSON.stringify(text) + '\n', () => process.exit(0)),
    error => {
      const code = error instanceof ConversationFailure ? error.code : 'provider_error'
      process.stdout.write('PMC_CONVERSATION_ERROR ' + JSON.stringify(code) + '\n', () => process.exit(70))
    },
  )
}

async function readInput() {
  const chunks = []
  try {
    // DSH may have initialized stdin as nonblocking. Wait for EOF and decode
    // after concatenating so a multibyte character can cross chunk boundaries.
    for await (const chunk of process.stdin) chunks.push(typeof chunk === 'string' ? Buffer.from(chunk) : chunk)
  } catch {
    throw new ConversationFailure('input_read_failed')
  }
  try {
    const input = JSON.parse(Buffer.concat(chunks).toString('utf8'))
    if (typeof input?.system === 'string' && typeof input?.user === 'string' &&
        (input.model === undefined || typeof input.model === 'string') &&
        (input.effort === undefined || typeof input.effort === 'string')) return input
  } catch {
    // The input itself is private, including the JSON parse error's excerpt.
  }
  throw new ConversationFailure('invalid_input')
}

function providerFailure(failure) {
  if (failure?.code === 'CONTEXT_WINDOW_EXCEEDED') return 'provider_context_limit'
  const status = failure?.status
  if (Number.isInteger(status) && status >= 400 && status <= 599) {
    if (status === 401 || status === 403) return 'provider_auth'
    if (status === 429) return 'provider_rate_limit'
    return status >= 500 ? 'provider_server' : 'provider_rejected'
  }
  // Some adapters retain a typed DSH code but omit the original HTTP status.
  switch (failure?.code) {
    case 'AUTH': return 'provider_auth'
    case 'MISSING_CREDENTIAL': return 'provider_credentials_missing'
    case 'RATE_LIMIT': return 'provider_rate_limit'
    case 'SERVER': return 'provider_server'
    case 'INVALID_REQUEST': return 'provider_rejected'
    default: return 'provider_error'
  }
}

async function requestDecision(ctx) {
  try {
    await ctx.get('loader')?.await()
  } catch {
    throw new ConversationFailure('model_setup_failed')
  }
  const input = await readInput()
  let selection
  try {
    selection = ctx.agentDefaultModel.currentSelection()
  } catch {
    throw new ConversationFailure('model_setup_failed')
  }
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
      if (Buffer.byteLength(text, 'utf8') > 64 * 1024) throw new ConversationFailure('output_limit')
    }
    if (part.type === 'tool-call-delta' || (part.type === 'block-start' && part.blockType === 'tool-call') ||
        (part.type === 'block-end' && part.block?.type === 'tool-call')) {
      throw new ConversationFailure('tool_output')
    }
    if (part.type === 'finish') {
      const reason = part.reason
      switch (reason?.kind) {
        case 'stop': break
        case 'tool-calls': throw new ConversationFailure('tool_output')
        case 'max-tokens': throw new ConversationFailure('output_limit')
        case 'aborted': throw new ConversationFailure('provider_aborted')
        case 'error': throw new ConversationFailure(providerFailure(reason.failure))
        default: throw new ConversationFailure('model_incomplete')
      }
      completed = true
    }
  }
  if (!completed) throw new ConversationFailure('model_incomplete')
  return text
}
