package observer

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDiscoveryUpgradesExistingBoundedCursorOnceAndKeepsBackoff(t *testing.T) {
	cutoffs := make(chan string, 12)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cutoffs <- r.URL.Query().Get("updated_after")
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()
	t.Setenv("PMC_GITLAB_URL", server.URL)
	t.Setenv("PMC_GITLAB_TRANSPORT", "http")
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GITLAB_DISCOVERY", "true")
	t.Setenv("PMC_GITLAB_PROJECTS", "")
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_HISTORY", "1440h")
	t.Setenv("PMC_SCM_OVERLAP", "2m")
	h, db, _ := testObserverService(t)
	s := loadService(db)
	now := time.Now()
	oldCursor := timestamp(now.Add(-30 * time.Minute))
	retry := timestamp(now.Add(time.Hour))
	_, err := db.Exec(`INSERT INTO observer_discovery
		(source_key,cursor,checked_at,last_success_at,last_error,failures,next_attempt_at) VALUES (?,?,?,?,?,1,?)`,
		"bounded:gitlab:"+server.URL+":alice:|window=1440h0m0s", oldCursor, oldCursor, oldCursor, "temporarily unavailable", retry)
	if err != nil {
		t.Fatal(err)
	}
	start := func() {
		t.Helper()
		if err := reconcileIntervals(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		if err := s.runDiscovery(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	start()
	status, err := Status(t.Context(), db)
	if err != nil || status[0].Cursor != "" || status[0].LastSuccessAt != "" ||
		status[0].NextAttemptAt != retry || status[0].LastError == "" || len(cutoffs) != 0 {
		t.Fatalf("upgrade should retain provider backoff and invalidate old coverage: %+v, requests=%d, err=%v", status, len(cutoffs), err)
	}

	checkScan := func(age time.Duration) {
		t.Helper()
		request(t, h, http.MethodPost, "/discovery/refresh?provider=gitlab", "", http.StatusAccepted, nil)
		if err := s.runDiscovery(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(cutoffs) != 4 {
			t.Fatalf("want a bounded query for every role and state, got %d", len(cutoffs))
		}
		for range 4 {
			raw := <-cutoffs
			got, err := time.Parse(time.RFC3339, raw)
			if err != nil || time.Since(got) < age-5*time.Second || time.Since(got) > age+5*time.Second {
				t.Fatalf("unexpected source cutoff %q, want about %s ago", raw, age)
			}
		}
	}
	checkScan(60 * 24 * time.Hour)
	start()
	if len(cutoffs) != 0 {
		t.Fatalf("a normal restart repeated the bootstrap: %d requests", len(cutoffs))
	}
	checkScan(2 * time.Minute)
}
