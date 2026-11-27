package cost

import (
	"context"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestUnparameterizedScanPopulationDefersExternalBindings(t *testing.T) {
	for _, tc := range []struct {
		name, predicate string
		wantRows        int64
	}{
		{"two external equalities", "d.age = 2 AND d.city = p.id AND d.id = p.age", 60},
		{"external range with reversed operands", "p.id < d.city AND d.age = 1 AND d.id = p.age", 40},
		{"disjunction with an externally bound arm", "d.id = p.id AND ((d.age = 2 AND d.city = p.id) OR d.id = p.age)", 100},
		{"own binding still filters", "d.age = 2 AND d.city = d.id", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, query, design := accessPopulationFixture(t, tc.predicate)
			table := query.Subqueries[0].Query.Table
			before, err := b.Optimize(context.Background(), query.Subqueries[0].Query, design, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, before.Valid)
			require.Equal(t, tc.wantRows, before.OutputRows)
			require.Equal(t, int64(100), before.RowsExamined)

			// An index on the unbound column cannot supply a standalone ref
			// path. It remains available to the operator that supplies that key.
			index := db.NewVirtualIndex("users", "key_city", []string{"city"},
				&db.IndexStats{Cardinality: 100, PrefixCardinalities: []int64{100}})
			paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table,
				TableInfoMap{TableInfos: b.TableInfos}, &AccessPathOptions{WholeQueryCost: true})
			require.NotEmpty(t, paths)
			for _, path := range paths {
				require.Equal(t, tc.wantRows, path.OutputRows)
				require.Equal(t, tc.wantRows, path.CostRows)
				if tc.name != "own binding still filters" {
					require.NotEqual(t, AccessMethodIndexRef, path.AccessMethod)
					require.NotEqual(t, AccessMethodIndexRangeScan, path.AccessMethod)
				}
			}
		})
	}
}

func TestUnparameterizedScanPopulationKeepsOverflowFallback(t *testing.T) {
	b, query, _ := accessPopulationFixture(t, "d.city = p.id AND "+
		strings.Repeat("(d.age = 1 OR d.age = 2) AND ", 7)+"d.id > 0")
	table := query.Subqueries[0].Query.Table
	require.True(t, table.GetWhereDNF().Overflow)
	index := db.NewVirtualIndex("users", "key_age", []string{"age"}, &db.IndexStats{Cardinality: 2})
	paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{index}, table,
		TableInfoMap{TableInfos: b.TableInfos}, &AccessPathOptions{WholeQueryCost: true})
	require.NotEmpty(t, paths)
	for _, path := range paths {
		require.Equal(t, int64(100), path.OutputRows)
		require.Equal(t, int64(100), path.RowsExamined)
		require.Contains(t, path.Warnings, "predicate DNF exceeded enumeration limits; predicate index paths were skipped conservatively")
		require.Contains(t, []AccessMethod{AccessMethodTableScan, AccessMethodIndexScan}, path.AccessMethod)
	}
}

func accessPopulationFixture(t *testing.T, predicate string) (*InternalWhatIfBackend, *LogicalQuery, *PhysicalDesign) {
	t.Helper()
	stmt, err := parser.ParseOneStmt("SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE " + predicate + ")")
	require.NoError(t, err)
	custom := parser.ConvertTiDBStmtToCustom(stmt)
	root, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(custom)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(custom, root)
	require.NoError(t, err)
	require.Len(t, query.Subqueries, 1)
	info := createTestTableInfo("users", 100)
	sample := &db.PageSample{}
	for i := 0; i < 100; i++ {
		age := 1
		if i < 60 {
			age = 2
		}
		sample.Rows = append(sample.Rows, map[string]any{"age": age})
	}
	info.Stats.PageSamples = []*db.PageSample{sample}
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": info})
	return NewInternalWhatIfBackend(nil, infos), query, NewPhysicalDesign(infos)
}

