package execution_test

import (
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIncompatibleModelRequestsKeepSeparateRunInputs(t *testing.T) {
	db, router, fixture := projectCWDRouter(t)
	original := `{"target_kind":"manager","profile":"codex","model":"fixture-small","model_effort":"low","prompt":"Same prompt","request_id":"first-model"}`
	first := request(t, router, "POST", "/runs", original, "", 202)
	second := request(t, router, "POST", "/runs", `{"target_kind":"manager","profile":"codex","model":"fixture-large","model_effort":"high","prompt":"Same prompt"}`, "", 202)
	if first["id"] == second["id"] {
		t.Fatalf("different models shared a Run: %v %v", first, second)
	}
	firstModel, _ := first["model_selection"].(map[string]any)
	if firstModel["model"] != "fixture-small" || firstModel["effort"] != "low" || firstModel["source"] != "explicit_model" {
		t.Fatalf("missing effective execution selection: %v", first)
	}
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"guidance":"Use stronger reasoning for reviews.","presets":[{"id":"other","profile":"codex","model":"fixture-large","effort":"high"}],"defaults":{"manager":"other"}}`, "", 200)
	replay := request(t, router, "POST", "/runs", original, "", 202)
	if replay["id"] != first["id"] || replay["model_selection"].(map[string]any)["model"] != "fixture-small" {
		t.Fatalf("policy editing changed the accepted request: %v", replay)
	}

	stop := startWorker(t, db)
	defer stop()
	runID := first["id"].(string)
	var token string
	waitFor(t, func() bool {
		raw, err := os.ReadFile(filepath.Join(fixture, strings.ToLower(runID)+".context"))
		token = string(raw)
		return err == nil && len(token) == 64 && request(t, router, "GET", "/runs/"+runID, "", "", 200)["status"] == "running"
	})
	context := request(t, router, "GET", "/context", "", token, 200)
	if len(context["inputs"].([]any)) != 1 || len(context["later_pending"].([]any)) != 1 ||
		context["run"].(map[string]any)["model_selection"].(map[string]any)["model"] != "fixture-small" {
		t.Fatalf("incompatible model inputs coalesced or changed after admission: %v", context)
	}
	policy, _ := context["model_policy"].(map[string]any)
	if policy["guidance"] != "Use stronger reasoning for reviews." || policy["defaults"].(map[string]any)["manager"] != "other" {
		t.Fatalf("Manager omitted current policy while reporting its original execution selection: %v", policy)
	}
	request(t, router, "POST", "/runs/"+runID+"/reconcile", `{"confirmed_inactive":true,"retry":true}`, "", 200)
	waitFor(t, func() bool {
		runs := request(t, router, "GET", "/runs?target=default", "", "", 200)["items"].([]any)
		for _, raw := range runs {
			run := raw.(map[string]any)
			if run["id"] == runID || run["status"] != "running" {
				continue
			}
			if model := run["model_selection"].(map[string]any); model["model"] != "fixture-small" || model["effort"] != "low" {
				t.Fatalf("retry changed the admitted model: %v", run)
			}
			return true
		}
		return false
	})
}

func TestSchedulesFreezeExplicitChoicesAndResolveDefaultsAtDueTime(t *testing.T) {
	db, router, _ := projectCWDRouter(t)
	t.Setenv("PMC_MANAGER_SLOTS", "2")
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"first","profile":"codex","model":"fixture-first","effort":"low"}],"defaults":{"manager":"first"}}`, "", 200)
	fixed := request(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"fixed","prompt":"Use chosen model","model_preset":"first","at":"2020-01-01T00:00:00Z"}`, "", 201)
	request(t, router, "POST", "/schedules", `{"target_kind":"manager","target":"dynamic","prompt":"Use model default","at":"2020-01-01T00:00:00Z"}`, "", 201)
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"presets":[{"id":"second","profile":"codex","model":"fixture-second","effort":"high"}],"defaults":{"manager":"second"}}`, "", 200)
	request(t, router, "PATCH", "/schedules/"+fixed["id"].(string), `{"prompt":"Time independent edit","revision":1}`, "", 200)
	stop := startWorker(t, db)
	defer stop()

	for target, expected := range map[string]string{"fixed": "fixture-first", "dynamic": "fixture-second"} {
		var run map[string]any
		waitFor(t, func() bool {
			list := request(t, router, "GET", "/runs?target="+target, "", "", 200)["items"].([]any)
			if len(list) == 0 {
				return false
			}
			run = list[0].(map[string]any)
			return run["status"] == "running"
		})
		model, _ := run["model_selection"].(map[string]any)
		if model["model"] != expected {
			t.Fatalf("schedule %s selected %v, want model %s", target, model, expected)
		}
	}
}

