package db

import (
	"context"
	"math"
	"sync"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
	"github.com/stretchr/testify/require"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func buildSampleCacheTestTable(schema, name string, pages []*PageSample, totalRows int64, diveLimit int) *TableInfo {
	cols := []*TableColumnMeta{
		{Name: "id", NameL: "id", DataType: "bigint", ColumnType: "bigint", DataTypeClass: ColumnDataTypeInt, PrimaryKey: true},
		{Name: "val", NameL: "val", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
		{Name: "num", NameL: "num", DataType: "int", ColumnType: "int", DataTypeClass: ColumnDataTypeInt},
		{Name: "City", NameL: "city", DataType: "varchar", ColumnType: "varchar(64)", DataTypeClass: ColumnDataTypeString, CharacterSetName: "utf8mb4", CollationName: "utf8mb4_0900_ai_ci"},
	}
	colMap := collections.NewMap[string, *TableColumnMeta]()
	for _, c := range cols {
		colMap.Set(c.NameL, c)
	}
	meta := &TableMeta{
		Schema:    schema,
		Name:      name,
		Rows:      totalRows,
		Columns:   cols,
		ColumnMap: colMap,
		Indexes:   collections.NewMap[string, *TableIndexMeta](),
	}
	stats := &TableStats{
		MySQLVersion:          util.ParseVersion("8.0.46"),
		TotalRows:             totalRows,
		EqRangeIndexDiveLimit: diveLimit,
		PageSamples:           pages,
	}
	info := NewTableInfo(meta)
	info.Stats = stats
	return info
}

func TestSampleMatchCacheEqualitySemanticsParity(t *testing.T) {
	type customVal struct{ tag string }
	pages := []*PageSample{
		{
			PageNumber:  1,
			RecordCount: 10,
			Rows: []map[string]any{
				{"id": int64(1), "val": "10", "num": int64(10), "City": "Beijing"},
				{"id": int64(2), "val": "10.0", "num": float64(10.0), "city": "beijing"},
				{"id": int64(3), "val": []byte("10"), "num": uint64(10), "City": "Shanghai", "city": "Shenzhen"},
				{"id": int64(4), "val": nil, "num": nil},                                // NULL and missing City
				{"id": int64(5), "val": "abc", "num": math.NaN(), "City": "Beijing"},    // NaN
				{"id": int64(6), "val": []byte("abc"), "num": math.Copysign(0, -1)},     // -0.0
				{"id": int64(7), "val": customVal{tag: "x"}, "num": float64(0.0)},       // non-string/non-number
				{"id": int64(8), "val": "alpha ", "num": int64(20), "City": "Beijing "}, // trailing space
				{"id": int64(9), "val": "alpha", "num": int64(20)},                      // missing City
				{"id": int64(10), "num": int64(30), "City": "Beijing"},                  // missing val
			},
		},
	}
	info := buildSampleCacheTestTable("testdb", "t_eq", pages, 1000, 200)

	cache := NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)
	uncached := NewIndexDiveEstimator(info)
	cached := NewIndexDiveEstimatorWithCache(info, cache)

	targets := []struct {
		name string
		col  string
		val  any
	}{
		{"string_10", "val", "10"},
		{"int_10_implicit_conv", "val", int64(10)},
		{"float_10_implicit_conv", "val", float64(10.0)},
		{"bytes_10", "val", []byte("10")},
		{"string_10_0", "val", "10.0"},
		{"nil_target", "val", nil},
		{"bytes_abc", "val", []byte("abc")},
		{"string_abc", "val", "abc"},
		{"custom_val", "val", customVal{tag: "x"}},
		{"trailing_space", "val", "alpha "},
		{"no_trailing_space", "val", "alpha"},
		{"missing_column", "does_not_exist", "anything"},
		{"num_zero_pos", "num", float64(0.0)},
		{"num_zero_neg", "num", math.Copysign(0, -1)},
		{"num_nan", "num", math.NaN()},
		{"num_int_10", "num", int64(10)},
		{"num_str_10", "num", "10"},
		{"case_folded_city_lower", "city", "Beijing"},
		{"case_folded_city_upper", "City", "Beijing"},
		{"case_folded_city_dual_key", "city", "Shenzhen"},
		{"case_folded_city_dual_key_upper", "City", "Shanghai"},
	}

	// Specifically verify string("10") and int64(10) have different semantics on
	// "10.0" and MUST NOT collide in cache.
	rStr10 := cached.EstimateEqualityRows("val", "10")
	rInt10 := cached.EstimateEqualityRows("val", int64(10))
	require.NotEqual(t, rStr10.EstimatedRows, rInt10.EstimatedRows,
		"ValuesEqual('10.0', '10') is false while ValuesEqual('10.0', 10) is true; cache keys must stay distinct")

	for _, tc := range targets {
		t.Run(tc.name, func(t *testing.T) {
			want := uncached.EstimateEqualityRows(tc.col, tc.val)
			got1 := cached.EstimateEqualityRows(tc.col, tc.val)
			require.Equal(t, want.UsedIndexDive, got1.UsedIndexDive)
			require.InDelta(t, want.Selectivity, got1.Selectivity, 1e-12)
			require.Equal(t, want.EstimatedRows, got1.EstimatedRows)

			beforeStats := cache.Stats()
			got2 := cached.EstimateEqualityRows(tc.col, tc.val)
			afterStats := cache.Stats()
			require.Equal(t, want.EstimatedRows, got2.EstimatedRows)
			require.InDelta(t, want.Selectivity, got2.Selectivity, 1e-12)
			require.Equal(t, beforeStats.Scans, afterStats.Scans, "repeat lookup must not rescan page samples")
			require.Equal(t, beforeStats.RowsCompared, afterStats.RowsCompared, "repeat lookup must not re-compare rows")
			require.Greater(t, afterStats.CacheHits, beforeStats.CacheHits, "repeat lookup must hit cache")
		})
	}
}

func TestSampleMatchCacheInListDuplicatesAndDiveLimit(t *testing.T) {
	pages := []*PageSample{
		{
			PageNumber:  1,
			RecordCount: 8,
			Rows: []map[string]any{
				{"id": int64(1), "val": "10", "num": int64(10)},
				{"id": int64(2), "val": "10.0", "num": int64(10)},
				{"id": int64(3), "val": "20", "num": int64(20)},
				{"id": int64(4), "val": []byte("30"), "num": int64(30)},
				{"id": int64(5), "val": nil, "num": nil},
				{"id": int64(6), "val": "40", "num": int64(40)},
				{"id": int64(7), "num": int64(50)}, // missing val
				{"id": int64(8), "val": "10", "num": int64(10)},
			},
		},
	}
	info := buildSampleCacheTestTable("testdb", "t_in", pages, 800, 6)
	cache := NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)
	uncached := NewIndexDiveEstimator(info)
	cached := NewIndexDiveEstimatorWithCache(info, cache)

	// Duplicates + NULL + mixed implicit types inside diveLimit (len=5 < 6).
	vals1 := []any{int64(10), int64(10), "20", nil, "20"}
	want1 := uncached.EstimateInListRows("val", vals1)
	got1 := cached.EstimateInListRows("val", vals1)
	require.Equal(t, want1.UsedIndexDive, got1.UsedIndexDive)
	require.Equal(t, want1.EstimatedRows, got1.EstimatedRows)
	require.InDelta(t, want1.Selectivity, got1.Selectivity, 1e-12)
	s1 := cache.Stats()
	require.Equal(t, int64(1), s1.Scans, "multi-value IN list should scan page samples once")
	require.Equal(t, int64(8), s1.RowsCompared, "single scan should inspect each sampled row once")

	// Reordered duplicates + different NULL count must hit the same cache entry.
	vals2 := []any{"20", nil, int64(10), nil}
	want2 := uncached.EstimateInListRows("val", vals2)
	got2 := cached.EstimateInListRows("val", vals2)
	require.Equal(t, want2.EstimatedRows, got2.EstimatedRows)
	require.Equal(t, got1.EstimatedRows, got2.EstimatedRows)
	s2 := cache.Stats()
	require.Equal(t, s1.Scans, s2.Scans, "semantically equivalent IN set must reuse cached count")
	require.Equal(t, s1.CacheHits+1, s2.CacheHits)

	// All-NULL IN list returns 0 without scanning.
	gotNull := cached.EstimateInListRows("val", []any{nil, nil})
	wantNull := uncached.EstimateInListRows("val", []any{nil, nil})
	require.Equal(t, wantNull, gotNull)

	// Counterexample: duplicate IN list whose raw length reaches EqRangeIndexDiveLimit (6 >= 6)
	// MUST still fall back identically to uncached MySQL dive-limit semantics.
	overLimit := []any{int64(10), int64(10), int64(10), int64(10), int64(10), int64(10)}
	wantOver := uncached.EstimateInListRows("num", overLimit)
	gotOver := cached.EstimateInListRows("num", overLimit)
	require.False(t, wantOver.UsedIndexDive)
	require.Equal(t, wantOver.UsedIndexDive, gotOver.UsedIndexDive)
	require.Equal(t, wantOver.EstimatedRows, gotOver.EstimatedRows)
}

