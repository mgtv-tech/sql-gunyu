package parser

import (
	"io"
)

// Node is the interface for all nodes in AST.
// Interfaces embedding Node should have 'Node' name suffix.
type Node interface {
	// Accept accepts Visitor to visit itself.
	// The returned node should replace original node.
	// ok returns false to stop visiting.
	Accept(v Visitor) (node Node, ok bool)
	// Text returns the utf8 encoding text of the element.
	Text() string
	// OriginalText returns the original text of the element.
	OriginalText() string
	// SetText sets original text to the Node.
	SetText(text string)
	// SetOriginTextPosition set the start offset of this node in the origin text.
	SetOriginTextPosition(offset int)
	// OriginTextPosition get the start offset of this node in the origin text.
	OriginTextPosition() int
}

// Flags indicates whether an expression contains certain types of expression.
const (
	FlagConstant       uint64 = 0
	FlagHasParamMarker uint64 = 1 << iota
	FlagHasFunc
	FlagHasReference
	FlagHasAggregateFunc
	FlagHasSubquery
	FlagHasVariable
	FlagHasDefault
	FlagPreEvaluated
	FlagHasWindowFunc
)

// ExprNode is a node that can be evaluated.
// Name of implementations should have 'Expr' suffix.
type ExprNode interface {
	Node
	// SetType sets evaluation type to the expression.
	SetType(tp *FieldType)
	// GetType gets the evaluation type of the expression.
	GetType() *FieldType
	// SetFlag sets flag to the expression.
	SetFlag(flag uint64)
	// GetFlag returns the flag of the expression.
	GetFlag() uint64
	// SetValue sets value to expression node
	SetValue(val interface{})
	// GetValue gets value from expression node
	GetValue() interface{}
	// Format formats the AST into a writer.
	Format(w io.Writer)
}

// FuncNode represents function call expression node.
type FuncNode interface {
	ExprNode
	functionExpression()
}

// StmtNode represents statement node.
// Name of implementations should have 'Stmt' suffix.
type StmtNode interface {
	Node
	statement()
}

// DDLNode represents DDL statement node.
type DDLNode interface {
	StmtNode
	ddlStatement()
}

// DMLNode represents DML statement node.
type DMLNode interface {
	StmtNode
	dmlStatement()
}

// ResultSetNode interface has a ResultFields property, represents a Node that returns result set.
// Implementations include SelectStmt, SubqueryExpr, TableSource, TableName, Join and SetOprStmt.
type ResultSetNode interface {
	Node
	resultSet()
}

// node is the base struct for all AST nodes
type node struct {
	text               string
	originTextPosition int
}

// Text implements Node interface
func (n *node) Text() string {
	return n.text
}

// OriginalText implements Node interface
func (n *node) OriginalText() string {
	return n.text
}

// SetText implements Node interface
func (n *node) SetText(text string) {
	n.text = text
}

// SetOriginTextPosition implements Node interface
func (n *node) SetOriginTextPosition(offset int) {
	n.originTextPosition = offset
}

// OriginTextPosition implements Node interface
func (n *node) OriginTextPosition() int {
	return n.originTextPosition
}

// ddlNode represents DDL statement node
type ddlNode struct {
	node
}

func (dn *ddlNode) statement()    {}
func (dn *ddlNode) ddlStatement() {}

// Accept implements Node interface
func (dn *ddlNode) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(dn)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(newNode)
}

// dmlNode represents DML statement node
type dmlNode struct {
	node
}

func (dn *dmlNode) statement()    {}
func (dn *dmlNode) dmlStatement() {}

// Accept implements Node interface
func (dn *dmlNode) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(dn)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(newNode)
}

// exprNode is the base struct for all expression nodes
type exprNode struct {
	node
	tp   *FieldType
	flag uint64
	val  interface{}
}

// SetValue implements ExprNode interface
func (en *exprNode) SetValue(val interface{}) {
	en.val = val
}

// GetValue implements ExprNode interface
func (en *exprNode) GetValue() interface{} {
	return en.val
}

// SetType implements ExprNode interface
func (en *exprNode) SetType(tp *FieldType) {
	en.tp = tp
}

// GetType implements ExprNode interface
func (en *exprNode) GetType() *FieldType {
	return en.tp
}

// SetFlag implements ExprNode interface
func (en *exprNode) SetFlag(flag uint64) {
	en.flag = flag
}

// GetFlag implements ExprNode interface
func (en *exprNode) GetFlag() uint64 {
	return en.flag
}

// Format implements ExprNode interface
func (en *exprNode) Format(w io.Writer) {
	// default implementation - do nothing
}

// Accept implements Node interface
func (en *exprNode) Accept(visitor Visitor) (Node, bool) {
	return en, true
}

// funcNode is the base struct for function expression nodes
type funcNode struct {
	exprNode
}

func (fn *funcNode) functionExpression() {}

// BinaryOperationExpr is for binary operation like `1 + 1`, `1 - 1`, etc.
type BinaryOperationExpr struct {
	exprNode
	// Op is the operator opcode.
	Op Op
	// L is the left expression in BinaryOperation.
	L ExprNode
	// R is the right expression in BinaryOperation.
	R ExprNode
}

