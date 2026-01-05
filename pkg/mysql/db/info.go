package db

import (
	"strings"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

type SchemaMeta struct {
	Catalog   string
	Name      string
	Character string
	Collation string
	SQLPath   string
	Comment   string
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
	Columns            []*ColumnInfo
	ColIndexes         map[string][]*TableIndexInfo
	CompositeIndexCols map[string][]*TableIndexInfo
	Indexes            []*TableIndexInfo
}

func NewTableInfo(meta *TableMeta) *TableInfo {
	return &TableInfo{
		Meta:               meta,
		Columns:            make([]*ColumnInfo, 0),
		ColIndexes:         make(map[string][]*TableIndexInfo),
		CompositeIndexCols: make(map[string][]*TableIndexInfo),
		Indexes:            make([]*TableIndexInfo, 0),
	}
}

type ColumnInfo struct {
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

type TableIndexMeta struct {
	Name    string
	Columns []*IndexColMeta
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
	ColumnMap *collections.Map[string, *TableColumnMeta]
	Indexes   *collections.Map[string, *TableIndexMeta]
}

func (t *TableMeta) GetColumn(name string) *TableColumnMeta {
	return t.ColumnMap.Get(strings.ToLower(name))
}

func (t *TableMeta) GetIndex(name string) *TableIndexMeta {
	return t.Indexes.Get(strings.ToLower(name))
}

func (t *TableMeta) GetIndexByCol(colName string) []*TableIndexMeta {
	var result []*TableIndexMeta
	t.Indexes.Each(func(key string, value *TableIndexMeta) {
		if value.Columns[0].ColumnName == colName {
			result = append(result, value)
		}
	})
	return result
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

// IndexColumn represents a column in an index
type IndexColumn struct {
	Name     string
	Position int // Position in the index (1-based)
}

// IndexStats represents statistics about an index
type IndexStats struct {
	Name                string
	Columns             []*IndexColumn
	IsUnique            bool
	IsPrimary           bool
	Cardinality         int64   // Estimated number of unique values (full index)
	PrefixCardinalities []int64 // Cardinality for each prefix: (a), (a,b), (a,b,c), etc.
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
	Columns           []*ColumnStats
	columnsMap        *collections.Map[string, *ColumnStats]
	Indexes           []*IndexStats         // Index information
	Histograms        map[string]*Histogram // MySQL 8.0+ only
	PageSamples       []*PageSample         // Raw sampled data for composite index cardinality calculation
	OptimizerSwitches *OptimizerSwitches    // MySQL optimizer switch settings
}

func (ts *TableStats) GetColumnStats(colName string) *ColumnStats {
	return ts.columnsMap.Get(colName)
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
	Rows        []map[string]any
	PageNumber  int
	RecordCount int
}
