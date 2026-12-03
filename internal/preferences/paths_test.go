//go:build linux || darwin

package preferences

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceDatabaseAliasesUseTheSamePublication(t *testing.T) {
	root := t.TempDir()
	actual := filepath.Join(root, "project")
	if err := os.Mkdir(actual, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "project-alias")
	if err := os.Symlink(actual, alias); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(actual, "db")
	s, err := Open(root, filepath.Join(alias, "db"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.Save("new", "wording")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0600); err != nil {
		t.Fatal(err)
	}
	viaFile := filepath.Join(root, "db-alias")
	if err := os.Symlink(db, viaFile); err != nil {
		t.Fatal(err)
	}
	s, err = Open(root, viaFile)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Read()
	if err != nil || got != stored {
		t.Fatal(got, err)
	}
}

func TestBrokenOrLinkedPublicationsAreRejected(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "db")
	s, err := Open(root, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Save("new", "sample"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReadForReply(); err == nil {
		t.Fatal("runtime accepted writable store")
	}
	files, err := filepath.Glob(filepath.Join(root, "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	dst := files[0]
	good := filepath.Join(root, "good")
	if err := os.Rename(dst, good); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(good, dst); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Read(); err == nil {
		t.Fatal("followed a linked file")
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(good, dst); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Read(); err == nil {
		t.Fatal("accepted multiply linked file")
	}
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(strings.Repeat("a", MaxBytes+1)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Read(); err == nil {
		t.Fatal("accepted malformed or oversized file")
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	linked, err := Open(alias, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = linked.Read(); err == nil {
		t.Fatal("followed a linked store directory")
	}
}
