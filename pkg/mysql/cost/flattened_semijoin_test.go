package cost

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/tests/mysql/indexmatrix"
	"github.com/stretchr/testify/require"
)

func TestFlattenedSemiJoinUsesOuterIdentity(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := map[string]*db.TableInfo{}
	for _, info := range indexmatrix.Infos(scenario) {
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,materialization=on,block_nested_loop=on")
		tables[info.Meta.Name] = info
	}
	// One hundred qualifying details can belong to different orders of the
	// same customer. Grouping by order_id therefore does not group customers.
	items := tables["order_items"]
	items.Stats.Histograms["sku_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
		{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 100 / float64(items.GetTableRows())},
		{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1},
	}}
	parse := func(sql string) *LogicalQuery {
		stmt := testParseSQLToNode(t, sql)
		stmt.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		return query
	}
	const detail = "EXISTS (SELECT 1 FROM order_items AS line WHERE line.order_id = sale.id AND line.sku_id = 7)"
	single := parse("SELECT sale.id FROM orders AS sale WHERE sale.status = 'PAID' AND " + detail)
	const nested = "SELECT buyer.email FROM customers AS buyer WHERE buyer.tenant_id=1001 AND EXISTS (SELECT 1 FROM orders AS sale WHERE sale.customer_id=buyer.id AND sale.status='PAID' AND " + detail + ") ORDER BY buyer.email LIMIT 17"
	const additionalWitness = "EXISTS (SELECT 1 FROM orders AS witness WHERE witness.id=sale.id AND " + "EXISTS (SELECT 1 FROM order_items AS line WHERE line.order_id=witness.id AND line.sku_id=7))"
	for _, variant := range []struct{ name, sql string }{
		{"outer customer key", nested},
		{"two outer equalities", strings.Replace(nested, "sale.customer_id=buyer.id", "buyer.tenant_id=sale.tenant_id AND buyer.id=sale.customer_id", 1)},
		{"additional one-to-one witness", strings.Replace(nested, detail, additionalWitness, 1)},
	} {
		t.Run(variant.name, func(t *testing.T) {
			sql := variant.sql
			query := parse(sql)
			infos := keyedTableInfos(tables)
			b := NewInternalWhatIfBackend(nil, infos)
			design := NewPhysicalDesign(infos)
			opt := RecommendationOptimizeOptions()
			one, err := b.Optimize(context.Background(), single, design, opt)
			require.NoError(t, err)
			require.True(t, one.Valid)
			require.NotNil(t, findCorrelatedSubqueryTestPlanNode(one.Root, PlanLooseScan), "the driving index covers the only unbound semijoin equality")
			for _, add := range []bool{false, true} {
				if add {
					idx, err := items.BuildVirtualIndex("order_items", []string{"sku_id", "order_id"}, false)
					require.NoError(t, err)
					design.Tables[physicalRelationKey(single.Subqueries[0].Query.Table)].AddedIndexes = []*db.VirtualIndex{idx}
				}
				plan, err := b.Optimize(context.Background(), query, design, opt)
				require.NoError(t, err)
				require.True(t, plan.Valid)
				t.Logf("add=%t cost=%.2f rows=%d examined=%d", add, plan.TotalCost, plan.OutputRows, plan.RowsExamined)
				semi := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSemiJoin)
				if semi != nil && (findCorrelatedSubqueryTestPlanNode(semi.Children[1], PlanLooseScan) != nil || findCorrelatedSubqueryTestPlanNode(semi.Children[1], PlanDuplicateWeedout) != nil) {
					t.Errorf("merged semijoin imported independent order-level duplicate elimination")
				}
				if !add && variant.name == "outer customer key" {
					perBinding, err := b.Optimize(context.Background(), query.Subqueries[0].Query, design, opt)
					require.NoError(t, err)
					require.NotNil(t, findCorrelatedSubqueryTestPlanNode(perBinding.Root, PlanLooseScan), "the independently planned child remains available in its own cache context")
				}
				if add {
					weed := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout)
					if weed == nil {
						t.Error("missing leaf-first weedout with selective covering index")
					} else {
						require.Equal(t, []string{"buyer.id"}, weed.Details["row_identity"])
						require.Equal(t, int64(100), weed.Details["input_rows"])
						require.Equal(t, "line", weed.Details["driving_table"])
						hops := int64(strings.Count(sql, "EXISTS"))
						require.Equal(t, (1+hops)*100, weed.RowsExamined, "charge every qualifying detail at every lookup")
						probes := weed.Children[0]
						for _, alias := range []string{"buyer", "sale"} {
							require.Equal(t, PlanOperator(PlanNestedLoopJoin), probes.Operator)
							require.Equal(t, alias, probes.Children[1].Details["alias"])
							require.Equal(t, string(AccessMethodIndexEqRef), probes.Children[1].Details["access_method"])
							probes = probes.Children[0]
						}
					}
				}
			}
		})
	}
	t.Run("native merged table budget", func(t *testing.T) {
		b := NewInternalWhatIfBackend(nil, keyedTableInfos(tables))
		for _, count := range []int{60, 61} {
			var sql strings.Builder
			sql.WriteString("SELECT t0.id FROM orders t0 WHERE ")
			for i := 1; i < count; i++ {
				fmt.Fprintf(&sql, "EXISTS (SELECT 1 FROM orders t%d WHERE t%d.id=t%d.id", i, i, i-1)
				if i+1 < count {
					sql.WriteString(" AND ")
				}
			}
			sql.WriteString(strings.Repeat(")", count-1))
			nest := b.mergedExistsRelations(parse(sql.String()))
			if count == 60 {
				require.Len(t, nest, 60)
			} else {
				require.Nil(t, nest, "61 base tables leave no slot for semijoin materialization")
			}
		}
	})

	t.Run("covering and clustered detail reads", func(t *testing.T) {
		q := parse(nested)
		infos := keyedTableInfos(tables)
		b := NewInternalWhatIfBackend(nil, infos)
		leaf := q.Subqueries[0].Query.Subqueries[0].Query.Table
		outer := &PlanNode{Operator: PlanTableScan, OutputRows: 1000, CostRows: 1000}
		var weedCosts, scanCosts []float64
		for _, columns := range [][]string{{"sku_id"}, {"sku_id", "order_id"}} {
			d := NewPhysicalDesign(infos)
			idx, err := items.BuildVirtualIndex("order_items", columns, false)
			require.NoError(t, err)
			d.Tables[physicalRelationKey(leaf)].AddedIndexes = []*db.VirtualIndex{idx}
			plan, _ := b.mergedExistsCandidates(context.Background(), q, outer, d, RecommendationOptimizeOptions())
			require.NotNil(t, plan)
			scan := plan.Children[0].Children[0].Children[0]
			require.Equal(t, idx.Name, scan.Details["index_used"])
			require.Equal(t, int64(100), scan.RowsExamined)
			require.Equal(t, int64(300), plan.RowsExamined)
			weedCosts = append(weedCosts, plan.TotalCost)
			scanCosts = append(scanCosts, scan.TotalCost)
		}
		require.Greater(t, scanCosts[0], scanCosts[1], "the noncovering key must fetch order_id from the clustered row")
		require.InDelta(t, scanCosts[0]-scanCosts[1], weedCosts[0]-weedCosts[1], 1e-8, "one identical witness population feeds the ancestor lookups and weedout")
	})

	t.Run("merged grouping keys and prefix", func(t *testing.T) {
		infos := keyedTableInfos(tables)
		b := NewInternalWhatIfBackend(nil, infos)
		const prefix = "SELECT buyer.id FROM customers buyer WHERE "
		const term = "EXISTS (SELECT 1 FROM orders sale WHERE sale.customer_id=buyer.id AND EXISTS (SELECT 1 FROM order_items line WHERE line.order_id=sale.id))"
		outer := &PlanNode{Operator: PlanTableScan, CostRows: 1000, OutputRows: 1000}
		for _, tt := range []struct {
			name, sql      string
			columns, group []string
		}{
			{"exact owner", prefix + term, []string{"customer_id"}, []string{"customer_id"}},
			{"constant in leading key part", prefix + strings.Replace(term, "sale.customer_id=buyer.id", "sale.tenant_id=7 AND sale.customer_id=buyer.id", 1), []string{"tenant_id", "customer_id"}, []string{"tenant_id", "customer_id"}},
			{"bound outer equality", prefix + "buyer.tenant_id=7 AND " + strings.Replace(term, "sale.customer_id=buyer.id", "sale.tenant_id=buyer.tenant_id AND sale.customer_id=buyer.id", 1), []string{"customer_id", "tenant_id"}, []string{"customer_id"}},
			{"not covering a local filter", prefix + strings.Replace(term, "sale.customer_id=buyer.id", "sale.status='PAID' AND sale.customer_id=buyer.id", 1), []string{"customer_id"}, nil},
			{"unbound leading hole", prefix + term, []string{"tenant_id", "customer_id"}, nil},
			{"unhandled second equality", prefix + strings.Replace(term, "sale.customer_id=buyer.id", "sale.tenant_id=buyer.tenant_id AND sale.customer_id=buyer.id", 1), []string{"customer_id"}, nil},
			{"detail key only", prefix + term, nil, nil},
		} {
			t.Run(tt.name, func(t *testing.T) {
				q := parse(tt.sql)
				d := NewPhysicalDesign(infos)
				if tt.columns != nil {
					key, err := tables["orders"].BuildVirtualIndex("orders", tt.columns, false)
					require.NoError(t, err)
					d.Tables[physicalRelationKey(q.Subqueries[0].Query.Table)].AddedIndexes = []*db.VirtualIndex{key}
				}
				_, plan := b.mergedExistsCandidates(context.Background(), q, outer, d, RecommendationOptimizeOptions())
				if tt.group == nil {
					require.Nil(t, plan)
					return
				}
				require.NotNil(t, plan)
				groups := plan.Children[0]
				require.Equal(t, PlanOperator(PlanLooseScan), groups.Operator)
				require.Equal(t, tt.group, groups.Details["group_key"])
				require.Equal(t, "sale", groups.Details["driving_table"])
				require.Equal(t, "suffix_row_marginal", groups.Details["lookup_estimate_basis"])
				require.Equal(t, groups.CostRows, groups.Details["lookup_attempts_estimate"])
				require.Equal(t, "line", groups.Children[1].Details["alias"], "test each order's details before suppressing other orders of that buyer")
				require.Equal(t, "buyer", plan.Children[1].Details["alias"])
				scan, probe := groups.Children[0], groups.Children[1]
				require.Equal(t, scan.RowsExamined+scan.CostRows*probe.RowsExamined, groups.RowsExamined)
				require.InDelta(t, scan.TotalCost+float64(scan.CostRows)*(probe.TotalCost+NewCostContext(nil).Cost.KeyCompareCost), groups.TotalCost, 1e-8)
				if tt.name == "bound outer equality" {
					require.Contains(t, groups.Children[0].Details["local_predicates"], "sale.tenant_id = 7")
				}
			})
		}
		for _, mode := range []string{"nullable join key", "incompatible integer types", "absent table stats", "unavailable tail lookup"} {
			t.Run(mode, func(t *testing.T) {
				q := parse(prefix + term)
				d := NewPhysicalDesign(infos)
				o := q.Subqueries[0].Query
				key, err := tables["orders"].BuildVirtualIndex("orders", []string{"customer_id"}, false)
				require.NoError(t, err)
				d.Tables[physicalRelationKey(o.Table)].AddedIndexes = []*db.VirtualIndex{key}
				col := tables["orders"].GetColumn("customer_id")
				switch mode {
				case "nullable join key":
					orig := col.IsNullable
					col.IsNullable = true
					t.Cleanup(func() { col.IsNullable = orig })
				case "incompatible integer types":
					orig := col.ColumnType
					col.ColumnType = "smallint unsigned"
					t.Cleanup(func() { col.ColumnType = orig })
				case "absent table stats":
					orig := items.Stats
					items.Stats = nil
					t.Cleanup(func() { items.Stats = orig })
				case "unavailable tail lookup":
					d.Tables[physicalRelationKey(o.Subqueries[0].Query.Table)].RemovedIndexes["existing_item_order_sku"] = true
				}
				weed, loose := b.mergedExistsCandidates(context.Background(), q, outer, d, RecommendationOptimizeOptions())
				require.Nil(t, loose)
				if mode == "unavailable tail lookup" {
					require.NotNil(t, weed, "detail-first weedout needs no parameterized tail lookup")
				} else {
					require.Nil(t, weed)
				}
			})
		}
		q := parse(strings.Replace(nested, "sale.customer_id=buyer.id", "sale.tenant_id=buyer.tenant_id", 1))
		d := NewPhysicalDesign(infos)
		detail, _ := b.mergedExistsCandidates(context.Background(), q, outer, d, RecommendationOptimizeOptions())
		require.Nil(t, detail, "a tenant lookup does not bind the buyer primary key")
		fallback, err := b.Optimize(context.Background(), q, d, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, fallback.Valid)
	})
}

