// Package meta defines dialect-neutral SQL metadata models.
package meta

import (
	"math"
	"strings"
	"time"
)

// SchemaMeta describes a SQL schema or namespace.
type SchemaMeta struct {
	Name string `json:"name,omitempty"`
}

// TableMeta describes a SQL table with dialect-neutral metadata.
type TableMeta struct {
	Schema  string        `json:"schema,omitempty"`
	Name    string        `json:"name,omitempty"`
	Kind    string        `json:"kind,omitempty"`
	Rows    int64         `json:"rows,omitempty"`
	Pages   int64         `json:"pages,omitempty"`
	Columns []*ColumnMeta `json:"columns,omitempty"`
	Indexes []*IndexMeta  `json:"indexes,omitempty"`

	columnMap map[string]*ColumnMeta
	indexMap  map[string]*IndexMeta
}

// ColumnMeta describes a SQL table column.
type ColumnMeta struct {
	Schema          string       `json:"schema,omitempty"`
	Table           string       `json:"table,omitempty"`
	Name            string       `json:"name,omitempty"`
	OrdinalPosition int          `json:"ordinal_position,omitempty"`
	DataType        string       `json:"data_type,omitempty"`
	Nullable        bool         `json:"nullable,omitempty"`
	PrimaryKey      bool         `json:"primary_key,omitempty"`
	Unique          bool         `json:"unique,omitempty"`
	Default         string       `json:"default,omitempty"`
	Identity        bool         `json:"identity,omitempty"`
	Collation       string       `json:"collation,omitempty"`
	Stats           *ColumnStats `json:"stats,omitempty"`
}

// IndexMeta describes a SQL index.
type IndexMeta struct {
	Schema     string        `json:"schema,omitempty"`
	Table      string        `json:"table,omitempty"`
	Name       string        `json:"name,omitempty"`
	Columns    []IndexColumn `json:"columns,omitempty"`
	Unique     bool          `json:"unique,omitempty"`
	Primary    bool          `json:"primary,omitempty"`
	IndexType  string        `json:"index_type,omitempty"`
	Predicate  string        `json:"predicate,omitempty"`
	Expression string        `json:"expression,omitempty"`
}

// IndexColumn describes one indexed column and its position in the index.
type IndexColumn struct {
	Name       string `json:"name,omitempty"`
	Position   int    `json:"position,omitempty"`
	Expression string `json:"expression,omitempty"`
	OpClass    string `json:"op_class,omitempty"`
}

// ColumnStats contains basic per-column statistics.
type ColumnStats struct {
	Schema       string  `json:"schema,omitempty"`
	Table        string  `json:"table,omitempty"`
	Name         string  `json:"name,omitempty"`
	NullFraction float64 `json:"null_fraction,omitempty"`
	AvgWidth     int64   `json:"avg_width,omitempty"`
	NDistinct    float64 `json:"n_distinct,omitempty"`
}

// TableStats contains table-level statistics used by SQL-domain rules.
type TableStats struct {
	Schema               string                  `json:"schema,omitempty"`
	Table                string                  `json:"table,omitempty"`
	Rows                 int64                   `json:"rows,omitempty"`
	LastAnalyze          time.Time               `json:"last_analyze,omitempty"`
	LastAutoAnalyze      time.Time               `json:"last_auto_analyze,omitempty"`
	ModifiedSinceAnalyze int64                   `json:"modified_since_analyze,omitempty"`
	ColumnStats          map[string]*ColumnStats `json:"column_stats,omitempty"`
}

// TableInfo groups table metadata with optional statistics and lookup helpers.
type TableInfo struct {
	Meta    *TableMeta    `json:"meta,omitempty"`
	Stats   *TableStats   `json:"stats,omitempty"`
	Columns []*ColumnInfo `json:"columns,omitempty"`
	Indexes []*IndexInfo  `json:"indexes,omitempty"`

	columnStats     map[string]*ColumnStats
	colIndexes      map[string][]*IndexInfo
	firstColIndexes map[string][]*IndexInfo
}

// ColumnInfo groups one column's metadata and optional statistics.
type ColumnInfo struct {
	Meta  *ColumnMeta  `json:"meta,omitempty"`
	Stats *ColumnStats `json:"stats,omitempty"`
}

