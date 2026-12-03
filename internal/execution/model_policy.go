package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

// ModelPolicyMigration stores operator preferences and accepted model bindings.
const ModelPolicyMigration = `-- +goose Up
CREATE TABLE execution_model_policy (
  singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
  revision INTEGER NOT NULL CHECK(revision > 0),
  guidance TEXT NOT NULL,
  presets_json TEXT NOT NULL,
  defaults_json TEXT NOT NULL
);
ALTER TABLE runs ADD COLUMN model_selection TEXT NOT NULL DEFAULT '';
ALTER TABLE pending_events ADD COLUMN model_selection TEXT NOT NULL DEFAULT '';
ALTER TABLE schedules ADD COLUMN model_selection TEXT NOT NULL DEFAULT '';
ALTER TABLE schedules ADD COLUMN model_request TEXT NOT NULL DEFAULT '{}';
`

type ModelPreset struct {
	ID              string `json:"id"`
	Profile         string `json:"profile"`
	Model           string `json:"model"`
	Effort          string `json:"effort,omitempty"`
	Launcher        string `json:"launcher,omitempty"`
	launcherBinding string
}

type savedModelPreset struct {
	ModelPreset
	Binding string `json:"launcher_binding,omitempty"`
}

func encodeModelPresets(presets []ModelPreset) string {
	saved := make([]savedModelPreset, len(presets))
	for i, preset := range presets {
		saved[i] = savedModelPreset{preset, preset.launcherBinding}
	}
	return marshal(saved)
}

