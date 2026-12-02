package platform

import (
	"database/sql/driver"
	"encoding/json"
	"regexp"
	"strings"

	"modernc.org/sqlite"
)

var workIdentifier = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_]{1,31}-[0-9]{1,18})|(?i:AR)(?:[ \t]+|[ \t]*[:：][ \t]*)([0-9]{10})`)
var bareARNumber = regexp.MustCompile(`^[0-9]{10}$`)

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("pmc_work_identifiers", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		text, _ := args[0].(string)
		matches := []string{}
		for _, indexes := range workIdentifier.FindAllStringSubmatchIndex(text, -1) {
			start, end := indexes[0], indexes[1]
			if (start > 0 && workIdentifierCharacter(text[start-1])) ||
				(end < len(text) && workIdentifierCharacter(text[end])) {
				continue
			}
			matches = append(matches, canonicalWorkIdentifier(text, indexes))
		}
		data, err := json.Marshal(matches)
		return string(data), err
	})
}

func workIdentifierCharacter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '_' || c == '-'
}

func canonicalWorkIdentifier(text string, match []int) string {
	if match[4] != -1 {
		return "AR " + text[match[4]:match[5]]
	}
	return strings.ToUpper(text[match[2]:match[3]])
}

// WorkIdentifierQuery returns the exact lookup key for an identifier-shaped query.
// A bare AR number only matches references that were recorded with the AR label.
func WorkIdentifierQuery(query string) string {
	query = strings.TrimSpace(query)
	if bareARNumber.MatchString(query) {
		return "AR " + query
	}
	if match := workIdentifier.FindStringSubmatchIndex(query); match != nil && match[0] == 0 && match[1] == len(query) {
		return canonicalWorkIdentifier(query, match)
	}
	return ""
}

// WorkIdentifierMatchSQL compares a trusted SQL parameter to references recorded
// on Work w. Notes and updates carry explicit references without inheriting an
// identifier from a linked Artifact or the owning Mission.
func WorkIdentifierMatchSQL(parameter string) string {
	return `EXISTS(SELECT 1 FROM (SELECT ` + parameter + ` AS identifier) wanted WHERE
		EXISTS (SELECT 1 FROM work_identifiers ref WHERE ref.identifier=wanted.identifier AND ref.work_id=w.id)
		OR EXISTS (SELECT 1 FROM updates u, json_each(pmc_work_identifiers(u.summary)) ref
			WHERE u.target_type='work' AND u.target_id=w.id AND ref.value=wanted.identifier)
		OR EXISTS (SELECT 1 FROM artifact_links l, json_each(pmc_work_identifiers(l.note)) ref
			WHERE l.work_id=w.id AND ref.value=wanted.identifier)
	)`
}

// WorkIdentifierMigration retains literal identifiers from Work text separately
// from the current handoff. Only the saved next instructions of a verifiable
// Work checkpoint can supplement the surviving Work fields when upgrading.
const WorkIdentifierMigration = `-- +goose Up
CREATE TABLE work_identifiers (
    identifier TEXT NOT NULL,
    work_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    PRIMARY KEY(identifier, work_id)
);

INSERT OR IGNORE INTO work_identifiers(identifier, work_id)
SELECT ref.value, w.id FROM work_items w, json_each(pmc_work_identifiers(
    w.title || char(10) || w.outcome || char(10) || w.context_md || char(10) ||
    w.acceptance_md || char(10) || w.continuation_md || char(10) || w.health_reason ||
    char(10) || w.phase)) ref;

WITH saved_handoffs AS (
    SELECT r.id AS run_id, w.id AS work_id,
        CASE WHEN json_valid(r.checkpoint) THEN r.checkpoint ELSE '{}' END AS checkpoint
    FROM runs r JOIN work_items w ON r.target_kind='work' AND r.target=w.id AND r.scope='work:'||w.id
    WHERE r.checkpoint<>''
)
INSERT OR IGNORE INTO work_identifiers(identifier, work_id)
SELECT ref.value, h.work_id
FROM saved_handoffs h, json_each(pmc_work_identifiers(json_extract(h.checkpoint,'$.next'))) ref
WHERE EXISTS (SELECT 1 FROM activity a WHERE a.kind='run.checkpoint' AND a.object_id=h.run_id
    AND a.summary=json_extract(h.checkpoint,'$.summary'));

-- +goose StatementBegin
CREATE TRIGGER index_work_identifiers_after_insert AFTER INSERT ON work_items
BEGIN
    INSERT OR IGNORE INTO work_identifiers(identifier, work_id)
    SELECT value, NEW.id FROM json_each(pmc_work_identifiers(
        NEW.title || char(10) || NEW.outcome || char(10) || NEW.context_md || char(10) ||
        NEW.acceptance_md || char(10) || NEW.continuation_md || char(10) || NEW.health_reason ||
        char(10) || NEW.phase));
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER index_work_identifiers_after_update
AFTER UPDATE OF title, outcome, context_md, acceptance_md, continuation_md, health_reason, phase ON work_items
WHEN NEW.title<>OLD.title OR NEW.outcome<>OLD.outcome OR NEW.context_md<>OLD.context_md
    OR NEW.acceptance_md<>OLD.acceptance_md OR NEW.continuation_md<>OLD.continuation_md
    OR NEW.health_reason<>OLD.health_reason OR NEW.phase<>OLD.phase
BEGIN
    INSERT OR IGNORE INTO work_identifiers(identifier, work_id)
    SELECT value, NEW.id FROM json_each(pmc_work_identifiers(
        NEW.title || char(10) || NEW.outcome || char(10) || NEW.context_md || char(10) ||
        NEW.acceptance_md || char(10) || NEW.continuation_md || char(10) || NEW.health_reason ||
        char(10) || NEW.phase));
END;
-- +goose StatementEnd
`
