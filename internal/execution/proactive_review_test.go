package execution_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/mission"
)

type mergeSuggestionFixture struct {
	db                                            *sql.DB
	router                                        http.Handler
	work, other, artifact, schedule, uri, handoff string
	merged                                        time.Time
}

func openReviewDB(t *testing.T, path string) (*sql.DB, http.Handler) {
	t.Helper()
	db, r := openGitLabWaitFixture(t, path)
	mission.Register(r.(chi.Router), db)
	return db, r
}
func seedReviewWork(t *testing.T, path string) mergeSuggestionFixture {
	t.Helper()
	db, r := openReviewDB(t, path)
	post := func(route, body string) string { return request(t, r, "POST", route, body, "", 201)["id"].(string) }
	f := mergeSuggestionFixture{db: db, router: r, uri: "https://gitlab.example.invalid/team/demo/-/merge_requests/71", handoff: "等本次交付，恢复原卡核对。"}
	f.work = post("/work", fmt.Sprintf(`{"title":"同名验收","continuation_md":%q}`, f.handoff))
	f.other = post("/work", `{"title":"同名验收","continuation_md":"合入后验证"}`)
	f.artifact = post("/artifacts", fmt.Sprintf(`{"work_id":%q,"relation":"produces","title":"合成 MR","uri":%q}`, f.work, f.uri))
	request(t, r, "POST", "/work/"+f.other+"/artifacts/"+f.artifact, `{"relation":"reference"}`, "", 200)
	setSCMDetail(t, db, f.artifact, time.Now().Add(-time.Minute), `{"provider":"gitlab","merge":"open"}`)
	return f
}

func (f *mergeSuggestionFixture) wait(t *testing.T) {
	t.Helper()
	f.schedule = request(t, f.router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gitlab_merged":%q}`, f.work, f.artifact), "", 201)["id"].(string)
}
func (f *mergeSuggestionFixture) merge(t *testing.T) {
	t.Helper()
	f.merged = time.Now().UTC()
	setSCMDetail(t, f.db, f.artifact, f.merged, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, f.merged.Format(time.RFC3339Nano)))
}
func (f mergeSuggestionFixture) suggestions(t *testing.T) []any {
	t.Helper()
	return request(t, f.router, "GET", "/overview/proactive-review", "", "", 200)["items"].([]any)
}

func TestProactiveReviewOneFactAcrossReadsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review.db")
	f := seedReviewWork(t, path)
	f.wait(t)
	if got := f.suggestions(t); len(got) != 0 {
		t.Fatalf("open MR: %v", got)
	}
	f.merge(t)
	// A read must not dispatch the queued built-in receipt, change the Work, or mark the hint seen.
	snapshot := func() []any {
		t.Helper()
		var workCount, runs, activities, events, inputs int
		var state, continuation string
		var revision int
		err := f.db.QueryRow(`SELECT status,continuation_md,revision,(SELECT count(*) FROM work_items),(SELECT count(*) FROM runs),
   (SELECT count(*) FROM activity),(SELECT count(*) FROM events),(SELECT count(*) FROM pending_events) FROM work_items WHERE id=?`, f.work).
			Scan(&state, &continuation, &revision, &workCount, &runs, &activities, &events, &inputs)
		if err != nil || runs != 0 || continuation != f.handoff || state != "open" || workCount != 2 {
			t.Fatalf("control: %v %s %s %d %d", err, state, continuation, workCount, runs)
		}
		return []any{state, continuation, revision, workCount, runs, activities, events, inputs}
	}
	original := snapshot()
	mergedState := request(t, f.router, "GET", "/schedules/"+f.schedule, "", "", 200)
	originalInputs := lookupPending(t, f.router, "/pending?target="+f.work)
	first := f.suggestions(t)
	if len(first) != 1 {
		t.Fatalf("expected one suggestion for the original Work, got %v", first)
	}
	row := first[0].(map[string]any)
	when, err := time.Parse(time.RFC3339Nano, row["merged_at"].(string))
	if err != nil || !when.Equal(f.merged) || row["work_id"] != f.work || row["work_title"] != "同名验收" || row["artifact_id"] != f.artifact ||
		row["schedule_id"] != f.schedule || row["evidence_url"] != f.uri || row["kind"] != "gitlab_merge_wait_satisfied" || row["id"] != "gitlab-merged:"+f.work+":"+f.artifact+":"+row["merged_at"].(string) || row["reason"] == nil || row["reason"] == "" {
		t.Fatalf("wrong evidence: %v", row)
	}
	if got := f.suggestions(t); !reflect.DeepEqual(first, got) {
		t.Fatalf("repeat: %v", got)
	}
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	f.db, f.router = openReviewDB(t, path)
	if got := f.suggestions(t); !reflect.DeepEqual(first, got) {
		t.Fatalf("restart: %v", got)
	}
	if !reflect.DeepEqual(original, snapshot()) || !reflect.DeepEqual(mergedState, request(t, f.router, "GET", "/schedules/"+f.schedule, "", "", 200)) ||
		!reflect.DeepEqual(originalInputs, lookupPending(t, f.router, "/pending?target="+f.work)) {
		t.Fatal("reading suggestions mutated business state")
	}
	setSCMDetail(t, f.db, f.artifact, time.Now(), fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, f.merged.Format(time.RFC3339Nano)))
	if got := f.suggestions(t); !reflect.DeepEqual(first, got) {
		t.Fatalf("later observation of the same fact: %v", got)
	}
	request(t, f.router, "PATCH", "/work/"+f.work, `{"continuation_md":"用户已经安排现场验收","expected_revision":1}`, "", 200)
	if got := f.suggestions(t); len(got) != 0 {
		t.Fatalf("obsolete after new handoff: %v", got)
	}
}

