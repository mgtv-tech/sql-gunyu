package parser

// JoinType is join type, including cross/left/right/full.
type JoinType int

const (
	// CrossJoin is cross join type.
	CrossJoin JoinType = iota + 1
	// LeftJoin is left Join type.
	LeftJoin
	// RightJoin is right Join type.
	RightJoin
)

// Join represents table join.
type Join struct {
	node
	// Left table can be TableSource or JoinNode.
	Left ResultSetNode
	// Right table can be TableSource or JoinNode or nil.
	Right ResultSetNode
	// Tp represents join type.
	Tp JoinType
	// On represents join on condition.
	On     *OnCondition
	OnCols []*ColumnName
	// Using represents join using clause.
	Using []*ColumnName
	// NaturalJoin represents join is natural join.
	NaturalJoin bool
	// StraightJoin represents a straight join.
	StraightJoin bool
	// ExplicitParens indicates explicit parentheses.
	ExplicitParens bool
}

func (*Join) resultSet() {}

// Accept implements Node Accept interface.
func (n *Join) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*Join)
	node, ok := n.Left.Accept(v)
	if !ok {
		return n, false
	}
	n.Left = node.(ResultSetNode)
	if n.Right != nil {
		node, ok = n.Right.Accept(v)
		if !ok {
			return n, false
		}
		n.Right = node.(ResultSetNode)
	}
	if n.On != nil {
		node, ok = n.On.Accept(v)
		if !ok {
			return n, false
		}
		n.On = node.(*OnCondition)
	}
	for i, col := range n.Using {
		node, ok = col.Accept(v)
		if !ok {
			return n, false
		}
		n.Using[i] = node.(*ColumnName)
	}
	return v.Leave(n)
}

// OnCondition represents JOIN on condition.
type OnCondition struct {
	node
	Expr ExprNode
}

// Accept implements Node Accept interface.
func (n *OnCondition) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*OnCondition)
	node, ok := n.Expr.Accept(v)
	if !ok {
		return n, false
	}
	n.Expr = node.(ExprNode)
	return v.Leave(n)
}

// TableSource represents table source with a name.
// Mirrors MySQL's Table_ref structure.
type TableSource struct {
	node
	// Source is the source of the data, can be a TableName,
	// a SelectStmt, a SetOprStmt, or a JoinNode.
	Source ResultSetNode
	// AsName is the alias name of the table source.
	// Corresponds to MySQL's Table_ref::alias.
	AsName CIStr

	// ========== MySQL Table_ref corresponding fields ==========

	// DBName is the database/schema name.
	// Corresponds to MySQL's Table_ref::db.
	DBName CIStr

	// ActualTableName is the actual table name (not alias).
	// Corresponds to MySQL's Table_ref::table_name.
	ActualTableName CIStr

	// NextNameResolutionTable is used for name resolution traversal.
	// Corresponds to MySQL's Table_ref::next_name_resolution_table.
	NextNameResolutionTable *TableSource

	// FieldTranslation stores column mappings for derived tables/views.
	// Corresponds to MySQL's Table_ref::field_translation.
	// Maps column alias -> underlying expression.
	FieldTranslation []*FieldTranslator

	// IsDerivedTable indicates if this is a derived table (subquery in FROM).
	IsDerivedTable bool
}

// FieldTranslator stores the mapping from derived table column to underlying expression.
// Corresponds to MySQL's Field_translator structure.
type FieldTranslator struct {
	// Name is the column name (may be alias).
	Name CIStr
	// Item is the underlying expression.
	Item ExprNode
}

func (*TableSource) resultSet() {}

// Alias returns the alias or actual table name.
// Corresponds to MySQL's Table_ref::alias behavior.
func (n *TableSource) Alias() CIStr {
	if n.AsName.L != "" {
		return n.AsName
	}
	return n.ActualTableName
}

// IsAliased returns true if this table has an alias different from actual name.
func (n *TableSource) IsAliased() bool {
	return n.AsName.L != "" && n.AsName.L != n.ActualTableName.L
}

// Accept implements Node Accept interface.
func (n *TableSource) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*TableSource)
	node, ok := n.Source.Accept(v)
	if !ok {
		return n, false
	}
	n.Source = node.(ResultSetNode)
	return v.Leave(n)
}

