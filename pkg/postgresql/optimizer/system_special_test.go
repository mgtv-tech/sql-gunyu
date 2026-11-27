package optimizer

import (
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
)

// The source system-schema exclusion also applies to PostgreSQL-specific
// physical designs; an ordinary B-tree-only test would miss these DDL paths.
func TestSystemSchemasExcludeSpecialIndexDDL(t *testing.T) {
	for _, schema := range []string{"public", "pg_catalog", "information_schema", "pg_toast", "pg_toast_temp_3", "PG_Catalog", "pg_catalog_report"} {
		for _, sqlText := range []string{
			`SELECT id FROM events WHERE lower(label) = 'abc'`,
			`SELECT id FROM events WHERE id = 1 AND label IS NULL`,
			`SELECT id FROM events WHERE label ILIKE '%abc%'`,
		} {
			t.Run(schema+"/"+sqlText, func(t *testing.T) {
				ctx := specialIndexContext(t, sqlText)
				ctx.Relations[0].Schema = schema
				ctx.Plan.Root.Schema, ctx.Plan.Root.Path = schema, "0"
				got := specialIndexIssues(ctx)
				allowed := schema == "public" || schema == "PG_Catalog" || schema == "pg_catalog_report"
				if allowed {
					if len(got) != 1 || len(got[0].Suggestions) == 0 || got[0].Suggestions[0].Action == nil || got[0].Suggestions[0].Action.SQL == "" {
						t.Fatalf("valid user schema lost reviewed special-index action: %+v", got)
					}
				} else if len(got) != 0 {
					t.Fatalf("special-index advice escaped system-schema exclusion: %+v", got)
				}
				// System ownership must not suppress an observed native scan.
				observed := (sequentialScanRule{minimumRows: 1000}).Analyze(ctx)
				if len(observed) != 1 || observed[0].Source != analysis.IssueSourceCombined || observed[0].Schema != schema {
					t.Fatalf("physical scan observation was lost: %+v", observed)
				}
			})
		}
	}
}
