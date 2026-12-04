package feishu_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/feishu"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestWorkQuestionStaysOnCard(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, admin := openBridge(t, filepath.Join(t.TempDir(), "chat.db"), wire)
	defer db.Close()
	startReminderGroup(t, bridge, admin, "group")
	router := chi.NewRouter()
	ledger.Register(router, db)
	work := call(t, router, "POST", "/work", map[string]string{"title": "Fixture"}, 201)["id"].(string)
	// Identical wording for all three entry points, including an action-sounding answer.
	const answer = "已完成核对，需要人工确认"
	const preference = "Synthetic style marker"
	var published atomic.Bool
	chat := managerchat.New(db, managerchat.Config{ExpressionPreferences: func() string {
		if published.Load() {
			return preference
		}
		return ""
	}, Reasoner: digestReasoner(func(in managerchat.ReasoningInput) managerchat.Decision {
		if in.Message.RequestID == "styled-clarification" {
			return managerchat.Decision{Kind: managerchat.ClarifyDecision, Reply: "请确认样本。 " + in.ExpressionPreference}
		}
		if in.Message.RequestID == "work-failure" {
			return managerchat.Decision{Kind: managerchat.ReplyDecision}
		}
		if in.Message.RequestID == "work-clarification" {
			return managerchat.Decision{Kind: managerchat.ClarifyDecision, Reply: answer}
		}
		return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: answer}
	})})
	chat.Register(router)
	ctx, cancel := context.WithCancel(t.Context())
	done := chat.Start(ctx)
	defer func() { cancel(); <-done }()
	at := time.Now()
	for _, tc := range []struct {
		name, detail, state, wantText string
		allow, notify                 bool
	}{
		{"work-question", work, "answered", answer, false, false},
		{"global-question", "", "answered", answer, false, true},
		{"work-execution-request", work, "answered", answer, true, true},
		{"work-clarification", work, "answered", answer, false, true},
		{"work-failure", work, "failed", "Manager 对话失败", false, true},
		{"styled-clarification", work, "answered", "请在原工作详情查看 Manager 的追问。", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			published.Store(tc.name == "styled-clarification")
			receipt := call(t, router, "POST", "/manager/chat/messages", managerchat.Request{RequestID: tc.name, DetailWorkID: tc.detail, AllowDispatch: tc.allow, Text: "请核对"}, 202)
			id := receipt["id"].(string)
			wait(t, func() bool {
				return call(t, router, "GET", "/manager/chat/messages/"+id, nil, 200)["state"] == tc.state
			})
			if tc.name == "styled-clarification" {
				if call(t, router, "GET", "/manager/chat/messages/"+id, nil, 200)["reply"] != "请确认样本。 "+preference {
					t.Fatal("missing clarification in conversation history")
				}
			} else if tc.state == "answered" && call(t, router, "GET", "/manager/chat/messages/"+id, nil, 200)["reply"] != answer {
				t.Fatal("missing saved answer")
			}
			var pending bool
			if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM feishu_digest_pending WHERE kind='chat' AND source=?)", id).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if pending != tc.notify {
				t.Errorf("queued group reminder = %t, want %t", pending, tc.notify)
			}
			before := len(wire.recorded("group"))
			at = at.Add(6 * time.Minute)
			tickDigest(t, bridge, at)
			sent := wire.recorded("group")[before:]
			if tc.notify {
				if len(sent) != 1 || !strings.Contains(sent[0].text, tc.wantText) || strings.Contains(sent[0].text, preference) {
					t.Fatalf("missing original reply: %+v", sent)
				}
			} else if len(sent) != 0 {
				t.Fatal("Work question sent to group")
			}
		})
	}
}

