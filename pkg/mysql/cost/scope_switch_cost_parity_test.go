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

type scopeParityColProvider struct {
	tables map[string][]string
}

func (p scopeParityColProvider) GetTableColumns(_, tableName string) []string {
	return p.tables[tableName]
}

func (p scopeParityColProvider) GetPrimaryKeyColumns(_, _ string) []string {
	return []string{"id"}
}

func buildScopeParityLogical(t *testing.T, sql string, schema map[string][]string) (*LogicalQuery, error) {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	root, err := explain.NewVirtualTableBuilder().
		WithColumnProvider(scopeParityColProvider{tables: schema}).
		BuildVirtualTable(stmt)
	require.NoError(t, err)
	return BuildLogicalQuery(stmt, root)
}

// Multi-level lexical scope closure and expression free-variable detection.
func TestCorrelatedSubqueryScopeClosureAndExpressionDetection(t *testing.T) {
	schema := map[string][]string{
		"accounts": {"id", "tenant_id", "code", "flag", "min_cnt"},
		"orders":   {"id", "account_id", "tenant_id", "status", "amount"},
		"entries":  {"id", "order_id", "account_id", "label"},
	}

	t.Run("grandparent-grandchild correlation propagates through enclosing blocks", func(t *testing.T) {
		sql := `SELECT a.id FROM accounts a
		WHERE EXISTS (
			SELECT 1 FROM orders o
			WHERE o.account_id = a.id
			  AND EXISTS (SELECT 1 FROM entries e WHERE e.order_id = o.id AND e.account_id = a.id)
		)`
		q, err := buildScopeParityLogical(t, sql, schema)
		require.NoError(t, err)
		require.Len(t, q.Subqueries, 1)
		mid := q.Subqueries[0]
		require.True(t, mid.Correlated)
		require.True(t, mid.HasResidualCorrelation, "grandparent reference escaping grandchild must mark residual correlation on middle block")
		require.Len(t, mid.Query.Subqueries, 1)
		grandchild := mid.Query.Subqueries[0]
		require.True(t, grandchild.Correlated)
		require.True(t, grandchild.OuterTableNames["a"], "grandchild scope must inherit grandparent alias")
		require.Len(t, grandchild.Correlations, 2)
	})

	t.Run("grandparent-only correlation without direct middle equality rejects instead of treating as uncorrelated", func(t *testing.T) {
		sql := `SELECT a.id FROM accounts a
		WHERE EXISTS (
			SELECT 1 FROM orders o
			WHERE o.status = 1
			  AND EXISTS (SELECT 1 FROM entries e WHERE e.account_id = a.id)
		)`
		_, err := buildScopeParityLogical(t, sql, schema)
		require.Error(t, err, "middle block whose nested EXISTS references grandparent must not be misclassified as uncorrelated")
	})

	t.Run("function, CASE, LIKE, and HAVING correlations are never misclassified as uncorrelated", func(t *testing.T) {
		for _, tc := range []struct {
			name, sql string
		}{
			{"func_call", "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o WHERE COALESCE(o.tenant_id, 0) = a.tenant_id)"},
			{"case_expr", "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o WHERE CASE WHEN a.flag = 1 THEN o.amount ELSE 0 END > 10)"},
			{"like_concat", "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM entries e WHERE e.label LIKE CONCAT(a.code, '%'))"},
			{"having_outer_ref", "SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o GROUP BY o.status HAVING COUNT(*) > a.min_cnt)"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := buildScopeParityLogical(t, tc.sql, schema)
				require.Error(t, err, "expression-correlated subquery must not silently parse as uncorrelated")
			})
		}
	})

	t.Run("counterexample shadowed inner alias does not escape to grandparent", func(t *testing.T) {
		sql := `SELECT a.id FROM accounts a
		WHERE EXISTS (
			SELECT 1 FROM orders o
			WHERE o.account_id = a.id
			  AND EXISTS (SELECT 1 FROM entries a WHERE a.order_id = o.id)
		)`
		q, err := buildScopeParityLogical(t, sql, schema)
		require.NoError(t, err)
		require.Len(t, q.Subqueries, 1)
		mid := q.Subqueries[0]
		require.True(t, mid.Correlated)
		require.False(t, mid.HasResidualCorrelation, "shadowed alias 'a' inside grandchild refers to entries, not grandparent accounts")
	})

	t.Run("counterexample genuinely uncorrelated EXISTS remains uncorrelated", func(t *testing.T) {
		sql := `SELECT a.id FROM accounts a WHERE EXISTS (SELECT 1 FROM orders o WHERE o.status = 1)`
		q, err := buildScopeParityLogical(t, sql, schema)
		require.NoError(t, err)
		require.Len(t, q.Subqueries, 1)
		require.False(t, q.Subqueries[0].Correlated)
	})
}

