package managerchat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func actionFixture(t *testing.T) (*sql.DB, http.Handler) {
	t.Helper()
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	db, err := platform.Open(filepath.Join(t.TempDir(), "chat.db"), ledger.Migration, mission.Migration,
		execution.Migration, execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration,
		mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	router := chi.NewRouter()
	ledger.Register(router, db)
	execution.Register(router, db)
	mission.Register(router, db)
	return db, router
}

func actionJSON(t *testing.T, router http.Handler, method, path, body, token string, status int) map[string]any {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set(execution.Header, token)
	router.ServeHTTP(recorder, request)
	if recorder.Code != status {
		t.Fatalf("%s %s returned %d: %s", method, path, recorder.Code, recorder.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func actionCommit(t *testing.T, db *sql.DB, input managerchat.ReasoningInput, decision managerchat.Decision) (managerchat.Links, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	linked, err := managerchat.ApplyAction(ctx, tx, input, decision)
	if err != nil {
		return linked, err
	}
	return linked, tx.Commit()
}

func TestClearDelegationCreatesOrdinaryWorkAndOneWorkerRun(t *testing.T) {
	db, router := actionFixture(t)
	focused := actionJSON(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/team/repo/-/merge_requests/18"}`, "", 201)["id"].(string)
	input := managerchat.ReasoningInput{TurnID: "fixture-create", Message: managerchat.Request{Text: "Check the release notes"},
		CurrentFocus: &managerchat.Reference{Kind: "artifact", ID: focused}}
	decision := managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Check release notes", Instruction: "Compare the release notes with the listed changes"}
	links, err := actionCommit(t, db, input, decision)
	if err != nil {
		t.Fatal(err)
	}
	work := actionJSON(t, router, "GET", "/work/"+links.WorkID, "", "", 200)
	run := actionJSON(t, router, "GET", "/runs/"+links.RunID, "", "", 200)
	pending := actionJSON(t, router, "GET", "/pending?target="+links.WorkID, "", "", 200)["items"].([]any)
	if work["title"] != decision.Title || run["target"] != links.WorkID || run["role"] != "worker" || len(pending) != 1 {
		t.Fatalf("delegation did not produce a regular Work and exactly one queued worker: %v %v %v", work, run, pending)
	}
	artifacts, _ := work["artifacts"].([]any)
	if len(artifacts) != 1 || artifacts[0].(map[string]any)["artifact_id"] != focused {
		t.Fatalf("delegation did not retain the actual artifact reference: %v", work)
	}
	input.TurnID = "fixture-invalid-model"
	input.Message.ModelPreset = "missing-preset"
	if _, err = actionCommit(t, db, input, decision); err == nil {
		t.Fatal("invalid execution choice should reject the whole action")
	}
	if work := actionJSON(t, router, "GET", "/work", "", "", 200)["items"].([]any); len(work) != 1 {
		t.Fatalf("failed admission left a partial work row: %v", work)
	}
}

func TestPauseOfUnconfirmedWorkerWithdrawsReplacementAndStartsNothing(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	initial := initialChatWork(t, db)
	stop := start()
	defer stop()
	waitChatToken(t, root, router, initial.RunID)
	fixtureMarker(t, root, "unknown-t-"+strings.ToLower(initial.RunID))
	input := managerchat.ReasoningInput{TurnID: "unknown-edit", CurrentWorkID: initial.WorkID, CurrentRunID: initial.RunID}
	revised, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, Instruction: "Inspect only."})
	if err != nil {
		t.Fatal(err)
	}
	waitAction(t, func() bool {
		return actionJSON(t, router, "GET", "/runs/"+initial.RunID, "", "", 200)["needs_review"] == true
	})
	if state := actionJSON(t, router, "GET", "/runs/"+revised.RunID, "", "", 200)["status"]; state != "queued" {
		t.Fatalf("unconfirmed old runtime released its responsibility: %v", state)
	}
	input.TurnID = "unknown-pause"
	hold, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.HoldDecision})
	if err != nil {
		t.Fatal(err)
	}
	if hold.WorkID != initial.WorkID || hold.RunID != "" || hold.Disposition != "pause_pending_stop" {
		t.Fatalf("pause acknowledged something other than a real Work pause: %+v", hold)
	}
	if state := actionJSON(t, router, "GET", "/work/"+initial.WorkID, "", "", 200)["status"]; state != "paused" {
		t.Fatalf("pause failed to change durable Work status: %v", state)
	}
	actionJSON(t, router, "POST", "/runs/"+initial.RunID+"/reconcile", `{"confirmed_inactive":true}`, "", 200)
	if state := actionJSON(t, router, "GET", "/runs/"+revised.RunID, "", "", 200)["status"]; state != "cancelled" {
		t.Fatalf("pause left revised execution eligible after reconciliation: %v", state)
	}
	input.TurnID = "unknown-continue-without-resume"
	continued, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.ContinueWorkDecision})
	if err != nil || continued.RunID != "" || continued.Disposition != "instructions_saved" {
		t.Fatalf("unapproved continuation re-opened a paused Work: %+v, %v", continued, err)
	}
}