func TestFlattenedSemiJoinKeepsTighterCompositeIndex(t *testing.T) {
	scenario := indexmatrix.Select(t, "SQ09-B", false)[0]
	tables := map[string]*db.TableInfo{}
	for _, info := range indexmatrix.Infos(scenario) {
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,materialization=on,block_nested_loop=on")
		tables[info.Meta.Name] = info
	}
	items := tables["order_items"]
	totalItems := items.GetTableRows()
	// Single-column marginals each match 10% (~49k rows), while the composite
	// (sku_id, quantity) prefix has high joint NDV (~100 rows examined).
	items.Stats.PageSamples = nil
	items.Stats.Histograms["sku_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
		{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 0.1},
		{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1},
	}}
	items.Stats.Histograms["quantity"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
		{LowerBound: int64(3), UpperBound: int64(3), DistinctCount: 1, Frequency: 0.1},
		{LowerBound: int64(4), UpperBound: int64(4), DistinctCount: 1, Frequency: 1},
	}}

	parse := func(sql string) *LogicalQuery {
		stmt := testParseSQLToNode(t, sql)
		stmt.SetText(sql)
		root, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(indexmatrix.Database).WithColumnProvider(indexmatrix.Provider{Tables: tables}).BuildVirtualTable(stmt)
		require.NoError(t, err)
		query, err := BuildLogicalQuery(stmt, root)
		require.NoError(t, err)
		return query
	}

	sql := `SELECT buyer.id FROM customers buyer
WHERE buyer.tenant_id = 1001
  AND EXISTS (
    SELECT 1 FROM orders sale
    WHERE sale.customer_id = buyer.id AND sale.status = 'PAID'
      AND EXISTS (
        SELECT 1 FROM order_items line
        WHERE line.order_id = sale.id AND line.sku_id = 7 AND line.quantity = 3
      )
  )`
	q := parse(sql)
	infos := keyedTableInfos(tables)
	b := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)
	leaf := q.Subqueries[0].Query.Subqueries[0].Query.Table
	composite := db.NewVirtualIndex("order_items", "idx_sku_qty_order", []string{"sku_id", "quantity", "order_id"}, &db.IndexStats{
		Name:                "idx_sku_qty_order",
		Cardinality:         totalItems,
		PrefixCardinalities: []int64{10, totalItems / 100, totalItems},
		LeafPages:           1000,
		IndexPages:          1010,
		TreeHeight:          3,
		KeyLength:           24,
	})
	design.Tables[physicalRelationKey(leaf)].AddedIndexes = []*db.VirtualIndex{composite}
	outer := &PlanNode{Operator: PlanTableScan, OutputRows: 10000, CostRows: 10000}

	weedout, _ := b.mergedExistsCandidates(context.Background(), q, outer, design, RecommendationOptimizeOptions())
	require.NotNil(t, weedout)
	require.EqualValues(t, PlanDuplicateWeedout, weedout.Operator)
	scan := weedout.Children[0].Children[0].Children[0]
	require.Equal(t, "idx_sku_qty_order", scan.Details["index_used"],
		"composite index with tighter RowsExamined < marginal witnesses must not be discarded for a table scan")
	require.Less(t, scan.RowsExamined, totalItems/10, "composite index must scan fewer rows than single-column marginal")
	require.Equal(t, scan.RowsExamined, weedout.Details["input_rows"], "witness count must tighten to composite index RowsExamined")

	// Also verify flattenedLooseScan keeps a tighter composite index whose
	// RowsExamined is below the single-column marginal upper bound.
	orders := tables["orders"]
	totalOrders := orders.GetTableRows()
	orders.Stats.PageSamples = nil
	orders.Stats.Histograms["tenant_id"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
		{LowerBound: int64(1001), UpperBound: int64(1001), DistinctCount: 1, Frequency: 0.2},
		{LowerBound: int64(1002), UpperBound: int64(1002), DistinctCount: 1, Frequency: 1},
	}}
	orders.Stats.Histograms["priority"] = &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1, Buckets: []db.HistogramBucket{
		{LowerBound: int64(5), UpperBound: int64(5), DistinctCount: 1, Frequency: 0.2},
		{LowerBound: int64(6), UpperBound: int64(6), DistinctCount: 1, Frequency: 1},
	}}
	looseSQL := `SELECT buyer.id FROM customers buyer
WHERE EXISTS (
  SELECT 1 FROM orders sale
  WHERE sale.customer_id = buyer.id AND sale.tenant_id = 1001 AND sale.priority = 5
    AND EXISTS (SELECT 1 FROM order_items line WHERE line.order_id = sale.id)
)`
	lq := parse(looseSQL)
	ldesign := NewPhysicalDesign(infos)
	midKey := db.NewVirtualIndex("orders", "idx_tp_cust", []string{"tenant_id", "priority", "customer_id"}, &db.IndexStats{
		Name:                "idx_tp_cust",
		Cardinality:         totalOrders,
		PrefixCardinalities: []int64{5, totalOrders / 200, totalOrders / 2},
		LeafPages:           500,
		IndexPages:          510,
		TreeHeight:          3,
		KeyLength:           24,
	})
	ldesign.Tables[physicalRelationKey(lq.Subqueries[0].Query.Table)].AddedIndexes = []*db.VirtualIndex{midKey}
	_, loose := b.mergedExistsCandidates(context.Background(), lq, outer, ldesign, RecommendationOptimizeOptions())
	require.NotNil(t, loose, "flattenedLooseScan must keep composite index with RowsExamined < single-column marginal witnesses")
	looseNode := loose.Children[0]
	require.EqualValues(t, PlanLooseScan, looseNode.Operator)
	require.Equal(t, "idx_tp_cust", looseNode.Children[0].Details["index_used"])
	require.Less(t, looseNode.Children[0].RowsExamined, totalOrders/5)
	require.Equal(t, looseNode.Children[0].RowsExamined, looseNode.Details["witness_probes_upper_estimate"])
}
