package explain

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/parser"
)

// PushdownChecker 下推条件检查器
type PushdownChecker struct{}

// NewPushdownChecker 创建下推检查器
func NewPushdownChecker() *PushdownChecker {
	return &PushdownChecker{}
}

// pushdown: Push WHERE expressions to inner layers (optimization strategy).
// Note: This is a reference implementation; actual database pushdown may vary based on engine capabilities.
//
// --- Constraints & Scenarios where pushdown is restricted ---
//
// 1. Operators & Functions (算子与函数限制):
//    - Aggregations: GROUP BY, HAVING, or aggregate functions (SUM, COUNT, etc.).
//    - Deduplication: DISTINCT.
//    - Result Limits: LIMIT / OFFSET.
//    - Analytics: Window Functions (OVER clause).
//    - Set Operations: UNION, INTERSECT, EXCEPT, or CTEs.
//    - Complex Logic: Non-deterministic functions, UDFs, or Correlated Subqueries.
//
// 2. Join Types & Null-rejection (连接类型与空值拒绝):
//    - LEFT JOIN: Conditions on the right table cannot be pushed unless they are NULL-rejected.
//    - RIGHT JOIN: Conditions on the left table cannot be pushed unless they are NULL-rejected.
//
// 3. Column & Expression Mapping (字段与表达式归属):
//    - All fields in WHERE must exist in the sub-layer's projection and map directly to source columns.
//    - Computed columns (e.g., WHERE a+b > 10) or implicit type conversions usually prevent pushdown.
//    - Cross-table column operations are generally restricted.

func (c *PushdownChecker) CanPushdownWhere(parent, child *VirtualTable, field *VirtualField) bool {
	if parent == nil || child == nil || field == nil {
		return false
	}

	// 子表有阻止下推的标志，不能下推
	if child.BlockPushdown != VBlockNone {
		return false
	}

	// 子表是 UNION，不能下推
	if child.Type == VTableUnion {
		return false
	}

	// LEFT JOIN 的右表，不能下推非 NULL-rejected 条件
	if parent.JoinInfo != nil && parent.JoinInfo.JoinType == parser.LeftJoin {
		if parent.IsRightChild(child) && !c.isNullRejected(field) {
			return false
		}
	}

	// RIGHT JOIN 的左表，不能下推非 NULL-rejected 条件
	if parent.JoinInfo != nil && parent.JoinInfo.JoinType == parser.RightJoin {
		if parent.IsLeftChild(child) && !c.isNullRejected(field) {
			return false
		}
	}

	// 字段必须属于该子表
	if !c.fieldBelongsToTable(field, child) {
		return false
	}

	return true
}

// CanPushdownJoin 判断 JOIN 条件是否可下推到子表
//
// 下推规则：
//  1. INNER JOIN 的条件可以下推到任意一侧
//  2. CROSS JOIN 的条件可以下推
//  3. OUTER JOIN（LEFT/RIGHT）的条件一般不能下推
func (c *PushdownChecker) CanPushdownJoin(parent, child *VirtualTable, field *VirtualField) bool {
	if parent == nil || child == nil || field == nil {
		return false
	}

	// 子表有阻止下推标志，不能下推
	if child.BlockPushdown != VBlockNone {
		return false
	}

	// 子表是 UNION，不能下推
	if child.Type == VTableUnion {
		return false
	}

	// 检查 JOIN 类型
	if parent.JoinInfo == nil {
		return false
	}

	switch parent.JoinInfo.JoinType {
	case parser.CrossJoin:
		// CROSS JOIN 可以下推
		return c.fieldBelongsToTable(field, child)

	case parser.LeftJoin:
		// LEFT JOIN：只能下推到左表
		if parent.IsLeftChild(child) {
			return c.fieldBelongsToTable(field, child)
		}
		return false

	case parser.RightJoin:
		// RIGHT JOIN：只能下推到右表
		if parent.IsRightChild(child) {
			return c.fieldBelongsToTable(field, child)
		}
		return false

	default:
		// 默认视为 INNER JOIN，可以下推到任意一侧
		return c.fieldBelongsToTable(field, child)
	}
}

// isNullRejected 检查条件是否是 NULL-rejected
// NULL-rejected 条件：当该列为 NULL 时条件必为 FALSE
// 例如：col = 1, col > 0, col IN (1,2,3)
// 非 NULL-rejected 例如：col IS NULL, col IS NOT NULL, COALESCE(col, 0) = 0
func (c *PushdownChecker) isNullRejected(field *VirtualField) bool {
	if field == nil || field.Expr == nil {
		// 简单列引用，假设是 NULL-rejected
		return true
	}

	return c.isExprNullRejected(field.Expr)
}

