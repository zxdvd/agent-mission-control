package cli_test

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
)

type deniedTransport struct{}

func (deniedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "socket", Err: syscall.EPERM}}
}

func TestExecutionCLIReportsScopedSocketDenial(t *testing.T) {
	previous := http.DefaultTransport
	http.DefaultTransport = deniedTransport{}
	t.Cleanup(func() { http.DefaultTransport = previous })
	token := strings.Repeat("f", 64)
	bearer := "fixture-cli-channel-bearer"
	t.Setenv("PMC_EXECUTION_CONTEXT", token)
	t.Setenv("PMC_API_TOKEN", bearer)
	t.Setenv("PMC_SERVER", "http://127.0.0.1:18135")
	const diagnostic = "pmc-execution-network-failure-v1 "

	code, stdout, stderr := invoke(t, "", "checkpoint", "--summary", "Fixture", "--json")
	if code != 1 || !json.Valid([]byte(stdout)) || !strings.Contains(stdout, `"code":"connection_failed"`) ||
		!strings.HasPrefix(stderr, diagnostic) || !strings.HasSuffix(stderr, " checkpoint socket EPERM\n") {
		t.Fatalf("expected normal JSON plus a scoped checkpoint diagnostic, exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, token) || strings.Contains(stdout+stderr, bearer) {
		t.Fatal("execution error exposed a credential")
	}

	for _, args := range [][]string{{"--server", "http://127.0.0.1:18136", "context", "--json"}, {"work", "list", "--json"}} {
		code, stdout, stderr := invoke(t, "", args...)
		if code != 1 || !strings.Contains(stdout, `"code":"connection_failed"`) || stderr != "" {
			t.Fatalf("unrelated request %v received an execution diagnostic, exit=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
}
