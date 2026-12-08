package managerchat_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestWebManagerReceiptShowsTheAcceptedRun(t *testing.T) {
	const projectDispatch = `{"role":"manager","project_id":"Samples","prompt":"Verify saved measurements"}`
	const crossProjectDispatch = `{"role":"manager","profile":"codex","prompt":"Verify saved measurements across projects"}`
	for _, tc := range []struct{ name, dispatch, outcome string }{
		{"project_finished", projectDispatch, "finished"},
		{"project_failed", projectDispatch, "failed"},
		{"cross_project_finished", crossProjectDispatch, "finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dispatch, outcome := tc.dispatch, tc.outcome
			db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
				Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
					if input.Message.Text == "Queue both checks" {
						return domainDecision("batch_create_runs", nil, nil, "["+dispatch+","+dispatch+"]"), nil
					}
					return domainDecision("create_run", nil, nil, dispatch), nil
				}),
			})
			chat.UseDomainHandler(http.StripPrefix("/api/v1", router))
			root, start := chatWorkerFixture(t, db)
			installDelegatingDSH(t, root)
			if outcome == "failed" {
				hc := filepath.Join(root, "hc-exit")
				if err := os.WriteFile(hc, []byte(`#!/bin/sh
if [ "$1" = get ] && [ -f "$CHAT_FIXTURE_DIR/fail-$3" ]; then
  printf '{"address":"%s","state":"finished","exit_code":1}\n' "$3"
else
  exec "$CHAT_FIXTURE_DIR/hc" "$@"
fi
`), 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PMC_HC_BIN", hc)
				if err := os.WriteFile(filepath.Join(root, "dsh"), []byte(`#!/bin/sh
printf '%s' "$PMC_EXECUTION_CONTEXT" > "$CHAT_FIXTURE_DIR/token-$CHAT_FIXTURE_RUN"
echo '{"type":"session","sessionId":"sample-session"}'
echo '{"type":"final","sessionId":"sample-session","reason":{"kind":"error","error":{"code":"FIXTURE_ADAPTER_ERROR"}}}'
`), 0700); err != nil {
					t.Fatal(err)
				}
			}
			var project struct{ ID string }
			chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"Samples"}`, 201, &project)
			stop := runningChat(t, chat)
			turn := waitTurn(t, router, sendTurn(t, router, "check-samples", "Verify saved measurements").ID, "answered")
			if turn.Action == nil || turn.RunID == "" || turn.RunStatus != "queued" || turn.WorkID != "" {
				t.Fatalf("missing queued Manager receipt: %+v", turn)
			}
			var runRefs []string
			for _, ref := range turn.Action.Refs {
				if ref.Kind == "run" {
					runRefs = append(runRefs, ref.ID)
				}
			}
			if len(runRefs) != 1 || runRefs[0] != turn.RunID {
				t.Fatalf("projected Run %q differs from the accepted receipt: %v", turn.RunID, runRefs)
			}
			batch := waitTurn(t, router, sendTurn(t, router, "batch", "Queue both checks").ID, "answered")
			if batch.Action == nil || batch.Action.Status != "completed" || batch.RunID != "" {
				t.Fatalf("expected a batch receipt without a single Run: %+v", batch)
			}
			stop()
			start()
			token := waitChatToken(t, root, router, turn.RunID)
			getTurn := func() managerchat.Turn {
				var got managerchat.Turn
				chatRequest(t, router, "GET", "/manager/chat/messages/"+turn.ID, "", 200, &got)
				return got
			}
			if got := getTurn(); got.RunStatus != "running" {
				t.Fatalf("missing live status: %+v", got)
			}
			var want []managerchat.ActionReference
			if tc.name == "project_finished" {
				var other struct{ ID string }
				chatRequest(t, router, "POST", "/missions", `{"kind":"project","title":"Calibration"}`, 201, &other)
				writeResult := func(title, owner, kind, body string) string {
					t.Helper()
					var work struct{ ID string }
					chatRequest(t, router, "POST", "/work", fmt.Sprintf(`{"title":%q,"mission_id":%q}`, title, owner), 201, &work)
					actionJSON(t, withExecutionActor(db, router), "POST", "/updates", fmt.Sprintf(
						`{"kind":%q,"target_type":"work","target_id":%q,"summary":%q}`, kind, work.ID, body), token, 201)
					return work.ID
				}
				for _, title := range []string{"Intake samples", "Output samples"} {
					id := writeResult(title, project.ID, "finding", "Saved counts match the sample records.")
					want = append(want, managerchat.ActionReference{Kind: "work", ID: id, Label: title})
				}
				writeResult("Read queue", project.ID, "progress", "Opened the queue, with verification still pending.")
				writeResult("Calibration samples", other.ID, "finding", "A result outside the assigned project.")
				if got := getTurn(); len(got.ReplyRefs) != 0 {
					t.Fatalf("unfinished Manager results appeared on the receipt: %+v", got.ReplyRefs)
				}
			}
			const summary = "Seven sample records matched."
			marker := "fail"
			if outcome == "finished" {
				actionJSON(t, router, "POST", "/checkpoint", fmt.Sprintf(`{"summary":%q}`, summary), token, 200)
				marker = "natural"
			}
			fixtureMarker(t, root, marker+"-t-"+strings.ToLower(turn.RunID))
			waitAction(t, func() bool { return getTurn().RunStatus == outcome })
			checkRefs := func(got managerchat.Turn) {
				t.Helper()
				if !slices.Equal(got.ReplyRefs, want) {
					t.Fatalf("original receipt links %v, want %v", got.ReplyRefs, want)
				}
			}
			checkRefs(getTurn())
			var h page
			chatRequest(t, router, "GET", "/manager/chat", "", 200, &h)
			for _, got := range h.Items {
				if got.ID != turn.ID {
					continue
				}
				if got.RunID != turn.RunID || got.RunStatus != outcome || got.State != "answered" {
					t.Fatalf("wrong original receipt: %+v", got)
				}
				checkRefs(got)
				if outcome == "finished" && got.RunSummary != summary {
					t.Fatalf("missing result: %+v", got)
				}
				if outcome == "failed" && got.RunError != "DSH 返回错误码 FIXTURE_ADAPTER_ERROR (exit 1)" {
					t.Fatalf("missing failure: %+v", got)
				}
				return
			}
			t.Fatal("original message missing from conversation")
		})
	}
}
