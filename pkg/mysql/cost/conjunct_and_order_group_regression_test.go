package cost

import (
	"context"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func buildRegressionTableInfo(name string, rows int64, engine string) *db.TableInfo {
	info := createTestTableInfo(name, rows)
	info.Meta.Engine = engine
	info.Meta.Columns = []*db.TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", PrimaryKey: true, IsNullable: false},
		{Name: "tenant_id", NameL: "tenant_id", DataType: "bigint", IsNullable: false},
		{Name: "user_id", NameL: "user_id", DataType: "bigint", IsNullable: true},
		{Name: "age", NameL: "age", DataType: "int", IsNullable: true},
		{Name: "score", NameL: "score", DataType: "int", IsNullable: true},
		{Name: "name", NameL: "name", DataType: "varchar", IsNullable: true},
		{Name: "status", NameL: "status", DataType: "varchar", IsNullable: true},
		{Name: "created_at", NameL: "created_at", DataType: "datetime", IsNullable: false},
	}
	info.Stats.Columns = []*db.ColumnStats{
		{Name: "id", DataType: "bigint", DistinctCount: rows, NullCount: 0},
		{Name: "tenant_id", DataType: "bigint", DistinctCount: 100, NullCount: 0},
		{Name: "user_id", DataType: "bigint", DistinctCount: 2500, NullCount: int(rows / 100)}, // 1% NULLs
		{Name: "age", DataType: "int", DistinctCount: 100, NullCount: int(rows / 20)},          // 5% NULLs
		{Name: "score", DataType: "int", DistinctCount: 100, NullCount: 0},
		{Name: "name", DataType: "varchar", DistinctCount: 5000, NullCount: int(rows / 50)},
		{Name: "status", DataType: "varchar", DistinctCount: 10, NullCount: int(rows / 100)},
		{Name: "created_at", DataType: "datetime", DistinctCount: rows / 2, NullCount: 0},
	}
	info.Stats.InitColumnsMap()
	return info
}

func buildRegressionVirtualTable(t *testing.T, sql string, info *db.TableInfo) (*explain.VirtualTable, parser.StmtNode) {
	t.Helper()
	stmt := testParseSQLToNode(t, sql)
	stmt.SetText(sql)
	provider := &regressionColProvider{tables: map[string]*db.TableInfo{info.Meta.Name: info}}
	vt, err := explain.NewVirtualTableBuilder().WithDefaultDatabase(info.Meta.Schema).WithColumnProvider(provider).BuildVirtualTable(stmt)
	require.NoError(t, err)
	return vt, stmt
}

type regressionColProvider struct {
	tables map[string]*db.TableInfo
}

func (p *regressionColProvider) GetTableColumns(_, table string) []string {
	info, ok := p.tables[table]
	if !ok {
		return nil
	}
	cols := make([]string, 0, len(info.Meta.Columns))
	for _, c := range info.Meta.Columns {
		cols = append(cols, c.Name)
	}
	return cols
}

func (p *regressionColProvider) GetPrimaryKeyColumns(_, table string) []string {
	info, ok := p.tables[table]
	if !ok {
		return nil
	}
	var pk []string
	for _, c := range info.Meta.Columns {
		if c.PrimaryKey {
			pk = append(pk, c.Name)
		}
	}
	return pk
}

func buildCatalogVirtualIndex(t *testing.T, table, name string, cols, dirs []string, widths []*bool, method string, stats *db.IndexStats) *db.VirtualIndex {
	t.Helper()
	meta := readOrderTestIndex(t, name, cols, dirs, widths, method)
	vi := db.TableIndexesInfo2VirtualIndexes([]*db.TableIndexInfo{meta})[0]
	vi.TableO = table
	vi.TableL = table
	if stats != nil {
		vi.Statistics = stats
	}
	return vi
}

