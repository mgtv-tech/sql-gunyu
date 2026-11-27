package db

import (
	"context"
	"errors"
	"sync"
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

func TestDBContext_GetTableInfoBase_UsesMetadataOnly(t *testing.T) {
	db, mock := newMockDB(t)

	schemaRows := sqlmock.NewRows([]string{
		"CATALOG_NAME", "SCHEMA_NAME", "DEFAULT_CHARACTER_SET_NAME", "DEFAULT_COLLATION_NAME", "SQL_PATH",
	}).AddRow("def", "test_db", "utf8mb4", "utf8mb4_general_ci", nil)
	mock.ExpectQuery("SELECT.*FROM information_schema.SCHEMATA").
		WithArgs("test_db").
		WillReturnRows(schemaRows)

	createTime := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	tableRows := sqlmock.NewRows([]string{
		"table_catalog", "table_schema", "table_name", "table_type",
		"engine", "version", "row_format", "table_rows",
		"avg_row_length", "data_length", "max_data_length", "index_length",
		"data_free", "auto_increment", "create_time", "update_time",
		"check_time", "table_collation", "checksum", "create_options",
		"table_comment",
	}).AddRow("def", "test_db", "users", "BASE TABLE",
		"InnoDB", 10, "Dynamic", 10000,
		100, 1000000, 0, 500000,
		0, 10001, createTime, nil,
		nil, "utf8mb4_general_ci", nil, "",
		"user table")
	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs("test_db", "users").
		WillReturnRows(tableRows)
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).AddRow(nil, nil, nil, nil, nil, 10000, 1000000, 500000))

	colRows := sqlmock.NewRows([]string{
		"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
		"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
		"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
		"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
		"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
		"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
		"GENERATION_EXPRESSION",
	}).
		AddRow("def", "test_db", "users", "id",
			1, nil, false, "bigint",
			nil, nil, 20, 0, nil,
			nil, nil, "bigint(20) unsigned",
			"PRI", "auto_increment", "select,insert,update", "",
			nil).
		AddRow("def", "test_db", "users", "name",
			2, nil, false, "varchar",
			255, 765, nil, nil, nil,
			"utf8mb4", "utf8mb4_general_ci", "varchar(255)",
			"", "", "select,insert,update", "user name",
			nil)
	mock.ExpectQuery("SELECT.*FROM information_schema.columns").
		WithArgs("test_db", "users").
		WillReturnRows(colRows)

	indexRows := sqlmock.NewRows([]string{
		"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
	}).AddRow("PRIMARY", "id", true, true, 1, 10000)
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(indexRows)

	dbCtx := &DBContext{
		Context:     context.Background(),
		db:          db,
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
	}

	info, err := dbCtx.GetTableInfoBase("test_db", "users")
	require.NoError(t, err)
	require.NotNil(t, info)
	require.NotNil(t, info.Meta)
	assert.Nil(t, info.Stats)
	assert.Equal(t, []string{"id", "name"}, info.GetColumnNamesL())
	assert.Equal(t, []string{"id"}, info.GetPrimaryKeyColumns("test_db", "users"))
	require.NotNil(t, info.GetAutoIncrementColumn())
	assert.Equal(t, "id", info.GetAutoIncrementColumn().NameL)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestDBContextGetTableInfoBaseOmitsGenerationExpressionOnMySQL56(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectQuery("SELECT.*FROM information_schema.SCHEMATA").
		WithArgs("test_db").
		WillReturnRows(sqlmock.NewRows([]string{
			"CATALOG_NAME", "SCHEMA_NAME", "DEFAULT_CHARACTER_SET_NAME", "DEFAULT_COLLATION_NAME", "SQL_PATH",
		}).AddRow("def", "test_db", "utf8", "utf8_general_ci", nil))
	createTime := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"table_catalog", "table_schema", "table_name", "table_type",
			"engine", "version", "row_format", "table_rows",
			"avg_row_length", "data_length", "max_data_length", "index_length",
			"data_free", "auto_increment", "create_time", "update_time",
			"check_time", "table_collation", "checksum", "create_options",
			"table_comment",
		}).AddRow("def", "test_db", "users", "BASE TABLE",
			"InnoDB", 10, "Dynamic", 10000,
			100, 1000000, 0, 500000,
			0, 10001, createTime, nil,
			nil, "utf8_general_ci", nil, "",
			"user table"))
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).AddRow(nil, nil, nil, nil, nil, 10000, 1000000, 500000))
	mock.ExpectQuery(`COLUMN_COMMENT\s+FROM information_schema.columns`).
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
			"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
			"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
			"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
			"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
			"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
		}).AddRow("def", "test_db", "users", "id",
			1, nil, false, "bigint",
			nil, nil, 20, 0, nil,
			nil, nil, "bigint(20) unsigned",
			"PRI", "auto_increment", "select,insert,update", ""))
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", "id", true, true, 1, 10000))

	dbCtx := &DBContext{
		Context:     context.Background(),
		db:          db,
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		Version:     util.ParseVersion("5.6.51"),
	}
	info, err := dbCtx.GetTableInfoBase("test_db", "users")
	require.NoError(t, err)
	require.NotNil(t, info)
	require.NotNil(t, info.GetAutoIncrementColumn())
	assert.Equal(t, "id", info.GetAutoIncrementColumn().NameL)
	assert.Empty(t, info.Meta.Columns[0].GenerationExpression)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestDBContextInvalidateTableInfoClearsLocalAndSharedCaches(t *testing.T) {
	shared := NewTableInfoLayeredCache(DefaultTableInfoCacheConfig())
	t.Cleanup(shared.Close)
	info := &TableInfo{Meta: &TableMeta{Schema: "Test_DB", Name: "Users", Rows: 10}}
	shared.SetTableInfo("test_db", "users", info)

	dbCtx := &DBContext{
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		tableCache:  shared,
	}
	tables := collections.NewMap[string, *tableCachedInfo]()
	tables.Set("Users", &tableCachedInfo{info: info, updated: time.Now()})
	dbCtx.schemaCache.Set("Test_DB", &schemaCachedInfo{tables: tables})

	dbCtx.InvalidateTableInfo("test_db", "users")

	assert.Nil(t, dbCtx.schemaCache.Get("Test_DB").tables.Get("Users"))
	_, ok := shared.GetTableInfo("test_db", "users")
	assert.False(t, ok)
}

