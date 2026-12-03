package managerchat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestChatRecordFocusedDelivery(t *testing.T) {
	const conditional = "先看有没有这个 CR 的 Work，有就复用，没有就在对应现有项目新建一张并关联它、记录下一步：复核 Verified 的最新结果。保持仅观察，不派 Worker。"
	const uri = "https://gerrit.example.invalid/c/team/paper/+/73"
	const next = "复核 Verified 的最新结果"
	for _, tc := range []struct{ name, operation, message string }{
		{"explicit", "create_work", "在现有项目 team/paper 创建一张 Work，关联当前 CR，保存下一步：复核 Verified 的最新结果。不派 Worker。"},
		{"conditional", "get_artifact", conditional},
		{"existing", "get_artifact", conditional},
		{"existing_project", "get_artifact", conditional},
		{"read_only_provider", "get_artifact", conditional},
		{"wrong_dispatch", "create_run", conditional},
		{"silent_link_failure", "create_work", conditional},
		{"same_title", "create_work", conditional},
		{"missing_next", "create_work", conditional},
		{"negative", "get_artifact", "只想知道怎么创建 Work 和关联当前 CR，不要写入，也不要启动 Worker。"},
		{"read", "get_artifact", "只读当前 CR，看看有没有关联 Work。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var artifact ledger.Artifact
			db, chat, router := openChat(t, filepath.Join(t.TempDir(), "chat.db"), managerchat.Config{
				ResolveFocus: managerchat.ResolveFocus, ApplyAction: managerchat.ApplyAction,
				Reasoner: reasonerFunc(func(_ context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
					if in.CurrentFocus == nil || in.CurrentFocus.ID != artifact.ID {
						return managerchat.Decision{}, fmt.Errorf("lost drawer context")
					}
					if tc.operation == "create_run" {
						return domainDecision("create_run", nil, nil, `{"target_kind":"manager","prompt":"unexpected"}`), nil
					}
					if tc.name == "missing_next" {
						return domainDecision("create_work", nil, nil, `{"title":"缺少下一步","mission_id":"team/paper"}`), nil
					}
					// Read the same JSON envelope field seen by a provider. This
					// fixture can also run unchanged against the unfixed v3.
					raw, _ := json.Marshal(in)
					var envelope struct {
						Artifact struct{ ID string } `json:"artifact_for_work"`
					}
					if err := json.Unmarshal(raw, &envelope); err != nil {
						return managerchat.Decision{}, err
					}
					readForWork := envelope.Artifact.ID == artifact.ID
					if readForWork && tc.name == "existing_project" {
						return domainDecision("create_work", nil, nil, `{"title":"核对提交条件","continuation_md":"复核 Verified 的最新结果"}`), nil
					}
					if tc.operation == "create_work" || readForWork && tc.name != "read_only_provider" {
						return domainDecision("create_work", nil, nil, `{"title":"核对提交条件","mission_id":"team/paper","continuation_md":"复核 Verified 的最新结果","priority":"high"}`), nil
					}
					return domainDecision("get_artifact", map[string]string{"id": artifact.ID}, nil, ""), nil
				}),
			})
			chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
			var p struct{ ID string }
			projectTitle := "team/paper"
			if tc.name == "existing_project" {
				projectTitle = "既有归档项目"
			}
			chatRequest(t, router, "POST", "/missions", fmt.Sprintf(`{"kind":"project","title":%q}`, projectTitle), 201, &p)
			tx, err := db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			artifact, err = ledger.RegisterArtifact(t.Context(), tx, ledger.ArtifactInput{Title: "核对提交条件", URI: uri, DiscoveryReasons: []string{"authored"}})
			if err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			var original ledger.Work
			switch tc.name {
			case "existing", "existing_project":
				chatRequest(t, router, "POST", "/work", fmt.Sprintf(`{"title":"历史观察工作","mission_id":%q,"continuation_md":"等待首个补丁"}`, p.ID), 201, &original)
				chatRequest(t, router, "POST", "/work/"+original.ID+"/dependencies", fmt.Sprintf(`{"target":%q}`, uri), 200, nil)
			case "same_title":
				chatRequest(t, router, "POST", "/work", fmt.Sprintf(`{"title":"核对提交条件","mission_id":%q}`, p.ID), 201, &original)
			case "silent_link_failure":
				if _, err := db.Exec(`CREATE TRIGGER skip_link BEFORE INSERT ON artifact_links BEGIN SELECT RAISE(IGNORE); END`); err != nil {
					t.Fatal(err)
				}
			}
			runningChat(t, chat)
			submit := func(id, state string) managerchat.Turn {
				t.Helper()
				body, _ := json.Marshal(managerchat.Request{RequestID: id, Text: tc.message, Focus: &managerchat.Reference{Kind: "artifact", ID: artifact.ID}})
				var turn managerchat.Turn
				chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &turn)
				return waitTurn(t, router, turn.ID, state)
			}
			state := "answered"
			if tc.name == "silent_link_failure" || tc.name == "missing_next" {
				state = "failed"
			}
			done := submit("first", state)
			var works, links, runs, queued int
			var saved string
			counts := func() {
				t.Helper()
				if err := db.QueryRow(`SELECT (SELECT count(*) FROM work_items),(SELECT count(*) FROM artifact_links WHERE artifact_id=?),(SELECT count(*) FROM runs),(SELECT count(*) FROM pending_events),(SELECT coalesce(max(continuation_md),'') FROM work_items)`, artifact.ID).Scan(&works, &links, &runs, &queued, &saved); err != nil {
					t.Fatal(err)
				}
			}
			counts()
			t.Logf("first_decision=%s reply=%q error=%v receipt=%+v works=%d links=%d next=%q runs=%d pending=%d", tc.operation, done.Reply, done.Error, done.Action, works, links, saved, runs, queued)
			switch tc.name {
			case "silent_link_failure", "missing_next":
				if works+links+runs+queued != 0 || done.Error == nil || !strings.Contains(done.Error.Message, "未") || done.Action != nil || done.WorkID != "" {
					t.Fatalf("uncommitted work reported: %+v", done)
				}
				if tc.name == "silent_link_failure" {
					if _, err := db.Exec("DROP TRIGGER skip_link"); err != nil {
						t.Fatal(err)
					}
					chatRequest(t, router, "POST", "/manager/chat/messages/"+done.ID+"/retry", "", 202, nil)
					retried := waitTurn(t, router, done.ID, "answered")
					if retried.WorkID == "" || submit("first", "answered").WorkID != retried.WorkID {
						t.Fatal("lost atomic retry receipt")
					}
					counts()
					if works != 1 || links != 1 || runs+queued != 0 || saved != next {
						t.Fatal("retry after rollback did not settle exactly once")
					}
				}
				return
			case "same_title":
				if works != 1 || links+runs+queued != 0 || done.Decision != managerchat.ClarifyDecision || saved != "" {
					t.Fatalf("adopted unproven Work: %+v", done)
				}
				return
			case "read_only_provider", "wrong_dispatch":
				if works+links+runs+queued != 0 || done.Action == nil || done.Action.Status != "rejected" || !strings.Contains(done.Reply, "交付关联和下一步均未写入") {
					t.Fatalf("provider decision masquerades as completion: %+v", done)
				}
				return
			case "read", "negative":
				if done.Action == nil || done.Action.Name != "get_artifact" || done.Action.Status != "completed" || works+links+runs+queued != 0 {
					t.Fatalf("ordinary read changed: %+v", done)
				}
				return
			}
			if works != 1 || links != 1 || saved != next || runs+queued != 0 {
				t.Fatal("completion requires the Work, saved next step and a persisted link")
			}
			var workID string
			if err := db.QueryRow(`SELECT w.id FROM work_items w JOIN artifact_links l ON l.work_id=w.id WHERE w.mission_id=? AND l.artifact_id=? AND l.relation='reference'`, p.ID, artifact.ID).Scan(&workID); err != nil {
				t.Fatal(err)
			}
			if original.ID != "" && workID != original.ID {
				t.Fatal("did not reuse the historical Work")
			}
			var card ledger.Work
			chatRequest(t, router, "GET", "/work/"+done.WorkID, "", 200, &card)
			if card.ID != workID || (original.ID == "" && card.Priority != "high") {
				t.Fatalf("wrong link or lost draft fields: %+v", card)
			}
			if done.WorkID != workID || !strings.Contains(done.Reply, next) {
				t.Fatalf("missing Work or handoff in receipt: %+v", done)
			}
			if repeat := submit("first", "answered"); repeat.ID != done.ID {
				t.Fatal("same request replayed")
			}
			if repeat := submit("again", "answered"); repeat.WorkID != workID {
				t.Fatalf("fresh retry: %+v", repeat)
			}
			counts()
			if works != 1 || links != 1 || runs+queued != 0 {
				t.Fatal("retry duplicated records or dispatched work")
			}
		})
	}
}
