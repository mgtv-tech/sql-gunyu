package explain

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/info"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

type sqlAbstractTable struct {
	// 指向父节点
	top          *sqlAbstractTable
	astTableName *ast.TableName
	asName       string
	tableAccess  *ExplainTableAccess

	tableInfo *info.TableInfo

	// 存放虚拟子表，可能是join或者union的子节点
	subTables []*sqlAbstractTable

	checkHint bool

	fields          *ast.FieldList
	fieldsSubTables []*sqlAbstractTable
	fieldCols       tableExprSelFieldColExprs
	joinOn          *ast.OnCondition
	joinOnCols      tableExprColExprSet
	using           []*ast.ColumnName
	usingCols       tableExprColExprSet
	ords            *ast.OrderByClause
	ordsCols        tableExprColExprSet
	group           *ast.GroupByClause
	groupCols       tableExprColExprSet

	limit *ast.Limit

	// where表达式
	whereExpr    ast.ExprNode
	whereExprDNF tableExprColExprDNF
	// where子查询，如果有子查询
	whereSubs []*sqlAbstractTable

	// explain中的cost
	cost *ExplainCostInfo

	lowerTableName bool
	pushdownExpr   bool
	node           ast.StmtNode
}

func (table *sqlAbstractTable) parse() {
	table.whereExprDNF = tableExprColExprToDNF(table.parseWhereExpr(table.whereExpr))

	// group by
	for _, item := range table.group.Items {
		col := helper.ToColumnName(item.Expr)
		if col != nil {
			table.groupCols.add(table.newTableExprCol(col, tableExprColOpTypeGroup))
		}
	}

	// orders
	for _, item := range table.ords.Items {
		col := helper.ToColumnName(item.Expr)
		if col != nil {
			tp := tableExprColOpTypeOrder
			if item.Desc {
				tp = tableExprColOpTypeOrderDesc
			}
			table.ordsCols.add(table.newTableExprCol(col, tp))
		}
	}

	// JOIN ON
	if table.joinOn != nil {
		visit := &helper.ColumnVisitor{}
		table.joinOn.Accept(visit)
		for _, col := range visit.Columns {
			tableCol := table.newTableExprCol(col, tableExprColOpTypeEqual)
			if tableCol != nil {
				table.joinOnCols.add(tableCol)
			}
		}
	}

	// JOIN USING
	for _, using := range table.using {
		tableCol := table.newTableExprCol(using, tableExprColOpTypeJoin)
		if tableCol != nil {
			table.usingCols.add(tableCol)
		}
	}

	// fields
	// can't be pushed down if there is window function
	if table.fields != nil {
		for _, field := range table.fields.Fields {
			table.fieldCols.addField(field)
		}
	}

	switch stmt := table.node.(type) {
	case *ast.SelectStmt:
		if stmt.Distinct || len(stmt.WindowSpecs) > 0 {
			table.pushdownExpr = false
		}
	case *ast.DeleteStmt:
	case *ast.UpdateStmt:
	case *ast.InsertStmt:
	case *ast.SetOprStmt:
		table.pushdownExpr = false
		for _, sub := range table.subTables {
			sub.pushdownExpr = false
		}

	}

	// having
	// having is post-aggregation filtering, can't be pushed down

	if table.limit != nil || table.ords != nil || table.group != nil {
		table.pushdownExpr = false
	}

	for _, sub := range table.subTables {
		sub.parse()
	}
	for _, sub := range table.whereSubs {
		sub.parse()
		sub.pushdownExpr = false
	}
	for _, sub := range table.fieldsSubTables {
		sub.parse()
		sub.pushdownExpr = false
	}

}

func (table *sqlAbstractTable) isTable(schema string, tableName string, exact bool) bool {
	if schema != "" && table.astTableName != nil && table.astTableName.Schema.O != schema {
		return false
	}

	if !exact {
		return (table.asName != "" && table.isSameTableName(table.asName, tableName)) ||
			(table.astTableName != nil && table.isSameTableName(table.astTableName.Name.O, tableName))
	}
	if table.asName != "" {
		return table.isSameTableName(table.asName, tableName)
	}
	if table.astTableName != nil {
		return table.isSameTableName(table.astTableName.Name.O, tableName)
	}
	return false
}

