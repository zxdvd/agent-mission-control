package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

var (
	correspondingProject = regexp.MustCompile(`(?i)对应(?:的)?(?:现有|已有)?项目|(?:现有|已有)项目(?:里|内|中)?(?:新建|创建)|corresponding (?:existing )?project`)
	workCreation         = regexp.MustCompile(`(?i)新建|创建|建一?[张条个]|建卡|建单|\bcreate\b`)
	workLink             = regexp.MustCompile(`(?i)关联|绑定|挂到|挂上|\blink\b|\battach\b`)
	workItem             = regexp.MustCompile(`(?i)\bwork\b|工作|任务|卡|建单|新建一张|创建一张`)
	readOnlyRequest      = regexp.MustCompile(`(?i)(?:不要|不必|暂不|不用|别|不)(?:关联|写入)|(?:不要|暂不|别)(?:新建|创建)|只(?:查询|想知道)|只读(?:查询|询问)|怎么(?:创建|新建|关联)|如何(?:创建|新建|关联)|\bhow (?:do|can|would)\b|\b(?:do not|don't) (?:create|link|write)\b`)
	observationOnly      = regexp.MustCompile(`(?i)[仅只]观察|不(?:要|需要|用|必)?(?:启动|派遣?|调度|运行|开)\s*(?:新的?\s*)?(?:worker|工)|\b(?:no workers?|without (?:dispatch|starting|dispatching)|do not (?:start|dispatch))\b`)
)

// This narrowly identifies the compound request on older provider decisions.
// Only a validated, non-dispatching create_work can perform the write.
func requestsArtifactWork(input ReasoningInput) bool {
	text := input.Message.Text
	return input.CurrentFocus != nil && input.CurrentFocus.Kind == "artifact" &&
		workItem.MatchString(text) && workCreation.MatchString(text) && workLink.MatchString(text) && !readOnlyRequest.MatchString(text)
}

func (s *Service) incompleteArtifactWork(ctx context.Context, current job) error {
	return s.rejectDomain(ctx, current, ActionReceipt{Name: "create_work"},
		"No Work was saved or reused. The delivery link and next step were not saved.",
		"本次未保存或复用工作，交付关联和下一步均未写入。", "")
}

func (s *Service) recordAfterArtifactRead(ctx, reasonCtx context.Context, current job, input ReasoningInput, result json.RawMessage) error {
	var artifact struct{ ID string }
	if json.Unmarshal(result, &artifact) != nil || artifact.ID != input.CurrentFocus.ID {
		return s.incompleteArtifactWork(ctx, current)
	}
	input.ArtifactForWork = result
	next, err := s.config.Reasoner.Decide(reasonCtx, input)
	if err != nil || next.Kind != DomainDecision || next.Operation == nil || next.Operation.Name != "create_work" {
		return s.rejectDomain(ctx, current, ActionReceipt{Name: "create_work", Refs: []ActionReference{{Kind: "artifact", ID: artifact.ID}}},
			"I read the delivery. No Work was saved or reused, and the link and next step were not saved.",
			"已读取当前交付。本次未保存或复用工作，交付关联和下一步均未写入。", "")
	}
	return s.handleDomain(ctx, reasonCtx, current, input, next)
}

