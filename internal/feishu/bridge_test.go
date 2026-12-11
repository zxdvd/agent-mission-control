package feishu_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type replyCall struct{ original, uuid, text string }

type transportFixture struct {
	appID    string
	mu       sync.Mutex
	calls    []replyCall
	failOnce string
}

func (s *transportFixture) AppID() string { return s.appID }
func (s *transportFixture) Start(ctx context.Context, _ func(context.Context, feishu.IncomingMessage) error) <-chan struct{} {
	done := make(chan struct{})
	go func() { <-ctx.Done(); close(done) }()
	return done
}
func (s *transportFixture) Reply(_ context.Context, original, text, uuid string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, replyCall{original, uuid, text})
	if s.failOnce == original {
		s.failOnce = ""
		return "", errors.New("synthetic response loss")
	}
	return "local-reply-" + uuid, nil
}
func (s *transportFixture) React(context.Context, string, string) error { return nil }
func (s *transportFixture) recorded(original string) []replyCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result []replyCall
	for _, call := range s.calls {
		if call.original == original {
			result = append(result, call)
		}
	}
	return result
}

var bridgeBaseMigrations = []string{ledger.Migration, mission.Migration, execution.Migration, execution.ConcurrencyMigration, feishu.Migration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration, managerchat.Migration, managerchat.UnreadMigration, managerchat.ProjectReceiptMigration, managerchat.DomainReceiptMigration, feishu.DigestMigration, managerchat.DisplayReplyMigration, managerchat.ReplyRefsMigration}

func openBridge(t *testing.T, path string, transport feishu.Transport) (*sql.DB, *feishu.Bridge, http.Handler) {
	t.Helper()
	db, err := platform.Open(path, append(bridgeBaseMigrations, feishu.PrivateChatMigration, feishu.PrivateWorkerProfileMigration, feishu.DigestSourcesMigration, feishu.WorkQuestionDigestMigration, feishu.WorkerDigestMigration, managerchat.ACPMigration, feishu.OriginReplyMigration, managerchat.WorkResultMigration, managerchat.WorkResultStageMigration, managerchat.IndependentWorkMigration, managerchat.DeferredStagesMigration, feishu.DeferredDeliveryMigration, managerchat.StageCompletionMigration, managerchat.SummaryStageCompletionMigration, feishu.WebOriginDigestMigration, feishu.LegacyInputOriginMigration, managerchat.AssignmentReturnMigration, feishu.WebAttentionDigestMigration, feishu.WebWorkDigestMigration)...)
	if err != nil {
		t.Fatal(err)
	}
	bridge := feishu.New(db, transport)
	router := chi.NewRouter()
	bridge.Register(router)
	execution.Register(router, db)
	return db, bridge, router
}

func call(t *testing.T, api http.Handler, method, path string, body any, status int) map[string]any {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	w := httptest.NewRecorder()
	api.ServeHTTP(w, httptest.NewRequest(method, path, reader))
	if w.Code != status {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	var result map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
	}
	return result
}

func event(id, chat, text string) feishu.IncomingMessage {
	return feishu.IncomingMessage{ID: id, ChatID: chat, ChatType: "group", SenderID: "local-user", SenderType: "user", MessageType: "text", Text: text}
}

func receive(t *testing.T, bridge *feishu.Bridge, message feishu.IncomingMessage) {
	t.Helper()
	if err := bridge.Receive(context.Background(), message); err != nil {
		t.Fatal(err)
	}
}

func pair(t *testing.T, bridge *feishu.Bridge, api http.Handler, chat, id string) map[string]any {
	t.Helper()
	code := call(t, api, "POST", "/feishu/pairing", map[string]string{"label": "Local test chat", "profile": "codex"}, 201)
	receive(t, bridge, event(id, chat, code["command"].(string)))
	return code
}

func items(t *testing.T, api http.Handler, path string) []any {
	t.Helper()
	return call(t, api, "GET", path, nil, 200)["items"].([]any)
}

