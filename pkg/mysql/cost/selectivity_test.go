package cost

import (
	"math"
	"testing"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/stretchr/testify/require"
)

func TestEqualitySelectivityUsesEvidenceAfterPageSampleMiss(t *testing.T) {
	const column = "region_id"
	value := int64(42)
	for _, tc := range []struct {
		name   string
		sample int64
		index  *db.IndexStats
		hist   *db.Histogram
		want   float64
	}{
		{
			name: "leading_index_ndv", sample: 17, want: 1.0 / 8,
			index: &db.IndexStats{
				Columns:             []*db.IndexColumn{{NameL: column}, {NameL: "id"}},
				PrefixCardinalities: []int64{8, 1000}, Cardinality: 1000,
			},
		},
		{
			name: "histogram_contains_unsampled_value", sample: 17, want: 0.25,
			hist: &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 1,
				Buckets: []db.HistogramBucket{
					{LowerBound: value, UpperBound: value, DistinctCount: 1, Frequency: 0.25},
					{LowerBound: int64(91), UpperBound: int64(91), DistinctCount: 1, Frequency: 1},
				}},
		},
		{
			name: "column_ndv", sample: 17, want: 1.0 / 20,
		},
		{
			name: "sample_contains_value", sample: value, want: 0.5,
			index: &db.IndexStats{Columns: []*db.IndexColumn{{NameL: column}}, Cardinality: 8},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &db.TableInfo{
				Meta: &db.TableMeta{Rows: 1000},
				Stats: &db.TableStats{
					TotalRows: 1000, Columns: []*db.ColumnStats{{Name: column, DistinctCount: 20}},
					PageSamples: []*db.PageSample{{Rows: []map[string]any{{column: tc.sample}, {column: int64(91)}}}},
				},
			}
			info.Stats.InitColumnsMap()
			if tc.index != nil {
				info.Stats.Indexes = []*db.IndexStats{tc.index}
			}
			if tc.hist != nil {
				info.Stats.Histograms = map[string]*db.Histogram{column: tc.hist}
			}
			require.InDelta(t, tc.want, estimateEqualitySelectivityWithIndex(column, value, info), 1e-12)
		})
	}
}

func TestEqualityPageSampleMissAndCompleteHistogramAbsence(t *testing.T) {
	const column = "region_id"
	info := &db.TableInfo{
		Meta: &db.TableMeta{Rows: 1000, Columns: []*db.TableColumnMeta{{
			Name: column, DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt,
		}}},
		Stats: &db.TableStats{
			TotalRows: 1000, Columns: []*db.ColumnStats{{Name: column, DistinctCount: 20}},
			PageSamples: []*db.PageSample{{Rows: []map[string]any{{column: int64(17)}}}},
		},
	}
	info.Stats.InitColumnsMap()
	absent := int64(42)
	expr := testParseSQLToNode(t, "SELECT id FROM shipments WHERE 42 = region_id").(*parser.SelectStmt).Where
	dnf := explain.ConvertToDNF(expr)
	hist := &db.Histogram{HistogramType: "singleton", DataType: "numeric", SamplingRate: 0.5,
		Buckets: []db.HistogramBucket{{LowerBound: int64(17), UpperBound: int64(17), DistinctCount: 1, Frequency: 1}}}
	info.Stats.Histograms = map[string]*db.Histogram{column: hist}
	_, known := existenceEqualityFrequency(info, column, absent)
	require.False(t, known)
	condition := dnf.Conjuncts[0].OpConditions.Data()[0]
	_, known = workEqualityMarginal(condition, info)
	require.False(t, known)
	require.Equal(t, int64(50), workLogicalRows(expr, dnf, info))
	hist.SamplingRate = 1
	frequency, known := existenceEqualityFrequency(info, column, absent)
	require.True(t, known)
	require.Zero(t, frequency)
	require.Zero(t, workLogicalRows(expr, dnf, info))
}

