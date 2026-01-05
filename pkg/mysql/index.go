package mysql

import (
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/pingcap/tidb/pkg/parser/ast"
	mysql_type "github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"git.imgo.tv/ft/sql-gunyu/pkg/collections"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"git.imgo.tv/ft/sql-gunyu/pkg/util"
)

var (
	IndexSuggestionMessageJoin      = &i18n.Message{ID: "IndexSuggestionMessageJoin", Other: ", "}
	IndexSuggestionMessageOr        = &i18n.Message{ID: "IndexSuggestionMessageOr", Other: "or"}
	IndexSuggestionColumnStatsIndex = &i18n.Message{ID: "IndexSuggestionColumnInfo",
		Other: "Column cardinality {{.Cardinality}}, selectivity {{.Selectivity}} (from MySQL statistics table)"}
	IndexSuggestionColumnStatsSample = &i18n.Message{ID: "IndexSuggestionColumnStatsSample",
		Other: "Column cardinality {{.Cardinality}}, selectivity {{.Selectivity}} (from sampling {{.SampleRows}} rows, data may be inaccurate)"}
	IndexSuggestionWarning = &i18n.Message{ID: "IndexSuggestionWarning",
		Other: "Index suggestions are for reference only. Developers should decide how to optimize. Data is from sampling and may be inaccurate."}
	IndexSuggestionWarningColumnSelectivity = &i18n.Message{ID: "IndexSuggestionWarningColumnSelectivity",
		Other: "Column ({{.Column}}) selectivity ({{.Selectivity}}) is too low, not suitable for indexing"}
	IndexSuggestionWarningColumnType = &i18n.Message{ID: "IndexSuggestionWarningColumnType", Other: "Column ({{.Column}}) type is not suitable for indexing"}
	causalMessageKey                 = "CausalMessage"
	IndexSuggestionNewSingle         = &i18n.Message{ID: "IndexSuggestionNewSingle",
		Other: "Create single-column index on column ({{.Column}}), selectivity ({{.Selectivity}}){{.Warning}}"}
	IndexSuggestionNewCombine = &i18n.Message{ID: "IndexSuggestionNewCombine",
		Other: "Create composite index on columns ({{.Column}}), column selectivities are ({{.ColumnSelectivity}}), estimated index selectivity is ({{.Selectivity}}){{.Warning}}"}
	IndexSuggestionNewIndexIsBetter = &i18n.Message{ID: "IndexSuggestionNewIndexIsBetter",
		Other: "A better index can be created on columns ({{.NewIndexColumn}}), selectivity is ({{.NewIndexSelectivity}}){{.Warning}}"}

	// no common CNF
	IndexSuggestionHintIgnoreIndexNoCommonCNF = &i18n.Message{ID: "IndexSuggestionHintIgnoreIndexNoCommonCNF",
		Other: "Using ignore index({{.Index}}) causes some conditions ({{.Condition}}) to have no available index. Consider removing force index."}
	IndexSuggestionHintForceIndexNoCommonCNF = &i18n.Message{ID: "IndexSuggestionHintForceIndexNoCommonCNF",
		Other: "Using force index({{.Index}}) causes some conditions to be unable to use this index. Consider removing force index."}

	// hint no cover common CNF
	IndexSuggestionHintForceIndexNoCoverColumn = &i18n.Message{ID: "IndexSuggestionHintForceIndexNoCoverColumn",
		Other: "Force index does not cover any common columns ({{.Column}}). Consider removing force index."}

	IndexSuggestionBestExistIndex = &i18n.Message{ID: "IndexSuggestionBestExistIndex",
		Other: "Among matching indexes, index ({{.Index}}) has selectivity ({{.Selectivity}}) and covers columns ({{.Column}}). It is the best among existing indexes."}
	IndexSuggestionHintIgnoreIsBestRemoveIt = &i18n.Message{ID: "IndexSuggestionHintIgnoreIsBestRemoveIt",
		Other: "Among matching indexes, index ({{.Index}}) has the highest selectivity ({{.Selectivity}}) and covers columns ({{.Column}}). Consider removing ignore index."}
	IndexSuggestionHintOtherIndexIsBetterThanForceIndex = &i18n.Message{ID: "IndexSuggestionHintOtherIndexIsBetterThanForceIndex",
		Other: "Force index ({{.ForceIndex}}) with highest selectivity ({{.ForceIndexSelectivity}}) covers columns ({{.ForceIndexColumn}}), but index ({{.OtherIndex}}) has selectivity ({{.OtherIndexSelectivity}}) and covers columns ({{.OtherIndexColumn}}), so index ({{.OtherIndex}}) is better. Consider removing force index."}
	IndexSuggestionHintNewIndexIsBetterThanForceIndex = &i18n.Message{ID: "IndexSuggestionHintNewIndexIsBetterThanForceIndex",
		Other: "Force index ({{.ForceIndex}}) with highest selectivity ({{.ForceIndexSelectivity}}) covers columns ({{.ForceIndexColumn}}), but a better index can be created on columns ({{.NewIndexColumn}}) with selectivity ({{.NewIndexSelectivity}}). Consider removing force index and creating a new index."}

	//
	IndexSuggestionHintForceNoEqualNoCoverOrderGroupCols = &i18n.Message{ID: "IndexSuggestionHintForceNoEqualNoCoverOrderGroupCols",
		Other: "Force index ({{.Index}}) does not cover ORDER BY or GROUP BY columns ({{.Column}}). Consider removing force index."}
	IndexSuggestionHintIgnoreNoEqualNoCoverOrderGroupCols = &i18n.Message{ID: "IndexSuggestionHintIgnoreNoEqualNoCoverOrderGroupCols",
		Other: "Using ignore index ({{.Index}}) prevents ORDER BY or GROUP BY columns ({{.Column}}) from using indexes. Consider removing ignore index."}

	IndexSuggestionTableInfoIndexInfo = &i18n.Message{
		ID:    "IndexSuggestionTableInfoIndexInfo",
		Other: "Index {{.Index}}: covers columns ({{.Columns}}), selectivity ({{.Selectivity}})",
	}
	IndexSuggestionNewIndexWarningLowSelectivity = &i18n.Message{ID: "IndexSuggestionNewIndexWarningLowSelectivity",
		Other: " [Index selectivity is low, may not be suitable for indexing]"}
	IndexSuggestionNewIndexWarningLowTableCount = &i18n.Message{ID: "IndexSuggestionNewIndexWarningLowTableCount",
		Other: " [Table row count is low, may not be suitable for indexing]"}
	IndexSuggestionNewIndexWarningInAdequateButNoFileSort = &i18n.Message{ID: "IndexSuggestionNewIndexWarningInAdequateButNoFileSort",
		Other: " [New index selectivity is not ideal, but can avoid sorting]"}

	IndexSuggestionNotOptIndexExplainRows = &i18n.Message{ID: "IndexSuggestionNotOptIndexExplainRows",
		Other: "Based on EXPLAIN results, scanned rows ({{.Rows}}) is low. No index optimization needed."}
)

const (
	MinNewIndexSelectivity = 0.05
	MinNewIndexTableCount  = 10000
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
		mg.suggestionTableIndex(table, tableName, nil, ctx.GetLanguage(), tableSuggestion)
	}

	return suggestions, nil
}