func chatWorkerFixture(t *testing.T, db *sql.DB, watches ...execution.GerritWatchMatcher) (string, func() func()) {
	t.Helper()
	root := t.TempDir()
	hc, codex := filepath.Join(root, "hc"), filepath.Join(root, "codex")
	const core = `#!/bin/sh
action=$1
shift
case "$action" in
run)
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --name) name=$2; shift ;;
      --cwd) cwd=$2; shift ;;
      --) shift; (cd "$cwd" && CHAT_FIXTURE_RUN="$name" "$@" >/dev/null 2>&1) || exit 1; break ;;
    esac
    shift
  done
  printf '{"address":"t-%s","state":"live"}\n' "$name"
  ;;
ls)
  for arg do
    case "$arg" in
      pmc.run_id=*) address="t-$(printf '%s' "${arg#pmc.run_id=}" | tr '[:upper:]' '[:lower:]')" ;;
    esac
  done
  printf '{"terminals":[{"address":"%s"}]}\n' "$address"
  ;;
get)
  address=$2
  if [ -e "$CHAT_FIXTURE_DIR/fail-$address" ]; then
    printf '{"address":"%s","state":"finished","exit_code":1}\n' "$address"
  elif [ -e "$CHAT_FIXTURE_DIR/natural-$address" ]; then
    printf '{"address":"%s","state":"finished","exit_code":0}\n' "$address"
  elif [ -e "$CHAT_FIXTURE_DIR/unknown-$address" ]; then
    exit 1
  elif [ -e "$CHAT_FIXTURE_DIR/stop-$address" ] && [ -e "$CHAT_FIXTURE_DIR/confirm-stop" ]; then
    printf '{"address":"%s","state":"finished","reason":"killed"}\n' "$address"
  else
    printf '{"address":"%s","state":"live"}\n' "$address"
  fi
  ;;
kill) touch "$CHAT_FIXTURE_DIR/stop-$2" ;;
*) exit 1 ;;
esac
`
	const harness = `#!/bin/sh
last=''
native="native-$CHAT_FIXTURE_RUN"
resume=''
for arg do
  previous="$last"
  last="$arg"
  if [ "$arg" = resume ]; then resume=yes; fi
done
if [ "$resume" = yes ]; then native="$previous"; fi
printf '%s' "$last" > "$CHAT_FIXTURE_DIR/prompt-$CHAT_FIXTURE_RUN"
pwd -P > "$CHAT_FIXTURE_DIR/cwd-$CHAT_FIXTURE_RUN"
printf '%s' "$PMC_EXECUTION_CONTEXT" > "$CHAT_FIXTURE_DIR/token-$CHAT_FIXTURE_RUN"
printf '{"type":"thread.started","thread_id":"%s"}\n' "$native"
printf '%s\n' '{"type":"turn.completed"}'
`
	for path, body := range map[string]string{hc: core, codex: harness} {
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{
		"PMC_RUNTIME_DISABLED": "0", "PMC_HC_BIN": hc, "PMC_CODEX_BIN": codex, "PMC_CLI_BIN": hc,
		"PMC_AGENT_CWD": root, "PMC_RUNTIME_DIR": filepath.Join(root, "runtime"), "CHAT_FIXTURE_DIR": root,
	} {
		t.Setenv(key, value)
	}
	return root, func() func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := execution.Start(ctx, db, watches...)
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		return stop
	}
}

func waitAction(t *testing.T, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if predicate() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the execution boundary")
}