// isExprNullRejected 检查表达式是否是 NULL-rejected
func (c *PushdownChecker) isExprNullRejected(expr parser.ExprNode) bool {
	if expr == nil {
		return true
	}

	switch e := expr.(type) {
	case *parser.BinaryOperationExpr:
		switch e.Op {
		case parser.OpEQ, parser.OpNE, parser.OpGT, parser.OpGE, parser.OpLT, parser.OpLE:
			// 比较操作符：col = value 是 NULL-rejected
			return true
		case parser.OpLogicAnd:
			// AND：任意一侧是 NULL-rejected 即可
			return c.isExprNullRejected(e.L) || c.isExprNullRejected(e.R)
		case parser.OpLogicOr:
			// OR：两侧都必须是 NULL-rejected
			return c.isExprNullRejected(e.L) && c.isExprNullRejected(e.R)
		}

	case *parser.PatternInExpr:
		// col IN (...) 是 NULL-rejected（除非 NOT IN）
		return !e.Not

	case *parser.BetweenExpr:
		// col BETWEEN ... 是 NULL-rejected（除非 NOT BETWEEN）
		return !e.Not

	case *parser.PatternLikeOrIlikeExpr:
		// col LIKE ... 是 NULL-rejected（除非 NOT LIKE）
		return !e.Not

	case *parser.IsNullExpr:
		// col IS NULL 不是 NULL-rejected
		// col IS NOT NULL 也不是 NULL-rejected（从下推角度看）
		return false

	case *parser.ParenthesesExpr:
		return c.isExprNullRejected(e.Expr)

	case *parser.FuncCallExpr:
		// 函数调用，保守起见认为不是 NULL-rejected
		// 除非是一些特殊函数
		return false

	case *parser.ColumnNameExpr:
		// 单独的列引用，认为是 NULL-rejected
		return true
	}

	// 默认保守处理，认为不是 NULL-rejected
	return false
}

// fieldBelongsToTable 检查字段是否属于指定的虚拟表
func (c *PushdownChecker) fieldBelongsToTable(field *VirtualField, table *VirtualTable) bool {
	if field == nil || table == nil {
		return false
	}

	fieldTable := field.Table()
	if fieldTable == "" {
		// 没有表名，无法确定归属
		return false
	}

	// 检查是否匹配表名或别名
	if table.IsTable(fieldTable) {
		return true
	}

	// 检查子表
	for _, child := range table.Children {
		if c.fieldBelongsToTable(field, child) {
			return true
		}
	}

	return false
}

// ComputePushdown distributes predicates within each query block. Expression
// subqueries are visited independently, never as destinations for outer filters.
func (c *PushdownChecker) ComputePushdown(vt *VirtualTable) {
	if vt == nil {
		return
	}

	c.pushdownWhereFields(vt)
	for _, definition := range vt.CTEDefs {
		c.ComputePushdown(definition)
	}
	for _, child := range vt.Children {
		c.ComputePushdown(child)
	}
	for _, subquery := range vt.SelectSubs {
		c.ComputePushdown(subquery)
	}
	for _, subquery := range vt.WhereSubs {
		c.ComputePushdown(subquery)
	}
}

// pushdownWhereFields 下推 WHERE 条件字段
func (c *PushdownChecker) pushdownWhereFields(vt *VirtualTable) {
	if vt.WhereDNF == nil || len(vt.WhereDNF.Conjuncts) == 0 {
		return
	}

	// 下推 WhereDNF
	c.pushdownWhereDNF(vt)
}

