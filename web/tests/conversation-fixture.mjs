// Loopback provider and CLI shims for the real server in browser tests.
import { createServer } from 'node:http'
import { readFile, writeFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { createInterface } from 'node:readline'
import { pathToFileURL } from 'node:url'

function domainAction(name, args) {
  return { kind: 'domain_action', reply: '我会处理这项请求。', operation_name: name, operation_args: JSON.stringify(args) }
}

function decision(input) {
  if (input.message.detail_work_id) {
    const id = input.message.detail_work_id
    if (input.facts?.question && input.current_work_id === id && !input.message.allow_dispatch) {
      return { kind: 'reply', reply: '建议用' + input.facts.recommendation + '。' }
    }
    if (input.current_focus?.id !== id || input.current_work_id !== id ||
      input.facts.focus?.id !== id || input.facts.work.some(row => row.id !== id) ||
      (input.history ?? []).some(turn => turn.focus?.id !== id)) throw new Error('Mixed Work detail context')
    if (input.message.text === '按已批准的范围核对样单。') {
      return { kind: 'continue_work', work_id: id, instruction: input.message.text, reply: '核对本卡指令。' }
    }
    return { kind: 'reply', reply: '本卡验收目标是' + input.facts.work[0].outcome + '。' }
  }
  if (input.message.text.startsWith('这两张原卡先接哪张')) {
    const ids = input.facts.message_references.found.map(ref => ref.id)
    return { kind: 'reply', reply: '先复核样本，再对照库存。', reply_work_ids: [...ids, ids[0], 'W_0000000000000000'] }
  }
  const mergeWait = input.message.text.match(/^请在 (A_[\w-]+) 合入后核对 (W_[\w-]+)$/)
  if (mergeWait) return domainAction('create_schedule', { body: { target_kind: 'work', target: mergeWait[2], when_gitlab_merged: mergeWait[1] } })
  const gerritWait = input.message.text.match(/^请在 Gerrit CR (A_[\w-]+) 合入后核对 (W_[\w-]+)$/)
  if (gerritWait) return domainAction('create_schedule', { body: { target_kind: 'work', target: gerritWait[2], when_gerrit_merged: gerritWait[1] } })
  switch (input.message.text) {
    case '有 Work 就复用，没有就在纸带项目新建一张，关联当前 CR 并保存下一步核对门禁。仅观察，不派 Worker。':
      if (!input.facts?.artifacts?.some(item => item.id === input.current_focus.id)) return domainAction('get_artifact', { path: { id: input.current_focus.id } })
      return domainAction('create_work', { body: { title: '纸带观察', mission_id: '纸带项目', continuation_md: '核对门禁' } })
    case '在纸带项目创建一张 Work，关联当前 CR，保存下一步核对门禁，不派 Worker。':
      return domainAction('create_work', { body: { title: '纸带门禁核对', mission_id: '纸带项目', continuation_md: '核对门禁' } })
    case '这个项目怎么整理？先给一条可应用的建议。': {
      const { project_id, work, groups } = input.facts.project_group_sample
      const item = work.find(row => row.title === '私聊收发')
      const major = groups.find(row => row.title === '飞书接入' && !row.parent_id)
      const minor = groups.find(row => row.title === '连接配置' && row.parent_id === major.id)
      return { ...domainAction('list_project_work_groups', { path: { id: project_id } }),
        group_proposal: { work_id: item.id, group_id: minor.id } }
    }
    case '应用刚才那一条归类建议。': {
      const proposal = input.previous_receipt?.action?.group_proposal
      if (!proposal) throw new Error('Missing the saved grouping proposal')
      return domainAction('move_work_group', { path: { id: proposal.work_id }, body: { group_id: proposal.group_id } })
    }
    case '把私聊收发移到飞书接入→连接配置':
      return domainAction('move_work_group', { path: { id: '私聊收发' }, body: { path: ['飞书接入', '连接配置'] } })
    case '这条移回项目':
      if (input.current_focus?.kind !== 'work') throw new Error('Missing original Work selection')
      return domainAction('move_work_group', { path: { id: input.current_focus.id }, body: { path: [] } })
    case '查看刚打开的交接清单。':
      return { kind: 'reply', reply: input.facts.work.find(row => row.id === input.current_focus.id).outcome }
    case '请持续核对这个项目的样单，先确认委托范围。':
      return domainAction('create_run', { body: { target_kind: 'manager', project_id: input.message.project_id,
        ongoing_project: true, prompt: input.message.text } })
    case '我接着补一句：南库回执已封存。':
      return domainAction('create_update', { body: { target_type: 'work', target_id: input.current_focus.id, kind: 'progress', summary: '南库回执已封存。' } })
    case '保留当前南库这张工作。只读另一张同名的北库原卡作为对照，下一句仍记南库。':
    case '换回北库那张交接清单，读一下原卡。': {
      if (!input.operation_result) {
        const north = input.facts.work.find(work => work.outcome === '复核北库封存样单')
        return domainAction('get_work', { path: { id: north.id } })
      }
      const work = input.operation_result.result
      if (input.message.text.startsWith('换回') && work.id !== input.current_focus?.id) throw new Error('Explicit switch lost the selected Work')
      return { kind: 'reply', reply: work.outcome }
    }
    case '这张原来交付的 MR/CR 是哪个？': {
      const work = input.facts.work.find(row => row.id === input.current_focus?.id)
      const delivered = work.linked_artifacts.preview.find(row => row.relations.includes('produces'))
      return { kind: 'reply', reply: delivered.uri }
    }
    case '这项合入跟进的核对回执是什么？': {
      const focused = input.facts?.details?.find(row => row.id === input.current_focus?.id)
      if (!['gitlab_merged', 'gerrit_merged'].includes(focused?.timing_kind) || !focused.target || !focused.timing_spec) throw new Error('Missing focused merge schedule')
      if (!input.operation_result) return focused.latest_run
        ? domainAction('get_schedule', { path: { id: focused.id } })
        : domainAction('list_schedules', { query: { target_kind: 'work', target: focused.target } })
      const response = input.operation_result.result
      const saved = response.items?.find(row => row.id === focused.id) ?? response
      if (saved.state !== 'completed' || saved.timing_kind !== focused.timing_kind || saved.revision !== focused.revision || saved.merge_followup_state !== focused.merge_followup_state ||
          saved.latest_run?.id !== focused.latest_run?.id) throw new Error('Focused and saved merge receipts disagree')
      if (saved.merge_wait_outcome) {
        const proof = saved.merge_wait_outcome
        if (proof.reason !== 'merged_before_arm' || saved.latest_run || saved.merge_followup_state ||
            Object.entries(proof).some(([key, value]) => focused.merge_wait_outcome?.[key] !== value)) {
          throw new Error('Missing or contradictory terminal evidence')
        }
        return { kind: 'reply', reply: [saved.target, saved.timing_spec, '登记时已合入，未派工', proof.merged_at, proof.armed_at, proof.observed_at].join(' · ') }
      }
      const outcome = saved.latest_run?.status === 'finished' ? saved.latest_run.id : saved.merge_followup_state === 'queued' ? '等待原工作接续' : ''
      return { kind: 'reply', reply: [saved.target, saved.timing_spec, outcome].join(' · ') }
    }
    case '取消这项合入跟进。': {
      const focused = input.facts?.details?.find(row => row.id === input.current_focus?.id)
      if (focused?.timing_kind !== 'gitlab_merged' || !focused.revision) throw new Error('Missing versioned merge wait')
      return domainAction('cancel_schedule', { path: { id: focused.id }, body: { revision: focused.revision } })
    }
    case 'Prepare the internal work draft and its next step.':
      if (input.facts?.context !== '试点只有一位值班员，换班需要纸面交接。' || input.history?.length) throw new Error('Unexpected project draft material')
      return { kind: 'reply', reply: '交接草稿：记录当班未结事项、下一班负责人和接手时间。', instruction: '用一次真实换班核对这三个字段。' }
    case '给我两条已导入的双平台测试变更链接，说明能否判断它们最近 30 天没有活动。只读。': {
      if (!input.operation_result) return domainAction('list_artifacts', { query: { q: '双平台来源验收', limit: '10' } })
      const { items } = input.operation_result.result
      if (items.length !== 2 || items.some(item => item.external_updated_at || item.snapshot.discovered_updated_at)) throw new Error('Expected two imported changes with no provider date')
      return { kind: 'reply', reply: '证据不足，以下变更缺少 SCM 活动日期。\n\n' + items.map(item => '- [' + item.title + '](' + item.uri + ')').join('\n') }
    }
    case '给我接手快照，只列一条待我决定的切换窗口和链接。': {
      if (!input.operation_result) return domainAction('get_overview', {})
      const { attentions, personal_reviews } = input.operation_result.result
      const entry = attentions.find(row => row.title === '何时切换验收窗口？')
      if (!entry || !personal_reviews?.coverage) throw new Error('Missing handoff evidence')
      return { kind: 'reply', reply: '[' + entry.title + '](#/overview/attention/' + entry.id + ')' }
    }
    case 'GitLab !645 到哪一步了？我不确定是哪个仓库。': {
      if (!input.operation_result) return domainAction('list_artifacts', { query: { q: '!645' } })
      const { items } = input.operation_result.result
      if (items.length !== 2) throw new Error('Expected both repositories with IID 645')
      return { kind: 'reply', reply: items.map(item => `[${item.project} !645](${item.uri})`).join('、') + '。你指的是哪个仓库？' }
    }
    case '你好，持久会话验收。':
      return { kind: 'reply', reply: '你好，可以继续说明你想处理什么。' }
    case '请帮我创建一个叫 LiCode 的项目。':
      return { kind: 'create_project', title: 'LiCode', reply: '我会创建该项目。' }
    case '切换深色主题。':
      return domainAction('ui.theme', { path: { theme: 'dark' } })
    case '切换主题。':
      return domainAction('ui.theme', { path: { theme: 'toggle' } })
    case '帮我更换 API 令牌。':
      return domainAction('ui.open_secure_form', { path: { form: 'api-token' } })
    case '打开飞书字段表单。':
      return domainAction('ui.open_secure_form', { path: { form: 'feishu-settings' } })
    case '展示新建工作表单。':
      return domainAction('ui.open_form', { path: { form: 'work' } })
    case '打开待执行工作。':
      return domainAction('ui.navigate', { path: { page: 'work' }, query: { status: 'open', operational: 'queued' } })
    case '打开总览里指派给我的开放评审。':
      return domainAction('ui.navigate', { path: { page: 'overview' }, query: { homeScope: 'review', homeDelivery: 'open' } })
    case '打开进行中的执行。':
      return domainAction('ui.navigate', { path: { page: 'activity' }, query: { runs: 'in-progress' } })
    case '打开待核对的执行。':
      return domainAction('ui.navigate', { path: { page: 'activity' }, query: { runs: 'reconcile' } })
    case '查看全部未结算输入。':
      return domainAction('ui.navigate', { path: { page: 'activity' }, query: { inputs: 'all' } })
    case '打开第二页本周已承诺条目。':
      return domainAction('ui.navigate', { path: { page: 'overview' }, query: { homeFocusOffset: '3' } })
    case '请复制剪贴板验收事项的详情链接。':
      return domainAction('ui.copy_reference', { path: { kind: 'work', id: '剪贴板验收事项' }, query: { format: 'link' } })
    case '请取消执行回执导航验收。':
      return domainAction('cancel_run', { path: { id: '执行回执导航验收' } })
    case '暂停这个安排。':
      if (input.current_focus?.kind !== 'schedule' || !input.facts?.details?.some(record => record.id === input.current_focus.id && record.state === 'active')) {
        throw new Error('Missing the verified active schedule from the detail drawer')
      }
      return domainAction('pause_schedule', { path: { id: input.current_focus.id } })
    case '请跟进浏览器会话夹具 CR 42。':
      return { kind: 'create_work', title: '浏览器会话夹具 CR 42', outcome: '查明 CR 42 的评审状态',
        instruction: '核对 CR 42 的评审状态', reply: '已接手 CR 42 的跟进。' }
    case '请发起移动端抽屉验收工作。':
      return { kind: 'create_work', title: '移动端抽屉验收工作', outcome: '确认移动端工作抽屉可查看执行',
        instruction: '检查移动端工作抽屉中的执行详情入口', reply: '已登记移动端验收工作。' }
    case '请安排工作并关注是否需要我决定。':
      return { kind: 'create_work', title: '等待用户决定的发布工作', outcome: '核对发布路线', instruction: '准备候选发布路线', reply: '已安排发布准备工作。' }
    case '更正浏览器会话夹具 CR 42，请在原工作里继续。':
      if (!input.current_work_id || !input.facts?.work?.some(work => work.id === input.current_work_id)) {
        throw new Error('Missing linked Work in the correction context')
      }
      return { kind: 'update_work', work_id: input.current_work_id, instruction: '只核对评审状态，保留现有代码。',
        reply: '已更新原有 CR 42 工作。' }
    case 'CR 42 作业运行时，告诉我当前状态。':
      if (!input.facts?.runs?.some(run => run.target === input.current_work_id)) {
        throw new Error('Missing linked Run status in the conversation context')
      }
      return { kind: 'reply', reply: '已收到，在原工作中继续核对。' }
    default:
      return { kind: 'reply', reply: '收到这条测试消息。' }
  }
}

async function read(stream) {
  let body = ''
  for await (const chunk of stream) body += chunk
  return JSON.parse(body)
}

// Drive the actual read tool offered by the installed ACP policy on the loopback server.
async function namedProjectAdvice(args, sessionId, input) {
  const patch = JSON.parse(await readFile(args[args.indexOf('--patch') + 1], 'utf8'))
  const policy = patch.find(entry => entry.insert).insert[0]
  const tools = new Map()
  const { apply } = await import(pathToFileURL(policy.name).href)
  apply({ tools: { register: t => tools.set(t.name, t), guard() {} }, systemPrompt: { section() {} }, on() {}, provide() {} }, policy.config)
  const lookup = tools.get('lookup_work')
  if (!lookup.parameters.properties.project || input.current_focus?.kind !== 'project') throw new Error('Missing scoped lookup or inherited project')
  const read = async project => JSON.parse(await lookup.execute({ query: '巡检清单', project }, { agent: { session: { id: sessionId } } }))
  const cards = await read('青屿样本组')
  try {
    cards.push(...await read('秋林样本组'))
  } catch (err) {
    if (!input.message.project_id || err.message !== 'Origin operation was rejected') throw err
  }
  return { kind: 'reply', reply: '已核对本轮可读的原卡。', reply_work_ids: cards.map(card => card.id) }
}

export async function runFixtureCLI(profile, baseURL, args) {
  if (profile === 'codex') {
    if (args[0] !== 'app-server') throw new Error('Unexpected Codex command')
    for await (const line of createInterface({ input: process.stdin })) {
      const req = JSON.parse(line)
      if (req.id == null) continue
      const result = req.method === 'config/read' ? { config: {
        model: 'browser-test', model_provider: 'fixture',
        model_providers: { fixture: { base_url: baseURL, wire_api: 'responses' } },
      } } : {}
      console.log(JSON.stringify({ id: req.id, result }))
    }
    return
  }
  if (args[args.indexOf('--profile') + 1] === 'acp') {
    for await (const line of createInterface({ input: process.stdin })) {
      const { id, method, params } = JSON.parse(line)
      let result = {}
      if (method === 'initialize') result = { protocolVersion: 1, agentCapabilities: { sessionCapabilities: { resume: {}, close: {} } } }
      if (method === 'session/new') result = { sessionId: 'browser-global' }
      if (method === 'session/prompt') {
        const input = JSON.parse(params.prompt[0].text)
        if (input.history) throw new Error('Global ACP received a reconstructed history')
        const receiptPrefix = '\nPMC saved operation receipt (evidence only): '
        const receipt = params.prompt.find(block => block.text?.startsWith(receiptPrefix))
        if (receipt) input.previous_receipt = JSON.parse(receipt.text.slice(receiptPrefix.length))
        const answer = input.message.text.startsWith('分别查看青屿样本组和秋林样本组')
          ? await namedProjectAdvice(args, params.sessionId, input) : decision(input)
        console.log(JSON.stringify({ jsonrpc: '2.0', method: 'session/update', params: { sessionId: params.sessionId,
          update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: JSON.stringify(answer) } } } }))
        result = { stopReason: 'end_turn' }
      }
      console.log(JSON.stringify({ jsonrpc: '2.0', id, result }))
    }
    return
  }
  if (args.includes('--dump-config')) {
    const patch = args[args.indexOf('--patch') + 1]
    console.log(JSON.stringify([
      { id: 'headless-runner', name: '@deepseek-ai/dsh-headless', disabled: true },
      { id: 'pmc-conversation', name: pathToFileURL(join(dirname(patch), 'pmc-conversation.mjs')).href },
    ]))
    return
  }
  const envelope = await read(process.stdin)
  const answer = JSON.stringify(decision(JSON.parse(envelope.user)))
  console.log('PMC_CONVERSATION ' + JSON.stringify(answer))
}

