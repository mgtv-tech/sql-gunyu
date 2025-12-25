package stats

import (
	"fmt"

	"gorm.io/gorm"
)

// ColumnInfo represents metadata about a table column
type ColumnInfo struct {
	Name        string
	DataType    string
	preDataType string
	IsNullable  bool
	ColumnKey   string // PRI, UNI, MUL, or empty
	Position    int
}

func (c *ColumnInfo) IsString() bool {
	if tp, ok := columnTypeMap[c.preDataType]; ok {
		return tp == "str"
	}
	return false
}

func (c *ColumnInfo) IsInt() bool {
	if tp, ok := columnTypeMap[c.preDataType]; ok {
		return tp == "int"
	}
	return false
}

func (c *ColumnInfo) IsFloat() bool {
	if tp, ok := columnTypeMap[c.preDataType]; ok {
		return tp == "float"
	}
	return false
}

// IndexColInfo represents metadata about a table index
type IndexColInfo struct {
	Name        string
	ColumnName  string
	IsUnique    bool
	IsPrimary   bool
	SeqInIndex  int
	Cardinality int64
}

// TableMetadata holds comprehensive information about a table
type TableMetadata struct {
	Database   string
	Table      string
	Columns    []ColumnInfo
	Indexes    map[string][]IndexColInfo // key: index name, value: columns in index
	PrimaryKey []string
	RowCount   int64
	PageConfig *PageConfig // Dynamic page size configuration
}

// getTableMetadata retrieves comprehensive metadata about a table
func getTableMetadata(db *gorm.DB, database, table string) (*TableMetadata, error) {
	metadata := &TableMetadata{
		Database: database,
		Table:    table,
		Indexes:  make(map[string][]IndexColInfo),
	}

	// Get column information
	columns, err := getColumns(db, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get columns: %w", err)
	}
	metadata.Columns = columns

	// Get index information
	indexes, err := getIndexes(db, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get indexes: %w", err)
	}
	metadata.Indexes = indexes

	// Extract primary key
	for _, indexCols := range indexes {
		if len(indexCols) > 0 && indexCols[0].IsPrimary {
			metadata.PrimaryKey = make([]string, len(indexCols))
			for i, col := range indexCols {
				metadata.PrimaryKey[i] = col.ColumnName
			}
			break
		}
	}

	// Get approximate row count
	rowCount, err := getRowCount(db, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get row count: %w", err)
	}
	metadata.RowCount = rowCount

	// Get dynamic page configuration
	pageConfig, err := GetPageConfig(db, database, table, metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to get page config: %w", err)
	}
	metadata.PageConfig = pageConfig

	return metadata, nil
}

// getColumns retrieves column information from INFORMATION_SCHEMA
func getColumns(db *gorm.DB, database, table string) ([]ColumnInfo, error) {
	var columns []ColumnInfo

	query := `
		SELECT
			COLUMN_NAME as name,
			COLUMN_TYPE as data_type,
			IS_NULLABLE = 'YES' as is_nullable,
			COLUMN_KEY as column_key,
			ORDINAL_POSITION as position
		FROM INFORMATION_SCHEMA.COLUMNS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY ORDINAL_POSITION
	`

	err := db.Raw(query, database, table).Scan(&columns).Error
	if err != nil {
		return nil, err
	}

	for i := 0; i < len(columns); i++ {
		columns[i].preDataType = getColumnDataType(columns[i].DataType)
	}

	return columns, nil
}

// getIndexes retrieves index information from INFORMATION_SCHEMA
func getIndexes(db *gorm.DB, database, table string) (map[string][]IndexColInfo, error) {
	var indexList []IndexColInfo

	query := `
		SELECT
			INDEX_NAME as name,
			COLUMN_NAME as column_name,
			NON_UNIQUE = 0 as is_unique,
			INDEX_NAME = 'PRIMARY' as is_primary,
			SEQ_IN_INDEX as seq_in_index,
			CARDINALITY as cardinality
		FROM INFORMATION_SCHEMA.STATISTICS
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
		ORDER BY INDEX_NAME, SEQ_IN_INDEX
	`

	err := db.Raw(query, database, table).Scan(&indexList).Error
	if err != nil {
		return nil, err
	}

	// Group indexes by name
	indexes := make(map[string][]IndexColInfo)
	for _, idx := range indexList {
		indexes[idx.Name] = append(indexes[idx.Name], idx)
	}

	return indexes, nil
}

// getRowCount retrieves approximate row count from table statistics
func getRowCount(db *gorm.DB, database, table string) (int64, error) {
	var count int64

	query := `
		SELECT TABLE_ROWS
		FROM INFORMATION_SCHEMA.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_NAME = ?
	`

	err := db.Raw(query, database, table).Scan(&count).Error
	if err != nil {
		return 0, err
	}

	// If TABLE_ROWS is 0 or unavailable, query COUNT(*) - but this can be slow
	if count == 0 {
		err = db.Table(fmt.Sprintf("`%s`.`%s`", database, table)).Count(&count).Error
		if err != nil {
			return 0, err
		}
	}

	return count, nil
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

var (
	columnTypeMap = map[string]string{
		"tinyint":    "int",
		"smallint":   "int",
		"mediumint":  "int",
		"int":        "int",
		"bigint":     "int",
		"float":      "float",
		"double":     "float",
		"decimal":    "float",
		"numeric":    "float",
		"char":       "str",
		"varchar":    "str",
		"text":       "str",
		"tinytext":   "str",
		"mediumtext": "str",
		"longtext":   "str",
	}
)
