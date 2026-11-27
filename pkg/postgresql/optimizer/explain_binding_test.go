package optimizer

import (
	"testing"

	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

func TestExplainNativeOccurrenceBinding(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		nodes     []*explain.PlanNode
		want      []bool
	}{
		{"TestExplainBindingSameNameCrossDatabaseWithoutAliasIsAmbiguous", `SELECT db_a.users.id FROM db_a.users JOIN db_b.users ON db_a.users.id=db_b.users.id`, []*explain.PlanNode{{Relation: "users", Alias: "users", PlanRows: 10}, {Relation: "users", Alias: "users", PlanRows: 99}}, []bool{false, false}},
		{"TestExplainBindingDifferentAliasesAreMapped", `SELECT a.id FROM db_a.users a JOIN db_b.users b ON a.id=b.id`, []*explain.PlanNode{{Relation: "users", Alias: "a", PlanRows: 10}, {Relation: "users", Alias: "b", PlanRows: 1}}, []bool{true, true}},
		{"TestExplainBindingUniqueTableNamesAreMapped", `SELECT users.id FROM db_a.users JOIN db_b.orders ON users.id=orders.user_id`, []*explain.PlanNode{{Relation: "users", Alias: "users", PlanRows: 10}, {Relation: "orders", Alias: "orders", PlanRows: 2}}, []bool{true, true}},
		{"TestExplainBindingTableAttachedSubqueryIsMapped", `SELECT e.id FROM employees e WHERE e.score>(SELECT AVG(e2.score) FROM employees e2 WHERE e2.department=e.department) LIMIT 20`, []*explain.PlanNode{{Relation: "employees", Alias: "e", PlanRows: 299443}, {Relation: "employees", Alias: "e2", PlanRows: 299443}}, []bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := []parser.RelationMetadata{{OID: 11, Schema: "db_a", Name: "users"}, {OID: 21, Schema: "db_b", Name: "users"}, {OID: 22, Schema: "db_b", Name: "orders"}, {OID: 31, Schema: "public", Name: "employees"}}
			var relations []*pgdb.Relation
			byOID := map[uint32]*pgdb.Relation{}
			for _, meta := range catalog {
				r := &pgdb.Relation{OID: meta.OID, Schema: meta.Schema, Name: meta.Name, Kind: "r", Columns: []pgdb.Column{{AttributeNumber: 1, Name: "id"}}}
				relations = append(relations, r)
				byOID[r.OID] = r
			}
			statement, err := parser.Parse(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			bound, err := parser.Bind(statement, catalog, []string{"public"})
			if err != nil {
				t.Fatal(err)
			}
			if len(bound.Relations) != 2 {
				t.Fatalf("physical occurrences=%+v", bound.Relations)
			}
			ctx := &AnalyzeContext{Statement: statement, Bound: bound, Relations: relations}
			for index := range bound.Relations {
				binding := &bound.Relations[index]
				relation := byOID[binding.OID]
				column := catalogColumn{relation: relation, column: &relation.Columns[0], binding: binding}
				if got := catalogPlanMatches(ctx, tc.nodes[index], column); got != tc.want[index] {
					t.Fatalf("binding=%+v node=%+v matched=%t want=%t", binding, tc.nodes[index], got, tc.want[index])
				}
				if catalogPlanMatches(ctx, tc.nodes[1-index], column) {
					t.Fatal("native occurrence from sibling alias was borrowed")
				}
			}
			if !tc.want[0] {
				tc.nodes[0].PlanRows, tc.nodes[1].PlanRows = tc.nodes[1].PlanRows, tc.nodes[0].PlanRows
				for index := range bound.Relations {
					binding := &bound.Relations[index]
					relation := byOID[binding.OID]
					if catalogPlanMatches(ctx, tc.nodes[index], catalogColumn{relation: relation, column: &relation.Columns[0], binding: binding}) {
						t.Fatal("row estimates resolved ambiguous native ownership")
					}
				}
			}
		})
	}
}
