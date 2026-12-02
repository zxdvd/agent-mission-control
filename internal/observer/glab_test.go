package observer

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGitLabCLIDiscoversAndWatchesThroughTheServer(t *testing.T) {
	directory := t.TempDir()
	mode := filepath.Join(directory, "mode")
	executable := filepath.Join(directory, "glab")
	script := `#!/bin/sh
set -eu
[ "$#" -eq 8 ] && [ "$1 $2 $3 $4 $5 $6 $7" = 'api --hostname gitlab.example.test --method GET --include --' ] || exit 21
[ -z "${GITLAB_TOKEN:-}${PMC_GITLAB_TOKEN:-}${GITLAB_HOST:-}" ] && [ -n "${GLAB_CONFIG_DIR:-}" ] || exit 22
mode_file=@MODE@
mode=$(cat "$mode_file")
ok() {
  printf 'HTTP/2.0 200 OK\r\nContent-Type: application/json\r\n'
  if [ -n "$1" ]; then printf '%s\r\n' "$1"; fi
  printf '\r\n%s' "$2"
}
failure() {
  printf 'HTTP/2.0 %s Error\r\nContent-Type: application/json\r\n\r\n{"message":"sensitive upstream diagnostic"}' "$1"
  printf '%s\n' 'sensitive local diagnostic' >&2
  exit 1
}
case "$8" in
  projects/team%2Frepo/merge_requests\?*)
    case "$8" in
      *author_username=alice*page=1\&*state=opened*)
        ok "X-Next-Page: 2" '[{"updated_at":"@UPDATE@","project_id":9,"iid":4,"state":"opened","web_url":"https://gitlab.example.test/team/repo/-/merge_requests/4"}]' ;;
      *author_username=alice*page=2\&*state=opened*)
        [ "$mode" != broken-list ] || failure 502
        ok '' '[{"updated_at":"@UPDATE@","project_id":9,"iid":5,"state":"opened","web_url":"https://gitlab.example.test/team/repo/-/merge_requests/5"}]' ;;
      *reviewer_username=alice*state=opened*)
        ok '' '[{"updated_at":"@UPDATE@","project_id":9,"iid":5,"state":"opened","web_url":"https://gitlab.example.test/team/repo/-/merge_requests/5"}]' ;;
      *state=merged*) ok '' '[]' ;;
      *) exit 23 ;;
    esac ;;
  projects/9/merge_requests/4|projects/9/merge_requests/5)
    iid=${8##*/}
    [ "$mode" != broken-watch ] || failure 503
    ok '' "{\"updated_at\":\"@UPDATE@\",\"project_id\":9,\"iid\":$iid,\"state\":\"opened\",\"sha\":\"head-cli\",\"title\":\"CLI review\",\"draft\":false,\"detailed_merge_status\":\"mergeable\",\"reviewers\":[{\"id\":7,\"username\":\"alice\"}]}" ;;
  projects/9/merge_requests/4/discussions\?*|projects/9/merge_requests/5/discussions\?*)
    ok '' '[]' ;;
  projects/9/merge_requests/4/approvals|projects/9/merge_requests/5/approvals)
    failure 404 ;;
  *) exit 24 ;;
esac
`
	script = strings.ReplaceAll(script, "@UPDATE@", time.Now().UTC().Format(time.RFC3339Nano))
	script = strings.ReplaceAll(script, "@MODE@", "'"+strings.ReplaceAll(mode, "'", "'\\''")+"'")
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	setMode := func(value string) {
		t.Helper()
		if err := os.WriteFile(mode, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setMode("healthy")
	t.Setenv("PMC_GITLAB_URL", "https://gitlab.example.test")
	t.Setenv("PMC_GITLAB_TRANSPORT", "glab")
	t.Setenv("PMC_GLAB_BIN", executable)
	t.Setenv("PMC_GITLAB_USER", "alice")
	t.Setenv("PMC_GITLAB_PROJECTS", "team/repo")
	t.Setenv("PMC_GITLAB_DISCOVERY", "true")
	t.Setenv("PMC_GITLAB_TOKEN", "synthetic-direct-token")
	t.Setenv("GITLAB_TOKEN", "synthetic-local-token")
	t.Setenv("GITLAB_HOST", "unused.example.test")
	t.Setenv("GLAB_CONFIG_DIR", directory)
	t.Setenv("PMC_GERRIT_URL", "")
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "1h")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")
	source := loadSource("gitlab")
	if source.adapter == nil || source.adapter.transport != "glab" {
		t.Fatalf("the server did not configure the requested GitLab CLI transport: %s", source.configError)
	}

	h, _, start := testObserverService(t)
	start()
	initial := awaitDiscovery(t, h, "gitlab", "synced")
	var list struct{ Items []ledger.Artifact }
	request(t, h, http.MethodGet, "/artifacts", "", http.StatusOK, &list)
	if len(list.Items) != 2 {
		t.Fatalf("GitLab CLI pages did not yield two stable artifacts: %+v", list)
	}
	var watched ledger.Artifact
	for _, artifact := range list.Items {
		if strings.HasSuffix(artifact.CanonicalKey, "!5") {
			if len(artifact.DiscoveryReasons) != 2 {
				t.Fatalf("all discovery roles should be preserved: %+v", artifact)
			}
			watched = awaitArtifact(t, h, artifact.ID, "synced", "open")
		}
	}
	var snapshot struct {
		Revision   string
		Assignment string `json:"review_assignment"`
	}
	if watched.ID == "" || json.Unmarshal(watched.Snapshot, &snapshot) != nil || snapshot.Revision != "head-cli" || snapshot.Assignment != "assigned" {
		t.Fatalf("the ordinary Watch pipeline did not confirm GitLab CLI data: %+v, %+v", watched, snapshot)
	}

	setMode("broken-list")
	request(t, h, http.MethodPost, "/discovery/refresh?provider=gitlab", "", http.StatusAccepted, nil)
	broken := awaitDiscovery(t, h, "gitlab", "error")
	if broken.Cursor != initial.Cursor || broken.LastSuccessAt != initial.LastSuccessAt || !strings.Contains(broken.LastError, "HTTP 502") ||
		strings.Contains(broken.LastError, "sensitive") {
		t.Fatalf("failed CLI pagination advanced the cursor or exposed diagnostics: %+v", broken)
	}
	setMode("broken-watch")
	request(t, h, http.MethodPost, "/artifacts/"+watched.ID+"/refresh", "", http.StatusAccepted, nil)
	stale := awaitArtifact(t, h, watched.ID, "error", "open")
	if stale.ObservedAt != watched.ObservedAt || string(stale.Snapshot) != string(watched.Snapshot) ||
		!strings.Contains(stale.LastError, "HTTP 503") || strings.Contains(stale.LastError, "sensitive") {
		t.Fatalf("failed CLI Watch lost or leaked cached data: %+v", stale)
	}
}
