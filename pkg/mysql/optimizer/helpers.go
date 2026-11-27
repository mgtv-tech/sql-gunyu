package optimizer

import (
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/cost"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/mysql/parser"
)

var (
	issueCounter      int64
	suggestionCounter int64
)

// nextIssueID 生成下一个 Issue ID
func nextIssueID(prefix string) string {
	n := atomic.AddInt64(&issueCounter, 1)
	return fmt.Sprintf("%s%03d", prefix, n)
}

// nextSuggestionID 生成下一个 Suggestion ID
func nextSuggestionID() string {
	n := atomic.AddInt64(&suggestionCounter, 1)
	return fmt.Sprintf("SUG%03d", n)
}

// indexHintInfo 索引提示信息
type indexHintInfo struct {
	TableNameO  string
	HintType    parser.IndexHintType
	HintScope   parser.IndexHintScope
	IndexNames  []string
	HintID      string
	RelationKey string
}

// collectIndexHintsFromVTable 从 VirtualTable 树中递归收集所有索引提示
func collectIndexHintsFromVTable(vt *explain.VirtualTable, tableNameL string) []*indexHintInfo {
	if vt == nil {
		return nil
	}
	var hints []*indexHintInfo
	vt.Walk(func(v *explain.VirtualTable) bool {
		if v.Type != explain.VTablePhysical || len(v.IndexHints) == 0 {
			return true
		}
		if tableNameL == "" || v.GetRealNameL() == tableNameL {
			for ordinal, hint := range v.IndexHints {
				names := make([]string, 0, len(hint.IndexNames))
				for _, name := range hint.IndexNames {
					names = append(names, name.O)
				}
				constraint := cost.NewIndexHintConstraint(v, ordinal, hint)
				hints = append(hints, &indexHintInfo{
					TableNameO:  v.GetRealNameO(),
					HintType:    hint.HintType,
					HintScope:   hint.HintScope,
					IndexNames:  names,
					HintID:      constraint.ID,
					RelationKey: constraint.RelationKey,
				})
			}
		}
		return true
	})
	return hints
}

// whereExprWalker 遍历 WHERE 表达式树
type whereExprWalker struct {
	fn func(parser.ExprNode)
}

func (w *whereExprWalker) Enter(node parser.Node) (parser.Node, bool) {
	if expr, ok := node.(parser.ExprNode); ok {
		w.fn(expr)
	}
	return node, false
}

func (w *whereExprWalker) Leave(node parser.Node) (parser.Node, bool) {
	return node, true
}

// walkWhereExpr 遍历 WHERE 表达式树，对每个节点调用 fn
func walkWhereExpr(expr parser.ExprNode, fn func(parser.ExprNode)) {
	if expr == nil {
		return
	}
	walker := &whereExprWalker{fn: fn}
	expr.Accept(walker)
}

// exprToColumn 从表达式中提取单个列名（如果是列引用）
func exprToColumn(expr parser.ExprNode) *parser.ColumnName {
	if colExpr, ok := expr.(*parser.ColumnNameExpr); ok {
		return colExpr.Name
	}
	return nil
}

// unsupportedIndexColumnTypes 不适合建 B+Tree 索引的列类型
var unsupportedIndexColumnTypes = map[string]bool{
	"json":       true,
	"blob":       true,
	"tinyblob":   true,
	"mediumblob": true,
	"longblob":   true,
	"text":       true,
	"tinytext":   true,
	"mediumtext": true,
	"longtext":   true,
}

// isUnsupportedIndexColumnType 检查列类型是否不适合建 B+Tree 索引
func isUnsupportedIndexColumnType(dataType string) bool {
	return unsupportedIndexColumnTypes[strings.ToLower(dataType)]
}

// getColumnDataType 获取列的数据类型
func getColumnDataType(tableInfo *db.TableInfo, colNameL string) string {
	if tableInfo == nil {
		return ""
	}
	if col := tableInfo.GetColumn(colNameL); col != nil {
		return col.DataType
	}
	return ""
}

// indexCoversConjunct 检查索引前缀列是否匹配 conjunct 中的条件
func indexCoversConjunct(index *db.VirtualIndex, conj *explain.Conjunct, tableNameL string) bool {
	if index == nil || conj == nil || conj.OpConditions == nil {
		return false
	}
	// 索引的第一列必须出现在 conjunct 的条件中
	if len(index.ColumnsL) == 0 {
		return false
	}
	firstCol := index.ColumnsL[0]
	for _, op := range conj.OpConditions.Data() {
		if (op.RealTableL == "" || op.RealTableL == tableNameL) && op.ColumnL == firstCol {
			return true
		}
	}
	return false
}

// conjunctHasAnyIndex 检查是否有任何索引覆盖此 conjunct
func conjunctHasAnyIndex(conj *explain.Conjunct, indexes []*db.VirtualIndex, tableNameL string) bool {
	for _, idx := range indexes {
		if idx.TableL == tableNameL && indexCoversConjunct(idx, conj, tableNameL) {
			return true
		}
	}
	return false
}

