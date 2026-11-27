package cost

import (
	"context"
	"fmt"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func buildExistsQueryWithTables(t *testing.T, sql string, tableCols map[string][]string) *LogicalQuery {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	provider := newMockColumnProvider()
	for tbl, cols := range tableCols {
		provider.tables[tbl] = cols
	}
	tree, err := explain.NewVirtualTableBuilder().WithColumnProvider(provider).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, tree)
	require.NoError(t, err)
	return query
}

func TestDeduplicateIdempotentExistsGeneralization(t *testing.T) {
	multiSchema := map[string][]string{
		"orders":      {"id", "user_id", "status", "amount"},
		"order_items": {"id", "order_id", "sku_id", "qty"},
	}

	t.Run("deduplicates general SQL predicate and subquery forms", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sql  string
		}{
			{
				"NOT EXISTS idempotence",
				"SELECT o.id FROM users o WHERE NOT EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age = 2) AND NOT EXISTS (SELECT 1 FROM users i2 WHERE o.id = i2.city AND 2 = i2.age)",
			},
			{
				"uncorrelated EXISTS with positive zero-offset LIMIT",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users d1 WHERE d1.age = 2 LIMIT 1) AND EXISTS (SELECT 1 FROM users d2 WHERE d2.age = 2 LIMIT 5 OFFSET 0)",
			},
			{
				"IN list reordering and duplicate values",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age IN (1, 2)) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age IN (2, 1, 2))",
			},
			{
				"NOT IN list reordering",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age NOT IN (3, 4)) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age NOT IN (4, 3))",
			},
			{
				"BETWEEN predicate",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age BETWEEN 10 AND 20) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age BETWEEN 10 AND 20)",
			},
			{
				"LIKE and IS NOT NULL predicates",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.name LIKE 'a%' AND i1.status IS NOT NULL) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.status IS NOT NULL AND i2.name LIKE 'a%' AND o.id = i2.city)",
			},
			{
				"OR disjuncts reordered",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND (i1.age = 1 OR i1.age = 2)) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND (i2.age = 2 OR i2.age = 1))",
			},
			{
				"negative numeric literal and inequality",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age = -1 AND i1.status != 0) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND -1 = i2.age AND 0 != i2.status)",
			},
			{
				"column-to-column comparison flipped",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age < i1.id) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.id > i2.age)",
			},
			{
				"pure SELECT expression differences are ignored",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 + 1 FROM users i1 WHERE i1.city = o.id AND i1.age = 2) AND EXISTS (SELECT i2.id + 0 FROM users i2 WHERE i2.city = o.id AND i2.age = 2)",
			},
			{
				"distinct-relation multi-table INNER JOIN in reversed order",
				"SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o JOIN order_items i ON o.id = i.order_id WHERE o.user_id = u.id AND i.sku_id = 9) AND EXISTS (SELECT 1 FROM order_items i2 JOIN orders o2 ON i2.order_id = o2.id WHERE u.id = o2.user_id AND 9 = i2.sku_id)",
			},
			{
				"multi-table LEFT JOIN with renamed aliases",
				"SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o LEFT JOIN order_items i ON o.id = i.order_id WHERE o.user_id = u.id AND i.id IS NULL) AND EXISTS (SELECT 1 FROM orders o2 LEFT JOIN order_items i2 ON i2.order_id = o2.id WHERE o2.user_id = u.id AND i2.id IS NULL)",
			},
			{
				"grandparent correlation inside nested EXISTS",
				"SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o WHERE o.user_id = u.id AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND i.sku_id = u.age)) AND EXISTS (SELECT 1 FROM orders o2 WHERE o2.user_id = u.id AND EXISTS (SELECT 1 FROM order_items i2 WHERE i2.order_id = o2.id AND u.age = i2.sku_id))",
			},
			{
				"GROUP BY with reordered grouping columns",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id GROUP BY i1.city, i1.age) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id GROUP BY i2.age, i2.city)",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				q := buildExistsQueryWithTables(t, tc.sql, multiSchema)
				require.Len(t, q.Subqueries, 2)
				prepared, reason := prepareExistsLimits(q)
				require.Empty(t, reason)
				require.Len(t, prepared.Subqueries, 1, "semantically equivalent EXISTS conjuncts should deduplicate")
				require.Len(t, prepared.redundantExistsExprs, 1)
			})
		}
	})

	t.Run("does not deduplicate semantically distinct or unprovable forms", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sql  string
		}{
			{
				"EXISTS vs NOT EXISTS opposite polarity",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age = 2) AND NOT EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age = 2)",
			},
			{
				"LEFT JOIN with swapped table sides",
				"SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o LEFT JOIN order_items i ON o.id = i.order_id WHERE o.user_id = u.id) AND EXISTS (SELECT 1 FROM order_items i2 LEFT JOIN orders o2 ON o2.id = i2.order_id WHERE o2.user_id = u.id)",
			},
			{
				"LEFT JOIN predicate in ON vs WHERE",
				"SELECT u.id FROM users u WHERE EXISTS (SELECT 1 FROM orders o LEFT JOIN order_items i ON o.id = i.order_id AND i.sku_id = 9 WHERE o.user_id = u.id) AND EXISTS (SELECT 1 FROM orders o2 LEFT JOIN order_items i2 ON o2.id = i2.order_id WHERE o2.user_id = u.id AND i2.sku_id = 9)",
			},
			{
				"distinct outer self-join occurrences",
				"SELECT o1.id FROM users o1 JOIN users o2 ON o1.city = o2.city WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o1.id) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o2.id)",
			},
			{
				"volatile function in WHERE",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND RAND() > 0.5) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND RAND() > 0.5)",
			},
			{
				"volatile function in SELECT",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT RAND() FROM users i1 WHERE i1.city = o.id) AND EXISTS (SELECT RAND() FROM users i2 WHERE i2.city = o.id)",
			},
			{
				"GROUP BY vs ungrouped",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id GROUP BY i1.age) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id)",
			},
			{
				"IN vs NOT IN",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age IN (1, 2)) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age NOT IN (1, 2))",
			},
			{
				"BETWEEN with swapped bounds",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age BETWEEN 1 AND 10) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age BETWEEN 10 AND 1)",
			},
			{
				"integer literal vs string literal",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age = 10) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age = '10')",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				q := buildExistsQueryWithTables(t, tc.sql, multiSchema)
				require.Len(t, q.Subqueries, 2)
				prepared, reason := prepareExistsLimits(q)
				require.Empty(t, reason)
				require.Len(t, prepared.Subqueries, 2, "distinct or unprovable EXISTS predicates must not collapse")
				require.Empty(t, prepared.redundantExistsExprs)
			})
		}
	})

	t.Run("whole-query optimization matches single predicate after generalized dedup", func(t *testing.T) {
		b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		opts := RecommendationOptimizeOptions()
		for _, tc := range []struct {
			name      string
			singleSQL string
			doubleSQL string
		}{
			{
				"NOT EXISTS",
				"SELECT o.id FROM users o WHERE NOT EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age = 2)",
				"SELECT o.id FROM users o WHERE NOT EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age = 2) AND NOT EXISTS (SELECT 1 FROM users i2 WHERE o.id = i2.city AND 2 = i2.age)",
			},
			{
				"IN predicate",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age IN (1, 2))",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age IN (1, 2)) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age IN (2, 1))",
			},
			{
				"negative literal and SELECT expression",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 + 1 FROM users i1 WHERE i1.city = o.id AND i1.age = -1)",
				"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 + 1 FROM users i1 WHERE i1.city = o.id AND i1.age = -1) AND EXISTS (SELECT i2.id + 0 FROM users i2 WHERE o.id = i2.city AND -1 = i2.age)",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				singlePlan, err := b.Optimize(context.Background(), buildExistsLimitQuery(t, tc.singleSQL), design, opts)
				require.NoError(t, err)
				require.True(t, singlePlan.Valid)

				doublePlan, err := b.Optimize(context.Background(), buildExistsLimitQuery(t, tc.doubleSQL), design, opts)
				require.NoError(t, err)
				require.True(t, doublePlan.Valid)

				require.Equal(t, singlePlan.OutputRows, doublePlan.OutputRows)
				require.Equal(t, singlePlan.RowsExamined, doublePlan.RowsExamined)
				require.InDelta(t, singlePlan.TotalCost, doublePlan.TotalCost, 1e-6)
				require.Equal(t, singlePlan.Root.UsedIndexes, doublePlan.Root.UsedIndexes)
			})
		}
	})
}

