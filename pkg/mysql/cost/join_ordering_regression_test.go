package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/stretchr/testify/require"
)

func TestJoinOrderingUsesOnlyProvenDriverOrder(t *testing.T) {
	for _, tc := range []struct {
		name, order, predicate, hint, joined string
		existing, hash, wantSort             bool
	}{
		{name: "forward", order: "u.city"},
		{name: "backward", order: "u.city DESC"},
		{name: "mixed_directions", order: "u.city ASC, u.id DESC", wantSort: true},
		{name: "inner_order", order: "o.created_at", wantSort: true},
		{name: "self_join_occurrence", order: "v.city", joined: "users v ON v.id=u.id", wantSort: true},
		{name: "expression", order: "LOWER(u.city)", wantSort: true},
		{name: "multiple_prefix_values", order: "u.city", predicate: "u.age=25 OR u.age=26", wantSort: true},
		{name: "coerced_prefix", order: "u.city", predicate: "u.age='25'", wantSort: true},
		{name: "order_hint", order: "u.city", hint: "IGNORE INDEX FOR ORDER BY (idx_age_city_id)", wantSort: true},
		{name: "unknown_existing_index_direction", order: "u.city", existing: true, wantSort: true},
		{name: "hash_loses_order", order: "u.city", hash: true, wantSort: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			predicate := tc.predicate
			if predicate == "" {
				predicate = "u.age=25"
			}
			joined := tc.joined
			if joined == "" {
				joined = "orders o ON o.user_id=u.id"
			}
			stmt := testParseSQLToNode(t, "SELECT u.city FROM users u "+tc.hint+" JOIN "+joined+" WHERE "+predicate+" ORDER BY "+tc.order)
			root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
			require.NoError(t, err)
			query, err := BuildLogicalQuery(stmt, root)
			require.NoError(t, err)
			info := createTestTableInfo("users", 10000)
			info.Meta.Columns = []*db.TableColumnMeta{{Name: "age", NameL: "age", DataType: "int"}, {Name: "city", NameL: "city", DataType: "varchar"}}
			infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
			design := NewPhysicalDesign(infos)
			index := db.NewVirtualIndex("users", "idx_age_city_id", []string{"age", "city", "id"}, &db.IndexStats{Cardinality: 10000, PrefixCardinalities: []int64{100, 1000, 10000}})
			index.Exist = tc.existing
			design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{index}
			backend := NewInternalWhatIfBackend(nil, infos)
			options := DefaultGlobalOptimizeOptions()
			options.PlanConstraints = BuildPlanConstraints(root)
			var table *LogicalTable
			for _, candidate := range query.Tables {
				if candidate.Alias == "u" {
					table = candidate
				}
			}
			require.NotNil(t, table)
			entry, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, options)
			require.NoError(t, err)
			require.NotNil(t, entry)
			inner := &PlanNode{TotalCost: 1, OutputRows: 1, CostRows: 1, Pipeline: true}
			join := buildNestedLoopPlan(entry.plan, inner, entry.plan.OutputRows, entry.plan.CostRows, query.Joins)
			if tc.hash {
				join = backend.buildHashJoinPlan(entry.plan, inner, entry.plan.OutputRows, entry.plan.CostRows, query.Joins)
			}
			plan := backend.applyJoinRootOperatorsWithOptions(query, join, design, options)
			require.Equal(t, tc.wantSort, plan.Operator == PlanSort)
			if tc.name == "backward" {
				require.Equal(t, "DESC", plan.Properties.Ordering[0].Direction)
				require.Equal(t, "ASC", entry.plan.Properties.Ordering[0].Direction, "ordering a plan must not mutate memo/cache input")
				operators := []*PlanNode{{Operator: PlanLimit}, {Operator: PlanSort}}
				firstMatch := buildFirstMatchSubqueryPlan(join, inner, join.OutputRows, &LogicalSubquery{Location: "WHERE"})
				ordered, kept := removeSatisfiedJoinSort(query, firstMatch, operators, design, options)
				require.Len(t, kept, 1)
				require.Equal(t, "DESC", ordered.Properties.Ordering[0].Direction)
				unordered := &PlanNode{Operator: PlanSemiJoin, Children: []*PlanNode{join, inner}}
				_, kept = removeSatisfiedJoinSort(query, unordered, operators, design, options)
				require.Len(t, kept, 2, "a hash semi join cannot inherit its child's order")
			}
		})
	}
}

func TestJoinFrontierRetainsUsefulOrdering(t *testing.T) {
	cheap := &joinMemoEntry{plan: &PlanNode{TotalCost: 10, CostRows: 100}}
	ordered := &joinMemoEntry{plan: &PlanNode{TotalCost: 11, CostRows: 100, Properties: PhysicalProperties{Ordering: []OrderKey{{Table: "u", Column: "city", Direction: "ASC"}}}}}
	for _, entries := range [][]*joinMemoEntry{{cheap, ordered}, {ordered, cheap}} {
		var frontier []*joinMemoEntry
		for _, entry := range entries {
			frontier = addJoinMemoCandidate(frontier, entry)
		}
		require.Len(t, frontier, 2, "an unordered plan cannot dominate an interesting order")
	}
}
