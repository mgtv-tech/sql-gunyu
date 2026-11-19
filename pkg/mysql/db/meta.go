package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

const (
	// "tinyint", "smallint", "mediumint", "int", "bigint", "integer"
	// 混用 signed 和 unsigned :  有隐式转换风险
	ColDataTypeTinyint   string = "tinyint"
	ColDataTypeSmallint  string = "smallint"
	ColDataTypeMediumint string = "mediumint"
	ColDataTypeInt       string = "int"
	ColDataTypeBigint    string = "bigint"
	ColDataTypeInteger   string = "integer"

	// "decimal",  "numeric"
	ColDataTypeDecimal string = "decimal"
	ColDataTypeNumeric string = "numeric"

	// "float", "double", "real"
	ColDataTypeFloat  string = "float"
	ColDataTypeDouble string = "double"
	ColDataTypeReal   string = "real"

	// "char", "varchar", "text", "tinytext", "mediumtext", "longtext", "enum", "set"
	// CHARACTER_SET_NAME 和COLLATION_NAME要相同
	ColDataTypeChar       string = "char"
	ColDataTypeVarchar    string = "varchar"
	ColDataTypeText       string = "text"
	ColDataTypeTinytext   string = "tinytext"
	ColDataTypeMediumtext string = "mediumtext"
	ColDataTypeLongtext   string = "longtext"
	ColDataTypeEnum       string = "enum"
	ColDataTypeSet        string = "set"

	// datetime
	ColDataTypeDatetime  string = "datetime"
	ColDataTypeTimestamp string = "timestamp"
	ColDataTypeDate      string = "date"
	ColDataTypeTime      string = "time"
	ColDataTypeYear      string = "year"

	// BINARY ：
	ColDataTypeVarbinary  string = "varbinary"
	ColDataTypeTinyblob   string = "tinyblob"
	ColDataTypeBlob       string = "blob"
	ColDataTypeMediumblob string = "mediumblob"
	ColDataTypeLONGBLOB   string = "longblob"
)

func GetTableColumnMeta(ctx context.Context, db *gorm.DB, schema, table string) ([]*TableColumnMeta, error) {
	return getTableColumnMeta(ctx, db, schema, table, nil)
}

func getTableColumnMeta(ctx context.Context, db *gorm.DB, schema, table string, version *util.MySQLVersion) ([]*TableColumnMeta, error) {
	// Unknown servers still try the 5.7+ column, then retry without it. A known
	// older server skips the column so MySQL 5.6 does not log Error 1054.
	includeGeneration := version == nil || !version.IsValid() || informationSchemaHasGenerationExpression(version)
	cols, err := scanTableColumnMeta(ctx, db, schema, table, includeGeneration)
	if err != nil && includeGeneration && missingGenerationExpressionColumn(err) {
		return scanTableColumnMeta(ctx, db, schema, table, false)
	}
	return cols, err
}

