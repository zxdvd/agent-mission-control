package execution_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func projectCWDRequest(t *testing.T, router http.Handler, method, path string, body map[string]any, status int) map[string]any {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return request(t, router, method, path, string(data), "", status)
}

func projectCWDRouter(t *testing.T) (*sql.DB, http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	hc := filepath.Join(root, "fixture-hc")
	const launcher = `#!/bin/sh
case "$1" in
run)
  while [ "$#" -gt 0 ]; do
    case "$1" in
    --name) name=$2; shift ;;
    --cwd) cwd=$2; shift ;;
    --) shift; (cd "$cwd" && PMC_CWD_FIXTURE_RUN="$name" "$@" >/dev/null 2>&1) || exit 1; break ;;
    esac
    shift
  done
  printf '%s\n' "$cwd" > "$PMC_CWD_FIXTURE/$name"
  printf '%s\n' '{"address":"t1","state":"live"}'
  ;;
get) printf '%s\n' '{"address":"t1","state":"live"}' ;;
ls) printf '%s\n' '{"terminals":[{"address":"t1","state":"live"}]}' ;;
*) exit 1 ;;
esac
`
	const harness = `#!/bin/sh
printf '%s' "$PMC_EXECUTION_CONTEXT" > "$PMC_CWD_FIXTURE/$PMC_CWD_FIXTURE_RUN.context"
`
	codex := filepath.Join(root, "fixture-codex")
	if err := os.WriteFile(codex, []byte(harness), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hc, []byte(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"PMC_RUNTIME_DISABLED": "0", "PMC_HC_BIN": hc, "PMC_CODEX_BIN": codex, "PMC_CLI_BIN": hc,
		"PMC_AGENT_CWD": "", "PMC_CWD_FIXTURE": root, "PMC_RUNTIME_DIR": filepath.Join(root, "runtime"),
	} {
		t.Setenv(name, value)
	}
	db, err := platform.Open(filepath.Join(root, "app.db"), ledger.Migration, mission.Migration, execution.Migration,
		execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration, mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	router := chi.NewRouter()
	ledger.Register(router, db)
	mission.Register(router, db)
	execution.Register(router, db)
	return db, router, root
}

func TestWorkRunUsesOwningProjectDefaultCWD(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_AGENT_CWD", root)
	cwd := filepath.Join(root, "project's working tree")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Payment tooling", "default_cwd": cwd,
	}, 201)["id"].(string)
	work := projectCWDRequest(t, router, "POST", "/work", map[string]any{
		"title": "Check payment tooling", "mission_id": project,
	}, 201)["id"].(string)
	run := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "work", "target": work, "prompt": "Inspect the tool",
	}, 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		return request(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "running"
	})
	assertProjectLaunchCWD(t, root, run, cwd)
}

// The directory probe uses the same resolver as dispatch, but rolls back the
// queued input so the original Run and its receipts are the only persisted ones.
func TestProjectGroupRoundTripPreservesExecutedWork(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	if _, err := db.Exec(mission.ProjectWorkGroupsMigration + mission.GroupPlanMigration); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body map[string]any, status int) map[string]any {
		t.Helper()
		return projectCWDRequest(t, router, method, path, body, status)
	}
	cwd := filepath.Join(root, "project-checkout")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	project := call("POST", "/missions", map[string]any{"kind": "project", "title": "验收项目", "default_cwd": cwd}, 201)["id"].(string)
	work := call("POST", "/work", map[string]any{"title": "已有交付", "mission_id": project}, 201)["id"].(string)
	const uri = "https://gitlab.example.invalid/archive/-/merge_requests/41"
	artifact := call("POST", "/artifacts", map[string]any{"title": "原交付", "uri": uri, "work_id": work, "relation": "produces"}, 201)["id"].(string)
	run := call("POST", "/runs", map[string]any{"target_kind": "work", "target": work, "prompt": "合成执行"}, 202)["id"].(string)
	groups := "/missions/" + project + "/work-groups"
	major := call("POST", groups, map[string]any{"title": "接入"}, 201)["id"]
	minor := call("POST", groups, map[string]any{"title": "连接配置", "parent_id": major}, 201)["id"]
	detail := "/work/" + work
	originalRun := call("GET", "/runs/"+run, nil, 200)
	originalList := call("GET", "/work?mission_id="+project, nil, 200)["items"].([]any)
	if len(originalList) != 1 || originalList[0].(map[string]any)["id"] != work || originalRun["cwd"] != cwd || originalRun["target"] != work {
		t.Fatalf("unexpected initial Work or Run: %v %v", originalList, originalRun)
	}
	check := func(wantGroup any) {
		t.Helper()
		list := call("GET", "/work?mission_id="+project, nil, 200)["items"]
		card := call("GET", detail, nil, 200)
		tree := call("GET", groups, nil, 200)["work"].([]any)
		links := card["artifacts"].([]any)
		if !reflect.DeepEqual(list, originalList) || card["id"] != work || card["mission_id"] != project ||
			len(tree) != 1 || tree[0].(map[string]any)["id"] != work || tree[0].(map[string]any)["group_id"] != wantGroup {
			t.Fatalf("project membership or original Work link changed: %v %v %v", list, card, tree)
		}
		if len(links) != 1 || links[0].(map[string]any)["artifact_id"] != artifact || links[0].(map[string]any)["relation"] != "produces" ||
			call("GET", "/artifacts/"+artifact, nil, 200)["uri"] != uri || !reflect.DeepEqual(call("GET", "/runs/"+run, nil, 200), originalRun) {
			t.Fatal("original Run or delivery link changed")
		}
		var runs, artifacts int
		if err := db.QueryRow("SELECT (SELECT count(*) FROM runs),(SELECT count(*) FROM artifacts)").Scan(&runs, &artifacts); err != nil || runs != 1 || artifacts != 1 {
			t.Fatalf("persisted Run/artifact counts: %d/%d: %v", runs, artifacts, err)
		}
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := execution.Queue(t.Context(), tx, "cwd-probe", "fixture", "work", work, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
		var inherited string
		err = tx.QueryRow(`SELECT p.cwd FROM pending_events p JOIN events e ON e.id=p.event_id WHERE e.source_key='cwd-probe'`).Scan(&inherited)
		if err != nil || inherited != cwd {
			t.Fatalf("new input inherited %q, want %q: %v", inherited, cwd, err)
		}
	}
	check("")
	call("PATCH", detail+"/group", map[string]any{"group_id": minor}, 200)
	check(minor)
	call("PATCH", detail+"/group", map[string]any{"path": []string{}}, 200)
	check("")
}

