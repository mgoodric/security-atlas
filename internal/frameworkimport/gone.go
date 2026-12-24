package frameworkimport

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// versionRefs are the foreign keys a new scope, audit period or custom
// mapping has to a framework version, or to one of its requirements.
var versionRefs = map[string]bool{
	"framework_scopes_framework_version_id_fkey":            true,
	"audit_periods_framework_version_id_fkey":               true,
	"fw_to_scf_overlay_edges_framework_requirement_id_fkey": true,
}

// VersionGone reports the refusal the database makes when what is being
// created names a framework version that isn't there: it never was, or it
// was removed while the write waited for it. Nothing is written (#3435).
func VersionGone(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" && versionRefs[pgErr.ConstraintName] {
		return "this framework version doesn't exist or was just removed; reload and choose again", true
	}
	return "", false
}
