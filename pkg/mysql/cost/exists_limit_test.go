package cost

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/stretchr/testify/require"
)

func buildExistsLimitQuery(t *testing.T, sql string) *LogicalQuery {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	tree, err := explain.NewVirtualTableBuilder().WithColumnProvider(newMockColumnProvider()).BuildVirtualTable(stmt)
	require.NoError(t, err)
	query, err := BuildLogicalQuery(stmt, tree)
	require.NoError(t, err)
	return query
}

func TestWholeQueryExistsRowLimit(t *testing.T) {
	b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	plan := func(t *testing.T, sql string) *QueryPlanEstimate {
		t.Helper()
		query := buildExistsLimitQuery(t, sql)
		estimate, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
		require.NoError(t, err)
		return estimate
	}
	const nested = "SELECT %s FROM users p WHERE EXISTS (SELECT 1 FROM users m WHERE m.city=p.id AND EXISTS (SELECT 1 FROM users x WHERE x.city=m.id AND x.age=2 %s) %s) ORDER BY p.id LIMIT 50"
	for _, tc := range []struct {
		name, selectList, leaf, middle string
		rows                           int64
	}{
		{"empty middle", "p.id", "", "LIMIT 0", 0},
		{"empty leaf", "p.id", "LIMIT 0", "", 0},
		{"scalar count over empty WHERE", "COUNT(*)", "LIMIT 0", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := fmt.Sprintf(nested, tc.selectList, tc.leaf, tc.middle)
			if tc.selectList == "COUNT(*)" {
				sql = strings.Replace(sql, " ORDER BY p.id", "", 1)
			}
			p := plan(t, sql)
			require.True(t, p.Valid)
			require.Equal(t, tc.rows, p.OutputRows)
			require.Zero(t, p.RowsExamined, "no base row can change EXISTS over LIMIT 0")
			require.Empty(t, p.Root.UsedIndexes)
		})
	}
	t.Run("empty membership follows its Boolean context", func(t *testing.T) {
		const empty = "EXISTS (SELECT 1 FROM users d WHERE d.city=p.id LIMIT 0)"
		plain := plan(t, "SELECT p.id FROM users p")
		negative := plan(t, "SELECT p.id FROM users p WHERE NOT "+empty)
		require.True(t, negative.Valid)
		require.Equal(t, plain.OutputRows, negative.OutputRows)
		require.Equal(t, plain.RowsExamined, negative.RowsExamined)
		disjunction := plan(t, "SELECT p.id FROM users p WHERE p.id=8 OR "+empty)
		require.False(t, disjunction.Valid)
		require.True(t, disjunction.UnsupportedScope)
	})
	t.Run("empty filter keeps enclosing operators and scalar projections", func(t *testing.T) {
		const empty = "EXISTS (SELECT 1 FROM users d WHERE d.city=p.id LIMIT 0)"
		grouped := plan(t, "SELECT p.city, COUNT(*) FROM users p WHERE "+empty+" GROUP BY p.city")
		require.True(t, grouped.Valid)
		require.Zero(t, grouped.OutputRows)
		scalar := plan(t, "SELECT (SELECT COUNT(*) FROM users p WHERE "+empty+") FROM users o LIMIT 3")
		require.True(t, scalar.Valid)
		require.EqualValues(t, 3, scalar.OutputRows)
		cte := plan(t, "WITH a AS (SELECT p.id FROM users p WHERE "+empty+") SELECT id FROM a WHERE id>0")
		require.True(t, cte.Valid)
		require.Zero(t, cte.OutputRows)
		limitedCTE := plan(t, "WITH a AS (SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city=p.id LIMIT 1 OFFSET 1)) SELECT id FROM a")
		require.True(t, limitedCTE.UnsupportedScope)
		require.False(t, limitedCTE.Valid)
	})
	t.Run("ungrouped aggregate is one witness even on empty input", func(t *testing.T) {
		const clause = "EXISTS (SELECT COUNT(*) FROM users m WHERE m.city=p.id AND EXISTS (SELECT 1 FROM users x WHERE x.city=m.id LIMIT 0))"
		all := plan(t, "SELECT p.id FROM users p")
		positive := plan(t, "SELECT p.id FROM users p WHERE "+clause)
		require.True(t, positive.Valid)
		require.Equal(t, all.OutputRows, positive.OutputRows)
		negative := plan(t, "SELECT p.id FROM users p WHERE NOT "+clause)
		require.True(t, negative.Valid)
		require.Zero(t, negative.OutputRows)
	})
	t.Run("window preserves the scalar aggregate row before membership", func(t *testing.T) {
		const nested = " FROM users m WHERE m.city=p.id AND EXISTS (SELECT 1 FROM users x WHERE x.city=m.id LIMIT 0)"
		outer := "SELECT p.id FROM users p"
		all := plan(t, outer)
		scalar := plan(t, outer+" WHERE EXISTS (SELECT COUNT(*), ROW_NUMBER() OVER ()"+nested+")")
		require.True(t, scalar.Valid)
		require.Equal(t, all.OutputRows, scalar.OutputRows)
		onlyWindow := plan(t, outer+" WHERE EXISTS (SELECT ROW_NUMBER() OVER ()"+nested+")")
		require.True(t, onlyWindow.Valid)
		require.Zero(t, onlyWindow.OutputRows)
		for _, having := range []string{" HAVING COUNT(*)=0", " HAVING COUNT(*)>0"} {
			filtered := plan(t, outer+" WHERE EXISTS (SELECT COUNT(*)"+nested+having+")")
			require.True(t, filtered.UnsupportedScope)
			require.False(t, filtered.Valid)
		}
	})
	t.Run("zero limit dominates deeper witness work", func(t *testing.T) {
		p := plan(t, fmt.Sprintf(nested, "p.id", "LIMIT 1 OFFSET 1", "LIMIT 0"))
		require.True(t, p.Valid)
		require.Zero(t, p.OutputRows)
		require.Zero(t, p.RowsExamined)
	})
	t.Run("offset counts witnesses for each parent", func(t *testing.T) {
		// With two witnesses for parent A and one for parent B, only A has
		// a witness after OFFSET 1. A shared LIMIT cannot test this fact.
		for _, limits := range [][2]string{{"LIMIT 1 OFFSET 1", ""}, {"", "LIMIT 1 OFFSET 1"}, {"LIMIT ?", ""}, {"", "LIMIT 1 OFFSET ?"}} {
			p := plan(t, fmt.Sprintf(nested, "p.id", limits[0], limits[1]))
			require.False(t, p.Valid)
			require.True(t, p.UnsupportedScope)
			require.Contains(t, p.Unsupported[0], "binding")
		}
	})
	t.Run("positive limit preserves the first row per parent", func(t *testing.T) {
		const base = "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city=p.id AND d.age=2 %s)"
		plain := plan(t, fmt.Sprintf(base, ""))
		require.True(t, plain.Valid)
		for _, l := range []string{"LIMIT 1", "LIMIT 7 OFFSET 0", "LIMIT 18446744073709551615"} {
			limited := plan(t, fmt.Sprintf(base, l))
			require.True(t, limited.Valid)
			require.Equal(t, plain.OutputRows, limited.OutputRows)
			require.Equal(t, plain.TotalCost, limited.TotalCost)
			require.Equal(t, plain.RowsExamined, limited.RowsExamined)
			require.Equal(t, plain.Root.UsedIndexes, limited.Root.UsedIndexes)
		}
	})
	t.Run("uncorrelated positive limit applies to one shared input", func(t *testing.T) {
		p := plan(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.age=2 LIMIT 1)")
		require.True(t, p.Valid)
		require.Len(t, p.Root.Children, 2)
		child := p.Root.Children[1]
		require.Equal(t, PlanLimit, child.Operator)
		require.EqualValues(t, 1, child.OutputRows)
	})
}

