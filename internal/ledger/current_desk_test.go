package ledger_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/cli"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestCurrentDeskOrdersAllRecordsBeforePagingAndOnlyExplicitlyStartsOriginalWork(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desk.db")
	handler, db := openApp(t, path)
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	create := func(title string) string {
		return request(t, app, "POST", "/work", fmt.Sprintf(`{"title":%q}`, title), 201)["id"].(string)
	}
	patch := func(id, body string) { request(t, app, "PATCH", "/work/"+id, body, 200) }
	var scheduled []string
	for i := 0; i < 13; i++ {
		id := create(fmt.Sprintf("arranged %02d", i))
		request(t, app, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"after":"24h","prompt":"check result"}`, id), 201)
		scheduled = append(scheduled, id)
	}
	// Equal timestamps must use a deterministic tie-breaker across page boundaries.
	if _, err := db.Exec("UPDATE work_items SET created_at='2025-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	slices.Sort(scheduled)
	running := create("human started")
	patch(running, `{"start_work":true,"expected_revision":1}`)
	worker := create("active execution")
	if _, err := db.Exec(`INSERT INTO runs (id,target_kind,target,scope,role,status,created_at,updated_at)
 VALUES('R_test','work',?,'work:'||?,'worker','running','2025-02-01','2025-02-01')`, worker, worker); err != nil {
		t.Fatal(err)
	}
	decide := create("needs decision")
	request(t, app, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"Proceed?"}`, decide), 201)
	request(t, app, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"after":"48h","prompt":"later"}`, decide), 201)
	read := func() ([]string, string) {
		var ids []string
		var version string
		for offset := 0; ; {
			page := request(t, app, "GET", fmt.Sprintf("/overview/desk?state=current&offset=%d&limit=4", offset), "", 200)
			v := page["order_version"].(string)
			if version != "" && v != version {
				t.Fatal("order drift without a write")
			}
			version = v
			for _, item := range page["items"].([]any) {
				ids = append(ids, item.(map[string]any)["id"].(string))
			}
			if next, ok := page["next_offset"]; ok {
				offset = int(next.(float64))
			} else {
				break
			}
		}
		return ids, version
	}
	slices.Reverse(scheduled)
	want := append([]string{decide, worker, running}, scheduled...)
	ids, version := read()
	if !slices.Equal(ids, want) {
		t.Fatalf("order across pages %v, want %v", ids, want)
	}
	var old string
	for i := 0; i < 10; i++ {
		old = create(fmt.Sprintf("ordinary %d", i))
		patch(old, `{"context_md":"refreshed import","continuation_md":"historical notes"}`)
	}
	artifact := request(t, app, "POST", "/artifacts", `{"title":"imported evidence","uri":"https://example.invalid/note"}`, 201)["id"].(string)
	request(t, app, "POST", "/work/"+old+"/artifacts/"+artifact, `{"relation":"reference"}`, 200)
	saved := request(t, app, "GET", "/overview/desk", "", 200)["saved"].([]any)
	if len(saved) != 3 || saved[0].(map[string]any)["id"] != old {
		t.Fatalf("recent saved cards before pagination: %v", saved)
	}
	patch(scheduled[2], `{"context_md":"updated by sync"}`)
	if ids, v := read(); !slices.Equal(ids, want) || v != version {
		t.Fatalf("ordinary edits promoted work: %v", ids)
	}
	patch(old, `{"start_work":true}`)
	patch(old, `{"start_work":true}`)
	want = slices.Insert(want, 1, old)
	if ids, _ := read(); !slices.Equal(ids, want) {
		t.Fatalf("explicit start did not join running on original ID: %v", ids)
	}
	var starts, runs int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM activity WHERE object_id=? AND kind='work.started'),(SELECT count(*) FROM runs WHERE target=?)`, old, old).Scan(&starts, &runs); err != nil || starts != 1 || runs != 0 {
		t.Fatalf("start facts %d, runs %d, err %v", starts, runs, err)
	}
	patch(old, `{"status":"paused"}`)
	patch(old, `{"status":"open"}`)
	if ids, _ := read(); slices.Contains(ids, old) {
		t.Fatal("old manual start survived a pause")
	}
}