func TestPairingAllowsOnlyTheBoundChatAndCurrentApp(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "test.db")
	wire := &transportFixture{appID: "local-app"}
	db, bridge, api := openBridge(t, path, wire)
	defer db.Close()
	receive(t, bridge, event("pre-pair", "paired", "Do not accept before pairing"))
	old := call(t, api, "POST", "/feishu/pairing", map[string]string{"label": "revoked code"}, 201)
	code := pair(t, bridge, api, "paired", "bind")
	receive(t, bridge, event("reuse", "other-chat", code["command"].(string)))
	receive(t, bridge, event("replace", "other-chat", old["command"].(string)))
	receive(t, bridge, event("wrong-chat", "other-chat", "Do not accept an unbound group"))
	bot := event("bot", "paired", "Do not echo bot messages")
	bot.SenderType = "app"
	receive(t, bridge, bot)

	bound := items(t, api, "/feishu/bindings")
	if len(bound) != 1 {
		t.Fatalf("revoked or reused pairing changed the binding list: %v", bound)
	}
	binding := bound[0].(map[string]any)
	if binding["chat_id"] != nil || binding["label"] != "Local test chat" {
		t.Fatalf("incorrect public binding metadata: %v", binding)
	}
	created, err := time.Parse(time.RFC3339Nano, binding["created_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	first := event("ok", "paired", "  张贴测试结果  ")
	first.CreatedAt = created.Truncate(time.Millisecond)
	receive(t, bridge, first)
	receive(t, bridge, first)
	oldEvent := event("old-unseen", "paired", "Do not replay old messages")
	oldEvent.CreatedAt = created.Add(-time.Minute)
	receive(t, bridge, oldEvent)
	runs := items(t, api, "/runs?target_kind=manager")
	if len(runs) != 1 || runs[0].(map[string]any)["prompt"] != first.Text {
		t.Fatalf("bound input should be accepted as written, once: %v", runs)
	}

	id := binding["id"].(string)
	call(t, api, "PATCH", "/feishu/bindings/"+id, map[string]any{"enabled": false, "revision": 1}, 200)
	paused := event("paused", "paired", "Do not replay while paused")
	// Synthetic delivery without a timestamp still must not replay.
	receive(t, bridge, paused)
	call(t, api, "PATCH", "/feishu/bindings/"+id, map[string]any{"enabled": true, "revision": 2}, 200)
	receive(t, bridge, paused)
	if got := items(t, api, "/runs?target_kind=manager"); len(got) != 1 {
		t.Fatalf("reenabled chat replayed an old input: %v", got)
	}

	otherApp := feishu.New(db, &transportFixture{appID: "different-app"})
	receive(t, otherApp, event("switched", "paired", "Do not inherit other app bindings"))
	if got := items(t, api, "/runs?target_kind=manager"); len(got) != 1 {
		t.Fatalf("app rotation activated another app's binding: %v", got)
	}
	call(t, api, "DELETE", "/feishu/bindings/"+id+"?revision=2", nil, 409)
	call(t, api, "DELETE", "/feishu/bindings/"+id+"?revision=3", nil, 204)
	receive(t, bridge, event("after-unbind", "paired", "Do not resume an unbound chat"))
	if got := items(t, api, "/feishu/bindings"); len(got) != 0 {
		t.Fatalf("unbind left an active chat: %v", got)
	}
}

func wait(t *testing.T, check func() bool) {
	t.Helper()
	end := time.Now().Add(4 * time.Second)
	for time.Now().Before(end) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out waiting for local Feishu delivery")
}

func runBridge(t *testing.T, bridge *feishu.Bridge) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := bridge.Start(ctx)
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

// Record a synthetic execution ending the same way as HC/PMC settlement.
// The tests observe the bridge at the wire and HTTP seams.
func settle(t *testing.T, db *sql.DB, run, summary string, finish bool) {
	t.Helper()
	settleCheckpoint(t, db, run, map[string]string{"summary": summary}, finish)
}

func settleCheckpoint(t *testing.T, db *sql.DB, run string, checkpoint map[string]string, finish bool) {
	t.Helper()
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	status, pending := "running", "claimed"
	if finish {
		status, pending = "finished", "handled"
	}
	if _, err := db.Exec("UPDATE runs SET status=?,checkpoint=? WHERE id=?", status, string(payload), run); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT OR IGNORE INTO run_inputs(run_id,pending_id) SELECT ?,id FROM pending_events WHERE preferred_run=?", run, run); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE pending_events SET state=? WHERE preferred_run=?", pending, run); err != nil {
		t.Fatal(err)
	}
}

