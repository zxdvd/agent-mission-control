package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// ModelSelection records the arguments selected for an execution. It is not
// evidence that the provider served the requested model.
type ModelSelection struct {
	ModelRole       string `json:"model_role,omitempty"`
	PresetID        string `json:"preset_id,omitempty"`
	Profile         string `json:"profile"`
	Model           string `json:"model,omitempty"`
	Effort          string `json:"effort,omitempty"`
	Launcher        string `json:"launcher,omitempty"`
	LauncherBinding string `json:"launcher_binding,omitempty"`
	Source          string `json:"source"`
	Reason          string `json:"reason,omitempty"`
	Locked          bool   `json:"locked"`
	SelectedByRunID string `json:"selected_by_run_id,omitempty"`
}

type modelRequest struct {
	ModelPreset string `json:"model_preset,omitempty"`
	Model       string `json:"model,omitempty"`
	ModelEffort string `json:"model_effort,omitempty"`
	ModelRole   string `json:"model_role,omitempty"`
	ModelReason string `json:"model_reason,omitempty"`
	ModelLocked bool   `json:"model_locked,omitempty"`
}

func (r *modelRequest) normalize() error {
	r.ModelPreset = strings.TrimSpace(r.ModelPreset)
	r.Model = strings.TrimSpace(r.Model)
	r.ModelEffort = strings.TrimSpace(r.ModelEffort)
	r.ModelRole = strings.TrimSpace(r.ModelRole)
	r.ModelReason = strings.TrimSpace(r.ModelReason)
	if r.ModelPreset != "" && (r.Model != "" || r.ModelEffort != "") {
		return invalid("choose either model_preset or model and model_effort")
	}
	if r.Model == "" && r.ModelEffort != "" {
		return invalid("model_effort requires model")
	}
	if len(r.ModelReason) > 512 || strings.ContainsRune(r.ModelReason, 0) {
		return invalid("model_reason must be at most 512 bytes and contain no NUL")
	}
	return nil
}

func (r modelRequest) concrete() bool { return r.ModelPreset != "" || r.Model != "" }

func modelSelectionJSON(model *ModelSelection) string {
	if model == nil {
		return ""
	}
	return marshal(model)
}

func parseModelSelection(raw string) (*ModelSelection, error) {
	if raw == "" {
		return nil, nil
	}
	var model ModelSelection
	err := json.Unmarshal([]byte(raw), &model)
	return &model, err
}

type executionModel struct {
	model, effort, launcher, binding string
}

func (m *ModelSelection) executionModel() executionModel {
	if m == nil {
		return executionModel{}
	}
	return executionModel{m.Model, m.Effort, m.Launcher, m.LauncherBinding}
}

func sameExecutionModel(a, b *ModelSelection) bool {
	return a.executionModel() == b.executionModel()
}

func pinnedModel(ctx context.Context, q queryer, session string) (*ModelSelection, error) {
	raw, err := scanString(q.QueryRowContext(ctx, `SELECT model_selection FROM runs WHERE session_id=?
		AND status<>'queued' ORDER BY created_at DESC,id DESC LIMIT 1`, session))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseModelSelection(raw)
}

type modelAuthority struct {
	ongoingProject string
	runID          string
	locked         *ModelSelection
}

func dispatchModelAuthority(ctx context.Context, q queryer, token string) (modelAuthority, error) {
	if token == "" {
		return modelAuthority{}, nil
	}
	parent, hash, err := lookupContext(ctx, q, token)
	if err != nil {
		return modelAuthority{}, err
	}
	if !activeContext(parent, hash) {
		return modelAuthority{}, ErrStaleExecutionContext
	}
	authority := modelAuthority{runID: parent.ID}
	if strings.HasPrefix(parent.scope, projectGrantScope) {
		authority.ongoingProject = parent.ProjectID
	}
	if parent.ModelSelection != nil && parent.ModelSelection.Locked {
		authority.locked = parent.ModelSelection
	}
	return authority, nil
}

func (a modelAuthority) accepts(selection *ModelSelection) bool {
	return a.locked == nil || (selection != nil && selection.Locked && selection.Profile == a.locked.Profile && sameExecutionModel(selection, a.locked))
}

func lockedModelConflict() error {
	return reject(409, "model_locked", "this execution requires the locked model and runtime on its delegations")
}

func setInheritedModel(d *Dispatch, parent *ModelSelection, explicitProfile string) error {
	if explicitProfile != "" && explicitProfile != parent.Profile ||
		d.SessionID != "" && d.Profile != parent.Profile ||
		d.ModelPreset != "" && d.ModelPreset != parent.PresetID ||
		d.Model != "" && (d.Model != parent.Model || d.ModelEffort != parent.Effort) {
		return lockedModelConflict()
	}
	selected := *parent
	selected.Source = "inherited_lock"
	if d.ModelReason != "" {
		selected.Reason = d.ModelReason
	}
	d.Profile, d.model = selected.Profile, &selected
	return nil
}

