package cost

import (
	"testing"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestParameterizedLookupDoesNotCombineDisjunctiveBindings(t *testing.T) {
	info := createTestTableInfo("users", 1000)
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	backend := NewInternalWhatIfBackend(nil, infos)
	for _, tc := range []struct {
		name, predicate string
		columns         []string
		prefix          int
	}{
		{"conjunctive_constant", "age=1 AND city>2", []string{"age", "city"}, 2},
		{"disjunctive_constant", "age=1 OR city>2", []string{"age", "city"}, 0},
		{"disjunctive_values", "age=1 OR age=2", []string{"age", "city"}, 0},
		{"disjunctive_range", "age>10 OR city=2", []string{"city", "age"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := &LogicalTable{ID: 0, Alias: "users", RealName: "users", Relation: tableKey("users"), Node: buildAccessPathTestTable(t, "SELECT age,city FROM users WHERE "+tc.predicate)}
			design := NewPhysicalDesign(infos)
			design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{db.NewVirtualIndex("users", "candidate", tc.columns, &db.IndexStats{Cardinality: 200, PrefixCardinalities: []int64{20, 200}, KeyLength: 8})}
			predicates := []LogicalJoinPredicate{{Left: ColumnRef{TableID: 1, Table: "outer", Column: "id"}, Right: ColumnRef{TableID: 0, Table: "users", Column: "city"}, Op: parser.OpEQ}}
			base := &PlanNode{TotalCost: 100, OutputRows: 100, CostRows: 100, RowsExamined: 1000}
			for _, options := range []OptimizeOptions{DefaultGlobalOptimizeOptions(), RecommendationOptimizeOptions()} {
				lookup, _, _ := backend.parameterizedLookupPlan(table, predicates, design, base, options)
				if tc.prefix == 0 {
					require.Empty(t, lookup.UsedIndexes, "one OR branch must not bind a key for the whole predicate")
				} else {
					require.Equal(t, tc.prefix, lookup.Details["matched_prefix"])
				}
			}
		})
	}
}
