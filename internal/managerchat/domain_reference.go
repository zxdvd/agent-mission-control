package managerchat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/zxdvd/agent-mission-control/internal/ledger"
	"github.com/zxdvd/agent-mission-control/internal/managerops"
	"github.com/zxdvd/agent-mission-control/internal/platform"
)

type domainRecord struct {
	table     string
	label     string
	condition string
	version   string
}

var domainRecords = map[string]domainRecord{
	"work_group":   {"project_work_groups", "title", "", "plan_revision"},
	"project":      {"missions", "title", " AND kind='project'", "revision"},
	"mission":      {"missions", "title", "", "revision"},
	"plan":         {"plans", "title", "", "revision"},
	"plan_entry":   {"plan_entries", "title", "", "revision"},
	"work":         {"work_items", "title", "", "revision"},
	"artifact":     {"artifacts", "title", "", "revision"},
	"verification": {"verifications", "COALESCE(NULLIF(summary,''),subject_uri)", "", ""},
	"attention":    {"attentions", "question", "", "revision"},
	"update":       {"updates", "summary", "", ""},
	"schedule":     {"schedules", "COALESCE(NULLIF(prompt,''),target)", "", "revision"},
	"run":          {"runs", "COALESCE(NULLIF(prompt,''),target)", "", "updated_at"},
	"session":      {"sessions", "native_id", "", "updated_at"},
	"binding":      {"feishu_bindings", "label", " AND unbound_at=''", "revision"},
	"event":        {"events", "kind", "", ""},
	"pending":      {"pending_events", "prompt", "", ""},
}

type missingDomainReference struct {
	Kind    string
	Matches []ActionReference
}

func (err *missingDomainReference) Error() string {
	return "could not unambiguously identify a workspace record"
}

func resolveDomainReference(ctx context.Context, q factQueries, kind, value string) (ActionReference, error) {
	return resolveScopedDomainReference(ctx, q, kind, value, "")
}

