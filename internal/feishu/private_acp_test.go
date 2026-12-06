package feishu_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

func TestPrivateACPRetryAfterLocalDispatchRollback(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("../managerchat/testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "acp-wire")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", log)
	t.Setenv("ACP_TEST_PRIVATE_PRESET", "1")
	t.Setenv("PMC_RUNTIME_DISABLED", "1")

	wire := &transportFixture{appID: "retry-fixture"}
	db, bridge, admin := openBridge(t, filepath.Join(root, "chat.db"), wire)
	defer db.Close()
	web := chi.NewRouter()
	chat := managerchat.New(db, managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction, PrivateReplies: bridge})
	chat.Register(web)
	execution.Register(web, db)
	call(t, web, "PATCH", "/settings/models", map[string]any{
		"revision": 0,
		"presets": []map[string]string{
			{"id": "manager-choice", "profile": "dsh", "model": "fixture-manager"},
			{"id": "worker-choice", "profile": "dsh", "model": "fixture-worker"},
		},
		"defaults": map[string]string{"manager": "manager-choice"},
	}, 200)
	private := func(id, text string) {
		msg := event(id, "private", text)
		msg.ChatType = "p2p"
		receive(t, bridge, msg)
	}
	code := call(t, admin, "POST", "/feishu/pairing", map[string]string{"label": "local", "profile": "codex", "cwd": root}, 201)
	private("bind", code["command"].(string))
	ctx, cancel := context.WithCancel(t.Context())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	defer runBridge(t, bridge)()

	latest := func(message, state string) map[string]any {
		t.Helper()
		var turn map[string]any
		wait(t, func() bool {
			turns := items(t, web, "/manager/chat")
			turn = turns[len(turns)-1].(map[string]any)
			return turn["text"] == message && turn["state"] == state
		})
		return turn
	}
	prompts := func() int {
		t.Helper()
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), `"session/prompt"`)
	}
	const choose = "本次 Worker 使用预设：worker-choice。"
	const seed = choose + "派一个 Worker 核对样本。"
	private("seed", seed)
	first := latest(seed, "dispatched")
	workID, oldRun := first["work_id"].(string), first["run_id"].(string)
	settle(t, db, oldRun, "Prior result", true)

	request := choose + "续原卡，再派一轮只读核对。fixture retry " + workID
	private("rollback", request)
	failed := latest(request, "failed")
	failure, _ := failed["error"].(map[string]any)
	if failure["code"] != "model_choice_required" || failed["work_id"] != nil || failed["run_id"] != nil {
		t.Fatal("expected a rejected dispatch", failed)
	}
	wait(t, func() bool { return len(wire.recorded("rollback")) == 1 })
	if prompts() != 2 || len(items(t, web, "/runs")) != 1 {
		t.Fatal("the failed dispatch was automatically retried or saved a Run")
	}
	if err := os.WriteFile(log+".retry", nil, 0600); err != nil {
		t.Fatal(err)
	}
	turnID := failed["id"].(string)
	if retry := call(t, web, "POST", "/manager/chat/messages/"+turnID+"/retry", nil, 202); retry["id"] != turnID {
		t.Fatal("retry lost its original turn", retry)
	}
	wait(t, func() bool { return len(wire.recorded("rollback")) == 2 })
	retried := call(t, web, "GET", "/manager/chat/messages/"+turnID, nil, 200)
	runID, ok := retried["run_id"].(string)
	if retried["state"] != "dispatched" || retried["work_id"] != workID || !ok || runID == oldRun ||
		prompts() != 3 || len(items(t, web, "/runs")) != 2 || !strings.Contains(wire.recorded("rollback")[1].text, "已在原工作下安排执行") {
		t.Fatal("explicit retry did not dispatch exactly once back to the original Work and private message", retried, wire.recorded("rollback"))
	}
	settle(t, db, runID, "Retried result", true)

	withReply := choose + "续原卡，再派一轮只读核对。fixture published-conflict " + workID
	private("published", withReply)
	alreadyPublished := latest(withReply, "failed")
	failure, _ = alreadyPublished["error"].(map[string]any)
	if failure["code"] != "model_choice_required" || len(wire.recorded("published")) != 1 || wire.recorded("published")[0].text != "early visible answer" {
		t.Fatal("expected rollback after the origin reply was sent", alreadyPublished, wire.recorded("published"))
	}
	call(t, web, "POST", "/manager/chat/messages/"+alreadyPublished["id"].(string)+"/retry", nil, 202)
	settled := latest(withReply, "answered")
	if settled["decision"] != "reply" || settled["run_id"] != nil || prompts() != 4 || len(items(t, web, "/runs")) != 2 || len(wire.recorded("published")) != 1 {
		t.Fatal("retry repeated a turn with a published reply", settled, wire.recorded("published"))
	}
}

