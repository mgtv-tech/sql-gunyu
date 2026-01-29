package mysql

import (
	"log/slog"
	"strings"
	"time"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/model"
	"github.com/pingcap/tidb/pkg/parser/types"
)

const MaxTableCommentLength = 2048

// mysqlTableType represents the type of table
type mysqlTableType int

const (
	mysqlTableTypeNormal mysqlTableType = iota
	mysqlTableTypeTemporary
	mysqlTableTypeView
)

// mysqlEngineType represents storage engine type
type mysqlEngineType int

const (
	mysqlEngineTypeInnoDB mysqlEngineType = iota
	mysqlEngineTypeMyISAM
	mysqlEngineTypeMemory
	mysqlEngineTypeCSV
	mysqlEngineTypeArchive
	mysqlEngineTypeBlackhole
	mysqlEngineTypePerformanceSchema
)

func (ti *tableInfo) GetColumnByName(name string) *columnInfo {
	if len(ti.Columns) == 0 {
		return nil
	}
	return ti.Columns[name]
}

// tableInfo represents a table definition
type tableInfo struct {
	ctx         *sqlContext
	Schema      string
	Type        mysqlTableType
	Table       *ast.TableName
	ReferTable  *ast.TableName
	Columns     map[string]*columnInfo
	Constraints []*ast.Constraint

	// table options
	Engine         mysqlEngineType
	Charset        string
	Collate        string
	AutoIncrement  uint64
	Comment        string
	Compression    tableCompressionType
	MaxRows        uint64
	MinRows        uint64
	tableRowFormat tableRowFormat
	TablespaceName string
	DataDirectory  string
	IndexDirectory string
	Storage        mysqlStorageType
	// TableOptionAvgRowLength, TableOptionCheckSum, TableOptionConnection
	// TableOptionPassword, TableOptionKeyBlockSize, TableOptionDelayKeyWrite, TableOptionStatsPersistent
	// TableOptionStatsAutoRecalc, TableOptionPackKeys, TableOptionStatsSamplePages
	// TableOptionSecondaryEngine, TableOptionSecondaryEngineNull, TableOptionInsertMethod, TableOptionTableCheckSum
	// TableOptionUnion, TableOptionEncryption
	// tidb : TableOptionShardRowID, TableOptionAutoRandomBase, TableOptionPreSplitRegion, TableOptionNodegroup, TableOptionTTL, TableOptionTTLEnable, TableOptionTTLJobInterval, TableOptionPlacementPolicy, TableOptionStatsBuckets, TableOptionStatsTopN, TableOptionStatsColsChoice , TableOptionStatsColList , TableOptionStatsSampleRate
	//Options []*ast.TableOption

	Partition *ast.PartitionOptions

	ColIndexes         map[string][]*tableIndexInfo
	CompositeIndexCols map[string][]*tableIndexInfo

	Indexes []*tableIndexInfo

	// stats
	Stats tableInfoStats
}

func (ti *tableInfo) GetPrimaryKey() *tableIndexInfo {
	return ti.GetIndexByTp(ast.ConstraintPrimaryKey)
}

func (ti *tableInfo) GetIndexByTp(tp ast.ConstraintType) *tableIndexInfo {
	for _, index := range ti.Indexes {
		if index.cons.Tp == tp {
			return index
		}
	}
	return nil
}

func (ti *tableInfo) updateIndexStats() error {
	return ti.ctx.updateTableIndexStats(ti.Schema, ti.Table.Name.O, ti)
}

func (ti *tableInfo) GetIndexStats(indexName string) *tableIndexStats {
	for _, index := range ti.Indexes {
		if index.cons.Name == indexName {
			return index.GetStats()
		}
	}
	return nil
}

func (ti *tableInfo) SetIndexStats(stats *tableIndexStats) {
	for _, index := range ti.Indexes {
		if index.cons.Name == stats.Name {
			index.Stats = *stats
			return
		}
	}
}

func (ti *tableInfo) SetStats(stats *tableInfoStats) {
	if stats == nil {
		return
	}
	ti.Stats = *stats
	ti.Stats.UpdatedTime = time.Now()
}

func (ti *tableInfo) GetStats() *tableInfoStats {
	if ti.Stats.Expired() {
		stat, err := ti.ctx.queryTableStats(ti.Schema, ti.Table.Name.O)
		if err != nil {
			slog.Error("queryTableStats", "schema", ti.Schema, "table", ti.Table.Name.O, "error", err)
			stat = &tableInfoStats{
				prefixJoinColCardinalities: make(map[string]int64),
			}
		}
		if stat != nil {
			ti.SetStats(stat)
		}
		return stat
	}
	return &ti.Stats
}