func (table *sqlAbstractTable) isSameTableName(a, b string) bool {
	if !table.lowerTableName {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func (table *sqlAbstractTable) tableName() string {
	if table.asName != "" {
		return table.asName
	}
	if table.astTableName != nil {
		return table.astTableName.Name.O
	}
	return ""
}

// ==============================================================================
// Parse explain result to tables
// ==============================================================================

// AnalyzeExplainToAbstractTable 分析EXPLAIN结果，将explain结果中的块与ast节点对应起来
// 输出成sqlAbstractTable结构
func AnalyzeExplainToAbstractTable(node ast.StmtNode, explainJson ExplainResult) *sqlAbstractTable {

	if node == nil || explainJson.QueryBlock == nil {
		return nil
	}

	// 根据语句类型提取表信息
	switch stmt := node.(type) {
	case *ast.SelectStmt:
		return analyzeSelectStmt(stmt, explainJson.QueryBlock, nil)
	case *ast.DeleteStmt:
		return analyzeDeleteStmt(stmt, explainJson.QueryBlock)
	case *ast.UpdateStmt:
		return analyzeUpdateStmt(stmt, explainJson.QueryBlock)
	case *ast.InsertStmt:
		return analyzeInsertStmt(stmt, explainJson.QueryBlock)
	case *ast.SetOprStmt:
		return analyzeSetOprStmt(stmt, explainJson.QueryBlock)
	}

	return nil
}

// analyzeSelectStmt 分析SELECT语句
func analyzeSelectStmt(stmt *ast.SelectStmt, qb *ExplainQueryBlock, parent *sqlAbstractTable) *sqlAbstractTable {
	return analyzeSelectStmtWithContext(stmt, qb, parent, nil)
}

func newTableFromNode(parent *sqlAbstractTable, node ast.StmtNode) *sqlAbstractTable {

	table := &sqlAbstractTable{
		top:       parent,
		subTables: make([]*sqlAbstractTable, 0),
		whereSubs: make([]*sqlAbstractTable, 0),
		node:      node,
	}
	if parent != nil {
		table.lowerTableName = parent.lowerTableName
	}
	switch stmt := node.(type) {
	case *ast.SelectStmt:
		table.fields = stmt.Fields
		table.ords = stmt.OrderBy
		table.group = stmt.GroupBy
		table.whereExpr = stmt.Where
		table.limit = stmt.Limit
	case *ast.DeleteStmt:
		table.whereExpr = stmt.Where
		table.limit = stmt.Limit
		table.ords = stmt.Order
	case *ast.UpdateStmt:
		table.whereExpr = stmt.Where
		table.limit = stmt.Limit
		table.ords = stmt.Order
	case *ast.InsertStmt:
	case *ast.SetOprStmt:
		table.ords = stmt.OrderBy
		table.limit = stmt.Limit
	}

	return table
}

func newTable(parent *sqlAbstractTable, name *ast.TableName) *sqlAbstractTable {

	tbl := &sqlAbstractTable{
		top:          parent,
		astTableName: name,
		subTables:    make([]*sqlAbstractTable, 0),
		whereSubs:    make([]*sqlAbstractTable, 0),
	}
	if parent != nil {
		tbl.lowerTableName = parent.lowerTableName
	}
	if name != nil {
		for _, hint := range name.IndexHints {
			if len(hint.IndexNames) > 0 && hint.HintScope == ast.HintForScan &&
				(hint.HintType == ast.HintForce || hint.HintType == ast.HintIgnore) {
				tbl.checkHint = true
				break
			}
		}
	}
	return tbl
}

// analyzeSelectStmtWithContext 分析SELECT语句，支持传入父查询的tableAccessMap用于WHERE子查询
func analyzeSelectStmtWithContext(stmt *ast.SelectStmt, qb *ExplainQueryBlock,
	parent *sqlAbstractTable, parentTableAccessMap map[string]*ExplainTableAccess) *sqlAbstractTable {
	result := newTableFromNode(parent, stmt)

	// 提取QueryBlock的cost信息
	if qb != nil && qb.CostInfo != nil {
		result.cost = qb.CostInfo
	}

	tableAccessMap := make(map[string]*ExplainTableAccess)

	// 从QueryBlock收集表访问信息
	if qb != nil {
		// 直接的table访问
		if qb.Table != nil && qb.Table.TableName != "" {
			tableAccessMap[qb.Table.TableName] = qb.Table
		}
		// nested_loop中的表
		for _, item := range qb.NestedLoop {
			if item.Table != nil && item.Table.TableName != "" {
				tableAccessMap[item.Table.TableName] = item.Table
			}
		}

		// 收集EXPLAIN中的所有表访问信息
		// ordering_operation中的表
		if qb.OrderingOperation != nil {
			if qb.OrderingOperation.CostInfo != nil {
				result.cost.SortCost = mustParseFloat(qb.OrderingOperation.CostInfo.SortCost)
			}
			collectFromOrderingOperation(qb.OrderingOperation, tableAccessMap)
		}
		// grouping_operation中的表
		if qb.GroupingOperation != nil {
			collectFromGroupingOperation(qb.GroupingOperation, tableAccessMap)
		}
		// duplicates_removal中的表
		if qb.DuplicatesRemoval != nil {
			collectFromDuplicatesRemoval(qb.DuplicatesRemoval, tableAccessMap)
		}
	}

	// 合并父查询的tableAccessMap（用于semi-join优化的子查询）
	// 即使qb为nil，仍然需要继承父查询的tableAccessMap
	for k, v := range parentTableAccessMap {
		if _, exists := tableAccessMap[k]; !exists {
			tableAccessMap[k] = v
		}
	}

	// 分析FROM子句（即使qb为nil也需要处理，以获取表名和从parentTableAccessMap查找cost）
	if stmt.From != nil && stmt.From.TableRefs != nil {
		analyzeResultSetNode(stmt.From.TableRefs, result, tableAccessMap)
	}

	// 分析WHERE子句中的子查询
	if stmt.Where != nil {
		subqueryStmts := extractSubqueryStmtsFromExpr(stmt.Where)

		// 收集 WHERE 子查询的 QueryBlock（不包括 select_list_subqueries）
		// 1. 从 attached_subqueries 中获取
		// 2. 从 nested_loop 中的 materialized_from_subquery 获取
		// 3. 从 semi-join 优化的表（first_match）获取
		subQueryBlocks := collectWhereSubqueryBlocks(qb)

		// 记录已使用的 ExplainQueryBlock 索引，避免重复分配
		usedIndices := make(map[int]bool)

		for i, subStmt := range subqueryStmts {
			// 优先通过表名匹配查找对应的 QueryBlock（更可靠）
			subQB, matchedIdx := findQueryBlockByTableNameWithIndex(subStmt, subQueryBlocks, tableAccessMap, usedIndices)

			// 标记已使用的索引
			if matchedIdx >= 0 {
				usedIndices[matchedIdx] = true
			}

			// 如果表名匹配失败（可能是多个子查询访问同一个表），回退到索引匹配
			if subQB == nil && i < len(subQueryBlocks) && !usedIndices[i] {
				subQB = subQueryBlocks[i]
				usedIndices[i] = true
			}
			// 递归时传入当前的tableAccessMap，让嵌套子查询能访问祖先的表cost
			subTable := analyzeSelectStmtWithContext(subStmt, subQB, result, tableAccessMap)

			// 尝试从tableAccessMap中查找WHERE子查询表的cost
			// EXISTS/IN子查询经过semi-join优化后，表会出现在祖先查询的nested_loop中
			if subTable.asName != "" {
				if access, ok := tableAccessMap[subTable.asName]; ok && access.CostInfo != nil {
					mergeCostInfo(subTable.cost, access.CostInfo)
				}
			} else if subTable.astTableName != nil {
				if access, ok := tableAccessMap[subTable.astTableName.Name.O]; ok && access.CostInfo != nil {
					mergeCostInfo(subTable.cost, access.CostInfo)
				}
			}

			result.whereSubs = append(result.whereSubs, subTable)
		}
	}

	return result
}

// analyzeDeleteStmt 分析DELETE语句
func analyzeDeleteStmt(stmt *ast.DeleteStmt, qb *ExplainQueryBlock) *sqlAbstractTable {
	result := newTableFromNode(nil, stmt)

	if qb.CostInfo != nil {
		result.cost = qb.CostInfo
	}

	tableAccessMap := collectTableAccesses(qb)

	// DELETE语句的表
	if stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
		analyzeResultSetNode(stmt.TableRefs.TableRefs, result, tableAccessMap)
	}

	return result
}

// analyzeUpdateStmt 分析UPDATE语句
func analyzeUpdateStmt(stmt *ast.UpdateStmt, qb *ExplainQueryBlock) *sqlAbstractTable {
	result := newTableFromNode(nil, stmt)

	if qb.CostInfo != nil {
		result.cost = qb.CostInfo
	}

	tableAccessMap := collectTableAccesses(qb)

	// UPDATE语句的表
	if stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
		analyzeResultSetNode(stmt.TableRefs.TableRefs, result, tableAccessMap)
	}

	return result
}