func TestSampleMatchCacheRangeSemanticsParity(t *testing.T) {
	pages := []*PageSample{
		{
			PageNumber:  1,
			RecordCount: 8,
			Rows: []map[string]any{
				{"id": int64(1), "num": int64(10), "val": "2025-01-01"},
				{"id": int64(2), "num": int64(20), "val": "2025-01-05"},
				{"id": int64(3), "num": int64(30), "val": "2025-01-10"},
				{"id": int64(4), "num": int64(40), "val": "2025-01-15"},
				{"id": int64(5), "num": nil, "val": nil},
				{"id": int64(6), "num": "25", "val": "2025-01-20"},
				{"id": int64(7), "val": "2025-01-25"}, // missing num
				{"id": int64(8), "num": int64(50), "val": "2025-01-30"},
			},
		},
	}
	info := buildSampleCacheTestTable("testdb", "t_range", pages, 8000, 200)
	cache := NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)
	uncached := NewIndexDiveEstimator(info)
	cached := NewIndexDiveEstimatorWithCache(info, cache)

	cases := []struct {
		name           string
		col            string
		minVal, maxVal any
		incMin, incMax bool
	}{
		{"closed_numeric", "num", int64(20), int64(40), true, true},
		{"open_numeric", "num", int64(20), int64(40), false, false},
		{"half_open_left", "num", int64(20), int64(40), true, false},
		{"lower_only", "num", int64(25), nil, true, false},
		{"upper_only", "num", nil, int64(25), false, true},
		{"string_range", "val", "2025-01-05", "2025-01-20", true, false},
		{"string_vs_int_bound", "num", "20", "40", true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := uncached.EstimateRangeRows(tc.col, tc.minVal, tc.maxVal, tc.incMin, tc.incMax)
			got1 := cached.EstimateRangeRows(tc.col, tc.minVal, tc.maxVal, tc.incMin, tc.incMax)
			require.Equal(t, want.UsedIndexDive, got1.UsedIndexDive)
			require.Equal(t, want.EstimatedRows, got1.EstimatedRows)
			require.InDelta(t, want.Selectivity, got1.Selectivity, 1e-12)

			before := cache.Stats()
			got2 := cached.EstimateRangeRows(tc.col, tc.minVal, tc.maxVal, tc.incMin, tc.incMax)
			after := cache.Stats()
			require.Equal(t, want.EstimatedRows, got2.EstimatedRows)
			require.Equal(t, before.Scans, after.Scans)
			require.Equal(t, before.CacheHits+1, after.CacheHits)
		})
	}
}

