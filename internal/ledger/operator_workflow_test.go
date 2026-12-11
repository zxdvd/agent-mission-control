package ledger_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestPersonalReviewUsesCurrentHeadAndRequiredExternalGates(t *testing.T) {
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GERRIT_USER", "alice")
	app, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	mr := createMR(t, app, 71, "")
	cr := request(t, app, "POST", "/artifacts", `{"uri":"https://gerrit.example.org/c/perf/+/1851644"}`, 201)["id"].(string)
	record := func(id, provider, head, fields string) {
		t.Helper()
		value := fmt.Sprintf(`{"provider":%q,"merge":"open","mergeability":"blocked","revision":%q,"review_assignment":"assigned","review_assignment_account":"alice",%s}`, provider, head, fields)
		observe(t, db, id, ledger.Observation{Snapshot: json.RawMessage(value)})
	}
	record(mr, "gitlab", "one", `"review":"approved","approvals":{"approved_by":[{"user":{"username":"ALICE"}}]}`)
	record(cr, "gerrit", "two", `"patchset":2,"review":"approved","external_labels":{"Code-Review":[{"by":{"username":"alice"},"value":"2"}]},"submit_records":[{"status":"NOT_READY","labels":[{"label":"Code-Review","status":"OK"},{"label":"Verified","status":"NEED"}]}]`)
	for _, id := range []string{cr, mr} {
		if got := delivery(t, app, id, "production")["personal_review"]; got != "reviewed" {
			t.Fatalf("%s personal vote = %v", id, got)
		}
	}
	if rows := request(t, app, "GET", "/delivery?audience=review", "", 200)["items"].([]any); len(rows) != 0 {
		t.Fatal(rows)
	}
	requireSteps := func(want ...string) {
		t.Helper()
		raw := delivery(t, app, cr, "production")["review_steps"].([]any)
		var got []string
		for _, s := range raw {
			got = append(got, s.(string))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("steps %v want %v", got, want)
		}
	}
	requireSteps("waiting_checks", "merge_conflict_unknown")
	done := request(t, app, "GET", "/delivery?audience=review&personal_review=reviewed", "", 200)["items"].([]any)
	if len(done) != 2 {
		t.Fatalf("reviewed filter = %v", done)
	}
	record(cr, "gerrit", "three", `"review":"feedback","external_labels":{"Code-Review":{"all":[]}},"feedback":[{"kind":"message","body":"automated checks finished"}],"submit_requirements":[{"name":"Code-Review","status":"UNSATISFIED"},{"name":"Verified","status":"UNSATISFIED"}]`)
	if got := delivery(t, app, cr, "production")["personal_review"]; got != "re_review" {
		t.Fatal(got)
	}
	request(t, app, "POST", "/verifications", fmt.Sprintf(`{"target":%q,"kind":"independent_review","independence":"verified","verdict":"passed","summary":"独立验证通过","subject":{"revision":"three","scope":"full_diff"}}`, cr), 201)
	if got := delivery(t, app, cr, "production")["verification"]; got != "passed" {
		t.Fatal(got)
	}
	requireSteps("waiting_review", "waiting_checks", "merge_conflict_unknown")
	record(mr, "gitlab", "two", `"review":"pending","approvals":{"approved_by":[{"user":{"username":"someone_else"}}]}`)
	items := request(t, app, "GET", "/delivery?audience=review", "", 200)["items"].([]any)
	if len(items) != 2 {
		t.Fatal(items)
	}
	observe(t, db, cr, ledger.Observation{Snapshot: json.RawMessage(`{"provider":"gerrit","merge":"open","revision":"three","mergeability":"eligible","ci":{"status":"running","revision":"three"}}`)})
	requireSteps("ready")
}