func TestConjunctMatchRejectsNonLiteralEqualitiesAndAllowsParamMarker(t *testing.T) {
	info := buildRegressionTableInfo("users", 100000, "InnoDB")
	idxAge := db.NewVirtualIndex("users", "idx_age", []string{"age"}, &db.IndexStats{
		Cardinality: 100, PrefixCardinalities: []int64{100}, LeafPages: 120,
	})
	infos := TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"users": info})}

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"same-table column equality", "SELECT id FROM users WHERE age = score"},
		{"equality with NULL literal", "SELECT id FROM users WHERE age = NULL"},
		{"same-table column range", "SELECT id FROM users WHERE age > score"},
		{"range with NULL literal", "SELECT id FROM users WHERE age > NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := buildRegressionVirtualTable(t, tc.sql, info)
			require.NotNil(t, vt.WhereDNF)
			require.Len(t, vt.WhereDNF.Conjuncts, 1)

			match := matchCompositeIndexForConjunct(vt.WhereDNF.Conjuncts[0], idxAge, info)
			require.Equal(t, 0, match.TotalUsableColumns, "non-literal predicate must not match index")

			res := evaluateConjunctIndexAccess(NewCostContext(nil), vt.WhereDNF.Conjuncts[0], []*db.VirtualIndex{idxAge}, vt, info)
			require.False(t, res.CanUseIndex, "non-literal predicate must not produce ref/range access")

			// Classic mode must not choose an index ref/range lookup.
			paths := EnumerateAccessPaths(nil, []*db.VirtualIndex{idxAge}, vt, infos, &AccessPathOptions{WholeQueryCost: false})
			for _, p := range paths {
				require.NotEqual(t, AccessMethodIndexRef, p.AccessMethod)
				require.NotEqual(t, AccessMethodIndexRangeScan, p.AccessMethod)
			}
		})
	}

	t.Run("parameter marker equality remains indexable", func(t *testing.T) {
		vt, _ := buildRegressionVirtualTable(t, "SELECT id FROM users WHERE age = ?", info)
		match := matchCompositeIndexForConjunct(vt.WhereDNF.Conjuncts[0], idxAge, info)
		require.Equal(t, 1, match.MatchedPrefixLen)
		require.Equal(t, 1, match.TotalUsableColumns)

		res := evaluateConjunctIndexAccess(NewCostContext(nil), vt.WhereDNF.Conjuncts[0], []*db.VirtualIndex{idxAge}, vt, info)
		require.True(t, res.CanUseIndex)
		require.True(t, res.IsEquality)
	})

	t.Run("same-column literal plus column equality keeps residual filter", func(t *testing.T) {
		vt, _ := buildRegressionVirtualTable(t, "SELECT id FROM users WHERE age = 25 AND age = score", info)
		res := evaluateConjunctIndexAccess(NewCostContext(nil), vt.WhereDNF.Conjuncts[0], []*db.VirtualIndex{idxAge}, vt, info)
		require.True(t, res.CanUseIndex)
		require.Less(t, res.FinalSelectivity, res.BestIndex.Selectivity, "unindexed age = score must remain a residual filter")
	})
}

