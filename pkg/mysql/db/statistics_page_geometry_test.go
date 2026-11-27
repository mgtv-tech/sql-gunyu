package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

func TestStatisticsNilDBAndHasClusteredAllocationNilMetaDoNotPanic(t *testing.T) {
	v80 := util.ParseVersion("8.0.36")

	require.NotPanics(t, func() {
		assert.False(t, hasClusteredAllocation(nil, v80))
	})

	require.NotPanics(t, func() {
		bp, pageSize, err := getInnoDBStorageSettings(context.Background(), nil)
		require.NoError(t, err)
		assert.Equal(t, int64(defaultBufferPoolSize), bp)
		assert.Zero(t, pageSize)
	})

	require.NotPanics(t, func() {
		cfg := NewHistogramConfigFromDB(nil, "app", "orders")
		require.NotNil(t, cfg)
		assert.Equal(t, DefaultHistogramBuckets, cfg.NumBuckets)
	})

	require.NotPanics(t, func() {
		dbCtx := NewDBContextForRequestWithVersion(context.Background(), nil, "app", relation.MustCanonicalizer(1), nil, v80)
		session := dbCtx.optimizerSession()
		require.NotNil(t, session.switches)
	})
}

func TestHasClusteredAllocationSupportsMySQL84And9x(t *testing.T) {
	meta := &TableMeta{
		Engine:     "InnoDB",
		RowFormat:  "Dynamic",
		DataLength: 16384 * 64,
	}

	assert.True(t, hasClusteredAllocation(meta, util.ParseVersion("8.0.36")))
	assert.True(t, hasClusteredAllocation(meta, util.ParseVersion("8.4.3")))
	assert.True(t, hasClusteredAllocation(meta, util.ParseVersion("9.0.1")))
	assert.False(t, hasClusteredAllocation(meta, util.ParseVersion("5.7.44")))
	assert.False(t, hasClusteredAllocation(meta, util.ParseVersion("10.11.6-MariaDB")))
}

func TestColdStatsUpgradeCancellationDoesNotPolluteSharedCache(t *testing.T) {
	gormDB, mock := newMockDB(t)
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 1000,
	})
	t.Cleanup(cache.Close)

	base := buildColdUpgradeBaseTableInfo("test_db", "orders", 10000, 200, 250*8192)
	cache.SetTableInfo("test_db", "orders", base)

	ctx, cancel := context.WithCancel(context.Background())

	// Sampling succeeds; cancel context during optional settings query.
	mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
	mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60orders\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
		WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
	mock.ExpectQuery(`FROM information_schema\.column_statistics`).
		WithArgs("test_db", "orders").
		WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
	mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
		WillReturnError(context.Canceled)
	require.NoError(t, gormDB.Callback().Query().After("gorm:query").Register("cancel_on_storage_settings", func(tx *gorm.DB) {
		if tx.Error != nil && errors.Is(tx.Error, context.Canceled) {
			cancel()
		}
	}))

	dbCtx := NewDBContextForRequestWithVersion(ctx, gormDB, "test_db", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"))
	dbCtx.schemaCache.Set("test_db", &schemaCachedInfo{
		meta:   &SchemaMeta{Name: "test_db"},
		tables: collections.NewMap[string, *tableCachedInfo](),
	})

	_, err := dbCtx.GetTableInfoWithSamples("test_db", "orders")
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, mock.ExpectationsWereMet())

	// Shared cache must still hold only base metadata (no degraded Stats/PageSamples).
	cached, ok := cache.getTableInfoWithDetail(cache.relationKey("test_db", "orders").Encode(), time.Now(), tableInfoDetailBase)
	require.True(t, ok)
	assert.Nil(t, cached.Stats, "canceled statistics upgrade must not write fallback defaults into shared cache")
	assert.Zero(t, cache.samples.Stats().Entries)
}

func TestColdStatsUpgradeDeadlineExceededOnOptionalSettingsAbortsWithoutCaching(t *testing.T) {
	gormDB, mock := newMockDB(t)
	cache := NewTableInfoLayeredCache(&TableInfoCacheConfig{
		BaseTTL:                30 * time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              10 * time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 1000,
	})
	t.Cleanup(cache.Close)

	base := buildColdUpgradeBaseTableInfo("test_db", "orders", 10000, 200, 250*8192)
	cache.SetTableInfo("test_db", "orders", base)

	mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
	mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60orders\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
		WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
	mock.ExpectQuery(`FROM information_schema\.column_statistics`).
		WithArgs("test_db", "orders").
		WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
	mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
			AddRow("innodb_buffer_pool_size", "268435456").
			AddRow("innodb_page_size", "8192"))
	mock.ExpectQuery(`SELECT @@join_buffer_size`).
		WillReturnError(context.DeadlineExceeded)

	dbCtx := NewDBContextForRequestWithVersion(context.Background(), gormDB, "test_db", cache.Canonicalizer(), cache, util.ParseVersion("8.0.36"))
	dbCtx.schemaCache.Set("test_db", &schemaCachedInfo{
		meta:   &SchemaMeta{Name: "test_db"},
		tables: collections.NewMap[string, *tableCachedInfo](),
	})

	_, err := dbCtx.GetTableInfoWithSamples("test_db", "orders")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, mock.ExpectationsWereMet())

	cached, ok := cache.getTableInfoWithDetail(cache.relationKey("test_db", "orders").Encode(), time.Now(), tableInfoDetailBase)
	require.True(t, ok)
	assert.Nil(t, cached.Stats, "timed-out settings query must not cache degraded statistics")
}