func TestMultiTableCorrelatedSubqueryMarksUnconditionedRefFanout(t *testing.T) {
	makeTables := func() map[string]*db.TableInfo {
		customers := createTestTableInfo("customers", 1000)
		orders := createTestTableInfo("orders", 100)
		orderMeta := createTestTableInfo("order_meta", 100)
		orderMeta.Indexes = append(orderMeta.Indexes, &db.TableIndexInfo{
			Meta: &db.TableIndexMeta{
				Table: "order_meta",
				Name:  "uk_order_id",
				Columns: []*db.IndexColMeta{{
					ColumnName:  "order_id",
					ColumnNameL: "order_id",
					IsUnique:    true,
				}},
			},
			Stats: &db.IndexStats{
				Name:                "uk_order_id",
				IsUnique:            true,
				Columns:             []*db.IndexColumn{{Name: "order_id", NameL: "order_id", Position: 1}},
				Cardinality:         100,
				PrefixCardinalities: []int64{100},
				LeafPages:           2,
				IndexPages:          3,
				TreeHeight:          2,
			},
		})
		orderItems := createTestTableInfo("order_items", 500000)
		// Add non-unique ref index on order_items(order_id) so chooseBoundRef uses
		// unconditioned average fanout for the inner EXISTS.
		orderItems.Indexes = append(orderItems.Indexes, &db.TableIndexInfo{
			Meta: &db.TableIndexMeta{
				Table: "order_items",
				Name:  "idx_order_id",
				Columns: []*db.IndexColMeta{{
					ColumnName:  "order_id",
					ColumnNameL: "order_id",
					IsUnique:    false,
				}},
			},
			Stats: &db.IndexStats{
				Name:                "idx_order_id",
				Columns:             []*db.IndexColumn{{Name: "order_id", NameL: "order_id", Position: 1}},
				Cardinality:         50000,
				PrefixCardinalities: []int64{50000},
				LeafPages:           1000,
				IndexPages:          1010,
				TreeHeight:          3,
			},
		})
		return map[string]*db.TableInfo{
			"customers":   customers,
			"orders":      orders,
			"order_meta":  orderMeta,
			"order_items": orderItems,
		}
	}
	colProvider := &mockColumnProvider{
		tables: map[string][]string{
			"customers":   {"id", "tenant_id"},
			"orders":      {"id", "customer_id", "status"},
			"order_meta":  {"id", "order_id", "customer_id", "flag"},
			"order_items": {"id", "order_id", "sku_id"},
		},
	}
	optimizeMiddle := func(t *testing.T, sql string, isTopLevel bool) *QueryPlanEstimate {
		t.Helper()
		tables := makeTables()
		stmt, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		custom := parser.ConvertTiDBStmtToCustom(stmt)
		custom.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(colProvider).BuildVirtualTable(custom)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(custom, root)
		require.NoError(t, err)
		target := query
		if !isTopLevel {
			require.Len(t, query.Subqueries, 1)
			target = query.Subqueries[0].Query
		}
		require.Nil(t, target.Table, "target query block must be a multi-table join")
		require.Len(t, target.Tables, 2)
		infos := keyedTableInfos(tables)
		b := NewInternalWhatIfBackend(nil, infos)
		plan, err := b.Optimize(context.Background(), target, NewPhysicalDesign(infos), RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		return plan
	}
	findUnconditioned := func(root *PlanNode) bool {
		var walk func(*PlanNode) bool
		walk = func(n *PlanNode) bool {
			if n == nil {
				return false
			}
			if (n.Operator == PlanFirstMatch || n.Operator == PlanCorrelatedSubquery) &&
				n.Details["lookup_estimate_basis"] == "unconditioned_ref_fanout" {
				return true
			}
			for _, c := range n.Children {
				if walk(c) {
					return true
				}
			}
			return false
		}
		return walk(root)
	}

	t.Run("correlated join block with ancestor binding in WHERE", func(t *testing.T) {
		sql := `SELECT c.id FROM customers c WHERE EXISTS (
			SELECT 1 FROM orders o JOIN order_meta m ON m.order_id = o.id
			WHERE o.customer_id = c.id
			  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id)
		)`
		plan := optimizeMiddle(t, sql, false)
		require.True(t, findUnconditioned(plan.Root), "multi-table correlated block must mark unconditioned_ref_fanout")
	})

	t.Run("correlated join block with ancestor binding in JOIN ON", func(t *testing.T) {
		sql := `SELECT c.id FROM customers c WHERE EXISTS (
			SELECT 1 FROM orders o JOIN order_meta m ON m.order_id = o.id AND m.customer_id = c.id
			WHERE EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id)
		)`
		plan := optimizeMiddle(t, sql, false)
		require.True(t, findUnconditioned(plan.Root), "multi-table correlated block with ON ancestor binding must mark unconditioned_ref_fanout")
	})

	t.Run("counterexample top-level join block without ancestor binding", func(t *testing.T) {
		sql := `SELECT o.id FROM orders o JOIN order_meta m ON m.order_id = o.id
			WHERE o.status = 1
			  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id)`
		plan := optimizeMiddle(t, sql, true)
		require.False(t, findUnconditioned(plan.Root), "top-level join without ancestor binding must not mark unconditioned_ref_fanout")
	})

	t.Run("join_optimizer propagates unconditioned_ref_fanout from multi-table correlated EXISTS", func(t *testing.T) {
		sql := `SELECT c.id FROM customers c WHERE EXISTS (
			SELECT 1 FROM orders o JOIN order_items i ON i.order_id = o.id
			WHERE o.customer_id = c.id
		)`
		tables := makeTables()
		// Keep customers small (1 row) so correlated execution beats semi-join
		// materialization and wraps the multi-table join plan directly.
		tables["customers"].Stats.TotalRows = 1
		tables["customers"].Meta.Rows = 1
		stmt, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		custom := parser.ConvertTiDBStmtToCustom(stmt)
		custom.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(colProvider).BuildVirtualTable(custom)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(custom, root)
		require.NoError(t, err)
		infos := keyedTableInfos(tables)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()

		// Direct check: parameterizedLookupPlanWithResiduals records unconditioned_ref_fanout
		// on non-unique index_ref lookups, and leaves unique eq_ref lookups unmarked.
		innerBlock := query.Subqueries[0].Query
		refLookup, _, _ := b.parameterizedLookupPlanWithResiduals(innerBlock.Tables[1], innerBlock.Joins, nil, design, &PlanNode{OutputRows: 500000, RowsExamined: 500000}, opts)
		require.Equal(t, "unconditioned_ref_fanout", refLookup.Details["lookup_estimate_basis"])

		eqLookup, _, _ := b.parameterizedLookupPlanWithResiduals(
			&LogicalTable{ID: 1, Alias: "m", RealName: "order_meta", Relation: tableKey("order_meta")},
			[]LogicalJoinPredicate{{Left: ColumnRef{TableID: 0, Table: "o", Column: "id"}, Right: ColumnRef{TableID: 1, Table: "m", Column: "order_id"}, Op: parser.OpEQ}},
			nil, design, &PlanNode{OutputRows: 100, RowsExamined: 100}, opts,
		)
		require.Nil(t, eqLookup.Details["lookup_estimate_basis"])

		plan, err := b.Optimize(context.Background(), query, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.True(t, findUnconditioned(plan.Root), "multi-table correlated EXISTS using unconditioned ref lookup must propagate unconditioned_ref_fanout: %s", plan.Root)
	})

	t.Run("existence_lookup propagates unconditioned_ref_fanout to lookup and correlated FirstMatch", func(t *testing.T) {
		sql := `SELECT c.id FROM customers c WHERE EXISTS (
			SELECT 1 FROM orders o WHERE o.customer_id = c.id
			  AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id)
		)`
		tables := makeTables()
		addIntCol := func(info *db.TableInfo, name string, ndv int64) {
			info.Meta.Columns = append(info.Meta.Columns, &db.TableColumnMeta{
				Name:          name,
				NameL:         name,
				DataType:      "bigint",
				ColumnType:    "bigint",
				DataTypeClass: db.ColumnDataTypeInt,
				IsNullable:    false,
			})
			info.Stats.Columns = append(info.Stats.Columns, &db.ColumnStats{
				Name:          name,
				DistinctCount: ndv,
			})
			info.Stats.InitColumnsMap()
		}
		for _, tbl := range tables {
			for _, col := range tbl.Meta.Columns {
				col.IsNullable = false
				col.DataTypeClass = db.ColumnDataTypeInt
				col.ColumnType = "bigint"
			}
		}
		addIntCol(tables["orders"], "id", 100)
		addIntCol(tables["orders"], "customer_id", 100)
		addIntCol(tables["order_items"], "order_id", 50000)
		fullTrue := true
		for i, idx := range tables["order_items"].Indexes {
			if idx.Meta != nil && idx.Meta.Name == "idx_order_id" {
				tables["order_items"].Indexes[i] = idx.WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
					"order_id": {FullWidth: &fullTrue, Collation: "A", IndexType: "BTREE"},
				})
			}
		}
		stmt, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		custom := parser.ConvertTiDBStmtToCustom(stmt)
		custom.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(colProvider).BuildVirtualTable(custom)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(custom, root)
		require.NoError(t, err)
		middle := query.Subqueries[0].Query
		leaf := middle.Subqueries[0]
		infos := keyedTableInfos(tables)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()

		pop := b.parameterizedExistenceLookupWithNested(leaf, middle.Tables[0], leaf.Query.Tables[0], nil, nil, true, design, opts, nil)
		require.NotNil(t, pop)
		require.True(t, pop.unconditionedFanout)
		require.Equal(t, "unconditioned_ref_fanout", pop.lookup.Details["lookup_estimate_basis"])

		outerNode := &PlanNode{Operator: PlanTableScan, OutputRows: 1000, CostRows: 1000, RowsExamined: 1000}
		full, probe, _ := b.buildParameterizedExistencePlan(middle, outerNode, leaf, design, opts, 500, 0, false)
		require.NotNil(t, full)
		require.NotNil(t, probe)
		require.True(t, probe.unconditionedFanout)
		require.Equal(t, "unconditioned_ref_fanout", full.Details["lookup_estimate_basis"])

		// Counterexample: top-level query block without external bindings does not flag FirstMatch.
		topSQL := `SELECT o.id FROM orders o WHERE EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id)`
		topStmt, err := parser.ParseOneStmt(topSQL)
		require.NoError(t, err)
		topCustom := parser.ConvertTiDBStmtToCustom(topStmt)
		topCustom.SetText(topSQL)
		topRoot, err := explain.NewVirtualTableBuilder().WithColumnProvider(colProvider).BuildVirtualTable(topCustom)
		require.NoError(t, err)
		topQuery, err := BuildLogicalQuery(topCustom, topRoot)
		require.NoError(t, err)
		topFull, _, _ := b.buildParameterizedExistencePlan(topQuery, outerNode, topQuery.Subqueries[0], design, opts, 500, 0, false)
		require.NotNil(t, topFull)
		require.Nil(t, topFull.Details["lookup_estimate_basis"])
	})

	t.Run("attachSelectListSubqueryWork propagates unconditioned_ref_fanout inside correlated block", func(t *testing.T) {
		sql := `SELECT c.id FROM customers c WHERE EXISTS (
			SELECT (SELECT MAX(i.sku_id) FROM order_items i WHERE i.order_id = o.id)
			FROM orders o WHERE o.customer_id = c.id
		)`
		tables := makeTables()
		stmt, err := parser.ParseOneStmt(sql)
		require.NoError(t, err)
		custom := parser.ConvertTiDBStmtToCustom(stmt)
		custom.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithColumnProvider(colProvider).BuildVirtualTable(custom)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(custom, root)
		require.NoError(t, err)
		middle := query.Subqueries[0].Query
		require.Len(t, middle.Subqueries, 1)
		infos := keyedTableInfos(tables)
		b := NewInternalWhatIfBackend(nil, infos)
		design := NewPhysicalDesign(infos)
		opts := RecommendationOptimizeOptions()

		outerNode := &PlanNode{Operator: PlanTableScan, OutputRows: 100, CostRows: 100, RowsExamined: 100}
		corrRoot, _, _, err := b.attachSelectListSubqueryWork(context.Background(), middle, outerNode, middle.Subqueries[0], design, opts)
		require.NoError(t, err)
		require.EqualValues(t, PlanCorrelatedSubquery, corrRoot.Operator)
		require.Equal(t, "unconditioned_ref_fanout", corrRoot.Details["lookup_estimate_basis"])

		// Counterexample: top-level SELECT-list subquery has no external ancestor binding.
		topSQL := `SELECT (SELECT MAX(i.sku_id) FROM order_items i WHERE i.order_id = o.id) FROM orders o`
		topStmt, err := parser.ParseOneStmt(topSQL)
		require.NoError(t, err)
		topCustom := parser.ConvertTiDBStmtToCustom(topStmt)
		topCustom.SetText(topSQL)
		topRoot, err := explain.NewVirtualTableBuilder().WithColumnProvider(colProvider).BuildVirtualTable(topCustom)
		require.NoError(t, err)
		topQuery, err := BuildLogicalQuery(topCustom, topRoot)
		require.NoError(t, err)
		topCorrRoot, _, _, err := b.attachSelectListSubqueryWork(context.Background(), topQuery, outerNode, topQuery.Subqueries[0], design, opts)
		require.NoError(t, err)
		require.Nil(t, topCorrRoot.Details["lookup_estimate_basis"])
	})
}
