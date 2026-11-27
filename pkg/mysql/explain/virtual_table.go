package explain

import (
	"strings"

	"github.com/mgtv-tech/sql-gunyu/pkg/collections"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/relation"
)

// RelationKey is the canonical lookup identity of one physical MySQL relation.
type RelationKey = relation.Key

// RelationIdentity retains canonical and display-preserving relation names.
type RelationIdentity = relation.Identity

// VirtualTableType 虚拟表类型
type VirtualTableType uint8

const (
	VTablePhysical VirtualTableType = iota // 物理表
	VTableSubquery                         // 子查询
	VTableJoin                             // JOIN（作为一个虚拟表）
	VTableUnion                            // UNION/INTERSECT/EXCEPT
	VTableCTE                              // CTE 定义体（WITH 子句中的子查询）
	VTableCTERef                           // CTE 引用（FROM 中对 CTE 名的引用）
)

// VirtualBlockFlag 阻止下推的标志
type VirtualBlockFlag uint16

const (
	VBlockNone      VirtualBlockFlag = 0
	VBlockDistinct  VirtualBlockFlag = 1 << iota // DISTINCT
	VBlockAggregate                              // 有聚合函数
	VBlockGroupBy                                // GROUP BY
	VBlockHaving                                 // HAVING
	VBlockLimit                                  // LIMIT
	VBlockUnion                                  // UNION/INTERSECT/EXCEPT
	VBlockWindow                                 // 窗口函数
	VBlockOrderBy                                // ORDER BY (某些情况)
)

// String 返回阻止标志的字符串表示
func (f VirtualBlockFlag) String() string {
	if f == VBlockNone {
		return "NONE"
	}
	result := ""
	if f&VBlockDistinct != 0 {
		result += "DISTINCT,"
	}
	if f&VBlockAggregate != 0 {
		result += "AGGREGATE,"
	}
	if f&VBlockGroupBy != 0 {
		result += "GROUP_BY,"
	}
	if f&VBlockHaving != 0 {
		result += "HAVING,"
	}
	if f&VBlockLimit != 0 {
		result += "LIMIT,"
	}
	if f&VBlockUnion != 0 {
		result += "UNION,"
	}
	if f&VBlockWindow != 0 {
		result += "WINDOW,"
	}
	if f&VBlockOrderBy != 0 {
		result += "ORDER_BY,"
	}
	if len(result) > 0 {
		result = result[:len(result)-1] // 去掉最后的逗号
	}
	return result
}

// HasFlag 检查是否有指定标志
func (f VirtualBlockFlag) HasFlag(flag VirtualBlockFlag) bool {
	return f&flag != 0
}

// VirtualJoinInfo JOIN 信息
type VirtualJoinInfo struct {
	JoinType     parser.JoinType      // LEFT/RIGHT/INNER/CROSS
	OnCondition  *parser.OnCondition  // ON 条件
	UsingColumns []*parser.ColumnName // USING 列
	IsNatural    bool
	IsStraight   bool
}

