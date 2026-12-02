package managerchat_test

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerchat"
)

func TestConversationWorkFactsReportOpenChangeBeyondTheArtifactPreview(t *testing.T) {
	inputs := make(chan json.RawMessage, 1)
	db, chat, router := openChat(t, filepath.Join(t.TempDir(), "pmc.db"), managerchat.Config{
		ResolveFocus: managerchat.ResolveFocus,
		LoadFacts:    managerchat.LoadFacts,
		Reasoner: reasonerFunc(func(_ context.Context, input managerchat.ReasoningInput) (managerchat.Decision, error) {
			inputs <- input.Facts
			return managerchat.Decision{Kind: managerchat.ReplyDecision, Reply: "I read the saved evidence."}, nil
		}),
	})
	var work struct{ ID string }
	chatRequest(t, router, "POST", "/work", `{"title":"Release package","status":"open"}`, 201, &work)
	artifacts := make([]ledger.Artifact, 8)
	now := time.Now().UTC()
	for index := range artifacts {
		relation := "produces"
		if index == 7 {
			relation = "related"
		}
		uri := fmt.Sprintf("https://gitlab.example.invalid/team/app/-/merge_requests/%d", 701+index)
		chatRequest(t, router, "POST", "/artifacts", fmt.Sprintf(`{"work_id":%q,"relation":%q,"uri":%q,"title":%q}`,
			work.ID, relation, uri, fmt.Sprintf("Release change %d", index+1)), 201, &artifacts[index])
		merge := "merged"
		if index == 0 {
			merge = "open"
		}
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := ledger.MergeDiscoveryEvidence(t.Context(), tx, artifacts[index].ID, ledger.DiscoveryEvidence{Merge: merge, UpdatedAt: now}); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var canary ledger.Verification
	chatRequest(t, router, "POST", "/verifications", fmt.Sprintf(`{"kind":"deployment","target_refs":[%q],"environment":"canary",
		"verdict":"confirmed","summary":"Canary deployment for one MR","evidence_refs":["fixture:canary-receipt"]}`, artifacts[1].ID), 201, &canary)

	type workEvidence struct {
		ID                   string
		ArtifactIDs          []string `json:"linked_artifact_ids"`
		ArtifactIDsTruncated bool     `json:"linked_artifact_ids_truncated"`
		Artifacts            struct {
			Total      int
			SCM        struct{ Total, Merged, Open, Unknown int }
			ByRelation map[string]struct {
				Total int
				SCM   struct{ Total, Merged, Open, Unknown int }
			} `json:"by_relation"`
			NonRelatedExplicitLinks struct {
				Total int
				SCM   struct{ Total, Merged, Open, Unknown int }
			} `json:"non_related_explicit_links"`
			Preview          []struct{ ID, Merge string }
			PreviewTruncated bool `json:"preview_truncated"`
			OpenPreview      []struct {
				ID, Merge  string
				Relations  []string
				Source     string `json:"merge_source"`
				ObservedAt string `json:"merge_evidence_at"`
			} `json:"open_preview"`
		} `json:"linked_artifacts"`
		Stages struct {
			DeploymentCount           int `json:"deployment_count"`
			AcceptanceCount           int `json:"acceptance_count"`
			WorkTargetAcceptanceCount int `json:"work_target_acceptance_count"`
			Preview                   []struct {
				ID, Kind, Target, Environment, Verdict, Summary string
				TargetKind                                      string `json:"target_kind"`
			}
		} `json:"recorded_stage_evidence"`
	}
	decodeWork := func(raw json.RawMessage) workEvidence {
		t.Helper()
		var facts struct{ Work []workEvidence }
		if err := json.Unmarshal(raw, &facts); err != nil {
			t.Fatal(err)
		}
		if len(facts.Work) != 1 || facts.Work[0].ID != work.ID {
			t.Fatalf("missing scoped Work facts: %s", raw)
		}
		return facts.Work[0]
	}
	assertFacts := func(raw json.RawMessage) {
		t.Helper()
		fact := decodeWork(raw)
		got := fact.Artifacts
		if got.Total != 8 || got.SCM.Total != 8 || got.SCM.Merged != 7 || got.SCM.Open != 1 || got.SCM.Unknown != 0 ||
			got.ByRelation["produces"].Total != 7 || got.ByRelation["produces"].SCM.Merged != 6 || got.ByRelation["produces"].SCM.Open != 1 ||
			got.ByRelation["related"].Total != 1 {
			t.Fatalf("full linked lifecycle and relationship scopes must survive a bounded preview: %s", raw)
		}
		if got.NonRelatedExplicitLinks.Total != 7 || got.NonRelatedExplicitLinks.SCM.Merged != 6 || got.NonRelatedExplicitLinks.SCM.Open != 1 {
			t.Fatalf("excluding related-only links still leaves the open change: %s", raw)
		}
		if len(got.Preview) != 4 || !got.PreviewTruncated || slices.ContainsFunc(got.Preview, func(row struct{ ID, Merge string }) bool {
			return row.ID == artifacts[0].ID || row.Merge != "merged"
		}) {
			t.Fatalf("the four merged preview rows should remain explicitly incomplete: %s", raw)
		}
		if len(fact.ArtifactIDs) != len(got.Preview) || !fact.ArtifactIDsTruncated {
			t.Fatalf("existing consumers need the same four IDs with an explicit truncation signal: %s", raw)
		}
		for i, row := range got.Preview {
			if fact.ArtifactIDs[i] != row.ID {
				t.Fatalf("the legacy preview changed membership or order: %s", raw)
			}
		}
		if len(got.OpenPreview) != 1 || got.OpenPreview[0].ID != artifacts[0].ID || got.OpenPreview[0].Merge != "open" ||
			got.OpenPreview[0].Source != "discovery" || got.OpenPreview[0].ObservedAt == "" || !slices.Equal(got.OpenPreview[0].Relations, []string{"produces"}) {
			t.Fatalf("the older open change must remain visible with its scope, source and time: %s", raw)
		}
		stages := fact.Stages
		if stages.DeploymentCount != 1 || stages.AcceptanceCount != 0 || stages.WorkTargetAcceptanceCount != 0 || len(stages.Preview) != 1 || stages.Preview[0].ID != canary.ID ||
			stages.Preview[0].Kind != "deployment" || stages.Preview[0].TargetKind != "artifact" || stages.Preview[0].Target != artifacts[1].ID ||
			stages.Preview[0].Verdict != "confirmed" || stages.Preview[0].Environment != "canary" {
			t.Fatalf("one recorded canary deployment cannot establish Work acceptance or deployment of the other changes: %s", raw)
		}
	}
	runningChat(t, chat)
	turn := sendTurn(t, router, "work-lifecycle-preview", fmt.Sprintf("%s 的合并、灰度和实际验收分别到哪了？", work.ID))
	waitTurn(t, router, turn.ID, "answered")
	assertFacts(<-inputs)
	var history page
	chatRequest(t, router, "GET", "/manager/chat?include_facts=true", "", 200, &history)
	assertFacts(history.Facts)

	chatRequest(t, router, "POST", "/work/"+work.ID+"/artifacts/"+artifacts[1].ID, `{"relation":"covers"}`, 200, nil)
	chatRequest(t, router, "POST", "/artifacts", fmt.Sprintf(`{"work_id":%q,"relation":"reference","uri":"https://docs.example.invalid/release"}`, work.ID), 201, nil)
	chatRequest(t, router, "POST", "/artifacts", fmt.Sprintf(`{"work_id":%q,"uri":"https://gitlab.example.invalid/team/app/-/merge_requests/799"}`, work.ID), 201, nil)
	var hidden ledger.Artifact
	chatRequest(t, router, "POST", "/artifacts", fmt.Sprintf(`{"work_id":%q,"uri":"https://gitlab.example.invalid/team/app/-/merge_requests/800"}`, work.ID), 201, &hidden)
	chatRequest(t, router, "PATCH", "/artifacts/"+hidden.ID, `{"hidden":true}`, 200, nil)
	chatRequest(t, router, "POST", "/verifications", fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"environment":"canary",
		"summary":"One change passed the acceptance check","verdict":"passed"}`, artifacts[1].ID), 201, nil)
	chatRequest(t, router, "GET", "/manager/chat?include_facts=true", "", 200, &history)
	fact := decodeWork(history.Facts)
	if fact.Artifacts.Total != 10 || fact.Artifacts.SCM.Total != 9 || fact.Artifacts.SCM.Unknown != 1 || fact.Artifacts.SCM.Open != 1 ||
		fact.Artifacts.ByRelation["produces"].Total != 8 || fact.Artifacts.ByRelation["covers"].Total != 1 ||
		fact.Artifacts.ByRelation["reference"].Total != 1 || fact.Artifacts.ByRelation["reference"].SCM.Total != 0 ||
		fact.Artifacts.NonRelatedExplicitLinks.Total != 9 || fact.Artifacts.NonRelatedExplicitLinks.SCM.Total != 8 ||
		fact.Stages.AcceptanceCount != 1 || fact.Stages.WorkTargetAcceptanceCount != 0 {
		t.Fatalf("visible association totals must deduplicate artifacts and scoped acceptance must stay tied to the MR: %s", history.Facts)
	}
	var directAcceptance ledger.Verification
	fullSummary := strings.Repeat("验", 600)
	chatRequest(t, router, "POST", "/verifications", fmt.Sprintf(`{"kind":"acceptance","target_refs":[%q],"environment":"canary",
		"summary":%q,"verdict":"failed"}`, work.ID, fullSummary), 201, &directAcceptance)
	chatRequest(t, router, "GET", "/manager/chat?include_facts=true", "", 200, &history)
	fact = decodeWork(history.Facts)
	if fact.Stages.AcceptanceCount != 2 || fact.Stages.WorkTargetAcceptanceCount != 1 ||
		!slices.ContainsFunc(fact.Stages.Preview, func(stage struct {
			ID, Kind, Target, Environment, Verdict, Summary string
			TargetKind                                      string `json:"target_kind"`
		}) bool {
			return stage.ID == directAcceptance.ID && stage.Kind == "acceptance" && stage.TargetKind == "work" &&
				stage.Target == work.ID && stage.Environment == "canary" && stage.Verdict == "failed" && len([]rune(stage.Summary)) == 500
		}) {
		t.Fatalf("direct Work acceptance should preserve its target, environment and verdict with a bounded summary: %s", history.Facts)
	}
	var detail struct {
		Progress struct {
			Stages []struct{ ID, Summary string }
		}
	}
	chatRequest(t, router, "GET", "/work/"+work.ID, "", 200, &detail)
	if !slices.ContainsFunc(detail.Progress.Stages, func(stage struct{ ID, Summary string }) bool {
		return stage.ID == directAcceptance.ID && stage.Summary == fullSummary
	}) {
		t.Fatalf("Work detail lost the complete acceptance record: %+v", detail.Progress.Stages)
	}
}