func TestWholeQueryExistsLimitCacheIsolation(t *testing.T) {
	prototype, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	shared, err := NewSharedOptimizationCache(nil)
	require.NoError(t, err)
	options := RecommendationOptimizeOptions()
	plan := func(t *testing.T, b *InternalWhatIfBackend, q *LogicalQuery) *QueryPlanEstimate {
		t.Helper()
		p, err := b.Optimize(context.Background(), q, design, options)
		require.NoError(t, err)
		require.True(t, p.Valid)
		return p
	}
	for _, originalText := range []bool{true, false} {
		var original, lifted []*LogicalQuery
		for _, value := range []int{1, 2} {
			text := fmt.Sprintf("SELECT 1 FROM users d WHERE d.city=p.id AND d.age=%d LIMIT 1", value)
			q := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS ("+text+")")
			child := q.Subqueries[0].Query
			if !originalText {
				text = ""
			}
			child.Statement.SetText(text)
			prepared, reason := prepareExistsLimits(q)
			require.Empty(t, reason)
			full := prepared.Subqueries[0].Query
			require.Equal(t, text, full.Statement.Text())
			require.NotNil(t, logicalQueryLimit(child.Statement))
			require.Nil(t, logicalQueryLimit(full.Statement))
			before, after := prototype.optimizationCacheKey(child, design, options), prototype.optimizationCacheKey(full, design, options)
			if originalText {
				require.NotEmpty(t, before)
				require.NotEqual(t, before, after)
			} else {
				require.Empty(t, before)
				require.Empty(t, after)
			}
			original = append(original, child)
			lifted = append(lifted, full)
		}
		for _, q := range []*LogicalQuery{original[0], lifted[1], lifted[0], original[1], lifted[1], original[0]} {
			got := plan(t, NewInternalWhatIfBackendWithCache(nil, prototype.TableInfos, shared), q)
			want := plan(t, NewInternalWhatIfBackend(nil, prototype.TableInfos), q)
			require.Equal(t, want.OutputRows, got.OutputRows)
			require.Equal(t, want.RowsExamined, got.RowsExamined)
			require.Equal(t, want.TotalCost, got.TotalCost)
			if logicalQueryLimit(q.Statement) != nil {
				require.EqualValues(t, 1, got.OutputRows)
			} else {
				require.Greater(t, got.OutputRows, int64(1))
			}
		}
	}
}