func TestRepliesFollowTheirOwnSettledResultAndRetryWithSameUUID(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "test.db")
	wire := &transportFixture{appID: "local-app", failOnce: "message_a"}
	db, bridge, api := openBridge(t, path, wire)
	pair(t, bridge, api, "bound", "bind")
	receive(t, bridge, event("message_a", "bound", "identical request"))
	receive(t, bridge, event("message_b", "bound", "identical request"))
	runs := items(t, api, "/runs?target_kind=manager")
	if len(runs) != 2 {
		t.Fatalf("distinct messages were coalesced: %v", runs)
	}
	b, a := runs[0].(map[string]any)["id"].(string), runs[1].(map[string]any)["id"].(string)

	settle(t, db, a, "Only A result", false)
	stop := runBridge(t, bridge)
	wait(t, func() bool { return len(wire.recorded("bind")) == 1 })
	if got := wire.recorded("message_a"); len(got) != 0 {
		t.Fatalf("a nonterminal checkpoint leaked to chat: %v", got)
	}
	settle(t, db, a, "Only A result", true)
	wait(t, func() bool { return len(wire.recorded("message_a")) >= 1 })
	stop()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, bridge, api = openBridge(t, path, wire)
	defer db.Close()
	receive(t, bridge, event("message_a", "bound", "identical request"))
	if got := items(t, api, "/runs?target_kind=manager"); len(got) != 2 {
		t.Fatalf("restart lost durable message dedup: %v", got)
	}
	settle(t, db, b, "Only B result", true)
	stop = runBridge(t, bridge)
	defer stop()
	wait(t, func() bool {
		return len(wire.recorded("message_a")) >= 2 && len(wire.recorded("message_b")) >= 1
	})
	retries, other := wire.recorded("message_a"), wire.recorded("message_b")
	if len(retries) != 2 || retries[0].uuid != retries[1].uuid || retries[0].text != "Only A result" ||
		len(other) != 1 || other[0].uuid == retries[0].uuid || other[0].text != "Only B result" {
		t.Fatalf("unstable retry or misrouted results: %v %v", retries, other)
	}
}

