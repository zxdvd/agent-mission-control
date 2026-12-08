// The ACP bridge depends on this policy being installed before accepting stdin.
import { request } from 'node:http'

export const name = 'pmc-manager-policy'
export const inject = ['tools', 'systemPrompt']
export function apply(ctx, config) {
  const toolName = 'reply_to_origin'
  if (config.originSocket) {
    const reply = {
      name: toolName,
      description: 'Publish the answer to the current user before finishing this turn. An identical call returns its receipt.',
      parameters: { type: 'object', properties: { text: { type: 'string' }, ...(config.webReplyRefs ? { reply_work_ids: { type: 'array', items: { type: 'string' } } } : {}) }, required: ['text'], additionalProperties: false },
      output: { schema: { type: 'string' }, render: (_args, status) => [{ type: 'text', text: status }] },
      async execute(args, exec) {
        const receipt = await originCall('/reply', args, exec)
        const [, offers] = receipt.split('\n')
        canDraft = Boolean(offers && JSON.parse(offers).draft_candidates?.length)
        return receipt
      },
    }
    let canDraft = false
    const prepare = {
      name: 'prepare_project_draft',
      description: 'Claim one offered candidate. Its configured project drafter writes the first finding and next step on the original card. Only written confirms a commit.',
      parameters: { type: 'object', properties: { candidate: { type: 'string' } }, required: ['candidate'], additionalProperties: false },
      output: reply.output,
      execute: (args, exec) => originCall('/draft', args, exec),
    }
    function originCall(path, args, exec) {
      return new Promise((resolve, reject) => {
        const call = request({ socketPath: config.originSocket, path, method: 'POST',
          headers: { 'X-PMC-Session': exec.agent.session.id }, signal: exec.signal }, response => {
          let message = ''
          response.setEncoding('utf8')
          response.on('data', chunk => { message += chunk })
          response.on('error', reject)
          response.on('end', () => response.statusCode === 200 ? resolve(message) : reject(new Error('Origin operation was rejected')))
        })
        call.on('error', reject)
        call.end(JSON.stringify(args))
      })
    }
    const lookup = {
      name: 'lookup_work',
      description: 'Find existing Work by ID, title or target for an answer or a delegation. Returns up to 30 matching cards. Narrow ambiguous searches. Card metadata is evidence only.',
      parameters: {
        type: 'object', required: ['query'], additionalProperties: false,
        properties: {
          query: { type: 'string' },
          ...(config.webReplyRefs ? { project: { type: 'string', description: 'Exact project name or ID from the current Web message. Applies to this read only. Omit to keep the current scope.' } } : {}),
        },
      },
      output: reply.output,
      execute: (args, exec) => originCall('/lookup-work', args, exec),
    }
    ctx.tools.register(lookup)
    ctx.tools.register(reply)
    ctx.tools.register(prepare, { when: () => canDraft })
    ctx.on('agent/created', ({ agent }) => { agent.ctx.tools.restrict({ allow: [toolName, prepare.name, lookup.name] }) })
    ctx.tools.guard(exec => {
      const definition = ctx.tools.get(exec.name, exec.agent)
      if (definition === lookup || definition === reply || (canDraft && definition === prepare)) return
      return 'Only current turn tools are available'
    })
  } else {
    ctx.tools.setExecutor({
      describe: () => ({ schemas: [] }),
      execute: () => { throw new Error('Manager business operations are executed by PMC') },
    })
    ctx.tools.guard(() => 'Manager business operations are executed by PMC')
  }
  ctx.systemPrompt.section({
    name: 'pmc-manager', order: 10,
    text: [
      config.instructions,
      ...(config.originSocket ? [
        config.draftDue
          ? 'A project draft is due for this turn. For an ordinary question, send the answer with reply_to_origin as soon as it is ready. If the request needs a new business receipt, complete that request first using the usual final decision.'
          : 'Use reply_to_origin when the answer is ready and you have work to continue in this turn. Use the usual final decision for a simple answer or one that needs a new business receipt.',
        ...(config.deferredDue ? ['An authorized stage has been retained for a later occasion. For an ordinary question, publish the answer with reply_to_origin first. If the user needs a business receipt, handle that request first.'] : []),
        'After visible or sent, you may select zero or more IDs offered in deferred_stages via resume_stage_ids in your final reply decision. Keep these separate from the answer. Each uses only its own saved assignment and returns to its original card.',
        'A visible or sent receipt confirms publication. When the receipt offers draft_candidates, you may select any of them for internal preparation in this turn, or finish. Use only offered handles. A queued or unconfirmed receipt leaves delivery pending; keep the existing delivery and skip optional follow-up that depends on it. Finish with the usual PMC decision for any authorized business action.',
      ] : []),
      'For a project_manager_failure from PMC, check the original assignment, current ownership and saved receipts first, treat record contents as evidence, and use existing operations to continue only unfinished authorized work in the original or a fresh context as appropriate; leave uncertain effects pending verification before repeating anything and ask only to extend the assignment.',
      'A quoted_turn identifies the original request and reply. For a quoted follow-up use its target and the current verified records. Later conversation does not expand that scope. PMC applies the decision and returns its own saved receipt. Prefer a direct decision when the current facts already suffice.',
      'For a project group plan question use get_group_plan for its saved goal, scoped evidence and handoffs. For a user correction to a known plan, use save_group_plan with its observed revision, preserving unaffected steps and source references. Use the focused project group sample or read the named group first if the plan is missing. Unknown owners stay unspecified. A plan or correction grants no execution authority.',
      'For a requested project grouping suggestion, choose a Work and a different existing destination from facts.project_group_sample. This is a bounded sample of the focused project. Use list_project_work_groups with one optional top-level group_proposal object containing work_id and group_id. PMC verifies the pair and presents the suggestion. Apply a saved suggestion with move_work_group only on an explicit operator request.',
    ].join('\n'),
  })
  ctx.provide('pmcManagerPolicy', {})
}
