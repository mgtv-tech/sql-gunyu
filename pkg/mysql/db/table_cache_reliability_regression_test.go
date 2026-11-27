package db

import (
	"context"
	"fmt"
	"math"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func buildLargeSampledTableInfo(schema, table string, rowCount int) *TableInfo {
	ti := buildTestTableInfoWithSamples(1)
	ti.Meta.Schema = schema
	ti.Meta.Name = table
	ti.Stats.Database = schema
	ti.Stats.Table = table
	ti.Stats.TotalRows = int64(rowCount)
	rows := make([]map[string]any, rowCount)
	for i := 0; i < rowCount; i++ {
		rows[i] = map[string]any{
			"id":   int64(i + 1),
			"name": fmt.Sprintf("user_%06d_payload_value", i),
		}
	}
	ti.Stats.PageSamples = []*PageSample{
		{
			PageNumber:  1,
			RecordCount: rowCount,
			Rows:        rows,
			// Leave ApproxBytes=0 so estimatePageSamplesBytes performs full estimation.
			ApproxBytes: 0,
		},
	}
	return ti
}

func TestTableInfoLayeredCache_LargeWriteDoesNotBlockSmallTableReads(t *testing.T) {
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                10 * time.Minute,
		MaxBaseEntries:         16,
		EnableSampleLayer:      true,
		SampleTTL:              5 * time.Minute,
		MaxSampleEntries:       16,
		MaxSampleBytes:         256 * 1024 * 1024,
		MaxSampledRowsPerEntry: 25000,
	})
	t.Cleanup(cache.Close)

	small := buildTestTableInfoWithSamples(2)
	small.Meta.Schema = "test"
	small.Meta.Name = "small_tbl"
	cache.SetTableInfo("test", "small_tbl", small)

	large := buildLargeSampledTableInfo("test", "large_tbl", 20000)
	// Warm up once so any one-time initialization happens outside measurement.
	cache.SetTableInfo("test", "large_tbl", large)

	var stop atomic.Bool
	var writes atomic.Int64
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for !stop.Load() {
			cache.SetTableInfo("test", "large_tbl", large)
			writes.Add(1)
		}
	}()

	// Wait until at least one concurrent write is underway, then measure reads
	// continuously until at least 10 large 20k-row writes have completed so reads
	// genuinely overlap many write publications.
	require.Eventually(t, func() bool { return writes.Load() >= 1 }, 5*time.Second, time.Millisecond)

	latencies := make([]time.Duration, 0, 4096)
	smallKey := cache.relationKey("test", "small_tbl").Encode()
	for len(latencies) < 2000 || writes.Load() < 10 {
		start := time.Now()
		borrowed := cache.borrowSampledTableInfo(smallKey, start)
		elapsed := time.Since(start)
		require.NotNil(t, borrowed)
		latencies = append(latencies, elapsed)
		if len(latencies) >= 50000 {
			break
		}
	}
	stop.Store(true)
	<-writerDone

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p99 := latencies[int(float64(len(latencies))*0.99)]
	t.Logf("small-table read latency during continuous 20k-row writes (writes=%d, reads=%d): p50=%v p99=%v max=%v",
		writes.Load(), len(latencies), latencies[len(latencies)/2], p99, latencies[len(latencies)-1])

	// With cloning and weight estimation outside writeMu, small-table reads
	// should stay well below 1ms even while 20k-row writes run continuously
	// (previously P99 spiked to 4-6ms+ because clone + reflection ran under writeMu).
	assert.Less(t, p99, 2*time.Millisecond, "small-table read P99 must not be blocked by 20k-row write cloning/estimation")

	// Verify byte budget accounting matches estimatePageSamplesBytes and
	// ApproxBytes on stored samples remains 0 (not mutated by weight estimation).
	expectedBytes := estimatePageSamplesBytes(small.Stats.PageSamples) + estimatePageSamplesBytes(large.Stats.PageSamples)
	assert.Equal(t, expectedBytes, cache.samples.Stats().UsedBytes)
	gotLarge, ok := cache.GetTableInfo("test", "large_tbl")
	require.True(t, ok)
	require.Len(t, gotLarge.Stats.PageSamples, 1)
	assert.Zero(t, gotLarge.Stats.PageSamples[0].ApproxBytes)
}