func scanTableColumnMeta(ctx context.Context, db *gorm.DB, schema, table string, includeGenerationExpression bool) ([]*TableColumnMeta, error) {

	type tableColumnMeta struct {
		TableCatalog           string         `db:"TABLE_CATALOG"`
		TableSchema            string         `db:"TABLE_SCHEMA"`
		TableName              string         `db:"TABLE_NAME"`
		ColumnName             string         `db:"COLUMN_NAME"`
		OrdinalPosition        uint64         `db:"ORDINAL_POSITION"`
		ColumnDefault          sql.NullString `db:"COLUMN_DEFAULT"`
		IsNullable             bool           `db:"is_nullable"`
		DataType               string         `db:"DATA_TYPE"`
		CharacterMaximumLength sql.NullInt64  `db:"CHARACTER_MAXIMUM_LENGTH"`
		CharacterOctetLength   sql.NullInt64  `db:"CHARACTER_OCTET_LENGTH"`
		NumericPrecision       sql.NullInt64  `db:"NUMERIC_PRECISION"`
		NumericScale           sql.NullInt64  `db:"NUMERIC_SCALE"`
		DatetimePrecision      sql.NullInt64  `db:"DATETIME_PRECISION"`
		CharacterSetName       sql.NullString `db:"CHARACTER_SET_NAME"`
		CollationName          sql.NullString `db:"COLLATION_NAME"`
		ColumnType             string         `db:"COLUMN_TYPE"`
		ColumnKey              string         `db:"COLUMN_KEY"`
		Extra                  string         `db:"EXTRA"`
		Privileges             string         `db:"PRIVILEGES"`
		ColumnComment          string         `db:"COLUMN_COMMENT"`
		GenerationExpression   sql.NullString `db:"GENERATION_EXPRESSION"`
	}

	dbCols := []*tableColumnMeta{}
	query := columnMetaSelectSQL(includeGenerationExpression)
	if err := db.WithContext(ctx).Raw(query, schema, table).Scan(&dbCols).Error; err != nil {
		return nil, err
	}

	cols := []*TableColumnMeta{}
	for _, dbCol := range dbCols {
		col := &TableColumnMeta{
			TableCatalog:           dbCol.TableCatalog,
			TableSchema:            dbCol.TableSchema,
			TableName:              dbCol.TableName,
			Name:                   dbCol.ColumnName,
			NameL:                  strings.ToLower(dbCol.ColumnName),
			OrdinalPosition:        dbCol.OrdinalPosition,
			ColumnDefault:          dbCol.ColumnDefault.String,
			IsNullable:             dbCol.IsNullable,
			DataType:               dbCol.DataType,
			CharacterMaximumLength: dbCol.CharacterMaximumLength.Int64,
			CharacterOctetLength:   dbCol.CharacterOctetLength.Int64,
			NumericPrecision:       dbCol.NumericPrecision.Int64,
			NumericScale:           dbCol.NumericScale.Int64,
			DatetimePrecision:      dbCol.DatetimePrecision.Int64,
			CharacterSetName:       dbCol.CharacterSetName.String,
			CollationName:          dbCol.CollationName.String,
			ColumnType:             dbCol.ColumnType,
			ColumnKey:              dbCol.ColumnKey,
			Extra:                  dbCol.Extra,
			Privileges:             dbCol.Privileges,
			ColumnComment:          dbCol.ColumnComment,
			GenerationExpression:   dbCol.GenerationExpression.String,
		}
		tp := getColumnDataType(dbCol.ColumnType)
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
		switch col.ColumnKey {
		case "PRI":
			col.PrimaryKey = true
		case "UNI":
			col.UniqueKey = true
		}
		// auto increment
		if strings.Contains(strings.ToLower(dbCol.Extra), "auto_increment") {
			col.AutoIncrement = true
		}

		cols = append(cols, col)
	}
	return cols, nil
}

// getColumnDataType returns the base data type for a column
func getColumnDataType(columnType string) string {
	// Extract base type from full type definition
	// e.g., "varchar(255)" -> "varchar", "int(11)" -> "int"
	for i, c := range columnType {
		if c == '(' || c == ' ' {
			return columnType[:i]
		}
	}
	return columnType
}

func GetTableMeta(ctx context.Context, db *gorm.DB, schema, table string) (*TableMeta, error) {
	return getTableMeta(ctx, db, schema, table, nil)
}

