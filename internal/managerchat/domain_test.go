package managerchat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

func domainDecision(name string, path, query map[string]string, body string) managerchat.Decision {
	return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{Name: name, Path: path, Query: query, Body: json.RawMessage(body)}}
}

func confirmDomain(t *testing.T, router http.Handler, requestID, target string) managerchat.Turn {
	t.Helper()
	request, err := json.Marshal(managerchat.Request{RequestID: requestID, Text: "Confirm this operation", ConfirmTurnID: target})
	if err != nil {
		t.Fatal(err)
	}
	var turn managerchat.Turn
	chatRequest(t, router, http.MethodPost, "/manager/chat/messages", string(request), http.StatusAccepted, &turn)
	return waitTurn(t, router, turn.ID, "answered")
}

func TestDomainProjectDraftKeepsDirectReceiptAndDeduplication(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "domain-project.db"), managerchat.Config{
		ApplyAction: managerchat.ApplyAction,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			cwd := "/srv/licode"
			if strings.Contains(input.Message.Text, "/srv/other") {
				cwd = "/srv/other"
			}
			return domainDecision("create_mission", nil, nil, `{"kind":"project","title":"LiCode","default_cwd":"`+cwd+`"}`), nil
		}),
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	one := sendTurn(t, router, "project-draft", "创建 LiCode 项目，默认目录 /srv/licode")
	first := waitTurn(t, router, one.ID, "answered")
	if first.ProjectID == "" || first.Disposition != "project_created" || first.WorkID != "" || first.RunID != "" {
		t.Fatalf("project draft did not use the direct project receipt: %+v", first)
	}
	two := sendTurn(t, router, "project-draft-duplicate", "创建 LiCode 项目，默认目录 /srv/other")
	second := waitTurn(t, router, two.ID, "answered")
	if second.ProjectID != first.ProjectID || second.Disposition != "project_exists" || strings.Contains(second.Reply, "/srv/other") {
		t.Fatalf("fresh request did not reuse the existing record: %+v", second)
	}
	var count int
	var cwd string
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*),MAX(default_cwd) FROM missions WHERE kind='project' AND title='LiCode'`).Scan(&count, &cwd); err != nil || count != 1 || cwd != "/srv/licode" {
		t.Fatalf("saved projects = %d, directory = %q, error = %v", count, cwd, err)
	}
}

func TestDomainProjectNamesAreScopedByAnExplicitParent(t *testing.T) {
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "domain-project-parents.db"), managerchat.Config{
		ApplyAction: managerchat.ApplyAction,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			parent := "First goal"
			if strings.Contains(input.Message.Text, "Second") {
				parent = "Second goal"
			}
			return domainDecision("create_mission", nil, nil, `{"kind":"project","title":"Shared name","parent_id":"`+parent+`"}`), nil
		}),
	})
	chatRequest(t, router, http.MethodPost, "/missions", `{"kind":"goal","title":"First goal"}`, http.StatusCreated, nil)
	chatRequest(t, router, http.MethodPost, "/missions", `{"kind":"goal","title":"Second goal"}`, http.StatusCreated, nil)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	first := sendTurn(t, router, "first-parent", "Create Shared name under First goal")
	one := waitTurn(t, router, first.ID, "answered")
	second := sendTurn(t, router, "second-parent", "Create Shared name under Second goal")
	two := waitTurn(t, router, second.ID, "answered")
	if one.ProjectID == "" || two.ProjectID == "" || one.ProjectID == two.ProjectID {
		t.Fatalf("explicit parents should allow separate project records: %+v and %+v", one, two)
	}
	for _, id := range []string{"second-parent", "second-parent-repeat"} {
		receipt := sendTurn(t, router, id, "Create Shared name under Second goal")
		if done := waitTurn(t, router, receipt.ID, "answered"); done.ProjectID != two.ProjectID {
			t.Fatalf("repeated creation did not select the requested parent: %+v", done)
		}
	}
}

func TestDomainConfirmationChecksVersionAndConsumesExactPreview(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "domain-confirm.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, _ managerchat.ReasoningInput) (managerchat.Decision, error) {
			return domainDecision("cancel_schedule", map[string]string{"id": "Check this build"}, nil, ""), nil
		}),
	})
	var schedule struct{ ID string }
	chatRequest(t, router, http.MethodPost, "/schedules", `{"after":"1h","prompt":"Check this build"}`, http.StatusCreated, &schedule)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	preview := sendTurn(t, router, "preview-cancel", "Cancel schedule Check this build")
	first := waitTurn(t, router, preview.ID, "answered")
	if first.Action == nil || first.Action.Status != "confirmation_required" || !first.Action.ConfirmationPending || len(first.Action.Refs) != 1 || first.Action.Refs[0].ID != schedule.ID {
		t.Fatalf("confirmation did not resolve exactly one schedule: %+v", first.Action)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE schedules SET revision=revision+1 WHERE id=?`, schedule.ID); err != nil {
		t.Fatal(err)
	}
	stale := confirmDomain(t, router, "confirm-stale", first.ID)
	if stale.Action == nil || stale.Action.Status != "rejected" || !strings.Contains(stale.Reply, "target changed") {
		t.Fatalf("stale preview was not rejected: %+v", stale)
	}
	preview = sendTurn(t, router, "preview-cancel-again", "Cancel schedule Check this build")
	second := waitTurn(t, router, preview.ID, "answered")
	completed := confirmDomain(t, router, "confirm-exact", second.ID)
	if completed.Action == nil || completed.Action.Status != "completed" || !strings.Contains(completed.Reply, "cancelled") {
		t.Fatalf("confirmation result was not recorded: %+v", completed)
	}
	var original managerchat.Turn
	chatRequest(t, router, http.MethodGet, "/manager/chat/messages/"+second.ID, "", http.StatusOK, &original)
	if original.Action.ConfirmationPending {
		t.Fatal("used confirmation still appears pending")
	}
	duplicate := confirmDomain(t, router, "confirm-exact-again", second.ID)
	if duplicate.Action == nil || duplicate.Action.Status != "rejected" {
		t.Fatalf("used confirmation was accepted again: %+v", duplicate)
	}
}