// pushdownWhereDNF 下推 WHERE 条件的 DNF 表示
func (c *PushdownChecker) pushdownWhereDNF(vt *VirtualTable) {
	if vt.WhereDNF == nil || len(vt.WhereDNF.Conjuncts) == 0 {
		return
	}

	dnf := vt.WhereDNF.Clone()

	// update
	// select u.age as a from () whereExpr a > 10

	for _, conj := range dnf.Conjuncts {
		for _, cond := range conj.OpConditions.Data() {
			// select * from users u where u.age > 10 : u.age => age
			if cond.TableL == vt.GetAsNameL() || cond.TableL == vt.GetRealNameL() {
				cond.TableL = ""
			}
			col := vt.SelectFields.GetCol("", cond.TableL, cond.ColumnL)
			if col != nil {
				// u.age as a ... a > 10;  `a > 10`` => `u.age > 10`
				if col.Alias() != "" { // a => age
					cond.ColumnL = col.Name()
				}
			}
		}
	}

	// @TODO refer to pushdownJoinFields
	// join on, using
	// for _, joinOn := range vt.JoinFields.All() {
	// 	vt.WhereDNF.AppendCondition(&OpCondition{
	// 		SchemaL: joinOn.Schema(),
	// 		TableL: joinOn.Table(),
	// 		ColumnL: joinOn.Name(),
	// 		Op: ,
	// 	})
	// }

	// 为每个子表收集可下推的条件
	for _, child := range vt.Children {
		// 检查子表是否允许下推
		if child.BlockPushdown != VBlockNone || child.Type == VTableUnion {
			continue
		}

		// 检查 JOIN 类型限制
		canPush, needNullRejectedCheck := c.canPushdownToChild(vt, child)
		if !canPush {
			continue
		}

		// 为子表构建下推的 DNF
		pushedDNF := c.buildPushedDNFForChild(child, dnf, needNullRejectedCheck)
		if pushedDNF != nil && len(pushedDNF.Conjuncts) > 0 {
			// 合并到子表的 WhereDNF
			if child.WhereDNF == nil {
				child.WhereDNF = pushedDNF
			} else {
				// 使用 AND 合并：笛卡尔积
				child.WhereDNF = c.mergeDNFWithAnd(child.WhereDNF, pushedDNF)
			}
		}
	}
}

// canPushdownToChild 检查是否可以下推到子表（考虑 JOIN 类型）
// 返回值: canPush, needNullRejectedCheck
// - canPush: 是否可以下推
// - needNullRejectedCheck: 是否需要检查 NULL-rejected 条件
func (c *PushdownChecker) canPushdownToChild(parent, child *VirtualTable) (canPush bool, needNullRejectedCheck bool) {
	if parent.JoinInfo == nil {
		return true, false
	}

	switch parent.JoinInfo.JoinType {
	case parser.LeftJoin:
		if parent.IsLeftChild(child) {
			// LEFT JOIN 左表：可以无条件下推
			return true, false
		}
		// LEFT JOIN 右表：只能下推 NULL-rejected 条件
		return true, true

	case parser.RightJoin:
		if parent.IsRightChild(child) {
			// RIGHT JOIN 右表：可以无条件下推
			return true, false
		}
		// RIGHT JOIN 左表：只能下推 NULL-rejected 条件
		return true, true

	default:
		// INNER JOIN / CROSS JOIN：可以下推到任意子表
		return true, false
	}
}

// buildPushedDNFForChild 为子表构建下推的 DNF
// needNullRejectedCheck: 是否需要检查 NULL-rejected（LEFT JOIN 右表/RIGHT JOIN 左表）
func (c *PushdownChecker) buildPushedDNFForChild(child *VirtualTable,
	dnf *DNFResult, needNullRejectedCheck bool) *DNFResult {
	if child == nil {
		return nil
	}

	pushedConjuncts := make([]*Conjunct, 0)

	for _, conj := range dnf.Conjuncts {
		pushedConj := c.buildPushedConjunctForChild(conj, child, needNullRejectedCheck)
		// Projecting an OR arm without a local restriction yields TRUE.
		// Dropping that arm would strengthen the predicate and lose rows.
		if pushedConj == nil || c.isEmptyConjunct(pushedConj) {
			return nil
		}
		pushedConjuncts = append(pushedConjuncts, pushedConj)
	}

	if len(pushedConjuncts) == 0 {
		return nil
	}

	return &DNFResult{
		Conjuncts:   pushedConjuncts,
		IsSimpleAnd: len(pushedConjuncts) == 1,
		Overflow:    dnf.Overflow,
	}
}