// Accept implements Node interface
func (boe *BinaryOperationExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(boe)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	boe = newNode.(*BinaryOperationExpr)
	if boe.L != nil {
		node, ok := boe.L.Accept(visitor)
		if !ok {
			return node, false
		}
		boe.L = node.(ExprNode)
	}
	if boe.R != nil {
		node, ok := boe.R.Accept(visitor)
		if !ok {
			return node, false
		}
		boe.R = node.(ExprNode)
	}

	return visitor.Leave(boe)
}

// NewBinaryOperation creates a new BinaryOperationExpr
func NewBinaryOperation(op Op, l, r ExprNode) *BinaryOperationExpr {
	return &BinaryOperationExpr{
		Op: op,
		L:  l,
		R:  r,
	}
}

// UnaryOperationExpr is the expression for unary operator.
type UnaryOperationExpr struct {
	exprNode
	// Op is the operator opcode.
	Op Op
	// V is the unary expression.
	V ExprNode
}

// Accept implements Node interface
func (uoe *UnaryOperationExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(uoe)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	uoe = newNode.(*UnaryOperationExpr)
	if uoe.V != nil {
		node, ok := uoe.V.Accept(visitor)
		if !ok {
			return node, false
		}
		uoe.V = node.(ExprNode)
	}

	return visitor.Leave(uoe)
}

// NewUnaryOperation creates a new UnaryOperationExpr
func NewUnaryOperation(op Op, v ExprNode) *UnaryOperationExpr {
	return &UnaryOperationExpr{
		Op: op,
		V:  v,
	}
}

// ColumnName represents column name with alias resolution support.
// Mirrors MySQL's Item_ident which maintains both original and resolved names.
//
// MySQL's Item_ident structure:
//   - m_orig_db_name, m_orig_table_name, m_orig_field_name: original names (as written in SQL)
//   - db_name, table_name, field_name: resolved names (after alias resolution)
//   - cached_table: cached reference to the resolved table
//
// In our implementation:
//   - Schema, Table, Name: original names (as written in SQL, corresponding to m_orig_*)
//   - Resolved*: resolved names (after fix_fields, corresponding to db_name/table_name/field_name)
type ColumnName struct {
	node
	// ========== Original names (as written in SQL, corresponding to MySQL's m_orig_*) ==========
	Schema CIStr // m_orig_db_name
	Table  CIStr // m_orig_table_name
	Name   CIStr // m_orig_field_name

	// ========== Resolved names (after fix_fields, corresponding to MySQL's db_name/table_name/field_name) ==========
	ResolvedSchema CIStr // Resolved schema name
	ResolvedTable  CIStr // Resolved actual table name (after resolving table alias)
	ResolvedName   CIStr // Resolved actual column name (after resolving column alias)

	// ========== Resolution state (corresponding to MySQL's various flags) ==========
	// AliasOfExpr corresponds to MySQL's m_alias_of_expr
	// True if this column name is an alias reference to a SELECT expression
	AliasOfExpr bool

	// CachedTableRef corresponds to MySQL's Item_ident::cached_table
	// Points to the resolved TableSource after fix_fields
	CachedTableRef *TableSource

	// RefItem corresponds to MySQL's Item_ref::m_ref_item
	// For derived tables/views, points to the underlying expression
	// Used to trace back to the base table through multiple layers
	RefItem ExprNode

	// Fixed corresponds to MySQL's Item::fixed
	// Indicates whether fix_fields has been called
	Fixed bool
}

// GetSchemaNameL
func (n *ColumnName) GetSchemaNameL() string {
	if n == nil {
		return ""
	}
	if n.ResolvedSchema.L != "" {
		return n.ResolvedSchema.L
	}
	return n.Schema.L
}

func (n *ColumnName) GetTableNameL() string {
	if n == nil {
		return ""
	}
	if n.ResolvedTable.L != "" {
		return n.ResolvedTable.L
	}
	return n.Table.L
}

func (n *ColumnName) GetResolvedPhysicalTableNameL() string {
	if n == nil {
		return ""
	}
	return n.ResolvedTable.L
}

func (n *ColumnName) GetOriginalTableNameL() string {
	if n == nil {
		return ""
	}
	return n.Table.L
}

func (n *ColumnName) GetColumnNameL() string {
	if n == nil {
		return ""
	}
	if n.ResolvedName.L != "" {
		return n.ResolvedName.L
	}
	return n.Name.L
}

func (n *ColumnName) GetColumnNameO() string {
	if n == nil {
		return ""
	}
	if n.ResolvedName.O != "" {
		return n.ResolvedName.O
	}
	return n.Name.O
}

func (n *ColumnName) GetRealColumnNameL() string {
	if n == nil {
		return ""
	}
	return n.ResolvedName.L
}

// Accept implements Node Accept interface.
func (n *ColumnName) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ColumnName)
	return v.Leave(n)
}

// String implements Stringer interface.
func (n *ColumnName) String() string {
	if n == nil {
		return ""
	}
	result := n.Name.L
	if n.Table.L != "" {
		result = n.Table.L + "." + result
	}
	if n.Schema.L != "" {
		result = n.Schema.L + "." + result
	}
	return result
}

