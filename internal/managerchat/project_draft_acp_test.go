package managerchat_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

// Both native DSH paths use a loopback Messages provider. No background draft runner is started.
func TestACPClaimsOnlyOfferedProjectDraftsBeforeEndTurn(t *testing.T) {
	binary := os.Getenv("PMC_TEST_NATIVE_DSH")
	if binary == "" {
		var err error
		binary, err = exec.LookPath("dsh")
		if err != nil {
			t.Skip("requires native DSH (set PMC_TEST_NATIVE_DSH)")
		}
	}
	root := t.TempDir()
	reached, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	var revoke func()
	var step, drafts int
	var modelMu sync.Mutex
	var handles []string
	tokens := regexp.MustCompile(`DC_[[:xdigit:]]+`)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var in struct {
			Model            string
			System, Messages json.RawMessage
			Tools            []struct{ Name string }
		}
		if err = json.Unmarshal(raw, &in); err != nil {
			t.Error(err)
			return
		}
		modelMu.Lock()
		defer modelMu.Unlock()
		tool, arg, answer := "", "", ""
		if strings.Contains(string(in.System), "You prepare an internal first draft") {
			if in.Model != "deepseek-v4-flash" {
				t.Errorf("draft received by %q", in.Model)
			}
			drafts++
			material := string(in.Messages)
			var value string
			if _, samples, ok := strings.Cut(material, "private-input-samples "); ok {
				var first, last int
				if _, err := fmt.Sscanf(samples, "%d %d", &first, &last); err == nil {
					value = fmt.Sprintf("delta=%d", last-first)
				}
			}
			if _, inventory, ok := strings.Cut(material, "private-input-inventory "); ok {
				var a, b, found string
				if _, err := fmt.Sscanf(inventory, "%s %s observed %s", &a, &b, &found); err == nil && found == a {
					value = "missing=" + b
				}
			}
			if value == "" {
				t.Error("draft model received unrelated material")
				return
			}
			answer = `{"kind":"reply","reply":"private-result-` + value + `","instruction":"private-next-` + value + `"}`
		} else {
			if in.Model != "deepseek-v4-pro" {
				t.Errorf("global request received by %q", in.Model)
			}
			if strings.Contains(string(raw), "private-") {
				t.Error("project material escaped into an ACP model request")
				return
			}
			step++
			var messages []struct{ Content json.RawMessage }
			if err := json.Unmarshal(in.Messages, &messages); err != nil || len(messages) == 0 {
				t.Error("missing synthetic provider messages")
				return
			}
			last := string(messages[len(messages)-1].Content)
			hasPrepare := false
			for _, tool := range in.Tools {
				if tool.Name == "prepare_project_draft" {
					hasPrepare = true
				}
			}
			if hasPrepare != (step >= 2 && step <= 6) {
				t.Errorf("step %d: unexpected draft tool availability %v", step, hasPrepare)
			}
			if (step == 3 && !strings.Contains(last, "unavailable")) || (step >= 4 && step <= 6 && !strings.Contains(last, `"written"`)) {
				t.Errorf("step %d: wrong latest claim receipt %s", step, last)
			}
			switch step {
			case 1, 7, 8:
				hint := strings.Contains(string(in.System), "A project draft is due for this turn.")
				if hint != (step != 7) {
					t.Errorf("step %d: due-draft hint = %t", step, hint)
				}
				if !hint {
					break // Answer directly when no draft is eligible.
				}
				if step == 8 {
					revoke() // Between the availability check and publication of the answer.
				}
				tool, arg = "reply_to_origin", `{"text":"Original answer"}`
			case 2:
				handles = tokens.FindAllString(string(in.Messages), -1)
				if len(handles) != 2 {
					t.Errorf("wanted two offered handles, got %v", handles)
					http.Error(w, "bad candidates", 400)
					return
				}
				tool, arg = "prepare_project_draft", `{"candidate":"unoffered-C"}`
			case 3, 4, 5:
				index := 0
				if step == 5 {
					index = 1
				}
				tool, arg = "prepare_project_draft", fmt.Sprintf(`{"candidate":%q}`, handles[index])
			case 6:
				close(reached)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			case 9:
				// The first turn is retained in the session. Only inspect the new tool's result.
				if tokens.MatchString(last) {
					t.Error("empty offer repeated a candidate")
				}
			default:
				t.Errorf("unexpected ACP model step %d", step)
				return
			}
			answer = `{"kind":"reply","reply":"Final answer"}`
		}
		streamDraftStep(w, in.Model, step, tool, arg, answer)
	}))
	defer provider.Close()
	defer finish()
	for key, value := range map[string]string{"PMC_MANAGER_DSH_BIN": binary, "PMC_DSH_BIN": binary, "PMC_MANAGER_CWD": root, "DSH_HOME": filepath.Join(root, "dsh"), "HOME": root, "DEEPSEEK_BASE_URL": provider.URL + "/anthropic", "DEEPSEEK_API_KEY": "synthetic", "DSH_TELEMETRY_DISABLED": "1", "PMC_RUNTIME_DISABLED": "0"} {
		t.Setenv(key, value)
	}
	db, chat, router := openChat(t, filepath.Join(root, "pmc.db"), managerchat.Config{GlobalACP: true, ProjectDrafts: true})
	chatRequest(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"draft","profile":"dsh","model":"deepseek-v4-flash"},{"id":"shared","profile":"dsh","model":"deepseek-v4-pro"}],"defaults":{"manager":"draft"}}`, 200, nil)
	for i, value := range []string{"samples 12 19", "inventory red blue observed red end", "forbidden"} {
		project := fmt.Sprintf("M_%d", i)
		mode := "draft"
		if i == 2 {
			mode = "off"
		}
		if _, err := db.Exec(`INSERT INTO missions(id,kind,title,objective,success_criteria,context_md,status,value,priority,target_date,health,revision,created_at,updated_at,followup_mode) VALUES(?,'project',?,'','','','open','',0,'','',1,'','',?)`, project, project, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO work_items(id,title,mission_id,status,context_md,created_at,updated_at) VALUES(?,?,?,'open',?,'','')`, fmt.Sprintf("W_%d", i), "private-title", project, "private-input-"+value); err != nil {
			t.Fatal(err)
		}
	}
	revoke = func() {
		if _, err := db.Exec("UPDATE missions SET followup_mode='off' WHERE id='M_2'"); err != nil {
			t.Error(err)
		}
	}
	runningChat(t, chat)
	ask := func(id, message string) managerchat.Turn {
		var turn managerchat.Turn
		chatRequest(t, router, "POST", "/manager/chat/messages", fmt.Sprintf(`{"request_id":%q,"text":%q,"model_preset":"shared"}`, id, message), 202, &turn)
		return turn
	}
	const question = "How many days are in a week?"
	turn := ask("two-drafts", question)
	select {
	case <-reached:
	case <-time.After(50 * time.Second):
		t.Fatal("ACP did not reach the end-turn gate")
	}
	var live managerchat.Turn
	chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &live)
	if live.State != "thinking" || live.Reply != "Original answer" || drafts != 2 {
		t.Fatalf("gate: state=%s reply=%q draft calls=%d", live.State, live.Reply, drafts)
	}
	for i, value := range []string{"delta=7", "missing=blue", "forbidden"} {
		var count int
		var body, next string
		if err := db.QueryRow(`SELECT count(u.id),coalesce(max(u.summary),''),w.continuation_md FROM work_items w LEFT JOIN updates u ON u.target_id=w.id AND u.actor='manager-followup' WHERE w.id=? GROUP BY w.id`, fmt.Sprintf("W_%d", i)).Scan(&count, &body, &next); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if count != 0 || next != "" {
				t.Fatal("unauthorized Work changed")
			}
		} else if count != 1 || !strings.Contains(body, "private-result-"+value) || next != "private-next-"+value {
			t.Fatalf("Work %d has incorrect finding or continuation", i)
		}
	}
	finish()
	if done := waitTurn(t, router, turn.ID, "answered"); done.Reply != live.Reply {
		t.Fatal(done)
	}
	// Even a due project offers nothing once its eligible cards have been drafted.
	if _, err := db.Exec("UPDATE missions SET followup_after=''"); err != nil {
		t.Fatal(err)
	}
	empty := ask("empty", question)
	if done := waitNativeTurn(t, router, empty.ID); done.Reply != "Final answer" || drafts != 2 || step != 7 {
		t.Fatal(done, drafts, step)
	}
	if _, err := db.Exec("UPDATE missions SET followup_mode='draft' WHERE id='M_2'"); err != nil {
		t.Fatal(err)
	}
	withdrawn := ask("withdrawn", question)
	if done := waitNativeTurn(t, router, withdrawn.ID); done.Reply != "Original answer" || drafts != 2 || step != 9 {
		t.Fatal(done, drafts, step)
	}
	var unauthorizedWrites int
	if err := db.QueryRow("SELECT count(*) FROM updates WHERE target_id='W_2'").Scan(&unauthorizedWrites); err != nil || unauthorizedWrites != 0 {
		t.Fatalf("updates on withdrawn Work=%d err=%v", unauthorizedWrites, err)
	}
	var prompts, sessions int
	if err := db.QueryRow("SELECT count(*),count(DISTINCT session_id) FROM manager_chat_acp_prompts").Scan(&prompts, &sessions); err != nil || prompts != 3 || sessions != 1 {
		t.Fatalf("three ordinary messages: prompts=%d sessions=%d err=%v", prompts, sessions, err)
	}
}