// buildPushedConjunctForChild 为子表构建下推的 Conjunct
// needNullRejectedCheck: 是否需要检查 NULL-rejected（LEFT JOIN 右表/RIGHT JOIN 左表）
func (c *PushdownChecker) buildPushedConjunctForChild(conj *Conjunct, child *VirtualTable, needNullRejectedCheck bool) *Conjunct {
	if conj == nil {
		return nil
	}

	pushed := NewConjunct()

	for _, cond := range conj.OpConditions.Data() {
		switch cond.Code {
		// 下推等值条件（等值条件天然是 NULL-rejected）
		// 下推范围条件（比较操作是 NULL-rejected）
		case OpConditionCodeEq, OpConditionCodeRange:
			if c.columnBelongsToChild(cond.TableL, cond.ColumnL, child) {
				pushed.OpConditions.Append(cond)
			}
		case OpConditionCodeIn: // 下推 IN 条件
			if c.columnBelongsToChild(cond.TableL, cond.ColumnL, child) {
				// IN 是 NULL-rejected，NOT IN 不是
				if needNullRejectedCheck && cond.Expr.(*parser.PatternInExpr).Not {
					continue
				}
				pushed.OpConditions.Append(cond)
			}
		case OpConditionCodeLike: // 下推 LIKE 条件
			if c.columnBelongsToChild(cond.TableL, cond.ColumnL, child) {
				// LIKE 是 NULL-rejected，NOT LIKE 不是
				if needNullRejectedCheck && cond.Value.(*parser.PatternLikeOrIlikeExpr).Not {
					continue
				}
				pushed.OpConditions.Append(cond)
			}
		}
	}

	// 下推其他条件（检查所有涉及的列是否都属于子表）
	for _, expr := range conj.OtherConditions.Data() {
		if c.allColumnsInExprBelongToChild(expr, child) {
			// 需要检查 NULL-rejected 时，检查表达式
			if needNullRejectedCheck && !c.isExprNullRejected(expr) {
				continue
			}
			pushed.OtherConditions.Append(expr)
		}
	}

	// 下推原始条件表达式（用于完整性）
	for _, expr := range conj.Conditions {
		if c.allColumnsInExprBelongToChild(expr, child) {
			// 需要检查 NULL-rejected 时，检查表达式
			if needNullRejectedCheck && !c.isExprNullRejected(expr) {
				continue
			}
			pushed.Conditions = append(pushed.Conditions, expr)
		}
	}

	return pushed
}

// columnBelongsToChild 检查列是否属于子表
func (c *PushdownChecker) columnBelongsToChild(tableL, colL string, child *VirtualTable) bool {
	if tableL == "" {
		// 没有表名，检查子表是否有这个列
		return child.AvailableColumns.ContainsColumn(colL) ||
			child.SelectFields.ContainsColumn(colL)
	}
	// 有表名，检查是否匹配子表
	if child.IsTable(tableL) {
		return true
	}
	// 递归检查子表的 children（处理嵌套 JOIN 场景）
	for _, grandChild := range child.Children {
		if c.columnBelongsToChild(tableL, colL, grandChild) {
			return true
		}
	}
	return false
}

// allColumnsInExprBelongToChild 检查表达式中的所有列是否都属于子表
func (c *PushdownChecker) allColumnsInExprBelongToChild(expr parser.ExprNode, child *VirtualTable) bool {
	cols := extractColumnsFromExprCustom(expr)
	if len(cols) == 0 {
		return false
	}

	for _, col := range cols {
		tableL := col.ActualTable().L
		colL := col.ActualName().L
		if !c.columnBelongsToChild(tableL, colL, child) {
			return false
		}
	}
	return true
}

// isEmptyConjunct 检查 Conjunct 是否为空
func (c *PushdownChecker) isEmptyConjunct(conj *Conjunct) bool {
	return conj.OpConditions.Len() == 0 &&
		conj.OtherConditions.Len() == 0
}

// mergeDNFWithAnd 使用 AND 合并两个 DNF（笛卡尔积）
// (A OR B) AND (C OR D) = (A AND C) OR (A AND D) OR (B AND C) OR (B AND D)
func (c *PushdownChecker) mergeDNFWithAnd(dnf1, dnf2 *DNFResult) *DNFResult {
	if dnf1 == nil || len(dnf1.Conjuncts) == 0 {
		return dnf2
	}
	if dnf2 == nil || len(dnf2.Conjuncts) == 0 {
		return dnf1
	}

	// 检查组合爆炸
	expectedSize := len(dnf1.Conjuncts) * len(dnf2.Conjuncts)
	if expectedSize > MaxConjuncts {
		// 只取第一个 Conjunct 合并
		merged := mergeConjuncts(dnf1.Conjuncts[0], dnf2.Conjuncts[0])
		return &DNFResult{
			Conjuncts:   []*Conjunct{merged},
			IsSimpleAnd: true,
			Overflow:    true,
		}
	}

	// 笛卡尔积
	result := make([]*Conjunct, 0, expectedSize)
	for _, c1 := range dnf1.Conjuncts {
		for _, c2 := range dnf2.Conjuncts {
			merged := mergeConjuncts(c1, c2)
			result = append(result, merged)
		}
	}

	return &DNFResult{
		Conjuncts:   result,
		IsSimpleAnd: len(result) == 1,
		Overflow:    dnf1.Overflow || dnf2.Overflow,
	}
}

