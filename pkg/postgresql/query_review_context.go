package postgresql

import pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"

// builtinOperatorsVisible uses the already captured effective namespace order.
// Requiring both the fixed catalog OID and name avoids inventing search-path
// proof for offline analysis, partial context or an explicitly shadowable path.
func builtinOperatorsVisible(planning pgdb.PlanningContext) bool {
	return len(planning.SearchPath) > 0 && planning.SearchPath[0].OID == 11 && planning.SearchPath[0].Name == "pg_catalog"
}
