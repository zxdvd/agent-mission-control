package observer

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGitLabDiscoversPaginatedOwnedAndReviewerRoles(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v4/projects/team%2Frepo/merge_requests" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		if q.Get("state") == "merged" {
			fmt.Fprint(w, "[]")
			return
		}
		switch {
		case q.Get("author_username") == "alice" && q.Get("page") == "1":
			w.Header().Set("X-Next-Page", "2")
			fmt.Fprint(w, `[{"project_id":8,"iid":1,"state":"opened","title":"Owned","web_url":"https://gitlab.example/team/repo/-/merge_requests/1"}]`)
		case q.Get("author_username") == "alice" && q.Get("page") == "2":
			fmt.Fprint(w, `[{"project_id":8,"iid":2,"state":"opened","title":"Both","web_url":"https://gitlab.example/team/repo/-/merge_requests/2"}]`)
		case q.Get("reviewer_username") == "alice":
			fmt.Fprint(w, `[{"project_id":8,"iid":2,"state":"opened","title":"Both","web_url":"https://gitlab.example/team/repo/-/merge_requests/2"}]`)
		default:
			t.Errorf("unexpected filters %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	a, err := newAdapter(sourceConfig{provider: "gitlab", rawURL: server.URL, user: "alice", projects: []string{"team/repo"}})
	if err != nil {
		t.Fatal(err)
	}
	items, err := a.discover(context.Background(), time.Time{}, time.Now(), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || len(items[1].reasons) != 2 || items[1].key != "gitlab:"+server.URL+"/8!2" {
		t.Fatalf("want two unique reviews and combined reasons on !2, got %+v", items)
	}
}