func expectBaseMetaOnlyQueries(mock sqlmock.Sqlmock, schema, table string, rows int64, cols []string) {
	createTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"table_catalog", "table_schema", "table_name", "table_type",
			"engine", "version", "row_format", "table_rows",
			"avg_row_length", "data_length", "max_data_length", "index_length",
			"data_free", "auto_increment", "create_time", "update_time",
			"check_time", "table_collation", "checksum", "create_options",
			"table_comment",
		}).AddRow("def", schema, table, "BASE TABLE",
			"InnoDB", 10, "Dynamic", rows,
			100, rows*100, 0, rows*50,
			0, nil, createTime, nil,
			nil, "utf8mb4_general_ci", nil, "",
			""))
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).AddRow(nil, nil, nil, nil, nil, rows, rows*100, rows*50))

	colRows := sqlmock.NewRows([]string{
		"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
		"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
		"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
		"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
		"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
		"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
		"GENERATION_EXPRESSION",
	})
	for i, c := range cols {
		keyFlag := ""
		if i == 0 {
			keyFlag = "PRI"
		}
		colRows.AddRow("def", schema, table, c,
			i+1, nil, false, "bigint",
			nil, nil, 19, 0, nil,
			nil, nil, "bigint(20)",
			keyFlag, "", "select,insert,update", "",
			nil)
	}
	mock.ExpectQuery("SELECT.*FROM information_schema.columns").
		WithArgs(schema, table).
		WillReturnRows(colRows)
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", cols[0], true, true, 1, rows))
	mock.ExpectQuery(`SHOW CREATE TABLE`).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(table, "CREATE TABLE `"+table+"` (`id` bigint PRIMARY KEY)"))
}

