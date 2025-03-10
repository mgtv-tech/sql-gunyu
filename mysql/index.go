package mysql

import (
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/ikenchina/sql-GunYu/mysql/helper"
	"github.com/ikenchina/sql-GunYu/mysql/locale"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/pingcap/tidb/pkg/parser/ast"
	mysql_type "github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/opcode"
)

func (mg *MysqlGroup) suggestIndexByTable(ctx *sqlContext, tables []string) (*SQLIndexSuggestion, error) {
	suggestions := &SQLIndexSuggestion{}

	// abstract table
	table := mg.parseAbstractTable(ctx)
	if table == nil {
		return suggestions, nil
	}

	for _, tableName := range tables {
		tableSuggestion := newIndexSuggestion(tableName, ctx.GetLanguage())
		suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		mg.suggestionTableIndex(table, tableName, ctx.GetLanguage(), tableSuggestion)
	}

	return suggestions, nil
}

func (mg *MysqlGroup) suggestIndexByExplain(ctx *sqlContext, explainRes *SQLExplainResult) (*SQLIndexSuggestion, error) {
	fullScanTableRows := []*ExplainRow{}
	noUseIndexRows := []*ExplainRow{}
	fullScanIndexRows := []*ExplainRow{}
	for _, res := range explainRes.ExplainRows {
		if res.AccessType.RawValue == explainAccessTypeAll {
			if len(res.PossibleKeys) == 0 || res.PossibleKeys[0] == "NULL" {
				fullScanTableRows = append(fullScanTableRows, &res)
			} else {
				// 索引不合适，或者某个or条件没有索引
				noUseIndexRows = append(noUseIndexRows, &res)
			}
		}
		if res.SelectType.RawValue == explainAccessTypeIndex {
			fullScanIndexRows = append(fullScanIndexRows, &res)
		}
	}

	if len(fullScanIndexRows) == 0 && len(noUseIndexRows) == 0 && len(fullScanTableRows) == 0 {
		return nil, nil
	}

	suggestions := &SQLIndexSuggestion{}

	// abstract table
	table := mg.parseAbstractTable(ctx)
	if table == nil {
		return suggestions, nil
	}

	// suggestion

	// fulll table scan
	for _, row := range fullScanTableRows {
		tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
		suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		mg.suggestionTableIndex(table, row.TableName, ctx.GetLanguage(), tableSuggestion)
	}

	for _, row := range noUseIndexRows {
		tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
		suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		mg.suggestionTableIndex(table, row.TableName, ctx.GetLanguage(), tableSuggestion)
	}

	// scan entire index
	for _, row := range fullScanIndexRows {
		tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
		suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		tableSuggestion.Warning = append(tableSuggestion.Warning,
			locale.Localize(ctx.GetLanguage(), IndexSuggestionExplainAccessTypeIndexWarning, map[string]interface{}{
				"Index": row.Key,
			}))
	}

	// result

	return suggestions, nil
}

/*
CREATE TABLE orders (

	order_id INT AUTO_INCREMENT PRIMARY KEY,
	user_id INT,
	order_amount DECIMAL(10, 2),
	order_date DATE

);

CREATE TABLE users (

	user_id INT AUTO_INCREMENT PRIMARY KEY,
	username VARCHAR(50),
	email VARCHAR(100),
	age INT,
	gender ENUM('Male', 'Female', 'Other')

);

SELECT

	u1.user_id, u1.username, u1.age, user_order_count

FROM users u1
JOIN (

	-- subquery 1：order num for users
	SELECT user_id, COUNT(order_id) AS user_order_count
	FROM orders
	GROUP BY user_id

) sub1 ON u1.user_id = sub1.user_id
JOIN (

	-- subquery  2：orders num for ages
	SELECT age_group, AVG(group_order_count) AS avg_order_count
	FROM (
	    -- subquery 3：order num for age groups
	    SELECT
	        FLOOR(u2.age / 10) * 10 AS age_group,
	        COUNT(o2.order_id) AS group_order_count
	    FROM users u2
	    JOIN orders o2 ON u2.user_id = o2.user_id
	    GROUP BY u2.user_id, age_group
	) sub3
	GROUP BY age_group

) sub2 ON FLOOR(u1.age / 10) * 10 = sub2.age_group
WHERE user_order_count > sub2.avg_order_count;

+------+-------------+------------+--------+---------------+---------+---------+------------------+------+----------------------------------------------+
| id   | select_type | table      | type   | possible_keys | key     | key_len | ref              | rows | Extra                                        |
+------+-------------+------------+--------+---------------+---------+---------+------------------+------+----------------------------------------------+
|    1 | PRIMARY     | <derived2> | ALL    | NULL          | NULL    | NULL    | NULL             | 1000 | Using whereExpr                                  |
|    1 | PRIMARY     | u1         | eq_ref | PRIMARY       | PRIMARY | 4       | sub1.user_id     | 1    |                                              |
|    1 | PRIMARY     | <derived3> | ref    | key0          | key0    | 9       | func             | 10   | Using whereExpr                                  |
|    3 | DERIVED     | <derived4> | ALL    | NULL          | NULL    | NULL    | NULL             | 1000 | Using temporary; Using filesort              |
|    4 | DERIVED     | o2         | ALL    | NULL          | NULL    | NULL    | NULL             | 1000 | Using whereExpr; Using temporary; Using filesort |
|    4 | DERIVED     | u2         | eq_ref | PRIMARY       | PRIMARY | 4       | test2.o2.user_id | 1    |                                              |
|    2 | DERIVED     | orders     | ALL    | NULL          | NULL    | NULL    | NULL             | 1000 | Using temporary; Using filesort              |
+------+-------------+------------+--------+---------------+---------+---------+------------------+------+----------------------------------------------+
*/
func (mg *MysqlGroup) parseAbstractTable(ctx *sqlContext) *sqlAbstractTable {
	if ctx.astNode == nil {
		return nil
	}

	tc := &sqlAbstractTable{
		ctx:            ctx,
		lowerTableName: ctx.allowCmpLowerTableName(),
	}
	tc.top = tc

	switch stmt := ctx.astNode.(type) {
	case *ast.SelectStmt:
		tc.addSubTable(tc.parseAstNode(stmt))
	case *ast.UpdateStmt:
		// if stmt.Where != nil && stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
		// 	tc2.whereExpr.exprs = sqlAbstractTableColExprDnf(tc2.parseWhereExpr(stmt.Where))
		// 	tc2.parseNode(stmt.TableRefs.TableRefs)
		// }
	case *ast.DeleteStmt:
		// if stmt.Where != nil && stmt.TableRefs != nil && stmt.TableRefs.TableRefs != nil {
		// 	tc2.whereExpr.exprs = sqlAbstractTableColExprDnf(tc2.parseWhereExpr(stmt.Where))
		// 	tc2.parseNode(stmt.TableRefs.TableRefs)
		// }
		// *ast.InsertStmt, *ast.CreateTableStmt,*ast.DropTableStmt, *ast.TruncateTableStmt, *ast.CreateIndexStmt, *ast.DropIndexStmt, *ast.AlterTableStmt,
		// *ast.RenameTableStmt, *ast.ShowStmt, *ast.SetStmt, *ast.UseStmt, *ast.BeginStmt,
		// *ast.CommitStmt, *ast.RollbackStmt, *ast.LockTablesStmt, *ast.UnlockTablesStmt, *ast.LoadDataStmt, *ast.LoadStatsStmt, *ast.PrepareStmt,
		// *ast.ExecuteStmt, *ast.DeallocateStmt, *ast.ExplainStmt, *ast.DoStmt, *ast.CallStmt, *ast.AdminStmt, *ast.GrantStmt, *ast.RevokeStmt, *ast.AnalyzeTableStmt, *ast.FlushStmt:
	}

	tc.pullSelectFields()
	tc.pushdown()

	return tc
}