func getTableMeta(ctx context.Context, db *gorm.DB, schema, table string, version *util.MySQLVersion) (*TableMeta, error) {

	type tableMeta struct {
		TableCatalog   string         `db:"TABLE_CATALOG"`
		TableSchema    string         `db:"TABLE_SCHEMA"`
		TableName      string         `db:"TABLE_NAME"`
		TableType      string         `db:"TABLE_TYPE"`
		Engine         sql.NullString `db:"ENGINE"`
		Version        sql.NullInt64  `db:"VERSION"`
		TableRowFormat sql.NullString `db:"ROW_FORMAT"`
		TableRows      sql.NullInt64  `db:"TABLE_ROWS"`
		AvgRowLength   sql.NullInt64  `db:"AVG_ROW_LENGTH"`
		DataLength     sql.NullInt64  `db:"DATA_LENGTH"`
		MaxDataLength  sql.NullInt64  `db:"MAX_DATA_LENGTH"`
		IndexLength    sql.NullInt64  `db:"INDEX_LENGTH"`
		DataFree       sql.NullInt64  `db:"DATA_FREE"`
		AutoIncrement  sql.NullInt64  `db:"AUTO_INCREMENT"`
		CreateTime     sql.NullTime   `db:"CREATE_TIME"`
		UpdateTime     sql.NullTime   `db:"UPDATE_TIME"`
		CheckTime      sql.NullTime   `db:"CHECK_TIME"`
		TableCollation sql.NullString `db:"TABLE_COLLATION"`
		Checksum       sql.NullInt64  `db:"CHECKSUM"`
		CreateOptions  sql.NullString `db:"CREATE_OPTIONS"`
		TableComment   string         `db:"TABLE_COMMENT"`
		//MaxIndexLength sql.NullInt64  `db:"MAX_INDEX_LENGTH"`
		//Temporary sql.NullString `db:"TEMPORARY"`
	}

	metadata := &tableMeta{}
	query := "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, ENGINE, VERSION, ROW_FORMAT, TABLE_ROWS, AVG_ROW_LENGTH, DATA_LENGTH, MAX_DATA_LENGTH, INDEX_LENGTH, DATA_FREE, AUTO_INCREMENT, CREATE_TIME, UPDATE_TIME, CHECK_TIME, TABLE_COLLATION, CHECKSUM, CREATE_OPTIONS, TABLE_COMMENT FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?"
	err := db.WithContext(ctx).Raw(query, schema, table).Scan(&metadata).Error
	if err != nil {
		return nil, err
	}

	meta := &TableMeta{
		Catalog:       metadata.TableCatalog,
		Schema:        metadata.TableSchema,
		Name:          metadata.TableName,
		Type:          metadata.TableType,
		Engine:        metadata.Engine.String,
		Version:       metadata.Version.Int64,
		RowFormat:     metadata.TableRowFormat.String,
		Rows:          metadata.TableRows.Int64,
		AvgRowLength:  metadata.AvgRowLength.Int64,
		DataLength:    metadata.DataLength.Int64,
		MaxDataLength: metadata.MaxDataLength.Int64,
		IndexLength:   metadata.IndexLength.Int64,
		DataFree:      metadata.DataFree.Int64,
		AutoIncrement: metadata.AutoIncrement.Int64,
		CreateTime:    metadata.CreateTime.Time,
		UpdateTime:    metadata.UpdateTime.Time,
		CheckTime:     metadata.CheckTime.Time,
		Collation:     metadata.TableCollation.String,
		Checksum:      metadata.Checksum.Int64,
		CreateOptions: metadata.CreateOptions.String,
		Comment:       metadata.TableComment,
		ColumnMap:     collections.NewMap[string, *TableColumnMeta](),
	}

	meta.Partitions, err = GetPartitionMeta(ctx, db, schema, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get partition metadata: %w", err)
	}

	meta.Columns, err = getTableColumnMeta(ctx, db, schema, table, version)
	if err != nil {
		return nil, err
	}
	for _, col := range meta.Columns {
		meta.ColumnMap.Set(strings.ToLower(col.Name), col)
	}

	indexMetaMap, err := GetIndexMeta(ctx, db, schema, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get index metadata: %w", err)
	}
	meta.Indexes = indexMetaMap

	return meta, nil
}

