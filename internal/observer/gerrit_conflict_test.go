package observer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGerritWatchSeparatesSubmitRequirementsFromConfirmedConflict(t *testing.T) {
	const head1 = "1133333333333333333333333333333333333333"
	const head2 = "2233333333333333333333333333333333333333"
	const branchPath = "/a/projects/tools%2Freview/branches/release%2Fstable/mergeable"
	const revisionPath = "/a/changes/31/revisions/"
	const (
		bareNegative = iota
		cleanRevision
		confirmedPath
		branchUnauthorized
		newHeadUnauthorized
		branchRedirect
		revisionRedirect
		cherryPick
		differentStrategy
	)
	var mode atomic.Int32
	var probes atomic.Int32
	scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected SCM method %s", r.Method)
		}
		head, patch := head1, 4
		if mode.Load() == newHeadUnauthorized {
			head, patch = head2, 5
		}
		switch r.URL.EscapedPath() {
		case "/a/changes/31/detail":
			fmt.Fprintf(w, `{"_number":31,"project":"tools/review","branch":"release/stable","change_id":"I123","status":"NEW","updated":%q,"current_revision":%q,"revisions":{%q:{"_number":%d}},"submittable":false,"submit_requirements":[{"name":"Code-Review","status":"UNSATISFIED"},{"name":"Verified","status":"UNSATISFIED"}]}`,
				timestamp(time.Now().Add(-time.Minute)), head, head, patch)
		case "/a/changes/31/comments":
			fmt.Fprint(w, "{}")
		case revisionPath + head + "/mergeable":
			switch mode.Load() {
			case newHeadUnauthorized:
				w.WriteHeader(http.StatusUnauthorized)
			case revisionRedirect:
				http.Redirect(w, r, revisionPath+head2+"/mergeable", http.StatusFound)
			case cleanRevision:
				fmt.Fprint(w, `{"mergeable":true,"submit_type":"MERGE_IF_NECESSARY","strategy":"recursive"}`)
			case cherryPick:
				fmt.Fprint(w, `{"mergeable":false,"submit_type":"CHERRY_PICK","strategy":"recursive"}`)
			default:
				fmt.Fprint(w, `{"mergeable":false,"submit_type":"MERGE_IF_NECESSARY","strategy":"recursive"}`)
			}
		case branchPath:
			probes.Add(1)
			if r.URL.Query().Get("source") != head {
				t.Errorf("branch check did not use the exact observed head: %s", r.URL.RawQuery)
			}
			switch mode.Load() {
			case confirmedPath:
				fmt.Fprint(w, `{"mergeable":false,"submit_type":"MERGE_IF_NECESSARY","strategy":"recursive","conflicts":["a.go"]}`)
			case branchUnauthorized:
				w.WriteHeader(http.StatusUnauthorized)
			case branchRedirect:
				http.Redirect(w, r, revisionPath+head2+"/mergeable", http.StatusFound)
			case differentStrategy:
				fmt.Fprint(w, `{"mergeable":false,"submit_type":"MERGE_IF_NECESSARY","strategy":"resolve","conflicts":["a.go"]}`)
			default:
				fmt.Fprint(w, `{"mergeable":false,"submit_type":"MERGE_IF_NECESSARY","strategy":"recursive"}`)
			}
		default:
			t.Errorf("unexpected SCM request %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer scm.Close()
	t.Setenv("PMC_GERRIT_URL", scm.URL)
	t.Setenv("PMC_GERRIT_TRANSPORT", "http")
	t.Setenv("PMC_GERRIT_USER", "tester")
	t.Setenv("PMC_GERRIT_TOKEN", "synthetic")
	t.Setenv("PMC_GERRIT_PROJECTS", "tools/review")
	t.Setenv("PMC_GITLAB_URL", "")
	h, db, _ := testObserverService(t)
	var artifact ledger.Artifact
	request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, scm.URL+"/c/tools/review/+/31"), http.StatusCreated, &artifact)
	svc := loadService(db)
	path := "/artifacts/" + artifact.ID
	for _, tc := range []struct {
		name     string
		mode     int32
		conflict string
		want     any
		probes   int32
	}{
		{name: "clean with missing votes", mode: cleanRevision, want: false},
		{name: "bare negative has unknown cause", mode: bareNegative, conflict: "merge_conflict_unknown", probes: 1},
		{name: "confirmed content conflict", mode: confirmedPath, conflict: "merge_conflict", want: true, probes: 1},
		{name: "lost branch visibility on the same head", mode: branchUnauthorized, conflict: "merge_conflict_unknown", probes: 1},
		{name: "redirect cannot supply evidence for a different revision", mode: branchRedirect, conflict: "merge_conflict_unknown", probes: 1},
		{name: "revision check cannot redirect to a different revision", mode: revisionRedirect, conflict: "merge_conflict_unknown"},
		{name: "branch cannot prove cherry pick conflict", mode: cherryPick, conflict: "merge_conflict_unknown"},
		{name: "branch cannot prove conflict from a different strategy", mode: differentStrategy, conflict: "merge_conflict_unknown", probes: 1},
		{name: "confirmed conflict returns", mode: confirmedPath, conflict: "merge_conflict", want: true, probes: 1},
		{name: "new head without mergeability access", mode: newHeadUnauthorized, conflict: "merge_conflict_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode.Store(tc.mode)
			probes.Store(0)
			request(t, h, http.MethodPost, path+"/refresh", "", http.StatusAccepted, nil)
			if err := svc.runWatch(t.Context()); err != nil {
				t.Fatal(err)
			}
			request(t, h, http.MethodGet, path, "", http.StatusOK, &artifact)
			var snapshot map[string]any
			if err := json.Unmarshal(artifact.Snapshot, &snapshot); err != nil {
				t.Fatal(err)
			}
			wantSteps := []string{"waiting_review", "waiting_checks"}
			if tc.conflict != "" {
				wantSteps = append(wantSteps, tc.conflict)
			}
			steps := slices.Clone(artifact.Delivery.ReviewSteps)
			slices.Sort(steps)
			slices.Sort(wantSteps)
			if artifact.SyncStatus != "synced" || artifact.Delivery.Mergeability != "blocked" ||
				snapshot["gerrit_conflict"] != tc.want || !slices.Equal(steps, wantSteps) || probes.Load() != tc.probes {
				t.Fatalf("want conflict fact %v and steps %s, got status=%s steps=%v probes=%d snapshot=%s",
					tc.want, strings.Join(wantSteps, ", "), artifact.SyncStatus, steps, probes.Load(), artifact.Snapshot)
			}
			if tc.mode == newHeadUnauthorized && (snapshot["revision"] != head2 || snapshot["gerrit_mergeable"] != nil) {
				t.Fatalf("a new revision retained previous mergeability: %+v", snapshot)
			}
		})
	}
}