type tableInfoStats struct {
	TableRows                  int64
	AvgRowLen                  int64
	DataLen                    int64
	MaxDataLen                 int64
	UpdatedTime                time.Time
	prefixJoinColCardinalities map[string]int64
}

func (tis *tableInfoStats) GetJoinColsCardinality(joinCols string) int64 {
	if tis == nil {
		return 0
	}
	return tis.prefixJoinColCardinalities[joinCols]
}

func (tis *tableInfoStats) GetTableRows() int64 {
	if tis == nil {
		return 0
	}
	return tis.TableRows
}

func (tis *tableInfoStats) Expired() bool {
	return time.Since(tis.UpdatedTime) > 10*time.Minute
}

func (ti *tableInfo) GetIndexCol(colName string) []*tableIndexInfo {
	return ti.ColIndexes[colName]
}

func (ti *tableInfo) GetIndexByName(indexName string) *tableIndexInfo {
	for _, index := range ti.Indexes {
		if index.cons.Name == indexName {
			return index
		}
	}
	return nil
}

func (ti *tableInfo) IndexCount() int {
	return len(ti.Indexes)
}

func (ti *tableInfo) GetCompositeIndexCol(colName string) []*tableIndexInfo {
	return ti.CompositeIndexCols[colName]
}

type tableIndexInfo struct {
	ctx               *sqlContext
	tableInfo         *tableInfo
	cons              *ast.Constraint
	CompositeIndexPos int
	SchemaName        string
	TableName         string
	Stats             tableIndexStats
}

func (tii *tableIndexInfo) GetFirstCol() string {
	if len(tii.cons.Keys) > 0 {
		return tii.cons.Keys[0].Column.Name.O
	}

	// foreign key
	// @TODO

	return ""
}

type tableIndexStats struct {
	Name          string
	SeqInIndex    []int
	Cols          []string
	Cardinalities []int64
	Selectivity   float32
	Cardinality   int64
	TableRows     int64
	UpdatedTime   time.Time
	//PrefixColsCadinarlity map[string]int64
}

func (tis *tableIndexStats) Expired() bool {
	return time.Since(tis.UpdatedTime) > 10*time.Minute
}

func (tii *tableIndexInfo) GetStats() *tableIndexStats {
	if tii.Stats.Expired() {
		tii.tableInfo.updateIndexStats()
		tii.Stats.UpdatedTime = time.Now()
	}
	return &tii.Stats
}

func (tii *tableIndexInfo) GetSelectivity() float32 {
	stat := tii.GetStats()
	if stat == nil {
		return 0
	}

	return stat.Selectivity
}

func (tii *tableIndexInfo) GetCardinarlity() (int64, int64) {
	stat := tii.GetStats()
	if stat == nil {
		return 0, 0
	}

	return stat.Cardinality, stat.TableRows
}

func (tii *tableIndexInfo) CompositeIndex() bool {
	return tii.CompositeIndexPos >= 0
}

func (tii *tableIndexInfo) FullName() string {
	return tii.SchemaName + "." + tii.TableName + "." + tii.cons.Name
}

// return pos of index, -1 not index col, 0 first col, 1 second col, ...
func (tii *tableIndexInfo) IndexCol(colName string) int {
	for i, key := range tii.cons.Keys {
		if key.Column.Name.O == colName {
			return i
		}
	}
	return -1
}

// columnInfo represents a column definition
type columnInfo struct {
	Name *ast.ColumnName
	Tp   *types.FieldType

	PrimaryKey    bool
	NotNull       bool
	AutoIncrement bool
	UniqueKey     bool

	// full text
	Comment           string
	Collate           string
	tableColumnFormat tableColumnFormat
	Storage           mysqlStorageType

	// ColumnOptionDefaultValue
	// ColumnOptionOnUpdate, ColumnOptionFulltext, ColumnOptionGenerated, ColumnOptionReference, ColumnOptionCheck, ColumnOptionAutoRandom
	Options []*ast.ColumnOption
	//Refer         *ast.ReferenceDef

	Stats columnInfoStats
}

type columnInfoStats struct {
	selectivity      float32
	cardinality      int64
	rows             int64
	statsUpdatedTime time.Time
	statsFromIndex   bool
}