// DetectBlockFlags 检测并设置虚拟表的阻止下推标志
func detectBlockFlags(vt *VirtualTable) {
	if vt == nil {
		return
	}

	// 检查 DISTINCT
	if vt.Distinct {
		vt.SetBlockFlag(VBlockDistinct)
	}

	// 检查 LIMIT
	if vt.Limit != nil {
		vt.SetBlockFlag(VBlockLimit)
	}

	// 检查 HAVING
	if vt.Having != nil {
		vt.SetBlockFlag(VBlockHaving)
	}

	// 检查 GROUP BY
	if vt.GroupFields != nil && !vt.GroupFields.IsEmpty() {
		vt.SetBlockFlag(VBlockGroupBy)
	}

	// 检查 ORDER BY（与 LIMIT 一起时阻止下推）
	if vt.OrderFields != nil && !vt.OrderFields.IsEmpty() && vt.Limit != nil {
		vt.SetBlockFlag(VBlockOrderBy)
	}

	// 检查 UNION
	if vt.Type == VTableUnion {
		vt.SetBlockFlag(VBlockUnion)
	}

	// 检查聚合函数和窗口函数
	if vt.SelectFields != nil {
		vt.SelectFields.ForEach(func(field *VirtualField) bool {
			if field.Expr != nil {
				if hasAggregateFunctionCustom(field.Expr) {
					vt.SetBlockFlag(VBlockAggregate)
				}
				if hasWindowFunctionCustom(field.Expr) {
					vt.SetBlockFlag(VBlockWindow)
				}
			}
			return true
		})
	}

	// CTE 引用：继承 CTE 定义体内部查询的阻止下推标志
	// CTE 定义体是包装器，其直接子节点（内部 SELECT）的屏障标志才是实际语义屏障
	if vt.Type == VTableCTERef && vt.CTERef != nil {
		vt.SetBlockFlag(vt.CTERef.BlockPushdown)
		for _, child := range vt.CTERef.Children {
			vt.SetBlockFlag(child.BlockPushdown)
		}
	}

	// 先递归处理 CTE 定义体（确保 CTERef 传播时定义体已有标志）
	for _, cteDef := range vt.CTEDefs {
		detectBlockFlags(cteDef)
	}

	// 递归处理子表
	for _, child := range vt.Children {
		detectBlockFlags(child)
	}

	// 后序遍历阶段：如果当前是 CTERef，再次传播 CTERef 的屏障标志（支持 CTE 嵌套引用 CTE）
	if vt.Type == VTableCTERef && vt.CTERef != nil {
		vt.SetBlockFlag(vt.CTERef.BlockPushdown)
		for _, child := range vt.CTERef.Children {
			vt.SetBlockFlag(child.BlockPushdown)
		}
	}
	for _, sub := range vt.SelectSubs {
		detectBlockFlags(sub)
	}
	for _, sub := range vt.WhereSubs {
		detectBlockFlags(sub)
	}
}

// hasAggregateFunctionCustom 检查表达式是否包含聚合函数
func hasAggregateFunctionCustom(expr parser.ExprNode) bool {
	if expr == nil {
		return false
	}

	switch e := expr.(type) {
	case *parser.AggregateFuncExpr:
		return true
	case *parser.FuncCallExpr:
		// 检查是否是聚合函数名
		name := e.FnName.L
		switch name {
		case "count", "sum", "avg", "min", "max", "group_concat", "bit_and", "bit_or", "bit_xor", "std", "stddev", "stddev_pop", "stddev_samp", "var_pop", "var_samp", "variance":
			return true
		}
	case *parser.BinaryOperationExpr:
		return hasAggregateFunctionCustom(e.L) || hasAggregateFunctionCustom(e.R)
	case *parser.ParenthesesExpr:
		return hasAggregateFunctionCustom(e.Expr)
	case *parser.UnaryOperationExpr:
		return hasAggregateFunctionCustom(e.V)
	}

	return false
}