func resolveDispatchModel(ctx context.Context, q queryer, d *Dispatch, authority modelAuthority, explicitProfile string) error {
	if err := d.modelRequest.normalize(); err != nil {
		return err
	}
	policy, err := CurrentModelPolicy(ctx, q)
	if err != nil {
		return err
	}
	if err = policy.ValidateModelRole(d.ModelRole); err != nil {
		return err
	}
	var pinned *ModelSelection
	if d.SessionID != "" {
		var err error
		pinned, err = pinnedModel(ctx, q, d.SessionID)
		if err != nil {
			return err
		}
	}
	switch {
	case authority.locked != nil:
		if err := setInheritedModel(d, authority.locked, explicitProfile); err != nil {
			return err
		}
	case d.SessionID != "" && !d.modelRequest.concrete():
		if pinned != nil {
			selection := *pinned
			selection.Source = "pinned_session"
			if d.ModelReason != "" {
				selection.Reason = d.ModelReason
			}
			selection.Locked = selection.Locked || d.ModelLocked
			d.model = &selection
		} else if d.ModelRole != "" {
			// A purpose on a resumed legacy session records the request without
			// filling in model parameters the original session never recorded.
			d.model = &ModelSelection{Profile: d.Profile, Source: "pinned_session", Reason: d.ModelReason}
		}
	default:
		if err := resolvePolicyModel(policy, d, explicitProfile); err != nil {
			return err
		}
	}
	if d.model != nil && d.model.Launcher != "" && d.Role != "worker" {
		return invalid("the selected launcher is only available to Codex Workers")
	}
	if d.SessionID != "" && !sameExecutionModel(d.model, pinned) {
		return reject(409, "session_model_conflict", "the pinned session uses a different model, effort or launcher; choose a new session")
	}
	if d.ModelLocked && (d.model == nil || d.model.Model == "") {
		return invalid("model_locked requires a concrete selected model")
	}
	if d.model != nil {
		d.model.ModelRole = d.ModelRole
	}
	if d.model != nil && authority.runID != "" {
		d.model.SelectedByRunID = authority.runID
	}
	return nil
}

func resolvePolicyModel(policy ModelPolicy, d *Dispatch, explicitProfile string) error {
	var err error
	purpose := d.Role
	if d.ModelRole != "" {
		purpose = d.ModelRole
	}
	var preset ModelPreset
	source := "role_default"
	switch {
	case d.Model != "":
		preset, err = policy.ResolveModel(roleProfile(*d), d.Model, d.ModelEffort)
		source = "explicit_model"
	case d.ModelPreset != "":
		profile := explicitProfile
		if d.SessionID != "" {
			profile = d.Profile
		}
		preset, err = policy.ResolvePreset(profile, purpose, d.ModelPreset)
		source = "explicit"
	default:
		preset, err = policy.ResolvePreset(d.Profile, purpose, "")
	}
	if err != nil {
		return err
	}
	if preset.Profile != "" {
		d.Profile = preset.Profile
		d.model = &ModelSelection{PresetID: preset.ID, Profile: preset.Profile, Model: preset.Model,
			Effort: preset.Effort, Launcher: preset.Launcher, LauncherBinding: preset.launcherBinding, Source: source, Reason: d.ModelReason, Locked: d.ModelLocked}
	}
	return nil
}

func configureScheduleModel(ctx context.Context, q queryer, s *Schedule, previous Schedule, change scheduleChange, created bool, declaredProfile string) error {
	if err := s.modelRequest.normalize(); err != nil {
		return err
	}
	if change.modelFromRun != nil {
		s.model, s.ModelSelection = change.modelFromRun, change.modelFromRun
		s.ModelLocked = change.modelFromRun.Locked
		return nil
	}
	changed := created || s.ModelPreset != previous.ModelPreset || s.Model != previous.Model ||
		s.ModelEffort != previous.ModelEffort || s.ModelRole != previous.ModelRole || s.SessionID != previous.SessionID || s.Profile != previous.Profile || s.Role != previous.Role
	authority := change.modelAuthority
	if s.State != "active" && !changed && s.modelRequest == previous.modelRequest {
		return nil
	}
	if !changed && previous.model != nil && authority.locked == nil {
		if change.ModelReason == nil && change.ModelLocked == nil {
			return nil
		}
		if s.ModelLocked || s.modelRequest.concrete() || s.SessionID != "" {
			selection := *previous.model
			if change.ModelReason != nil {
				selection.Reason = s.ModelReason
			}
			if change.ModelLocked != nil {
				selection.Locked = s.ModelLocked
			}
			s.model, s.ModelSelection = &selection, &selection
			return nil
		}
	}
	if !changed && authority.locked != nil && previous.model != nil &&
		(previous.model.Profile != authority.locked.Profile || !sameExecutionModel(previous.model, authority.locked)) {
		return lockedModelConflict()
	}
	if !s.modelRequest.concrete() && !s.ModelLocked && s.SessionID == "" && authority.locked == nil {
		if s.ModelRole != "" {
			candidate := s.Dispatch
			if err := resolveDispatchModel(ctx, q, &candidate, authority, declaredProfile); err != nil {
				return err
			}
		}
		s.model, s.ModelSelection = nil, nil
		return nil
	}
	candidate := s.Dispatch
	candidate.model = nil
	if err := resolveDispatchModel(ctx, q, &candidate, authority, declaredProfile); err != nil {
		return err
	}
	s.model, s.ModelSelection = candidate.model, candidate.model
	if s.model != nil && s.model.Locked {
		s.ModelLocked = true
	}
	return nil
}
