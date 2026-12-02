package managerchat_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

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
