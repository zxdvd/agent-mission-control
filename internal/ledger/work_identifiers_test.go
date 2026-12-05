package ledger_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/cli"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/executionchannel"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/mission"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestWorkIdentifiersSurviveEditingAndCheckpoint(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	handler, db := openApp(t, filepath.Join(t.TempDir(), "work.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, "POST", "/work", `{"title":"初始任务 LICODE-144","context_md":"原单 LICODE-158 / AR 7193200848。旧权限待办。参考数字 7123456789","continuation_md":"LICODE-181 等待旧灰度。"}`, 201)
	id := work["id"].(string)
	request(t, app, "PATCH", "/work/"+id, `{"title":"核对独立内部集成服务","context_md":"已确认最新范围","expected_revision":1}`, 200)
	request(t, app, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.test/team/project/-/merge_requests/123","title":"NEARBY-231","work_id":%q}`, id), 201)
	neighbor := request(t, app, "POST", "/work", `{"title":"另一项无关工作","context_md":"LICODE-1589 / AR 7193200849；裸数字 7193200848"}`, 201)

	saveWorkIdentifierCheckpoint(t, db, app, id, "等待生产账号真实任务")
	saved := request(t, app, "GET", "/work/"+id, "", 200)
	if saved["continuation_md"] != "等待生产账号真实任务" || saved["context_md"] != "已确认最新范围" {
		t.Fatalf("historical wording leaked into the current Work: %v", saved)
	}
	for _, route := range []string{"/search?kind=work&q=", "/work?q="} {
		for _, term := range []string{"licode-158", "AR 7193200848", "7193200848", "LICODE-144", "LICODE-181"} {
			rows := request(t, app, "GET", route+url.QueryEscape(term), "", 200)["items"].([]any)
			if len(rows) != 1 || rows[0].(map[string]any)["id"] != id {
				t.Errorf("%s %q found wrong Work records: %v", route, term, rows)
			}
		}
		for _, term := range []string{"LICODE-15", "7123456789", "NEARBY-231", "旧权限待办", "等待旧灰度"} {
			if rows := request(t, app, "GET", route+url.QueryEscape(term), "", 200)["items"].([]any); len(rows) != 0 {
				t.Errorf("%s %q should not be a historical identifier: %v", route, term, rows)
			}
		}
		for _, row := range request(t, app, "GET", route+"719320084", "", 200)["items"].([]any) {
			if row.(map[string]any)["id"] == id {
				t.Errorf("%s found the historical AR using an incomplete number", route)
			}
		}
		rows := request(t, app, "GET", route+"LICODE-1589", "", 200)["items"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != neighbor["id"] {
			t.Errorf("%s did not preserve the genuinely recorded nearby number: %v", route, rows)
		}
	}

	t.Setenv("PMC_EXECUTION_CONTEXT", "")
	api := chi.NewRouter()
	api.Mount("/api/v1", app)
	server := httptest.NewServer(api)
	defer server.Close()
	for _, command := range [][]string{
		{"search", "--kind", "work", "--q", "LICODE-158"},
		{"work", "list", "--q", "7193200848"},
	} {
		var output, errors bytes.Buffer
		args := append(command, "--json", "--server", server.URL)
		if code := cli.Run(t.Context(), args, strings.NewReader(""), &output, &errors); code != 0 {
			t.Fatalf("CLI %v returned %d: %s %s", command, code, output.String(), errors.String())
		}
		var page struct{ Items []struct{ ID string } }
		if err := json.Unmarshal(output.Bytes(), &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != id {
			t.Fatalf("CLI %v returned wrong Work: %s, error=%v", command, output.String(), err)
		}
	}
}

func saveWorkIdentifierCheckpoint(t *testing.T, db *sql.DB, app http.Handler, work, next string) {
	t.Helper()
	_, token := startWorkCheckpointRun(t, db, app, work)
	checkpoint := fmt.Sprintf(`{"summary":"现场验证已完成","next":%q}`, next)
	req := httptest.NewRequest("POST", "/checkpoint", strings.NewReader(checkpoint))
	req.Header.Set(execution.Header, token)
	result := httptest.NewRecorder()
	app.ServeHTTP(result, req)
	if result.Code != 200 {
		t.Fatalf("checkpoint failed: %d %s", result.Code, result.Body)
	}
}

func startWorkCheckpointRun(t *testing.T, db *sql.DB, app http.Handler, work string) (run, token string) {
	t.Helper()
	run = request(t, app, "POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"核对当前接续"}`, work), 202)["id"].(string)
	token = executionchannel.ContextHash(run)
	hash := executionchannel.ContextHash(token)
	if _, err := db.ExecContext(t.Context(), "UPDATE runs SET status='running',attempt=1,context_hash=? WHERE id=?", hash, run); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,?,1)", hash, run); err != nil {
		t.Fatal(err)
	}
	return run, token
}

func TestWorkIdentifierUpgradeKeepsOnlyRecordedReferences(t *testing.T) {
	t.Setenv("PMC_RUNTIME_DISABLED", "1")
	path := filepath.Join(t.TempDir(), "older-work.db")
	db, err := platform.Open(path, ledger.Migration, mission.Migration, execution.Migration,
		mission.ProjectDefaultCWDMigration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := chi.NewRouter()
	ledger.Register(old, db)
	mission.Register(old, db)
	execution.Register(old, db)
	work := request(t, old, "POST", "/work", `{"title":"同名任务","context_md":"OLD-100 旧访问权限待确认","health_reason":"HEALTH-101 需要进一步验证"}`, 201)
	id := work["id"].(string)
	sameTitle := request(t, old, "POST", "/work", `{"title":"同名任务"}`, 201)["id"].(string)
	if _, err := db.ExecContext(t.Context(), "UPDATE work_items SET id='IMPORTED-101' WHERE id=?", sameTitle); err != nil {
		t.Fatal(err)
	}
	saveWorkIdentifierCheckpoint(t, db, old, id, "外部原单 SAVED-102，AR 7293200848。等待旧账号验证。")
	request(t, old, "PATCH", "/work/"+id, `{"context_md":"当前原单 CURRENT-103","continuation_md":"本轮已经重新确认接续"}`, 200)
	request(t, old, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"fact","summary":"补记外部单 UPDATE-104"}`, id), 201)
	artifact := request(t, old, "POST", "/artifacts", `{"uri":"https://gitlab.example.test/team/project/-/merge_requests/12","title":"ARTIFACT-105"}`, 201)["id"].(string)
	request(t, old, "POST", "/work/"+id+"/artifacts/"+artifact, `{"relation":"related","note":"登记引用 NOTE-106"}`, 200)
	for _, fixture := range []struct {
		run, kind, target, ref string
		receipt                bool
	}{
		{"R_foreign_kind", "artifact", artifact, "CROSSTYPE-108", true},
		{"R_wrong_target", "work", "IMPORTED-101", "WRONGTARGET-109", true},
		{"R_no_receipt", "work", id, "UNRECORDED-110", false},
	} {
		data, err := json.Marshal(map[string]string{"summary": "Saved execution result", "next": fixture.ref})
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ExecContext(t.Context(), `INSERT INTO runs(id,target_kind,target,scope,role,status,checkpoint,created_at,updated_at)
			VALUES(?,?,?,?,'worker','finished',?,'2026-12-02','2026-12-02')`, fixture.run, fixture.kind, fixture.target, "work:"+id, string(data))
		if err != nil {
			t.Fatal(err)
		}
		if fixture.receipt {
			if _, err := db.ExecContext(t.Context(), `INSERT INTO activity(kind,object_id,summary,created_at)
				VALUES('run.checkpoint',?,'Saved execution result','2026-12-02')`, fixture.run); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	workspace, upgraded := openApp(t, path)
	defer upgraded.Close()
	app := chi.NewRouter()
	platform.Register(app, upgraded)
	app.Mount("/", workspace)
	saved := request(t, app, "GET", "/work/"+id, "", 200)
	if saved["continuation_md"] != "本轮已经重新确认接续" {
		t.Fatalf("upgrade changed the current handoff: %v", saved)
	}
	for _, route := range []string{"/search?kind=work&q=", "/work?q="} {
		for _, term := range []string{"SAVED-102", "AR 7293200848", "7293200848", "CURRENT-103", "HEALTH-101", "UPDATE-104", "NOTE-106"} {
			rows := request(t, app, "GET", route+url.QueryEscape(term), "", 200)["items"].([]any)
			if len(rows) != 1 || rows[0].(map[string]any)["id"] != id {
				t.Errorf("%s %q should find only the Work retaining the recorded reference: %v", route, term, rows)
			}
		}
		rows := request(t, app, "GET", route+"imported-101", "", 200)["items"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != "IMPORTED-101" {
			t.Errorf("%s exact lookup no longer finds a legacy primary key: %v", route, rows)
		}
		for _, term := range []string{"OLD-100", "ARTIFACT-105", "CROSSTYPE-108", "WRONGTARGET-109", "UNRECORDED-110", "等待旧账号验证"} {
			if rows := request(t, app, "GET", route+url.QueryEscape(term), "", 200)["items"].([]any); len(rows) != 0 {
				t.Errorf("%s should not infer %q from lost or unrelated data: %v", route, term, rows)
			}
		}
	}
}