// IndexInfo groups one index's metadata.
type IndexInfo struct {
	Meta *IndexMeta `json:"meta,omitempty"`
}

// Normalize builds lookup caches for table metadata.
func (t *TableMeta) Normalize() {
	if t == nil {
		return
	}
	t.columnMap = make(map[string]*ColumnMeta, len(t.Columns))
	for _, col := range t.Columns {
		if col == nil {
			continue
		}
		t.columnMap[strings.ToLower(col.Name)] = col
	}

	t.indexMap = make(map[string]*IndexMeta, len(t.Indexes))
	for _, idx := range t.Indexes {
		if idx == nil {
			continue
		}
		t.indexMap[strings.ToLower(idx.Name)] = idx
	}
}

// GetColumn returns a column by case-insensitive name.
func (t *TableMeta) GetColumn(name string) *ColumnMeta {
	if t == nil || name == "" {
		return nil
	}
	if t.columnMap == nil {
		t.Normalize()
	}
	if col := t.columnMap[strings.ToLower(name)]; col != nil {
		return col
	}
	for _, col := range t.Columns {
		if col != nil && strings.EqualFold(col.Name, name) {
			return col
		}
	}
	return nil
}

// GetIndex returns an index by case-insensitive name.
func (t *TableMeta) GetIndex(name string) *IndexMeta {
	if t == nil || name == "" {
		return nil
	}
	if t.indexMap == nil {
		t.Normalize()
	}
	if idx := t.indexMap[strings.ToLower(name)]; idx != nil {
		return idx
	}
	for _, idx := range t.Indexes {
		if idx != nil && strings.EqualFold(idx.Name, name) {
			return idx
		}
	}
	return nil
}

// GetIndexesByColumn returns indexes that contain the named column.
func (t *TableMeta) GetIndexesByColumn(column string) []*IndexMeta {
	if t == nil || column == "" {
		return nil
	}
	var indexes []*IndexMeta
	for _, idx := range t.Indexes {
		if idx != nil && idx.HasColumn(column) {
			indexes = append(indexes, idx)
		}
	}
	return indexes
}

// HasIndexOnColumn reports whether any index contains the named column.
func (t *TableMeta) HasIndexOnColumn(column string) bool {
	return len(t.GetIndexesByColumn(column)) > 0
}

// HasBtreeIndexOnColumn reports whether a B-tree index contains the named column.
func (t *TableMeta) HasBtreeIndexOnColumn(column string) bool {
	if t == nil || column == "" {
		return false
	}
	for _, idx := range t.Indexes {
		if idx != nil && strings.EqualFold(idx.IndexType, "btree") && idx.HasColumn(column) {
			return true
		}
	}
	return false
}

// HasColumn reports whether this index contains the named column.
func (i *IndexMeta) HasColumn(column string) bool {
	if i == nil || column == "" {
		return false
	}
	for _, col := range i.Columns {
		if strings.EqualFold(col.Name, column) {
			return true
		}
	}
	return false
}

// FirstColumn returns the first indexed column name.
func (i *IndexMeta) FirstColumn() string {
	if i == nil || len(i.Columns) == 0 {
		return ""
	}
	return i.Columns[0].Name
}

// NewTableInfo builds a TableInfo and its lookup caches.
func NewTableInfo(table *TableMeta, stats *TableStats) *TableInfo {
	info := &TableInfo{
		Meta:            table,
		Stats:           stats,
		columnStats:     make(map[string]*ColumnStats),
		colIndexes:      make(map[string][]*IndexInfo),
		firstColIndexes: make(map[string][]*IndexInfo),
	}
	if table != nil {
		table.Normalize()
		info.Columns = make([]*ColumnInfo, 0, len(table.Columns))
		for _, col := range table.Columns {
			if col == nil {
				continue
			}
			colInfo := &ColumnInfo{Meta: col}
			if stats != nil {
				colInfo.Stats = stats.GetColumnStats(col.Name)
				col.Stats = colInfo.Stats
			}
			info.Columns = append(info.Columns, colInfo)
		}

		info.Indexes = make([]*IndexInfo, 0, len(table.Indexes))
		for _, idx := range table.Indexes {
			if idx == nil {
				continue
			}
			idxInfo := &IndexInfo{Meta: idx}
			info.Indexes = append(info.Indexes, idxInfo)
			for _, col := range idx.Columns {
				key := strings.ToLower(col.Name)
				info.colIndexes[key] = append(info.colIndexes[key], idxInfo)
			}
			if first := idx.FirstColumn(); first != "" {
				key := strings.ToLower(first)
				info.firstColIndexes[key] = append(info.firstColIndexes[key], idxInfo)
			}
		}
	}

	if stats != nil {
		for key, stat := range stats.ColumnStats {
			info.columnStats[strings.ToLower(key)] = stat
		}
	}
	return info
}