// OrigColName returns the full original column name.
func (n *ColumnName) OrigColName() (ret string) {
	if n == nil {
		return ""
	}
	ret = n.Name.O
	if n.Table.O == "" {
		return
	}
	ret = n.Table.O + "." + ret
	if n.Schema.O == "" {
		return
	}
	ret = n.Schema.O + "." + ret
	return
}

// Match means that if a match b, e.g. t.a can match test.t.a but test.t.a can't match t.a.
func (n *ColumnName) Match(b *ColumnName) bool {
	if n.Schema.L == "" || n.Schema.L == b.Schema.L {
		if n.Table.L == "" || n.Table.L == b.Table.L {
			return n.Name.L == b.Name.L
		}
	}
	return false
}

// OriginalSchema returns the original schema name (as written in SQL).
// Corresponds to MySQL's Item_ident::original_db_name().
func (n *ColumnName) OriginalSchema() CIStr {
	return n.Schema
}

// OriginalTable returns the original table name (as written in SQL).
// Corresponds to MySQL's Item_ident::original_table_name().
func (n *ColumnName) OriginalTable() CIStr {
	return n.Table
}

// OriginalName returns the original column name (as written in SQL).
// Corresponds to MySQL's Item_ident::original_field_name().
func (n *ColumnName) OriginalName() CIStr {
	return n.Name
}

// ActualSchema returns the actual schema name (resolved if available, otherwise original).
func (n *ColumnName) ActualSchema() CIStr {
	if n.Fixed && n.ResolvedSchema.L != "" {
		return n.ResolvedSchema
	}
	return n.Schema
}

// ActualTable returns the actual table name (resolved if available, otherwise original).
func (n *ColumnName) ActualTable() CIStr {
	if n.Fixed && n.ResolvedTable.L != "" {
		return n.ResolvedTable
	}
	return n.Table
}

// ActualName returns the actual column name (resolved if available, otherwise original).
func (n *ColumnName) ActualName() CIStr {
	if n.Fixed && n.ResolvedName.L != "" {
		return n.ResolvedName
	}
	return n.Name
}

// RealItem returns the underlying item, tracing through view/derived table references.
// Corresponds to MySQL's Item_ref::real_item().
// For multi-layer derived tables, this iteratively finds the base Item_field
// while guarding against cyclic RefItem chains.
func (n *ColumnName) RealItem() *ColumnName {
	if n == nil || n.RefItem == nil {
		return n
	}

	var seenInline [8]*ColumnName
	seenInline[0] = n
	seenCount := 1
	var seenMap map[*ColumnName]struct{}

	curr := n
	for curr.RefItem != nil {
		colExpr, ok := curr.RefItem.(*ColumnNameExpr)
		if !ok || colExpr == nil || colExpr.Name == nil {
			return curr
		}
		next := colExpr.Name
		if next == curr {
			return curr
		}
		if seenMap != nil {
			if _, exists := seenMap[next]; exists {
				return curr
			}
			seenMap[next] = struct{}{}
		} else {
			for i := 0; i < seenCount; i++ {
				if seenInline[i] == next {
					return curr
				}
			}
			if seenCount < len(seenInline) {
				seenInline[seenCount] = next
				seenCount++
			} else {
				seenMap = make(map[*ColumnName]struct{}, len(seenInline)+1)
				for i := 0; i < seenCount; i++ {
					seenMap[seenInline[i]] = struct{}{}
				}
				seenMap[next] = struct{}{}
			}
		}
		curr = next
	}
	return curr
}

// GetBaseTableInfo returns the base table information by tracing through all references.
// Returns (schema, table, column) of the underlying base table.
func (n *ColumnName) GetBaseTableInfo() (schema, table, column CIStr) {
	if n == nil {
		return CIStr{}, CIStr{}, CIStr{}
	}
	real := n.RealItem()
	if real == nil {
		return CIStr{}, CIStr{}, CIStr{}
	}
	return real.ActualSchema(), real.ActualTable(), real.ActualName()
}

// TableName represents a table name.
type TableName struct {
	node
	Schema         CIStr
	Name           CIStr
	IndexHints     []*IndexHint
	PartitionNames []CIStr
	// IsAlias indicates whether this table name is an alias.
	IsAlias bool
}

func (n *TableName) GetNameL() string {
	if n == nil {
		return ""
	}
	return n.Name.L
}

func (n *TableName) GetNameO() string {
	if n == nil {
		return ""
	}
	return n.Name.O
}

// Accept implements Node interface
func (n *TableName) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*TableName)
	return v.Leave(n)
}

func (*TableName) resultSet() {}

// ColumnNameExpr represents a column name expression.
// Corresponds to MySQL's Item_field.
type ColumnNameExpr struct {
	exprNode
	// Name is the referenced column name.
	Name *ColumnName

	// Context is the name resolution context for this expression.
	// Corresponds to MySQL's Item_ident::context.
	Context *NameResolutionContext

	// DependedFrom indicates the query block this reference depends on.
	// Used for correlated subqueries (outer references).
	// Corresponds to MySQL's Item_ident::depended_from.
	DependedFrom *SelectStmt
}

