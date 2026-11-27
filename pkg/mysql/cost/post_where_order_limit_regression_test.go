package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

type postWhereTestColumns struct {
	tables map[string]*db.TableInfo
}

func (p postWhereTestColumns) GetTableColumns(_, table string) []string {
	info := p.tables[table]
	if info == nil || info.Meta == nil {
		return nil
	}
	cols := make([]string, 0, len(info.Meta.Columns))
	for _, col := range info.Meta.Columns {
		cols = append(cols, col.Name)
	}
	return cols
}

func (p postWhereTestColumns) GetPrimaryKeyColumns(_, table string) []string {
	info := p.tables[table]
	if info == nil {
		return nil
	}
	return info.GetPrimaryKeyColumns("", "")
}

func newPostWhereOrderFixture(t *testing.T) (map[string]*db.TableInfo, func(string) *LogicalQuery) {
	t.Helper()
	makeTable := func(name string, rows int64, cols []string) *db.TableInfo {
		info := createTestTableInfo(name, rows)
		info.Meta.Engine = "InnoDB"
		info.Stats.MySQLVersion = util.ParseVersion("8.0.36")
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch(enabledExistsStrategies)
		info.Stats.MaxHeapTableSize = 16 * 1024 * 1024
		info.Stats.Histograms = make(map[string]*db.Histogram)
		for i, col := range cols {
			meta := &db.TableColumnMeta{
				Name: col, NameL: col, DataType: "bigint", ColumnType: "bigint",
				DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: i == 0,
			}
			info.Meta.Columns = append(info.Meta.Columns, meta)
			info.Columns = append(info.Columns, &db.TableColumnInfo{
				Meta:  meta,
				Stats: &db.ColumnStats{Name: col, DistinctCount: rows},
			})
		}
		return info
	}

	customers := makeTable("customers", 100000, []string{"id", "tenant_id", "created_at"})
	customers.Columns[1].Stats.DistinctCount = 2 // tenant_id = 1001 matches 50,000 rows
	customers.Columns[2].Stats.DistinctCount = 100000
	customers.Stats.Histograms["tenant_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1001), UpperBound: int64(1001), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(1002), UpperBound: int64(1002), DistinctCount: 1, Frequency: 1.0},
		},
	}

	orders := makeTable("orders", 200000, []string{"id", "customer_id", "status"})
	orders.Columns[1].Stats.DistinctCount = 50000
	orders.Columns[2].Stats.DistinctCount = 5000
	orders.Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 40.0 / 200000.0},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}

	payments := makeTable("payments", 150000, []string{"id", "customer_id", "state"})
	payments.Columns[1].Stats.DistinctCount = 50000
	payments.Columns[2].Stats.DistinctCount = 5000
	payments.Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 30.0 / 150000.0},
			{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1.0},
		},
	}

	tables := map[string]*db.TableInfo{
		"customers": customers,
		"orders":    orders,
		"payments":  payments,
	}
	parse := func(sql string) *LogicalQuery {
		t.Helper()
		stmt := testParseSQLToNode(t, sql)
		stmt.SetText(sql)
		vt, err := explain.NewVirtualTableBuilder().
			WithColumnProvider(postWhereTestColumns{tables: tables}).
			BuildVirtualTable(stmt)
		require.NoError(t, err)
		q, err := BuildLogicalQuery(stmt, vt)
		require.NoError(t, err)
		return q
	}
	return tables, parse
}

func addFullWidthAscIndex(t *testing.T, design *PhysicalDesign, info *db.TableInfo, name string, cols []string, primary, unique bool, card int64, prefixCards []int64) *db.VirtualIndex {
	t.Helper()
	fullWidth := true
	parts := make(map[string]db.CatalogIndexPart, len(cols))
	metaCols := make([]*db.IndexColMeta, 0, len(cols))
	for i, c := range cols {
		parts[c] = db.CatalogIndexPart{FullWidth: &fullWidth, Collation: "A", IndexType: "BTREE"}
		metaCols = append(metaCols, &db.IndexColMeta{
			IndexName:   name,
			ColumnName:  c,
			ColumnNameL: c,
			IsPrimary:   primary,
			IsUnique:    unique,
			SeqInIndex:  i + 1,
			Cardinality: prefixCards[i],
		})
	}
	metaIdx := &db.TableIndexMeta{
		Table:   info.Meta.Name,
		Name:    name,
		Columns: metaCols,
	}
	idxStats := &db.IndexStats{
		Name:                name,
		IsPrimary:           primary,
		IsUnique:            unique,
		Cardinality:         card,
		PrefixCardinalities: prefixCards,
		KeyLength:           int64(len(cols) * 8),
		TreeHeight:          3,
		LeafPages:           max(1, info.GetTableRows()/200),
	}
	idxInfo := (&db.TableIndexInfo{Meta: metaIdx, Stats: idxStats}).WithCatalogPartSnapshot(parts)
	info.Indexes = append(info.Indexes, idxInfo)
	if info.Stats != nil {
		info.Stats.Indexes = append(info.Stats.Indexes, idxStats)
	}
	vidx := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{idxInfo})[0]
	vidx.Exist = true
	key := relation.Key{Table: info.Meta.Name}
	td := design.Tables[key]
	if td == nil {
		td = &TablePhysicalDesign{RemovedIndexes: make(map[string]bool)}
		design.Tables[key] = td
	}
	td.ExistingIndexes = append(td.ExistingIndexes, vidx)
	return vidx
}