func TestDBContextInvalidateTableInfoToleratesPartiallyInitializedContext(t *testing.T) {
	assert.NotPanics(t, func() {
		new(DBContext).InvalidateTableInfo("test_db", "users")
	})
}

func TestDBContext_SampleExpiredDoesNotReuseStaleTableCacheBase(t *testing.T) {
	gormDB, mock := newMockDB(t)

	cfg := &TableInfoCacheConfig{
		BaseTTL:                time.Minute,
		MaxBaseEntries:         8,
		EnableSampleLayer:      true,
		SampleTTL:              time.Minute,
		MaxSampleEntries:       8,
		MaxSampledRowsPerEntry: 100,
	}
	shared := NewTableInfoLayeredCache(cfg)
	t.Cleanup(shared.Close)

	// Populate shared cache with base+stats but no samples (simulating SampleTTL expiry while BaseTTL is still live).
	stale := buildTestTableInfoWithSamples(10)
	stale.Meta.Schema = "test_db"
	stale.Meta.Rows = 10000
	stale.Stats.Database = "test_db"
	stale.Stats.TotalRows = 10000
	stale.Stats.PageSamples = nil
	shared.SetTableInfo("test_db", "users", stale)

	// If getTableInfo wrongly reused stale baseHint from tableCache, it would
	// skip getTableMeta and never query information_schema.tables.
	sentinel := errors.New("refetching fresh table metadata")
	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs("test_db", "users").
		WillReturnError(sentinel)

	dbCtx := &DBContext{
		Context:     context.Background(),
		db:          gormDB,
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		tableCache:  shared,
		Version:     util.ParseVersion("8.0.36"),
	}
	dbCtx.schemaCache.Set("test_db", &schemaCachedInfo{
		meta:   &SchemaMeta{Name: "test_db"},
		tables: collections.NewMap[string, *tableCachedInfo](),
	})

	_, err := dbCtx.GetTableInfoWithSamples("test_db", "users")
	require.ErrorIs(t, err, sentinel, "expired samples with live base must refetch fresh TableMeta instead of reusing stale baseHint")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDBContext_SetTableInfoRefreshesLocalSchemaCacheWithoutInvalidate(t *testing.T) {
	cfg := DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	shared := NewTableInfoLayeredCache(cfg)
	t.Cleanup(shared.Close)

	makeInfo := func(table string, rows int64, sampleRecs int) *TableInfo {
		ti := buildTestTableInfoWithSamples(sampleRecs)
		ti.Meta.Schema = "test_db"
		ti.Meta.Name = table
		ti.Meta.Rows = rows
		ti.Stats.Database = "test_db"
		ti.Stats.Table = table
		ti.Stats.TotalRows = rows
		return ti
	}

	shared.SetTableInfo("test_db", "users", makeInfo("users", 100, 1))
	shared.SetTableInfo("test_db", "orders", makeInfo("orders", 500, 5))

	dbCtx := &DBContext{
		Context:     analysisctx.WithSharedSamples(context.Background()),
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		tableCache:  shared,
	}
	dbCtx.schemaCache.Set("test_db", &schemaCachedInfo{
		meta:   &SchemaMeta{Name: "test_db"},
		tables: collections.NewMap[string, *tableCachedInfo](),
	})

	// Prime request-local schemaCache from shared tableCache.
	gotUsers1, err := dbCtx.GetTableInfoWithSamples("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(100), gotUsers1.Stats.TotalRows)

	gotOrders1, err := dbCtx.GetTableInfoWithSamples("test_db", "orders")
	require.NoError(t, err)
	require.Equal(t, int64(500), gotOrders1.Stats.TotalRows)
	ordersLocalBefore, _ := dbCtx.getLocalTableInfo(dbCtx.RelationKey("test_db", "orders"))
	require.NotNil(t, ordersLocalBefore)

	// Explicitly replace users in shared tableCache without calling InvalidateTable.
	shared.SetTableInfo("test_db", "users", makeInfo("users", 999, 9))

	gotUsersSamples, err := dbCtx.GetTableInfoWithSamples("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(999), gotUsersSamples.Stats.TotalRows)
	require.Len(t, gotUsersSamples.Stats.PageSamples, 1)
	require.Equal(t, 9, gotUsersSamples.Stats.PageSamples[0].RecordCount)

	gotUsersStats, err := dbCtx.GetTableInfo("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(999), gotUsersStats.Stats.TotalRows)

	gotUsersBase, err := dbCtx.GetTableInfoBase("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(999), gotUsersBase.Meta.Rows)

	// Update again and verify GetTableInfoForAnalysis also observes the new snapshot
	// even when schemaCache already holds the prior cached entry.
	shared.SetTableInfo("test_db", "users", makeInfo("users", 1234, 12))
	gotAnalysis, err := dbCtx.GetTableInfoForAnalysis("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(1234), gotAnalysis.Stats.TotalRows)
	require.Len(t, gotAnalysis.Stats.PageSamples, 1)
	require.Equal(t, 12, gotAnalysis.Stats.PageSamples[0].RecordCount)

	// Unrelated table's generation must remain unaffected.
	ordersKey := dbCtx.RelationKey("test_db", "orders")
	assert.Equal(t, ordersLocalBefore.cacheGen, shared.tableGeneration(ordersKey.Encode()))
}

func expectBaseMetadataQueries(mock sqlmock.Sqlmock, schema, table string, rows int64) {
	createTime := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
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
			100, 1000000, 0, 500000,
			0, rows+1, createTime, nil,
			nil, "utf8mb4_general_ci", nil, "",
			""))
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).AddRow(nil, nil, nil, nil, nil, rows, 1000000, 500000))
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
		}).AddRow("def", schema, table, "id",
			1, nil, false, "bigint",
			nil, nil, 20, 0, nil,
			nil, nil, "bigint(20) unsigned",
			"PRI", "auto_increment", "select,insert,update", "",
			nil))
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs(schema, table).
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", "id", true, true, 1, rows))
}

