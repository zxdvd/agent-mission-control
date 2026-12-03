// Package preferences stores host-managed wording preferences for Work replies.
package preferences

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/zxdvd/agent-mission-control/internal/platform"
	"path/filepath"
)

const MaxBytes = 8192
const header = "<!-- pmc revision: "

type Snapshot struct {
	Revision string `json:"revision"`
	Text     string `json:"text"`
}
type Store struct{ dir, name string }

func Open(dir, database string) (Store, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return Store{}, errors.New("preferences directory must be a clean absolute directory")
	}
	db, err := platform.CanonicalDatabasePath(database)
	if err != nil {
		return Store{}, err
	}
	return Store{dir, fmt.Sprintf("%x.md", sha256.Sum256([]byte(db)))}, nil
}