func TestSingleLevelExistsReverseDriverRestoresRequiredPlanSort(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_sc", []string{"status", "customer_id"}, false, false, 200000, []int64{5000, 200000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()
	plan, err := backend.Optimize(context.Background(), query, design, opts)
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)

	// Reversed DuplicateWeedout driven by orders(status, customer_id) loses
	// customers(tenant_id, created_at) ordering, so PlanSort is mandatory.
	weedout := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout)
	require.NotNil(t, weedout, "expected selective 1-level EXISTS to use DuplicateWeedout, got %s", planDigestText(plan.Root))
	require.Equal(t, PlanSort, plan.Root.Children[0].Operator, "reversed 1-level EXISTS driver must insert PlanSort before PlanLimit")
	sortNode := plan.Root.Children[0]
	require.Equal(t, PlanOperator(PlanDuplicateWeedout), sortNode.Children[0].Operator)

	// Sort cost must reflect the post-filter surviving row bound, not the 50k pre-filter outer rows.
	rowWidth := sortRowSizeBytes(tables["customers"])
	wantSortCost := estimateSortCostForOptions(NewCostContext(nil), planCostRows(weedout), rowWidth, RecommendationOptimizeOptions())
	require.InDelta(t, weedout.TotalCost+wantSortCost, sortNode.TotalCost, 1e-8)
	require.InDelta(t, sortNode.TotalCost, plan.TotalCost, 1e-8)
	require.Equal(t, weedout.RowsExamined, plan.RowsExamined)
}

func TestSingleLevelExistsPreservedOrderOmitsSort(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	// Make outer very selective (20 rows) and orders non-selective (100,000 rows)
	// so outer-driven idx_tc + FirstMatch(orders(customer_id, status)) wins and
	// preserves ORDER BY c.created_at DESC without PlanSort.
	tables["customers"].Stats.Histograms["tenant_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1001), UpperBound: int64(1001), DistinctCount: 1, Frequency: 20.0 / 100000.0},
			{LowerBound: int64(1002), UpperBound: int64(1002), DistinctCount: 1, Frequency: 1.0},
		},
	}
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{5000, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 100000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort), "outer-driven FirstMatch preserves ORDER BY c.created_at DESC and must not add PlanSort")
	require.Equal(t, PlanOperator(PlanFirstMatch), plan.Root.Children[0].Operator)
}

func TestTwoTableFlattenedWeedoutIsReachableInOptimizeForNonCoveringLeafIndex(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	// Single-column non-covering index: buildCorrelatedExistsRangePlan rejects it,
	// so only flattenedWeedout (len(nest) == 2) can build DuplicateWeedout.
	addFullWidthAscIndex(t, design, tables["orders"], "idx_status", []string{"status"}, false, false, 5000, []int64{5000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	require.Equal(t, PlanSort, plan.Root.Children[0].Operator, "2-table flattened weedout loses outer order and requires PlanSort")
	weedout := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout)
	require.NotNil(t, weedout, "2-table flattenedWeedout should be reachable in Optimize for selective non-covering leaf index")
	require.Equal(t, "o", weedout.Details["driving_table"])
	require.Equal(t, []string{"c.id"}, weedout.Details["row_identity"])
}

func TestSiblingExistsRestoresPlanSortWhenOrderIsLost(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_status", []string{"status"}, false, false, 5000, []int64{5000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	require.NotNil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDuplicateWeedout),
		"first sibling EXISTS should be eligible for flattened weedout")
	require.Equal(t, PlanSort, plan.Root.Children[0].Operator,
		"sibling EXISTS chain whose first branch reversed the driver must insert PlanSort before PlanLimit")
}

