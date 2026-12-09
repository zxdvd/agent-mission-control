//go:build linux || darwin

package execution

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"reflect"
	"regexp"
	"strconv"

	"golang.org/x/sys/unix"
)

var usageRunID = regexp.MustCompile(`^R_[0-9a-f]{16}$`)

// Read the current attempt's private stdout capture. Session history spans
// runs, and older Codex captures without a stdout marker may include stderr.
func readCodexUsage(cfg runtimeConfig, run Run) *codexUsage {
	if run.Profile != "codex" || run.Role != "worker" || run.ExecutionHost == "" || run.ExecutionHost != cfg.host ||
		run.ExecutionRef == "" || run.Attempt < 1 || run.EndedAt == "" || attemptMayBeActive(run) || !usageRunID.MatchString(run.ID) {
		return nil
	}
	root, err := os.Open(cfg.dir)
	if err != nil {
		return nil
	}
	defer root.Close()

	const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	runDir, err := unix.Openat(int(root.Fd()), run.ID, dirFlags, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(runDir)
	attempt, err := unix.Openat(runDir, strconv.Itoa(run.Attempt), dirFlags, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(attempt)

	marker := openUsageFile(attempt, "started")
	if marker == nil {
		return nil
	}
	defer marker.Close()
	kind, err := io.ReadAll(io.LimitReader(marker, int64(len(codexStdoutMarker)+1)))
	if err != nil || string(kind) != codexStdoutMarker {
		return nil
	}
	evidence := openUsageFile(attempt, "evidence.jsonl")
	if evidence == nil {
		return nil
	}
	defer evidence.Close()

	// Capture is normally a handful of lines. A truncated read cannot rule
	// out a conflicting completion, so publish counts only after reaching EOF.
	limit := &io.LimitedReader{R: evidence, N: (1 << 20) + 1}
	events := bufio.NewScanner(limit)
	var usage *codexUsage
	for events.Scan() {
		var event struct {
			Type  string          `json:"type"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(events.Bytes(), &event) != nil || event.Type != "turn.completed" {
			continue
		}
		var counts codexUsage
		if json.Unmarshal(event.Usage, &counts) != nil || !counts.valid() {
			return nil
		}
		if usage != nil && !reflect.DeepEqual(*usage, counts) {
			return nil
		}
		usage = &counts
	}
	if events.Err() != nil || limit.N == 0 {
		return nil
	}
	return usage
}

func openUsageFile(dir int, name string) *os.File {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 {
		unix.Close(fd)
		return nil
	}
	return os.NewFile(uintptr(fd), name)
}