// analyzeInsertStmt 分析INSERT语句
func analyzeInsertStmt(stmt *ast.InsertStmt, qb *ExplainQueryBlock) *sqlAbstractTable {
	result := newTableFromNode(nil, stmt)

	if qb.CostInfo != nil {
		result.cost = qb.CostInfo
	}

	// INSERT语句的目标表
	if stmt.Table != nil && stmt.Table.TableRefs != nil {
		if tableSource, ok := stmt.Table.TableRefs.Left.(*ast.TableSource); ok {
			if tableName, ok := tableSource.Source.(*ast.TableName); ok {
				result.astTableName = tableName
				if tableSource.AsName.L != "" {
					result.asName = tableSource.AsName.O
				}
			}
		}
	}

	// 从QueryBlock中获取表访问信息
	if qb.Table != nil && qb.Table.TableName != "" {
		result.tableAccess = qb.Table
		if qb.Table.CostInfo != nil {
			mergeCostInfo(result.cost, qb.Table.CostInfo)
		}
	}

	// 处理INSERT ... SELECT的情况
	if stmt.Select != nil {
		if selectStmt, ok := stmt.Select.(*ast.SelectStmt); ok {
			subTable := analyzeSelectStmt(selectStmt, qb, result)
			result.subTables = append(result.subTables, subTable)
		}
	}

	return result
}

// analyzeSetOprStmt 分析UNION/INTERSECT/EXCEPT语句
func analyzeSetOprStmt(stmt *ast.SetOprStmt, qb *ExplainQueryBlock) *sqlAbstractTable {
	result := newTableFromNode(nil, stmt)

	if qb == nil {
		return result
	}

	if qb.CostInfo != nil {
		result.cost = qb.CostInfo
	}

	// 处理UNION的各个SELECT子句
	if stmt.SelectList != nil && len(stmt.SelectList.Selects) > 0 {
		// 获取EXPLAIN中的QuerySpecifications
		var querySpecs []*ExplainUnionQuerySpecification
		if qb.UnionResult != nil && len(qb.UnionResult.QuerySpecifications) > 0 {
			querySpecs = qb.UnionResult.QuerySpecifications
		}

		for i, sel := range stmt.SelectList.Selects {
			// 从节点中提取 SelectStmt
			// 当使用括号包裹时（如 (SELECT ...) UNION (SELECT ...)），
			// 每个元素是 SetOprSelectList 而不是 SelectStmt
			selectStmt := extractSelectStmtFromNode(sel)
			if selectStmt != nil {
				var subQB *ExplainQueryBlock
				if i < len(querySpecs) && querySpecs[i].Explain != nil {
					subQB = querySpecs[i].Explain
				}
				subTable := analyzeSelectStmt(selectStmt, subQB, result)
				result.fieldsSubTables = append(result.fieldsSubTables, subTable)
			}
		}
	}

	return result
}

