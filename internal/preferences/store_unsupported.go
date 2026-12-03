//go:build !linux && !darwin

package preferences

import "errors"

var unsupported = errors.New("host-managed preferences require Linux or macOS")

func (Store) Read() (Snapshot, error)               { return Snapshot{}, unsupported }
func (Store) ReadForReply() (Snapshot, error)       { return Snapshot{}, unsupported }
func (Store) Save(string, string) (Snapshot, error) { return Snapshot{}, unsupported }
