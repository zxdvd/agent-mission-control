package feishu_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestPrivateWorkTransitionsDoNotJoinGroupDigest(t *testing.T) {
	wire := &transportFixture{appID: "app"}
	db, bridge, api := openBridge(t, filepath.Join(t.TempDir(), "work-origin.db"), wire)
	defer db.Close()
	binding := startReminderGroup(t, bridge, api, "group")
	domain, work := digestDomain(t, db)
	chat := chi.NewRouter()
	managerchat.New(db, managerchat.Config{}).Register(chat)
	turn := call(t, chat, "POST", "/manager/chat/messages", map[string]string{
		"request_id": "private-work-turn", "text": "Review the delivery privately",
	}, 202)["id"].(string)
	private := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		domain.ServeHTTP(w, r.WithContext(platform.WithActor(r.Context(), "manager-chat:"+turn)))
	})
	edit := func(handler http.Handler, fields map[string]string) {
		t.Helper()
		call(t, handler, "PATCH", "/work/"+work, fields, 200)
	}
	at := time.Now().Add(time.Hour)
	edit(private, map[string]string{"health": "blocked", "health_reason": "Private pending decision"})
	edit(domain, map[string]string{"context_md": "Independent note on the same Work"})
	tickDigest(t, bridge, at)
	edit(private, map[string]string{"status": "done", "title": "Private completion title"})
	edit(domain, map[string]string{"context_md": "Another unrelated edit"})
	tickDigest(t, bridge, at.Add(10*time.Minute))
	if got := wire.recorded("group"); len(got) != 0 {
		t.Fatalf("a private transition crossed into the group: %+v", got)
	}

	// Older servers could have captured the private completion before this filter.
	// Give that attempted payload the same Work and label as a later public result.
	stale := at.Add(11 * time.Minute).UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO feishu_digests(uuid,binding_id,generation,items,next_attempt_at,first_attempt_at,attempts)
		SELECT 'old-private-attempt',b.id,b.digest_since,json_array(json_object('Kind','work','Source',w.id,'Work',w.id,
		  'Title',w.title,'Label','工作已完成','Detail','','Display','Private completion title','Revision',w.revision,'Priority',1)),?,?,1
		FROM feishu_bindings b CROSS JOIN work_items w WHERE b.id=? AND w.id=?`, stale, stale, binding, work); err != nil {
		t.Fatal(err)
	}
	edit(domain, map[string]string{"status": "open", "health": "", "health_reason": ""})
	edit(domain, map[string]string{"status": "done", "title": "Independent public completion"})
	tickDigest(t, bridge, at.Add(12*time.Minute))
	if got := wire.recorded("group"); len(got) != 0 {
		t.Fatalf("a later public transition revived the old private payload: %+v", got)
	}
	tickDigest(t, bridge, at.Add(20*time.Minute))
	got := wire.recorded("group")
	if len(got) != 1 || got[0].uuid == "old-private-attempt" || !strings.Contains(got[0].text, "Independent public completion") {
		t.Fatalf("the Work's independent public completion should still deliver: %+v", got)
	}
}
