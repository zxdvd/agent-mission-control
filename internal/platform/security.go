package platform

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
)

// Protect enforces browser-origin checks and optional bearer authentication.
// Without a token, callers must bind to loopback and the request Host must be local.
func Protect(next http.Handler, token string) http.Handler {
	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		Error(w, http.StatusForbidden, "cross_origin", "cross-origin request denied")
	}))
	checked := protection.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			if !isLocalHost(r.Host) {
				Error(w, http.StatusForbidden, "invalid_host", "request Host must be localhost or a loopback address")
				return
			}
		} else {
			kind, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
			if !ok || !strings.EqualFold(kind, "Bearer") || subtle.ConstantTimeCompare([]byte(value), []byte(token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="pmc"`)
				Error(w, http.StatusUnauthorized, "unauthorized", "a valid bearer token is required")
				return
			}
		}
		checked.ServeHTTP(w, r)
	})
}

func isLocalHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}