// TableRefsClause represents table references clause in dml statement.
type TableRefsClause struct {
	node
	TableRefs *Join
}

// Accept implements Node Accept interface.
func (n *TableRefsClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*TableRefsClause)
	node, ok := n.TableRefs.Accept(v)
	if !ok {
		return n, false
	}
	n.TableRefs = node.(*Join)
	return v.Leave(n)
}

// WildCardField is a special type of select field content.
type WildCardField struct {
	node
	Table  CIStr
	Schema CIStr
}

// ResolvedField represents a resolved field in SELECT list after wildcard expansion.
// When SELECT * is expanded, each expanded column creates a ResolvedField.
// This structure preserves the original SelectField information while providing
// the resolved column details.
//
// For example, given:
//
//	SELECT * FROM users
//
// If users has columns (id, name, email), this produces three ResolvedField entries:
//   - ResolvedField{Column: &ColumnName{Name: "id"}, OriginField: <the * field>}
//   - ResolvedField{Column: &ColumnName{Name: "name"}, OriginField: <the * field>}
//   - ResolvedField{Column: &ColumnName{Name: "email"}, OriginField: <the * field>}
type ResolvedField struct {
	// OriginField is the original SelectField from the AST.
	// If this field was expanded from a wildcard (*), this points to
	// the SelectField containing the WildCardField.
	// If this is a regular field, it points to itself.
	OriginField *SelectField

	// Column contains resolved column information.
	// For wildcard-expanded fields, this has the actual column name.
	// For column expressions, this is the resolved ColumnName.
	// For other expressions (functions, constants), this is nil.
	Column *ColumnName

	// Expr is the actual expression for this field.
	// For wildcard-expanded fields, this is a ColumnNameExpr.
	// For regular fields, this is the original expression from SelectField.
	Expr ExprNode

	// AsName is the alias for this field (if any).
	// For wildcard-expanded fields, this is typically empty.
	// For aliased fields like "SELECT id AS user_id", this is "user_id".
	AsName CIStr

	// TableSource indicates which table this field came from.
	// For wildcard expansion, this identifies the source table.
	// For derived tables, this links to the derived table's TableSource.
	TableSource *TableSource

	// IsFromWildcard indicates if this field was expanded from a wildcard (*).
	IsFromWildcard bool
}

// ResolvedFieldList holds the list of resolved fields after wildcard expansion.
type ResolvedFieldList struct {
	// Fields contains all resolved fields, with wildcards expanded.
	Fields []*ResolvedField

	// OriginalFields points to the original FieldList for reference.
	OriginalFields *FieldList
}

// Accept implements Node Accept interface.
func (n *WildCardField) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*WildCardField)
	return v.Leave(n)
}

// SelectField represents fields in select statement.
type SelectField struct {
	node
	// Offset is used to get original text.
	Offset int
	// WildCard is not nil, Expr will be nil.
	WildCard *WildCardField
	// Expr is not nil, WildCard will be nil.
	Expr ExprNode
	// AsName is alias name for Expr.
	AsName CIStr
	// Auxiliary stands for if this field is auxiliary.
	Auxiliary bool
}

// Accept implements Node Accept interface.
func (n *SelectField) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*SelectField)
	if n.Expr != nil {
		node, ok := n.Expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Expr = node.(ExprNode)
	}
	return v.Leave(n)
}

// FieldList represents field list in select statement.
type FieldList struct {
	node
	Fields []*SelectField
}

// Accept implements Node Accept interface.
func (n *FieldList) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*FieldList)
	for i, val := range n.Fields {
		node, ok := val.Accept(v)
		if !ok {
			return n, false
		}
		n.Fields[i] = node.(*SelectField)
	}
	return v.Leave(n)
}

// ByItem represents an item in order by or group by.
type ByItem struct {
	node
	Expr      ExprNode
	Desc      bool
	NullOrder bool
}

// Accept implements Node Accept interface.
func (n *ByItem) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*ByItem)
	node, ok := n.Expr.Accept(v)
	if !ok {
		return n, false
	}
	n.Expr = node.(ExprNode)
	return v.Leave(n)
}

// GroupByClause represents group by clause.
type GroupByClause struct {
	node
	Items  []*ByItem
	Rollup bool
}