func TestWorkCardUsesLinkedEvidenceAndFindsImportedIdentifiers(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, "POST", "/work", `{"title":"独立内部集成服务","context_md":"LICODE-158 / AR 7193200848","continuation_md":"待确认权限，尚未开工"}`, 201)["id"].(string)
	artifact := createMR(t, app, 1, work)
	question := request(t, app, "POST", "/attentions", fmt.Sprintf(`{"target_type":"work","target_id":%q,"question":"Artifact 权限？"}`, work), 201)["id"].(string)
	request(t, app, "PATCH", "/attentions/"+question, `{"expected_revision":1,"state":"resolved","answer":"public，继续"}`, 200)
	request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"fact","summary":"Pack 已发布，AR 进入需求开发"}`, work), 201)
	request(t, app, "POST", "/verifications", fmt.Sprintf(`{"kind":"deployment","source_work":%q,"target_refs":[%q],"environment":"canary","summary":"灰度已就绪","evidence_refs":["https://example.org/release/1"],"verdict":"confirmed","details":{"next_owner":"human","next_action":"团队账号完成登录回跳和真实任务"}}`, work, artifact), 201)
	progress := request(t, app, "GET", "/work/"+work, "", 200)["progress"].(map[string]any)
	facts := fmt.Sprint(progress["latest"])
	if len(progress["stages"].([]any)) != 1 || !strings.Contains(fmt.Sprint(progress["stages"]), "canary") || !strings.Contains(facts, "public") || !strings.Contains(facts, "Pack 已发布") || strings.Contains(facts, "kind:run") || progress["attention_id"] != nil || progress["next_action"] != "团队账号完成登录回跳和真实任务" {
		t.Fatal(progress)
	}
	for _, term := range []string{"7193200848", "licode-158"} {
		rows := request(t, app, "GET", "/search?q="+term, "", 200)["items"].([]any)
		if len(rows) == 0 || rows[0].(map[string]any)["id"] != work {
			t.Fatal(term, rows)
		}
	}
	mission := request(t, app, "POST", "/missions", `{"kind":"project","title":"LiCode"}`, 201)["id"].(string)
	request(t, app, "PATCH", "/work/"+work, fmt.Sprintf(`{"mission_id":%q}`, mission), 200)
	for i := 2; i < 19; i++ {
		request(t, app, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.org/licode/-/merge_requests/%d","title":"LiCode MR"}`, i), 201)
	}
	page := request(t, app, "GET", "/search?q=LiCode&limit=12", "", 200)
	rows := page["items"].([]any)
	if len(rows) != 12 || rows[0].(map[string]any)["id"] != mission || rows[1].(map[string]any)["id"] != work {
		t.Fatal(rows)
	}
	next := request(t, app, "GET", "/search?q=LiCode&limit=12&cursor="+url.QueryEscape(page["next_cursor"].(string)), "", 200)
	if len(next["items"].([]any)) != 7 {
		t.Fatal(next)
	}
}

func TestReadOnlyMergeReceiptPreservesWorkHandoffs(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, "POST", "/work", `{"title":"Check release","continuation_md":"Wait for the MR to merge"}`, 201)["id"].(string)
	artifact := createMR(t, app, 3, work)
	now := time.Now().UTC()
	recordRun := func(id, profile, summary string, at time.Time) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO runs(id,target_kind,target,scope,role,profile,status,checkpoint,created_at,updated_at)
			VALUES(?,'work',?,'work:'||?,'worker',?,'finished',json_object('summary',?,'next','Wait for the MR to merge'),?,?)`,
			id, work, work, profile, summary, at.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
		if err != nil {
			t.Fatal(err)
		}
	}
	recordRun("R_native", "codex", "Prepared the release", now.Add(-2*time.Minute))
	stage := request(t, app, "POST", "/verifications", fmt.Sprintf(`{"kind":"deployment","source_work":%q,"target_refs":[%q],"environment":"canary","observed_at":%q,"summary":"Canary ready","evidence_refs":["https://example.org/release"],"verdict":"confirmed","details":{"next_owner":"human","next_action":"Test the canary"}}`, work, artifact, now.Add(-time.Minute).Format(time.RFC3339Nano)), 201)
	recordRun("R_merge", platform.MergeCheckProfile, "Confirmed the MR merge", now)

	progress := request(t, app, "GET", "/work/"+work, "", 200)["progress"].(map[string]any)
	if progress["next_owner"] != "human" || progress["next_action"] != "Test the canary" || progress["next_evidence_id"] != stage["id"] {
		t.Fatalf("read-only receipt displaced deployment handoff: %v", progress)
	}
	facts := progress["latest"].([]any)
	if len(facts) != 2 {
		t.Fatalf("want system and native checkpoints: %v", facts)
	}
	receipt, handoff := facts[0].(map[string]any), facts[1].(map[string]any)
	if receipt["id"] != "R_merge" || receipt["kind"] != "run" || receipt["source"] != platform.MergeCheckProfile || receipt["next"] != nil ||
		handoff["id"] != "R_native" || handoff["source"] != nil || handoff["next"] != "Wait for the MR to merge" {
		t.Fatalf("wrong checkpoint source or instructions: %v", facts)
	}
	desk := request(t, app, "GET", "/overview/desk", "", 200)
	resume := desk["resume"].([]any)[0].(map[string]any)
	evidence := resume["evidence"].(map[string]any)
	if resume["id"] != work || evidence["kind"] != "run" || evidence["id"] != "R_merge" || evidence["fact"] != platform.MergeCheckProfile {
		t.Fatalf("desk did not identify the read-only receipt: %v", resume)
	}
}

func TestHistoricalCompletionSurvivesSCMBurst(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	work := request(t, app, "POST", "/work", `{"title":"LICODE-149 清理"}`, 201)["id"].(string)
	request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"result","summary":"已清理过期记录"}`, work), 201)
	request(t, app, "PATCH", "/work/"+work, `{"status":"done"}`, 200)
	// Exercise the format already stored on older installations.
	if _, err := db.Exec("UPDATE activity SET kind='work.updated' WHERE kind='work.completed'"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 72; i++ {
		if _, err := db.Exec("INSERT INTO activity(kind,object_id,summary,created_at) VALUES('artifact.feedback','A_scm','external note',datetime('now'))"); err != nil {
			t.Fatal(err)
		}
	}
	hits := request(t, app, "GET", "/highlights", "", 200)["items"].([]any)
	if len(hits) != 2 || hits[0].(map[string]any)["target_id"] != work || hits[0].(map[string]any)["completion_note"] != "已清理过期记录" {
		t.Fatal(hits)
	}
	feed := request(t, app, "GET", "/activity?category=feed&order=desc&limit=3", "", 200)["items"].([]any)
	if len(feed) != 3 || feed[0].(map[string]any)["kind"] != "scm.digest" || !strings.Contains(fmt.Sprint(feed[0]), "72") || !strings.Contains(fmt.Sprint(feed[1]), work) {
		t.Fatal(feed)
	}
	if rows := request(t, app, "GET", "/activity?category=external&limit=100", "", 200)["items"].([]any); len(rows) != 72 {
		t.Fatal(len(rows))
	}
}