func TestConjunctMatchAndCoveringRespectPrefixAndUnorderedIndexes(t *testing.T) {
	info := buildRegressionTableInfo("users", 100000, "InnoDB")
	full, prefix := true, false
	prefixIdx := buildCatalogVirtualIndex(t, "users", "idx_name_prefix_created", []string{"name", "created_at"}, []string{"A", "A"}, []*bool{&prefix, &full}, "BTREE", &db.IndexStats{
		Cardinality: 50000, PrefixCardinalities: []int64{20, 50000}, LeafPages: 200,
	})
	fullIdx := buildCatalogVirtualIndex(t, "users", "idx_name_full_created", []string{"name", "created_at"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE", &db.IndexStats{
		Cardinality: 50000, PrefixCardinalities: []int64{5000, 50000}, LeafPages: 250,
	})

	const sql = "SELECT id, name FROM users WHERE name = 'alice_smith' AND created_at > '2026-01-01'"
	vt, _ := buildRegressionVirtualTable(t, sql, info)
	conj := vt.WhereDNF.Conjuncts[0]

	prefixMatch := matchCompositeIndexForConjunct(conj, prefixIdx, info)
	require.Equal(t, 0, prefixMatch.MatchedPrefixLen, "prefix key part cannot establish exact equality prefix")
	require.Equal(t, "name", prefixMatch.RangeColumn)
	require.Equal(t, "name", prefixMatch.PrefixTruncatedColumn)
	require.Equal(t, 1, prefixMatch.TotalUsableColumns, "prefix key part must stop before created_at")
	require.False(t, isCoveringIndex(vt, prefixIdx, info), "prefix index on name(4) must not be marked covering")

	fullMatch := matchCompositeIndexForConjunct(conj, fullIdx, info)
	require.Equal(t, 1, fullMatch.MatchedPrefixLen)
	require.Equal(t, "created_at", fullMatch.RangeColumn)
	require.Equal(t, 2, fullMatch.TotalUsableColumns)
	require.True(t, isCoveringIndex(vt, fullIdx, info), "full-width InnoDB index covers (id, name, created_at)")

	ctx := NewCostContext(nil)
	ctx.wholeQueryCost = true
	prefixRes := evaluateConjunctIndexAccess(ctx, conj, []*db.VirtualIndex{prefixIdx}, vt, info)
	fullRes := evaluateConjunctIndexAccess(ctx, conj, []*db.VirtualIndex{fullIdx}, vt, info)
	require.True(t, prefixRes.CanUseIndex)
	require.True(t, fullRes.CanUseIndex)
	require.False(t, prefixRes.IsEquality)
	require.False(t, prefixRes.BestIndex.IsCovering)
	require.True(t, fullRes.BestIndex.IsCovering)
	require.Less(t, fullRes.Cost.TotalCost, prefixRes.Cost.TotalCost, "full-width index must beat prefix index")

	// Unordered FULLTEXT index on InnoDB must not match equality/range/LIKE or be covering.
	ftIdx := buildCatalogVirtualIndex(t, "users", "ft_name", []string{"name"}, []string{""}, []*bool{&full}, "FULLTEXT", nil)
	for _, ftSQL := range []string{
		"SELECT id, name FROM users WHERE name = 'alice'",
		"SELECT id, name FROM users WHERE name > 'alice'",
		"SELECT id, name FROM users WHERE name LIKE 'ali%'",
	} {
		ftVT, _ := buildRegressionVirtualTable(t, ftSQL, info)
		require.Equal(t, 0, matchCompositeIndexForConjunct(ftVT.WhereDNF.Conjuncts[0], ftIdx, info).TotalUsableColumns)
		require.False(t, isCoveringIndex(ftVT, ftIdx, info))
	}

	// MEMORY HASH index rejects range, LIKE, partial prefix, and covering; allows complete-key equality.
	memInfo := buildRegressionTableInfo("users", 100000, "MEMORY")
	hashIdx := buildCatalogVirtualIndex(t, "users", "h_tenant_status", []string{"tenant_id", "status"}, []string{"", ""}, []*bool{&full, &full}, "HASH", &db.IndexStats{
		Cardinality: 1000, PrefixCardinalities: []int64{100, 1000}, LeafPages: 80,
	})

	for _, badSQL := range []string{
		"SELECT id FROM users WHERE tenant_id > 10",
		"SELECT id FROM users WHERE tenant_id = 10 AND status LIKE 'PA%'",
		"SELECT id FROM users WHERE tenant_id = 10",
	} {
		hVT, _ := buildRegressionVirtualTable(t, badSQL, memInfo)
		require.Equal(t, 0, matchCompositeIndexForConjunct(hVT.WhereDNF.Conjuncts[0], hashIdx, memInfo).TotalUsableColumns, badSQL)
	}
	goodHashVT, _ := buildRegressionVirtualTable(t, "SELECT tenant_id, status FROM users WHERE tenant_id = 10 AND status = 'PAID'", memInfo)
	goodHashMatch := matchCompositeIndexForConjunct(goodHashVT.WhereDNF.Conjuncts[0], hashIdx, memInfo)
	require.Equal(t, 2, goodHashMatch.MatchedPrefixLen)
	require.False(t, isCoveringIndex(goodHashVT, hashIdx, memInfo), "HASH index cannot perform covering index-only scan")
}