func TestSiblingExistsPreservedOrderOmitsSort(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	tables["customers"].Stats.Histograms["tenant_id"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1001), UpperBound: int64(1001), DistinctCount: 1, Frequency: 20.0 / 100000.0},
			{LowerBound: int64(1002), UpperBound: int64(1002), DistinctCount: 1, Frequency: 1.0},
		},
	}
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	tables["payments"].Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{5000, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_o_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 100000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
		"when both sibling EXISTS keep outer FirstMatch order, no PlanSort should be added")
	require.Equal(t, PlanOperator(PlanFirstMatch), plan.Root.Children[0].Operator)
}

func TestHashSemiJoinLimitDoesNotDiscountBlockingBuildRowsExamined(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	// Disable weedout and loosescan so HASH_SEMI_JOIN wins cleanly without ORDER BY.
	for _, info := range tables {
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=on,firstmatch=on,duplicateweedout=off,loosescan=off,materialization=off,block_nested_loop=on")
	}

	const sql = `SELECT c.id
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	semi := plan.Root.Children[0]
	require.Equal(t, PlanOperator(PlanSemiJoin), semi.Operator)
	require.Equal(t, "HASH_SEMI_JOIN", semi.Details["strategy"])
	// Under WholeQueryCost with no prefix estimate, LIMIT must not scale down HASH_SEMI_JOIN reads.
	require.Equal(t, semi.RowsExamined, plan.RowsExamined)

	// Even direct buildLimitPlan (allowEarlyStop=true) must never discount the blocking inner hash build.
	outer := &PlanNode{Operator: PlanTableScan, OutputRows: 50000, CostRows: 50000, RowsExamined: 50000, TotalCost: 5000, RunCost: 5000, Pipeline: true}
	inner := &PlanNode{Operator: PlanTableScan, OutputRows: 200000, CostRows: 200000, RowsExamined: 200000, TotalCost: 20000, RunCost: 20000, Pipeline: true}
	hashSemi := &PlanNode{
		Operator:     PlanSemiJoin,
		Children:     []*PlanNode{outer, inner},
		StartupCost:  inner.TotalCost + 1000,
		RunCost:      outer.TotalCost + 100,
		TotalCost:    inner.TotalCost + outer.TotalCost + 1100,
		OutputRows:   outer.OutputRows,
		CostRows:     outer.CostRows,
		RowsExamined: outer.RowsExamined + inner.RowsExamined,
		Details:      map[string]any{"strategy": "HASH_SEMI_JOIN"},
		Pipeline:     true,
	}
	limited := buildLimitPlan(hashSemi, 10, 0)
	require.GreaterOrEqual(t, limited.RowsExamined, inner.RowsExamined,
		"buildLimitPlan must never scale down the blocking hash-build child's RowsExamined")
	require.Equal(t, inner.RowsExamined+10, limited.RowsExamined)
}

func TestReapplyPostFilterSortRepricesUsingFilteredRows(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_sc", []string{"status", "customer_id"}, false, false, 200000, []int64{5000, 200000})

	// Outer has DISTINCT so buildSingleTablePlan emits PlanDistinct + PlanSort before WHERE subqueries.
	const sql = `SELECT DISTINCT c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()
	plan, err := backend.Optimize(context.Background(), query, design, opts)
	require.NoError(t, err)
	require.True(t, plan.Valid)
	t.Logf("plan.Root digest: %s, total cost: %v, examined: %v", planDigestText(plan.Root), plan.TotalCost, plan.RowsExamined)
	if plan.Root.Children != nil {
		for i, c := range plan.Root.Children {
			t.Logf("  child[%d]: %s total cost: %v", i, planDigestText(c), c.TotalCost)
		}
	}
	sortNode := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort)
	require.NotNil(t, sortNode)

	rowWidth := sortRowSizeBytes(tables["customers"])
	staleDistinctRows := int64(447) // Pre-filter sqrt(50000)*2 distinct rows
	staleSortCost := estimateSortCostForOptions(NewCostContext(nil), staleDistinctRows, rowWidth, opts)
	actualSortCost := sortNode.TotalCost - sortNode.Children[0].TotalCost
	wantSortCost := estimateSortCostForOptions(NewCostContext(nil), planCostRows(sortNode.Children[0]), rowWidth, opts)
	require.LessOrEqual(t, planCostRows(sortNode.Children[0]), int64(40), "DISTINCT must reflect post-EXISTS 40-row bound")
	require.InDelta(t, wantSortCost, actualSortCost, 1e-8, "PlanSort must be repriced using post-filter rows")
	require.Less(t, actualSortCost, staleSortCost/5, "reapplied PlanSort must not reuse stale pre-filter sort cost")

	// Also verify direct reapplyPostFilterRootOperators reprices a detached PlanSort
	// whose input shrank from 50,000 rows to 40 rows after WHERE subquery attachment.
	preFilterChild := &PlanNode{Operator: PlanTableScan, TotalCost: 5000, OutputRows: 50000, CostRows: 50000, RowsExamined: 50000, Pipeline: true}
	preFilterSortCost := estimateSortCostForOptions(NewCostContext(nil), 50000, rowWidth, opts)
	preFilterSort := wrapPlanNode(preFilterChild, PlanSort, preFilterSortCost, 50000, true)
	preFilterLimit := buildLimitPlanWithCostPolicy(preFilterSort, 10, 0, false, false)
	_, ops := detachPostFilterRootOperators(preFilterLimit)
	filteredChild := &PlanNode{Operator: PlanDuplicateWeedout, TotalCost: 120, OutputRows: 40, CostRows: 40, RowsExamined: 80, Pipeline: false}
	reapplied := backend.reapplyPostFilterRootOperators(query, filteredChild, ops, design, opts, false, true)
	require.Equal(t, PlanLimit, reapplied.Operator)
	require.Equal(t, PlanSort, reapplied.Children[0].Operator)
	reappliedSort := reapplied.Children[0]
	wantFilteredSort := estimateSortCostForOptions(NewCostContext(nil), 40, rowWidth, opts)
	require.InDelta(t, wantFilteredSort, reappliedSort.TotalCost-filteredChild.TotalCost, 1e-8)
	require.Equal(t, int64(40), reappliedSort.CostRows)
	require.Equal(t, int64(40), reappliedSort.OutputRows)
	require.Less(t, reappliedSort.TotalCost-filteredChild.TotalCost, preFilterSortCost/100)
}

