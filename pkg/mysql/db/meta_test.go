package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/util"
)

// newMockDB creates a new mock database for testing
func newMockDB(t *testing.T) (*gorm.DB, sqlmock.Sqlmock) {
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)

	db, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{})
	require.NoError(t, err)

	return db, mock
}

func TestGetIndexMetaFromStatistics(t *testing.T) {
	db, mock := newMockDB(t)

	// Mock INFORMATION_SCHEMA.STATISTICS query
	rows := sqlmock.NewRows([]string{"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width"}).
		AddRow("PRIMARY", "id", true, true, 1, 10000, true).
		AddRow("idx_name_age", "name", false, false, 1, 5000, false).
		AddRow("idx_name_age", "age", false, false, 2, 8000, true).
		AddRow("idx_email", "email", true, false, 1, 10000, true)

	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(rows)

	// Call the function
	indexes, err := getIndexMetaFromStatistics(context.Background(), db, "test_db", "users")
	require.NoError(t, err)

	// Verify results
	assert.Equal(t, 3, indexes.Len())

	// Check PRIMARY index
	primary, ok := indexes.TryGet("PRIMARY")
	assert.True(t, ok)
	assert.Len(t, primary.Columns, 1)
	assert.Equal(t, "id", primary.Columns[0].ColumnName)
	assert.True(t, primary.Columns[0].IsPrimary)

	// Check composite index
	idxNameAge, ok := indexes.TryGet("idx_name_age")
	assert.True(t, ok)
	assert.Len(t, idxNameAge.Columns, 2)
	assert.Equal(t, "name", idxNameAge.Columns[0].ColumnName)
	assert.Equal(t, "age", idxNameAge.Columns[1].ColumnName)
	assert.False(t, idxNameAge.Columns[0].fullWidth)
	assert.True(t, idxNameAge.Columns[1].fullWidth)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetTableColumnMeta(t *testing.T) {
	db, mock := newMockDB(t)

	// Mock columns query
	rows := sqlmock.NewRows([]string{
		"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
		"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
		"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
		"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
		"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
		"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
		"IS_GENERATED", "GENERATION_EXPRESSION",
	}).
		AddRow("def", "test_db", "users", "id",
			1, nil, false, "bigint",
			nil, nil, 20, 0, nil,
			nil, nil, "bigint(20) unsigned",
			"PRI", "auto_increment", "select,insert,update", "",
			"NEVER", nil).
		AddRow("def", "test_db", "users", "name",
			2, nil, false, "varchar",
			255, 765, nil, nil, nil,
			"utf8mb4", "utf8mb4_general_ci", "varchar(255)",
			"", "", "select,insert,update", "user name",
			"NEVER", nil).
		AddRow("def", "test_db", "users", "age",
			3, "0", true, "int",
			nil, nil, 11, 0, nil,
			nil, nil, "int(11)",
			"MUL", "", "select,insert,update", "",
			"NEVER", nil)

	mock.ExpectQuery("SELECT.*FROM information_schema.columns").
		WithArgs("test_db", "users").
		WillReturnRows(rows)

	// Call the function
	cols, err := GetTableColumnMeta(context.Background(), db, "test_db", "users")
	require.NoError(t, err)

	// Verify results
	assert.Len(t, cols, 3)

	// Check id column
	assert.Equal(t, "id", cols[0].Name)
	assert.True(t, cols[0].PrimaryKey)
	assert.True(t, cols[0].AutoIncrement)
	assert.Equal(t, ColumnDataTypeInt, cols[0].GetType())

	// Check name column
	assert.Equal(t, "name", cols[1].Name)
	assert.False(t, cols[1].PrimaryKey)
	assert.Equal(t, ColumnDataTypeString, cols[1].GetType())
	assert.Equal(t, "user name", cols[1].ColumnComment)

	// Check age column
	assert.Equal(t, "age", cols[2].Name)
	assert.True(t, cols[2].IsNullable)
	assert.Equal(t, ColumnDataTypeInt, cols[2].GetType())

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetTableMeta(t *testing.T) {
	db, mock := newMockDB(t)

	createTime := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	// Mock table metadata query - use snake_case column names for GORM mapping
	tableRows := sqlmock.NewRows([]string{
		"table_catalog", "table_schema", "table_name", "table_type",
		"engine", "version", "row_format", "table_rows",
		"avg_row_length", "data_length", "max_data_length", "index_length",
		"data_free", "auto_increment", "create_time", "update_time",
		"check_time", "table_collation", "checksum", "create_options",
		"table_comment", "temporary",
	}).AddRow("def", "test_db", "users", "BASE TABLE",
		"InnoDB", 10, "Dynamic", 10000,
		100, 1000000, 0, 500000,
		0, 10001, createTime, nil,
		nil, "utf8mb4_general_ci", nil, "",
		"user table", 0)

	mock.ExpectQuery("SELECT.*FROM information_schema.tables").
		WithArgs("test_db", "users").
		WillReturnRows(tableRows)
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).AddRow(nil, nil, nil, nil, nil, 10000, 1000000, 500000))

	// Mock columns query
	colRows := sqlmock.NewRows([]string{
		"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
		"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
		"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
		"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
		"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
		"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
		"IS_GENERATED", "GENERATION_EXPRESSION",
	}).AddRow("def", "test_db", "users", "id",
		1, nil, false, "bigint",
		nil, nil, 20, 0, nil,
		nil, nil, "bigint(20)",
		"PRI", "auto_increment", "select,insert,update", "",
		"NEVER", nil)

	mock.ExpectQuery("SELECT.*FROM information_schema.columns").
		WithArgs("test_db", "users").
		WillReturnRows(colRows)
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", "id", true, true, 1, 10000))

	// Call the function
	meta, err := GetTableMeta(context.Background(), db, "test_db", "users")
	require.NoError(t, err)

	// Verify results
	assert.Equal(t, "users", meta.Name)
	assert.Equal(t, "test_db", meta.Schema)
	assert.Equal(t, "InnoDB", meta.Engine)
	assert.Equal(t, int64(10000), meta.Rows)
	assert.Equal(t, "user table", meta.Comment)
	assert.Len(t, meta.Columns, 1)
	assert.Empty(t, meta.Partitions)

	// Test GetColumn method
	col := meta.GetColumn("id")
	assert.NotNil(t, col)
	assert.Equal(t, "id", col.Name)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetPartitionMeta(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectQuery("SELECT.*FROM information_schema.PARTITIONS").
		WithArgs("test_db", "orders").
		WillReturnRows(sqlmock.NewRows([]string{
			"PARTITION_NAME", "PARTITION_METHOD", "PARTITION_EXPRESSION", "PARTITION_DESCRIPTION",
			"PARTITION_ORDINAL_POSITION", "SUBPARTITION_NAME", "SUBPARTITION_METHOD",
			"SUBPARTITION_EXPRESSION", "SUBPARTITION_ORDINAL_POSITION", "TABLE_ROWS", "DATA_LENGTH", "INDEX_LENGTH",
		}).
			AddRow("p0", "RANGE", "tenant_id", "100", 1, nil, nil, nil, nil, 1000, 100000, 20000).
			AddRow("pmax", "RANGE", "tenant_id", "MAXVALUE", 2, nil, nil, nil, nil, 2000, 200000, 40000))

	partitions, err := GetPartitionMeta(context.Background(), db, "test_db", "orders")
	require.NoError(t, err)
	require.Len(t, partitions, 2)
	assert.Equal(t, "p0", partitions[0].Name)
	assert.Equal(t, "tenant_id", partitions[0].Expression)
	assert.Equal(t, int64(2000), partitions[1].Rows)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetSchemaMeta(t *testing.T) {
	db, mock := newMockDB(t)

	// Mock schema metadata query - use snake_case for GORM field mapping
	rows := sqlmock.NewRows([]string{
		"catalog", "name", "character",
		"collation", "sql_path", "comment",
	}).AddRow("def", "test_db", "utf8mb4", "utf8mb4_general_ci", nil, "test database")

	mock.ExpectQuery("SELECT.*FROM information_schema.SCHEMATA").
		WithArgs("test_db").
		WillReturnRows(rows)

	// Call the function
	meta, err := GetSchemaMeta(context.Background(), db, "test_db")
	require.NoError(t, err)

	// Verify results
	assert.Equal(t, "test_db", meta.Name)
	assert.Equal(t, "utf8mb4", meta.Character)
	assert.Equal(t, "utf8mb4_general_ci", meta.Collation)

	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetColumnDataType(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"varchar(255)", "varchar"},
		{"int(11)", "int"},
		{"bigint(20) unsigned", "bigint"},
		{"decimal(10,2)", "decimal"},
		{"text", "text"},
		{"datetime", "datetime"},
		{"enum('a','b','c')", "enum"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := getColumnDataType(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestTableMeta_GetColumn(t *testing.T) {
	meta := &TableMeta{
		ColumnMap: collections.NewMap[string, *TableColumnMeta](),
	}

	meta.ColumnMap.Set("id", &TableColumnMeta{Name: "id"})
	meta.ColumnMap.Set("name", &TableColumnMeta{Name: "name"})

	// Test case insensitive lookup (GetColumn converts to lowercase)
	col := meta.GetColumn("ID")
	assert.Nil(t, col)
	col = meta.GetColumn("id")
	assert.Equal(t, "id", col.Name)

	col = meta.GetColumn("Name")
	assert.Nil(t, col)
	col = meta.GetColumn("name")
	assert.Equal(t, "name", col.Name)

	// Test non-existing column
	col = meta.GetColumn("nonexistent")
	assert.Nil(t, col)
}

func TestColumnDataType_GetType(t *testing.T) {
	tests := []struct {
		columnType string
		expected   ColumnDataTypeClass
	}{
		{"int(11)", ColumnDataTypeInt},
		{"bigint(20)", ColumnDataTypeInt},
		{"tinyint(1)", ColumnDataTypeInt},
		{"float", ColumnDataTypeFloat},
		{"double", ColumnDataTypeFloat},
		{"decimal(10,2)", ColumnDataTypeFloat},
		{"varchar(255)", ColumnDataTypeString},
		{"text", ColumnDataTypeString},
		{"char(10)", ColumnDataTypeString},
		{"datetime", ColumnDataTypeOther},
		{"blob", ColumnDataTypeOther},
		{"json", ColumnDataTypeOther},
	}

	for _, tt := range tests {
		t.Run(tt.columnType, func(t *testing.T) {
			col := &TableColumnMeta{}
			tp := getColumnDataType(tt.columnType)
			switch tp {
			case "tinyint", "smallint", "mediumint", "int", "bigint":
				col.DataTypeClass = ColumnDataTypeInt
			case "float", "double", "decimal", "numeric":
				col.DataTypeClass = ColumnDataTypeFloat
			case "char", "varchar", "text", "tinytext", "mediumtext", "longtext":
				col.DataTypeClass = ColumnDataTypeString
			default:
				col.DataTypeClass = ColumnDataTypeOther
			}
			assert.Equal(t, tt.expected, col.GetType())
		})
	}
}

func TestInformationSchemaGenerationExpressionAvailability(t *testing.T) {
	tests := []struct {
		version string
		want    bool
	}{
		{version: "5.6.51", want: false},
		{version: "5.7.5", want: false},
		{version: "5.7.6", want: true},
		{version: "5.7.44", want: true},
		{version: "8.0.32", want: true},
		{version: "10.1.48-MariaDB", want: false},
		{version: "10.2.4-MariaDB", want: false},
		{version: "10.2.5-MariaDB", want: true},
		{version: "10.6.18-MariaDB-0ubuntu0.22.04.1-log", want: true},
		{version: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			version := util.ParseVersion(tt.version)
			assert.Equal(t, tt.want, informationSchemaHasGenerationExpression(&version))
		})
	}
	assert.False(t, informationSchemaHasGenerationExpression(nil))
}

func TestMissingGenerationExpressionColumn(t *testing.T) {
	missing := &mysqldriver.MySQLError{Number: 1054, Message: "Unknown column 'GENERATION_EXPRESSION' in 'field list'"}
	assert.True(t, missingGenerationExpressionColumn(missing))
	assert.True(t, missingGenerationExpressionColumn(fmt.Errorf("Error 1054 (42S22): Unknown column 'GENERATION_EXPRESSION' in 'field list'")))

	otherColumn := &mysqldriver.MySQLError{Number: 1054, Message: "Unknown column 'SRS_ID' in 'field list'"}
	assert.False(t, missingGenerationExpressionColumn(otherColumn))
	assert.False(t, missingGenerationExpressionColumn(fmt.Errorf("Error 1146 (42S02): Table 'information_schema.columns' doesn't exist")))
	assert.False(t, missingGenerationExpressionColumn(nil))
}

func TestGetTableColumnMetaReadsGenerationExpressionWhenSupported(t *testing.T) {
	db, mock := newMockDB(t)
	version := util.ParseVersion("5.7.44")
	mock.ExpectQuery(`GENERATION_EXPRESSION\s+FROM information_schema.columns`).
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"TABLE_CATALOG", "TABLE_SCHEMA", "TABLE_NAME", "COLUMN_NAME",
			"ORDINAL_POSITION", "COLUMN_DEFAULT", "is_nullable", "DATA_TYPE",
			"CHARACTER_MAXIMUM_LENGTH", "CHARACTER_OCTET_LENGTH",
			"NUMERIC_PRECISION", "NUMERIC_SCALE", "DATETIME_PRECISION",
			"CHARACTER_SET_NAME", "COLLATION_NAME", "COLUMN_TYPE",
			"COLUMN_KEY", "EXTRA", "PRIVILEGES", "COLUMN_COMMENT",
			"GENERATION_EXPRESSION",
		}).AddRow("def", "test_db", "users", "full_name",
			1, nil, true, "varchar",
			255, 765, nil, nil, nil,
			"utf8mb4", "utf8mb4_general_ci", "varchar(255)",
			"", "VIRTUAL GENERATED", "select,insert,update", "",
			"concat(`first_name`,' ',`last_name`)"))

	cols, err := getTableColumnMeta(context.Background(), db, "test_db", "users", &version)
	require.NoError(t, err)
	require.Len(t, cols, 1)
	assert.Equal(t, "concat(`first_name`,' ',`last_name`)", cols[0].GenerationExpression)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetTableMetaOmitsGenerationExpressionOnMySQL56(t *testing.T) {
	db, mock := newMockDB(t)
	version := util.ParseVersion("5.6.51")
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
			nil, nil, "bigint(20)",
			"PRI", "auto_increment", "select,insert,update", ""))
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY",
		}).AddRow("PRIMARY", "id", true, true, 1, 10000))

	meta, err := getTableMeta(context.Background(), db, "test_db", "users", &version)
	require.NoError(t, err)
	require.Len(t, meta.Columns, 1)
	assert.Equal(t, "id", meta.Columns[0].Name)
	assert.Empty(t, meta.Columns[0].GenerationExpression)
	assert.True(t, meta.Columns[0].PrimaryKey)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetTableColumnMetaFallsBackWhenGenerationExpressionIsMissing(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectQuery(`GENERATION_EXPRESSION\s+FROM information_schema.columns`).
		WithArgs("test_db", "users").
		WillReturnError(fmt.Errorf("Error 1054 (42S22): Unknown column 'GENERATION_EXPRESSION' in 'field list'"))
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
			nil, nil, "bigint(20)",
			"PRI", "auto_increment", "select,insert,update", ""))

	cols, err := GetTableColumnMeta(context.Background(), db, "test_db", "users")
	require.NoError(t, err)
	require.Len(t, cols, 1)
	assert.Equal(t, "id", cols[0].Name)
	assert.Empty(t, cols[0].GenerationExpression)
	assert.True(t, cols[0].AutoIncrement)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestGetTableMetaReturnsErrorWhenTableDoesNotExist(t *testing.T) {
	emptyTableRows := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"table_catalog", "table_schema", "table_name", "table_type",
			"engine", "version", "row_format", "table_rows",
			"avg_row_length", "data_length", "max_data_length", "index_length",
			"data_free", "auto_increment", "create_time", "update_time",
			"check_time", "table_collation", "checksum", "create_options",
			"table_comment",
		})
	}

	t.Run("GetTableMeta", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery("SELECT.*FROM information_schema.tables").
			WithArgs("test_db", "missing_tbl").
			WillReturnRows(emptyTableRows())

		meta, err := GetTableMeta(context.Background(), gormDB, "test_db", "missing_tbl")
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrTableNotFound), "unexpected error: %v", err)
		assert.Nil(t, meta)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("CollectTableInfoWithoutStats", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery("SELECT.*FROM information_schema.tables").
			WithArgs("test_db", "missing_tbl").
			WillReturnRows(emptyTableRows())

		info, err := CollectTableInfoWithoutStats(context.Background(), gormDB, "test_db", "missing_tbl")
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrTableNotFound), "unexpected error: %v", err)
		assert.Nil(t, info)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("CollectTableInfoWithOptions", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery("SELECT.*FROM information_schema.tables").
			WithArgs("test_db", "missing_tbl").
			WillReturnRows(emptyTableRows())

		info, err := CollectTableInfoWithOptions(context.Background(), gormDB, "test_db", "missing_tbl", util.ParseVersion("8.0.45"), SamplingMethodRandom)
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrTableNotFound), "unexpected error: %v", err)
		assert.NotContains(t, err.Error(), "no suitable index found for sampling")
		assert.Nil(t, info)
		assert.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("DBContextDoesNotCacheMissingTable", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery("SELECT.*FROM information_schema.SCHEMATA").
			WithArgs("test_db").
			WillReturnRows(sqlmock.NewRows([]string{
				"CATALOG_NAME", "SCHEMA_NAME", "DEFAULT_CHARACTER_SET_NAME", "DEFAULT_COLLATION_NAME", "SQL_PATH",
			}).AddRow("def", "test_db", "utf8mb4", "utf8mb4_0900_ai_ci", nil))
		mock.ExpectQuery("SELECT.*FROM information_schema.tables").
			WithArgs("test_db", "missing_tbl").
			WillReturnRows(emptyTableRows())

		layeredCache := NewTableInfoLayeredCache(DefaultTableInfoCacheConfig())
		dbCtx := &DBContext{
			Context:     context.Background(),
			db:          gormDB,
			Version:     util.ParseVersion("8.0.45"),
			schemaCache: collections.NewMap[string, *schemaCachedInfo](),
			tableCache:  layeredCache,
		}

		info, err := dbCtx.GetTableInfoBase("test_db", "missing_tbl")
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrTableNotFound), "unexpected error: %v", err)
		assert.Nil(t, info)

		key := dbCtx.RelationKey("test_db", "missing_tbl")
		local, _ := dbCtx.getLocalTableInfo(key)
		assert.Nil(t, local)
		_, ok := layeredCache.getTableInfoWithDetail(key.Encode(), time.Now(), tableInfoDetailBase)
		assert.False(t, ok)
		assert.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestGetIndexMetaFromStatisticsMarksFunctionalKeyPartAsExpression(t *testing.T) {
	gormDB, mock := newMockDB(t)

	// MySQL 8.0+ functional indexes have COLUMN_NAME = NULL and SUB_PART = NULL
	// (so SUB_PART IS NULL evaluates to true).
	rows := sqlmock.NewRows([]string{
		"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary",
		"SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "INDEX_TYPE",
	}).
		AddRow("PRIMARY", "id", true, true, 1, 1000, true, "A", "BTREE").
		AddRow("idx_day_status", nil, false, false, 1, 30, true, "A", "BTREE").
		AddRow("idx_day_status", "status", false, false, 2, 60, true, "A", "BTREE")

	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "events").
		WillReturnRows(rows)

	indexes, err := getIndexMetaFromStatistics(context.Background(), gormDB, "test_db", "events")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())

	idxExpr, ok := indexes.TryGet("idx_day_status")
	require.True(t, ok)
	require.Len(t, idxExpr.Columns, 2)

	exprPart := idxExpr.Columns[0]
	assert.True(t, exprPart.IsExpression())
	assert.Empty(t, exprPart.ColumnName)
	assert.Empty(t, exprPart.ColumnNameL)
	assert.False(t, exprPart.fullWidth, "functional key part must not be treated as a full-width plain column")
	assert.False(t, exprPart.coversColumn(nil))

	namedPart := idxExpr.Columns[1]
	assert.False(t, namedPart.IsExpression())
	assert.Equal(t, "status", namedPart.ColumnName)
	assert.True(t, namedPart.fullWidth)

	// Verify downstream TableInfo, IndexStats, PartOrder, and IndexPartCoversValue.
	colID := &TableColumnMeta{Name: "id", NameL: "id", DataType: "bigint", DataTypeClass: ColumnDataTypeInt, PrimaryKey: true}
	colStatus := &TableColumnMeta{Name: "status", NameL: "status", DataType: "varchar", DataTypeClass: ColumnDataTypeString}
	meta := &TableMeta{
		Schema:    "test_db",
		Name:      "events",
		Rows:      1000,
		Columns:   []*TableColumnMeta{colID, colStatus},
		ColumnMap: collections.NewMap[string, *TableColumnMeta](),
		Indexes:   indexes,
	}
	meta.ColumnMap.Set("id", colID)
	meta.ColumnMap.Set("status", colStatus)

	tableStats := &TableStats{
		Database:  "test_db",
		Table:     "events",
		TotalRows: 1000,
		Columns: []*ColumnStats{
			{Name: "id", DataType: "bigint", DistinctCount: 1000},
			{Name: "status", DataType: "varchar", DistinctCount: 5},
		},
	}
	idxStats := convertToIndexStats(sortedIndexMetasFromMap(indexes), tableStats, meta)
	statsByName := map[string]*IndexStats{}
	for _, s := range idxStats {
		statsByName[s.Name] = s
	}
	exprStats := statsByName["idx_day_status"]
	require.NotNil(t, exprStats)
	require.Len(t, exprStats.Columns, 2)
	assert.False(t, exprStats.Columns[0].fullWidth)
	assert.True(t, exprStats.Columns[1].fullWidth)

	tableIndexes := []*TableIndexInfo{
		{Meta: indexes.Get("PRIMARY"), Stats: statsByName["PRIMARY"]},
		{Meta: idxExpr, Stats: exprStats},
	}
	info := buildTableInfo(meta, tableStats, nil, []*TableColumnInfo{{Meta: colID}, {Meta: colStatus}}, tableIndexes)
	assert.Empty(t, info.FirstColIndexes[""], "functional leading key part must not be indexed under empty column name")
	assert.Empty(t, info.ColIndexes[""], "functional key part must not be indexed under empty column name")
	assert.Empty(t, meta.GetIndexByCol(""))

	var exprVI *VirtualIndex
	for _, vi := range info.GetVirtualIndexes() {
		if vi.Name == "idx_day_status" {
			exprVI = vi
			break
		}
	}
	require.NotNil(t, exprVI)
	part0 := exprVI.PartOrder(0)
	assert.True(t, part0.Expression)
	assert.True(t, part0.WidthKnown)
	assert.False(t, part0.FullWidth)
	assert.False(t, info.IndexPartCoversValue(exprVI, 0))
	assert.False(t, exprVI.HasFullWidthPart(0))

	part1 := exprVI.PartOrder(1)
	assert.False(t, part1.Expression)
	assert.True(t, part1.FullWidth)
	assert.True(t, info.IndexPartCoversValue(exprVI, 1))
}