func TestWholeQueryExistsProvenInputRows(t *testing.T) {
	b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
	const outer = "SELECT p.id FROM users p WHERE "
	for _, tc := range []struct {
		clause string
		rows   int64 // -1 denotes an unevaluable membership predicate.
	}{
		{"EXISTS (SELECT COUNT(*) FROM users d LIMIT 1 OFFSET 1)", 0},
		{"NOT EXISTS (SELECT SUM(d.age) FROM users d WHERE d.city=p.id LIMIT 3 OFFSET 2)", 1000},
		{"NOT EXISTS (SELECT 1 LIMIT 1)", 0},
		{"EXISTS (SELECT 5, 6 LIMIT 1)", 1000},
		{"EXISTS (SELECT 1 LIMIT 9 OFFSET 18446744073709551615)", 0},
		{"EXISTS (SELECT 1 FROM users d LIMIT ?)", -1},
		{"NOT EXISTS (SELECT COUNT(*) FROM users d LIMIT 1 OFFSET ?)", -1},
		{"EXISTS (SELECT 1 LIMIT 0 OFFSET ?)", 0},
		{"EXISTS (SELECT 1 WHERE FALSE LIMIT 1)", 0},
		{"EXISTS (SELECT 1 WHERE RAND()>0.5 LIMIT 1)", -1},
		{"EXISTS (SELECT 1 WHERE RAND()>0.5 LIMIT 1 OFFSET 1)", 0},
		{"NOT EXISTS (SELECT COUNT(*) FROM users d HAVING COUNT(*)=0 LIMIT 1)", -1},
		{"NOT EXISTS (SELECT 1 UNION ALL SELECT 2 LIMIT 1 OFFSET 1)", -1},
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
			require.Equal(t, tc.rows, plan.RowsExamined, "a proven truth value does not read an inner table")
		})
	}
}

