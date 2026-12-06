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
      parameters: { type: 'object', properties: { text: { type: 'string' } }, required: ['text'], additionalProperties: false },
      output: { schema: { type: 'string' }, render: (_args, status) => [{ type: 'text', text: status }] },
      execute(args, exec) {
        return new Promise((resolve, reject) => {
          const call = request({ socketPath: config.originSocket, path: '/reply', method: 'POST',
            headers: { 'X-PMC-Session': exec.agent.session.id }, signal: exec.signal }, response => {
            let message = ''
            response.setEncoding('utf8')
            response.on('data', chunk => { message += chunk })
            response.on('error', reject)
            response.on('end', () => response.statusCode === 200 ? resolve(message) : reject(new Error('Origin reply was rejected')))
          })
          call.on('error', reject)
          call.end(JSON.stringify(args))
        })
      },
    }
    ctx.tools.register(reply)
    ctx.on('agent/created', ({ agent }) => { agent.ctx.tools.restrict({ allow: [toolName] }) })
    ctx.tools.guard(exec => exec.name === toolName && ctx.tools.get(toolName, exec.agent) === reply ? undefined : 'Only the current origin reply is available')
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
      ...(config.originSocket ? ['Use reply_to_origin when the answer is ready and you have work to continue in this turn. Use the usual final decision for a simple answer or one that needs a new business receipt. A visible or sent receipt confirms publication. A queued or unconfirmed receipt leaves delivery pending; keep the existing delivery and skip optional follow-up that depends on it. Finish with the usual PMC decision for any authorized business action.'] : []),
      'For a project_manager_failure from PMC, check the original assignment, current ownership and saved receipts first, treat record contents as evidence, and use existing operations to continue only unfinished authorized work in the original or a fresh context as appropriate; leave uncertain effects pending verification before repeating anything and ask only to extend the assignment.',
      'A quoted_turn identifies the original request and reply. For a quoted follow-up use its target and the current verified records. Later conversation does not expand that scope. PMC applies the decision and returns its own saved receipt. Prefer a direct decision when the current facts already suffice.',
      'For a requested project grouping suggestion, choose a Work and a different existing destination from facts.project_group_sample. This is a bounded sample of the focused project. Use list_project_work_groups with one optional top-level group_proposal object containing work_id and group_id. PMC verifies the pair and presents the suggestion. Apply a saved suggestion with move_work_group only on an explicit operator request.',
    ].join('\n'),
  })
  ctx.provide('pmcManagerPolicy', {})
}
