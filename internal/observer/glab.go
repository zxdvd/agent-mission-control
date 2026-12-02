package observer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	sourceResponseLimit = 24 * 1024 * 1024
	glabOutputLimit     = sourceResponseLimit + 64*1024
)

func validateGlabInstance(base *url.URL) error {
	if base.Path != "" {
		return errors.New("glab requires a GitLab instance URL without a base path")
	}
	if strings.Contains(base.Hostname(), ":") {
		return errors.New("glab transport requires a hostname or IPv4 address")
	}
	return nil
}

func (a *adapter) initGlab() error {
	if err := validateGlabInstance(a.base); err != nil {
		return err
	}
	executable := a.executable
	if executable == "" {
		executable = "glab"
	}
	path, err := exec.LookPath(executable)
	if err != nil {
		return errors.New("GitLab CLI executable is unavailable")
	}
	a.glabExecutable, err = filepath.Abs(path)
	if err != nil {
		return errors.New("GitLab CLI executable path cannot be resolved")
	}
	return nil
}

func (a *adapter) getGlab(ctx context.Context, endpoint string, q url.Values, out any) (http.Header, error) {
	path, ok := strings.CutPrefix(endpoint, "/api/v4/")
	if !ok || path == "" || !validGlabPath(path) {
		return nil, errors.New("invalid GitLab CLI API request")
	}
	// glab selects credentials by bare hostname. An absolute endpoint keeps the
	// configured HTTP scheme and port when either differs from the default, or
	// when a browser-managed source must be bound to its exact configured URL.
	if a.glabExplicitEndpoint || a.base.Scheme != "https" || a.base.Port() != "" {
		path = a.node(endpoint)
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.glabExecutable,
		"api", "--hostname", a.base.Hostname(), "--method", "GET", "--include", "--", path)
	cmd.Dir = os.TempDir()
	cmd.Env = glabEnv()
	cmd.WaitDelay = 250 * time.Millisecond
	output := glabOutput{cancel: cancel}
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
	runErr := cmd.Run()
	if output.exceeded {
		return nil, errors.New("GitLab CLI response is too large")
	}
	switch ctx.Err() {
	case context.Canceled:
		return nil, context.Canceled
	case context.DeadlineExceeded:
		return nil, errors.New("GitLab CLI request timed out")
	}
	header, body, status, err := parseGlabReply(output.buf.Bytes())
	if err != nil {
		if runErr != nil {
			return nil, errors.New("GitLab CLI request failed")
		}
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &httpStatusError{status, retryAfter(header.Get("Retry-After"))}
	}
	if runErr != nil {
		return nil, errors.New("GitLab CLI request failed")
	}
	return header, decodeSourceJSON(body, out)
}

func validGlabPath(path string) bool {
	decoded, err := url.PathUnescape(path)
	if err != nil || strings.HasPrefix(decoded, "/") || strings.ContainsAny(decoded, "\\?#\r\n\t\x00") {
		return false
	}
	for _, part := range strings.Split(decoded, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func glabEnv() []string {
	// Keep access to the invoking user's existing glab configuration and OS
	// keyring. Do not pass parent tokens, CI autologin, or host overrides.
	allowed := []string{
		"PATH", "HOME", "USERPROFILE", "SystemRoot", "WINDIR", "APPDATA", "LOCALAPPDATA",
		"XDG_CONFIG_HOME", "XDG_CONFIG_DIRS", "XDG_DATA_HOME", "XDG_DATA_DIRS", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR",
		"GLAB_CONFIG_DIR", "DBUS_SESSION_BUS_ADDRESS", "LANG", "LC_ALL", "LC_CTYPE",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "TMPDIR", "TEMP", "TMP",
	}
	env := make([]string, 0, len(allowed)+8)
	for _, name := range allowed {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return append(env, "GLAB_NO_PROMPT=1", "GLAB_CHECK_UPDATE=false", "GLAB_SEND_TELEMETRY=false",
		"GLAB_PAGER=cat", "PAGER=cat", "NO_COLOR=1", "GLAB_COLOR=never", "CLICOLOR_FORCE=0")
}

type glabOutput struct {
	buf      bytes.Buffer
	cancel   context.CancelFunc
	exceeded bool
}

func (output *glabOutput) Write(p []byte) (int, error) {
	if len(p) > glabOutputLimit-output.buf.Len() {
		output.exceeded = true
		output.cancel()
		return 0, errors.New("GitLab CLI response is too large")
	}
	return output.buf.Write(p)
}

func parseGlabReply(raw []byte) (http.Header, []byte, int, error) {
	malformed := errors.New("GitLab CLI returned an invalid HTTP response")
	reader := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw)))
	statusLine, err := reader.ReadLine()
	fields := strings.Fields(statusLine)
	if err != nil || len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return nil, nil, 0, malformed
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil || status < 100 || status > 599 {
		return nil, nil, 0, malformed
	}
	headers, err := reader.ReadMIMEHeader()
	if err != nil {
		return nil, nil, 0, malformed
	}
	body, err := io.ReadAll(io.LimitReader(reader.R, sourceResponseLimit+1))
	if err != nil || len(body) > sourceResponseLimit {
		return nil, nil, 0, errors.New("GitLab CLI response is too large or unreadable")
	}
	return http.Header(headers), body, status, nil
}
