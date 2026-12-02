package managerops

import (
	"encoding/json"
	"errors"

	"github.com/zxdvd/agent-mission-control/internal/localconfig"
)

const (
	SecureSCMSettings    = "scm-settings"
	SecureFeishuSettings = "feishu-settings"
	SecureFeishuPairing  = "feishu-pairing"
)

var scmDraft = func() *Field {
	source := object(merge(nil, "user projects", map[string]Field{"enabled": boolField}))
	draft := object(merge(nil, "discovery_interval watch_interval terminal_interval activity_window", map[string]Field{
		"gitlab": source, "gerrit": source,
	}))
	return &draft
}()

func integrationOperations() []Operation {
	scmDestination := []string{"gitlab.url", "gitlab.ssh_alias", "gerrit.url", "gerrit.ssh_alias"}
	return []Operation{
		{Name: "list_discovery_sources", Description: "Read configured SCM discovery and provider sync statuses", Method: get, Route: "/discovery"},
		{Name: "refresh_discovery", Description: "Queue discovery on one or all configured SCM providers", Method: post, Route: "/discovery/refresh",
			Query: map[string]Field{"provider": option("gitlab", "gerrit")}},
		{Name: "get_scm_settings", Description: "Read saved and active SCM providers, account filters and intervals", Method: get, Route: "/settings/scm"},
		{Name: "save_scm_settings", Description: "Save SCM provider account filters, enabled state or observation intervals. New connection destinations use the Web form.", Method: put, Route: "/settings/scm",
			Body: scmDraft, SecureForm: SecureSCMSettings, SecureFields: scmDestination, UsesSCMDraft: true},
		{Name: "test_scm_settings", Description: "Test an already configured SCM destination with saved credentials. New connection destinations use the Web form.", Method: post, Route: "/settings/scm/test",
			Body: scmDraft, SecureForm: SecureSCMSettings, SecureFields: scmDestination, UsesSCMDraft: true},
		{Name: "reset_scm_settings", Description: "Clear Web-saved SCM configuration and use server configuration after restart", Method: del, Route: "/settings/scm", Confirm: true},
		{Name: "get_feishu_settings", Description: "Read enabled state, app ID, credential status and restart requirement", Method: get, Route: "/settings/feishu"},
		{Name: "save_feishu_settings", Description: "Save Feishu enabled state and app ID. Enter a new App Secret in the Web form.", Method: put, Route: "/settings/feishu",
			Body: payload(map[string]Field{"enabled": required(boolField), "app_id": stringField}), SecureForm: SecureFeishuSettings, SecureFields: []string{"app_secret"}},
		{Name: "test_feishu_settings", Description: "Test a Feishu app with existing credentials. Enter a new App Secret in the Web form.", Method: post, Route: "/settings/feishu/test",
			Body: payload(fields("app_id")), SecureForm: SecureFeishuSettings, SecureFields: []string{"app_secret"}},
		{Name: "reset_feishu_settings", Description: "Clear Web-saved Feishu settings and their saved App Secret", Method: del, Route: "/settings/feishu", Confirm: true},
		{Name: "get_feishu_status", Description: "Read Feishu connection, binding and incoming message status", Method: get, Route: "/feishu/status"},
		{Name: "create_feishu_pairing", Description: "Generate a one-time Feishu pairing credential in the private Web form", Method: post, Route: "/feishu/pairing",
			Body:        payload(map[string]Field{"label": required(stringField), "profile": option("", "codex", "dsh"), "cwd": stringField}),
			BrowserOnly: true, SecureForm: SecureFeishuPairing},
		{Name: "list_feishu_bindings", Description: "List Feishu conversation bindings and their enabled state", Method: get, Route: "/feishu/bindings"},
		{Name: "update_feishu_binding", Description: "Pause or restore a Feishu conversation binding", Method: patch, Route: "/feishu/bindings/{id}", Path: recordPath("binding"),
			Body: payload(map[string]Field{"enabled": required(boolField), "revision": required(revision)})},
		{Name: "set_feishu_digest", Description: "Choose or disable the single Feishu group that receives workspace and Manager Chat digests", Method: put, Route: "/feishu/bindings/{id}/digest", Path: recordPath("binding"),
			Body: payload(map[string]Field{"enabled": required(boolField), "revision": required(revision)}), Confirm: true},
		{Name: "remove_feishu_binding", Description: "Permanently unlink a Feishu conversation binding", Method: del, Route: "/feishu/bindings/{id}", Path: recordPath("binding"),
			Query: map[string]Field{"revision": required(revision)}, Confirm: true},
	}
}

// WithSCMDraft hydrates a partial chat draft with the server's saved or active
// settings. The reasoner never supplies or receives a writable destination.
func WithSCMDraft(body, settings []byte) ([]byte, error) {
	var existing struct {
		Saved  *localconfig.SCM `json:"saved"`
		Active *localconfig.SCM `json:"active"`
	}
	if err := json.Unmarshal(settings, &existing); err != nil {
		return nil, errors.New("could not load current SCM settings")
	}
	current := existing.Saved
	if current == nil {
		current = existing.Active
	}
	if current == nil {
		return nil, errors.New("current SCM settings are unavailable")
	}
	if len(body) == 0 {
		return json.Marshal(current)
	}
	value, err := decode(body)
	if err != nil {
		return nil, ErrInvalidInput
	}
	if err := validate(*scmDraft, value, "body"); err != nil {
		return nil, err
	}
	var draft struct {
		GitLab            *scmSourceDraft `json:"gitlab"`
		Gerrit            *scmSourceDraft `json:"gerrit"`
		DiscoveryInterval *string         `json:"discovery_interval"`
		WatchInterval     *string         `json:"watch_interval"`
		TerminalInterval  *string         `json:"terminal_interval"`
		ActivityWindow    *string         `json:"activity_window"`
	}
	if err := json.Unmarshal(body, &draft); err != nil {
		return nil, ErrInvalidInput
	}
	for _, field := range []struct{ dest, value *string }{
		{&current.DiscoveryInterval, draft.DiscoveryInterval}, {&current.WatchInterval, draft.WatchInterval},
		{&current.TerminalInterval, draft.TerminalInterval}, {&current.ActivityWindow, draft.ActivityWindow},
	} {
		if field.value != nil {
			*field.dest = *field.value
		}
	}
	applySCMSourceDraft(&current.GitLab, draft.GitLab)
	applySCMSourceDraft(&current.Gerrit, draft.Gerrit)
	if current.GitLab.Enabled && current.GitLab.URL == "" ||
		current.Gerrit.Enabled && (current.Gerrit.URL == "" || current.Gerrit.SSHAlias == "") {
		return nil, ErrSecureForm
	}
	return json.Marshal(current)
}

type scmSourceDraft struct {
	Enabled  *bool   `json:"enabled"`
	User     *string `json:"user"`
	Projects *string `json:"projects"`
}

func applySCMSourceDraft(source *localconfig.Source, draft *scmSourceDraft) {
	if draft == nil {
		return
	}
	if draft.Enabled != nil {
		source.Enabled = *draft.Enabled
	}
	if draft.User != nil {
		source.User = *draft.User
	}
	if draft.Projects != nil {
		source.Projects = *draft.Projects
	}
}
