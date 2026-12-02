package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// RunReview contains read-only evidence for a failed Run with no Checkpoint.
type RunReview struct {
	ProjectsCreated []projectCreation       `json:"projects_created"`
	Cause           *historicalChannelError `json:"cause,omitempty"`
}

type projectCreation struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	RecordedAt string `json:"recorded_at"`
}

type historicalChannelError struct {
	Attempt  int    `json:"attempt"`
	Command  string `json:"command"`
	Endpoint string `json:"endpoint"`
	Reason   string `json:"reason"`
	Source   string `json:"source"`
}

func hasMissingCheckpoint(run Run) bool {
	return run.Status == "failed" && run.EndedAt != "" && run.slot == "" && len(run.Checkpoint) == 0 &&
		(run.Error == closedWithoutCheckpoint || strings.HasPrefix(run.Error, closedWithoutCheckpoint+"; reminder unavailable:"))
}

func reviewHistoricalRun(ctx context.Context, db *sql.DB, run Run) (*RunReview, error) {
	review := &RunReview{ProjectsCreated: []projectCreation{}}
	// Mission creation and its actor are saved together. A name match, a
	// selected project, and a successful process exit are not creation evidence.
	projects, err := scanList(ctx, db, `SELECT a.object_id, a.summary, a.created_at
		FROM activity a JOIN missions m ON m.id=a.object_id AND m.kind='project'
		WHERE a.kind='mission.created' AND a.actor=? ORDER BY a.id`, func(row scanner) (projectCreation, error) {
		var p projectCreation
		err := row.Scan(&p.ID, &p.Title, &p.RecordedAt)
		return p, err
	}, run.ID)
	if err != nil {
		return nil, err
	}
	if len(projects) > 0 {
		review.ProjectsCreated = projects
	}
	review.Cause, err = historicalCodexCause(ctx, db, run)
	return review, err
}

func historicalCodexCause(ctx context.Context, db *sql.DB, run Run) (*historicalChannelError, error) {
	host, _ := os.Hostname()
	if host == "" || run.Profile != "codex" || run.ExecutionHost != host || run.SessionID == "" || run.Attempt < 1 || run.Attempt > 2 {
		return nil, nil
	}
	session, err := getSession(ctx, db, run.SessionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if session.Host != host || session.Harness != "codex" || !filepath.IsAbs(session.StoreRef) || !codexThreadID.MatchString(session.NativeID) {
		return nil, nil
	}

	// started_at belongs to the latest attempt and may be filled after the
	// tool runs. Activity records predate each launch and survive upgrades.
	bounds, err := scanList(ctx, db, `SELECT kind, created_at FROM activity WHERE object_id=?
		AND kind IN ('run.starting','run.checkpoint_reminder') ORDER BY id LIMIT 3`, func(row scanner) (attemptBoundary, error) {
		var b attemptBoundary
		err := row.Scan(&b.kind, &b.stamp)
		return b, err
	}, run.ID)
	if err != nil || len(bounds) != run.Attempt {
		return nil, err
	}
	starts := make([]time.Time, len(bounds))
	expectedKinds := []string{"run.starting", "run.checkpoint_reminder"}
	var previous time.Time
	for i, b := range bounds {
		t, err := time.Parse(time.RFC3339Nano, b.stamp)
		if b.kind != expectedKinds[i] || err != nil || !t.After(previous) {
			return nil, nil
		}
		starts[i] = t
		previous = t
	}
	end, err := time.Parse(time.RFC3339Nano, run.EndedAt)
	if err != nil || !end.After(previous) {
		return nil, nil
	}

	type shellCall struct {
		attempt  int
		started  time.Time
		commands map[string]bool
	}
	calls := map[string]shellCall{}
	var cause *historicalChannelError
	scanCodexRollout(session.StoreRef, session.NativeID, func(event rolloutItem) {
		t, err := time.Parse(time.RFC3339Nano, event.Timestamp)
		if err != nil || t.Before(starts[0]) || !t.Before(end) || ctx.Err() != nil {
			return
		}
		attempt := 1
		if len(bounds) == 2 && !t.Before(starts[1]) {
			attempt = 2
		}
		p := event.Payload
		switch p.Type {
		case "function_call":
			if isCodexShell(p.Name) {
				if commands := historicalPMCCommands(p.Arguments); len(commands) > 0 {
					calls[p.CallID] = shellCall{attempt, t, commands}
				}
			}
		case "function_call_output":
			call, ok := calls[p.CallID]
			delete(calls, p.CallID)
			if ok && call.attempt == attempt && !t.Before(call.started) {
				if parsed := parseHistoricalChannelError(p.Output, call.commands); parsed != nil &&
					(cause == nil || parsed.Command == "checkpoint" || cause.Command != "checkpoint") {
					parsed.Attempt = attempt
					cause = parsed
				}
			}
		}
	})
	return cause, ctx.Err()
}

type attemptBoundary struct{ kind, stamp string }

var historicalPMC = regexp.MustCompile(`(?:^|[;&|\n])[ \t]*(?:pmc|/[^\t "'"\n;&|]+/pmc|'[^'\n]*/pmc'|"[^"\n]*/pmc")[ \t]+(context|checkpoint)\b`)

func historicalPMCCommands(arguments string) map[string]bool {
	var input struct {
		Cmd     string `json:"cmd"`
		Command string `json:"command"`
	}
	if json.Unmarshal([]byte(arguments), &input) != nil {
		return nil
	}
	commands := map[string]bool{}
	for _, match := range historicalPMC.FindAllStringSubmatch(input.Cmd+"\n"+input.Command, -1) {
		commands[match[1]] = true
	}
	return commands
}

var historicalFailure = regexp.MustCompile(`^could not reach the PMC server: (Get|Post) "([^"\\]+)": dial tcp (\S+): (?:(?:socket|connect|dial): )?(operation not permitted|permission denied|connection refused|network is unreachable|no route to host|connection timed out|i/o timeout)$`)

func parseHistoricalChannelError(output string, commands map[string]bool) *historicalChannelError {
	var cause *historicalChannelError
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		message, human := strings.CutPrefix(line, "pmc: ")
		if human {
			var valid bool
			message, valid = strings.CutSuffix(message, " (connection_failed)")
			if !valid {
				continue
			}
		} else if strings.HasPrefix(line, "{") {
			var envelope struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(line), &envelope) != nil || envelope.Error.Code != "connection_failed" {
				continue
			}
			message = envelope.Error.Message
		} else {
			continue
		}
		parts := historicalFailure.FindStringSubmatch(message)
		if parts == nil {
			continue
		}
		address, err := url.Parse(parts[2])
		if err != nil || (address.Scheme != "http" && address.Scheme != "https") ||
			address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" {
			continue
		}
		if _, _, err := net.SplitHostPort(parts[3]); err != nil {
			continue
		}
		command := "context"
		if parts[1] == "Post" {
			command = "checkpoint"
		}
		if commands[command] && strings.HasSuffix(address.Path, "/api/v1/"+command) &&
			(cause == nil || command == "checkpoint" || cause.Command != "checkpoint") {
			cause = &historicalChannelError{Command: command, Endpoint: address.Host, Reason: parts[4], Source: "codex_rollout"}
		}
	}
	return cause
}