func TestGitLabMRSearchFindsOnlyExactIIDsAcrossRepositories(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)
	var matches []string
	const host = "https://gitlab.example.test"
	for index, change := range []struct{ repo, iid, title string }{
		{"alpha", "645", "First release"}, {"beta", "645", "Second release"},
		{"alpha", "1645", "Follow-up to !645"}, {"beta", "6450", "Another change"},
	} {
		uri := host + "/" + change.repo + "/-/merge_requests/" + change.iid
		id := request(t, app, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"title":%q}`, uri, change.title), 201)["id"].(string)
		if index < 2 {
			matches = append(matches, id)
			key := fmt.Sprintf("gitlab:%s/%d!%s", host, index+1, change.iid)
			observe(t, db, id, ledger.Observation{CanonicalKey: key, ObservedAt: "2020-01-01T01:00:00Z",
				Snapshot: json.RawMessage(`{"iid":645,"merge":"merged"}`)})
		}
	}
	request(t, app, "POST", "/artifacts", `{"uri":"https://gerrit.example.test/c/team/+/645","title":"Comment on !645"}`, 201)
	request(t, app, "POST", "/work", `{"title":"Review !645 follow-up"}`, 201)
	for _, path := range []string{"/search", "/artifacts"} {
		t.Run(path, func(t *testing.T) {
			result := request(t, app, "GET", path+"?q=%21645&limit=1", "", 200)
			var ids []string
			for page := 0; ; page++ {
				rows := result["items"].([]any)
				if len(rows) != 1 || page > 1 {
					t.Fatalf("unexpected exact-IID page %d: %v", page, result)
				}
				row := rows[0].(map[string]any)
				ids = append(ids, row["id"].(string))
				if path == "/artifacts" && row["delivery"].(map[string]any)["merge"] != "merged" {
					t.Fatal(row)
				}
				next, _ := result["next_cursor"].(string)
				if next == "" {
					break
				}
				result = request(t, app, "GET", path+"?q=%21645&limit=1&cursor="+url.QueryEscape(next), "", 200)
			}
			slices.Sort(ids)
			want := slices.Clone(matches)
			slices.Sort(want)
			if !slices.Equal(ids, want) {
				t.Fatalf("got %v want %v", ids, want)
			}
			uri := host + "/alpha/-/merge_requests/645"
			byURL := request(t, app, "GET", path+"?q="+url.QueryEscape(uri), "", 200)["items"].([]any)
			if len(byURL) != 1 || byURL[0].(map[string]any)["id"] != matches[0] {
				t.Fatal(byURL)
			}
			if partial := request(t, app, "GET", path+"?q=645", "", 200)["items"].([]any); len(partial) < 4 {
				t.Fatal("ordinary numeric search changed", partial)
			}
		})
	}
	for _, path := range []string{"/search?q=%21645&kind=work", "/artifacts?q=%21645&platform=gerrit", "/delivery?q=%21645"} {
		if rows := request(t, app, "GET", path, "", 200)["items"].([]any); len(rows) != 0 {
			t.Fatal(path, rows)
		}
	}
}

func TestResultListReportsArtifactMergeWithoutClaimingDeployment(t *testing.T) {
	handler, db := openApp(t, filepath.Join(t.TempDir(), "pmc.db"))
	defer db.Close()
	app := chi.NewRouter()
	platform.Register(app, db)
	app.Mount("/", handler)

	artifact := request(t, app, "POST", "/artifacts", `{"title":"Sample export","uri":"https://gitlab.example.org/examples/export/-/merge_requests/9"}`, 201)["id"].(string)
	observe(t, db, artifact, ledger.Observation{ObservedAt: "2025-02-02T10:00:00Z", Snapshot: json.RawMessage(`{"provider":"gitlab","merge":"merged"}`)})
	request(t, app, "POST", "/updates", fmt.Sprintf(`{"target_type":"artifact","target_id":%q,"kind":"result","summary":"Export fix delivered"}`, artifact), 201)
	rows := request(t, app, "GET", "/activity?category=results&view=result_summary&target="+artifact, "", 200)["items"].([]any)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	facts := rows[0].(map[string]any)["result"].(map[string]any)
	if facts["title"] != "Sample export" || facts["merge"] != "merged" || facts["merge_source"] != "detail" ||
		facts["merge_at"] == nil || facts["verdict"] != nil {
		t.Fatal(facts)
	}
}
