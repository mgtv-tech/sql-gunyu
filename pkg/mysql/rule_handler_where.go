package mysql

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
	mysql_type "github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"
	"github.com/pingcap/tidb/pkg/parser/types"
)

func sqlNoWhereHandler(ctx *RuleHandlerCtx) {
	rule := ctx.getAuditRuleByID(SQLRuleNoWhereID)
	if rule == nil {
		return
	}

	switch stmt := ctx.node.(type) {
	case *ast.SelectStmt:
		selectStmtVisitor := &helper.SelectStmtVisitor{}
		stmt.Accept(selectStmtVisitor)
		for _, selectStmt := range selectStmtVisitor.SelectStmt {
			if selectStmt.Where == nil && selectStmt.From != nil && selectStmt.From.TableRefs != nil && selectStmt.From.TableRefs.Left != nil {
				_, fromTable := helper.ResultSetNodeToTableName(selectStmt.From.TableRefs.Left)
				if fromTable != nil {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: rule,
						Pos:  selectStmt.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), locale.SQLRuleNoWhereMessage, nil),
					})
					return // Only check the first SELECT
				}
			}
		}
	}
}

// @TODO
// 1. Should check if index is hit. Other AND conditions may hit index while this like acts as a filter, which is reasonable
func sqlWhereLikeHandler(ctx *RuleHandlerCtx) {
	fuzzyRule := ctx.getAuditRuleByID(SQLRuleWhereLikeFuzzyMatchID)
	noWildcardRule := ctx.getAuditRuleByID(SQLRuleWhereLikeNoWildcardID)
	if fuzzyRule == nil && noWildcardRule == nil {
		return
	}

	whereVisitor := &helper.WhereVisitor{}
	switch node := ctx.node.(type) {
	case *ast.SelectStmt, *ast.UpdateStmt, *ast.DeleteStmt, *ast.InsertStmt:
		node.Accept(whereVisitor)
	default:
		return
	}

	// nodes := helper.GetWhereFuzzyMatch(ctx.ctx.GetCommonContext(), whereVisitor.Wheres...)
	helper.VisitWhereExpr(func(node ast.ExprNode) bool {
		switch x := node.(type) {
		case *ast.PatternLikeOrIlikeExpr:
			if x.Pattern != nil {
				datum := helper.EvalStringExprNode(x.Pattern)
				if datum == "" {
					return false
				}

				if fuzzyRule != nil && (datum[0] == '%' || datum[0] == '_') {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: fuzzyRule,
						Pos:  x.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), fuzzyRule.Message, nil),
					})
					// @TODO Should actually check all fuzzy matches and provide suggestions, but needs proper categorization for frontend display
					fuzzyRule = nil
				}
				if noWildcardRule != nil && !strings.Contains(datum, "%") && !strings.Contains(datum, "_") {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: noWildcardRule,
						Pos:  x.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), noWildcardRule.Message, nil),
					})
					noWildcardRule = nil
				}
			}
		}
		return false
	}, whereVisitor.Wheres...)

}

