package mysql

import (
	"github.com/pingcap/tidb/pkg/parser/ast"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
)

func dmlNotAllowInsertAutoincrementHandler(ctx *RuleHandlerCtx) {
	incrColRule := ctx.getAuditRuleByID(SQLRuleDMLColNoInsertAutoIncrementID)
	if incrColRule == nil {
		return
	}

	checkCols := map[string]int{}
	var table ast.ResultSetNode
	isInsertStmt := false

	switch node := ctx.node.(type) {
	case *ast.InsertStmt:
		isInsertStmt = true
		// INSERT [INTO] tbl_name [(col_name,...)] values (value,...),(...)
		for _, col := range node.Columns {
			checkCols[col.Name.String()] = col.OriginTextPosition()
		}

		// INSERT [INTO] tbl_name SET col_name=value, ...
		if node.Setlist {
			for i := range node.Lists[0] {
				checkCols[node.Columns[i].OrigColName()] = node.Columns[i].OriginTextPosition()
			}
		}

		// INSERT [INTO] tbl_name (col_name,...) SELECT ...
		// @TODO
		table = node.Table.TableRefs.Left
	case *ast.UpdateStmt:
		// UPDATE tbl_name SET col_name = value, ...
		for _, col := range node.List {
			checkCols[col.Column.Name.String()] = col.Column.OriginTextPosition()
		}
		table = node.TableRefs.TableRefs.Left

	default:
		return
	}

	// SelectStmt, SubqueryExpr, TableSource, TableName, Join and SetOprStmt.

	// TableSource

	source, ok := table.(*ast.TableSource)
	if !ok || source == nil {
		return
	}
	tableInfo, err := GetSchemaTableMeta(ctx.dbCtx, source)
	if err != nil {
		ctx.AddError(err, true)
		return
	}

	if tableInfo == nil {
		// @TODO temporary table
		ctx.AddResults(&SQLAuditRuleResult{
			Msg: locale.Localize(ctx.GetLanguage(), locale.ErrNoTable, nil),
			Pos: source.OriginTextPosition(),
		})
		return
	}

	var incrCol *db.TableColumnMeta
	for _, col := range tableInfo.Columns {
		if col.AutoIncrement { // a table can have only one auto increment column
			incrCol = col
			break
		}
	}

	if incrCol == nil {
		return
	}

	// is insert stmt and no columns specified
	if isInsertStmt && len(checkCols) == 0 {
		for _, col := range tableInfo.Columns {
			checkCols[col.Name] = 0
		}
	}

	if offset, ok := checkCols[incrCol.Name]; ok {
		ctx.AddResults(&SQLAuditRuleResult{
			Rule: incrColRule,
			Pos:  offset,
			Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleDMLNotAllowInsertAutoincrementMessage, map[string]interface{}{
				"Column": incrCol.Name,
			}),
		})
	}
}

func sqlDmlLockUpdateHandler(ctx *RuleHandlerCtx) {
	switch node := ctx.node.(type) {
	case *ast.SelectStmt:
		if node.LockInfo != nil {
			if node.LockInfo.LockType == ast.SelectLockForUpdate ||
				node.LockInfo.LockType == ast.SelectLockForUpdateNoWait ||
				node.LockInfo.LockType == ast.SelectLockForUpdateWaitN ||
				node.LockInfo.LockType == ast.SelectLockForUpdateSkipLocked {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: ctx.GetCurrentRule(),
					Pos:  node.OriginTextPosition(),
					Msg:  locale.Localize(ctx.GetLanguage(), locale.SQLRuleDMLLockUpdateMessage, nil),
				})
			}
		}
	}
}