// Accept implements Node Accept interface.
func (n *GroupByClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*GroupByClause)
	for i, val := range n.Items {
		node, ok := val.Accept(v)
		if !ok {
			return n, false
		}
		n.Items[i] = node.(*ByItem)
	}
	return v.Leave(n)
}

// HavingClause represents having clause.
type HavingClause struct {
	node
	Expr ExprNode
}

// Accept implements Node Accept interface.
func (n *HavingClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*HavingClause)
	node, ok := n.Expr.Accept(v)
	if !ok {
		return n, false
	}
	n.Expr = node.(ExprNode)
	return v.Leave(n)
}

// OrderByClause represents order by clause.
type OrderByClause struct {
	node
	Items    []*ByItem
	ForUnion bool
}

// Accept implements Node Accept interface.
func (n *OrderByClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*OrderByClause)
	for i, val := range n.Items {
		node, ok := val.Accept(v)
		if !ok {
			return n, false
		}
		n.Items[i] = node.(*ByItem)
	}
	return v.Leave(n)
}

// Limit is the limit clause.
type Limit struct {
	node
	Count  ExprNode
	Offset ExprNode
}

// Accept implements Node Accept interface.
func (n *Limit) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*Limit)
	if n.Count != nil {
		node, ok := n.Count.Accept(v)
		if !ok {
			return n, false
		}
		n.Count = node.(ExprNode)
	}
	if n.Offset != nil {
		node, ok := n.Offset.Accept(v)
		if !ok {
			return n, false
		}
		n.Offset = node.(ExprNode)
	}
	return v.Leave(n)
}

// SelectLockType is the lock type for SelectStmt.
type SelectLockType int

// Select lock types.
const (
	SelectLockNone SelectLockType = iota
	SelectLockForUpdate
	SelectLockForShare
	SelectLockForUpdateNoWait
	SelectLockForUpdateWaitN
	SelectLockForShareNoWait
	SelectLockForUpdateSkipLocked
	SelectLockForShareSkipLocked
)

// SelectLockInfo contains the lock type and tables.
type SelectLockInfo struct {
	LockType SelectLockType
	WaitSec  uint64
	Tables   []*TableName
}

// SelectStmtKind represents the kind of SelectStmt.
type SelectStmtKind uint8

const (
	// SelectStmtKindSelect is SELECT.
	SelectStmtKindSelect SelectStmtKind = iota
	// SelectStmtKindTable is TABLE.
	SelectStmtKindTable
	// SelectStmtKindValues is VALUES.
	SelectStmtKindValues
)

// SelectStmtOpts wraps around select hints and switches.
type SelectStmtOpts struct {
	Distinct        bool
	SQLBigResult    bool
	SQLBufferResult bool
	SQLCache        bool
	SQLSmallResult  bool
	CalcFoundRows   bool
	StraightJoin    bool
	Priority        int
	ExplicitAll     bool
}

// SelectStmt represents the select query node.
type SelectStmt struct {
	dmlNode
	// SelectStmtOpts wraps around select hints and switches.
	*SelectStmtOpts
	// Distinct represents whether the select has distinct option.
	Distinct bool
	// From is the from clause of the query.
	From *TableRefsClause
	// Where is the where clause in select statement.
	Where ExprNode
	// Fields is the select expression list.
	Fields *FieldList
	// GroupBy is the group by expression list.
	GroupBy *GroupByClause
	// Having is the having condition.
	Having *HavingClause
	// OrderBy is the ordering expression list.
	OrderBy *OrderByClause
	// Limit is the limit clause.
	Limit *Limit
	// LockInfo is the lock type
	LockInfo *SelectLockInfo
	// IsInBraces indicates whether it's a stmt in brace.
	IsInBraces bool
	// QueryBlockOffset indicates the order of this SelectStmt if counted from left to right in the sql text.
	QueryBlockOffset int
	// AfterSetOperator indicates the SelectStmt after which type of set operator
	AfterSetOperator *SetOprType
	// Kind refer to three kind of statement: SelectStmt, TableStmt and ValuesStmt
	Kind SelectStmtKind
	// Lists is filled only when Kind == SelectStmtKindValues
	Lists []*RowExpr
	// With is the with clause.
	With *WithClause
}