// Check if index columns are invalidated
func sqlWhereIndexInvalidHandler(ctx *RuleHandlerCtx) {
	indexOpRule := ctx.getAuditRuleByID(SQLRuleWhereIndexInvalidOpID)
	indexOpNotRule := ctx.getAuditRuleByID(SQLRuleWhereIndexInvalidOpNotID)
	if indexOpRule == nil && indexOpNotRule == nil {
		return
	}

	addResultIfIsIndexColumn := func(rule *AuditRuleItem, tables []*tableSourceDefInfo, col *ast.ColumnNameExpr, parentExpr ast.ExprNode) bool {
		for _, table := range tables {
			idxCol := table.Table.GetIndexCol(col.Name.Name.O)
			if len(idxCol) != 0 {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: rule,
					Pos:  col.OriginTextPosition(),
					Msg: locale.Localize(ctx.GetLanguage(), rule.Message, map[string]interface{}{
						"Column": col.Name.Name.String()}),
				})
				return true
			}
		}
		return false
	}

	walkSQLTableNameWhere(ctx, func(tableWhereInfo *helper.TableWhereInfo, tables []*tableSourceDefInfo) {
		exprNodeVisitor := &helper.ExprNodeVisitor{}
		exprNodeVisitor.CheckFunc = func(node ast.ExprNode) bool {
			switch stmt := node.(type) {
			case *ast.FuncCallExpr:
				if indexOpRule != nil {
					for _, columnNameExpr := range stmt.Args {
						col, ok := columnNameExpr.(*ast.ColumnNameExpr)
						if !ok {
							continue
						}
						return addResultIfIsIndexColumn(indexOpRule, tables, col, stmt)
					}
				}
			case *ast.BinaryOperationExpr:
				if indexOpRule != nil {
					if !helper.NoUseIndexBinaryOperator(stmt.Op) {
						return false
					}
					if col, ok := stmt.L.(*ast.ColumnNameExpr); ok {
						return addResultIfIsIndexColumn(indexOpRule, tables, col, stmt)
					}
					if col, ok := stmt.R.(*ast.ColumnNameExpr); ok {
						return addResultIfIsIndexColumn(indexOpRule, tables, col, stmt)
					}
				}
			case *ast.UnaryOperationExpr:
				if indexOpRule != nil && helper.NoUseIndexUnaryOperator(stmt.Op) {
					col, ok := stmt.V.(*ast.ColumnNameExpr)
					if !ok {
						return false
					}
					return addResultIfIsIndexColumn(indexOpRule, tables, col, stmt)
				}
			case *ast.BetweenExpr:
				if indexOpRule != nil {
					if col, ok := stmt.Expr.(*ast.ColumnNameExpr); !ok {
						return addResultIfIsIndexColumn(indexOpRule, tables, col, stmt)
					}
				}
				if indexOpNotRule != nil && stmt.Not {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: indexOpNotRule,
						Pos:  stmt.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), indexOpNotRule.Message, nil),
					})
					indexOpNotRule = nil
				}
			case *ast.ExistsSubqueryExpr:
				if indexOpNotRule != nil && stmt.Not {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: indexOpNotRule,
						Pos:  stmt.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), indexOpNotRule.Message, nil),
					})
					indexOpNotRule = nil
				}
			case *ast.PatternInExpr:
				if indexOpNotRule != nil && stmt.Not {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: indexOpNotRule,
						Pos:  stmt.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), indexOpNotRule.Message, nil),
					})
					indexOpNotRule = nil
				}
				// @TODO operate on expr of patternIn
			case *ast.PatternLikeOrIlikeExpr:
				if indexOpNotRule != nil && stmt.Not {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: indexOpNotRule,
						Pos:  stmt.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), indexOpNotRule.Message, nil),
					})
					indexOpNotRule = nil
				}
			case *ast.PatternRegexpExpr:
				if indexOpNotRule != nil && stmt.Not {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: indexOpNotRule,
						Pos:  stmt.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), indexOpNotRule.Message, nil),
					})
					indexOpNotRule = nil
				}
			}
			return false
		}
		tableWhereInfo.WhereExpr.Accept(exprNodeVisitor)
	})
}

// Function operation on condition columns
func sqlWhereOpColumnHandler(ctx *RuleHandlerCtx) {
	rule := ctx.getAuditRuleByID(SQLRuleWhereOpColumnID)
	if rule == nil {
		return
	}

	// operator or function on index column
	sqlWhereCheckOpColumnHandler := func(ctx *RuleHandlerCtx, checkFun func(table *tableDefInfo, col *ast.ColumnNameExpr, parentExpr ast.ExprNode) bool) {
		walkSQLTableNameWhere(ctx, func(tableWhereInfo *helper.TableWhereInfo, tables []*tableSourceDefInfo) {
			colOpVisitor := &helper.ColumnOpVisitor{}
			tableWhereInfo.WhereExpr.Accept(colOpVisitor)
			for i, col := range colOpVisitor.Cols {
				for _, table := range tables {
					if col.Name.Schema.O != "" && !table.IsSchemaName(col.Name.Schema.O) {
						continue
					}
					if col.Name.Table.O != "" && !table.IsTable(col.Name.Table.O) {
						continue
					}
					if checkFun(table.Table, col, colOpVisitor.ParentExpr[i]) {
						return
					}
				}
			}
		})
	}

	sqlWhereCheckOpColumnHandler(ctx, func(table *tableDefInfo, col *ast.ColumnNameExpr, parentExpr ast.ExprNode) bool {
		ctx.AddResults(&SQLAuditRuleResult{
			Rule: rule,
			Pos:  col.OriginTextPosition(),
			Msg: locale.Localize(ctx.GetLanguage(), rule.Message, map[string]interface{}{
				"Column": col.Name.Name.String()}),
		})
		return false
	})
}

