import { useState, type ComponentType, type FormEvent } from 'react'
import { api, State, useApp, useData, write, type Row } from './shared'
import './project-work-groups.css'

type PlanWork = { work_id: string; work_title: string }
type GroupPlan = {
  goal: string
  evidence: (PlanWork & { scope: string; summary: string; update_id?: string; verification_id?: string;
    recorded_scope?: string; environment?: string; verdict?: string; subject_revision?: string; base_revision?: string; superseded?: number })[]
  steps: (PlanWork & { action: string; owner: string })[]
  unavailable_refs: number
}
type Group = { id: string; parent_id: string; title: string; plan?: GroupPlan }

function PlanSummary({ plan }: { plan: GroupPlan }) {
  const { open } = useApp()
  const original = (row: PlanWork) => <button type="button" className="link" onClick={() => open('work', row.work_id)}>{row.work_title}</button>
  return <section aria-label="分组计划" className="project-group-plan">
    <div><strong>目标</strong> {plan.goal}</div>
    {plan.evidence.map((item, i) => <div key={i}><strong>已有证据</strong> {item.scope} · <button type="button" className="link"
      onClick={() => item.update_id ? open('update', item.update_id) : open('verification', item.verification_id!)}>{item.summary || '查看原始记录'}</button>
      {' '}{[item.environment, item.recorded_scope, item.subject_revision, item.base_revision && ('base ' + item.base_revision), item.verdict, item.superseded ? '已有更新记录' : ''].filter(Boolean).join(' · ')} · {original(item)}</div>)}
    {!plan.evidence.length && <div className="muted">尚未引用证据</div>}
    {plan.steps.map((step, i) => <div key={i}><strong>下一步</strong> {step.action} · {step.owner.trim() || '待明确'} · {original(step)}</div>)}
    {!plan.steps.length && <div className="muted">下一步待明确</div>}
    {plan.unavailable_refs > 0 && <div className="muted">部分引用已离开本组或失效，需核对计划。</div>}
  </section>
}
type GroupedWork = { id: string; title: string; status: string; group_id: string }
type ProjectGroups = { groups: Group[]; work: GroupedWork[] }

export function ProjectWorkGroups({ project, WorkLink }: { project: string; WorkLink: ComponentType<{ item: Row }> }) {
  const endpoint = `/missions/${encodeURIComponent(project)}/work-groups`
  const tree = useData(endpoint, signal => api<ProjectGroups>(endpoint, { signal }))
  const { notify } = useApp()
  const [adding, setAdding] = useState(false)
  const [moving, setMoving] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const groups = tree.data?.groups ?? []
  const top = groups.filter(group => !group.parent_id)
  const children = new Map<string, Group[]>()
  const members = new Map<string, GroupedWork[]>()
  for (const group of groups) {
    if (!children.has(group.parent_id)) children.set(group.parent_id, [])
    children.get(group.parent_id)!.push(group)
  }
  for (const item of tree.data?.work ?? []) {
    if (!members.has(item.group_id)) members.set(item.group_id, [])
    members.get(item.group_id)!.push(item)
  }

  async function submit(event: FormEvent<HTMLFormElement>, item?: GroupedWork) {
    event.preventDefault()
    if (busy) return
    const fields = new FormData(event.currentTarget)
    setBusy(true)
    setError('')
    try {
      if (item) {
        const target = String(fields.get('destination') ?? '')
        await write('PATCH', `/work/${encodeURIComponent(item.id)}/group`, {
          project_id: project, expected_group_id: item.group_id, ...(target ? { group_id: target } : { path: [] }),
        })
        setMoving('')
        notify('已更新工作归属')
      } else {
        await write('POST', endpoint, { title: String(fields.get('title')).trim(), parent_id: fields.get('parent') })
        setAdding(false)
        notify('已保存分类')
      }
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : String(cause))
    } finally {
      tree.reload()
      setBusy(false)
    }
  }

  function workRows(id: string) {
    return members.get(id)?.map(item => <div className="project-work-row" role="group" aria-label={`${item.title} ${item.id}`} key={item.id}>
      <WorkLink item={item} />
      <button type="button" className="link" onClick={() => {
        setError(''); setMoving(item.id); setAdding(false)
      }}>移动</button>
      {moving === item.id && <form onSubmit={event => submit(event, item)}>
        <label>移至 <select aria-label="移至" name="destination" defaultValue={item.group_id}>
          <option value="">项目直属</option>
          {top.map(group => <optgroup label={group.title} key={group.id}>
            <option value={group.id}>{group.title}</option>
            {children.get(group.id)?.map(sub => <option key={sub.id} value={sub.id}>{group.title} → {sub.title}</option>)}
          </optgroup>)}
        </select></label>
        <button className="btn" disabled={busy}>保存归属</button>
        <button type="button" className="link" onClick={() => setMoving('')}>取消</button>
      </form>}
    </div>)
  }

  function branch(group: Group) {
    const subs = children.get(group.id) ?? []
    const count = (members.get(group.id)?.length ?? 0) + subs.reduce((n, sub) => n + (members.get(sub.id)?.length ?? 0), 0)
    return <details className="project-work-branch" key={group.id} open>
      <summary>{group.title} <span className="tiny muted">{count}</span></summary>
      {group.plan && <PlanSummary plan={group.plan} />}
      {workRows(group.id)}
      {subs.map(branch)}
    </details>
  }

  return <div className="project-work-groups">
    <State loading={tree.loading && !tree.data} error={tree.error} retry={tree.reload} />
    {tree.data && <>
      {members.has('') && <section aria-label="项目直属"><h4>项目直属</h4>{workRows('')}</section>}
      {top.map(branch)}
      {!tree.data.work.length && !top.length && <div className="muted">暂无关联工作</div>}
      {adding ? <form onSubmit={event => submit(event)}>
        <label>上级 <select aria-label="上级" name="parent"><option value="">项目</option>
          {top.map(group => <option key={group.id} value={group.id}>{group.title}</option>)}
        </select></label>
        <label>分类名称 <input name="title" required maxLength={120} autoFocus /></label>
        <button className="btn" disabled={busy}>保存分类</button>
        <button type="button" className="link" onClick={() => setAdding(false)}>取消</button>
      </form> : <button type="button" className="link" onClick={() => { setAdding(true); setMoving(''); setError('') }}>新建分类</button>}
      <State error={error} />
    </>}
  </div>
}