func TestDeskSeparatesExecutionReconciliationFromHumanDecisions(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "desk.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	const background = "旧记录：上一次测量的延迟基线为 200ms。"
	work := request(t, app, "POST", "/work", fmt.Sprintf(`{"title":"内部执行核对","continuation_md":%q}`, background), 201)["id"].(string)
	if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,status,needs_review,manual_hold,created_at,updated_at)
		VALUES('R_review','work',?,'work:'||?,'worker','failed',1,0,'2025-02-01','2025-02-01')`, work, work); err != nil {
		t.Fatal(err)
	}
	decision := request(t, app, "POST", "/work", `{"title":"等待决定"}`, 201)["id"].(string)
	const question = "是否批准采用第二批样本？"
	request(t, app, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":%q}`, decision, question), 201)

	current := request(t, app, "GET", "/overview/desk?state=current", "", 200)["items"].([]any)
	if len(current) != 1 {
		t.Errorf("want only the Work with an open decision in current, got %v", current)
	} else if row := current[0].(map[string]any); row["id"] != decision || row["band"] != "human" || row["reason"] != "attention" || row["attention_question"] != question {
		t.Errorf("missing the explicit human action: %v", row)
	}
	review := request(t, app, "GET", "/overview/desk?state=reconcile", "", 200)
	if items := review["items"].([]any); len(items) != 1 {
		t.Errorf("expected the technical Work in reconcile: %v", items)
	} else if row := items[0].(map[string]any); row["id"] != work || row["state"] != "reconcile" || row["reason"] != "reconcile" || row["band"] != nil || row["continuation"] != background || row["attention_question"] != nil {
		t.Errorf("technical Work lost its state or gained a human action: %v", row)
	}
	if count := review["operations"].(map[string]any)["reconcile"]; count != float64(1) {
		t.Errorf("execution review count = %v, want 1", count)
	}
	runs := request(t, app, "GET", "/runs?reconcile=true", "", 200)["items"].([]any)
	if len(runs) != 1 || runs[0].(map[string]any)["id"] != "R_review" {
		t.Errorf("failed run missing from execution diagnostics: %v", runs)
	}
}

