package feishu

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func (b *Bridge) Register(r chi.Router) {
	r.Get("/feishu/status", b.status)
	r.Post("/feishu/pairing", b.pair)
	r.Get("/feishu/bindings", b.bindings)
	r.Patch("/feishu/bindings/{id}", b.update)
	r.Put("/feishu/bindings/{id}/digest", b.setDigest)
	r.Delete("/feishu/bindings/{id}", b.unbind)
}

func (b *Bridge) status(w http.ResponseWriter, r *http.Request) {
	var count, outbox, abandoned int
	q := `SELECT
        (SELECT count(*) FROM feishu_bindings WHERE (?='' OR app_id=?) AND unbound_at=''),
        (SELECT count(*) FROM feishu_outbox WHERE (?='' OR app_id=?) AND sent_at='' AND abandoned_at=''),
        (SELECT count(*) FROM feishu_outbox o JOIN feishu_inbox i ON i.app_id=o.app_id AND i.message_id=o.message_id WHERE (?='' OR o.app_id=?) AND o.abandoned_at<>'' AND i.delivery_revoked_at='')`
	if err := b.db.QueryRowContext(r.Context(), q, b.appID, b.appID, b.appID, b.appID, b.appID, b.appID).Scan(&count, &outbox, &abandoned); err != nil {
		internalError(w)
		return
	}
	var pendingCards, abandonedCards int
	err := b.db.QueryRowContext(r.Context(), `SELECT count(*) FILTER (WHERE NOT d.abandoned),count(*) FILTER (WHERE d.abandoned)
        FROM feishu_digests d JOIN feishu_bindings b ON b.id=d.binding_id AND b.digest_since=d.generation
        WHERE (?='' OR b.app_id=?) AND d.message_id=''`, b.appID, b.appID).Scan(&pendingCards, &abandonedCards)
	if err != nil {
		internalError(w)
		return
	}
	status := map[string]any{"configured": b.enabled(), "enabled": b.enabled(), "bindings": count, "pending_digests": pendingCards, "abandoned_digests": abandonedCards, "pending_replies": outbox, "abandoned_replies": abandoned}
	if b.enabled() {
		status["app_id"] = b.appID
		if observed := b.lastMessage.Load(); observed != 0 {
			status["last_message_at"] = stamp(time.Unix(0, observed))
		}
	}
	if connection, ok := b.transport.(interface{ Ready() bool }); ok {
		status["connected"] = connection.Ready()
	}
	if b.configErr != "" {
		status["error"] = b.configErr
	}
	platform.JSON(w, http.StatusOK, status)
}

type pairRequest struct {
	Label   string `json:"label"`
	Profile string `json:"profile,omitempty"`
	CWD     string `json:"cwd,omitempty"`
}

func validatePair(in *pairRequest) bool {
	in.Label, in.Profile, in.CWD = strings.TrimSpace(in.Label), strings.TrimSpace(in.Profile), strings.TrimSpace(in.CWD)
	if in.Profile == "" {
		in.Profile = "dsh"
	}
	return in.Label != "" && utf8.RuneCountInString(in.Label) <= 100 &&
		(in.Profile == "codex" || in.Profile == "dsh") &&
		(in.CWD == "" || (filepath.IsAbs(in.CWD) && !strings.ContainsAny(in.CWD, "\r\n\x00")))
}

func unavailable(w http.ResponseWriter) {
	platform.Error(w, http.StatusConflict, "feishu_unavailable", "Feishu is not enabled for this server")
}

func internalError(w http.ResponseWriter) {
	platform.Error(w, http.StatusInternalServerError, "feishu_store_error", "Feishu state could not be accessed")
}

func (b *Bridge) pair(w http.ResponseWriter, r *http.Request) {
	if !b.enabled() {
		unavailable(w)
		return
	}
	var in pairRequest
	if !platform.Decode(w, r, &in) {
		return
	}
	if !validatePair(&in) {
		platform.Error(w, http.StatusBadRequest, "invalid_pairing", "provide a chat label, a supported Manager profile, and an absolute project path if specified")
		return
	}
	code, err := pairCode()
	if err != nil {
		internalError(w)
		return
	}
	now := time.Now()
	expires := stamp(now.Add(10 * time.Minute))
	ctx := r.Context()
	_, err = inTx(ctx, b.db, func(tx *sql.Tx) (struct{}, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE feishu_pairings SET revoked_at=? WHERE app_id=? AND used_at='' AND revoked_at='' AND expires_at>?`, stamp(now), b.appID, stamp(now)); err != nil {
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO feishu_pairings(code_hash,app_id,label,profile,cwd,expires_at) VALUES(?,?,?,?,?,?)", keyDigest(code), b.appID, in.Label, in.Profile, in.CWD, expires)
		return struct{}{}, err
	})
	if err != nil {
		internalError(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	platform.JSON(w, http.StatusCreated, map[string]string{"code": code, "expires_at": expires, "command": "/pmc pair " + code})
}

func (b *Bridge) bindings(w http.ResponseWriter, r *http.Request) {
	rows, err := b.db.QueryContext(r.Context(), "SELECT "+bindingColumns+" FROM feishu_bindings WHERE (?='' OR app_id=?) AND unbound_at='' ORDER BY created_at DESC,id", b.appID, b.appID)
	if err != nil {
		internalError(w)
		return
	}
	defer rows.Close()
	out := []binding{}
	for rows.Next() {
		record, err := scanBinding(rows)
		if err != nil {
			internalError(w)
			return
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		internalError(w)
		return
	}
	platform.JSON(w, http.StatusOK, map[string]any{"items": out})
}

var errRevision = errors.New("binding revision has changed")

func (b *Bridge) change(ctx context.Context, id string, revision int, enable, remove bool) (binding, error) {
	b.delivery.Lock()
	defer b.delivery.Unlock()
	return inTx(ctx, b.db, func(tx *sql.Tx) (binding, error) {
		current, err := scanBinding(tx.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM feishu_bindings WHERE id=? AND (?='' OR app_id=?) AND unbound_at=''", id, b.appID, b.appID))
		if err != nil {
			return current, err
		}
		if current.Revision != revision {
			return current, errRevision
		}
		if !remove && current.Enabled == enable {
			return current, nil
		}
		now, unbound := stamp(time.Now()), ""
		if remove {
			unbound = now
		}
		if _, err := tx.ExecContext(ctx, "UPDATE feishu_bindings SET enabled=?,revision=revision+1,updated_at=?,unbound_at=? WHERE id=?", enable, now, unbound, id); err != nil {
			return binding{}, err
		}
		if !enable {
			if err := clearDigest(ctx, tx, id); err != nil {
				return binding{}, err
			}
			current.Digest = false
			if _, err := tx.ExecContext(ctx, "UPDATE feishu_inbox SET delivery_revoked_at=? WHERE binding_id=? AND delivery_revoked_at=''", now, id); err != nil {
				return binding{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE feishu_outbox SET abandoned_at=? WHERE sent_at='' AND abandoned_at=''
				AND (app_id,message_id) IN (SELECT app_id,message_id FROM feishu_inbox WHERE binding_id=?)`, now, id); err != nil {
				return binding{}, err
			}
		}
		current.Enabled, current.Revision, current.UpdatedAt = enable, revision+1, now
		return current, nil
	})
}

func writeChangeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		platform.Error(w, http.StatusNotFound, "binding_not_found", "Feishu binding was not found")
	case errors.Is(err, errRevision):
		platform.Error(w, http.StatusConflict, "revision_conflict", "Feishu binding changed, refresh and try again")
	default:
		internalError(w)
	}
}

func (b *Bridge) update(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled  *bool `json:"enabled"`
		Revision int   `json:"revision"`
	}
	if !platform.Decode(w, r, &in) {
		return
	}
	if in.Enabled == nil || in.Revision < 1 {
		platform.Error(w, http.StatusBadRequest, "invalid_binding_change", "enabled and a positive revision are required")
		return
	}
	if *in.Enabled && !b.enabled() {
		unavailable(w)
		return
	}
	current, err := b.change(r.Context(), chi.URLParam(r, "id"), in.Revision, *in.Enabled, false)
	if err != nil {
		writeChangeError(w, err)
		return
	}
	platform.JSON(w, http.StatusOK, current)
}

func (b *Bridge) unbind(w http.ResponseWriter, r *http.Request) {
	revision, err := strconv.Atoi(r.URL.Query().Get("revision"))
	if err != nil || revision < 1 {
		platform.Error(w, http.StatusBadRequest, "invalid_binding_change", "a positive revision is required")
		return
	}
	if _, err := b.change(r.Context(), chi.URLParam(r, "id"), revision, false, true); err != nil {
		writeChangeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func clearDigest(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM feishu_digest_pending WHERE binding_id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE feishu_digests SET abandoned=1 WHERE binding_id=? AND message_id=''", id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE feishu_bindings SET digest_since='',digest_due='' WHERE id=?", id)
	return err
}

func (b *Bridge) setDigest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled  *bool `json:"enabled"`
		Revision int   `json:"revision"`
	}
	if !platform.Decode(w, r, &in) {
		return
	}
	if in.Enabled == nil || in.Revision < 1 {
		platform.Error(w, 400, "invalid_binding_change", "enabled and revision are required")
		return
	}
	if !b.enabled() {
		unavailable(w)
		return
	}
	b.delivery.Lock()
	defer b.delivery.Unlock()
	ctx := r.Context()
	current, err := inTx(ctx, b.db, func(tx *sql.Tx) (binding, error) {
		v, err := scanBinding(tx.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM feishu_bindings WHERE app_id=? AND id=? AND unbound_at=''", b.appID, chi.URLParam(r, "id")))
		if err != nil {
			return v, err
		}
		if v.Revision != in.Revision {
			return v, errRevision
		}
		if v.Digest == *in.Enabled {
			return v, nil
		}
		if !v.Enabled || v.ChatType != "group" {
			return v, errDigestGroup
		}
		var old string
		err = tx.QueryRowContext(ctx, "SELECT id FROM feishu_digest_group").Scan(&old)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return v, err
		}
		if old != "" {
			if err := clearDigest(ctx, tx, old); err != nil {
				return v, err
			}
			if old != v.ID {
				if _, err := tx.ExecContext(ctx, "UPDATE feishu_bindings SET revision=revision+1 WHERE id=?", old); err != nil {
					return v, err
				}
			}
		}
		since, due := "", ""
		if *in.Enabled {
			at := time.Now()
			since, due = stamp(at), stamp(at.Add(digestInterval))
		}
		_, err = tx.ExecContext(ctx, "UPDATE feishu_bindings SET digest_since=?,digest_due=?,revision=revision+1 WHERE id=?", since, due, v.ID)
		v.Revision++
		v.Digest = *in.Enabled
		return v, err
	})
	if errors.Is(err, errDigestGroup) {
		platform.Error(w, 409, "digest_group_required", err.Error())
		return
	}
	if err != nil {
		writeChangeError(w, err)
		return
	}
	platform.JSON(w, 200, current)
}

var errDigestGroup = errors.New("choose an active group binding for workspace reminders")
