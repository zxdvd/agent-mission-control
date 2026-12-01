package platform_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

func TestLocalAPIRejectsCrossOriginWrites(t *testing.T) {
	handler := platform.Protect(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), "")
	for _, test := range []struct {
		name   string
		url    string
		origin string
		status int
	}{
		{"cli", "http://127.0.0.1:8080/api/v1/work", "", 204},
		{"cross-site", "http://127.0.0.1:8080/api/v1/work", "https://outside.invalid", 403},
		{"rebound-host", "http://outside.invalid:8080/api/v1/work", "http://outside.invalid:8080", 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, test.url, nil)
			if test.origin != "" {
				req.Header.Set("Origin", test.origin)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != test.status {
				t.Fatalf("POST returned %d, want %d: %s", res.Code, test.status, res.Body)
			}
		})
	}
}