func TestSlowSamplingUpgradeDoesNotOverwriteRefreshedBaseAfterExpiryOrLRU(t *testing.T) {
	t.Run("after base TTL expiry and fresh reload by request B", func(t *testing.T) {
		shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                80 * time.Millisecond,
			MaxBaseEntries:         8,
			EnableSampleLayer:      true,
			SampleTTL:              80 * time.Millisecond,
			MaxSampleEntries:       8,
			MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		})
		t.Cleanup(shared.Close)

		// 1. Seed old schema S1 via GetTableInfoBase (through normal load path, gen=0).
		gormDB1, mock1 := newMockDB(t)
		expectBaseMetaOnlyQueries(mock1, "test_db", "orders", 1000, []string{"id", "old_col"})
		ctxSeed := NewDBContextForRequestWithVersion(context.Background(), gormDB1, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctxSeed, "test_db")
		s1, err := ctxSeed.GetTableInfoBase("test_db", "orders")
		require.NoError(t, err)
		require.Equal(t, []string{"id", "old_col"}, s1.GetColumnNamesL())
		require.NoError(t, mock1.ExpectationsWereMet())

		// 2. Request A starts slow sampling upgrade based on S1.
		gormDBA, mockA := newMockDB(t)
		samplingStarted := make(chan struct{})
		// CollectTableStatsByTableMetaWithHistogramConfig starts with MIN/MAX sampling...
		mockA.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
			WillDelayFor(140 * time.Millisecond).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))
		mockA.ExpectQuery(`FROM information_schema\.column_statistics`).
			WithArgs("test_db", "orders").
			WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
		mockA.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
			WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
				AddRow("innodb_buffer_pool_size", "268435456").
				AddRow("innodb_page_size", "16384"))
		mockA.ExpectQuery(`SELECT @@join_buffer_size`).
			WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
		mockA.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
			WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
		mockA.ExpectQuery(`SELECT @@optimizer_switch`).
			WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("semijoin=on", uint64(16777216)))

		ctxA := NewDBContextForRequestWithVersion(context.Background(), gormDBA, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctxA, "test_db")

		type resA struct {
			info *TableInfo
			err  error
		}
		doneA := make(chan resA, 1)
		go func() {
			close(samplingStarted)
			info, err := ctxA.GetTableInfoWithSamples("test_db", "orders")
			doneA <- resA{info: info, err: err}
		}()
		<-samplingStarted

		// 3. Wait for S1 to expire (> 80ms) while A is blocked in MIN/MAX (140ms),
		// then Request B loads refreshed schema S2 (with new_col, live until ~180ms) into shared cache.
		time.Sleep(100 * time.Millisecond)
		gormDBB, mockB := newMockDB(t)
		expectBaseMetaOnlyQueries(mockB, "test_db", "orders", 2000, []string{"id", "old_col", "new_col"})
		ctxB := NewDBContextForRequestWithVersion(context.Background(), gormDBB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctxB, "test_db")
		s2, err := ctxB.GetTableInfoBase("test_db", "orders")
		require.NoError(t, err)
		require.Equal(t, []string{"id", "old_col", "new_col"}, s2.GetColumnNamesL())
		require.NoError(t, mockB.ExpectationsWereMet())

		// 4. Wait for slow Request A to finish (~140ms, while S2 is still live);
		// it must NOT overwrite S2 in shared cache.
		outA := <-doneA
		require.NoError(t, outA.err)
		require.NoError(t, mockA.ExpectationsWereMet())

		cached, ok := shared.getTableInfoWithDetail(shared.relationKey("test_db", "orders").Encode(), time.Now(), tableInfoDetailBase)
		require.True(t, ok, "refreshed S2 must still be live in shared cache")
		assert.Equal(t, []string{"id", "old_col", "new_col"}, cached.GetColumnNamesL(),
			"slow sampling on expired S1 must not overwrite refreshed S2 in shared cache")
		assert.Equal(t, int64(2000), cached.Meta.Rows)
		assert.Zero(t, outA.info.sampleRevision, "rejected stale upgrade must not claim cached sampleRevision")
	})

	t.Run("after base LRU eviction and fresh reload by request B", func(t *testing.T) {
		shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                10 * time.Minute,
			MaxBaseEntries:         2, // tiny capacity so 2 other tables evict target
			EnableSampleLayer:      true,
			SampleTTL:              5 * time.Minute,
			MaxSampleEntries:       8,
			MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		})
		t.Cleanup(shared.Close)

		// 1. Seed old schema S1 for target via GetTableInfoBase (gen=0).
		gormDB1, mock1 := newMockDB(t)
		expectBaseMetaOnlyQueries(mock1, "test_db", "target", 1000, []string{"id", "old_col"})
		ctxSeed := NewDBContextForRequestWithVersion(context.Background(), gormDB1, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctxSeed, "test_db")
		_, err := ctxSeed.GetTableInfoBase("test_db", "target")
		require.NoError(t, err)
		require.NoError(t, mock1.ExpectationsWereMet())

		// 2. Request A starts slow sampling upgrade on S1.
		gormDBA, mockA := newMockDB(t)
		mockA.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60target\x60`).
			WillDelayFor(100 * time.Millisecond).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))
		mockA.ExpectQuery(`FROM information_schema\.column_statistics`).
			WithArgs("test_db", "target").
			WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
		mockA.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
			WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
				AddRow("innodb_buffer_pool_size", "268435456").
				AddRow("innodb_page_size", "16384"))
		mockA.ExpectQuery(`SELECT @@join_buffer_size`).
			WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
		mockA.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
			WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
		mockA.ExpectQuery(`SELECT @@optimizer_switch`).
			WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("semijoin=on", uint64(16777216)))

		ctxA := NewDBContextForRequestWithVersion(context.Background(), gormDBA, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctxA, "test_db")

		type resA struct {
			info *TableInfo
			err  error
		}
		doneA := make(chan resA, 1)
		go func() {
			info, err := ctxA.GetTableInfoWithSamples("test_db", "target")
			doneA <- resA{info: info, err: err}
		}()

		// Give A time to read baseHint S1 and enter MIN/MAX delay.
		time.Sleep(30 * time.Millisecond)

		// 3. Evict target (S1) from base cache via LRU by loading 2 other tables.
		for _, other := range []string{"other_1", "other_2"} {
			gdb, mk := newMockDB(t)
			expectBaseMetaOnlyQueries(mk, "test_db", other, 500, []string{"id"})
			c := NewDBContextForRequestWithVersion(context.Background(), gdb, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
			seedLocalSchema(c, "test_db")
			_, err := c.GetTableInfoBase("test_db", other)
			require.NoError(t, err)
			require.NoError(t, mk.ExpectationsWereMet())
		}

		// 4. Request B reloads target with new schema S2 (3 columns).
		gormDBB, mockB := newMockDB(t)
		expectBaseMetaOnlyQueries(mockB, "test_db", "target", 2000, []string{"id", "old_col", "added_col"})
		ctxB := NewDBContextForRequestWithVersion(context.Background(), gormDBB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctxB, "test_db")
		s2, err := ctxB.GetTableInfoBase("test_db", "target")
		require.NoError(t, err)
		require.Equal(t, []string{"id", "old_col", "added_col"}, s2.GetColumnNamesL())
		require.NoError(t, mockB.ExpectationsWereMet())

		// 5. Slow Request A finishes; shared cache must retain S2 (not overwritten by S1).
		outA := <-doneA
		require.NoError(t, outA.err)
		require.NoError(t, mockA.ExpectationsWereMet())

		cached, ok := shared.GetTableInfo("test_db", "target")
		require.True(t, ok)
		assert.Equal(t, []string{"id", "old_col", "added_col"}, cached.GetColumnNamesL(),
			"slow sampling on LRU-evicted S1 must not overwrite refreshed S2 in shared cache")
		assert.Equal(t, int64(2000), cached.Meta.Rows)
		assert.Zero(t, outA.info.sampleRevision)
	})

	t.Run("counterexample: valid upgrade when base version still matches succeeds and preserves expiry", func(t *testing.T) {
		shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                10 * time.Minute,
			MaxBaseEntries:         8,
			EnableSampleLayer:      true,
			SampleTTL:              5 * time.Minute,
			MaxSampleEntries:       8,
			MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		})
		t.Cleanup(shared.Close)

		gormDB, mock := newMockDB(t)
		expectBaseMetaOnlyQueries(mock, "test_db", "orders", 1000, []string{"id", "status"})
		// Same request loads base, then upgrades via GetTableInfoWithSamples using matching baseVersion.
		mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(nil, nil))
		mock.ExpectQuery(`FROM information_schema\.column_statistics`).
			WithArgs("test_db", "orders").
			WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
		mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
			WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
				AddRow("innodb_buffer_pool_size", "268435456").
				AddRow("innodb_page_size", "16384"))
		mock.ExpectQuery(`SELECT @@join_buffer_size`).
			WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
		mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
			WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
		mock.ExpectQuery(`SELECT @@optimizer_switch`).
			WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("semijoin=on", uint64(16777216)))

		ctx := NewDBContextForRequestWithVersion(context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
		seedLocalSchema(ctx, "test_db")

		baseInfo, err := ctx.GetTableInfoBase("test_db", "orders")
		require.NoError(t, err)
		require.NotZero(t, baseInfo.baseVersion)

		key := shared.relationKey("test_db", "orders").Encode()
		beforeEntry, ok := shared.base.PeekEntry(key, time.Now())
		require.True(t, ok)

		upgraded, err := ctx.GetTableInfoWithSamples("test_db", "orders")
		require.NoError(t, err)
		require.NotNil(t, upgraded.Stats)
		assert.NotZero(t, upgraded.sampleRevision, "matching baseVersion upgrade must publish into shared cache")
		assert.Equal(t, baseInfo.baseVersion, upgraded.baseVersion)

		afterEntry, ok := shared.base.PeekEntry(key, time.Now())
		require.True(t, ok)
		assert.Equal(t, beforeEntry.ExpiresAt, afterEntry.ExpiresAt, "matching baseVersion upgrade must preserve original BaseTTL expiry")
		assert.Equal(t, baseInfo.baseVersion, afterEntry.Value.baseVersion)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejected stale upgrade leaves newer snapshot samples intact", func(t *testing.T) {
		shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                10 * time.Minute,
			MaxBaseEntries:         8,
			EnableSampleLayer:      true,
			SampleTTL:              5 * time.Minute,
			MaxSampleEntries:       8,
			MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		})
		t.Cleanup(shared.Close)

		key := shared.relationKey("test_db", "orders")
		s1 := buildTestTableInfoWithSamples(5)
		s1.Stats = nil
		s1Res := shared.setTableInfoMonotonic(key, s1, 0, tableBaseUpgradePolicy{})
		require.NotZero(t, s1Res.baseVersion)

		// Replace with fresh S2 (stats + samples) via fresh non-upgrade load (gen stays 0, baseVersion advances).
		s2 := buildTestTableInfoWithSamples(10)
		s2.Meta.Rows = 2000
		s2Res := shared.setTableInfoMonotonic(key, s2, 0, tableBaseUpgradePolicy{})
		require.NotZero(t, s2Res.baseVersion)
		require.NotEqual(t, s1Res.baseVersion, s2Res.baseVersion)
		require.NotZero(t, s2Res.sampleRevision)

		// Delayed stale upgrade referencing s1BaseVer must be rejected and must NOT delete S2's samples.
		staleUpgrade := buildTestTableInfoWithSamples(20)
		staleUpgrade.Meta.Rows = 1000
		staleRes := shared.setTableInfoMonotonic(key, staleUpgrade, 0, tableBaseUpgradePolicy{
			preserveBaseExpiry:  true,
			expectedBaseVersion: s1Res.baseVersion,
			enforceBaseVersion:  true,
		})
		assert.Zero(t, staleRes.baseVersion)
		assert.Zero(t, staleRes.sampleRevision)
		assert.Nil(t, staleRes.storedPages)

		got, ok := shared.GetTableInfoByKey(key)
		require.True(t, ok)
		assert.Equal(t, int64(2000), got.Meta.Rows)
		assert.Equal(t, s2Res.sampleRevision, got.sampleRevision)
		assert.True(t, got.HasPageSamples(), "rejected stale upgrade must not delete newer snapshot's samples")
	})
}

func TestZeroPageSampledVirtualIndexFallsBackToColumnStatsInSharedCache(t *testing.T) {
	shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
	})
	t.Cleanup(shared.Close)

	// Build a table with 1,000 rows, column "code" with 1,000 distinct values,
	// sampling completed cleanly (samplesCollected=true) but 0 sample pages.
	colMeta := &TableColumnMeta{Name: "code", NameL: "code", DataType: "varchar", CharacterMaximumLength: 32, CharacterOctetLength: 32}
	colB := &TableColumnMeta{Name: "tenant_id", NameL: "tenant_id", DataType: "bigint"}
	colMap := collections.NewMap[string, *TableColumnMeta]()
	colMap.Set("code", colMeta)
	colMap.Set("tenant_id", colB)
	meta := &TableMeta{
		Schema:    "test",
		Name:      "items",
		Rows:      1000,
		Columns:   []*TableColumnMeta{colMeta, colB},
		ColumnMap: colMap,
		Indexes:   collections.NewMap[string, *TableIndexMeta](),
	}
	codeStats := &ColumnStats{Name: "code", DataType: "varchar", DistinctCount: 1000}
	tenantStats := &ColumnStats{Name: "tenant_id", DataType: "bigint", DistinctCount: 10}
	statsCols := collections.NewMap[string, *ColumnStats]()
	statsCols.Set("code", codeStats)
	statsCols.Set("tenant_id", tenantStats)
	stats := &TableStats{
		Database:         "test",
		Table:            "items",
		TotalRows:        1000,
		TotalPages:       20,
		RowsPerPage:      50,
		Columns:          []*ColumnStats{codeStats, tenantStats},
		columnsMap:       statsCols,
		PageSamples:      nil,
		samplesCollected: true,
	}
	seed := buildTableInfo(meta, stats, nil, []*TableColumnInfo{
		{Meta: colMeta, Stats: codeStats},
		{Meta: colB, Stats: tenantStats},
	}, nil)
	shared.SetTableInfo("test", "items", seed)

	dbCtx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		nil, "test", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
	)
	borrowed, err := dbCtx.GetTableInfoForAnalysis("test", "items")
	require.NoError(t, err)
	require.NotNil(t, borrowed)
	assert.False(t, borrowed.HasPageSamples())
	assert.True(t, borrowed.hasSampledDetail(), "samplesCollected marker must be retained to prevent re-sampling")
	assert.NotZero(t, borrowed.sampleRevision)

	// Single-column virtual index: ordinary path vs shared-cache analysis path must agree (1000, 3).
	ordinary, err := borrowed.BuildVirtualIndex("items", []string{"code"}, false)
	require.NoError(t, err)
	require.Equal(t, int64(1000), ordinary.Statistics.Cardinality)
	require.Equal(t, int64(3), ordinary.Statistics.LeafPages)

	analysisIdx, err := dbCtx.BuildAnalysisVirtualIndex(borrowed, "items", []string{"code"}, false)
	require.NoError(t, err)
	assert.Equal(t, ordinary.Statistics.Cardinality, analysisIdx.Statistics.Cardinality,
		"shared-cache BuildAnalysisVirtualIndex must fall back to column stats on zero-page samples")
	assert.Equal(t, ordinary.Statistics.LeafPages, analysisIdx.Statistics.LeafPages,
		"shared-cache BuildAnalysisVirtualIndex must estimate leaf pages from column stats on zero-page samples")
	assert.Equal(t, ordinary, analysisIdx)
	assert.Zero(t, shared.virtualIndexStats.Stats().Entries, "zero-page fallback must not pollute virtualIndexStats cache")

	// Qualifying variant: composite index on zero-page sampled table.
	ordinaryComp, err := borrowed.BuildVirtualIndex("items", []string{"tenant_id", "code"}, false)
	require.NoError(t, err)
	analysisComp, err := dbCtx.BuildAnalysisVirtualIndex(borrowed, "items", []string{"tenant_id", "code"}, false)
	require.NoError(t, err)
	assert.Equal(t, ordinaryComp, analysisComp)
	assert.Zero(t, shared.virtualIndexStats.Stats().Entries)

	// Counterexample: when non-empty PageSamples ARE present, BuildAnalysisVirtualIndex
	// still uses sample-based estimation and populates/hits virtualIndexStats.
	withSamples := buildTestTableInfoWithSamples(4)
	withSamples.Meta.Schema = "test"
	withSamples.Meta.Name = "sampled_items"
	shared.SetTableInfo("test", "sampled_items", withSamples)
	borrowedSampled, err := dbCtx.GetTableInfoForAnalysis("test", "sampled_items")
	require.NoError(t, err)
	require.True(t, borrowedSampled.HasPageSamples())
	idx1, err := dbCtx.BuildAnalysisVirtualIndex(borrowedSampled, "sampled_items", []string{"id", "name"}, false)
	require.NoError(t, err)
	idx2, err := dbCtx.BuildAnalysisVirtualIndex(borrowedSampled, "sampled_items", []string{"id", "name"}, false)
	require.NoError(t, err)
	assert.Equal(t, idx1, idx2)
	assert.Equal(t, 1, shared.virtualIndexStats.Stats().Entries)
	assert.EqualValues(t, 1, shared.virtualIndexStats.Stats().Hits)
}

type customUnexportedMapPayload struct {
	hidden map[int]string
}

type customUnexportedBytesPayload struct {
	raw []byte
}

type customUnexportedPtrMapPayload struct {
	hidden map[*int]string
}

type unexportedStructKey struct {
	id  int
	tag string
}

type customUnexportedComplexMapsPayload struct {
	structKeys map[unexportedStructKey]string
	floatKeys  map[float64]string
	anyKeys    map[any]string
}

func TestEstimatePageSamplesAndCacheWrite_OpaqueCustomTypesContract(t *testing.T) {
	newTestCache := func(t *testing.T) *TableInfoLayeredCache {
		t.Helper()
		cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                5 * time.Minute,
			MaxBaseEntries:         8,
			EnableSampleLayer:      true,
			SampleTTL:              2 * time.Minute,
			MaxSampleEntries:       8,
			MaxSampleBytes:         64 * 1024 * 1024,
			MaxSampledRowsPerEntry: 1000,
		})
		t.Cleanup(cache.Close)
		return cache
	}

	t.Run("unexported map[int]string degrades to base-only without panic or deadlock", func(t *testing.T) {
		cache := newTestCache(t)

		m := make(map[int]string, 24)
		for i := 0; i < 24; i++ {
			m[i] = fmt.Sprintf("val_%02d", i)
		}
		ti := buildTestTableInfoWithSamples(1)
		ti.Stats.PageSamples[0].ApproxBytes = 0
		ti.Stats.PageSamples[0].Rows = []map[string]any{
			{"id": 1, "payload": customUnexportedMapPayload{hidden: m}},
		}

		// Must not panic and must not leave writeMu locked.
		require.NotPanics(t, func() {
			cache.SetTableInfo("test", "unexported_map", ti)
		})

		est1, ok1 := estimatePageSamplesBytesChecked(ti.Stats.PageSamples)
		est2, ok2 := estimatePageSamplesBytesChecked(ti.Stats.PageSamples)
		assert.False(t, ok1, "opaque custom struct with ApproxBytes==0 must be flagged unsupported")
		assert.False(t, ok2)
		assert.Greater(t, est1, int64(0))
		assert.Equal(t, est1, est2, "fallback estimation over opaque types must remain deterministic")

		// Cache must remain responsive, keep base+stats, and reject sample-layer storage.
		done := make(chan struct{})
		go func() {
			defer close(done)
			got, ok := cache.GetTableInfo("test", "unexported_map")
			assert.True(t, ok)
			require.NotNil(t, got)
			require.NotNil(t, got.Stats)
			assert.Equal(t, int64(1000), got.Stats.TotalRows)
			assert.Empty(t, got.Stats.PageSamples, "opaque custom payload without ApproxBytes must not be stored in sample layer")
			assert.Zero(t, got.sampleRevision)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("cache deadlocked after SetTableInfo with unexported map[int]string")
		}
		assert.Zero(t, cache.samples.Stats().Entries)
	})

	t.Run("unexported []byte custom struct rejected when ApproxBytes==0 and accepted when ApproxBytes>0", func(t *testing.T) {
		cache := newTestCache(t)
		ti := buildTestTableInfoWithSamples(1)
		ti.Stats.PageSamples[0].ApproxBytes = 0
		ti.Stats.PageSamples[0].Rows = []map[string]any{
			{"id": 1, "payload": customUnexportedBytesPayload{raw: make([]byte, 256)}},
		}

		var est int64
		var supported bool
		require.NotPanics(t, func() {
			est, supported = estimatePageSamplesBytesChecked(ti.Stats.PageSamples)
		})
		assert.False(t, supported)
		assert.Greater(t, est, int64(0))

		cache.SetTableInfo("test", "opaque_bytes", ti)
		got, ok := cache.GetTableInfo("test", "opaque_bytes")
		require.True(t, ok)
		assert.Empty(t, got.Stats.PageSamples)
		assert.Zero(t, cache.samples.Stats().Entries)

		// Qualifying variant: explicit ApproxBytes > 0 is honored as-is.
		tiWithBytes := buildTestTableInfoWithSamples(1)
		tiWithBytes.Stats.PageSamples[0].ApproxBytes = 512
		tiWithBytes.Stats.PageSamples[0].Rows = []map[string]any{
			{"id": 1, "payload": customUnexportedBytesPayload{raw: make([]byte, 256)}},
		}
		cache.SetTableInfo("test", "opaque_bytes_explicit", tiWithBytes)
		gotExplicit, ok := cache.GetTableInfo("test", "opaque_bytes_explicit")
		require.True(t, ok)
		require.Len(t, gotExplicit.Stats.PageSamples, 1)
		assert.Equal(t, int64(512), cache.samples.Stats().UsedBytes)
	})

	t.Run("unexported map[*int]string and complex maps fail closed deterministically", func(t *testing.T) {
		m := make(map[*int]string, 24)
		for i := 0; i < 24; i++ {
			v := i
			m[&v] = fmt.Sprintf("ptr_val_%02d", i)
		}
		sm := make(map[unexportedStructKey]string, 20)
		fm := make(map[float64]string, 20)
		am := make(map[any]string, 20)
		fm[math.NaN()] = "nan_val"
		am[nil] = "nil_val"
		am[true] = "bool_val"
		for i := 0; i < 20; i++ {
			sm[unexportedStructKey{id: i, tag: fmt.Sprintf("t%d", i)}] = fmt.Sprintf("sv_%d", i)
			fm[float64(i)*0.5] = fmt.Sprintf("fv_%d", i)
			if i%2 == 0 {
				am[i] = fmt.Sprintf("iv_%d", i)
			} else {
				am[fmt.Sprintf("k_%d", i)] = fmt.Sprintf("strv_%d", i)
			}
		}
		ti := buildTestTableInfoWithSamples(1)
		ti.Stats.PageSamples[0].ApproxBytes = 0
		ti.Stats.PageSamples[0].Rows = []map[string]any{
			{
				"id":      1,
				"ptrs":    customUnexportedPtrMapPayload{hidden: m},
				"complex": customUnexportedComplexMapsPayload{structKeys: sm, floatKeys: fm, anyKeys: am},
			},
		}
		var est1, est2 int64
		var ok1, ok2 bool
		require.NotPanics(t, func() {
			est1, ok1 = estimatePageSamplesBytesChecked(ti.Stats.PageSamples)
			est2, ok2 = estimatePageSamplesBytesChecked(ti.Stats.PageSamples)
		})
		assert.False(t, ok1)
		assert.False(t, ok2)
		assert.Greater(t, est1, int64(0))
		assert.Equal(t, est1, est2)
	})

	t.Run("opaque value hidden past sampled keys in large map[string]any or cyclic map is rejected", func(t *testing.T) {
		cache := newTestCache(t)

		largeMap := make(map[string]any, 24)
		for i := 0; i < 23; i++ {
			largeMap[fmt.Sprintf("a_%02d", i)] = "ok"
		}
		// Sorts after the first 16 keys ("a_00".."a_15").
		largeMap["z_opaque"] = customUnexportedBytesPayload{raw: []byte("hidden")}

		tiHidden := buildTestTableInfoWithSamples(1)
		tiHidden.Stats.PageSamples[0].ApproxBytes = 0
		tiHidden.Stats.PageSamples[0].Rows = []map[string]any{{"id": 1, "doc": largeMap}}
		_, supported := estimatePageSamplesBytesChecked(tiHidden.Stats.PageSamples)
		assert.False(t, supported, "opaque value past key #16 must still be detected")

		cache.SetTableInfo("test", "hidden_opaque", tiHidden)
		gotHidden, ok := cache.GetTableInfo("test", "hidden_opaque")
		require.True(t, ok)
		assert.Empty(t, gotHidden.Stats.PageSamples)

		// Cyclic map[string]any must be rejected before clonePageSamples can recurse infinitely.
		cyclic := map[string]any{"k": "v"}
		cyclic["self"] = cyclic
		tiCyclic := buildTestTableInfoWithSamples(1)
		tiCyclic.Stats.PageSamples[0].ApproxBytes = 0
		tiCyclic.Stats.PageSamples[0].Rows = []map[string]any{{"id": 1, "doc": cyclic}}
		require.NotPanics(t, func() {
			cache.SetTableInfo("test", "cyclic_map", tiCyclic)
		})
		gotCyclic, ok := cache.GetTableInfo("test", "cyclic_map")
		require.True(t, ok)
		assert.Empty(t, gotCyclic.Stats.PageSamples)
	})

	t.Run("first-class nested []byte inside map[string]any and []any is measured and cached", func(t *testing.T) {
		cache := newTestCache(t)
		ti := buildTestTableInfoWithSamples(1)
		ti.Stats.PageSamples[0].ApproxBytes = 0
		ti.Stats.PageSamples[0].Rows = []map[string]any{
			{
				"id": int64(1),
				"ts": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
				"nested": map[string]any{
					"raw":   make([]byte, 512),
					"items": []any{"hello", make([]byte, 256), nil, true, float64(3.14)},
				},
			},
		}
		est, supported := estimatePageSamplesBytesChecked(ti.Stats.PageSamples)
		assert.True(t, supported)
		assert.GreaterOrEqual(t, est, int64(512+256))

		cache.SetTableInfo("test", "first_class_nested", ti)
		got, ok := cache.GetTableInfo("test", "first_class_nested")
		require.True(t, ok)
		require.Len(t, got.Stats.PageSamples, 1)
		assert.Equal(t, est, cache.samples.Stats().UsedBytes)
	})
}