func TestPrivateWorkerPresetAppliesOnlyToCurrentExplicitChoice(t *testing.T) {
	root := t.TempDir()
	peer, err := filepath.Abs("../managerchat/testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "acp-wire")
	t.Setenv("PMC_MANAGER_DSH_BIN", peer)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", log)
	t.Setenv("ACP_TEST_PRIVATE_PRESET", "1")
	t.Setenv("PMC_RUNTIME_DISABLED", "1")

	wire := &transportFixture{appID: "private-preset"}
	db, bridge, admin := openBridge(t, filepath.Join(root, "chat.db"), wire)
	defer db.Close()
	web := chi.NewRouter()
	chat := managerchat.New(db, managerchat.Config{GlobalACP: true, ApplyAction: managerchat.ApplyAction})
	chat.Register(web)
	execution.Register(web, db)
	call(t, web, "PATCH", "/settings/models", map[string]any{
		"revision": 0,
		"presets": []map[string]string{
			{"id": "manager-choice", "profile": "dsh", "model": "fixture-manager"},
			{"id": "worker-choice", "profile": "dsh", "model": "fixture-worker"},
		},
		"defaults": map[string]string{"manager": "manager-choice"},
	}, 200)
	private := func(id, text string) feishu.IncomingMessage {
		msg := event(id, "private", text)
		msg.ChatType = "p2p"
		return msg
	}
	code := call(t, admin, "POST", "/feishu/pairing", map[string]string{"label": "local", "profile": "codex", "cwd": root}, 201)
	receive(t, bridge, private("bind", code["command"].(string)))
	ctx, cancel := context.WithCancel(t.Context())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	defer runBridge(t, bridge)()

	submit := func(id, text string) map[string]any {
		t.Helper()
		receive(t, bridge, private(id, text))
		wait(t, func() bool { return len(wire.recorded(id)) == 1 })
		turns := items(t, web, "/manager/chat")
		turn := turns[len(turns)-1].(map[string]any)
		if turn["text"] != text {
			t.Fatal("missing latest paired turn", turn)
		}
		return turn
	}
	const assign = "派工，只读核对测试样本。"
	const selection = "本次 Worker 使用预设：worker-choice。"
	turnCases := []struct{ id, text, profile string }{
		{"explicit", selection + assign, "dsh"},
		{"default", assign, "codex"},
		{"negative", "不要给本次 Worker 使用预设：worker-choice。" + assign, ""},
		{"recommendation", "此前推荐 worker-choice。" + assign, ""},
		{"quoted", "> 本次 Worker 使用预设：worker-choice\n" + assign, ""},
		{"different", "本次 Worker 使用预设：manager-choice。" + assign, ""},
	}
	var originalWork, originalRun string
	for _, tc := range turnCases {
		turn := submit(tc.id, tc.text)
		if tc.profile == "" {
			if turn["state"] != "failed" || turn["run_id"] != nil || turn["work_id"] != nil {
				t.Fatalf("%s unexpectedly accepted a preset: %v", tc.id, turn)
			}
			continue
		}
		runID, ok := turn["run_id"].(string)
		if turn["state"] != "dispatched" || !ok || turn["disposition"] != "queued" {
			t.Fatalf("%s did not queue a Worker: %v", tc.id, turn)
		}
		run := call(t, web, "GET", "/runs/"+runID, nil, 200)
		if run["role"] != "worker" || run["profile"] != tc.profile || run["status"] != "queued" {
			t.Fatalf("%s queued the wrong execution: %v", tc.id, run)
		}
		if tc.id == "explicit" {
			originalWork, originalRun = turn["work_id"].(string), runID
			model, _ := run["model_selection"].(map[string]any)
			if model["preset_id"] != "worker-choice" || model["model"] != "fixture-worker" {
				t.Fatal("queued Worker did not use the exact preset", run)
			}
		}
	}
	if runs := items(t, web, "/runs"); len(runs) != 2 {
		t.Fatal("unexpected persisted executions", runs)
	}
	settle(t, db, originalRun, "Prior DSH result", true)
	if conflict := submit("conflict", selection+"续原卡，核对权限。fixture conflict "+originalWork); conflict["state"] != "failed" || conflict["run_id"] != nil {
		t.Fatal("conflicting Manager preset was accepted", conflict)
	}
	continued := submit("continue", selection+"续原卡，再派一轮只读核对。fixture continue "+originalWork)
	newRun, ok := continued["run_id"].(string)
	if continued["state"] != "dispatched" || continued["work_id"] != originalWork || !ok || newRun == originalRun {
		t.Fatal("the explicit preset did not continue the original Work", continued)
	}
	if busy := submit("busy", selection+"续原卡，再派一轮只读核对。fixture busy "+originalWork); busy["disposition"] != "already_arranged" || busy["blocking_run_id"] != newRun || busy["run_id"] != nil {
		t.Fatal("the explicit preset could replace an active execution", busy)
	}
	run := call(t, web, "GET", "/runs/"+newRun, nil, 200)
	model, _ := run["model_selection"].(map[string]any)
	prior := call(t, web, "GET", "/runs/"+originalRun, nil, 200)
	if run["target"] != originalWork || run["role"] != "worker" || run["profile"] != "dsh" || run["status"] != "queued" ||
		model["preset_id"] != "worker-choice" || model["model"] != "fixture-worker" || prior["status"] != "finished" || len(items(t, web, "/runs")) != 3 {
		t.Fatal("expected exactly one new Worker with the selected preset and both executions intact", run, prior)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if wire := string(data); strings.Count(wire, `"session/new"`) != 1 || strings.Count(wire, `"value":"fixture-manager"`) != len(turnCases)+3 || strings.Contains(wire, `"value":"fixture-worker"`) {
		t.Fatal("expected the configured Manager model throughout the same ACP session", wire)
	}
}

// One shared conversation, one local mutation. Lose the server after the
// operation commits but before its reply can be recorded or delivered.
func TestPrivateGlobalACPRecoversWithoutRepeatingOperationOrReply(t *testing.T) {
	root := t.TempDir()
	fixture, err := filepath.Abs("../managerchat/testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "acp-wire")
	t.Setenv("PMC_DSH_BIN", fixture)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", log)
	wire := &transportFixture{appID: "isolated-acp"}
	path := filepath.Join(root, "chat.db")
	db, bridge, admin := openBridge(t, path, wire)
	private := func(id, text string) feishu.IncomingMessage {
		msg := event(id, "private", text)
		msg.ChatType = "p2p"
		return msg
	}
	code := call(t, admin, "POST", "/feishu/pairing", map[string]string{"label": "local", "profile": "codex"}, 201)
	receive(t, bridge, private("bind", code["command"].(string)))
	committed := make(chan struct{})
	start := func(interrupt bool) (http.Handler, func()) {
		backend := chi.NewRouter()
		mission.Register(backend, db)
		chat := managerchat.New(db, managerchat.Config{GlobalACP: true})
		chat.UseDomainHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.StripPrefix("/api/v1", backend).ServeHTTP(w, r)
			if interrupt && r.Method == "POST" {
				close(committed)
				<-r.Context().Done()
			}
		}))
		chat.Register(backend)
		ctx, cancel := context.WithCancel(context.Background())
		done := chat.Start(ctx)
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		return backend, stop
	}
	web, stop := start(true)
	stopWire := runBridge(t, bridge)
	receive(t, bridge, private("first", "private-first-marker"))
	wait(t, func() bool { return len(wire.recorded("first")) == 1 })
	webTurn := call(t, web, "POST", "/manager/chat/messages", map[string]string{"text": "web-middle-marker", "request_id": "web-middle"}, 202)
	wait(t, func() bool {
		return call(t, web, "GET", "/manager/chat/messages/"+webTurn["id"].(string), nil, 200)["state"] == "answered"
	})
	goal := private("goal", "record synthetic goal")
	goal.ParentID = "local-reply-" + wire.recorded("first")[0].uuid
	receive(t, bridge, goal)
	select {
	case <-committed:
	case <-time.After(4 * time.Second):
		t.Fatal("operation was not executed")
	}
	stop()
	stopWire()
	db.Close()
	db, bridge, _ = openBridge(t, path, wire)
	defer db.Close()
	web, stop = start(false)
	defer stop()
	stopWire = runBridge(t, bridge)
	defer stopWire()
	receive(t, bridge, goal)
	wait(t, func() bool { return len(wire.recorded("goal")) == 1 })
	history := call(t, web, "GET", "/manager/chat", nil, 200)["items"].([]any)
	var goals, outbox int
	if err := db.QueryRow("SELECT count(*) FROM missions WHERE title='ACP synthetic goal'").Scan(&goals); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT count(*) FROM feishu_outbox WHERE message_id='goal'").Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	if goals != 1 || outbox != 1 || len(history) != 3 || len(wire.recorded("goal")) != 1 {
		t.Fatalf("goals=%d outbox=%d turns=%d", goals, outbox, len(history))
	}
	var operation map[string]any
	for _, item := range history {
		entry := item.(map[string]any)
		if entry["text"] == goal.Text {
			operation, _ = entry["action"].(map[string]any)
		}
	}
	if operation["status"] != "unknown" {
		t.Fatalf("missing uncertain operation receipt: %v", operation)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	wireText := string(data)
	if strings.Count(wireText, "\"session/new\"") != 1 || strings.Count(wireText, "\"session/prompt\"") != 3 || strings.Count(wireText, "private-first-marker") != 2 || strings.Count(wireText, "web-middle-marker") != 1 {
		t.Fatal("expected one shared session, one prompt per turn and only the explicitly quoted old turn")
	}
}