func TestSampleMatchCacheExistenceCollationSensitivity(t *testing.T) {
	pages := []*PageSample{{PageNumber: 1, RecordCount: 2, Rows: []map[string]any{
		{"val": "abc "},
		{"val": "ABC"},
	}}}
	info := buildSampleCacheTestTable("testdb", "t_coll", pages, 200, 200)
	cache := NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)

	// Different collations for the exact same (table, column, normalized value) MUST NOT collide.
	calls := 0
	f1, ok1 := cache.LookupOrComputeExistenceString(info, "val", "utf8mb4_bin", "abc", func() (float64, bool, int64) {
		calls++
		return 0.5, true, 2
	})
	f2, ok2 := cache.LookupOrComputeExistenceString(info, "val", "utf8mb4_0900_bin", "abc", func() (float64, bool, int64) {
		calls++
		return 0.0, false, 2
	})
	f3, ok3 := cache.LookupOrComputeExistenceString(info, "val", "utf8mb4_0900_ai_ci", "abc", func() (float64, bool, int64) {
		calls++
		return 0.5, true, 2
	})
	require.Equal(t, 3, calls, "distinct collations must compute independently")
	require.True(t, ok1)
	require.InDelta(t, 0.5, f1, 1e-12)
	require.False(t, ok2)
	require.InDelta(t, 0.0, f2, 1e-12)
	require.True(t, ok3)
	require.InDelta(t, 0.5, f3, 1e-12)

	// Repeat with same collation hits cache.
	f1Repeat, ok1Repeat := cache.LookupOrComputeExistenceString(info, "val", "utf8mb4_bin", "abc", func() (float64, bool, int64) {
		calls++
		return 0.99, true, 2
	})
	require.Equal(t, 3, calls)
	require.Equal(t, ok1, ok1Repeat)
	require.Equal(t, f1, f1Repeat)

	// Integer existence lookup caches cleanly.
	intCalls := 0
	fi1, oki1 := cache.LookupOrComputeExistenceInt(info, "num", 42, func() (float64, bool, int64) {
		intCalls++
		return 0.25, true, 2
	})
	fi2, oki2 := cache.LookupOrComputeExistenceInt(info, "num", 42, func() (float64, bool, int64) {
		intCalls++
		return 0.99, true, 2
	})
	require.Equal(t, 1, intCalls)
	require.True(t, oki1 && oki2)
	require.Equal(t, fi1, fi2)
}

