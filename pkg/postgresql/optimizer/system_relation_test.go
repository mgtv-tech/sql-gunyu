package optimizer

import (
	"fmt"
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestIndexEligibilityUsesRelationOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, schema, kind string
		metadata, want     bool
	}{
		{"system view", "information_schema", "v", true, false},
		{"system catalog", "pg_catalog", "r", true, false},
		{"user view", "public", "v", true, false},
		{"foreign relation", "public", "f", true, false},
		{"ordinary table", "public", "r", true, true},
		{"partitioned table", "public", "p", true, true},
		{"materialized view", "public", "m", true, true},
		{"legacy unknown kind", "public", "", true, true},
		{"system bound without metadata", "information_schema", "", false, false},
		{"missing metadata", "public", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, query := range []string{
				"SELECT r.id FROM %s.items r WHERE r.id=42",
				"SELECT r.id FROM %s.items r ORDER BY r.id",
				"SELECT r.id FROM %s.items r JOIN public.users u ON r.id=u.id",
			} {
				statement, err := parser.Parse(fmt.Sprintf(query, tc.schema))
				if err != nil {
					t.Fatal(err)
				}
				bound, err := parser.Bind(statement, []parser.RelationMetadata{{OID: 501, Schema: tc.schema, Name: "items"}, {OID: 502, Schema: "public", Name: "users"}}, []string{"public"})
				if err != nil {
					t.Fatal(err)
				}
				relation := testRelation(501, "items", "id")
				relation.Schema, relation.Kind = tc.schema, tc.kind
				var relations []*pgdb.Relation
				if tc.metadata {
					relations = []*pgdb.Relation{relation}
				}
				groups := GenerateStatementIndexCandidates(statement, bound, relations)
				found := false
				for _, group := range groups {
					if group.Relation.Name == "items" && len(group.Candidates) > 0 {
						found = true
					}
				}
				if found != tc.want {
					t.Fatalf("query=%s candidate=%v want=%v", query, found, tc.want)
				}
			}
		})
	}
}

func TestIndexDiagnosticsUseRelationOwnership(t *testing.T) {
	for _, tc := range []struct {
		schema, kind string
		want         bool
	}{
		{"pg_catalog", "r", false}, {"information_schema", "v", false}, {"pg_toast", "t", false}, {"pg_toast_temp_7", "t", false},
		{"public", "v", false}, {"public", "f", false}, {"public", "r", true}, {"public", "p", true}, {"public", "m", true}, {"PG_Catalog", "r", true}, {"pg_catalog_report", "r", true},
	} {
		t.Run(tc.schema+"/"+tc.kind, func(t *testing.T) {
			r := testRelation(501, "items", "id", "tenant_id")
			r.Schema, r.Kind, r.Tuples = tc.schema, tc.kind, 10000
			u := testRelation(502, "users", "id")
			u.Schema, u.Kind, u.Tuples = "public", "r", 10000
			catalog := []parser.RelationMetadata{{OID: 501, Schema: tc.schema, Name: "items"}, {OID: 502, Schema: "public", Name: "users"}}
			contextFor := func(sqlText string) *AnalyzeContext {
				s, err := parser.Parse(sqlText)
				if err != nil {
					t.Fatal(err)
				}
				b, err := parser.Bind(s, catalog, []string{"public"})
				if err != nil {
					t.Fatal(err)
				}
				return &AnalyzeContext{Statement: s, Bound: b, Relations: []*pgdb.Relation{r, u}, Language: "en"}
			}
			ctx := contextFor(fmt.Sprintf(`SELECT r.id FROM "%s".items r WHERE r.id=42`, tc.schema))
			want := 0
			if tc.want {
				want = 1
			}
			if issues := (whereColumnWithoutIndexRule{}).Analyze(ctx); len(issues) != want {
				t.Fatalf("WHERE index diagnostics=%+v want=%d", issues, want)
			}
			r.Indexes = []pgdb.Index{{Name: "idx_tenant_id", AccessMethod: "btree", Valid: true, Ready: true, Live: true, KeyColumns: []string{"tenant_id", "id"}}}
			if issues := (compositeIndexLeadingColumnRule{}).Analyze(ctx); len(issues) != want {
				t.Fatalf("composite index diagnostics=%+v want=%d", issues, want)
			}
			r.Indexes = nil
			ctx = contextFor(fmt.Sprintf(`SELECT r.id FROM "%s".items r JOIN public.users u ON r.id=u.id`, tc.schema))
			ctx.Plan = &explain.NativePlan{Root: &explain.PlanNode{NodeType: "Nested Loop", Conditions: []explain.Condition{{Kind: "Join Filter", Expression: "r.id = u.id"}}, Children: []*explain.PlanNode{
				{NodeType: "Seq Scan", Schema: "public", Relation: "users", Alias: "u", PlanRows: 10000, ParentRelationship: "Outer"},
				{NodeType: "Seq Scan", Schema: tc.schema, Relation: "items", Alias: "r", PlanRows: 10000, ParentRelationship: "Inner"},
			}}}
			if issues := (joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000}).Analyze(ctx); len(issues) != want {
				t.Fatalf("JOIN index diagnostics=%+v want=%d", issues, want)
			}
		})
	}
}