// VirtualTable 虚拟表 - 每个 SQL 子查询/表对应一个
type VirtualTable struct {
	Schema parser.CIStr // 数据库名

	relationKey      relation.Key
	relationIdentity relation.Identity
	// QueryBlockID identifies the AST query block containing this node.
	QueryBlockID int

	// 如：SELECT * FROM (SELECT * FROM users t) AS derived_alias
	// 	物理表 users 的 RealName = "users"，Name = "t"（别名）
	//  派生表，RealName = "derived_alias"

	Name     parser.CIStr // 虚拟表名
	RealName parser.CIStr // 真实表名（物理表为表名， 若是子查询则是别名）
	Alias    parser.CIStr // SQL 中显式声明的别名；未声明时为空

	Type VirtualTableType // 虚拟表类型

	// AST 引用
	StmtNode    parser.StmtNode     // 原始语句节点
	TableName   *parser.TableName   // 原始表名节点（如有）
	IndexHints  []*parser.IndexHint // 索引提示（物理表在 build 时从 TableName 提取）
	tableSource *parser.TableSource // FROM 中的这次表引用，由 Binder 绑定

	// 子虚拟表（树形结构）
	Children   []*VirtualTable // 子表（FROM 中的表、JOIN 两侧、UNION 各分支）
	SelectSubs []*VirtualTable // SELECT 字段中的子查询
	WhereSubs  []*VirtualTable // WHERE 条件中的子查询

	// 字段集合（已展开 SELECT *，已执行 FieldResolver）
	SelectFields     *VirtualFieldSet // SELECT output fields
	JoinFields       *VirtualFieldSet // All fields referenced by JOIN ON/USING
	JoinLookupFields *VirtualFieldSet // Cross-relation equality keys; nil means an unclassified legacy caller
	OrderFields      *VirtualFieldSet // ORDER BY fields
	GroupFields      *VirtualFieldSet // GROUP BY fields
	WhereFields      *VirtualFieldSet // Fields referenced by WHERE

	AllColumns *collections.SortedSet[string] // key是真实列名

	// ProjectedColumns records physical column dependencies from the original
	// SELECT list for this table. It intentionally excludes fields later added
	// to SelectFields for predicate/order/group pushdown.
	ProjectedColumns *collections.SortedSet[string]
	// HasWildcardProjection disables covering-column expansion because SELECT *
	// (or this table's table.*) requires every current and future table column.
	HasWildcardProjection bool
	// CoveringIndexEligible is true for physical tables read by a SELECT query
	// block. UPDATE/DELETE targets must still visit the clustered row.
	CoveringIndexEligible bool
	selectWildcards       []string

	// InnoDB 主键列（小写），二级索引叶子节点隐式包含这些列
	PKColumns *collections.Set[string]

	// 物理表的所有可用列（用于 SELECT * 展开）
	AvailableColumns *VirtualFieldSet

	// 阻止下推的标志
	BlockPushdown VirtualBlockFlag

	// WHERE DNF
	WhereDNF *DNFResult

	WhereExpr parser.ExprNode

	// JOIN 信息（Type == VTableJoin 时有效）
	JoinInfo *VirtualJoinInfo

	// 其他 AST 信息
	Limit    *parser.Limit
	Having   parser.ExprNode
	Distinct bool

	TableAccess *ExplainTableAccess
	// ExplainBinding records the relation-granular native-plan mapping for a
	// physical table. Non-physical nodes leave it nil.
	ExplainBinding *ExplainRelationBinding
	// ExplainBindings is populated on the root by MapToExplain.
	ExplainBindings []ExplainRelationBinding

	Expr parser.Node

	// CTE 相关
	CTEDefs        []*VirtualTable // CTE 定义列表（仅含 WITH 子句的 VirtualTable 有值）
	CTERef         *VirtualTable   // 指向 CTE 定义体（Type == VTableCTERef 时有值）
	IsRecursiveCTE bool            // 是否递归 CTE

	canonicalizer    relation.Canonicalizer
	inPositiveExists bool
}

// InPositiveExists reports whether this VirtualTable was constructed inside a
// positive conjunctive WHERE EXISTS subquery block.
func (vt *VirtualTable) InPositiveExists() bool {
	return vt != nil && vt.inPositiveExists
}

func (vt *VirtualTable) addToSelectFields(fields *VirtualFieldSet) {
	for _, fed := range fields.All() {
		if fed.Column != nil {
			tableL := fed.Column.GetTableNameL()
			colL := fed.Column.GetColumnNameL()
			if vt.AvailableColumns.Contains(tableL, colL) &&
				!vt.SelectFields.Contains(tableL, colL) {
				vf := NewVirtualField(fed.Column, VFieldSelect)
				vt.SelectFields.Add(vf)
			}
		} else if len(fed.Columns) > 0 {
			for _, col := range fed.Columns {
				tableL := col.GetTableNameL()
				colL := col.GetColumnNameL()
				if vt.AvailableColumns.Contains(tableL, colL) &&
					!vt.SelectFields.Contains(tableL, colL) {
					vf := NewVirtualField(col, VFieldSelect)
					vt.SelectFields.Add(vf)
				}
			}
		}
	}
}