// extractSelectStmtFromNode 从 AST 节点中提取 SelectStmt
// 处理两种情况：
// 1. 直接是 *ast.SelectStmt（不带括号的 UNION）
// 2. 是 *ast.SetOprSelectList（带括号的 UNION，如 (SELECT ...) UNION (SELECT ...)）
func extractSelectStmtFromNode(node ast.Node) *ast.SelectStmt {
	switch n := node.(type) {
	case *ast.SelectStmt:
		return n
	case *ast.SetOprSelectList:
		// 带括号时，SelectStmt 在 Selects[0] 中
		if len(n.Selects) > 0 {
			if selectStmt, ok := n.Selects[0].(*ast.SelectStmt); ok {
				return selectStmt
			}
		}
	}
	return nil
}

// collectWhereSubqueryBlocks 收集 WHERE 子查询相关的 ExplainQueryBlock
// 只包括：
// 1. attached_subqueries（WHERE 子查询的标准位置）
// 2. first_match 表（semi-join 优化的 EXISTS/IN 子查询）
// 3. <subqueryN> 形式的 materialized_from_subquery（IN 子查询被物化）
// 不包括：
// - select_list_subqueries（SELECT 列表中的标量子查询）
// - 普通别名的 materialized_from_subquery（派生表的物化）
func collectWhereSubqueryBlocks(qb *ExplainQueryBlock) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if qb == nil {
		return result
	}

	// 1. 从 attached_subqueries 中获取（这些是 WHERE 子查询）
	for _, sub := range qb.AttachedSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 2. 从 nested_loop 中获取
	for _, item := range qb.NestedLoop {
		if item.Table != nil {
			// a) semi-join优化：当表有first_match字段时，说明这是一个被优化的EXISTS子查询
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// b) IN 子查询被物化：表名以 <subquery 开头（如 <subquery2>）
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
	}

	// 3. 从 ordering_operation 中获取
	if qb.OrderingOperation != nil {
		result = append(result, collectWhereSubqueryBlocksFromOrdering(qb.OrderingOperation)...)
	}

	// 4. 从 grouping_operation 中获取
	if qb.GroupingOperation != nil {
		result = append(result, collectWhereSubqueryBlocksFromGrouping(qb.GroupingOperation)...)
	}

	// 5. 从 duplicates_removal 中获取
	if qb.DuplicatesRemoval != nil {
		result = append(result, collectWhereSubqueryBlocksFromDuplicates(qb.DuplicatesRemoval)...)
	}

	return result
}

