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

func (ti *TableInfo) GetTableColumns(schema, tableName string) []string {
	if ti.Meta == nil {
		return nil
	}
	if (schema != "" && !strings.EqualFold(schema, ti.Meta.Schema)) || (tableName != "" && !strings.EqualFold(tableName, ti.Meta.Name)) {
		return nil
	}
	cols := []string{}
	for _, col := range ti.Columns {
		cols = append(cols, strings.ToLower(col.Meta.Name))
	}
	return cols
}

func (ti *TableInfo) GetPrimaryKeyColumns(schema, tableName string) []string {
	if ti.Meta == nil {
		return nil
	}
	if (schema != "" && !strings.EqualFold(schema, ti.Meta.Schema)) || (tableName != "" && !strings.EqualFold(tableName, ti.Meta.Name)) {
		return nil
	}
	var pkCols []string
	for _, col := range ti.Meta.Columns {
		if col.PrimaryKey {
			pkCols = append(pkCols, strings.ToLower(col.Name))
		}
	}
	return pkCols
}

func (ti *TableInfo) GetTableNameL() string {
	return strings.ToLower(ti.Meta.Name)
}

func (ti *TableInfo) GetPageConfig() *PageConfig {
	if ti == nil || ti.PageConfig == nil {
		return nil
	}
	return ti.PageConfig
}

func TableIndexesInfo2VirtualIndexes(indexes []*TableIndexInfo) []*VirtualIndex {
	virtualIndexes := make([]*VirtualIndex, 0)
	for _, idx := range indexes {
		virtualIndexes = append(virtualIndexes, tableIndexInfo2VirtualIndex(idx))
	}
	return virtualIndexes
}

func tableIndexInfo2VirtualIndex(idx *TableIndexInfo) *VirtualIndex {
	colsL := make([]string, len(idx.Meta.Columns))
	colsO := make([]string, len(idx.Meta.Columns))
	for i, col := range idx.Meta.Columns {
		colsL[i] = col.ColumnNameL
		colsO[i] = col.ColumnName
	}
	columnSet := collections.NewSetFromSlice(colsL)

	return &VirtualIndex{
		TableO:     idx.Meta.Table,
		TableL:     strings.ToLower(idx.Meta.Table),
		Name:       idx.Meta.Name,
		ColumnsL:   colsL,
		ColumnsO:   colsO,
		columnSet:  columnSet,
		IsPrimary:  idx.Stats.IsPrimary,
		IsUnique:   idx.Stats.IsUnique,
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

	Columns   []*TableColumnMeta
	ColumnMap *collections.Map[string, *TableColumnMeta]
	Indexes   *collections.Map[string, *TableIndexMeta]
}

func (t *TableMeta) GetColumn(nameL string) *TableColumnMeta {
	return t.ColumnMap.Get((nameL))
}

func (t *TableMeta) GetIndex(name string) *TableIndexMeta {
	return t.Indexes.Get(strings.ToLower(name))
}

func (t *TableMeta) GetIndexByCol(colNameL string) []*TableIndexMeta {
	var result []*TableIndexMeta
	t.Indexes.Each(func(key string, value *TableIndexMeta) {
		if value.Columns[0].ColumnNameL == colNameL || value.Columns[0].ColumnName == colNameL {
			result = append(result, value)
		}
	})
	return result
}

type IndexColMeta struct {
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
	Name     string
	NameL    string
	Position int // Position in the index (1-based)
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
	Selectivity   float64 // Selectivity ratio (0-1, lower means more selective)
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
	Columns           []*ColumnStats
	columnsMap        *collections.Map[string, *ColumnStats]
	Indexes           []*IndexStats         // Index information
	Histograms        map[string]*Histogram // MySQL 8.0+ only
	PageSamples       []*PageSample         // Raw sampled data for composite index cardinality calculation
	OptimizerSwitches *OptimizerSwitches    // MySQL optimizer switch settings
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
