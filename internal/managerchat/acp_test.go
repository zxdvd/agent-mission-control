package managerchat_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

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
