package execution_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDelayedHandoffChecksLauncherAtExecution(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	t.Setenv("PMC_LAUNCH_FIXTURE", root)
	launcher := filepath.Join(root, "worker-wrapper")
	called := filepath.Join(root, "called")
	putLaunchFixture(t, launcher, "#!/bin/sh\nexit 0\n")
	registry, _ := json.Marshal(map[string]string{"lab": launcher})
	t.Setenv("PMC_CODEX_WORKER_LAUNCHERS", string(registry))
	putLaunchFixture(t, os.Getenv("PMC_HC_BIN"), `#!/bin/sh
case "$1" in
run)
  until [ "$1" = -- ]; do shift; done
  shift
  touch "$PMC_LAUNCH_FIXTURE/entered"
  until test -f "$PMC_LAUNCH_FIXTURE/release"; do sleep 0.02; done
  "$@" >/dev/null 2>&1
  echo "$?" > "$PMC_LAUNCH_FIXTURE/status"
  echo '{"address":"t1","state":"live"}' ;;
ls) echo '{"terminals":[{"address":"t1"}]}' ;;
get) printf '{"address":"t1","state":"finished","exit_code":%s}\n' "$(cat "$PMC_LAUNCH_FIXTURE/status")" ;;
*) exit 1 ;;
esac
`)
	request(t, router, "PATCH", "/settings/models", `{"revision":0,"presets":[{"id":"wrapped","profile":"codex","model":"shared","launcher":"lab"}]}`, "", 200)
	id := request(t, router, "POST", "/runs", `{"model_preset":"wrapped","prompt":"Synthetic handoff"}`, "", 202)["id"].(string)
	release := filepath.Join(root, "release")
	startLaunchFixture(t, db, release)
	waitForLaunchFixture(t, filepath.Join(root, "entered"))
	putLaunchFixture(t, launcher, `#!/bin/sh
touch "$PMC_LAUNCH_FIXTURE/called"
`)
	putLaunchFixture(t, release, "")
	waitFor(t, func() bool {
		run := request(t, router, "GET", "/runs/"+id, "", "", 200)
		if run["status"] != "failed" {
			return false
		}
		if run["error"] != "approved Codex Worker launcher could not be verified at execution (exit 125)" || run["needs_review"] != true || run["started_at"] != nil || run["attempt"] != float64(1) {
			t.Fatalf("unexpected rejected launcher receipt: %v", run)
		}
		return true
	})
	if _, err := os.Stat(called); !os.IsNotExist(err) {
		t.Fatalf("replacement launcher was called: %v", err)
	}
}
