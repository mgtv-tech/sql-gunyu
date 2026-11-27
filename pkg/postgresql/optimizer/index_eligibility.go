package optimizer

import (
	"strings"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
)

// Index design is limited to relations that own local PostgreSQL indexes.
// Empty kind remains accepted for legacy caller-supplied catalog snapshots;
// the live collector always supplies relkind. Names are case-sensitive.
func relationSupportsIndexAdvice(relation *pgdb.Relation) bool {
	if relation == nil || relation.Schema == "pg_catalog" || relation.Schema == "information_schema" || relation.Schema == "pg_toast" || strings.HasPrefix(relation.Schema, "pg_toast_temp_") {
		return false
	}
	switch relation.Kind {
	case "", "r", "p", "m":
		return true
	default:
		return false
	}
}
