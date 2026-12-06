package execution

import (
	"strings"
	"testing"
)

func TestWorkerCheckpointSummaryLeadsWithResult(t *testing.T) {
	const guidance = "Use the first 1–3 sentences of --summary to answer the assignment directly with the results the user needs, key limits, and any necessary next step. Put writeback details, versions, and evidence references afterward. Keep full details on the Work."
	const originalTask = "Compare the two sample outputs."
	const recordOnly = "Only record the outcome of the original PMC execution task. Do not perform it again."
	for _, tc := range []struct {
		name       string
		attempt    int
		wantTask   bool
		wantRecord bool
	}{
		{"first attempt", 1, true, false},
		{"record only", 2, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := Run{Attempt: tc.attempt, Dispatch: Dispatch{Role: "worker", TargetKind: "work", Prompt: originalTask}}
			prompt := agentInstructions("pmc", run, nil)
			if count := strings.Count(prompt, guidance); count != 1 {
				t.Errorf("found the checkpoint writing guidance %d times, want 1", count)
			}
			if strings.Contains(prompt, originalTask) != tc.wantTask || strings.HasPrefix(prompt, recordOnly) != tc.wantRecord {
				t.Error("prompt did not preserve the original-task and record-only instructions")
			}
		})
	}
}