// Accept implements Node interface
func (n *ColumnNameExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}

	n = newNode.(*ColumnNameExpr)
	node, ok := n.Name.Accept(v)
	if !ok {
		return n, false
	}
	n.Name = node.(*ColumnName)
	return v.Leave(n)
}

// TableNameExpr represents a table-level object name expression, such as sequence/table/view etc.
type TableNameExpr struct {
	exprNode
	// Name is the referenced object name expression.
	Name *TableName
}

// Accept implements Node interface.
func (n *TableNameExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*TableNameExpr)
	node, ok := n.Name.Accept(v)
	if !ok {
		return n, false
	}
	n.Name = node.(*TableName)
	return v.Leave(n)
}

// NewColumnName creates a new ColumnName
func NewColumnName(schema, table, name string) *ColumnName {
	return &ColumnName{
		Schema: NewCIStr(schema),
		Table:  NewCIStr(table),
		Name:   NewCIStr(name),
	}
}

// NewColumnNameExpr creates a new ColumnNameExpr
func NewColumnNameExpr(name *ColumnName) *ColumnNameExpr {
	return &ColumnNameExpr{
		Name: name,
	}
}

// DefaultExpr is the default expression using default value for a column.
type DefaultExpr struct {
	exprNode
	// Name is the column name.
	Name *ColumnName
}

// Accept implements Node Accept interface.
func (n *DefaultExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*DefaultExpr)
	return v.Leave(n)
}

// NewDefaultExpr creates a new DefaultExpr
func NewDefaultExpr(name *ColumnName) *DefaultExpr {
	return &DefaultExpr{
		Name: name,
	}
}

// ExistsSubqueryExpr is the expression for "exists (select ...)".
// See https://dev.mysql.com/doc/refman/5.7/en/exists-and-not-exists-subqueries.html
type ExistsSubqueryExpr struct {
	exprNode
	// Sel is the subquery, may be rewritten to other type of expression.
	Sel ExprNode
	// Not is true, the expression is "not exists".
	Not bool
}

// Accept implements Node Accept interface.
func (n *ExistsSubqueryExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ExistsSubqueryExpr)
	node, ok := n.Sel.Accept(v)
	if !ok {
		return n, false
	}
	n.Sel = node.(ExprNode)
	return v.Leave(n)
}

// NewExistsSubqueryExpr creates a new ExistsSubqueryExpr
func NewExistsSubqueryExpr(sel ExprNode, not bool) *ExistsSubqueryExpr {
	return &ExistsSubqueryExpr{
		Sel: sel,
		Not: not,
	}
}

// ValueExpr represents a value expression.
// Similar to TiDB's ValueExpr which embeds types.Datum.
type ValueExpr struct {
	exprNode
	Datum
}

// Accept implements Node interface
func (ve *ValueExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(ve)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	ve = newNode.(*ValueExpr)
	return visitor.Leave(ve)
}

// NewValueExpr creates a new ValueExpr
func NewValueExpr(value any) *ValueExpr {
	ve := &ValueExpr{}
	ve.Datum.SetValue(value)
	return ve
}

// SetValue implements ExprNode interface
func (ve *ValueExpr) SetValue(val any) {
	ve.Datum.SetValue(val)
}

// GetValue implements ExprNode interface
func (ve *ValueExpr) GetValue() any {
	return ve.Datum.GetValue()
}

// FuncCallExprType is the type for function call expression.
type FuncCallExprType int8

const (
	// FuncCallExprTypeKeyword is keyword function.
	FuncCallExprTypeKeyword FuncCallExprType = iota
	// FuncCallExprTypeGeneric is generic function.
	FuncCallExprTypeGeneric
)

// FuncCallExpr is for function expression.
type FuncCallExpr struct {
	funcNode
	Tp     FuncCallExprType
	Schema CIStr
	// FnName is the function name.
	FnName CIStr
	// Args is the function args.
	Args []ExprNode
}

// Accept implements Node interface
func (n *FuncCallExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}

	n = newNode.(*FuncCallExpr)
	for i, arg := range n.Args {
		if arg != nil {
			node, ok := arg.Accept(v)
			if !ok {
				return node, false
			}
			n.Args[i] = node.(ExprNode)
		}
	}

	return v.Leave(n)
}

// NewFuncCallExpr creates a new FuncCallExpr
func NewFuncCallExpr(name string, args ...ExprNode) *FuncCallExpr {
	return &FuncCallExpr{
		FnName: NewCIStr(name),
		Args:   args,
	}
}

// ValuesExpr is the expression used in INSERT VALUES.
type ValuesExpr struct {
	exprNode
	// Column is column name.
	Column *ColumnNameExpr
}

// Accept implements Node Accept interface.
func (n *ValuesExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ValuesExpr)
	node, ok := n.Column.Accept(v)
	if !ok {
		return n, false
	}
	n.Column, _ = node.(*ColumnNameExpr)
	return v.Leave(n)
}

// NewValuesExpr creates a new ValuesExpr
func NewValuesExpr(column *ColumnNameExpr) *ValuesExpr {
	return &ValuesExpr{
		Column: column,
	}
}

// ParenthesesExpr represents a parentheses expression
type ParenthesesExpr struct {
	exprNode
	Expr ExprNode
}

