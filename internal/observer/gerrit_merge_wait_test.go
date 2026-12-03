package observer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/execution"
	"github.com/zxdvd/agent-mission-control/internal/ledger"
)

func TestGerritMergeWaitUsesExactSSHWatchDetail(t *testing.T) {
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	script := `#!/bin/sh
set -eu
for command in "$@"; do :; done
case "$command" in 'gerrit query --format=JSON --start 0 '*"change:"*' limit:2'"'") ;; *) exit 1 ;; esac
number=${command##*change:}
number=${number%% *}
case "$command" in
  *' is:merged mergedafter:'*' mergedbefore:'*)
    touch ` + sshQuote(dir) + `/${number}.range-checked
    if [ -f ` + sshQuote(dir) + `/${number}.range-miss ]; then
      printf '%s\n' '{"type":"stats","rowCount":0,"moreChanges":false}'
      exit 0
    fi ;;
esac
cat ` + sshQuote(dir) + `/"$number.json"
printf '\n%s\n' '{"type":"stats","rowCount":1,"moreChanges":false}'
`
	if err := os.WriteFile(ssh, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	configureGerritSSHFixture(t, ssh)
	t.Setenv("PMC_GERRIT_USER", "")
	t.Setenv("PMC_GERRIT_DISCOVERY", "false")
	t.Setenv("PMC_RUNTIME_DISABLED", "0")
	t.Setenv("PMC_HC_BIN", filepath.Join(dir, "absent-harness"))
	h, db, _ := testObserverService(t, execution.ScheduleReceiptsMigration, execution.ConcurrencyMigration)
	svc := loadService(db)
	watch := func() {
		t.Helper()
		if err := svc.runWatch(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	providerBaseline := time.Now().Add(-time.Minute).Unix()
	writeChange := func(n int, branch string, browserURL *string, submitted int64) {
		t.Helper()
		status, updated, approval := "NEW", providerBaseline, ""
		if submitted > 0 {
			status, updated = "MERGED", submitted
			approval = fmt.Sprintf(`{"type":"SUBM","value":1,"grantedOn":%d}`, submitted)
		}
		urlField := ""
		if browserURL != nil {
			urlField = fmt.Sprintf(`,"url":%q`, *browserURL)
		}
		row := fmt.Sprintf(`{"number":%d,"lastUpdated":%d,"project":"tools/review","branch":%q,"id":"I%040x","status":%q,"currentPatchSet":{"number":2,"revision":"%040x","approvals":[%s]}%s}`,
			n, updated, branch, n, status, n, approval, urlField)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", n)), []byte(row), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var fixtures [4]struct {
		name string
		work struct{ ID string }
		cr   ledger.Artifact
		arm  execution.Schedule
		body string
	}
	const next = "Check the original QA requirements"
	foreignURL := "https://other.example.test/review/c/tools/review/+/42"
	emptyURL := ""
	sourceURL := func(number int) *string {
		uri := fmt.Sprintf("https://review.example.test/review/c/tools/review/+/%d", number)
		return &uri
	}
	for i, name := range []string{"before-arm", "after-arm", "same-second", "cancelled"} {
		f := &fixtures[i]
		f.name = name
		n := 41 + i
		browserURL := sourceURL(n)
		if n == 42 {
			browserURL = &foreignURL
		}
		writeChange(n, "main", browserURL, 0)
		request(t, h, "POST", "/work", fmt.Sprintf(`{"title":%q,"continuation_md":%q}`, name, next), 201, &f.work)
		uri := *sourceURL(n)
		request(t, h, "POST", "/artifacts", fmt.Sprintf(`{"uri":%q,"work_id":%q,"relation":"produces"}`, uri, f.work.ID), 201, &f.cr)
		f.body = fmt.Sprintf(`{"target_kind":"work","target":%q,"when_gerrit_merged":%q,"request_id":%q}`, f.work.ID, f.cr.ID, name)
	}
	watch()
	refreshChange := func(i int) map[string]any {
		t.Helper()
		id := fixtures[i].cr.ID
		request(t, h, "POST", "/artifacts/"+id+"/refresh", "", 202, nil)
		watch()
		var item ledger.Artifact
		request(t, h, "GET", "/artifacts/"+id, "", 200, &item)
		var fields map[string]any
		if err := json.Unmarshal(item.Snapshot, &fields); err != nil || item.SyncStatus != "synced" {
			t.Fatalf("Watch did not update ordinary detail: %+v (%v)", item, err)
		}
		return fields
	}
	request(t, h, "POST", "/schedules", fixtures[1].body, 409, nil)
	for _, uri := range []*string{nil, &emptyURL} {
		writeChange(42, "main", uri, 0)
		if fields := refreshChange(1); fields["merge"] != "open" || fields["gerrit_watch_scope"] != nil {
			t.Fatalf("missing source must retain ordinary open detail without confirming it for the wait: %+v", fields)
		}
		request(t, h, "POST", "/schedules", fixtures[1].body, 409, nil)
	}
	writeChange(42, "main", sourceURL(42), 0)
	refreshChange(1)
	writeChange(43, "release", nil, 0)
	if fields := refreshChange(2); fields["branch"] != "release" || fields["gerrit_evidence_branch"] != "main" || fields["gerrit_watch_scope"] != nil {
		t.Fatalf("branch move without a source URL changed the evidence baseline or left ordinary detail stale: %+v", fields)
	}
	writeChange(43, "release", sourceURL(43), 0)
	if fields := refreshChange(2); fields["branch"] != "release" || fields["gerrit_watch_scope"] == nil {
		t.Fatalf("open branch move did not establish fresh Watch detail: %+v", fields)
	}
	nextSecond := func() int64 {
		second := time.Now().Truncate(time.Second).Add(time.Second)
		time.Sleep(time.Until(second))
		return second.Unix()
	}
	before := nextSecond()
	writeChange(41, "main", sourceURL(41), before)
	nextSecond()
	for i := range fixtures {
		f := &fixtures[i]
		request(t, h, "POST", "/schedules", f.body, 201, &f.arm)
		if f.arm.State != "active" || f.arm.TimingSpec != f.cr.ID {
			t.Fatalf("%s: wrong arm receipt: %+v", f.name, f.arm)
		}
	}
	request(t, h, "POST", "/schedules/"+fixtures[3].arm.ID+"/cancel", `{"revision":1}`, 200, nil)
	same, err := time.Parse(time.RFC3339Nano, fixtures[2].arm.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	writeChange(43, "release", sourceURL(43), same.Unix())
	post := nextSecond()
	assertStillWaiting := func() {
		t.Helper()
		var arm execution.Schedule
		request(t, h, "GET", "/schedules/"+fixtures[1].arm.ID, "", 200, &arm)
		if arm.State != "active" || arm.Revision != fixtures[1].arm.Revision || arm.LatestRun != nil {
			t.Fatalf("conflicting detail changed the original wait: %+v", arm)
		}
	}
	for _, uri := range []*string{&foreignURL, nil, &emptyURL} {
		writeChange(42, "main", uri, post)
		if fields := refreshChange(1); fields["merge"] != "merged" || fields["gerrit_watch_scope"] != nil || fields["gerrit_merged_at"] != nil {
			t.Fatalf("unconfirmed instance must retain ordinary merged detail without confirming it for the wait: %+v", fields)
		}
		assertStillWaiting()
	}
	writeChange(42, "release", sourceURL(42), post)
	for range 2 {
		if fields := refreshChange(1); fields["branch"] != "release" || fields["gerrit_merged_at"] != nil {
			t.Fatalf("terminal branch change was not confined to display: %+v", fields)
		}
		assertStillWaiting()
	}
	writeChange(42, "main", sourceURL(42), post)
	indexMiss := filepath.Join(dir, "42.range-miss")
	if err := os.WriteFile(indexMiss, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if fields := refreshChange(1); fields["merge"] != "merged" || fields["gerrit_merged_at"] != nil {
		t.Fatalf("index mismatch must retain ordinary merged detail without confirming the merge time: %+v", fields)
	}
	assertStillWaiting()
	if err := os.Remove(indexMiss); err != nil {
		t.Fatal(err)
	}
	writeChange(44, "release", sourceURL(44), post)
	if fields := refreshChange(3); fields["branch"] != "release" || fields["merge"] != "merged" {
		t.Fatalf("move and merge between polls left ordinary Watch stale: %+v", fields)
	}
	refresh := func() {
		t.Helper()
		for _, f := range fixtures {
			request(t, h, "POST", "/artifacts/"+f.cr.ID+"/refresh", "", 202, nil)
		}
		watch()
	}
	refresh()
	if _, err := os.Stat(filepath.Join(dir, "42.range-checked")); err != nil {
		t.Fatalf("Watch did not check the index for the active wait: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "44.range-checked")); !os.IsNotExist(err) {
		t.Fatalf("Watch checked the index without an outstanding wait: %v", err)
	}
	for i, state := range []string{"completed", "completed", "active", "cancelled"} {
		f := fixtures[i]
		var got execution.Schedule
		request(t, h, "GET", "/schedules/"+f.arm.ID, "", 200, &got)
		if got.State != state || got.LatestRun != nil {
			t.Fatalf("%s: want %s before dispatch, got %+v", f.name, state, got)
		}
		if i == 0 && (got.MergeWaitOutcome == nil || got.MergeWaitOutcome.Reason != "merged_before_arm" ||
			got.MergeWaitOutcome.ArtifactID != f.cr.ID || got.MergeWaitOutcome.MergeSource != "ssh_submit_approval") {
			t.Fatalf("pre-arm outcome lost its proof: %+v", got.MergeWaitOutcome)
		}
		if (i == 1) != (got.MergeFollowupState == "queued") {
			t.Fatalf("%s: found wrong queued state: %+v", f.name, got)
		}
	}
	postFixture := fixtures[1]
	path := "/schedules/" + postFixture.arm.ID
	request(t, h, "PATCH", path, `{"revision":1,"state":"paused"}`, 409, nil)
	svc = loadService(db)
	refresh()
	var replay execution.Schedule
	request(t, h, "POST", "/schedules", postFixture.body, 201, &replay)
	if replay.Revision != postFixture.arm.Revision || replay.ID != postFixture.arm.ID {
		t.Fatalf("creation retry changed its receipt: %+v", replay)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := execution.Start(ctx, db, WatchesGerritChange)
	t.Cleanup(func() { cancel(); <-done })
	var settled execution.Schedule
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		request(t, h, "GET", path, "", 200, &settled)
		if settled.LatestRun != nil && settled.LatestRun.Status == "finished" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if settled.MergeFollowupState != "handled" || settled.LatestRun == nil || settled.Revision != 2 {
		t.Fatalf("Watch did not settle original queued input: %+v", settled)
	}
	var run execution.Run
	request(t, h, "GET", "/runs/"+settled.LatestRun.ID, "", 200, &run)
	var checkpoint struct{ Summary, Next string }
	if err := json.Unmarshal(run.Checkpoint, &checkpoint); err != nil || run.Profile != "pmc-readonly" ||
		run.WorkID != postFixture.work.ID || run.ExecutionRef != "" || run.SessionID != "" ||
		checkpoint.Next != next || !strings.Contains(checkpoint.Summary, postFixture.cr.URI) {
		t.Fatalf("wrong original Work receipt: %+v (%+v, %v)", run, checkpoint, err)
	}
	var all struct{ Items []execution.Run }
	request(t, h, "GET", "/runs", "", 200, &all)
	if len(all.Items) != 1 || all.Items[0].ID != run.ID {
		t.Fatalf("expected exactly one read-only receipt: %+v", all.Items)
	}
}
