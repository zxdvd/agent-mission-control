package feishu_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestManagerComparesRunDirectoriesAndOriginalReplies(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	wire := &transportFixture{appID: "local-app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "run-evidence.db"), wire)
	defer db.Close()
	type receipt struct {
		Kind       string
		SentAt     string `json:"sent_at"`
		HasReplyID bool   `json:"has_reply_id"`
	}
	type run struct {
		ID, Role, Profile, CWD, Status string
		NeedsReview                    bool      `json:"needs_review"`
		Original                       []receipt `json:"feishu_original_replies"`
	}
	evidence := make(chan []run, 1)
	chat := managerchat.New(db, managerchat.Config{LoadFacts: managerchat.WithRunReplyFacts(feishu.OriginalRunReplies), ApplyAction: managerchat.ApplyAction, Reasoner: digestReasoner(func(in managerchat.ReasoningInput) managerchat.Decision {
		if strings.HasPrefix(in.Message.Text, "dispatch ") {
			return managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "EPT 只读核对", Instruction: "compare saved release facts"}
		}
		var facts struct{ Runs []run }
		if err := json.Unmarshal(in.Facts, &facts); err != nil {
			t.Error(err)
		}
		if strings.Contains(string(in.Facts), "outbox-body-canary") || strings.Contains(string(in.Facts), "local-reply-") {
			t.Error("outbox text or provider message identifiers entered Manager facts")
		}
		var lines []string
		for _, r := range facts.Runs {
			if !strings.Contains(in.Message.Text, r.ID) {
				continue
			}
			var sent []string
			for _, receipt := range r.Original {
				if receipt.SentAt != "" && receipt.HasReplyID {
					sent = append(sent, receipt.Kind)
				}
			}
			lines = append(lines, fmt.Sprintf("%s %s %s %s needs_review=%t sent=%s", r.ID, r.Role, r.Profile, r.CWD, r.NeedsReview, strings.Join(sent, ",")))
		}
		evidence <- facts.Runs
		return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: strings.Join(lines, "\n")}
	})})
	web := chi.NewRouter()
	chat.Register(web)
	ctx, cancel := context.WithCancel(t.Context())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	stop := runBridge(t, bridge)
	defer stop()
	private := func(channel, id, text string) {
		msg := event(id, channel, text)
		msg.ChatType = "p2p"
		receive(t, bridge, msg)
	}
	var ids []string
	root := t.TempDir()
	dirs := []string{filepath.Join(root, "workspace"), filepath.Join(root, "repos", "ep-services")}
	for i, channel := range []string{"old", "new"} {
		dir := dirs[i]
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		code := call(t, api, "POST", "/feishu/pairing", map[string]string{"label": channel, "profile": "codex", "cwd": dir}, 201)
		private(channel, "bind-"+channel, code["command"].(string))
		private(channel, "request-"+channel, "dispatch "+channel)
		var id string
		wait(t, func() bool {
			return db.QueryRow("SELECT t.run_id FROM feishu_inbox i JOIN manager_chat_turns t ON t.id=i.turn_id WHERE i.message_id=?", "request-"+channel).Scan(&id) == nil && id != ""
		})
		ids = append(ids, id)
		settle(t, db, id, "Worker later read "+dirs[1], true)
		wait(t, func() bool {
			var count int
			return db.QueryRow("SELECT count(*) FROM feishu_outbox WHERE message_id=? AND kind IN ('chat','result') AND sent_at<>'' AND reply_id<>''", "request-"+channel).Scan(&count) == nil && count == 2
		})
		saved := call(t, api, "GET", "/runs/"+id, nil, 200)
		if saved["cwd"] != dir || saved["role"] != "worker" || saved["profile"] != "codex" {
			t.Fatal("bad execution fixture", saved)
		}
	}
	if _, err := db.Exec("UPDATE runs SET needs_review=1 WHERE id=?", ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE feishu_outbox SET text='outbox-body-canary' WHERE kind IN ('chat','result')"); err != nil {
		t.Fatal(err)
	}
	question := fmt.Sprintf("只读比较 %s 和 %s 的启动目录、角色、执行配置、需复核和飞书原消息送达。", ids[0], ids[1])
	webRead := func(key string) ([]run, string) {
		t.Helper()
		turn := call(t, web, "POST", "/manager/chat/messages", map[string]string{"request_id": key, "text": question}, 202)
		var answer map[string]any
		wait(t, func() bool {
			answer = call(t, web, "GET", "/manager/chat/messages/"+turn["id"].(string), nil, 200)
			return answer["state"] == "answered"
		})
		if answer["work_id"] != nil || answer["run_id"] != nil {
			t.Fatalf("read dispatched work: %v", answer)
		}
		return <-evidence, answer["reply"].(string)
	}
	check := func(rows []run, bothBindings bool) {
		t.Helper()
		byID := map[string]run{}
		for _, r := range rows {
			byID[r.ID] = r
		}
		for i, id := range ids {
			r := byID[id]
			if r.CWD != dirs[i] || r.Role != "worker" || r.Profile != "codex" || r.Status != "finished" || r.NeedsReview != (i == 0) {
				t.Fatalf("Manager lost execution evidence for %s: %+v", id, r)
			}
			want := 2
			if !bothBindings && i == 0 {
				want = 0
			}
			if len(r.Original) != want {
				t.Fatalf("%s original receipts: %+v, want %d", id, r.Original, want)
			}
			for j, v := range r.Original {
				if v.Kind != []string{"chat", "result"}[j] || !v.HasReplyID || v.SentAt == "" {
					t.Fatalf("incomplete receipt: %+v", v)
				}
			}
		}
	}
	rows, reply := webRead("web-compare")
	check(rows, true)
	for i, id := range ids {
		want := fmt.Sprintf("%s worker codex %s needs_review=%t sent=chat,result", id, dirs[i], i == 0)
		if !slices.Contains(strings.Split(reply, "\n"), want) {
			t.Fatalf("answer lost per-run evidence: %s", reply)
		}
	}
	private("new", "compare", question)
	wait(t, func() bool { return len(wire.recorded("compare")) == 1 })
	check(<-evidence, false)

	// An acknowledgement and another message's result must not fill the gap.
	if _, err := db.Exec("UPDATE feishu_outbox SET reply_id='' WHERE message_id='request-old' AND kind='result'"); err != nil {
		t.Fatal(err)
	}
	rows, reply = webRead("web-recheck")
	if strings.Count(reply, "sent=chat,result") != 1 {
		t.Fatal("incorrect delivery confirmation", reply)
	}
	for _, r := range rows {
		if r.ID == ids[0] && (len(r.Original) != 2 || r.Original[1].HasReplyID || r.Original[1].SentAt == "") {
			t.Fatalf("incomplete receipt promoted: %+v", r)
		}
	}
	if len(items(t, api, "/runs")) != 2 {
		t.Fatal("read-only comparisons created an execution")
	}
}
