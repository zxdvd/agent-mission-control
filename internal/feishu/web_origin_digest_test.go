package feishu_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/executionchannel"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// Synthetic completion and transport, with real chat, dispatch requests, execution
// credentials, input coalescing and digest claims. Both callers use the same Work.
func TestWebDelegationStaysAtOriginWhenWorkerIsReused(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	wire := &transportFixture{appID: "app", failOnce: "group"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "origin.db"), wire)
	defer db.Close()
	startReminderGroup(t, bridge, api, "group")
	router, work := digestDomain(t, db)
	web := chi.NewRouter()
	chat := managerchat.New(db, managerchat.Config{Reasoner: digestReasoner(func(managerchat.ReasoningInput) managerchat.Decision {
		return managerchat.Decision{Kind: managerchat.DomainDecision, Operation: &managerops.Input{Name: "create_run", Body: json.RawMessage(`{"target_kind":"manager","target":"audit","prompt":"Coordinate the checks"}`)}}
	})})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", api))
	chat.Register(web)
	ctx, cancel := context.WithCancel(t.Context())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	origin := call(t, web, "POST", "/manager/chat/messages", map[string]string{"request_id": "web-request", "text": "Coordinate the checks"}, 202)["id"].(string)
	var parent string
	wait(t, func() bool {
		turn := call(t, web, "GET", "/manager/chat/messages/"+origin, nil, 200)
		parent, _ = turn["run_id"].(string)
		return turn["state"] == "answered" && parent != ""
	})
	settle(t, db, parent, "Private coordination", false)
	// Substitute for launch only. Dispatch and update use the authenticated caller.
	asRun := func(run, token string, handler http.Handler) http.Handler {
		hash := executionchannel.ContextHash(token)
		if _, err := db.Exec("INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,?,1)", hash, run); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("UPDATE runs SET context_hash=?,attempt=1 WHERE id=?", hash, run); err != nil {
			t.Fatal(err)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(execution.Header, token)
			caller, err := execution.Resolve(r.Context(), db, token)
			if err != nil {
				t.Fatal(err)
			}
			handler.ServeHTTP(w, r.WithContext(platform.WithActor(r.Context(), caller.ID)))
		})
	}
	authenticated := asRun(parent, strings.Repeat("b", 64), api)
	dispatch := func(handler http.Handler, prompt string) string {
		return call(t, handler, "POST", "/runs", map[string]string{"target_kind": "work", "target": work, "profile": "codex", "prompt": prompt}, 202)["id"].(string)
	}
	previous := dispatch(api, "Original shared check")
	settle(t, db, previous, "Still running", false)
	if got := dispatch(api, "Shared verification"); got != previous {
		t.Fatal("expected to append to the active scope")
	}
	for _, prompt := range []string{"Private verification", "Shared verification", "Private verification"} {
		if got := dispatch(authenticated, prompt); got != previous {
			t.Fatalf("append started %s instead of returning %s", got, previous)
		}
	}
	var actors string
	if err := db.QueryRow(`SELECT json_extract(e.payload,'$.input_actors') FROM pending_events p
		JOIN events e ON e.id=p.event_id WHERE p.prompt='Shared verification'`).Scan(&actors); err != nil {
		t.Fatal(err)
	}
	var sources []string
	if err := json.Unmarshal([]byte(actors), &sources); err != nil || len(sources) != 2 || sources[0] != "" || sources[1] != parent {
		t.Fatalf("coalesced input lost its two dispatch sources: %s", actors)
	}
	settle(t, db, previous, "Independent terminal marker", true)
	// Drive the claim boundary with the two accepted inputs. The receipt returned
	// above is the old Run; the successor is the one reading both instructions.
	worker := dispatch(api, "Shared verification")
	if worker == previous {
		t.Fatal("expected a new execution after the previous terminal receipt")
	}
	claimed, err := db.Exec(`INSERT INTO run_inputs(run_id,pending_id) SELECT ?,id FROM pending_events
		WHERE target=? AND state='queued' AND preferred_run=''`, worker, work)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := claimed.RowsAffected(); err != nil || n != 2 {
		t.Fatalf("expected two input claims, got %d: %v", n, err)
	}
	if _, err = db.Exec(`UPDATE pending_events SET state='handled' WHERE id IN (SELECT pending_id FROM run_inputs WHERE run_id=?)`, worker); err != nil {
		t.Fatal(err)
	}
	settle(t, db, worker, "Reading the inputs", false)
	workerAPI := chi.NewRouter()
	execution.Register(workerAPI, db)
	workerAPI.Mount("/", router)
	write := asRun(worker, strings.Repeat("c", 64), workerAPI)
	for _, kind := range []string{"finding", "result", "highlight"} {
		saved := call(t, write, "POST", "/updates", map[string]string{"kind": kind, "summary": "Private Worker " + kind, "target_type": "work", "target_id": work}, 201)
		if saved["run_id"] != worker || saved["actor"] != worker {
			t.Fatalf("update lacks the actual Worker: %v", saved)
		}
	}
	question := call(t, write, "POST", "/attentions", map[string]string{"question": "Private decision marker", "target_type": "work", "target_id": work}, 201)
	if got := call(t, router, "GET", "/attentions/"+question["id"].(string), nil, 200); got["question"] != "Private decision marker" || got["state"] != "open" {
		t.Fatalf("private decision was not kept on the original ledger: %v", got)
	}
	digestQuestion(t, router, work, "Shared decision marker")
	other := call(t, router, "POST", "/work", map[string]string{"title": "Second component"}, 201)["id"].(string)
	grandchild := call(t, write, "POST", "/runs", map[string]string{"target_kind": "work", "target": other, "profile": "codex", "prompt": "Check the second component"}, 202)["id"].(string)
	settle(t, db, grandchild, "Private nested result", true)
	settle(t, db, worker, "Private terminal marker", true)
	call(t, router, "POST", "/updates", map[string]string{"kind": "result", "summary": "Shared operator marker", "target_type": "work", "target_id": work}, 201)
	at := time.Now().Add(time.Hour)
	tickDigest(t, bridge, at)
	tickDigest(t, bridge, at.Add(time.Minute))
	got := wire.recorded("group")
	if len(got) != 2 || got[0] != got[1] || !strings.Contains(got[0].text, "Shared decision marker") || !strings.Contains(got[0].text, "Shared operator marker") || !strings.Contains(got[0].text, "Independent terminal marker") || strings.Contains(got[0].text, "Private") || strings.Contains(got[0].text, "Manager 回复") {
		t.Fatalf("unexpected initial card or retry: %v", got)
	}
	turn := call(t, web, "GET", "/manager/chat/messages/"+origin, nil, 200)
	if turn["run_id"] != parent || turn["state"] != "answered" {
		t.Fatalf("lost original Web receipt: %v", turn)
	}
	if got := call(t, api, "GET", "/runs/"+worker, nil, 200)["checkpoint"]; !strings.Contains(fmt.Sprint(got), "Private terminal marker") {
		t.Fatalf("lost original Worker result: %v", got)
	}
	// Older callers could reuse a pinned model selected by a different Run. An
	// unmarked append with no creator receipt must not borrow that selector's origin.
	if _, err := db.Exec(`UPDATE events SET payload=json_remove(payload,'$.input_actors')
		WHERE id IN (SELECT event_id FROM pending_events WHERE prompt IN ('Private verification','Shared verification'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE pending_events SET model_selection=json_object('source','pinned_session','selected_by_run_id',?)
		WHERE prompt IN ('Private verification','Shared verification')`, previous); err != nil {
		t.Fatal(err)
	}
	call(t, router, "POST", "/updates", map[string]string{"kind": "highlight", "summary": "Private legacy marker", "target_type": "work", "target_id": work, "run_id": worker}, 201)
	call(t, router, "POST", "/updates", map[string]string{"kind": "result", "summary": "Second shared marker", "target_type": "work", "target_id": work}, 201)
	tickDigest(t, bridge, at.Add(10*time.Minute))
	got = wire.recorded("group")
	if len(got) != 3 || strings.Contains(got[2].text, "Private") || !strings.Contains(got[2].text, "Second shared marker") {
		t.Fatalf("legacy input took its model selector's origin: %v", got)
	}

}
