package managerchat_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
)

func TestConversationPausesAndResumesTheScheduleFromItsDrawer(t *testing.T) {
	var selected, other struct {
		ID, State string
	}
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "schedule-focus.db"), managerchat.Config{
		ResolveFocus: managerchat.ResolveFocus,
		LoadFacts:    managerchat.LoadFacts,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if input.CurrentFocus == nil || input.CurrentFocus.Kind != "schedule" || input.CurrentFocus.ID != selected.ID ||
				!strings.Contains(string(input.Facts), "Nightly delivery review") {
				return managerchat.Decision{Kind: managerchat.ClarifyDecision, Reply: "Which schedule?"}, nil
			}
			name := "pause_schedule"
			if input.Message.Text == "恢复这个安排。" {
				name = "resume_schedule"
			}
			return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{
				Name: name, Path: map[string]string{"id": input.CurrentFocus.ID},
			}}, nil
		}),
	})
	domain := chi.NewRouter()
	domain.Mount("/api/v1", router)
	chat.UseDomainHandler(domain)
	chatRequest(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"triage","role":"manager","every":"24h","prompt":"Nightly delivery review"}`, 201, &selected)
	chatRequest(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"triage","role":"manager","every":"24h","prompt":"Other review"}`, 201, &other)
	runningChat(t, chat)
	var requested managerchat.Turn
	body, err := json.Marshal(managerchat.Request{RequestID: "pause-this-schedule", Text: "暂停这个安排。", Focus: &managerchat.Reference{Kind: "schedule", ID: selected.ID}})
	if err != nil {
		t.Fatal(err)
	}
	chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &requested)
	paused := waitTurn(t, router, requested.ID, "answered")
	chatRequest(t, router, "GET", "/schedules/"+selected.ID, "", 200, &selected)
	if paused.Action == nil || paused.Action.Status != "completed" || paused.Focus == nil || paused.Focus.ID != selected.ID ||
		selected.State != "paused" || paused.WorkID != "" || paused.RunID != "" {
		t.Fatalf("the verified schedule drawer should pause its own record and keep its focus: turn=%+v, schedule=%+v", paused, selected)
	}
	requested = sendTurn(t, router, "resume-this-schedule", "恢复这个安排。")
	resumed := waitTurn(t, router, requested.ID, "answered")
	chatRequest(t, router, "GET", "/schedules/"+selected.ID, "", 200, &selected)
	chatRequest(t, router, "GET", "/schedules/"+other.ID, "", 200, &other)
	if resumed.Action == nil || resumed.Action.Name != "resume_schedule" || resumed.Action.Status != "completed" ||
		selected.State != "active" || other.State != "active" {
		t.Fatalf("the follow-up should resume the same saved schedule after closing its drawer: turn=%+v, selected=%+v, other=%+v", resumed, selected, other)
	}
}

func TestConversationDrawerFocusDoesNotRetargetAnEarlierWork(t *testing.T) {
	var workID string
	_, chat, router := openChat(t, filepath.Join(t.TempDir(), "drawer-scope.db"), managerchat.Config{
		ResolveFocus: managerchat.ResolveFocus,
		LoadFacts:    managerchat.LoadFacts,
		ApplyAction:  managerchat.ApplyAction,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			if input.Message.Text == "安排一项独立工作。" {
				return managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Earlier Work", Instruction: "Review the queue"}, nil
			}
			// Even an incorrect Work decision from the reasoner must keep the
			// unrelated Run and Work intact when the user selects a schedule.
			return managerchat.Decision{Kind: managerchat.HoldDecision, WorkID: workID, Reply: "I will pause it."}, nil
		}),
	})
	var schedule struct{ ID string }
	chatRequest(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"triage","role":"manager","every":"24h","prompt":"Schedule for the drawer"}`, 201, &schedule)
	runningChat(t, chat)
	work := sendTurn(t, router, "prior-work", "安排一项独立工作。")
	work = waitTurn(t, router, work.ID, "dispatched")
	workID = work.WorkID
	var requested managerchat.Turn
	body, err := json.Marshal(managerchat.Request{RequestID: "pause-from-drawer", Text: "暂停它。", Focus: &managerchat.Reference{Kind: "schedule", ID: schedule.ID}})
	if err != nil {
		t.Fatal(err)
	}
	chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &requested)
	result := waitTurn(t, router, requested.ID, "answered")
	var saved struct{ Status string }
	chatRequest(t, router, "GET", "/work/"+workID, "", 200, &saved)
	if result.Decision != managerchat.ClarifyDecision || result.WorkID != "" || result.RunID != "" || saved.Status != "open" {
		t.Fatalf("the schedule drawer should never change the earlier Work by implication: turn=%+v, Work=%+v", result, saved)
	}
}

func TestConversationFollowupReadsNewEvidenceForDrawerArtifact(t *testing.T) {
	inputs := make(chan managerchat.ReasoningInput, 2)
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			inputs <- input
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "I can report the saved change status."}, nil
		}),
		ResolveFocus: managerchat.ResolveFocus,
		LoadFacts:    managerchat.LoadFacts,
	})
	var artifact ledger.Artifact
	chatRequest(t, router, "POST", "/artifacts", `{"uri":"https://review.example.invalid/c/team/app/+/83"}`, 201, &artifact)
	record := func(merge, revision string, at time.Time) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		snapshot, err := json.Marshal(map[string]string{"merge": merge, "revision": revision})
		if err != nil {
			t.Fatal(err)
		}
		_, err = ledger.Observe(t.Context(), tx, artifact.ID, ledger.Observation{
			ObservedAt: at.Format(time.RFC3339Nano), ExternalUpdatedAt: at.Format(time.RFC3339Nano), Snapshot: snapshot,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	record("open", "head-in-review", now.Add(-time.Minute))
	runningChat(t, chat)
	var receipt managerchat.Turn
	body, err := json.Marshal(managerchat.Request{
		RequestID: "drawer-status", Text: "看看这个 CR。", Focus: &managerchat.Reference{Kind: "artifact", ID: artifact.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	chatRequest(t, router, "POST", "/manager/chat/messages", string(body), 202, &receipt)
	first := waitTurn(t, router, receipt.ID, "answered")
	initial := <-inputs
	if first.Focus == nil || first.Focus.ID != artifact.ID || !strings.Contains(string(initial.Facts), `"revision":"head-in-review"`) {
		t.Fatalf("first reply lost the selected artifact or recorded revision: %+v, %s", first, initial.Facts)
	}

	record("merged", "head-merged", now)
	var history page
	chatRequest(t, router, "GET", "/manager/chat?include_facts=true", "", 200, &history)
	if history.CurrentFocus == nil || history.CurrentFocus.ID != artifact.ID || !strings.Contains(string(history.Facts), `"merge":"merged"`) {
		t.Fatalf("status did not refresh without another turn: %+v, %s", history.CurrentFocus, history.Facts)
	}
	followup := sendTurn(t, router, "followup-cr", "刚才那个 CR 怎么样")
	waitTurn(t, router, followup.ID, "answered")
	latest := <-inputs
	if latest.CurrentFocus == nil || latest.CurrentFocus.ID != artifact.ID || !strings.Contains(string(latest.Facts), `"revision":"head-merged"`) {
		t.Fatalf("follow-up did not receive the same artifact and its newer revision: %+v, %s", latest.CurrentFocus, latest.Facts)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM work_items").Scan(&count); err != nil || count != 0 {
		t.Fatalf("two artifact status messages created Work: %d, %v", count, err)
	}
}