func (tc *sqlAbstractTable) parseAstNode(node ast.Node) *sqlAbstractTable {

	switch stmt := node.(type) {
	case *ast.SelectStmt:
		if stmt == nil || stmt.From == nil || stmt.From.TableRefs == nil {
			return nil
		}

		tc2 := tc.newTable()
		tc2.addSubTable(tc2.parseAstNode(stmt.From.TableRefs))

		if stmt.GroupBy != nil {
			for _, gb := range stmt.GroupBy.Items {
				tc2.addCols(tc2.newTableColExpr(helper.ToColumnName(gb.Expr), tableColOpTypeOrder))
			}
		}

		if stmt.OrderBy != nil {
			for _, ob := range stmt.OrderBy.Items {
				tc2.addCols(tc2.newTableColExpr(helper.ToColumnName(ob.Expr), tableColOpTypeOrder))
			}
		}

		// whereExpr
		if stmt.Where != nil {
			tc2.whereExpr = sqlAbstractTableColExprToDnf(tc2.parseWhereExpr(stmt.Where))
		}

		// having
		// having is post-aggregation filtering, can't be pushed down

		if stmt.Limit != nil || stmt.OrderBy != nil || stmt.Distinct ||
			stmt.GroupBy != nil || len(stmt.WindowSpecs) > 0 {
			tc2.pushdownExpr = false
		}

		// fields
		// can't be pushed down if there is window function
		if stmt.Fields != nil && len(stmt.Fields.Fields) > 0 {
			for _, field := range stmt.Fields.Fields {
				tc2.selectFields.addField(field)
			}
			if tc.pushdownExpr {
				v := &helper.WindowFuncVisitor{Handle: func(winFunc *ast.WindowFuncExpr) bool {
					tc2.pushdownExpr = false
					return true
				}}
				stmt.Fields.Accept(v)
			}
		}

		return tc2
	case *ast.SetOprStmt:
		tc2 := tc.newTable()
		tc2.pushdownExpr = false
		// @TODO stmt.With, stmt.SelectList.With, stmt.OrderBy
		for _, selNode := range stmt.SelectList.Selects {
			if sel, ok := selNode.(*ast.SelectStmt); ok {
				tc2.parseAstNode(sel)
			}
		}
		if stmt.OrderBy != nil {
			for _, order := range stmt.OrderBy.Items {
				tc2.addCols(tc2.newTableColExpr(helper.ToColumnName(order.Expr), tableColOpTypeOrder))
			}
		}
		for _, sub := range tc2.subTables {
			sub.pushdownExpr = false
		}
		tc2.pushdownExpr = false // it's meaningless if subs can be pushed down
		return tc2
	case *ast.Join:
		if stmt.Left != nil && stmt.Right != nil {
			tc.addSubTable(tc.parseAstNode(stmt.Left))
			tc.addSubTable(tc.parseAstNode(stmt.Right))
			if stmt.On != nil {
				visit := &helper.ColumnVisitor{}
				stmt.On.Accept(visit)
				for _, col := range visit.Columns {
					tc.addJoinOn(tc.newTableColExpr(col, tableColOpTypeEqual))
				}
			}
			if stmt.Using != nil {
				for _, col := range stmt.Using {
					tc.addCols(tc.newTableColExpr(col, tableColOpTypeUsing))
				}
			}
			return tc
		} else {
			if stmt.Left != nil {
				return tc.parseAstNode(stmt.Left)
			}
			if stmt.Right != nil {
				return tc.parseAstNode(stmt.Right)
			}
			return tc
		}
	case *ast.SubqueryExpr:
		tc2 := tc.parseAstNode(stmt.Query)
		// @TODO correlated subquery can't be pushed down
		tc2.pushdownExpr = false
		return tc2
	case *ast.TableSource:
		tc2 := tc.newTable()
		tc2.asName = stmt.AsName.O
		tc2.addSubTable(tc2.parseAstNode(stmt.Source))
		return tc2
	case *ast.TableName:
		tc.astTableName = stmt
		ti, err := tc.ctx.GetSchemaTable(stmt.Schema.O, stmt.Name.O)
		if err != nil {
			slog.Error("GetSchemaTable failed", "error", err, "schema", stmt.Schema.O, "table", stmt.Name.O)
		}
		if ti != nil {
			tc.tableInfo = ti.Table
		}
	default:
		return tc.parseAstNode(stmt)
	}
	return tc
}

// @TODO 对于表达式，其实不是所有的情况都可以合并索引，
// 太复杂的表达式可能不行，
// 如index merge也有一定条件： https://dev.mysql.com/doc/refman/8.0/en/index-merge-optimization.html
// 对于层级很多嵌套的也包含or的，则其实应该遍历所有路径来计算成本，选择最优索引
// 而且一个表可能在一个SQL语句中的多处被查询，而查询条件中列可能不一样，这样就不能单纯的将所有条件pushdown到

