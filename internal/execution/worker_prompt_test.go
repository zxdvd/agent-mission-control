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
			for _, step := range []string{
				"If the current context supplies the assignment and all necessary facts, complete it directly.",
				"If the result only needs to be reported for this run, use the checkpoint below.",
				"If the user explicitly asks for a result on the Work, use 'pmc' update add --kind result --summary 'actual result' --json and verify the returned record before checkpointing.",
				"Read further records or command help only to resolve a missing fact, a resumed handoff, or a command error that affects this assignment.",
			} {
				if strings.Contains(prompt, step) != tc.wantTask {
					t.Errorf("unexpected first-attempt guidance %q", step)
				}
			}
			if strings.Contains(prompt, originalTask) != tc.wantTask || strings.HasPrefix(prompt, recordOnly) != tc.wantRecord {
				t.Error("prompt did not preserve the original-task and record-only instructions")
			}
		})
	}
}