// Accept implements Node interface
func (pe *ParenthesesExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(pe)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	pe = newNode.(*ParenthesesExpr)
	if pe.Expr != nil {
		node, ok := pe.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		pe.Expr = node.(ExprNode)
	}

	return visitor.Leave(pe)
}

// NewParenthesesExpr creates a new ParenthesesExpr
func NewParenthesesExpr(expr ExprNode) *ParenthesesExpr {
	return &ParenthesesExpr{
		Expr: expr,
	}
}

// SubqueryExpr represents a subquery.
type SubqueryExpr struct {
	exprNode
	// Query is the query SelectNode.
	Query      ResultSetNode
	Evaluated  bool
	Correlated bool
	MultiRows  bool
	Exists     bool
}

func (*SubqueryExpr) resultSet() {}

// Accept implements Node interface
func (n *SubqueryExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}

	n = newNode.(*SubqueryExpr)
	if n.Query != nil {
		node, ok := n.Query.Accept(v)
		if !ok {
			return n, false
		}
		n.Query = node.(ResultSetNode)
	}

	return v.Leave(n)
}

// MaxValueExpr is the expression for "maxvalue" used in partition.
type MaxValueExpr struct {
	exprNode
}

// Accept implements Node Accept interface.
func (n *MaxValueExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// MatchAgainst is the expression for matching against fulltext index.
type MatchAgainst struct {
	exprNode
	// ColumnNames are the columns to match.
	ColumnNames []*ColumnName
	// Against
	Against ExprNode
	// Modifier
	Modifier FulltextSearchModifier
}

// Accept implements Node interface.
func (n *MatchAgainst) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*MatchAgainst)
	for i, colName := range n.ColumnNames {
		newColName, ok := colName.Accept(v)
		if !ok {
			return n, false
		}
		n.ColumnNames[i] = newColName.(*ColumnName)
	}
	newAgainst, ok := n.Against.Accept(v)
	if !ok {
		return n, false
	}
	n.Against = newAgainst.(ExprNode)
	return v.Leave(n)
}

// NewMatchAgainst creates a new MatchAgainst
func NewMatchAgainst(columnNames []*ColumnName, against ExprNode, modifier FulltextSearchModifier) *MatchAgainst {
	return &MatchAgainst{
		ColumnNames: columnNames,
		Against:     against,
		Modifier:    modifier,
	}
}

// SetCollationExpr is the expression for the `COLLATE collation_name` clause.
type SetCollationExpr struct {
	exprNode
	// Expr is the expression to be set.
	Expr ExprNode
	// Collate is the name of collation to set.
	Collate string
}

// Accept implements Node Accept interface.
func (n *SetCollationExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*SetCollationExpr)
	node, ok := n.Expr.Accept(v)
	if !ok {
		return n, false
	}
	n.Expr = node.(ExprNode)
	return v.Leave(n)
}

// NewSetCollationExpr creates a new SetCollationExpr
func NewSetCollationExpr(expr ExprNode, collate string) *SetCollationExpr {
	return &SetCollationExpr{
		Expr:    expr,
		Collate: collate,
	}
}

// PatternInExpr represents an IN expression
type PatternInExpr struct {
	exprNode
	Expr ExprNode
	List []ExprNode
	Not  bool
	Sel  *SubqueryExpr
}

// Accept implements Node interface
func (pie *PatternInExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(pie)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	pie = newNode.(*PatternInExpr)
	if pie.Expr != nil {
		node, ok := pie.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		pie.Expr = node.(ExprNode)
	}
	for i, expr := range pie.List {
		if expr != nil {
			node, ok := expr.Accept(visitor)
			if !ok {
				return node, false
			}
			pie.List[i] = node.(ExprNode)
		}
	}
	if pie.Sel != nil {
		node, ok := pie.Sel.Accept(visitor)
		if !ok {
			return node, false
		}
		pie.Sel = node.(*SubqueryExpr)
	}

	return visitor.Leave(pie)
}

// NewPatternInExpr creates a new PatternInExpr
func NewPatternInExpr(expr ExprNode, list []ExprNode, not bool) *PatternInExpr {
	return &PatternInExpr{
		Expr: expr,
		List: list,
		Not:  not,
	}
}

// PatternLikeOrIlikeExpr is the expression for like operator, e.g, expr like "%123%"
type PatternLikeOrIlikeExpr struct {
	exprNode
	// Expr is the expression to be checked.
	Expr ExprNode
	// Pattern is the like expression.
	Pattern ExprNode
	// Not is true, the expression is "not like".
	Not bool
	// IsLike is true for LIKE, false for ILIKE.
	IsLike bool
	// Escape is the escape character.
	Escape byte
	// PatChars is the pattern characters.
	PatChars []byte
	// PatTypes is the pattern types.
	PatTypes []byte
}

// Accept implements Node interface
func (plie *PatternLikeOrIlikeExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(plie)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	plie = newNode.(*PatternLikeOrIlikeExpr)
	if plie.Expr != nil {
		node, ok := plie.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		plie.Expr = node.(ExprNode)
	}
	if plie.Pattern != nil {
		node, ok := plie.Pattern.Accept(visitor)
		if !ok {
			return node, false
		}
		plie.Pattern = node.(ExprNode)
	}

	return visitor.Leave(plie)
}