func TestColdStatsUpgradeNonCancelSettingsErrorStillFallsBackToDefaults(t *testing.T) {
	gormDB, mock := newMockDB(t)
	base := buildColdUpgradeBaseTableInfo("test_db", "orders", 10000, 200, 250*16384)

	mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
		WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
	mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60orders\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
		WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
	mock.ExpectQuery(`FROM information_schema\.column_statistics`).
		WithArgs("test_db", "orders").
		WillReturnError(errors.New("permission denied"))
	mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
		WillReturnError(errors.New("permission denied"))
	mock.ExpectQuery(`SELECT @@join_buffer_size`).
		WillReturnError(errors.New("unknown system variable"))
	mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
		WillReturnError(errors.New("unknown system variable"))
	mock.ExpectQuery(`SELECT @@optimizer_switch`).
		WillReturnError(errors.New("unknown system variable"))

	upgraded, err := CollectTableStatsByTableMetaWithHistogramConfig(
		context.Background(), gormDB, base, util.ParseVersion("8.0.36"), SamplingMethodRandom, nil,
	)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.NotNil(t, upgraded.Stats)
	assert.Equal(t, int64(defaultBufferPoolSize), upgraded.Stats.BufferPoolSize)
	assert.Equal(t, EqRangeIndexDiveLimit, upgraded.Stats.EqRangeIndexDiveLimit)
	assert.NotNil(t, upgraded.Stats.OptimizerSwitches)
}

