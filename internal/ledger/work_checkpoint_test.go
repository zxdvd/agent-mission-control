package ledger_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/cli"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestWorkCheckpointChangesContinuationOnlyWhenExplicit(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	work := request(t, app, "POST", "/work", `{"title":"Check release","continuation_md":"Wait for approval"}`, 201)
	id := work["id"].(string)
	run, token := startWorkCheckpointRun(t, db, app, id)
	server := httptest.NewServer(http.StripPrefix("/api/v1", app))
	defer server.Close()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PMC_SERVER", server.URL)
	t.Setenv("PMC_API_TOKEN", "")
	t.Setenv("PMC_EXECUTION_CONTEXT", token)

	for _, step := range []struct {
		options      []string
		continuation string
		writes       int
	}{
		{nil, "Wait for approval", 0},
		{[]string{"--replace", "--next", "Verify the release"}, "Verify the release", 1},
		{[]string{"--replace", "--next", ""}, "", 2},
		{[]string{"--next", ""}, "", 2}, // retries return the existing receipt
	} {
		args := append([]string{"checkpoint", "--summary", "Checked the release", "--json"}, step.options...)
		var stdout, stderr bytes.Buffer
		if code := cli.Run(t.Context(), args, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("checkpoint %q returned %d: %s %s", step.options, code, &stdout, &stderr)
		}
		receipt := request(t, app, "GET", "/runs/"+run, "", 200)["checkpoint"].(map[string]any)
		if receipt["summary"] != "Checked the release" {
			t.Fatalf("checkpoint %q did not save the Run receipt: %v", step.options, receipt)
		}
		card := request(t, app, "GET", "/work/"+id, "", 200)
		var writes int
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM activity WHERE kind=? AND object_id=? AND actor=?`, platform.WorkHandoffSaved, id, run).Scan(&writes); err != nil {
			t.Fatal(err)
		}
		if card["continuation_md"] != step.continuation || card["revision"] != work["revision"].(float64)+float64(step.writes) || writes != step.writes {
			t.Fatalf("checkpoint %q: continuation=%q (want %q), revision=%v, Worker handoff events=%d (want %d)",
				step.options, card["continuation_md"], step.continuation, card["revision"], writes, step.writes)
		}
	}
}