func TestInterruptedDomainMutationIsNeverReissued(t *testing.T) {
	path := filepath.Join(t.TempDir(), "interrupted-domain.db")
	config := managerchat.Config{Reasoner: reasonerFunc(func(_ context.Context, _ managerchat.ReasoningInput) (managerchat.Decision, error) {
		return domainDecision("create_mission", nil, nil, `{"kind":"goal","title":"An interrupted save"}`), nil
	})}
	_, chat, router := openChat(t, path, config)
	written := make(chan struct{})
	chat.UseDomainHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.StripPrefix("/api/v1", router).ServeHTTP(w, r)
		close(written)
		<-r.Context().Done()
	}))
	stop := runningChat(t, chat)
	turn := sendTurn(t, router, "ambiguous-save", "Record a goal named An interrupted save")
	select {
	case <-written:
	case <-time.After(3 * time.Second):
		t.Fatal("the first handler did not save the request")
	}
	stop()
	db, resumed, router := openChat(t, path, config)
	resumed.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, resumed)
	result := waitTurn(t, router, turn.ID, "answered")
	if result.Action == nil || result.Action.Status != "unknown" {
		t.Fatalf("interrupted result was reported as conclusive: %+v", result)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM missions WHERE title='An interrupted save'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("record count is %d after restart, error = %v", count, err)
	}
}

func TestCredentialURLIsHandledBeforePersistenceAndReasoning(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "domain-secret.db"), managerchat.Config{})
	runningChat(t, chat)
	const credential = "synthetic-private-value"
	input := "Check https://gerrit.example.invalid/review?repo=main&access_token=" + credential
	kept := sendTurn(t, router, "credential-handoff", input)
	completed := waitTurn(t, router, kept.ID, "answered")
	if completed.Action == nil || completed.Action.Status != "handoff" || completed.Action.Form != managerops.SecureSCMSettings {
		t.Fatalf("credential did not receive a private form: %+v", completed)
	}
	var requestJSON, text, reply string
	if err := db.QueryRowContext(t.Context(), `SELECT request_json,text,reply FROM manager_chat_turns WHERE id=?`, kept.ID).Scan(&requestJSON, &text, &reply); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(requestJSON+text+reply+kept.Text, credential) {
		t.Fatal("credential is present in a chat record or response")
	}
}

func TestDomainBatchReportsSuccessesAndFailuresSeparately(t *testing.T) {
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "domain-batch.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			body := `[{"id":"First Work","status":"done","expected_revision":99},{"id":"Second Work","status":"done"}]`
			if input.Message.RequestID == "all-rejected" {
				body = `[{"id":"First Work","status":"done","expected_revision":99}]`
			}
			return domainDecision("batch_update_work", nil, nil, body), nil
		}),
	})
	chatRequest(t, router, http.MethodPost, "/work", `{"title":"First Work"}`, http.StatusCreated, nil)
	chatRequest(t, router, http.MethodPost, "/work", `{"title":"Second Work"}`, http.StatusCreated, nil)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	for _, expected := range []struct{ id, status, count string }{{"partial", "completed", "1 of 2"}, {"all-rejected", "rejected", "0 of 1"}} {
		requested := sendTurn(t, router, expected.id, "Record the specified updates")
		result := waitTurn(t, router, requested.ID, "answered")
		if result.Action == nil || result.Action.Status != expected.status || !strings.Contains(result.Reply, expected.count) || !strings.Contains(result.Reply, "Item 1") {
			t.Fatalf("unexpected batch receipt: %+v", result)
		}
	}
}