func TestSampleMatchCacheInvalidationScopeAndCapacityBound(t *testing.T) {
	pagesA := []*PageSample{{PageNumber: 1, RecordCount: 2, Rows: []map[string]any{
		{"val": "hot"},
		{"val": "hot"},
	}}}
	pagesB := []*PageSample{{PageNumber: 1, RecordCount: 2, Rows: []map[string]any{
		{"val": "cold"},
		{"val": "cold"},
	}}}
	tableA := buildSampleCacheTestTable("db1", "orders", pagesA, 1000, 200)
	tableB := buildSampleCacheTestTable("db1", "orders_archive", pagesB, 1000, 200)

	cache := NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)
	resA := NewIndexDiveEstimatorWithCache(tableA, cache).EstimateEqualityRows("val", "hot")
	resB := NewIndexDiveEstimatorWithCache(tableB, cache).EstimateEqualityRows("val", "hot")
	require.InDelta(t, 1.0, resA.Selectivity, 1e-12)
	require.Less(t, resB.Selectivity, 0.5, "different table must not reuse tableA match count")

	// Counterexample: same table name & schema, updated sample revision or different PageSamples.
	tableARevised := buildSampleCacheTestTable("db1", "orders", pagesB, 1000, 200)
	tableARevised.sampleRevision = tableA.sampleRevision + 1
	resARevised := NewIndexDiveEstimatorWithCache(tableARevised, cache).EstimateEqualityRows("val", "hot")
	require.Less(t, resARevised.Selectivity, 0.5, "revised sample population must not reuse stale cache entry")

	// Partition-scoped shallow copy scales TotalRows/Meta.Rows while reusing raw (matched, total) count.
	partCopy := *tableA
	partMeta := *tableA.Meta
	partMeta.Rows = 250
	partCopy.Meta = &partMeta
	partStats := *tableA.Stats
	partStats.TotalRows = 250
	partCopy.Stats = &partStats
	beforePart := cache.Stats()
	resPart := NewIndexDiveEstimatorWithCache(&partCopy, cache).EstimateEqualityRows("val", "hot")
	afterPart := cache.Stats()
	require.Equal(t, int64(250), resPart.EstimatedRows, "scaled partition copy must apply its own TotalRows")
	require.Equal(t, beforePart.Scans, afterPart.Scans, "same underlying PageSamples should reuse raw match count")

	// Capacity bound: maxEntries=2 must cap stored entries without breaking accuracy.
	bounded := NewSampleMatchCache(2)
	est := NewIndexDiveEstimatorWithCache(tableA, bounded)
	_ = est.EstimateEqualityRows("val", "hot")
	_ = est.EstimateEqualityRows("val", "k2")
	_ = est.EstimateEqualityRows("val", "k3")
	st := bounded.Stats()
	require.Equal(t, int64(1), st.SkippedDueToCap)
	require.Equal(t, int64(3), st.Scans)

	// Zero-capacity observation mode never caches but tracks scans and row comparisons.
	obs := NewSampleMatchCache(0)
	obsEst := NewIndexDiveEstimatorWithCache(tableA, obs)
	_ = obsEst.EstimateEqualityRows("val", "hot")
	_ = obsEst.EstimateEqualityRows("val", "hot")
	obsStats := obs.Stats()
	require.Equal(t, int64(2), obsStats.Scans)
	require.Equal(t, int64(4), obsStats.RowsCompared)
	require.Equal(t, int64(0), obsStats.CacheHits)
}