func TestDBContext_GetTableMetaRespectsSharedCacheGeneration(t *testing.T) {
	gormDB, mock := newMockDB(t)
	cfg := DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	shared := NewTableInfoLayeredCache(cfg)
	t.Cleanup(shared.Close)

	initial := buildTestTableInfoWithSamples(4)
	initial.Meta.Schema = "test_db"
	initial.Meta.Name = "users"
	initial.Meta.Rows = 100
	initial.Stats.Database = "test_db"
	initial.Stats.Table = "users"
	initial.Stats.TotalRows = 100
	shared.SetTableInfo("test_db", "users", initial)

	dbCtx := NewDBContextForRequestWithVersion(
		context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
	)
	dbCtx.ensureLocalSchema(dbCtx.RelationKey("test_db", "users"), &SchemaMeta{Name: "test_db"})

	// Prime request-local schemaCache with a full G0 entry from shared cache.
	gotInfo, err := dbCtx.GetTableInfo("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(100), gotInfo.Meta.Rows)

	// Invalidate shared cache (G0 -> G1): GetTableMeta must not return stale G0 Meta.
	shared.InvalidateTable("test_db", "users")
	g1 := shared.tableGeneration(dbCtx.RelationKey("test_db", "users").Encode())
	expectBaseMetadataQueries(mock, "test_db", "users", 250)

	meta1, err := dbCtx.GetTableMeta("test_db", "users")
	require.NoError(t, err)
	require.NotNil(t, meta1)
	assert.Equal(t, int64(250), meta1.Rows)

	// Local cache must now hold the G1 entry (replacing stale G0) so a repeat call hits locally without DB queries.
	localAfterG1, _ := dbCtx.getLocalTableInfo(dbCtx.RelationKey("test_db", "users"))
	require.NotNil(t, localAfterG1)
	assert.True(t, localAfterG1.fromCache)
	assert.Equal(t, g1, localAfterG1.cacheGen)

	meta1Repeat, err := dbCtx.GetTableMeta("test_db", "users")
	require.NoError(t, err)
	assert.Equal(t, int64(250), meta1Repeat.Rows)

	// A second invalidation (G1 -> G2) followed by SetTableInfo must also be observed by GetTableMeta.
	replaced := buildTestTableInfoWithSamples(2)
	replaced.Meta.Schema = "test_db"
	replaced.Meta.Name = "users"
	replaced.Meta.Rows = 500
	replaced.Stats.Database = "test_db"
	replaced.Stats.Table = "users"
	replaced.Stats.TotalRows = 500
	shared.SetTableInfo("test_db", "users", replaced)

	meta2, err := dbCtx.GetTableMeta("test_db", "users")
	require.NoError(t, err)
	assert.Equal(t, int64(500), meta2.Rows)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestDBContext_FollowerRetryRecordsEffectiveGenerationAndSkipsStaleBaseHint(t *testing.T) {
	gormDB, mock := newMockDB(t)
	cfg := DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	shared := NewTableInfoLayeredCache(cfg)
	t.Cleanup(shared.Close)

	key := shared.Canonicalizer().Key("test_db", "users")
	encoded := key.Encode()

	// Seed G0 base-only metadata into shared cache and dbCtx local cache.
	baseG0 := buildTestTableInfoWithSamples(0)
	baseG0.Meta.Schema = "test_db"
	baseG0.Meta.Name = "users"
	baseG0.Meta.Rows = 100
	baseG0.Stats = nil
	shared.SetTableInfoByKey(key, baseG0)

	dbCtx := NewDBContextForRequestWithVersion(
		context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
	)
	dbCtx.ensureLocalSchema(key, &SchemaMeta{Name: "test_db"})
	gotBase, err := dbCtx.GetTableInfoBase("test_db", "users")
	require.NoError(t, err)
	require.Equal(t, int64(100), gotBase.Meta.Rows)

	// Start a G0 leader flight for tableInfoDetailStats that blocks until canceled.
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderStarted := make(chan struct{})
	leaderDone := make(chan error, 1)
	go func() {
		_, _, err := shared.loadTableInfo(leaderCtx, key, tableLoadOptions{
			detail: tableInfoDetailStats,
			loader: func(uint64) (*TableInfo, error) {
				close(leaderStarted)
				<-leaderCtx.Done()
				return nil, leaderCtx.Err()
			},
		})
		leaderDone <- err
	}()
	<-leaderStarted

	// If follower retries after invalidation and wrongly reuses G0 baseHint, it
	// would skip information_schema.tables; expect a fresh table metadata query.
	sentinel := errors.New("fresh_g1_table_query")
	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs("test_db", "users").
		WillReturnError(sentinel)

	followerDone := make(chan error, 1)
	go func() {
		_, err := dbCtx.GetTableInfo("test_db", "users")
		followerDone <- err
	}()

	// Let follower join the in-flight G0 leader call, then invalidate (G0 -> G1) and cancel leader.
	time.Sleep(20 * time.Millisecond)
	shared.InvalidateRelation(key)
	cancelLeader()

	require.ErrorIs(t, <-leaderDone, context.Canceled)
	require.ErrorIs(t, <-followerDone, sentinel, "follower retrying at new generation must not reuse stale G0 baseHint")
	require.NoError(t, mock.ExpectationsWereMet())

	// Now verify the successful follower retry path records effectiveGen (G2) in schemaCache.
	g1 := shared.tableGeneration(encoded)
	leader2Ctx, cancelLeader2 := context.WithCancel(context.Background())
	leader2Started := make(chan struct{})
	leader2Done := make(chan error, 1)
	go func() {
		_, _, err := shared.loadTableInfo(leader2Ctx, key, tableLoadOptions{
			detail: tableInfoDetailBase,
			loader: func(uint64) (*TableInfo, error) {
				close(leader2Started)
				<-leader2Ctx.Done()
				return nil, leader2Ctx.Err()
			},
		})
		leader2Done <- err
	}()
	<-leader2Started

	expectBaseMetadataQueries(mock, "test_db", "users", 777)

	type baseResult struct {
		info *TableInfo
		err  error
	}
	followerBaseDone := make(chan baseResult, 1)
	go func() {
		info, err := dbCtx.GetTableInfoBase("test_db", "users")
		followerBaseDone <- baseResult{info: info, err: err}
	}()

	time.Sleep(20 * time.Millisecond)
	shared.InvalidateRelation(key)
	g2 := shared.tableGeneration(encoded)
	require.Greater(t, g2, g1)
	cancelLeader2()

	require.ErrorIs(t, <-leader2Done, context.Canceled)
	res := <-followerBaseDone
	require.NoError(t, res.err)
	require.NotNil(t, res.info)
	assert.Equal(t, int64(777), res.info.Meta.Rows)

	local, _ := dbCtx.getLocalTableInfo(key)
	require.NotNil(t, local)
	assert.Equal(t, g2, local.cacheGen, "schemaCache must record the effective retry generation G2 rather than entry G1")

	// Repeat call must hit local cache cleanly without hitting DB.
	repeat, err := dbCtx.GetTableInfoBase("test_db", "users")
	require.NoError(t, err)
	assert.Equal(t, int64(777), repeat.Meta.Rows)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestDBContext_ContextKVConcurrentAndNilZeroSafe(t *testing.T) {
	// Nil receiver must not panic.
	var nilCtx *DBContext
	assert.NotPanics(t, func() {
		nilCtx.SetContextKV("k", "v")
		assert.Nil(t, nilCtx.GetContextValue("k"))
		assert.Equal(t, "", nilCtx.GetContextValueString("k"))
	})

	// Zero-value struct literal must be usable without panic.
	zeroCtx := &DBContext{}
	assert.NotPanics(t, func() {
		assert.Nil(t, zeroCtx.GetContextValue("missing"))
		assert.Equal(t, "", zeroCtx.GetContextValueString("missing"))
		zeroCtx.SetContextKV("lang", "zh")
		assert.Equal(t, "zh", zeroCtx.GetContextValueString("lang"))
		zeroCtx.SetContextKV("nil_val", nil)
		assert.Nil(t, zeroCtx.GetContextValue("nil_val"))
	})

	// Concurrent reads and writes must be race-free.
	dbCtx := NewDBContextForRequestWithVersion(
		context.Background(), nil, "test_db", relation.MustCanonicalizer(1), nil, util.ParseVersion("8.0.36"),
	)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				dbCtx.SetContextKV("shared", "ok")
				dbCtx.SetContextKV("other", id)
				_ = dbCtx.GetContextValue("shared")
				_ = dbCtx.GetContextValueString("shared")
				_ = dbCtx.GetContextValue("other")
			}
		}(i)
	}
	wg.Wait()
	assert.Equal(t, "ok", dbCtx.GetContextValueString("shared"))
}

