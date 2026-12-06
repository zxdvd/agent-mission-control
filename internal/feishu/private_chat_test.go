package feishu_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestExistingCodexPrivateBindingUsesWebManagerDefault(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	dir := t.TempDir()
	t.Setenv("PMC_AGENT_CWD", dir)
	repo := filepath.Join(dir, "team-workspace", "repos", "ep-services")
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	fixtures := filepath.Join("..", "managerchat", "testdata")
	t.Setenv("PMC_DSH_BIN", filepath.Join(fixtures, "dsh-conversation.sh"))
	t.Setenv("FIXTURE_MANAGER_INPUT", filepath.Join(dir, "manager-input"))
	t.Setenv("PMC_CODEX_BIN", filepath.Join(fixtures, "codex-conversation.sh"))
	t.Setenv("PMC_TEST_MANAGER_NATIVE_CONFIG", `{"id":2,"result":{"config":{"model":"native-codex","model_provider":"fixture","model_providers":{"fixture":{"base_url":"https://no-key.invalid/v1","wire_api":"responses"}}}}}`)
	const answer = "网页默认 Manager 已回复。"
	t.Setenv("PMC_TEST_MANAGER_DECISION", `"{\"kind\":\"reply\",\"reply\":\"网页默认 Manager 已回复。\"}"`)
	wire := &transportFixture{appID: "local-app"}
	path := filepath.Join(dir, "upgrade.db")
	old, err := platform.Open(path, append(bridgeBaseMigrations, feishu.PrivateChatMigration)...)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := old.Exec(`INSERT INTO sessions(id,harness,host,cwd,native_id,profile,created_at,updated_at)
		VALUES('S_prior','codex',?,?,'prior','codex','','')`, host, repo); err != nil {
		t.Fatal(err)
	}
	legacyBridge := feishu.New(old, wire)
	admin := chi.NewRouter()
	legacyBridge.Register(admin)
	execution.Register(admin, old)
	call(t, admin, "PATCH", "/settings/models", map[string]any{
		"revision": 0, "presets": []map[string]string{{"id": "web-default", "profile": "dsh", "model": "magpie"}},
		"defaults": map[string]string{"manager": "web-default", "worker": "web-default"},
	}, 200)
	private := func(id, text string) feishu.IncomingMessage {
		msg := event(id, "private", text)
		msg.ChatType = "p2p"
		return msg
	}
	code := call(t, admin, "POST", "/feishu/pairing", map[string]string{"label": "旧私聊", "profile": "codex"}, 201)
	receive(t, legacyBridge, private("bind", code["command"].(string)))

	startChat := func(db *sql.DB, api chi.Router) func() {
		chat := managerchat.New(db, managerchat.Config{Reasoner: managerchat.NewNativeReasoner(db), ApplyAction: managerchat.ApplyAction})
		chat.Register(api)
		ctx, cancel := context.WithCancel(t.Context())
		done := chat.Start(ctx)
		return func() { cancel(); <-done }
	}
	const question = "你好"
	// Reproduce the request and inbox link persisted by 8185829 before starting its reasoner.
	tx, err := old.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	previous, err := managerchat.Enqueue(t.Context(), tx, managerchat.Request{RequestID: "feishu:old", Text: question, Profile: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO feishu_inbox(app_id,message_id,binding_id,received_at,turn_id)
		SELECT app_id,'old',id,created_at,? FROM feishu_bindings WHERE chat_id='private'`, previous.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	stopLegacy := startChat(old, admin)
	// Exercise the historical error outbox before upgrading its schema.
	wait(t, func() bool {
		if _, err := feishu.DeliverNext(legacyBridge, t.Context()); err != nil {
			t.Fatal(err)
		}
		var sent string
		return old.QueryRow("SELECT sent_at FROM feishu_outbox WHERE message_id='old' AND kind='chat_error'").Scan(&sent) == nil && sent != ""
	})
	stopLegacy()
	if got := wire.recorded("old")[0].text; !strings.Contains(got, "requires API-key access") {
		t.Fatalf("legacy private turn did not reproduce the reported failure: %q", got)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	db, bridge, api := openBridge(t, path, wire)
	defer db.Close()
	web := chi.NewRouter()
	stop := startChat(db, web)
	defer stop()
	stopDelivery := runBridge(t, bridge)
	defer stopDelivery()
	result := call(t, web, "POST", "/manager/chat/messages/"+previous.ID+"/retry", nil, 202)
	if result["id"] != previous.ID {
		t.Fatal("retry replaced the legacy turn", result)
	}
	wait(t, func() bool {
		var state string
		return db.QueryRow("SELECT state FROM manager_chat_turns WHERE id=?", previous.ID).Scan(&state) == nil && (state == "failed" || state == "answered")
	})
	if retried := call(t, web, "GET", "/manager/chat/messages/"+previous.ID, nil, 200); retried["reply"] != answer {
		t.Fatal("retry of the failed private turn did not use the Web default", retried)
	}
	wait(t, func() bool { return len(wire.recorded("old")) == 2 })
	webTurn := call(t, web, "POST", "/manager/chat/messages", map[string]string{"request_id": "web-default", "text": question}, 202)
	receive(t, bridge, private("new", question))
	wait(t, func() bool { return len(wire.recorded("new")) == 1 })
	webReply := call(t, web, "GET", "/manager/chat/messages/"+webTurn["id"].(string), nil, 200)
	if webReply["reply"] != answer || wire.recorded("new")[0].text != answer || wire.recorded("old")[1].text != answer {
		t.Fatal("expected the same DSH answer", webReply, wire.recorded("new"), wire.recorded("old"))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manager-input"))
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct{ Model string }
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Model != "magpie" {
		t.Fatal("private chat did not select the saved Web Manager model", envelope, err)
	}
	if runs := items(t, api, "/runs"); len(runs) != 0 {
		t.Fatal("simple conversation created runs", runs)
	}
	t.Setenv("PMC_TEST_MANAGER_DECISION", `"{\"kind\":\"create_work\",\"reply\":\"收到\",\"title\":\"EPT 三平台差异只读核对（飞书试用）\",\"instruction\":\"只读核对，勿修改。\"}"`)
	msg := private("delegate", "请新建一件工作『EPT 三平台差异只读核对（飞书试用）』，并明确派一个 Codex Worker。绝对工作目录 "+repo+"。只读核对，勿修改。")
	receive(t, bridge, msg)
	receive(t, bridge, msg)
	wait(t, func() bool { return len(wire.recorded("delegate")) == 1 })
	runs := items(t, api, "/runs")
	if len(runs) != 1 {
		t.Fatal("delegation did not create exactly one Run", runs, wire.recorded("delegate"))
	}
	run := runs[0].(map[string]any)
	if run["role"] != "worker" || run["profile"] != "codex" || run["cwd"] != repo || strings.Contains(wire.recorded("delegate")[0].text, repo) || strings.Contains(wire.recorded("delegate")[0].text, run["id"].(string)) || !strings.Contains(wire.recorded("delegate")[0].text, "已创建工作") {
		t.Fatal("delegation lost the paired executor or receipt", run, wire.recorded("delegate"))
	}
	receive(t, bridge, private("unregistered", "请新建工作，派一个 Codex Worker，工作目录："+t.TempDir()+"。只读核对。"))
	wait(t, func() bool { return len(wire.recorded("unregistered")) == 1 })
	notice := wire.recorded("unregistered")[0].text
	var works, attempts int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM work_items),(SELECT count(*) FROM runs)").Scan(&works, &attempts); err != nil ||
		works != 1 || attempts != 1 || !strings.Contains(notice, "没有派工") {
		t.Fatal("rejected directory dispatched or lost its private reply", err, works, attempts, notice)
	}
}
