package db

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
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

	sysVarRows := sqlmock.NewRows([]string{"Variable_name", "Value"}).
		AddRow(SysVarInnonDBStatsPersist, "OFF")
	mock.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'innodb_stats_persistent'").
		WillReturnRows(sysVarRows)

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
		sysVarCache: collections.NewMap[string, string](),
		kvCache:     collections.NewMap[string, any](),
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
	mock.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'innodb_stats_persistent'").
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).AddRow(SysVarInnonDBStatsPersist, "OFF"))
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", "id", true, true, 1, 10000))

	dbCtx := &DBContext{
		Context:     context.Background(),
		db:          db,
		schemaCache: collections.NewMap[string, *schemaCachedInfo](),
		sysVarCache: collections.NewMap[string, string](),
		kvCache:     collections.NewMap[string, any](),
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