func walkSQLTableNameWhere(ctx *RuleHandlerCtx, walk func(tableWhereInfo *helper.TableWhereInfo,
	tables []*tableSourceDefInfo)) {
	tableWhereVisitor := &helper.TableNameWhereVisitor{}
	switch node := ctx.node.(type) {
	case *ast.SelectStmt, *ast.UpdateStmt, *ast.DeleteStmt, *ast.InsertStmt, *ast.SetOprStmt:
		node.Accept(tableWhereVisitor)
	default:
		return
	}

	for _, tableWhereInfo := range tableWhereVisitor.Tables {
		tableInfo := []*tableSourceDefInfo{}
		for _, table := range tableWhereInfo.Tables {
			ti, err := ctx.ctx.GetSchemaTableSourceInfo(table)
			if err != nil {
				slog.Error("GetSchemaTableInfo error", "error", err, "table", table.OriginalText())
				continue
			}
			if ti != nil {
				tableInfo = append(tableInfo, ti)
			}
		}
		walk(&tableWhereInfo, tableInfo)
	}
}

func sqlWhereOrDiffTableHandler(ctx *RuleHandlerCtx) {
	topOrVisitor := &helper.JoinWhereTopLogicOrVisitor{}
	switch node := ctx.node.(type) {
	case *ast.SelectStmt:
		node.Accept(topOrVisitor)
	default:
		return
	}

	if topOrVisitor.From == nil || topOrVisitor.TopicLogicOr == nil {
		return
	}

	var traverse func(node ast.ExprNode) map[string]struct{}

	stop := false
	traverse = func(node ast.ExprNode) map[string]struct{} {
		if stop {
			return nil
		}
		switch tt := node.(type) {
		case *ast.ParenthesesExpr:
			return traverse(tt.Expr)
		case *ast.BinaryOperationExpr:
			if tt.Op == opcode.LogicAnd {
				l := traverse(tt.L)
				r := traverse(tt.R)
				if stop {
					return nil
				}
				for k, v := range r {
					l[k] = v
				}
				return l
			} else if tt.Op == opcode.LogicOr {
				l := traverse(tt.L)
				r := traverse(tt.R)
				if stop {
					return nil
				}
				diff := false
				if len(l) != len(r) {
					diff = true
				} else {
					for k, _ := range l {
						if _, ok := r[k]; !ok {
							diff = true
							break
						}
					}
				}
				if diff {
					ctx.AddResults(&SQLAuditRuleResult{
						Pos: tt.OriginTextPosition(),
						Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereOrDiffTableMessage, nil),
					})
					stop = true
					return nil
				}
				for k := range l {
					r[k] = struct{}{}
				}
				return r
			} else {
				cols := map[string]struct{}{}
				l, ok := tt.L.(*ast.ColumnNameExpr)
				if ok && l.Name.Table.String() != "" {
					cols[l.Name.Table.String()] = struct{}{}
				}
				r, ok := tt.R.(*ast.ColumnNameExpr)
				if ok && r.Name.Table.String() != "" {
					cols[r.Name.Table.String()] = struct{}{}
				}
				return cols
			}
		}
		return nil
	}

	traverse(topOrVisitor.TopicLogicOr)
}

