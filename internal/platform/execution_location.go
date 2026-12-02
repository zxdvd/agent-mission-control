package platform

import (
	"database/sql/driver"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
)

func init() {
	host, _ := os.Hostname()
	sqlite.MustRegisterScalarFunction("pmc_location_reason", 3, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		recorded, _ := args[0].(string)
		cwd, _ := args[1].(string)
		kind, _ := args[2].(string)
		if host != "" && recorded != "" && host != recorded {
			return "foreign_host", nil
		}
		// An unbound Manager import may only retain its original working directory.
		if recorded == "" && (kind == "manager" || kind == "") && filepath.IsAbs(cwd) {
			if st, err := os.Stat(cwd); os.IsNotExist(err) || err == nil && !st.IsDir() {
				return "missing_directory", nil
			}
		}
		return "", nil
	})
}

// RunLocationSQL returns a reason when the recorded execution belongs to another
// host or an unbound Manager has lost its original directory.
func RunLocationSQL(alias string) string {
	return "pmc_location_reason(coalesce(nullif(" + alias + ".execution_host,''),(SELECT host FROM sessions WHERE id=" + alias + ".session_id)),coalesce(nullif(" + alias + ".cwd,''),(SELECT cwd FROM sessions WHERE id=" + alias + ".session_id))," + alias + ".target_kind)"
}

// A pending input inherits the locality of its original request and session.
var LocalPendingSQL = `(pmc_location_reason((SELECT host FROM sessions WHERE id=p.session_id),coalesce(nullif(p.cwd,''),(SELECT cwd FROM sessions WHERE id=p.session_id)),p.target_kind)=''
	AND NOT EXISTS (SELECT 1 FROM runs bound WHERE (bound.id=p.preferred_run OR bound.id IN (SELECT run_id FROM run_inputs WHERE pending_id=p.id)) AND ` + RunLocationSQL("bound") + `<>''))`