// getLimitValue 获取 LIMIT 子句中的值
func getLimitValue(expr parser.ExprNode) (int64, bool) {
	if val, ok := expr.(*parser.ValueExpr); ok {
		switch v := val.GetValue().(type) {
		case int64:
			return v, true
		case uint64:
			return int64(v), true
		case int:
			return int64(v), true
		}
	}
	return 0, false
}

// extractFirstTableName 提取第一个表名
func extractFirstTableName(sel *parser.SelectStmt) string {
	if sel.From == nil || sel.From.TableRefs == nil {
		return ""
	}
	return extractTableNameFromNode(sel.From.TableRefs)
}

// extractTableNameFromNode 从 ResultSetNode 中提取表名
func extractTableNameFromNode(node parser.ResultSetNode) string {
	switch n := node.(type) {
	case *parser.TableSource:
		if tableName, ok := n.Source.(*parser.TableName); ok {
			return tableName.Name.O
		}
	case *parser.Join:
		if name := extractTableNameFromNode(n.Left); name != "" {
			return name
		}
		if name := extractTableNameFromNode(n.Right); name != "" {
			return name
		}
	}
	return ""
}

// isDependentSubquery 判断是否是依赖子查询
func isDependentSubquery(sub *explain.ExplainAttachedSubquery) bool {
	if sub == nil {
		return false
	}
	return sub.Dependent
}

// isMaterializedSubquery 判断是否是物化子查询
func isMaterializedSubquery(sub *explain.ExplainAttachedSubquery) bool {
	if sub == nil {
		return false
	}
	return sub.Cacheable
}

// isFuncOrOp 检查表达式是否是函数调用或算术运算
func isFuncOrOp(expr parser.ExprNode) bool {
	switch e := expr.(type) {
	case *parser.FuncCallExpr:
		return true
	case *parser.BinaryOperationExpr:
		return isArithmeticOp(e.Op)
	case *parser.UnaryOperationExpr:
		return true
	}
	return false
}

// isArithmeticOp 检查操作符是否是算术运算符
func isArithmeticOp(op parser.Op) bool {
	switch op {
	case parser.OpPlus, parser.OpMinus, parser.OpMul, parser.OpDiv, parser.OpMod, parser.OpIntDiv,
		parser.OpAnd, parser.OpOr, parser.OpXor, parser.OpLeftShift, parser.OpRightShift:
		return true
	}
	return false
}

// isConstExpr 检查表达式是否是常量表达式（不包含序号）
func isConstExpr(expr parser.ExprNode) bool {
	switch e := expr.(type) {
	case *parser.ValueExpr:
		return true
	case *parser.ParenthesesExpr:
		return isConstExpr(e.Expr)
	case *parser.UnaryOperationExpr:
		return isConstExpr(e.V)
	}
	return false
}

// isConstOrOrdinalExpr 检查表达式是否是常量或序号表达式
func isConstOrOrdinalExpr(expr parser.ExprNode) bool {
	switch e := expr.(type) {
	case *parser.PositionExpr:
		return true
	case *parser.ParenthesesExpr:
		return isConstOrOrdinalExpr(e.Expr)
	}
	return isConstExpr(expr)
}

func appendIssueColumn(issue *Issue, col string) {
	if issue == nil {
		return
	}
	col = strings.TrimSpace(col)
	if col == "" {
		return
	}
	for _, c := range issue.Columns {
		if strings.EqualFold(c, col) {
			return
		}
	}
	issue.Columns = append(issue.Columns, col)
}

func applyIssueFromColumn(issue *Issue, col *parser.ColumnName, clause string) {
	if issue == nil || col == nil {
		return
	}
	if clause != "" && issue.Clause == "" {
		issue.Clause = clause
	}

	schema, baseTable, baseColumn := col.GetBaseTableInfo()
	if issue.Database == "" {
		issue.Database = firstNonEmpty(schema.O, col.Schema.O)
	}

	tableName := baseTable.O
	if tableName == "" {
		tableName = col.ActualTable().O
	}
	if tableName == "" {
		tableName = col.Table.O
	}
	if issue.Table == "" && tableName != "" {
		issue.Table = tableName
	}
	if alias := col.Table.O; alias != "" && tableName != "" && !strings.EqualFold(alias, tableName) && issue.TableAlias == "" {
		issue.TableAlias = alias
	}

	colName := baseColumn.O
	if colName == "" {
		colName = col.ActualName().O
	}
	if colName == "" {
		colName = col.Name.O
	}
	appendIssueColumn(issue, colName)

	if issue.ExprSQL == "" {
		issue.ExprSQL = strings.TrimSpace(col.OrigColName())
	}
}

func applyIssueFromExpr(issue *Issue, expr parser.ExprNode, clause string) {
	if issue == nil || expr == nil {
		return
	}
	if issue.StartOffset == 0 && issue.EndOffset == 0 && issue.StartLine == 0 && issue.StartColumn == 0 {
		if pos := expr.OriginTextPosition(); pos >= 0 {
			issue.StartOffset = pos
			// Some AST nodes don't carry exact text span; keep a minimal non-zero end offset.
			issue.EndOffset = pos + 1
		}
	}
	if col := parser.ExtractColumn(expr); col != nil {
		applyIssueFromColumn(issue, col, clause)
	}
}