func waitChatToken(t *testing.T, root string, router http.Handler, run string) string {
	t.Helper()
	var token string
	waitAction(t, func() bool {
		data, err := os.ReadFile(filepath.Join(root, "token-"+strings.ToLower(run)))
		token = string(data)
		return err == nil && len(token) == 64 && actionJSON(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "running"
	})
	return token
}

func fixtureMarker(t *testing.T, root, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func initialChatWork(t *testing.T, db *sql.DB) managerchat.Links {
	t.Helper()
	links, err := actionCommit(t, db, managerchat.ReasoningInput{TurnID: "edit-first"}, managerchat.Decision{
		Kind: managerchat.CreateWorkDecision, Title: "Review the note", Instruction: "Original instruction: edit the note",
	})
	if err != nil {
		t.Fatal(err)
	}
	return links
}

func TestRevisedWorkWaitsForVerifiedStopAndRejectsOldWrites(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	initial := initialChatWork(t, db)
	stop := start()
	defer stop()
	oldToken := waitChatToken(t, root, router, initial.RunID)
	latest := "Read the existing note and only report the conclusion. Do not edit."
	input := managerchat.ReasoningInput{TurnID: "edit-update", CurrentWorkID: initial.WorkID, CurrentRunID: initial.RunID}
	replacement, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, Instruction: latest})
	if err != nil {
		t.Fatal(err)
	}
	if replacement.WorkID != initial.WorkID || replacement.RunID == initial.RunID || replacement.BlockingRunID != initial.RunID ||
		replacement.Disposition != "waiting_previous_attempt" {
		t.Fatalf("correction lost its identity or described an unobserved stop: %+v", replacement)
	}
	actionJSON(t, router, "POST", "/checkpoint", `{"summary":"An obsolete result","next":"Obsolete continuation"}`, oldToken, 409)
	actionJSON(t, router, "PATCH", "/work/"+initial.WorkID, `{"continuation_md":"Obsolete write"}`, oldToken, 409)
	waitAction(t, func() bool {
		_, err := os.Stat(filepath.Join(root, "stop-t-"+strings.ToLower(initial.RunID)))
		return err == nil
	})
	if got := actionJSON(t, router, "GET", "/runs/"+replacement.RunID, "", "", 200)["status"]; got != "queued" {
		t.Fatalf("new execution crossed the unconfirmed stop boundary: %v", got)
	}
	fixtureMarker(t, root, "confirm-stop")
	newToken := waitChatToken(t, root, router, replacement.RunID)
	context := actionJSON(t, router, "GET", "/context", "", newToken, 200)
	if context["continuation_md"] != latest || len(context["inputs"].([]any)) != 1 {
		t.Fatalf("replacement did not capture the revised responsibility: %v", context)
	}
	payload := context["inputs"].([]any)[0].(map[string]any)["payload"].(map[string]any)
	if !strings.Contains(payload["prompt"].(string), latest) || strings.Contains(payload["prompt"].(string), "Original instruction:") {
		t.Fatalf("worker received obsolete effective instructions: %v", payload)
	}
	old := actionJSON(t, router, "GET", "/runs/"+initial.RunID, "", "", 200)
	if old["status"] != "cancelled" || old["needs_review"] != false {
		t.Fatalf("positively stopped predecessor kept occupying the Work: %v", old)
	}
}

func TestNaturalCompletionRacingWithRevisionDoesNotOverwriteNewInstructions(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	initial := initialChatWork(t, db)
	stop := start()
	token := waitChatToken(t, root, router, initial.RunID)
	actionJSON(t, router, "POST", "/checkpoint", `{"summary":"Original output","next":"Original continuation"}`, token, 200)
	stop()
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(initial.RunID))
	latest := "Keep the old output and check only the conclusion."
	updated, err := actionCommit(t, db, managerchat.ReasoningInput{
		TurnID: "edit-after-completion", CurrentWorkID: initial.WorkID, CurrentRunID: initial.RunID,
	}, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, Instruction: latest})
	if err != nil {
		t.Fatal(err)
	}
	stop = start()
	defer stop()
	waitChatToken(t, root, router, updated.RunID)
	old := actionJSON(t, router, "GET", "/runs/"+initial.RunID, "", "", 200)
	work := actionJSON(t, router, "GET", "/work/"+initial.WorkID, "", "", 200)
	if old["status"] != "finished" || old["checkpoint"].(map[string]any)["summary"] != "Original output" || work["continuation_md"] != latest {
		t.Fatalf("completion lost verified history or rolled back the correction: %v %v", old, work)
	}
}

