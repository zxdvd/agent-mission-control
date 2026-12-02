package observer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/localconfig"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

const scmSettingsPath = "/settings/scm"

var gitlabLogin = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)

// Preferences separates the settings saved for the next restart from the
// immutable configuration used by this server's running observers.
type Preferences struct {
	store                     *localconfig.Store
	db                        *sql.DB
	startup                   *localconfig.SCM
	active                    localconfig.SCM
	environmentActivityWindow string
}

type preferencesResponse struct {
	Active                    localconfig.SCM  `json:"active"`
	Saved                     *localconfig.SCM `json:"saved"`
	RestartRequired           bool             `json:"restart_required"`
	ActiveMode                string           `json:"active_mode"`
	SavedMode                 string           `json:"saved_mode"`
	Sources                   []SourceStatus   `json:"sources"`
	EnvironmentActivityWindow string           `json:"environment_activity_window"`
}

type connectionTestResult struct {
	Provider          string `json:"provider"`
	Transport         string `json:"transport"`
	Status            string `json:"status"`
	Instance          string `json:"instance,omitempty"`
	Message           string `json:"message,omitempty"`
	AuthenticatedUser string `json:"authenticated_user,omitempty"`
	AccountMismatch   bool   `json:"account_mismatch,omitempty"`
}

// NewPreferences reads the persisted SCM section without starting a connector.
func NewPreferences(store *localconfig.Store) (*Preferences, error) {
	if store == nil {
		return nil, errors.New("SCM integration settings store is required")
	}
	saved, err := store.ReadSCM()
	if err != nil {
		return nil, err
	}
	active := environmentSCM()
	environmentActivityWindow := active.ActivityWindow
	if saved != nil {
		normalized, err := normalizeSCM(*saved)
		if err != nil {
			return nil, fmt.Errorf("invalid saved SCM settings: %w", err)
		}
		saved = &normalized
		if normalized.DiscoveryInterval != "" {
			active.DiscoveryInterval = normalized.DiscoveryInterval
		}
		if normalized.WatchInterval != "" {
			active.WatchInterval = normalized.WatchInterval
		}
		if normalized.TerminalInterval != "" {
			active.TerminalInterval = normalized.TerminalInterval
		}
		if normalized.ActivityWindow != "" {
			active.ActivityWindow = normalized.ActivityWindow
		}
		active.GitLab = normalized.GitLab
		active.Gerrit = normalized.Gerrit
	}
	return &Preferences{store: store, startup: saved, active: active, environmentActivityWindow: environmentActivityWindow}, nil
}

func environmentSCM() localconfig.SCM {
	return localconfig.SCM{
		GitLab: environmentSource("gitlab"), Gerrit: environmentSource("gerrit"),
		DiscoveryInterval: environmentInterval("PMC_SCM_DISCOVERY_INTERVAL", "15m"),
		WatchInterval:     environmentInterval("PMC_SCM_WATCH_INTERVAL", "5m"),
		TerminalInterval:  environmentInterval("PMC_SCM_TERMINAL_INTERVAL", "1h"),
		ActivityWindow:    environmentInterval("PMC_SCM_HISTORY", platform.DefaultSCMActivityWindow.String()),
	}
}

func environmentInterval(name, fallback string) string {
	raw := strings.TrimSpace(os.Getenv(name))
	if duration, err := time.ParseDuration(raw); err == nil && duration > 0 {
		return raw
	}
	return fallback
}

func environmentSource(provider string) localconfig.Source {
	prefix := "PMC_" + strings.ToUpper(provider) + "_"
	raw := strings.TrimSpace(os.Getenv(prefix + "URL"))
	source := localconfig.Source{
		Enabled:  raw != "",
		User:     strings.TrimSpace(os.Getenv(prefix + "USER")),
		Projects: strings.Join(envList(prefix+"PROJECTS"), ","),
	}
	if instance, err := parseInstanceURL(raw); err == nil {
		source.URL = instance.String()
	}
	if provider == "gerrit" {
		alias := strings.TrimSpace(os.Getenv(prefix + "SSH_ALIAS"))
		if sshHostAlias.MatchString(alias) {
			source.SSHAlias = alias
		}
	}
	return source
}

func normalizeSCM(settings localconfig.SCM) (localconfig.SCM, error) {
	for _, interval := range []struct {
		field string
		value *string
	}{
		{"discovery_interval", &settings.DiscoveryInterval},
		{"watch_interval", &settings.WatchInterval},
		{"terminal_interval", &settings.TerminalInterval},
		{"activity_window", &settings.ActivityWindow},
	} {
		*interval.value = strings.TrimSpace(*interval.value)
		if *interval.value != "" {
			duration, err := time.ParseDuration(*interval.value)
			if err != nil || duration <= 0 {
				return localconfig.SCM{}, fmt.Errorf("%s must be a positive duration, such as 5m", interval.field)
			}
		}
	}
	var err error
	settings.GitLab, err = normalizeSource("gitlab", settings.GitLab)
	if err != nil {
		return localconfig.SCM{}, fmt.Errorf("GitLab: %w", err)
	}
	settings.Gerrit, err = normalizeSource("gerrit", settings.Gerrit)
	if err != nil {
		return localconfig.SCM{}, fmt.Errorf("Gerrit: %w", err)
	}
	return settings, nil
}