func TestArtifactRunUsesAuthoritativeWorkOwnership(t *testing.T) {
	_, router, root := projectCWDRouter(t)
	cwdA, cwdB := filepath.Join(root, "checkout-a"), filepath.Join(root, "checkout-b")
	newWork := func(title, cwd string) string {
		project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
			"kind": "project", "title": title, "default_cwd": cwd,
		}, 201)["id"].(string)
		return projectCWDRequest(t, router, "POST", "/work", map[string]any{
			"title": "Work on " + title, "mission_id": project,
		}, 201)["id"].(string)
	}
	workA, workB := newWork("One", cwdA), newWork("Two", cwdB)
	artifact := projectCWDRequest(t, router, "POST", "/artifacts", map[string]any{
		"uri": "https://example.test/reference", "work_id": workA,
	}, 201)["id"].(string)
	link := "/work/" + workB + "/artifacts/" + artifact
	projectCWDRequest(t, router, "POST", link, map[string]any{"relation": "reference"}, 200)
	dispatch := func() any {
		return projectCWDRequest(t, router, "POST", "/runs", map[string]any{
			"target_kind": "artifact", "target": artifact, "prompt": "Inspect artifact",
		}, 202)["cwd"]
	}
	if got := dispatch(); got != cwdA {
		t.Fatalf("one producing Work owns the Artifact, got cwd %v want %s", got, cwdA)
	}
	projectCWDRequest(t, router, "POST", link, map[string]any{"relation": "produces"}, 200)
	if got := dispatch(); got != nil {
		t.Fatalf("artifact with ambiguous ownership picked a project directory: %v", got)
	}
	projectCWDRequest(t, router, "PATCH", "/artifacts/"+artifact, map[string]any{
		"management_mode": "managed", "primary_followup_kind": "work", "primary_followup_ref": workB,
	}, 200)
	if got := dispatch(); got != cwdB {
		t.Fatalf("managed primary Work did not take priority: got %v want %s", got, cwdB)
	}
}