func TestConjunctMatchSupportsIsNullAndNullSafeEqual(t *testing.T) {
	info := buildRegressionTableInfo("events", 100000, "InnoDB")
	idxUser := db.NewVirtualIndex("events", "idx_user_id", []string{"user_id"}, &db.IndexStats{
		Cardinality: 2500, PrefixCardinalities: []int64{2500}, LeafPages: 150,
	})
	idxTenantNote := db.NewVirtualIndex("events", "idx_tenant_name", []string{"tenant_id", "name"}, &db.IndexStats{
		Cardinality: 50000, PrefixCardinalities: []int64{100, 50000}, LeafPages: 250,
	})
	idxStatus := db.NewVirtualIndex("events", "idx_status", []string{"status"}, &db.IndexStats{
		Cardinality: 10, PrefixCardinalities: []int64{10}, LeafPages: 120,
	})

	for _, tc := range []struct {
		name         string
		sql          string
		index        *db.VirtualIndex
		wantPrefix   int
		wantExamined int64
	}{
		{"IS NULL uses ref with NULL selectivity", "SELECT * FROM events WHERE user_id IS NULL", idxUser, 1, 1000},
		{"<=> NULL uses ref with NULL selectivity", "SELECT * FROM events WHERE user_id <=> NULL", idxUser, 1, 1000},
		{"<=> literal uses ref with equality selectivity", "SELECT * FROM events WHERE user_id <=> 2000", idxUser, 1, 40},
		{"<=> param uses ref", "SELECT * FROM events WHERE user_id <=> ?", idxUser, 1, 40},
		{"composite eq + IS NULL", "SELECT * FROM events WHERE tenant_id = 10 AND name IS NULL", idxTenantNote, 2, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := buildRegressionVirtualTable(t, tc.sql, info)
			conj := vt.WhereDNF.Conjuncts[0]
			match := matchCompositeIndexForConjunct(conj, tc.index, info)
			require.Equal(t, tc.wantPrefix, match.MatchedPrefixLen)
			require.Equal(t, tc.wantPrefix, match.TotalUsableColumns)

			for _, workMode := range []bool{false, true} {
				ctx := NewCostContext(nil)
				ctx.wholeQueryCost = workMode
				res := evaluateConjunctIndexAccess(ctx, conj, []*db.VirtualIndex{tc.index}, vt, info)
				require.True(t, res.CanUseIndex, "workMode=%v", workMode)
				require.True(t, res.IsEquality, "workMode=%v", workMode)
				require.Equal(t, AccessMethodIndexRef, res.Cost.AccessMethod, "workMode=%v", workMode)
				require.InDelta(t, float64(tc.wantExamined), float64(res.Cost.RowsExaminedPerScan), float64(tc.wantExamined)*0.5+2, "workMode=%v", workMode)
			}
		})
	}

	// Counterexamples: IS NOT NULL, column <=> column, and string <=> number must NOT match as index ref.
	for _, tc := range []struct {
		name  string
		sql   string
		index *db.VirtualIndex
	}{
		{"IS NOT NULL", "SELECT * FROM events WHERE user_id IS NOT NULL", idxUser},
		{"column <=> column", "SELECT * FROM events WHERE user_id <=> tenant_id", idxUser},
		{"string <=> number", "SELECT * FROM events WHERE status <=> 123", idxStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vt, _ := buildRegressionVirtualTable(t, tc.sql, info)
			match := matchCompositeIndexForConjunct(vt.WhereDNF.Conjuncts[0], tc.index, info)
			require.Equal(t, 0, match.TotalUsableColumns)
		})
	}
}