func (vt *VirtualTable) OrderGroupSameColumns() bool {
	if vt.OrderFields.Len() == 0 || vt.GroupFields.Len() == 0 || vt.OrderFields.Len() != vt.GroupFields.Len() {
		return false
	}
	match := true
	ords := vt.OrderFields.All()
	grps := vt.GroupFields.All()
	for i, ord := range ords {
		// Compares column sequence only (used to check whether a blocking
		// GROUP BY filesort can satisfy ORDER BY in a single sort); index
		// direction compatibility is verified against physical key parts in cost.
		if i >= len(grps) ||
			ord.IsExpr || grps[i].IsExpr ||
			ord.Table() != grps[i].Table() || ord.Name() != grps[i].Name() ||
			ord.Column == nil || grps[i].Column == nil {
			match = false
			break
		}
	}
	return match
}

// MapToExplain binds native plan accesses and returns relation-granular
// mapping results. Existing callers may continue to ignore the return value.
func (vt *VirtualTable) MapToExplain(explainJson ExplainResult) []ExplainRelationBinding {
	bindings := virtualTableMappingExplain(vt, explainJson)
	vt.ExplainBindings = append(vt.ExplainBindings[:0], bindings...)
	return append([]ExplainRelationBinding(nil), bindings...)
}

func (vt *VirtualTable) GetSchemaL() string {
	if vt != nil && vt.Type == VTablePhysical && vt.relationKey.Table != "" {
		return vt.relationKey.Database
	}
	return vt.Schema.L
}

// RelationKey returns the canonical identity of a physical relation.
func (vt *VirtualTable) RelationKey() relation.Key {
	if vt == nil {
		return relation.Key{}
	}
	return vt.relationKey
}

// RelationIdentity returns canonical and display-preserving physical identity.
func (vt *VirtualTable) RelationIdentity() relation.Identity {
	if vt == nil {
		return relation.Identity{}
	}
	return vt.relationIdentity
}

// GetRelationKey is a compatibility alias for RelationKey.
func (vt *VirtualTable) GetRelationKey() relation.Key {
	return vt.RelationKey()
}

// GetRelationIdentity is a compatibility alias for RelationIdentity.
func (vt *VirtualTable) GetRelationIdentity() relation.Identity {
	return vt.RelationIdentity()
}

// Canonicalizer returns the frozen identifier semantics used to bind this node.
func (vt *VirtualTable) Canonicalizer() relation.Canonicalizer {
	if vt == nil {
		return relation.MustCanonicalizer(1)
	}
	return vt.canonicalizer
}

// HasExplicitAlias reports whether SQL declared an alias for this node.
func (vt *VirtualTable) HasExplicitAlias() bool {
	return vt != nil && vt.Alias.O != ""
}

// GetCostInfo 获取 CostInfo，从 TableAccess.CostInfo 获取
func (vt *VirtualTable) GetCostInfo() *ExplainCostInfo {
	if vt.TableAccess != nil {
		return vt.TableAccess.CostInfo
	}
	return nil
}

// NewVirtualTable 创建新的虚拟表
func NewVirtualTable(name parser.CIStr, tableType VirtualTableType, expr parser.Node) *VirtualTable {
	return &VirtualTable{
		Name:             name,
		Type:             tableType,
		Expr:             expr,
		canonicalizer:    relation.MustCanonicalizer(1),
		Children:         make([]*VirtualTable, 0),
		SelectSubs:       make([]*VirtualTable, 0),
		WhereSubs:        make([]*VirtualTable, 0),
		SelectFields:     NewVirtualFieldSet(),
		JoinFields:       NewVirtualFieldSet(),
		OrderFields:      NewVirtualFieldSet(),
		GroupFields:      NewVirtualFieldSet(),
		WhereFields:      NewVirtualFieldSet(),
		AvailableColumns: NewVirtualFieldSet(),
		AllColumns:       collections.NewSortedSet[string](),
		ProjectedColumns: collections.NewSortedSet[string](),
		PKColumns:        collections.NewSet[string](),
	}
}

func (vt *VirtualTable) HasGroupBy() bool {
	return vt.GroupFields != nil && !vt.GroupFields.IsEmpty()
}

func (vt *VirtualTable) HasHaving() bool {
	return vt.Having != nil
}