func TestProactiveReviewSilentOnMissingEvidenceOrArrangements(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *mergeSuggestionFixture)
	}{
		{"missing-merge-time", func(t *testing.T, f *mergeSuggestionFixture) {
			setSCMDetail(t, f.db, f.artifact, time.Now(), `{"provider":"gitlab","merge":"merged"}`)
		}},
		{"merged-before-arm", func(t *testing.T, f *mergeSuggestionFixture) {
			setSCMDetail(t, f.db, f.artifact, time.Now(), fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, time.Now().Add(-20*time.Second).Format(time.RFC3339Nano)))
		}},
		{"wrong-work", func(t *testing.T, f *mergeSuggestionFixture) {
			other := request(t, f.router, "POST", "/artifacts", fmt.Sprintf(`{"uri":"https://gitlab.example.invalid/elsewhere/-/merge_requests/71","work_id":%q,"relation":"produces"}`, f.other), "", 201)["id"].(string)
			now := time.Now()
			setSCMDetail(t, f.db, other, now, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, now.Format(time.RFC3339Nano)))
		}},
		{"arranged-between-arm-and-merge", func(t *testing.T, f *mergeSuggestionFixture) {
			request(t, f.router, "POST", "/updates", fmt.Sprintf(`{"target_type":"work","target_id":%q,"kind":"decision","summary":"已另约验收"}`, f.work), "", 201)
			f.merge(t)
		}},
		{"active-verification", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			request(t, f.router, "POST", "/verifications", fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"verdict":"pending","summary":"正在验收"}`, f.artifact), "", 201)
		}},
		{"superseding-schedule", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			request(t, f.router, "POST", "/schedules", fmt.Sprintf(`{"target_kind":"work","target":%q,"after":"1h","prompt":"验收安排"}`, f.work), "", 201)
		}},
		{"stale-or-corrected-fact", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			if len(f.suggestions(t)) != 1 {
				t.Fatal("missing initial fact")
			}
			setSCMDetail(t, f.db, f.artifact, time.Now(), `{"provider":"gitlab","merge":"open"}`)
		}},
		{"original-delivery-reassigned", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			request(t, f.router, "DELETE", "/work/"+f.work+"/artifacts/"+f.artifact+"?relation=produces", "", "", 200)
			request(t, f.router, "POST", "/work/"+f.other+"/artifacts/"+f.artifact, `{"relation":"produces"}`, "", 200)
		}},
		{"ambiguous-producer", func(t *testing.T, f *mergeSuggestionFixture) {
			request(t, f.router, "POST", "/work/"+f.other+"/artifacts/"+f.artifact, `{"relation":"produces"}`, "", 200)
			f.merge(t)
		}},
		{"another-run", func(t *testing.T, f *mergeSuggestionFixture) {
			t.Setenv("PMC_RUNTIME_DISABLED", "1")
			request(t, f.router, "POST", "/runs", fmt.Sprintf(`{"target_kind":"work","target":%q,"prompt":"人工已接手验收"}`, f.work), "", 202)
			f.merge(t)
		}},
		{"new-plan-on-merged-artifact", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			request(t, f.router, "POST", "/updates", fmt.Sprintf(`{"target_type":"artifact","target_id":%q,"kind":"decision","summary":"排进周五验收"}`, f.artifact), "", 201)
		}},
		{"receipt-for-another-work", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			if _, err := f.db.Exec("UPDATE events SET payload=json_set(payload,'$.work_id',?) WHERE source_key=?", f.other, "schedule:"+f.schedule+":gitlab_merged"); err != nil {
				t.Fatal(err)
			}
		}},
		{"merged-outside-activity-window", func(t *testing.T, f *mergeSuggestionFixture) {
			f.merge(t)
			t.Setenv("PMC_SCM_HISTORY", "1ns")
		}},
		{"cancelled-wait", func(t *testing.T, f *mergeSuggestionFixture) {
			request(t, f.router, "POST", "/schedules/"+f.schedule+"/cancel", `{}`, "", 200)
			f.merge(t)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := seedReviewWork(t, filepath.Join(t.TempDir(), "review.db"))
			f.wait(t)
			tc.change(t, &f)
			if got := f.suggestions(t); len(got) != 0 {
				t.Fatalf("unexpected %v", got)
			}
		})
	}
}

func TestProactiveReviewKeepsWaitAfterSiblingActivity(t *testing.T) {
	f := seedReviewWork(t, filepath.Join(t.TempDir(), "review.db"))
	const siblingURI = "https://gitlab.example.invalid/team/demo/-/merge_requests/72"
	sibling := request(t, f.router, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q,"relation":"produces"}`, siblingURI, f.work), "", 201)["id"].(string)
	earlier := time.Now().Add(-time.Hour).UTC()
	setSCMDetail(t, f.db, sibling, earlier, fmt.Sprintf(`{"provider":"gitlab","merge":"merged","merged_at":%q}`, earlier.Format(time.RFC3339Nano)))
	f.wait(t)
	f.merge(t)
	original := f.suggestions(t)
	if len(original) != 1 || original[0].(map[string]any)["schedule_id"] != f.schedule || original[0].(map[string]any)["artifact_id"] != f.artifact {
		t.Fatalf("expected the awaited merge, got %v", original)
	}
	request(t, f.router, "POST", "/updates", fmt.Sprintf(
		`{"target_type":"artifact","target_id":%q,"kind":"decision","summary":"Check sibling in QA"}`, sibling), "", 201)
	if got := f.suggestions(t); !reflect.DeepEqual(got, original) {
		t.Fatalf("sibling decision displaced the original suggestion: %v", got)
	}
	qa := request(t, f.router, "POST", "/verifications", fmt.Sprintf(
		`{"kind":"acceptance","target_refs":[%q],"source_work":%q,"subject":{"uri":%q},"environment":"qa","verdict":"passed","summary":"Sibling QA passed"}`,
		sibling, f.work, siblingURI), "", 201)
	if got := f.suggestions(t); !reflect.DeepEqual(got, original) {
		t.Fatalf("sibling QA displaced the original suggestion: %v", got)
	}
	request(t, f.router, "POST", "/verifications/"+qa["id"].(string)+"/targets/"+f.artifact, `{}`, "", 200)
	if got := f.suggestions(t); len(got) != 0 {
		t.Fatalf("verification explicitly covers the awaited artifact: %v", got)
	}
}