// collectWhereSubqueryBlocksFromOrdering 从 OrderingOperation 收集 WHERE 子查询 ExplainQueryBlock
// 收集 first_match 表和 <subqueryN> 形式的物化子查询
func collectWhereSubqueryBlocksFromOrdering(op *ExplainOrderingOperation) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if op == nil {
		return result
	}

	for _, item := range op.NestedLoop {
		if item.Table != nil {
			// first_match 表
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// <subqueryN> 形式的物化子查询
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectWhereSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// collectWhereSubqueryBlocksFromGrouping 从 GroupingOperation 收集 WHERE 子查询 ExplainQueryBlock
// 收集 first_match 表和 <subqueryN> 形式的物化子查询
func collectWhereSubqueryBlocksFromGrouping(op *ExplainGroupingOperation) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if op == nil {
		return result
	}

	for _, item := range op.NestedLoop {
		if item.Table != nil {
			// first_match 表
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// <subqueryN> 形式的物化子查询
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectWhereSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// collectWhereSubqueryBlocksFromDuplicates 从 DuplicatesRemoval 收集 WHERE 子查询 ExplainQueryBlock
// 收集 first_match 表和 <subqueryN> 形式的物化子查询
func collectWhereSubqueryBlocksFromDuplicates(dr *ExplainDuplicatesRemoval) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if dr == nil {
		return result
	}

	for _, item := range dr.NestedLoop {
		if item.Table != nil {
			// first_match 表
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
			// <subqueryN> 形式的物化子查询
			if strings.HasPrefix(item.Table.TableName, "<subquery") && item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectWhereSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// findQueryBlockByTableNameWithIndex 根据子查询中的表名查找对应的 ExplainQueryBlock
// 返回匹配的 ExplainQueryBlock 和其在 subQueryBlocks 中的索引（-1 表示从 tableAccessMap 创建的虚拟 QueryBlock）
// usedIndices 用于排除已被使用的索引，避免重复分配
func findQueryBlockByTableNameWithIndex(subStmt *ast.SelectStmt, subQueryBlocks []*ExplainQueryBlock, tableAccessMap map[string]*ExplainTableAccess, usedIndices map[int]bool) (*ExplainQueryBlock, int) {
	if subStmt == nil || subStmt.From == nil || subStmt.From.TableRefs == nil {
		return nil, -1
	}

	// 提取子查询中的表名和别名
	tableName, asName := extractTableNameFromResultSet(subStmt.From.TableRefs)
	if tableName == "" && asName == "" {
		return nil, -1
	}

	// 优先使用别名匹配
	lookupName := asName
	if lookupName == "" {
		lookupName = tableName
	}

	// 首先检查 subQueryBlocks 中是否有匹配的表（跳过已使用的索引）
	for i, qb := range subQueryBlocks {
		if usedIndices[i] {
			continue
		}
		if qb != nil && qb.Table != nil && qb.Table.TableName == lookupName {
			return qb, i
		}
	}

	// 然后从 tableAccessMap 中查找
	if access, ok := tableAccessMap[lookupName]; ok {
		// 创建一个虚拟的 QueryBlock，只包含表的 cost 信息
		virtualQB := &ExplainQueryBlock{
			Table: access,
		}
		if access.CostInfo != nil {
			virtualQB.CostInfo = access.CostInfo
		}
		return virtualQB, -1
	}

	return nil, -1
}

// extractTableNameFromResultSet 从 ResultSetNode 中提取表名和别名
func extractTableNameFromResultSet(node ast.ResultSetNode) (tableName string, asName string) {
	if node == nil {
		return "", ""
	}

	switch n := node.(type) {
	case *ast.Join:
		// 对于 JOIN，只取左边第一个表
		if n.Right != nil {
			return extractTableNameFromResultSet(n.Left)
		}
		return extractTableNameFromResultSet(n.Left)
	case *ast.TableSource:
		if tn, ok := n.Source.(*ast.TableName); ok {
			tableName = tn.Name.O
			if n.AsName.L != "" {
				asName = n.AsName.O
			}
			return tableName, asName
		}
	}
	return "", ""
}

// collectSubqueryBlocks 收集QueryBlock中所有子查询的QueryBlock
// 从多个位置收集：attached_subqueries, select_list_subqueries, materialized_from_subquery, semi-join优化的表等
func collectSubqueryBlocks(qb *ExplainQueryBlock) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if qb == nil {
		return result
	}

	// 1. 从 attached_subqueries 中获取
	for _, sub := range qb.AttachedSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 2. 从 select_list_subqueries 中获取
	for _, sub := range qb.SelectListSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 3. 从 nested_loop 中处理两种情况:
	//    a) materialized_from_subquery - 物化子查询
	//    b) first_match - semi-join优化的EXISTS/IN子查询
	for _, item := range qb.NestedLoop {
		if item.Table != nil {
			// a) 物化子查询
			if item.Table.MaterializedFromSubquery != nil {
				if item.Table.MaterializedFromSubquery.Explain != nil {
					result = append(result, item.Table.MaterializedFromSubquery.Explain)
				}
			}
			// b) semi-join优化：当表有first_match字段时，说明这是一个被优化的EXISTS子查询
			// 为它创建一个虚拟的QueryBlock，包含表的cost信息
			if item.Table.FirstMatch != "" {
				virtualQB := &ExplainQueryBlock{
					Table: item.Table,
				}
				if item.Table.CostInfo != nil {
					virtualQB.CostInfo = item.Table.CostInfo
				}
				result = append(result, virtualQB)
			}
		}
	}

	// 4. 从直接的 table 中的 materialized_from_subquery 获取
	if qb.Table != nil && qb.Table.MaterializedFromSubquery != nil {
		if qb.Table.MaterializedFromSubquery.Explain != nil {
			result = append(result, qb.Table.MaterializedFromSubquery.Explain)
		}
	}

	// 5. 从 ordering_operation 中获取
	if qb.OrderingOperation != nil {
		result = append(result, collectSubqueryBlocksFromOrdering(qb.OrderingOperation)...)
	}

	// 6. 从 grouping_operation 中获取
	if qb.GroupingOperation != nil {
		result = append(result, collectSubqueryBlocksFromGrouping(qb.GroupingOperation)...)
	}

	// 7. 从 duplicates_removal 中获取
	if qb.DuplicatesRemoval != nil {
		result = append(result, collectSubqueryBlocksFromDuplicates(qb.DuplicatesRemoval)...)
	}

	return result
}

// collectSubqueryBlocksFromOrdering 从 OrderingOperation 收集子查询 ExplainQueryBlock
func collectSubqueryBlocksFromOrdering(op *ExplainOrderingOperation) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if op == nil {
		return result
	}

	// 1. SELECT 列表中的子查询
	for _, sub := range op.SelectListSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 2. 来自 materialized_from_subquery 的子查询
	if op.Table != nil && op.Table.MaterializedFromSubquery != nil {
		if op.Table.MaterializedFromSubquery.Explain != nil {
			result = append(result, op.Table.MaterializedFromSubquery.Explain)
		}
	}

	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.MaterializedFromSubquery != nil {
			if item.Table.MaterializedFromSubquery.Explain != nil {
				result = append(result, item.Table.MaterializedFromSubquery.Explain)
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// collectSubqueryBlocksFromGrouping 从 GroupingOperation 收集子查询 ExplainQueryBlock
func collectSubqueryBlocksFromGrouping(op *ExplainGroupingOperation) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if op == nil {
		return result
	}

	// 1. SELECT 列表中的子查询
	for _, sub := range op.SelectListSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 2. 来自 materialized_from_subquery 的子查询
	if op.Table != nil && op.Table.MaterializedFromSubquery != nil {
		if op.Table.MaterializedFromSubquery.Explain != nil {
			result = append(result, op.Table.MaterializedFromSubquery.Explain)
		}
	}

	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.MaterializedFromSubquery != nil {
			if item.Table.MaterializedFromSubquery.Explain != nil {
				result = append(result, item.Table.MaterializedFromSubquery.Explain)
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// collectSubqueryBlocksFromDuplicates 从 DuplicatesRemoval 收集子查询 ExplainQueryBlock
func collectSubqueryBlocksFromDuplicates(dr *ExplainDuplicatesRemoval) []*ExplainQueryBlock {
	var result []*ExplainQueryBlock
	if dr == nil {
		return result
	}

	// 1. SELECT 列表中的子查询
	for _, sub := range dr.SelectListSubqueries {
		if sub.Explain != nil {
			result = append(result, sub.Explain)
		}
	}

	// 2. 来自 materialized_from_subquery 的子查询
	if dr.Table != nil && dr.Table.MaterializedFromSubquery != nil {
		if dr.Table.MaterializedFromSubquery.Explain != nil {
			result = append(result, dr.Table.MaterializedFromSubquery.Explain)
		}
	}

	for _, item := range dr.NestedLoop {
		if item.Table != nil && item.Table.MaterializedFromSubquery != nil {
			if item.Table.MaterializedFromSubquery.Explain != nil {
				result = append(result, item.Table.MaterializedFromSubquery.Explain)
			}
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			result = append(result, collectSubqueryBlocksFromDuplicates(item.DuplicatesRemoval)...)
		}
	}

	return result
}

// mergeCostInfo 合并cost信息，将source中非空的字段合并到target中
// 不覆盖target中已有的值
func mergeCostInfo(target *ExplainCostInfo, source *ExplainCostInfo) {
	if source == nil {
		return
	}
	if target.QueryCost == 0 && source.QueryCost != 0 {
		target.QueryCost = source.QueryCost
	}
	if target.ReadCost == 0 && source.ReadCost != 0 {
		target.ReadCost = source.ReadCost
	}
	if target.EvalCost == 0 && source.EvalCost != 0 {
		target.EvalCost = source.EvalCost
	}
	if target.PrefixCost == 0 && source.PrefixCost != 0 {
		target.PrefixCost = source.PrefixCost
	}
	if target.DataReadPerJoin == "" && source.DataReadPerJoin != "" {
		target.DataReadPerJoin = source.DataReadPerJoin
	}
	if target.SortCost == 0 && source.SortCost != 0 {
		target.SortCost = source.SortCost
	}
}

// collectTableAccesses 收集QueryBlock中所有表访问信息
func collectTableAccesses(qb *ExplainQueryBlock) map[string]*ExplainTableAccess {
	result := make(map[string]*ExplainTableAccess)
	if qb == nil {
		return result
	}

	// 直接的table访问
	if qb.Table != nil && qb.Table.TableName != "" {
		result[qb.Table.TableName] = qb.Table
	}

	// nested_loop中的表
	for _, item := range qb.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			result[item.Table.TableName] = item.Table
		}
	}

	// ordering_operation中的表
	if qb.OrderingOperation != nil {
		collectFromOrderingOperation(qb.OrderingOperation, result)
	}

	// grouping_operation中的表
	if qb.GroupingOperation != nil {
		collectFromGroupingOperation(qb.GroupingOperation, result)
	}

	// duplicates_removal中的表
	if qb.DuplicatesRemoval != nil {
		collectFromDuplicatesRemoval(qb.DuplicatesRemoval, result)
	}

	return result
}

// collectFromOrderingOperation 从OrderingOperation收集表访问信息
func collectFromOrderingOperation(op *ExplainOrderingOperation, result map[string]*ExplainTableAccess) {
	if op.Table != nil && op.Table.TableName != "" {
		result[op.Table.TableName] = op.Table
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			result[item.Table.TableName] = item.Table
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemoval(item.DuplicatesRemoval, result)
		}
	}
	if op.GroupingOperation != nil {
		collectFromGroupingOperation(op.GroupingOperation, result)
	}
	if op.DuplicatesRemoval != nil {
		collectFromDuplicatesRemoval(op.DuplicatesRemoval, result)
	}
}

// collectFromGroupingOperation 从GroupingOperation收集表访问信息
func collectFromGroupingOperation(op *ExplainGroupingOperation, result map[string]*ExplainTableAccess) {
	if op.Table != nil && op.Table.TableName != "" {
		result[op.Table.TableName] = op.Table
	}
	for _, item := range op.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			result[item.Table.TableName] = item.Table
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemoval(item.DuplicatesRemoval, result)
		}
	}
}

// collectFromDuplicatesRemoval 从DuplicatesRemoval收集表访问信息
func collectFromDuplicatesRemoval(dr *ExplainDuplicatesRemoval, result map[string]*ExplainTableAccess) {
	if dr.Table != nil && dr.Table.TableName != "" {
		result[dr.Table.TableName] = dr.Table
	}
	for _, item := range dr.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			result[item.Table.TableName] = item.Table
		}
		// 递归处理嵌套在 NestedLoopItem 中的 DuplicatesRemoval
		if item.DuplicatesRemoval != nil {
			collectFromDuplicatesRemoval(item.DuplicatesRemoval, result)
		}
	}
}

// collectTableAccessesIntoMap 从QueryBlock收集表访问信息到指定的map中
func collectTableAccessesIntoMap(qb *ExplainQueryBlock, result map[string]*ExplainTableAccess) {
	if qb == nil {
		return
	}

	// 直接的table访问
	if qb.Table != nil && qb.Table.TableName != "" {
		result[qb.Table.TableName] = qb.Table
	}

	// nested_loop中的表
	for _, item := range qb.NestedLoop {
		if item.Table != nil && item.Table.TableName != "" {
			result[item.Table.TableName] = item.Table
		}
	}

	// ordering_operation中的表
	if qb.OrderingOperation != nil {
		collectFromOrderingOperation(qb.OrderingOperation, result)
	}

	// grouping_operation中的表
	if qb.GroupingOperation != nil {
		collectFromGroupingOperation(qb.GroupingOperation, result)
	}

	// duplicates_removal中的表
	if qb.DuplicatesRemoval != nil {
		collectFromDuplicatesRemoval(qb.DuplicatesRemoval, result)
	}
}

// analyzeResultSetNode 分析ResultSetNode（处理JOIN和表）
func analyzeResultSetNode(node ast.ResultSetNode, parent *sqlAbstractTable, tableAccessMap map[string]*ExplainTableAccess) {
	if node == nil {
		return
	}

	switch n := node.(type) {
	case *ast.Join:
		// 处理JOIN
		if n.Right != nil {
			// 这是一个JOIN操作
			// 处理左边
			leftTable := newTable(parent, nil)
			analyzeResultSetNode(n.Left, leftTable, tableAccessMap)

			// 处理右边
			rightTable := newTable(parent, nil)
			analyzeResultSetNode(n.Right, rightTable, tableAccessMap)
			parent.joinOn = n.On

			// 将左右子表添加到父节点
			if leftTable.astTableName != nil || len(leftTable.subTables) > 0 {
				parent.subTables = append(parent.subTables, leftTable)
			}
			if rightTable.astTableName != nil || len(rightTable.subTables) > 0 {
				parent.subTables = append(parent.subTables, rightTable)
			}
			if n.Using != nil {
				parent.using = n.Using
			}
		} else {
			// 只有左边，没有JOIN
			analyzeResultSetNode(n.Left, parent, tableAccessMap)
		}

	case *ast.TableSource:
		if tableName, ok := n.Source.(*ast.TableName); ok {
			// 真实表
			tableNode := newTable(parent, tableName)
			if n.AsName.L != "" {
				tableNode.asName = n.AsName.O
			}

			// 匹配EXPLAIN中的表访问信息
			// EXPLAIN JSON中可能使用别名或表名，需要同时检查
			var access *ExplainTableAccess
			// 优先使用别名匹配（EXPLAIN通常使用别名）
			if tableNode.asName != "" {
				access = tableAccessMap[tableNode.asName]
			}
			// 如果别名没有匹配到，尝试使用表名
			if access == nil {
				access = tableAccessMap[tableName.Name.O]
			}
			if access != nil {
				tableNode.tableAccess = access
				if access.CostInfo != nil {
					tableNode.cost = access.CostInfo
				}
			}

			// 如果父节点没有astTableName，则设置为第一个表
			if parent.astTableName == nil && len(parent.subTables) == 0 {
				parent.astTableName = tableNode.astTableName
				parent.asName = tableNode.asName
				parent.tableAccess = tableNode.tableAccess
				// 合并cost信息：保留查询级别的cost，补充表级别的cost
				mergeCostInfo(parent.cost, tableNode.cost)
			} else {
				parent.subTables = append(parent.subTables, tableNode)
			}

		} else if selectStmt, ok := n.Source.(*ast.SelectStmt); ok {
			// 子查询作为表（派生表）
			subTable := newTableFromNode(parent, selectStmt)
			if n.AsName.L != "" {
				subTable.asName = n.AsName.O
			}

			// 查找派生表的cost信息
			// EXPLAIN JSON中派生表使用别名作为table_name
			var derivedAccess *ExplainTableAccess
			if subTable.asName != "" {
				derivedAccess = tableAccessMap[subTable.asName]
			}
			if derivedAccess != nil {
				subTable.tableAccess = derivedAccess
				if derivedAccess.CostInfo != nil {
					subTable.cost = derivedAccess.CostInfo
				}
			}

			// 为派生表内部的表创建新的tableAccessMap
			// 从 materialized_from_subquery 中获取内部表的cost
			subTableAccessMap := make(map[string]*ExplainTableAccess)
			if derivedAccess != nil && derivedAccess.MaterializedFromSubquery != nil {
				mfs := derivedAccess.MaterializedFromSubquery
				if mfs.Explain != nil {
					// 收集派生表内部的表访问信息
					collectTableAccessesIntoMap(mfs.Explain, subTableAccessMap)
				}
			}

			// 如果派生表被优化器消除（derived table merging），则继承外层的tableAccessMap
			// 这样派生表内部的表和子查询能够找到正确的cost信息
			if len(subTableAccessMap) == 0 {
				for k, v := range tableAccessMap {
					subTableAccessMap[k] = v
				}
			}

			// 递归分析子查询中的表，使用派生表内部的tableAccessMap
			if selectStmt.From != nil && selectStmt.From.TableRefs != nil {
				analyzeResultSetNode(selectStmt.From.TableRefs, subTable, subTableAccessMap)
			}

			// 分析派生表内部的WHERE子句中的子查询
			if selectStmt.Where != nil {
				subqueryStmts := extractSubqueryStmtsFromExpr(selectStmt.Where)

				// 收集派生表内部WHERE子查询的QueryBlock
				// 优先从derivedAccess的MaterializedFromSubquery获取
				var subQueryBlocks []*ExplainQueryBlock
				if derivedAccess != nil && derivedAccess.MaterializedFromSubquery != nil {
					mfs := derivedAccess.MaterializedFromSubquery
					if mfs.Explain != nil {
						subQueryBlocks = collectWhereSubqueryBlocks(mfs.Explain)
					}
				}

				// 如果derivedAccess为nil（派生表被优化器消除），从subTableAccessMap中查找物化子查询
				if len(subQueryBlocks) == 0 {
					for _, access := range subTableAccessMap {
						if access.MaterializedFromSubquery != nil && access.MaterializedFromSubquery.Explain != nil {
							subQueryBlocks = append(subQueryBlocks, access.MaterializedFromSubquery.Explain)
						}
					}
				}

				usedIndices := make(map[int]bool)

				for i, subStmt := range subqueryStmts {
					// 优先通过表名匹配查找对应的QueryBlock
					subQB, matchedIdx := findQueryBlockByTableNameWithIndex(subStmt, subQueryBlocks, subTableAccessMap, usedIndices)

					if matchedIdx >= 0 {
						usedIndices[matchedIdx] = true
					}

					if subQB == nil && i < len(subQueryBlocks) && !usedIndices[i] {
						subQB = subQueryBlocks[i]
						usedIndices[i] = true
					}

					// 递归分析派生表内部的WHERE子查询
					innerSubTable := analyzeSelectStmtWithContext(subStmt, subQB, subTable, subTableAccessMap)

					// 尝试从subTableAccessMap中查找子查询表的cost
					if innerSubTable.asName != "" {
						if access, ok := subTableAccessMap[innerSubTable.asName]; ok && access.CostInfo != nil {
							mergeCostInfo(innerSubTable.cost, access.CostInfo)
						}
					} else if innerSubTable.astTableName != nil {
						if access, ok := subTableAccessMap[innerSubTable.astTableName.Name.O]; ok && access.CostInfo != nil {
							mergeCostInfo(innerSubTable.cost, access.CostInfo)
						}
					}

					subTable.whereSubs = append(subTable.whereSubs, innerSubTable)
				}
			}

			parent.subTables = append(parent.subTables, subTable)

		} else if setOprStmt, ok := n.Source.(*ast.SetOprStmt); ok {
			// UNION/INTERSECT/EXCEPT 子查询作为表（派生表）
			// @TODO 应该走analyzeSelectStmtWithContext逻辑
			subTable := newTableFromNode(parent, setOprStmt)
			if n.AsName.L != "" {
				subTable.asName = n.AsName.O
			}

			// 查找派生表的cost信息
			var derivedAccess *ExplainTableAccess
			if subTable.asName != "" {
				derivedAccess = tableAccessMap[subTable.asName]
			}
			if derivedAccess != nil {
				subTable.tableAccess = derivedAccess
				if derivedAccess.CostInfo != nil {
					subTable.cost = derivedAccess.CostInfo
				}
			}

			// 获取UNION内部各个SELECT的QueryBlock
			var querySpecs []*ExplainUnionQuerySpecification
			if derivedAccess != nil && derivedAccess.MaterializedFromSubquery != nil {
				mfs := derivedAccess.MaterializedFromSubquery
				if mfs.Explain != nil && mfs.Explain.UnionResult != nil {
					querySpecs = mfs.Explain.UnionResult.QuerySpecifications
				}
			}

			// 递归分析UNION中的各个SELECT语句
			if setOprStmt.SelectList != nil {
				for i, sel := range setOprStmt.SelectList.Selects {
					if selectStmt, ok := sel.(*ast.SelectStmt); ok {
						// 获取对应的QueryBlock
						var subQB *ExplainQueryBlock
						if i < len(querySpecs) && querySpecs[i].Explain != nil {
							subQB = querySpecs[i].Explain
						}

						// 为每个SELECT创建tableAccessMap
						subTableAccessMap := make(map[string]*ExplainTableAccess)
						if subQB != nil {
							collectTableAccessesIntoMap(subQB, subTableAccessMap)
						}

						unionSelectTable := newTableFromNode(subTable, selectStmt)
						if subQB != nil && subQB.CostInfo != nil {
							unionSelectTable.cost = subQB.CostInfo
						}

						// 递归分析SELECT中的表
						if selectStmt.From != nil && selectStmt.From.TableRefs != nil {
							analyzeResultSetNode(selectStmt.From.TableRefs, unionSelectTable, subTableAccessMap)
						}
						subTable.fieldsSubTables = append(subTable.fieldsSubTables, unionSelectTable)
					}
				}
			}
			parent.subTables = append(parent.subTables, subTable)
		}
	}
}

// extractSubqueryStmtsFromExpr 从表达式中提取子查询语句
func extractSubqueryStmtsFromExpr(expr ast.ExprNode) []*ast.SelectStmt {
	var result []*ast.SelectStmt
	if expr == nil {
		return result
	}

	switch e := expr.(type) {
	case *ast.SubqueryExpr:
		if selectStmt, ok := e.Query.(*ast.SelectStmt); ok {
			result = append(result, selectStmt)
		}
	case *ast.BinaryOperationExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.L)...)
		result = append(result, extractSubqueryStmtsFromExpr(e.R)...)
	case *ast.UnaryOperationExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.V)...)
	case *ast.PatternInExpr:
		if e.Sel != nil {
			result = append(result, extractSubqueryStmtsFromExpr(e.Sel)...)
		}
		for _, item := range e.List {
			result = append(result, extractSubqueryStmtsFromExpr(item)...)
		}
	case *ast.ExistsSubqueryExpr:
		if e.Sel != nil {
			result = append(result, extractSubqueryStmtsFromExpr(e.Sel)...)
		}
	case *ast.CompareSubqueryExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.L)...)
		if e.R != nil {
			result = append(result, extractSubqueryStmtsFromExpr(e.R)...)
		}
	case *ast.ParenthesesExpr:
		result = append(result, extractSubqueryStmtsFromExpr(e.Expr)...)
	}

	return result
}

func (tc *sqlAbstractTable) newTableExprCol(col *ast.ColumnName, tp tableExprColOpType) *tableExprColExpr {
	tn := col.Table.O
	if tc.lowerTableName {
		tn = strings.ToLower(tn)
	}
	return &tableExprColExpr{Column: col,
		Schema: col.Schema.O,
		Table:  tn,
		tp:     tp,
		Col:    col.Name.O}
}