func TestSampleMatchCacheConcurrentRace(t *testing.T) {
	pages := []*PageSample{{PageNumber: 1, RecordCount: 50, Rows: make([]map[string]any, 50)}}
	for i := 0; i < 50; i++ {
		pages[0].Rows[i] = map[string]any{"num": int64(i % 10), "val": "v"}
	}
	info := buildSampleCacheTestTable("testdb", "t_race", pages, 5000, 200)
	cache := NewSampleMatchCache(64)

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			est := NewIndexDiveEstimatorWithCache(info, cache)
			for i := 0; i < 30; i++ {
				_ = est.EstimateEqualityRows("num", int64((id+i)%10))
				_ = est.EstimateInListRows("num", []any{int64(1), int64(2), int64(2)})
				_ = est.EstimateRangeRows("num", int64(2), int64(7), true, false)
				_, _ = cache.LookupOrComputeExistenceInt(info, "num", int64(i%5), func() (float64, bool, int64) {
					return 0.1, true, 50
				})
			}
		}(g)
	}
	wg.Wait()
	require.Greater(t, cache.Stats().CacheHits, int64(0))
}

func TestSessionSnapshotFreezeAndNilDBGuards(t *testing.T) {
	sqlDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{Logger: logger.Discard, DisableAutomaticPing: true, SkipDefaultTransaction: true})
	require.NoError(t, err)

	mock.ExpectQuery("SELECT VERSION()").WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.0.46")).RowsWillBeClosed()
	mock.ExpectQuery("SELECT cost_name, cost_value, default_value FROM mysql.server_cost").
		WillReturnRows(sqlmock.NewRows([]string{"cost_name", "cost_value", "default_value"}).
			AddRow("row_evaluate_cost", 0.15, 0.1).
			AddRow("key_compare_cost", nil, 0.05)).RowsWillBeClosed()
	mock.ExpectQuery("SELECT engine_name, cost_name, cost_value, default_value FROM mysql.engine_cost WHERE engine_name IN ('default', 'InnoDB') ORDER BY engine_name DESC").
		WillReturnRows(sqlmock.NewRows([]string{"engine_name", "cost_name", "cost_value", "default_value"}).
			AddRow("InnoDB", "io_block_read_cost", 1.25, 1.0)).RowsWillBeClosed()
	mock.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'sort_buffer_size'").
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow("sort_buffer_size", "524288")).RowsWillBeClosed()
	mock.ExpectQuery("SELECT @@optimizer_switch AS optimizer_switch, @@SESSION.max_heap_table_size AS max_heap_table_size").
		WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).
			AddRow("semijoin=on,firstmatch=off,loosescan=on,duplicateweedout=on,materialization=on", int64(33554432))).RowsWillBeClosed()

	dbCtx := NewDBContextForRequestWithVersion(context.Background(), gdb, "demo", relation.MustCanonicalizer(1), nil, util.ParseVersion("8.0.46"))
	// Also verify NewDBContext reads version once when not pre-supplied.
	_ = NewDBContext(context.Background(), gdb)

	dbCtx.FreezeOnlineSession(OnlineSessionFreezeOptions{
		CostConstants:    true,
		SortBufferSize:   true,
		OptimizerSession: true,
	})
	require.False(t, dbCtx.ValidDB(), "FreezeOnlineSession must detach live DB connection")
	require.True(t, dbCtx.HasOnlineSession(), "frozen online session must remain marked as online-sourced")

	// Repeated reads after detach must reuse frozen values with zero additional SQL queries.
	for i := 0; i < 5; i++ {
		cc := dbCtx.SessionCostConstants()
		require.True(t, cc.HasRowEvaluateCost)
		require.InDelta(t, 0.15, cc.RowEvaluateCost, 1e-12)
		require.True(t, cc.HasIOBlockReadCost)
		require.InDelta(t, 1.25, cc.IOBlockReadCost, 1e-12)

		sb, ok := dbCtx.SessionSortBufferSize()
		require.True(t, ok)
		require.Equal(t, int64(524288), sb)

		sw, live := dbCtx.SessionSemijoinSwitches()
		require.True(t, live)
		require.Zero(t, sw.SemijoinEnabled&SemijoinFirstMatch)

		heapBytes, heapLive := dbCtx.SessionMaxHeapTableSize()
		require.True(t, heapLive)
		require.Equal(t, uint64(33554432), heapBytes)
	}

	// Uncached DB reads after detach must fail cleanly without panicking.
	_, err = dbCtx.GetTableInfoWithSamples("demo", "missing_tbl")
	require.Error(t, err)
	_, err = dbCtx.GetTableInfoBase("demo", "missing_tbl")
	require.Error(t, err)

	// Cancelled context on detached DBContext preserves context.Canceled.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	dbCtx.Context = cancelCtx
	_, err = dbCtx.GetTableInfoBase("demo", "missing_tbl")
	require.ErrorIs(t, err, context.Canceled)

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestFreezeMetadataForOfflineAllowsLazyGlobalCostConfigAndIsolatesSessionSwitches(t *testing.T) {
	sqlDB, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	defer func() { _ = sqlDB.Close() }()

	gdb, err := gorm.Open(gormmysql.New(gormmysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{Logger: logger.Discard, DisableAutomaticPing: true, SkipDefaultTransaction: true})
	require.NoError(t, err)

	mock.ExpectQuery("SELECT cost_name, cost_value, default_value FROM mysql.server_cost").
		WillReturnRows(sqlmock.NewRows([]string{"cost_name", "cost_value", "default_value"}).
			AddRow("row_evaluate_cost", 10.0, 0.1)).RowsWillBeClosed()
	mock.ExpectQuery("SELECT engine_name, cost_name, cost_value, default_value FROM mysql.engine_cost WHERE engine_name IN ('default', 'InnoDB') ORDER BY engine_name DESC").
		WillReturnRows(sqlmock.NewRows([]string{"engine_name", "cost_name", "cost_value", "default_value"}).
			AddRow("InnoDB", "io_block_read_cost", 2.5, 1.0)).RowsWillBeClosed()
	mock.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'sort_buffer_size'").
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow("sort_buffer_size", "1048576")).RowsWillBeClosed()

	dbCtx := NewDBContextForRequestWithVersion(context.Background(), gdb, "demo", relation.MustCanonicalizer(1), nil, util.ParseVersion("8.0.46"))
	// Simulate pinned session release without snapshotting optimizer_switch.
	dbCtx.DetachPinnedConnection()
	require.False(t, dbCtx.ValidDB())
	require.True(t, dbCtx.HasOnlineSession())

	// Attach unpinned pool, then freeze metadata for offline compute while
	// keeping globalConfigDB for lazy single-shot global cost config reads.
	dbCtx.AttachPool(gdb)
	dbCtx.FreezeMetadataForOffline(gdb)
	require.False(t, dbCtx.ValidDB(), "metadata DB handle must be detached after FreezeMetadataForOffline")
	require.True(t, dbCtx.HasOnlineSession())

	// Table metadata DB reads are blocked.
	_, err = dbCtx.GetTableInfoBase("demo", "missing_tbl")
	require.Error(t, err)

	// Session switches were not snapshotted on the pinned conn: must NOT query
	// globalConfigDB and must return live=true with unknown bits so consumers
	// never fall back to another session's cached TableInfo.Stats.OptimizerSwitches.
	sw, live := dbCtx.SessionSemijoinSwitches()
	require.True(t, live)
	require.Zero(t, sw.SemijoinKnown)
	heapBytes, heapLive := dbCtx.SessionMaxHeapTableSize()
	require.True(t, heapLive)
	require.Zero(t, heapBytes)

	// Global cost config queries lazily at most once through globalConfigDB.
	for i := 0; i < 3; i++ {
		cc := dbCtx.SessionCostConstants()
		require.True(t, cc.HasRowEvaluateCost)
		require.InDelta(t, 10.0, cc.RowEvaluateCost, 1e-12)
		require.True(t, cc.HasIOBlockReadCost)
		require.InDelta(t, 2.5, cc.IOBlockReadCost, 1e-12)

		sb, ok := dbCtx.SessionSortBufferSize()
		require.True(t, ok)
		require.Equal(t, int64(1048576), sb)
	}

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSampleMatchCacheWithScopeIsolatesInPlaceMutations(t *testing.T) {
	pages := []*PageSample{{PageNumber: 1, RecordCount: 2, Rows: []map[string]any{
		{"val": "hot"},
		{"val": "cold"},
	}}}
	info := buildSampleCacheTestTable("db1", "t_mut", pages, 1000, 200)
	base := NewSampleMatchCache(DefaultSampleMatchCacheMaxEntries)

	scoped1 := base.WithScope("fp-v1")
	res1 := NewIndexDiveEstimatorWithCache(info, scoped1).EstimateEqualityRows("val", "hot")
	require.Equal(t, int64(500), res1.EstimatedRows)

	// Same scope hits cache.
	before := base.Stats()
	res1Again := NewIndexDiveEstimatorWithCache(info, scoped1).EstimateEqualityRows("val", "hot")
	require.Equal(t, int64(500), res1Again.EstimatedRows)
	require.Equal(t, before.Scans, base.Stats().Scans)
	require.Equal(t, before.CacheHits+1, base.Stats().CacheHits)

	// Mutate sampled row in place and evaluate under a new scope fingerprint.
	pages[0].Rows[1]["val"] = "hot"
	scoped2 := base.WithScope("fp-v2")
	res2 := NewIndexDiveEstimatorWithCache(info, scoped2).EstimateEqualityRows("val", "hot")
	require.Equal(t, int64(1000), res2.EstimatedRows, "mutated sample under new scope must recompute")
	require.Equal(t, before.Scans+1, base.Stats().Scans)
}