func (vt *VirtualTable) HasOrderBy() bool {
	return vt.OrderFields != nil && !vt.OrderFields.IsEmpty()
}

// AddChild 添加子虚拟表
func (vt *VirtualTable) AddChild(child *VirtualTable) {
	if child != nil {
		vt.Children = append(vt.Children, child)
	}
}

// AddSelectSub 添加 SELECT 子查询
func (vt *VirtualTable) AddSelectSub(sub *VirtualTable) {
	if sub != nil {
		vt.SelectSubs = append(vt.SelectSubs, sub)
	}
}

// AddWhereSub 添加 WHERE 子查询
func (vt *VirtualTable) AddWhereSub(sub *VirtualTable) {
	if sub != nil {
		vt.WhereSubs = append(vt.WhereSubs, sub)
	}
}

// SetBlockFlag 设置阻止下推标志
func (vt *VirtualTable) SetBlockFlag(flag VirtualBlockFlag) {
	vt.BlockPushdown |= flag
}

// ClearBlockFlag 清除阻止下推标志
func (vt *VirtualTable) ClearBlockFlag(flag VirtualBlockFlag) {
	vt.BlockPushdown &^= flag
}

// CanPushdown 检查是否可以下推
func (vt *VirtualTable) CanPushdown() bool {
	return vt.BlockPushdown == VBlockNone
}

// IsPhysical 是否是物理表
func (vt *VirtualTable) IsPhysical() bool {
	return vt.Type == VTablePhysical
}

// IsSubquery 是否是子查询
func (vt *VirtualTable) IsSubquery() bool {
	return vt.Type == VTableSubquery
}

// IsJoin 是否是 JOIN
func (vt *VirtualTable) IsJoin() bool {
	return vt.Type == VTableJoin
}

// IsUnion 是否是 UNION
func (vt *VirtualTable) IsUnion() bool {
	return vt.Type == VTableUnion
}

// IsCTE 是否是 CTE 定义体
func (vt *VirtualTable) IsCTE() bool {
	return vt.Type == VTableCTE
}

// IsCTERef 是否是 CTE 引用
func (vt *VirtualTable) IsCTERef() bool {
	return vt.Type == VTableCTERef
}

// GetTableName 获取表名（优先别名）
func (vt *VirtualTable) GetNameL() string {
	if vt.Name.L != "" {
		return vt.Name.L
	}
	return vt.RealName.L
}

func (vt *VirtualTable) GetNameO() string {
	if vt.Name.O != "" {
		return vt.Name.O
	}
	return vt.RealName.O
}

func (vt *VirtualTable) IsTable(tableName string) bool {
	return strings.EqualFold(vt.Name.L, tableName) || strings.EqualFold(vt.RealName.L, tableName)
}

func (vt *VirtualTable) GetAsNameL() string {
	return vt.Name.L
}

func (vt *VirtualTable) GetRealNameL() string {
	return vt.RealName.L
}

func (vt *VirtualTable) GetRealNameO() string {
	return vt.RealName.O
}

func (vt *VirtualTable) GetTable() *parser.TableName {
	return vt.TableName
}

func (vt *VirtualTable) GetWhereExpr() parser.ExprNode {
	return vt.WhereExpr
}

// GetWhereDNF 获取 WHERE DNF 结果
func (vt *VirtualTable) GetWhereDNF() *DNFResult {
	return vt.WhereDNF
}

// AllFields 获取所有字段（合并所有类型）
func (vt *VirtualTable) AllFields() *VirtualFieldSet {
	result := NewVirtualFieldSet()
	result.Merge(vt.SelectFields)
	result.Merge(vt.JoinFields)
	result.Merge(vt.OrderFields)
	result.Merge(vt.GroupFields)
	result.Merge(vt.WhereFields)
	return result
}

// FindField 查找字段
func (vt *VirtualTable) FindField(table, col string) *VirtualField {
	// 先在 SelectFields 中查找
	if f := vt.SelectFields.FindByTableCol(table, col); f != nil {
		return f
	}
	// 再在其他字段集合中查找
	if f := vt.JoinFields.FindByTableCol(table, col); f != nil {
		return f
	}
	if f := vt.WhereFields.FindByTableCol(table, col); f != nil {
		return f
	}
	return nil
}