func TestIndexCanOptimizeOrderGroupGuardsAndDirections(t *testing.T) {
	info := buildRegressionTableInfo("orders", 100000, "InnoDB")
	infos := TableInfoMap{TableInfos: keyedTableInfos(map[string]*db.TableInfo{"orders": info})}
	idxAscAsc := db.NewVirtualIndex("orders", "idx_age_score", []string{"age", "score"}, &db.IndexStats{Cardinality: 1000})
	idxStrScore := db.NewVirtualIndex("orders", "idx_status_score", []string{"status", "score"}, &db.IndexStats{Cardinality: 1000})
	full := true
	idxAscDesc := buildCatalogVirtualIndex(t, "orders", "idx_age_asc_score_desc", []string{"age", "score"}, []string{"A", "D"}, []*bool{&full, &full}, "BTREE", nil)

	t.Run("empty DNF conjuncts does not panic", func(t *testing.T) {
		vt, _ := buildRegressionVirtualTable(t, "SELECT age FROM orders ORDER BY age", info)
		vt.WhereDNF = &explain.DNFResult{Conjuncts: nil}
		require.NotPanics(t, func() {
			matched := indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscAsc}, vt, vt.OrderFields, infos)
			require.Len(t, matched, 1)
		})
	})

	t.Run("overflowed DNF does not supply constant prefix", func(t *testing.T) {
		vt, _ := buildRegressionVirtualTable(t, "SELECT score FROM orders WHERE age = 10 ORDER BY score", info)
		vt.WhereDNF.Overflow = true
		matched := indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscAsc}, vt, vt.OrderFields, infos)
		require.Empty(t, matched)
	})

	t.Run("column equality and cross-type equality are not constant prefixes", func(t *testing.T) {
		vtColEq, _ := buildRegressionVirtualTable(t, "SELECT score FROM orders WHERE age = tenant_id ORDER BY score", info)
		require.Empty(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscAsc}, vtColEq, vtColEq.OrderFields, infos))

		vtCrossType, _ := buildRegressionVirtualTable(t, "SELECT score FROM orders WHERE status = 0 ORDER BY score", info)
		require.Empty(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxStrScore}, vtCrossType, vtCrossType.OrderFields, infos))

		vtConst, _ := buildRegressionVirtualTable(t, "SELECT score FROM orders WHERE age = 10 ORDER BY score", info)
		require.Len(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscAsc}, vtConst, vtConst.OrderFields, infos), 1)
	})

	t.Run("ORDER BY enforces physical directions while GROUP BY allows any ordered direction", func(t *testing.T) {
		vtMixedOrder, _ := buildRegressionVirtualTable(t, "SELECT age, score FROM orders ORDER BY age ASC, score DESC", info)
		require.Empty(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscAsc}, vtMixedOrder, vtMixedOrder.OrderFields, infos))
		require.Len(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscDesc}, vtMixedOrder, vtMixedOrder.OrderFields, infos), 1)

		vtUniformDesc, _ := buildRegressionVirtualTable(t, "SELECT age, score FROM orders ORDER BY age DESC, score DESC", info)
		require.Len(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscAsc}, vtUniformDesc, vtUniformDesc.OrderFields, infos), 1)

		vtGroup, _ := buildRegressionVirtualTable(t, "SELECT age, score, COUNT(*) FROM orders GROUP BY age, score", info)
		require.Len(t, indexCanOptimizeOrderGroup([]*db.VirtualIndex{idxAscDesc}, vtGroup, vtGroup.GroupFields, infos), 1)
	})
}