func TestReturningToEarlierWorkKeepsItsRuntimeBinding(t *testing.T) {
	db, router := actionFixture(t)
	firstCWD, otherCWD := t.TempDir(), t.TempDir()
	one, err := actionCommit(t, db, managerchat.ReasoningInput{TurnID: "previous-work", Message: managerchat.Request{
		CWD: firstCWD, Profile: "codex", Model: "fixture-model", ModelEffort: "high",
	}}, managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Review the release", Instruction: "Review the changes"})
	if err != nil {
		t.Fatal(err)
	}
	two, err := actionCommit(t, db, managerchat.ReasoningInput{TurnID: "current-work", Message: managerchat.Request{
		CWD: otherCWD, Profile: "dsh",
	}}, managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Check another repo", Instruction: "Check an independent document"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := actionCommit(t, db, managerchat.ReasoningInput{
		TurnID: "returning-work", CurrentWorkID: two.WorkID, CurrentRunID: two.RunID,
		CurrentFocus: &managerchat.Reference{Kind: "work", ID: two.WorkID},
		History:      []managerchat.Turn{{WorkID: one.WorkID, RunID: one.RunID, WorkTitle: "Review the release"}},
		Message:      managerchat.Request{Text: "Return to the release review and only report the conclusion."},
	}, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, WorkID: one.WorkID, Instruction: "Read the release with no changes and report the conclusion."})
	if err != nil {
		t.Fatal(err)
	}
	run := actionJSON(t, router, "GET", "/runs/"+updated.RunID, "", "", 200)
	model, _ := run["model_selection"].(map[string]any)
	if run["target"] != one.WorkID || run["cwd"] != firstCWD || run["profile"] != "codex" || model["model"] != "fixture-model" || model["effort"] != "high" {
		t.Fatalf("earlier Work adopted a different responsibility or runtime binding: %v", run)
	}
	if untouched := actionJSON(t, router, "GET", "/runs/"+two.RunID, "", "", 200); untouched["status"] != "queued" || untouched["cwd"] != otherCWD {
		t.Fatalf("returning to previous Work changed the unrelated current Run: %v", untouched)
	}
}

func TestRevisionWithdrawsCheckpointHandoffFromFinishedWorker(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	initial := initialChatWork(t, db)
	stop := start()
	defer stop()
	token := waitChatToken(t, root, router, initial.RunID)
	result := actionJSON(t, router, "POST", "/checkpoint", `{"summary":"First pass","next":"Make old edits","after":"1h"}`, token, 200)
	handoff := result["handoff_schedule_id"].(string)
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(initial.RunID))
	waitAction(t, func() bool {
		return actionJSON(t, router, "GET", "/runs/"+initial.RunID, "", "", 200)["status"] == "finished"
	})
	revision, err := actionCommit(t, db, managerchat.ReasoningInput{
		TurnID: "withdraw-old-handoff", CurrentWorkID: initial.WorkID, CurrentRunID: initial.RunID,
	}, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, Instruction: "Report the conclusion without editing."})
	if err != nil {
		t.Fatal(err)
	}
	schedule := actionJSON(t, router, "GET", "/schedules/"+handoff, "", "", 200)
	if schedule["state"] != "cancelled" || revision.BlockingRunID != "" || revision.RunID == "" {
		t.Fatalf("finished worker's old instructions remained scheduled after correction: %v %+v", schedule, revision)
	}
}

func TestSteeredInstructionsRemainAfterCheckpointWithoutNext(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	original := initialChatWork(t, db)
	input := managerchat.ReasoningInput{TurnID: "durable-revision", CurrentWorkID: original.WorkID, CurrentRunID: original.RunID}
	scope := "Read only and report the result. Never edit the note."
	revised, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, Instruction: scope})
	if err != nil {
		t.Fatal(err)
	}
	stop := start()
	defer stop()
	token := waitChatToken(t, root, router, revised.RunID)
	actionJSON(t, router, "POST", "/checkpoint", `{"summary":"Read-only result found"}`, token, 200)
	fixtureMarker(t, root, "natural-t-"+strings.ToLower(revised.RunID))
	waitAction(t, func() bool {
		return actionJSON(t, router, "GET", "/runs/"+revised.RunID, "", "", 200)["status"] == "finished"
	})
	work := actionJSON(t, router, "GET", "/work/"+original.WorkID, "", "", 200)
	if work["context_md"] != scope || work["continuation_md"] != scope {
		t.Fatalf("checkpoint erased the effective revised scope: %v", work)
	}
	input.TurnID, input.CurrentRunID = "durable-continue", revised.RunID
	continued, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.ContinueWorkDecision})
	if err != nil || continued.RunID == "" {
		t.Fatalf("continuing the revised Work failed: %+v %v", continued, err)
	}
	run := actionJSON(t, router, "GET", "/runs/"+continued.RunID, "", "", 200)
	if run["target"] != original.WorkID || run["prompt"] != scope {
		t.Fatalf("continuation used superseded instructions: %v", run)
	}
}

