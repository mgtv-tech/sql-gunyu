package optimizer

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
)

// readOnlySystemSchemas contains MySQL schemas whose relations are managed by
// the server and cannot receive persistent index DDL.
var readOnlySystemSchemas = map[string]struct{}{
	"information_schema": {},
	"performance_schema": {},
}

// tableSupportsIndexDDL reports whether an index recommendation can be applied
// to the relation. Unknown metadata remains eligible so a missing catalog entry
// does not silently suppress ordinary user-table advice.
func tableSupportsIndexDDL(info *db.TableInfo) bool {
	if info == nil || info.Meta == nil {
		return true
	}
	if isReadOnlySystemSchema(info.Meta.Schema) {
		return false
	}
	return !strings.Contains(strings.ToLower(strings.TrimSpace(info.Meta.Type)), "view")
}

// virtualTableSupportsIndexDDL checks both collected metadata and the bound
// schema. The schema fallback matters when metadata collection is partial.
func virtualTableSupportsIndexDDL(ctx *AnalyzeContext, table *explain.VirtualTable) bool {
	if table == nil {
		return false
	}
	schema := table.GetSchemaL()
	var info *db.TableInfo
	if ctx != nil {
		info = ctx.TableInfoOf(table)
	}
	if info != nil {
		if schema == "" && info.Meta != nil {
			schema = info.Meta.Schema
		}
		if !tableSupportsIndexDDL(info) {
			return false
		}
	}
	return !isReadOnlySystemSchema(schema)
}

func isReadOnlySystemSchema(schema string) bool {
	_, ok := readOnlySystemSchemas[strings.ToLower(strings.TrimSpace(schema))]
	return ok
}