// MySQL 8.4 hash_join EXISTS eligibility, HashJoin version/switch gating, and IN/NOT IN guards.
func TestVersionSwitchesAndInSubqueryGuards(t *testing.T) {
	t.Run("MySQL 8.4 hash_join=on enables EXISTS hash semijoin without spurious session warning", func(t *testing.T) {
		b, _, d, _ := looseScanFixture(t, "", "d.age = 2", 50, true)
		info := b.TableInfos[tableKey("users")]
		info.Stats.MySQLVersion = util.ParseVersion("8.4.0")
		info.Stats.OptimizerSwitches = db.ParseOptimizerSwitch("semijoin=on,loosescan=on,firstmatch=on,duplicateweedout=on,materialization=on,hash_join=on")

		q := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.age = 2)")
		opts := RecommendationOptimizeOptions()
		plan, err := b.Optimize(context.Background(), q, d, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.NotContains(t, plan.Warnings, existsSessionWarning)
		require.True(t, b.allowsExistsStrategy(q, q.Subqueries[0], db.SemijoinFirstMatch|db.SemijoinBuffer))
	})

	t.Run("HashJoin disabled on MySQL 5.7 and when hash_join=off, enabled on 8.0.36", func(t *testing.T) {
		schema := map[string][]string{
			"alpha": {"id", "k"},
			"beta":  {"id", "k"},
		}
		makeBackend := func(version, switchStr string) (*InternalWhatIfBackend, *PhysicalDesign) {
			a := createTestTableInfo("alpha", 5000)
			b := createTestTableInfo("beta", 5000)
			v := util.ParseVersion(version)
			for _, ti := range []*db.TableInfo{a, b} {
				ti.Stats.MySQLVersion = v
				if switchStr != "" {
					ti.Stats.OptimizerSwitches = db.ParseOptimizerSwitchFor(switchStr, &v)
				} else {
					ti.Stats.OptimizerSwitches = db.DefaultOptimizerSwitchesFor(&v)
				}
			}
			infos := keyedTableInfos(map[string]*db.TableInfo{"alpha": a, "beta": b})
			return NewInternalWhatIfBackend(nil, infos), NewPhysicalDesign(infos)
		}

		for _, sql := range []string{
			"SELECT a.id FROM alpha a INNER JOIN beta b ON a.k = b.k",
			"SELECT a.id FROM alpha a LEFT JOIN beta b ON a.k = b.k",
		} {
			q, err := buildScopeParityLogical(t, sql, schema)
			require.NoError(t, err)

			b57, d57 := makeBackend("5.7.44", "")
			p57, err := b57.Optimize(context.Background(), q, d57, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, p57.Valid)
			require.Nil(t, findCorrelatedSubqueryTestPlanNode(p57.Root, PlanHashJoin), "MySQL 5.7 must not plan HASH_JOIN")
			require.NotEqual(t, "HASH_JOIN", p57.Root.Details["algorithm"])

			bOff, dOff := makeBackend("8.0.36", "hash_join=off")
			pOff, err := bOff.Optimize(context.Background(), q, dOff, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, pOff.Valid)
			require.Nil(t, findCorrelatedSubqueryTestPlanNode(pOff.Root, PlanHashJoin), "hash_join=off must not plan HASH_JOIN")
			require.NotEqual(t, "HASH_JOIN", pOff.Root.Details["algorithm"])

			b80, d80 := makeBackend("8.0.36", "hash_join=on,block_nested_loop=on")
			p80, err := b80.Optimize(context.Background(), q, d80, RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, p80.Valid)
			isHash := p80.Root.Operator == PlanHashJoin || p80.Root.Details["algorithm"] == "HASH_JOIN"
			require.True(t, isHash, "unindexed equi-join on MySQL 8.0.36 with hash_join=on should consider HASH_JOIN")
		}
	})

	t.Run("correlated NOT IN applies NULL semantics warning and confidence clamp", func(t *testing.T) {
		schema := map[string][]string{
			"parents":  {"id", "k"},
			"children": {"id", "parent_id", "k"},
		}
		pInfo := createTestTableInfo("parents", 500)
		cInfo := createTestTableInfo("children", 5000)
		cInfo.Meta.Columns = append(cInfo.Meta.Columns, &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", IsNullable: true})
		cInfo.Stats.Columns = append(cInfo.Stats.Columns, &db.ColumnStats{Name: "k", DistinctCount: 100, NullCount: 50})
		infos := keyedTableInfos(map[string]*db.TableInfo{"parents": pInfo, "children": cInfo})
		q, err := buildScopeParityLogical(t, "SELECT p.id FROM parents p WHERE p.k NOT IN (SELECT c.k FROM children c WHERE c.parent_id = p.id)", schema)
		require.NoError(t, err)
		b := NewInternalWhatIfBackend(nil, infos)
		plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(infos), RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.LessOrEqual(t, plan.Confidence, 0.55)
		foundNullWarn := false
		for _, w := range plan.Warnings {
			if len(w) > 0 && (w == "NOT IN subquery output is estimated to contain NULL; the model predicts that WHERE discards all UNKNOWN results" ||
				w == "NOT IN subquery output is nullable; result cardinality depends on whether the filtered subquery contains NULL") {
				foundNullWarn = true
			}
		}
		require.True(t, foundNullWarn, "correlated NOT IN over nullable column must emit NULL warning, got %v", plan.Warnings)
	})

	t.Run("IN LooseScan rejects HASH indexes and filtered inner blocks; materialized eq_ref rejects composite PK prefix", func(t *testing.T) {
		schema := map[string][]string{
			"users":  {"id", "region"},
			"orders": {"user_id", "status"},
		}
		uInfo := createTestTableInfo("users", 10000)
		oInfo := createTestTableInfo("orders", 100000)
		oInfo.Stats.Columns = append(oInfo.Stats.Columns, &db.ColumnStats{Name: "user_id", DistinctCount: 1000})
		infos := keyedTableInfos(map[string]*db.TableInfo{"users": uInfo, "orders": oInfo})
		b := NewInternalWhatIfBackend(nil, infos)
		opts := RecommendationOptimizeOptions()

		// Unordered HASH index on orders(user_id) must be rejected by buildLooseScanSubqueryPlan.
		qPlain, err := buildScopeParityLogical(t, "SELECT u.id FROM users u WHERE u.id IN (SELECT o.user_id FROM orders o)", schema)
		require.NoError(t, err)
		full := true
		hashMeta := &db.TableIndexInfo{
			Meta:  &db.TableIndexMeta{Table: "orders", Name: "idx_hash_user", Columns: []*db.IndexColMeta{{ColumnName: "user_id", ColumnNameL: "user_id"}}},
			Stats: &db.IndexStats{Name: "idx_hash_user", Cardinality: 1000},
		}
		hashMeta = hashMeta.WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"user_id": {FullWidth: &full, Collation: "A", IndexType: "HASH"},
		})
		hashIdx := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{hashMeta})[0]
		hashIdx.Exist = true
		hashDesign := NewPhysicalDesign(infos)
		hashDesign.Tables[tableKey("orders")].ExistingIndexes = []*db.VirtualIndex{hashIdx}
		outer := &PlanNode{Operator: PlanTableScan, OutputRows: 10000, CostRows: 10000, TotalCost: 1000}
		require.Nil(t, b.buildLooseScanSubqueryPlan(outer, qPlain.Subqueries[0], hashDesign, opts), "HASH index cannot drive LooseScan")

		// Filtered inner block must be rejected by buildLooseScanSubqueryPlan in WholeQueryCost.
		qFiltered, err := buildScopeParityLogical(t, "SELECT u.id FROM users u WHERE u.id IN (SELECT o.user_id FROM orders o WHERE o.status = 1)", schema)
		require.NoError(t, err)
		btreeMeta := &db.TableIndexInfo{
			Meta:  &db.TableIndexMeta{Table: "orders", Name: "idx_btree_user", Columns: []*db.IndexColMeta{{ColumnName: "user_id", ColumnNameL: "user_id"}}},
			Stats: &db.IndexStats{Name: "idx_btree_user", Cardinality: 1000},
		}
		btreeMeta = btreeMeta.WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
			"user_id": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
		})
		btreeIdx := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{btreeMeta})[0]
		btreeIdx.Exist = true
		btreeDesign := NewPhysicalDesign(infos)
		btreeDesign.Tables[tableKey("orders")].ExistingIndexes = []*db.VirtualIndex{btreeIdx}
		require.Nil(t, b.buildLooseScanSubqueryPlan(outer, qFiltered.Subqueries[0], btreeDesign, opts), "filtered IN block cannot use unfiltered table NDV LooseScan")

		// Composite PK (id, region) is NOT a single-column eq_ref on id alone.
		compPK := db.NewVirtualIndex("users", "PRIMARY", []string{"id", "region"}, &db.IndexStats{IsPrimary: true, IsUnique: true})
		compPK.Exist = true
		compDesign := NewPhysicalDesign(infos)
		compDesign.Tables[tableKey("users")].ExistingIndexes = []*db.VirtualIndex{compPK}
		inner := &PlanNode{Operator: PlanTableScan, OutputRows: 1000, CostRows: 1000, TotalCost: 500}
		require.Nil(t, b.buildMaterializedInLookupPlanWithOptions(qPlain, outer, inner, qPlain.Subqueries[0], compDesign, opts), "composite PK prefix cannot claim single-column eq_ref")
	})
}