func TestRetainedModelOptionDoesNotRestartPlainContinuation(t *testing.T) {
	db, router := actionFixture(t)
	message := managerchat.Request{Profile: "codex", Model: "fixture-model", ModelEffort: "high", ModelLocked: true}
	original, err := actionCommit(t, db, managerchat.ReasoningInput{TurnID: "retained-create", Message: message},
		managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Check release", Instruction: "Review current release"})
	if err != nil {
		t.Fatal(err)
	}
	continued, err := actionCommit(t, db, managerchat.ReasoningInput{
		TurnID: "retained-continue", CurrentWorkID: original.WorkID, CurrentRunID: original.RunID, Message: message,
	}, managerchat.Decision{Kind: managerchat.ContinueWorkDecision, Instruction: "Continue the current review"})
	if err != nil || continued.RunID != "" || continued.Disposition != "already_arranged" {
		t.Fatalf("retained model option unexpectedly replaced an accepted execution: %+v, %v", continued, err)
	}
	if got := actionJSON(t, router, "GET", "/runs/"+original.RunID, "", "", 200)["status"]; got != "queued" {
		t.Fatalf("existing queued run was disturbed: %v", got)
	}
}

func TestImplicitChatWorkerUsesDSHOnDSHOnlyHost(t *testing.T) {
	db, router := actionFixture(t)
	root := t.TempDir()
	dsh := filepath.Join(root, "dsh")
	if err := os.WriteFile(dsh, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_DSH_BIN", dsh)
	t.Setenv("PMC_CODEX_BIN", filepath.Join(root, "missing-codex"))
	decision := managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Check release", Instruction: "Review current release"}
	implicit, err := actionCommit(t, db, managerchat.ReasoningInput{TurnID: "dsh-default"}, decision)
	if err != nil {
		t.Fatal(err)
	}
	if got := actionJSON(t, router, "GET", "/runs/"+implicit.RunID, "", "", 200)["profile"]; got != "dsh" {
		t.Fatalf("implicit worker selected an absent native adapter: %v", got)
	}
	explicit, err := actionCommit(t, db, managerchat.ReasoningInput{TurnID: "dsh-explicit", Message: managerchat.Request{Profile: "codex"}}, decision)
	if err != nil {
		t.Fatal(err)
	}
	if got := actionJSON(t, router, "GET", "/runs/"+explicit.RunID, "", "", 200)["profile"]; got != "codex" {
		t.Fatalf("adapter fallback overrode an explicit runtime: %v", got)
	}
}

func TestWorkerStartsInOperatorDeclaredDirectory(t *testing.T) {
	db, router := actionFixture(t)
	root, start := chatWorkerFixture(t, db)
	repo := filepath.Join(root, "ep-services")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(map[string]string{"kind": "project", "title": "EPT", "default_cwd": repo})
	if err != nil {
		t.Fatal(err)
	}
	actionJSON(t, router, "POST", "/missions", string(encoded), "", 201)
	input := managerchat.ReasoningInput{TurnID: "declared-checkout", Message: managerchat.Request{
		Text: "新建工作并派一个 Codex Worker。绝对工作目录 " + repo + "。只读核对。", WorkerProfile: "codex",
	}}
	links, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "EPT 三平台差异", Instruction: "只读核对。"})
	if err != nil || links.RunID == "" {
		t.Fatal(links, err)
	}
	stop := start()
	defer stop()
	waitChatToken(t, root, router, links.RunID)
	actual, err := os.ReadFile(filepath.Join(root, "cwd-"+strings.ToLower(links.RunID)))
	want, resolveErr := filepath.EvalSymlinks(repo)
	if err != nil || resolveErr != nil || strings.TrimSpace(string(actual)) != want {
		t.Fatalf("process cwd = %q, want %q (%v, %v)", strings.TrimSpace(string(actual)), want, err, resolveErr)
	}
	if !strings.Contains(links.Message, repo) {
		t.Fatal("receipt omitted the selected checkout", links.Message)
	}
}

