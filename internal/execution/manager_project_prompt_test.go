package execution_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectManagerPromptDispatchesExplicitWorkerDelegationFirst(t *testing.T) {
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
	project := projectCWDRequest(t, router, "POST", "/missions", map[string]any{
		"kind": "project", "title": "Roadmap", "default_cwd": root,
	}, 201)["id"].(string)
	run := projectCWDRequest(t, router, "POST", "/runs", map[string]any{
		"target_kind": "manager", "project_id": project, "prompt": "Delegate the roadmap review to a Worker", "profile": "codex",
	}, 202)["id"].(string)
	stop := startWorker(t, db)
	defer stop()
	var prompt string
	waitFor(t, func() bool {
		data, err := os.ReadFile(filepath.Join(root, strings.ToLower(run)+".prompt"))
		prompt = string(data)
		return err == nil && strings.Contains(prompt, "Delegate the roadmap review to a Worker")
	})
	for _, instruction := range []string{
		"'" + cliPath + "' context", "dispatch the Worker first", "'" + cliPath + "' run dispatch --work",
		"If only the Work ID is missing", "'" + cliPath + "' work list --project PROJECT_ID --q QUERY --json",
		"If no Work matches and the user authorized creation", "'" + cliPath + "' work add --project PROJECT_ID --title TITLE --json", "dispatch with the returned ID",
		"--return-to-manager", "dispatch receipt", "only if a missing detail",
		"If the supplied settings lack a needed model detail", "checkpoint --summary",
	} {
		if !strings.Contains(prompt, instruction) {
			t.Errorf("project Manager prompt missing %q", instruction)
		}
	}
	for _, lookup := range []string{" --help", " project list", " project get PROJECT_ID", " run dispatch --help"} {
		if strings.Contains(prompt, "\n    '"+cliPath+"'"+lookup) {
			t.Errorf("project Manager prompt lists %q as an opening step", lookup)
		}
	}
}