func newColumnInfoStats(cardinality, rows int64, statsFromIndex bool) *columnInfoStats {
	return &columnInfoStats{
		cardinality:      cardinality,
		rows:             rows,
		selectivity:      float32(cardinality) / float32(rows),
		statsUpdatedTime: time.Now(),
		statsFromIndex:   statsFromIndex,
	}
}

func (c *columnInfoStats) IsNull() bool {
	if c == nil {
		return true
	}
	return time.Since(c.statsUpdatedTime) > 10*time.Minute
}

func (c *columnInfoStats) GetSelectivity() float32 {
	if c == nil {
		return 0
	}
	return c.selectivity
}

func (c *columnInfoStats) SetSelectivity(s float32) {
	if c == nil {
		return
	}
	c.selectivity = s
	c.statsUpdatedTime = time.Now()
}

func (c *columnInfoStats) Expired() bool {
	return time.Since(c.statsUpdatedTime) > 10*time.Minute
}

func (c *columnInfo) GetStats() *columnInfoStats {
	return &c.Stats
}

func (c *columnInfo) SetStats(stat *columnInfoStats) {
	c.Stats = *stat
}

func (c *columnInfo) ColumnName() string {
	return c.Name.Name.O
}

type columnOption struct {
	Tp             ast.ColumnOptionType
	Expr           ast.ExprNode
	Stored         bool
	Refer          *ast.ReferenceDef
	StrValue       string
	AutoRandOpt    ast.AutoRandomOption
	Enforced       bool
	ConstraintName string
	PrimaryKeyTp   model.PrimaryKeyType
}

// tableColumnFormat represents column storage format
type tableColumnFormat int

const (
	tableColumnFormatDefault tableColumnFormat = iota
	tableColumnFormatFixed
	tableColumnFormatDynamic
)

// mysqlStorageType represents column storage type
type mysqlStorageType int

const (
	mysqlStorageDefault mysqlStorageType = iota
	mysqlStorageDisk
	mysqlStorageMemory
)

// tableRowFormat represents table row format
type tableRowFormat int

const (
	tableRowFormatDefault tableRowFormat = iota
	tableRowFormatDynamic
	tableRowFormatFixed
	tableRowFormatCompressed
	tableRowFormatRedundant
	tableRowFormatCompact
)

// tableCompressionType represents table compression algorithm
type tableCompressionType int

const (
	tableCompressionNone tableCompressionType = iota
	tableCompressionZlib
	tableCompressionLZ4
	tableCompressionZstd
)