// NewPatternLikeOrIlikeExpr creates a new PatternLikeOrIlikeExpr
func NewPatternLikeOrIlikeExpr(expr, pattern ExprNode, not bool, escape byte) *PatternLikeOrIlikeExpr {
	return &PatternLikeOrIlikeExpr{
		Expr:    expr,
		Pattern: pattern,
		Not:     not,
		Escape:  escape,
	}
}

// BetweenExpr represents a BETWEEN expression
type BetweenExpr struct {
	exprNode
	Expr  ExprNode
	Left  ExprNode
	Right ExprNode
	Not   bool
}

// Accept implements Node interface
func (be *BetweenExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(be)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	be = newNode.(*BetweenExpr)
	if be.Expr != nil {
		node, ok := be.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		be.Expr = node.(ExprNode)
	}
	if be.Left != nil {
		node, ok := be.Left.Accept(visitor)
		if !ok {
			return node, false
		}
		be.Left = node.(ExprNode)
	}
	if be.Right != nil {
		node, ok := be.Right.Accept(visitor)
		if !ok {
			return node, false
		}
		be.Right = node.(ExprNode)
	}

	return visitor.Leave(be)
}

// NewBetweenExpr creates a new BetweenExpr
func NewBetweenExpr(expr, left, right ExprNode, not bool) *BetweenExpr {
	return &BetweenExpr{
		Expr:  expr,
		Left:  left,
		Right: right,
		Not:   not,
	}
}

// CaseExpr represents a CASE expression
type CaseExpr struct {
	exprNode
	Value       ExprNode
	WhenClauses []*WhenClause
	ElseClause  ExprNode
}

// WhenClause represents a WHEN clause in CASE expression
type WhenClause struct {
	exprNode
	Expr   ExprNode
	Result ExprNode
}

// Accept implements Node interface for WhenClause
func (wc *WhenClause) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(wc)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	wc = newNode.(*WhenClause)
	if wc.Expr != nil {
		node, ok := wc.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		wc.Expr = node.(ExprNode)
	}
	if wc.Result != nil {
		node, ok := wc.Result.Accept(visitor)
		if !ok {
			return node, false
		}
		wc.Result = node.(ExprNode)
	}

	return visitor.Leave(wc)
}

// Accept implements Node interface for CaseExpr
func (ce *CaseExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(ce)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	ce = newNode.(*CaseExpr)
	if ce.Value != nil {
		node, ok := ce.Value.Accept(visitor)
		if !ok {
			return node, false
		}
		ce.Value = node.(ExprNode)
	}
	for i, wc := range ce.WhenClauses {
		if wc != nil {
			node, ok := wc.Accept(visitor)
			if !ok {
				return node, false
			}
			ce.WhenClauses[i] = node.(*WhenClause)
		}
	}
	if ce.ElseClause != nil {
		node, ok := ce.ElseClause.Accept(visitor)
		if !ok {
			return node, false
		}
		ce.ElseClause = node.(ExprNode)
	}

	return visitor.Leave(ce)
}

// NewCaseExpr creates a new CaseExpr
func NewCaseExpr(value ExprNode, whenClauses []*WhenClause, elseClause ExprNode) *CaseExpr {
	return &CaseExpr{
		Value:       value,
		WhenClauses: whenClauses,
		ElseClause:  elseClause,
	}
}

// NewWhenClause creates a new WhenClause
func NewWhenClause(expr, result ExprNode) *WhenClause {
	return &WhenClause{
		Expr:   expr,
		Result: result,
	}
}

// CompareSubqueryExpr is the expression for "expr cmp (select ...)".
// See https://dev.mysql.com/doc/refman/5.7/en/comparisons-using-subqueries.html
// See https://dev.mysql.com/doc/refman/5.7/en/any-in-some-subqueries.html
// See https://dev.mysql.com/doc/refman/5.7/en/all-subqueries.html
type CompareSubqueryExpr struct {
	exprNode
	// L is the left expression.
	L ExprNode
	// Op is the comparison opcode.
	Op Op
	// R is the subquery for right expression, may be rewritten to other type of expression.
	R ExprNode
	// All is true, we should compare all records in subquery.
	All bool
}

// Accept implements Node interface
func (n *CompareSubqueryExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}

	n = newNode.(*CompareSubqueryExpr)
	if n.L != nil {
		node, ok := n.L.Accept(v)
		if !ok {
			return n, false
		}
		n.L = node.(ExprNode)
	}
	if n.R != nil {
		node, ok := n.R.Accept(v)
		if !ok {
			return n, false
		}
		n.R = node.(ExprNode)
	}

	return v.Leave(n)
}

// NewCompareSubqueryExpr creates a new CompareSubqueryExpr
func NewCompareSubqueryExpr(l ExprNode, op Op, r ExprNode, all bool) *CompareSubqueryExpr {
	return &CompareSubqueryExpr{
		L:   l,
		Op:  op,
		R:   r,
		All: all,
	}
}

// RowExpr represents a row expression
type RowExpr struct {
	exprNode
	Values []ExprNode
}