func sqlWhereCompareNullHandler(ctx *RuleHandlerCtx) {
	binaryOperationVisitor := &helper.BinaryOperationVisitor{}
	ctx.node.Accept(binaryOperationVisitor)

	for _, binaryOperation := range binaryOperationVisitor.BinaryOperation {
		var val *test_driver.ValueExpr
		_, ok := binaryOperation.L.(*ast.ColumnNameExpr)
		if !ok {
			_, ok = binaryOperation.R.(*ast.ColumnNameExpr)
			if !ok {
				continue
			}
			if v, ok := binaryOperation.L.(*test_driver.ValueExpr); ok {
				val = v
			}
		} else {
			if v, ok := binaryOperation.R.(*test_driver.ValueExpr); ok {
				val = v
			}
		}
		if val != nil {
			if val.GetType().GetType() == mysql_type.TypeNull {
				ctx.AddResults(&SQLAuditRuleResult{
					Pos: binaryOperation.OriginTextPosition(),
					Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCompareNullMessage, nil),
				})
			}
		}
	}
}

func sqlWhereCheckIndexHandler(ctx *RuleHandlerCtx) {

	// A and ((B or C) and (D or (E and F)))
	/*
			  AND
			/    \
		   A      AND
				 /    \
			  OR       OR
			 /  \     /  \
			B    C   D   AND
						/  \
					   E    F
	*/
	/* check(A) || ((check(B) && check(C)) || (check(D) && (check(E) || check(F))))
	// check function return true if the column is index column
	//
		  ||
		/    \
	   A      ||
			 /    \
		  &&       &&
		 /  \     /  \
		B    C   D   ||
					/  \
				   E    F
	*/

	hasIndexColRule := ctx.getAuditRuleByID(SQLRuleWhereCheckHasIndexColumnID)
	checkIndexColValTpRule := ctx.getAuditRuleByID(SQLRuleWhereCheckIndexColValTypeID)
	if checkIndexColValTpRule == nil && hasIndexColRule == nil {
		return
	}

	visitor := &helper.TableNameWhereVisitor{}
	ctx.node.Accept(visitor)

	getTables := func(col *ast.ColumnNameExpr, tables []*tableSourceDefInfo) *tableSourceDefInfo {
		for _, table := range tables {
			if col.Name.Schema.O != "" && col.Name.Schema.O == table.SchemaName() {
				continue
			}
			if col.Name.Table.O != "" && !table.IsTable(col.Name.Table.O) {
				continue
			}
			return table
		}
		return nil
	}

	checkColValType := func(colExpr *ast.ColumnNameExpr, value ast.ExprNode, tables []*tableSourceDefInfo) {
		if colExpr == nil || value == nil {
			return
		}

		table := getTables(colExpr, tables)
		if table == nil {
			return
		}
		col := table.Table.GetColumn(colExpr.Name.Name.O)
		if col == nil {
			return
		}

		var valueFieldTp *types.FieldType
		var valueName string
		var valueDatum test_driver.Datum
		if v, ok := value.(*test_driver.ValueExpr); ok {
			valueFieldTp = v.GetType()
			valueDatum = v.Datum
			valueName = fmt.Sprintf("%v", valueDatum.GetValue())
		} else {
			colB, ok := value.(*ast.ColumnNameExpr)
			if !ok {
				return
			}
			table := getTables(colB, tables)
			if table == nil {
				return
			}
			tableCol := table.Table.GetColumn(col.Name.Name.O)
			if tableCol == nil {
				return
			}
			valueName = colB.Name.String()
			valueFieldTp = tableCol.Tp
		}
		colTp := col.Tp.GetType()
		if valueFieldTp == nil || colTp == valueFieldTp.GetType() {
			return
		}

		switch colTp {
		case mysql_type.TypeInt24, mysql_type.TypeLonglong, mysql_type.TypeLong, mysql_type.TypeShort, mysql_type.TypeTiny,
			mysql_type.TypeFloat, mysql_type.TypeDouble:

		case mysql_type.TypeString, mysql_type.TypeVarString, mysql_type.TypeVarchar:
			switch valueFieldTp.GetType() {
			/* String column vs number → full table scan */
			case mysql_type.TypeInt24, mysql_type.TypeLonglong, mysql_type.TypeLong, mysql_type.TypeShort, mysql_type.TypeTiny,
				mysql_type.TypeFloat, mysql_type.TypeDouble:
				ctx.AddResults(&SQLAuditRuleResult{
					Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCheckIndexColValTypeMessage, map[string]interface{}{
						"ColumnName": col.Name.String(),
						"ColumnType": col.Tp.String(),
						"ValueName":  valueName,
						"ValueType":  valueFieldTp.String(),
					}),
				})
			}
		case mysql_type.TypeDate, mysql_type.TypeDatetime, mysql_type.TypeTimestamp, mysql_type.TypeYear, mysql_type.TypeNewDate:
			/* Date/time column vs float → index invalidation */
			switch valueFieldTp.GetType() {
			case mysql_type.TypeFloat, mysql_type.TypeDouble:
				ctx.AddResults(&SQLAuditRuleResult{
					Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCheckIndexColValTypeMessage, map[string]interface{}{
						"ColumnName": col.Name.String(),
						"ColumnType": col.Tp.String(),
						"ValueName":  valueName,
						"ValueType":  valueFieldTp.String(),
					}),
				})
			case mysql_type.TypeString, mysql_type.TypeVarString, mysql_type.TypeVarchar:

			}
		case mysql_type.TypeNewDecimal:
		case mysql_type.TypeEnum:
			if valueDatum.Kind() == test_driver.KindNull {
				return
			}
			elems := col.Tp.GetElems()
			if len(elems) == 0 {
				return
			}

			switch valueFieldTp.GetType() {
			case mysql_type.TypeInt24, mysql_type.TypeLonglong, mysql_type.TypeLong, mysql_type.TypeShort, mysql_type.TypeTiny:
				if valueDatum.GetInt64() <= int64(len(elems)) {
					return
				}
			case mysql_type.TypeString, mysql_type.TypeVarString, mysql_type.TypeVarchar:
				key := valueDatum.GetString()
				for _, elem := range elems {
					if key == elem {
						return
					}
				}
			}
			ctx.AddResults(&SQLAuditRuleResult{
				Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCheckIndexColValTypeMessage, map[string]interface{}{
					"ColumnName": col.Name.String(),
					"ColumnType": col.Tp.String(),
					"ValueName":  valueName,
					"ValueType":  valueFieldTp.String(),
				}),
			})
		case mysql_type.TypeSet:
		case mysql_type.TypeBit:
		}

	}

	var checkTypes func(node ast.ExprNode, tables []*tableSourceDefInfo) bool
	checkTypes = func(node ast.ExprNode, tables []*tableSourceDefInfo) bool {
		if node == nil || len(tables) == 0 {
			return true
		}
		switch tt := node.(type) {
		case *ast.BinaryOperationExpr:
			switch tt.Op {
			case opcode.LogicAnd, opcode.LogicOr:
				return checkTypes(tt.L, tables) && checkTypes(tt.R, tables)
			default:
				col, ok := tt.L.(*ast.ColumnNameExpr)
				if ok {
					checkColValType(col, tt.R, tables)
				}
				col, ok = tt.R.(*ast.ColumnNameExpr)
				if ok {
					checkColValType(col, tt.L, tables)
				}
			}
			return true
		case *ast.ParenthesesExpr:
			return checkTypes(tt.Expr, tables)
		}
		return true
	}

	var checkIndex func(node ast.ExprNode, tables []*tableSourceDefInfo) bool
	checkIndex = func(node ast.ExprNode, tables []*tableSourceDefInfo) bool {
		if node == nil {
			return true
		}
		switch tt := node.(type) {
		case *ast.BinaryOperationExpr:
			switch tt.Op {
			case opcode.LogicAnd:
				return checkIndex(tt.L, tables) || checkIndex(tt.R, tables)
			case opcode.LogicOr:
				return checkIndex(tt.L, tables) && checkIndex(tt.R, tables)
			default:
				var cols []*ast.ColumnNameExpr
				col, ok := tt.L.(*ast.ColumnNameExpr)
				if ok {
					cols = append(cols, col)
				}
				col, ok = tt.R.(*ast.ColumnNameExpr)
				if ok {
					cols = append(cols, col)
				}
				if len(cols) > 0 {
					for _, col := range cols {
						table := getTables(col, tables)
						if table != nil {
							idxCol := table.Table.GetIndexCol(col.Name.Name.O)
							return len(idxCol) > 0
						}
					}
				}
			}
			return true
		case *ast.ParenthesesExpr:
			return checkIndex(tt.Expr, tables)
		}
		return true
	}

	for _, whereInfo := range visitor.Tables {
		tables := []*tableSourceDefInfo{}
		for _, table := range whereInfo.Tables {
			tableInfo, err := ctx.ctx.GetSchemaTableSourceInfo(table)
			if err != nil {
				slog.Error("GetSchemaTableInfo error", "error", err, "table", table.OriginalText())
				continue
			}
			tables = append(tables, tableInfo)
		}

		if hasIndexColRule != nil {
			hasIndexCol := checkIndex(whereInfo.WhereExpr, tables)
			if !hasIndexCol {
				ctx.AddResults(&SQLAuditRuleResult{
					Pos: whereInfo.WhereExpr.OriginTextPosition(),
					Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCheckHasIndexColumnMessage, nil),
				})
			}
		}
		if checkIndexColValTpRule != nil {
			checkTypes(whereInfo.WhereExpr, tables)
		}
	}
}