func TestTableMetaGetIndexAndNilSafety(t *testing.T) {
	// TableMeta.GetIndex handles nil receivers and case-insensitive names like PRIMARY.
	var nilMeta *TableMeta
	require.Nil(t, nilMeta.GetIndex("PRIMARY"))

	meta := &TableMeta{Indexes: collections.NewMap[string, *TableIndexMeta]()}
	primary := &TableIndexMeta{Name: "PRIMARY", Columns: []*IndexColMeta{{ColumnName: "id", ColumnNameL: "id"}}}
	meta.Indexes.Set("PRIMARY", primary)
	require.Equal(t, primary, meta.GetIndex("PRIMARY"))
	require.Equal(t, primary, meta.GetIndex("primary"))
	require.Nil(t, meta.GetIndex("missing"))

	// Nil Meta guard on TableIndexInfo helpers.
	emptyIdx := &TableIndexInfo{Meta: nil}
	require.Empty(t, emptyIdx.GetFirstColumnL())
	require.Nil(t, emptyIdx.GetColumnsL())

	// Deterministic case-insensitive GetColumnHistogram.
	hA := &Histogram{ColumnName: "Status"}
	hB := &Histogram{ColumnName: "status"}
	ti := &TableInfo{Stats: &TableStats{Histograms: map[string]*Histogram{
		"Status": hA,
		"STATUS": hB,
	}}}
	first := ti.GetColumnHistogram("status")
	require.NotNil(t, first)
	for range 32 {
		require.Same(t, first, ti.GetColumnHistogram("status"))
	}
}

