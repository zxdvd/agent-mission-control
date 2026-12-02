package observer

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGerritSSHObservesOwnerAndCurrentReviewerAcrossPages(t *testing.T) {
	updated := time.Now().UTC().Truncate(time.Second)
	created := updated.Add(-75 * 24 * time.Hour)
	dir := t.TempDir()
	mode := filepath.Join(dir, "mode")
	program := filepath.Join(dir, "ssh")
	script := `#!/bin/sh
set -eu
[ -z "${PMC_API_TOKEN:-}${PMC_GERRIT_TOKEN:-}${GITLAB_TOKEN:-}${UNRELATED_TOKEN:-}" ] || exit 21
[ "${SSH_AUTH_SOCK:-}" = '/synthetic/agent.sock' ] || exit 22
batch=no
prev=''
last=''
for arg in "$@"; do
  [ "$arg" != BatchMode=yes ] || batch=yes
  prev=$last
  last=$arg
done
[ "$batch" = 'yes' ] && [ "$prev" = 'office-review' ] || exit 23
case "$last" in 'gerrit query --format=JSON --start '*) ;; *) exit 24 ;; esac
mode=$(cat @MODE@)
change() {
  printf '%s\n' "{\"number\":\"$1\",\"lastUpdated\":@UPDATED@,\"project\":\"tools/review\",\"owner\":{\"username\":\"$2\"},\"status\":\"NEW\",\"url\":\"https://unrelated.invalid/c/999\"}"
}
stats() { printf '%s\n' "{\"type\":\"stats\",\"rowCount\":$1,\"moreChanges\":$2}"; }
case "$last" in
  *'change:17 reviewer:"alice"'*)
    case "$mode" in
      removed) stats 0 false ;;
      unknown) printf '%s\n' '{"not":"complete"}' ;;
      *) change 17 alice; stats 1 false ;;
    esac ;;
  *'change:18 reviewer:"alice"'*) stats 0 false ;;
  *'change:19 reviewer:"alice"'*) change 19 bob; stats 1 false ;;
  *'change:17 limit:2'*)
    case "$mode" in
      healthy|broken) participants=',"url":"https://review.example.test/review/?secret=outer#/c/17/?secret=inner"' ;;
      removed) participants=',"allReviewers":[{"username":"alice"}],"url":"https://review.example.test/review/c/999"' ;;
      *) participants=',"allReviewers":[{"username":"alice"}],"url":"https://unexpected.invalid/c/17"' ;;
    esac
    printf '%s\n' "{\"number\":17,\"project\":\"tools/review\",\"branch\":\"main\",\"status\":\"NEW\",\"lastUpdated\":@UPDATED@,\"createdOn\":@CREATED@,\"wip\":false,\"subject\":\"SSH fixture\",\"owner\":{\"username\":\"alice\"},\"currentPatchSet\":{\"number\":3,\"revision\":\"head\",\"parents\":[\"parent\"],\"approvals\":[{\"type\":\"Code-Review\",\"value\":\"-1\",\"by\":{\"username\":\"bob\"}}]},\"comments\":[{\"timestamp\":1800000000,\"reviewer\":{\"username\":\"bob\"},\"message\":\"Please fix\"}],\"submitRecords\":[{\"status\":\"NOT_READY\"}]$participants}"
    stats 1 false ;;
  *'change:18 limit:2'*)
    printf '%s\n' '{"number":18,"lastUpdated":@UPDATED@,"project":"tools/review","owner":{"username":"alice"},"status":"NEW","mergeable":true,"currentPatchSet":{"number":1,"revision":"fresh-eligible"},"submitRecords":[{"status":"OK"}]}'
    stats 1 false ;;
  *'change:19 limit:2'*) exit 6 ;;
  *'--start 0 --all-reviewers '*"owner:"*'status:open'*) change 17 alice; stats 1 true ;;
  *'--start 1 --all-reviewers '*"owner:"*'status:open'*)
    change 18 alice
    [ "$mode" = broken ] || stats 1 false ;;
  *'reviewer:"alice" status:open'*)
    change 17 alice
    printf '%s\n' '{"number":19,"lastUpdated":@UPDATED@,"createdOn":"@CREATED@","project":"tools/review","owner":{"username":"bob"},"status":"ABANDONED"}'
    stats 2 false ;;
  *'status:merged'*) stats 0 false ;;
  *) exit 25 ;;
esac
`
	script = strings.NewReplacer("@UPDATED@", strconv.FormatInt(updated.Unix(), 10), "@CREATED@", strconv.FormatInt(created.Unix(), 10)).Replace(script)
	if err := os.WriteFile(program, []byte(strings.ReplaceAll(script, "@MODE@", sshQuote(mode))), 0700); err != nil {
		t.Fatal(err)
	}
	setMode := func(value string) {
		t.Helper()
		if err := os.WriteFile(mode, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	configureGerritSSHFixture(t, program)
	t.Setenv("PMC_API_TOKEN", "server-credential")
	t.Setenv("PMC_GERRIT_TOKEN", "unused-http-credential")
	t.Setenv("GITLAB_TOKEN", "unrelated-cli-credential")
	t.Setenv("UNRELATED_TOKEN", "other-service-credential")
	t.Setenv("SSH_AUTH_SOCK", "/synthetic/agent.sock")
	setMode("healthy")
	h, _, start := testObserverService(t)
	start()
	confirmed := awaitDiscovery(t, h, "gerrit", "synced")
	if confirmed.Transport != "ssh" || confirmed.LastSuccessAt == "" || confirmed.Cursor == "" {
		t.Fatalf("discovery did not confirm SSH coverage: %+v", confirmed)
	}
	var all struct{ Items []ledger.Artifact }
	request(t, h, http.MethodGet, "/artifacts", "", http.StatusOK, &all)
	if len(all.Items) != 3 {
		t.Fatalf("discovery did not reconcile all pages: %v", all.Items)
	}
	byKey := make(map[string]ledger.Artifact)
	for _, a := range all.Items {
		sort.Strings(a.DiscoveryReasons)
		byKey[a.CanonicalKey] = a
	}
	const prefix = "gerrit:https://review.example.test/review/"
	item := byKey[prefix+"17"]
	if !strings.HasPrefix(item.URI, "https://review.example.test/review/") || strings.Join(item.DiscoveryReasons, ",") != "owned,review_requested" ||
		strings.Join(byKey[prefix+"18"].DiscoveryReasons, ",") != "owned" || strings.Join(byKey[prefix+"19"].DiscoveryReasons, ",") != "review_requested" {
		t.Fatalf("owned and reviewer roles or local links differ: %v", byKey)
	}
	fresh := awaitSSHAssignment(t, h, item.ID, "assigned")
	if fresh["reviewers"] != nil || fresh["revision"] != "head" || fresh["base_revision"] != "parent" ||
		fresh["mergeability"] != "blocked" || len(fresh["feedback"].([]any)) != 2 ||
		fresh["discovered_merge"] != "open" || fresh["external_created_at"] != timestamp(created) {
		t.Fatalf("SSH snapshot did not preserve actual version and feedback: %+v", fresh)
	}
	listOnly := awaitArtifact(t, h, byKey[prefix+"19"].ID, "error", "")
	var listProof map[string]any
	if err := json.Unmarshal(listOnly.Snapshot, &listProof); err != nil || listProof["discovered_merge"] != "abandoned" ||
		listProof["discovered_merge_updated_at"] != timestamp(updated) || listProof["external_created_at"] != timestamp(created) {
		t.Fatalf("Gerrit SSH list-only snapshot lost explicit dated evidence: %+v", listProof)
	}
	eligible := awaitSSHAssignment(t, h, byKey[prefix+"18"].ID, "not_assigned")
	if eligible["mergeability"] != "eligible" || eligible["draft"] != false {
		t.Fatalf("known positive eligibility was lost with the documented omitted wip field: %+v", eligible)
	}
	var stored ledger.Artifact
	request(t, h, http.MethodGet, "/artifacts/"+item.ID, "", http.StatusOK, &stored)
	if stored.URI != "https://review.example.test/review/#/c/17/" {
		t.Fatalf("legacy browser link was not preserved safely: %q", stored.URI)
	}
	request(t, h, http.MethodPost, "/artifacts", `{"uri":"https://review.example.test/review/c/tools/review/+/17?view=files"}`, http.StatusOK, &stored)
	if stored.ID != item.ID {
		t.Fatalf("legacy and modern aliases no longer identify the same change: %+v", stored)
	}
	setMode("removed")
	request(t, h, http.MethodPost, "/artifacts/"+item.ID+"/refresh", "", http.StatusAccepted, nil)
	removed := awaitSSHAssignment(t, h, item.ID, "not_assigned")
	if len(removed["gerrit_participants"].([]any)) != 1 {
		t.Fatalf("the CC-only union should be preserved separately from assignment: %+v", removed)
	}
	request(t, h, http.MethodGet, "/artifacts/"+item.ID, "", http.StatusOK, &stored)
	if stored.URI != "https://review.example.test/review/c/tools/review/+/17" {
		t.Fatalf("provider URL pointing at the wrong change was retained: %q", stored.URI)
	}
	request(t, h, http.MethodGet, "/delivery?audience=review", "", http.StatusOK, &all)
	for _, a := range all.Items {
		if a.ID == item.ID {
			t.Fatalf("removed reviewer remained in active review: %+v", a)
		}
	}
	setMode("unknown")
	request(t, h, http.MethodPost, "/artifacts/"+item.ID+"/refresh", "", http.StatusAccepted, nil)
	unknown := awaitSSHAssignment(t, h, item.ID, "unknown")
	if unknown["review_assignment_coverage"] != "unavailable" || unknown["revision"] != "head" {
		t.Fatalf("missing assignment coverage should preserve verified facts: %+v", unknown)
	}
	request(t, h, http.MethodGet, "/artifacts/"+item.ID, "", http.StatusOK, &stored)
	if stored.URI != "https://review.example.test/review/c/tools/review/+/17" {
		t.Fatalf("a foreign provider URL escaped the configured instance: %q", stored.URI)
	}
	setMode("broken")
	request(t, h, http.MethodPost, "/discovery/refresh?provider=gerrit", "", http.StatusAccepted, nil)
	failed := awaitDiscovery(t, h, "gerrit", "error")
	if failed.Cursor != confirmed.Cursor || failed.LastSuccessAt != confirmed.LastSuccessAt {
		t.Fatalf("truncated SSH page advanced discovery: confirmed=%+v failed=%+v", confirmed, failed)
	}
}

func TestGerritSSHTransportAndAliasRequireTheirOwnDiscoveryCoverage(t *testing.T) {
	program := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	configureGerritSSHFixture(t, program)
	t.Setenv("PMC_GERRIT_TRANSPORT", "http")
	_, db, _ := testObserverService(t)
	confirm := func(key string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), `INSERT INTO observer_discovery (source_key,last_success_at) VALUES (?,?)`, key, timestamp(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	need := func(want string) {
		t.Helper()
		if got, err := Coverage(t.Context(), db, "gerrit"); err != nil || got != want {
			t.Fatalf("coverage=%q error=%v want %q", got, err, want)
		}
	}
	svc := loadService(db)
	httpKey := svc.sources[1].key(svc.settings.history)
	confirm(httpKey)
	need("confirmed")
	t.Setenv("PMC_GERRIT_TRANSPORT", "ssh")
	need("initial")
	svc = loadService(db)
	confirm(svc.sources[1].key(svc.settings.history))
	need("confirmed")
	t.Setenv("PMC_GERRIT_SSH_ALIAS", "backup-review")
	need("initial")
	t.Setenv("PMC_GERRIT_SSH_ALIAS", "-unsafe-alias")
	need("error")
}

func configureGerritSSHFixture(t *testing.T, program string) {
	t.Helper()
	t.Setenv("PMC_GITLAB_URL", "")
	t.Setenv("PMC_GITLAB_TRANSPORT", "")
	t.Setenv("PMC_GERRIT_URL", "https://review.example.test/review")
	t.Setenv("PMC_GERRIT_TRANSPORT", "ssh")
	t.Setenv("PMC_GERRIT_SSH_ALIAS", "office-review")
	t.Setenv("PMC_GERRIT_USER", "alice")
	t.Setenv("PMC_GERRIT_PROJECTS", "tools/review")
	t.Setenv("PMC_SSH_BIN", program)
	t.Setenv("PMC_GERRIT_DISCOVERY", "true")
	t.Setenv("PMC_SCM_WATCH_INTERVAL", "1h")
	t.Setenv("PMC_SCM_DISCOVERY_INTERVAL", "1h")
}

func awaitSSHAssignment(t *testing.T, app http.Handler, id, state string) map[string]any {
	t.Helper()
	var fields map[string]any
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var item ledger.Artifact
		request(t, app, http.MethodGet, "/artifacts/"+id, "", http.StatusOK, &item)
		if err := json.Unmarshal(item.Snapshot, &fields); err != nil {
			t.Fatal(err)
		}
		if item.SyncStatus == "synced" && fields["review_assignment"] == state {
			return fields
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected assignment %q, got %+v", state, fields)
	return nil
}

func TestGerritSSHQuotesTheEntireQueryAsOneRemoteWord(t *testing.T) {
	directory := t.TempDir()
	program := filepath.Join(directory, "ssh")
	log := filepath.Join(directory, "command")
	script := `#!/bin/sh
for arg in "$@"; do last=$arg; done
printf '%s\n' "$last" > @LOG@
printf '%s\n' '{"type":"stats","rowCount":0,"moreChanges":false}'
`
	if err := os.WriteFile(program, []byte(strings.ReplaceAll(script, "@LOG@", sshQuote(log))), 0700); err != nil {
		t.Fatal(err)
	}
	a, err := newAdapter(sourceConfig{provider: "gerrit", rawURL: "https://review.example.test", transport: "ssh", executable: program, sshAlias: "office-review"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.gerritSSHQuery(t.Context(), `owner:"alice" project:"team/O'Reilly $tag; release" limit:100`, 0, false); err != nil {
		t.Fatal(err)
	}
	command, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	want := `gerrit query --format=JSON --start 0 --all-reviewers 'owner:"alice" project:"team/O'\''Reilly $tag; release" limit:100'`
	if strings.TrimSuffix(string(command), "\n") != want {
		t.Fatalf("SSH remote command = %q, want %q", command, want)
	}
}

func TestGerritSSHOutputCapAppliesThroughStreamCopy(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	output := sshOutput{cancel: cancel}
	stream := io.LimitReader(fixtureSSHOutput{}, sshOutputLimit+1)
	if size, err := io.Copy(&output, stream); err == nil || size > sshOutputLimit || !output.overflow || ctx.Err() == nil {
		t.Fatalf("stream copy bypassed the SSH cap: size=%d err=%v overflow=%v", size, err, output.overflow)
	}
}

type fixtureSSHOutput struct{}

func (fixtureSSHOutput) Read(dst []byte) (int, error) {
	clear(dst)
	return len(dst), nil
}