func TestWholeQueryExistsConstantWhereFolding(t *testing.T) {
	b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	const outer = "SELECT p.id FROM users p WHERE "
	for _, tc := range []struct {
		clause string
		rows   int64 // -1 means UnsupportedScope
	}{
		{"EXISTS (SELECT 1 WHERE 1 = 0)", 0},
		{"EXISTS (SELECT 1 WHERE 1 = 1)", 1000},
		{"NOT EXISTS (SELECT 1 WHERE 1 = 0)", 1000},
		{"NOT EXISTS (SELECT 1 WHERE 1 = 1)", 0},
		{"EXISTS (SELECT 1 WHERE NOT TRUE)", 0},
		{"EXISTS (SELECT 1 WHERE NOT FALSE)", 1000},
		{"EXISTS (SELECT 1 WHERE NOT NULL)", 0},
		{"EXISTS (SELECT 1 WHERE -1)", 1000},
		{"EXISTS (SELECT 1 WHERE -0)", 0},
		{"EXISTS (SELECT 1 WHERE 18446744073709551615 > 0)", 1000},
		{"EXISTS (SELECT 1 WHERE 1.5 > 1)", 1000},
		{"EXISTS (SELECT 1 WHERE 1 = 1 AND 2 > 1)", 1000},
		{"EXISTS (SELECT 1 WHERE 1 = 0 OR 2 < 1)", 0},
		{"EXISTS (SELECT 1 WHERE NULL IS NULL)", 1000},
		{"EXISTS (SELECT 1 WHERE NULL IS NOT NULL)", 0},
		{"EXISTS (SELECT 1 WHERE 1 IS NOT NULL)", 1000},
		{"EXISTS (SELECT 1 WHERE NULL <=> NULL)", 1000},
		{"EXISTS (SELECT 1 WHERE 1 <=> NULL)", 0},
		{"EXISTS (SELECT 1 WHERE 1 = NULL)", 0},
		{"EXISTS (SELECT 1 WHERE (1 = 0) IS FALSE)", 1000},
		{"EXISTS (SELECT 1 WHERE (1 = 1) IS NOT TRUE)", 0},
		// Counterexamples: collation-dependent or non-constant expressions must fall back cleanly.
		{"EXISTS (SELECT 1 WHERE 'a' = 'A')", -1},
		{"EXISTS (SELECT 1 WHERE '0')", -1},
		{"EXISTS (SELECT 1 WHERE 1 = ?)", -1},
		{"EXISTS (SELECT 1 WHERE FALSE AND RAND() > 0.5)", -1},
	} {
		t.Run(tc.clause, func(t *testing.T) {
			q := buildExistsLimitQuery(t, outer+tc.clause)
			plan, err := b.Optimize(context.Background(), q, design, RecommendationOptimizeOptions())
			require.NoError(t, err)
			if tc.rows < 0 {
				require.True(t, plan.UnsupportedScope)
				require.False(t, plan.Valid)
				return
			}
			require.True(t, plan.Valid)
			require.Equal(t, tc.rows, plan.OutputRows)
			require.Equal(t, tc.rows, plan.RowsExamined)
		})
	}
}