func (mg *MysqlGroup) suggestIndexByExplain(ctx *db.DBContext, astNode ast.StmtNode, explainRes *SQLExplainResult) (*SQLIndexSuggestion, error) {
	fullScanTableRows := []*ExplainRow{}
	noUseIndexRows := []*ExplainRow{}
	fullScanIndexRows := []*ExplainRow{}
	for _, res := range explainRes.ExplainRows {
		if res.accessTypeIsAll() {
			if res.noPossibleIndex() {
				fullScanTableRows = append(fullScanTableRows, &res)
			} else {
				// Index is not suitable, or some OR conditions have no index
				noUseIndexRows = append(noUseIndexRows, &res)
			}
		}
		if res.AccessType.RawValue == explainAccessTypeIndex {
			fullScanIndexRows = append(fullScanIndexRows, &res)
		}
	}

	suggestions := &SQLIndexSuggestion{}

	// abstract table
	table := mg.parseAbstractTable(ctx, astNode)
	if table == nil {
		return suggestions, nil
	}
	if len(fullScanIndexRows) == 0 && len(noUseIndexRows) == 0 && len(fullScanTableRows) == 0 {
		for _, row := range explainRes.ExplainRows {
			tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
			suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
			mg.suggestionTableIndex(table, row.TableName, &row, ctx.GetLanguage(), tableSuggestion)
		}
		return suggestions, nil
	}

	// full table scan
	for _, row := range fullScanTableRows {
		tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
		mg.suggestionTableIndex(table, row.TableName, row, ctx.GetLanguage(), tableSuggestion)
		if len(tableSuggestion.Optimize) > 0 ||
			len(tableSuggestion.TableInfo.Columns) > 0 ||
			len(tableSuggestion.TableInfo.Indexes) > 0 {
			suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		}
	}

	for _, row := range noUseIndexRows {
		tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
		mg.suggestionTableIndex(table, row.TableName, row, ctx.GetLanguage(), tableSuggestion)
		if len(tableSuggestion.Optimize) > 0 ||
			len(tableSuggestion.TableInfo.Columns) > 0 ||
			len(tableSuggestion.TableInfo.Indexes) > 0 {
			suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		}
	}

	for _, row := range fullScanIndexRows {
		tableSuggestion := newIndexSuggestion(row.TableName, ctx.GetLanguage())
		mg.suggestionTableIndex(table, row.TableName, row, ctx.GetLanguage(), tableSuggestion)
		suggestions.Suggestion = append(suggestions.Suggestion, tableSuggestion)
		tableSuggestion.Optimize = append(tableSuggestion.Optimize, &IndexSuggestionOptimizeIndex{
			Text: []string{locale.Localize(ctx.GetLanguage(), &i18n.Message{ID: "IndexSuggestionExplainAccessTypeIndexCheckWhere",
				Other: "Database is performing full scan on index {{.Index}}. Please verify if WHERE conditions are effective or if query range is too large."},
				map[string]interface{}{
					"Index": row.Key,
				},
			)},
		})
	}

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
func (mg *MysqlGroup) parseAbstractTable(ctx *db.DBContext, astNode ast.StmtNode) *sqlAbstractTable {
	if astNode == nil {
		return nil
	}

	tc := &sqlAbstractTable{
		ctx:            ctx,
		lowerTableName: ctx.LowerCaseTableName(),
	}
	tc.top = tc

	switch stmt := astNode.(type) {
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
	tc.projection()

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

		// @TODO If GROUP BY uses columns from subqueries or CTEs, and ORDER BY uses post-aggregation columns, ignore them
		if stmt.GroupBy != nil {
			for _, gb := range stmt.GroupBy.Items {
				col := helper.ToColumnName(gb.Expr)
				if col != nil {
					tc2.addCols(tc2.newTableColExpr(col, tableColOpTypeGroup))
				}
			}
		}

		// Sorting comes after grouping
		if stmt.OrderBy != nil {
			for _, ob := range stmt.OrderBy.Items {
				tp := tableColOpTypeOrder
				if ob.Desc {
					tp = tableColOpTypeOrderDesc
				}
				col := helper.ToColumnName(ob.Expr)
				if col != nil {
					tc2.addCols(tc2.newTableColExpr(col, tp))
				}
			}
		}

		// whereExpr
		if stmt.Where != nil {
			expr := sqlAbstractTableColExprToDnf(tc2.parseWhereExpr(stmt.Where))
			if len(expr.exprs) > 0 {
				tc2.whereExpr = expr
			}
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
				tp := tableColOpTypeOrder
				if order.Desc {
					tp = tableColOpTypeOrderDesc
				}
				col := helper.ToColumnName(order.Expr)
				if col != nil {
					tc2.addCols(tc2.newTableColExpr(col, tp))
				}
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
					tc.addCols(tc.newTableColExpr(col, tableColOpTypeJoin))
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
		ti, err := tc.ctx.GetTableInfo(stmt.Schema.O, stmt.Name.O)
		if err != nil {
			slog.Error("GetSchemaTable failed", "error", err, "schema", stmt.Schema.O, "table", stmt.Name.O)
		}
		if ti != nil {
			tc.tableInfo = ti
		}
		if len(stmt.IndexHints) > 0 {
			tc.indexHint = stmt.IndexHints
			for _, hint := range stmt.IndexHints {
				if len(hint.IndexNames) > 0 && hint.HintScope == ast.HintForScan &&
					(hint.HintType == ast.HintForce || hint.HintType == ast.HintIgnore) {
					tc.checkHint = true
					break
				}
			}
		}
	default:
		return tc.parseAstNode(stmt)
	}
	return tc
}

// @TODO For expressions, not all cases allow index merging.
// Complex expressions may not work.
// Index merge also has certain conditions: https://dev.mysql.com/doc/refman/8.0/en/index-merge-optimization.html
// For deeply nested expressions containing OR, all paths should be traversed to calculate cost and select the optimal index.
// Also, a table may be queried in multiple places in one SQL statement with different column conditions, so conditions cannot simply be pushed down entirely.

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
				andExpr.add(tc.newTableColExpr(l, tableColOpTypeEqual))
			} else if expr.L != nil {
				andExpr.add(tc.parseWhereExpr(expr.L))
			}
			if r := helper.ToColumnName(expr.R); r != nil {
				andExpr.add(tc.newTableColExpr(r, tableColOpTypeEqual))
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
				andExpr.add(tc.newTableColExpr(l, tableColOpTypeRange))
			} else if expr.L != nil {
				andExpr.add(tc.parseWhereExpr(expr.L))
			}
			if r := helper.ToColumnName(expr.R); r != nil {
				andExpr.add(tc.newTableColExpr(r, tableColOpTypeRange))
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
				return tc.newTableColExpr(exprCol, tableColOpTypeEqual)
			}
		}
		return nil
	case *ast.BetweenExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)
			if exprCol != nil {
				return tc.newTableColExpr(exprCol, tableColOpTypeRange)
			}
		}
		return nil
	case *ast.PatternLikeOrIlikeExpr:
		if !expr.Not {
			exprCol := helper.ToColumnName(expr.Expr)
			if exprCol != nil {
				val, ok := expr.Pattern.(*test_driver.ValueExpr)
				if ok && (val.Datum.Kind() == test_driver.KindString || val.Datum.Kind() == test_driver.KindBytes) {
					data := val.Datum.GetBytes()
					// Prefix matching
					if len(data) > 0 && data[0] != '%' && data[0] != '_' {
						return tc.newTableColExpr(exprCol, tableColOpTypeRange)
					}
				}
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

func (tc *sqlAbstractTable) pushdown() {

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

	// pushdown: Push WHERE expressions to inner layers. Not all cases can be pushed down, and even if pushed, the database may not use it.
	// This is not database pushdown, but for reference.
	// For databases, cases that cannot be pushed down include:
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

	if tc.whereExpr.empty() && tc.ords.empty() && tc.joinOn.empty() && tc.using.empty() {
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
				// select u.id, u.age from (select * from users) u where u.age > 1;
				if col.Table != "" {
					if col.Table != tc.asName {
						expr.Table = col.Table
					}
					expr.Schema = col.Schema
				}
			}
		}
	}

	if tc.astTableName == nil {
		// join on , using
		for _, on := range tc.joinOn.cols.Values() {
			// logic or
			tc.whereExpr.add(&sqlAbstractTableColExprCnf{
				exprs: []*sqlAbstractTableColExpr{on},
			})
		}
		for _, using := range tc.using.cols.Values() {
			tc.whereExpr.add(&sqlAbstractTableColExprCnf{
				exprs: []*sqlAbstractTableColExpr{using},
			})
		}
		// orders
		for _, ord := range tc.ords.cols.Values() {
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
				// select u.age from (select * from users) u whereExpr u.age > 10
				// select u.age from (select u.id, u.age, o.id from users u join orders o ON u.id=o.user_id) u whereExpr u.age > 10
				if sub.isTable(expr.Schema, expr.Table, true) || expr.Table == "" {
					if sub.selectFields.getCol("", "", expr.Col) != nil {
						if sub.astTableName == nil {
							expr.pushed = true
						}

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

func (tc *sqlAbstractTable) projection() {
	// @TODO
	// Trim projection to facilitate subsequent covering index calculation
}

type sqlAbstractTable struct {
	top            *sqlAbstractTable
	ctx            *db.DBContext
	lowerTableName bool
	astTableName   *ast.TableName
	tableInfo      *db.TableInfo
	indexHint      []*ast.IndexHint
	checkHint      bool
	asName         string
	subTables      []*sqlAbstractTable
	pushdownExpr   bool // This layer does not accept outer layer conditions being pushed down
	joinOn         sqlAbstractTableColExprSet
	ords           sqlAbstractTableColExprSet
	using          sqlAbstractTableColExprSet
	selectFields   sqlAbstractTableSelFieldColExprs
	whereExpr      sqlAbstractTableColExprDnf
}

type IndexSuggestion struct {
	Schema    string                          `json:"schema"`
	Table     string                          `json:"table"`
	RawTable  string                          `json:"raw_table"`
	Diagnosis []string                        `json:"diagnosis"`
	Optimize  []*IndexSuggestionOptimizeIndex `json:"optimize"`
	TableInfo IndexSuggestionTableInfo        `json:"table_info"`
	Warnings  []string                        `json:"warnings"`
}

type IndexSuggestionTableInfo struct {
	Rows    int64    `json:"rows"`
	Columns []string `json:"columns"`
	Indexes []string `json:"indexes"`
}

func newIndexSuggestion(table string, lang string) *IndexSuggestion {
	return &IndexSuggestion{
		Table: table,
	}
}

type IndexSuggestionOptimizeIndex struct {
	Problem string   `json:"problem"`
	Text    []string `json:"text"` // The elements are in an OR relationship.
	SQL     []string `json:"sql"`  // The elements are in an OR relationship.
}

func newIndexSuggestionOptimizeIndex() *IndexSuggestionOptimizeIndex {
	return &IndexSuggestionOptimizeIndex{
		Text: []string{},
		SQL:  []string{},
	}
}

func selectivityPrintText(selectivity float32) string {
	return strconv.FormatFloat(float64(selectivity*100), 'f', 5, 64) + "%"
}

func (mg *MysqlGroup) suggestionTableIndex(tc *sqlAbstractTable, table string, explainRow *ExplainRow, lang string, suggestion *IndexSuggestion) {
	matchTables := []collections.Pair[*sqlAbstractTable, *sqlAbstractIndexSetExpr]{}

	for _, tbl := range tc.matchAbstractTable(table) {
		matchTables = append(matchTables, collections.Pair[*sqlAbstractTable, *sqlAbstractIndexSetExpr]{
			First:  tbl,
			Second: nil,
		})
	}

	if len(matchTables) == 0 {
		return
	}

	tableInfo := matchTables[0].First.tableInfo
	if tableInfo == nil {
		return
	}

	// if err := tc.ctx.UpdateStats(tableInfo.Table.Schema.O, tableInfo.Table.Name.O); err != nil {
	// 	slog.Error(
	// 		"UpdateStats failed",
	// 		"schema", tableInfo.Table.Schema.O,
	// 		"table", tableInfo.Table.Name.O,
	// 		"error", err.Error(),
	// 	)
	// 	return
	// }

	suggestion.Schema = tableInfo.Meta.Schema
	if suggestion.Schema == "" {
		suggestion.Schema = tc.ctx.Schema
	}
	suggestion.RawTable = tableInfo.Meta.Name

	for i := 0; i < len(matchTables); i++ {
		matchTables[i].Second = matchTables[i].First.possibleIndexes(tc.ctx, mg.config.MinColumnSelectivityForIndex)
	}

	for _, tb := range matchTables {
		// @TODO explain has not database name
		possibleIndexes := tb.Second

		ds := &indexSuggestionDecisionStrategy{
			mg:              mg,
			table:           tableInfo,
			ctx:             tc.ctx,
			explainRow:      explainRow,
			possibleIndexes: possibleIndexes,
			suggestion:      suggestion,
			abstractTable:   tb.First,
		}
		ds.action()
	}
}

type indexSuggestionDecisionStrategy struct {
	mg              *MysqlGroup
	table           *db.TableInfo
	ctx             *db.DBContext
	explainRow      *ExplainRow
	possibleIndexes *sqlAbstractIndexSetExpr
	suggestion      *IndexSuggestion
	abstractTable   *sqlAbstractTable

	/// cached
	tableInfo        *tableDefInfo
	candidateIndexes *sqlAbstractIndexSetExpr

	// hint
	isForceIndex bool
	hintIndexes  *collections.Map[string, *tableIndexInfo]

	// cached
	_cnfMatchedIndex          []*cnfIndexes
	_cnfCommonCNF             *sqlAbstractTableColExprCnf
	_cnfCommonColSet          *collections.Set[string]
	_cnfCommonOtherIndexCover *collections.Slice[*sqlAbstractIndexColExpr]
	_cnfCommonNewIndex        *sqlAbstractIndexColExpr
	_uniqIndexes              []*tableIndexInfo

	/// result
	err  error
	stop bool
}

func (i *indexSuggestionDecisionStrategy) stopped() bool {
	return i.err != nil || i.stop
}

func (i *indexSuggestionDecisionStrategy) setStop() {
	i.stop = true
}

type cnfIndexes struct {
	force  map[string]*collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]
	ignore map[string]*collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]
	other  map[string]*collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]
	cnf    *sqlAbstractIndexColExpr
}

func (isd *indexSuggestionDecisionStrategy) action() {

	// @TODO
	// When creating a new index, the following situations need to be evaluated and communicated to the user:
	// Disk space
	// Ratio of DQL to DML operations on the table
	// Index overlap degree

	// @TODO
	// Which index is better should be estimated based on the cost of the SQL using the index; but without data distribution info,
	// selecting based on selectivity is not really appropriate.
	// For example: condition WHERE col1 = 1 AND col2 > 10, need to consider data distribution of col1=1 and col2>10,
	// If using (col1,col2) index, how much data will be scanned, then estimate cost for comparison
	//

	// @TODO If explain exists and uses an index, it means all CNFs have indexes, so possible indexes CNF can be corrected
	//
	// If all CNFs have indexes
	// ├── Yes
	// │   └── Is hint index
	// │        └── Yes: hint index logic
	// │        └── No: optimize index logic
	// └── No
	//     └── miss index logic
	//
	if !isd.init() {
		return
	}

	if isd.possibleIndexes != nil && isd.possibleIndexes.len() > 0 {
		if isd.abstractTable.checkHint {
			isd.hintIndex()
		} else if isd.possibleIndexes.hasMissIndexCNF() {
			isd.missIndex()
		} else {
			isd.optimizeIndex()
		}
	}

	isd.suggestion.TableInfo.Rows = isd.tableInfo.Table.GetStats().GetTableRows()

	util.EachDo(isd.tableInfo.Table.Indexes, func(idx *tableIndexInfo) {
		idxText := locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionTableInfoIndexInfo, map[string]interface{}{
			"Index": idx.cons.Name,
			"Columns": strings.Join(util.EachForGet(idx.cons.Keys, func(i int) string {
				return idx.cons.Keys[i].Column.OrigColName()
			}), ","),
			"Selectivity": selectivityPrintText(idx.GetSelectivity()),
		})

		isd.suggestion.TableInfo.Indexes = append(isd.suggestion.TableInfo.Indexes, idxText)
	})

	if isd.possibleIndexes != nil && isd.possibleIndexes.len() > 0 {
		colsInfo := map[string]string{}
		isd.possibleIndexes.cols.Each(func(key string, col *sqlAbstractTableColExpr) {
			if _, ok := colsInfo[col.Col]; ok {
				return
			}
			colInfo := isd.colStatsToText(col)
			colsInfo[col.Col] = colInfo
			text := col.Col + " : " + colInfo
			isd.suggestion.TableInfo.Columns = append(isd.suggestion.TableInfo.Columns, text)
		})
	}
}

func (isd *indexSuggestionDecisionStrategy) colStatsToText(col *sqlAbstractTableColExpr) string {
	st := col.getStat()
	if st != nil {
		if st.statsFromIndex {
			return locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionColumnStatsIndex, map[string]interface{}{
				"Cardinality": st.cardinality,
				"Selectivity": selectivityPrintText(st.selectivity),
			})
		} else {
			return locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionColumnStatsSample, map[string]interface{}{
				"Cardinality": st.cardinality,
				"Selectivity": selectivityPrintText(st.selectivity),
				"SampleRows":  st.rows,
			})
		}
	}
	return ""
}

func (isd *indexSuggestionDecisionStrategy) missIndex() {

	missIndexes := isd.possibleIndexes.filterMissIndexes()
	if missIndexes.len() == 0 {
		return
	}
	missCandidateIndexes := missIndexes.getAllIndexes()

	// check possible index
	ignoreSelCols, ignoreSelSelectivity, ignoreTpCols, _ := missIndexes.getIgnoreCols()
	if len(ignoreSelCols) > 0 || len(ignoreTpCols) > 0 {
		if len(ignoreSelCols) > 0 {
			isd.suggestion.Diagnosis = append(isd.suggestion.Diagnosis, locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionWarningColumnSelectivity,
				map[string]interface{}{
					"Column":      strings.Join(ignoreSelCols, ","),
					"Selectivity": strings.Join(ignoreSelSelectivity, ","),
				}))
		}
		if len(ignoreTpCols) > 0 {
			isd.suggestion.Diagnosis = append(isd.suggestion.Diagnosis, locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionWarningColumnType,
				map[string]interface{}{
					"Column": strings.Join(ignoreTpCols, ","),
				}))
		}
	}

	if len(missCandidateIndexes) == 1 {
		newIndex := isd.newIndex(missCandidateIndexes[0], true)
		isd.newIndexSuggest(newIndex, true)
	} else {
		// Greedy algorithm
		candidateCols := missIndexes.getCandidateCols()
		if len(candidateCols) == 0 {
			return
		}
		colMatrix := new2DMatrix(len(missCandidateIndexes), len(candidateCols))
		colIdxMap := map[string]int{}
		for i, col := range candidateCols {
			colIdxMap[col.Col] = i
		}

		for i, idx := range missCandidateIndexes {
			for _, col := range idx.cols() {
				colMatrix[i][colIdxMap[col.Col]] = 1
			}
		}

		for len(colMatrix) > 0 {
			matrix, cols := cnfSuggestIndexGreedy(colMatrix, candidateCols)
			index := newSQLAbstractIndexColExpr()
			for _, col := range cols {
				index.add(col.copy())
			}
			newIndex := isd.newIndex(index, true)
			isd.newIndexSuggest(newIndex, true)
			colMatrix = matrix
		}
	}
}