// WholeQueryCost PlanSort superlinearity, row-width spill sensitivity, and classic mode compatibility.
func TestWholeQuerySortCostSuperlinearAndSpillAware(t *testing.T) {
	ctx := NewCostContext(nil)
	workOpts := RecommendationOptimizeOptions()
	classicOpts := DefaultGlobalOptimizeOptions()

	// Classic mode keeps linear EXPLAIN calibration.
	require.Equal(t, float64(10000), estimateSortCostForOptions(ctx, 10000, 128, classicOpts))

	// WholeQueryCost mode is strictly superlinear: cost(10*N) > 10 * cost(N).
	c1000 := estimateSortCostForOptions(ctx, 1000, 128, workOpts)
	c10000 := estimateSortCostForOptions(ctx, 10000, 128, workOpts)
	require.Greater(t, c10000, 10*c1000, "whole-query sort cost must scale superlinearly with N log N + merge spill")

	// Wider rows exceed sort_buffer_size earlier and pay external merge-sort spill I/O.
	narrowInMem := estimateSortCostForOptions(ctx, 2000, 64, workOpts)   // 128KB <= 256KB buffer
	wideSpilled := estimateSortCostForOptions(ctx, 2000, 1024, workOpts) // 2MB > 256KB buffer -> spills
	require.Greater(t, wideSpilled, narrowInMem, "wider rows exceeding sort_buffer_size must pay external merge spill cost")
}

