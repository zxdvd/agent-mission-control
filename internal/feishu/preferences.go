package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/localconfig"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type Preferences struct {
	store      *localconfig.Store
	mu         sync.Mutex
	env        localconfig.Feishu
	envPresent bool
	envErr     error
	initial    localconfig.Feishu
	initialErr error
	active     activeFeishuApp
	transport  Transport
}

func envPreferences() (localconfig.Feishu, bool, error) {
	raw := strings.TrimSpace(os.Getenv("PMC_FEISHU_ENABLED"))
	cfg := localconfig.Feishu{
		AppID:     strings.TrimSpace(os.Getenv("PMC_FEISHU_APP_ID")),
		AppSecret: strings.TrimSpace(os.Getenv("PMC_FEISHU_APP_SECRET")),
	}
	present := raw != "" || cfg.AppID != "" || cfg.AppSecret != ""
	if raw != "" {
		enabled, err := strconv.ParseBool(raw)
		if err != nil {
			return cfg, present, errors.New("PMC_FEISHU_ENABLED must be 1 or 0")
		}
		cfg.Enabled = enabled
	}
	return cfg, present, nil
}

// NewPreferences captures launch environment overrides. Later edits are saved
// for a restart and cannot silently replace the currently running app.
func NewPreferences(store *localconfig.Store) (*Preferences, error) {
	p := &Preferences{store: store}
	p.env, p.envPresent, p.envErr = envPreferences()
	local, err := store.ReadFeishu()
	if err != nil {
		return nil, err
	}
	p.initial, _, p.initialErr = p.desired(local)
	return p, nil
}

func (p *Preferences) desired(local *localconfig.Feishu) (localconfig.Feishu, string, error) {
	if local != nil {
		return *local, "local", nil
	}
	if p.envPresent {
		return p.env, "environment", p.envErr
	}
	return localconfig.Feishu{}, "default", nil
}

func configuredWire(cfg localconfig.Feishu) (*WireTransport, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if cfg.AppID == "" || cfg.AppSecret == "" {
		return nil, errors.New("enabled Feishu requires an App ID and App Secret")
	}
	return newWireTransport(cfg.AppID, cfg.AppSecret, feishuAPIOrigin, feishuHTTPClient()), nil
}

// Transport is intended for server startup. It uses only the startup snapshot;
// checking or editing credentials cannot create another long connection.
func (p *Preferences) Transport() (Transport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.initialErr != nil {
		return nil, p.initialErr
	}
	if p.transport == nil {
		wire, err := configuredWire(p.initial)
		if err != nil || wire == nil {
			return nil, err
		}
		p.transport = wire
		p.active = activeFeishuApp{Enabled: true, AppID: p.initial.AppID}
	}
	return p.transport, nil
}

type preferencesView struct {
	Enabled         bool            `json:"enabled"`
	AppID           string          `json:"app_id"`
	HasSecret       bool            `json:"has_secret"`
	SecretSaved     bool            `json:"secret_saved"`
	Source          string          `json:"source"`
	RestartRequired bool            `json:"restart_required"`
	Active          activeFeishuApp `json:"active"`
}

type activeFeishuApp struct {
	Enabled bool   `json:"enabled"`
	AppID   string `json:"app_id"`
}

func (p *Preferences) current(local *localconfig.Feishu) preferencesView {
	cfg, source, desiredErr := p.desired(local)
	return preferencesView{
		Enabled: cfg.Enabled, AppID: cfg.AppID, HasSecret: cfg.AppSecret != "",
		SecretSaved: local != nil && local.AppSecret != "", Source: source,
		RestartRequired: cfg != p.initial || !sameConfigError(desiredErr, p.initialErr),
		Active:          p.active,
	}
}

func sameConfigError(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Error() == b.Error()
}

func (p *Preferences) Register(r chi.Router) {
	r.Get("/settings/feishu", p.get)
	r.Put("/settings/feishu", p.put)
	r.Delete("/settings/feishu", p.clear)
	r.Post("/settings/feishu/test", p.test)
}

func (p *Preferences) get(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	local, err := p.store.ReadFeishu()
	if err != nil {
		preferencesError(w)
		return
	}
	writePreferences(w, p.current(local))
}

func writePreferences(w http.ResponseWriter, result preferencesView) {
	w.Header().Set("Cache-Control", "no-store")
	platform.JSON(w, http.StatusOK, result)
}

func preferencesError(w http.ResponseWriter) {
	platform.Error(w, http.StatusInternalServerError, "feishu_settings_unavailable", "Feishu settings could not be accessed")
}

type preferencesInput struct {
	Enabled   *bool   `json:"enabled"`
	AppID     *string `json:"app_id"`
	AppSecret *string `json:"app_secret"`
}