func (tc *sqlAbstractTable) parseWhereExpr(whereExpr ast.Node) sqlAbstractTableExpr {
	if whereExpr == nil {
		return nil
	}

	switch expr := whereExpr.(type) {
	case *ast.BinaryOperationExpr:
		switch exprOp := expr.Op; exprOp {
		case opcode.EQ:
			andExpr := &sqlAbstractTableAndExpr{}
			if l := helper.ToColumnName(expr.L); l != nil {
				andExpr.add(tc.newTableColExpr(helper.ToColumnName(expr.L), tableColOpTypeEqual))
			} else if expr.L != nil {
				andExpr.add(tc.parseWhereExpr(expr.L))
			}
			if r := helper.ToColumnName(expr.R); r != nil {
				andExpr.add(tc.newTableColExpr(helper.ToColumnName(expr.R), tableColOpTypeEqual))
			} else if expr.R != nil {
				andExpr.add(tc.parseWhereExpr(expr.R))
			}
			if len(andExpr.expr) == 1 {
				return andExpr.expr[0]
			}
			return andExpr
		case opcode.LT, opcode.LE, opcode.GT, opcode.GE:
			andExpr := &sqlAbstractTableAndExpr{}
			if l := helper.ToColumnName(expr.L); l != nil {
				andExpr.add(tc.newTableColExpr(helper.ToColumnName(expr.L), tableColOpTypeRange))
			} else if expr.L != nil {
				andExpr.add(tc.parseWhereExpr(expr.L))
			}
			if r := helper.ToColumnName(expr.R); r != nil {
				andExpr.add(tc.newTableColExpr(helper.ToColumnName(expr.R), tableColOpTypeRange))
			} else if expr.R != nil {
				andExpr.add(tc.parseWhereExpr(expr.R))
			}
			return andExpr
		case opcode.LogicAnd, opcode.LogicOr:
			var logicExpr sqlAbstractTableExpr
			if exprOp == opcode.LogicAnd {
				logicExpr = &sqlAbstractTableAndExpr{}
			} else {
				logicExpr = &sqlAbstractTableOrExpr{}
			}
			logicExpr.add(tc.parseWhereExpr(expr.L))
			logicExpr.add(tc.parseWhereExpr(expr.R))
			return logicExpr
		}
	case *ast.ParenthesesExpr:
		return tc.parseWhereExpr(expr.Expr)
	case *ast.PatternInExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)

			if expr.Sel != nil {
				tc.parseWhereExpr(expr.Sel)
			}
			if exprCol != nil {
				return tc.newTableColExpr(exprCol, tableColOpTypeRange)
			}
		}
		return nil
	case *ast.PatternLikeOrIlikeExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)
			if exprCol != nil {
				return tc.newTableColExpr(exprCol, tableColOpTypeRange)
			}
		}
		return nil
	//case *ast.PatternRegexpExpr:
	case *ast.SelectStmt:
		tc2 := tc.parseAstNode(expr)
		tc2.pushdownExpr = false
		tc.top.addSubTable(tc2)
	case *ast.SubqueryExpr:
		tc.parseWhereExpr(expr.Query)
		return nil
	}

	return nil
}

/*
	             or
	            / \
	          and  c
	         / \
	        a   b

				 or
			    / \
			and    and
			/ \    / \
		   1   2  3   4


			       and
			      /   \
			     or    or
			    / \    / \
			  and  c  d   e
			 / \
			a   b


			       and
			      /   \
			     or    or
			    / \    / \
			  and  c  d   e
			 / \
			a   b

//
*/

// pushdown ： 下推where表达式到内层，不是所有情况都能下推的，不等同于数据库中的下推，但要参考
// 对于数据库来说，无法下推的情况有：
// Non-deterministic Functions
// Correlated Subqueries
// Post-aggregation Filtering
// UDFs
// Cross-table Column Operations
// UNION/INTERSECT/EXCEPT
// CTE
// Implicit Type Conversions
// Window Functions
// LIMIT/OFFSET
func (tc *sqlAbstractTable) pushdown() {
	if tc.whereExpr.empty() {
		for _, sub := range tc.subTables {
			sub.pushdown()
		}
		return
	}

	// fast path
	pushdownExpr := false
	for _, sub := range tc.subTables {
		if sub.pushdownExpr {
			pushdownExpr = true
			break
		}
	}
	if !pushdownExpr {
		return
	}

	// update
	// select u.age as a from () whereExpr a > 10
	for _, andExpr := range tc.whereExpr.exprs {
		for _, expr := range andExpr.exprs {
			if expr.Table == tc.asName {
				expr.Table = ""
			}
			col := tc.selectFields.getCol(expr.Schema, expr.Table, expr.Col)
			if col != nil {
				// u.age as a ... a > 10;  `a > 10`` => `u.age > 10`
				if col.asName != "" { // a => age
					//expr.AsCol = expr.Col
					expr.Col = col.Col
				}
				if col.Table != "" {
					expr.Table = col.Table
					expr.Schema = col.Schema
				}
			}
		}
	}

	if tc.astTableName == nil {
		// join on , using
		for _, on := range tc.joinOn.cols {
			// logic or
			tc.whereExpr.add(&sqlAbstractTableColExprCnf{
				exprs: []*sqlAbstractTableColExpr{on},
			})
		}
		for _, using := range tc.using.cols {
			tc.whereExpr.add(&sqlAbstractTableColExprCnf{
				exprs: []*sqlAbstractTableColExpr{using},
			})
		}
		// orders
		for _, ord := range tc.ords.cols {
			tc.whereExpr.addCol(ord)
		}
	}

	dnf := &tc.whereExpr
	for _, sub := range tc.subTables {
		if !sub.pushdownExpr {
			continue
		}
		toExprs1 := sqlAbstractTableColExprDnf{}
		for i := range dnf.exprs {
			toExprs2 := sqlAbstractTableColExprCnf{}
			for j := 0; j < len(dnf.exprs[i].exprs); {
				expr := dnf.getCol(i, j)
				if sub.isTable(expr.Schema, expr.Table) || expr.Table == "" { // select u.age from () u whereExpr u.age > 10
					if sub.selectFields.getCol("", "", expr.Col) != nil {
						expr.pushed = true
						toExprs2.add(expr)
						expr.Table = sub.tableName()
						dnf.delCol(i, j)
						continue
					}
				}
				j++
			}
			if !toExprs2.empty() {
				toExprs1.add(&toExprs2)
			}
		}

		if !toExprs1.empty() {
			sub.whereExpr.cartesianProduct(&toExprs1)
		}
	}

	for _, sub := range tc.subTables {
		sub.pushdown()
	}
}

type sqlAbstractTable struct {
	top            *sqlAbstractTable
	ctx            *sqlContext
	lowerTableName bool
	astTableName   *ast.TableName
	tableInfo      *tableInfo
	asName         string
	subTables      []*sqlAbstractTable
	pushdownExpr   bool
	joinOn         sqlAbstractTableColExprSet
	ords           sqlAbstractTableColExprSet
	using          sqlAbstractTableColExprSet
	selectFields   sqlAbstractTableSelFieldColExprs
	whereExpr      sqlAbstractTableColExprDnf
}

var (
	IndexSuggestionWarning                  = &i18n.Message{ID: "IndexSuggestionWarning", Other: "索引推荐只能作为参考，具体是否创建索引需要DBA来决定，数据来自采样，可能不准确"}
	IndexSuggestionWarningColumnSelectivity = &i18n.Message{ID: "IndexSuggestionWarningColumnSelectivity", Other: "列({{.Column}})的选择度({{.Selectivity}})太低，不适合创建索引"}
	IndexSuggestionWarningColumnType        = &i18n.Message{ID: "IndexSuggestionWarningColumnType", Other: "列({{.Column}})的类型不适合创建索引"}

	IndexSuggestionNewSingle  = &i18n.Message{ID: "IndexSuggestionNewSingle", Other: "在列({{.Column}})上创建单列索引，选择度({{.Selectivity}})"}
	IndexSuggestionNewCombine = &i18n.Message{ID: "IndexSuggestionNewCombine", Other: "在列({{.Column}})上创建联合索引，选择度({{.Selectivity}})"}

	IndexSuggestionExplainAccessTypeIndexWarning = &i18n.Message{ID: "IndexSuggestionExplainAccessTypeIndexWarning", Other: "扫描{{.Index}}索引，请确认where条件是否有效或者查询范围过大"}
)