func TestActiveModelLockPersistsAcrossPolicyEditsAndDelegations(t *testing.T) {
	db, router, fixture := projectCWDRouter(t)
	request(t, router, "POST", "/runs", `{"role":"manager","model_locked":true,"prompt":"Nothing concrete to lock"}`, "", 400)
	request(t, router, "POST", "/runs", `{"role":"manager","model_selection":{"model":"forged","source":"explicit"},"prompt":"Fake evidence"}`, "", 400)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"deep","profile":"codex","model":"fixture-deep","effort":"high"},{"id":"fast","profile":"codex","model":"fixture-fast","effort":"low"}],"defaults":{"worker":"fast","reviewer":"deep"}}`, "", 200)
	parent := request(t, router, "POST", "/runs", `{"role":"manager","model_preset":"deep","model_locked":true,"model_reason":"Critical review","prompt":"Delegate critical review"}`, "", 202)["id"].(string)
	reviewer := request(t, router, "POST", "/runs", `{"model_role":"reviewer","prompt":"Review conclusions"}`, "", 202)
	if reviewer["model_selection"].(map[string]any)["preset_id"] != "deep" {
		t.Fatalf("review delegation did not use reviewer default: %v", reviewer)
	}
	runtimeOnly := request(t, router, "POST", "/runs", `{"profile":"dsh","prompt":"Pin a different runtime"}`, "", 202)
	if runtimeOnly["profile"] != "dsh" || runtimeOnly["model_selection"] != nil {
		t.Fatalf("configured policy overrode an explicit runtime: %v", runtimeOnly)
	}

	stop := startWorker(t, db)
	defer stop()
	var token string
	waitFor(t, func() bool {
		raw, err := os.ReadFile(filepath.Join(fixture, strings.ToLower(parent)+".context"))
		token = string(raw)
		return err == nil && len(token) == 64 && request(t, router, "GET", "/runs/"+parent, "", "", 200)["status"] == "running"
	})
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"presets":[{"id":"fast","profile":"codex","model":"fixture-fast","effort":"low"}],"defaults":{"worker":"fast"},"roles":[{"id":"night-reader","preset_id":"fast"}]}`, "", 200)
	session := request(t, router, "GET", "/runs/"+parent, "", "", 200)["session_id"].(string)
	pinned := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"role": "manager", "session_id": session, "model_role": "night-reader", "prompt": "Resume the original session",
	}, 202)
	if model := pinned["model_selection"].(map[string]any); model["model"] != "fixture-deep" || model["source"] != "pinned_session" || model["model_role"] != "night-reader" {
		t.Fatalf("pinned session selected a new model: %v", pinned)
	}
	projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"role": "manager", "profile": "codex", "session_id": session, "model_preset": "fast", "prompt": "Replace pinned model",
	}, 409)
	child := request(t, router, "POST", "/runs", `{"model_role":"reviewer","prompt":"Check parent evidence"}`, token, 202)
	namedChild := request(t, router, "POST", "/runs", `{"model_role":"night-reader","prompt":"Review under lock"}`, token, 202)
	locked := namedChild["model_selection"].(map[string]any)
	if locked["preset_id"] != "deep" || locked["model_role"] != "night-reader" || locked["source"] != "inherited_lock" {
		t.Fatal(locked)
	}
	selection := child["model_selection"].(map[string]any)
	if selection["model"] != "fixture-deep" || selection["effort"] != "high" || selection["locked"] != true ||
		selection["source"] != "inherited_lock" || selection["selected_by_run_id"] != parent {
		t.Fatalf("child lost the active parent's snapshot or audit: %v", child)
	}
	if err := request(t, router, "POST", "/runs", `{"model_preset":"fast","prompt":"Unapproved replacement"}`, token, 409); err["error"].(map[string]any)["code"] != "model_locked" {
		t.Fatalf("conflict did not identify the model lock: %v", err)
	}
	bulk := request(t, router, "POST", "/runs/bulk", `[{"profile":"dsh","prompt":"Change locked runtime"},{"model_preset":"deep","prompt":"Use original lock"}]`, token, 200)["items"].([]any)
	if bulk[0].(map[string]any)["ok"] != false || bulk[1].(map[string]any)["ok"] != true {
		t.Fatalf("bulk dispatch bypassed or lost the original model lock: %v", bulk)
	}
	schedule := request(t, router, "POST", "/schedules", `{"role":"manager","after":"1h","prompt":"Continue the locked delegation"}`, token, 201)
	if inherited := schedule["model_selection"].(map[string]any); inherited["model"] != "fixture-deep" || inherited["selected_by_run_id"] != parent || inherited["locked"] != true {
		t.Fatalf("scheduled delegation lost selected model: %v", schedule)
	}
	request(t, router, "POST", "/schedules", `{"role":"manager","model":"fixture-fast","model_effort":"low","after":"1h","prompt":"Unapproved replacement"}`, token, 409)
}