func waitNativeTurn(t *testing.T, router http.Handler, id string) managerchat.Turn {
	t.Helper()
	for until := time.Now().Add(30 * time.Second); time.Now().Before(until); {
		var turn managerchat.Turn
		chatRequest(t, router, "GET", "/manager/chat/messages/"+id, "", 200, &turn)
		if turn.State == "answered" || turn.State == "failed" {
			return turn
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("native turn did not finish")
	return managerchat.Turn{}
}

func streamDraftStep(w http.ResponseWriter, model string, step int, tool, arg, answer string) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(kind string, fields map[string]any) {
		fields["type"] = kind
		b, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
	}
	start := map[string]any{"type": "text", "text": ""}
	delta := map[string]any{"type": "text_delta", "text": answer}
	stop := "end_turn"
	if tool != "" {
		start = map[string]any{"type": "tool_use", "name": tool, "id": fmt.Sprintf("t%d", step), "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": arg}
		stop = "tool_use"
	}
	event("message_start", map[string]any{"message": map[string]any{"id": "m", "type": "message", "role": "assistant", "model": model, "content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	event("content_block_start", map[string]any{"index": 0, "content_block": start})
	event("content_block_delta", map[string]any{"index": 0, "delta": delta})
	event("content_block_stop", map[string]any{"index": 0})
	event("message_delta", map[string]any{"delta": map[string]string{"stop_reason": stop}, "usage": map[string]int{"output_tokens": 1}})
	event("message_stop", map[string]any{})
}
