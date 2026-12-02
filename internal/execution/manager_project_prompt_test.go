package execution_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerPromptPointsToProjectCommands(t *testing.T) {
	db, router, root := projectCWDRouter(t)
	cliPath := filepath.Join(root, "pmc client")
	if err := os.WriteFile(cliPath, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PMC_CLI_BIN", cliPath)
	const capture = `#!/bin/sh
for last do :; done
printf '%s' "$last" > "$PMC_CWD_FIXTURE/$PMC_CWD_FIXTURE_RUN.prompt"
`
	if err := os.WriteFile(os.Getenv("PMC_CODEX_BIN"), []byte(capture), 0700); err != nil {
		t.Fatal(err)
	}
	run := request(t, router, "POST", "/runs", `{"target_kind":"manager","prompt":"Review the roadmap","profile":"codex"}`, "", 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	var prompt string
	waitFor(t, func() bool {
		data, err := os.ReadFile(filepath.Join(root, strings.ToLower(run)+".prompt"))
		prompt = string(data)
		return err == nil && strings.Contains(prompt, "Review the roadmap")
	})
	for _, command := range []string{"project list", "project get PROJECT_ID", "run dispatch --help"} {
		if !strings.Contains(prompt, "'"+cliPath+"' "+command) {
			t.Errorf("Manager instructions omitted discoverable command %q:\n%s", command, prompt)
		}
	}
}