// Buffer-pool-aware PK eq_ref parity across competing strategies.
func TestClusteredLookupRefReadCostParity(t *testing.T) {
	model := NewCostContext(nil).Cost
	inMem := createTestTableInfo("customers", 1000)
	inMem.Meta.DataLength = 10 * 16384
	inMem.Stats.BufferPoolSize = 128 * 1024 * 1024

	diskSpill := createTestTableInfo("customers", 1000000)
	diskSpill.Meta.DataLength = 1024 * 1024 * 1024 // 1 GiB >> 1 MiB buffer pool
	diskSpill.Stats.BufferPoolSize = 1024 * 1024

	pk := db.NewVirtualIndex("customers", "PRIMARY", []string{"id"}, &db.IndexStats{IsPrimary: true, IsUnique: true})
	pk.Exist = true
	table := &LogicalTable{ID: 0, Alias: "c", RealName: "customers", Relation: tableKey("customers")}
	reverse := []LogicalJoinPredicate{{
		Left:  ColumnRef{Table: "o", Column: "customer_id"},
		Right: ColumnRef{Table: "c", Column: "id"},
	}}
	design := &PhysicalDesign{Tables: map[relation.Key]*TablePhysicalDesign{
		tableKey("customers"): {ExistingIndexes: []*db.VirtualIndex{pk}},
	}}

	opts := RecommendationOptimizeOptions()
	inMemLookup := flattenedClusteredLookup(model, table, inMem, reverse, nil, design, opts)
	diskLookup := flattenedClusteredLookup(model, table, diskSpill, reverse, nil, design, opts)
	require.NotNil(t, inMemLookup)
	require.NotNil(t, diskLookup)
	require.InDelta(t, model.MemoryBlockReadCost, inMemLookup.StartupCost, 1e-9, "in-memory PK eq_ref must pay MemoryBlockReadCost")
	require.Greater(t, diskLookup.StartupCost, inMemLookup.StartupCost*3, "disk-spilling PK eq_ref must scale toward IOBlockReadCost")
}

