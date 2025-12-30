package info

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"gorm.io/gorm"
)

type SchemaMeta struct {
	Catalog   string
	Name      string
	Character string
	Collation string
	SQLPath   string
	Comment   string
}

type TableMeta struct {
	Catalog        string
	Schema         string
	Name           string
	Type           string
	Engine         string
	Version        int64
	RowFormat      string
	Rows           int64
	AvgRowLength   int64
	DataLength     int64
	MaxDataLength  int64
	IndexLength    int64
	DataFree       int64
	AutoIncrement  int64
	CreateTime     time.Time
	UpdateTime     time.Time
	CheckTime      time.Time
	Collation      string
	Checksum       int64
	CreateOptions  string
	Comment        string
	MaxIndexLength int64
	Temporary      string

	Columns   []*TableColumnMeta
	columnMap map[string]*TableColumnMeta
}

func (t *TableMeta) GetColumn(name string) *TableColumnMeta {
	return t.columnMap[strings.ToLower(name)]
}

type IndexColMeta struct {
	IndexName   string
	ColumnName  string
	IsUnique    bool
	IsPrimary   bool
	SeqInIndex  int
	Cardinality int64
}

type TableColumnMeta struct {
	TableCatalog           string
	TableSchema            string
	TableName              string
	Name                   string
	OrdinalPosition        uint64
	ColumnDefault          string
	IsNullable             bool
	DataType               string
	CharacterMaximumLength int64
	CharacterOctetLength   int64
	NumericPrecision       int64
	NumericScale           int64
	DatetimePrecision      int64
	CharacterSetName       string
	CollationName          string
	ColumnType             string
	ColumnKey              string
	Extra                  string
	Privileges             string
	ColumnComment          string
	IsGenerated            string
	GenerationExpression   string

	PrimaryKey    bool
	UniqueKey     bool
	AutoIncrement bool
	dataType      ColumnDataType
}

type ColumnDataType int

const (
	ColumnDataTypeInt    ColumnDataType = iota
	ColumnDataTypeFloat  ColumnDataType = iota
	ColumnDataTypeString ColumnDataType = iota
	ColumnDataTypeOther  ColumnDataType = iota
)

func (col *TableColumnMeta) GetType() ColumnDataType {
	return col.dataType
}