type IndexSuggestion struct {
	Table    string
	New      []*IndexSuggestionNewIndex
	Optimize []*IndexSuggestionOptimizeIndex
	Warning  []string
}

func newIndexSuggestion(table string, lang string) *IndexSuggestion {
	return &IndexSuggestion{
		Table: table,
		Warning: []string{
			locale.Localize(lang, IndexSuggestionWarning, nil),
		},
	}
}

type IndexSuggestionNewIndex struct {
	Text []string
	SQL  []string
}

type IndexSuggestionOptimizeIndex struct{}

func selectivityPrintText(selectivity float32) string {
	return strconv.FormatFloat(float64(selectivity*100), 'f', 4, 64) + "%"
}

func (mg *MysqlGroup) suggestionTableIndex(tc *sqlAbstractTable, table string, lang string, suggestion *IndexSuggestion) {

	// @TODO explain has not database name
	possibleIndexes, tableInfo := tc.getTablePossibleIndexes(table, mg.config.MinColumnSelectivityForIndex)
	if possibleIndexes == nil || possibleIndexes.len() == 0 || tableInfo == nil {
		return
	}

	realTableName := tableInfo.Table.Name.O

	candidateIndexes := possibleIndexes.getCandidateIndexes()

	// check possible index
	ignoreSelCols, ignoreSelSelectivity, ignoreTpCols, _ := possibleIndexes.getIgnoreCols()
	if len(ignoreSelCols) > 0 || len(ignoreTpCols) > 0 {
		if len(ignoreSelCols) > 0 {
			suggestion.Warning = append(suggestion.Warning, locale.Localize(lang, IndexSuggestionWarningColumnSelectivity, map[string]interface{}{
				"Column":      strings.Join(ignoreSelCols, ","),
				"Selectivity": strings.Join(ignoreSelSelectivity, ","),
			}))
		}
		if len(ignoreTpCols) > 0 {
			suggestion.Warning = append(suggestion.Warning, locale.Localize(lang, IndexSuggestionWarningColumnType, map[string]interface{}{
				"Column": strings.Join(ignoreTpCols, ","),
			}))
		}
	}

	// 1. 检查是否有索引
	// 2. 检查索引是否最优

	suggestIndex := func(possibleIndex *sqlAbstractIndexColExpr) {
		// 创建索引1
		// 单列索引
		indexCol := possibleIndex.get(0)
		newIndex := &IndexSuggestionNewIndex{}
		suggestion.New = append(suggestion.New, newIndex)

		newIndex.Text = append(newIndex.Text, locale.Localize(lang, IndexSuggestionNewSingle, map[string]interface{}{
			"Column": indexCol.Col, "Selectivity": selectivityPrintText(indexCol.selectivity),
		}))
		newIndex.SQL = append(newIndex.SQL, fmt.Sprintf("CREATE INDEX idx_%s_%s ON %s (%s)", realTableName,
			indexCol.Col, realTableName, indexCol.Col))

		// 复合索引
		if possibleIndex.len() > 1 {
			// 只考虑where条件的复合索引
			colNames := []string{}
			colSels := []string{}
			for i, col := range possibleIndex.cols() {
				if i > mg.config.MaxCombineIndexCount {
					break
				}
				colNames = append(colNames, col.Col)
				colSels = append(colSels, selectivityPrintText(col.selectivity))
			}

			newIndex.Text = append(newIndex.Text, locale.Localize(lang, IndexSuggestionNewCombine, map[string]interface{}{
				"Column":      strings.Join(colNames, ","),
				"Selectivity": strings.Join(colSels, ","),
			}))
			newIndex.SQL = append(newIndex.SQL, fmt.Sprintf("CREATE INDEX idx_%s_%s ON %s (%s)", realTableName, strings.Join(colNames, ","),
				realTableName, strings.Join(colNames, ",")))
		}

		// 覆盖索引
		// @TODO three-star index
		// ***** three stars *****//
		/*
		   DECLARE CURSOR41 CURSOR FOR
		   SELECT CNO, FNAME FROM CUST WHERE LNAME = :LNAME AND CITY = :CITY ORDER BY FNAME;


		   - To Qualify for the First Star
		   Pick the columns from all equal predicates (WHERE COL = ...).
		   Make these the first columns of the index—in any order.
		   For CURSOR41, the three-star index will begin with columns LNAME, CITY or CITY, LNAME.
		   In both cases the index slice that must be scanned will be as thin as possible.

		   - To Qualify for the Second Star
		   Add the ORDER BY columns. Do not change the order of these columns,
		   but ignore columns that were already picked in step 1.
		   For example, if CURSOR41 had redundant columns in the ORDER BY,
		   say ORDER BY LNAME, FNAME or ORDER BY FNAME, CITY, only FNAME would be added in this step.
		   When FNAME is the third index column, the result table will be in the right order
		   without sorting. The first FETCH call will return the row with the smallest FNAME value.

		   - To Qualify for the Third Star
		   Add all the remaining columns from the SELECT statement.
		   The order of the columns added in this step has no impact on the performance
		   of the SELECT, but the cost of updates should be reduced by placing
		   volatile columns at the end. Now the index contains all the columns
		   required for an index-only access path.
		*/
	}

	if len(candidateIndexes) == 0 {
		// 2. 所有条件都有索引，检查是否是最优索引

	} else if len(candidateIndexes) == 1 {
		suggestIndex(candidateIndexes[0])
	} else {

		// Greedy algorithm
		candidateCols := possibleIndexes.getCandidateCols()
		if len(candidateCols) == 0 {
			return
		}
		colMatrix := new2DMatrix(len(candidateIndexes), len(candidateCols))
		colIdxMap := map[string]int{}
		for i, col := range candidateCols {
			colIdxMap[col.Col] = i
		}

		for i, idx := range candidateIndexes {
			for _, col := range idx.cols() {
				colMatrix[i][colIdxMap[col.Col]] = 1
			}
		}

		for len(colMatrix) > 0 {
			matrix, cols := cnfSuggestIndexGreedy(colMatrix, candidateCols)
			index := newSqlAbstractIndexColExpr()
			for _, col := range cols {
				index.add(&sqlAbstractTableColExpr{Col: col.Col, selectivity: col.selectivity})
			}

			suggestIndex(index)
			colMatrix = matrix
		}
	}
}

func new2DMatrix(rows, cols int) [][]int {
	matrix := make([][]int, rows)
	for i := 0; i < rows; i++ {
		matrix[i] = make([]int, cols)
	}
	return matrix
}