// GetSchemaName returns the table schema name.
func (t *TableInfo) GetSchemaName() string {
	if t == nil || t.Meta == nil {
		return ""
	}
	return t.Meta.Schema
}

// GetTableName returns the table name.
func (t *TableInfo) GetTableName() string {
	if t == nil || t.Meta == nil {
		return ""
	}
	return t.Meta.Name
}

// GetTableRows returns the estimated row count.
func (t *TableInfo) GetTableRows() int64 {
	if t == nil {
		return 0
	}
	if t.Stats != nil && t.Stats.Rows > 0 {
		return t.Stats.Rows
	}
	if t.Meta != nil {
		return t.Meta.Rows
	}
	return 0
}

// GetColumn returns a column by case-insensitive name.
func (t *TableInfo) GetColumn(name string) *ColumnMeta {
	if t == nil || t.Meta == nil {
		return nil
	}
	return t.Meta.GetColumn(name)
}

// GetColumnStats returns per-column stats by case-insensitive name.
func (t *TableInfo) GetColumnStats(name string) *ColumnStats {
	if t == nil || name == "" {
		return nil
	}
	if stat := t.columnStats[strings.ToLower(name)]; stat != nil {
		return stat
	}
	if t.Stats != nil {
		return t.Stats.GetColumnStats(name)
	}
	return nil
}

// GetIndexesByCol returns indexes that contain the named column.
func (t *TableInfo) GetIndexesByCol(column string) []*IndexInfo {
	if t == nil || column == "" {
		return nil
	}
	return t.colIndexes[strings.ToLower(column)]
}

// GetIndexesByFirstCol returns indexes whose first column is the named column.
func (t *TableInfo) GetIndexesByFirstCol(column string) []*IndexInfo {
	if t == nil || column == "" {
		return nil
	}
	return t.firstColIndexes[strings.ToLower(column)]
}

// HasIndexOnColumn reports whether any index contains the named column.
func (t *TableInfo) HasIndexOnColumn(column string) bool {
	if t == nil || t.Meta == nil {
		return false
	}
	return t.Meta.HasIndexOnColumn(column)
}

// HasBtreeIndexOnColumn reports whether a B-tree index contains the named column.
func (t *TableInfo) HasBtreeIndexOnColumn(column string) bool {
	if t == nil || t.Meta == nil {
		return false
	}
	return t.Meta.HasBtreeIndexOnColumn(column)
}

// GetColumnStats returns per-column stats by case-insensitive name.
func (t *TableStats) GetColumnStats(name string) *ColumnStats {
	if t == nil || name == "" {
		return nil
	}
	if stat := t.ColumnStats[strings.ToLower(name)]; stat != nil {
		return stat
	}
	for key, stat := range t.ColumnStats {
		if strings.EqualFold(key, name) {
			return stat
		}
	}
	return nil
}

// EstimatedDistinctRows converts dialect-specific distinct estimates into a row
// count. PostgreSQL stores negative n_distinct values as a fraction of rows.
func (s *ColumnStats) EstimatedDistinctRows(totalRows int64) int64 {
	if s == nil || s.NDistinct == 0 {
		return 0
	}
	var distinct float64
	if s.NDistinct < 0 {
		distinct = math.Abs(s.NDistinct) * float64(totalRows)
	} else {
		distinct = s.NDistinct
	}
	if distinct < 0 {
		return 0
	}
	if totalRows > 0 && distinct > float64(totalRows) {
		distinct = float64(totalRows)
	}
	return int64(math.Round(distinct))
}

// EqualitySelectivity estimates the selectivity of column = constant.
func (s *ColumnStats) EqualitySelectivity(totalRows int64) float64 {
	distinct := s.EstimatedDistinctRows(totalRows)
	if distinct <= 0 {
		return 0
	}
	return 1 / float64(distinct)
}
