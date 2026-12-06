package managerchat_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestOriginManagerReviewsOneTimedWorkOnce(t *testing.T) {
	for _, boundary := range []string{"due", "cancelled_after_due", "rescheduled_after_due", "taken_over_after_due", "edited_during_review"} {
		t.Run(boundary, func(t *testing.T) { checkTimedReview(t, boundary) })
	}
}
func checkTimedReview(t *testing.T, boundary string) {
	config := managerchat.Config{GlobalACP: true, ResolveFocus: managerchat.ResolveFocus, LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction}
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), config)
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	root, start := chatWorkerFixture(t, db)
	peer, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	wire := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", wire)
	reached, release := make(chan struct{}), make(chan struct{})
	releaseReview := sync.OnceFunc(func() { close(release) })
	if boundary == "edited_during_review" {

		gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(reached)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(gate.Close)
		t.Cleanup(releaseReview)
		t.Setenv("ACP_TEST_REVIEW_GATE", gate.URL)
	}
	work := actionJSON(t, router, "POST", "/work", `{"title":"One timed sample"}`, "", 201)["id"].(string)
	stop := runningChat(t, chat)
	original := sendTurn(t, router, "one-review", "Review sample "+work+" yourself in one second and write the observed value on that card.")
	receipt := waitTurn(t, router, original.ID, "answered")
	stop()
	items := actionJSON(t, router, "GET", "/schedules", "", "", 200)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["review_by"] != "origin_manager" {
		t.Fatalf("missing original Manager schedule: %v", items)
	}
	schedule := items[0].(map[string]any)["id"].(string)
	if !strings.Contains(receipt.Reply, schedule) || !strings.Contains(receipt.Reply, work) {
		t.Fatalf("missing saved review receipt: %s", receipt.Reply)
	}
	// A raw caller cannot acquire a global conversation by providing a Work ID.
	actionJSON(t, router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"after":"1s","review_by":"origin_manager"}`, work), "", 409)
	value := platform.ID("sample")
	actionJSON(t, router, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"finding","summary":%q}`, work, value), "", 201)
	stopTick := start()
	waitAction(t, func() bool {
		return actionJSON(t, router, "GET", "/schedules/"+schedule, "", "", 200)["state"] == "completed"
	})
	stopTick()
	var history page
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	if len(history.Items) != 2 || history.Items[1].State != "queued" {
		t.Fatal("expected one durable occurrence", history.Items)
	}
	switch boundary {
	case "cancelled_after_due":
		actionJSON(t, router, "POST", "/schedules/"+schedule+"/cancel", `{"revision":1}`, "", 200)
	case "rescheduled_after_due":
		s := actionJSON(t, router, "PATCH", "/schedules/"+schedule, `{"revision":1,"after":"24h"}`, "", 200)
		if s["state"] != "active" || s["review_by"] != "origin_manager" {
			t.Fatal("reschedule lost its owner or new due time", s)
		}
	case "taken_over_after_due":
		actionJSON(t, router, "PATCH", "/work/"+work, `{"start_work":true}`, "", 200)
	}
	before := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)["revision"].(float64)
	start()
	restarted := managerchat.New(db, config)
	runningChat(t, restarted)
	if boundary == "edited_during_review" {
		select {
		case <-reached:
		case <-time.After(5 * time.Second):
			t.Fatal("review did not reach the ACP decision")
		}
		actionJSON(t, router, "PATCH", "/work/"+work, `{"continuation_md":"Operator next"}`, "", 200)
		releaseReview()
	}
	result := waitTurn(t, router, history.Items[1].ID, "answered")
	card := actionJSON(t, router, "GET", "/work/"+work, "", "", 200)
	want := ""
	prompts := 1
	switch boundary {
	case "due":
		want, prompts = "Reviewed "+value, 2
		before++
		if result.WorkID != work {
			t.Fatal("lost Work identity", result)
		}
	case "edited_during_review":
		want, prompts = "Operator next", 2
		before++
	}
	if card["continuation_md"] != want || card["revision"] != before {
		t.Fatalf("unexpected write: %s revision %v", card["continuation_md"], card["revision"])
	}
	raw, err := os.ReadFile(wire)
	if err != nil {
		t.Fatal(err)
	}
	chatRequest(t, router, "GET", "/manager/chat", "", 200, &history)
	if len(history.Items) != 2 || strings.Count(string(raw), `"session/prompt"`) != prompts || strings.Count(string(raw), `"session/resume"`) != prompts-1 || len(actionJSON(t, router, "GET", "/runs", "", "", 200)["items"].([]any)) != 0 {
		t.Fatal("duplicate review, new session or execution")
	}
}