// suggest index by greedy algorithm
func cnfSuggestIndexGreedy(matrix [][]int, matrixCols []*sqlAbstractIndexColumn) ([][]int, []*sqlAbstractIndexColumn) {
	maxColCount := 0
	count := make([]int, len(matrixCols))
	maxColIdx := 0
	for j := 0; j < len(matrix[0]); j++ {
		for i := 0; i < len(matrix); i++ {
			if matrix[i][j] == 1 {
				count[j]++
			}
		}
		if count[j] > maxColCount {
			maxColCount = count[j]
			maxColIdx = j
		}
	}

	if maxColCount == 0 {
		return nil, nil
	}

	//
	mapColCounter := map[int]int{}
	for i := 0; i < len(matrix); i++ {
		if matrix[i][maxColIdx] == 1 {
			for j := 0; j < len(matrix[0]); j++ {
				if matrix[i][j] == 1 {
					mapColCounter[j]++
				}
			}
		}
	}

	for j, c := range mapColCounter {
		if c != maxColCount {
			delete(mapColCounter, j)
		}
	}

	indexFirstColIdx := maxColIdx
	indexCols := make([]*sqlAbstractIndexColumn, 0, len(mapColCounter))

	// combine index
	if len(mapColCounter) > 1 { // 最大列及其覆盖的列
		for j := range mapColCounter {
			indexCols = append(indexCols, matrixCols[j])
		}
		sort.Slice(indexCols, func(i, j int) bool {
			return indexCols[i].selectivity > indexCols[j].selectivity
		})
		for idx, col := range matrixCols {
			if col.Col == indexCols[0].Col {
				indexFirstColIdx = idx
				break
			}
		}
	} else {
		indexCols = append(indexCols, matrixCols[maxColIdx])
	}

	// prune
	for i := 0; i < len(matrix); {
		if matrix[i][indexFirstColIdx] == 1 {
			matrix = append(matrix[:i], matrix[i+1:]...)
		} else {
			i++
		}
	}

	return matrix, indexCols
}

func (tc *sqlAbstractTable) getTablePossibleIndexes(table string, minSelectivity float32) (*sqlAbstractIndexSetExpr, *tableInfo) {
	matchTables := []*sqlAbstractTable{}
	queue := []*sqlAbstractTable{tc}
	for len(queue) > 0 {
		sub := queue[0]
		queue = queue[1:]
		if sub.isTable("", table) {
			matchTables = append(matchTables, sub)
		}
		queue = append(queue, sub.subTables...)
	}
	if len(matchTables) == 0 {
		return nil, nil
	}

	indexes := newSqlAbstractIndexSetExpr()
	for _, tb := range matchTables {
		index := tb.possibleIndexes()
		for _, idx := range index.sets {
			indexes.addIndex(idx)
		}
	}

	tableInfo := matchTables[0].tableInfo

	for i := 0; i < indexes.len(); i++ {
		exprIndex := false
		for _, expr := range indexes.getIndex(i).cols() {
			if tableInfo.GetIndexCol(expr.Col) != nil {
				exprIndex = true
			}
		}
		if exprIndex {
			indexes.getIndex(i).hasIndexCol = true
		}
	}

	ignoreColTp := func(colName string) bool {
		colInfo := tableInfo.GetColumnByName(colName)
		if colInfo != nil {
			switch colInfo.Tp.GetType() {
			case mysql_type.TypeJSON, mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob,
				mysql_type.TypeLongBlob, mysql_type.TypeBlob:
				return true
			}
		}
		return false
	}

	for _, col := range indexes.getCols() {
		if ignoreColTp(col.Col) {
			col.ignore = 1
		}
	}

	selectivity, err := tc.ctx.GetColumnSelectivity(tableInfo.Table.Schema.O, tableInfo.Table.Name.O, indexes.getCandidateColName())
	if err != nil {
		slog.Error("GetColumnSelectivity failed", "error", err)
		return nil, nil
	}

	for _, col := range indexes.getCols() {
		if sel, ok := selectivity[col.Col]; ok {
			col.selectivity = sel
			if sel < minSelectivity {
				col.ignore = 2
			}
		}
	}

	sortFunc := func(cols []*sqlAbstractTableColExpr) {
		sort.Slice(cols, func(i, j int) bool {
			if cols[i].pushed == cols[j].pushed {
				return cols[i].selectivity > cols[j].selectivity
			}
			// 因为不确定数据库是否会下推，所以采用保守策略，下推列放后面
			if !cols[i].pushed {
				return true
			}
			return false
		})
	}

	for _, index := range indexes.getAllIndexes() {
		eqCol := []*sqlAbstractTableColExpr{}
		sortCol := []*sqlAbstractTableColExpr{}
		for _, col := range index.cols() {
			if sel, ok := selectivity[col.Col]; ok {
				col.selectivity = sel
			}
			if !indexes.getCol(col.Col).isIgnore() {
				if col.tp == tableColOpTypeOrder {
					sortCol = append(sortCol, col)
				} else {
					eqCol = append(eqCol, col)
				}
			}
		}
		if len(eqCol) == 0 && len(sortCol) == 0 {
			index.ignore = true
		} else {
			sortFunc(eqCol)
			sortFunc(sortCol)
			index.index.exprs = append(eqCol, sortCol...)
		}
	}

	return indexes, tableInfo
}

func (tc *sqlAbstractTable) possibleIndexes() *sqlAbstractIndexSetExpr {
	possibleIndexes := tc.whereExpr.toIndexSetExpr()
	return possibleIndexes
}

func (tc *sqlAbstractTable) newTopLevelTable() *sqlAbstractTable {
	tt := tc.newTable()
	tc.top.subTables = append(tc.top.subTables, tt)
	return tt
}

func (tc *sqlAbstractTable) newTableColExpr(col *ast.ColumnName, tp sqlAbstractTableColOpType) *sqlAbstractTableColExpr {
	tn := col.Table.O
	if tc.lowerTableName {
		tn = strings.ToLower(tn)
	}
	return &sqlAbstractTableColExpr{Column: col,
		Schema: col.Schema.O,
		Table:  tn,
		tp:     tp,
		Col:    col.Name.O}
}

func (tc *sqlAbstractTable) tableName() string {
	if tc.asName != "" {
		return tc.asName
	}
	if tc.astTableName != nil {
		return tc.astTableName.Name.O
	}
	return ""
}

func (tc *sqlAbstractTable) fullName() string {
	if tc.astTableName == nil {
		return ""
	}

	tbn := tc.astTableName.Schema.O
	if tbn != "" {
		tbn += "."
	}
	tbn += tc.astTableName.Name.O

	if tc.lowerTableName {
		return strings.ToLower(tbn)
	}
	return tbn
}

func (tc *sqlAbstractTable) newTable() *sqlAbstractTable {
	return &sqlAbstractTable{
		lowerTableName: tc.lowerTableName,
		top:            tc.top,
		ctx:            tc.ctx,
		pushdownExpr:   true,
	}
}