type ModelDefaults struct {
	Manager  string `json:"manager,omitempty"`
	Worker   string `json:"worker,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
}

type ModelRole struct {
	ID          string `json:"id"`
	PresetID    string `json:"preset_id"`
	Description string `json:"description,omitempty"`
}

// The saved bindings extend the original defaults JSON. HTTP clients still edit
// defaults and custom roles independently using the same policy revision.
type savedModelBindings struct {
	ModelDefaults
	Roles []ModelRole `json:"roles,omitempty"`
}

type ModelPolicy struct {
	Roles    []ModelRole   `json:"roles"`
	Revision int           `json:"revision"`
	Guidance string        `json:"guidance"`
	Presets  []ModelPreset `json:"presets"`
	Defaults ModelDefaults `json:"defaults"`
}

type modelPolicyChange struct {
	Roles    *[]ModelRole   `json:"roles"`
	Revision *int           `json:"revision"`
	Guidance *string        `json:"guidance"`
	Presets  *[]ModelPreset `json:"presets"`
	Defaults *ModelDefaults `json:"defaults"`
}

// CurrentModelPolicy returns registered choices and operator guidance separately.
// Guidance never adds an available model or changes a runtime binding.
func CurrentModelPolicy(ctx context.Context, q queryer) (ModelPolicy, error) {
	policy := ModelPolicy{Presets: []ModelPreset{}, Roles: []ModelRole{}}
	var presets, defaults string
	err := q.QueryRowContext(ctx, `SELECT revision,guidance,presets_json,defaults_json
		FROM execution_model_policy WHERE singleton=1`).Scan(&policy.Revision, &policy.Guidance, &presets, &defaults)
	if errors.Is(err, sql.ErrNoRows) {
		return policy, nil
	}
	if err != nil {
		return ModelPolicy{}, err
	}
	var saved []savedModelPreset
	if err = json.Unmarshal([]byte(presets), &saved); err != nil {
		return ModelPolicy{}, err
	}
	for _, row := range saved {
		preset := row.ModelPreset
		preset.launcherBinding = row.Binding
		policy.Presets = append(policy.Presets, preset)
	}
	bindings := savedModelBindings{Roles: policy.Roles}
	err = json.Unmarshal([]byte(defaults), &bindings)
	policy.Defaults, policy.Roles = bindings.ModelDefaults, bindings.Roles
	return policy, err
}

var presetIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
var nativeModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)

func validateNativeModel(profile, model, effort string) error {
	if profile != "codex" && profile != "dsh" {
		return invalid("model profile must be codex or dsh")
	}
	if !nativeModelPattern.MatchString(model) {
		return invalid("model must be a runtime model identifier of at most 128 characters")
	}
	if effort == "" {
		return nil
	}
	if profile == "dsh" {
		if !slices.Contains([]string{"off", "low", "high", "max"}, effort) {
			return invalid("DSH effort must be off, low, high or max")
		}
		return nil
	}
	if !slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"}, effort) {
		return invalid("invalid Codex effort")
	}
	return nil
}

func (p ModelPolicy) validate() error {
	if strings.ContainsRune(p.Guidance, 0) {
		return invalid("model guidance must not contain a null character")
	}
	if utf8.RuneCountInString(p.Guidance) > 4000 {
		return invalid("model guidance must contain at most 4000 characters")
	}
	ids := make(map[string]bool, len(p.Presets))
	for _, preset := range p.Presets {
		if !presetIDPattern.MatchString(preset.ID) {
			return invalid("model preset id must start with a letter or digit and contain at most 64 letters, digits, dots, dashes or underscores")
		}
		if ids[preset.ID] {
			return invalid("model preset IDs must be unique")
		}
		ids[preset.ID] = true
		if preset.Launcher != "" {
			if preset.Profile != "codex" || !presetIDPattern.MatchString(preset.Launcher) {
				return invalid("launcher must be a valid Codex Worker launcher alias")
			}
			if preset.ID == p.Defaults.Manager {
				return invalid("a Codex Worker launcher cannot be the Manager default")
			}
		}
		if err := validateNativeModel(preset.Profile, preset.Model, preset.Effort); err != nil {
			return err
		}
	}
	usedRoles := make(map[string]bool)
	for _, role := range p.Roles {
		if !presetIDPattern.MatchString(role.ID) || builtinModelRole(role.ID) || usedRoles[role.ID] {
			return invalid("custom model role IDs must be valid unique identifiers distinct from built-in roles")
		}
		usedRoles[role.ID] = true
		if !ids[role.PresetID] {
			return invalid("each model role must refer to a configured preset")
		}
		if strings.ContainsRune(role.Description, 0) || utf8.RuneCountInString(role.Description) > 512 {
			return invalid("model role description must contain at most 512 characters and no NUL")
		}
	}
	for _, id := range []string{p.Defaults.Manager, p.Defaults.Worker, p.Defaults.Reviewer} {
		if id != "" && !ids[id] {
			return invalid("each model default must refer to a configured preset")
		}
	}
	return nil
}

func builtinModelRole(role string) bool {
	return role == "manager" || role == "worker" || role == "reviewer"
}

func (p ModelPolicy) rolePreset(role string) (string, bool) {
	switch role {
	case "manager":
		return p.Defaults.Manager, true
	case "worker":
		return p.Defaults.Worker, true
	case "reviewer":
		return p.Defaults.Reviewer, true
	}
	for _, custom := range p.Roles {
		if custom.ID == role {
			return custom.PresetID, true
		}
	}
	return "", false
}

func (p ModelPolicy) ValidateModelRole(role string) error {
	if _, ok := p.rolePreset(role); role != "" && !ok {
		return invalid("model_role is not registered")
	}
	return nil
}

// ResolvePreset selects an explicit preset or a compatible role default.
func (p ModelPolicy) ResolvePreset(profile, purpose, requested string) (ModelPreset, error) {
	selected := requested
	if selected == "" {
		selected, _ = p.rolePreset(purpose)
	}
	if selected == "" {
		return ModelPreset{}, nil
	}
	for _, preset := range p.Presets {
		if preset.ID != selected {
			continue
		}
		if profile == "" || preset.Profile == profile {
			return preset, nil
		}
		if requested != "" || !builtinModelRole(purpose) {
			return ModelPreset{}, invalid("model preset belongs to a different runtime profile")
		}
		return ModelPreset{}, nil
	}
	return ModelPreset{}, invalid("model preset is not configured")
}

// ResolveModel validates an explicit native choice against the runtime and catalog.
func (p ModelPolicy) ResolveModel(profile, model, effort string) (ModelPreset, error) {
	if err := validateNativeModel(profile, model, effort); err != nil {
		return ModelPreset{}, err
	}
	if len(p.Presets) == 0 {
		return ModelPreset{Profile: profile, Model: model, Effort: effort}, nil
	}
	requiresLauncher := false
	for _, preset := range p.Presets {
		if preset.Profile == profile && preset.Model == model && preset.Effort == effort {
			if preset.Launcher == "" {
				return preset, nil
			}
			requiresLauncher = true
		}
	}
	if requiresLauncher {
		return ModelPreset{}, invalid("this model is registered through a Worker launcher; choose its preset ID")
	}
	return ModelPreset{}, invalid("model and effort do not match a configured choice for this runtime; choose a preset")
}

// Active schedules without a frozen selection resolve their purpose at due time.
func (p ModelPolicy) checkScheduledRoles(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT json_extract(model_request,'$.model_role'),profile,role
		FROM schedules WHERE state='active' AND model_selection=''
		AND json_extract(model_request,'$.model_role') IS NOT NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var role, profile, executionRole string
		if err := rows.Scan(&role, &profile, &executionRole); err != nil {
			return err
		}
		if role == "" {
			continue
		}
		if err := p.ValidateModelRole(role); err != nil {
			return conflict("an active schedule still uses model role " + role)
		}
		preset, err := p.ResolvePreset(profile, role, "")
		if err != nil {
			return conflict("model role " + role + " must remain compatible with its active schedule")
		}
		if executionRole == "manager" && preset.Launcher != "" {
			return conflict("an active Manager schedule uses model role " + role + "; choose a Manager-compatible preset")
		}
	}
	return rows.Err()
}

type modelPolicyConflict struct{ current ModelPolicy }

func (modelPolicyConflict) Error() string { return "model policy changed; reload before editing" }

func writeModelPolicy(ctx context.Context, db *sql.DB, change modelPolicyChange) (ModelPolicy, error) {
	if change.Revision == nil || *change.Revision < 0 {
		return ModelPolicy{}, invalid("revision must be a nonnegative integer")
	}
	return record(ctx, db, func(tx *sql.Tx) (ModelPolicy, error) {
		current, err := CurrentModelPolicy(ctx, tx)
		if err != nil {
			return ModelPolicy{}, err
		}
		if *change.Revision != current.Revision {
			return ModelPolicy{}, modelPolicyConflict{current: current}
		}
		next := current
		if change.Guidance != nil {
			next.Guidance = *change.Guidance
		}
		if change.Presets != nil {
			next.Presets = *change.Presets
		}
		if change.Defaults != nil {
			next.Defaults = *change.Defaults
		}
		if change.Roles != nil {
			next.Roles = *change.Roles
		}
		if err := next.validate(); err != nil {
			return ModelPolicy{}, err
		}
		if change.Presets != nil {
			if err := bindWorkerLaunchers(next.Presets, current.Presets); err != nil {
				return ModelPolicy{}, err
			}
		}
		if next.Guidance == current.Guidance && next.Defaults == current.Defaults && slices.Equal(next.Presets, current.Presets) && slices.Equal(next.Roles, current.Roles) {
			return current, nil
		}
		if change.Roles != nil || change.Presets != nil || change.Defaults != nil {
			if err := next.checkScheduledRoles(ctx, tx); err != nil {
				return ModelPolicy{}, err
			}
		}
		next.Revision++
		_, err = tx.ExecContext(ctx, `INSERT INTO execution_model_policy(singleton,revision,guidance,presets_json,defaults_json)
			VALUES(1,?,?,?,?) ON CONFLICT(singleton) DO UPDATE SET revision=excluded.revision,
			guidance=excluded.guidance,presets_json=excluded.presets_json,defaults_json=excluded.defaults_json`,
			next.Revision, next.Guidance, encodeModelPresets(next.Presets), marshal(savedModelBindings{ModelDefaults: next.Defaults, Roles: next.Roles}))
		return next, err
	})
}

// Only the host can approve a binding. Round-tripping the catalog must not
// rebind existing presets after an administrator changes a launcher.
func bindWorkerLaunchers(presets, previous []ModelPreset) error {
	byID := make(map[string]ModelPreset, len(previous))
	for _, preset := range previous {
		byID[preset.ID] = preset
	}
	for i := range presets {
		preset := &presets[i]
		preset.launcherBinding = ""
		if preset.Launcher == "" {
			continue
		}
		if old := byID[preset.ID]; old.Launcher == preset.Launcher {
			preset.launcherBinding = old.launcherBinding
		}
		if preset.launcherBinding == "" {
			_, binding, err := resolveCodexLauncher(preset.Launcher)
			if err != nil {
				return invalid(err.Error())
			}
			preset.launcherBinding = binding
		}
	}
	return nil
}

func registerModelPolicy(router chi.Router, db *sql.DB) {
	router.Get("/settings/models", func(w http.ResponseWriter, r *http.Request) {
		policy, err := CurrentModelPolicy(r.Context(), db)
		reply(w, http.StatusOK, policy, err)
	})
	router.Patch("/settings/models", func(w http.ResponseWriter, r *http.Request) {
		var change modelPolicyChange
		if !platform.Decode(w, r, &change) {
			return
		}
		policy, err := writeModelPolicy(r.Context(), db, change)
		var stale modelPolicyConflict
		if errors.As(err, &stale) {
			platform.JSON(w, http.StatusConflict, map[string]any{
				"error":   map[string]string{"code": "revision_conflict", "message": stale.Error()},
				"current": stale.current,
			})
			return
		}
		reply(w, http.StatusOK, policy, err)
	})
}
