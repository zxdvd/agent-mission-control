package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const defaultWebDir = "web/dist"

var fingerprintedAsset = regexp.MustCompile(`-[A-Za-z0-9_-]{8}\.[a-z0-9]+$`)

type webUI struct {
	directory string
}

func openWeb(configured string) (*webUI, error) {
	location := configured
	if location == "" {
		location = defaultWebDir
	}
	directory, err := filepath.Abs(location)
	if err != nil {
		return nil, err
	}
	err = checkWebIndex(directory)
	if configured == "" && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("web directory %q must contain a built index.html: %w", location, err)
	}
	return &webUI{directory: directory}, nil
}

func checkWebIndex(directory string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat("index.html")
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("index.html must be a regular file")
	}
	return nil
}

func serverHandler(backend http.Handler, site *webUI, token string, db *sql.DB) http.Handler {
	api := platform.Protect(backend, token)
	sessions := webSessions{db: db, token: token}
	var web http.Handler = site
	if token == "" {
		web = platform.Protect(web, "")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		read := r.Method == http.MethodGet || r.Method == http.MethodHead
		if site != nil && read && !backendRoute(r.URL.Path) {
			web.ServeHTTP(w, r)
			return
		}
		if token != "" && (r.URL.Path == webSessionPath ||
			(strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get(webProofHeader) != "")) {
			sessions.serveHTTP(w, r, api, backend)
			return
		}
		api.ServeHTTP(w, r)
	})
}

func backendRoute(urlPath string) bool {
	clean := path.Clean(urlPath)
	return clean == "/api" || strings.HasPrefix(clean, "/api/") ||
		clean == "/healthz" || strings.HasPrefix(clean, "/healthz/")
}

func (site *webUI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := builtFile(r.URL.Path)
	if name == "" {
		http.NotFound(w, r)
		return
	}
	// Reopen the configured directory so an atomic release-directory swap is
	// visible without reopening the API server or its database.
	root, err := os.OpenRoot(site.directory)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	info, err := root.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	file, err := root.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	if name == "index.html" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, name, time.Time{}, file)
		return
	}
	cache := "no-cache"
	if fingerprintedAsset.MatchString(path.Base(name)) {
		cache = "public, max-age=31536000, immutable"
	}
	w.Header().Set("Cache-Control", cache)
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func builtFile(urlPath string) string {
	name := strings.TrimPrefix(urlPath, "/")
	if name == "" || name == "index.html" {
		return "index.html"
	}
	route := strings.TrimSuffix(name, "/")
	if !fs.ValidPath(route) || strings.ContainsAny(route, "\\\x00") {
		return ""
	}
	for segment := range strings.SplitSeq(route, "/") {
		if strings.HasPrefix(segment, ".") {
			return ""
		}
	}
	if route == "assets" || strings.HasPrefix(route, "assets/") {
		if name != route {
			return ""
		}
		switch strings.ToLower(path.Ext(name)) {
		case ".js", ".mjs", ".css", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".avif", ".gif", ".ico", ".woff", ".woff2", ".ttf", ".otf":
			return name
		default:
			return ""
		}
	}
	if path.Ext(route) == "" {
		return "index.html"
	}
	return ""
}