// Histogram open/closed bounds, NULL comparisons, refReadCost clustered PK,
// weedoutWork clamping, group_domain case/decimal handling, and WholeQueryCost fallback without magic multipliers.
func TestSelectivityRefWeedoutGroupDomainAndWorkFallback(t *testing.T) {
	// 1. Histogram range open/closed bounds on singleton {1: 0.5, 2: 1.0}
	ti := db.NewTableInfo(&db.TableMeta{
		Schema: "app", Name: "t", Engine: "InnoDB", Rows: 10000, DataLength: 1000 * 16384,
		Columns: []*db.TableColumnMeta{
			{Name: "x", NameL: "x", DataType: "INT", IsNullable: true},
			{Name: "region", NameL: "region", DataType: "VARCHAR", IsNullable: false},
			{Name: "amount", NameL: "amount", DataType: "DECIMAL", IsNullable: false},
		},
	})
	ti.Stats = &db.TableStats{
		TotalRows: 10000, TotalPages: 1000, RowsPerPage: 10,
		Columns: []*db.ColumnStats{
			{Name: "region", DataType: "varchar", DistinctCount: 2},
			{Name: "amount", DataType: "decimal", DistinctCount: 500},
		},
		Histograms: map[string]*db.Histogram{
			"x": {
				ColumnName: "x", HistogramType: "singleton", DataType: "numeric", SamplingRate: 1.0,
				Buckets: []db.HistogramBucket{
					{LowerBound: int64(1), UpperBound: int64(1), Frequency: 0.5, DistinctCount: 1},
					{LowerBound: int64(2), UpperBound: int64(2), Frequency: 1.0, DistinctCount: 1},
				},
			},
		},
	}
	require.InDelta(t, 0.5, getHistogramRangeSelectivity("x", int64(1), nil, false, false, ti), 1e-9, "x > 1 on {1:0.5,2:1.0} must be 0.5")
	require.InDelta(t, 1.0, getHistogramRangeSelectivity("x", int64(1), nil, true, false, ti), 1e-9, "x >= 1 on {1:0.5,2:1.0} must be 1.0")
	require.InDelta(t, 0.5, getHistogramRangeSelectivity("x", int64(1), int64(1), true, true, ti), 1e-9, "x BETWEEN 1 AND 1 must be 0.5")
	require.InDelta(t, 0.0, getHistogramRangeSelectivity("x", int64(1), int64(1), false, true, ti), 1e-9, "1 < x <= 1 must be 0.0")

	// 2. NULL comparison selectivity must be 0.0
	for _, sql := range []string{
		"SELECT 1 FROM t WHERE x = NULL",
		"SELECT 1 FROM t WHERE x != NULL",
		"SELECT 1 FROM t WHERE x > NULL",
	} {
		stmt := testParseSQLToNode(t, sql)
		sel := estimateExprTreeSelectivity(stmt.(*parser.SelectStmt).Where, ti)
		require.Equal(t, 0.0, sel, "SQL comparison with NULL must have selectivity 0: %s", sql)
	}

	// 3. refReadCost: composite clustered PK prefix reads consecutive pages, not 1000 random pages.
	ctx := &CostContext{Cost: NewCostContext(nil).Cost, wholeQueryCost: true}
	pk := db.NewVirtualIndex("t", "PRIMARY", []string{"region", "x"}, &db.IndexStats{})
	pk.IsPrimary = true
	pkCost := refReadCost(ctx, ti, pk, 1000, false)
	randomCost := pageReadCost(ctx, 1000, ti.Meta.DataLength, ti.GetBufferPoolSize())
	require.Less(t, pkCost, randomCost*0.5, "clustered PK prefix ref must use consecutive leaf page density")

	// 4. weedoutWork.charge clamps negative / inverted bounds safely.
	wNeg := weedoutWork{probes: 10, minKeys: -5, maxKeys: 10, keyBytes: 8, heapBytes: 1024}
	cNeg := wNeg.charge(ctx.Cost)
	require.False(t, math.IsInf(cNeg.lower, 0) || math.IsNaN(cNeg.lower))
	require.LessOrEqual(t, cNeg.lower, cNeg.upper)

	wInv := weedoutWork{probes: 10, minKeys: 500, maxKeys: 10, keyBytes: 8, heapBytes: 1024}
	cInv := wInv.charge(ctx.Cost)
	require.False(t, math.IsInf(cInv.lower, 0) || math.IsNaN(cInv.lower))
	require.LessOrEqual(t, cInv.lower, cInv.upper)

	// 5. group_domain: uppercase DECIMAL/VARCHAR handled case-insensitively and identical decimal literals deduplicate.
	stmtDec := testParseSQLToNode(t, "SELECT amount FROM t WHERE amount IN (101.25, 101.250, +101.25) GROUP BY amount")
	vtDec, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("app").BuildVirtualTable(stmtDec)
	require.NoError(t, err)
	colDec := groupColumn{table: vtDec, name: "amount", meta: ti.GetColumn("amount")}
	valsDec, _, _ := colDec.boundWithNullable(vtDec.GetWhereDNF(), nil)
	require.Equal(t, int64(1), valsDec, "duplicate decimal literals in IN list must deduplicate to 1")

	stmtStr := testParseSQLToNode(t, "SELECT region FROM t WHERE region = 'us' GROUP BY region")
	vtStr, err := explain.NewVirtualTableBuilder().WithDefaultDatabase("app").BuildVirtualTable(stmtStr)
	require.NoError(t, err)
	colStr := groupColumn{table: vtStr, name: "region", meta: ti.GetColumn("region")}
	valsStr, _, _ := colStr.boundWithNullable(vtStr.GetWhereDNF(), nil)
	require.Equal(t, int64(1), valsStr, "uppercase VARCHAR DataType must be recognized by textLiteral")

	// 6. workFallbackEqualityPrefixSelectivity must NOT apply classic cardinality=5 / 1.5 / 1.9 magic multipliers.
	hypIdx := db.NewVirtualIndex("t", "idx_region_amount", []string{"region", "amount"}, &db.IndexStats{
		Cardinality: 1000, PrefixCardinalities: []int64{2, 1000},
	})
	hypIdx.Exist = false
	match := &indexMatched{Index: hypIdx, MatchedPrefixLen: 1, RangeColumn: "amount", InConditionRanges: 1}
	require.InDelta(t, 0.5, workFallbackEqualityPrefixSelectivity(match, ti), 1e-9,
		"WholeQueryCost fallback must use pure 1/NDV=0.5 without classic magic multipliers")
}