func TestNonWorkOrderedSingleTablePlanSortPreservation(t *testing.T) {
	info := buildRegressionTableInfo("orders", 100000, "InnoDB")
	full := true
	idxAscAsc := buildCatalogVirtualIndex(t, "orders", "idx_age_score_asc", []string{"age", "score"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE", &db.IndexStats{
		Cardinality: 5000, PrefixCardinalities: []int64{100, 5000}, LeafPages: 120,
	})
	idxAscDesc := buildCatalogVirtualIndex(t, "orders", "idx_age_asc_score_desc", []string{"age", "score"}, []string{"A", "D"}, []*bool{&full, &full}, "BTREE", &db.IndexStats{
		Cardinality: 5000, PrefixCardinalities: []int64{100, 5000}, LeafPages: 120,
	})
	idxAge := buildCatalogVirtualIndex(t, "orders", "idx_age_only", []string{"age"}, []string{"A"}, []*bool{&full}, "BTREE", &db.IndexStats{
		Cardinality: 100, PrefixCardinalities: []int64{100}, LeafPages: 80,
	})

	optimize := func(t *testing.T, tblInfo *db.TableInfo, sql string, idxs ...*db.VirtualIndex) *QueryPlanEstimate {
		t.Helper()
		vt, stmt := buildRegressionVirtualTable(t, sql, tblInfo)
		q, err := BuildLogicalQuery(stmt, vt)
		require.NoError(t, err)
		infos := keyedTableInfos(map[string]*db.TableInfo{tblInfo.Meta.Name: tblInfo})
		design := NewPhysicalDesign(infos)
		_, td := design.tableDesign(logicalRelationKey(q.Tables[0]))
		require.NotNil(t, td)
		td.ExistingIndexes = idxs
		backend := NewInternalWhatIfBackend(nil, infos)
		opts := RecommendationOptimizeOptions()
		opts.PlanConstraints = BuildPlanConstraints(vt)
		plan, err := backend.Optimize(context.Background(), q, design, opts)
		require.NoError(t, err)
		require.True(t, plan.Valid, "%v", plan.Unsupported)
		return plan
	}

	t.Run("GROUP BY a, b ORDER BY a ASC, b DESC requires PlanSort on (a ASC, b ASC) but not on (a ASC, b DESC)", func(t *testing.T) {
		const sql = "SELECT age, score, COUNT(*) FROM orders FORCE INDEX (idx_age_score_asc) GROUP BY age, score ORDER BY age ASC, score DESC"
		ascPlan := optimize(t, info, sql, idxAscAsc)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(ascPlan.Root, PlanSort), "mixed ASC/DESC ORDER BY over ASC/ASC index must keep PlanSort")

		const mixedSQL = "SELECT age, score, COUNT(*) FROM orders FORCE INDEX (idx_age_asc_score_desc) GROUP BY age, score ORDER BY age ASC, score DESC"
		mixedPlan := optimize(t, info, mixedSQL, idxAscDesc)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(mixedPlan.Root, PlanSort), "matching (a ASC, b DESC) index satisfies both GROUP BY and ORDER BY")
		require.Less(t, mixedPlan.TotalCost, ascPlan.TotalCost)

		const descDescSQL = "SELECT age, score, COUNT(*) FROM orders FORCE INDEX (idx_age_score_asc) GROUP BY age, score ORDER BY age DESC, score DESC"
		descDescPlan := optimize(t, info, descDescSQL, idxAscAsc)
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(descDescPlan.Root, PlanSort), "uniform DESC ORDER BY can backward-scan (a ASC, b ASC)")
	})

	t.Run("DISTINCT invalidates leaf order for ORDER BY", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sql  string
			idx  *db.VirtualIndex
		}{
			{"mixed direction DISTINCT", "SELECT DISTINCT age, score FROM orders FORCE INDEX (idx_age_score_asc) ORDER BY age ASC, score DESC", idxAscAsc},
			{"temp-table DISTINCT breaks order", "SELECT DISTINCT age, score FROM orders FORCE INDEX (idx_age_only) ORDER BY age", idxAge},
			{"non-constant prefix DISTINCT", "SELECT DISTINCT score FROM orders FORCE INDEX (idx_age_score_asc) WHERE age = tenant_id ORDER BY score", idxAscAsc},
		} {
			t.Run(tc.name, func(t *testing.T) {
				plan := optimize(t, info, tc.sql, tc.idx)
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanDistinct))
				require.NotNil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort), "PlanSort must be retained after blocking PlanDistinct")
			})
		}
		const preservedDistinctSQL = "SELECT DISTINCT age FROM orders FORCE INDEX (idx_age_only) ORDER BY age"
		preservedDistinct := optimize(t, info, preservedDistinctSQL, idxAge)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(preservedDistinct.Root, PlanDistinct))
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(preservedDistinct.Root, PlanSort), "single-column DISTINCT ordered by leaf index preserves order")
	})

	t.Run("WINDOW sort destroys leaf order while index-reused window or empty OVER() preserves it", func(t *testing.T) {
		const resortedSQL = "SELECT age, ROW_NUMBER() OVER (PARTITION BY status ORDER BY created_at) AS rn FROM orders FORCE INDEX (idx_age_only) ORDER BY age"
		resorted := optimize(t, info, resortedSQL, idxAge)
		sortNode := findCorrelatedSubqueryTestPlanNode(resorted.Root, PlanSort)
		require.NotNil(t, sortNode, "window sort on (status, created_at) destroys leaf order on age and requires PlanSort")
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(sortNode, PlanWindow), "PlanSort must execute above PlanWindow")

		const reusedWindowOrderSQL = "SELECT age, score, ROW_NUMBER() OVER (PARTITION BY age ORDER BY score) AS rn FROM orders FORCE INDEX (idx_age_score_asc) ORDER BY age, score"
		reusedWindow := optimize(t, info, reusedWindowOrderSQL, idxAscAsc)
		winNode := findCorrelatedSubqueryTestPlanNode(reusedWindow.Root, PlanWindow)
		require.NotNil(t, winNode)
		require.Equal(t, true, winNode.Details["sort_reused"])
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(reusedWindow.Root, PlanSort), "window reusing leaf index order preserves ORDER BY")

		const noWindowSortSQL = "SELECT age, ROW_NUMBER() OVER () AS rn FROM orders FORCE INDEX (idx_age_only) ORDER BY age"
		preserved := optimize(t, info, noWindowSortSQL, idxAge)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(preserved.Root, PlanWindow))
		require.Nil(t, findCorrelatedSubqueryTestPlanNode(preserved.Root, PlanSort), "OVER() without PARTITION/ORDER does not re-sort the stream")
	})

	t.Run("multi-partition table cannot stream GROUP BY from index", func(t *testing.T) {
		partInfo := buildRegressionTableInfo("orders", 100000, "InnoDB")
		partInfo.Meta.Partitions = []*db.PartitionMeta{
			{Name: "p0", Method: "HASH", Expression: "id", Rows: 25000},
			{Name: "p1", Method: "HASH", Expression: "id", Rows: 25000},
			{Name: "p2", Method: "HASH", Expression: "id", Rows: 25000},
			{Name: "p3", Method: "HASH", Expression: "id", Rows: 25000},
		}
		plan := optimize(t, partInfo, "SELECT age, COUNT(*) FROM orders FORCE INDEX (idx_age_only) GROUP BY age", idxAge)
		require.NotNil(t, findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort), "multi-partition index scan cannot produce globally grouped stream")
	})

	t.Run("index-streamed GROUP BY followed by post-group ORDER BY sorts grouped rows in classic display-cost mode", func(t *testing.T) {
		optimizeClassic := func(t *testing.T, tblInfo *db.TableInfo, sql string, idxs ...*db.VirtualIndex) *QueryPlanEstimate {
			t.Helper()
			vt, stmt := buildRegressionVirtualTable(t, sql, tblInfo)
			q, err := BuildLogicalQuery(stmt, vt)
			require.NoError(t, err)
			infos := keyedTableInfos(map[string]*db.TableInfo{tblInfo.Meta.Name: tblInfo})
			design := NewPhysicalDesign(infos)
			_, td := design.tableDesign(logicalRelationKey(q.Tables[0]))
			require.NotNil(t, td)
			td.AddedIndexes = append([]*db.VirtualIndex(nil), idxs...)
			backend := NewInternalWhatIfBackend(nil, infos)
			opts := DefaultGlobalOptimizeOptions()
			opts.PlanConstraints = BuildPlanConstraints(vt)
			plan, err := backend.Optimize(context.Background(), q, design, opts)
			require.NoError(t, err)
			require.True(t, plan.Valid, "%v", plan.Unsupported)
			return plan
		}

		// Qualifying case: index on (age) streams GROUP BY age (NDV=100 vs 100,000 rows),
		// so post-group ORDER BY cnt DESC must sort ~100 grouped rows, not 100,000 input rows.
		plan := optimizeClassic(t, info, "SELECT age, COUNT(*) AS cnt FROM orders GROUP BY age ORDER BY cnt DESC", idxAge)
		sortNode := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanSort)
		require.NotNil(t, sortNode, "ORDER BY aggregate cnt DESC requires post-group PlanSort")
		groupNode := findCorrelatedSubqueryTestPlanNode(plan.Root, PlanGroup)
		require.NotNil(t, groupNode)
		sortOpCost := sortNode.TotalCost - groupNode.TotalCost
		require.InDelta(t, float64(groupNode.OutputRows), sortOpCost, 1.0,
			"post-group ORDER BY sort must price grouped rows (%d), not pre-group rows (%d)", groupNode.OutputRows, plan.RowsExamined)
		require.Less(t, sortOpCost, 1000.0)

		// Qualifying variant: WHERE status = 'paid' + composite index (status, age) streams GROUP BY age
		// and sorts post-group output rows rather than filtered input rows.
		idxStatusAge := buildCatalogVirtualIndex(t, "orders", "idx_status_age", []string{"status", "age"}, []string{"A", "A"}, []*bool{&full, &full}, "BTREE", &db.IndexStats{
			Cardinality: 500, PrefixCardinalities: []int64{10, 500}, LeafPages: 100,
		})
		variantPlan := optimizeClassic(t, info, "SELECT age, COUNT(*) AS cnt FROM orders WHERE status = 'paid' GROUP BY age ORDER BY cnt DESC", idxStatusAge)
		variantSort := findCorrelatedSubqueryTestPlanNode(variantPlan.Root, PlanSort)
		variantGroup := findCorrelatedSubqueryTestPlanNode(variantPlan.Root, PlanGroup)
		require.NotNil(t, variantSort)
		require.NotNil(t, variantGroup)
		require.InDelta(t, float64(variantGroup.OutputRows), variantSort.TotalCost-variantGroup.TotalCost, 1.0)

		// Counterexample: unindexed GROUP BY (no index on status) cannot stream GROUP BY
		// and must price the grouping sort on pre-group input rows.
		unindexed := optimizeClassic(t, info, "SELECT status, COUNT(*) AS cnt FROM orders GROUP BY status ORDER BY cnt DESC")
		unindexedSort := findCorrelatedSubqueryTestPlanNode(unindexed.Root, PlanSort)
		unindexedGroup := findCorrelatedSubqueryTestPlanNode(unindexed.Root, PlanGroup)
		require.NotNil(t, unindexedSort)
		require.NotNil(t, unindexedGroup)
		require.Greater(t, unindexedSort.TotalCost-unindexedGroup.TotalCost, 50000.0,
			"unindexed GROUP BY must still charge pre-group input rows for grouping sort")
	})
}