func TestColdStatsUpgradeNonDefaultPageSizeRecomputesPageGeometry(t *testing.T) {
	const (
		pageSize     = int64(8192)
		totalRows    = int64(10000)
		avgRowLength = int64(200)
		allocPages   = int64(250)
		dataLength   = allocPages * pageSize
	)

	t.Run("8 KiB clustered allocation recomputes UsableSpace, RowsPerPage, EstimatedPages, and Stats.RowsPerPage", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		base := buildColdUpgradeBaseTableInfo("test_db", "orders", totalRows, avgRowLength, dataLength)
		// Also attach a shared 16 KiB PageConfig to verify upgrade never mutates input snapshot.
		initialPC, _ := getPageConfigFromTableMeta(context.Background(), nil, base.Meta, nil)
		base.PageConfig = initialPC
		origPageSize := initialPC.PageSize
		origUsable := initialPC.UsableSpace
		origRowsPerPage := initialPC.RowsPerPage

		mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60orders\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
			WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
		mock.ExpectQuery(`FROM information_schema\.column_statistics`).
			WithArgs("test_db", "orders").
			WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
		mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
			WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
				AddRow("innodb_buffer_pool_size", "268435456").
				AddRow("innodb_page_size", "8192"))
		mock.ExpectQuery(`SELECT @@join_buffer_size`).
			WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
		mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
			WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
		mock.ExpectQuery(`SELECT @@optimizer_switch`).
			WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("mrr=on", uint64(16777216)))

		upgraded, err := CollectTableStatsByTableMetaWithHistogramConfig(
			context.Background(), gormDB, base, util.ParseVersion("8.0.36"), SamplingMethodRandom, nil,
		)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		fillFactor := DefaultFillFactor
		wantUsable := int64(float64(pageSize-PageOverhead) * fillFactor)
		wantRowsPerPage := wantUsable / avgRowLength
		wantEstimatedPages := (totalRows + wantRowsPerPage - 1) / wantRowsPerPage

		require.NotNil(t, upgraded.PageConfig)
		assert.Equal(t, pageSize, upgraded.PageConfig.PageSize)
		assert.Equal(t, wantUsable, upgraded.PageConfig.UsableSpace)
		assert.Less(t, upgraded.PageConfig.UsableSpace, upgraded.PageConfig.PageSize, "UsableSpace must never exceed PageSize")
		assert.Equal(t, wantRowsPerPage, upgraded.PageConfig.RowsPerPage)
		assert.Equal(t, wantEstimatedPages, upgraded.PageConfig.EstimatedPages)

		require.NotNil(t, upgraded.Stats)
		assert.Equal(t, allocPages, upgraded.Stats.TotalPages)
		assert.Equal(t, wantRowsPerPage, upgraded.Stats.RowsPerPage)
		assert.Equal(t, float64(wantRowsPerPage), upgraded.GetRowsPerPage())

		// Input base PageConfig must remain unmutated.
		assert.Equal(t, origPageSize, initialPC.PageSize)
		assert.Equal(t, origUsable, initialPC.UsableSpace)
		assert.Equal(t, origRowsPerPage, initialPC.RowsPerPage)
	})

	t.Run("4 KiB page size without exact clustered allocation multiple still updates page geometry", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		const p4k = int64(4096)
		base := buildColdUpgradeBaseTableInfo("test_db", "orders", totalRows, avgRowLength, 1000001) // not a multiple of 4096

		mock.ExpectQuery(`SELECT MIN\(\x60id\x60\) as min_val, MAX\(\x60id\x60\) as max_val FROM \x60test_db\x60\.\x60orders\x60`).
			WillReturnRows(sqlmock.NewRows([]string{"min_val", "max_val"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery(`SELECT \* FROM \x60test_db\x60\.\x60orders\x60 WHERE \x60id\x60 >= \? AND \x60id\x60 <= \? LIMIT \?`).
			WithArgs(int64(1), int64(1), DefaultSampleRangeSize).
			WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(int64(1), "alice"))
		mock.ExpectQuery(`FROM information_schema\.column_statistics`).
			WithArgs("test_db", "orders").
			WillReturnRows(sqlmock.NewRows([]string{"buckets_specified", "buckets_created"}))
		mock.ExpectQuery(`SHOW GLOBAL VARIABLES WHERE Variable_name IN`).
			WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
				AddRow("innodb_buffer_pool_size", "268435456").
				AddRow("innodb_page_size", "4096"))
		mock.ExpectQuery(`SELECT @@join_buffer_size`).
			WillReturnRows(sqlmock.NewRows([]string{"join_buffer_size", "read_rnd_buffer_size"}).AddRow(int64(262144), int64(262144)))
		mock.ExpectQuery(`SELECT @@eq_range_index_dive_limit`).
			WillReturnRows(sqlmock.NewRows([]string{"@@eq_range_index_dive_limit"}).AddRow(int64(200)))
		mock.ExpectQuery(`SELECT @@optimizer_switch`).
			WillReturnRows(sqlmock.NewRows([]string{"optimizer_switch", "max_heap_table_size"}).AddRow("mrr=on", uint64(16777216)))

		upgraded, err := CollectTableStatsByTableMetaWithHistogramConfig(
			context.Background(), gormDB, base, util.ParseVersion("8.0.36"), SamplingMethodRandom, nil,
		)
		require.NoError(t, err)
		require.NoError(t, mock.ExpectationsWereMet())

		fillFactor := DefaultFillFactor
		wantUsable := int64(float64(p4k-PageOverhead) * fillFactor)
		wantRowsPerPage := wantUsable / avgRowLength
		wantEstimatedPages := (totalRows + wantRowsPerPage - 1) / wantRowsPerPage

		require.NotNil(t, upgraded.PageConfig)
		assert.Equal(t, p4k, upgraded.PageConfig.PageSize)
		assert.Equal(t, wantUsable, upgraded.PageConfig.UsableSpace)
		assert.Less(t, upgraded.PageConfig.UsableSpace, upgraded.PageConfig.PageSize)
		assert.Equal(t, wantRowsPerPage, upgraded.PageConfig.RowsPerPage)
		assert.Equal(t, wantEstimatedPages, upgraded.PageConfig.EstimatedPages)
		assert.Equal(t, wantEstimatedPages, upgraded.Stats.TotalPages)
		assert.Equal(t, wantRowsPerPage, upgraded.Stats.RowsPerPage)
	})
}

func buildColdUpgradeBaseTableInfo(schema, table string, rows, avgRowLength, dataLength int64) *TableInfo {
	colID := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt, PrimaryKey: true}
	colName := &TableColumnMeta{Name: "name", NameL: "name", DataType: "varchar", DataTypeClass: ColumnDataTypeString}
	pkMeta := &TableIndexMeta{
		Name:  "PRIMARY",
		Table: table,
		Columns: []*IndexColMeta{
			{IndexName: "PRIMARY", ColumnName: "id", ColumnNameL: "id", IsPrimary: true, IsUnique: true, SeqInIndex: 1, fullWidth: true},
		},
	}
	meta := &TableMeta{
		Schema:       schema,
		Name:         table,
		Engine:       "InnoDB",
		RowFormat:    "Dynamic",
		Rows:         rows,
		AvgRowLength: avgRowLength,
		DataLength:   dataLength,
		Columns:      []*TableColumnMeta{colID, colName},
		ColumnMap:    collections.NewMap[string, *TableColumnMeta](),
		Indexes:      collections.NewMap[string, *TableIndexMeta](),
	}
	meta.ColumnMap.Set("id", colID)
	meta.ColumnMap.Set("name", colName)
	meta.Indexes.Set("PRIMARY", pkMeta)
	return buildTableInfo(
		meta,
		nil,
		nil,
		[]*TableColumnInfo{{Meta: colID}, {Meta: colName}},
		[]*TableIndexInfo{{Meta: pkMeta}},
	)
}