func TestDeduplicateIdempotentExistsSemantics(t *testing.T) {
	t.Run("reversed inequalities are distinct predicates and not deduplicated", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			p1   string
			p2   string
		}{
			{"lt vs flipped gt", "i1.age < 10", "10 < i2.age"},
			{"le vs flipped ge", "i1.age <= 10", "10 <= i2.age"},
			{"gt vs flipped lt", "i1.age > 10", "10 > i2.age"},
			{"ge vs flipped le", "i1.age >= 10", "10 >= i2.age"},
			{"contradiction vs single bound", "i1.age < 10 AND 10 < i1.age", "i2.age < 10"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sql := fmt.Sprintf(
					"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND %s) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND %s)",
					tc.p1, tc.p2,
				)
				query := buildExistsLimitQuery(t, sql)
				prepared, reason := prepareExistsLimits(query)
				require.Empty(t, reason)
				require.Len(t, prepared.Subqueries, 2, "distinct inequalities must not be collapsed")
				require.Empty(t, prepared.redundantExistsExprs)
			})
		}
	})

	t.Run("semantically equivalent flipped comparisons deduplicate", func(t *testing.T) {
		b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		for _, tc := range []struct {
			name string
			p1   string
			p2   string
		}{
			{"lt and reversed gt", "i1.age < 10", "10 > i2.age"},
			{"le and reversed ge", "i1.age <= 10", "10 >= i2.age"},
			{"eq and reversed eq", "i1.age = 2", "2 = i2.age"},
			{"parenthesized reversed lt", "(i1.age) < (10)", "(10) > (i2.age)"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				singleSQL := fmt.Sprintf(
					"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND %s)",
					tc.p1,
				)
				doubleSQL := fmt.Sprintf(
					"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND %s) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND %s)",
					tc.p1, tc.p2,
				)
				query := buildExistsLimitQuery(t, doubleSQL)
				prepared, reason := prepareExistsLimits(query)
				require.Empty(t, reason)
				require.Len(t, prepared.Subqueries, 1, "equivalent flipped predicates should deduplicate")
				require.Len(t, prepared.redundantExistsExprs, 1)

				singlePlan, err := b.Optimize(context.Background(), buildExistsLimitQuery(t, singleSQL), design, RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.True(t, singlePlan.Valid)
				doublePlan, err := b.Optimize(context.Background(), buildExistsLimitQuery(t, doubleSQL), design, RecommendationOptimizeOptions())
				require.NoError(t, err)
				require.True(t, doublePlan.Valid)
				require.Equal(t, singlePlan.OutputRows, doublePlan.OutputRows)
			})
		}
	})

	t.Run("cte parent without base tables does not panic", func(t *testing.T) {
		b, _, design, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		for _, tc := range []struct {
			name string
			sql  string
		}{
			{
				"distinct exists over cte",
				"WITH cte AS (SELECT id FROM users) SELECT * FROM cte WHERE EXISTS (SELECT 1 FROM users o WHERE o.city = cte.id) AND EXISTS (SELECT 1 FROM users e WHERE e.age = cte.id)",
			},
			{
				"duplicate exists over cte safely skips dedup",
				"WITH cte AS (SELECT id FROM users) SELECT * FROM cte WHERE EXISTS (SELECT 1 FROM users o1 WHERE o1.city = cte.id) AND EXISTS (SELECT 1 FROM users o2 WHERE o2.city = cte.id)",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				query := buildExistsLimitQuery(t, tc.sql)
				require.Empty(t, query.Tables)
				require.Len(t, query.Subqueries, 2)
				require.NotPanics(t, func() {
					prepared, reason := prepareExistsLimits(query)
					require.Empty(t, reason)
					require.Len(t, prepared.Subqueries, 2)
					require.Empty(t, prepared.redundantExistsExprs)
				})
				require.NotPanics(t, func() {
					_, err := b.Optimize(context.Background(), query, design, RecommendationOptimizeOptions())
					require.NoError(t, err)
				})
			})
		}
	})

	t.Run("delimiter characters in string literals do not collide", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			p1        string
			p2        string
			dedupWant int
		}{
			{
				"comma mimicking two eq tags",
				"i1.city = 'a,eq:name:string:b'",
				"i2.city = 'a' AND i2.name = 'b'",
				2,
			},
			{
				"pipe and semicolon in literal",
				"i1.city = 'a|b;c'",
				"i2.city = 'a' AND i2.name = 'b;c'",
				2,
			},
			{
				"identical literal containing delimiters deduplicates",
				"i1.city = 'a,eq:name:string:b|c;d'",
				"i2.city = 'a,eq:name:string:b|c;d'",
				1,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sql := fmt.Sprintf(
					"SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.age = o.id AND %s) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.age = o.id AND %s)",
					tc.p1, tc.p2,
				)
				query := buildExistsLimitQuery(t, sql)
				prepared, reason := prepareExistsLimits(query)
				require.Empty(t, reason)
				require.Len(t, prepared.Subqueries, tc.dedupWant)
			})
		}
	})

	t.Run("column ownership and unsupported operands fall back without dedup", func(t *testing.T) {
		t.Run("outer column predicate does not collide with inner column predicate", func(t *testing.T) {
			sql := "SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND o.age < 10) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age < 10)"
			query := buildExistsLimitQuery(t, sql)
			prepared, reason := prepareExistsLimits(query)
			require.Empty(t, reason)
			require.Len(t, prepared.Subqueries, 2)
			require.Empty(t, prepared.redundantExistsExprs)
		})

		t.Run("canonicalExprKey enforces table ownership and comparison direction", func(t *testing.T) {
			query := buildExistsLimitQuery(t, "SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age < 10)")
			inner := query.Subqueries[0].Query
			ctx, _, _, ok := buildExistsDedupContext(inner, inner.Statement.(*parser.SelectStmt), nil)
			require.True(t, ok)

			// Unknown table qualifier without matching ancestor must be rejected.
			outerStmt := testParseSQLToNode(t, "SELECT 1 FROM users o WHERE o.age < 10").(*parser.SelectStmt)
			require.Empty(t, canonicalExprKey(outerStmt.Where, ctx))

			// Unqualified column without CachedTableRef cannot prove ownership.
			unboundStmt := testParseSQLToNode(t, "SELECT 1 FROM users WHERE age < 10").(*parser.SelectStmt)
			require.Empty(t, canonicalExprKey(unboundStmt.Where, ctx))

			// Reversed inequality must produce a distinct tag from direct inequality,
			// and match the semantically equivalent flipped operator.
			ltStmt := testParseSQLToNode(t, "SELECT 1 FROM users i1 WHERE i1.age < 10").(*parser.SelectStmt)
			flippedGtStmt := testParseSQLToNode(t, "SELECT 1 FROM users i1 WHERE 10 < i1.age").(*parser.SelectStmt)
			equivLtStmt := testParseSQLToNode(t, "SELECT 1 FROM users i1 WHERE 10 > i1.age").(*parser.SelectStmt)
			ltTag := canonicalExprKey(ltStmt.Where, ctx)
			gtTag := canonicalExprKey(flippedGtStmt.Where, ctx)
			equivLtTag := canonicalExprKey(equivLtStmt.Where, ctx)
			require.NotEmpty(t, ltTag)
			require.NotEmpty(t, gtTag)
			require.NotEqual(t, ltTag, gtTag)
			require.Equal(t, ltTag, equivLtTag)
		})

		t.Run("parameter markers do not deduplicate", func(t *testing.T) {
			sql := "SELECT o.id FROM users o WHERE EXISTS (SELECT 1 FROM users i1 WHERE i1.city = o.id AND i1.age < ?) AND EXISTS (SELECT 1 FROM users i2 WHERE i2.city = o.id AND i2.age < ?)"
			query := buildExistsLimitQuery(t, sql)
			prepared, reason := prepareExistsLimits(query)
			require.Empty(t, reason)
			require.Len(t, prepared.Subqueries, 2)
			require.Empty(t, prepared.redundantExistsExprs)
		})
	})
}