func (tc *sqlAbstractTable) pullSelectFields() {

	for _, sub := range tc.subTables {
		sub.pullSelectFields()
	}

	// select *, age as a
	// select u.*, e.*
	// select ... from () u join () e on u.id = e.id
	// select ... from () u

	if tc.astTableName != nil {
		schema := tc.astTableName.Schema.O
		table := tc.astTableName.Name.O
		fields := tc.selectFields.fields
		if len(fields) == 0 {
			fields = append(fields, &ast.SelectField{
				WildCard: &ast.WildCardField{},
			})
		}
		for _, sel := range fields {
			if sel.Expr != nil {
				if col, ok := sel.Expr.(*ast.ColumnNameExpr); ok {
					tc.selectFields.addCol(&sqlAbstractTableSelColExpr{
						Schema: schema,
						Table:  table,
						Col:    col.Name.Name.O,
						asName: sel.AsName.O,
					})
				}
			} else if sel.WildCard != nil && tc.tableInfo != nil { // add all columns
				for _, col := range tc.tableInfo.Columns {
					tc.selectFields.addCol(&sqlAbstractTableSelColExpr{
						Schema: schema,
						Table:  table,
						Col:    col.Name.Name.O,
					})
				}
			}
		}
	} else {
		fields := tc.selectFields.fields
		if len(fields) == 0 {
			fields = append(fields, &ast.SelectField{
				WildCard: &ast.WildCardField{},
			})
		}
		for _, sel := range fields {
			if sel.Expr != nil { // select id, u.name, age as a
				if col, ok := sel.Expr.(*ast.ColumnNameExpr); ok {
					var subCol *sqlAbstractTableSelColExpr
					if col.Name.Table.O != "" { // select u.id
						sub := tc.searchTable(col.Name.Schema.O, col.Name.Table.O)
						if sub != nil {
							subCol = sub.selectFields.getCol("", "", col.Name.Name.O)
						}
					} else { // select age , find column in sub tables
						subCol = tc.searchColumn(col.Name.Name.O)
					}
					if subCol != nil {
						subCol = subCol.Clone()
						if sel.AsName.O != "" {
							subCol.asName = sel.AsName.O
						}
						tc.selectFields.addCol(subCol)
					}
				}
			} else if sel.WildCard != nil {
				if sel.WildCard.Table.O != "" { // select u.*
					sub := tc.searchTable(sel.WildCard.Schema.O, sel.WildCard.Table.O)
					if sub != nil {
						for _, subCol := range sub.selectFields.cols {
							subCol.Table = sub.asName
							if subCol.Table == "" && sub.astTableName != nil {
								subCol.Table = sub.astTableName.Name.O
							}
							tc.selectFields.addCol(subCol)
						}
					}
				} else { // select * : add all cols from all sub tables
					for _, sub := range tc.subTables {
						for _, subCol := range sub.selectFields.cols {
							subCol = subCol.Clone()
							subCol.Table = sub.asName
							if subCol.Table == "" && sub.astTableName != nil {
								subCol.Table = sub.astTableName.Name.O
							}
							tc.selectFields.addCol(subCol)
						}
					}
				}
			}
		}
	}
}

func (tc *sqlAbstractTable) searchTable(schema string, name string) *sqlAbstractTable {
	for _, sub := range tc.subTables {
		if sub.isTable(schema, name) {
			return sub
		}
	}
	return nil
}

func (tc *sqlAbstractTable) searchColumn(colName string) *sqlAbstractTableSelColExpr {
	for _, sub := range tc.subTables {
		col := sub.selectFields.getCol("", "", colName)
		if col != nil {
			return col
		}
	}
	return nil
}

func (tc *sqlAbstractTable) isSameTableName(a, b string) bool {
	if !tc.lowerTableName {
		return a == b
	}
	return strings.EqualFold(a, b)
}

func (tc *sqlAbstractTable) isTable(schema string, table string) bool {
	if schema != "" && tc.astTableName != nil && tc.astTableName.Schema.O != schema {
		return false
	}
	if tc.asName != "" {
		return tc.isSameTableName(tc.asName, table)
	}
	if tc.astTableName != nil {
		return tc.isSameTableName(tc.astTableName.Name.O, table)
	}
	return false
}

func (tc *sqlAbstractTable) addSubTable(sub *sqlAbstractTable) {
	if sub == nil || sub == tc {
		return
	}

	tc.subTables = append(tc.subTables, sub)
}

func (tc *sqlAbstractTable) addCols(col ...*sqlAbstractTableColExpr) {
	for _, c := range col {
		if c == nil {
			continue
		}
		switch c.tp {
		case tableColOpTypeUsing:
			tc.using.add(c)
		case tableColOpTypeOrder:
			tc.ords.add(c)
		}
	}
}

func (tc *sqlAbstractTable) addJoinOn(col ...*sqlAbstractTableColExpr) {
	for _, c := range col {
		if c == nil {
			continue
		}
		tc.joinOn.add(c)
	}
}

///
/// table expression
///

type sqlAbstractTableExpr interface {
	add(...sqlAbstractTableExpr)
	empty() bool
}

type sqlAbstractTableColOpType int

const (
	tableColOpTypeEqual sqlAbstractTableColOpType = iota
	tableColOpTypeUsing sqlAbstractTableColOpType = iota
	tableColOpTypeRange sqlAbstractTableColOpType = iota
	tableColOpTypeOrder sqlAbstractTableColOpType = iota
)

type sqlAbstractTableColExpr struct {
	Column      *ast.ColumnName
	Schema      string
	Table       string
	Col         string
	tp          sqlAbstractTableColOpType
	selectivity float32
	pushed      bool
}

func (tc *sqlAbstractTableColExpr) add(...sqlAbstractTableExpr) {
}

func (tc *sqlAbstractTableColExpr) id() string {
	if tc.Table != "" {
		return tc.Table + "." + tc.Col
	}
	return tc.Col
}

func (ta *sqlAbstractTableColExpr) empty() bool {
	return false
}

type sqlAbstractTableColExprSet struct {
	cols map[string]*sqlAbstractTableColExpr
}

func (t *sqlAbstractTableColExprSet) add(col *sqlAbstractTableColExpr) {
	if t.cols == nil {
		t.cols = map[string]*sqlAbstractTableColExpr{}
	}
	if _, ok := t.cols[col.id()]; !ok {
		t.cols[col.id()] = col
	}
}

type sqlAbstractTableOrExpr struct {
	expr []sqlAbstractTableExpr
}

func (to *sqlAbstractTableOrExpr) add(expr ...sqlAbstractTableExpr) {
	for _, e := range expr {
		if e.empty() {
			continue
		}
		to.expr = append(to.expr, e)
	}
}

func (to *sqlAbstractTableOrExpr) empty() bool {
	return len(to.expr) == 0
}

type sqlAbstractTableAndExpr struct {
	expr []sqlAbstractTableExpr
}

