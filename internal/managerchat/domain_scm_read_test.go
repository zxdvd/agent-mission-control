package managerchat_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

const oldSCMQuestion = "请直接用 PMC 已导入数据整理我自己的旧 MR/CR：仍打开、最近活动至少 30 天前的找最多 5 条，按需我处理、等别人或等 CI、证据不足分组，给直接链接和一行理由。只读，不新建任务、不派 Worker。"

func TestManagerAnswersHistoricalSCMRead(t *testing.T) {
	inputPath := installDSHConversationFixture(t)
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GERRIT_USER", "alice-cr")
	t.Setenv("PMC_SCM_HISTORY", "24h")
	t.Setenv("PMC_TEST_MANAGER_DECISION", quotedDecision(t, map[string]any{"kind": "domain_action", "reply": "读取历史变更", "operation_name": "list_artifacts",
		"operation_args": `{"query":{"audience":"authored","merge":"open","inactive_days":"30","limit":"100"}}`}))
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "manager-read.db"), managerchat.Config{Reasoner: managerchat.NewNativeReasoner(nil), ApplyAction: managerchat.ApplyAction})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	at := time.Now().UTC()
	observed := at.Format(time.RFC3339Nano)
	old := at.AddDate(0, 0, -41).Format(time.RFC3339Nano)
	recent := at.AddDate(0, 0, -2).Format(time.RFC3339Nano)
	link := func(i int) string {
		if i%2 == 0 {
			return fmt.Sprintf("https://gitlab.corp.invalid/team/service/-/merge_requests/%d", i+1)
		}
		return fmt.Sprintf("https://gerrit.corp.invalid/c/team/service/+/%d", i+1)
	}
	for i := range 57 {
		var artifact ledger.Artifact
		chatRequest(t, router, "POST", "/artifacts", fmt.Sprintf(`{"title":"变更 %02d","uri":%q}`, i, link(i)), 201, &artifact)
		owner := "alice"
		if i%2 != 0 {
			owner = "alice-cr"
		}
		date := old
		snapshot := map[string]any{"merge": "open", "revision": "head", "owner_assignment_account": owner, "owner_assignment": "owned"}
		switch i {
		case 0:
			snapshot["gitlab_detailed_merge_status"] = "requested_changes"
		case 1:
			snapshot["submit_records"] = []any{map[string]any{"labels": []any{map[string]string{"label": "Verified", "status": "NEED"}}}}
		case 3:
			date = ""
			snapshot["discovered_updated_at"] = old
		case 51:
			date = recent
		case 52:
			snapshot["discovered_updated_at"] = recent
		case 53:
			date = ""
		case 54:
			snapshot["owner_assignment"] = "not_owned"
		case 55:
			snapshot["merge"] = "merged"
		case 56:
			delete(snapshot, "owner_assignment") // Manually tracked is not verified authorship.
		}
		raw, _ := json.Marshal(snapshot)
		if _, err := db.Exec(`UPDATE artifacts SET sync_status='synced',observed_at=?,checked_at=?,external_updated_at=?,snapshot_json=? WHERE id=?`, observed, observed, date, string(raw), artifact.ID); err != nil {
			t.Fatal(err)
		}
	}
	var before int
	if err := db.QueryRow("SELECT count(*) FROM activity").Scan(&before); err != nil {
		t.Fatal(err)
	}
	reply := fmt.Sprintf("需我处理\n- [变更 00](%s) · %s，已请求修改。\n等别人或等 CI\n- [变更 01](%s) · %s，Verified 门禁待通过。\n证据不足\n- [变更 03](%s) · %s，仅有列表活动记录，下一步由谁处理还不清楚。", link(0), old[:10], link(1), old[:10], link(3), old[:10])
	t.Setenv("PMC_TEST_MANAGER_SUMMARY", quotedDecision(t, map[string]any{"kind": "reply", "reply": reply}))
	runningChat(t, chat)
	requested := sendTurn(t, router, "old-scm", oldSCMQuestion)
	turn := waitTurn(t, router, requested.ID, "answered")
	if turn.Reply != reply || turn.Action == nil || turn.Action.Name != "list_artifacts" || turn.WorkID != "" || turn.RunID != "" {
		t.Fatalf("read answer: %+v", turn)
	}

	raw, err := os.ReadFile(inputPath)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct{ User string }
	if err = json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Message  managerchat.Request
		Evidence struct {
			AsOf   string `json:"as_of"`
			Query  map[string]string
			Result struct {
				Items    []ledger.Artifact
				PageRows int `json:"rows_on_page"`
				Omitted  int `json:"omitted_rows"`
			}
		} `json:"operation_result"`
	}
	if err = json.Unmarshal([]byte(envelope.User), &summary); err != nil {
		t.Fatal(err)
	}
	e := summary.Evidence
	if summary.Message.Text != oldSCMQuestion || e.Query["audience"] != "authored" || e.Query["inactive_days"] != "30" || e.AsOf == "" || e.Result.PageRows != 51 || len(e.Result.Items) != 51 || e.Result.Omitted != 0 {
		t.Fatalf("incomplete read evidence: %d rows, page %d, omitted %d", len(e.Result.Items), e.Result.PageRows, e.Result.Omitted)
	}
	found := map[string]ledger.Artifact{}
	for _, item := range e.Result.Items {
		found[item.URI] = item
	}
	for i := range 51 {
		a, ok := found[link(i)]
		if !ok || a.Delivery.Merge != "open" || i != 3 && a.ExternalUpdatedAt != old {
			t.Fatalf("lost source/date/state for %d", i)
		}
	}
	if !slices.Contains(found[link(0)].Delivery.ReviewSteps, "changes_requested") || !slices.Contains(found[link(1)].Delivery.ReviewSteps, "waiting_checks") || !slices.Contains(found[link(3)].Delivery.ReviewSteps, "unknown") || !strings.Contains(string(found[link(3)].Snapshot), old) {
		t.Fatal("the classification or discovery-only date was lost")
	}
	// A bad second-stage decision must never dispatch or masquerade as an answer.
	t.Setenv("PMC_TEST_MANAGER_SUMMARY", quotedDecision(t, map[string]any{"kind": "create_work", "reply": "派工", "title": "unexpected", "instruction": "dispatch"}))
	second := sendTurn(t, router, "bad-summary", oldSCMQuestion)
	failed := waitTurn(t, router, second.ID, "answered")
	if !strings.Contains(failed.Reply, "待核实") || strings.Contains(failed.Reply, "A_") {
		t.Fatalf("unexpected fallback %q", failed.Reply)
	}
	var records, after int
	if err = db.QueryRow(`SELECT (SELECT count(*) FROM work_items)+(SELECT count(*) FROM runs)+(SELECT count(*) FROM sessions)+(SELECT count(*) FROM schedules)+(SELECT count(*) FROM updates), (SELECT count(*) FROM activity)`).Scan(&records, &after); err != nil || records != 0 || before != after {
		t.Fatalf("business writes after read: %d records, %d/%d activity, %v", records, before, after, err)
	}
}

func quotedDecision(t *testing.T, decision map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	quoted, err := json.Marshal(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return string(quoted)
}