func TestOrDisjunctionExistsIsNotFlattenedAndKeepsSort(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_sc", []string{"status", "customer_id"}, false, false, 200000, []int64{5000, 200000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND (EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
       OR EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7))
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	for _, sub := range query.Subqueries {
		require.Nil(t, backend.mergedExistsRelationsForSubquery(query, sub),
			"disjunctive EXISTS must not be flattened")
	}
	classic, err := backend.Optimize(context.Background(), query, design, DefaultGlobalOptimizeOptions())
	require.NoError(t, err)
	require.True(t, classic.Valid)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(classic.Root, PlanDuplicateWeedout))
	require.NotNil(t, findCorrelatedSubqueryTestPlanNode(classic.Root, PlanSort),
		"unordered table scan with ORDER BY must retain PlanSort")
}

func TestParallelExistsPreservesOuterOrderAndEarlyStopsUnderLimit(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	// Give orders and payments high hit rates so that scanning the ordered outer
	// prefix of customers(tenant_id, created_at) easily finds 10 matches early.
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	tables["payments"].Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 200000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY c.created_at
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()
	plan, err := backend.Optimize(context.Background(), query, design, opts)
	require.NoError(t, err)
	require.True(t, plan.Valid)

	// Outer scan idx_tc(tenant_id, created_at) provides c.created_at order.
	// Dual parallel EXISTS probes must not discard the ordered path, and must eliminate PlanSort.
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
		"ordered outer index idx_tc must eliminate PlanSort for parallel EXISTS with ORDER BY")
	require.Equal(t, PlanLimit, plan.Root.Operator)
}

