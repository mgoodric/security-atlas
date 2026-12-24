package frameworkimport

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// versionRefs are the foreign keys a new scope, audit period, control import
// or custom mapping has to a framework version, or to one of its
// requirements.
var versionRefs = map[string]bool{
	"framework_scopes_framework_version_id_fkey":            true,
	"audit_periods_framework_version_id_fkey":               true,
	"control_import_batches_framework_version_id_fkey":      true,
	"fw_to_scf_overlay_edges_framework_requirement_id_fkey": true,
}

// Gone is what the caller is told.
const Gone = "This framework version no longer exists. Reload and choose another."

// VersionGone reports the refusal the database makes when the framework
// version a new row names is removed while the write waits for it. Nothing is
// written (#3435).
func VersionGone(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" && versionRefs[pgErr.ConstraintName] {
		return Gone, true
	}
	return "", false
}