// GetPartitionMeta returns named partitions only. For a non-partitioned table
// information_schema.PARTITIONS exposes a row whose PARTITION_NAME is NULL;
// that row is intentionally omitted.
func GetPartitionMeta(ctx context.Context, db *gorm.DB, schema, table string) ([]*PartitionMeta, error) {
	type partitionMeta struct {
		PartitionName        sql.NullString `db:"PARTITION_NAME"`
		PartitionMethod      sql.NullString `db:"PARTITION_METHOD"`
		PartitionExpression  sql.NullString `db:"PARTITION_EXPRESSION"`
		PartitionDescription sql.NullString `db:"PARTITION_DESCRIPTION"`
		PartitionOrdinal     sql.NullInt64  `db:"PARTITION_ORDINAL_POSITION"`
		SubpartitionName     sql.NullString `db:"SUBPARTITION_NAME"`
		SubpartitionMethod   sql.NullString `db:"SUBPARTITION_METHOD"`
		SubpartitionExpr     sql.NullString `db:"SUBPARTITION_EXPRESSION"`
		SubpartitionOrdinal  sql.NullInt64  `db:"SUBPARTITION_ORDINAL_POSITION"`
		TableRows            sql.NullInt64  `db:"TABLE_ROWS"`
		DataLength           sql.NullInt64  `db:"DATA_LENGTH"`
		IndexLength          sql.NullInt64  `db:"INDEX_LENGTH"`
	}

	var rows []*partitionMeta
	query := `SELECT PARTITION_NAME, PARTITION_METHOD, PARTITION_EXPRESSION,
		PARTITION_DESCRIPTION, PARTITION_ORDINAL_POSITION,
		SUBPARTITION_NAME, SUBPARTITION_METHOD, SUBPARTITION_EXPRESSION, SUBPARTITION_ORDINAL_POSITION, TABLE_ROWS,
		DATA_LENGTH, INDEX_LENGTH
		FROM information_schema.PARTITIONS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY PARTITION_ORDINAL_POSITION`
	if err := db.WithContext(ctx).Raw(query, schema, table).Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]*PartitionMeta, 0, len(rows))
	for _, row := range rows {
		if row == nil || !row.PartitionName.Valid || row.PartitionName.String == "" {
			continue
		}
		result = append(result, &PartitionMeta{
			Name:                   row.PartitionName.String,
			Method:                 row.PartitionMethod.String,
			Expression:             row.PartitionExpression.String,
			Description:            row.PartitionDescription.String,
			OrdinalPosition:        int(row.PartitionOrdinal.Int64),
			SubpartitionName:       row.SubpartitionName.String,
			SubpartitionMethod:     row.SubpartitionMethod.String,
			SubpartitionExpression: row.SubpartitionExpr.String,
			SubpartitionOrdinal:    int(row.SubpartitionOrdinal.Int64),
			Rows:                   row.TableRows.Int64,
			DataLength:             row.DataLength.Int64,
			IndexLength:            row.IndexLength.Int64,
		})
	}
	return result, nil
}

func GetSchemaMeta(ctx context.Context, db *gorm.DB, schema string) (*SchemaMeta, error) {
	type schemaMeta struct {
		Catalog   string         `json:"CATALOG_NAME"`
		Name      string         `json:"SCHEMA_NAME"`
		Character string         `json:"DEFAULT_CHARACTER_SET_NAME"`
		Collation string         `json:"DEFAULT_COLLATION_NAME"`
		SQLPath   sql.NullString `json:"SQL_PATH"`
	}

	metadata := &schemaMeta{}
	query := "SELECT CATALOG_NAME, SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, SQL_PATH FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?"
	if err := db.WithContext(ctx).Raw(query, schema).Scan(&metadata).Error; err != nil {
		return nil, err
	}
	return &SchemaMeta{
		Catalog:   metadata.Catalog,
		Name:      metadata.Name,
		Character: metadata.Character,
		Collation: metadata.Collation,
		SQLPath:   metadata.SQLPath.String,
	}, nil
}

func GetIndexMeta(ctx context.Context, db *gorm.DB, database, table string) (*collections.Map[string, *TableIndexMeta], error) {
	persist := false
	val, err := GetSystemVariable(ctx, db, SysVarInnonDBStatsPersist)
	if err == nil && val == "ON" {
		persist = true
	}

	if persist {
		idxMap, err := getIndexMetaFromInnonDB(ctx, db, database, table)
		if err != nil && idxMap != nil && idxMap.Len() > 0 {
			return idxMap, nil
		}
	}

	return getIndexMetaFromStatistics(ctx, db, database, table)
}