func TestWorkerDirectoryClarifiesBeforeChangingWork(t *testing.T) {
	db, router := actionFixture(t)
	dir, unrecorded := t.TempDir(), t.TempDir()
	missing := filepath.Join(dir, "missing")
	project := func(title, cwd string) string {
		data, err := json.Marshal(map[string]string{"kind": "project", "title": title, "default_cwd": cwd})
		if err != nil {
			t.Fatal(err)
		}
		return actionJSON(t, router, "POST", "/missions", string(data), "", 201)["id"].(string)
	}
	project("Recorded", dir)
	other := project("Selected", missing)
	foreign := t.TempDir()
	if _, err := db.Exec(`INSERT INTO sessions(id,harness,host,cwd,profile,created_at,updated_at)
		VALUES('S_imported','codex','foreign-test-host',?,'codex','','')`, foreign); err != nil {
		t.Fatal(err)
	}
	decision := managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "只读核对", Instruction: "只读核对。工作目录 " + dir}
	for _, tc := range []struct{ name, clause, cwd, project string }{
		{"unregistered", "工作目录：" + unrecorded, "", ""},
		{"unavailable", "工作目录：" + missing, "", ""},
		{"other-host", "工作目录：" + foreign, "", ""},
		{"outside-binding", "工作目录：" + dir, unrecorded, ""},
		{"outside-project", "工作目录：" + dir, "", other},
		{"ambiguous", "工作目录：" + dir + "。工作目录：" + unrecorded, "", ""},
		{"relative", "工作目录：../ep-services", "", ""},
		{"list", "工作目录：" + dir + ", /also-mentioned", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := managerchat.ReasoningInput{TurnID: tc.name, Message: managerchat.Request{Text: "派 Worker。" + tc.clause, CWD: tc.cwd, ProjectID: tc.project}}
			links, err := actionCommit(t, db, input, decision)
			if err != nil || !links.Clarify || links.Message == "" {
				t.Fatal(links, err)
			}
		})
	}
	var works, runs, pending int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM work_items),(SELECT count(*) FROM runs),(SELECT count(*) FROM pending_events)").Scan(&works, &runs, &pending); err != nil || works+runs+pending != 0 {
		t.Fatal(works, runs, pending, err)
	}
	input := managerchat.ReasoningInput{TurnID: "reference-only", Message: managerchat.Request{
		Text: "请核对 " + dir + "/README。摘录如下：\n> 工作目录：" + dir + "\n```text\n工作目录：" + dir + "\n```", ProjectID: other,
	}}
	links, err := actionCommit(t, db, input, decision)
	if err != nil || links.RunID == "" || actionJSON(t, router, "GET", "/runs/"+links.RunID, "", "", 200)["cwd"] != missing {
		t.Fatal("material references changed the project directory", links, err)
	}
	input = managerchat.ReasoningInput{TurnID: "invalid-revision", Message: managerchat.Request{Text: "调整指令。工作目录：" + dir}, CurrentWorkID: links.WorkID}
	revised, err := actionCommit(t, db, input, managerchat.Decision{Kind: managerchat.UpdateWorkDecision, Instruction: "新的要求"})
	if err != nil || !revised.Clarify || actionJSON(t, router, "GET", "/runs/"+links.RunID, "", "", 200)["status"] != "queued" {
		t.Fatal("unsupported directory affected an existing Run", revised, err)
	}
}

func TestNamedPurposeAndLegacyReviewerOnManagerDelegation(t *testing.T) {
	db, router := actionFixture(t)
	actionJSON(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"small","model":"fixture-small","profile":"codex"},{"id":"large","model":"fixture-large","profile":"codex"}],"roles":[{"id":"copy-desk","preset_id":"small"}]}`, "", 200)
	for _, test := range []struct{ purpose, suggestedPurpose, want string }{{"reviewer", "", "large"}, {"copy-desk", "", "small"}, {"", "copy-desk", "small"}} {
		input := managerchat.ReasoningInput{TurnID: test.purpose + "-" + test.suggestedPurpose, Message: managerchat.Request{ModelRole: test.purpose}}
		decision := managerchat.Decision{Kind: managerchat.CreateWorkDecision, Title: "Read draft", Instruction: "Read the draft", ModelPreset: "large", ModelRole: test.suggestedPurpose}
		links, err := actionCommit(t, db, input, decision)
		if err != nil {
			t.Fatal(err)
		}
		saved := actionJSON(t, router, "GET", "/runs/"+links.RunID, "", "", 200)
		if selection, _ := saved["model_selection"].(map[string]any); selection["preset_id"] != test.want || selection["model_role"] != test.purpose+test.suggestedPurpose {
			t.Fatal(saved)
		}
	}
}
