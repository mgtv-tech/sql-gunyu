package info

import (
	"context"
)

type Context struct {
	Context   context.Context
	Language  string
	Schema    string
	Charset   string
	Collation string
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