func getIndexMetaFromStatistics(ctx context.Context, db *gorm.DB, database, table string) (*collections.Map[string, *TableIndexMeta], error) {
	var indexList []struct {
		IndexColMeta `gorm:"embedded"`
		FullWidth    bool
	}

	query := `
		SELECT
			INDEX_NAME,
			COLUMN_NAME,
			NON_UNIQUE = 0 as is_unique,
			INDEX_NAME = 'PRIMARY' as is_primary,
			SEQ_IN_INDEX,
			CARDINALITY,
			SUB_PART IS NULL AS full_width
		FROM INFORMATION_SCHEMA.STATISTICS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY INDEX_NAME, SEQ_IN_INDEX
	`

	indexes := collections.NewMap[string, *TableIndexMeta]()
	err := db.WithContext(ctx).Raw(query, database, table).Scan(&indexList).Error
	if err != nil {
		return indexes, err
	}

	// Group indexes by name
	for i := range indexList {
		idx := &indexList[i].IndexColMeta
		idx.fullWidth = indexList[i].FullWidth
		idx.ColumnNameL = strings.ToLower(idx.ColumnName)
		if meta, ok := indexes.TryGet(idx.IndexName); ok {
			meta.Columns = append(meta.Columns, idx)
		} else {
			indexes.Set(idx.IndexName, &TableIndexMeta{Table: table, Name: idx.IndexName, Columns: []*IndexColMeta{idx}})
		}
	}

	return indexes, nil
}

func getIndexMetaFromInnonDB(ctx context.Context, db *gorm.DB, database, table string) (*collections.Map[string, *TableIndexMeta], error) {
	// SELECT index_name,stat_name,stat_value,sample_size,stat_description FROM mysql.innodb_index_stats where table_name='users';
	// +-------------------+--------------+------------+-------------+-----------------------------------+
	// | index_name        | stat_name    | stat_value | sample_size | stat_description                  |
	// +-------------------+--------------+------------+-------------+-----------------------------------+
	// | PRIMARY           | n_diff_pfx01 |      12165 |          20 | id                                |
	// | PRIMARY           | n_leaf_pages |        100 |        NULL | Number of leaf pages in the index |
	// | PRIMARY           | size         |        161 |        NULL | Number of pages in the index      |
	// | idx_age           | n_diff_pfx01 |        100 |          15 | age                               |
	// | idx_age           | n_diff_pfx02 |      12116 |          15 | age,id                            |
	// +-------------------+--------------+------------+-------------+-----------------------------------+

	// Get index uniqueness info from INFORMATION_SCHEMA.STATISTICS
	type IndexUniqueInfo struct {
		IndexName string
		NonUnique int
	}
	var uniqueInfoList []IndexUniqueInfo
	uniqueQuery := `SELECT DISTINCT INDEX_NAME, NON_UNIQUE FROM INFORMATION_SCHEMA.STATISTICS WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?`
	if err := db.WithContext(ctx).Raw(uniqueQuery, database, table).Scan(&uniqueInfoList).Error; err != nil {
		return nil, err
	}
	indexUniqueMap := make(map[string]bool)
	for _, info := range uniqueInfoList {
		indexUniqueMap[info.IndexName] = info.NonUnique == 0
	}

	type StatsRow struct {
		IndexName  string
		StatName   string
		StatValue  int64
		SampleSize sql.NullInt64
		StatDesc   string
	}

	var rows []StatsRow
	query := "SELECT index_name, stat_name, stat_value, sample_size, stat_description FROM mysql.innodb_index_stats WHERE database_name = ? AND table_name = ?"
	err := db.WithContext(ctx).Raw(query, database, table).Scan(&rows).Error
	if err != nil {
		return nil, err
	}

	// Group by index name, collect n_diff_pfx stats
	type PrefixStats struct {
		prefixIdx int
		statValue int64
		columns   []string
	}

	indexPrefixStats := make(map[string][]*PrefixStats)
	for _, row := range rows {
		// 校验信息
		if row.StatName == "" || row.StatDesc == "" {
			return nil, fmt.Errorf("invalid stat name or stat desc: %s, %s", row.StatName, row.StatDesc)
		}

		if strings.HasPrefix(row.StatName, "n_diff_pfx") {
			no, _ := strings.CutPrefix(row.StatName, "n_diff_pfx")
			idx, err := strconv.Atoi(no)
			if err != nil {
				continue
			}

			columns := strings.Split(row.StatDesc, ",")
			ps := &PrefixStats{
				prefixIdx: idx,
				statValue: row.StatValue,
				columns:   columns,
			}
			indexPrefixStats[row.IndexName] = append(indexPrefixStats[row.IndexName], ps)
		}
	}

	indexes := collections.NewMap[string, *TableIndexMeta]()
	for indexName, prefixStats := range indexPrefixStats {
		// Sort by prefixIdx
		sort.Slice(prefixStats, func(i, j int) bool {
			return prefixStats[i].prefixIdx < prefixStats[j].prefixIdx
		})

		isPrimary := indexName == "PRIMARY"
		isUnique := indexUniqueMap[indexName]
		meta := &TableIndexMeta{
			Table:   table,
			Name:    indexName,
			Columns: make([]*IndexColMeta, 0),
		}

		for i, ps := range prefixStats {
			// Get the newly added column in this prefix
			colName := ps.columns[len(ps.columns)-1]
			cardinality := ps.statValue

			meta.Columns = append(meta.Columns, &IndexColMeta{
				IndexName:   indexName,
				ColumnName:  colName,
				ColumnNameL: strings.ToLower(colName),
				IsUnique:    isUnique,
				IsPrimary:   isPrimary,
				SeqInIndex:  i + 1,
				Cardinality: cardinality,
			})
		}

		indexes.Set(indexName, meta)
	}

	return indexes, nil
}