func TestCountConjunctsLimitZeroAndMalformedConjuncts(t *testing.T) {
	// countConjuncts(nil) == 0.
	require.Equal(t, 0, countConjuncts(nil))

	// LIMIT 0 clamps prefix StartupCost <= TotalCost and clones Details.
	origDetails := map[string]any{"access_method": string(AccessMethodIndexScan)}
	leaf := &PlanNode{
		Operator:     PlanIndexScan,
		StartupCost:  10.0,
		RunCost:      90.0,
		TotalCost:    100.0,
		OutputRows:   1000,
		CostRows:     1000,
		RowsExamined: 1000,
		Pipeline:     true,
		Details:      origDetails,
	}
	limited := buildLimitPlanWithCostPolicy(leaf, 0, 0, true, true)
	require.Equal(t, PlanLimit, limited.Operator)
	require.LessOrEqual(t, limited.StartupCost, limited.TotalCost)
	require.Len(t, limited.Children, 1)
	child := limited.Children[0]
	require.LessOrEqual(t, child.StartupCost, child.TotalCost)
	child.Details["mutated"] = true
	_, leaked := origDetails["mutated"]
	require.False(t, leaked, "prefix Details must not alias original node Details")

	// Malformed OpConditionCodeIn / OpConditionCodeLike without matching
	// AST types must not panic in conjunct_match.go.
	conjunct := explain.NewConjunct()
	conjunct.OpConditions.Append(&explain.OpCondition{
		ColumnL: "a",
		Code:    explain.OpConditionCodeIn,
		Expr:    parser.NewValueExpr(1),
	})
	conjunct.OpConditions.Append(&explain.OpCondition{
		ColumnL: "b",
		Code:    explain.OpConditionCodeLike,
		Value:   "not-a-like-expr",
		Expr:    parser.NewValueExpr("not-a-like-expr"),
	})
	require.NotPanics(t, func() {
		sel := calculateConjunctSelectivityNoIndex(conjunct, nil)
		require.GreaterOrEqual(t, sel, 0.0)
		require.LessOrEqual(t, sel, 1.0)
	})
}