func normalizeSource(provider string, src localconfig.Source) (localconfig.Source, error) {
	src.URL = strings.TrimSpace(src.URL)
	src.User = strings.TrimSpace(src.User)
	src.SSHAlias = strings.TrimSpace(src.SSHAlias)
	src.Projects = strings.Join(splitList(src.Projects), ",")
	if strings.ContainsAny(src.User+src.Projects, "\r\n\x00") {
		return localconfig.Source{}, errors.New("account and project filters must fit on one line")
	}
	if src.Enabled || src.URL != "" {
		base, err := parseInstanceURL(src.URL)
		if err != nil {
			return localconfig.Source{}, err
		}
		if provider == "gitlab" && src.Enabled {
			host := base.Hostname()
			if base.Scheme == "http" && !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
				return localconfig.Source{}, errors.New("GitLab CLI requires HTTPS outside loopback")
			}
			if err := validateGlabInstance(base); err != nil {
				return localconfig.Source{}, err
			}
		}
		src.URL = base.String()
	}
	if provider == "gitlab" {
		src.SSHAlias = ""
	} else if (src.Enabled || src.SSHAlias != "") && !sshHostAlias.MatchString(src.SSHAlias) {
		return localconfig.Source{}, errors.New("Gerrit SSH requires an SSH config Host alias")
	}
	return src, nil
}

// Apply is called during startup before the HTTP handlers or observers are started.
func (p *Preferences) Apply(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("SCM integration settings require a database")
	}
	if p.db != nil {
		return errors.New("SCM integration settings have already been applied")
	}
	if p.startup != nil {
		if err := applySource("gitlab", "glab", p.active.GitLab); err != nil {
			return err
		}
		if err := applySource("gerrit", "ssh", p.active.Gerrit); err != nil {
			return err
		}
		for key, value := range map[string]string{
			"PMC_SCM_DISCOVERY_INTERVAL": p.active.DiscoveryInterval,
			"PMC_SCM_WATCH_INTERVAL":     p.active.WatchInterval,
			"PMC_SCM_TERMINAL_INTERVAL":  p.active.TerminalInterval,
			"PMC_SCM_HISTORY":            p.active.ActivityWindow,
		} {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}
	if err := reconcileIntervals(ctx, loadService(db)); err != nil {
		return err
	}
	p.db = db
	return nil
}

func applySource(provider, transport string, src localconfig.Source) error {
	if !src.Enabled {
		src = localconfig.Source{}
		transport = ""
	}
	prefix := "PMC_" + strings.ToUpper(provider) + "_"
	if provider == "gitlab" {
		if err := os.Setenv("PMC_GITLAB_EXPLICIT_ENDPOINT", strconv.FormatBool(src.Enabled)); err != nil {
			return err
		}
	}
	for suffix, value := range map[string]string{
		"URL": src.URL, "USER": src.User, "PROJECTS": src.Projects, "SSH_ALIAS": src.SSHAlias,
		"TRANSPORT": transport, "DISCOVERY": strconv.FormatBool(src.Enabled),
	} {
		if err := os.Setenv(prefix+suffix, value); err != nil {
			return err
		}
	}
	return nil
}

func (p *Preferences) Register(r chi.Router) {
	r.Get(scmSettingsPath, p.get)
	r.Put(scmSettingsPath, p.put)
	r.Delete(scmSettingsPath, p.remove)
	r.Post(scmSettingsPath+"/test", p.test)
}

func (p *Preferences) get(w http.ResponseWriter, r *http.Request) {
	saved, err := p.store.ReadSCM()
	if err == nil && saved != nil {
		var normalized localconfig.SCM
		normalized, err = normalizeSCM(*saved)
		saved = &normalized
	}
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "settings_unavailable", "could not read saved SCM settings")
		return
	}
	p.respond(w, r, saved)
}