// Accept implements Node interface
func (re *RowExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(re)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	re = newNode.(*RowExpr)
	for i, val := range re.Values {
		if val != nil {
			node, ok := val.Accept(visitor)
			if !ok {
				return node, false
			}
			re.Values[i] = node.(ExprNode)
		}
	}

	return visitor.Leave(re)
}

// NewRowExpr creates a new RowExpr
func NewRowExpr(values []ExprNode) *RowExpr {
	return &RowExpr{
		Values: values,
	}
}

// PositionExpr represents a position expression (for ORDER BY, LIMIT)
type PositionExpr struct {
	exprNode
	N uint64
	P interface{} // may be *ColumnName or other position indicator
}

// Accept implements Node interface
func (pe *PositionExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(pe)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	pe = newNode.(*PositionExpr)
	return visitor.Leave(pe)
}

// NewPositionExpr creates a new PositionExpr
func NewPositionExpr(n uint64, p interface{}) *PositionExpr {
	return &PositionExpr{
		N: n,
		P: p,
	}
}

// AggregateFuncExpr represents an aggregate function expression
type AggregateFuncExpr struct {
	exprNode
	F        string // function name
	Args     []ExprNode
	Distinct bool
}

// Accept implements Node interface
func (afe *AggregateFuncExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(afe)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	afe = newNode.(*AggregateFuncExpr)
	for i, arg := range afe.Args {
		if arg != nil {
			node, ok := arg.Accept(visitor)
			if !ok {
				return node, false
			}
			afe.Args[i] = node.(ExprNode)
		}
	}

	return visitor.Leave(afe)
}

// NewAggregateFuncExpr creates a new AggregateFuncExpr
func NewAggregateFuncExpr(f string, distinct bool, args ...ExprNode) *AggregateFuncExpr {
	return &AggregateFuncExpr{
		F:        f,
		Distinct: distinct,
		Args:     args,
	}
}

// PatternRegexpExpr represents a REGEXP expression
type PatternRegexpExpr struct {
	exprNode
	Expr    ExprNode
	Pattern ExprNode
	Not     bool
}

// Accept implements Node interface
func (pre *PatternRegexpExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(pre)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	pre = newNode.(*PatternRegexpExpr)
	if pre.Expr != nil {
		node, ok := pre.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		pre.Expr = node.(ExprNode)
	}
	if pre.Pattern != nil {
		node, ok := pre.Pattern.Accept(visitor)
		if !ok {
			return node, false
		}
		pre.Pattern = node.(ExprNode)
	}

	return visitor.Leave(pre)
}

// NewPatternRegexpExpr creates a new PatternRegexpExpr
func NewPatternRegexpExpr(expr, pattern ExprNode, not bool) *PatternRegexpExpr {
	return &PatternRegexpExpr{
		Expr:    expr,
		Pattern: pattern,
		Not:     not,
	}
}

// IsNullExpr represents an IS NULL expression
type IsNullExpr struct {
	exprNode
	Expr ExprNode
	Not  bool
}

// Accept implements Node interface
func (ine *IsNullExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(ine)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	ine = newNode.(*IsNullExpr)
	if ine.Expr != nil {
		node, ok := ine.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		ine.Expr = node.(ExprNode)
	}

	return visitor.Leave(ine)
}

// NewIsNullExpr creates a new IsNullExpr
func NewIsNullExpr(expr ExprNode, not bool) *IsNullExpr {
	return &IsNullExpr{
		Expr: expr,
		Not:  not,
	}
}

// IsTruthExpr is the expression for true/false check.
type IsTruthExpr struct {
	exprNode
	// Expr is the expression to be checked.
	Expr ExprNode
	// Not is true, the expression is "is not true/false".
	Not bool
	// True indicates checking true or false.
	True int64
}

// Accept implements Node interface
func (ite *IsTruthExpr) Accept(visitor Visitor) (Node, bool) {
	newNode, skipChildren := visitor.Enter(ite)
	if skipChildren {
		return visitor.Leave(newNode)
	}

	ite = newNode.(*IsTruthExpr)
	if ite.Expr != nil {
		node, ok := ite.Expr.Accept(visitor)
		if !ok {
			return node, false
		}
		ite.Expr = node.(ExprNode)
	}

	return visitor.Leave(ite)
}

// NewIsTruthExpr creates a new IsTruthExpr
func NewIsTruthExpr(expr ExprNode, not bool, isTrue int64) *IsTruthExpr {
	return &IsTruthExpr{
		Expr: expr,
		Not:  not,
		True: isTrue,
	}
}

// VariableExpr is the expression for variable.
type VariableExpr struct {
	exprNode
	// Name is the variable name.
	Name string
	// IsGlobal indicates whether this variable is global.
	IsGlobal bool
	// IsInstance indicates whether this variable is instance.
	IsInstance bool
	// IsSystem indicates whether this variable is a system variable in current session.
	IsSystem bool
	// ExplicitScope indicates whether this variable scope is set explicitly.
	ExplicitScope bool
	// Value is the variable value.
	Value ExprNode
}

// Accept implements Node Accept interface.
func (n *VariableExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*VariableExpr)
	if n.Value == nil {
		return v.Leave(n)
	}

	node, ok := n.Value.Accept(v)
	if !ok {
		return n, false
	}
	n.Value = node.(ExprNode)
	return v.Leave(n)
}

