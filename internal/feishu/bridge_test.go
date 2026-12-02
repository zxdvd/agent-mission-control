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
	return "local-reply", nil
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

func openBridge(t *testing.T, path string, transport feishu.Transport) (*sql.DB, *feishu.Bridge, http.Handler) {
	t.Helper()
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration, execution.ConcurrencyMigration, feishu.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration, managerchat.Migration, managerchat.UnreadMigration, managerchat.ProjectReceiptMigration, managerchat.DomainReceiptMigration, feishu.DigestMigration)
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
	payload, err := json.Marshal(map[string]string{"summary": summary})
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
	if notice.text != "执行需核对，请在 PMC 查看。 Run "+first {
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
	if cancelled := wire.recorded("cancelled")[0]; cancelled.text != "执行已取消。 Run "+cancelID {
		t.Fatalf("unexpected cancellation notice: %q", cancelled.text)
	}
}

func TestPrivateChatAcceptsOrdinaryTextAfterPairing(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "test.db"), &transportFixture{appID: "local-app"})
	defer db.Close()
	code := call(t, api, "POST", "/feishu/pairing", map[string]string{"label": "Private test chat"}, 201)
	bind := event("private-bind", "private", code["command"].(string))
	bind.ChatType = "p2p"
	receive(t, bridge, bind)

	message := event("private-task", "private", "A direct message without a bot mention")
	message.ChatType = "p2p"
	receive(t, bridge, message)
	got := items(t, api, "/runs?target_kind=manager")
	if len(got) != 1 || got[0].(map[string]any)["prompt"] != message.Text {
		t.Fatalf("private chat message was not added to Manager: %v", got)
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