// P1-12: Nullable histograms must expose unconditional full-table probabilities
// to selectivity, range, inequality, workEqualityMarginal, and existence lookups.
func TestNullableHistogramSelectivityMatchesFullTableProbability(t *testing.T) {
	col := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "bigint", ColumnType: "bigint", DataTypeClass: db.ColumnDataTypeInt, IsNullable: true}
	rows := make([]map[string]any, 0, 100)
	for i := 0; i < 90; i++ {
		rows = append(rows, map[string]any{"k": nil})
	}
	for i := 0; i < 10; i++ {
		rows = append(rows, map[string]any{"k": int64(7)})
	}
	pages := []*db.PageSample{{Rows: rows, RecordCount: len(rows)}}
	colStats, histograms := db.CalculateColumnStatsWithHistogram(pages, []*db.TableColumnMeta{col}, 1, 1, 100, db.DefaultHistogramConfig())
	require.NotNil(t, histograms["k"])
	histograms["k"].SamplingRate = 1.0

	info := db.NewTableInfo(&db.TableMeta{
		Schema:  "app",
		Name:    "nullable_k",
		Rows:    100,
		Columns: []*db.TableColumnMeta{col},
	})
	info.Stats = &db.TableStats{
		TotalRows:   100,
		TotalPages:  1,
		RowsPerPage: 100,
		Columns:     colStats,
		Histograms:  histograms,
		PageSamples: pages,
	}
	info.Stats.InitColumnsMap()

	// Independent page-sample dive confirms P(k=7) = 0.1.
	dive := db.NewIndexDiveEstimator(info).EstimateEqualityRows("k", int64(7))
	require.True(t, dive.UsedIndexDive)
	require.InDelta(t, 0.1, dive.Selectivity, 1e-9)

	// workEqualityMarginal must report 0.1 (not 1.0) for k=7, and 0.0 (known absent) for k=99.
	sel, known := workEqualityMarginal(&explain.OpCondition{ColumnL: "k", Value: int64(7)}, info)
	require.True(t, known)
	require.InDelta(t, 0.1, sel, 1e-9, "workEqualityMarginal(k=7) must be unconditional 0.1, not conditional 1.0")

	absentSel, absentKnown := workEqualityMarginal(&explain.OpCondition{ColumnL: "k", Value: int64(99)}, info)
	require.True(t, absentKnown, "complete full-table histogram (non-NULL 0.1 + NULL 0.9 = 1.0) must still prove absence")
	require.Zero(t, absentSel)

	// existenceEqualityFrequency must agree with 0.1 for k=7 and 0.0 for k=99.
	exFreq, exKnown := existenceEqualityFrequency(info, "k", int64(7))
	require.True(t, exKnown)
	require.InDelta(t, 0.1, exFreq, 1e-9)

	// SQL comparison operators must all respect NULL rows (never matching =, !=, <, <=, >, >=, BETWEEN).
	for _, tc := range []struct {
		sql  string
		want float64
	}{
		{"SELECT 1 FROM nullable_k WHERE k = 7", 0.1},
		{"SELECT 1 FROM nullable_k WHERE k != 7", 0.0},
		{"SELECT 1 FROM nullable_k WHERE k > 5", 0.1},
		{"SELECT 1 FROM nullable_k WHERE k >= 7", 0.1},
		{"SELECT 1 FROM nullable_k WHERE k > 7", 0.0},
		{"SELECT 1 FROM nullable_k WHERE k < 9", 0.1},
		{"SELECT 1 FROM nullable_k WHERE k <= 7", 0.1},
		{"SELECT 1 FROM nullable_k WHERE k < 7", 0.0},
		{"SELECT 1 FROM nullable_k WHERE k BETWEEN 7 AND 7", 0.1},
		{"SELECT 1 FROM nullable_k WHERE k IS NULL", 0.9},
		{"SELECT 1 FROM nullable_k WHERE k IS NOT NULL", 0.1},
	} {
		stmt := testParseSQLToNode(t, tc.sql).(*parser.SelectStmt)
		got := estimateExprTreeSelectivity(stmt.Where, info)
		require.InDelta(t, tc.want, got, 1e-9, "selectivity mismatch for %s", tc.sql)
	}
}