func TestExistsWithOrderByWithoutLimitEliminatesPlanSort(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 200000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
ORDER BY c.created_at`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()
	plan, err := backend.Optimize(context.Background(), query, design, opts)
	require.NoError(t, err)
	require.True(t, plan.Valid)

	// Without LIMIT, idx_tc still provides ORDER BY c.created_at and avoids expensive sorting.
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
		"ordered index idx_tc must eliminate PlanSort even without LIMIT")
}

func TestOuterJoinExistsEarlyStopsUnderLimit(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	tables["payments"].Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 200000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY c.created_at
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	opts := RecommendationOptimizeOptions()
	plan, err := backend.Optimize(context.Background(), query, design, opts)
	require.NoError(t, err)
	require.True(t, plan.Valid)

	// Outer join driven by customers(idx_tc) provides c.created_at order.
	// LIMIT 10 must apply without PlanSort and genuinely early-stop outer work.
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
		"ordered outer join must eliminate PlanSort and apply early stop under LIMIT")
	require.Equal(t, PlanLimit, plan.Root.Operator)
	firstMatch := plan.Root.Children[0]
	require.Equal(t, PlanOperator(PlanFirstMatch), firstMatch.Operator)
	require.Equal(t, parameterizedExistenceStrategy, firstMatch.Details["strategy"])
	bindings, ok := planDetailInt64(plan.Root.Details, "processed_outer_bindings")
	require.True(t, ok, "ordered multi-table join LIMIT must record processed_outer_bindings")
	require.Less(t, bindings, planCostRows(firstMatch.Children[0]),
		"ordered multi-table join driven by unique correlated parent must early-stop before full join scan")
	require.Less(t, plan.TotalCost, firstMatch.TotalCost)
	require.Less(t, plan.RowsExamined, firstMatch.RowsExamined)
}

func TestParallelExistsWithSelectiveWeedoutStillPrefersOrderedEarlyStop(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	// Make orders(status=1) selective enough (4,000 / 200,000 = 2%) that reversed
	// DuplicateWeedout beats full 50k-row scanning of customers in isolation,
	// yet ordered early-stop over customers(idx_tc) + both EXISTS + LIMIT 10
	// only needs ~200 outer rows and is much cheaper than DuplicateWeedout + PlanSort.
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 4000.0 / 200000.0},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	tables["payments"].Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	// Narrower tenant-only index has cheaper full scan than idx_tc, testing that
	// single-table optimization does not prematurely prune idx_tc.
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tenant", []string{"tenant_id"}, false, false, 2, []int64{2})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_sc", []string{"status", "customer_id"}, false, false, 200000, []int64{50, 200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 200000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{
			name: "forward_order",
			sql: `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY c.created_at
LIMIT 10`,
		},
		{
			name: "swapped_exists_and_desc",
			sql: `SELECT buyer.id, buyer.created_at
FROM customers buyer
WHERE buyer.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments pay WHERE pay.customer_id = buyer.id AND pay.state = 7)
  AND EXISTS (SELECT 1 FROM orders ord WHERE ord.customer_id = buyer.id AND ord.status = 1)
ORDER BY buyer.created_at DESC
LIMIT 10`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := parse(tc.sql)
			backend := NewInternalWhatIfBackend(nil, infos)
			plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Equal(t, PlanLimit, plan.Root.Operator)
			require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
				"ordered pipelined dual EXISTS + LIMIT must beat DuplicateWeedout + PlanSort, got %s", planDigestText(plan.Root))
			outerFM := plan.Root.Children[0]
			require.Equal(t, PlanOperator(PlanFirstMatch), outerFM.Operator)
			require.Equal(t, parameterizedExistenceStrategy, outerFM.Details["strategy"])
			bindings, ok := planDetailInt64(plan.Root.Details, "processed_outer_bindings")
			require.True(t, ok, "parallel EXISTS early-stop must record processed_outer_bindings")
			require.Greater(t, bindings, int64(10))
			require.Less(t, bindings, int64(5000))
			require.Less(t, plan.TotalCost, outerFM.TotalCost)
			require.Less(t, plan.RowsExamined, outerFM.RowsExamined)
		})
	}
}

func TestOuterJoinCompetingUnorderedIndexStillPreservesOrderedExistsPlan(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	// Add a non-indexed payload column on customers so idx_tc(tenant_id, created_at)
	// is NOT covering and has strictly higher base scan cost (wider key/more leaf pages)
	// than idx_tenant(tenant_id), forcing BestAccessPath to pick idx_tenant.
	noteMeta := &db.TableColumnMeta{
		Name: "note", NameL: "note", DataType: "bigint", ColumnType: "bigint",
		DataTypeClass: db.ColumnDataTypeInt,
	}
	tables["customers"].Meta.Columns = append(tables["customers"].Meta.Columns, noteMeta)
	tables["customers"].Columns = append(tables["customers"].Columns, &db.TableColumnInfo{
		Meta:  noteMeta,
		Stats: &db.ColumnStats{Name: "note", DistinctCount: 100000},
	})
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	tables["payments"].Stats.Histograms["state"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(7), UpperBound: int64(7), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(8), UpperBound: int64(8), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	// Narrower tenant-only index has strictly cheaper base scan cost than idx_tc;
	// join base-table enumeration must not drop idx_tc before evaluating ORDER BY + EXISTS + LIMIT.
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tenant", []string{"tenant_id"}, false, false, 2, []int64{2})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 200000})
	addFullWidthAscIndex(t, design, tables["payments"], "PRIMARY", []string{"id"}, true, true, 150000, []int64{150000})
	addFullWidthAscIndex(t, design, tables["payments"], "idx_p_cs", []string{"customer_id", "state"}, false, false, 150000, []int64{50000, 150000})

	const sql = `SELECT c.id, c.created_at, c.note
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY c.created_at DESC
LIMIT 10`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
		"ordered join driving customers(idx_tc) must survive competing narrower idx_tenant, got %s", planDigestText(plan.Root))
	firstMatch := plan.Root.Children[0]
	require.Equal(t, PlanOperator(PlanFirstMatch), firstMatch.Operator)
	require.Equal(t, parameterizedExistenceStrategy, firstMatch.Details["strategy"])
	bindings, ok := planDetailInt64(plan.Root.Details, "processed_outer_bindings")
	require.True(t, ok)
	require.Less(t, bindings, int64(500))
	require.Less(t, plan.TotalCost, firstMatch.TotalCost)

	// Qualifying variant: multi-table JOIN + dual parallel EXISTS + ORDER BY DESC LIMIT 10.
	const dualJoinSQL = `SELECT c.id, c.created_at, c.note
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
  AND EXISTS (SELECT 1 FROM orders o2 WHERE o2.customer_id = c.id AND o2.status = 1)