func TestDeskKeepsForeignRunRecordsOutOfCurrentExecution(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "external.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	for _, state := range []string{"running", "finished"} {
		w := request(t, app, "POST", "/work", fmt.Sprintf(`{"title":"%s","continuation_md":"Compare the sample"}`, state), 201)["id"].(string)
		_, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,status,execution_host,created_at,updated_at)
		VALUES(?,'work',?,'work:'||?,'worker',?,'other-fixture-host','2025-02-01','2025-02-01')`, "R_"+state, w, w, state)
		if err != nil {
			t.Fatal(err)
		}
	}
	page := request(t, app, "GET", "/overview/desk", "", 200)
	rows := page["saved"].([]any)
	if len(rows) != 2 || page["counts"].(map[string]any)["running"] != float64(0) {
		t.Fatal(page)
	}
	for _, raw := range rows {
		row := raw.(map[string]any)
		if row["last_run"] != row["title"] || row["foreign_run"] != true || row["state"] != "other" {
			t.Fatal(row)
		}
	}
}

func TestDeskUsesWorkReceiptsForUnarrangedCards(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "desk.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	root := chi.NewRouter()
	root.Mount("/api/v1", app)
	server := httptest.NewServer(root)
	defer server.Close()
	desk := func(state string) map[string]any {
		t.Helper()
		var out, errors bytes.Buffer
		if exit := cli.Run(t.Context(), []string{"--server", server.URL, "--json", "overview", "desk", "--state", state}, nil, &out, &errors); exit != 0 {
			t.Fatalf("overview desk: %s %s", out.String(), errors.String())
		}
		var page map[string]any
		if err := json.Unmarshal(out.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	receipt := func(title string, explicit bool) string {
		t.Helper()
		w := request(t, app, "POST", "/work", fmt.Sprintf(`{"title":%q}`, title), 201)["id"].(string)
		run := "R_" + w
		at := time.Now().UTC().Format(time.RFC3339Nano)
		checkpoint := `{"summary":"核对结束，无需后续"}`
		if explicit {
			checkpoint = `{"summary":"核对结束，无需后续","work_followup":"none"}`
		}
		if _, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,status,checkpoint,created_at,updated_at)
			VALUES(?,'work',?,'work:'||?,'worker','codex','finished',?,?,?)`, run, w, w, checkpoint, at, at); err != nil {
			t.Fatal(err)
		}
		request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"result","run_id":%q,"actor":%q,"summary":"核对结束，无需后续"}`, w, run, run), 201)
		if _, err := db.Exec(`INSERT INTO activity(kind,object_id,actor,summary,created_at)
			VALUES('run.checkpoint',?,?,'核对结束',?)`, run, run, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		return w
	}
	var delivered []string
	for _, title := range []string{"三平台差异只读核对", "候选版本校验", "目录复验"} {
		delivered = append(delivered, receipt(title, true))
	}
	legacy := receipt("三平台差异只读核对", false)
	check := func(state string, want ...string) {
		t.Helper()
		page := desk(state)
		var got []string
		for _, raw := range page["items"].([]any) {
			row := raw.(map[string]any)
			if state == "no_followup" && (row["reason"] != state || row["last_run"] != "finished") {
				t.Fatalf("unexpected Work receipt in Desk: %v", row)
			}
			got = append(got, row["id"].(string))
		}
		slices.Sort(got)
		want = slices.Clone(want)
		slices.Sort(want)
		if !slices.Equal(got, want) || page["counts"].(map[string]any)[state] != float64(len(want)) {
			t.Fatalf("%s: got %v, want %v (counts %v)", state, got, want, page["counts"])
		}
	}
	check("other", legacy)
	check("no_followup", delivered...)
	check("all", legacy, delivered[0], delivered[1], delivered[2])
	request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"decision","summary":"另核对一批样本"}`, delivered[0]), 201)
	request(t, app, "PATCH", "/work/"+delivered[1], `{"continuation_md":"核对第二个环境"}`, 200)
	request(t, app, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"是否采用这批样本？"}`, delivered[2]), 201)
	check("other", legacy, delivered[0], delivered[1])
	check("waiting", delivered[2])
	check("no_followup")
}

func TestExecutionMilestoneRemainsSeparateFromNotesAndDecisions(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "reports.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	id := request(t, app, "POST", "/work", `{"title":"Inspect sample"}`, 201)["id"].(string)
	update := func(kind, actor, summary string, status int) {
		t.Helper()
		request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":%q,"actor":%q,"summary":%q}`, id, kind, actor, summary), status)
	}
	read := func() map[string]any {
		return request(t, app, "GET", "/work/"+id, "", 200)["progress"].(map[string]any)
	}
	update("progress", "manager", "Review may be needed", 201)
	if read()["execution_report"] != nil {
		t.Fatal("note asserted execution state")
	}
	update("execution_started", "", "Starting", 400)
	update("execution_started", "Codex", "Opened the sample", 201)
	update("execution_waiting", "Codex", "Sample checked. Next: await peer review.", 201)
	update("progress", "manager", "Recorded a separate note", 201)
	progress := read()
	report := progress["execution_report"].(map[string]any)
	if report["kind"] != "execution_waiting" || report["actor"] != "Codex" || report["summary"] != "Sample checked. Next: await peer review." || report["recorded_at"] == "" || progress["next_owner"] == "human" {
		t.Fatal(progress)
	}
	desk := request(t, app, "GET", "/overview/desk?state=current", "", 200)
	row := desk["items"].([]any)[0].(map[string]any)
	if row["execution_report"].(map[string]any)["id"] != report["id"] || row["band"] != "reported" || desk["attention_count"] != float64(0) {
		t.Fatal(desk)
	}
	request(t, app, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"Which sample may be shared?"}`, id), 201)
	if p := read(); p["next_owner"] != "human" {
		t.Fatal(p)
	}
	update("execution_delivered", "Codex", "Delivered this sample only", 201)
	w := request(t, app, "GET", "/work/"+id, "", 200)
	if w["status"] != "open" || w["manual_started_at"] != nil && w["manual_started_at"] != "" {
		t.Fatal(w)
	}
	var runs int
	if err := db.QueryRow("SELECT count(*) FROM runs").Scan(&runs); err != nil || runs != 0 {
		t.Fatal(runs, err)
	}
}