type heldPrivateTransport struct {
	transportFixture
	entered chan struct{}
	release chan struct{}
}

func (s *heldPrivateTransport) Reply(ctx context.Context, original, text, uuid string) (string, error) {
	if original == "early" {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		select {
		case <-s.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return s.transportFixture.Reply(ctx, original, text, uuid)
}

func TestPrivateACPReplyConfirmedBeforeEndAndRecoveredOnce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "chat.db")
	fixture, err := filepath.Abs("../managerchat/testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", fixture)
	t.Setenv("PMC_MANAGER_CWD", root)
	log := filepath.Join(root, "wire")
	t.Setenv("ACP_TEST_LOG", log)
	wire := &heldPrivateTransport{transportFixture: transportFixture{appID: "private-fixture", failOnce: "unconfirmed"}, entered: make(chan struct{}, 1), release: make(chan struct{})}
	db, b, admin := openBridge(t, path, wire)
	defer db.Close()
	private := func(id, text string) feishu.IncomingMessage {
		msg := event(id, "private", text)
		msg.ChatType = "p2p"
		return msg
	}
	pair := call(t, admin, "POST", "/feishu/pairing", map[string]string{"label": "fixture", "profile": "codex"}, 201)
	receive(t, b, private("bind", pair["command"].(string)))
	result := make(chan string, 1)
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var confirmed bool
		err := db.QueryRow("SELECT sent_at<>'' AND reply_id<>'' FROM feishu_outbox WHERE message_id='early' AND kind='chat'").Scan(&confirmed)
		if err != nil || !confirmed {
			result <- "missing persisted acknowledgement"
		} else {
			result <- string(body)
		}
		<-r.Context().Done()
	}))
	defer gate.Close()
	t.Setenv("ACP_TEST_GATE", gate.URL)
	start := func() func() {
		chat := managerchat.New(db, managerchat.Config{GlobalACP: true, PrivateReplies: b})
		backend := chi.NewRouter()
		mission.Register(backend, db)
		chat.UseDomainHandler(http.StripPrefix("/api/v1", backend))
		ctx, cancel := context.WithCancel(context.Background())
		done := chat.Start(ctx)
		return func() { cancel(); <-done }
	}
	receive(t, b, private("early", "early reply fixture"))
	stop := start()
	defer stop()
	select {
	case <-wire.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("original private reply never reached transport")
	}
	state := func() (string, string, string, int) {
		t.Helper()
		var state, reply, ack string
		var count int
		err := db.QueryRow(`SELECT t.state,t.display_reply,coalesce(o.reply_id,''),(SELECT count(*) FROM feishu_outbox WHERE message_id='early')
   FROM feishu_inbox i JOIN manager_chat_turns t ON i.turn_id=t.id LEFT JOIN feishu_outbox o ON i.app_id=o.app_id AND i.message_id=o.message_id AND o.kind='chat' WHERE i.message_id='early'`).Scan(&state, &reply, &ack, &count)
		if err != nil {
			t.Fatal(err)
		}
		return state, reply, ack, count
	}
	st, reply, ack, count := state()
	if st != "thinking" || reply != "early visible answer" || ack != "" || count != 1 {
		t.Fatal(st, reply, ack, count)
	}
	close(wire.release)
	select {
	case status := <-result:
		if status != "sent" {
			t.Fatal(status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tool did not receive transport confirmation")
	}
	st, _, ack, count = state()
	if st != "thinking" || ack == "" || count != 1 {
		t.Fatal(st, ack, count)
	}
	stop() // the ACP peer is still waiting to emit end_turn
	db.Close()
	db, b, _ = openBridge(t, path, wire)
	defer db.Close()
	stopRecovered := start()
	defer stopRecovered()
	wait(t, func() bool { st, _, _, _ := state(); return st == "answered" })
	st, reply, ack, count = state()
	if reply != "early visible answer" || count != 1 || len(wire.recorded("early")) != 1 {
		t.Fatal(st, reply, ack, count)
	}
	data, err := os.ReadFile(log)
	if err != nil || strings.Count(string(data), "\"session/prompt\"") != 1 {
		t.Fatal("repeated interrupted turn", err)
	}
	// A lost transport acknowledgement still lets PMC commit the authorized final operation.
	receive(t, b, private("unconfirmed", "early reply fixture unconfirmed delivery: record synthetic goal"))
	wait(t, func() bool {
		var done bool
		err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM missions WHERE title='ACP synthetic goal')`).Scan(&done)
		return err == nil && done
	})
	var pending int
	if err := db.QueryRow(`SELECT count(*) FROM feishu_outbox WHERE message_id='unconfirmed' AND kind='chat'
		AND sent_at='' AND reply_id='' AND abandoned_at='' AND attempts=1`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("expected one retained unconfirmed reply, got %d (%v)", pending, err)
	}

}
