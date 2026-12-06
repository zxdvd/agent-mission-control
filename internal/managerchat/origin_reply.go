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
		allowed, err := in.privateReplies.AllowsReply(ctx, in.TurnID)
		if err != nil || !allowed {
			return nil, err
		}
	case "web":
		// An origin recorded by the authenticated Web message handler.
	default:
		return nil, nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args struct {
			Text string `json:"text"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if r.Method != http.MethodPost || r.URL.Path != "/reply" || decoder.Decode(&args) != nil || decoder.Decode(&struct{}{}) != io.EOF {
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
			var prior string
			err := tx.QueryRowContext(ctx, `SELECT t.display_reply FROM manager_chat_turns t
    JOIN manager_chat_acp_prompts p ON p.turn_id=t.id
    JOIN manager_chat_acp_session s ON s.singleton=1 AND s.session_id=p.session_id
    WHERE t.id=? AND t.state='thinking' AND t.attempt=? AND p.session_id=?
      AND json_extract(t.request_json,'$.origin')=?`, in.TurnID, in.attempt, r.Header.Get("X-PMC-Session"), origin).Scan(&prior)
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
				_, err = tx.ExecContext(ctx, "UPDATE manager_chat_turns SET display_reply=?,updated_at=? WHERE id=?", body, now(), in.TurnID)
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
		_, _ = io.WriteString(w, status)
	}), nil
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