func (isd *indexSuggestionDecisionStrategy) newIndex(possibleIndex *sqlAbstractIndexColExpr, statsSelectivity bool) *sqlAbstractIndexColExpr {
	if possibleIndex.len() == 0 {
		return possibleIndex
	}

	newIndex := possibleIndex

	// @TODO
	// Simple truncation here is not ideal. If truncating the SCAN columns at the end still yields high selectivity,
	// then SCAN columns should be preferentially truncated while keeping ORDER columns.
	// The cost of ORDER and GROUP operations is also very high.
	newIndex.truncate(isd.mg.config.MaxCombineIndexCount)

	if statsSelectivity {
		if newIndex.len() > 1 {
			statsCombinedIndexesSelectivity(isd.ctx, isd.table, []*sqlAbstractIndexColExpr{newIndex}, !isd.ctx.estimateSelectivity)
		} else {
			newIndex.selectivity = newIndex.get(0).getStat().GetSelectivity()
		}
	}

	return newIndex
}

func (isd *indexSuggestionDecisionStrategy) newIndexSuggest(possibleIndex *sqlAbstractIndexColExpr, enableSingleColIndex bool) {
	if possibleIndex.len() == 0 {
		return
	}

	newIndex := &IndexSuggestionOptimizeIndex{}
	isd.suggestion.Optimize = append(isd.suggestion.Optimize, newIndex)
	msg := isd.ctx.GetContextValueString(causalMessageKey)
	tableName := isd.tableInfo.TableNameO

	if len(msg) != 0 {
		newIndex.Problem = msg
	} else {
		newIndex.Problem = locale.Localize(isd.ctx.GetLanguage(), &i18n.Message{
			ID:    "IndexSuggestionNewIndexProblem",
			Other: "Columns ({{.Columns}}) lack indexes",
		}, map[string]interface{}{
			"Columns": strings.Join(possibleIndex.colNames(), ","),
		})
		possibleIndex.colNames()
	}

	if enableSingleColIndex || possibleIndex.len() == 1 {
		// Single column index
		indexCol := possibleIndex.get(0)
		warning := isd.newIndexWarning(indexCol.getStat().GetSelectivity(), isd.tableInfo.Table.GetStats().GetTableRows())

		newIndex.Text = append(newIndex.Text, locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionNewSingle,
			map[string]interface{}{
				"Column":      indexCol.Col,
				"Selectivity": selectivityPrintText(indexCol.getStat().GetSelectivity()),
				"Warning":     warning,
			}))
		newIndex.SQL = append(newIndex.SQL, isd.createIndexSQL(tableName, possibleIndex, true))
	}

	// Composite index
	if possibleIndex.len() > 1 {
		// Only consider composite indexes for WHERE conditions
		colNames := []string{}
		colSels := []string{}
		for _, col := range possibleIndex.cols() {
			colNames = append(colNames, col.Col)
			colSels = append(colSels, selectivityPrintText(col.getStat().GetSelectivity()))
		}

		warning := isd.newIndexWarning(possibleIndex.selectivity, isd.tableInfo.Table.GetStats().GetTableRows())
		newIndex.Text = append(newIndex.Text, locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionNewCombine,
			map[string]interface{}{
				"Column":            strings.Join(colNames, ","),
				"ColumnSelectivity": strings.Join(colSels, ","),
				"Selectivity":       selectivityPrintText(possibleIndex.selectivity),
				"Warning":           warning,
			}))
		newIndex.SQL = append(newIndex.SQL, isd.createIndexSQL(tableName, possibleIndex, false))
	}
}

func (isd *indexSuggestionDecisionStrategy) newIndexWarning(selectivity float32, tableCount int64) string {
	warnings := []string{}
	if selectivity < MinNewIndexSelectivity {
		warnings = append(warnings, locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionNewIndexWarningLowSelectivity, nil))
	}
	if tableCount < MinNewIndexTableCount {
		warnings = append(warnings, locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionNewIndexWarningLowTableCount, nil))
	}

	warning := ""
	if len(warnings) > 0 {
		joinChar := locale.Localize(isd.ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)
		warning = strings.Join(warnings, joinChar)
	}
	return warning
}

func (i *indexSuggestionDecisionStrategy) createIndexSQL(table string, index *sqlAbstractIndexColExpr, singleIndex bool) string {

	mysqlVer := i.ctx.getMySQLVersion()
	isMySQL8 := mysqlVer != nil && mysqlVer.IsMySQL() && mysqlVer.Major >= 8

	idxNameCols := []string{}
	idxColCols := []string{}
	for _, col := range index.cols() {
		idxNameCols = append(idxNameCols, col.Col)
		if col.tp.isOrderDesc() && isMySQL8 {
			idxColCols = append(idxColCols, col.Col+" DESC")
		} else {
			idxColCols = append(idxColCols, col.Col)
		}
		if singleIndex {
			break
		}
	}

	return fmt.Sprintf("CREATE INDEX idx_%s_%s ON %s (%s)", table, strings.Join(idxNameCols, "_"),
		table, strings.Join(idxColCols, ","))
}

func (i *indexSuggestionDecisionStrategy) indexCoverPK(index *sqlAbstractIndexColExpr) bool {

	primary := i.tableInfo.Table.GetPrimaryKey()
	primaryKeys := collections.NewSet[string]()
	if primary != nil {
		util.EachDo(primary.cons.Keys, func(i *ast.IndexPartSpecification) {
			primaryKeys.Add(i.Column.Name.O)
		})

		for _, col := range index.cols() {
			primaryKeys.Remove(col.Col)
		}

		if primaryKeys.Len() == 0 {
			return true
		}
	}
	return false
}

func (is *indexSuggestionDecisionStrategy) uniqIndexes() []*tableIndexInfo {
	// CREATE TABLE users (
	// 		id INT,
	// 		username VARCHAR(50),
	// 		PRIMARY KEY (id),
	// 		INDEX (username)
	//   );

	// CREATE TABLE users (
	// 		id INT,
	// 		username VARCHAR(50),
	// 		PRIMARY KEY (id),
	// 		KEY (username)
	//   );

	if is._uniqIndexes != nil {
		return is._uniqIndexes
	}

	is._uniqIndexes = util.Filter(is.tableInfo.Table.Indexes, func(i int) bool {
		if is.tableInfo.Table.Indexes[i].cons.Tp == ast.ConstraintUniq || is.tableInfo.Table.Indexes[i].cons.Tp == ast.ConstraintPrimaryKey ||
			is.tableInfo.Table.Indexes[i].cons.Tp == ast.ConstraintUniqIndex || is.tableInfo.Table.Indexes[i].cons.Tp == ast.ConstraintUniqKey { // Actually the parser does not use these two
			return true
		}
		return false
	})
	return is._uniqIndexes
}

func (is *indexSuggestionDecisionStrategy) indexCoverUK(index *sqlAbstractIndexColExpr) bool {
	uniqIndexes := is.uniqIndexes()
	idxCols := collections.NewSet[string]()
	// @TODO 应该看唯一键对应SQL是否是equal
	// select * from users where id < 10000 order by  age, score
	// 对于上面SQL，其实建立 (id, age, score)索引是有必要的
	util.EachDo(index.cols(), func(val *sqlAbstractTableColExpr) {
		if val.tp.isScan() {
			idxCols.Add(val.Col)
		}
	})

	for _, idx := range uniqIndexes {
		match := 0
		for _, key := range idx.cons.Keys {
			if !idxCols.Exists(key.Column.Name.O) {
				break
			}
			match++
		}
		if match == len(idx.cons.Keys) {
			return true
		}
	}

	return false
}

func (i *indexSuggestionDecisionStrategy) optimizeIndex() {
	suggest := newIndexSuggestionOptimizeIndex()

	// Since it's uncertain whether MySQL will use outer layer columns, exclude pushdown columns here
	i.candidateIndexes = i.possibleIndexes.filterNoPushdownIndexes()
	if i.candidateIndexes.len() == 0 {
		return
	}

	// If explain row exists
	// ├── Yes
	// │   └── Uses index
	// │        └── Yes
	// |            |── Common columns exist?
	// │            |    |── Yes: Create new index on common columns, compare with used index
	// │            |    └── No: Create new index on common columns, compare with existing indexes
	// |            └── No: Skip, should verify index merge. If CNF has no index, will go to miss logic. Here it's definitely a cost issue.
	// └── No
	//     └── Common columns exist?
	//          ├── Yes -> This is also not rigorous, need to consider if index merge is more optimal @TODO
	//          |     └── Existing index covers common columns?
	//          |          |── Yes: Create new index on common columns, compare with existing indexes
	//          |          └── No: Create new index on common columns
	//          └── No
	//               └── Skip? Could actually consider index merge cases, but too complex, skip for now @TODO

	messages := []string{}
	problems := []string{}
	SQL := ""

	// Whether common index exists is unrelated to index merge
	// Find common columns, create new index on common columns
	// Find existing indexes on common columns
	// Find CNF matching indexes for index merge cases
	//
	//
	// (a AND c AND e) OR (a AND b AND f)
	// Common column is a
	// If 2 indexes exist covering (c or e or c and e), (b or f or b and f), need to consider index merge
	// Create new index on common columns
	// Compare selectivity of new index and index merge

	// If not exists, go directly to common column logic
	tryOptimize := true

	if i.explainRow != nil {
		// If engine only scans 100 rows, skip index optimization process, unless statistics are inaccurate
		if i.explainRow.Rows.RawValue < 100 {
			problems = append(problems, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionNotOptIndexExplainRows,
				map[string]interface{}{
					"Rows": i.explainRow.Rows.RawValue,
				}))
			tryOptimize = false
		}
	}

	if tryOptimize {
		// CNF has common columns
		if !i.isCNFNoCommonColumn() || (i.explainRow != nil && i.explainRow.hasKeys()) {
			// If there are common fields, there should be cnfCommonNewIndex
			newIndex := i.cnfCommonNewIndex()
			if newIndex.len() == 0 {
				return
			}
			newIndexes := i.prefixIndexes(newIndex)

			// @TODO
			// For index priority, no need to calculate selectivity for all, can first look at column coverage
			commonColIndexes := i.coverCommonColIndexes(i.candidateIndexes)

			// If newIndexes is already an existing index, remove it
			newIndexes = newIndexes.Filter(func(index int, value *sqlAbstractIndexColExpr) bool {
				for _, idx := range commonColIndexes.Data() {
					if idx.isCover(value) {
						return false
					}
				}

				// If new index does not cover unique key
				return !i.indexCoverUK(value)
			})

			// The first newIndexes is the index with highest selectivity
			newIndex = newIndexes.Get(0)
			if newIndex == nil {
				return
			}

			selectivityIndexes := []*sqlAbstractIndexColExpr{}
			collections.ForeachSlice(func(i int, a *sqlAbstractIndexColExpr) {
				if a.selectivity == 0 {
					selectivityIndexes = append(selectivityIndexes, a)
				}
			}, commonColIndexes, newIndexes)

			var explainedIndex *sqlAbstractIndexColExpr
			if i.explainRow != nil && i.explainRow.hasKeys() {
				keys := i.explainRow.getKeys()
				// Not considering index merge for now @TODO
				if len(keys) == 1 {
					usedIndexInfo := i.tableInfo.GetIndexByName(keys[0])
					if usedIndexInfo != nil {
						explainedIndex = i.candidateIndexes.coverIndex(usedIndexInfo)
						if explainedIndex != nil {
							commonColIndexes.Append(explainedIndex)
							if explainedIndex.selectivity == 0 {
								selectivityIndexes = append(selectivityIndexes, explainedIndex)
							}
						}
					}
				}
			}

			if len(selectivityIndexes) > 0 {
				statsCombinedIndexesSelectivity(i.ctx, i.table, selectivityIndexes, !i.ctx.estimateSelectivity)
			}
			commonColIndexes.Sort(func(i, j int) bool {
				return commonColIndexes.GetUncheck(i).selectivity > commonColIndexes.GetUncheck(j).selectivity
			})

			//
			warningsForNewIndexes := []string{}
			adequateNewIndexes := i.findQualifiedNewIndex(newIndexes)
			adequateNewIndexes2 := i.findBetterNewIndexes(adequateNewIndexes, commonColIndexes)
			if adequateNewIndexes2.Len() == 0 && commonColIndexes.Len() > 0 && adequateNewIndexes.Len() > 0 { // New index has no significant advantage in selectivity
				adequate1 := adequateNewIndexes.Get(0)
				newIdxGOs := adequate1.getColsByTpMask(tableColOpTypeGroupOrderMask)
				maxCommonIndex := commonColIndexes.Get(0)
				comIdxGOs := maxCommonIndex.getColsByTpMask(tableColOpTypeGroupOrderMask)
				// If new index's group order is not more than existing index's group order, don't create new index
				if len(newIdxGOs) <= len(comIdxGOs) {
					adequateNewIndexes = adequateNewIndexes2
				} else {
					// Check if extra has sorting, if so, create new index
					if i.explainRow != nil && strings.Contains(i.explainRow.Extra.RawValue, "Using filesort") {
						adequateNewIndexes.Clear()
						adequateNewIndexes.Append(adequate1)
						warningsForNewIndexes = append(warningsForNewIndexes, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionNewIndexWarningInAdequateButNoFileSort, nil))
					} else {
						adequateNewIndexes = adequateNewIndexes2
					}
				}
			} else {
				adequateNewIndexes = adequateNewIndexes2
			}

			if adequateNewIndexes.Len() > 0 {
				// Create new index
				// Check the matching degree between new index and existing indexes
				newIndex = i.findLowCostNewIndexes(adequateNewIndexes)

				newIndexCols := util.EachForGet(newIndex.cols(), func(i int) string {
					return newIndex.get(i).Col
				})

				newIndexWarning := i.newIndexWarning(newIndex.selectivity, i.tableInfo.Table.GetStats().GetTableRows())
				if len(newIndexWarning) > 0 {
					warningsForNewIndexes = append(warningsForNewIndexes, newIndexWarning)
				}
				if len(warningsForNewIndexes) > 0 {
					newIndexWarning = strings.Join(warningsForNewIndexes, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionMessageJoin, nil))
				}

				if commonColIndexes.Len() > 0 {
					maxCommonIndex := commonColIndexes.GetUncheck(0)
					problems = append(problems, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionBestExistIndex,
						map[string]interface{}{
							"Index":       maxCommonIndex.id,
							"Selectivity": selectivityPrintText(maxCommonIndex.selectivity),
							"Column": strings.Join(util.EachForGet(maxCommonIndex.cols(),
								func(i int) string {
									return maxCommonIndex.get(i).Col
								}), ","),
						}))
					messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
						map[string]interface{}{
							"NewIndexSelectivity": selectivityPrintText(newIndex.selectivity),
							"NewIndexColumn":      strings.Join(newIndexCols, ","),
							"Warning":             newIndexWarning,
						}))
					SQL = i.createIndexSQL(i.table.Table.Name.O, newIndex, false)
				} else {
					newIndexColsSelectivity := util.EachForGet(newIndex.cols(), func(i int) string {
						return selectivityPrintText(newIndex.get(i).getStat().GetSelectivity())
					})

					causalMsg := i.ctx.GetContextValueString(causalMessageKey)
					if len(causalMsg) > 0 {
						problems = append(problems, causalMsg)
					}
					suggest := IndexSuggestionNewSingle
					suggestParams := map[string]interface{}{
						"Selectivity": selectivityPrintText(newIndex.selectivity),
						"Column":      strings.Join(newIndexCols, ","),
					}
					if newIndex.len() > 1 {
						suggest = IndexSuggestionNewCombine
						suggestParams["ColumnSelectivity"] = strings.Join(newIndexColsSelectivity, ",")
					}
					suggestParams["Warning"] = newIndexWarning
					messages = append(messages,
						locale.Localize(i.ctx.GetLanguage(), suggest, suggestParams))

					SQL = i.createIndexSQL(i.table.Table.Name.O, newIndex, false)
				}
			} else {
				// Existing index is better
				maxIndex := commonColIndexes.Get(0)
				if explainedIndex != nil && maxIndex.id == explainedIndex.id {
					// Explained index is more optimal, skip

					problems = append(problems, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionBestExistIndex,
						map[string]interface{}{
							"Index":       maxIndex.id,
							"Selectivity": selectivityPrintText(explainedIndex.selectivity),
							"Column": strings.Join(util.EachForGet(explainedIndex.cols(),
								func(i int) string {
									return explainedIndex.get(i).Col
								}), ","),
						}))

				} else if commonColIndexes.Len() > 0 && maxIndex.id == commonColIndexes.GetUncheck(0).id {
					// Existing index is more optimal
					problems = append(problems, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionBestExistIndex,
						map[string]interface{}{
							"Index":       maxIndex.id,
							"Selectivity": selectivityPrintText(maxIndex.selectivity),
							"Column": strings.Join(util.EachForGet(maxIndex.cols(),
								func(i int) string {
									return maxIndex.get(i).Col
								}), ","),
						}))
					if explainedIndex != nil {
						// If existing index is better but not explainIndex, the evaluation is incorrect, MySQL will choose better index
						// Skip
					} else {
						// Other indexes are better than new index, meaning no need to create new index, but MySQL didn't use other indexes
						// This means evaluation is incorrect or MySQL made wrong choice
						// Skip
					}
				}
			}
		} else {
			// No common columns, skip
		}
	}

	if len(messages) > 0 || len(problems) > 0 {
		joinOp := locale.Localize(i.ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)

		i.suggestion.Optimize = append(i.suggestion.Optimize, suggest)

		if len(problems) > 0 {
			suggest.Problem = strings.Join(problems, joinOp)
		}

		if len(messages) > 0 {
			message := strings.Join(messages, joinOp)
			suggest.Text = append(suggest.Text, message)
		}
		if len(SQL) > 0 {
			suggest.SQL = append(suggest.SQL, SQL)
		}
	}
}

