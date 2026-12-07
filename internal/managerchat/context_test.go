package managerchat

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func conversationFactsDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := platform.Open(filepath.Join(t.TempDir(), "conversation.db"), ledger.Migration, mission.Migration, execution.Migration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func conversationArtifact(t *testing.T, db *sql.DB, uri string) ledger.Artifact {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	artifact, err := ledger.RegisterArtifact(t.Context(), tx, ledger.ArtifactInput{URI: uri, Title: "A saved change", Manual: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return artifact
}

func TestConversationFocusUsesKnownArtifactAcrossFollowupsWithoutWork(t *testing.T) {
	db := conversationFactsDB(t)
	const uri = "https://review.example.invalid/c/team/project/+/83"
	artifact := conversationArtifact(t, db, uri)
	other := conversationArtifact(t, db, "https://review.example.invalid/c/team/project/+/88")
	opening := Request{Text: "看看这个改动。", Focus: &Reference{Kind: "artifact", ID: artifact.ID}}
	focus, err := ResolveFocus(t.Context(), db, opening, nil)
	if err != nil || focus == nil || focus.ID != artifact.ID {
		t.Fatalf("drawer focus not resolved: %+v, %v", focus, err)
	}
	followup := Request{Text: "刚才那个 CR 怎么样"}
	again, err := ResolveFocus(t.Context(), db, followup, focus)
	if err != nil || again == nil || *again != *focus {
		t.Fatalf("explicit focus lost on follow-up: %+v, %v", again, err)
	}
	ref := Request{Text: "再看看这条：https://review.example.invalid/c/team/project/+/88/2。", Focus: focus}
	changed, err := ResolveFocus(t.Context(), db, ref, focus)
	if err != nil || changed == nil || changed.ID != other.ID {
		t.Fatalf("the new known URI should change focus: %+v, %v", changed, err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM work_items").Scan(&count); err != nil || count != 0 {
		t.Fatalf("resolving conversation focus should leave Work untouched: %d, %v", count, err)
	}
}

func TestConversationFactsRefreshLifecycleAndExcludeRawProviderPayload(t *testing.T) {
	db := conversationFactsDB(t)
	artifact := conversationArtifact(t, db, "https://review.example.invalid/c/team/project/+/83")
	ctx := t.Context()
	now := time.Now().UTC()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	_, err = ledger.Observe(ctx, tx, artifact.ID, ledger.Observation{
		ObservedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), ExternalUpdatedAt: now.Add(-time.Hour).Format(time.RFC3339Nano),
		Snapshot: json.RawMessage(`{"merge":"open","review":"approved","revision":"exact-head","base_revision":"exact-base","secret_debug":"fixture-secret"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	input := ReasoningInput{Message: Request{Text: "刚才那个 CR 怎么样"}, CurrentFocus: &Reference{Kind: "artifact", ID: artifact.ID}}
	before, err := LoadFacts(ctx, db, input)
	if err != nil || !strings.Contains(string(before), `"merge":"open"`) || !strings.Contains(string(before), `"revision":"exact-head"`) ||
		!strings.Contains(string(before), `"base_revision":"exact-base"`) || strings.Contains(string(before), "fixture-secret") {
		t.Fatalf("initial facts lost evidence or exposed raw detail: %s, %v", before, err)
	}
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ledger.MergeDiscoveryEvidence(ctx, tx, artifact.ID, ledger.DiscoveryEvidence{Merge: "merged", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	after, err := LoadFacts(ctx, db, input)
	if err != nil || !strings.Contains(string(after), `"merge":"merged"`) || !strings.Contains(string(after), `"merge_source":"discovery"`) ||
		!strings.Contains(string(after), `"review":"unknown"`) || !strings.Contains(string(after), `"freshness":"stale"`) {
		t.Fatalf("facts did not refresh from source list without overstating detail: %s, %v", after, err)
	}
}

func TestConversationFactsUsePersistedWorkCheckpointAndExactReferences(t *testing.T) {
	db := conversationFactsDB(t)
	ctx := t.Context()
	artifact := conversationArtifact(t, db, "https://files.example.invalid/result?access_token=fixture-private-url")
	const stamp = "2026-12-02T02:00:00Z"
	for _, write := range []struct {
		statement string
		args      []any
	}{
		{`INSERT INTO work_items(id,title,status,created_at,updated_at) VALUES('W_known','Existing responsibility','open',?,?)`, []any{stamp, stamp}},
		{`INSERT INTO artifact_links(work_id,artifact_id,relation) VALUES('W_known',?,'related')`, []any{artifact.ID}},
		{`INSERT INTO runs(id,target_kind,target,scope,role,status,error,context_hash,checkpoint,created_at,updated_at)
			VALUES('R_saved','work','W_known','work:W_known','worker','finished','fixture-private-debug','fixture-private-hash',?,?,?)`,
			[]any{`{"summary":"Recorded checkpoint","next":"Verify again","extra_token":"fixture-private-checkpoint"}`, stamp, stamp}},
		{`INSERT INTO updates(id,target_type,target_id,kind,summary,evidence_refs,actor,run_id,created_at)
			VALUES('U_saved','work','W_known','progress','Recorded progress','[]','','R_saved',?)`, []any{stamp}},
	} {
		if _, err := db.ExecContext(ctx, write.statement, write.args...); err != nil {
			t.Fatal(err)
		}
	}
	input := ReasoningInput{Message: Request{Text: "刚才那个的进度呢？还有 W_nonexistent。"},
		CurrentFocus: &Reference{Kind: "artifact", ID: artifact.ID}}
	raw, err := LoadFacts(ctx, db, input)
	if err != nil {
		t.Fatal(err)
	}
	var facts conversationFacts
	if err := json.Unmarshal(raw, &facts); err != nil {
		t.Fatal(err)
	}
	if len(facts.Work) != 1 || facts.Work[0].ID != "W_known" || len(facts.Work[0].RecentUpdates) != 1 ||
		len(facts.Runs) != 1 || facts.Runs[0].ID != "R_saved" || facts.Runs[0].Status != "finished" || facts.Runs[0].CheckpointSummary != "Recorded checkpoint" {
		t.Fatalf("the saved Work and Run result should still be visible after the old turn leaves history: %s", raw)
	}
	if len(facts.References.Found) != 0 || len(facts.References.Missing) != 1 || facts.References.Missing[0].ID != "W_nonexistent" ||
		len(facts.Artifacts) != 1 || facts.Artifacts[0].URI != "https://files.example.invalid/result" || strings.Contains(string(raw), "fixture-private") {
		t.Fatalf("unexpected inferred identifiers or private diagnostic/provider fields in context: %s", raw)
	}
	if _, err := db.ExecContext(ctx, `UPDATE work_items SET status='paused' WHERE id='W_known'`); err != nil {
		t.Fatal(err)
	}
	refreshed, err := LoadFacts(ctx, db, input)
	if err != nil || !strings.Contains(string(refreshed), `"status":"paused"`) || !strings.Contains(string(refreshed), "Recorded checkpoint") {
		t.Fatalf("fresh business state and last recorded result should both remain available: %s, %v", refreshed, err)
	}
}

func TestConversationResolvesAnAlreadySharedShortWorkLink(t *testing.T) {
	db := conversationFactsDB(t)
	id := platform.ID("W")
	if _, err := db.ExecContext(t.Context(), `INSERT INTO work_items(id,title,status,created_at,updated_at)
		VALUES(?,'Shared Work','open','','')`, id); err != nil {
		t.Fatal(err)
	}
	link := "https://pmc.example.invalid/#/work/" + id
	for _, tc := range []struct {
		suffix string
		valid  bool
	}{
		{"", true},
		{"?detailTab=verification", true},
		{"/extra", false},
		{"%2Fextra", false},
	} {
		focus, err := ResolveFocus(t.Context(), db, Request{Text: "Read " + link + tc.suffix}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tc.valid && (focus == nil || *focus != (Reference{Kind: "work", ID: id})) || !tc.valid && focus != nil {
			t.Errorf("unexpected focus for link suffix %q: %+v", tc.suffix, focus)
		}
	}
}

func TestConversationFactsDistinguishCurrentNextStepFromAnEarlierHandoff(t *testing.T) {
	db := conversationFactsDB(t)
	ctx := t.Context()
	artifact := conversationArtifact(t, db, "https://review.example.invalid/c/team/project/+/135")
	const workID, handoff = "W_delivery", "Wait for the linked change to merge"
	now := time.Now().UTC()
	savedAt := now.Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err := db.ExecContext(ctx, `INSERT INTO work_items(id,title,status,continuation_md,created_at,updated_at)
		VALUES(?,'Finish the delivery','open',?,?,?)`, workID, handoff, savedAt, savedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO artifact_links(work_id,artifact_id,relation) VALUES(?,?,'produces')`, workID, artifact.ID); err != nil {
		t.Fatal(err)
	}
	input := ReasoningInput{Message: Request{Text: "下一步是什么？"}, CurrentFocus: &Reference{Kind: "artifact", ID: artifact.ID}}
	read := func() json.RawMessage {
		t.Helper()
		raw, err := LoadFacts(ctx, db, input)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := read()
	if !strings.Contains(string(before), `"continuation_md":"`+handoff+`"`) || strings.Contains(string(before), `"next_step"`) {
		t.Fatalf("the saved handoff is current before newer lifecycle evidence: %s", before)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ledger.MergeDiscoveryEvidence(ctx, tx, artifact.ID, ledger.DiscoveryEvidence{Merge: "merged", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	after := read()
	var facts struct {
		Work []struct {
			ID                     string
			Continuation           string                 `json:"continuation_md"`
			HistoricalContinuation string                 `json:"historical_continuation_md"`
			NextStep               *platform.WorkNextStep `json:"next_step"`
		}
	}
	if err := json.Unmarshal(after, &facts); err != nil {
		t.Fatal(err)
	}
	if len(facts.Work) != 1 || facts.Work[0].ID != workID {
		t.Fatalf("facts lost the Work linked to the focused artifact: %s", after)
	}
	work := facts.Work[0]
	if work.Continuation != "" || work.HistoricalContinuation != handoff || work.NextStep == nil ||
		work.NextStep.Kind != "merged" || work.NextStep.ArtifactID != artifact.ID || work.NextStep.Source != "discovery" {
		t.Fatalf("the new merge evidence should supersede the old handoff in current facts: %s", after)
	}
	if _, err := db.ExecContext(ctx, `UPDATE work_items SET status='done' WHERE id=?`, workID); err != nil {
		t.Fatal(err)
	}
	completed := read()
	if strings.Contains(string(completed), `"next_step"`) || !strings.Contains(string(completed), handoff) {
		t.Fatalf("completed Work should retain its recorded handoff without a current next step: %s", completed)
	}
}