func TestExistsProjectionNormalizationBoundaries(t *testing.T) {
	t.Run("GROUP BY alias retains underlying physical column", func(t *testing.T) {
		b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		info := b.TableInfos[tableKey("users")]
		idx, err := info.BuildVirtualIndex("users", []string{"city"}, false)
		require.NoError(t, err)

		q := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT LEFT(d.name, 3) AS name_prefix FROM users d WHERE d.city = p.id GROUP BY name_prefix)")
		prepared, reason := prepareExistsLimits(q)
		require.Empty(t, reason)
		innerTable := prepared.Subqueries[0].Query.Tables[0].Node
		require.True(t, innerTable.AllColumns.Contains("name"), "GROUP BY referencing SELECT alias must retain underlying column")
		require.False(t, coveringIndexColumns(innerTable, idx, info, true), "index on (city) cannot cover GROUP BY on name_prefix")
	})

	t.Run("GROUP BY with aggregate in SELECT does not strip aggregate argument columns", func(t *testing.T) {
		b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		info := b.TableInfos[tableKey("users")]
		idx, err := info.BuildVirtualIndex("users", []string{"city", "age"}, false)
		require.NoError(t, err)

		q := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT COUNT(d.name) FROM users d WHERE d.city = p.id GROUP BY d.age)")
		inner := q.Subqueries[0].Query
		require.False(t, canStripExistsProjection(inner, inner.Statement.(*parser.SelectStmt)))
		prepared, reason := prepareExistsLimits(q)
		require.Empty(t, reason)
		innerTable := prepared.Subqueries[0].Query.Tables[0].Node
		require.True(t, innerTable.AllColumns.Contains("name"), "aggregate argument column must not be stripped while aggregate remains in SelectStmt")
		require.False(t, coveringIndexColumns(innerTable, idx, info, true))
	})

	t.Run("unqualified column in nested subquery does not pollute outer single-table AllColumns", func(t *testing.T) {
		// Deliberately leave order_items out of the mock column provider so sku_id has no CachedTableRef.
		q := buildExistsQueryWithTables(t,
			"SELECT u.id FROM users u WHERE EXISTS (SELECT o.amount FROM orders o WHERE o.user_id = u.id AND EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND sku_id = 9001))",
			map[string][]string{
				"orders": {"id", "user_id", "amount"},
			},
		)
		prepared, reason := prepareExistsLimits(q)
		require.Empty(t, reason)
		ordersNode := prepared.Subqueries[0].Query.Tables[0].Node
		require.True(t, ordersNode.AllColumns.Contains("user_id"))
		require.True(t, ordersNode.AllColumns.Contains("id"))
		require.False(t, ordersNode.AllColumns.Contains("amount"), "ignored SELECT column should be stripped")
		require.False(t, ordersNode.AllColumns.Contains("sku_id"), "unqualified nested-subquery column must not pollute outer AllColumns")
	})

	t.Run("single-table block with empty Tables slice normalizes Table symmetrically", func(t *testing.T) {
		q := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT * FROM users d WHERE d.city = p.id)")
		inner := q.Subqueries[0].Query
		inner.Tables = nil
		require.NotNil(t, inner.Table)
		require.True(t, existsHasIgnorableProjectionColumns(inner, inner.Statement.(*parser.SelectStmt)))

		prepared, reason := prepareExistsLimits(q)
		require.Empty(t, reason)
		normInner := prepared.Subqueries[0].Query
		require.False(t, normInner.Table.HasWildcardProjection, "Table projection must actually be normalized when Tables is empty")
		require.True(t, normInner.Table.SelectFields.IsEmpty())
		require.True(t, normInner.Table.AllColumns.Contains("city"))
	})

	t.Run("covering index equivalence holds for normalized projection on cold table", func(t *testing.T) {
		b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		info := b.TableInfos[tableKey("users")]
		info.Meta.DataLength = 512 * 1024 * 1024
		info.Stats.BufferPoolSize = 32 * 1024 * 1024
		idx, err := info.BuildVirtualIndex("users", []string{"city", "age"}, false)
		require.NoError(t, err)
		idx.Statistics.LeafPages = 64
		design := NewPhysicalDesign(b.TableInfos)
		design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{idx}
		opts := RecommendationOptimizeOptions()

		for _, expr := range []string{"1", "1 + 1", "d.name", "*"} {
			sql := fmt.Sprintf("SELECT p.id FROM users p WHERE EXISTS (SELECT %s FROM users d WHERE d.city = p.id AND d.age = 2)", expr)
			plan, err := b.Optimize(context.Background(), buildExistsLimitQuery(t, sql), design, opts)
			require.NoError(t, err)
			require.True(t, plan.Valid)
			if expr == "1" {
				continue
			}
			basePlan, err := b.Optimize(context.Background(), buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.age = 2)"), design, opts)
			require.NoError(t, err)
			require.InDelta(t, basePlan.TotalCost, plan.TotalCost, 1e-6, "SELECT %s inside EXISTS should match SELECT 1", expr)
		}
	})

	t.Run("ordinal GROUP BY and ORDER BY conservatively disable EXISTS projection stripping", func(t *testing.T) {
		b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		info := b.TableInfos[tableKey("users")]
		idx, err := info.BuildVirtualIndex("users", []string{"city"}, false)
		require.NoError(t, err)

		for _, tc := range []struct {
			name string
			sql  string
		}{
			{
				name: "ordinal GROUP BY with HAVING",
				sql:  "SELECT p.id FROM users p WHERE EXISTS (SELECT d.name FROM users d WHERE d.city = p.id GROUP BY 1 HAVING d.name > 'a')",
			},
			{
				name: "ordinal GROUP BY without HAVING",
				sql:  "SELECT p.id FROM users p WHERE EXISTS (SELECT d.name FROM users d WHERE d.city = p.id GROUP BY 1)",
			},
			{
				name: "ordinal ORDER BY",
				sql:  "SELECT p.id FROM users p WHERE EXISTS (SELECT d.name FROM users d WHERE d.city = p.id ORDER BY 1)",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				q := buildExistsLimitQuery(t, tc.sql)
				inner := q.Subqueries[0].Query
				require.False(t, canStripExistsProjection(inner, inner.Statement.(*parser.SelectStmt)))

				prepared, reason := prepareExistsLimits(q)
				require.Empty(t, reason)
				innerTable := prepared.Subqueries[0].Query.Tables[0].Node
				require.True(t, innerTable.AllColumns.Contains("name"), "ordinal reference must retain projected physical column")
				require.False(t, coveringIndexColumns(innerTable, idx, info, true), "index on (city) must not falsely cover ordinal-referenced column name")
			})
		}

		// Counterexample: non-ordinal GROUP BY still strips unrelated SELECT columns.
		nonOrdinal := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT d.name FROM users d WHERE d.city = p.id GROUP BY d.age)")
		require.True(t, canStripExistsProjection(nonOrdinal.Subqueries[0].Query, nonOrdinal.Subqueries[0].Query.Statement.(*parser.SelectStmt)))
		preparedNonOrdinal, reason := prepareExistsLimits(nonOrdinal)
		require.Empty(t, reason)
		nonOrdinalTable := preparedNonOrdinal.Subqueries[0].Query.Tables[0].Node
		require.False(t, nonOrdinalTable.AllColumns.Contains("name"))
		require.True(t, nonOrdinalTable.AllColumns.Contains("age"))
	})
}