func (i *indexSuggestionDecisionStrategy) init() bool {
	tableInfo, err := i.ctx.GetSchemaTableInfo(i.table.Table)
	if err != nil || tableInfo == nil {
		slog.Error("GetSchemaTableInfo failed", "error", err, "schema", i.table.Table.Schema.O, "table", i.table.Table.Name.O)
		i.err = err
		return false
	}
	i.tableInfo = tableInfo
	return true
}

func (i *indexSuggestionDecisionStrategy) initHint() bool {

	// Since it's uncertain whether MySQL will use outer layer columns, exclude pushdown columns here
	i.candidateIndexes = i.possibleIndexes.filterNoPushdownIndexes()
	if i.candidateIndexes.len() == 0 {
		return false
	}

	astHintIndexes := i.abstractTable.astTableName.IndexHints
	i.hintIndexes = collections.NewMap[string, *tableIndexInfo]()
	for _, hint := range astHintIndexes {
		if len(hint.IndexNames) == 0 {
			continue
		}
		if hint.HintScope != ast.HintForScan {
			continue
		}

		for _, idx := range hint.IndexNames {
			idxInfo := i.tableInfo.Table.GetIndexByName(idx.O)
			if idxInfo != nil {
				i.hintIndexes.Set(idxInfo.cons.Name, idxInfo)
				i.isForceIndex = hint.HintType == ast.HintForce
			}
		}
	}

	return !i.hintIndexes.Empty()
}

func (i *indexSuggestionDecisionStrategy) hintIndex() {
	if !i.initHint() {
		return
	}

	// No equal, join on, join using conditions, only sort or group columns exist
	i.handleNoEqualHasGroupOrder()
	if i.stopped() {
		return
	}

	// Avoid making two optimization suggestions at once
	//
	// force index
	// Does CNF have common fields?
	// ├── Yes
	// │   └── Force index covers all CNFs
	// │        ├── Yes: Create new index on common fields, compare with hint index, compare with other existing indexes matching common fields
	// │        └── No: Cancel force index, create new index on common fields, compare with other existing indexes matching common fields
	// └── No
	//     └── All CNFs have indexes? Cancel force index
	//         ├── Yes
	//         │   └── Skip
	//         └── No
	//             └── Add new index
	//
	// // ignore index
	// Does CNF have common fields?
	// ├── Yes
	// │   └── Ignore index covers all CNFs
	// │        ├── Yes: Other indexes cover all CNFs
	// │        │    ├── Yes: Create new index on common fields, compare with hint index, compare with other existing indexes matching common fields
	// │        │    └── No: Create new index on common fields, compare with hint index
	// │        └── No
	// │             └── All others cover all CNFs
	// │                  ├── Yes: Create new index on common fields, compare with other existing indexes matching common fields
	// │                  └── No: Create new index on common fields
	// └── No
	//     └── All CNFs have indexes
	//         │── Yes
	//         │    └── Some CNF has only one index, which is hint index
	//         │         ├── Yes -> Cancel ignore index
	//         │         └── No
	//         │              └── Is hint index optimal?
	//         │                   ├── Yes -> Cancel hint index
	//         │                   └── No -> Skip
	//         └── No
	//             └── Some CNF has only one index, which is hint index
	//                  ├── Yes -> Cancel ignore index, add new index
	//                  └── No -> Add new index

	// No common fields case
	if i.isCNFNoCommonColumn() {
		i.handleHintCNFNoCommonColumn()
		if i.stopped() {
			return
		}
	}

	// Has common fields case

	i.bestIndexHintNewOther()
}

func (i *indexSuggestionDecisionStrategy) prefixIndexes(index *sqlAbstractIndexColExpr) *collections.Slice[*sqlAbstractIndexColExpr] {
	allIndexes := []*sqlAbstractIndexColExpr{index}
	ret := collections.NewSliceFromData(allIndexes)

	if index.len() < 2 {
		return ret
	}

	scanCols := []*sqlAbstractTableColExpr{}
	goCols := []*sqlAbstractTableColExpr{}
	for _, col := range index.cols() {
		if col.tp.isScan() {
			scanCols = append(scanCols, col)
		} else {
			goCols = append(goCols, col)
		}
	}
	if len(scanCols) < 2 {
		return ret
	}

	for i := len(scanCols) - 2; i >= 0; i-- {
		idx := newSQLAbstractIndexColExpr()
		idx.id = index.id
		idx.hasIndexCol = index.hasIndexCol
		for j := 0; j <= i; j++ {
			idx.add(scanCols[j])
		}
		for j := 0; j < len(goCols); j++ {
			idx.add(goCols[j])
		}
		allIndexes = append(allIndexes, idx)
	}

	if len(allIndexes) > 4 {
		allIndexes = allIndexes[:4]
	}

	ret = collections.NewSliceFromData(allIndexes)
	return ret
}

func (i *indexSuggestionDecisionStrategy) bestIndexHintNewOther() {
	suggest := newIndexSuggestionOptimizeIndex()

	// Create new index on common fields, compare with hint index, compare with other existing indexes matching common fields
	hintIndexes := i.indexCoverCNF(i.hintIndexes.Keys())
	commonColIndexes := i.otherCommonIndexesCover()
	newIndex := i.cnfCommonNewIndex()
	if newIndex.len() == 0 {
		return
	}
	newIndexes := i.prefixIndexes(newIndex)

	// If newIndexes is already an existing index, remove it
	newIndexes = newIndexes.Filter(func(index int, value *sqlAbstractIndexColExpr) bool {
		for _, idx := range commonColIndexes.Data() {
			if idx.isCover(value) {
				return false
			}
		}
		for _, idx := range hintIndexes.Data() {
			if idx.isCover(value) {
				return false
			}
		}
		// If new index does not cover unique key
		return !i.indexCoverUK(value)
	})

	selectivityIndexes := []*sqlAbstractIndexColExpr{}
	collections.ForeachSlice(func(i int, index *sqlAbstractIndexColExpr) {
		if index.selectivity == 0 {
			selectivityIndexes = append(selectivityIndexes, index)
		}
	}, hintIndexes, commonColIndexes, newIndexes)

	if len(selectivityIndexes) > 0 {
		statsCombinedIndexesSelectivity(i.ctx, i.table, selectivityIndexes, !i.ctx.estimateSelectivity)
	}

	hintIndexes.Sort(func(i, j int) bool {
		return hintIndexes.Get(i).selectivity > hintIndexes.Get(j).selectivity
		//return hintIndexes.Get(i).better(hintIndexes.Get(j))
	})
	commonColIndexes.Sort(func(i, j int) bool {
		return commonColIndexes.Get(i).selectivity > commonColIndexes.Get(j).selectivity
		// return commonColIndexes.Get(i).better(commonColIndexes.Get(j))
	})

	newIndexes = i.findQualifiedNewIndex(newIndexes)
	newIndexes = i.findBetterNewIndexes(newIndexes, collections.SliceJoin(commonColIndexes, hintIndexes))
	newIndex = nil
	if newIndexes.Len() > 0 {
		newIndex = newIndexes.Get(0)
	}

	maxHint := hintIndexes.Get(0)
	if i.isForceIndex && (maxHint.len() == 0 || !i.cnfCommonColSet().Exists(maxHint.get(0).Col)) {
		for j := 1; j < hintIndexes.Len(); j++ {
			if maxHint.len() == 0 || i.cnfCommonColSet().Exists(hintIndexes.Get(j).get(0).Col) {
				maxHint = hintIndexes.Get(j)
			}
		}
	}

	maxOther := commonColIndexes.Get(0)

	messages := []string{}
	SQL := ""
	if i.isForceIndex {
		if !i.hintCoverCommon() {
			// Force index does not cover common fields, so suggest canceling force index
			maxHint = nil
			messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintForceIndexNoCoverColumn,
				map[string]interface{}{
					"Column": strings.Join(i.cnfCommonColSet().Values(), ","),
				}))
		}
	}

	bestIndex := newIndex

	// If existing index is better, no need to create new index
	if maxOther != nil && maxOther.better(bestIndex) {
		bestIndex = maxOther
	}

	// If force, and bestIndex is better than force, cancel force
	// If ignore, and ignore is better than force, cancel ignore
	if i.isForceIndex && (bestIndex == nil || !bestIndex.better(maxHint)) { // better is imprecise, so bestIndex
		bestIndex = maxHint
	} else if !i.isForceIndex && maxHint != nil && maxHint.better(bestIndex) {
		bestIndex = maxHint
	}

	maxHintOrder := maxHint.getColsByTpMask(tableColOpTypeGroupOrderMask)
	maxOtherOrder := util.Ternary(maxOther != nil, maxOther.getColsByTpMask(tableColOpTypeGroupOrderMask), nil)
	newIndexOrder := newIndex.getColsByTpMask(tableColOpTypeGroupOrderMask)

	// Create new index on common fields, compare with hint index, compare with other existing indexes matching common fields
	// If hint index has highest selectivity AND covers more sort/group columns
	// ├── Yes
	// │    └── If force: Skip
	// │    └── If ignore: Cancel ignore
	// └── No
	//      └── If other existing index has highest selectivity AND covers more sort/group columns
	//           ├── Yes
	//           │    └── If force index: Cancel force index
	//           │    └── If ignore index: Skip
	//           └── No (means possibly new index has highest selectivity AND covers most sort/group columns, or cross situation)
	//                └── If force index: Cancel force index, create new index
	//                └── If ignore index: Create new index

	if maxHint != nil && bestIndex.id == maxHint.id && len(maxHintOrder) >= len(maxOtherOrder) &&
		len(maxHintOrder) >= len(newIndexOrder) {
		if i.isForceIndex {
			// Skip
			//return
		} else {
			messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintIgnoreIsBestRemoveIt,
				map[string]interface{}{
					"Index":       bestIndex.id,
					"Selectivity": selectivityPrintText(bestIndex.selectivity),
					"Column": strings.Join(util.EachForGet[*sqlAbstractTableColExpr, string](bestIndex.cols(), func(i int) string {
						return bestIndex.get(i).Col
					}), ","),
				}))
		}
	} else if maxOther != nil && (bestIndex.id == maxOther.id && len(maxOtherOrder) >= len(maxHintOrder) &&
		len(maxOtherOrder) >= len(newIndexOrder)) {
		if i.isForceIndex {
			messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintOtherIndexIsBetterThanForceIndex,
				map[string]interface{}{
					"OtherIndex":            maxOther.id,
					"OtherIndexSelectivity": selectivityPrintText(maxOther.selectivity),
					"OtherIndexColumn": strings.Join(util.EachForGet[*sqlAbstractTableColExpr, string](maxOther.cols(), func(i int) string {
						return maxOther.get(i).Col
					}), ","),
					"ForceIndex":            maxHint.id,
					"ForceIndexSelectivity": selectivityPrintText(maxHint.selectivity),
					"ForceIndexColumn": strings.Join(util.EachForGet[*sqlAbstractTableColExpr, string](maxHint.cols(), func(i int) string {
						return maxHint.get(i).Col
					}), ","),
				}))
		} else {
			// Skip
			//return
		}
	} else {
		// Means possibly new index has highest selectivity and covers most sort/group columns, or cross situation

		// Select a more suitable newIndex
		newIndex = i.findLowCostNewIndexes(newIndexes)
		newIndexCols := util.EachForGet[*sqlAbstractTableColExpr, string](newIndex.cols(), func(i int) string {
			return newIndex.get(i).Col
		})
		if i.isForceIndex {

			if i.hintCoverCommon() {
				messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintNewIndexIsBetterThanForceIndex,
					map[string]interface{}{
						"ForceIndex":            maxHint.id,
						"ForceIndexSelectivity": selectivityPrintText(maxHint.selectivity),
						"ForceIndexColumn": strings.Join(util.EachForGet[*sqlAbstractTableColExpr, string](maxHint.cols(), func(i int) string {
							return maxHint.get(i).Col
						}), ","),
						"NewIndexSelectivity": selectivityPrintText(newIndex.selectivity),
						"NewIndexColumn":      strings.Join(newIndexCols, ","),
					}))
			} else {
				messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
					map[string]interface{}{
						"NewIndexSelectivity": selectivityPrintText(newIndex.selectivity),
						"NewIndexColumn":      strings.Join(newIndexCols, ","),
						"Warning":             i.newIndexWarning(newIndex.selectivity, i.tableInfo.Table.GetStats().GetTableRows()),
					}))
			}
		} else {
			messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionNewIndexIsBetter,
				map[string]interface{}{
					"NewIndexSelectivity": selectivityPrintText(newIndex.selectivity),
					"NewIndexColumn":      strings.Join(newIndexCols, ","),
					"Warning":             i.newIndexWarning(newIndex.selectivity, i.tableInfo.Table.GetStats().GetTableRows()),
				}))
		}
		SQL = i.createIndexSQL(i.tableInfo.TableNameO, newIndex, false)
	}

	if len(messages) > 0 {
		i.suggestion.Optimize = append(i.suggestion.Optimize, suggest)

		joinOp := locale.Localize(i.ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)
		message := strings.Join(messages, joinOp)

		if len(message) > 0 {
			suggest.Text = append(suggest.Text, message)
		}
		if len(SQL) > 0 {
			suggest.SQL = append(suggest.SQL, SQL)
		}
	}
}

