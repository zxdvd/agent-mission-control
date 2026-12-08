package mission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const GroupPlanMigration = `-- +goose Up
ALTER TABLE project_work_groups ADD COLUMN plan_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE project_work_groups ADD COLUMN plan_revision INTEGER NOT NULL DEFAULT 0;
`

// The plan stores references. Source text and Work titles are resolved at read time.
type groupPlan struct {
	Goal     string         `json:"goal"`
	Steps    []planStep     `json:"steps"`
	Evidence []planEvidence `json:"evidence"`
}
type planStep struct {
	WorkID string `json:"work_id"`
	Action string `json:"action"`
	Owner  string `json:"owner,omitempty"`
}
type planEvidence struct {
	WorkID       string `json:"work_id"`
	Update       string `json:"update_id,omitempty"`
	Verification string `json:"verification_id,omitempty"`
	Scope        string `json:"scope"`
}

func planWork(ctx context.Context, q reader, group, work string) (record, error) {
	return readOne(ctx, q, `SELECT w.id AS work_id,w.title AS work_title FROM work_group_memberships m JOIN work_items w ON w.id=m.work_id
 JOIN project_work_groups g ON m.group_id=g.id AND w.mission_id=g.project_id
 WHERE (g.id=? OR g.parent_id=?) AND w.id=?`, group, group, work)
}

func planSource(ctx context.Context, q reader, e planEvidence) (record, error) {
	if e.Update != "" {
		return readOne(ctx, q, `SELECT id AS update_id,CASE WHEN length(summary)>240 THEN substr(summary,1,240)||'…' ELSE summary END AS summary,created_at AS recorded_at FROM updates WHERE id=? AND target_type='work' AND target_id=?`, e.Update, e.WorkID)
	}
	return readOne(ctx, q, `SELECT v.id AS verification_id,CASE WHEN length(v.summary)>240 THEN substr(v.summary,1,240)||'…' ELSE v.summary END AS summary,v.verdict,v.scope AS recorded_scope,v.environment,v.subject_revision,v.base_revision,v.observed_at AS recorded_at,
 EXISTS(SELECT 1 FROM verifications n WHERE n.supersedes=v.id) AS superseded
 FROM verifications v WHERE v.id=? AND EXISTS(SELECT 1 FROM verification_targets t WHERE t.verification_id=v.id AND
 ((t.target_kind='work' AND t.target_id=?) OR (t.target_kind='artifact' AND EXISTS(SELECT 1 FROM artifact_links l WHERE l.work_id=? AND l.artifact_id=t.target_id))))`, e.Verification, e.WorkID, e.WorkID)
}

func (p groupPlan) view(ctx context.Context, q reader, group string, saving bool) (record, error) {
	steps, evidence := []record{}, []record{}
	omitted := 0
	for _, s := range p.Steps {
		w, err := planWork(ctx, q, group, s.WorkID)
		if errors.Is(err, sql.ErrNoRows) {
			if saving {
				return nil, bad("下一步必须关联本组原工作")
			}
			omitted++
			continue
		}
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(s.Action) == "" {
			return nil, bad("请填写下一步")
		}
		w["action"], w["owner"] = s.Action, s.Owner
		steps = append(steps, w)
	}
	for _, e := range p.Evidence {
		if (e.Update == "") == (e.Verification == "") || strings.TrimSpace(e.Scope) == "" {
			return nil, bad("证据需注明适用范围，并引用一条进展或验证记录")
		}
		w, err := planWork(ctx, q, group, e.WorkID)
		if err == nil {
			var src record
			src, err = planSource(ctx, q, e)
			for k, v := range src {
				w[k] = v
			}
		}
		if errors.Is(err, sql.ErrNoRows) {
			if saving {
				return nil, bad("证据必须能追溯到本组原工作")
			}
			omitted++
			continue
		}
		if err != nil {
			return nil, err
		}
		w["scope"] = e.Scope
		evidence = append(evidence, w)
	}
	return record{"goal": p.Goal, "steps": steps, "evidence": evidence, "unavailable_refs": omitted}, nil
}

func unpackPlan(ctx context.Context, q reader, g record) (record, error) {
	var p groupPlan
	if err := json.Unmarshal([]byte(g["plan_json"].(string)), &p); err != nil {
		return nil, err
	}
	return p.view(ctx, q, g["id"].(string), false)
}

func (s store) groupPlan(w http.ResponseWriter, r *http.Request) {
	var input struct {
		groupPlan
		Expected *int64 `json:"expected_revision"`
	}
	saving := r.Method == http.MethodPut
	if saving && !platform.Decode(w, r, &input) {
		return
	}
	s.write(w, r, http.StatusOK, func(ctx context.Context, tx *sql.Tx) (record, error) {
		project, key := chi.URLParam(r, "id"), chi.URLParam(r, "groupID")
		g, err := readOne(ctx, tx, `SELECT id,title,plan_json,plan_revision FROM project_work_groups WHERE project_id=? AND id=?`, project, key)
		if err != nil {
			return nil, err
		}
		rev := g["plan_revision"].(int64)
		var result record
		if saving {
			if input.Expected == nil || strings.TrimSpace(input.Goal) == "" || input.Steps == nil || input.Evidence == nil {
				return nil, bad("保存完整主线计划需提供目标、下一步、证据及读取时的版本")
			}
			if *input.Expected != rev {
				return nil, conflict("plan_changed", "主线计划已更新，请重新读取后修改", nil)
			}
			result, err = input.view(ctx, tx, g["id"].(string), true)
			if err != nil {
				return nil, err
			}
			raw, err := json.Marshal(input.groupPlan)
			if err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `UPDATE project_work_groups SET plan_json=?,plan_revision=plan_revision+1 WHERE id=?`, string(raw), g["id"])
			if err != nil {
				return nil, err
			}
			rev++
		} else {
			result, err = unpackPlan(ctx, tx, g)
			if err != nil {
				return nil, err
			}
		}
		result["id"], result["title"], result["revision"] = g["id"], g["title"], rev
		return result, nil
	})
}