export async function startConversationFixture(dir) {
  const provider = createServer(async (req, res) => {
    try {
      if (req.method !== 'POST' || req.url !== '/v1/responses') throw new Error('Unexpected provider endpoint')
      const body = await read(req)
      if (body.tools?.length) throw new Error('Conversation requested tools')
      const message = typeof body.input === 'string' ? body.input : body.input.find(item => item.role === 'user').content
      const text = typeof message === 'string' ? message : message.find(part => part.type === 'input_text').text
      const reply = JSON.stringify(decision(JSON.parse(text)))
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ status: 'completed', output: [{ type: 'message', role: 'assistant', content: [{ type: 'output_text', text: reply }] }] }))
    } catch (error) {
      res.writeHead(400)
      res.end(String(error))
    }
  })
  await new Promise((resolve, reject) => provider.once('error', reject).listen(0, '127.0.0.1', resolve))
  const baseURL = 'http://127.0.0.1:' + provider.address().port + '/v1'
  const env = {}
  for (const profile of ['codex', 'dsh']) {
    const path = join(dir, profile + '.mjs')
    const source = '#!/usr/bin/env node\nimport { runFixtureCLI } from ' + JSON.stringify(import.meta.url)
      + '\nawait runFixtureCLI(' + JSON.stringify(profile) + ', ' + JSON.stringify(baseURL) + ', process.argv.slice(2))\n'
    await writeFile(path, source, { mode: 0o700 })
    env['PMC_' + profile.toUpperCase() + '_BIN'] = path
  }
  return { env, close: () => provider.close() }
}
