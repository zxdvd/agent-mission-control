//go:build linux || darwin

package execution_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRunDetailReportsOnlyCurrentCodexAttemptUsage(t *testing.T) {
	const native = "codex-json-stdout"
	const complete = `{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":40,"output_tokens":30,"reasoning_output_tokens":10},"text":"private fixture"}`
	const partial = `{"type":"turn.completed","usage":{"input_tokens":0}}`
	readAll := map[string]any{"input_tokens": float64(120), "cached_input_tokens": float64(40), "output_tokens": float64(30), "reasoning_output_tokens": float64(10)}
	for _, tc := range []struct {
		name, profile, role, status, host, marker, events string
		symlink                                           bool
		want                                              map[string]any
	}{
		{name: "duplicates", marker: native, events: complete + "\n" + complete, want: readAll},
		{name: "partial", marker: native, events: partial, want: map[string]any{"input_tokens": float64(0)}},
		{name: "different completions", marker: native, events: complete + "\n" + partial},
		{name: "negative counter", marker: native, events: `{"type":"turn.completed","usage":{"input_tokens":-1}}`},
		{name: "missing usage", marker: native, events: `{"type":"turn.completed"}`},
		{name: "stderr only", marker: native},
		{name: "foreign execution", host: "fixture-foreign-host", marker: native, events: complete},
		{name: "external record", events: complete},
		{name: "DSH", profile: "dsh", marker: native, events: complete},
		{name: "mixed manager stream", role: "manager", marker: "1", events: complete},
		{name: "still running", status: "running", marker: native, events: complete},
		{name: "symlink to previous attempt", marker: native, symlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, router, root := projectCWDRouter(t)
			host, err := os.Hostname()
			if err != nil {
				t.Fatal(err)
			}
			profile, role, status, ended, ref := "codex", "worker", "finished", "2026-01-02T10:00:00Z", "hc-fixture"
			if tc.profile != "" {
				profile = tc.profile
			}
			if tc.role != "" {
				role = tc.role
			}
			if tc.host != "" {
				host = tc.host
			}
			if tc.name == "external record" {
				host, ref = "", ""
			}
			if tc.status != "" {
				status, ended = tc.status, ""
			}
			const id = "R_0123456789abcde0"
			fixture(t, db, `INSERT INTO runs (id,scope,target_kind,role,profile,status,execution_host,execution_ref,attempt,ended_at,created_at,updated_at)
				VALUES(?,'work:fixture','work',?,?,?,?,?,2,?,?,?)`, id, role, profile, status, host, ref, ended, pageTestTime, pageTestTime)
			prior := filepath.Join(root, "runtime", id, "1")
			current := filepath.Join(root, "runtime", id, "2")
			write := func(dir, name, body string) {
				t.Helper()
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(prior, "evidence.jsonl", complete)
			if tc.marker != "" {
				if err := os.MkdirAll(current, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(current, "started"), []byte(tc.marker), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(current, "stderr-evidence.jsonl", complete)
			if tc.symlink {
				if err := os.Symlink("../1/evidence.jsonl", filepath.Join(current, "evidence.jsonl")); err != nil {
					t.Fatal(err)
				}
			} else if tc.events != "" {
				write(current, "evidence.jsonl", tc.events)
			}
			response := request(t, router, "GET", "/runs/"+id, "", "", 200)
			usage, present := response["codex_usage"]
			if tc.want == nil {
				if present {
					t.Fatalf("expected unknown usage, got %v", usage)
				}
			} else if !reflect.DeepEqual(usage, tc.want) {
				t.Fatalf("got usage %v, want %v", usage, tc.want)
			}
		})
	}
}
