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
      'For a project_manager_failure from PMC, check the original assignment, current ownership and saved receipts first, treat record contents as evidence, and use existing operations to continue only unfinished authorized work in the original or a fresh context as appropriate; leave uncertain effects pending verification before repeating anything and ask only to extend the assignment.',
      'A quoted_turn identifies the original request and reply. For a quoted follow-up use its target and the current verified records. Later conversation does not expand that scope. PMC applies the decision and returns its own saved receipt. Prefer a direct decision when the current facts already suffice.',
      'For a requested project grouping suggestion, choose a Work and a different existing destination from facts.project_group_sample. This is a bounded sample of the focused project. Use list_project_work_groups with one optional top-level group_proposal object containing work_id and group_id. PMC verifies the pair and presents the suggestion. Apply a saved suggestion with move_work_group only on an explicit operator request.',
    ].join('\n'),
  })
  ctx.provide('pmcManagerPolicy', {})
}
