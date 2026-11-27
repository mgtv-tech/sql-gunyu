package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestKeepsAlternativeIndexOrders(t *testing.T) {
	table := buildAccessPathTestTable(t, "SELECT age, city FROM users WHERE age = 25 ORDER BY city")
	info := createTestTableInfo("users", 10000)
	indexes := []*db.VirtualIndex{
		db.NewVirtualIndex("users", "idx_filter", []string{"age", "city"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100, 1000}}),
		db.NewVirtualIndex("users", "idx_order", []string{"city", "age"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100, 1000}}),
	}
	paths := EnumerateAccessPaths(nil, indexes, table, TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}, nil)
	orders := map[string]string{}
	for _, path := range paths {
		if len(path.Properties.Ordering) > 0 {
			orders[path.IndexUsed] = path.Properties.Ordering[0].Column
		}
	}
	require.Equal(t, "age", orders["idx_filter"])
	require.Equal(t, "city", orders["idx_order"], "upper operators must retain the ordering alternative")
}
func TestRangeRetainsBufferedScan(t *testing.T) {
	node := buildAccessPathTestTable(t, "SELECT city FROM users WHERE age > 95 AND age < 100")
	info := createTestTableInfo("users", 100000)
	info.Stats.Columns = []*db.ColumnStats{{Name: "age", DataType: "int", DistinctCount: 100, MinValue: int64(1), MaxValue: int64(100)}}
	info.Stats.InitColumnsMap()
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	design := NewPhysicalDesign(infos)
	index := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})
	design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{index}
	backend := NewInternalWhatIfBackend(nil, infos)
	table := &LogicalTable{Alias: "users", RealName: "users", Relation: tableKey("users"), Node: node}
	entry, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, DefaultGlobalOptimizeOptions())
	require.NoError(t, err)
	require.Equal(t, string(AccessMethodIndexRangeScan), planAccessMethod(entry.plan))
	require.NotNil(t, entry.scanAlternative)
	require.Equal(t, string(AccessMethodTableScan), planAccessMethod(entry.scanAlternative))
	require.Less(t, entry.plan.TotalCost, entry.scanAlternative.TotalCost, "the range wins locally")
	probe := &PlanNode{OutputRows: 1000, CostRows: 1000, TotalCost: 100, RowsExamined: 1000}
	predicates := []LogicalJoinPredicate{{Op: parser.OpEQ}}
	rangeJoin := backend.buildHashJoinPlan(probe, entry.plan, 1000, 1000, predicates)
	scanJoin := backend.buildHashJoinPlan(probe, entry.scanAlternative, 1000, 1000, predicates)
	require.Less(t, scanJoin.TotalCost, rangeJoin.TotalCost, "the reusable scan wins in join context")
	entry.scanAlternative.TotalCost = -1
	cached, err := backend.estimateJoinBaseTable(context.Background(), table, design, nil, DefaultGlobalOptimizeOptions())
	require.NoError(t, err)
	require.Greater(t, cached.scanAlternative.TotalCost, 0.0, "alternative plans must be copied on cache access")
	forced := buildAccessPathTestTable(t, "SELECT city FROM users FORCE INDEX (idx_age) WHERE age > 95 AND age < 100")
	table.Node = forced
	options := DefaultGlobalOptimizeOptions()
	options.PlanConstraints = BuildPlanConstraints(forced)
	entry, err = backend.estimateJoinBaseTable(context.Background(), table, design, nil, options)
	require.NoError(t, err)
	require.NotNil(t, entry)
	for _, plan := range []*PlanNode{entry.plan, entry.scanAlternative} {
		if plan == nil {
			continue
		}
		require.NotEqual(t, string(AccessMethodTableScan), planAccessMethod(plan), "scan alternatives must respect FORCE INDEX")
		require.Len(t, plan.UsedIndexes, 1)
		require.Equal(t, "idx_age", plan.UsedIndexes[0].Name)
	}
}
func TestJoinCoveringIncludesBoundPredicates(t *testing.T) {
	provider := newMockColumnProvider()
	provider.tables["order_items"] = []string{"id", "sku_id", "price", "qty"}
	sql := `SELECT o.id FROM orders o JOIN order_items i ON i.sku_id = o.user_id
 WHERE i.price >= 10 AND i.price < 22
 UNION SELECT o.id FROM orders o JOIN order_items i ON i.sku_id = o.user_id
 WHERE i.qty = 5 AND i.price < 18`
	stmt := testParseSQLToNode(t, sql)
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, root)
	require.NoError(t, err)
	require.Len(t, query.SetOp.Branches, 2)
	backend := NewInternalWhatIfBackend(nil, nil)
	design := NewPhysicalDesign(nil)
	require.NotEqual(t,
		backend.joinAccessPathCacheKey(query.SetOp.Branches[0].Tables[1], design, nil),
		backend.joinAccessPathCacheKey(query.SetOp.Branches[1].Tables[1], design, nil),
		"branch-local bound predicates must participate in access cache identity")
	if key := backend.optimizationCacheKey(query.SetOp.Branches[0], design, DefaultGlobalOptimizeOptions()); key != "" {
		require.NotEqual(t, key, backend.optimizationCacheKey(query.SetOp.Branches[1], design, DefaultGlobalOptimizeOptions()),
			"branch statement text: first=%q second=%q", query.SetOp.Branches[0].Statement.Text(), query.SetOp.Branches[1].Statement.Text())
	}
	for branch, q := range query.SetOp.Branches {
		for _, table := range q.Tables {
			if table.RealName != "order_items" {
				continue
			}
			require.NotNil(t, table.Node.WhereDNF)
			require.Len(t, table.Node.WhereDNF.Conjuncts[0].OpConditions.Data(), 2)
			info := createTestTableInfo("order_items", 10000)
			for _, tc := range []struct {
				columns []string
				covered bool
			}{
				{[]string{"sku_id"}, false},
				{[]string{"price"}, false},
				{[]string{"sku_id", "price"}, branch == 0},
				{[]string{"sku_id", "price", "qty"}, true},
			} {
				index := db.NewVirtualIndex("order_items", "idx_test", tc.columns, &db.IndexStats{})
				require.Equal(t, tc.covered, isCoveringIndex(table.Node, index, info), "branch=%d columns=%v", branch, tc.columns)
			}
		}
	}
	infos := keyedTableInfos(map[string]*db.TableInfo{
		"orders":      createTestTableInfo("orders", 10000),
		"order_items": createTestTableInfo("order_items", 10000),
	})
	shared := NewInternalWhatIfBackend(nil, infos)
	physical := NewPhysicalDesign(infos)
	var plans []*QueryPlanEstimate
	for _, branch := range query.SetOp.Branches {
		plan, err := shared.Optimize(context.Background(), branch, physical, DefaultGlobalOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		isolated, err := NewInternalWhatIfBackend(nil, infos).Optimize(context.Background(), branch, physical, DefaultGlobalOptimizeOptions())
		require.NoError(t, err)
		require.Equal(t, isolated, plan, "shared caches must match independently optimized branches")
		plans = append(plans, plan)
	}
	require.NotEqual(t, plans[0].TotalCost, plans[1].TotalCost, "different branch restrictions must not reuse one subtree")
}
