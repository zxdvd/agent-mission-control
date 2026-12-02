package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const (
	webSessionPath     = "/api/v1/web-session"
	webProofHeader     = "X-PMC-Web"
	webOriginHeader    = "X-PMC-Web-Origin"
	webSessionLifetime = 30 * 24 * time.Hour
	maxWebSessions     = 256
)

var webProofPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type webSessions struct {
	db    *sql.DB
	token string
}

func (sessions webSessions) serveHTTP(w http.ResponseWriter, r *http.Request, api, backend http.Handler) {
	origin, ok := webRequestOrigin(r)
	if !ok {
		platform.Error(w, http.StatusForbidden, "cross_origin", "cross-origin request denied")
		return
	}
	proof := ""
	if values := r.Header.Values(webProofHeader); len(values) == 1 && webProofPattern.MatchString(values[0]) {
		proof = values[0]
	}
	explicitBearer := len(r.Header.Values("Authorization")) != 0
	if r.URL.Path == webSessionPath {
		switch r.Method {
		case http.MethodPost:
			platform.Protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if proof == "" {
					platform.Error(w, http.StatusBadRequest, "invalid_web_proof", "a browser session proof is required")
					return
				}
				sessions.exchange(w, r, origin, proof)
			}), sessions.token).ServeHTTP(w, r)
		case http.MethodDelete:
			if explicitBearer || proof == "" {
				platform.Error(w, http.StatusUnauthorized, "unauthorized", "a matching browser session proof is required")
				return
			}
			sessions.revoke(w, r, origin, proof)
		default:
			w.Header().Set("Allow", "POST, DELETE")
			platform.Error(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed for this route")
		}
		return
	}
	if !explicitBearer && proof != "" {
		if hash := sessions.cookieHash(r, origin); hash != nil {
			var active bool
			err := sessions.db.QueryRowContext(r.Context(), `SELECT EXISTS (
				SELECT 1 FROM web_sessions WHERE session_hash = ? AND proof_hash = ? AND expires_at > ?
			)`, hash, sessions.hash(origin, "proof", proof), time.Now().Unix()).Scan(&active)
			if err != nil {
				webSessionUnavailable(w)
				return
			}
			if active {
				w.Header().Set("X-PMC-Web-Session", "active")
				backend.ServeHTTP(w, r)
				return
			}
		}
	}
	api.ServeHTTP(w, r)
}

func (sessions webSessions) exchange(w http.ResponseWriter, r *http.Request, origin, proof string) {
	var secret [32]byte
	rand.Read(secret[:])
	value := hex.EncodeToString(secret[:])
	ctx := r.Context()
	now := time.Now()
	expires := now.Add(webSessionLifetime)
	tx, err := sessions.db.BeginTx(ctx, nil)
	if err != nil {
		webSessionUnavailable(w)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE expires_at <= ? OR session_hash = ?`, now.Unix(), sessions.cookieHash(r, origin)); err != nil {
		webSessionUnavailable(w)
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_sessions WHERE session_hash IN (
		SELECT session_hash FROM web_sessions ORDER BY expires_at DESC, rowid DESC LIMIT -1 OFFSET ?
	)`, maxWebSessions-1); err != nil {
		webSessionUnavailable(w)
		return
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO web_sessions (session_hash, proof_hash, expires_at) VALUES (?, ?, ?)`,
		sessions.hash(origin, "cookie", value), sessions.hash(origin, "proof", proof), expires.Unix()); err != nil {
		webSessionUnavailable(w)
		return
	}
	if err := tx.Commit(); err != nil {
		webSessionUnavailable(w)
		return
	}
	cookie := webSessionCookie(origin)
	cookie.Value = value
	http.SetCookie(w, cookie)
	w.WriteHeader(http.StatusNoContent)
}

func (sessions webSessions) revoke(w http.ResponseWriter, r *http.Request, origin, proof string) {
	if hash := sessions.cookieHash(r, origin); hash != nil {
		ctx := r.Context()
		result, err := sessions.db.ExecContext(ctx, `DELETE FROM web_sessions WHERE session_hash = ? AND proof_hash = ?`, hash, sessions.hash(origin, "proof", proof))
		if err != nil {
			webSessionUnavailable(w)
			return
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			webSessionUnavailable(w)
			return
		}
		if deleted == 0 {
			var active bool
			err := sessions.db.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM web_sessions WHERE session_hash = ? AND expires_at > ?
			)`, hash, time.Now().Unix()).Scan(&active)
			if err != nil {
				webSessionUnavailable(w)
				return
			}
			if active {
				platform.Error(w, http.StatusUnauthorized, "unauthorized", "a matching browser session proof is required")
				return
			}
		}
	}
	cookie := webSessionCookie(origin)
	cookie.MaxAge = -1
	cookie.Expires = time.Unix(0, 0)
	http.SetCookie(w, cookie)
	w.WriteHeader(http.StatusNoContent)
}

func (sessions webSessions) cookieHash(r *http.Request, origin string) []byte {
	cookies := r.CookiesNamed(webSessionCookie(origin).Name)
	if len(cookies) != 1 || len(cookies[0].Value) != 64 {
		return nil
	}
	return sessions.hash(origin, "cookie", cookies[0].Value)
}

func (sessions webSessions) hash(origin, purpose, value string) []byte {
	mac := hmac.New(sha256.New, []byte(sessions.token))
	mac.Write([]byte("pmc-web-session\x00" + origin + "\x00" + purpose + "\x00" + value))
	return mac.Sum(nil)
}

func webSessionCookie(origin string) *http.Cookie {
	// Cookies span every port on a host. The name prevents collisions and the
	// separate browser proof prevents replay by a different origin on that host.
	hash := sha256.Sum256([]byte(origin))
	return &http.Cookie{
		Name:     "pmc_session_" + hex.EncodeToString(hash[:16]),
		Path:     "/api",
		HttpOnly: true,
		Secure:   strings.HasPrefix(origin, "https://"),
		SameSite: http.SameSiteStrictMode,
	}
}

func webRequestOrigin(r *http.Request) (string, bool) {
	if sites := r.Header.Values("Sec-Fetch-Site"); len(sites) != 0 && (len(sites) != 1 || sites[0] != "same-origin") {
		return "", false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if values := r.Header.Values(webOriginHeader); len(values) != 0 {
		if len(values) != 1 {
			return "", false
		}
		// The browser can report its external scheme when a proxy terminates TLS.
		// The request's Host and browser-controlled metadata still constrain the origin.
		publicScheme, authority, ok := strings.Cut(values[0], "://")
		if !ok || (publicScheme != "http" && publicScheme != "https") ||
			(r.TLS != nil && publicScheme != "https") ||
			webOrigin(publicScheme, authority) != webOrigin(publicScheme, r.Host) {
			return "", false
		}
		scheme = publicScheme
	}
	origin := webOrigin(scheme, r.Host)
	if origins := r.Header.Values("Origin"); len(origins) != 0 && (len(origins) != 1 || !strings.EqualFold(origins[0], origin)) {
		return "", false
	}
	return origin, true
}

func webOrigin(scheme, authority string) string {
	defaultPort := ":80"
	if scheme == "https" {
		defaultPort = ":443"
	}
	return scheme + "://" + strings.TrimSuffix(strings.ToLower(authority), defaultPort)
}

func webSessionUnavailable(w http.ResponseWriter) {
	platform.Error(w, http.StatusServiceUnavailable, "web_session_unavailable", "browser sessions are temporarily unavailable")
}
