package execution

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
)

var (
	errLauncherConfig      = errors.New("Codex Worker launcher configuration is invalid")
	errLauncherUnavailable = errors.New("approved Codex Worker launcher executable is unavailable")
	errLauncherChanged     = errors.New("approved Codex Worker launcher has changed since selection")
)

// Queue polls may reuse a digest for the same file. Acceptance and native launch
// read the bytes, including when timestamps or sizes survive a replacement.
var launcherDigests sync.Map // alias -> launcherDigest

type launcherDigest struct {
	host, path, resolved, checksum, binding string
	info                                    os.FileInfo
}

func (m *ModelSelection) hasLauncher() bool {
	return m != nil && (m.Launcher != "" || m.LauncherBinding != "")
}

func (m *ModelSelection) approvedLauncher(profile, role string, cached bool) (launcherDigest, error) {
	if profile != "codex" || role != "worker" {
		return launcherDigest{}, errors.New("launcher aliases require a Codex Worker")
	}
	entry, err := lookupCodexLauncher(m.Launcher, cached)
	if err != nil {
		return launcherDigest{}, err
	}
	if m.LauncherBinding != entry.binding {
		return launcherDigest{}, errLauncherChanged
	}
	return entry, nil
}

func resolveCodexLauncher(alias string) (path, binding string, err error) {
	entry, err := lookupCodexLauncher(alias, false)
	return entry.path, entry.binding, err
}

func lookupCodexLauncher(alias string, cached bool) (launcherDigest, error) {
	if !presetIDPattern.MatchString(alias) {
		return launcherDigest{}, errors.New("invalid Codex Worker launcher alias")
	}
	var entries map[string]string
	if raw := os.Getenv("PMC_CODEX_WORKER_LAUNCHERS"); raw != "" {
		if json.Unmarshal([]byte(raw), &entries) != nil || entries == nil {
			return launcherDigest{}, errLauncherConfig
		}
		for key, value := range entries {
			if !presetIDPattern.MatchString(key) || !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsAny(value, "\x00\r\n") {
				return launcherDigest{}, errLauncherConfig
			}
		}
	}
	approved, ok := entries[alias]
	if !ok {
		return launcherDigest{}, errors.New("Codex Worker launcher is not approved on this host")
	}
	leaf, err := os.Lstat(approved)
	if err != nil {
		return launcherDigest{}, errLauncherUnavailable
	}
	if leaf.Mode()&os.ModeSymlink != 0 {
		return launcherDigest{}, errors.New("approved Codex Worker launcher must be a regular entry point; use a forwarding wrapper for symlinks")
	}
	path, err := filepath.EvalSymlinks(approved)
	if err != nil {
		return launcherDigest{}, errLauncherUnavailable
	}
	if _, err := exec.LookPath(path); err != nil {
		return launcherDigest{}, errLauncherUnavailable
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return launcherDigest{}, errLauncherUnavailable
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return launcherDigest{}, errors.New("Codex Worker launcher host identity is unavailable")
	}
	if cached {
		if value, ok := launcherDigests.Load(alias); ok {
			prior := value.(launcherDigest)
			// The system stat includes inode change time on the supported
			// hosts. An in-place rewrite can preserve size and modification time.
			if prior.path == approved && prior.resolved == path && prior.host == host && os.SameFile(prior.info, info) && reflect.DeepEqual(prior.info.Sys(), info.Sys()) {
				return prior, nil
			}
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return launcherDigest{}, errLauncherUnavailable
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, info) {
		return launcherDigest{}, errLauncherUnavailable
	}
	// A wrapper may select its provider using other local files. Operators
	// version the entry point when changing that routing behind the wrapper.
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return launcherDigest{}, errLauncherUnavailable
	}
	latest, err := file.Stat()
	if err != nil || latest.Size() != opened.Size() || !latest.ModTime().Equal(opened.ModTime()) {
		return launcherDigest{}, errLauncherUnavailable
	}
	checksum := hex.EncodeToString(digest.Sum(nil))
	signature := sha256.Sum256([]byte(host + "\x00" + approved + "\x00" + path + "\x00" + checksum))
	entry := launcherDigest{host: host, path: approved, resolved: path, checksum: checksum, binding: hex.EncodeToString(signature[:]), info: latest}
	launcherDigests.Store(alias, entry)
	return entry, nil
}

// HC may execute a submitted script later. Check the installation in that shell,
// before starting either output reader or the native Worker. Deployers keep the
// versioned entry and its routing dependencies immutable while in use.
func (entry launcherDigest) shellGuard(markerPath string) string {
	return `launcher=` + shellQuote(entry.path) + `
verify_launcher() {
  [ -f "$launcher" ] && [ -x "$launcher" ] && [ ! -L "$launcher" ] || return 1
  physical_dir=$(CDPATH= cd -P ` + shellQuote(filepath.Dir(entry.path)) + ` && pwd -P) || return 1
  [ "$physical_dir" = ` + shellQuote(filepath.Dir(entry.resolved)) + ` ] || return 1
  if [ -x /usr/bin/sha256sum ]; then
    actual=$(/usr/bin/sha256sum < "$launcher") || return 1
  else
    actual=$(/usr/bin/shasum -a 256 < "$launcher") || return 1
  fi
  [ "${actual%% *}" = ` + shellQuote(entry.checksum) + ` ]
}
if ! verify_launcher 2>/dev/null; then
  printf %s ` + shellQuote(launcherRejectedMarker) + ` > ` + shellQuote(markerPath) + `
  exit 125
fi
`
}