func astCreateTableStmtToDBTableInfo(ctx *db.DBContext, schemaName string, createStmt *ast.CreateTableStmt) *db.TableInfo {
	// ctx.db 不存在，所以不考虑stats信息

	tableName := createStmt.Table.Name.O

	// 创建 TableMeta
	tableMeta := &db.TableMeta{
		Schema:    schemaName,
		Name:      tableName,
		Type:      "BASE TABLE",
		ColumnMap: collections.NewMap[string, *db.TableColumnMeta](),
		Indexes:   collections.NewMap[string, *db.TableIndexMeta](),
	}

	// 解析表选项
	for _, option := range createStmt.Options {
		switch option.Tp {
		case ast.TableOptionEngine:
			tableMeta.Engine = option.StrValue
		case ast.TableOptionCollate:
			tableMeta.Collation = option.StrValue
		case ast.TableOptionAutoIncrement:
			tableMeta.AutoIncrement = int64(option.UintValue)
		case ast.TableOptionComment:
			tableMeta.Comment = option.StrValue
		case ast.TableOptionRowFormat:
			tableMeta.RowFormat = option.StrValue
		}
	}

	// 解析列信息
	tableInfo := &db.TableInfo{
		Meta:               tableMeta,
		Columns:            make([]*db.ColumnInfo, 0, len(createStmt.Cols)),
		ColIndexes:         make(map[string][]*db.TableIndexInfo),
		CompositeIndexCols: make(map[string][]*db.TableIndexInfo),
		Indexes:            make([]*db.TableIndexInfo, 0),
	}

	for i, col := range createStmt.Cols {
		colMeta := &db.TableColumnMeta{
			TableSchema:     schemaName,
			TableName:       tableName,
			Name:            col.Name.Name.O,
			OrdinalPosition: uint64(i + 1),
			DataType:        strings.ToLower(col.Tp.String()),
			ColumnType:      col.Tp.String(),
			IsNullable:      true, // 默认可空
		}

		// 解析列类型
		tp := getColumnDataTypeFromFieldType(col.Tp)
		switch tp {
		case "tinyint", "smallint", "mediumint", "int", "bigint", "integer":
			colMeta.DataTypeClass = db.ColumnDataTypeInt
		case "float", "double", "decimal", "numeric":
			colMeta.DataTypeClass = db.ColumnDataTypeFloat
		case "char", "varchar", "text", "tinytext", "mediumtext", "longtext":
			colMeta.DataTypeClass = db.ColumnDataTypeString
		default:
			colMeta.DataTypeClass = db.ColumnDataTypeOther
		}

		// 解析列选项
		for _, option := range col.Options {
			switch option.Tp {
			case ast.ColumnOptionPrimaryKey:
				colMeta.PrimaryKey = true
				colMeta.ColumnKey = "PRI"
			case ast.ColumnOptionNotNull:
				colMeta.IsNullable = false
			case ast.ColumnOptionAutoIncrement:
				colMeta.AutoIncrement = true
				colMeta.Extra = "auto_increment"
			case ast.ColumnOptionUniqKey:
				colMeta.UniqueKey = true
				colMeta.ColumnKey = "UNI"
			case ast.ColumnOptionNull:
				colMeta.IsNullable = true
			case ast.ColumnOptionComment:
				colMeta.ColumnComment = option.StrValue
			case ast.ColumnOptionCollate:
				colMeta.CollationName = option.StrValue
			}
		}

		tableMeta.Columns = append(tableMeta.Columns, colMeta)
		tableMeta.ColumnMap.Set(colMeta.Name, colMeta)

		tableInfo.Columns = append(tableInfo.Columns, &db.ColumnInfo{
			Meta: colMeta,
		})
	}

	// 解析约束/索引
	hasPrimary := false
	for _, cons := range createStmt.Constraints {
		if cons.Tp == ast.ConstraintPrimaryKey ||
			cons.Tp == ast.ConstraintIndex ||
			cons.Tp == ast.ConstraintKey ||
			cons.Tp == ast.ConstraintUniqIndex ||
			cons.Tp == ast.ConstraintUniq ||
			cons.Tp == ast.ConstraintUniqKey {

			indexName := cons.Name
			if cons.Tp == ast.ConstraintPrimaryKey {
				hasPrimary = true
				if indexName == "" {
					indexName = "PRIMARY"
				}
			}

			isPrimary := cons.Tp == ast.ConstraintPrimaryKey
			isUnique := isPrimary || cons.Tp == ast.ConstraintUniqIndex || cons.Tp == ast.ConstraintUniq || cons.Tp == ast.ConstraintUniqKey

			indexMeta := &db.TableIndexMeta{
				Table:   tableName,
				Name:    indexName,
				Columns: make([]*db.IndexColMeta, 0, len(cons.Keys)),
			}

			for i, key := range cons.Keys {
				indexMeta.Columns = append(indexMeta.Columns, &db.IndexColMeta{
					IndexName:   indexName,
					ColumnName:  key.Column.Name.O,
					ColumnNameL: strings.ToLower(key.Column.Name.O),
					IsUnique:    isUnique,
					IsPrimary:   isPrimary,
					SeqInIndex:  i + 1,
				})
			}

			tableMeta.Indexes.Set(indexName, indexMeta)
			indexInfo := &db.TableIndexInfo{
				Meta: indexMeta,
			}
			tableInfo.Indexes = append(tableInfo.Indexes, indexInfo)
		}
	}

	// 检查列级主键定义
	if !hasPrimary {
		for _, col := range createStmt.Cols {
			for _, option := range col.Options {
				if option.Tp == ast.ColumnOptionPrimaryKey {
					indexName := "PRIMARY"
					indexMeta := &db.TableIndexMeta{
						Table: tableName,
						Name:  indexName,
						Columns: []*db.IndexColMeta{
							{
								IndexName:   indexName,
								ColumnName:  col.Name.Name.O,
								ColumnNameL: strings.ToLower(col.Name.Name.O),
								IsUnique:    true,
								IsPrimary:   true,
								SeqInIndex:  1,
							},
						},
					}
					tableMeta.Indexes.Set(indexName, indexMeta)
					tableInfo.Indexes = append(tableInfo.Indexes, &db.TableIndexInfo{
						Meta: indexMeta,
					})
					break
				}
			}
		}
	}

	// 构建 ColIndexes 和 CompositeIndexCols
	for _, indexInfo := range tableInfo.Indexes {
		if len(indexInfo.Meta.Columns) > 0 {
			firstCol := indexInfo.Meta.Columns[0].ColumnNameL
			tableInfo.ColIndexes[firstCol] = append(tableInfo.ColIndexes[firstCol], indexInfo)
		}
		if len(indexInfo.Meta.Columns) > 1 {
			for _, colMeta := range indexInfo.Meta.Columns {
				tableInfo.CompositeIndexCols[colMeta.ColumnNameL] =
					append(tableInfo.CompositeIndexCols[colMeta.ColumnNameL], indexInfo)
			}
		}
	}

	return tableInfo
}