func (i *indexSuggestionDecisionStrategy) findQualifiedNewIndex(candidateNewIndexes *collections.Slice[*sqlAbstractIndexColExpr]) *collections.Slice[*sqlAbstractIndexColExpr] {
	if candidateNewIndexes == nil || candidateNewIndexes.Len() == 0 {
		return candidateNewIndexes
	}

	newIndexes := collections.NewSlice[*sqlAbstractIndexColExpr]()
	util.ForeachReverse(candidateNewIndexes.Data(), func(j int) bool {
		cur := candidateNewIndexes.Get(j)
		if cur.len() < i.mg.config.MaxCombineIndexCount {
			newIndexes.Append(cur)
		} else if cur.len() == i.mg.config.MaxCombineIndexCount {
			newIndexes.Append(cur)
			return true
		} else if newIndexes.Len() == 0 {
			scan := cur.getColsByTpMask(tableColOpTypeScanMask)
			ords := cur.getColsByTpMask(tableColOpTypeGroupOrderMask)
			if len(scan) > i.mg.config.MaxCombineIndexCount {
				return true
			}
			new2 := newSQLAbstractIndexColExpr()
			for z := 0; z < len(scan); z++ {
				new2.add(scan[z])
			}
			newIndexes.Append(new2)
			for z := 0; z < len(ords); z++ {
				if new2.len() >= i.mg.config.MaxCombineIndexCount {
					return true
				}
				new2.add(ords[z])
			}
		}
		return false
	})
	newIndexes.Reverse()
	return newIndexes
}

func (i *indexSuggestionDecisionStrategy) findBetterNewIndexes(newIndexes, existsIndexes *collections.Slice[*sqlAbstractIndexColExpr]) *collections.Slice[*sqlAbstractIndexColExpr] {

	adequateNewIndexes := newIndexes.Filter(func(index int, value *sqlAbstractIndexColExpr) bool {
		for j := 0; j < existsIndexes.Len(); j++ {
			if !value.better(existsIndexes.Get(j)) {
				return false
			}
		}
		return true
	})

	return adequateNewIndexes
}

func (i *indexSuggestionDecisionStrategy) findLowCostNewIndexes(newIndexes *collections.Slice[*sqlAbstractIndexColExpr]) *sqlAbstractIndexColExpr {
	if newIndexes == nil || newIndexes.Len() == 0 {
		return nil
	}

	tableRows := float32(i.tableInfo.GetTableStats().GetTableRows())
	lowcostIndex := newIndexes.Get(0)
	for z := 1; z < newIndexes.Len(); z++ {
		cur := newIndexes.Get(z)
		diff := lowcostIndex.selectivity - cur.selectivity
		if diff < 0 {
			break
		}
		rows1 := lowcostIndex.selectivity * tableRows
		rows2 := cur.selectivity * tableRows
		diff2 := rows1 - rows2
		if diff < 0.05 && diff2 < 50000 {
			// Since there's no distribution data yet, if range exists it may cause large-scale scanning, should skip this case
			// @TODO Improve when column statistics histogram is available
			if len(cur.getColsByTpMask(tableColOpTypeRange)) == 0 {
				lowcostIndex = cur
			}
		}
	}
	return lowcostIndex
}

func (i *indexSuggestionDecisionStrategy) handleNoEqualHasGroupOrder() {

	// No equal, using, on columns, but has sort or group columns
	orderCols := []*sqlAbstractTableColExpr{}
	noEqualCol := true
	util.EachDo(i.candidateIndexes.getIndex(0).cols(), func(col *sqlAbstractTableColExpr) {
		if col.tp.isGroupOrder() {
			orderCols = append(orderCols, col)
		} else {
			noEqualCol = false
		}
	})
	if len(orderCols) > 0 && noEqualCol {
		i.setStop()

		messages := []string{}

		// Index first column is the first sort column
		idxs := i.tableInfo.GetIndexCol(orderCols[0].Col)

		hintSet := collections.NewSetFromSlice(i.hintIndexes.Keys())
		if i.isForceIndex {
			for _, idx := range idxs {
				if hintSet.Exists(idx.cons.Name) {
					return
				}
			}
			// Cancel force index, let MySQL choose other indexes
			messages = append(messages, locale.Localize(i.ctx.GetLanguage(),
				IndexSuggestionHintForceNoEqualNoCoverOrderGroupCols,
				map[string]interface{}{
					"Index":  strings.Join(i.hintIndexes.Keys(), ","),
					"Column": strings.Join(util.EachForGet(orderCols, func(i int) string { return orderCols[i].Col }), ","),
				}))
		} else {
			if len(idxs) > 0 {
				matched := len(idxs)
				for _, idx := range idxs {
					if hintSet.Exists(idx.cons.Name) {
						matched--
					}
				}

				if matched == 0 {
					// Cancel ignore index, let MySQL choose other indexes
					messages = append(messages, locale.Localize(i.ctx.GetLanguage(),
						IndexSuggestionHintIgnoreNoEqualNoCoverOrderGroupCols,
						map[string]interface{}{
							"Index":  strings.Join(i.hintIndexes.Keys(), ","),
							"Column": strings.Join(util.EachForGet(orderCols, func(i int) string { return orderCols[i].Col }), ","),
						}))
				}
			}
		}

		if len(messages) > 0 {
			joinOp := locale.Localize(i.ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)
			message := strings.Join(messages, joinOp)

			suggest := &IndexSuggestionOptimizeIndex{
				Text: []string{message},
				SQL:  []string{},
			}
			i.suggestion.Optimize = append(i.suggestion.Optimize, suggest)
		}

		// Order columns have no index
		if len(idxs) == 0 {
			i.missIndex()
		}

		return
	}
}

// Check if CNF has common columns
func (i *indexSuggestionDecisionStrategy) isCNFNoCommonColumn() bool {
	return i.cnfCommonCNF().len() == 0
}

// Existing indexes matched by each CNF
func (i *indexSuggestionDecisionStrategy) cnfMatchedIndex() []*cnfIndexes {
	if i._cnfMatchedIndex != nil {
		return i._cnfMatchedIndex
	}

	i._cnfMatchedIndex = []*cnfIndexes{}
	for _, possibleIndex := range i.candidateIndexes.sets {
		compareCnfIndex := &cnfIndexes{
			force:  map[string]*collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]{},
			ignore: map[string]*collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]{},
			other:  map[string]*collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]{},
			cnf:    possibleIndex,
		}
		for _, col := range possibleIndex.cols() {
			if !col.tp.isScan() {
				continue
			}
			matchedIndexes := i.tableInfo.GetIndexCol(col.Col)
			for _, midx := range matchedIndexes {
				if i.hintIndexes.Exists(midx.cons.Name) {
					if i.isForceIndex {
						compareCnfIndex.force[midx.cons.Name] = &collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]{
							First:  midx,
							Second: col,
						}
						continue
					} else {
						compareCnfIndex.ignore[midx.cons.Name] = &collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]{
							First:  midx,
							Second: col,
						}
						continue
					}
				}

				compareCnfIndex.other[midx.cons.Name] = &collections.Pair[*tableIndexInfo, *sqlAbstractTableColExpr]{
					First:  midx,
					Second: col,
				}
			}
		}
		i._cnfMatchedIndex = append(i._cnfMatchedIndex, compareCnfIndex)
	}

	return i._cnfMatchedIndex
}

// Common CNF part within DNF
func (i *indexSuggestionDecisionStrategy) cnfCommonCNF() *sqlAbstractTableColExprCnf {
	if i._cnfCommonCNF == nil {
		i._cnfCommonCNF = i.candidateIndexes.exprCommonCNF()
	}

	return i._cnfCommonCNF
}

// No common columns case
func (i *indexSuggestionDecisionStrategy) handleHintCNFNoCommonColumn() {
	otherCNF := collections.NewSet[string]()
	noHintOtherCNF := newSQLAbstractIndexSetExpr()
	noHintCNF := newSQLAbstractIndexSetExpr()
	onlyHintCNF := newSQLAbstractIndexSetExpr() // CNF that only has hint index as its only index
	for _, cnf := range i.cnfMatchedIndex() {
		if len(cnf.force) == 0 && len(cnf.ignore) == 0 {
			noHintCNF.addIndex(cnf.cnf)
			if len(cnf.other) > 0 {
				for _, o := range cnf.other {
					otherCNF.Add(o.First.cons.Name)
				}
			} else {
				noHintOtherCNF.addIndex(cnf.cnf)
			}
		} else if len(cnf.other) == 0 {
			onlyHintCNF.addIndex(cnf.cnf)
		}
	}

	messages := []string{}

	// force index
	if i.isForceIndex {
		// Cancel force index
		messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintForceIndexNoCommonCNF,
			map[string]interface{}{
				"Index": strings.Join(i.hintIndexes.Keys(), ","),
			}))

		// All CNFs have indexes: Yes
		if noHintOtherCNF.len() == 0 {
			// Skip
		} else {
			// Add new index
			i.missIndex()
		}
	} else {
		// ignore index

		// All CNFs have indexes: Yes
		if noHintOtherCNF.len() == 0 {
			// Some CNF has only one index, which is hint index: Yes
			if onlyHintCNF.len() > 0 {

				// Cancel ignore index
				messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintIgnoreIndexNoCommonCNF,
					map[string]interface{}{
						"Index": strings.Join(i.hintIndexes.Keys(), ","),
						"Condition": strings.Join(util.EachForGet(onlyHintCNF.getAllIndexes(),
							func(i int) string {
								return "(" + strings.Join(onlyHintCNF.getIndex(i).colNames(), ",") + ")"
							}), ","),
					}))

			} else { // No
				// Is hint index optimal?
			}
		} else { // No
			// Some CNF has only one index, which is hint index: Yes
			if onlyHintCNF.len() > 0 {
				// Cancel ignore index
				messages = append(messages, locale.Localize(i.ctx.GetLanguage(), IndexSuggestionHintIgnoreIndexNoCommonCNF,
					map[string]interface{}{
						"Index": strings.Join(i.hintIndexes.Keys(), ","),
						"Condition": strings.Join(util.EachForGet(onlyHintCNF.getAllIndexes(),
							func(i int) string {
								return "(" + strings.Join(onlyHintCNF.getIndex(i).colNames(), ",") + ")"
							}), ","),
					}))
			}
			i.missIndex()
		}
	}

	joinOp := locale.Localize(i.ctx.GetLanguage(), IndexSuggestionMessageJoin, nil)
	message := strings.Join(messages, joinOp)

	i.suggestion.Optimize = append(i.suggestion.Optimize, &IndexSuggestionOptimizeIndex{
		Text: []string{message},
		SQL:  []string{},
	})

	i.setStop()
}