func (ta *sqlAbstractTableAndExpr) add(expr ...sqlAbstractTableExpr) {
	for _, e := range expr {
		if e == nil || e.empty() {
			continue
		}
		ta.expr = append(ta.expr, e)
	}
}

func (ta *sqlAbstractTableAndExpr) empty() bool {
	return len(ta.expr) == 0
}

type sqlAbstractTableColExprCnf struct {
	exprs []*sqlAbstractTableColExpr
}

func (s *sqlAbstractTableColExprCnf) empty() bool {
	return s.len() == 0
}

func (s *sqlAbstractTableColExprCnf) len() int {
	return len(s.exprs)
}

func (s *sqlAbstractTableColExprCnf) sortByColumnName() {
	sort.Slice(s.exprs, func(i, j int) bool {
		return s.exprs[i].Col < s.exprs[j].Col
	})
}

func (s *sqlAbstractTableColExprCnf) sortBySelectivity() {
	sort.Slice(s.exprs, func(i, j int) bool {
		return s.exprs[i].selectivity > s.exprs[j].selectivity
	})
}

// A ⋀ A = A
func (s *sqlAbstractTableColExprCnf) add(c *sqlAbstractTableColExpr) {
	for i, e := range s.exprs {
		if e.Schema == c.Schema && e.Table == c.Table && e.Col == c.Col {
			if e.tp > c.tp {
				// 对于下推的表达式，如果已经有了，且不是Order，则不做下推
				// 因为下推是否走索引是不确定的
				if c.pushed && e.tp != tableColOpTypeOrder {
					return
				}
				s.exprs[i] = c
			}
			return
		}
	}
	s.exprs = append(s.exprs, c)
}

// table col expr dnf
type sqlAbstractTableColExprDnf struct {
	exprs []*sqlAbstractTableColExprCnf
}

func (tdf *sqlAbstractTableColExprDnf) getCol(i, j int) *sqlAbstractTableColExpr {
	return tdf.exprs[i].exprs[j]
}

func (tdf *sqlAbstractTableColExprDnf) delCol(i, j int) {
	tdf.exprs[i].exprs = append(tdf.exprs[i].exprs[:j], tdf.exprs[i].exprs[j+1:]...)
}

func (tdf *sqlAbstractTableColExprDnf) addCol(col *sqlAbstractTableColExpr) {
	for _, expr := range tdf.exprs {
		expr.add(col)
	}
}

func (t *sqlAbstractTableColExprDnf) toIndexSetExpr() *sqlAbstractIndexSetExpr {
	indexes := []*sqlAbstractIndexColExpr{}
	for _, expr := range t.exprs {
		indexes = append(indexes, t.toIndexColExpr(expr))
	}

	for i := 0; i < len(indexes); {
		for j := i + 1; j < len(indexes); {
			if indexes[i].equal(indexes[j]) {
				indexes = append(indexes[:j], indexes[j+1:]...)
				continue
			}
			j++
		}
		i++
	}

	indexSet := newSqlAbstractIndexSetExpr()
	indexSet.addIndex(indexes...)
	return indexSet
}

func (t *sqlAbstractTableColExprDnf) toIndexColExpr(cnf *sqlAbstractTableColExprCnf) *sqlAbstractIndexColExpr {
	nameScoreMap := make(map[string]*sqlAbstractTableColExpr)
	for _, expr := range cnf.exprs {
		if existing, ok := nameScoreMap[expr.Col]; ok {
			if expr.tp < existing.tp {
				nameScoreMap[expr.Col] = expr
			}
		} else {
			nameScoreMap[expr.Col] = expr
		}
	}

	result := &sqlAbstractIndexColExpr{
		index: &sqlAbstractTableColExprCnf{},
	}
	for _, expr := range nameScoreMap {
		result.index.add(expr)
	}

	result.index.sortByColumnName()

	for i, col := range result.index.exprs {
		if i == 0 {
			result.id = col.Col
		} else {
			result.id += "." + col.Col
		}
	}

	return result
}

func (tdf *sqlAbstractTableColExprDnf) add(expr *sqlAbstractTableColExprCnf) {
	tdf.exprs = append(tdf.exprs, expr)
}

// DNF ⋀ DNF = (A ⋁ B ) ⋀ (C ⋁ D)
// 1. distributive law :  => (A ⋀ (C ⋁ D)) ⋁ (B ⋀ (C ⋁ D))
// 2. distributive law :  => ((A ⋀ C) ⋁ (A ⋀ D)) ⋁ ((B ⋀ C) ⋁ (B ⋀ D))
// 3. associative law  :  => (A ⋀ C) ⋁ (A ⋀ D) ⋁ (B ⋀ C) ⋁ (B ⋀ D)
func (tde *sqlAbstractTableColExprDnf) cartesianProduct(b *sqlAbstractTableColExprDnf) {
	if b.empty() {
		return
	}
	if tde.empty() {
		tde.exprs = b.exprs
		return
	}

	res := []*sqlAbstractTableColExprCnf{}
	for _, x := range tde.exprs {
		for _, y := range b.exprs {
			cnf := &sqlAbstractTableColExprCnf{}
			cnf.exprs = append(cnf.exprs, x.exprs...)
			for _, expr := range y.exprs {
				cnf.add(expr)
			}
			res = append(res, cnf)
		}
	}

	tde.exprs = res
}

func (tdf *sqlAbstractTableColExprDnf) empty() bool {
	return len(tdf.exprs) == 0
}

// index expr

func newSqlAbstractIndexSetExpr() *sqlAbstractIndexSetExpr {
	return &sqlAbstractIndexSetExpr{
		sets: []*sqlAbstractIndexColExpr{},
		cols: map[string]*sqlAbstractIndexColumn{},
	}
}

type sqlAbstractIndexSetExpr struct {
	sets []*sqlAbstractIndexColExpr
	cols map[string]*sqlAbstractIndexColumn
}

func (s *sqlAbstractIndexSetExpr) getAllIndexes() []*sqlAbstractIndexColExpr {
	return s.sets
}

func (s *sqlAbstractIndexSetExpr) getCandidateIndexes() []*sqlAbstractIndexColExpr {
	indexes := []*sqlAbstractIndexColExpr{}
	for _, index := range s.sets {
		if !index.hasIndexCol && !index.ignore {
			indexes = append(indexes, index)
		}
	}
	return indexes
}

func (s *sqlAbstractIndexSetExpr) getIndex(i int) *sqlAbstractIndexColExpr {
	return s.sets[i]
}

func (s *sqlAbstractIndexSetExpr) getCol(name string) *sqlAbstractIndexColumn {
	return s.cols[name]
}

func (s *sqlAbstractIndexSetExpr) getCols() []*sqlAbstractIndexColumn {
	cols := []*sqlAbstractIndexColumn{}
	for _, col := range s.cols {
		cols = append(cols, col)
	}
	return cols
}

