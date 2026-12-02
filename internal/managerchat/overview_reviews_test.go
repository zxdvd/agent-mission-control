package managerchat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestManagerPersonalHandoffUsesReviewQueue(t *testing.T) {
	const question = "给我接手快照，最多 3 条确需本人评审或决定的事。等 CI 不扰，没有证据可留空，给原链接，不派工。"
	t.Setenv("PMC_GITLAB_USER", "alice")
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "handoff.db"), managerchat.Config{Reasoner: managerchat.NewNativeReasoner(nil)})
	domain := chi.NewRouter()
	coverage := "confirmed"
	platform.Register(domain, db)
	ledger.Register(domain, db, ledger.WithSCMCoverage(func(context.Context, string) (string, error) { return coverage, nil }))
	chat.UseDomainHandler(http.StripPrefix("/api/v1", domain))

	// Use the same initial choice as the reported turn. The loopback model
	// formats only the evidence it actually receives in the second request.
	type evidence struct {
		Counts  map[string]int
		Omitted []string `json:"omitted_groups"`
		Reviews struct {
			Items    []ledger.Artifact
			Coverage struct {
				State string
				Zero  bool `json:"confirmed_zero"`
			}
			Unverified int `json:"unverified_on_read_pages"`
		} `json:"personal_reviews"`
		Attentions []struct{ ID, Title string }
	}
	reads := make(chan evidence, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []struct{ Content []struct{ Text string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Input) != 1 || len(body.Input[0].Content) != 1 {
			http.Error(w, "invalid conversation request", 400)
			return
		}
		var input struct {
			Result *struct{ Result evidence } `json:"operation_result"`
		}
		if err := json.Unmarshal([]byte(body.Input[0].Content[0].Text), &input); err != nil {
			http.Error(w, "invalid evidence", 400)
			return
		}
		decision := map[string]string{"kind": "domain_action", "reply": "读取工作区", "operation_name": "get_overview", "operation_args": "{}"}
		if input.Result != nil {
			data := input.Result.Result
			reads <- data
			var links []string
			for _, q := range data.Attentions {
				links = append(links, fmt.Sprintf("[%s](#/overview/attention/%s)", q.Title, q.ID))
			}
			for _, item := range data.Reviews.Items {
				links = append(links, fmt.Sprintf("[%s](%s)", item.Title, item.URI))
			}
			reply := strings.Join(links[:min(3, len(links))], "\n")
			if reply == "" {
				reply = data.Reviews.Coverage.State
			}
			decision = map[string]string{"kind": "reply", "reply": reply}
		}
		raw, _ := json.Marshal(decision)
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, string(raw))
	}))
	t.Cleanup(model.Close)
	t.Setenv("PMC_CODEX_BIN", filepath.Join("testdata", "codex-conversation.sh"))
	t.Setenv("PMC_TEST_MANAGER_NATIVE_CONFIG", `{"id":2,"result":{"config":{"model":"fixture","model_provider":"fixture","model_providers":{"fixture":{"base_url":"`+model.URL+`/v1","wire_api":"responses"}}}}}`)

	uri := func(project string, number int) string {
		return fmt.Sprintf("https://gitlab.example.org/%s/-/merge_requests/%d", project, number)
	}
	want := []string{uri("team-workspace", 283), uri("team-workspace", 237), uri("ep-claude-market", 74)}
	record := func(link, assignment, review, approvedBy string) {
		t.Helper()
		var a ledger.Artifact
		chatRequest(t, router, "POST", "/artifacts", fmt.Sprintf(`{"title":"MR","uri":%q}`, link), 201, &a)
		now := time.Now().UTC().Format(time.RFC3339Nano)
		snapshot := fmt.Sprintf(`{"merge":"open","revision":"head","review_assignment_account":"alice","review_assignment":%q,"review":%q,"ci":{"status":"running","revision":"head"}%s}`, assignment, review, approvedBy)
		if _, err := db.Exec("UPDATE artifacts SET snapshot_json=?,sync_status='synced',observed_at=?,checked_at=?,external_updated_at=? WHERE id=?", snapshot, now, now, now, a.ID); err != nil {
			t.Fatal(err)
		}
	}
	emptyVotes := `,"approvals":{"approved_by":[]}`
	for _, link := range want {
		record(link, "assigned", "pending", emptyVotes)
	}
	record(uri("ci-only", 1), "not_assigned", "approved", emptyVotes)
	record(uri("already-voted", 2), "assigned", "pending", `,"approvals":{"approved_by":[{"user":{"username":"alice"}}]}`)
	record(uri("unassigned", 3), "not_assigned", "pending", emptyVotes)

	server := httptest.NewServer(http.StripPrefix("/api/v1", router))
	t.Cleanup(server.Close)
	runningChat(t, chat)
	turn := func(id string) (managerchat.Turn, evidence) {
		t.Helper()
		raw, _ := json.Marshal(managerchat.Request{RequestID: id, Profile: "codex", Text: question})
		res, err := http.Post(server.URL+"/api/v1/manager/chat/messages", "application/json", strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var accepted managerchat.Turn
		if err := json.NewDecoder(res.Body).Decode(&accepted); err != nil || res.StatusCode != 202 {
			t.Fatalf("submit: %d, %v", res.StatusCode, err)
		}
		done := waitTurn(t, router, accepted.ID, "answered")
		if done.WorkID != "" || done.RunID != "" || done.Action == nil || done.Action.Name != "get_overview" {
			t.Fatalf("unexpected mutation or route: %+v", done)
		}
		select {
		case data := <-reads:
			return done, data
		default:
			t.Fatalf("answer without evidence: %q", done.Reply)
		}
		return done, evidence{}
	}
	checkReviews := func(data evidence) {
		t.Helper()
		var links []string
		for _, a := range data.Reviews.Items {
			if a.Delivery.PersonalReview != "awaiting_review" {
				t.Fatalf("unexpected review state: %+v", a)
			}
			links = append(links, a.URI)
		}
		slices.Sort(links)
		if !slices.Equal(links, want) {
			t.Fatalf("reviews %v, want %v", links, want)
		}
	}
	slices.Sort(want)
	// Imported history can occupy the entire overview evidence budget.
	if _, err := db.Exec("INSERT INTO activity(kind,object_id,summary,actor,created_at) VALUES('run.failed','R_historical',?,'test',datetime('now','-40 days'))", strings.Repeat("historical failure ", 3000)); err != nil {
		t.Fatal(err)
	}
	done, data := turn("confirmed")
	checkReviews(data)
	if !slices.Contains(data.Omitted, "activity") || data.Counts["attentions"] != 0 || data.Reviews.Coverage.State != "confirmed" || data.Reviews.Coverage.Zero || strings.Count(done.Reply, "](") != 3 {
		t.Fatalf("wrong scope or reply: %+v, %q", data, done.Reply)
	}
	for _, link := range want {
		if !strings.Contains(done.Reply, link) {
			t.Fatal(done.Reply)
		}
	}

	// An ambiguous vote on the first page must not hide known assignments.
	for i := range 11 {
		record(uri("unknown-vote", i+1), "assigned", "pending", "")
	}
	coverage = "partial"
	var project, decision struct{ ID string }
	chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"切换计划"}`, 201, &project)
	chatRequest(t, router, "POST", "/attentions", fmt.Sprintf(`{"target_type":"mission","target_id":%q,"question":"选择切换日期？"}`, project.ID), 201, &decision)
	done, data = turn("mixed")
	checkReviews(data)
	if data.Reviews.Coverage.State != "partial" || data.Reviews.Unverified != 11 || data.Counts["attentions"] != 1 || !strings.Contains(done.Reply, "#/overview/attention/"+decision.ID) || strings.Count(done.Reply, "](") != 3 {
		t.Fatalf("mixed handoff: %+v, %q", data, done.Reply)
	}

	if _, err := db.Exec("UPDATE artifacts SET hidden=1"); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"partial", "confirmed"} {
		coverage = state
		_, data = turn("empty-" + state)
		if len(data.Reviews.Items) != 0 || data.Reviews.Coverage.State != state || data.Reviews.Coverage.Zero != (state == "confirmed") {
			t.Fatalf("bad empty result: %+v", data.Reviews)
		}
	}
	var writes int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM work_items)+(SELECT count(*) FROM runs)+(SELECT count(*) FROM schedules)").Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("unexpected business writes %d, %v", writes, err)
	}
}