// Check if hint index covers common columns
func (i *indexSuggestionDecisionStrategy) hintCoverCommon() bool {
	for _, idx := range i.hintIndexes.Values() {
		if i.cnfCommonColSet().Exists(idx.GetFirstCol()) {
			return true
		}
	}
	return false
}

func (i *indexSuggestionDecisionStrategy) coverCommonColIndexes(index *sqlAbstractIndexSetExpr) *collections.Slice[*sqlAbstractIndexColExpr] {
	commonCols := i.cnfCommonColSet()
	idxes := []*sqlAbstractIndexColExpr{}
	util.EachDo(commonCols.Values(), func(col string) {
		indexes := i.tableInfo.GetIndexCol(col)
		for _, idx := range indexes {
			cover := index.coverIndex(idx)
			idxes = append(idxes, cover)
		}
	})
	return collections.NewSliceFromData(idxes)
}

func (i *indexSuggestionDecisionStrategy) cnfCommonColSet() *collections.Set[string] {
	if i._cnfCommonColSet == nil {
		cnfCommonCNF := i.cnfCommonCNF()
		i._cnfCommonColSet = collections.NewSetFromSlice[string](util.EachForGet(cnfCommonCNF.exprs,
			func(i int) string { return cnfCommonCNF.exprs[i].Col }))
	}
	return i._cnfCommonColSet
}

func (i *indexSuggestionDecisionStrategy) otherCommonIndexesCover() *collections.Slice[*sqlAbstractIndexColExpr] {
	if i._cnfCommonOtherIndexCover != nil {
		return i._cnfCommonOtherIndexCover
	}

	otherIndexCounter := collections.NewMap[string, *collections.Pair[int, *sqlAbstractTableColExpr]]()
	for _, cnf := range i.cnfMatchedIndex() {
		if len(cnf.other) == 0 {
			return nil
		}
		for _, other := range cnf.other {
			if !other.Second.tp.isScan() {
				continue
			}
			val, ok := otherIndexCounter.TryGet(other.First.cons.Name)
			if !ok {
				otherIndexCounter.Set(other.First.cons.Name, &collections.Pair[int, *sqlAbstractTableColExpr]{
					First:  1,
					Second: other.Second,
				})
			} else {
				val.First++
			}
		}
	}

	idx := collections.NewMap[string, *sqlAbstractTableColExpr]()
	otherIndexCounter.Each(func(key string, value *collections.Pair[int, *sqlAbstractTableColExpr]) {
		if value.First == len(i.cnfMatchedIndex()) {
			idx.Set(key, value.Second)
		}
	})

	// Other matched common indexes, calculate their column matching degree against candidate index,
	//   i.e., how many columns of this index are common to CNF, calculate its selectivity
	otherCommonIndexes := collections.NewSlice[*sqlAbstractIndexColExpr]()
	idx.Each(func(key string, value *sqlAbstractTableColExpr) {
		info := i.tableInfo.GetIndexByName(key)
		cnf := i.candidateIndexes.coverIndex(info)
		otherCommonIndexes.Append(cnf)
	})

	// Calculate selectivity
	// idxes := []*sqlAbstractIndexColExpr{}
	// util.EachDo(otherCommonIndexes, func(idx *sqlAbstractIndexColExpr) {
	// 	if idx.selectivity == 0 { // Float comparison is ok here
	// 		idxes = append(idxes, idx)
	// 	}
	// })
	// if len(idxes) > 0 {
	// 	statsCombinedSelectivityByDB(i.ctx, i.table, idxes)
	// }

	// sort.Slice(otherCommonIndexes, func(i, j int) bool {
	// 	return otherCommonIndexes[i].better(otherCommonIndexes[j])
	// })

	i._cnfCommonOtherIndexCover = otherCommonIndexes
	return i._cnfCommonOtherIndexCover
}

// Create a candidate index based on common fields in the expression
func (i *indexSuggestionDecisionStrategy) cnfCommonNewIndex() *sqlAbstractIndexColExpr {
	// @TODO Building index on common CNF has ordering issues. If sorted only by selectivity, pushdown columns may be placed first.
	// And MySQL may not use these columns.

	if i._cnfCommonNewIndex != nil {
		return i._cnfCommonNewIndex
	}

	i._cnfCommonNewIndex = newSQLAbstractIndexColExpr()
	commonCols := i.cnfCommonCNF()
	if commonCols.len() == 0 {
		return i._cnfCommonNewIndex // empty
	}

	eqCols := []*sqlAbstractTableColExpr{}
	rangeCols := []*sqlAbstractTableColExpr{}

	// @TODO
	// Handle string columns.
	// For long text fields (e.g., VARCHAR(255)), prefix index can be used to save space, e.g., INDEX (title(20))
	// Of course, SQL cannot use ==

	for _, col := range commonCols.exprs {
		if col.tp.isEQ() || col.tp.isJoin() || col.mixedTp {
			// For mixed, some CNFs still belong to equal columns, so add to eqCols
			eqCols = append(eqCols, col)
		} else if col.tp.isRange() {
			rangeCols = append(rangeCols, col)
		}
	}

	sort.Slice(eqCols, func(i, j int) bool {
		return eqCols[i].getStat().GetSelectivity() > eqCols[j].getStat().GetSelectivity()
	})
	sort.Slice(rangeCols, func(i, j int) bool {
		return rangeCols[i].getStat().GetSelectivity() > rangeCols[j].getStat().GetSelectivity()
	})

	cIdx := &sqlAbstractTableColExprCnf{}
	cIdx.append(eqCols...)
	cIdx.append(rangeCols...)

	// When there are range columns, don't add grouping and sorting, semifat index
	// Adding grouping and sorting is not entirely meaningless, e.g., covering index, but grouping/sorting after range cannot be globally ordered

	orders := i.candidateIndexes.getIndex(0).getColsByTpMask(tableColOpTypeGroupOrderMask)

	if len(rangeCols) == 0 {
		// Consider sort direction, MySQL 8.0+ supports index descending sort. If SQL has both ASC and DESC, later DESC cannot leverage index advantage
		if len(orders) > 0 {
			mysqlVersion := i.ctx.getMySQLVersion()
			if mysqlVersion.IsValid() && mysqlVersion.IsMySQL() && mysqlVersion.Major >= 8 {
				cIdx.append(orders...)
			} else {
				ord := 0
				lastIdx := 0
				for j, o := range orders {
					if o.tp.isOrderDesc() {
						if ord == 1 {
							break
						}
						ord = 2
						lastIdx = j
					} else {
						if ord == 2 {
							break
						}
						ord = 1
						lastIdx = j
					}
				}
				for j := 0; j <= lastIdx; j++ {
					cIdx.append(orders[j])
				}
			}
		}
	}

	i._cnfCommonNewIndex.index = cIdx

	//i._cnfCommonNewIndex = i.newIndex(i._cnfCommonNewIndex, false)

	return i._cnfCommonNewIndex
}

// Are there other indexes besides hint index that cover common fields?
func (i *indexSuggestionDecisionStrategy) otherCoverCommon() bool {
	for _, idx := range i.otherCommonIndexesCover().Data() {
		if i.cnfCommonColSet().Exists(idx.get(0).Col) {
			return true
		}
	}
	return false
}

func (i *indexSuggestionDecisionStrategy) indexCoverCNF(idxs []string) *collections.Slice[*sqlAbstractIndexColExpr] {
	indexes := collections.NewSlice[*sqlAbstractIndexColExpr]()
	for _, idxName := range idxs {
		index := i.tableInfo.Table.GetIndexByName(idxName)
		if index != nil {
			idx := i.possibleIndexes.coverIndex(index)
			indexes.Append(idx)
		}
	}
	return indexes
}

func (i *indexSuggestionDecisionStrategy) sortIndexesBySelectivity(indexes []*sqlAbstractIndexColExpr) []*sqlAbstractIndexColExpr {
	sort.Slice(indexes, func(i, j int) bool {
		return indexes[i].selectivity > indexes[j].selectivity
	})
	return indexes
}

func new2DMatrix(rows, cols int) [][]int {
	matrix := make([][]int, rows)
	for i := 0; i < rows; i++ {
		matrix[i] = make([]int, cols)
	}
	return matrix
}