func TestIsNullSelectivityNotClampedTo100PercentOnOverlappingSamples(t *testing.T) {
	colK := &db.TableColumnMeta{Name: "k", NameL: "k", DataType: "int", ColumnType: "int", DataTypeClass: db.ColumnDataTypeInt}
	colNote := &db.TableColumnMeta{Name: "note", NameL: "note", DataType: "varchar", ColumnType: "varchar(16)", DataTypeClass: db.ColumnDataTypeString, IsNullable: true}

	singleRows := make([]map[string]any, 0, 100)
	for i := 0; i < 100; i++ {
		keyVal := int64(1)
		if i >= 50 {
			keyVal = 2
		}
		var note any
		if i%2 == 1 {
			note = "v"
		}
		singleRows = append(singleRows, map[string]any{"k": keyVal, "note": note})
	}
	overlapping := make([]*db.PageSample, 0, 20)
	for p := 0; p < 20; p++ {
		overlapping = append(overlapping, &db.PageSample{PageNumber: p, RecordCount: len(singleRows), Rows: singleRows})
	}

	colStats, histograms := db.CalculateColumnStatsWithHistogram(
		overlapping, []*db.TableColumnMeta{colK, colNote}, 1, int64(len(overlapping)), 100, db.DefaultHistogramConfig(),
	)
	info := db.NewTableInfo(&db.TableMeta{
		Schema:  "app",
		Name:    "narrow_t",
		Rows:    100,
		Columns: []*db.TableColumnMeta{colK, colNote},
	})
	info.Stats = &db.TableStats{
		TotalRows:   100,
		TotalPages:  1,
		RowsPerPage: 100,
		Columns:     colStats,
		Histograms:  histograms,
		PageSamples: overlapping,
	}
	info.Stats.InitColumnsMap()

	isNullStmt := testParseSQLToNode(t, "SELECT 1 FROM narrow_t WHERE note IS NULL").(*parser.SelectStmt)
	isNotNullStmt := testParseSQLToNode(t, "SELECT 1 FROM narrow_t WHERE note IS NOT NULL").(*parser.SelectStmt)
	require.InDelta(t, 0.5, estimateExprTreeSelectivity(isNullStmt.Where, info), 1e-9)
	require.InDelta(t, 0.5, estimateExprTreeSelectivity(isNotNullStmt.Where, info), 1e-9)
}
