package mysql

import (
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/db"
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
			idxCol := table.Meta.GetIndexByCol(col.Name.Name.O)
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
	sqlWhereCheckOpColumnHandler := func(ctx *RuleHandlerCtx, checkFun func(table *db.TableMeta, col *ast.ColumnNameExpr, parentExpr ast.ExprNode) bool) {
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
					if checkFun(table.Meta, col, colOpVisitor.ParentExpr[i]) {
						return
					}
				}
			}
		})
	}

	sqlWhereCheckOpColumnHandler(ctx, func(table *db.TableMeta, col *ast.ColumnNameExpr, parentExpr ast.ExprNode) bool {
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
			ti, err := GetSchemaTableDefInfo(ctx.dbCtx, table)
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

// colType is columnType MySQL
func indexColDTCmpValue(colDataType string, value *test_driver.ValueExpr) bool {
	valueType := value.GetType()
	// 失效：
	// - 字符串类型索引列 vs 数值类型值
	// - DECIMAL / NUMERIC 索引列 vs FLOAT / DOUBLE 值
	// - 时间类型索引列 vs 不同时间类型值
	//   - DATE      vs DATETIME
	//   - DATE      vs TIMESTAMP
	//   - DATETIME  vs DATE
	//   - TIMESTAMP vs DATE
	//   - TIME      vs DATETIME
	//   - YEAR      vs DATE
	// - 数值类型索引列 vs 字符串值（非法或非标准）
	// - 二进制索引列 vs 非二进制值
	// - JSON 索引列 vs 任意值

	// 安全：
	// - 数值索引列 vs 字符串常量
	// - 字符串索引列 vs 字符串
	// - 时间索引列 vs 同类型字面量
	switch colDataType {
	// 字符串类型索引列 vs 数值类型值
	case db.ColDataTypeVarchar, db.ColDataTypeChar, db.ColDataTypeText, db.ColDataTypeTinytext, db.ColDataTypeMediumtext, db.ColDataTypeLongtext, db.ColDataTypeSet, db.ColDataTypeEnum:
		switch valueType.GetType() {
		case mysql_type.TypeInt24, mysql_type.TypeLonglong, mysql_type.TypeLong, mysql_type.TypeShort, mysql_type.TypeTiny:
			return false
		case mysql_type.TypeFloat, mysql_type.TypeDouble, mysql_type.TypeNewDecimal:
			return false
		}
	case db.ColDataTypeNumeric, db.ColDataTypeDecimal:
		switch valueType.GetType() {
		case mysql_type.TypeString, mysql_type.TypeVarString, mysql_type.TypeVarchar:
			val := value.Datum.GetString()
			_, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				return false
			}
			return true
		case mysql_type.TypeGeometry,
			mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob,
			mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet,
			mysql_type.TypeDate, mysql_type.TypeDatetime, mysql_type.TypeTimestamp, mysql_type.TypeYear, mysql_type.TypeNewDate, mysql_type.TypeDuration,
			mysql_type.TypeNull:
			return false
		}
	case db.ColDataTypeDate:
		switch valueType.GetType() {
		case mysql_type.TypeTiny, mysql_type.TypeShort, mysql_type.TypeLong, mysql_type.TypeLonglong, mysql_type.TypeInt24,
			mysql_type.TypeFloat, mysql_type.TypeDouble, mysql_type.TypeNewDecimal,
			mysql_type.TypeString, mysql_type.TypeVarString,
			mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob,
			mysql_type.TypeGeometry, mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet,
			mysql_type.TypeDatetime, mysql_type.TypeTimestamp, mysql_type.TypeDuration,
			mysql_type.TypeNull:
			return false
		}
	case db.ColDataTypeDatetime:
		switch valueType.GetType() {
		case mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob, mysql_type.TypeGeometry,
			mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet, mysql_type.TypeNull:
			return false
		case mysql_type.TypeTiny, mysql_type.TypeShort, mysql_type.TypeLong, mysql_type.TypeLonglong, mysql_type.TypeInt24,
			mysql_type.TypeFloat, mysql_type.TypeDouble, mysql_type.TypeNewDecimal, mysql_type.TypeString, mysql_type.TypeVarString:
			// 可能失效
		case mysql_type.TypeDate, mysql_type.TypeNewDate, mysql_type.TypeYear, mysql_type.TypeDuration, mysql_type.TypeTimestamp:
			// 可能失效
		}
	case db.ColDataTypeTimestamp:
		switch valueType.GetType() {
		case mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob, mysql_type.TypeGeometry,
			mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet, mysql_type.TypeNull:
			return false
		case mysql_type.TypeDate, mysql_type.TypeYear, mysql_type.TypeDuration, mysql_type.TypeNewDate:
			return false
		case mysql_type.TypeTiny, mysql_type.TypeShort, mysql_type.TypeLong, mysql_type.TypeLonglong, mysql_type.TypeInt24,
			mysql_type.TypeFloat, mysql_type.TypeDouble, mysql_type.TypeNewDecimal:
			// 可能失效
		case mysql_type.TypeString, mysql_type.TypeVarString:
			// 可能失效
		}
	case db.ColDataTypeTime:
		switch valueType.GetType() {
		case mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob, mysql_type.TypeGeometry,
			mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet, mysql_type.TypeNull,
			mysql_type.TypeDate, mysql_type.TypeNewDate, mysql_type.TypeYear, mysql_type.TypeDatetime, mysql_type.TypeTimestamp:
			return false
		case mysql_type.TypeTiny, mysql_type.TypeShort, mysql_type.TypeLong, mysql_type.TypeLonglong, mysql_type.TypeInt24,
			mysql_type.TypeFloat, mysql_type.TypeDouble, mysql_type.TypeNewDecimal:
			// 可能失效
		case mysql_type.TypeString, mysql_type.TypeVarString:
			// 可能失效
		}
	case db.ColDataTypeYear:
		switch valueType.GetType() {
		case mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob, mysql_type.TypeGeometry,
			mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet, mysql_type.TypeNull:
			return false
		case mysql_type.TypeDuration:
			return false
		case mysql_type.TypeString, mysql_type.TypeVarString:
			_, err := strconv.ParseInt(value.GetDatumString(), 10, 64)
			if err != nil {
				return false
			}
		}
	case db.ColDataTypeInt, db.ColDataTypeInteger, db.ColDataTypeSmallint, db.ColDataTypeTinyint, db.ColDataTypeBigint, db.ColDataTypeMediumint:
		switch valueType.GetType() {
		case mysql_type.TypeTinyBlob, mysql_type.TypeMediumBlob, mysql_type.TypeLongBlob, mysql_type.TypeBlob, mysql_type.TypeGeometry,
			mysql_type.TypeJSON, mysql_type.TypeEnum, mysql_type.TypeSet, mysql_type.TypeNull, mysql_type.TypeDate, mysql_type.TypeNewDate,
			mysql_type.TypeYear, mysql_type.TypeDatetime, mysql_type.TypeTimestamp, mysql_type.TypeDuration:
			return false
		case mysql_type.TypeString, mysql_type.TypeVarString:
			_, err := strconv.ParseInt(value.GetDatumString(), 10, 64)
			if err != nil {
				return false
			}
			// 可能失效
		}
	}
	return true
}

// indexColDTCmpColDT compares two column data types to determine if index will be invalidated
// colA is the index column data type, colB is the compared column data type
// Returns false if the comparison may cause index invalidation
func indexColDTCmpColDT(colA string, colB string) bool {
	// 同类型比较，索引有效
	if colA == colB {
		return true
	}

	// 定义类型分组
	isStringType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeVarchar, db.ColDataTypeChar, db.ColDataTypeText,
			db.ColDataTypeTinytext, db.ColDataTypeMediumtext, db.ColDataTypeLongtext:
			return true
		}
		return false
	}

	isIntegerType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeInt, db.ColDataTypeInteger, db.ColDataTypeSmallint,
			db.ColDataTypeTinyint, db.ColDataTypeBigint, db.ColDataTypeMediumint:
			return true
		}
		return false
	}

	isFloatType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeFloat, db.ColDataTypeDouble, db.ColDataTypeReal:
			return true
		}
		return false
	}

	isDecimalType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeDecimal, db.ColDataTypeNumeric:
			return true
		}
		return false
	}

	isBinaryType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeVarbinary, db.ColDataTypeTinyblob, db.ColDataTypeBlob,
			db.ColDataTypeMediumblob, db.ColDataTypeLONGBLOB:
			return true
		}
		return false
	}

	isDateTimeType := func(dt string) bool {
		switch dt {
		case db.ColDataTypeDatetime, db.ColDataTypeTimestamp, db.ColDataTypeDate,
			db.ColDataTypeTime, db.ColDataTypeYear:
			return true
		}
		return false
	}

	// 失效：字符串类型索引列 vs 数值类型列
	if isStringType(colA) {
		if isIntegerType(colB) || isFloatType(colB) || isDecimalType(colB) {
			return false
		}
	}

	// 失效：DECIMAL / NUMERIC 索引列 vs FLOAT / DOUBLE 列
	if isDecimalType(colA) {
		if isFloatType(colB) {
			return false
		}
		if isBinaryType(colB) || isDateTimeType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	}

	// 失效：时间类型索引列 vs 不同时间类型列
	switch colA {
	case db.ColDataTypeDate:
		switch colB {
		case db.ColDataTypeDatetime, db.ColDataTypeTimestamp, db.ColDataTypeTime:
			return false
		}
		if isIntegerType(colB) || isFloatType(colB) || isDecimalType(colB) || isStringType(colB) || isBinaryType(colB) {
			return false
		}
	case db.ColDataTypeDatetime:
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	case db.ColDataTypeTimestamp:
		switch colB {
		case db.ColDataTypeDate, db.ColDataTypeYear, db.ColDataTypeTime:
			return false
		}
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	case db.ColDataTypeTime:
		switch colB {
		case db.ColDataTypeDate, db.ColDataTypeYear, db.ColDataTypeDatetime, db.ColDataTypeTimestamp:
			return false
		}
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	case db.ColDataTypeYear:
		if isBinaryType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet || colB == db.ColDataTypeTime {
			return false
		}
	}

	// 失效：整数类型索引列 vs 不兼容类型
	if isIntegerType(colA) {
		if isBinaryType(colB) || isDateTimeType(colB) {
			return false
		}
		if colB == db.ColDataTypeEnum || colB == db.ColDataTypeSet {
			return false
		}
	}

	// 失效：二进制类型索引列 vs 非二进制类型
	if isBinaryType(colA) {
		if !isBinaryType(colB) {
			return false
		}
	}

	// 失效：ENUM/SET 索引列 vs 数值/时间/二进制类型
	if colA == db.ColDataTypeEnum || colA == db.ColDataTypeSet {
		if isIntegerType(colB) || isFloatType(colB) || isDecimalType(colB) {
			return false
		}
		if isDateTimeType(colB) || isBinaryType(colB) {
			return false
		}
	}

	return true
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

	getTables := func(col *ast.ColumnNameExpr, tables []*db.TableMeta) *db.TableMeta {
		for _, table := range tables {
			if col.Name.Schema.O != "" && col.Name.Schema.O == table.Schema {
				continue
			}
			if col.Name.Table.O != "" && col.Name.Table.O != table.Name {
				continue
			}
			return table
		}
		return nil
	}

	checkColValType := func(colExpr *ast.ColumnNameExpr, value ast.ExprNode, tables []*db.TableMeta) {
		if colExpr == nil || value == nil {
			return
		}

		table := getTables(colExpr, tables)
		if table == nil {
			return
		}
		col := table.GetColumn(colExpr.Name.Name.O)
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
			if !indexColDTCmpValue(col.DataType, v) {
				ctx.AddResults(&SQLAuditRuleResult{
					Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCheckIndexColValTypeMessage, map[string]interface{}{
						"ColumnName": col.Name,
						"ColumnType": col.DataType,
						"ValueName":  valueName,
						"ValueType":  v.GetType().String(),
					}),
				})
			}
		} else {
			colB, ok := value.(*ast.ColumnNameExpr)
			if !ok {
				return
			}
			table := getTables(colB, tables)
			if table == nil {
				return
			}
			tableCol := table.GetColumn(col.Name)
			if tableCol == nil {
				return
			}
			if !indexColDTCmpColDT(col.DataType, tableCol.DataType) {
				ctx.AddResults(&SQLAuditRuleResult{
					Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereCheckIndexColValTypeMessage, map[string]interface{}{
						"ColumnName": col.Name,
						"ColumnType": col.DataType,
						"ValueName":  valueName,
						"ValueType":  valueFieldTp.String(),
					}),
				})
			}
		}
	}

	var checkTypes func(node ast.ExprNode, tables []*db.TableMeta) bool
	checkTypes = func(node ast.ExprNode, tables []*db.TableMeta) bool {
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

	var checkIndex func(node ast.ExprNode, tables []*db.TableMeta) bool
	checkIndex = func(node ast.ExprNode, tables []*db.TableMeta) bool {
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
							idxCol := table.GetIndexByCol(col.Name.Name.O)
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
		tables := []*db.TableMeta{}
		for _, table := range whereInfo.Tables {
			tableMeta, err := GetSchemaTableMeta(ctx.dbCtx, table)
			if err != nil {
				slog.Error("GetSchemaTableInfo error", "error", err, "table", table.OriginalText())
				continue
			}
			tables = append(tables, tableMeta)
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
			tableInfo, err := GetSchemaTableDefInfo(ctx.dbCtx, table)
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