const columnMetaSelectWithGeneration = "" +
	"SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_DEFAULT, " +
	"IS_NULLABLE = 'YES' as is_nullable, DATA_TYPE, CHARACTER_MAXIMUM_LENGTH, CHARACTER_OCTET_LENGTH, " +
	"NUMERIC_PRECISION, NUMERIC_SCALE, DATETIME_PRECISION, CHARACTER_SET_NAME, COLLATION_NAME, COLUMN_TYPE, " +
	"COLUMN_KEY, EXTRA, PRIVILEGES, COLUMN_COMMENT, GENERATION_EXPRESSION " +
	"FROM information_schema.columns " +
	"WHERE table_schema = ? AND table_name = ? " +
	"ORDER BY ORDINAL_POSITION"

func columnMetaSelectSQL(includeGenerationExpression bool) string {
	if includeGenerationExpression {
		return columnMetaSelectWithGeneration
	}
	return strings.Replace(columnMetaSelectWithGeneration, ", GENERATION_EXPRESSION", "", 1)
}

// informationSchemaHasGenerationExpression reports whether
// information_schema.COLUMNS.GENERATION_EXPRESSION exists.
// MySQL added it in 5.7.6 with generated columns. MariaDB added
// IS_GENERATED and GENERATION_EXPRESSION in 10.2.5.
func informationSchemaHasGenerationExpression(version *util.MySQLVersion) bool {
	if version == nil || !version.IsValid() {
		return false
	}
	if version.IsMariaDB() {
		return mysqlVersionAtLeast(version, 10, 2, 5)
	}
	return mysqlVersionAtLeast(version, 5, 7, 6)
}

func mysqlVersionAtLeast(version *util.MySQLVersion, major, minor, patch int) bool {
	if version.Major != major {
		return version.Major > major
	}
	if version.Minor != minor {
		return version.Minor > minor
	}
	return version.Patch >= patch
}

func missingGenerationExpressionColumn(err error) bool {
	if err == nil {
		return false
	}
	var driverErr *mysqldriver.MySQLError
	if errors.As(err, &driverErr) {
		return driverErr.Number == 1054 && strings.Contains(strings.ToUpper(driverErr.Message), "GENERATION_EXPRESSION")
	}
	text := strings.ToUpper(err.Error())
	return strings.Contains(text, "GENERATION_EXPRESSION") &&
		(strings.Contains(text, "1054") || strings.Contains(text, "UNKNOWN COLUMN"))
}