// A decoder's details can contain names or literal values from a malformed
// request. Credentials never appear in an error returned to the client.
func decodePreferences(w http.ResponseWriter, r *http.Request, in *preferencesInput) bool {
	w.Header().Set("Cache-Control", "no-store")
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(in); err != nil {
		platform.Error(w, http.StatusBadRequest, "invalid_feishu_settings", "provide valid Feishu settings")
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		platform.Error(w, http.StatusBadRequest, "invalid_feishu_settings", "provide one object with Feishu settings")
		return false
	}
	return true
}

func makeDraft(in preferencesInput, base, retained localconfig.Feishu) localconfig.Feishu {
	result := localconfig.Feishu{Enabled: base.Enabled, AppID: base.AppID}
	if in.Enabled != nil {
		result.Enabled = *in.Enabled
	}
	if in.AppID != nil {
		result.AppID = strings.TrimSpace(*in.AppID)
	}
	if in.AppSecret != nil {
		result.AppSecret = strings.TrimSpace(*in.AppSecret)
	}
	if result.AppSecret == "" && result.AppID != "" && result.AppID == retained.AppID {
		result.AppSecret = retained.AppSecret
	}
	return result
}

func validateDraft(w http.ResponseWriter, cfg localconfig.Feishu, needCredentials bool) bool {
	if (cfg.AppID != "" && (len(cfg.AppID) > 128 || !messageIDPattern.MatchString(cfg.AppID))) || len(cfg.AppSecret) > 4096 ||
		strings.ContainsAny(cfg.AppSecret, "\x00\r\n") || (cfg.AppID == "" && (needCredentials || cfg.AppSecret != "")) {
		platform.Error(w, http.StatusBadRequest, "invalid_feishu_settings", "provide a valid Feishu App ID and credentials")
		return false
	}
	if needCredentials && cfg.AppSecret == "" {
		platform.Error(w, http.StatusBadRequest, "app_secret_required", "enter the App Secret for this application")
		return false
	}
	return true
}

func (p *Preferences) put(w http.ResponseWriter, r *http.Request) {
	var in preferencesInput
	if !decodePreferences(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		platform.Error(w, http.StatusBadRequest, "invalid_feishu_settings", "enabled must be specified")
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	local, err := p.store.ReadFeishu()
	if err != nil {
		preferencesError(w)
		return
	}
	base, _, _ := p.desired(local)
	var retained localconfig.Feishu
	if local != nil {
		retained = *local
	}
	draft := makeDraft(in, base, retained)
	if !validateDraft(w, draft, draft.Enabled) {
		return
	}
	if err := p.store.SaveFeishu(&draft); err != nil {
		preferencesError(w)
		return
	}
	writePreferences(w, p.current(&draft))
}

func (p *Preferences) clear(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.store.SaveFeishu(nil); err != nil {
		preferencesError(w)
		return
	}
	writePreferences(w, p.current(nil))
}

const credentialPath = "/open-apis/auth/v3/tenant_access_token/internal"

func (p *Preferences) test(w http.ResponseWriter, r *http.Request) {
	var in preferencesInput
	if !decodePreferences(w, r, &in) {
		return
	}
	p.mu.Lock()
	local, err := p.store.ReadFeishu()
	base, _, _ := p.desired(local)
	draft := makeDraft(in, base, base)
	p.mu.Unlock()
	if err != nil {
		preferencesError(w)
		return
	}
	if !validateDraft(w, draft, true) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	err = validateCredentials(ctx, feishuAPIOrigin, feishuHTTPClient(), draft)
	switch {
	case errors.Is(err, errCredentialRejected):
		platform.Error(w, http.StatusUnprocessableEntity, "feishu_test_rejected", "Feishu rejected this verification request. Credentials have not been verified")
	case err != nil:
		platform.Error(w, http.StatusBadGateway, "feishu_test_unavailable", "Feishu credential verification is unavailable")
	default:
		platform.JSON(w, http.StatusOK, map[string]any{"ok": true, "app_id": draft.AppID, "checked_at": stamp(time.Now())})
	}
}

var errCredentialRejected = errors.New("Feishu credentials rejected")
var errCredentialCheck = errors.New("Feishu credential check unavailable")

// The official tenant-token endpoint checks credentials without creating a
// websocket, subscribing to events, or sending a message. The token is discarded.
func validateCredentials(ctx context.Context, origin string, client *http.Client, cfg localconfig.Feishu) error {
	payload, err := json.Marshal(map[string]string{"app_id": cfg.AppID, "app_secret": cfg.AppSecret})
	if err != nil {
		return errCredentialCheck
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+credentialPath, bytes.NewReader(payload))
	if err != nil {
		return errCredentialCheck
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return errCredentialCheck
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return errCredentialRejected
	case http.StatusOK:
	default:
		return errCredentialCheck
	}
	var out struct {
		Code  *int   `json:"code"`
		Token string `json:"tenant_access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<10)).Decode(&out); err != nil || out.Code == nil {
		return errCredentialCheck
	}
	if *out.Code != 0 {
		return errCredentialRejected
	}
	if out.Token == "" {
		return errCredentialCheck
	}
	return nil
}