func TestAutomaticArtifactFollowupsLaunchInTheCurrentWorkProject(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_WORK_SLOTS", "2")
	t.Setenv("PMC_SCM_HISTORY", "1h")
	newWork := func(name string) (string, string) {
		cwd := filepath.Join(root, name)
		if err := os.Mkdir(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
			"kind": "project", "title": name, "default_cwd": cwd,
		}, 201)["id"].(string)
		work := projectCWDRequest(t, router, "POST", "/work", map[string]any{
			"title": name, "mission_id": project,
		}, 201)["id"].(string)
		return work, cwd
	}
	workA, cwdA := newWork("Original")
	workB, cwdB := newWork("New")
	bind := func(artifact, work string) {
		projectCWDRequest(t, router, "PATCH", "/artifacts/"+artifact, map[string]any{
			"management_mode": "managed", "primary_followup_kind": "work", "primary_followup_ref": work,
		}, 200)
	}
	observe := func(n string) string {
		artifact := projectCWDRequest(t, router, "POST", "/artifacts", map[string]any{
			"uri": "https://gitlab.example.test/project/repo/-/merge_requests/" + n,
		}, 201)["id"].(string)
		bind(artifact, workA)
		setSCMDetail(t, db, artifact, time.Now(), `{"merge":"open","revision":"head","feedback":[{"key":"new","message":"Check fixture feedback"}]}`)
		return artifact
	}
	observe("63")
	bind(observe("64"), workB)
	stop := startWorker(t, db)
	defer stop()
	launchIn := func(work, cwd string) {
		var run string
		waitFor(t, func() bool {
			items := request(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any)
			for _, item := range items {
				r := item.(map[string]any)
				if r["status"] == "running" {
					run = r["id"].(string)
					return true
				}
			}
			return false
		})
		assertProjectLaunchCWD(t, root, run, cwd)
	}
	launchIn(workA, cwdA)
	launchIn(workB, cwdB)
}

func TestUnscopedManagerUsesHostCWDAndMissionInheritsParentProject(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	host := filepath.Join(root, "server launch")
	if err := os.Mkdir(host, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(host)
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Billing", "default_cwd": root,
	}, 201)["id"].(string)
	mission := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "goal", "title": "Billing launch", "parent_id": project,
	}, 201)["id"].(string)
	start := func(body map[string]any) string {
		body["profile"] = "codex"
		body["prompt"] = "Inspect context"
		return projectCWDRequest(t, router, "POST", "/runs", body, 202)["id"].(string)
	}
	ambient := start(map[string]any{"target_kind": "manager"})
	child := start(map[string]any{"target_kind": "mission", "target": mission})
	stop := startWorker(t, db)
	defer stop()
	for run, cwd := range map[string]string{ambient: host, child: root} {
		waitFor(t, func() bool {
			return request(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "running"
		})
		assertProjectLaunchCWD(t, root, run, cwd)
	}
}

func TestManagerProjectSelectionSeparatesRequestsAndControlsCWD(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Records", "default_cwd": root,
	}, 201)["id"].(string)
	receipt := map[string]any{
		"target_kind": "manager", "target": "default", "profile": "codex", "prompt": "Check progress", "project_id": project, "request_id": "selected",
	}
	selected := projectCWDRequest(t, router, "POST", "/runs", receipt, 202)
	explicitDirectoryOnly := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "target": "default", "profile": "codex", "prompt": "Check progress", "cwd": root,
	}, 202)
	if selected["project_id"] != project || selected["id"] == explicitDirectoryOnly["id"] {
		t.Fatalf("explicit project selection was dropped or coalesced with an unscoped Manager: %v %v", selected, explicitDirectoryOnly)
	}
	replay := projectCWDRequest(t, router, "POST", "/runs", receipt, 202)
	if replay["id"] != selected["id"] {
		t.Fatalf("retry changed the selected Run: %v", replay)
	}
	run := selected["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		return request(t, router, "GET", "/runs/"+run, "", "", 200)["status"] == "running"
	})
	assertProjectLaunchCWD(t, root, run, root)
}

func TestWorkScheduleResolvesCurrentProjectDefaultAtDispatch(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Release", "default_cwd": root,
	}, 201)["id"].(string)
	work := projectCWDRequest(t, router, "POST", "/work", map[string]any{
		"title": "Check release results", "mission_id": project,
	}, 201)["id"].(string)
	schedule := projectCWDRequest(t, router, "POST", "/schedules", map[string]any{
		"target_kind": "work", "target": work, "prompt": "Check scheduled release", "at": "2020-01-01T00:00:00Z",
	}, 201)
	if schedule["cwd"] != nil {
		t.Fatalf("omitted schedule cwd should remain unset: %v", schedule)
	}
	updated := filepath.Join(root, "new checkout")
	if err := os.Mkdir(updated, 0700); err != nil {
		t.Fatal(err)
	}
	projectCWDRequest(t, router, "PATCH", "/missions/"+project, map[string]any{"default_cwd": updated, "expected_revision": 1}, 200)

	stop := startWorker(t, db)
	defer stop()
	var run string
	waitFor(t, func() bool {
		items := request(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any)
		for _, item := range items {
			r := item.(map[string]any)
			if r["status"] == "running" {
				run = r["id"].(string)
				return true
			}
		}
		return false
	})
	assertProjectLaunchCWD(t, root, run, updated)
}

