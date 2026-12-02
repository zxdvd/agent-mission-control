package execution

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
)

// A child Work item can inherit its owner's mission. An explicit mission on
// the item takes precedence over the Work hierarchy.
func workMission(ctx context.Context, q queryer, work string) (string, error) {
	return optionalString(q.QueryRowContext(ctx, `WITH RECURSIVE ownership(id, parent_id, mission_id) AS (
		SELECT id,parent_id,mission_id FROM work_items WHERE id=?
		UNION
		SELECT w.id,w.parent_id,w.mission_id FROM work_items w JOIN ownership o ON o.parent_id=w.id
		WHERE o.mission_id=''
	) SELECT mission_id FROM ownership WHERE mission_id<>'' LIMIT 1`, work))
}

func missionProject(ctx context.Context, q queryer, mission string) (id, cwd string, err error) {
	if mission == "" {
		return "", "", nil
	}
	err = q.QueryRowContext(ctx, `WITH RECURSIVE ownership(id, parent_id, kind) AS (
		SELECT id,parent_id,kind FROM missions WHERE id=?
		UNION
		SELECT m.id,m.parent_id,m.kind FROM missions m JOIN ownership o ON o.parent_id=m.id
		WHERE o.kind<>'project'
	) SELECT m.id,m.default_cwd FROM missions m JOIN ownership o ON o.id=m.id WHERE o.kind='project' LIMIT 1`, mission).Scan(&id, &cwd)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return id, cwd, err
}

func workProject(ctx context.Context, q queryer, work string) (id, cwd string, err error) {
	mission, err := workMission(ctx, q, work)
	if err != nil {
		return "", "", err
	}
	return missionProject(ctx, q, mission)
}

func artifactProjectCWD(ctx context.Context, q queryer, artifact string) (string, error) {
	primary, err := optionalString(q.QueryRowContext(ctx, `SELECT primary_followup_ref FROM artifacts
		WHERE id=? AND management_mode='managed' AND primary_followup_kind='work'`, artifact))
	if err != nil {
		return "", err
	}
	if primary != "" {
		_, cwd, err := workProject(ctx, q, primary)
		return cwd, err
	}

	// A reference, cover or related link does not establish ownership. All
	// producing Work items must identify the same Project to choose its CWD.
	producers, err := scanList(ctx, q, `SELECT work_id FROM artifact_links WHERE artifact_id=? AND relation='produces'`, scanString, artifact)
	if err != nil {
		return "", err
	}
	var project, cwd string
	for _, work := range producers {
		found, directory, err := workProject(ctx, q, work)
		if err != nil {
			return "", err
		}
		if found == "" || (project != "" && project != found) {
			return "", nil
		}
		project, cwd = found, directory
	}
	return cwd, nil
}

func optionalString(row *sql.Row) (string, error) {
	value, err := scanString(row)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func resolveDispatchCWD(ctx context.Context, q queryer, d *Dispatch) error {
	if d.CWD != "" {
		return nil
	}
	var err error
	switch d.TargetKind {
	case "work":
		_, d.CWD, err = workProject(ctx, q, d.Target)
	case "artifact":
		d.CWD, err = artifactProjectCWD(ctx, q, d.Target)
	case "mission":
		_, d.CWD, err = missionProject(ctx, q, d.Target)
	case "manager":
		if d.ProjectID != "" {
			d.CWD, err = optionalString(q.QueryRowContext(ctx, "SELECT default_cwd FROM missions WHERE id=? AND kind='project'", d.ProjectID))
		}
	}
	return err
}

// ManagerDirectoryName checks just the selected directory entry, using the
// same explicit, project and host defaults as a Manager dispatch.
func ManagerDirectoryName(ctx context.Context, q queryer, projectID, cwd string) (string, error) {
	d := Dispatch{TargetKind: "manager", ProjectID: projectID, CWD: cwd}
	if err := resolveDispatchCWD(ctx, q, &d); err != nil {
		return "", err
	}
	dir, err := filepath.Abs(effectiveCWD(d.CWD, loadRuntime().cwd))
	if err != nil {
		return "", nil
	}
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return filepath.Base(dir), nil
	}
	return "", nil
}

// Only a new selection needs a currently classified Project. Accepted inputs
// already have their chosen working directory and may outlive a reclassification.
func validateSelectedProject(ctx context.Context, q queryer, project string) error {
	if project == "" {
		return nil
	}
	kind, err := scanString(q.QueryRowContext(ctx, "SELECT kind FROM missions WHERE id=?", project))
	if errors.Is(err, sql.ErrNoRows) {
		return missing("selected project not found")
	}
	if err != nil {
		return err
	}
	if kind != "project" {
		return invalid("project_id must identify a Project")
	}
	return nil
}

func validateSessionProject(ctx context.Context, q queryer, d Dispatch) error {
	var otherProject bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runs WHERE session_id=? AND project_id<>?)`,
		d.SessionID, d.ProjectID).Scan(&otherProject)
	if err != nil {
		return err
	}
	if otherProject {
		return conflict("session belongs to a different Manager project selection")
	}
	return nil
}

func continuationScope(run Run) string {
	if run.ProjectID == "" {
		return run.scope
	}
	return "manager-project-continuation:" + run.ProjectID + ":" + run.scope
}

// RecordedChatDirectory checks an exact operator-named checkout. A directory
// selection does not select a project or grant access to another project's Work.
func RecordedChatDirectory(ctx context.Context, tx *sql.Tx, cwd, project, work string) (bool, error) {
	if work != "" {
		owner, _, err := workProject(ctx, tx, work)
		if err != nil {
			return false, err
		}
		if owner != "" {
			if project != "" && project != owner {
				return false, nil
			}
			project = owner
		}
	}
	host := loadRuntime().host
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM missions WHERE kind='project' AND default_cwd IN (?1,?1||'/') AND (?2='' OR id=?2)
		UNION ALL SELECT 1 FROM sessions WHERE ?2='' AND ?3<>'' AND host=?3 AND cwd IN (?1,?1||'/')
		UNION ALL SELECT 1 FROM runs r WHERE ?3<>'' AND execution_host=?3 AND r.cwd IN (?1,?1||'/')
			AND (?2='' OR r.project_id=?2 OR (r.target_kind='work' AND r.target=?4))
	)`, cwd, project, host, work).Scan(&found)
	return found, err
}