func (s *sqlAbstractIndexSetExpr) getCandidateCols() []*sqlAbstractIndexColumn {
	cols := []*sqlAbstractIndexColumn{}
	for _, c := range s.cols {
		if c.ignore == 0 {
			cols = append(cols, c)
		}
	}
	return cols
}

func (s *sqlAbstractIndexSetExpr) getCandidateColName() []string {
	cols := []string{}
	for _, c := range s.cols {
		if c.ignore == 0 {
			cols = append(cols, c.Col)
		}
	}
	return cols
}

func (s *sqlAbstractIndexSetExpr) getIgnoreCols() ([]string, []string, []string, []string) {
	ignoreSelCols := []string{}
	ignoreSelSelectivity := []string{}
	ignoreTpCols := []string{}
	ignoreTpSelectivity := []string{}
	for _, col := range s.cols {
		if col.isIgnore() {
			sel := selectivityPrintText(col.selectivity * 100)
			if col.ignore == 2 {
				ignoreSelCols = append(ignoreSelCols, col.Col)
				ignoreSelSelectivity = append(ignoreSelSelectivity, sel)
			} else if col.ignore == 1 {
				ignoreTpCols = append(ignoreTpCols, col.Col)
				ignoreTpSelectivity = append(ignoreTpSelectivity, sel)
			}
		}
	}
	return ignoreSelCols, ignoreSelSelectivity, ignoreTpCols, ignoreTpSelectivity
}

func (s *sqlAbstractIndexSetExpr) addIndex(indexes ...*sqlAbstractIndexColExpr) {
	for _, index := range indexes {
		if index.len() == 0 {
			continue
		}
		equal := false
		for _, e := range s.sets {
			if e.equal(index) {
				equal = true
				break
			}
		}
		if !equal {
			s.sets = append(s.sets, index)
			for _, col := range index.index.exprs {
				if _, ok := s.cols[col.Col]; !ok {
					s.cols[col.Col] = &sqlAbstractIndexColumn{Col: col.Col}
				}
			}
		}
	}
}

func (s *sqlAbstractIndexSetExpr) len() int {
	return len(s.sets)
}

type sqlAbstractIndexColumn struct {
	Col         string
	ignore      int
	selectivity float32
}

func (s *sqlAbstractIndexColumn) isIgnore() bool {
	return s.ignore != 0
}

type sqlAbstractIndexColExpr struct {
	id          string
	index       *sqlAbstractTableColExprCnf
	hasIndexCol bool
	ignore      bool
}

func newSqlAbstractIndexColExpr() *sqlAbstractIndexColExpr {
	return &sqlAbstractIndexColExpr{
		index: &sqlAbstractTableColExprCnf{
			exprs: []*sqlAbstractTableColExpr{},
		},
	}
}

func (s *sqlAbstractIndexColExpr) clear() {
	s.id = ""
	s.index.exprs = s.index.exprs[:0]
	s.hasIndexCol = false
}

func (s *sqlAbstractIndexColExpr) add(c *sqlAbstractTableColExpr) {
	s.index.add(c)
}

func (s *sqlAbstractIndexColExpr) get(i int) *sqlAbstractTableColExpr {
	return s.index.exprs[i]
}

func (i *sqlAbstractIndexColExpr) cols() []*sqlAbstractTableColExpr {
	return i.index.exprs
}

func (i *sqlAbstractIndexColExpr) len() int {
	return i.index.len()
}

func (i *sqlAbstractIndexColExpr) equal(o *sqlAbstractIndexColExpr) bool {
	if i.id == o.id && i.index.len() == o.index.len() {
		for j := 0; j < i.index.len(); j++ {
			if i.index.exprs[j].tp != o.index.exprs[j].tp {
				return false
			}
		}
		return true
	}
	return false
}

func sqlAbstractTableColExprToDnf(expr sqlAbstractTableExpr) sqlAbstractTableColExprDnf {
	exprs := sqlAbstractTableColExprToDnfSlice(expr)
	dnf := sqlAbstractTableColExprDnf{}
	for _, cnf := range exprs {
		dnf.add(&sqlAbstractTableColExprCnf{exprs: cnf})
	}
	return dnf
}

func sqlAbstractTableColExprToDnfSlice(expr sqlAbstractTableExpr) [][]*sqlAbstractTableColExpr {
	switch e := expr.(type) {
	case *sqlAbstractTableColExpr: // leaf node
		return [][]*sqlAbstractTableColExpr{{e}}
	case *sqlAbstractTableOrExpr:
		// or node : dnf recursively and combine results
		result := [][]*sqlAbstractTableColExpr{}
		for _, child := range e.expr {
			result = append(result, sqlAbstractTableColExprToDnfSlice(child)...)
		}
		return result
	case *sqlAbstractTableAndExpr:
		// and node : cartesian product of child results
		results := [][][]*sqlAbstractTableColExpr{}
		for _, child := range e.expr {
			results = append(results, sqlAbstractTableColExprToDnfSlice(child))
		}
		return sqlAbstractTableExprCartesianProduct(results)
	default:
		panic(fmt.Sprintf("unknown table expr type: %T", expr))
	}
}

func sqlAbstractTableExprCartesianProduct(lists [][][]*sqlAbstractTableColExpr) [][]*sqlAbstractTableColExpr {

	if len(lists) == 0 {
		return [][]*sqlAbstractTableColExpr{}
	}

	result := [][]*sqlAbstractTableColExpr{{}}
	for _, lst := range lists {
		var newResult [][]*sqlAbstractTableColExpr
		for _, x := range result {
			for _, y := range lst {
				// combine x and y
				newCombination := append([]*sqlAbstractTableColExpr{}, x...)
				newCombination = append(newCombination, y...)
				newResult = append(newResult, newCombination)
			}
		}
		result = newResult
	}
	return result
}

//
// table sel fields
//

type sqlAbstractTableSelColExpr struct {
	Schema string
	Table  string
	Col    string
	asName string
}

func (t *sqlAbstractTableSelColExpr) Clone() *sqlAbstractTableSelColExpr {
	return &sqlAbstractTableSelColExpr{
		Schema: t.Schema,
		Table:  t.Table,
		Col:    t.Col,
		asName: t.asName,
	}
}

type sqlAbstractTableSelFieldColExprs struct {
	fields []*ast.SelectField
	cols   []*sqlAbstractTableSelColExpr
}

func (t *sqlAbstractTableSelFieldColExprs) getCol(schema, table, col string) *sqlAbstractTableSelColExpr {
	for _, c := range t.cols {
		if schema != "" && c.Schema != schema {
			continue
		}
		if table != "" && c.Table != table {
			continue
		}
		if c.Col == col || col == c.asName {
			return c
		}
	}
	return nil
}

func (t *sqlAbstractTableSelFieldColExprs) addCol(col *sqlAbstractTableSelColExpr) {
	t.cols = append(t.cols, col)
}

func (tsf *sqlAbstractTableSelFieldColExprs) addField(field *ast.SelectField) {
	tsf.fields = append(tsf.fields, field)
}
