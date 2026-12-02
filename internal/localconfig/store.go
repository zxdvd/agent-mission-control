// Package localconfig persists settings that belong to a server installation.
package localconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const maxSettingsBytes = 1 << 20

// A SQLite lock already protects a running server from another process.
// Serialize changes across Store handles within this process as well.
var settingsMu sync.Mutex

type Store struct {
	path string
}

type SCM struct {
	GitLab            Source `json:"gitlab"`
	Gerrit            Source `json:"gerrit"`
	DiscoveryInterval string `json:"discovery_interval"`
	WatchInterval     string `json:"watch_interval"`
	TerminalInterval  string `json:"terminal_interval"`
	ActivityWindow    string `json:"activity_window,omitempty"`
}

type Source struct {
	Enabled  bool   `json:"enabled"`
	URL      string `json:"url"`
	User     string `json:"user"`
	Projects string `json:"projects"`
	SSHAlias string `json:"ssh_alias"`
}

// Feishu is a storage value. HTTP callers must project their own response and
// omit AppSecret.
type Feishu struct {
	Enabled   bool   `json:"enabled"`
	AppID     string `json:"app_id"`
	AppSecret string `json:"app_secret"`
}

// Open locates the settings next to the actual database. A missing settings
// file is valid and is only created when a section is saved.
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" || dbPath == ":memory:" {
		return nil, errors.New("a local database path is required for integration settings")
	}
	absolute, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve local integration settings path: %w", err)
	}
	return &Store{path: absolute + ".integrations.json"}, nil
}

func (s *Store) ReadSCM() (*SCM, error) {
	return readSection[SCM](s.path, "scm")
}

func (s *Store) SaveSCM(settings *SCM) error {
	return saveSection(s.path, "scm", settings)
}

func (s *Store) ReadFeishu() (*Feishu, error) {
	return readSection[Feishu](s.path, "feishu")
}

func (s *Store) SaveFeishu(settings *Feishu) error {
	return saveSection(s.path, "feishu", settings)
}

func readSection[T any](path, name string) (*T, error) {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	document, err := readDocument(path)
	if err != nil {
		return nil, err
	}
	raw, exists := document[name]
	if !exists {
		return nil, nil
	}
	var settings *T
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, errors.New("invalid local integration settings section: " + name)
	}
	return settings, nil
}

func saveSection[T any](path, name string, settings *T) error {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	document, err := readDocument(path)
	if err != nil {
		return err
	}
	if settings == nil {
		if _, exists := document[name]; !exists {
			return nil
		}
		delete(document, name)
	} else {
		raw, err := json.Marshal(settings)
		if err != nil {
			return errors.New("could not encode local integration settings section")
		}
		document[name] = raw
	}
	return writeDocument(path, document)
}

func readDocument(path string) (map[string]json.RawMessage, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]json.RawMessage), nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect local integration settings: %w", err)
	}
	if !privateFile(info) {
		return nil, errors.New("local integration settings must be a private regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open local integration settings: %w", err)
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect open local integration settings: %w", err)
	}
	if !os.SameFile(info, opened) || !privateFile(opened) {
		return nil, errors.New("local integration settings changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSettingsBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read local integration settings: %w", err)
	}
	if len(data) > maxSettingsBytes {
		return nil, errors.New("local integration settings exceed the file size limit")
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil || document == nil {
		return nil, errors.New("invalid local integration settings file")
	}
	return document, nil
}

func privateFile(info os.FileInfo) bool {
	return info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

func writeDocument(path string, document map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return errors.New("could not encode local integration settings file")
	}
	data = append(data, '\n')
	if len(data) > maxSettingsBytes {
		return errors.New("local integration settings exceed the file size limit")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".pmc-integrations-*")
	if err != nil {
		return fmt.Errorf("prepare local integration settings: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return fmt.Errorf("set local integration settings permissions: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("write local integration settings: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync local integration settings: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close local integration settings: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("replace local integration settings: %w", err)
	}
	return nil
}
