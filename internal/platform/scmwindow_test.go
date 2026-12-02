package platform

import (
	"path/filepath"
	"testing"
)

func TestSCMDiscoveryLifecycleAuthority(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "lifecycle.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const same = "2026-12-01T12:00:00.001000000Z"
	const older = "2026-12-01T12:00:00.000999999Z"
	const newer = "2026-12-01T12:00:00.001000001Z"
	for _, tc := range []struct {
		name, list, listedAt string
		detail, detailedAt   string
		canUseDetail         bool
	}{
		{"Discovery only", "merged", same, "", "", false},
		{"Newer merge", "merged", newer, "open", same, false},
		{"Newer activity in same lifecycle", "open", newer, "open", same, false},
		{"Equal conflicting", "merged", same, "open", same, false},
		{"Equal matching", "merged", same, "merged", same, true},
		{"Older conflicting", "merged", older, "open", same, true},
		{"Undated listing", "merged", "", "open", same, true},
		{"Unknown detail lifecycle", "merged", older, "unknown", same, false},
		{"No listing metadata", "", "", "open", same, true},
		{"Legacy detail time", "merged", "2026-12-01T12:00:00Z", "open", "2026-12-01T12:00:00.000000000Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got bool
			err := db.QueryRow(`WITH artifact(snapshot_json,external_updated_at) AS
				(SELECT json_object('discovered_merge',?,'discovered_merge_updated_at',?,'merge',?),?)
				SELECT (`+SCMActionDetailActivitySQL("artifact")+`) IS NOT NULL FROM artifact`,
				tc.list, tc.listedAt, tc.detail, tc.detailedAt).Scan(&got)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.canUseDetail {
				t.Fatalf("automatic detail proof = %t, want %t", got, tc.canUseDetail)
			}
		})
	}
}
