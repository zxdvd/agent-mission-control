package execution_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const pageTestTime = "2026-12-01T13:00:00.000000000Z"

func pagingRouter(t *testing.T) (*sql.DB, http.Handler) {
	t.Helper()
	db, err := platform.Open(":memory:", execution.Migration, execution.ProjectDispatchMigration, execution.ModelPolicyMigration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	router := chi.NewRouter()
	execution.Register(router, db)
	return db, router
}

func fixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func getPage(t *testing.T, router http.Handler, path, token string, status int, destination any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set(execution.Header, token)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("GET %s returned %d, expected %d: %s", path, response.Code, status, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), destination); err != nil {
		t.Fatalf("GET %s returned invalid JSON: %v", path, err)
	}
}

func TestExecutionListsReturnStableNextPagesWhenTimesTie(t *testing.T) {
	db, router := pagingRouter(t)
	for _, suffix := range []string{"_B", "_A"} {
		fixture(t, db, `INSERT INTO runs(id,scope,role,target_kind,target,status,created_at,updated_at)
			VALUES(?,'manager:test','manager','manager','test','queued',?,?)`, "R"+suffix, pageTestTime, pageTestTime)
		fixture(t, db, `INSERT INTO schedules(id,role,timing_kind,timing_spec,timezone,state,created_at,updated_at)
			VALUES(?,'worker','after','10m','UTC','active',?,?)`, "SC"+suffix, pageTestTime, pageTestTime)
		fixture(t, db, `INSERT INTO sessions(id,harness,host,cwd,profile,created_at,updated_at)
			VALUES(?,'codex','workstation','/work','codex',?,?)`, "SE"+suffix, pageTestTime, pageTestTime)
		fixture(t, db, `INSERT INTO events(id,source_key,kind,observed_at) VALUES(?,?,'test_event',?)`, "E"+suffix, "key"+suffix, pageTestTime)
		fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,created_at,updated_at)
			VALUES(?,?,'manager:test','manager','test',?,?)`, "P"+suffix, "E"+suffix, pageTestTime, pageTestTime)
	}

	for _, test := range []struct{ path, idPrefix string }{
		{"/runs?status=queued&target=test", "R"},
		{"/schedules?state=active", "SC"},
		{"/sessions?host=workstation", "SE"},
		{"/events?kind=test_event&target=test&target_kind=manager", "E"},
		{"/pending?state=queued&scope=manager%3Atest", "P"},
	} {
		t.Run(test.idPrefix, func(t *testing.T) {
			var result struct {
				Items      []struct{ ID string }
				NextCursor string `json:"next_cursor"`
			}
			path := test.path + "&limit=1"
			getPage(t, router, path, "", http.StatusOK, &result)
			if len(result.Items) != 1 || result.Items[0].ID != test.idPrefix+"_A" || result.NextCursor == "" {
				t.Fatalf("invalid first page %+v", result)
			}
			cursor := result.NextCursor
			getPage(t, router, path+"&cursor="+url.QueryEscape(cursor), "", http.StatusOK, &result)
			if len(result.Items) != 1 || result.Items[0].ID != test.idPrefix+"_B" || result.NextCursor != "" {
				t.Fatalf("invalid second page %+v", result)
			}
			var problem struct {
				Error struct{ Code, Message string }
			}
			getPage(t, router, path+"&cursor=broken!", "", http.StatusBadRequest, &problem)
			if problem.Error.Code == "" || !strings.Contains(problem.Error.Message, "cursor") {
				t.Fatalf("invalid paging error %+v", problem)
			}
		})
	}
}

func TestMachineContextIncludesEveryCapturedInputAndPagesOnlyLaterInputs(t *testing.T) {
	db, router := pagingRouter(t)
	token := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	fixture(t, db, `INSERT INTO runs(id,scope,role,target_kind,target,status,context_hash,created_at,updated_at)
		VALUES('R_current','manager:test','manager','manager','test','running',?,?,?)`, hash, pageTestTime, pageTestTime)
	fixture(t, db, `INSERT INTO run_contexts(hash,run_id,attempt) VALUES(?,'R_current',0)`, hash)
	for _, item := range []struct{ id, state string }{
		{"P_capturedA", "claimed"}, {"P_capturedB", "claimed"}, {"P_laterA", "queued"}, {"P_laterB", "queued"},
	} {
		fixture(t, db, `INSERT INTO events(id,source_key,kind,payload,observed_at) VALUES(?,?,'test_event','{"count":1}',?)`, "E_"+item.id, item.id, pageTestTime)
		fixture(t, db, `INSERT INTO pending_events(id,event_id,scope,target_kind,target,state,created_at,updated_at)
			VALUES(?,?,'manager:test','manager','test',?,?,?)`, item.id, "E_"+item.id, item.state, pageTestTime, pageTestTime)
		if item.state == "claimed" {
			fixture(t, db, `INSERT INTO run_inputs(run_id,pending_id) VALUES('R_current',?)`, item.id)
		}
	}

	var result struct {
		Inputs      []execution.Pending
		InputCount  int                 `json:"inputs_count"`
		Later       []execution.Pending `json:"later_pending"`
		LaterCount  int                 `json:"later_pending_count"`
		LaterCursor string              `json:"later_pending_next_cursor"`
	}
	getPage(t, router, "/context?limit=1", token, http.StatusOK, &result)
	if len(result.Inputs) != 2 || result.InputCount != 2 || result.Inputs[0].ID != "P_capturedA" ||
		len(result.Later) != 1 || result.Later[0].ID != "P_laterA" || result.LaterCount != 2 || result.LaterCursor == "" {
		t.Fatalf("incomplete first context %+v", result)
	}
	cursor := result.LaterCursor
	getPage(t, router, "/context?limit=1&cursor="+url.QueryEscape(cursor), token, http.StatusOK, &result)
	if len(result.Inputs) != 2 || result.InputCount != 2 || result.Inputs[1].ID != "P_capturedB" ||
		len(result.Later) != 1 || result.Later[0].ID != "P_laterB" || result.LaterCount != 2 || result.LaterCursor != "" {
		t.Fatalf("incomplete second context %+v", result)
	}
}