func TestConfirmedFailureNoticeDoesNotReplaceResultAfterExplicitRetry(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	wire := &transportFixture{appID: "fixture-app"}
	db, bridge, router := openBridge(t, filepath.Join(t.TempDir(), "test.db"), wire)
	defer db.Close()
	pair(t, bridge, router, "bound", "bind")
	receive(t, bridge, event("task", "bound", "A chat delegation"))
	first := items(t, router, "/runs?target_kind=manager")[0].(map[string]any)["id"].(string)
	settle(t, db, first, "Do not send an unconfirmed checkpoint", false)
	if _, err := db.Exec("UPDATE runs SET status='failed',needs_review=1,ended_at=?,error=? WHERE id=?",
		time.Now().UTC().Format(time.RFC3339Nano), "private synthetic error", first); err != nil {
		t.Fatal(err)
	}
	stop := runBridge(t, bridge)
	defer stop()
	wait(t, func() bool { return len(wire.recorded("task")) == 1 })
	notice := wire.recorded("task")[0]
	if notice.text != "执行需核对，请在 PMC 查看。" {
		t.Fatalf("unexpected terminal notice: %q", notice.text)
	}

	call(t, router, "POST", "/runs/"+first+"/reconcile", map[string]bool{"confirmed_inactive": true, "retry": true}, 200)
	pending := items(t, router, "/pending?target_kind=manager")
	if len(pending) != 1 || pending[0].(map[string]any)["state"] != "queued" {
		t.Fatalf("retry should release the original input: %v", pending)
	}
	pendingID := pending[0].(map[string]any)["id"].(string)
	// Supply the confirmed completion of the new attempt on the released input.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,status,checkpoint,created_at,updated_at,ended_at)
		SELECT 'R_fixture_retry',target_kind,target,scope,role,profile,'finished',?, ?,?,? FROM runs WHERE id=?`,
		`{"summary":"Actual result of retry"}`, now, now, now, first); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO run_inputs(run_id,pending_id) VALUES('R_fixture_retry',?)", pendingID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE pending_events SET state='handled' WHERE id=?", pendingID); err != nil {
		t.Fatal(err)
	}
	wait(t, func() bool { return len(wire.recorded("task")) == 2 })
	result := wire.recorded("task")[1]
	if result.text != "Actual result of retry" || result.uuid == notice.uuid {
		t.Fatalf("retry did not produce its own success reply: %v", wire.recorded("task"))
	}

	receive(t, bridge, event("cancelled", "bound", "Cancel this request"))
	var cancelID string
	for _, rv := range items(t, router, "/runs?target_kind=manager") {
		if r := rv.(map[string]any); r["prompt"] == "Cancel this request" {
			cancelID = r["id"].(string)
		}
	}
	if cancelID == "" {
		t.Fatal("missing queued cancellation fixture")
	}
	call(t, router, "POST", "/runs/"+cancelID+"/cancel", nil, 200)
	wait(t, func() bool { return len(wire.recorded("cancelled")) == 1 })
	if cancelled := wire.recorded("cancelled")[0]; cancelled.text != "执行已取消。" {
		t.Fatalf("unexpected cancellation notice: %q", cancelled.text)
	}

	// The original group dispatch still identifies its message after reconciliation
	// moves the input to another attempt. Its failure notice and result are distinct.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	viewer, err := managerchat.Enqueue(t.Context(), tx, managerchat.Request{RequestID: "read-group-receipt", Text: "Check the original message"})
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := feishu.OriginalRunReplies(t.Context(), tx, viewer.ID, first)
	if err != nil || len(receipts) != 2 || receipts[0].Kind != "result" || receipts[1].Kind != "terminal" || !receipts[0].HasReplyID || !receipts[1].HasReplyID {
		t.Fatalf("original group message receipts after retry: %+v, %v", receipts, err)
	}
}

func TestPrivateAndWebManagerShareTurnsAndDelegateOnlyOnRequest(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	cwd := t.TempDir()
	t.Setenv("PMC_AGENT_CWD", cwd)
	wire := &transportFixture{appID: "local-app", failOnce: "private-question"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "test.db"), wire)
	defer db.Close()
	pair(t, bridge, api, "group", "pair-group")
	id := items(t, api, "/feishu/bindings")[0].(map[string]any)["id"].(string)
	call(t, api, "PUT", "/feishu/bindings/"+id+"/digest", map[string]any{"enabled": true, "revision": 1}, 200)
	post := func(id, text, kind string) feishu.IncomingMessage {
		msg := event(id, "private", text)
		msg.ChatType = "p2p"
		msg.MessageType = kind
		return msg
	}
	code := call(t, api, "POST", "/feishu/pairing", map[string]string{"label": "Private test", "profile": "codex", "cwd": cwd}, 201)
	receive(t, bridge, post("hello-too-soon", "你好", "text"))
	receive(t, bridge, post("private-bind", code["command"].(string), "post"))
	const question = "请只读检查当前工作目录，回复目录名即可。不要修改文件。"
	const delegate = "请派 Worker 核对发布记录并登记结果。"
	chat := managerchat.New(db, managerchat.Config{LoadFacts: managerchat.LoadFacts, ApplyAction: managerchat.ApplyAction, Reasoner: digestReasoner(func(in managerchat.ReasoningInput) managerchat.Decision {
		switch in.Message.Text {
		case question:
			var facts struct {
				Dir string `json:"verified_working_directory_name"`
			}
			if err := json.Unmarshal(in.Facts, &facts); err != nil || facts.Dir != filepath.Base(cwd) {
				return managerchat.Decision{Kind: managerchat.ClarifyDecision, Reply: "missing directory evidence"}
			}
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: facts.Dir}
		case delegate:
			return managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "核对发布", Instruction: delegate}
		default:
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "你好"}
		}
	})})
	web := chi.NewRouter()
	chat.Register(web)
	ctx, cancel := context.WithCancel(context.Background())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	stop := runBridge(t, bridge)
	defer stop()
	webTurn := call(t, web, "POST", "/manager/chat/messages", map[string]string{"request_id": "web-check", "text": question, "profile": "codex", "cwd": cwd}, 202)
	receive(t, bridge, post("hello", "你好", "text"))
	receive(t, bridge, post("unsupported-post", "普通富文本", "post"))
	msg := post("private-question", question, "text")
	receive(t, bridge, msg)
	receive(t, bridge, msg)
	wait(t, func() bool { return len(wire.recorded("private-question")) == 2 })
	replies := wire.recorded("private-question")
	webResult := call(t, web, "GET", "/manager/chat/messages/"+webTurn["id"].(string), nil, 200)
	if webResult["state"] != "answered" || replies[0].text != filepath.Base(cwd) || webResult["reply"] != replies[0].text || replies[1] != replies[0] || len(wire.recorded("hello")) != 1 {
		t.Fatal(webResult, replies)
	}
	var turns, work, runs, privateCards int
	err := db.QueryRow(`SELECT (SELECT count(*) FROM manager_chat_turns),(SELECT count(*) FROM work_items),(SELECT count(*) FROM runs),
        (SELECT count(*) FROM feishu_digest_pending p JOIN feishu_inbox i ON i.turn_id=p.source WHERE p.kind='chat')`).Scan(&turns, &work, &runs, &privateCards)
	if err != nil || turns != 3 || work != 0 || runs != 0 || privateCards != 0 {
		t.Fatal(err, turns, work, runs, privateCards)
	}
	wait(t, func() bool {
		var sent string
		return db.QueryRow("SELECT reply_id FROM feishu_outbox WHERE message_id='private-question' AND kind='chat'").Scan(&sent) == nil && sent != ""
	})
	quoted := post("follow-up", "谢谢", "text")
	quoted.ParentID = "local-reply-" + replies[0].uuid
	receive(t, bridge, quoted)
	var anchored bool
	if err := db.QueryRow(`SELECT json_extract(f.request_json,'$.reply_to_turn')=i.turn_id FROM manager_chat_turns f JOIN feishu_inbox i ON i.message_id='private-question' WHERE f.text='谢谢'`).Scan(&anchored); err != nil || !anchored {
		t.Fatal("quoted private turn", err, anchored)
	}
	domain, unrelated := digestDomain(t, db)
	digestQuestion(t, domain, unrelated, "Another Work needs a decision")
	const conclusion = "REL-432 核对完成。两项结果与原范围一致。"
	const tail = "末段工程证据"
	long := conclusion + strings.Repeat("\n"+strings.Repeat("证", 125), 11)
	long += strings.Repeat("证", 1521-len([]rune(long))-len([]rune(tail))) + tail
	const singleConclusion = "按 https://example.invalid/rules/v1.2?view=public 核对，现有资料无法定位到任何已发布规则。"
	const evidence = "已核对的完整链路与证据：(1)"
	single := singleConclusion + evidence
	single += strings.Repeat("证", 1262-len([]rune(single))-len([]rune(tail))) + tail
	const updateID = "U_0011223344556677"
	const revision = "0123456789abcdef0123456789abcdef01234567"
	const registration = "已登记核对来源，保留对照码 abcd123。"
	const version = "已核对发布版本 v2.8.1。"
	const finding = "核对确认公开规则已发布，私有接口未启用。"
	const links = "MR !42 https://git.example.invalid/app/-/merge_requests/42?note=" + updateID + "\n" +
		"CR 81，PR #7\n原卡 https://pmc.example.invalid/#/work/work/W_0011223344556677"
	const overflowURL = "https://example.invalid/long-evidence/"
	multiline := registration + " " + updateID + " U_fedcba9876543210\n\n" +
		version + "\ncommit SHA " + revision + "\n\n" + finding + "\n" + links + "\n" +
		overflowURL + strings.Repeat("a", 500) + "\n" + tail
	const next = "待你处理：这段续办是测试标记，保留在原卡和 Worker 详情。"
	for _, tc := range []struct {
		id, summary, preview string
		openAttention        bool
	}{
		{"long", long, "REL-432 核对完成。\n两项结果与原范围一致。", false},
		{"single-line", single, singleConclusion, false},
		{"multi-paragraph", multiline, registration + "\n" + version + "\n" + finding + "\n" + links, false},
		{"short", "已核对。匹配项为零。", "已核对。\n匹配项为零。", true},
		{"metadata", "工作目录：" + cwd, "详情请在工作台查看", false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			task := post(tc.id, delegate, "text")
			receive(t, bridge, task)
			receive(t, bridge, task)
			wait(t, func() bool { return len(wire.recorded(tc.id)) == 1 })
			history := items(t, web, "/manager/chat")
			turn := history[len(history)-1].(map[string]any)
			rid, workID := turn["run_id"].(string), turn["work_id"].(string)
			run := call(t, api, "GET", "/runs/"+rid, nil, 200)
			ack := wire.recorded(tc.id)[0].text
			if run["role"] != "worker" || run["profile"] != "codex" || run["cwd"] != cwd || strings.Contains(ack, rid) || strings.Contains(ack, workID) || strings.Contains(ack, cwd) || !strings.Contains(ack, "核对发布") || !strings.Contains(ack, "排队") {
				t.Fatal(run, ack)
			}
			if tc.openAttention {
				digestQuestion(t, domain, workID, "Approve the comparison?")
			} else {
				closed := digestQuestion(t, domain, workID, "Already answered?")
				call(t, domain, "PATCH", "/attentions/"+closed, map[string]any{"state": "resolved", "answer": "Yes", "expected_revision": 1}, 200)
			}
			call(t, domain, "PATCH", "/work/"+workID, map[string]string{"continuation_md": next}, 200)
			settleCheckpoint(t, db, rid, map[string]string{"summary": tc.summary, "next": next}, true)
			wait(t, func() bool { return len(wire.recorded(tc.id)) == 2 })
			result := wire.recorded(tc.id)[1]
			if !strings.HasPrefix(result.text, tc.preview+"\n") || !strings.Contains(result.text, "原工作：核对发布") || strings.Count(result.text, "https://") != strings.Count(tc.preview, "https://") || strings.Contains(result.text, workID) {
				t.Errorf("missing conclusion or original Work title: prefix=%t title=%t", strings.HasPrefix(result.text, tc.preview), strings.Contains(result.text, "原工作：核对发布"))
			}
			if strings.Contains(result.text, evidence) || strings.Contains(result.text, tail) || strings.Contains(result.text, next) || strings.Contains(result.text, "无事需你处理") || strings.Contains(result.text, "待你处理") != tc.openAttention {
				t.Errorf("evidence, continuation or unverified action reached private result (%d runes)", len([]rune(result.text)))
			}
			if tc.id == "multi-paragraph" {
				body, _, _ := strings.Cut(result.text, "\n原工作：")
				if strings.Count(body, updateID) != 1 || strings.Contains(body, "U_fedcba9876543210") || strings.Contains(body, revision) ||
					strings.Contains(body, overflowURL) || !strings.HasSuffix(body, "\n…") || len([]rune(body)) > 482 {
					t.Errorf("expected a bounded preview with IDs only inside links, got %q", body)
				}
			}
			saved := call(t, api, "GET", "/runs/"+rid, nil, 200)["checkpoint"].(map[string]any)
			work := call(t, domain, "GET", "/work/"+workID, nil, 200)
			if saved["summary"] != tc.summary || saved["next"] != next || work["continuation_md"] != next {
				t.Error("delivery changed the saved Worker checkpoint or Work continuation")
			}
			var count int
			var uuid string
			if err := db.QueryRow("SELECT count(*),coalesce(max(uuid),'') FROM feishu_outbox WHERE message_id=? AND kind='result'", tc.id).Scan(&count, &uuid); err != nil || count != 1 || uuid != result.uuid {
				t.Fatal("expected one result outbox receipt using the original delivery UUID", count, uuid, err)
			}
		})
	}
}

func TestReceiptStatusShowsOnlyGenuineUserTextAndResetsOnRestart(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "test.db")
	wire := &transportFixture{appID: "cli_fixture"}
	db, bridge, api := openBridge(t, path, wire)
	status := func(r http.Handler) map[string]any {
		return call(t, r, "GET", "/feishu/status", nil, 200)
	}
	if got := status(api); got["app_id"] != wire.AppID() || got["last_message_at"] != nil {
		t.Fatalf("startup invented a receipt: %v", got)
	}
	wrongApp := event("other-app", "unbound-chat", "message from a different app")
	wrongApp.AppID = "cli_other"
	receive(t, bridge, wrongApp)
	bot := event("auto", "unbound-chat", "reply from bot")
	bot.AppID, bot.SenderType = wire.AppID(), "app"
	receive(t, bridge, bot)
	if got := status(api); got["last_message_at"] != nil {
		t.Fatalf("bot or unrelated app activity affected receipt status: %v", got)
	}
	valid := event("mine", "unbound-chat", "ordinary inbound text before pairing")
	valid.AppID = wire.AppID()
	receive(t, bridge, valid)
	got := status(api)
	if stamp, ok := got["last_message_at"].(string); !ok {
		t.Fatalf("received user message could not be verified: %v", got)
	} else if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
		t.Fatal(err)
	}
	if len(items(t, api, "/runs?target_kind=manager")) != 0 || len(items(t, api, "/feishu/bindings")) != 0 {
		t.Fatal("receipt verification accepted work from an unbound chat")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, _, api = openBridge(t, path, wire)
	defer db.Close()
	if got := status(api); got["last_message_at"] != nil {
		t.Fatalf("startup reported a prior process's receipt: %v", got)
	}
}

func (s *transportFixture) SendCard(ctx context.Context, chatID, content, uuid string) (string, error) {
	_, err := s.Reply(ctx, chatID, content, uuid)
	if err != nil {
		return "", err
	}
	return "om_card_" + uuid, nil
}

func TestPrivateChatUpgradeRecoveryAndRevokedBinding(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "restore.db")
	wire := &transportFixture{appID: "private-test"}
	old, err := platform.Open(path, bridgeBaseMigrations...)
	if err != nil {
		t.Fatal(err)
	}
	bridge := feishu.New(old, wire)
	admin := chi.NewRouter()
	bridge.Register(admin)
	bind := func(id string) {
		c := call(t, admin, "POST", "/feishu/pairing", map[string]string{"label": id}, 201)
		msg := event("pair-"+id, id, c["command"].(string))
		msg.ChatType = "p2p"
		receive(t, bridge, msg)
	}
	bind("active")
	bind("revoked")
	var uuid string
	if err := old.QueryRow("SELECT uuid FROM feishu_outbox WHERE message_id='pair-active'").Scan(&uuid); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, bridge, router := openBridge(t, path, wire)
	msg := event("original", "active", "你好")
	msg.ChatType = "p2p"
	receive(t, bridge, msg)
	other := event("before-pause", "revoked", "still queued")
	other.ChatType = "p2p"
	receive(t, bridge, other)
	var id string
	if err := db.QueryRow("SELECT id FROM feishu_bindings WHERE chat_id='revoked'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	call(t, router, "PATCH", "/feishu/bindings/"+id, map[string]any{"enabled": false, "revision": 1}, 200)
	other.ID = "while-paused"
	receive(t, bridge, other)
	call(t, router, "PATCH", "/feishu/bindings/"+id, map[string]any{"enabled": true, "revision": 2}, 200)
	receive(t, bridge, other)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, bridge, _ = openBridge(t, path, wire)
	defer db.Close()
	receive(t, bridge, msg)
	chat := managerchat.New(db, managerchat.Config{})
	ctx, cancel := context.WithCancel(context.Background())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	stop := runBridge(t, bridge)
	defer stop()
	wait(t, func() bool { return len(wire.recorded("original")) == 1 && len(wire.recorded("pair-active")) == 1 })
	if got := wire.recorded("pair-active")[0].uuid; got != uuid {
		t.Fatal("migration changed pending provider receipt", got, uuid)
	}
	if got := wire.recorded("original")[0].text; !strings.Contains(got, "网页 Manager Chat") {
		t.Fatal(got)
	}
	wait(t, func() bool {
		var count int
		return db.QueryRow("SELECT count(*) FROM manager_chat_turns WHERE state='failed'").Scan(&count) == nil && count == 2
	})
	var failed, queued, revokedReplies int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM manager_chat_turns WHERE state='failed'),
		(SELECT count(*) FROM runs),(SELECT count(*) FROM feishu_outbox WHERE message_id IN ('before-pause','while-paused'))`).Scan(&failed, &queued, &revokedReplies); err != nil || failed != 2 || queued != 0 || revokedReplies != 0 {
		t.Fatal(err, failed, queued, revokedReplies)
	}
}