func (*SelectStmt) resultSet() {}

// Accept implements Node Accept interface.
func (n *SelectStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*SelectStmt)

	if n.With != nil {
		node, ok := n.With.Accept(v)
		if !ok {
			return n, false
		}
		n.With = node.(*WithClause)
	}

	if n.Fields != nil {
		node, ok := n.Fields.Accept(v)
		if !ok {
			return n, false
		}
		n.Fields = node.(*FieldList)
	}

	if n.From != nil {
		node, ok := n.From.Accept(v)
		if !ok {
			return n, false
		}
		n.From = node.(*TableRefsClause)
	}

	if n.Where != nil {
		node, ok := n.Where.Accept(v)
		if !ok {
			return n, false
		}
		n.Where = node.(ExprNode)
	}

	if n.GroupBy != nil {
		node, ok := n.GroupBy.Accept(v)
		if !ok {
			return n, false
		}
		n.GroupBy = node.(*GroupByClause)
	}

	if n.Having != nil {
		node, ok := n.Having.Accept(v)
		if !ok {
			return n, false
		}
		n.Having = node.(*HavingClause)
	}

	for i, list := range n.Lists {
		node, ok := list.Accept(v)
		if !ok {
			return n, false
		}
		n.Lists[i] = node.(*RowExpr)
	}

	if n.OrderBy != nil {
		node, ok := n.OrderBy.Accept(v)
		if !ok {
			return n, false
		}
		n.OrderBy = node.(*OrderByClause)
	}

	if n.Limit != nil {
		node, ok := n.Limit.Accept(v)
		if !ok {
			return n, false
		}
		n.Limit = node.(*Limit)
	}

	return v.Leave(n)
}

// SetOprType is the type for set DMC operations UNION/EXCEPT/INTERSECT.
type SetOprType uint8

const (
	// Union is UNION type.
	Union SetOprType = iota
	// UnionAll is UNION ALL type.
	UnionAll
	// Except is EXCEPT type.
	Except
	// ExceptAll is EXCEPT ALL type.
	ExceptAll
	// Intersect is INTERSECT type.
	Intersect
	// IntersectAll is INTERSECT ALL type.
	IntersectAll
)

// WithClause represents WITH clause.
type WithClause struct {
	node
	IsRecursive bool
	CTEs        []*CommonTableExpression
}

// Accept implements Node Accept interface.
func (n *WithClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*WithClause)
	for _, cte := range n.CTEs {
		if _, ok := cte.Accept(v); !ok {
			return n, false
		}
	}
	return v.Leave(n)
}

// CommonTableExpression represents CTE.
type CommonTableExpression struct {
	node
	Name        CIStr
	Query       *SubqueryExpr
	ColNameList []CIStr
	IsRecursive bool
}

// Accept implements Node Accept interface.
func (n *CommonTableExpression) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*CommonTableExpression)
	node, ok := n.Query.Accept(v)
	if !ok {
		return n, false
	}
	n.Query = node.(*SubqueryExpr)
	return v.Leave(n)
}

// Assignment represents a column/value pair in UPDATE statement.
type Assignment struct {
	node
	// Column is the column to be updated.
	Column *ColumnName
	// Expr is the value expression to update the column to.
	Expr ExprNode
}

// Accept implements Node Accept interface.
func (n *Assignment) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*Assignment)
	node, ok := n.Column.Accept(v)
	if !ok {
		return n, false
	}
	n.Column = node.(*ColumnName)
	node, ok = n.Expr.Accept(v)
	if !ok {
		return n, false
	}
	n.Expr = node.(ExprNode)
	return v.Leave(n)
}

// InsertStmt is a statement to insert new rows into an existing table.
type InsertStmt struct {
	dmlNode
	// IsReplace indicates whether INSERT or REPLACE.
	IsReplace bool
	// IgnoreErr indicates ignore error.
	IgnoreErr bool
	// Table is the table reference for insertion.
	Table *TableRefsClause
	// Columns is the column list for insertion.
	Columns []*ColumnName
	// Lists is the value list of each row.
	Lists [][]ExprNode
	// Setlist is the set value list.
	Setlist []*Assignment
	// Priority is the insert priority.
	Priority int
	// OnDuplicate is the on duplicate update clause.
	OnDuplicate []*Assignment
	// Select is the data source for insertion.
	Select ResultSetNode
	// PartitionNames is the partition names for insert statement.
	PartitionNames []CIStr
}