func TestExistsModifierNormalizationCoveringAndRedundantPropagation(t *testing.T) {
	t.Run("SELECT DISTINCT inside EXISTS clears VirtualTable.Distinct and retains index ref lookup", func(t *testing.T) {
		b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		// Remove LooseScan's detail_key so the correlated ref lookup path is isolated,
		// and add an index on (city) for the inner lookup.
		info := b.TableInfos[tableKey("users")]
		cityIdx, err := info.BuildVirtualIndex("users", []string{"city"}, false)
		require.NoError(t, err)
		refDesign := NewPhysicalDesign(b.TableInfos)
		refDesign.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{cityIdx}
		opts := RecommendationOptimizeOptions()

		plainQ := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id)")
		distinctQ := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT DISTINCT d.id FROM users d WHERE d.city = p.id)")

		prepared, reason := prepareExistsLimits(distinctQ)
		require.Empty(t, reason)
		inner := prepared.Subqueries[0].Query
		require.False(t, inner.Table.Distinct, "VirtualTable.Distinct must be cleared inside EXISTS")
		require.False(t, inner.Root.Distinct, "Root.Distinct must be cleared inside EXISTS")

		plainPlan, err := b.Optimize(context.Background(), plainQ, refDesign, opts)
		require.NoError(t, err)
		distinctPlan, err := b.Optimize(context.Background(), distinctQ, refDesign, opts)
		require.NoError(t, err)
		require.True(t, plainPlan.Valid && distinctPlan.Valid)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(distinctPlan.Root, PlanDistinct), "EXISTS (SELECT DISTINCT ...) must not insert PlanDistinct")
		require.Equal(t, plainPlan.OutputRows, distinctPlan.OutputRows)
		require.InDelta(t, plainPlan.TotalCost, distinctPlan.TotalCost, 1e-6)
		require.Equal(t, plainPlan.RowsExamined, distinctPlan.RowsExamined)

		// Multi-table JOIN inside EXISTS (inner.Table == nil) must also clear Root.Distinct and OrderFields.
		joinDistinctQ := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT DISTINCT d1.id FROM users d1 JOIN users d2 ON d2.id = d1.city WHERE d1.city = p.id ORDER BY d1.age)")
		require.Nil(t, joinDistinctQ.Subqueries[0].Query.Table)
		preparedJoin, reason := prepareExistsLimits(joinDistinctQ)
		require.Empty(t, reason)
		require.False(t, preparedJoin.Subqueries[0].Query.Root.Distinct)
		require.False(t, preparedJoin.Subqueries[0].Query.Root.HasOrderBy())
	})

	t.Run("ignored SELECT and ORDER BY columns inside EXISTS do not break covering index detection", func(t *testing.T) {
		b, _, _, _ := looseScanFixture(t, "", "d.age=2", 50, true)
		info := b.TableInfos[tableKey("users")]
		// Make the table cold so clustered-table fetches are visibly more expensive than covering index reads.
		info.Meta.DataLength = 512 * 1024 * 1024
		info.Stats.BufferPoolSize = 32 * 1024 * 1024
		idx, err := info.BuildVirtualIndex("users", []string{"city", "age"}, false)
		require.NoError(t, err)
		idx.Statistics.LeafPages = 64 // 1 MiB fits in buffer pool
		design := NewPhysicalDesign(b.TableInfos)
		design.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{idx}
		opts := RecommendationOptimizeOptions()

		selectOne := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.age = 2)")
		selectIgnored := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT d.name FROM users d WHERE d.city = p.id AND d.age = 2 ORDER BY d.status)")
		selectStar := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT * FROM users d WHERE d.city = p.id AND d.age = 2)")
		// Counterexample: d.name referenced in WHERE is actually required and cannot be covered by (city, age).
		whereUsesName := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.age = 2 AND d.name = 'alice')")

		prepIgnored, reason := prepareExistsLimits(selectIgnored)
		require.Empty(t, reason)
		require.True(t, coveringIndexColumns(prepIgnored.Subqueries[0].Query.Table, idx, info, true), "ignored SELECT/ORDER BY columns must not disqualify covering index")
		prepStar, reason := prepareExistsLimits(selectStar)
		require.Empty(t, reason)
		require.True(t, coveringIndexColumns(prepStar.Subqueries[0].Query.Table, idx, info, true), "SELECT * inside EXISTS must not disqualify covering index")
		prepWhere, reason := prepareExistsLimits(whereUsesName)
		require.Empty(t, reason)
		require.False(t, coveringIndexColumns(prepWhere.Subqueries[0].Query.Table, idx, info, true), "column referenced in WHERE must remain required")

		onePlan, err := b.Optimize(context.Background(), selectOne, design, opts)
		require.NoError(t, err)
		ignoredPlan, err := b.Optimize(context.Background(), selectIgnored, design, opts)
		require.NoError(t, err)
		starPlan, err := b.Optimize(context.Background(), selectStar, design, opts)
		require.NoError(t, err)
		require.InDelta(t, onePlan.TotalCost, ignoredPlan.TotalCost, 1e-6)
		require.InDelta(t, onePlan.TotalCost, starPlan.TotalCost, 1e-6)
	})

	t.Run("redundantExistsExprs propagates through LooseScan, observedMaterializeLookup, and existence_lookup", func(t *testing.T) {
		// 1. LooseScan with idempotent duplicate EXISTS in parent WHERE.
		b, singleQ, design, _ := looseScanFixture(t, "", "d.age = 2", 200, false)
		dupSQL := "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id AND d.age = 2) AND EXISTS (SELECT 1 FROM users d2 WHERE d2.city = p.id AND d2.age = 2)"
		dupQ := buildExistsLimitQuery(t, dupSQL)
		prepDup, reason := prepareExistsLimits(dupQ)
		require.Empty(t, reason)
		require.Len(t, prepDup.Subqueries, 1)
		require.Len(t, prepDup.redundantExistsExprs, 1)
		opts := RecommendationOptimizeOptions()
		singleLoose := b.buildCorrelatedLooseScanSubqueryPlan(singleQ, &PlanNode{OutputRows: 250}, singleQ.Subqueries[0], design, opts)
		dupLoose := b.buildCorrelatedLooseScanSubqueryPlan(prepDup, &PlanNode{OutputRows: 250}, prepDup.Subqueries[0], design, opts)
		require.NotNil(t, singleLoose)
		require.NotNil(t, dupLoose, "idempotent duplicate EXISTS must not disqualify correlated LooseScan")
		require.InDelta(t, singleLoose.TotalCost, dupLoose.TotalCost, 1e-6)

		// 2. existence_lookup exactLeafHit with idempotent duplicate EXISTS in parent WHERE.
		info := b.TableInfos[tableKey("users")]
		info.Stats.Columns = []*db.ColumnStats{
			{Name: "id", DistinctCount: 2},
			{Name: "city", DistinctCount: 1},
		}
		info.Stats.InitColumnsMap()
		info.Stats.Histograms = map[string]*db.Histogram{
			"id": {
				ColumnName: "id", HistogramType: "singleton", DataType: "int", SamplingRate: 1,
				Buckets: []db.HistogramBucket{
					{LowerBound: int64(1), UpperBound: int64(1), Frequency: 0.5, DistinctCount: 1},
					{LowerBound: int64(2), UpperBound: int64(2), Frequency: 1.0, DistinctCount: 1},
				},
			},
			"city": {
				ColumnName: "city", HistogramType: "singleton", DataType: "int", SamplingRate: 1,
				Buckets: []db.HistogramBucket{
					{LowerBound: int64(1), UpperBound: int64(1), Frequency: 1.0, DistinctCount: 1},
				},
			},
		}
		cityIdx, err := info.BuildVirtualIndex("users", []string{"city"}, false)
		require.NoError(t, err)
		refDesign := NewPhysicalDesign(b.TableInfos)
		refDesign.Tables[tableKey("users")].AddedIndexes = []*db.VirtualIndex{cityIdx}
		singlePure := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id)")
		dupPure := buildExistsLimitQuery(t, "SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users d WHERE d.city = p.id) AND EXISTS (SELECT 1 FROM users d2 WHERE d2.city = p.id)")
		prepDupPure, reason := prepareExistsLimits(dupPure)
		require.Empty(t, reason)
		require.Len(t, prepDupPure.redundantExistsExprs, 1)
		popSingle := b.parameterizedExistenceLookupWithNested(singlePure.Subqueries[0], singlePure.Tables[0], singlePure.Subqueries[0].Query.Tables[0], nil, nil, true, refDesign, opts, nil)
		popDup := b.parameterizedExistenceLookupWithNested(prepDupPure.Subqueries[0], prepDupPure.Tables[0], prepDupPure.Subqueries[0].Query.Tables[0], nil, prepDupPure.redundantExistsExprs, true, refDesign, opts, nil)
		require.NotNil(t, popSingle)
		require.NotNil(t, popDup)
		require.True(t, popSingle.exactLeafHit)
		require.True(t, popDup.exactLeafHit, "idempotent duplicate EXISTS in parent must preserve exactLeafHit")
		require.InDelta(t, popSingle.coverage, popDup.coverage, 1e-9)
		require.InDelta(t, popSingle.mean, popDup.mean, 1e-9)

		// 3. observedMaterializeLookup with idempotent duplicate leaf EXISTS.
		tables, parse, profile := newNestedProbeFixture(t)
		infos := keyedTableInfos(tables)
		profile.Build = &MaterializeBuildCounts{EligibleRows: 10, MatchingRows: 4, JoinedRows: 7, DistinctKeys: 3}
		ctx := &db.DBContext{Context: WithOrderedProbeProfile(context.Background(), profile)}
		mb := NewInternalWhatIfBackend(ctx, infos)
		dupNestedSQL := strings.Replace(nestedProbeEvidenceSQL,
			"(SELECT 1 FROM order_items i WHERE o.id=i.order_id AND 9001=i.sku_id)",
			"(SELECT 1 FROM order_items i WHERE o.id=i.order_id AND 9001=i.sku_id) AND EXISTS (SELECT 1 FROM order_items i2 WHERE o.id=i2.order_id AND 9001=i2.sku_id)", 1)
		qDup, optsDup := parse(dupNestedSQL)
		qDupPrep, reason := prepareExistsLimits(qDup)
		require.Empty(t, reason)
		require.Len(t, qDupPrep.Subqueries[0].Query.redundantExistsExprs, 1)
		matDesign := NewPhysicalDesign(infos)
		_, paths, err := mb.optimizeSingleTable(context.Background(), qDupPrep, matDesign, optsDup)
		require.NoError(t, err)
		driver, ok := mb.orderedExistenceDriver(qDupPrep, matDesign, optsDup)
		require.True(t, ok)
		obs := mb.observedNestedPopulation(qDupPrep, optsDup)
		require.NotNil(t, obs, "observedNestedPopulation must tolerate redundantExistsExprs")
		matPlan, err := mb.observedMaterializeLookup(context.Background(), qDupPrep, driver, paths, obs, 2, 0)
		require.NoError(t, err)
		require.NotNil(t, matPlan, "observedMaterializeLookup must tolerate redundantExistsExprs")
		require.Equal(t, "MATERIALIZE_LOOKUP", matPlan.Children[0].Details["strategy"])
		_ = relation.Key{}
	})
}