// suggest index by greedy algorithm
func cnfSuggestIndexGreedy(matrix [][]int, matrixCols []*sqlAbstractTableColExpr) ([][]int, []*sqlAbstractTableColExpr) {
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
	indexCols := make([]*sqlAbstractTableColExpr, 0, len(mapColCounter))

	// combine index
	if len(mapColCounter) > 1 { // Max column and its covered columns
		for j := range mapColCounter {
			indexCols = append(indexCols, matrixCols[j].copy())
		}
		sort.Slice(indexCols, func(i, j int) bool {
			return indexCols[i].getStat().GetSelectivity() > indexCols[j].getStat().GetSelectivity()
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

func (tc *sqlAbstractTable) matchAbstractTable(table string) []*sqlAbstractTable {
	matchTables := []*sqlAbstractTable{}
	queue := []*sqlAbstractTable{tc}
	for len(queue) > 0 {
		sub := queue[0]
		queue = queue[1:]
		if sub.isTable("", table, false) {
			matchTables = append(matchTables, sub)
		}
		queue = append(queue, sub.subTables...)
	}
	return matchTables
}

func (tc *sqlAbstractTable) possibleIndexes(ctx *db.DBContext, minSelectivity float32) *sqlAbstractIndexSetExpr {
	indexes := tc.whereExpr.toIndexSetExpr()
	tableInfo := tc.tableInfo
	if indexes == nil {
		return nil
	}

	primary := tableInfo.GetPrimaryKey()
	primaryKeys := collections.NewSet[string]()
	var firstPrimaryKey string
	if primary != nil {
		util.EachDo(primary.cons.Keys, func(i *ast.IndexPartSpecification) {
			primaryKeys.Add(i.Column.Name.O)
		})
		firstPrimaryKey = primary.cons.Keys[0].Column.Name.O
	}

	for i := 0; i < indexes.len(); i++ {
		containsPK := collections.NewSet[string]()
		index := indexes.getIndex(i)
		for _, col := range index.cols() {
			if tableInfo.GetIndexCol(col.Col) != nil {
				indexes.getIndex(i).hasIndexCol = true
				break
			}
			if col.tp.isScan() && primaryKeys.Exists(col.Col) {
				if col.Col == firstPrimaryKey {
					col.isPrimaryKey0 = true
				}
				containsPK.Add(col.Col)
			}
		}
		if primaryKeys.Len() == containsPK.Len() {
			index.containPrimaryKeys = true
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

	columnStats, err := ctx.GetColumnStats(tableInfo.Table.Schema.O, tableInfo.Table.Name.O, indexes.getCandidateColName())
	if err != nil {
		slog.Error("GetColumnSelectivity failed", "error", err)
		return nil
	}

	for _, col := range indexes.getCols() {
		if stat, ok := columnStats.TryGet(col.Col); ok {
			col.setStat(stat)
		}
	}

	sortFunc := func(cols []*sqlAbstractTableColExpr) {
		sort.Slice(cols, func(i, j int) bool {
			if cols[i].pushed == cols[j].pushed {
				return cols[i].getStat().GetSelectivity() > cols[j].getStat().GetSelectivity()
			}
			// Since it's uncertain whether database will push down, use conservative strategy: push down columns placed at the end
			if !cols[i].pushed {
				return true
			}
			return false
		})
	}

	indexes2 := newSQLAbstractIndexSetExpr()
	eqCol := []*sqlAbstractTableColExpr{}
	rangeCol := []*sqlAbstractTableColExpr{}
	orderCol := []*sqlAbstractTableColExpr{}
	for _, index := range indexes.getAllIndexes() {
		for _, col := range index.cols() {
			if stat, ok := columnStats.TryGet(col.Col); ok {
				col.setStat(stat)
			}
			if indexes.getCol(col.Col).isIgnore() {
				continue
			}

			if col.tp.isEQ() || col.tp.isJoin() {
				eqCol = append(eqCol, col)
			} else if col.tp.isRange() {
				rangeCol = append(rangeCol, col)
			} else if col.tp.isGroupOrder() {
				orderCol = append(orderCol, col)
			}
		}
		if len(eqCol) > 0 || len(rangeCol) > 0 || len(orderCol) > 0 {
			sortFunc(eqCol)
			sortFunc(rangeCol)
			index.index.exprs = index.index.exprs[:0]
			index.index.exprs = append(index.index.exprs, eqCol...)
			index.index.exprs = append(index.index.exprs, rangeCol...)

			// group and order
			index.index.exprs = append(index.index.exprs, orderCol...)
			indexes2.addIndex(index)

		}
		eqCol = eqCol[:0]
		rangeCol = rangeCol[:0]
		orderCol = orderCol[:0]
	}

	return indexes2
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
	// select ... from (select u.id, u.age, o.id from users u join orders o on u.id=o.uid ) uo where age > 100
	// select ... from () u join () e on u.id = e.id
	// select ... from () u

	if tc.astTableName != nil {
		schema := tc.astTableName.Schema.O
		table := tc.astTableName.Name.O
		if tc.asName != "" {
			table = tc.asName
		}
		fields := tc.selectFields.fields
		if len(fields) == 0 {
			fields = append(fields, &ast.SelectField{
				WildCard: &ast.WildCardField{},
			})
		}
		for _, sel := range fields {
			if sel.Expr != nil {
				// @TODO :
				// SELECT department_id, MAX(salary) AS max_salary FROM employees
				// 			GROUP BY department_id ORDER BY max_salary DESC;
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
		if sub.isTable(schema, name, true) {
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

func (tc *sqlAbstractTable) isTable(schema string, table string, exact bool) bool {
	if schema != "" && tc.astTableName != nil && tc.astTableName.Schema.O != schema {
		return false
	}

	if !exact {
		return (tc.asName != "" && tc.isSameTableName(tc.asName, table)) ||
			(tc.astTableName != nil && tc.isSameTableName(tc.astTableName.Name.O, table))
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

		if c.tp.isGroupOrder() {
			tc.ords.add(c)
		} else if c.tp.isJoin() {
			tc.using.add(c)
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
	tableColOpTypeEqual sqlAbstractTableColOpType = 1 << iota
	tableColOpTypeJoin
	tableColOpTypeRange
	tableColOpTypeGroup
	tableColOpTypeOrder
	tableColOpTypeOrderDesc

	tableColOpTypePointMask      = tableColOpTypeEqual | tableColOpTypeJoin
	tableColOpTypeScanMask       = tableColOpTypeEqual | tableColOpTypeJoin | tableColOpTypeRange
	tableColOpTypeOrderMask      = tableColOpTypeOrder | tableColOpTypeOrderDesc
	tableColOpTypeGroupOrderMask = tableColOpTypeGroup | tableColOpTypeOrder | tableColOpTypeOrderDesc
)

func (t sqlAbstractTableColOpType) isScan() bool {
	return tableColOpTypeScanMask&t != 0
}

func (t sqlAbstractTableColOpType) isPointScan() bool {
	return tableColOpTypePointMask&t != 0
}

func (t sqlAbstractTableColOpType) isEQ() bool {
	return tableColOpTypeEqual&t != 0
}

func (t sqlAbstractTableColOpType) isRange() bool {
	return tableColOpTypeRange&t != 0
}

func (t sqlAbstractTableColOpType) isOrder() bool {
	return tableColOpTypeOrderMask&t != 0
}

func (t sqlAbstractTableColOpType) isGroupOrder() bool {
	return tableColOpTypeGroupOrderMask&t != 0
}

func (t sqlAbstractTableColOpType) isOrderDesc() bool {
	return tableColOpTypeOrderDesc&t != 0
}

func (t sqlAbstractTableColOpType) isJoin() bool {
	return tableColOpTypeJoin&t != 0
}

type sqlAbstractTableColExpr struct {
	Column        *ast.ColumnName
	Schema        string
	Table         string
	Col           string
	tp            sqlAbstractTableColOpType
	mixedTp       bool
	stat          *columnInfoStats
	pushed        bool
	ignore        int
	scanRefCount  int
	isPrimaryKey0 bool
}

func (stc *sqlAbstractTableColExpr) copy() *sqlAbstractTableColExpr {
	return &sqlAbstractTableColExpr{
		Column:       stc.Column,
		Schema:       stc.Schema,
		Table:        stc.Table,
		Col:          stc.Col,
		tp:           stc.tp,
		stat:         stc.stat,
		pushed:       stc.pushed,
		ignore:       stc.ignore,
		scanRefCount: stc.scanRefCount,
	}
}

func (stc *sqlAbstractTableColExpr) isIgnore() bool {
	return stc.ignore != 0
}

func (stc *sqlAbstractTableColExpr) getStat() *columnInfoStats {
	return stc.stat
}

func (stc *sqlAbstractTableColExpr) setStat(stat *columnInfoStats) {
	stc.stat = stat
}

func (stc *sqlAbstractTableColExpr) add(...sqlAbstractTableExpr) {
}

func (stc *sqlAbstractTableColExpr) id() string {
	if stc.Table != "" {
		return stc.Table + "." + stc.Col
	}
	return stc.Col
}

func (stc *sqlAbstractTableColExpr) empty() bool {
	return false
}

type sqlAbstractTableColExprSet struct {
	cols *collections.SortedMap[string, *sqlAbstractTableColExpr]
}

func (stcs *sqlAbstractTableColExprSet) add(col *sqlAbstractTableColExpr) {
	if stcs.cols == nil {
		stcs.cols = collections.NewSortedMap[string, *sqlAbstractTableColExpr]()
	}
	if !stcs.cols.Exists(col.id()) {
		stcs.cols.Put(col.id(), col)
	}
}

func (stcs *sqlAbstractTableColExprSet) empty() bool {
	return stcs == nil || stcs.cols == nil || stcs.cols.Len() == 0
}

type sqlAbstractTableOrExpr struct {
	expr []sqlAbstractTableExpr
}

func (st *sqlAbstractTableOrExpr) add(expr ...sqlAbstractTableExpr) {
	for _, e := range expr {
		if e == nil || e.empty() {
			continue
		}
		st.expr = append(st.expr, e)
	}
}

func (st *sqlAbstractTableOrExpr) empty() bool {
	return len(st.expr) == 0
}

type sqlAbstractTableAndExpr struct {
	expr []sqlAbstractTableExpr
}

func (st *sqlAbstractTableAndExpr) add(expr ...sqlAbstractTableExpr) {
	for _, e := range expr {
		if e == nil || e.empty() {
			continue
		}
		st.expr = append(st.expr, e)
	}
}

func (st *sqlAbstractTableAndExpr) empty() bool {
	return len(st.expr) == 0
}

// @TODO 不应该局限于CNF，而是要处理很多情况，如NOT等非操作
type sqlAbstractTableColExprCnf struct {
	exprs []*sqlAbstractTableColExpr
}

func (s *sqlAbstractTableColExprCnf) clone() *sqlAbstractTableColExprCnf {
	clone := &sqlAbstractTableColExprCnf{}
	for _, e := range s.exprs {
		clone.add(e.copy())
	}
	return clone
}

// max selectivity of combined index
// min((cardinality1 * cardinality2 * ... * cardinalityN), totalRow) / totalRow
// Prerequisite: data is uniformly distributed.
// Can be changed to SELECT COUNT(DISTINCT CONCAT(a, ':', b)) / COUNT(*) FROM table;
func (s *sqlAbstractTableColExprCnf) selectivity(ctx *sqlContext, table *tableInfo, estimate bool) float32 {

	index := newSQLAbstractIndexColExpr()
	index.index = s

	statsCombinedIndexesSelectivity(ctx, table, []*sqlAbstractIndexColExpr{index}, !estimate)

	return index.selectivity
}

func statsCombinedIndexesSelectivity(ctx *db.DBContext, table *db.TableInfo, indexes []*sqlAbstractIndexColExpr, statsByDB bool) {

	if len(indexes) == 0 {
		return
	}

	idxes := []*sqlAbstractIndexColExpr{}
	idxesCols := [][]string{}

	tableStats := table.Stats
	if tableStats != nil && tableStats.TotalRows > 0 {
		for _, idx := range indexes {
			idxCol := idx.getColNamesByTpMask(tableColOpTypeScanMask)
			distinctCount := int64(0)
			for _, col := range idxCol {
				colStat := tableStats.GetColumnStats(col)
				if colStat != nil {
					distinctCount += colStat.DistinctCount
				}
			}
			//joinCol := strings.Join(idxCol, ",")
			//card := tableStats.GetJoinColsCardinality(joinCol)
			if distinctCount > tableStats.TotalRows {
				distinctCount = tableStats.TotalRows
			}
			if distinctCount > 0 {
				idx.selectivity = float32(distinctCount) / float32(tableStats.TotalRows)
			} else {
				idxes = append(idxes, idx)
				idxesCols = append(idxesCols, idxCol)
			}
		}
	} else {
		idxes = indexes
		for _, idx := range indexes {
			idxesCols = append(idxesCols, idx.getColNamesByTpMask(tableColOpTypeScanMask))
		}
	}

	if len(idxes) == 0 {
		return
	}
	if statsByDB {
		statsCombinedSelectivityByDB(ctx, table, idxes)
	} else {
		statsCombinedSelectivityByCols(table, idxes)
	}

	// Sampling calculated cardinality may be inaccurate
	// Find cardinality from statistics, if cardinality is greater than sampled cardinality, use statistics cardinality
	for i, idx := range idxes {
		cols := idxesCols[i]
		if len(cols) == 0 {
			continue
		}
		if len(idxesCols[i]) > 6 {
			cols = cols[:6]
		}
		allCombines := util.Combination(cols)
		cardinality := idx.selectivity * float32(table.GetStats().GetTableRows())
		for _, cols := range allCombines {
			cardinality2 := float32(table.GetStats().GetJoinColsCardinality(strings.Join(cols, ",")))
			if cardinality2 > 0 && cardinality2 >= cardinality {
				idx.selectivity = cardinality2 / float32(table.GetStats().GetTableRows())
			}
		}
	}
}

func statsCombinedSelectivityByCols(table *tableInfo, indexes []*sqlAbstractIndexColExpr) {
	tableRows := table.GetStats().GetTableRows()
	if tableRows == 0 {
		return
	}

	for _, idx := range indexes {
		cardinalities := []int64{}
		rows := []int64{}
		for _, col := range idx.cols() {
			if col.tp.isGroupOrder() {
				continue
			}
			stats := col.getStat()
			if !stats.IsNull() && stats.cardinality > 0 && stats.rows > 0 {
				cardinalities = append(cardinalities, stats.cardinality)
				rows = append(rows, stats.rows)
			}
		}
		idx.selectivity = estimateCombinedSelectivityByCols(cardinalities, rows, tableRows)
	}
}

// @TODO
// Actually, no need to calculate all, can calculate relative amounts.
// For example, index A contains (a,b,c,d), so B(b,c) or (a,b,c), then index A is definitely better than index B
func statsCombinedSelectivityByDB(ctx *sqlContext, table *tableInfo, indexes []*sqlAbstractIndexColExpr) error {
	if len(indexes) == 0 {
		return nil
	}

	combinedCols := [][]string{}
	for _, idx := range indexes {
		idxCol := []string{}
		for _, col := range idx.cols() {
			if col.tp.isScan() {
				idxCol = append(idxCol, col.Col)
			}
		}
		combinedCols = append(combinedCols, idxCol)
	}

	sel, err := ctx.calCombinedColumnSelectivity(table, combinedCols)
	if err != nil {
		return err
	}

	if len(indexes) != len(sel) {
		err := fmt.Errorf("indexes(%d) != selectivity(%d)", len(indexes), len(sel))
		slog.Error(err.Error())
		return err
	}

	for i, idx := range indexes {
		idx.selectivity = sel[i]
	}
	return nil
}

func statsCombinedSelectivityByDBSample(ctx *sqlContext, table *tableInfo, indexes []*sqlAbstractIndexColExpr) error {

	// Sample table data
	// If there is a unique index and it's integer type, sample the unique index values
	// Otherwise, find if there's a unique index that's not integer type, if so, sample it

	return nil
}

func estimateCombinedSelectivityByCols(cardinalities []int64, rows []int64, tableRows int64) float32 {
	if tableRows <= 0 || len(cardinalities) != len(rows) || len(rows) <= 0 {
		return 0
	}
	cardinality := int64(1)

	util.Range(len(rows), func(i int) bool {
		if cardinality > tableRows {
			return true
		}
		if cardinalities[i] > 0 && rows[i] > 0 {
			if rows[i] != tableRows {
				cardinality *= int64(float32(cardinalities[i]) * (float32(tableRows) / float32(rows[i])))
			} else {
				cardinality *= cardinalities[i]
			}
		}
		return false
	})

	if cardinality > tableRows {
		cardinality = tableRows
	}
	return float32(cardinality) / float32(tableRows)
}

func (s *sqlAbstractTableColExprCnf) get(col string) *sqlAbstractTableColExpr {
	for _, e := range s.exprs {
		if e.Col == col {
			return e
		}
	}
	return nil
}

func (st *sqlAbstractTableColExprCnf) empty() bool {
	return st.len() == 0
}

func (st *sqlAbstractTableColExprCnf) len() int {
	return len(st.exprs)
}

func (st *sqlAbstractTableColExprCnf) sortByColumnName() {
	sort.Slice(st.exprs, func(i, j int) bool {
		return st.exprs[i].Col < st.exprs[j].Col
	})
}

func (st *sqlAbstractTableColExprCnf) sortBySelectivity() {
	sort.Slice(st.exprs, func(i, j int) bool {
		return st.exprs[i].stat.selectivity > st.exprs[j].stat.selectivity
	})
}

func (s *sqlAbstractTableColExprCnf) append(cols ...*sqlAbstractTableColExpr) {
	s.exprs = append(s.exprs, cols...)
}

// A ⋀ A = A
func (s *sqlAbstractTableColExprCnf) add(c *sqlAbstractTableColExpr) {
	for i, e := range s.exprs {
		if e.Schema == c.Schema && e.Table == c.Table && e.Col == c.Col {
			if e.tp > c.tp {
				// For pushed down expressions, if already exists and not Group Order, don't push down
				// Because it's uncertain whether pushdown will use index
				if c.pushed && !e.tp.isGroupOrder() {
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
	if len(tdf.exprs) == 0 {
		cnf := &sqlAbstractTableColExprCnf{}
		cnf.add(col)
		tdf.exprs = append(tdf.exprs, cnf)
	} else {
		for _, expr := range tdf.exprs {
			expr.add(col)
		}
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

	indexSet := newSQLAbstractIndexSetExpr()
	indexSet.addIndex(indexes...)
	return indexSet
}

func (t *sqlAbstractTableColExprDnf) toIndexColExpr(cnf *sqlAbstractTableColExprCnf) *sqlAbstractIndexColExpr {
	nameScoreMap := make(map[string]*sqlAbstractTableColExpr)
	cols := []*sqlAbstractTableColExpr{}
	for _, expr := range cnf.exprs {
		if existing, ok := nameScoreMap[expr.Col]; ok {
			if expr.tp < existing.tp {
				nameScoreMap[expr.Col] = expr
				cols = append(cols, expr)
			}
		} else {
			nameScoreMap[expr.Col] = expr
			cols = append(cols, expr)
		}
	}

	result := &sqlAbstractIndexColExpr{
		index: &sqlAbstractTableColExprCnf{},
	}
	for _, col := range cols {
		result.index.add(col)
	}

	sort.Slice(cols, func(i, j int) bool {
		return cols[i].getStat().GetSelectivity() > cols[j].getStat().GetSelectivity()
	})

	result.id = strings.Join(util.EachForGet(cols, func(i int) string {
		return cols[i].Col
	}), ".")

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

func newSQLAbstractIndexSetExpr() *sqlAbstractIndexSetExpr {
	return &sqlAbstractIndexSetExpr{
		sets: []*sqlAbstractIndexColExpr{},
		cols: collections.NewMap[string, *sqlAbstractTableColExpr](),
	}
}

type sqlAbstractIndexSetExpr struct {
	sets []*sqlAbstractIndexColExpr
	cols *collections.Map[string, *sqlAbstractTableColExpr]
}

// cover index doesn't mean it's a covering index
func (s *sqlAbstractIndexSetExpr) coverIndex(index *tableIndexInfo) *sqlAbstractIndexColExpr {
	if index == nil || s.len() == 0 {
		return nil
	}
	cover := newSQLAbstractIndexColExpr()
	cover.id = index.cons.Name

	//  WHERE a=1 and b=2 and c=3 order by d
	//  ├──  index(a,b,d) => covered(a,b)
	//  └──  index(a,b,c,d) => covered(a,b,c,d)
	//
	//  WHERE a=1 and b=2 and c>3 order by d
	//  ├──  index(a,b,d) => covered(a,b)
	//  └──  index(a,b,c,d) => covered(a,b,c)， 【covering_index(a,b,c,d) don't consider covering index NOW】

	// Try to match index columns starting from the left
	scanCols := collections.NewMap[string, *sqlAbstractTableColExpr]()
	orderCols := collections.NewSlice[*sqlAbstractTableColExpr]()

	for _, col := range s.sets[0].cols() {
		if col.tp.isGroupOrder() {
			orderCols.Append(col)
		}
	}

	s.cols.Each(func(key string, value *sqlAbstractTableColExpr) {
		if value.tp.isScan() {
			scanCols.Set(key, value)
		}
	})

	for _, key := range index.cons.Keys {
		col, ok := scanCols.TryGet(key.Column.Name.O)
		if !ok || col.scanRefCount != s.len() {
			break
		}

		if col.mixedTp || col.tp.isRange() {
			// For range queries, subsequent columns cannot be used for SCAN operations, only for covering index,
			// So at this stage we don't consider covering index, add and skip subsequent columns
			cover.add(col.copy())
			break
		}
		cover.add(col.copy())
	}

	// For existing index, if covered columns are not all index columns, directly using index selectivity or cardinality is incorrect
	// Calculated separately outside (mainly for performance reasons)
	// order group columns don't participate in selectivity calculation
	if len(index.cons.Keys) == cover.len() {
		stat := index.GetStats()
		cover.selectivity = stat.Selectivity
	} else {
		cover.selectivity = 0
	}

	if len(index.cons.Keys) == cover.len() {
		return cover
	}

	// If all scan columns are added to cover, or there are no scan columns,
	if (scanCols.Len() > 0 && cover.len() == scanCols.Len()) ||
		scanCols.Len() == 0 {
		col := cover.get(cover.len() - 1)
		// If the last cover column is point query or mixed, add subsequent ordergroup columns to cover
		if col.mixedTp || col.tp.isPointScan() {
			orderCols.Each(func(index int, value *sqlAbstractTableColExpr) {
				cover.add(value.copy())
			})
		}
	}

	return cover
}

func (s *sqlAbstractIndexSetExpr) exprCommonCNF() *sqlAbstractTableColExprCnf {
	res := &sqlAbstractTableColExprCnf{}
	s.cols.Each(func(key string, value *sqlAbstractTableColExpr) {
		if value.scanRefCount == s.len() {
			res.add(value)
		}
	})
	return res
}

func (s *sqlAbstractIndexSetExpr) getAllIndexes() []*sqlAbstractIndexColExpr {
	return s.sets
}

func (s *sqlAbstractIndexSetExpr) hasMissIndexCNF() bool {
	if s == nil {
		return false
	}
	for _, cnf := range s.sets {
		if !cnf.hasIndexCol {
			return true
		}
	}
	return false
}

func (s *sqlAbstractIndexSetExpr) filterMissIndexes() *sqlAbstractIndexSetExpr {
	if s == nil {
		return nil
	}
	indexes := newSQLAbstractIndexSetExpr()
	for _, index := range s.sets {
		if !index.hasIndexCol {
			indexes.addIndex(index)
		}
	}
	return indexes
}

func (s *sqlAbstractIndexSetExpr) filterNoPushdownIndexes() *sqlAbstractIndexSetExpr {
	if s == nil {
		return nil
	}
	indexes2 := newSQLAbstractIndexSetExpr()
	for _, index := range s.getAllIndexes() {
		noPushdown := []*sqlAbstractTableColExpr{}
		for _, col := range index.cols() {
			// @TODO
			//if !col.pushed {
			noPushdown = append(noPushdown, col)
			//}
		}
		if len(noPushdown) > 0 {
			index.index.exprs = noPushdown
			indexes2.addIndex(index)
		}
	}

	return indexes2
}

func (s *sqlAbstractIndexSetExpr) getIndex(i int) *sqlAbstractIndexColExpr {
	return s.sets[i]
}

func (s *sqlAbstractIndexSetExpr) getCol(name string) *sqlAbstractTableColExpr {
	v := s.cols.Get(name)
	return v
}

func (s *sqlAbstractIndexSetExpr) getCols() []*sqlAbstractTableColExpr {
	return s.cols.Values()
}

func (s *sqlAbstractIndexSetExpr) getCandidateCols() []*sqlAbstractTableColExpr {
	cols := []*sqlAbstractTableColExpr{}
	s.cols.Each(func(key string, value *sqlAbstractTableColExpr) {
		if !value.isIgnore() {
			cols = append(cols, value)
		}
	})
	return cols
}

func (s *sqlAbstractIndexSetExpr) getCandidateColName() []string {
	cols := []string{}
	s.cols.Each(func(key string, value *sqlAbstractTableColExpr) {
		if !value.isIgnore() {
			cols = append(cols, key)
		}
	})
	return cols
}

func (s *sqlAbstractIndexSetExpr) getIgnoreCols() ([]string, []string, []string, []string) {
	ignoreSelCols := []string{}
	ignoreSelSelectivity := []string{}
	ignoreTpCols := []string{}
	ignoreTpSelectivity := []string{}
	s.cols.Each(func(key string, col *sqlAbstractTableColExpr) {
		if col.isIgnore() {
			sel := selectivityPrintText(col.getStat().GetSelectivity() * 100)
			if col.ignore == 2 {
				ignoreSelCols = append(ignoreSelCols, col.Col)
				ignoreSelSelectivity = append(ignoreSelSelectivity, sel)
			} else if col.ignore == 1 {
				ignoreTpCols = append(ignoreTpCols, col.Col)
				ignoreTpSelectivity = append(ignoreTpSelectivity, sel)
			}
		}

	})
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
				cc, ok := s.cols.TryGet(col.Col)
				if !ok {
					cc = col.copy()
					s.cols.Set(col.Col, cc)
				}
				if col.tp.isScan() {
					if col.tp.isRange() != cc.tp.isRange() {
						cc.mixedTp = true
					}
					cc.scanRefCount++
				}
			}
		}
	}
}

func (s *sqlAbstractIndexSetExpr) len() int {
	if s == nil {
		return 0
	}
	return len(s.sets)
}

type sqlAbstractIndexColumn struct {
	Col     string
	ignore  int
	stats   *columnInfoStats
	counter int
}

func (s *sqlAbstractIndexColumn) getSelectivity() float32 {
	if !s.stats.IsNull() {
		return s.stats.selectivity
	}
	return 0
}

func (s *sqlAbstractIndexColumn) setStat(stat *columnInfoStats) {
	s.stats = stat
}

func (s *sqlAbstractIndexColumn) isIgnore() bool {
	return s.ignore != 0
}

type sqlAbstractIndexColExpr struct {
	id                 string
	colsID             string
	index              *sqlAbstractTableColExprCnf
	hasIndexCol        bool
	containPrimaryKeys bool // contains all primary keys
	selectivity        float32
}

func (s *sqlAbstractIndexColExpr) sortedColsID() string {
	if s.colsID == "" {
		cols := s.colNames()
		sort.Strings(cols)
		s.colsID = strings.Join(cols, ",")
	}
	return s.colsID
}

// Can index s cover index b
// Cover means there's no need to create index b, e.g., s(a,b,c), b(a,b)
func (s *sqlAbstractIndexColExpr) isCover(b *sqlAbstractIndexColExpr) bool {
	return strings.HasPrefix(s.sortedColsID(), b.sortedColsID())
}

func (s *sqlAbstractIndexColExpr) clone() *sqlAbstractIndexColExpr {
	return &sqlAbstractIndexColExpr{
		id:          s.id,
		index:       s.index.clone(),
		hasIndexCol: s.hasIndexCol,
		selectivity: s.selectivity,
	}
}

// better is imprecise, only returns true when obviously better than other
// If selectivity difference is small, compare who covers more columns
func (s *sqlAbstractIndexColExpr) better(o *sqlAbstractIndexColExpr) bool {
	if s == nil {
		return false
	}
	if o == nil || o.selectivity == 0 {
		return true
	}
	// compromised: Since cost cannot be quantified, use this approach to evaluate which is better
	diff := s.selectivity - o.selectivity
	equal := (diff > 0 && diff < 0.05) || (diff < 0 && diff > -0.05)
	if equal {
		// @TODO Continue to check who has more sort/group columns?
		//return s.len() > o.len()
		return false
	}
	return s.selectivity > o.selectivity
}

func newSQLAbstractIndexColExpr() *sqlAbstractIndexColExpr {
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
	if i == nil || i.index == nil {
		return nil
	}
	return i.index.exprs
}

func (i *sqlAbstractIndexColExpr) colNames() []string {
	if i == nil || i.index == nil {
		return nil
	}

	return util.EachForGet(i.index.exprs, func(j int) string {
		return i.index.exprs[j].Col
	})
}

func (i *sqlAbstractIndexColExpr) getColNamesByTpMask(tp sqlAbstractTableColOpType) []string {
	idxCol := []string{}
	for _, col := range i.index.exprs {
		if col.tp&tp != 0 {
			idxCol = append(idxCol, col.Col)
		}
	}
	return idxCol
}

func (i *sqlAbstractIndexColExpr) getColsByTpMask(tp sqlAbstractTableColOpType) []*sqlAbstractTableColExpr {
	if i == nil || i.index == nil {
		return nil
	}

	return util.Filter(i.index.exprs, func(j int) bool {
		return i.index.exprs[j].tp&tp != 0
	})
}

func (i *sqlAbstractIndexColExpr) len() int {
	return i.index.len()
}

func (i *sqlAbstractIndexColExpr) truncate(length int) {
	if len(i.index.exprs) > length {
		i.index.exprs = i.index.exprs[:length]
	}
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
	if expr == nil {
		return nil
	}
	switch e := expr.(type) {
	case *sqlAbstractTableColExpr: // leaf node
		return [][]*sqlAbstractTableColExpr{{e}}
	case *sqlAbstractTableOrExpr:
		// or node : dnf recursively and combine results
		result := [][]*sqlAbstractTableColExpr{}
		for _, child := range e.expr {
			childExprs := sqlAbstractTableColExprToDnfSlice(child)
			if len(childExprs) > 0 {
				result = append(result, childExprs...)
			}
		}
		return result
	case *sqlAbstractTableAndExpr:
		// and node : cartesian product of child results
		results := [][][]*sqlAbstractTableColExpr{}
		for _, child := range e.expr {
			childExprs := sqlAbstractTableColExprToDnfSlice(child)
			if len(childExprs) > 0 {
				results = append(results, childExprs)
			}
		}
		return sqlAbstractTableExprCartesianProduct(results)
	default:
		slog.Error("unknown table expr type", "type", fmt.Sprintf("%T", expr))
	}
	return nil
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