func (p *Preferences) put(w http.ResponseWriter, r *http.Request) {
	var draft *localconfig.SCM
	if !platform.Decode(w, r, &draft) {
		return
	}
	if draft == nil {
		platform.Error(w, http.StatusBadRequest, "invalid_input", "SCM settings must be a JSON object")
		return
	}
	valid, err := normalizeSCM(*draft)
	if err != nil {
		platform.Error(w, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}
	p.save(w, r, &valid)
}

func (p *Preferences) remove(w http.ResponseWriter, r *http.Request) {
	p.save(w, r, nil)
}

func (p *Preferences) save(w http.ResponseWriter, r *http.Request, saved *localconfig.SCM) {
	if err := p.store.SaveSCM(saved); err != nil {
		platform.Error(w, http.StatusInternalServerError, "settings_unavailable", "could not save SCM settings")
		return
	}
	p.respond(w, r, saved)
}

func (p *Preferences) respond(w http.ResponseWriter, r *http.Request, saved *localconfig.SCM) {
	statuses, err := Status(r.Context(), p.db)
	if err != nil {
		platform.Error(w, http.StatusInternalServerError, "settings_unavailable", "could not read active SCM status")
		return
	}
	result := preferencesResponse{
		Active: p.active, Saved: saved, ActiveMode: "environment", SavedMode: "environment", Sources: statuses,
		EnvironmentActivityWindow: p.environmentActivityWindow,
	}
	if p.startup != nil {
		result.ActiveMode = "saved"
		for i, status := range result.Sources {
			if status.Provider == "gitlab" && !p.active.GitLab.Enabled ||
				status.Provider == "gerrit" && !p.active.Gerrit.Enabled {
				result.Sources[i].Status = "disabled"
			}
		}
	}
	if saved != nil {
		result.SavedMode = "saved"
	}
	result.RestartRequired = result.ActiveMode != result.SavedMode ||
		p.startup != nil && saved != nil && *p.startup != *saved
	platform.JSON(w, http.StatusOK, result)
}

func (p *Preferences) test(w http.ResponseWriter, r *http.Request) {
	var draft *localconfig.SCM
	if !platform.Decode(w, r, &draft) {
		return
	}
	if draft == nil {
		platform.Error(w, http.StatusBadRequest, "invalid_input", "SCM settings must be a JSON object")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	results := make([]connectionTestResult, 2)
	var probes sync.WaitGroup
	probes.Go(func() { results[0] = testSource(ctx, "gitlab", "glab", draft.GitLab) })
	probes.Go(func() { results[1] = testSource(ctx, "gerrit", "ssh", draft.Gerrit) })
	probes.Wait()
	platform.JSON(w, http.StatusOK, map[string]any{"sources": results})
}

func testSource(ctx context.Context, provider, transport string, src localconfig.Source) connectionTestResult {
	result := connectionTestResult{Provider: provider, Transport: transport, Status: "error"}
	normalized, err := normalizeSource(provider, src)
	if err != nil {
		result.Message = err.Error()
		return result
	}
	if !normalized.Enabled {
		result.Status = "disabled"
		return result
	}
	result.Instance = normalized.URL
	cfg := sourceConfig{provider: provider, transport: transport, rawURL: normalized.URL,
		user: normalized.User, sshAlias: normalized.SSHAlias, projects: splitList(normalized.Projects)}
	switch transport {
	case "glab":
		cfg.executable = strings.TrimSpace(os.Getenv("PMC_GLAB_BIN"))
		cfg.glabExplicitEndpoint = true
	case "ssh":
		cfg.executable = strings.TrimSpace(os.Getenv("PMC_SSH_BIN"))
	}
	a, err := newAdapter(cfg)
	if err != nil {
		result.Message = err.Error()
		return result
	}
	login, err := a.testConnection(ctx)
	if err != nil {
		result.Message = err.Error()
		return result
	}
	result.Status = "ok"
	switch a.transport {
	case "glab":
		result.AuthenticatedUser = login
		result.AccountMismatch = a.user != "" && !strings.EqualFold(a.user, login)
		result.Message = "GitLab CLI authenticated as " + login
		if result.AccountMismatch {
			result.Message += ". This login differs from the configured discovery account."
		}
	case "ssh":
		result.Message = "Gerrit SSH completed a read-only query"
	}
	return result
}

func (a *adapter) testConnection(ctx context.Context) (string, error) {
	if a.transport == "glab" {
		var user gitlabAccount
		if _, err := a.get(ctx, "/api/v4/user", nil, &user); err != nil {
			return "", err
		}
		if !gitlabLogin.MatchString(user.Username) {
			return "", errors.New("GitLab CLI did not confirm a valid authenticated account")
		}
		return user.Username, nil
	}
	query := []string{"status:open", "limit:1"}
	if a.user != "" {
		query = append(query, "owner:"+strconv.Quote(a.user))
	}
	if len(a.projects) != 0 {
		projects := make([]string, 0, len(a.projects))
		for _, project := range a.projects {
			projects = append(projects, "project:"+strconv.Quote(project))
		}
		query = append(query, "("+strings.Join(projects, " OR ")+")")
	}
	page, err := a.gerritSSHQuery(ctx, strings.Join(query, " "), 0, false)
	if err != nil {
		return "", err
	}
	if len(page.changes) > 1 {
		return "", errors.New("Gerrit SSH did not respect the read-only result limit")
	}
	return "", nil
}
