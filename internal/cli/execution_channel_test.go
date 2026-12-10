package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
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

func TestExecutionReceiptOnlyRetriesARefusedDial(t *testing.T) {
	// First dial cannot have sent bytes. After accepting the POST the server
	// closes the connection without replying, so its outcome is unknown.
	var received atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer server.Close()
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	dial := transport.DialContext
	var dials atomic.Int32
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return dial(ctx, network, address)
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })
	t.Setenv("PMC_EXECUTION_CONTEXT", strings.Repeat("f", 64))
	t.Setenv("PMC_SERVER", server.URL)
	code, _, _ := invoke(t, "", "update", "add", "--target-type", "work", "--target-id", "W_sample", "--kind", "progress", "--summary", "Measured", "--json")
	if code != 1 || dials.Load() != 2 || received.Load() != 1 {
		t.Fatalf("exit=%d, dials=%d, delivered=%d; expected one attempted write with unknown outcome", code, dials.Load(), received.Load())
	}
}