func TestStableExistsInputAndConstantExistsRedundant(t *testing.T) {
	// Uncorrelated EXISTS with IN / LIKE / IS TRUE / CASE is stable.
	for _, tc := range []struct {
		name string
		sql  string
		want bool
	}{
		{"literal IN", "SELECT 1 FROM users t WHERE t.city IN ('A', 'B')", true},
		{"LIKE", "SELECT 1 FROM users t WHERE t.name LIKE 'foo%'", true},
		{"IS TRUE", "SELECT 1 FROM users t WHERE (t.age = 1) IS TRUE", true},
		{"CASE WHEN", "SELECT 1 FROM users t WHERE CASE WHEN t.age > 0 THEN 1 ELSE 0 END = 1", true},
		{"nondeterministic RAND rejected", "SELECT 1 FROM users t WHERE t.age > RAND()", false},
		{"subquery IN rejected", "SELECT 1 FROM users t WHERE t.id IN (SELECT u.id FROM users u)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lq := buildExistsLimitQuery(t, tc.sql)
			require.Equal(t, tc.want, stableExistsInput(lq))
		})
	}

	// Constant-TRUE EXISTS is recorded in redundantExistsExprs.
	constTrue := buildExistsLimitQuery(t, "SELECT u.id FROM users u WHERE EXISTS (SELECT 1)")
	prepared, reason := prepareExistsLimits(constTrue)
	require.Empty(t, reason)
	require.Empty(t, prepared.Subqueries)
	require.Len(t, prepared.redundantExistsExprs, 1)
}

func TestExistsDedupCharsetIntroducerDistinct(t *testing.T) {
	// _binary'A' and 'A' carry different charset/collation semantics and
	// must not be deduplicated as identical EXISTS conjuncts.
	lq := buildExistsLimitQuery(t,
		"SELECT p.id FROM users p WHERE EXISTS (SELECT 1 FROM users o WHERE o.city = p.id AND o.name = 'A') AND EXISTS (SELECT 1 FROM users o WHERE o.city = p.id AND o.name = _binary'A')",
	)
	prepared, reason := prepareExistsLimits(lq)
	require.Empty(t, reason)
	require.Len(t, prepared.Subqueries, 2, "_binary'A' and 'A' must remain distinct")
	require.Empty(t, prepared.redundantExistsExprs)
}