// Accept implements Node Accept interface.
func (n *InsertStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*InsertStmt)

	if n.Table != nil {
		node, ok := n.Table.Accept(v)
		if !ok {
			return n, false
		}
		n.Table = node.(*TableRefsClause)
	}

	for i, col := range n.Columns {
		node, ok := col.Accept(v)
		if !ok {
			return n, false
		}
		n.Columns[i] = node.(*ColumnName)
	}

	for i, list := range n.Lists {
		for j, val := range list {
			node, ok := val.Accept(v)
			if !ok {
				return n, false
			}
			n.Lists[i][j] = node.(ExprNode)
		}
	}

	for i, assign := range n.Setlist {
		node, ok := assign.Accept(v)
		if !ok {
			return n, false
		}
		n.Setlist[i] = node.(*Assignment)
	}

	for i, assign := range n.OnDuplicate {
		node, ok := assign.Accept(v)
		if !ok {
			return n, false
		}
		n.OnDuplicate[i] = node.(*Assignment)
	}

	if n.Select != nil {
		node, ok := n.Select.Accept(v)
		if !ok {
			return n, false
		}
		n.Select = node.(ResultSetNode)
	}

	return v.Leave(n)
}

// UpdateStmt is a statement to update columns of existing rows in tables with new values.
type UpdateStmt struct {
	dmlNode
	// TableRefs is the table references.
	TableRefs *TableRefsClause
	// List is the assignment list.
	List []*Assignment
	// Where is the where clause.
	Where ExprNode
	// Order is the order by clause.
	Order *OrderByClause
	// Limit is the limit clause.
	Limit *Limit
	// LowPriority indicates low priority.
	LowPriority bool
	// IgnoreErr indicates ignore errors.
	IgnoreErr bool
	// MultipleTable indicates multiple tables update.
	MultipleTable bool
	// PartitionNames is the partition names.
	PartitionNames []CIStr
	// With is the with clause.
	With *WithClause
}

// Accept implements Node Accept interface.
func (n *UpdateStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*UpdateStmt)

	if n.With != nil {
		node, ok := n.With.Accept(v)
		if !ok {
			return n, false
		}
		n.With = node.(*WithClause)
	}

	if n.TableRefs != nil {
		node, ok := n.TableRefs.Accept(v)
		if !ok {
			return n, false
		}
		n.TableRefs = node.(*TableRefsClause)
	}

	for i, assign := range n.List {
		node, ok := assign.Accept(v)
		if !ok {
			return n, false
		}
		n.List[i] = node.(*Assignment)
	}

	if n.Where != nil {
		node, ok := n.Where.Accept(v)
		if !ok {
			return n, false
		}
		n.Where = node.(ExprNode)
	}

	if n.Order != nil {
		node, ok := n.Order.Accept(v)
		if !ok {
			return n, false
		}
		n.Order = node.(*OrderByClause)
	}

	if n.Limit != nil {
		node, ok := n.Limit.Accept(v)
		if !ok {
			return n, false
		}
		n.Limit = node.(*Limit)
	}

	return v.Leave(n)
}

// DeleteTableList is the tablelist used in delete statement multi-table mode.
type DeleteTableList struct {
	node
	Tables []*TableName
}

// Accept implements Node Accept interface.
func (n *DeleteTableList) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*DeleteTableList)
	for i, t := range n.Tables {
		node, ok := t.Accept(v)
		if !ok {
			return n, false
		}
		n.Tables[i] = node.(*TableName)
	}
	return v.Leave(n)
}