// getColumnDataTypeFromFieldType extracts base data type from FieldType
func getColumnDataTypeFromFieldType(tp *types.FieldType) string {
	typeStr := tp.String()
	for i, c := range typeStr {
		if c == '(' || c == ' ' {
			return strings.ToLower(typeStr[:i])
		}
	}
	return strings.ToLower(typeStr)
}

func astCreateTableStmtToTableInfo(sc *sqlContext, schemaName string, createStmt *ast.CreateTableStmt) *tableInfo {
	tableInfo := &tableInfo{
		Schema:             schemaName,
		ctx:                sc,
		Type:               mysqlTableTypeNormal,
		Table:              createStmt.Table,
		ReferTable:         createStmt.ReferTable,
		Constraints:        createStmt.Constraints,
		Partition:          createStmt.Partition,
		ColIndexes:         make(map[string][]*tableIndexInfo),
		CompositeIndexCols: make(map[string][]*tableIndexInfo),
		Columns:            make(map[string]*columnInfo),
		Indexes:            make([]*tableIndexInfo, 0),
	}

	for _, col := range createStmt.Cols {
		columnInfo := &columnInfo{
			Name: col.Name,
			Tp:   col.Tp,
		}

		for _, option := range col.Options {
			switch option.Tp {
			case ast.ColumnOptionPrimaryKey:
				columnInfo.PrimaryKey = true
			case ast.ColumnOptionNotNull:
				columnInfo.NotNull = true
			case ast.ColumnOptionAutoIncrement:
				columnInfo.AutoIncrement = true
			case ast.ColumnOptionUniqKey:
				columnInfo.UniqueKey = true
			case ast.ColumnOptionNull:
				columnInfo.NotNull = false
			case ast.ColumnOptionComment:
				columnInfo.Comment = option.StrValue
			case ast.ColumnOptionCollate:
				columnInfo.Collate = option.StrValue
			case ast.ColumnOptionColumnFormat:
				switch strings.ToUpper(option.StrValue) {
				case "FIXED":
					columnInfo.tableColumnFormat = tableColumnFormatFixed
				case "DYNAMIC":
					columnInfo.tableColumnFormat = tableColumnFormatDynamic
				default:
					columnInfo.tableColumnFormat = tableColumnFormatDefault
				}
			case ast.ColumnOptionStorage:
				switch strings.ToUpper(option.StrValue) {
				case "DISK":
					columnInfo.Storage = mysqlStorageDisk
				case "MEMORY":
					columnInfo.Storage = mysqlStorageMemory
				default:
					columnInfo.Storage = mysqlStorageDefault
				}

			default:
				columnInfo.Options = append(columnInfo.Options, option)
			}
		}

		tableInfo.Columns[columnInfo.Name.Name.O] = columnInfo
	}

	tableInfo.Compression = tableCompressionNone
	for _, option := range createStmt.Options {
		switch option.Tp {
		case ast.TableOptionEngine:
			switch strings.ToUpper(option.StrValue) {
			case "INNODB":
				tableInfo.Engine = mysqlEngineTypeInnoDB
			case "MYISAM":
				tableInfo.Engine = mysqlEngineTypeMyISAM
			case "MEMORY":
				tableInfo.Engine = mysqlEngineTypeMemory
			case "CSV":
				tableInfo.Engine = mysqlEngineTypeCSV
			case "ARCHIVE":
				tableInfo.Engine = mysqlEngineTypeArchive
			case "BLACKHOLE":
				tableInfo.Engine = mysqlEngineTypeBlackhole
			case "PERFORMANCE_SCHEMA":
				tableInfo.Engine = mysqlEngineTypePerformanceSchema
			}
		case ast.TableOptionCharset:
			tableInfo.Charset = option.StrValue
		case ast.TableOptionCollate:
			tableInfo.Collate = option.StrValue
		case ast.TableOptionAutoIncrement:
			tableInfo.AutoIncrement = option.UintValue
		case ast.TableOptionComment:
			tableInfo.Comment = option.StrValue
		case ast.TableOptionCompression:
			switch strings.ToUpper(option.StrValue) {
			case "ZLIB":
				tableInfo.Compression = tableCompressionZlib
			case "LZ4":
				tableInfo.Compression = tableCompressionLZ4
			case "ZSTD":
				tableInfo.Compression = tableCompressionZstd
			case "NONE":
				tableInfo.Compression = tableCompressionNone
			}
		case ast.TableOptionMaxRows:
			tableInfo.MaxRows = option.UintValue
		case ast.TableOptionMinRows:
			tableInfo.MinRows = option.UintValue
		case ast.TableOptionRowFormat:
			switch strings.ToUpper(option.StrValue) {
			case "DYNAMIC":
				tableInfo.tableRowFormat = tableRowFormatDynamic
			case "FIXED":
				tableInfo.tableRowFormat = tableRowFormatFixed
			case "COMPRESSED":
				tableInfo.tableRowFormat = tableRowFormatCompressed
			case "REDUNDANT":
				tableInfo.tableRowFormat = tableRowFormatRedundant
			case "COMPACT":
				tableInfo.tableRowFormat = tableRowFormatCompact
			default:
				tableInfo.tableRowFormat = tableRowFormatDefault
			}
		case ast.TableOptionTablespace:
			tableInfo.TablespaceName = option.StrValue
		case ast.TableOptionDataDirectory:
			tableInfo.DataDirectory = option.StrValue
		case ast.TableOptionIndexDirectory:
			tableInfo.IndexDirectory = option.StrValue
		case ast.TableOptionStorageMedia:
			switch strings.ToUpper(option.StrValue) {
			case "DISK":
				tableInfo.Storage = mysqlStorageDisk
			case "MEMORY":
				tableInfo.Storage = mysqlStorageMemory
			default:
				tableInfo.Storage = mysqlStorageDefault
			}
		default:
			//tableInfo.Options = append(tableInfo.Options, option)
		}
	}

	hasPrimary := false
	for _, cons := range createStmt.Constraints {
		if cons.Tp == ast.ConstraintPrimaryKey ||
			cons.Tp == ast.ConstraintIndex ||
			cons.Tp == ast.ConstraintKey ||
			cons.Tp == ast.ConstraintUniqIndex ||
			cons.Tp == ast.ConstraintUniq ||
			cons.Tp == ast.ConstraintUniqKey {
			if cons.Tp == ast.ConstraintPrimaryKey {
				hasPrimary = true
				if cons.Name == "" {
					cons.Name = "PRIMARY"
				}
			}
			tableInfo.Indexes = append(tableInfo.Indexes, &tableIndexInfo{
				ctx:               sc,
				tableInfo:         tableInfo,
				cons:              cons,
				CompositeIndexPos: -1,
				SchemaName:        schemaName,
				TableName:         createStmt.Table.Name.O,
			})
		}
	}

	if !hasPrimary {
		for _, col := range createStmt.Cols {
			for _, option := range col.Options {
				if option.Tp == ast.ColumnOptionPrimaryKey {
					tableInfo.Indexes = append(tableInfo.Indexes, &tableIndexInfo{
						ctx:       sc,
						tableInfo: tableInfo,
						cons: &ast.Constraint{
							Tp: ast.ConstraintPrimaryKey,
							//Name: col.Name.Name.O,
							Name: "PRIMARY",
							Keys: []*ast.IndexPartSpecification{
								{
									Column: col.Name,
								},
							},
						},
						CompositeIndexPos: -1,
						SchemaName:        schemaName,
						TableName:         createStmt.Table.Name.O,
					})
				}
			}
		}
	}

	for _, index := range tableInfo.Indexes {
		if len(index.cons.Keys) > 0 {
			key := index.cons.Keys[0].Column.Name.O
			tableInfo.ColIndexes[key] = append(tableInfo.ColIndexes[key], index)
		}
		if len(index.cons.Keys) > 1 {
			for i, key := range index.cons.Keys {
				index.CompositeIndexPos = i
				tableInfo.CompositeIndexCols[key.Column.Name.O] =
					append(tableInfo.CompositeIndexCols[key.Column.Name.O], index)
			}
		}
	}

	return tableInfo
}
