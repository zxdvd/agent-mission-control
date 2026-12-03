//go:build linux || darwin

package preferences

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTwoEditorsCannotReplaceTheSameRevision(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, filepath.Join(t.TempDir(), "pmc.db"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Save("new", "先列结论")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for _, text := range []string{"先列风险", "先列依据"} {
		go func() {
			_, err := s.Save(first.Revision, text)
			results <- err
		}()
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) {
		t.Fatalf("concurrent edits: %v / %v", a, b)
	}
	got, err := s.Read()
	if err != nil || !strings.HasPrefix(got.Text, "先列") || got.Text == first.Text {
		t.Fatalf("read = %+v, %v", got, err)
	}
	cleared, err := s.Save(got.Revision, "")
	if err != nil || cleared.Text != "" {
		t.Fatal(cleared, err)
	}
	if _, err = s.Save("new", "stale"); err == nil {
		t.Fatal("clear reused the creation revision")
	}
	other, err := Open(dir, filepath.Join(t.TempDir(), "pmc.db"))
	if err != nil {
		t.Fatal(err)
	}
	snap, err := other.Read()
	if err != nil || snap.Revision != "new" || snap.Text != "" {
		t.Fatal(snap, err)
	}
}
