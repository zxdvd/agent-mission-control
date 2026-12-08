package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

func originReplyHandler(ctx context.Context, db *sql.DB, in ReasoningInput) (http.Handler, error) {
	origin := in.Message.origin
	switch origin {
	case "private":
		if in.privateReplies == nil {
			return nil, nil
		}
		allowed, err := in.privateReplies.AllowsReply(ctx, db, in.TurnID)
		if err != nil || !allowed {
			return nil, err
		}
	case "web":
		// An origin recorded by the authenticated Web message handler.
	default:
		return nil, nil
	}
	var drafts turnDrafts
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if r.Method != http.MethodPost {
			http.Error(w, "invalid request", 400)
			return
		}
		if r.URL.Path == "/lookup-work" {
			var args struct {
				Query   string  `json:"query"`
				Project *string `json:"project,omitempty"`
			}
			if decoder.Decode(&args) != nil || decoder.Decode(&struct{}{}) != io.EOF || !validLookup(args.Query) {
				http.Error(w, "invalid lookup", 400)
				return
			}
			matches, err := transaction(r.Context(), db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) ([]assignmentMatch, error) {
				if _, err := boundOriginReply(r.Context(), tx, in, r.Header.Get("X-PMC-Session")); err != nil {
					return nil, err
				}
				if err := checkAssignmentOrigin(r.Context(), tx, in); err != nil {
					return nil, err
				}
				lookup := in
				if args.Project != nil {
					project := strings.TrimSpace(*args.Project)
					if in.replyWorks == nil || !validLookup(project) || !strings.Contains(strings.ToLower(in.Message.Text), strings.ToLower(project)) {
						return nil, errors.New("expected a project named in this Web request")
					}
					ref, err := resolveDomainReference(r.Context(), tx, "project", project)
					if err != nil {
						return nil, err
					}
					if (in.Message.ProjectID != "" || in.Message.Focus != nil || in.Message.ReplyToTurn != "") && ref.ID != workLookupProject(in) {
						return nil, errors.New("lookup conflicts with the selected scope")
					}
					// Only this read uses the named project. Dispatch still sees the original input.
					lookup.Message.ProjectID = ref.ID
				}
				return lookupAssignments(r.Context(), tx, lookup, args.Query)
			})
			if err != nil {
				http.Error(w, "unavailable", 409)
				return
			}
			in.replyWorks.add(matches)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(matches)
			return
		}
		if r.URL.Path == "/draft" {
			var args struct {
				Candidate string `json:"candidate"`
			}
			if !in.projectDrafts || decoder.Decode(&args) != nil || decoder.Decode(&struct{}{}) != io.EOF {
				http.Error(w, "invalid draft request", 400)
				return
			}
			prior, err := boundOriginReply(r.Context(), db, in, r.Header.Get("X-PMC-Session"))
			if err != nil || prior == "" {
				http.Error(w, "unavailable", 409)
				return
			}
			if origin == "private" {
				allowed, err := in.privateReplies.AllowsReply(r.Context(), db, in.TurnID)
				if err != nil || !allowed {
					http.Error(w, "unavailable", 409)
					return
				}
			}
			_, _ = io.WriteString(w, drafts.prepare(r.Context(), db, args.Candidate))
			return
		}
		var args struct {
			Text         string   `json:"text"`
			ReplyWorkIDs []string `json:"reply_work_ids,omitempty"`
		}
		if r.URL.Path != "/reply" || decoder.Decode(&args) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "invalid reply request", 400)
			return
		}
		body := strings.TrimSpace(args.Text)
		if body == "" || len(body) > 20<<10 || utf8.RuneCountInString(body) > maxMessageRunes || strings.ContainsRune(body, 0) || containsPrivateValue(body) {
			http.Error(w, "invalid reply text", 400)
			return
		}
		ctx := r.Context()
		_, err := transaction(ctx, db, nil, func(tx *sql.Tx) (struct{}, error) {
			prior, err := boundOriginReply(ctx, tx, in, r.Header.Get("X-PMC-Session"))
			if err != nil {
				return struct{}{}, err
			}
			if prior != "" && prior != body {
				return struct{}{}, errors.New("origin reply already committed")
			}
			if origin == "private" {
				if err := in.privateReplies.QueueReply(ctx, tx, in.TurnID, body); err != nil {
					return struct{}{}, err
				}
			}
			if prior == "" {
				refs, err := json.Marshal(in.replyWorks.selectRefs(args.ReplyWorkIDs))
				if err != nil {
					return struct{}{}, err
				}
				_, err = tx.ExecContext(ctx, "UPDATE manager_chat_turns SET display_reply=?,reply_refs=?,updated_at=? WHERE id=?", body, string(refs), now(), in.TurnID)
				return struct{}{}, err
			}
			return struct{}{}, err
		})
		if err != nil {
			http.Error(w, "reply unavailable for this turn", 409)
			return
		}
		status := "visible"
		if origin == "private" {
			status, err = in.privateReplies.DeliverReply(ctx, in.TurnID)
			if err != nil {
				status = "unconfirmed"
			}
		}
		if status == "sent" || status == "visible" {
			offers := map[string][]string{}
			if in.projectDrafts {
				if ids, err := drafts.offer(ctx, db); err == nil && len(ids) > 0 {
					offers["draft_candidates"] = ids
				}
			}
			if in.deferred != nil {
				ids, err := transaction(ctx, db, &sql.TxOptions{ReadOnly: true}, func(tx *sql.Tx) ([]string, error) {
					return in.deferred.offer(ctx, tx, in, "")
				})
				if err == nil && len(ids) > 0 {
					offers["deferred_stages"] = ids
				}
			}
			if len(offers) > 0 {
				encoded, _ := json.Marshal(offers)
				status += "\n" + string(encoded)
			}
		}
		_, _ = io.WriteString(w, status)
	}), nil
}

func boundOriginReply(ctx context.Context, q reader, in ReasoningInput, session string) (string, error) {
	var prior string
	err := q.QueryRowContext(ctx, `SELECT t.display_reply FROM manager_chat_turns t
    JOIN manager_chat_acp_prompts p ON p.turn_id=t.id
    JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=p.session_id
    WHERE t.id=? AND t.state='thinking' AND t.attempt=? AND p.session_id=?
      AND json_extract(t.request_json,'$.origin')=?`, in.TurnID, in.attempt, session, in.Message.origin).Scan(&prior)
	return prior, err
}

// The socket lives in this child process's private temporary directory.
func serveOriginReply(ctx context.Context, dir string, handler http.Handler) (string, func(), error) {
	path := filepath.Join(dir, "r.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		return "", nil, err
	}
	server := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { _ = server.Serve(l) }()
	return path, func() { _ = server.Close() }, nil
}