ORDER BY c.created_at DESC
LIMIT 10`
	dualJoinPlan, err := backend.Optimize(context.Background(), parse(dualJoinSQL), design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, dualJoinPlan.Valid)
	require.Equal(t, PlanLimit, dualJoinPlan.Root.Operator)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(dualJoinPlan.Root, PlanSort))
	dualFM := dualJoinPlan.Root.Children[0]
	require.Equal(t, PlanOperator(PlanFirstMatch), dualFM.Operator)
	require.Equal(t, parameterizedExistenceStrategy, dualFM.Details["strategy"])
	dualBindings, ok := planDetailInt64(dualJoinPlan.Root.Details, "processed_outer_bindings")
	require.True(t, ok)
	require.Less(t, dualBindings, int64(500))
	require.Less(t, dualJoinPlan.TotalCost, dualFM.TotalCost)

	// Counterexample: EXISTS correlated with non-unique c.tenant_id cannot early-stop.
	const nonUniqueSQL = `SELECT c.id, c.created_at, c.note
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.tenant_id AND p.state = 7)
ORDER BY c.created_at DESC
LIMIT 10`
	nonUniquePlan, err := backend.Optimize(context.Background(), parse(nonUniqueSQL), design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, nonUniquePlan.Valid)
	require.Equal(t, PlanLimit, nonUniquePlan.Root.Operator)
	nonUniqueChild := nonUniquePlan.Root.Children[0]
	require.Contains(t, []PlanOperator{PlanFirstMatch, PlanSort, PlanSemiJoin, PlanDuplicateWeedout}, nonUniqueChild.Operator)
	if nonUniqueChild.Operator == PlanFirstMatch {
		require.Equal(t, nonUniqueChild.TotalCost, nonUniquePlan.TotalCost, "non-unique correlated binding must not receive early-stop cost discount")
	} else if nonUniqueChild.Operator == PlanSort {
		require.Equal(t, nonUniqueChild.TotalCost, nonUniquePlan.TotalCost, "LIMIT above PlanSort must not early-stop")
	} else {
		require.Equal(t, nonUniqueChild.TotalCost, nonUniquePlan.TotalCost, "non-unique correlated binding must not receive early-stop cost discount")
	}

	// Counterexample: EXISTS correlated with non-driving inner table o.id cannot early-stop.
	const innerCorrelatedSQL = `SELECT c.id, c.created_at, c.note
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = o.id AND p.state = 7)
ORDER BY c.created_at DESC
LIMIT 10`
	innerCorrPlan, err := backend.Optimize(context.Background(), parse(innerCorrelatedSQL), design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, innerCorrPlan.Valid)
	require.Equal(t, PlanLimit, innerCorrPlan.Root.Operator)
	innerCorrChild := innerCorrPlan.Root.Children[0]
	require.Equal(t, innerCorrChild.TotalCost, innerCorrPlan.TotalCost, "EXISTS correlated with non-driving inner table must not early-stop")

	// Counterexample: ORDER BY inner table column o.id cannot eliminate PlanSort or early-stop.
	const innerOrderSQL = `SELECT c.id, o.id
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM payments p WHERE p.customer_id = c.id AND p.state = 7)
ORDER BY o.id DESC
LIMIT 10`
	innerOrderPlan, err := backend.Optimize(context.Background(), parse(innerOrderSQL), design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, innerOrderPlan.Valid)
	require.Equal(t, PlanLimit, innerOrderPlan.Root.Operator)
	sortNode := innerOrderPlan.Root.Children[0]
	require.Equal(t, PlanSort, sortNode.Operator, "ORDER BY non-driving inner table column must retain PlanSort")
	require.Equal(t, sortNode.TotalCost, innerOrderPlan.TotalCost, "LIMIT above PlanSort must not early-stop")
	require.Equal(t, sortNode.RowsExamined, innerOrderPlan.RowsExamined)
}

func TestExistsWithOrderByWithoutLimitPrefersOrderedIndexOverCheaperFilterIndex(t *testing.T) {
	tables, parse := newPostWhereOrderFixture(t)
	tables["orders"].Stats.Histograms["status"] = &db.Histogram{
		HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
		Buckets: []db.HistogramBucket{
			{LowerBound: int64(1), UpperBound: int64(1), DistinctCount: 1, Frequency: 0.5},
			{LowerBound: int64(2), UpperBound: int64(2), DistinctCount: 1, Frequency: 1.0},
		},
	}
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tenant", []string{"tenant_id"}, false, false, 2, []int64{2})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cs", []string{"customer_id", "status"}, false, false, 200000, []int64{50000, 200000})

	const sql = `SELECT c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.status = 1)