// NewVariableExpr creates a new VariableExpr
func NewVariableExpr(name string, isGlobal, isSystem bool) *VariableExpr {
	return &VariableExpr{
		Name:     name,
		IsGlobal: isGlobal,
		IsSystem: isSystem,
	}
}

// SpecialFuncType is the type for special function expression
type SpecialFuncType int

const (
	// SpecialFuncCast is CAST function
	SpecialFuncCast SpecialFuncType = iota
	// SpecialFuncConvert is CONVERT function
	SpecialFuncConvert
	// SpecialFuncSubstr is SUBSTR function
	SpecialFuncSubstr
	// SpecialFuncSubstring is SUBSTRING function
	SpecialFuncSubstring
	// SpecialFuncTrim is TRIM function
	SpecialFuncTrim
	// SpecialFuncDateArith is date arithmetic function
	SpecialFuncDateArith
	// SpecialFuncDateDiff is date diff function
	SpecialFuncDateDiff
	// SpecialFuncTimeDiff is time diff function
	SpecialFuncTimeDiff
	// SpecialFuncTimestampDiff is timestamp diff function
	SpecialFuncTimestampDiff
	// SpecialFuncAndAnd is && function
	SpecialFuncAndAnd
	// SpecialFuncLogicOr is || function
	SpecialFuncLogicOr
	// SpecialFuncLogicAnd is & function
	SpecialFuncLogicAnd
	// SpecialFuncCase is CASE WHEN function
	SpecialFuncCase
	// SpecialFuncGreatest is GREATEST function
	SpecialFuncGreatest
	// SpecialFuncLeast is LEAST function
	SpecialFuncLeast
)

// HintType is the type for hint
type HintType int

const (
	// HintIgnore is IGNORE hint
	HintIgnore HintType = iota
	// HintUse is USE hint
	HintUse
	// HintForce is FORCE hint
	HintForce
)

// HintScope is the scope for hint
type HintScope int

const (
	// HintForScan is for scan
	HintForScan HintScope = iota
	// HintForJoin is for join
	HintForJoin
	// HintForAgg is for aggregation
	HintForAgg
	// HintForOrder is for order
	HintForOrder
)

// Visitor is the interface for AST visitors
type Visitor interface {
	// Enter is called before visiting a node
	Enter(node Node) (Node, bool)
	// Leave is called after visiting a node
	Leave(node Node) (Node, bool)
}

// CastFunctionType is the type for CAST/CONVERT/BINARY functions.
type CastFunctionType int

// CastFunction types
const (
	CastFunction CastFunctionType = iota + 1
	CastConvertFunction
	CastBinaryOperator
)

// FuncCastExpr is the expression for CAST/CONVERT/BINARY functions.
type FuncCastExpr struct {
	funcNode
	// Expr is the expression to be converted.
	Expr ExprNode
	// Tp is the conversion type.
	Tp *FieldType
	// FunctionType is either Cast, Convert or Binary.
	FunctionType CastFunctionType
	// ExplicitCharSet is true when charset is explicit indicated.
	ExplicitCharSet bool
}

// Accept implements Node Accept interface.
func (n *FuncCastExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*FuncCastExpr)
	node, ok := n.Expr.Accept(v)
	if !ok {
		return n, false
	}
	n.Expr = node.(ExprNode)
	return v.Leave(n)
}

// NewFuncCastExpr creates a new FuncCastExpr
func NewFuncCastExpr(expr ExprNode, tp *FieldType, functionType CastFunctionType) *FuncCastExpr {
	return &FuncCastExpr{
		Expr:         expr,
		Tp:           tp,
		FunctionType: functionType,
	}
}

// TimeUnitExpr is the expression for time unit.
type TimeUnitExpr struct {
	exprNode
	// Unit is the time unit type.
	Unit TimeUnitType
}

// Accept implements Node Accept interface.
func (n *TimeUnitExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// NewTimeUnitExpr creates a new TimeUnitExpr
func NewTimeUnitExpr(unit TimeUnitType) *TimeUnitExpr {
	return &TimeUnitExpr{
		Unit: unit,
	}
}

// GetFormatSelectorExpr is the expression for get_format selector.
type GetFormatSelectorExpr struct {
	exprNode
	// Selector is the format selector type.
	Selector GetFormatSelectorType
}

// Accept implements Node Accept interface.
func (n *GetFormatSelectorExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// NewGetFormatSelectorExpr creates a new GetFormatSelectorExpr
func NewGetFormatSelectorExpr(selector GetFormatSelectorType) *GetFormatSelectorExpr {
	return &GetFormatSelectorExpr{
		Selector: selector,
	}
}

// TrimDirectionExpr is the expression for trim direction.
type TrimDirectionExpr struct {
	exprNode
	// Direction is the trim direction type.
	Direction TrimDirectionType
}

// Accept implements Node Accept interface.
func (n *TrimDirectionExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	return v.Leave(n)
}

// NewTrimDirectionExpr creates a new TrimDirectionExpr
func NewTrimDirectionExpr(direction TrimDirectionType) *TrimDirectionExpr {
	return &TrimDirectionExpr{
		Direction: direction,
	}
}
