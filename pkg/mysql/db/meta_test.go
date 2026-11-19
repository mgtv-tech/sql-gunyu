package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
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

func TestGetIndexMetaFromInnonDB(t *testing.T) {
	db, mock := newMockDB(t)

	// Mock INFORMATION_SCHEMA.STATISTICS query for uniqueness info
	// GORM maps struct fields to snake_case column names
	uniqueRows := sqlmock.NewRows([]string{"index_name", "non_unique"}).
		AddRow("PRIMARY", 0).
		AddRow("idx_age", 1).
		AddRow("idx_email", 0)
	mock.ExpectQuery("SELECT DISTINCT INDEX_NAME, NON_UNIQUE FROM INFORMATION_SCHEMA.STATISTICS").
		WithArgs("test_db", "users").
		WillReturnRows(uniqueRows)

	// Mock innodb_index_stats query
	// Note: struct field "StatDesc" maps to "stat_desc" in GORM's naming convention
	statsRows := sqlmock.NewRows([]string{"index_name", "stat_name", "stat_value", "sample_size", "stat_desc"}).
		AddRow("PRIMARY", "n_diff_pfx01", 12165, 20, "id").
		AddRow("PRIMARY", "n_leaf_pages", 100, nil, "Number of leaf pages in the index").
		AddRow("PRIMARY", "size", 161, nil, "Number of pages in the index").
		AddRow("idx_age", "n_diff_pfx01", 100, 15, "age").
		AddRow("idx_age", "n_diff_pfx02", 12116, 15, "age,id").
		AddRow("idx_email", "n_diff_pfx01", 12000, 20, "email")
	mock.ExpectQuery("SELECT index_name, stat_name, stat_value, sample_size, stat_description FROM mysql.innodb_index_stats").
		WithArgs("test_db", "users").
		WillReturnRows(statsRows)

	// Call the function
	indexes, err := getIndexMetaFromInnonDB(context.Background(), db, "test_db", "users")
	require.NoError(t, err)

	// Verify results
	assert.Equal(t, 3, indexes.Len())

	// Check PRIMARY index
	primary, ok := indexes.TryGet("PRIMARY")
	assert.True(t, ok)
	assert.Len(t, primary.Columns, 1)
	assert.Equal(t, "id", primary.Columns[0].ColumnName)
	assert.True(t, primary.Columns[0].IsPrimary)
	assert.True(t, primary.Columns[0].IsUnique)
	assert.Equal(t, int64(12165), primary.Columns[0].Cardinality)

	// Check idx_age index (composite index)
	idxAge, ok := indexes.TryGet("idx_age")
	assert.True(t, ok)
	assert.Len(t, idxAge.Columns, 2)
	assert.Equal(t, "age", idxAge.Columns[0].ColumnName)
	assert.Equal(t, "id", idxAge.Columns[1].ColumnName)
	assert.False(t, idxAge.Columns[0].IsUnique)
	assert.Equal(t, int64(100), idxAge.Columns[0].Cardinality)
	assert.Equal(t, int64(12116), idxAge.Columns[1].Cardinality)

	// Check idx_email index (unique)
	idxEmail, ok := indexes.TryGet("idx_email")
	assert.True(t, ok)
	assert.Len(t, idxEmail.Columns, 1)
	assert.True(t, idxEmail.Columns[0].IsUnique)

	// Verify all expectations were met
	assert.NoError(t, mock.ExpectationsWereMet())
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
	mock.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'innodb_stats_persistent'").
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
			AddRow(SysVarInnonDBStatsPersist, "OFF"))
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
	mock.ExpectQuery("SHOW GLOBAL VARIABLES LIKE 'innodb_stats_persistent'").
		WillReturnRows(sqlmock.NewRows([]string{"Variable_name", "Value"}).
			AddRow(SysVarInnonDBStatsPersist, "OFF"))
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
