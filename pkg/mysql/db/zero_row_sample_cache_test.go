package db

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/internal/analysisctx"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func expectFullTableMetaQueries(mock sqlmock.Sqlmock, schema, table string, rows int64, pkCol, pkType, pkColType string) {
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
	mock.ExpectQuery("SELECT.*FROM information_schema.columns").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
			"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
			"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
			"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
			"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
			"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
			"GENERATION_EXPRESSION",
		}).AddRow("def", schema, table, pkCol,
			1, nil, false, pkType,
			36, 144, nil, nil, nil,
			"utf8mb4", "utf8mb4_general_ci", pkColType,
			"PRI", "", "select,insert,update", "",
			nil))
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", pkCol, true, true, 1, rows))
	mock.ExpectQuery(`SELECT @@innodb_page_size`).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_page_size"}).AddRow(int64(16384)))
	mock.ExpectQuery(`SELECT @@innodb_fill_factor`).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_fill_factor"}).AddRow(int64(100)))
	mock.ExpectQuery(`SELECT\s+AVG_ROW_LENGTH,\s+DATA_LENGTH,\s+TABLE_ROWS\s+FROM INFORMATION_SCHEMA\.TABLES`).
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{"AVG_ROW_LENGTH", "DATA_LENGTH", "TABLE_ROWS"}).AddRow(int64(100), rows*100, rows))
}

func expectPostSamplingStatsQueries(mock sqlmock.Sqlmock, schema, table string) {
	mock.ExpectQuery(`FROM information_schema\.column_statistics`).
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
	mock.ExpectQuery(`SELECT @@innodb_buffer_pool_size`).
		WillReturnRows(sqlmock.NewRows([]string{"@@innodb_buffer_pool_size"}).AddRow(int64(268435456)))
	mock.ExpectQuery(`SELECT @@join_buffer_size`).
		WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
	mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
		WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
	mock.ExpectQuery(`SELECT @@optimizer_switch`).
		WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("semijoin=on", uint64(16777216)))
	mock.ExpectQuery(`SHOW CREATE TABLE`).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(table, "CREATE TABLE `"+table+"` (`id` varchar(36) PRIMARY KEY)"))
}

func seedLocalSchema(dbCtx *DBContext, schema string) {
	dbCtx.schemaCache.Set(schema, &schemaCachedInfo{
		meta:   &SchemaMeta{Name: schema},
		tables: collections.NewMap[string, *tableCachedInfo](),
	})
}