func recordArtifactWork(ctx context.Context, tx *sql.Tx, input ReasoningInput, draft json.RawMessage) (Links, error) {
	var spec struct {
		Title   string
		Project string `json:"mission_id"`
		Next    string `json:"continuation_md"`
	}
	if err := json.Unmarshal(draft, &spec); err != nil {
		return Links{}, err
	}
	focus, err := canonicalReference(ctx, tx, *input.CurrentFocus)
	if err != nil {
		return Links{}, err
	}
	var repo, uri, title string
	if err := tx.QueryRowContext(ctx, "SELECT project,uri,title FROM artifacts WHERE id=?", focus.ID).Scan(&repo, &uri, &title); err != nil {
		return Links{}, err
	}
	// Look for the Work before trying to infer a project for a new one.
	var count int
	var found string
	err = tx.QueryRowContext(ctx, `SELECT count(*),coalesce(min(work_id),'') FROM (
        SELECT work_id FROM artifact_links WHERE artifact_id=?1
        UNION SELECT primary_followup_ref FROM artifacts WHERE id=?1 AND primary_followup_kind='work'
        UNION SELECT work_id FROM work_dependencies WHERE target IN (?1,?2) LIMIT 2)`, focus.ID, uri).Scan(&count, &found)
	if err != nil {
		return Links{}, err
	}
	if count > 1 {
		return Links{Clarify: true, Message: "这个交付对应多张工作。请指定 Work ID；本次未新建工作或写入下一步。"}, nil
	}
	var work ledger.Work
	if found != "" {
		work, err = ledger.ReadChatWork(ctx, tx, found)
		if err != nil {
			return Links{}, err
		}
	}
	hint := firstInstruction(spec.Project, input.Message.ProjectID, work.MissionID, repo)
	project, err := resolveDomainReference(ctx, tx, "project", hint)
	var missing *missingDomainReference
	if errors.As(err, &missing) {
		return Links{Clarify: true, Message: "未能唯一确定已有项目。请指定项目 ID；工作、交付关联和下一步均未写入。"}, nil
	}
	if err != nil {
		return Links{}, err
	}
	// Validate a model-selected ID against the user's project, or against the
	// unique repository name when the user asked for the corresponding project.
	if project.ID != input.Message.ProjectID && project.ID != work.MissionID && !strings.Contains(input.Message.Text, project.ID) {
		named := strings.Contains(strings.ToLower(input.Message.Text), strings.ToLower(project.Label))
		corresponding := strings.EqualFold(project.Label, repo) && correspondingProject.MatchString(input.Message.Text)
		ref, err := resolveDomainReference(ctx, tx, "project", project.Label)
		if err != nil && !errors.As(err, &missing) {
			return Links{}, err
		}
		if (!named && !corresponding) || ref.ID != project.ID {
			return Links{Clarify: true, Message: "请指定这张工作所属的已有项目 ID；工作、交付关联和下一步均未写入。"}, nil
		}
	}
	verb := "创建"
	if found != "" {
		if work.MissionID != project.ID {
			return Links{Clarify: true, Message: "已有工作属于其他项目。请核对项目和 Work ID；本次未新建工作或修改关联。"}, nil
		}
		if spec.Next != "" && work.Continuation != "" && work.Continuation != spec.Next && !strings.Contains(input.Message.Text, spec.Next) {
			return Links{Clarify: true, Message: fmt.Sprintf("已有工作 %s 的下一步是「%s」。请明确是否替换；本次未修改。", work.ID, work.Continuation)}, nil
		}
		if spec.Next != "" && work.Continuation != spec.Next {
			if err := ledger.SaveWorkContinuation(ctx, tx, work.ID, spec.Next, work.Revision); err != nil {
				return Links{}, err
			}
			work.Continuation = spec.Next
		}
		verb = "复用"
	} else {
		// A matching title or mention alone cannot authorize adoption of an unlinked card.
		possible, err := possibleUnlinkedWork(ctx, tx, project.ID, spec.Title, title, focus.ID, uri)
		if err != nil {
			return Links{}, err
		}
		if possible {
			return Links{Clarify: true, Message: "找到可能对应的旧工作，但缺少可核实的关联。请指定 Work ID；本次未新建工作或写入下一步。"}, nil
		}
		work, err = ledger.CreateChatWorkDraft(ctx, tx, project.ID, draft)
		if err != nil {
			return Links{}, err
		}
	}
	if work.Continuation == "" && (strings.Contains(input.Message.Text, "下一步") || strings.Contains(strings.ToLower(input.Message.Text), "next step")) {
		return Links{}, &Failure{Code: "next_step_missing", Message: "缺少可保存的下一步。本次未写入工作或交付关联。"}
	}
	// A primary follow-up alone is not an artifact_links row. Preserve any
	// existing relationship; add only a reference when none exists.
	const checkLink = "SELECT EXISTS(SELECT 1 FROM artifact_links WHERE work_id=? AND artifact_id=?)"
	hasLink := func() (bool, error) {
		var linked bool
		err := tx.QueryRowContext(ctx, checkLink, work.ID, focus.ID).Scan(&linked)
		return linked, err
	}
	linked, err := hasLink()
	if err != nil {
		return Links{}, err
	}
	if !linked {
		if err := ledger.LinkChatArtifact(ctx, tx, work.ID, focus.ID); err != nil {
			return Links{}, err
		}
		if linked, err := hasLink(); err != nil || !linked {
			return Links{}, &Failure{Code: "artifact_link_not_saved", Message: "未能核实交付关联。本次对工作和下一步的写入已回滚。"}
		}
	}
	reply := fmt.Sprintf("已%s工作「%s」并关联交付 %s。", verb, work.Title, uri)
	if work.Continuation != "" {
		reply += " 下一步：" + work.Continuation
	}
	return Links{WorkID: work.ID, Message: reply}, nil
}

func possibleUnlinkedWork(ctx context.Context, tx *sql.Tx, project, draftTitle, sourceTitle, artifact, uri string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT w.title IN (?2,?3),`+platform.WorkSearchTextSQL+` AS material
        FROM work_items w WHERE w.mission_id=?1 AND (w.title IN (?2,?3) OR instr(material,?4)>0 OR instr(material,?5)>0)`,
		project, draftTitle, sourceTitle, artifact, uri)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var sameTitle bool
		var material string
		if err := rows.Scan(&sameTitle, &material); err != nil {
			return false, err
		}
		if sameTitle {
			return true, nil
		}
		for _, token := range contextLocators.FindAllString(material, -1) {
			if token == artifact || strings.TrimRight(token, ".,!?;:)]}") == uri {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}
