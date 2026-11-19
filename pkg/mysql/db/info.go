package db

import (
	"strings"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

type SchemaMeta struct {
	Catalog   string
	Name      string
	Character string
	Collation string
	SQLPath   string
}

type TableInfo struct {
	//Schema      string
	//TableName   *ast.TableName
	//ReferTable  *ast.TableName

	// Constraints []*ast.Constraint

	Meta       *TableMeta
	Stats      *TableStats
	PageConfig *PageConfig

	// Options   []*ast.TableOption
	// Partition *ast.PartitionOptions
	Columns            []*TableColumnInfo
	ColIndexes         map[string][]*TableIndexInfo
	FirstColIndexes    map[string][]*TableIndexInfo
	CompositeIndexCols map[string][]*TableIndexInfo
	Indexes            []*TableIndexInfo

	// CreateTableSQL is the server-returned SHOW CREATE TABLE definition.
	// Collection is best-effort so metadata analysis can continue when the
	// connected account cannot read the definition.
	CreateTableSQL   string
	CreateTableError string

	columnNames       []string
	columnNamesL      []string
	primaryKeyColumns []string
	autoIncrementCol  *TableColumnMeta
}

func (ti *TableInfo) GetIndexesByCol(colNameL string) []*TableIndexInfo {
	return ti.ColIndexes[colNameL]
}

func (ti *TableInfo) GetIndexesByFirstCol(colNameL string) []*TableIndexInfo {
	return ti.FirstColIndexes[colNameL]
}

func (ti *TableInfo) GetColumn(colNameL string) *TableColumnMeta {
	if ti.Meta == nil {
		return nil
	}
	return ti.Meta.GetColumn(colNameL)
}

func (ti *TableInfo) GetSchemaName() string {
	if ti == nil || ti.Meta == nil {
		return ""
	}
	return ti.Meta.Schema
}

func (ti *TableInfo) GetSchemaNameL() string {
	return strings.ToLower(ti.GetSchemaName())
}

func (ti *TableInfo) GetTableName() string {
	if ti == nil || ti.Meta == nil {
		return ""
	}
	return ti.Meta.Name
}

func (ti *TableInfo) HasStats() bool {
	return ti != nil && ti.Stats != nil
}

func (ti *TableInfo) GetBufferPoolSize() int64 {
	if ti == nil || ti.Stats == nil {
		return 0
	}
	return ti.Stats.GetBufferPoolSize()
}

func (ti *TableInfo) GetIndexStats() []*IndexStats {
	if ti == nil || ti.Stats == nil {
		return nil
	}
	return ti.Stats.GetIndexes()
}

func (ti *TableInfo) HasPageSamples() bool {
	return ti != nil && ti.Stats != nil && len(ti.Stats.PageSamples) > 0
}

func (ti *TableInfo) GetPageSampleCount() int {
	if ti == nil || ti.Stats == nil {
		return 0
	}
	return len(ti.Stats.PageSamples)
}

func (ti *TableInfo) GetIndexCount() int {
	if ti == nil {
		return 0
	}
	return len(ti.Indexes)
}

func (ti *TableInfo) GetVirtualIndexes() []*VirtualIndex {
	if ti == nil {
		return nil
	}
	return TableIndexesInfo2VirtualIndexes(ti.Indexes)
}

func (ti *TableInfo) BuildVirtualIndex(tableName string, columns []string, isUnique bool) (*VirtualIndex, error) {
	index, err := CreateVirtualIndex(tableName, columns, ti.GetStats(), isUnique)
	if err != nil || index == nil || index.Statistics == nil {
		return index, err
	}
	if isUnique && ti != nil && nonNullKey(ti.Meta, columns) {
		setUniqueIndexCardinality(index.Statistics, len(columns), ti.GetTableRows())
	}
	index.Statistics.KeyLength = ti.estimateSecondaryIndexKeyLength(columns)
	return index, nil
}

// estimateSecondaryIndexKeyLength approximates TABLE_SHARE::key_info[key].key_length.
// InnoDB secondary index records also carry the clustered primary-key columns,
// which are part of the index-only scan fanout used by MySQL's cost model.
func (ti *TableInfo) estimateSecondaryIndexKeyLength(columns []string) int64 {
	if ti == nil || ti.Meta == nil {
		return 0
	}
	seen := make(map[string]bool, len(columns))
	var length int64
	for _, name := range columns {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		length += estimateIndexColumnKeyLength(ti.Meta.GetColumn(name))
	}
	for _, column := range ti.Meta.Columns {
		if column == nil || !column.PrimaryKey || seen[column.NameL] {
			continue
		}
		seen[column.NameL] = true
		length += estimateIndexColumnKeyLength(column)
	}
	return length
}

func estimateIndexColumnKeyLength(column *TableColumnMeta) int64 {
	if column == nil {
		return 0
	}
	typeName := strings.ToLower(column.DataType)
	switch typeName {
	case "tinyint", "bool", "boolean", "year":
		return 1
	case "smallint":
		return 2
	case "mediumint", "date", "time":
		return 3
	case "int", "integer", "float", "timestamp":
		return 4
	case "bigint", "double", "real", "datetime":
		return 8
	case "decimal", "numeric":
		precision := column.NumericPrecision
		if precision <= 0 {
			return 8
		}
		// MySQL stores DECIMAL in groups of nine digits using four bytes.
		return (precision + 8) / 9 * 4
	case "char", "varchar", "binary", "varbinary":
		length := column.CharacterOctetLength
		if length <= 0 {
			length = column.CharacterMaximumLength
		}
		if typeName == "varchar" || typeName == "varbinary" {
			if length > 255 {
				length += 2
			} else {
				length++
			}
		}
		return length
	case "enum":
		return 2
	case "set":
		return 8
	default:
		return 8
	}
}

func (ti *TableInfo) GetColumnNames() []string {
	if ti == nil {
		return nil
	}
	ti.ensureDerivedCaches()
	return ti.columnNames
}

func (ti *TableInfo) GetColumnNamesL() []string {
	if ti == nil {
		return nil
	}
	ti.ensureDerivedCaches()
	return ti.columnNamesL
}

func (ti *TableInfo) GetAutoIncrementColumn() *TableColumnMeta {
	if ti == nil {
		return nil
	}
	ti.ensureDerivedCaches()
	return ti.autoIncrementCol
}

func (ti *TableInfo) GetIndexMetasByFirstCol(colNameL string) []*TableIndexMeta {
	if ti == nil || ti.Meta == nil {
		return nil
	}
	return ti.Meta.GetIndexByCol(colNameL)
}

func (ti *TableInfo) GetCompositeIndexMetasByCol(colNameL string) []*TableIndexMeta {
	if ti == nil || ti.Meta == nil || ti.Meta.Indexes == nil {
		return nil
	}
	var result []*TableIndexMeta
	ti.Meta.Indexes.Each(func(key string, value *TableIndexMeta) {
		if len(value.Columns) <= 1 {
			return
		}
		for _, col := range value.Columns {
			if strings.EqualFold(col.ColumnNameL, colNameL) || strings.EqualFold(col.ColumnName, colNameL) {
				result = append(result, value)
				return
			}
		}
	})
	return result
}

func (ti *TableInfo) HasIndexOnColumn(colNameL string) bool {
	if ti == nil || colNameL == "" {
		return false
	}
	if col := ti.GetColumn(colNameL); col != nil && col.PrimaryKey {
		return true
	}
	if len(ti.GetIndexesByCol(colNameL)) > 0 {
		return true
	}
	for key, indexes := range ti.ColIndexes {
		if strings.EqualFold(key, colNameL) && len(indexes) > 0 {
			return true
		}
	}
	return false
}

func (ti *TableInfo) GetTableColumns(schema, tableName string) []string {
	if ti.Meta == nil {
		return nil
	}
	if (schema != "" && !strings.EqualFold(schema, ti.Meta.Schema)) || (tableName != "" && !strings.EqualFold(tableName, ti.Meta.Name)) {
		return nil
	}
	ti.ensureDerivedCaches()
	return ti.columnNamesL
}

func (ti *TableInfo) GetPrimaryKeyColumns(schema, tableName string) []string {
	if ti.Meta == nil {
		return nil
	}
	if (schema != "" && !strings.EqualFold(schema, ti.Meta.Schema)) || (tableName != "" && !strings.EqualFold(tableName, ti.Meta.Name)) {
		return nil
	}
	ti.ensureDerivedCaches()
	return ti.primaryKeyColumns
}

func (ti *TableInfo) GetTableNameL() string {
	return strings.ToLower(strings.TrimSpace(ti.GetTableName()))
}

func (ti *TableInfo) GetPageConfig() *PageConfig {
	if ti == nil || ti.PageConfig == nil {
		return nil
	}
	return ti.PageConfig
}

func TableIndexesInfo2VirtualIndexes(indexes []*TableIndexInfo) []*VirtualIndex {
	virtualIndexes := make([]*VirtualIndex, 0, len(indexes))
	for _, idx := range indexes {
		if converted := tableIndexInfo2VirtualIndex(idx); converted != nil {
			virtualIndexes = append(virtualIndexes, converted)
		}
	}
	return virtualIndexes
}

// tableIndexInfo2VirtualIndex keeps an existing index usable when statistics
// were not collected. Uniqueness then comes from index metadata. The statistics
// pointer stays nil so callers cannot treat missing cardinality as zero.
func tableIndexInfo2VirtualIndex(idx *TableIndexInfo) *VirtualIndex {
	if idx == nil || idx.Meta == nil {
		return nil
	}
	colsL := make([]string, 0, len(idx.Meta.Columns))
	colsO := make([]string, 0, len(idx.Meta.Columns))
	isPrimary := strings.EqualFold(idx.Meta.Name, "PRIMARY")
	isUnique := isPrimary
	for _, col := range idx.Meta.Columns {
		if col == nil {
			continue
		}
		nameL := col.ColumnNameL
		if nameL == "" {
			nameL = strings.ToLower(col.ColumnName)
		}
		colsL = append(colsL, nameL)
		colsO = append(colsO, col.ColumnName)
		if col.IsPrimary {
			isPrimary = true
		}
		if col.IsUnique {
			isUnique = true
		}
	}
	if idx.Stats != nil {
		isPrimary = idx.Stats.IsPrimary
		isUnique = idx.Stats.IsUnique
	}
	return &VirtualIndex{
		TableO:     idx.Meta.Table,
		TableL:     strings.ToLower(idx.Meta.Table),
		Name:       idx.Meta.Name,
		ColumnsL:   colsL,
		ColumnsO:   colsO,
		columnSet:  collections.NewSetFromSlice(colsL),
		IsPrimary:  isPrimary,
		IsUnique:   isUnique,
		Statistics: idx.Stats,
		Exist:      true,
	}
}

// GetStats
func (ti *TableInfo) GetStats() *TableStats {
	if ti == nil || ti.Stats == nil {
		return nil
	}
	return ti.Stats
}

func (ti *TableInfo) GetHistogram() map[string]*Histogram {
	if ti == nil || ti.Stats == nil {
		return nil
	}
	return ti.Stats.Histograms
}

func (ti *TableInfo) GetColumnHistogram(column string) *Histogram {
	if ti == nil || ti.Stats == nil || ti.Stats.Histograms == nil {
		return nil
	}
	// Try exact match first
	if hist, ok := ti.Stats.Histograms[column]; ok {
		return hist
	}
	// Try case-insensitive match
	columnL := strings.ToLower(column)
	for key, hist := range ti.Stats.Histograms {
		if strings.ToLower(key) == columnL {
			return hist
		}
	}
	return nil
}

// GetTableRows
func (ti *TableInfo) GetTableRows() int64 {
	if ti == nil {
		return 0
	}
	if ti.Meta != nil && ti.Meta.Rows > 0 {
		return ti.Meta.Rows
	}
	if ti.Stats != nil && ti.Stats.TotalRows > 0 {
		return ti.Stats.TotalRows
	}
	return 0
}

// GetTotalPages
func (ti *TableInfo) GetTotalPages() int64 {
	if ti == nil {
		return 0
	}
	if ti.Stats != nil && ti.Stats.TotalPages > 0 {
		return ti.Stats.TotalPages
	}
	if ti.PageConfig != nil && ti.PageConfig.EstimatedPages > 0 {
		return ti.PageConfig.EstimatedPages
	}
	return 0
}

func (ti *TableInfo) GetAvgRowLength() int64 {
	if ti == nil {
		return 0
	}
	if ti.PageConfig != nil && ti.PageConfig.AvgRowLength > 0 {
		return ti.PageConfig.AvgRowLength
	}
	if ti.Meta != nil && ti.Meta.AvgRowLength > 0 {
		return ti.Meta.AvgRowLength
	}

	// Calculate from DataLength / Rows if available
	if ti.PageConfig != nil && ti.PageConfig.TotalRows > 0 && ti.PageConfig.DataLength > 0 {
		return ti.PageConfig.DataLength / ti.PageConfig.TotalRows
	}
	if ti.Meta != nil && ti.Meta.Rows > 0 && ti.Meta.DataLength > 0 {
		return ti.Meta.DataLength / ti.Meta.Rows
	}

	return 0
}

// GetColumnStats
func (ti *TableInfo) GetColumnStats(colNameL string) *ColumnStats {
	if ti == nil {
		return nil
	}
	if ti.Stats != nil && ti.Stats.columnsMap != nil {
		return ti.Stats.columnsMap.Get((colNameL))
	}
	return nil
}

// GetRowsPerPage
func (ti *TableInfo) GetRowsPerPage() float64 {
	rowsPerPage := float64(DefaultRowsPerPage)
	if ti == nil {
		return rowsPerPage
	}
	if ti.Stats != nil && ti.Stats.RowsPerPage > 0 {
		rowsPerPage = float64(ti.Stats.RowsPerPage)
	} else if ti.PageConfig != nil && ti.PageConfig.RowsPerPage > 0 {
		rowsPerPage = float64(ti.PageConfig.RowsPerPage)
	}

	if rowsPerPage <= 0 {
		rowsPerPage = float64(DefaultRowsPerPage)
	}

	return rowsPerPage
}

// GetDataLength returns the total data file size in bytes.
// This is used for cost estimation to calculate page counts and memory estimates.
func (ti *TableInfo) GetDataLength() int64 {
	if ti == nil {
		return 0
	}
	if ti.Meta != nil && ti.Meta.DataLength > 0 {
		return ti.Meta.DataLength
	}
	if ti.PageConfig != nil && ti.PageConfig.DataLength > 0 {
		return ti.PageConfig.DataLength
	}
	return ti.GetTotalPages() * ti.GetPageConfig().GetPageSize()
}

func NewTableInfo(meta *TableMeta) *TableInfo {
	return &TableInfo{
		Meta:               meta,
		Columns:            make([]*TableColumnInfo, 0),
		ColIndexes:         make(map[string][]*TableIndexInfo),
		FirstColIndexes:    make(map[string][]*TableIndexInfo),
		CompositeIndexCols: make(map[string][]*TableIndexInfo),
		Indexes:            make([]*TableIndexInfo, 0),
	}
}

func buildTableInfo(meta *TableMeta, stats *TableStats, pageConfig *PageConfig, columns []*TableColumnInfo, indexes []*TableIndexInfo) *TableInfo {
	ti := NewTableInfo(meta)
	ti.Stats = stats
	ti.PageConfig = pageConfig
	ti.Columns = append(ti.Columns, columns...)
	ti.Indexes = append(ti.Indexes, indexes...)
	ti.initDerivedCaches()

	for _, index := range ti.Indexes {
		if index == nil || index.Meta == nil {
			continue
		}
		ti.FirstColIndexes[index.GetFirstColumnL()] = append(ti.FirstColIndexes[index.GetFirstColumnL()], index)
		for _, col := range index.Meta.Columns {
			ti.ColIndexes[col.ColumnNameL] = append(ti.ColIndexes[col.ColumnNameL], index)
			if len(index.Meta.Columns) > 1 {
				ti.CompositeIndexCols[col.ColumnNameL] = append(ti.CompositeIndexCols[col.ColumnNameL], index)
			}
		}
	}
	return ti
}

func (ti *TableInfo) initDerivedCaches() {
	if ti == nil {
		return
	}

	ti.columnNames = make([]string, 0, len(ti.Columns))
	ti.columnNamesL = make([]string, 0, len(ti.Columns))
	ti.primaryKeyColumns = make([]string, 0)
	ti.autoIncrementCol = nil

	for _, col := range ti.Columns {
		if col == nil || col.Meta == nil {
			continue
		}
		ti.columnNames = append(ti.columnNames, col.Meta.Name)
		ti.columnNamesL = append(ti.columnNamesL, col.Meta.NameL)
		if col.Meta.PrimaryKey {
			ti.primaryKeyColumns = append(ti.primaryKeyColumns, col.Meta.NameL)
		}
		if ti.autoIncrementCol == nil && col.Meta.AutoIncrement {
			ti.autoIncrementCol = col.Meta
		}
	}
}

func (ti *TableInfo) ensureDerivedCaches() {
	if ti == nil {
		return
	}
	if ti.columnNames != nil || ti.columnNamesL != nil || ti.primaryKeyColumns != nil || len(ti.Columns) == 0 {
		return
	}
	ti.initDerivedCaches()
}

type TableColumnInfo struct {
	// Name *ast.ColumnName
	// Tp   *types.FieldType

	// PrimaryKey    bool
	// NotNull       bool
	// AutoIncrement bool
	// UniqueKey     bool

	// full text
	// Comment string
	// Collate string

	// ColumnOptionDefaultValue
	// ColumnOptionOnUpdate, ColumnOptionFulltext, ColumnOptionGenerated, ColumnOptionReference, ColumnOptionCheck, ColumnOptionAutoRandom
	// Options []*ast.ColumnOption
	//Refer         *ast.ReferenceDef

	Meta  *TableColumnMeta
	Stats *ColumnStats
}

type TableIndexInfo struct {
	//TableInfo *TableInfo
	// Cons              *ast.Constraint
	Meta  *TableIndexMeta
	Stats *IndexStats
}

func (ti *TableIndexInfo) GetFirstColumnL() string {
	if ti == nil || len(ti.Meta.Columns) == 0 {
		return ""
	}
	return ti.Meta.Columns[0].ColumnNameL
}

func (ti *TableIndexInfo) GetColumnsL() []string {
	if ti == nil || len(ti.Meta.Columns) == 0 {
		return nil
	}
	columns := make([]string, len(ti.Meta.Columns))
	for i, col := range ti.Meta.Columns {
		columns[i] = col.ColumnNameL
	}
	return columns
}

type TableIndexMeta struct {
	Table   string
	Name    string
	Columns []*IndexColMeta
}

type TableMeta struct {
	Catalog       string
	Schema        string
	Name          string
	Type          string
	Engine        string
	Version       int64
	RowFormat     string
	Rows          int64
	AvgRowLength  int64
	DataLength    int64
	MaxDataLength int64
	IndexLength   int64
	DataFree      int64
	AutoIncrement int64
	CreateTime    time.Time
	UpdateTime    time.Time
	CheckTime     time.Time
	Collation     string
	Checksum      int64
	CreateOptions string
	Comment       string
	//MaxIndexLength int64
	//Temporary string

	Columns    []*TableColumnMeta
	ColumnMap  *collections.Map[string, *TableColumnMeta]
	Indexes    *collections.Map[string, *TableIndexMeta]
	Partitions []*PartitionMeta
}

// PartitionMeta contains the optimizer-relevant subset of
// information_schema.PARTITIONS. Rows and byte sizes are estimates reported by
// MySQL and are therefore used only to scope an existing table estimate.
type PartitionMeta struct {
	Name                   string
	Method                 string
	Expression             string
	Description            string
	OrdinalPosition        int
	SubpartitionName       string
	SubpartitionMethod     string
	SubpartitionExpression string
	SubpartitionOrdinal    int
	Rows                   int64
	DataLength             int64
	IndexLength            int64
}

func (t *TableMeta) GetColumn(nameL string) *TableColumnMeta {
	if t == nil {
		return nil
	}
	if t.ColumnMap == nil {
		for _, col := range t.Columns {
			if col != nil && (col.NameL == nameL || strings.EqualFold(col.Name, nameL)) {
				return col
			}
		}
		return nil
	}
	return t.ColumnMap.Get((nameL))
}

func (t *TableMeta) GetIndex(name string) *TableIndexMeta {
	return t.Indexes.Get(strings.ToLower(name))
}

func (t *TableMeta) GetIndexByCol(colNameL string) []*TableIndexMeta {
	var result []*TableIndexMeta
	t.Indexes.Each(func(key string, value *TableIndexMeta) {
		// A metadata row can describe an index without columns (for example a
		// partially loaded catalog). Skip it rather than indexing Columns[0].
		if value == nil || len(value.Columns) == 0 {
			return
		}
		if value.Columns[0].ColumnNameL == colNameL || value.Columns[0].ColumnName == colNameL {
			result = append(result, value)
		}
	})
	return result
}

type IndexColMeta struct {
	fullWidth   bool // Observed SUB_PART IS NULL in the live catalog.
	IndexName   string
	ColumnName  string
	ColumnNameL string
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
	NameL                  string
	OrdinalPosition        uint64
	ColumnDefault          string
	IsNullable             bool
	DataType               string // varchar
	CharacterMaximumLength int64
	CharacterOctetLength   int64
	NumericPrecision       int64
	NumericScale           int64
	DatetimePrecision      int64
	CharacterSetName       string
	CollationName          string
	ColumnType             string // varchar(50)
	ColumnKey              string
	Extra                  string
	Privileges             string
	ColumnComment          string
	IsGenerated            string
	GenerationExpression   string

	PrimaryKey    bool
	UniqueKey     bool
	AutoIncrement bool
	DataTypeClass ColumnDataTypeClass
}

type ColumnDataTypeClass int

const (
	ColumnDataTypeInt    ColumnDataTypeClass = iota
	ColumnDataTypeFloat  ColumnDataTypeClass = iota
	ColumnDataTypeString ColumnDataTypeClass = iota
	ColumnDataTypeOther  ColumnDataTypeClass = iota
)

func (col *TableColumnMeta) GetType() ColumnDataTypeClass {
	return col.DataTypeClass
}

func (col *TableColumnMeta) GetDataType() string {
	return col.DataType
}

func (col *TableColumnMeta) GetCharset() string {
	return col.CharacterSetName
}

// ColumnStats represents statistical information about a column
type ColumnStats struct {
	Name          string
	DataType      string
	NullCount     int
	DistinctCount int64 // Estimated using MySQL's algorithm
	MinValue      any
	MaxValue      any
	AvgLength     float64
}

func (cs *ColumnStats) GetDistinctCount() int64 {
	if cs == nil {
		return 1
	}
	return cs.DistinctCount
}

// IndexColumn represents a column in an index
type IndexColumn struct {
	fullWidth bool // The key part covers the entire column value.
	Name      string
	NameL     string
	Position  int // Position in the index (1-based)
}

// IndexStats represents statistics about an index
type IndexStats struct {
	Name string
	//tableStats          *TableStats
	Columns             []*IndexColumn
	columnStats         []*ColumnStats
	IsUnique            bool
	IsPrimary           bool
	Cardinality         int64   // Estimated number of unique values (full index)
	PrefixCardinalities []int64 // Cardinality for each prefix: (a), (a,b), (a,b,c), etc.

	AvgRowsPerKey float64 // Average number of rows per distinct key value
	IndexPages    int64   // Estimated number of index pages
	LeafPages     int64   // Estimated number of leaf pages
	TreeHeight    int     // Estimated B-tree height
	KeyLength     int64   // Maximum encoded key length used by index-only read cost
	Selectivity   float64 // Selectivity ratio (0-1, lower means more selective)
	// ClusterFactor describes how scattered table rows are when the index is
	// traversed in key order. 0 means clustered/sequential and 1 means random.
	// The value is sampled from page data when available and is used to price
	// secondary-index row lookups and MRR locality.
	ClusterFactor      float64
	ClusterFactorValid bool
}

func (is *IndexStats) GetTreeHeight() int {
	if is == nil {
		return 1
	}
	return is.TreeHeight
}

// OptimizerSwitches represents MySQL optimizer switch settings
// These affect how the optimizer estimates selectivity and cost
type OptimizerSwitches struct {
	// UseIndexExtensions records that the captured session enabled index extensions.
	// Older snapshots omit this field and provide no evidence of support.
	UseIndexExtensions bool `json:"UseIndexExtensions,omitempty"`

	// ConditionFanoutFilter controls whether condition filtering is used in join optimization
	// When OFF, condition filtering returns COND_FILTER_ALLPASS (1.0) for all conditions
	// Default: ON in MySQL 5.7+ and MySQL 8.0+
	ConditionFanoutFilter bool

	// Other optimizer switches that may affect cost estimation
	IndexMerge              bool
	IndexMergeUnion         bool
	IndexMergeSort          bool
	IndexMergeIntersection  bool
	EngineConditionPushdown bool
	IndexConditionPushdown  bool
	MRR                     bool
	MRRCostBased            bool
	BatchedKeyAccess        bool
	BlockNestedLoop         bool
	UseInvisibleIndexes     bool
	SkipScan                bool
	HashJoin                bool
	Subquery                bool
	DerivedMerge            bool
	PreferOrderingIndex     bool
}

// UsesIndexExtensions reports whether the captured session enables implicit
// InnoDB index key extensions. An unknown setting does not prove eligibility.
func (s *OptimizerSwitches) UsesIndexExtensions() bool {
	return s != nil && s.UseIndexExtensions
}

// TableStats represents comprehensive statistics for a table
type TableStats struct {
	Database          string
	Table             string
	TotalRows         int64
	TotalPages        int64
	RowsPerPage       int64 // Dynamic rows per page based on actual row size
	SampledPages      int
	SamplingMethod    string
	MySQLVersion      util.MySQLVersion
	BufferPoolSize    int64 // InnoDB buffer pool size from innodb_buffer_pool_size
	JoinBufferSize    int64 // join_buffer_size used by BKA batching
	ReadRndBufferSize int64 // read_rnd_buffer_size used as the MRR row-id buffer budget
	// EqRangeIndexDiveLimit is the server eq_range_index_dive_limit captured
	// with these statistics. Zero means it was not captured; IndexDiveLimit
	// then uses 10 for MySQL 5.6 statistics and 200 otherwise.
	EqRangeIndexDiveLimit int
	Columns               []*ColumnStats
	columnsMap            *collections.Map[string, *ColumnStats]
	Indexes               []*IndexStats         // Index information
	Histograms            map[string]*Histogram // MySQL 8.0+ only
	PageSamples           []*PageSample         // Raw sampled data for composite index cardinality calculation; treat as read-only when sourced from cache
	OptimizerSwitches     *OptimizerSwitches    // MySQL optimizer switch settings
}

func (ts *TableStats) GetPageSamples() []*PageSample {
	if ts == nil {
		return nil
	}
	return ts.PageSamples
}

func (ts *TableStats) GetIndexes() []*IndexStats {
	if ts == nil {
		return nil
	}
	return ts.Indexes
}

func (ts *TableStats) GetRowsPerPage() float64 {
	if ts == nil {
		return 0.0
	}
	if ts.RowsPerPage > 0 {
		return float64(ts.RowsPerPage)
	}
	return float64(100.0)
}

// GetBufferPoolSize returns the InnoDB buffer pool size.
// Returns 0 if not set (caller should use default constant).
func (ts *TableStats) GetBufferPoolSize() int64 {
	if ts == nil {
		return 0
	}
	return ts.BufferPoolSize
}

func (ts *TableStats) GetColumnStats(colName string) *ColumnStats {
	if ts == nil || ts.columnsMap == nil {
		return nil
	}
	return ts.columnsMap.Get(strings.ToLower(colName))
}

// InitColumnsMap initializes the internal columnsMap from the Columns slice.
// This is useful when TableStats is created externally and needs the columnsMap
// to be populated for GetColumnStats to work correctly.
func (ts *TableStats) InitColumnsMap() {
	if ts == nil {
		return
	}
	ts.columnsMap = collections.NewMap[string, *ColumnStats]()
	for _, col := range ts.Columns {
		if col != nil {
			ts.columnsMap.Set(strings.ToLower(col.Name), col)
		}
	}
}

// PageConfig holds InnoDB page configuration and calculated metrics
type PageConfig struct {
	// MySQL configuration
	PageSize   int64   // InnoDB page size in bytes (4KB, 8KB, 16KB, 32KB, 64KB)
	FillFactor float64 // Percentage of page used (default ~93.75% = 15/16)

	// Table-specific metrics
	AvgRowLength int64 // Average row size in bytes from INFORMATION_SCHEMA
	DataLength   int64 // Total data size in bytes
	TotalRows    int64 // Total number of rows

	// Calculated values
	UsableSpace    int64 // Usable space per page after overhead
	RowsPerPage    int64 // Calculated rows that fit per page
	EstimatedPages int64 // Total pages needed for the table
}

func (pc *PageConfig) GetPageSize() int64 {
	if pc == nil || pc.PageSize == 0 {
		return DefaultPageSize
	}
	return pc.PageSize
}

// GetRowsPerPage returns the calculated rows per page for a table
func (pc *PageConfig) GetRowsPerPage() int64 {
	return pc.RowsPerPage
}

// GetEstimatedPages returns the calculated total pages for a table
func (pc *PageConfig) GetEstimatedPages() int64 {
	return pc.EstimatedPages
}

// Histogram represents a column histogram (MySQL 8.0+)
type Histogram struct {
	ColumnName    string
	Buckets       []HistogramBucket
	SamplingRate  float64
	HistogramType string // "singleton" or "equi-height"
	DataType      string // "numeric", "string", "datetime", "binary"
	CharsetName   string // e.g., "utf8mb4"
	CollationName string // e.g., "utf8mb4_general_ci"
}

// HistogramBucket represents a single bucket in the histogram
type HistogramBucket struct {
	BucketNumber  int
	LowerBound    interface{}
	UpperBound    interface{}
	Frequency     float64 // Cumulative frequency (0.0 to 1.0)
	DistinctCount int
}

// PageSample represents a sampled page of data
type PageSample struct {
	Rows        []map[string]any // @TODO 列存
	PageNumber  int
	RecordCount int
	ApproxBytes int64
}

type ColumnInfo struct {
	Schema parser.CIStr
	Table  parser.CIStr
	Column parser.CIStr
}