func TestManagerContextUsesTheSelectedProjectAndKeepsItsHandoff(t *testing.T) {
	db, router, cwd := projectCWDRouter(t)
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Subscription billing", "default_cwd": cwd,
	}, 201)["id"].(string)
	first := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "prompt": "Review subscription billing",
	}, 202)["id"].(string)
	projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "cwd": cwd, "profile": "codex", "prompt": "Unscoped instruction",
	}, 202)
	stop := startWorker(t, db)
	defer stop()
	var token string
	waitFor(t, func() bool {
		data, err := os.ReadFile(filepath.Join(cwd, strings.ToLower(first)+".context"))
		token = string(data)
		return err == nil && len(token) == 64 && request(t, router, "GET", "/runs/"+first, "", "", 200)["status"] == "running"
	})
	projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "prompt": "Scoped follow-up",
	}, 202)
	context := request(t, router, "GET", "/context", "", token, 200)
	selected, _ := context["project"].(map[string]any)
	if selected["id"] != project || selected["title"] != "Subscription billing" {
		t.Fatalf("Manager context did not identify the selected project: %v", context)
	}
	pending := context["later_pending"].([]any)
	if len(pending) != 1 || pending[0].(map[string]any)["payload"].(map[string]any)["prompt"] != "Scoped follow-up" {
		t.Fatalf("Manager context crossed the selected project boundary: %v", pending)
	}
	result := request(t, router, "POST", "/checkpoint", `{"summary":"Billing queued","next":"Verify billing","after":"1h"}`, token, 200)
	schedule := request(t, router, "GET", "/schedules/"+result["handoff_schedule_id"].(string), "", "", 200)
	if schedule["project_id"] != project || schedule["cwd"] != cwd || schedule["session_id"] != result["session_id"] {
		t.Fatalf("Manager handoff lost the selected project or pinned binding: %v", schedule)
	}
	projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "profile": "codex", "session_id": result["session_id"], "prompt": "Cross project",
	}, 409)
	otherDir := filepath.Join(cwd, "updated checkout")
	projectCWDRequest(t, router, "PATCH", "/missions/"+project, map[string]any{"default_cwd": otherDir, "expected_revision": 1}, 200)
	pinned := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "session_id": result["session_id"], "prompt": "Continue in the pinned session",
	}, 202)
	if pinned["cwd"] != cwd {
		t.Fatalf("new Project default was applied to a pinned session: %v", pinned)
	}
	overridden := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "cwd": cwd, "prompt": "Use explicit directory",
	}, 202)
	if overridden["cwd"] != cwd {
		t.Fatalf("project directory overrode an explicit cwd: %v", overridden)
	}
}

func TestReclassifiedProjectPreservesAcceptedRunAndBlocksFutureSchedule(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	original := filepath.Join(root, "accepted checkout")
	if err := os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	parent := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Parent project", "default_cwd": root,
	}, 201)["id"].(string)
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Original project", "parent_id": parent, "default_cwd": original,
	}, 201)["id"].(string)
	dispatch := map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "prompt": "Already accepted", "request_id": "accepted-project",
	}
	accepted := projectCWDRequest(t, router, "POST", "/runs", dispatch, 202)["id"].(string)
	schedule := projectCWDRequest(t, router, "POST", "/schedules", map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "prompt": "Future occurrence", "at": "2020-01-01T00:00:00Z",
	}, 201)["id"].(string)
	projectCWDRequest(t, router, "PATCH", "/missions/"+project, map[string]any{
		"kind": "goal", "default_cwd": "", "expected_revision": 1,
	}, 200)
	if replay := projectCWDRequest(t, router, "POST", "/runs", dispatch, 202); replay["id"] != accepted || replay["cwd"] != original {
		t.Fatalf("reclassified project invalidated the accepted request receipt: %v", replay)
	}
	projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "project_id": project, "profile": "codex", "prompt": "New selection",
	}, 400)
	timer := request(t, router, "GET", "/schedules/"+schedule, "", "", 200)
	if timer["target_status"] != "project_unavailable" || timer["last_dispatch_at"] != nil {
		t.Fatalf("future schedule omitted the unavailable selection: %v", timer)
	}
	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		return request(t, router, "GET", "/runs/"+accepted, "", "", 200)["status"] == "running"
	})
	assertProjectLaunchCWD(t, root, accepted, original)
	if got := request(t, router, "GET", "/schedules/"+schedule, "", "", 200); got["last_dispatch_at"] != nil {
		t.Fatalf("future schedule dispatched despite its unavailable project: %v", got)
	}
}

func assertProjectLaunchCWD(t *testing.T, root, run, expected string) {
	t.Helper()
	cwd, err := os.ReadFile(filepath.Join(root, strings.ToLower(run)))
	if err != nil {
		t.Fatal(err)
	}
	if string(cwd) != expected+"\n" {
		t.Fatalf("HC launched in %q, want %q", string(cwd), expected)
	}
}