// DeleteStmt is a statement to delete rows from table.
type DeleteStmt struct {
	dmlNode
	// TableRefs is used in both single-table and multi-table delete statement.
	TableRefs *TableRefsClause
	// Tables is the list of tables to be deleted from.
	Tables *DeleteTableList
	// Where is the where clause.
	Where ExprNode
	// Order is the order by clause.
	Order *OrderByClause
	// Limit is the limit clause.
	Limit *Limit
	// LowPriority indicates low priority.
	LowPriority bool
	// Quick indicates QUICK modifier.
	Quick bool
	// IgnoreErr indicates ignore errors.
	IgnoreErr bool
	// IsMultiTable indicates if this is a multi-table delete statement.
	IsMultiTable bool
	// BeforeFrom indicates whether TABLES list is before FROM keyword.
	BeforeFrom bool
	// PartitionNames is the partition names.
	PartitionNames []CIStr
	// With is the with clause.
	With *WithClause
}

// Accept implements Node Accept interface.
func (n *DeleteStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*DeleteStmt)

	if n.With != nil {
		node, ok := n.With.Accept(v)
		if !ok {
			return n, false
		}
		n.With = node.(*WithClause)
	}

	if n.TableRefs != nil {
		node, ok := n.TableRefs.Accept(v)
		if !ok {
			return n, false
		}
		n.TableRefs = node.(*TableRefsClause)
	}

	if n.Tables != nil {
		node, ok := n.Tables.Accept(v)
		if !ok {
			return n, false
		}
		n.Tables = node.(*DeleteTableList)
	}

	if n.Where != nil {
		node, ok := n.Where.Accept(v)
		if !ok {
			return n, false
		}
		n.Where = node.(ExprNode)
	}

	if n.Order != nil {
		node, ok := n.Order.Accept(v)
		if !ok {
			return n, false
		}
		n.Order = node.(*OrderByClause)
	}

	if n.Limit != nil {
		node, ok := n.Limit.Accept(v)
		if !ok {
			return n, false
		}
		n.Limit = node.(*Limit)
	}

	return v.Leave(n)
}

// IndexHintType is the type for index hint use, ignore or force.
type IndexHintType int

// IndexHintUseType values.
const (
	IndexHintUse IndexHintType = iota + 1
	IndexHintIgnore
	IndexHintForce
	IndexHintOrderIndex
	IndexHintNoOrderIndex
)

// IndexHintScope is the type for index hint for join, order by or group by.
type IndexHintScope int

// Index hint scopes.
const (
	IndexHintForScan IndexHintScope = iota + 1
	IndexHintForJoin
	IndexHintForOrderBy
	IndexHintForGroupBy
)

// IndexHint represents a hint for optimizer to use/ignore/force for join/order by/group by.
type IndexHint struct {
	IndexNames []CIStr
	HintType   IndexHintType
	HintScope  IndexHintScope
}

// PartitionByClause represents partition by clause for window function.
type PartitionByClause struct {
	node
	Items []*ByItem
}

// Accept implements Node Accept interface.
func (n *PartitionByClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*PartitionByClause)
	for i, val := range n.Items {
		node, ok := val.Accept(v)
		if !ok {
			return n, false
		}
		n.Items[i] = node.(*ByItem)
	}
	return v.Leave(n)
}

// FrameType is the type of window function frame.
type FrameType int

// Window function frame types.
const (
	FrameRows FrameType = iota
	FrameRanges
	FrameGroups
)

// BoundType is the type of window function frame bound.
type BoundType int

// Frame bound types.
const (
	BoundFollowing BoundType = iota
	BoundPreceding
	BoundCurrentRow
)

// FrameBound represents frame bound.
type FrameBound struct {
	node
	Type      BoundType
	UnBounded bool
	Expr      ExprNode
	// Unit is used to indicate the units in which the Expr should be interpreted.
	Unit TimeUnitType
}

// Accept implements Node Accept interface.
func (n *FrameBound) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*FrameBound)
	if n.Expr != nil {
		node, ok := n.Expr.Accept(v)
		if !ok {
			return n, false
		}
		n.Expr = node.(ExprNode)
	}
	return v.Leave(n)
}

// FrameExtent represents frame extent.
type FrameExtent struct {
	Start FrameBound
	End   FrameBound
}

// FrameClause represents frame clause.
type FrameClause struct {
	node
	Type   FrameType
	Extent FrameExtent
}

// Accept implements Node Accept interface.
func (n *FrameClause) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*FrameClause)
	if _, ok := n.Extent.Start.Accept(v); !ok {
		return n, false
	}
	if _, ok := n.Extent.End.Accept(v); !ok {
		return n, false
	}
	return v.Leave(n)
}

