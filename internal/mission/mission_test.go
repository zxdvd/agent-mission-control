package mission_test

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type record map[string]any

func client(t *testing.T) func(method, path, body string, status int) record {
	t.Helper()
	db, err := platform.Open(filepath.Join(t.TempDir(), "pmc.db"), mission.Migration, mission.ProjectDefaultCWDMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return missionClient(t, db)
}

func missionClient(t *testing.T, db *sql.DB) func(method, path, body string, status int) record {
	router := chi.NewRouter()
	mission.Register(router, db)
	return func(method, path, body string, status int) record {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, status, response.Body)
		}
		var output record
		if err := json.Unmarshal(response.Body.Bytes(), &output); err != nil {
			t.Fatal(err)
		}
		return output
	}
}

func payload(t *testing.T, fields record) string {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestBatchRecordsAnswersAndWithdrawalWithoutClosingUnansweredQuestions(t *testing.T) {
	request := client(t)
	create := func(question string) record {
		return request("POST", "/attentions", payload(t, record{"question": question}), 201)
	}
	cache := create("Which compatibility strategy should we use?")
	frontend := create("Can the frontend change merge?")
	backend := create("Who can approve the backend change?")
	evidence := request("POST", "/updates", `{"kind":"fact","summary":"Observed the merged frontend change","actor":"manager"}`, 201)
	cacheDecision := record{"attention_id": cache["id"], "state": "resolved", "answer": "Use the compatibility fallback", "expected_revision": 1}
	frontendDecision := record{
		"attention_id": frontend["id"], "state": "withdrawn", "reason": "The change already merged",
		"expected_revision": 1, "evidence_refs": []any{evidence["id"]},
	}
	batch := record{"request_id": "conversation-32-message-1", "actor": "manager", "decisions": []record{cacheDecision, frontendDecision}}
	first := request("POST", "/decisions/batch", payload(t, batch), 200)
	repeated := request("POST", "/decisions/batch", payload(t, batch), 200)
	if payload(t, first) != payload(t, repeated) {
		t.Fatalf("retry changed the receipt: %v, %v", first, repeated)
	}
	cacheDecision["answer"] = "Remove compatibility support"
	request("POST", "/decisions/batch", payload(t, batch), 409)
	open := request("GET", "/attentions?state=open", "", 200)["items"].([]any)
	if len(open) != 1 || open[0].(map[string]any)["id"] != backend["id"] {
		t.Fatalf("expected backend question to remain open: %v", open)
	}
	if got := request("GET", "/attentions/"+cache["id"].(string), "", 200); got["answer"] != "Use the compatibility fallback" || got["state"] != "resolved" {
		t.Fatalf("answer missing: %v", got)
	}
	if got := request("GET", "/attentions/"+frontend["id"].(string), "", 200); got["state"] != "withdrawn" || got["reason"] != "The change already merged" {
		t.Fatalf("withdrawal missing: %v", got)
	}
	decisions := request("GET", "/updates?kind=decision", "", 200)["items"].([]any)
	if len(decisions) != 2 {
		t.Fatalf("expected exactly two durable decisions: %v", decisions)
	}
}

func TestStaleDecisionRollsBackEntireBatchAndShowsCurrentQuestion(t *testing.T) {
	request := client(t)
	first := request("POST", "/attentions", `{"question":"Use a compatibility shim?"}`, 201)
	second := request("POST", "/attentions", `{"question":"Merge the frontend change?"}`, 201)
	secondPath := "/attentions/" + second["id"].(string)
	request("PATCH", secondPath, `{"expected_revision":1,"question":"Merge frontend after new checks?"}`, 200)
	failed := request("POST", "/decisions/batch", payload(t, record{
		"request_id": "stale-batch",
		"decisions": []record{
			{"attention_id": first["id"], "expected_revision": 1, "state": "resolved", "answer": "Use compatibility shim"},
			{"attention_id": second["id"], "expected_revision": 1, "state": "withdrawn", "reason": "It was already merged"},
		},
		"updates": []record{{"kind": "highlight", "summary": "Frontend merged"}},
	}), 409)
	current := failed["current"].(map[string]any)
	if current["question"] != "Merge frontend after new checks?" || current["revision"] != float64(2) {
		t.Fatalf("stale edit should return latest question: %v", failed)
	}
	for _, path := range []string{"/updates?kind=decision", "/highlights"} {
		if got := request("GET", path, "", 200)["items"].([]any); len(got) != 0 {
			t.Fatalf("atomic rollback left records in %s: %v", path, got)
		}
	}
	if got := request("GET", "/attentions/"+first["id"].(string), "", 200); got["state"] != "open" || got["revision"] != float64(1) {
		t.Fatalf("the first question changed during rollback: %v", got)
	}
}

func TestPlanFocusCanCrossMissionsAndCarryForward(t *testing.T) {
	request := client(t)
	goal := request("POST", "/missions", `{"title":"Reliable coding handoffs","kind":"goal","objective":"Preserve responsibility overnight"}`, 201)
	service := request("POST", "/missions", `{"title":"Monitor backend health","kind":"service"}`, 201)
	last := request("POST", "/plans", `{"title":"Last week","period_start":"2026-11-23","period_end":"2026-11-29"}`, 201)
	lastEntries := "/plans/" + last["id"].(string) + "/entries"
	overflow := request("POST", lastEntries, payload(t, record{
		"target_type": "mission", "target_id": goal["id"], "status": "committed", "title": "Demonstrate resume after shutdown",
	}), 201)
	this := request("POST", "/plans", `{"title":"This week","period_start":"2026-11-30","period_end":"2026-12-06","expected_outcomes":"Run both checks"}`, 201)
	thisPath := "/plans/" + this["id"].(string)
	thisEntries := thisPath + "/entries"
	request("POST", thisEntries, payload(t, record{
		"target_type": "mission", "target_id": service["id"], "status": "committed", "focus_order": 2, "title": "Record latency baseline",
	}), 201)
	carried := request("POST", thisEntries, payload(t, record{
		"target_type": "mission", "target_id": goal["id"], "status": "committed", "focus_order": 1,
		"title": "Verify resume", "carryover_from": overflow["id"], "reason": "Prior test environment was unavailable",
	}), 201)
	detail := request("GET", thisPath, "", 200)
	entries := detail["entries"].([]any)
	if len(entries) != 2 || entries[0].(map[string]any)["id"] != carried["id"] || entries[1].(map[string]any)["target_id"] != service["id"] {
		t.Fatalf("plan entries not displayed in focus order across missions: %v", entries)
	}
	result := request("PATCH", thisPath, `{"status":"closed","reason":"Plan window ended","expected_revision":1}`, 200)
	if result["reason"] != "Plan window ended" || result["expected_outcomes"] != "Run both checks" {
		t.Fatalf("plan update overwrote existing contents: %v", result)
	}
	if current := request("GET", "/missions/"+goal["id"].(string), "", 200); current["status"] != "open" {
		t.Fatalf("closing time window changed the durable mission: %v", current)
	}
}
