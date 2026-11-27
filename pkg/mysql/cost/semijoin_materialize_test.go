package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
)

func makeMultiTableExistsTestInfos() map[string]*db.TableInfo {
	orders := makePhase3TypedTable("orders", 120000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int"},
			{Name: "tenant_id", NameL: "tenant_id", DataType: "int", ColumnType: "int"},
			{Name: "customer_id", NameL: "customer_id", DataType: "int", ColumnType: "int"},
			{Name: "status", NameL: "status", DataType: "varchar", ColumnType: "varchar(12)", CharacterOctetLength: 48},
			{Name: "amount", NameL: "amount", DataType: "decimal", ColumnType: "decimal(9,2)", NumericPrecision: 9},
			{Name: "created_at", NameL: "created_at", DataType: "datetime", ColumnType: "datetime"},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: 120000},
			{Name: "tenant_id", DistinctCount: 13},
			{Name: "customer_id", DistinctCount: 5000},
			{Name: "status", DistinctCount: 3},
			{Name: "amount", DistinctCount: 10000},
			{Name: "created_at", DistinctCount: 120000},
		},
	)
	// Strip PK on orders to match tables with no indexes at all (like demo orders).
	orders.Meta.Indexes = collections.NewMap[string, *db.TableIndexMeta]()
	orders.Indexes = nil
	orders.Stats.Indexes = nil
	orders.FirstColIndexes = map[string][]*db.TableIndexInfo{}
	orders.ColIndexes = map[string][]*db.TableIndexInfo{}
	orders.Stats.MaxHeapTableSize = 16 * 1024 * 1024

	orderItems := makePhase3TypedTable("order_items", 180000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int"},
			{Name: "order_id", NameL: "order_id", DataType: "int", ColumnType: "int"},
			{Name: "product_id", NameL: "product_id", DataType: "int", ColumnType: "int"},
			{Name: "unit_price", NameL: "unit_price", DataType: "decimal", ColumnType: "decimal(9,2)", NumericPrecision: 9},
			{Name: "coupon_code", NameL: "coupon_code", DataType: "varchar", ColumnType: "varchar(16)", IsNullable: true, CharacterOctetLength: 64},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: 180000},
			{Name: "order_id", DistinctCount: 108000},
			{Name: "product_id", DistinctCount: 2000},
			{Name: "unit_price", DistinctCount: 2000},
			{Name: "coupon_code", DistinctCount: 20, NullCount: 144000},
		},
	)
	orderItems.Stats.MaxHeapTableSize = 16 * 1024 * 1024

	products := makePhase3TypedTable("products", 2000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int"},
			{Name: "category", NameL: "category", DataType: "varchar", ColumnType: "varchar(16)", CharacterOctetLength: 64},
			{Name: "is_active", NameL: "is_active", DataType: "tinyint", ColumnType: "tinyint"},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: 2000},
			{Name: "category", DistinctCount: 8},
			{Name: "is_active", DistinctCount: 2},
		},
	)
	catMeta := &db.TableIndexMeta{
		Name: "idx_category", Table: "products",
		Columns: []*db.IndexColMeta{{
			IndexName: "idx_category", ColumnName: "category", ColumnNameL: "category",
			SeqInIndex: 1, Cardinality: 8,
		}},
	}
	catStats := &db.IndexStats{
		Name: "idx_category", Cardinality: 8, PrefixCardinalities: []int64{8},
		Columns:    []*db.IndexColumn{{Name: "category", NameL: "category", Position: 1}},
		IndexPages: 8, LeafPages: 7, TreeHeight: 2, KeyLength: 66,
	}
	full := true
	catIdx := (&db.TableIndexInfo{Meta: catMeta, Stats: catStats}).WithCatalogPartSnapshot(map[string]db.CatalogIndexPart{
		"category": {FullWidth: &full, Collation: "A", IndexType: "BTREE"},
	})
	products.Meta.Indexes.Set("idx_category", catIdx.Meta)
	products.Indexes = append(products.Indexes, catIdx)
	products.Stats.Indexes = append(products.Stats.Indexes, catIdx.Stats)
	products.FirstColIndexes["category"] = []*db.TableIndexInfo{catIdx}
	products.ColIndexes["category"] = []*db.TableIndexInfo{catIdx}
	products.Stats.MaxHeapTableSize = 16 * 1024 * 1024

	customers := makePhase3TypedTable("customers", 5000,
		[]*db.TableColumnMeta{
			{Name: "id", NameL: "id", DataType: "int", ColumnType: "int"},
			{Name: "region", NameL: "region", DataType: "varchar", ColumnType: "varchar(8)", CharacterOctetLength: 32},
		},
		[]*db.ColumnStats{
			{Name: "id", DistinctCount: 5000},
			{Name: "region", DistinctCount: 3},
		},
	)
	customers.Stats.MaxHeapTableSize = 16 * 1024 * 1024

	return map[string]*db.TableInfo{
		"orders":      orders,
		"order_items": orderItems,
		"products":    products,
		"customers":   customers,
	}
}