func TestLoadTableInfoWithGenerationReturnsEffectiveGeneration(t *testing.T) {
	cfg := DefaultTableInfoCacheConfig()
	cfg.SweepInterval = 0
	shared := NewTableInfoLayeredCache(cfg)
	t.Cleanup(shared.Close)

	key := shared.Canonicalizer().Key("test_db", "orders")
	encoded := key.Encode()

	t.Run("follower_joins_newer_generation_leader", func(t *testing.T) {
		g0 := shared.tableGeneration(encoded)
		shared.InvalidateRelation(key)
		g1 := shared.tableGeneration(encoded)
		require.Greater(t, g1, g0)

		leaderStarted := make(chan struct{})
		leaderRelease := make(chan struct{})
		leaderDone := make(chan uint64, 1)
		go func() {
			_, effGen, err := shared.loadTableInfo(context.Background(), key, tableLoadOptions{
				detail:      tableInfoDetailBase,
				startGen:    g1,
				hasStartGen: true,
				loader: func(attemptGen uint64) (*TableInfo, error) {
					assert.Equal(t, g1, attemptGen)
					close(leaderStarted)
					<-leaderRelease
					ti := buildTestTableInfoWithSamples(0)
					ti.Stats = nil
					return ti, nil
				},
			})
			assert.NoError(t, err)
			leaderDone <- effGen
		}()
		<-leaderStarted

		// Follower arrives with stale entry generation g0 and coalesces onto the g1 leader.
		type res struct {
			gen uint64
			err error
		}
		followerDone := make(chan res, 1)
		go func() {
			_, effGen, err := shared.loadTableInfo(context.Background(), key, tableLoadOptions{
				detail:      tableInfoDetailBase,
				startGen:    g0,
				hasStartGen: true,
				loader: func(uint64) (*TableInfo, error) {
					t.Error("follower must coalesce onto newer-generation leader")
					return nil, errors.New("unexpected follower load")
				},
			})
			followerDone <- res{gen: effGen, err: err}
		}()

		time.Sleep(15 * time.Millisecond)
		close(leaderRelease)

		assert.Equal(t, g1, <-leaderDone)
		fRes := <-followerDone
		require.NoError(t, fRes.err)
		assert.Equal(t, g1, fRes.gen)
	})

	t.Run("double_check_snapshot_returns_snapshot_generation", func(t *testing.T) {
		gBefore := shared.tableGeneration(encoded)
		ti := buildTestTableInfoWithSamples(0)
		ti.Stats = nil
		shared.SetTableInfoByKey(key, ti)
		gSnap := shared.tableGeneration(encoded)
		require.Greater(t, gSnap, gBefore)

		// Even when caller enters with older startGen, double-check hit returns snapGen.
		got, effGen, err := shared.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail:      tableInfoDetailBase,
			startGen:    gBefore,
			hasStartGen: true,
			loader: func(uint64) (*TableInfo, error) {
				t.Error("double-check hit must not invoke loader")
				return nil, errors.New("unexpected loader call")
			},
		})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, gSnap, effGen)
	})

	t.Run("concurrent_invalidation_during_load_keeps_start_generation", func(t *testing.T) {
		shared.InvalidateRelation(key)
		gStart := shared.tableGeneration(encoded)

		got, effGen, err := shared.loadTableInfo(context.Background(), key, tableLoadOptions{
			detail:      tableInfoDetailBase,
			startGen:    gStart,
			hasStartGen: true,
			loader: func(attemptGen uint64) (*TableInfo, error) {
				assert.Equal(t, gStart, attemptGen)
				// Invalidate while loader is in flight so loaded data is now stale.
				shared.InvalidateRelation(key)
				ti := buildTestTableInfoWithSamples(0)
				ti.Stats = nil
				return ti, nil
			},
		})
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, gStart, effGen, "stale in-flight load must not be mislabeled with the post-invalidation generation")
		assert.Greater(t, shared.tableGeneration(encoded), effGen)
	})
}

