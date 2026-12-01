package platform

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

func JSON(w http.ResponseWriter, status int, value any) {
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func Error(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// Decode accepts exactly one JSON value and rejects fields outside the API contract.
func Decode(w http.ResponseWriter, r *http.Request, destination any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			Error(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body exceeds 4 MiB")
		} else {
			Error(w, http.StatusBadRequest, "invalid_json", err.Error())
		}
		return false
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			Error(w, http.StatusRequestEntityTooLarge, "body_too_large", "request body exceeds 4 MiB")
		} else {
			Error(w, http.StatusBadRequest, "invalid_json", "expected exactly one JSON value")
		}
		return false
	}
	return true
}

// ID returns an opaque identifier with a recognizable object prefix.
func ID(prefix string) string {
	var random [8]byte
	_, _ = rand.Read(random[:])
	if prefix != "" && !strings.HasSuffix(prefix, "_") && !strings.HasSuffix(prefix, "-") {
		prefix += "_"
	}
	return prefix + hex.EncodeToString(random[:])
}