func TestGetIndexMetaPersistentOnSkipsDeadInnoDBQueries(t *testing.T) {
	// GetIndexMeta must query INFORMATION_SCHEMA.STATISTICS directly without
	// issuing SHOW GLOBAL VARIABLES LIKE 'innodb_stats_persistent' or dead
	// mysql.innodb_index_stats queries.
	gormDB, mock := newMockDB(t)
	mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("app", "orders").
		WillReturnRows(sqlmock.NewRows([]string{
			"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "index_type",
		}).AddRow("PRIMARY", "id", true, true, 1, 1000, true, "A", "BTREE"))

	indexes, err := GetIndexMeta(context.Background(), gormDB, "app", "orders")
	require.NoError(t, err)
	require.Equal(t, 1, indexes.Len())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestGetIndexMetaReadsVisibilityAndFallsBackBeforeMySQL80(t *testing.T) {
	t.Run("MySQL 8.0 records IS_VISIBLE NO as invisible and YES as visible", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery("SELECT.*IS_VISIBLE.*FROM INFORMATION_SCHEMA\\.STATISTICS").
			WithArgs("app", "orders").
			WillReturnRows(sqlmock.NewRows([]string{
				"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "index_type", "IS_VISIBLE",
			}).
				AddRow("PRIMARY", "id", true, true, 1, 1000, true, "A", "BTREE", "YES").
				AddRow("idx_hidden", "tenant_id", false, false, 1, 50, true, "A", "BTREE", "NO"))

		ver80 := util.ParseVersion("8.0.36")
		indexes, err := getIndexMeta(context.Background(), gormDB, "app", "orders", &ver80)
		require.NoError(t, err)
		pk, ok := indexes.TryGet("PRIMARY")
		require.True(t, ok)
		assert.False(t, pk.IsInvisible())
		hidden, ok := indexes.TryGet("idx_hidden")
		require.True(t, ok)
		assert.True(t, hidden.IsInvisible())
		assert.True(t, hidden.Columns[0].IsInvisible())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("unknown version falls back cleanly on Error 1054 missing IS_VISIBLE", func(t *testing.T) {
		gormDB, mock := newMockDB(t)
		mock.ExpectQuery("SELECT.*IS_VISIBLE.*FROM INFORMATION_SCHEMA\\.STATISTICS").
			WithArgs("app", "orders").
			WillReturnError(&mysqldriver.MySQLError{Number: 1054, Message: "Unknown column 'IS_VISIBLE' in 'field list'"})
		mock.ExpectQuery("SELECT.*FROM INFORMATION_SCHEMA\\.STATISTICS").
			WithArgs("app", "orders").
			WillReturnRows(sqlmock.NewRows([]string{
				"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "index_type",
			}).AddRow("PRIMARY", "id", true, true, 1, 1000, true, "A", "BTREE"))

		indexes, err := GetIndexMeta(context.Background(), gormDB, "app", "orders")
		require.NoError(t, err)
		pk, ok := indexes.TryGet("PRIMARY")
		require.True(t, ok)
		assert.False(t, pk.IsInvisible())
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("known MySQL 5.7 and MariaDB omit IS_VISIBLE without triggering Error 1054", func(t *testing.T) {
		for _, verStr := range []string{"5.6.23", "5.7.44", "10.6.18-MariaDB"} {
			t.Run(verStr, func(t *testing.T) {
				gormDB, mock := newMockDB(t)
				ver := util.ParseVersion(verStr)
				mock.ExpectQuery("SELECT[\\s\\S]*INDEX_TYPE\\s+FROM INFORMATION_SCHEMA\\.STATISTICS").
					WithArgs("app", "orders").
					WillReturnRows(sqlmock.NewRows([]string{
						"INDEX_NAME", "COLUMN_NAME", "is_unique", "is_primary", "SEQ_IN_INDEX", "CARDINALITY", "full_width", "key_direction", "index_type",
					}).AddRow("PRIMARY", "id", true, true, 1, 1000, true, "A", "BTREE"))

				indexes, err := getIndexMeta(context.Background(), gormDB, "app", "orders", &ver)
				require.NoError(t, err)
				require.Equal(t, 1, indexes.Len())
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})
}
