package observer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestOwnershipScopeChangesWithoutRemovingDiscoveryHistory(t *testing.T) {
	for _, provider := range []string{"gitlab", "gerrit"} {
		t.Run(provider, func(t *testing.T) {
			ctx := context.Background()
			updated := time.Now().UTC().Format(time.RFC3339Nano)
			var ownerVisible atomic.Bool
			ownerVisible.Store(true)
			scm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if provider == "gitlab" {
					switch r.URL.Path {
					case "/api/v4/merge_requests":
						q := r.URL.Query()
						if q.Get("author_username") == "alice" && q.Get("state") == "opened" {
							fmt.Fprintf(w, `[{"updated_at":%q,"project_id":8,"iid":17,"title":"Original owner","state":"opened","web_url":"http://%s/team/repo/-/merge_requests/17"}]`, updated, r.Host)
						} else {
							fmt.Fprint(w, "[]")
						}
					case "/api/v4/projects/8/merge_requests/17":
						owner := ""
						if ownerVisible.Load() {
							owner = `,"author":{"id":7,"username":"alice"}`
						}
						fmt.Fprintf(w, `{"project_id":8,"iid":17,"state":"opened","sha":"head","draft":false,"detailed_merge_status":"mergeable","updated_at":%q%s}`, updated, owner)
					case "/api/v4/projects/8/merge_requests/17/discussions":
						fmt.Fprint(w, "[]")
					case "/api/v4/projects/8/merge_requests/17/approvals":
						fmt.Fprint(w, "{}")
					default:
						http.NotFound(w, r)
					}
					return
				}
				fmt.Fprintln(w, ")]}'")
				switch r.URL.Path {
				case "/changes/":
					if strings.Contains(r.URL.Query().Get("q"), `owner:"alice@example.org" status:open`) {
						fmt.Fprintf(w, `[{"updated":%q,"_number":17,"project":"team/repo","subject":"Original owner","status":"NEW"}]`, updated)
					} else {
						fmt.Fprint(w, "[]")
					}
				case "/changes/17/detail":
					owner := ""
					if ownerVisible.Load() {
						owner = `,"owner":{"_account_id":7,"username":"alice","email":"alice@example.org"}`
					}
					fmt.Fprintf(w, `{"_number":17,"project":"team/repo","status":"NEW","current_revision":"head","submittable":true,"mergeable":true,"updated":%q%s}`, updated, owner)
				case "/changes/17/comments":
					fmt.Fprint(w, "{}")
				default:
					http.NotFound(w, r)
				}
			}))
			defer scm.Close()
			for _, name := range []string{"GITLAB", "GERRIT"} {
				t.Setenv("PMC_"+name+"_URL", "")
				t.Setenv("PMC_"+name+"_TRANSPORT", "http")
				t.Setenv("PMC_"+name+"_TOKEN", "")
				t.Setenv("PMC_"+name+"_PROJECTS", "")
				t.Setenv("PMC_"+name+"_DISCOVERY", "true")
			}
			prefix := "PMC_" + strings.ToUpper(provider) + "_"
			alice, bob, path := "alice", "bob", "/team/repo/-/merge_requests/17"
			if provider == "gerrit" {
				alice, bob, path = "alice@example.org", "bob@example.org", "/c/team/repo/+/17"
			}
			t.Setenv(prefix+"URL", scm.URL)
			t.Setenv(prefix+"USER", alice)
			h, db, _ := testObserverService(t)

			discover := func() {
				t.Helper()
				s := loadService(db)
				if err := s.runDiscovery(ctx); err != nil {
					t.Fatal(err)
				}
				awaitDiscovery(t, h, provider, "synced")
			}
			discover()
			var manual ledger.Artifact
			request(t, h, http.MethodPost, "/artifacts", fmt.Sprintf(`{"uri":%q}`, scm.URL+path), http.StatusOK, &manual)
			id := manual.ID
			watch := func() {
				t.Helper()
				s := loadService(db)
				request(t, h, http.MethodPost, "/artifacts/"+id+"/refresh", "", http.StatusAccepted, nil)
				if err := s.runWatch(ctx); err != nil {
					t.Fatal(err)
				}
				awaitArtifact(t, h, id, "synced", "open")
			}
			check := func(mine, ready, zero bool) {
				t.Helper()
				type queue struct {
					Items    []ledger.Artifact
					Coverage struct {
						ConfirmedZero bool `json:"confirmed_zero"`
					} `json:"coverage"`
				}
				var delivery, readyQueue queue
				request(t, h, http.MethodGet, "/delivery?audience=mine", "", http.StatusOK, &delivery)
				request(t, h, http.MethodGet, "/delivery?audience=mine&view=ready", "", http.StatusOK, &readyQueue)
				var dashboard struct {
					Mine struct{ Counts map[string]int } `json:"mine"`
				}
				request(t, h, http.MethodGet, "/delivery/summary", "", http.StatusOK, &dashboard)
				if (len(delivery.Items) == 1) != mine || (len(readyQueue.Items) == 1) != ready ||
					dashboard.Mine.Counts["all"] != len(delivery.Items) || dashboard.Mine.Counts["ready"] != len(readyQueue.Items) ||
					readyQueue.Coverage.ConfirmedZero != zero {
					t.Fatalf("want mine=%t ready=%t confirmed zero=%t, list=%+v ready=%+v counts=%+v", mine, ready, zero, delivery, readyQueue, dashboard)
				}
				var sidebar struct {
					Delivery *int
				}
				request(t, h, http.MethodGet, "/navigation/counts", "", http.StatusOK, &sidebar)
				// Discovery already knows this change is open before Watch confirms readiness.
				if mine && (sidebar.Delivery == nil || *sidebar.Delivery != 1) ||
					zero && (sidebar.Delivery == nil || *sidebar.Delivery != 0) ||
					!mine && !zero && sidebar.Delivery != nil {
					t.Fatalf("sidebar membership or uncertainty differs: count %v", sidebar.Delivery)
				}
				var catalog ledger.Artifact
				request(t, h, http.MethodGet, "/artifacts/"+id, "", http.StatusOK, &catalog)
				if catalog.Delivery.Mine != mine || strings.Join(catalog.DiscoveryReasons, ",") != "manual,owned" {
					t.Fatalf("effective scope or historical discovery reasons differ: %+v", catalog)
				}
			}

			check(true, false, false)
			watch()
			check(true, true, false)

			t.Setenv(prefix+"USER", bob)
			discover()
			check(false, false, false)
			watch()
			check(false, false, true)

			ownerVisible.Store(false)
			watch()
			check(false, false, false)

			ownerVisible.Store(true)
			t.Setenv(prefix+"USER", alice)
			watch()
			check(true, true, false)
		})
	}
}