// FindFieldByName 按列名查找字段（不考虑表名）
func (vt *VirtualTable) FindFieldByName(col string) *VirtualField {
	if f := vt.SelectFields.FindFirstByColName(col); f != nil {
		return f
	}
	if f := vt.JoinFields.FindFirstByColName(col); f != nil {
		return f
	}
	if f := vt.WhereFields.FindFirstByColName(col); f != nil {
		return f
	}
	return nil
}

// Walk 遍历虚拟表树
// fn 返回 false 时停止遍历
func (vt *VirtualTable) Walk(fn func(*VirtualTable) bool) {
	if !fn(vt) {
		return
	}
	for _, cteDef := range vt.CTEDefs {
		cteDef.Walk(fn)
	}
	for _, child := range vt.Children {
		child.Walk(fn)
	}
	for _, sub := range vt.SelectSubs {
		sub.Walk(fn)
	}
	for _, sub := range vt.WhereSubs {
		sub.Walk(fn)
	}
}

// WalkChildren 只遍历子虚拟表（不包括自身）
func (vt *VirtualTable) WalkChildren(fn func(*VirtualTable) bool) {
	for _, child := range vt.Children {
		if !fn(child) {
			return
		}
	}
}

// FindChildByName 按名称查找子虚拟表
func (vt *VirtualTable) FindChildByName(name string) *VirtualTable {
	for _, child := range vt.Children {
		if child.IsTable(name) {
			return child
		}
	}
	return nil
}

// GetLeftChild 获取 JOIN 的左子表
func (vt *VirtualTable) GetLeftChild() *VirtualTable {
	if len(vt.Children) > 0 {
		return vt.Children[0]
	}
	return nil
}

// GetRightChild 获取 JOIN 的右子表
func (vt *VirtualTable) GetRightChild() *VirtualTable {
	if len(vt.Children) > 1 {
		return vt.Children[1]
	}
	return nil
}

// IsLeftChild 检查 child 是否是左子表
func (vt *VirtualTable) IsLeftChild(child *VirtualTable) bool {
	return len(vt.Children) > 0 && vt.Children[0] == child
}

// IsRightChild 检查 child 是否是右子表
func (vt *VirtualTable) IsRightChild(child *VirtualTable) bool {
	return len(vt.Children) > 1 && vt.Children[1] == child
}

// HasChildren 是否有子表
func (vt *VirtualTable) HasChildren() bool {
	return len(vt.Children) > 0
}

// ChildCount 子表数量
func (vt *VirtualTable) ChildCount() int {
	return len(vt.Children)
}

// Depth 计算虚拟表树的深度
func (vt *VirtualTable) Depth() int {
	maxDepth := 0
	for _, child := range vt.Children {
		d := child.Depth()
		if d > maxDepth {
			maxDepth = d
		}
	}
	return maxDepth + 1
}

// AllPhysicalTables 获取所有物理表
func (vt *VirtualTable) AllPhysicalTables() []*VirtualTable {
	var result []*VirtualTable
	seen := make(map[*VirtualTable]bool)
	vt.Walk(func(t *VirtualTable) bool {
		if t.IsPhysical() && !seen[t] {
			seen[t] = true
			result = append(result, t)
		}
		return true
	})
	return result
}

// GetJoinType 获取 JOIN 类型
func (vt *VirtualTable) GetJoinType() parser.JoinType {
	if vt.JoinInfo != nil {
		return vt.JoinInfo.JoinType
	}
	return 0
}

// IsOuterJoin 是否是外连接（LEFT/RIGHT）
func (vt *VirtualTable) IsOuterJoin() bool {
	if vt.JoinInfo == nil {
		return false
	}
	return vt.JoinInfo.JoinType == parser.LeftJoin || vt.JoinInfo.JoinType == parser.RightJoin
}

// IsInnerJoin 是否是内连接
func (vt *VirtualTable) IsInnerJoin() bool {
	if vt.JoinInfo == nil {
		return false
	}
	// CrossJoin 和无条件的 JOIN 视为内连接
	return vt.JoinInfo.JoinType == parser.CrossJoin || vt.JoinInfo.JoinType == 0
}