func TestAutomaticArtifactFollowupKeepsTheModelSelectedAtObservation(t *testing.T) {
	db, router, _ := projectCWDRouter(t)
	t.Setenv("PMC_SCM_HISTORY", "1h")
	work := request(t, router, "POST", "/work", `{"title":"Check fixture feedback"}`, "", 201)["id"].(string)
	artifact := request(t, router, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/project/repo/-/merge_requests/88"}`, "", 201)["id"].(string)
	request(t, router, "PATCH", "/artifacts/"+artifact, `{"management_mode":"managed","primary_followup_kind":"work","primary_followup_ref":"`+work+`"}`, "", 200)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"review-a","profile":"codex","model":"fixture-a","effort":"low"}],"defaults":{"worker":"review-a"}}`, "", 200)
	setSCMDetail(t, db, artifact, time.Now(), `{"merge":"open","revision":"head","feedback":[{"key":"new","message":"Observed a fixture fact"}]}`)
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"presets":[{"id":"review-b","profile":"codex","model":"fixture-b","effort":"high"}],"defaults":{"worker":"review-b"}}`, "", 200)

	stop := startWorker(t, db)
	defer stop()
	waitFor(t, func() bool {
		list := request(t, router, "GET", "/runs?target="+work, "", "", 200)["items"].([]any)
		if len(list) == 0 || list[0].(map[string]any)["status"] != "running" {
			return false
		}
		run := list[0].(map[string]any)
		model, _ := run["model_selection"].(map[string]any)
		if model["model"] != "fixture-a" || model["source"] != "role_default" {
			t.Fatalf("automatic observation lost its original model selection: %v", run)
		}
		return true
	})
}

func TestNamedModelPurposeIsSnapshottedAtDispatch(t *testing.T) {
	_, router, _ := projectCWDRouter(t)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,
		"presets":[{"id":"first","profile":"codex","model":"fixture-first"},{"id":"second","profile":"dsh","model":"fixture-second"}],
		"roles":[{"id":"copy-desk","preset_id":"first"},{"id":"night-reader","preset_id":"second"}]}`, "", 200)
	run := request(t, router, "POST", "/runs", `{"model_role":"copy-desk","prompt":"Read original"}`, "", 202)
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"roles":[{"id":"copy-desk","preset_id":"second"},{"id":"night-reader","preset_id":"first"}]}`, "", 200)
	next := request(t, router, "POST", "/runs", `{"model_role":"copy-desk","prompt":"Read next"}`, "", 202)
	for _, tc := range []struct{ id, preset string }{{run["id"].(string), "first"}, {next["id"].(string), "second"}} {
		got := request(t, router, "GET", "/runs/"+tc.id, "", "", 200)
		sel := got["model_selection"].(map[string]any)
		if sel["preset_id"] != tc.preset || sel["model_role"] != "copy-desk" || got["role"] != "worker" {
			t.Fatal(got)
		}
	}
	request(t, router, "POST", "/runs", `{"model_role":"missing","model_preset":"first","prompt":"Unknown purpose"}`, "", 400)
	request(t, router, "POST", "/runs", `{"model_role":"copy-desk","profile":"codex","prompt":"Wrong profile"}`, "", 400)
	request(t, router, "POST", "/schedules", `{"model_role":"missing","after":"1h","prompt":"Unknown purpose"}`, "", 400)
	request(t, router, "POST", "/schedules", `{"model_role":"night-reader","profile":"codex","after":"1h","prompt":"Read later"}`, "", 201)
	request(t, router, "PATCH", "/settings/models", `{"revision":2,"roles":[]}`, "", 409)
	request(t, router, "PATCH", "/settings/models", `{"revision":2,"roles":[{"id":"night-reader","preset_id":"second"}]}`, "", 409)
}

func TestUnlockingScheduleRevalidatesItsNamedPurpose(t *testing.T) {
	_, router, _ := projectCWDRouter(t)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"fast","profile":"codex","model":"fixture-fast"}],"roles":[{"id":"night-reader","preset_id":"fast"}]}`, "", 200)
	saved := request(t, router, "POST", "/schedules", `{"model_role":"night-reader","model_locked":true,"after":"1h","prompt":"Read later"}`, "", 201)
	request(t, router, "PATCH", "/settings/models", `{"revision":1,"roles":[]}`, "", 200)
	request(t, router, "PATCH", "/schedules/"+saved["id"].(string), `{"revision":1,"model_locked":false}`, "", 400)
}

func TestNamedPurposeOnLegacySessionKeepsModelUnknown(t *testing.T) {
	db, router, work := priorCodexWork(t)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"fast","profile":"codex","model":"fixture-fast"}],"roles":[{"id":"copy-desk","preset_id":"fast"}]}`, "", 200)
	d := execution.Dispatch{Target: work, Prompt: "Use the original thread"}
	d.ModelRole = "copy-desk"
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	run, err := execution.QueueChatWorkInPriorSession(t.Context(), tx, "named-purpose", d, "", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := request(t, router, "GET", "/runs/"+run.ID, "", "", 200)
	selected, _ := got["model_selection"].(map[string]any)
	if got["session_id"] != "S" || selected["model_role"] != "copy-desk" || selected["source"] != "pinned_session" || selected["model"] != nil {
		t.Fatal(got)
	}
}