func sqlWhereMeaninglessHandler(ctx *RuleHandlerCtx) {

}

type matchCombineIndexInfoCol struct {
	Pos   int
	Col   *ast.ColumnNameExpr
	Match bool
}

type matchCombineIndexInfo struct {
	Index *tableIndexInfo
	Cols  []*matchCombineIndexInfoCol
}

func (m *matchCombineIndexInfo) Less(i int, j int) bool {
	return m.Cols[i].Pos < m.Cols[j].Pos
}

func (m *matchCombineIndexInfo) Len() int {
	return len(m.Cols)
}

func (m *matchCombineIndexInfo) Swap(i int, j int) {
	m.Cols[i], m.Cols[j] = m.Cols[j], m.Cols[i]
}

func sqlWhereCombineIndexHandler(ctx *RuleHandlerCtx) {
	leftMostRule := ctx.getAuditRuleByID(SQLRuleWhereCombineIndexLeftMostID)
	leftMostNotEqRule := ctx.getAuditRuleByID(SQLRuleWhereCombineIndexLeftMostNotEqID)
	if leftMostRule == nil {
		return
	}

	visitor := &helper.TableNameWhereVisitor{
		ContainsSubquery: true,
	}
	ctx.node.Accept(visitor)

	lookupIndex := func(col *ast.ColumnNameExpr, tables []*tableSourceDefInfo) []*tableIndexInfo {
		for _, table := range tables {
			if col.Name.Schema.O != "" && col.Name.Schema.O == table.SchemaName() {
				continue
			}
			if col.Name.Table.O != "" && !table.IsTable(col.Name.Table.O) {
				continue
			}
			idxCol := table.Table.GetCompositeIndexCol(col.Name.Name.O)
			return idxCol
		}
		return nil
	}

	addMatchedIndex := func(matchCombineIndex map[string]*matchCombineIndexInfo, index *tableIndexInfo,
		pos int, col *ast.ColumnNameExpr, match bool) {
		idx, ok := matchCombineIndex[index.FullName()]
		if !ok {
			idx = &matchCombineIndexInfo{
				Index: index,
				Cols:  []*matchCombineIndexInfoCol{},
			}
		}
		idx.Cols = append(idx.Cols, &matchCombineIndexInfoCol{
			Pos:   pos,
			Col:   col,
			Match: match,
		})
		matchCombineIndex[index.FullName()] = idx
	}

	checkCombineIndex := func(exprNodes []ast.ExprNode, tables []*tableSourceDefInfo) {
		matchCombineIndex := map[string]*matchCombineIndexInfo{}
		for _, exprNode := range exprNodes {
			switch tt := exprNode.(type) {
			case *ast.BinaryOperationExpr:
				col, ok := tt.L.(*ast.ColumnNameExpr)
				if ok {
					matched := true
					if tt.Op == opcode.NE || tt.Op == opcode.Not || tt.Op == opcode.Not2 {
						matched = false
					}
					for _, idxCol := range lookupIndex(col, tables) {
						addMatchedIndex(matchCombineIndex, idxCol, idxCol.IndexCol(col.Name.Name.O), col, matched)
					}
				}
				col, ok = tt.R.(*ast.ColumnNameExpr)
				if ok {
					matched := true
					if tt.Op == opcode.NE || tt.Op == opcode.Not || tt.Op == opcode.Not2 {
						matched = false
					}
					for _, idxCol := range lookupIndex(col, tables) {
						addMatchedIndex(matchCombineIndex, idxCol, idxCol.IndexCol(col.Name.Name.O), col, matched)
					}
				}
			case *ast.PatternLikeOrIlikeExpr:
				col, ok := tt.Expr.(*ast.ColumnNameExpr)
				if ok && col != nil {
					val, ok := tt.Pattern.(*test_driver.ValueExpr)
					if ok && (val.Datum.Kind() == test_driver.KindString || val.Datum.Kind() == test_driver.KindBytes) {
						data := val.Datum.GetBytes()
						matched := true
						// Prefix matching
						if len(data) > 0 && (data[0] == '%' || data[0] == '_' || tt.Not) {
							matched = false
						}
						for _, idxCol := range lookupIndex(col, tables) {
							addMatchedIndex(matchCombineIndex, idxCol, idxCol.IndexCol(col.Name.Name.O), col, matched)
						}
					}
				}
			}
		}

		matchPos0Indexes := []*matchCombineIndexInfo{}
		matchPosNot0Indexes := []*matchCombineIndexInfo{}
		matchPos0NotEqIndexes := []*matchCombineIndexInfo{}
		for _, idx := range matchCombineIndex {
			sort.Sort(idx)
			if idx.Cols[0].Pos != 0 {
				matchPosNot0Indexes = append(matchPosNot0Indexes, idx)
			} else {
				matchPos0Indexes = append(matchPos0Indexes, idx)
				if !idx.Cols[0].Match {
					matchPos0NotEqIndexes = append(matchPos0NotEqIndexes, idx)
				}
			}
		}

		if len(matchPos0NotEqIndexes) > 0 && len(matchPos0NotEqIndexes) == len(matchPos0Indexes) {
			ctx.AddResults(&SQLAuditRuleResult{
				Rule: leftMostRule,
				Pos:  matchPos0NotEqIndexes[0].Cols[0].Col.OriginTextPosition(),
				Msg:  locale.Localize(ctx.GetLanguage(), leftMostNotEqRule.Message, nil),
			})
		}
		if len(matchPosNot0Indexes) > 0 && len(matchPos0Indexes) == 0 {
			ctx.AddResults(&SQLAuditRuleResult{
				Rule: leftMostRule,
				Pos:  matchPosNot0Indexes[0].Cols[0].Col.OriginTextPosition(),
				Msg:  locale.Localize(ctx.GetLanguage(), leftMostRule.Message, nil),
			})
		}
	}

	var checkIndex func(node ast.ExprNode, tables []*tableSourceDefInfo) []ast.ExprNode
	checkIndex = func(node ast.ExprNode, tables []*tableSourceDefInfo) []ast.ExprNode {
		if node == nil {
			return nil
		}
		switch tt := node.(type) {
		case *ast.BinaryOperationExpr:
			switch tt.Op {
			case opcode.LogicAnd, opcode.LogicOr:
				return append(checkIndex(tt.L, tables), checkIndex(tt.R, tables)...)
			default:
				_, ok := tt.L.(*ast.ColumnNameExpr)
				if ok {
					return []ast.ExprNode{tt}
				}
				_, ok = tt.R.(*ast.ColumnNameExpr)
				if ok {
					return []ast.ExprNode{tt}
				}
			}
		case *ast.PatternLikeOrIlikeExpr:
			col, ok := tt.Expr.(*ast.ColumnNameExpr)
			if ok && col != nil {
				return []ast.ExprNode{tt}
			}
		case *ast.ParenthesesExpr:
			return checkIndex(tt.Expr, tables)
		}
		return nil
	}

	for _, whereInfo := range visitor.Tables {
		tables := []*tableSourceDefInfo{}
		for _, table := range whereInfo.Tables {
			tableInfo, err := ctx.ctx.GetSchemaTableSourceInfo(table)
			if err != nil {
				slog.Error("GetSchemaTableInfo error", "error", err, "table", table.OriginalText())
				continue
			}
			tables = append(tables, tableInfo)
		}

		exprs := checkIndex(whereInfo.WhereExpr, tables)
		if len(exprs) > 0 {
			checkCombineIndex(exprs, tables)
		}
	}
}