func TestProactiveReviewPreexistingVerification(t *testing.T) {
	for _, corrected := range []bool{false, true} {
		t.Run(fmt.Sprintf("corrected=%t", corrected), func(t *testing.T) {
			f := seedReviewWork(t, filepath.Join(t.TempDir(), "review.db"))
			previous := request(t, f.router, "POST", "/verifications", fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"verdict":"pending","summary":"早先留下的待核对验收"}`, f.artifact), "", 201)["id"].(string)
			if corrected {
				request(t, f.router, "POST", "/verifications", fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"verdict":"passed","summary":"已验收","supersedes":%q}`, f.artifact, previous), "", 201)
			}
			// Keep the two historical verification timestamps clearly before the new wait.
			past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
			if _, err := f.db.Exec("UPDATE verifications SET created_at=?, observed_at=?", past, past); err != nil {
				t.Fatal(err)
			}
			f.wait(t)
			f.merge(t)
			if got := f.suggestions(t); (len(got) == 1) != corrected || len(got) > 1 {
				t.Fatalf("corrected=%t, got %v", corrected, got)
			}
		})
	}
}

func TestProactiveReviewHandoffTextWithoutRegisteredWait(t *testing.T) {
	f := seedReviewWork(t, filepath.Join(t.TempDir(), "review.db"))
	f.merge(t)
	if got := f.suggestions(t); len(got) != 0 {
		t.Fatalf("the text and a matching merge do not establish a wait: %v", got)
	}
}