func resolveScopedDomainReference(ctx context.Context, q factQueries, kind, value, parentID string) (ActionReference, error) {
	value = strings.TrimSpace(value)
	reference := ActionReference{Kind: kind}
	record, ok := domainRecords[kind]
	if !ok || value == "" || len(value) > 4096 {
		return reference, &missingDomainReference{Kind: kind}
	}
	if kind == "artifact" {
		if canonical, err := canonicalReference(ctx, q, Reference{Kind: "artifact", ID: value}); err == nil {
			value = canonical.ID
		} else if !errors.Is(err, sql.ErrNoRows) {
			return reference, err
		} else if strings.Contains(value, "://") {
			if id, err := ledger.ResolveArtifactURI(ctx, q, value); err == nil {
				value = id
			} else if !errors.Is(err, sql.ErrNoRows) {
				return reference, err
			}
		}
	}
	selectRecord := "SELECT id," + record.label + " FROM " + record.table
	condition, args := record.condition, []any{value}
	if parentID != "" {
		switch kind {
		case "plan_entry":
			condition += " AND plan_id=?"
		case "work_group":
			condition += " AND project_id=?"
		case "work":
			condition += " AND mission_id=?"
		default:
			return reference, managerops.ErrInvalidInput
		}
		args = append(args, parentID)
	}
	err := q.QueryRowContext(ctx, selectRecord+" WHERE id=?"+condition, args...).Scan(&reference.ID, &reference.Label)
	if err == nil {
		reference.Label = domainDisplay(reference.Label, 160)
		return reference, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return reference, err
	}
	lookup := selectRecord + " WHERE " + record.label + "=? COLLATE NOCASE" + condition
	if iid := platform.GitLabMRQueryIID(value); kind == "artifact" && iid != "" {
		lookup = "SELECT a.id,a.uri FROM artifacts a WHERE " + platform.GitLabMRMatchSQL("?")
		args = []any{iid, iid}
	}
	rows, err := q.QueryContext(ctx, lookup+" ORDER BY id LIMIT 5", args...)
	if err != nil {
		return reference, err
	}
	defer rows.Close()
	matches := make([]ActionReference, 0, 2)
	for rows.Next() {
		match := ActionReference{Kind: kind}
		if err := rows.Scan(&match.ID, &match.Label); err != nil {
			return reference, err
		}
		match.Label = domainDisplay(match.Label, 160)
		matches = append(matches, match)
	}
	if err := rows.Err(); err != nil {
		return reference, err
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return reference, &missingDomainReference{Kind: kind, Matches: matches}
}

func resolveDomainRefKinds(ctx context.Context, q factQueries, kinds, value string) (ActionReference, error) {
	if !strings.Contains(kinds, "|") {
		return resolveDomainReference(ctx, q, kinds, value)
	}
	var hits []ActionReference
	for _, kind := range strings.Split(kinds, "|") {
		reference, err := resolveDomainReference(ctx, q, kind, value)
		var problem *missingDomainReference
		switch {
		case err == nil:
			hits = addActionReference(hits, reference)
		case errors.As(err, &problem):
			for _, hit := range problem.Matches {
				hits = addActionReference(hits, hit)
			}
		default:
			return ActionReference{}, err
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	return ActionReference{}, &missingDomainReference{Kind: kinds, Matches: hits}
}

func addActionReference(refs []ActionReference, ref ActionReference) []ActionReference {
	for _, old := range refs {
		if old.ID == ref.ID && (old.Kind == ref.Kind || old.Kind == "mission" && ref.Kind == "project" || old.Kind == "project" && ref.Kind == "mission") {
			return refs
		}
	}
	return append(refs, ref)
}

type domainVersion struct {
	Ref   ActionReference `json:"ref"`
	Value string          `json:"value"`
}

func readDomainVersion(ctx context.Context, q reader, ref ActionReference) (string, error) {
	var version string
	record, ok := domainRecords[ref.Kind]
	if !ok || record.version == "" {
		return version, nil
	}
	err := q.QueryRowContext(ctx, "SELECT "+record.version+" FROM "+record.table+" WHERE id=?"+record.condition, ref.ID).Scan(&version)
	return version, err
}

func operationVersions(ctx context.Context, q reader, refs []ActionReference) ([]domainVersion, error) {
	var versions []domainVersion
	for _, ref := range refs {
		version, err := readDomainVersion(ctx, q, ref)
		if err != nil {
			return nil, err
		}
		if version != "" {
			versions = append(versions, domainVersion{Ref: ref, Value: version})
		}
	}
	return versions, nil
}

// resolveOperation takes the same record identifiers as Web forms. Names are
// accepted only when their exact match identifies one canonical record.
func resolveOperation(ctx context.Context, q factQueries, operation managerops.Operation, call managerops.Input, input ReasoningInput) (managerops.Input, []ActionReference, error) {
	var refs []ActionReference
	var root any
	if operation.Body != nil && len(call.Body) > 0 {
		decoder := json.NewDecoder(strings.NewReader(string(call.Body)))
		decoder.UseNumber()
		if err := decoder.Decode(&root); err != nil {
			return call, nil, err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return call, nil, managerops.ErrInvalidInput
		}
	}
	body, _ := root.(map[string]any)
	if operation.Name == "move_work_group" && body != nil {
		if err := prepareWorkGroupMove(ctx, q, call, body, input); err != nil {
			return call, nil, err
		}
	}
	resolveMap := func(values map[string]string, fields map[string]managerops.Field, target *ActionReference) error {
		keys := sortedDomainKeys(fields)
		if fields["id"].Reference == "plan" && fields["entryID"].Reference == "plan_entry" {
			keys = []string{"id", "entryID"}
		}
		for _, key := range keys {
			field, value := fields[key], values[key]
			if value == "" || field.Reference == "" {
				continue
			}
			kind := field.Reference
			if from, ok := strings.CutPrefix(kind, "$"); ok {
				kind = values[from]
				if kind == "" {
					kind, _ = body[from].(string)
				}
			}
			// Named Manager execution targets are scopes, not saved records.
			if kind == "" || kind == "manager" {
				continue
			}
			var ref ActionReference
			var err error
			if kind == "plan_entry" && key == "entryID" && target.Kind == "plan" {
				ref, err = resolveScopedDomainReference(ctx, q, kind, value, target.ID)
			} else {
				ref, err = resolveDomainRefKinds(ctx, q, kind, value)
			}
			if err != nil {
				return err
			}
			values[key] = ref.ID
			refs = addActionReference(refs, ref)
			*target = ref
		}
		return nil
	}
	var pathTarget, queryTarget ActionReference
	if err := resolveMap(call.Path, operation.Path, &pathTarget); err != nil {
		return call, refs, err
	}
	if operation.Name == "get_group_plan" || operation.Name == "save_group_plan" {
		group, err := resolveScopedDomainReference(ctx, q, "work_group", call.Path["groupID"], pathTarget.ID)
		if err != nil {
			return call, refs, err
		}
		call.Path["groupID"] = group.ID
	}
	if err := resolveMap(call.Query, operation.Query, &queryTarget); err != nil {
		return call, refs, err
	}
	for key, field := range operation.Query {
		if field.Source != "revision" || pathTarget.ID == "" {
			continue
		}
		var err error
		if call.Query == nil {
			call.Query = map[string]string{}
		}
		if call.Query[key] == "" {
			call.Query[key], err = readDomainVersion(ctx, q, pathTarget)
			if err != nil {
				return call, refs, err
			}
		}
	}
	if operation.Body != nil {
		if operation.Body.Type == "object" && root == nil {
			root = map[string]any{}
		}
		if root != nil {
			if err := resolveOperationBody(ctx, q, root, *operation.Body, pathTarget, &refs); err != nil {
				return call, refs, err
			}
			switch operation.Name {
			case "create_run":
				bindProjectManagerTarget(body, input.Message.ProjectID)
			case "batch_create_runs":
				items, _ := root.([]any)
				for _, item := range items {
					run, _ := item.(map[string]any)
					bindProjectManagerTarget(run, input.Message.ProjectID)
				}
			}
			var err error
			call.Body, err = json.Marshal(root)
			if err != nil {
				return call, refs, err
			}
		}
	}
	return call, refs, nil
}

// A project is also a mission record. Once both references have resolved to
// the same project, an explicit Manager role can use its normal project binding.
func bindProjectManagerTarget(run map[string]any, selected string) {
	project, _ := run["project_id"].(string)
	if project == "" || (selected != "" && project != selected) {
		return
	}
	if run["role"] == "manager" && run["target_kind"] == "mission" && run["target"] == project {
		run["target_kind"] = "manager"
		delete(run, "target") // Use the standard default Manager for this project.
	}
}

func resolveOperationBody(ctx context.Context, q factQueries, value any, field managerops.Field, pathTarget ActionReference, refs *[]ActionReference) error {
	switch value := value.(type) {
	case map[string]any:
		if field.Type == "object" || field.Type == "batch" {
			return resolveOperationFields(ctx, q, value, field.Fields, pathTarget, refs)
		}
	case []any:
		if field.Items == nil {
			return nil
		}
		if len(value) > 100 {
			return managerops.ErrInvalidInput
		}
		for i, item := range value {
			if text, ok := item.(string); ok && text != "" && field.Items.Reference != "" {
				ref, err := resolveDomainRefKinds(ctx, q, field.Items.Reference, text)
				if err != nil {
					return err
				}
				value[i] = ref.ID
				*refs = addActionReference(*refs, ref)
				continue
			}
			if err := resolveOperationBody(ctx, q, item, *field.Items, pathTarget, refs); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveOperationFields(ctx context.Context, q factQueries, values map[string]any, fields map[string]managerops.Field, pathTarget ActionReference, refs *[]ActionReference) error {
	target := pathTarget
	keys := sortedDomainKeys(fields)
	for _, key := range keys {
		field := fields[key]
		value, _ := values[key].(string)
		if value == "" || field.Reference == "" {
			continue
		}
		kind := field.Reference
		if from, ok := strings.CutPrefix(kind, "$"); ok {
			kind, _ = values[from].(string)
		}
		if kind == "" || kind == "manager" {
			continue
		}
		ref, err := resolveDomainRefKinds(ctx, q, kind, value)
		if err != nil {
			return err
		}
		values[key] = ref.ID
		*refs = addActionReference(*refs, ref)
		if target.ID == "" {
			target = ref
		}
	}
	for _, key := range keys {
		field := fields[key]
		value := values[key]
		if field.Source == "revision" && value == nil && target.ID != "" {
			version, err := readDomainVersion(ctx, q, target)
			if err != nil {
				return err
			}
			if _, err := strconv.ParseInt(version, 10, 64); err == nil {
				values[key] = json.Number(version)
			}
		}
		if err := resolveOperationBody(ctx, q, value, field, pathTarget, refs); err != nil {
			return err
		}
	}
	return nil
}

func sortedDomainKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func domainReferenceText(ref ActionReference) string {
	if ref.ID == "" {
		return ref.Label
	}
	if ref.Label == "" || ref.Label == ref.ID {
		return ref.ID
	}
	return fmt.Sprintf("%s (%s)", ref.Label, ref.ID)
}