// WindowSpec represents window specification.
type WindowSpec struct {
	node
	Name CIStr
	// Ref is the reference window of this specification.
	Ref CIStr

	PartitionBy *PartitionByClause
	OrderBy     *OrderByClause
	Frame       *FrameClause

	// OnlyAlias indicates whether this is only an alias.
	OnlyAlias bool
}

// Accept implements Node Accept interface.
func (n *WindowSpec) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*WindowSpec)
	if n.PartitionBy != nil {
		node, ok := n.PartitionBy.Accept(v)
		if !ok {
			return n, false
		}
		n.PartitionBy = node.(*PartitionByClause)
	}
	if n.OrderBy != nil {
		node, ok := n.OrderBy.Accept(v)
		if !ok {
			return n, false
		}
		n.OrderBy = node.(*OrderByClause)
	}
	if n.Frame != nil {
		node, ok := n.Frame.Accept(v)
		if !ok {
			return n, false
		}
		n.Frame = node.(*FrameClause)
	}
	return v.Leave(n)
}

// WindowFuncExpr represents window function expression.
type WindowFuncExpr struct {
	funcNode
	// Name is the function name.
	Name string
	// Args is the function args.
	Args []ExprNode
	// Distinct cannot be true for most window functions, except `max` and `min`.
	Distinct bool
	// IgnoreNull indicates how to handle null value.
	IgnoreNull bool
	// FromLast indicates the calculation direction of this window function.
	FromLast bool
	// Spec is the specification of this window.
	Spec WindowSpec
}

// Accept implements Node Accept interface.
func (n *WindowFuncExpr) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*WindowFuncExpr)
	for i, arg := range n.Args {
		node, ok := arg.Accept(v)
		if !ok {
			return n, false
		}
		n.Args[i] = node.(ExprNode)
	}
	if _, ok := n.Spec.Accept(v); !ok {
		return n, false
	}
	return v.Leave(n)
}

// NewWindowFuncExpr creates a new WindowFuncExpr
func NewWindowFuncExpr(name string, args []ExprNode, spec WindowSpec) *WindowFuncExpr {
	return &WindowFuncExpr{
		Name: name,
		Args: args,
		Spec: spec,
	}
}

// SetOprSelectList represents a union select list.
type SetOprSelectList struct {
	node
	With             *WithClause
	AfterSetOperator *SetOprType
	Selects          []Node
}

func (*SetOprSelectList) resultSet() {}

// Accept implements Node Accept interface.
func (n *SetOprSelectList) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*SetOprSelectList)
	if n.With != nil {
		node, ok := n.With.Accept(v)
		if !ok {
			return n, false
		}
		n.With = node.(*WithClause)
	}
	for i, sel := range n.Selects {
		node, ok := sel.Accept(v)
		if !ok {
			return n, false
		}
		n.Selects[i] = node
	}
	return v.Leave(n)
}

// SetOprStmt represents a union/except/intersect statement.
type SetOprStmt struct {
	dmlNode
	SelectList *SetOprSelectList
	OrderBy    *OrderByClause
	Limit      *Limit
	With       *WithClause
}

func (*SetOprStmt) resultSet() {}

// Accept implements Node Accept interface.
func (n *SetOprStmt) Accept(v Visitor) (Node, bool) {
	newNode, skipChildren := v.Enter(n)
	if skipChildren {
		return v.Leave(newNode)
	}
	n = newNode.(*SetOprStmt)
	if n.With != nil {
		node, ok := n.With.Accept(v)
		if !ok {
			return n, false
		}
		n.With = node.(*WithClause)
	}
	if n.SelectList != nil {
		node, ok := n.SelectList.Accept(v)
		if !ok {
			return n, false
		}
		n.SelectList = node.(*SetOprSelectList)
	}
	if n.OrderBy != nil {
		node, ok := n.OrderBy.Accept(v)
		if !ok {
			return n, false
		}
		n.OrderBy = node.(*OrderByClause)
	}
	if n.Limit != nil {
		node, ok := n.Limit.Accept(v)
		if !ok {
			return n, false
		}
		n.Limit = node.(*Limit)
	}
	return v.Leave(n)
}
