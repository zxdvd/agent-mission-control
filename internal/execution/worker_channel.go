package execution

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/executionchannel"
)

var codexThreadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Codex can return a sandbox-denied tool result to the model without emitting
// a command item to exec --json. Its own thread file still records that result.
func (c runtimeConfig) codexWorkerRolloutError(r Run, threadID string) string {
	if r.contextHash == "" {
		return ""
	}
	shellCalls := map[string]bool{}
	var cause string
	scanCodexRollout(c.store("codex"), threadID, func(event rolloutItem) {
		item := event.Payload
		switch item.Type {
		case "function_call":
			if isCodexShell(item.Name) {
				shellCalls[item.CallID] = true
			}
		case "function_call_output":
			if shellCalls[item.CallID] {
				delete(shellCalls, item.CallID)
				if reason := workerChannelError(c.server, r.contextHash, item.Output); reason != "" {
					cause = reason
				}
			}
		}
	})
	return cause
}

type rolloutItem struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type      string `json:"type"`
		Name      string `json:"name"`
		CallID    string `json:"call_id"`
		Arguments string `json:"arguments"`
		Output    string `json:"output"`
	} `json:"payload"`
}

func isCodexShell(name string) bool {
	return name == "exec_command" || name == "shell_command" || name == "shell"
}

func scanCodexRollout(store, threadID string, visit func(rolloutItem)) {
	if !codexThreadID.MatchString(threadID) {
		return
	}
	root, err := os.OpenRoot(filepath.Join(store, "sessions"))
	if err != nil {
		return
	}
	defer root.Close()
	paths, err := fs.Glob(root.FS(), "*/*/*/rollout-*-"+threadID+".jsonl")
	if err != nil || len(paths) != 1 {
		return
	}
	info, err := root.Stat(paths[0])
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	file, err := root.Open(paths[0])
	if err != nil {
		return
	}
	defer file.Close()

	const recentBytes = 8 << 20
	var offset int64
	if info.Size() > recentBytes {
		offset = info.Size() - recentBytes
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			return
		}
	}
	scan := bufio.NewScanner(io.LimitReader(file, recentBytes))
	scan.Buffer(make([]byte, 64<<10), recentBytes)
	if offset != 0 {
		scan.Scan() // Discard the potentially partial first record.
	}
	for scan.Scan() {
		var event rolloutItem
		if json.Unmarshal(scan.Bytes(), &event) == nil && event.Type == "response_item" && event.Payload.CallID != "" {
			visit(event)
		}
	}
}

func workerChannelError(server, contextHash, output string) string {
	scope := executionchannel.Scope(contextHash, server)
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 5 || fields[0] != executionchannel.NetworkFailure || fields[1] != scope {
			continue
		}
		command, operation, errno := fields[2], fields[3], fields[4]
		if (command != "context" && command != "checkpoint") || (operation != "socket" && operation != "connect" && operation != "dial") {
			continue
		}
		var cause, next string
		switch errno {
		case "EPERM":
			cause, next = "operation not permitted", "Check the Worker's sandbox network policy for the configured PMC endpoint"
		case "EACCES":
			cause, next = "permission denied", "Check the Worker's sandbox network policy for the configured PMC endpoint"
		case "ECONNREFUSED":
			cause, next = "connection refused", "Check that PMC is listening on the configured address"
		case "ENETUNREACH":
			cause, next = "network is unreachable", "Check the Worker's network route to the configured PMC endpoint"
		case "EHOSTUNREACH":
			cause, next = "host is unreachable", "Check the Worker's network route to the configured PMC endpoint"
		case "ETIMEDOUT":
			cause, next = "connection timed out", "Check the PMC server and the Worker's network route"
		default:
			continue
		}
		address, err := url.Parse(strings.TrimSpace(server))
		if err != nil || address.Hostname() == "" {
			return ""
		}
		return fmt.Sprintf("Codex Worker could not run pmc %s against the PMC server at %s (%s: %s). %s, then reconcile the Run.", command, address.Host, operation, cause, next)
	}
	return ""
}