// LEFT JOIN preserves driver ordering on NLJ, eliminates PlanSort, and enables LIMIT early stop.
func TestLeftJoinOrderPreservationAndCounterexample(t *testing.T) {
	schema := map[string][]string{
		"users":  {"id", "tenant_id", "created_at"},
		"orders": {"id", "user_id", "total"},
	}
	uInfo := createTestTableInfo("users", 50000)
	uInfo.Meta.Columns = []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
		{Name: "tenant_id", NameL: "tenant_id", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "created_at", NameL: "created_at", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
	}
	uInfo.Stats.Columns = []*db.ColumnStats{
		{Name: "id", DistinctCount: 50000},
		{Name: "tenant_id", DistinctCount: 10},
		{Name: "created_at", DistinctCount: 50000},
	}
	oInfo := createTestTableInfo("orders", 100000)
	oInfo.Meta.Columns = []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, PrimaryKey: true},
		{Name: "user_id", NameL: "user_id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt},
		{Name: "total", NameL: "total", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt},
	}
	oInfo.Stats.Columns = []*db.ColumnStats{
		{Name: "id", DistinctCount: 100000},
		{Name: "user_id", DistinctCount: 40000},
		{Name: "total", DistinctCount: 1000},
	}
	infos := keyedTableInfos(map[string]*db.TableInfo{"users": uInfo, "orders": oInfo})
	b := NewInternalWhatIfBackend(nil, infos)
	design := NewPhysicalDesign(infos)

	full := true
	uMeta := &db.TableIndexInfo{
		Meta: &db.TableIndexMeta{Table: "users", Name: "idx_tenant_created", Columns: []*db.IndexColMeta{
			{ColumnName: "tenant_id", ColumnNameL: "tenant_id"},
			{ColumnName: "created_at", ColumnNameL: "created_at"},
		}},
		Stats: &db.IndexStats{
			Name: "idx_tenant_created", Cardinality: 50000, PrefixCardinalities: []int64{10, 50000}, LeafPages: 250, TreeHeight: 3,
		},
	}
	uMeta = uMeta.WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"tenant_id":  {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
		"created_at": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
	})
	uIdx := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{uMeta})[0]
	uIdx.Exist = true
	oIdx := db.NewVirtualIndex("orders", "idx_user_id", []string{"user_id"}, &db.IndexStats{
		Cardinality: 40000, PrefixCardinalities: []int64{40000}, LeafPages: 500, TreeHeight: 3,
	})
	oIdx.Exist = true
	design.Tables[tableKey("users")].ExistingIndexes = []*db.VirtualIndex{uIdx}
	design.Tables[tableKey("orders")].ExistingIndexes = []*db.VirtualIndex{oIdx}

	t.Run("LEFT JOIN ordered by preserved table column eliminates PlanSort and early-stops LIMIT", func(t *testing.T) {
		sql := `SELECT u.id, o.total FROM users u LEFT JOIN orders o ON o.user_id = u.id
		WHERE u.tenant_id = 1 ORDER BY u.created_at LIMIT 10`
		q, err := buildScopeParityLogical(t, sql, schema)
		require.NoError(t, err)
		plan, err := b.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.Equal(t, PlanLimit, plan.Root.Operator)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort), "NLJ LEFT JOIN over ordered preserved index must eliminate PlanSort")
		leftJoin := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanLeftOuterJoin)
		require.NotNil(t, leftJoin)
		require.Equal(t, "NESTED_LOOP", leftJoin.Details["algorithm"])
	})

	t.Run("counterexample LEFT JOIN ordered by inner nullable table column keeps PlanSort", func(t *testing.T) {
		sql := `SELECT u.id, o.total FROM users u LEFT JOIN orders o ON o.user_id = u.id
		WHERE u.tenant_id = 1 ORDER BY o.total LIMIT 10`
		q, err := buildScopeParityLogical(t, sql, schema)
		require.NoError(t, err)
		plan, err := b.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort), "ORDER BY inner nullable table column cannot be satisfied by preserved driver order")
	})
}
