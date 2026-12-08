package managerchat_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestGlobalACPEmptyReplyOnlyForCatalogReads(t *testing.T) {
	root := t.TempDir()
	fixture, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", fixture)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	_, chat, router := openChat(t, filepath.Join(root, "chat.db"), managerchat.Config{GlobalACP: true})
	chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
	work := actionJSON(t, router, "POST", "/work", `{"title":"Sample delivery"}`, "", http.StatusCreated)["id"].(string)
	readArgs := fmt.Sprintf(`{"path":{"id":%q}}`, work)
	t.Setenv("ACP_TEST_DECISIONS", fmt.Sprintf(`{
		"read":{"kind":"domain_action","operation_name":"get_work","operation_args":%q,"reply":""},
		"write":{"kind":"domain_action","operation_name":"create_work","operation_args":"{\"body\":{\"title\":\"Unexpected Work\"}}","reply":""},
		"missing-reply":{"kind":"domain_action","operation_name":"get_work","operation_args":%q},
		"unknown-argument":{"kind":"domain_action","operation_name":"get_work","operation_args":%q,"reply":""}
	}`, readArgs, readArgs, fmt.Sprintf(`{"path":{"id":%q},"method":"POST"}`, work)))
	runningChat(t, chat)
	for _, name := range []string{"write", "missing-reply", "unknown-argument"} {
		pending := sendTurn(t, router, name, name)
		done := waitTurn(t, router, pending.ID, "failed")
		if done.Error == nil || done.Error.Code != "invalid_model_decision" || done.Action != nil {
			t.Fatalf("%s should fail before running an operation: %+v", name, done)
		}
	}
	pending := sendTurn(t, router, "read", "read")
	done := waitTurn(t, router, pending.ID, "answered")
	if done.Action == nil || done.Action.Status != "completed" || done.Action.Name != "get_work" || done.Reply != "[Sample delivery](#/manager/work/"+work+")" {
		t.Fatalf("expected the server-rendered Work link: %+v", done)
	}
	if works := actionJSON(t, router, "GET", "/work", "", "", http.StatusOK)["items"].([]any); len(works) != 1 {
		t.Fatalf("expected only the original Work, got %+v", works)
	}
}

func TestGlobalACPResumesWithoutSendingEarlierChat(t *testing.T) {
	root := t.TempDir()
	t.Setenv("PMC_MANAGER_CWD", "")
	t.Setenv("PMC_AGENT_CWD", root)
	fixture, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", "")
	t.Setenv("PMC_DSH_BIN", fixture)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	path := filepath.Join(root, "chat.db")
	config := managerchat.Config{GlobalACP: true}
	_, chat, router := openChat(t, path, config)
	stop := runningChat(t, chat)
	first := sendTurn(t, router, "first", "first-only-marker")
	waitTurn(t, router, first.ID, "answered")
	stop()
	// Resume using the Manager-only executable while the shared path is unavailable.
	t.Setenv("PMC_MANAGER_DSH_BIN", fixture)
	t.Setenv("PMC_DSH_BIN", filepath.Join(root, "missing-shared-dsh"))
	_, chat, router = openChat(t, path, config)
	runningChat(t, chat)
	second := sendTurn(t, router, "second", "continue")
	result := waitTurn(t, router, second.ID, "answered")
	data, err := os.ReadFile(filepath.Join(root, "wire"))
	if err != nil {
		t.Fatal(err)
	}
	if result.Reply != "fixture answer" || strings.Count(string(data), "first-only-marker") != 1 || strings.Count(string(data), "\"session/resume\"") != 1 {
		t.Fatalf("reply %q, unexpected ACP conversation", result.Reply)
	}
}

func TestGlobalACPDoesNotResendAnUnsettledPrompt(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "chat.db")
	log := filepath.Join(root, "wire")
	t.Setenv("PMC_MANAGER_CWD", "")
	t.Setenv("PMC_AGENT_CWD", root)
	fixture, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", "")
	t.Setenv("PMC_DSH_BIN", fixture)
	t.Setenv("ACP_TEST_LOG", log)
	config := managerchat.Config{GlobalACP: true}
	_, chat, router := openChat(t, path, config)
	stop := runningChat(t, chat)
	turn := sendTurn(t, router, "lost", "interrupt-before-decision")
	// The peer blocks after receiving this prompt. Stop the service before its reply.
	for deadline := time.Now().Add(4 * time.Second); ; {
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), "interrupt-before-decision") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("peer never received prompt")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	_, chat, router = openChat(t, path, config)
	runningChat(t, chat)
	result := waitTurn(t, router, turn.ID, "answered")
	if !strings.Contains(result.Reply, "unconfirmed") {
		t.Fatal(result)
	}
	next := sendTurn(t, router, "next", "fresh question")
	waitTurn(t, router, next.ID, "answered")
	data, err := os.ReadFile(log)
	if err != nil || strings.Count(string(data), "interrupt-before-decision") != 1 {
		t.Fatal("interrupted prompt was repeated", err)
	}
}

func TestGlobalACPReplyVisibleBeforeEndTurn(t *testing.T) {
	root := t.TempDir()
	fixture, err := filepath.Abs("testdata/acp.py")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_MANAGER_DSH_BIN", fixture)
	t.Setenv("PMC_MANAGER_CWD", root)
	t.Setenv("ACP_TEST_LOG", filepath.Join(root, "wire"))
	reached, release := make(chan string, 1), make(chan struct{})
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reached <- string(body)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer gate.Close()
	finishTurn := sync.OnceFunc(func() { close(release) })
	defer finishTurn()
	t.Setenv("ACP_TEST_GATE", gate.URL)
	_, chat, router := openChat(t, filepath.Join(root, "chat.db"), managerchat.Config{GlobalACP: true})
	runningChat(t, chat)
	turn := sendTurn(t, router, "web-reply", "early reply fixture")
	select {
	case status := <-reached:
		if status != "visible" {
			t.Fatal(status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not receive an early reply receipt")
	}
	var live managerchat.Turn
	chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &live)
	finishTurn()
	if live.State != "thinking" || live.Reply != "early visible answer" {
		t.Fatalf("live turn: %+v", live)
	}
	if done := waitTurn(t, router, turn.ID, "answered"); done.Reply != live.Reply {
		t.Fatal(done)
	}
	ordinary := sendTurn(t, router, "ordinary", "ordinary question")
	if done := waitTurn(t, router, ordinary.ID, "answered"); done.Reply != "fixture answer" {
		t.Fatal(done)
	}

}
