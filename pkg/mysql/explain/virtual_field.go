package explain

import (
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

// VirtualFieldType 字段类型，表示字段在 SQL 中的用途
type VirtualFieldType uint8

const (
	VFieldSelect    VirtualFieldType = 1 << iota // SELECT 字段
	VFieldJoinOn                                 // JOIN ON 条件
	VFieldUsing                                  // JOIN USING
	VFieldOrder                                  // ORDER BY
	VFieldOrderDesc                              // ORDER BY DESC
	VFieldGroup                                  // GROUP BY
	VFieldWhere                                  // WHERE 条件引用
)

// VirtualField 虚拟表字段
type VirtualField struct {
	// Column 列信息（已通过 FieldResolver 解析）
	// 通过 Column.ResolvedTable 和 Column.ResolvedName 获取真实名称
	// 当字段是单列引用时有效，表达式时为 nil
	Column *parser.ColumnName

	// Columns 表达式中涉及的所有列（不包括子查询中的列）
	// 用于分析表达式依赖的底层列
	Columns []*parser.ColumnName

	// SelectAlias SELECT 别名（SELECT col AS alias）
	// 这个信息存储在 SelectField.AsName 中，需要单独记录
	SelectAlias string

	// FieldType 字段类型（用途）
	FieldType VirtualFieldType

	// IsPushedDown 是否由算子下推而来
	IsPushedDown bool

	// Expr 原始表达式（非简单列引用时，如 SELECT a+b）
	Expr parser.ExprNode

	// IsExpr 是否是表达式而非简单列引用
	IsExpr bool

	// JoinID 标识该字段来自哪个 JOIN 子句，0 表示未设置
	JoinID int
}

// NewVirtualField 创建一个新的虚拟字段
func NewVirtualField(col *parser.ColumnName, fieldType VirtualFieldType) *VirtualField {
	return &VirtualField{
		Column:    col,
		FieldType: fieldType,
	}
}

// NewVirtualFieldFromExpr 从表达式创建虚拟字段
func NewVirtualFieldFromExpr(expr parser.ExprNode, fieldType VirtualFieldType) *VirtualField {
	col := parser.ExtractColumn(expr)
	cols := extractColumnsFromExprCustom(expr) // 提取所有列，忽略子查询
	return &VirtualField{
		Column:    col,
		Columns:   cols,
		FieldType: fieldType,
		Expr:      expr,
		IsExpr:    col == nil,
	}
}

// NewVirtualFieldFromSelectField 从 SelectField 创建虚拟字段
func NewVirtualFieldFromSelectField(sf *parser.SelectField) *VirtualField {
	col := parser.ExtractColumn(sf.Expr)
	vf := &VirtualField{
		Column:    col,
		FieldType: VFieldSelect,
		Expr:      sf.Expr,
		IsExpr:    col == nil,
	}
	if col == nil {
		vf.Columns = extractColumnsFromExprCustom(sf.Expr)
	}
	if sf.AsName.L != "" {
		vf.SelectAlias = sf.AsName.L
	}
	return vf
}

// Schema 返回数据库名（优先使用已解析的名称）
func (f *VirtualField) Schema() string {
	if f.Column == nil {
		return ""
	}
	if f.Column.ResolvedSchema.L != "" {
		return f.Column.ResolvedSchema.L
	}
	return f.Column.Schema.L
}

// Table 返回表名（优先使用已解析的名称）
func (f *VirtualField) Table() string {
	if f.Column == nil {
		return ""
	}
	if f.Column.ResolvedTable.L != "" {
		return f.Column.ResolvedTable.L
	}
	return f.Column.Table.L
}

// Name 返回列名（优先使用已解析的名称）
func (f *VirtualField) Name() string {
	if f.Column == nil {
		return ""
	}
	if f.Column.ResolvedName.L != "" {
		return f.Column.ResolvedName.L
	}
	return f.Column.Name.L
}

// Alias 返回字段别名，如果没有则返回列名
func (f *VirtualField) Alias() string {
	if f.SelectAlias != "" {
		return f.SelectAlias
	}
	return f.Name()
}

// FullName 返回完整的字段名（schema.table.column）
func (f *VirtualField) FullName() string {
	schema := f.Schema()
	table := f.Table()
	name := f.Name()

	if schema != "" && table != "" {
		return schema + "." + table + "." + name
	}
	if table != "" {
		return table + "." + name
	}
	return name
}

// TableColumn 返回 table.column 形式的名称
func (f *VirtualField) TableColumn() string {
	table := f.Table()
	name := f.Name()

	if table != "" {
		return table + "." + name
	}
	return name
}

func (f *VirtualField) GetExprTableColumns() []string {
	if f.Columns == nil {
		return nil
	}
	var cols []string
	for _, col := range f.Columns {
		name := col.Table.L
		if col.ResolvedTable.L != "" {
			name = col.ResolvedTable.L
		}
		if name != "" {
			name += "."
		}
		name += col.Name.L
		cols = append(cols, name)
	}
	return cols
}

func (f *VirtualField) GetExprColumns() []string {
	if len(f.Columns) == 0 {
		return nil
	}
	var cols []string
	for _, col := range f.Columns {
		cols = append(cols, col.Name.L)
	}
	return cols
}

// Clone 克隆字段
func (f *VirtualField) Clone() *VirtualField {
	return &VirtualField{
		Column:       f.Column,
		Columns:      f.Columns,
		SelectAlias:  f.SelectAlias,
		FieldType:    f.FieldType,
		IsPushedDown: f.IsPushedDown,
		Expr:         f.Expr,
		IsExpr:       f.IsExpr,
		JoinID:       f.JoinID,
	}
}

// CloneWithType 克隆字段并修改类型
func (f *VirtualField) CloneWithType(fieldType VirtualFieldType) *VirtualField {
	cloned := f.Clone()
	cloned.FieldType = fieldType
	return cloned
}

// MarkPushedDown 标记字段为下推
func (f *VirtualField) MarkPushedDown() *VirtualField {
	f.IsPushedDown = true
	return f
}

// MatchesTable 检查字段是否属于指定的表
func (f *VirtualField) MatchesTable(table string) bool {
	return f.Table() == table
}

// MatchesColumn 检查字段是否匹配指定的表和列
func (f *VirtualField) MatchesColumn(table, col string) bool {
	return f.Table() == table && f.Name() == col
}