ORDER BY c.created_at DESC`

	query := parse(sql)
	backend := NewInternalWhatIfBackend(nil, infos)
	plan, err := backend.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort),
		"ordered index idx_tc must beat cheaper idx_tenant + PlanSort even without LIMIT, got %s", planDigestText(plan.Root))
	require.NotContains(t, plan.Warnings, parameterizedExistenceWarning,
		"query without LIMIT must not emit ordered prefix early-stop warning")
}

// outerJoinClusterSize rejects PlanBatchedKeyAccess, orderedJoinPlan skips constant ORDER BY columns,
// and SQL_CALC_FOUND_ROWS retains sort elimination while disabling LIMIT early-stop.
func TestJoinOrderingBKAAndCalcFoundRows(t *testing.T) {
	probe := &existenceProbe{parent: &LogicalTable{Alias: "c", RealName: "customers"}}
	bka := &PlanNode{Operator: PlanBatchedKeyAccess, Pipeline: true}
	_, ok := outerJoinClusterSize(bka, probe)
	require.False(t, ok, "PlanBatchedKeyAccess must not be treated as a 1:1 early-stop cluster")

	singleScan := &PlanNode{Operator: PlanIndexScan, Pipeline: true}
	cluster, ok := outerJoinClusterSize(singleScan, probe)
	require.True(t, ok, "single-table index scan must remain eligible for 1:1 early-stop")
	require.Equal(t, 1.0, cluster)

	// orderedJoinPlan with leading constant column in ORDER BY: WHERE a.tenant_id = 1 ORDER BY a.tenant_id, a.created_at
	tables, parse := newPostWhereOrderFixture(t)
	infos := keyedTableInfos(tables)
	design := NewPhysicalDesign(infos)
	addFullWidthAscIndex(t, design, tables["customers"], "PRIMARY", []string{"id"}, true, true, 100000, []int64{100000})
	addFullWidthAscIndex(t, design, tables["customers"], "idx_tc", []string{"tenant_id", "created_at"}, false, false, 100000, []int64{2, 100000})
	addFullWidthAscIndex(t, design, tables["orders"], "PRIMARY", []string{"id"}, true, true, 200000, []int64{200000})
	addFullWidthAscIndex(t, design, tables["orders"], "idx_cid", []string{"customer_id"}, false, false, 50000, []int64{50000})
	backend := NewInternalWhatIfBackend(nil, infos)

	const constOrderJoinSQL = `SELECT c.id, c.created_at, o.id