// Upgrade a database captured before window close, before transport, or after
// the transport attempt. The already-visible numbering belongs to the old card.
func TestWorkQuestionDigestUpgrade(t *testing.T) {
	for _, stage := range []string{"pending", "prepared", "unconfirmed", "sent"} {
		t.Run(stage, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "upgrade.db")
			wire := &transportFixture{appID: "app"}
			old, err := platform.Open(path, append(bridgeBaseMigrations, feishu.PrivateChatMigration, feishu.PrivateWorkerProfileMigration, feishu.DigestSourcesMigration)...)
			if err != nil {
				t.Fatal(err)
			}
			defer old.Close()
			bridge := feishu.New(old, wire)
			admin := chi.NewRouter()
			bridge.Register(admin)
			startReminderGroup(t, bridge, admin, "group")
			router, work := digestDomain(t, old)
			// The old server omitted false allow_dispatch when storing the request.
			if _, err = old.Exec(`INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 VALUES('old-chat','old-ask',json_object('detail_work_id',?),'fixture question','thinking','','')`, work); err != nil {
				t.Fatal(err)
			}
			if _, err = old.Exec(`UPDATE manager_chat_turns SET state='answered',decision='reply',reply='card-only answer' WHERE id='old-chat'`); err != nil {
				t.Fatal(err)
			}
			digestQuestion(t, router, work, "Choose a release date")
			at := time.Now().Add(6 * time.Minute)
			var snapshot string
			if stage != "pending" {
				freezeDigest(t, old, at)
				if err := old.QueryRow("SELECT items FROM feishu_digests").Scan(&snapshot); err != nil || !strings.Contains(snapshot, "card-only answer") || !strings.Contains(snapshot, "Choose a release date") {
					t.Fatal(snapshot, err)
				}
			}
			if stage == "unconfirmed" || stage == "sent" {
				if stage == "unconfirmed" {
					wire.failOnce = "group"
				}
				tickDigest(t, bridge, at)
				if len(wire.recorded("group")) != 1 {
					t.Fatal("expected an actual fixture transport attempt before upgrade")
				}
			}
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}
			db, current, _ := openBridge(t, path, wire)
			defer db.Close()
			tickDigest(t, current, at.Add(6*time.Minute))
			tickDigest(t, current, at.Add(12*time.Minute))
			calls := wire.recorded("group")
			if len(calls) != 1 {
				t.Fatalf("expected one group transport call across upgrade, got %v", calls)
			}
			if stage == "pending" || stage == "prepared" {
				if strings.Contains(calls[0].text, "card-only answer") || !strings.Contains(calls[0].text, "1. 待决定") || !strings.Contains(calls[0].text, "Choose a release date") {
					t.Fatal(calls[0].text)
				}
			} else {
				var attempts int
				var receipt, items string
				var abandoned bool
				if err := db.QueryRow("SELECT attempts,message_id,items,abandoned FROM feishu_digests WHERE uuid=?", calls[0].uuid).Scan(&attempts, &receipt, &items, &abandoned); err != nil {
					t.Fatal(err)
				}
				wantReceipt := ""
				if stage == "sent" {
					wantReceipt = "om_card_" + calls[0].uuid
				}
				if attempts != 1 || items != snapshot || receipt != wantReceipt || abandoned != (stage == "unconfirmed") {
					t.Fatal(attempts, receipt, items, abandoned)
				}
			}
		})
	}
}

// Preserve a recorded action even if an older turn describes it as a reply.
func TestWorkReplyWithReceiptStillNotifies(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "receipts.db"), wire)
	defer db.Close()
	startReminderGroup(t, bridge, api, "group")
	_, work := digestDomain(t, db)
	for _, row := range []struct{ id, run, blocking, disposition string }{
		{"executed", "run-id", "", ""},
		{"blocked", "", "prior-run", ""},
		{"waiting", "", "", "waiting_previous_attempt"},
		{"confirm", "", "", ""},
	} {
		if _, err := db.Exec(`INSERT INTO manager_chat_turns(id,request_id,request_json,text,state,created_at,updated_at)
 VALUES(?,?,json_object('detail_work_id',?),'Question','thinking','','')`, row.id, row.id, work); err != nil {
			t.Fatal(err)
		}
		if row.id == "confirm" {
			if _, err := db.Exec(`INSERT INTO manager_chat_domain_receipts(turn_id,state,action_json) VALUES(?,'pending','{}')`, row.id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`UPDATE manager_chat_turns SET state='answered',decision='reply',reply=?,run_id=?,blocking_run_id=?,disposition=? WHERE id=?`, row.id, row.run, row.blocking, row.disposition, row.id); err != nil {
			t.Fatal(err)
		}
	}
	tickDigest(t, bridge, time.Now().Add(6*time.Minute))
	calls := wire.recorded("group")
	if len(calls) != 1 {
		t.Fatalf("expected one receipt digest, got %v", calls)
	}
	for _, want := range []string{"executed", "blocked", "waiting", "Manager 等你确认"} {
		if !strings.Contains(calls[0].text, want) {
			t.Errorf("missing receipt %q in %s", want, calls[0].text)
		}
	}
}