func TestZeroRowOffsetDegradationCachesAcrossRepeatedAnalysisAndSampleCalls(t *testing.T) {
	for _, tc := range []struct {
		name        string
		enableCache bool
		enableLayer bool
		useAnalysis bool
	}{
		{name: "shared_cache_analysis_borrowed", enableCache: true, enableLayer: true, useAnalysis: true},
		{name: "shared_cache_ordinary_samples", enableCache: true, enableLayer: true, useAnalysis: false},
		{name: "shared_cache_sample_layer_disabled_analysis", enableCache: true, enableLayer: false, useAnalysis: true},
		{name: "no_shared_cache_request_local_only", enableCache: false, enableLayer: false, useAnalysis: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gormDB, mock := newMockDB(t)
			var shared *TableInfoLayeredCache
			if tc.enableCache {
				shared = NewTableInfoLayeredCache(&TableInfoCacheConfig{
					BaseTTL:                30 * time.Minute,
					MaxBaseEntries:         8,
					EnableSampleLayer:      tc.enableLayer,
					SampleTTL:              10 * time.Minute,
					MaxSampleEntries:       8,
					MaxSampledRowsPerEntry: DefaultMaxSampledRows,
				})
				t.Cleanup(shared.Close)
			}

			// Exactly ONE full collection should happen for a large VARCHAR/UUID-PK table
			// whose OFFSET sampling degrades cleanly to (nil, nil).
			expectFullTableMetaQueries(mock, "test_db", "uuid_events", int64(DefaultMaxSampledRows)+5000, "uuid_pk", "varchar", "varchar(36)")
			expectPostSamplingStatsQueries(mock, "test_db", "uuid_events")

			reqCtx := context.Background()
			if tc.useAnalysis {
				reqCtx = analysisctx.WithSharedSamples(reqCtx)
			}
			canon := relation.MustCanonicalizer(1)
			if shared != nil {
				canon = shared.Canonicalizer()
			}
			dbCtx := NewDBContextForRequestWithVersion(reqCtx, gormDB, "test_db", canon, shared, util.ParseVersion("8.0.36"))
			seedLocalSchema(dbCtx, "test_db")

			fetch := func(ctx *DBContext) (*TableInfo, error) {
				if tc.useAnalysis {
					return ctx.GetTableInfoForAnalysis("test_db", "uuid_events")
				}
				return ctx.GetTableInfoWithSamples("test_db", "uuid_events")
			}

			first, err := fetch(dbCtx)
			require.NoError(t, err)
			require.NotNil(t, first)
			require.NotNil(t, first.Stats)
			assert.False(t, first.HasPageSamples(), "degraded zero-row sampling must not fabricate raw PageSamples")
			assert.Empty(t, first.Stats.PageSamples)

			// Repeated lookups within the same request (as in global candidate index search)
			// must all hit cache without issuing any additional SQL.
			for i := 0; i < 12; i++ {
				again, err := fetch(dbCtx)
				require.NoError(t, err)
				require.NotNil(t, again)
				require.Same(t, first, again, "repeated lookup #%d in same request must hit cache", i+1)
			}

			// When shared sample layer is enabled, a brand-new request sharing tableCache
			// must also hit cache with zero SQL queries.
			if tc.enableCache && tc.enableLayer {
				if tc.useAnalysis {
					require.NotZero(t, first.sampleRevision)
					key := dbCtx.RelationKey("test_db", "uuid_events")
					fp, cacheable, ok := dbCtx.PrecomputedSnapshotFingerprint(key, first)
					assert.True(t, ok)
					assert.True(t, cacheable)
					wantFP, wantCacheable := ComputeTableInfoFingerprint(context.Background(), first)
					assert.True(t, wantCacheable)
					assert.Equal(t, wantFP, fp)
				}

				secondReq := NewDBContextForRequestWithVersion(reqCtx, gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"))
				seedLocalSchema(secondReq, "test_db")
				fromShared, err := fetch(secondReq)
				require.NoError(t, err)
				require.NotNil(t, fromShared)
				require.NotNil(t, fromShared.Stats)
				assert.False(t, fromShared.HasPageSamples())
				assert.NotZero(t, fromShared.sampleRevision)
			}

			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestSparseBigintZeroRowSamplingCachesAcrossRepeatedLookups(t *testing.T) {
	gormDB, mock := newMockDB(t)
	shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
	})
	t.Cleanup(shared.Close)

	// Qualifying variant: sparse BIGINT PK where MIN/MAX succeeds but all 20 random
	// sampling windows return 0 rows, degrading cleanly to (nil, nil).
	expectFullTableMetaQueries(mock, "test_db", "sparse_orders", 50000, "id", "bigint", "bigint(20)")
	mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60sparse_orders\x60`).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(10_000_000_000)))
	for range MySQL80SamplePages {
		mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60sparse_orders\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
	}
	expectPostSamplingStatsQueries(mock, "test_db", "sparse_orders")

	ctx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
	)
	seedLocalSchema(ctx, "test_db")

	first, err := ctx.GetTableInfoForAnalysis("test_db", "sparse_orders")
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, first.Stats)
	assert.False(t, first.HasPageSamples())
	assert.NotZero(t, first.sampleRevision)

	for range 10 {
		again, err := ctx.GetTableInfoForAnalysis("test_db", "sparse_orders")
		require.NoError(t, err)
		require.Same(t, first, again)
	}

	// Second request using ordinary GetTableInfoWithSamples also hits shared cache.
	other := NewDBContextForRequestWithVersion(
		context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
	)
	seedLocalSchema(other, "test_db")
	cached, err := other.GetTableInfoWithSamples("test_db", "sparse_orders")
	require.NoError(t, err)
	require.NotNil(t, cached)
	assert.False(t, cached.HasPageSamples())

	require.NoError(t, mock.ExpectationsWereMet())
}

func TestZeroRowSampleCacheExpiresAtSampleTTLAndRefetchesFreshMeta(t *testing.T) {
	t0 := time.Unix(5000, 0)
	shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
	})
	t.Cleanup(shared.Close)

	// Load via CollectTableInfoWithVersion on a large VARCHAR-PK table to produce a real
	// zero-row sampled TableInfo, then store it at t0.
	gormDB, mock := newMockDB(t)
	expectFullTableMetaQueries(mock, "test_db", "uuid_events", int64(DefaultMaxSampledRows)+1000, "uuid_pk", "varchar", "varchar(36)")
	expectPostSamplingStatsQueries(mock, "test_db", "uuid_events")

	collected, err := CollectTableInfoWithVersion(context.Background(), gormDB, "test_db", "uuid_events", util.ParseVersion("8.0.36"))
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	assert.False(t, collected.HasPageSamples())

	key := shared.relationKey("test_db", "uuid_events").Encode()
	writeRes := shared.setTableInfoAt(key, collected, t0, false)
	rev, pages := writeRes.sampleRevision, writeRes.storedPages
	require.NotZero(t, rev, "legitimate zero-row sample must be recorded in sample layer with non-zero revision")
	require.Nil(t, pages)

	// Within SampleTTL (t0+5m): both borrowSampledTableInfo and getTableInfoWithDetail satisfy tableInfoDetailSamples.
	t5 := t0.Add(5 * time.Minute)
	assert.Equal(t, rev, shared.currentSampleRevision(key, t5))
	borrowed := shared.borrowSampledTableInfo(key, t5)
	require.NotNil(t, borrowed)
	assert.True(t, tableInfoSatisfiesDetail(borrowed, tableInfoDetailSamples))
	assert.False(t, borrowed.HasPageSamples())

	got5, ok := shared.getTableInfoWithDetail(key, t5, tableInfoDetailSamples)
	require.True(t, ok)
	assert.True(t, tableInfoSatisfiesDetail(got5, tableInfoDetailSamples))

	// Counterexample: after SampleTTL expires (t0+11m) while BaseTTL (30m) is still live,
	// sample-layer marker MUST expire and NOT falsely satisfy tableInfoDetailSamples.
	t11 := t0.Add(11 * time.Minute)
	assert.Zero(t, shared.currentSampleRevision(key, t11))
	assert.Nil(t, shared.borrowSampledTableInfo(key, t11))

	got11, ok := shared.getTableInfoWithDetail(key, t11, tableInfoDetailSamples)
	require.True(t, ok, "base metadata and aggregate stats remain live within BaseTTL")
	assert.Zero(t, got11.sampleRevision)
	assert.False(t, tableInfoSatisfiesDetail(got11, tableInfoDetailSamples), "expired zero-row sample must trigger fresh resampling")

	// Also verify stats-only reads (tableInfoDetailStats) still succeed after SampleTTL expiry.
	assert.True(t, tableInfoSatisfiesDetail(got11, tableInfoDetailStats))

	// End-to-end DBContext verification: seed at now-15m so BaseTTL (30m) is live
	// while SampleTTL (10m) is expired; GetTableInfoForAnalysis must NOT reuse
	// stale baseHint and must refetch fresh information_schema.tables.
	expiredCache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
	})
	t.Cleanup(expiredCache.Close)
	past := time.Now().Add(-15 * time.Minute)
	pastRev := expiredCache.setTableInfoAt(key, collected, past, false).sampleRevision
	require.NotZero(t, pastRev)

	refetchDB, refetchMock := newMockDB(t)
	sentinel := errors.New("refetching after SampleTTL expiry")
	refetchMock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs("test_db", "uuid_events").
		WillReturnError(sentinel)

	refetchCtx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		refetchDB, "test_db", expiredCache.Canonicalizer(), expiredCache, util.ParseVersion("8.0.36"),
	)
	seedLocalSchema(refetchCtx, "test_db")

	_, err = refetchCtx.GetTableInfoForAnalysis("test_db", "uuid_events")
	require.ErrorIs(t, err, sentinel, "expired zero-row sample must refetch fresh metadata instead of hitting cache or reusing stale baseHint")
	require.NoError(t, refetchMock.ExpectationsWereMet())
}

func TestZeroRowColdUpgradeFromBaseCachesAcrossRepeatedAnalysisCalls(t *testing.T) {
	gormDB, mock := newMockDB(t)
	shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
	})
	t.Cleanup(shared.Close)

	// Seed base-only metadata (Stats == nil) for a large VARCHAR-PK table so the
	// first GetTableInfoForAnalysis takes CollectTableStatsByTableMetaWithHistogramConfig.
	base := buildColdUpgradeBaseTableInfo("test_db", "uuid_events", int64(DefaultMaxSampledRows)+5000, 100, (int64(DefaultMaxSampledRows)+5000)*100)
	base.Meta.Columns[0].Name = "uuid_pk"
	base.Meta.Columns[0].NameL = "uuid_pk"
	base.Meta.Columns[0].DataType = "varchar"
	base.Meta.Columns[0].DataTypeClass = ColumnDataTypeString
	base.Meta.Indexes.Get("PRIMARY").Columns[0].ColumnName = "uuid_pk"
	base.Meta.Indexes.Get("PRIMARY").Columns[0].ColumnNameL = "uuid_pk"
	shared.SetTableInfo("test_db", "uuid_events", base)

	// Cold upgrade issues only post-sampling stats queries (no OFFSET scans, no re-querying tables/columns).
	mock.ExpectQuery(`FROM information_schema\.column_statistics`).
		WithArgs("test_db", "uuid_events").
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

	ctx := NewDBContextForRequestWithVersion(
		analysisctx.WithSharedSamples(context.Background()),
		gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
	)
	seedLocalSchema(ctx, "test_db")

	first, err := ctx.GetTableInfoForAnalysis("test_db", "uuid_events")
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NotNil(t, first.Stats)
	assert.False(t, first.HasPageSamples())
	assert.NotZero(t, first.sampleRevision)

	for range 10 {
		again, err := ctx.GetTableInfoForAnalysis("test_db", "uuid_events")
		require.NoError(t, err)
		require.Same(t, first, again)
	}
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestZeroRowSampleCacheInvalidationAndMonotonicRankAndErrorCounterexamples(t *testing.T) {
	t.Run("invalidation clears zero-row sample marker and forces reload", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                30 * time.Minute,
			MaxBaseEntries:         8,
			EnableSampleLayer:      true,
			SampleTTL:              10 * time.Minute,
			MaxSampleEntries:       8,
			MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		})
		t.Cleanup(shared.Close)

		// First load
		expectFullTableMetaQueries(mock, "test_db", "uuid_events", int64(DefaultMaxSampledRows)+1000, "uuid_pk", "varchar", "varchar(36)")
		expectPostSamplingStatsQueries(mock, "test_db", "uuid_events")

		ctx := NewDBContextForRequestWithVersion(
			analysisctx.WithSharedSamples(context.Background()),
			gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
		)
		seedLocalSchema(ctx, "test_db")

		first, err := ctx.GetTableInfoForAnalysis("test_db", "uuid_events")
		require.NoError(t, err)
		require.NotZero(t, first.sampleRevision)

		// Invalidate and confirm next lookup reloads from DB.
		ctx.InvalidateTableInfo("test_db", "uuid_events")
		sentinel := errors.New("reloading after invalidation")
		mock.ExpectQuery("SELECT.*FROM information_schema.tables").
			WithArgs("test_db", "uuid_events").
			WillReturnError(sentinel)

		_, err = ctx.GetTableInfoForAnalysis("test_db", "uuid_events")
		require.ErrorIs(t, err, sentinel)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("sampling error is never cached as zero-row completion", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		shared := NewTableInfoLayeredCache(nil)
		t.Cleanup(shared.Close)

		expectFullTableMetaQueries(mock, "test_db", "orders", 50000, "id", "bigint", "bigint(20)")
		sampleErr := errors.New("connection lost during sampling")
		mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
			WillReturnError(sampleErr)

		ctx := NewDBContextForRequestWithVersion(
			analysisctx.WithSharedSamples(context.Background()),
			gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
		)
		seedLocalSchema(ctx, "test_db")

		_, err := ctx.GetTableInfoForAnalysis("test_db", "orders")
		require.ErrorIs(t, err, sampleErr)
		_, ok := shared.GetTableInfo("test_db", "orders")
		assert.False(t, ok, "failed sampling load must not populate cache")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("monotonic rank blocks downgrade of non-empty samples by zero-row sample and zero-row by stats-only", func(t *testing.T) {
		shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
			BaseTTL:                30 * time.Minute,
			MaxBaseEntries:         8,
			EnableSampleLayer:      true,
			SampleTTL:              10 * time.Minute,
			MaxSampleEntries:       8,
			MaxSampledRowsPerEntry: DefaultMaxSampledRows,
		})
		t.Cleanup(shared.Close)

		// Produce a real zero-row sampled TableInfo.
		gormDB, mock := newMockDB(t)
		expectFullTableMetaQueries(mock, "test_db", "users", int64(DefaultMaxSampledRows)+1000, "uuid_pk", "varchar", "varchar(36)")
		expectPostSamplingStatsQueries(mock, "test_db", "users")
		zeroSampled, err := CollectTableInfoWithVersion(context.Background(), gormDB, "test_db", "users", util.ParseVersion("8.0.36"))
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		key := shared.relationKey("test_db", "users")
		gen := shared.tableGeneration(key.Encode())

		// 1. Store zero-row sampled entry; a later stats-only entry must NOT downgrade it.
		revZero := shared.setTableInfoMonotonic(key, zeroSampled, gen, tableBaseUpgradePolicy{}).sampleRevision
		require.NotZero(t, revZero)

		statsOnly := buildTestTableInfoWithSamples(5)
		statsOnly.Stats.PageSamples = nil
		revDowngrade := shared.setTableInfoMonotonic(key, statsOnly, gen, tableBaseUpgradePolicy{}).sampleRevision
		assert.Zero(t, revDowngrade, "stats-only load must not downgrade zero-row sampled marker")
		assert.Equal(t, revZero, shared.currentSampleRevision(key.Encode(), time.Now()))

		// 2. Upgrade to non-empty samples; a later zero-row sample must NOT downgrade real samples.
		nonEmpty := buildTestTableInfoWithSamples(5)
		richRes := shared.setTableInfoMonotonic(key, nonEmpty, gen, tableBaseUpgradePolicy{})
		require.NotZero(t, richRes.sampleRevision)
		require.NotEmpty(t, richRes.storedPages)

		revZeroAfterRich := shared.setTableInfoMonotonic(key, zeroSampled, gen, tableBaseUpgradePolicy{}).sampleRevision
		assert.Zero(t, revZeroAfterRich, "zero-row sample must not downgrade cached non-empty PageSamples")
		got, ok := shared.GetTableInfoByKey(key)
		require.True(t, ok)
		assert.True(t, got.HasPageSamples(), "non-empty PageSamples must be preserved")
	})
}

func TestZeroRowSampleCacheConcurrentSingleflightAndGettersNoRace(t *testing.T) {
	shared := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: DefaultMaxSampledRows,
	})
	t.Cleanup(shared.Close)

	// Build a legitimate zero-row sampled TableInfo via CollectTableInfoWithVersion once.
	gormDB, mock := newMockDB(t)
	expectFullTableMetaQueries(mock, "test_db", "uuid_events", int64(DefaultMaxSampledRows)+1000, "uuid_pk", "varchar", "varchar(36)")
	expectPostSamplingStatsQueries(mock, "test_db", "uuid_events")
	seedZero, err := CollectTableInfoWithVersion(context.Background(), gormDB, "test_db", "uuid_events", util.ParseVersion("8.0.36"))
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	key := shared.relationKey("test_db", "uuid_events")
	var loads atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for iter := 0; iter < 16; iter++ {
				info, _, err := shared.loadTableInfo(context.Background(), key, tableLoadOptions{
					detail:        tableInfoDetailSamples,
					borrowSamples: worker%2 == 0,
					loader: func(uint64) (*TableInfo, error) {
						loads.Add(1)
						return cloneTableInfo(seedZero), nil
					},
				})
				if err != nil || info == nil || info.Stats == nil {
					t.Errorf("concurrent load failed: info=%v err=%v", info, err)
					return
				}
				if !tableInfoSatisfiesDetail(info, tableInfoDetailSamples) {
					t.Errorf("concurrent zero-row load did not satisfy tableInfoDetailSamples")
					return
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
	assert.Equal(t, int32(1), loads.Load(), "all concurrent and subsequent zero-row sample loads must coalesce and hit cache once")
}