func findPlanNodeByStrategy(root *PlanNode, op PlanOperator, strategy string) *PlanNode {
	if root == nil {
		return nil
	}
	if root.Operator == op && (strategy == "" || root.Details["strategy"] == strategy) {
		return root
	}
	for _, child := range root.Children {
		if found := findPlanNodeByStrategy(child, op, strategy); found != nil {
			return found
		}
	}
	return nil
}

func planHasUnconditionedFirstMatch(root *PlanNode) bool {
	if root == nil {
		return false
	}
	if (root.Operator == PlanFirstMatch || root.Operator == PlanCorrelatedSubquery) &&
		root.Details["lookup_estimate_basis"] == "unconditioned_ref_fanout" {
		return true
	}
	for _, child := range root.Children {
		if planHasUnconditionedFirstMatch(child) {
			return true
		}
	}
	return false
}

func TestMultiTableExistsMaterializeLookup(t *testing.T) {
	t.Run("selects MATERIALIZE_LOOKUP for multi-table EXISTS on unindexed outer table without unconditioned FirstMatch", func(t *testing.T) {
		infos := makeMultiTableExistsTestInfos()
		sql := `SELECT o.id, o.customer_id, o.amount, o.created_at
FROM orders o
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
      AND oi.unit_price >= 200
  )
ORDER BY o.created_at DESC
LIMIT 25`

		q, keyed := buildPhase3LogicalQuery(t, sql, infos)
		b := NewInternalWhatIfBackend(nil, keyed)
		opts := RecommendationOptimizeOptions()

		baseDesign := NewPhysicalDesign(keyed)
		basePlan, err := b.Optimize(context.Background(), q, baseDesign, opts)
		require.NoError(t, err)
		require.True(t, basePlan.Valid)

		baseSemi := findPlanNodeByStrategy(basePlan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP")
		require.NotNil(t, baseSemi, "baseline should evaluate multi-table EXISTS via MATERIALIZE_LOOKUP, got: %s", basePlan.Root)
		baseMat := findPlanNodeByStrategy(baseSemi, PlanSubqueryMaterialize, "MATERIALIZE_DISTINCT")
		require.NotNil(t, baseMat, "MATERIALIZE_LOOKUP must wrap MATERIALIZE_DISTINCT child")
		require.Equal(t, "MEMORY", baseMat.Details["temp_storage"])
		require.False(t, planHasUnconditionedFirstMatch(basePlan.Root))

		candDesign := NewPhysicalDesign(keyed)
		addPhase3CandidateIndex(t, candDesign, keyed, "orders", []string{"tenant_id", "status", "created_at"})
		addPhase3CandidateIndex(t, candDesign, keyed, "order_items", []string{"product_id", "unit_price", "order_id"})

		candPlan, err := b.Optimize(context.Background(), q, candDesign, opts)
		require.NoError(t, err)
		require.True(t, candPlan.Valid)

		candSemi := findPlanNodeByStrategy(candPlan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP")
		require.NotNil(t, candSemi, "candidate should evaluate multi-table EXISTS via MATERIALIZE_LOOKUP, got: %s", candPlan.Root)
		require.False(t, planHasUnconditionedFirstMatch(candPlan.Root))
		require.Equal(t, basePlan.OutputRows, candPlan.OutputRows, "logical output rows must remain invariant")
		require.Nil(t, findPlanNodeByStrategy(candPlan.Root, PlanSort, ""), "outer composite index should preserve ORDER BY created_at DESC through MATERIALIZE_LOOKUP")
		require.Less(t, candPlan.TotalCost, basePlan.TotalCost)
		require.Less(t, candPlan.TotalCost, planLowerBoundCost(basePlan.Root), "candidate upper cost must beat baseline conservative lower bound")
	})

	t.Run("qualifying variant: multi-table outer JOIN, composite reversed correlation in INNER JOIN ON", func(t *testing.T) {
		infos := makeMultiTableExistsTestInfos()
		sql := `SELECT o.id, c.region
FROM orders o
INNER JOIN customers c ON c.id = o.customer_id
WHERE o.tenant_id = 1001
  AND c.region = 'East'
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id AND o.id = oi.order_id AND o.amount = oi.unit_price
    WHERE p.category = 'Books'
  )`
		q, keyed := buildPhase3LogicalQuery(t, sql, infos)
		b := NewInternalWhatIfBackend(nil, keyed)
		opts := RecommendationOptimizeOptions()

		plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), opts)
		require.NoError(t, err)
		require.True(t, plan.Valid)

		semi := findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP")
		require.NotNil(t, semi, "multi-table outer + composite INNER JOIN ON correlations should qualify for MATERIALIZE_LOOKUP, got: %s", plan.Root)
		mat := findPlanNodeByStrategy(semi, PlanSubqueryMaterialize, "MATERIALIZE_DISTINCT")
		require.NotNil(t, mat)
		// INT (4 bytes) + DECIMAL(9,2) (4 bytes) = 8 bytes.
		require.Equal(t, uint64(8), mat.Details["temp_key_bytes"])
	})

	t.Run("cost-based selection prefers FirstMatch over MATERIALIZE_LOOKUP for a 1-row outer input", func(t *testing.T) {
		infos := makeMultiTableExistsTestInfos()
		infos["orders"].Stats.TotalRows = 1
		infos["orders"].Meta.Rows = 1
		sql := `SELECT o.id
FROM orders o
WHERE EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
  )`
		q, keyed := buildPhase3LogicalQuery(t, sql, infos)
		b := NewInternalWhatIfBackend(nil, keyed)
		plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
		require.NoError(t, err)
		require.True(t, plan.Valid)
		require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"),
			"single outer row should avoid temporary-table materialization overhead, got: %s", plan.Root)
	})

	t.Run("counterexamples reject MATERIALIZE_LOOKUP when preconditions fail", func(t *testing.T) {
		baseSQL := `SELECT o.id
FROM orders o
WHERE o.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
  )`

		t.Run("materialization switch disabled", func(t *testing.T) {
			infos := makeMultiTableExistsTestInfos()
			v := util.ParseVersion("8.0.36")
			sw := db.ParseOptimizerSwitchFor(enabledExistsStrategies+",materialization=off", &v)
			for _, info := range infos {
				info.Stats.OptimizerSwitches = sw
			}
			q, keyed := buildPhase3LogicalQuery(t, baseSQL, infos)
			b := NewInternalWhatIfBackend(nil, keyed)
			plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"))
		})

		t.Run("MySQL 5.7 before EXISTS semijoin support", func(t *testing.T) {
			infos := makeMultiTableExistsTestInfos()
			v := util.ParseVersion("5.7.44")
			sw := db.ParseOptimizerSwitchFor(enabledExistsStrategies, &v)
			for _, info := range infos {
				info.Stats.MySQLVersion = v
				info.Stats.OptimizerSwitches = sw
			}
			q, keyed := buildPhase3LogicalQuery(t, baseSQL, infos)
			b := NewInternalWhatIfBackend(nil, keyed)
			plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"))
		})

		t.Run("NOT EXISTS antijoin polarity", func(t *testing.T) {
			infos := makeMultiTableExistsTestInfos()
			sql := `SELECT o.id
FROM orders o
WHERE o.tenant_id = 1001
  AND NOT EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
  )`
			q, keyed := buildPhase3LogicalQuery(t, sql, infos)
			b := NewInternalWhatIfBackend(nil, keyed)
			plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"))
		})

		t.Run("residual non-equality correlation", func(t *testing.T) {
			infos := makeMultiTableExistsTestInfos()
			sql := `SELECT o.id
FROM orders o
WHERE o.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND oi.unit_price > o.amount
      AND p.category = 'Electronics'
  )`
			q, keyed := buildPhase3LogicalQuery(t, sql, infos)
			b := NewInternalWhatIfBackend(nil, keyed)
			plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"))
		})

		t.Run("LEFT JOIN inside EXISTS inner block", func(t *testing.T) {
			infos := makeMultiTableExistsTestInfos()
			sql := `SELECT o.id
FROM orders o
WHERE o.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    LEFT JOIN products p ON p.id = oi.product_id AND p.category = 'Electronics'
    WHERE oi.order_id = o.id
  )`
			q, keyed := buildPhase3LogicalQuery(t, sql, infos)
			b := NewInternalWhatIfBackend(nil, keyed)
			plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"))
		})

		t.Run("nested subquery inside multi-table EXISTS", func(t *testing.T) {
			infos := makeMultiTableExistsTestInfos()
			sql := `SELECT o.id
FROM orders o
WHERE o.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND EXISTS (SELECT 1 FROM customers c WHERE c.id = o.customer_id)
  )`
			q, keyed := buildPhase3LogicalQuery(t, sql, infos)
			b := NewInternalWhatIfBackend(nil, keyed)
			plan, err := b.Optimize(context.Background(), q, NewPhysicalDesign(keyed), RecommendationOptimizeOptions())
			require.NoError(t, err)
			require.True(t, plan.Valid)
			require.Nil(t, findPlanNodeByStrategy(plan.Root, PlanSemiJoin, "MATERIALIZE_LOOKUP"))
		})
	})

	t.Run("cache fingerprint distinguishes max_heap_table_size for multi-table EXISTS materialization", func(t *testing.T) {
		infos := makeMultiTableExistsTestInfos()
		sql := `SELECT o.id
FROM orders o
WHERE o.tenant_id = 1001
  AND EXISTS (
    SELECT 1
    FROM order_items oi
    INNER JOIN products p ON p.id = oi.product_id
    WHERE oi.order_id = o.id
      AND p.category = 'Electronics'
  )`
		q, keyed := buildPhase3LogicalQuery(t, sql, infos)
		b := NewInternalWhatIfBackend(nil, keyed)
		design := NewPhysicalDesign(keyed)
		opts := RecommendationOptimizeOptions()

		keySmall := b.optimizationCacheKey(q, design, opts)
		for _, rk := range []relation.Key{
			{Database: "test", Table: "orders"},
			{Database: "test", Table: "order_items"},
			{Database: "test", Table: "products"},
			{Database: "test", Table: "customers"},
		} {
			keyed[rk].Stats.MaxHeapTableSize = 64 * 1024
		}
		keyTiny := b.optimizationCacheKey(q, design, opts)
		require.NotEqual(t, keySmall, keyTiny, "optimization cache key must reflect max_heap_table_size changes for multi-table EXISTS materialization")
	})
}