func TestDomainReadPreservesContinuationFiltersAndCursor(t *testing.T) {
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "domain-next.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if input.Message.RequestID == "next-page" && len(input.History) == 1 && input.History[0].Action.Continuation != nil {
				return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: input.History[0].Action.Continuation}, nil
			}
			return domainDecision("list_work", nil, map[string]string{"status": "open", "limit": "1"}, ""), nil
		}),
	})
	chatRequest(t, router, http.MethodPost, "/work", `{"title":"Earlier Work","status":"open"}`, http.StatusCreated, nil)
	chatRequest(t, router, http.MethodPost, "/work", `{"title":"Later Work","status":"open"}`, http.StatusCreated, nil)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	first := sendTurn(t, router, "first-page", "Show open work, one at a time")
	page := waitTurn(t, router, first.ID, "answered")
	if page.Action == nil || page.Action.Continuation == nil || page.Action.Continuation.Query["status"] != "open" || page.Action.Continuation.Query["cursor"] == "" {
		t.Fatalf("continuation omitted the original query or new cursor: %+v", page.Action)
	}
	second := sendTurn(t, router, "next-page", "Show the next page")
	next := waitTurn(t, router, second.ID, "answered")
	if next.Action == nil || next.Action.Continuation != nil || len(page.Action.Refs) != 1 || len(next.Action.Refs) != 1 || next.Action.Refs[0].ID == page.Action.Refs[0].ID {
		t.Fatalf("continuation returned the same row or an invalid cursor: %+v then %+v", page.Action, next.Action)
	}
}

func TestQuotedConfirmationSelectsItsOwnPreview(t *testing.T) {
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "quoted-confirm.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, in managerchat.ReasoningInput) (managerchat.Decision, error) {
			return domainDecision("cancel_schedule", map[string]string{"id": in.Message.Text}, nil, ""), nil
		}),
	})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	var previews []managerchat.Turn
	for _, name := range []string{"First schedule", "Second schedule"} {
		var schedule struct{ ID string }
		chatRequest(t, router, "POST", "/schedules", fmt.Sprintf(`{"after":"1h","prompt":%q}`, name), 201, &schedule)
		turn := sendTurn(t, router, schedule.ID, name)
		previews = append(previews, waitTurn(t, router, turn.ID, "answered"))
	}
	var result managerchat.Turn
	chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":"quoted-confirm","reply_to_turn":%q,"text":"确认"}`, previews[0].ID), 202, &result)
	result = waitTurn(t, router, result.ID, "answered")
	if result.Action == nil || result.Action.Status != "completed" {
		t.Fatalf("quoted operation failed: %+v", result)
	}
	for n, preview := range previews {
		var consumed bool
		if err := db.QueryRow("SELECT consumed_by IS NOT NULL FROM manager_chat_domain_receipts WHERE turn_id=?", preview.ID).Scan(&consumed); err != nil || consumed != (n == 0) {
			t.Fatalf("preview %d consumed=%v err=%v", n, consumed, err)
		}
	}
}

func TestManagerReplacesCustomPurposesOnlyAtTheReadRevision(t *testing.T) {
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "model-settings.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			body := `{"roles":[{"id":"copy-desk","preset_id":"p"}]}`
			if input.Message.Text == "Save at the revision I read" {
				body = `{"revision":1,"roles":[{"id":"copy-desk","preset_id":"p"}]}`
			}
			return domainDecision("update_model_settings", nil, nil, body), nil
		}),
	})
	chatRequest(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"p","profile":"codex","model":"fixture"}]}`, 200, nil)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	runningChat(t, chat)
	for _, test := range []struct {
		text  string
		count int
	}{{"Save without a revision", 0}, {"Save at the revision I read", 1}} {
		turn := sendTurn(t, router, fmt.Sprintf("roles-%d", test.count), test.text)
		waitTurn(t, router, turn.ID, "answered")
		var settings struct{ Roles []struct{ ID string } }
		chatRequest(t, router, "GET", "/settings/models", "", 200, &settings)
		if len(settings.Roles) != test.count || (test.count == 1 && settings.Roles[0].ID != "copy-desk") {
			t.Fatal(settings)
		}
	}
}
