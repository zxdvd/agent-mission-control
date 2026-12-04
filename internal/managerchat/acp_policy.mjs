// The ACP bridge depends on this policy being installed before accepting stdin.
export const name = 'pmc-manager-policy'
export const inject = ['tools', 'systemPrompt']
export function apply(ctx, config) {
  ctx.tools.setExecutor({
    describe: () => ({ schemas: [] }),
    execute: () => { throw new Error('Manager business operations are executed by PMC') },
  })
  ctx.tools.guard(() => 'Manager business operations are executed by PMC')
  ctx.systemPrompt.section({
    name: 'pmc-manager', order: 10,
    text: [
      config.instructions,
      'A quoted_turn identifies the original request and reply. For a quoted follow-up use its target and the current verified records. Later conversation does not expand that scope. PMC applies the decision and returns its own saved receipt. Prefer a direct decision when the current facts already suffice.',
      'For a requested project grouping suggestion, choose a Work and a different existing destination from facts.project_group_sample. This is a bounded sample of the focused project. Use list_project_work_groups with one optional top-level group_proposal object containing work_id and group_id. PMC verifies the pair and presents the suggestion. Apply a saved suggestion with move_work_group only on an explicit operator request.',
    ].join('\n'),
  })
  ctx.provide('pmcManagerPolicy', {})
}
