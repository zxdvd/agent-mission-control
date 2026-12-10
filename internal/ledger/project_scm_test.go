package ledger

import (
	"reflect"
	"testing"
)

func TestProjectSCMChangesUseConfirmedReviewAndBase(t *testing.T) {
	approved := `{"provider":"gitlab","merge":"open","revision":"head","base_revision":"base","review":"approved","approvals":{"approved":true},"feedback":[]}`
	unavailable := `{"provider":"gitlab","merge":"open","revision":"head","base_revision":"base","review":"pending","approvals":{}}`
	pending := `{"provider":"gitlab","merge":"open","revision":"head","base_revision":"base","review":"pending","approvals":{"approved":false},"feedback":[]}`
	rebased := `{"provider":"gitlab","merge":"open","revision":"head","base_revision":"next-base","review":"approved","approvals":{"approved":true},"feedback":[]}`
	oldReview := `{"provider":"gitlab","merge":"open","revision":"head","base_revision":"base","review":"feedback","approvals":{"approved":false},"feedback":[{"key":"old-note","kind":"comment","resolvable":true,"position":{"head_sha":"old-head"}}]}`
	for _, tt := range []struct {
		name, before, after string
		want                []string
	}{
		{"approval unavailable", approved, unavailable, nil},
		{"approval readable again", unavailable, approved, nil},
		{"confirmed withdrawal", approved, pending, []string{"review"}},
		{"base changed", approved, rebased, []string{"revision"}},
		{"old head review", pending, oldReview, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before, err := readSnapshot([]byte(tt.before))
			if err != nil {
				t.Fatal(err)
			}
			after, err := readSnapshot([]byte(tt.after))
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := projectSCMChanges(before, after); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("project wake changes %v, want %v", got, tt.want)
			}
		})
	}
}