func TestDBContext_GetCachedTableInfo(t *testing.T) {
	t.Run("nil_and_zero_context_are_safe", func(t *testing.T) {
		var nilCtx *DBContext
		info, ok := nilCtx.GetCachedTableInfo("test_db", "users")
		assert.False(t, ok)
		assert.Nil(t, info)

		zeroCtx := &DBContext{}
		info, ok = zeroCtx.GetCachedTableInfo("test_db", "users")
		assert.False(t, ok)
		assert.Nil(t, info)
	})

	t.Run("cold_and_base_only_miss_without_db_queries", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		cfg := DefaultTableInfoCacheConfig()
		cfg.SweepInterval = 0
		shared := NewTableInfoLayeredCache(cfg)
		t.Cleanup(shared.Close)

		dbCtx := NewDBContextForRequestWithVersion(
			context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
		)
		dbCtx.ensureLocalSchema(dbCtx.RelationKey("test_db", "users"), &SchemaMeta{Name: "test_db"})

		// Cold cache misses without issuing SQL.
		info, ok := dbCtx.GetCachedTableInfo("test_db", "users")
		assert.False(t, ok)
		assert.Nil(t, info)

		// Base-only entry (Stats == nil) in shared and local caches must not satisfy stats lookup.
		base := buildTestTableInfoWithSamples(0)
		base.Meta.Schema = "test_db"
		base.Meta.Name = "users"
		base.Stats = nil
		shared.SetTableInfo("test_db", "users", base)
		gotBase, err := dbCtx.GetTableInfoBase("test_db", "users")
		require.NoError(t, err)
		require.NotNil(t, gotBase)

		info, ok = dbCtx.GetCachedTableInfo("test_db", "users")
		assert.False(t, ok)
		assert.Nil(t, info)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("shared_stats_hit_isolates_cache_and_respects_generation", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		cfg := DefaultTableInfoCacheConfig()
		cfg.SweepInterval = 0
		shared := NewTableInfoLayeredCache(cfg)
		t.Cleanup(shared.Close)

		statsOnly := buildTestTableInfoWithSamples(0)
		statsOnly.Meta.Schema = "test_db"
		statsOnly.Meta.Name = "users"
		statsOnly.Meta.Rows = 1200
		statsOnly.Stats.Database = "test_db"
		statsOnly.Stats.Table = "users"
		statsOnly.Stats.TotalRows = 1200
		statsOnly.Stats.PageSamples = nil
		shared.SetTableInfo("test_db", "users", statsOnly)

		dbCtx := NewDBContextForRequestWithVersion(
			context.Background(), gormDB, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
		)
		dbCtx.ensureLocalSchema(dbCtx.RelationKey("test_db", "users"), &SchemaMeta{Name: "test_db"})

		got, ok := dbCtx.GetCachedTableInfo("test_db", "users")
		require.True(t, ok)
		require.NotNil(t, got)
		require.NotNil(t, got.Stats)
		assert.Equal(t, int64(1200), got.Stats.TotalRows)

		// Mutating returned copy must not corrupt shared cache.
		got.Stats.TotalRows = 999999
		freshFromShared, ok := shared.GetTableInfo("test_db", "users")
		require.True(t, ok)
		assert.Equal(t, int64(1200), freshFromShared.Stats.TotalRows)

		// Replacement in shared cache updates generation; local stale copy must not be returned.
		updated := buildTestTableInfoWithSamples(0)
		updated.Meta.Schema = "test_db"
		updated.Meta.Name = "users"
		updated.Meta.Rows = 3400
		updated.Stats.Database = "test_db"
		updated.Stats.Table = "users"
		updated.Stats.TotalRows = 3400
		updated.Stats.PageSamples = nil
		shared.SetTableInfo("test_db", "users", updated)

		gotUpdated, ok := dbCtx.GetCachedTableInfo("test_db", "users")
		require.True(t, ok)
		require.NotNil(t, gotUpdated)
		assert.Equal(t, int64(3400), gotUpdated.Stats.TotalRows)

		// Invalidation clears visibility in both shared and request-local cache.
		shared.InvalidateTable("test_db", "users")
		gotAfterInvalidate, ok := dbCtx.GetCachedTableInfo("test_db", "users")
		assert.False(t, ok)
		assert.Nil(t, gotAfterInvalidate)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("concurrent_reads_and_invalidations_are_race_free", func(t *testing.T) {
		cfg := DefaultTableInfoCacheConfig()
		cfg.SweepInterval = 0
		shared := NewTableInfoLayeredCache(cfg)
		t.Cleanup(shared.Close)

		seed := func(rows int64) {
			ti := buildTestTableInfoWithSamples(0)
			ti.Meta.Schema = "test_db"
			ti.Meta.Name = "users"
			ti.Meta.Rows = rows
			ti.Stats.Database = "test_db"
			ti.Stats.Table = "users"
			ti.Stats.TotalRows = rows
			ti.Stats.PageSamples = nil
			shared.SetTableInfo("test_db", "users", ti)
		}
		seed(100)

		dbCtx := NewDBContextForRequestWithVersion(
			context.Background(), nil, "test_db", shared.Canonicalizer(), shared, util.ParseVersion("8.0.36"),
		)
		dbCtx.ensureLocalSchema(dbCtx.RelationKey("test_db", "users"), &SchemaMeta{Name: "test_db"})

		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 200; j++ {
					if info, ok := dbCtx.GetCachedTableInfo("test_db", "users"); ok {
						_ = info.Stats.TotalRows
					}
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if j%2 == 0 {
					shared.InvalidateTable("test_db", "users")
				} else {
					seed(int64(100 + j))
				}
			}
		}()
		wg.Wait()
	})
}