FROM customers c
JOIN orders o ON o.customer_id = c.id
WHERE c.tenant_id = 1001
ORDER BY c.tenant_id, c.created_at
LIMIT 10`
	plan, err := backend.Optimize(context.Background(), parse(constOrderJoinSQL), design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, plan.Valid)
	require.Equal(t, PlanLimit, plan.Root.Operator)
	require.NotEqual(t, PlanSort, plan.Root.Children[0].Operator,
		"JOIN with constant leading ORDER BY column must eliminate PlanSort")
	require.Less(t, plan.TotalCost, plan.Root.Children[0].TotalCost,
		"streaming ordered JOIN with LIMIT must discount TotalCost")

	// SQL_CALC_FOUND_ROWS with WHERE EXISTS + ORDER BY + LIMIT: still eliminates PlanSort, no LIMIT early-stop.
	const calcFoundSQL = `SELECT SQL_CALC_FOUND_ROWS c.id, c.created_at
FROM customers c
WHERE c.tenant_id = 1001
  AND EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id)
ORDER BY c.created_at
LIMIT 10`
	calcPlan, err := backend.Optimize(context.Background(), parse(calcFoundSQL), design, RecommendationOptimizeOptions())
	require.NoError(t, err)
	require.True(t, calcPlan.Valid)
	require.Equal(t, PlanLimit, calcPlan.Root.Operator)
	require.Equal(t, true, calcPlan.Root.Details["calc_found_rows"])
	require.NotEqual(t, PlanSort, calcPlan.Root.Children[0].Operator,
		"SQL_CALC_FOUND_ROWS must still allow ordered index sort elimination")
	require.Equal(t, calcPlan.Root.Children[0].TotalCost, calcPlan.TotalCost,
		"SQL_CALC_FOUND_ROWS must disable LIMIT early-stop cost reduction")
}

func TestPostWhereRootOperatorsRepricedWithExists(t *testing.T) {
	cInfo := makeTypedSemijoinTableInfo("customers", 1000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "region", NameL: "region", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		},
		[]*db.ColumnStats{{Name: "id", DistinctCount: 1000}, {Name: "region", DistinctCount: 10}},
	)
	oInfo := makeTypedSemijoinTableInfo("orders", 100000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
			{Name: "customer_id", NameL: "customer_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
			{Name: "amount", NameL: "amount", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		},
		[]*db.ColumnStats{{Name: "id", DistinctCount: 100000}, {Name: "customer_id", DistinctCount: 1000}, {Name: "amount", DistinctCount: 1000}},
	)

	for _, tc := range []struct {
		name     string
		sql      string
		wantOp   PlanOperator
		checkDet string
	}{
		{"scalar_aggregate", "SELECT COUNT(*) FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.amount >= 500)", PlanGroup, "scalar_aggregate"},
		{"group_by", "SELECT c.region, COUNT(*) FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.amount >= 500) GROUP BY c.region", PlanGroup, ""},
		{"distinct", "SELECT DISTINCT c.region FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.amount >= 500)", PlanDistinct, ""},
		{"window", "SELECT c.id, ROW_NUMBER() OVER (PARTITION BY c.region ORDER BY c.id) FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.amount >= 500)", PlanWindow, ""},
		{"sort_limit", "SELECT c.id FROM customers c WHERE EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id AND o.amount >= 500) ORDER BY c.region LIMIT 5", PlanLimit, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, keyed := buildSemijoinTestQuery(t, tc.sql, map[string]*db.TableInfo{"customers": cInfo, "orders": oInfo})
			backend := NewInternalWhatIfBackend(nil, keyed)
			basePlan, err := backend.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, basePlan.Valid)

			candDesign := NewPhysicalDesign(keyed)
			addSemijoinTestCandidateIndex(t, candDesign, keyed, "orders", []string{"customer_id", "amount"})
			candPlan, err := backend.Optimize(context.Background(), q, candDesign, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, candPlan.Valid)
			require.NotNil(t, findCorrelatedSubqueryTestPlanNode(candPlan.Root, tc.wantOp), "expected %s in plan %s", tc.wantOp, candPlan.Root)
			if tc.checkDet != "" {
				grp := findCorrelatedSubqueryTestPlanNode(candPlan.Root, PlanGroup)
				require.Equal(t, true, grp.Details[tc.checkDet])
			}
			require.Less(t, candPlan.TotalCost, basePlan.TotalCost)
		})
	}
}