func GetTableColumnMeta(ctx context.Context, db *gorm.DB, schema, table string) ([]*TableColumnMeta, error) {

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
		IsGenerated            string         `db:"IS_GENERATED"`
		GenerationExpression   sql.NullString `db:"GENERATION_EXPRESSION"`
	}

	dbCols := []*tableColumnMeta{}
	query := `SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, ORDINAL_POSITION, COLUMN_DEFAULT, IS_NULLABLE = 'YES' as is_nullable, DATA_TYPE, CHARACTER_MAXIMUM_LENGTH, CHARACTER_OCTET_LENGTH, NUMERIC_PRECISION, NUMERIC_SCALE, DATETIME_PRECISION, CHARACTER_SET_NAME, COLLATION_NAME, COLUMN_TYPE, COLUMN_KEY, EXTRA, PRIVILEGES, COLUMN_COMMENT, IS_GENERATED, GENERATION_EXPRESSION 
				FROM information_schema.columns 
				WHERE table_schema = ? AND table_name = ? 
				ORDER BY ORDINAL_POSITION`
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
			IsGenerated:            dbCol.IsGenerated,
			GenerationExpression:   dbCol.GenerationExpression.String,
		}
		tp := getColumnDataType(dbCol.ColumnType)
		switch tp {
		case "tinyint", "smallint", "mediumint", "int", "bigint":
			col.dataType = ColumnDataTypeInt
		case "float", "double", "decimal", "numeric":
			col.dataType = ColumnDataTypeFloat
		case "char", "varchar", "text", "tinytext", "mediumtext", "longtext":
			col.dataType = ColumnDataTypeString
		default:
			col.dataType = ColumnDataTypeOther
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
		MaxIndexLength sql.NullInt64  `db:"MAX_INDEX_LENGTH"`
		Temporary      sql.NullString `db:"TEMPORARY"`
	}

	metadata := &tableMeta{}
	query := "SELECT TABLE_CATALOG, TABLE_SCHEMA, TABLE_NAME, TABLE_TYPE, ENGINE, VERSION, ROW_FORMAT, TABLE_ROWS, AVG_ROW_LENGTH, DATA_LENGTH, MAX_DATA_LENGTH, INDEX_LENGTH, DATA_FREE, AUTO_INCREMENT, CREATE_TIME, UPDATE_TIME, CHECK_TIME, TABLE_COLLATION, CHECKSUM, CREATE_OPTIONS, TABLE_COMMENT, MAX_INDEX_LENGTH, TEMPORARY FROM information_schema.tables WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?"
	err := db.WithContext(ctx).Raw(query, schema, table).Scan(&metadata).Error
	if err != nil {
		return nil, err
	}

	meta := &TableMeta{
		Catalog:        metadata.TableCatalog,
		Schema:         metadata.TableSchema,
		Name:           metadata.TableName,
		Type:           metadata.TableType,
		Engine:         metadata.Engine.String,
		Version:        metadata.Version.Int64,
		RowFormat:      metadata.TableRowFormat.String,
		Rows:           metadata.TableRows.Int64,
		AvgRowLength:   metadata.AvgRowLength.Int64,
		DataLength:     metadata.DataLength.Int64,
		MaxDataLength:  metadata.MaxDataLength.Int64,
		IndexLength:    metadata.IndexLength.Int64,
		DataFree:       metadata.DataFree.Int64,
		AutoIncrement:  metadata.AutoIncrement.Int64,
		CreateTime:     metadata.CreateTime.Time,
		UpdateTime:     metadata.UpdateTime.Time,
		CheckTime:      metadata.CheckTime.Time,
		Collation:      metadata.TableCollation.String,
		Checksum:       metadata.Checksum.Int64,
		CreateOptions:  metadata.CreateOptions.String,
		Comment:        metadata.TableComment,
		MaxIndexLength: metadata.MaxIndexLength.Int64,
		Temporary:      metadata.Temporary.String,
		columnMap:      make(map[string]*TableColumnMeta),
	}

	meta.Columns, err = GetTableColumnMeta(ctx, db, schema, table)
	if err != nil {
		return nil, err
	}
	for _, col := range meta.Columns {
		meta.columnMap[col.Name] = col
	}

	return meta, nil
}

func GetSchemaMeta(ctx context.Context, db *gorm.DB, schema string) (*SchemaMeta, error) {
	type schemaMeta struct {
		Catalog   string
		Name      string
		Character string
		Collation string
		SQLPath   sql.NullString
		Comment   string
	}

	metadata := &schemaMeta{}
	query := "SELECT CATALOG_NAME, SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME, SQL_PATH, SCHEMA_COMMENT FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?"
	if err := db.WithContext(ctx).Raw(query, schema).Scan(&metadata).Error; err != nil {
		return nil, err
	}
	return &SchemaMeta{
		Catalog:   metadata.Catalog,
		Name:      metadata.Name,
		Character: metadata.Character,
		Collation: metadata.Collation,
		SQLPath:   metadata.SQLPath.String,
		Comment:   metadata.Comment,
	}, nil
}

func GetIndexMeta(ctx context.Context, db *gorm.DB, database, table string) (*collections.Map[string, *TableIndexMeta], error) {
	var indexList []*IndexColMeta

	query := `
		SELECT
			INDEX_NAME,
			COLUMN_NAME,
			NON_UNIQUE = 0 as is_unique,
			INDEX_NAME = 'PRIMARY' as is_primary,
			SEQ_IN_INDEX,
			CARDINALITY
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
	for _, idx := range indexList {
		if meta, ok := indexes.Get(idx.IndexName); ok {
			meta.Columns = append(meta.Columns, idx)
		} else {
			indexes.Set(idx.IndexName, &TableIndexMeta{Name: idx.IndexName, Columns: []*IndexColMeta{idx}})
		}
	}

	return indexes, nil
}
