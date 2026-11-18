package parser

import (
	"strings"

	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
	"github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/opcode"
)

func copyNodeMeta(dst Node, src ast.Node) {
	if dst == nil || src == nil {
		return
	}
	dst.SetOriginTextPosition(src.OriginTextPosition())
	if txt := src.Text(); txt != "" {
		dst.SetText(txt)
	}
}

// ConvertTiDBStmtToCustom converts a TiDB statement to a custom statement
func ConvertTiDBStmtToCustom(tidbStmt ast.StmtNode) StmtNode {
	if tidbStmt == nil {
		return nil
	}

	var result StmtNode
	switch stmt := tidbStmt.(type) {
	case *ast.SelectStmt:
		result = convertSelectStmt(stmt)
	case *ast.InsertStmt:
		result = convertInsertStmt(stmt)
	case *ast.UpdateStmt:
		result = convertUpdateStmt(stmt)
	case *ast.DeleteStmt:
		result = convertDeleteStmt(stmt)
	case *ast.CreateTableStmt:
		result = convertCreateTableStmt(stmt)
	case *ast.DropTableStmt:
		result = convertDropTableStmt(stmt)
	case *ast.AlterTableStmt:
		result = convertAlterTableStmt(stmt)
	case *ast.CreateDatabaseStmt:
		result = convertCreateDatabaseStmt(stmt)
	case *ast.DropDatabaseStmt:
		result = convertDropDatabaseStmt(stmt)
	case *ast.CreateIndexStmt:
		result = convertCreateIndexStmt(stmt)
	case *ast.DropIndexStmt:
		result = convertDropIndexStmt(stmt)
	case *ast.ShowStmt:
		result = convertShowStmt(stmt)
	case *ast.SetStmt:
		result = convertSetStmt(stmt)
	case *ast.UseStmt:
		result = convertUseStmt(stmt)
	case *ast.ExplainStmt:
		result = convertExplainStmt(stmt)
	case *ast.BeginStmt:
		result = convertBeginStmt(stmt)
	case *ast.CommitStmt:
		result = convertCommitStmt(stmt)
	case *ast.RollbackStmt:
		result = convertRollbackStmt(stmt)
	case *ast.SetOprStmt:
		result = convertSetOprStmt(stmt)
	default:
		return nil
	}
	copyNodeMeta(result, tidbStmt)
	return result
}

// ConvertTiDBExprToCustom converts a TiDB expression to a custom expression
func ConvertTiDBExprToCustom(tidbExpr ast.ExprNode) ExprNode {
	if tidbExpr == nil {
		return nil
	}

	var result ExprNode
	switch expr := tidbExpr.(type) {
	case *ast.BinaryOperationExpr:
		result = convertBinaryOperationExpr(expr)
	case *ast.UnaryOperationExpr:
		result = convertUnaryOperationExpr(expr)
	case *ast.ColumnNameExpr:
		result = convertColumnNameExpr(expr)
	case ast.ValueExpr:
		result = convertValueExpr(expr)
	case *ast.FuncCallExpr:
		result = convertFuncCallExpr(expr)
	case *ast.ParenthesesExpr:
		result = convertParenthesesExpr(expr)
	case *ast.PatternInExpr:
		result = convertPatternInExpr(expr)
	case *ast.PatternLikeOrIlikeExpr:
		result = convertPatternLikeOrIlikeExpr(expr)
	case *ast.BetweenExpr:
		result = convertBetweenExpr(expr)
	case *ast.CaseExpr:
		result = convertCaseExpr(expr)
	case *ast.SubqueryExpr:
		result = convertSubqueryExpr(expr)
	case *ast.RowExpr:
		result = convertRowExpr(expr)
	case *ast.AggregateFuncExpr:
		result = convertAggregateFuncExpr(expr)
	case *ast.IsNullExpr:
		result = convertIsNullExpr(expr)
	case *ast.IsTruthExpr:
		result = convertIsTruthExpr(expr)
	case *ast.VariableExpr:
		result = convertVariableExpr(expr)
	case *ast.CompareSubqueryExpr:
		result = convertCompareSubqueryExpr(expr)
	case *ast.PatternRegexpExpr:
		result = convertPatternRegexpExpr(expr)
	case *ast.ExistsSubqueryExpr:
		result = convertExistsSubqueryExpr(expr)
	case *ast.DefaultExpr:
		result = convertDefaultExpr(expr)
	case *ast.ValuesExpr:
		result = convertValuesExpr(expr)
	case *ast.SetCollationExpr:
		result = convertSetCollationExpr(expr)
	case *ast.MatchAgainst:
		result = convertMatchAgainst(expr)
	case *ast.MaxValueExpr:
		result = convertMaxValueExpr(expr)
	case *ast.TableNameExpr:
		result = convertTableNameExpr(expr)
	case *ast.WindowFuncExpr:
		result = convertWindowFuncExpr(expr)
	case *ast.FuncCastExpr:
		result = convertFuncCastExpr(expr)
	case *ast.PositionExpr:
		result = convertPositionExpr(expr)
	default:
		// For unsupported expressions, return a basic expression node
		result = &exprNode{}
	}
	copyNodeMeta(result, tidbExpr)
	return result
}

func convertBinaryOperationExpr(tidbExpr *ast.BinaryOperationExpr) *BinaryOperationExpr {
	return &BinaryOperationExpr{
		Op: convertOp(tidbExpr.Op),
		L:  ConvertTiDBExprToCustom(tidbExpr.L),
		R:  ConvertTiDBExprToCustom(tidbExpr.R),
	}
}

func convertUnaryOperationExpr(tidbExpr *ast.UnaryOperationExpr) *UnaryOperationExpr {
	return &UnaryOperationExpr{
		Op: convertOp(tidbExpr.Op),
		V:  ConvertTiDBExprToCustom(tidbExpr.V),
	}
}

func convertColumnNameExpr(tidbExpr *ast.ColumnNameExpr) *ColumnNameExpr {
	// Create ColumnName with original names (as written in SQL).
	// The Resolved* fields will be populated later by FieldResolver.FixFields().
	// This mirrors MySQL's behavior where Item_ident stores m_orig_* during parsing,
	// and the resolved names are set during fix_fields().
	return &ColumnNameExpr{
		Name: &ColumnName{
			// Original names (corresponding to MySQL's m_orig_*)
			Schema: NewCIStr(tidbExpr.Name.Schema.O),
			Table:  NewCIStr(tidbExpr.Name.Table.O),
			Name:   NewCIStr(tidbExpr.Name.Name.O),
			// Resolved* fields are left empty, to be filled by fix_fields
			// Fixed is false by default, indicating fix_fields hasn't been called
		},
	}
}

func convertValueExpr(tidbExpr ast.ValueExpr) *ValueExpr {
	value := NewValueExpr(tidbExpr.GetValue())
	if _, parameter := tidbExpr.(ast.ParamMarkerExpr); parameter {
		value.SetFlag(FlagHasParamMarker)
		return value
	}
	if tp := tidbExpr.GetType(); tp != nil {
		value.SetType(&FieldType{
			Tp: tp.GetType(), Flag: tp.GetFlag(), Flen: tp.GetFlen(), Decimal: tp.GetDecimal(),
			Charset: tp.GetCharset(), Collate: tp.GetCollate(),
		})
	}
	return value
}

func convertFuncCallExpr(tidbExpr *ast.FuncCallExpr) *FuncCallExpr {
	args := make([]ExprNode, len(tidbExpr.Args))
	for i, arg := range tidbExpr.Args {
		args[i] = ConvertTiDBExprToCustom(arg)
	}
	return &FuncCallExpr{
		Tp:     FuncCallExprType(tidbExpr.Tp),
		Schema: NewCIStr(tidbExpr.Schema.O),
		FnName: NewCIStr(tidbExpr.FnName.O),
		Args:   args,
	}
}

func convertParenthesesExpr(tidbExpr *ast.ParenthesesExpr) *ParenthesesExpr {
	return &ParenthesesExpr{
		Expr: ConvertTiDBExprToCustom(tidbExpr.Expr),
	}
}

func convertPatternInExpr(tidbExpr *ast.PatternInExpr) *PatternInExpr {
	list := make([]ExprNode, len(tidbExpr.List))
	for i, expr := range tidbExpr.List {
		list[i] = ConvertTiDBExprToCustom(expr)
	}
	var sel *SubqueryExpr
	if tidbExpr.Sel != nil {
		if subquery, ok := tidbExpr.Sel.(*ast.SubqueryExpr); ok {
			sel = convertSubqueryExpr(subquery)
		}
	}
	return &PatternInExpr{
		Expr: ConvertTiDBExprToCustom(tidbExpr.Expr),
		List: list,
		Not:  tidbExpr.Not,
		Sel:  sel,
	}
}

func convertPatternLikeOrIlikeExpr(tidbExpr *ast.PatternLikeOrIlikeExpr) *PatternLikeOrIlikeExpr {
	return &PatternLikeOrIlikeExpr{
		Expr:     ConvertTiDBExprToCustom(tidbExpr.Expr),
		Pattern:  ConvertTiDBExprToCustom(tidbExpr.Pattern),
		Not:      tidbExpr.Not,
		IsLike:   tidbExpr.IsLike,
		Escape:   tidbExpr.Escape,
		PatChars: tidbExpr.PatChars,
		PatTypes: tidbExpr.PatTypes,
	}
}

func convertBetweenExpr(tidbExpr *ast.BetweenExpr) *BetweenExpr {
	return &BetweenExpr{
		Expr:  ConvertTiDBExprToCustom(tidbExpr.Expr),
		Left:  ConvertTiDBExprToCustom(tidbExpr.Left),
		Right: ConvertTiDBExprToCustom(tidbExpr.Right),
		Not:   tidbExpr.Not,
	}
}

func convertCaseExpr(tidbExpr *ast.CaseExpr) *CaseExpr {
	var value ExprNode
	if tidbExpr.Value != nil {
		value = ConvertTiDBExprToCustom(tidbExpr.Value)
	}

	whenClauses := make([]*WhenClause, len(tidbExpr.WhenClauses))
	for i, whenClause := range tidbExpr.WhenClauses {
		whenClauses[i] = convertWhenClause(whenClause)
	}

	var elseClause ExprNode
	if tidbExpr.ElseClause != nil {
		elseClause = ConvertTiDBExprToCustom(tidbExpr.ElseClause)
	}

	return &CaseExpr{
		Value:       value,
		WhenClauses: whenClauses,
		ElseClause:  elseClause,
	}
}

func convertWhenClause(tidbExpr *ast.WhenClause) *WhenClause {
	return &WhenClause{
		Expr:   ConvertTiDBExprToCustom(tidbExpr.Expr),
		Result: ConvertTiDBExprToCustom(tidbExpr.Result),
	}
}

func convertSubqueryExpr(tidbExpr *ast.SubqueryExpr) *SubqueryExpr {
	result := &SubqueryExpr{
		Query:      convertResultSetNode(tidbExpr.Query),
		Evaluated:  tidbExpr.Evaluated,
		Correlated: tidbExpr.Correlated,
		MultiRows:  tidbExpr.MultiRows,
		Exists:     tidbExpr.Exists,
	}
	copyNodeMeta(result, tidbExpr)
	if result.Text() == "" {
		var restored strings.Builder
		if err := tidbExpr.Restore(format.NewRestoreCtx(format.DefaultRestoreFlags, &restored)); err == nil {
			result.SetText(restored.String())
		}
	}
	return result
}

func convertCompareSubqueryExpr(tidbExpr *ast.CompareSubqueryExpr) *CompareSubqueryExpr {
	return &CompareSubqueryExpr{
		L:   ConvertTiDBExprToCustom(tidbExpr.L),
		Op:  convertOp(tidbExpr.Op),
		R:   ConvertTiDBExprToCustom(tidbExpr.R),
		All: tidbExpr.All,
	}
}

func convertRowExpr(tidbExpr *ast.RowExpr) *RowExpr {
	values := make([]ExprNode, len(tidbExpr.Values))
	for i, val := range tidbExpr.Values {
		values[i] = ConvertTiDBExprToCustom(val)
	}
	return &RowExpr{
		Values: values,
	}
}

func convertAggregateFuncExpr(tidbExpr *ast.AggregateFuncExpr) *AggregateFuncExpr {
	args := make([]ExprNode, len(tidbExpr.Args))
	for i, arg := range tidbExpr.Args {
		args[i] = ConvertTiDBExprToCustom(arg)
	}
	return &AggregateFuncExpr{
		F:        string(tidbExpr.F),
		Args:     args,
		Distinct: tidbExpr.Distinct,
	}
}

func convertPatternRegexpExpr(tidbExpr *ast.PatternRegexpExpr) *PatternRegexpExpr {
	return &PatternRegexpExpr{
		Expr:    ConvertTiDBExprToCustom(tidbExpr.Expr),
		Pattern: ConvertTiDBExprToCustom(tidbExpr.Pattern),
		Not:     tidbExpr.Not,
	}
}

func convertIsNullExpr(tidbExpr *ast.IsNullExpr) *IsNullExpr {
	return &IsNullExpr{
		Expr: ConvertTiDBExprToCustom(tidbExpr.Expr),
		Not:  tidbExpr.Not,
	}
}

func convertIsTruthExpr(tidbExpr *ast.IsTruthExpr) *IsTruthExpr {
	return &IsTruthExpr{
		Expr: ConvertTiDBExprToCustom(tidbExpr.Expr),
		Not:  tidbExpr.Not,
		True: tidbExpr.True,
	}
}

func convertVariableExpr(tidbExpr *ast.VariableExpr) *VariableExpr {
	return &VariableExpr{
		Name:          tidbExpr.Name,
		IsGlobal:      tidbExpr.IsGlobal,
		IsSystem:      tidbExpr.IsSystem,
		ExplicitScope: tidbExpr.ExplicitScope,
		Value:         ConvertTiDBExprToCustom(tidbExpr.Value),
	}
}

func convertExistsSubqueryExpr(tidbExpr *ast.ExistsSubqueryExpr) *ExistsSubqueryExpr {
	return &ExistsSubqueryExpr{
		Sel: ConvertTiDBExprToCustom(tidbExpr.Sel),
		Not: tidbExpr.Not,
	}
}

func convertDefaultExpr(tidbExpr *ast.DefaultExpr) *DefaultExpr {
	var name *ColumnName
	if tidbExpr.Name != nil {
		name = &ColumnName{
			Schema: NewCIStr(tidbExpr.Name.Schema.O),
			Table:  NewCIStr(tidbExpr.Name.Table.O),
			Name:   NewCIStr(tidbExpr.Name.Name.O),
		}
	}
	return &DefaultExpr{
		Name: name,
	}
}

func convertValuesExpr(tidbExpr *ast.ValuesExpr) *ValuesExpr {
	var column *ColumnNameExpr
	if tidbExpr.Column != nil {
		column = convertColumnNameExpr(tidbExpr.Column)
	}
	return &ValuesExpr{
		Column: column,
	}
}

func convertSetCollationExpr(tidbExpr *ast.SetCollationExpr) *SetCollationExpr {
	return &SetCollationExpr{
		Expr:    ConvertTiDBExprToCustom(tidbExpr.Expr),
		Collate: tidbExpr.Collate,
	}
}

func convertMatchAgainst(tidbExpr *ast.MatchAgainst) *MatchAgainst {
	columnNames := make([]*ColumnName, len(tidbExpr.ColumnNames))
	for i, col := range tidbExpr.ColumnNames {
		columnNames[i] = &ColumnName{
			Schema: NewCIStr(col.Schema.O),
			Table:  NewCIStr(col.Table.O),
			Name:   NewCIStr(col.Name.O),
		}
	}
	return &MatchAgainst{
		ColumnNames: columnNames,
		Against:     ConvertTiDBExprToCustom(tidbExpr.Against),
		Modifier:    FulltextSearchModifier(tidbExpr.Modifier),
	}
}

func convertMaxValueExpr(_ *ast.MaxValueExpr) *MaxValueExpr {
	return &MaxValueExpr{}
}

func convertPositionExpr(tidbExpr *ast.PositionExpr) *PositionExpr {
	var p interface{}
	if tidbExpr.P != nil {
		p = ConvertTiDBExprToCustom(tidbExpr.P)
	}
	return NewPositionExpr(uint64(tidbExpr.N), p)
}

func convertTableNameExpr(tidbExpr *ast.TableNameExpr) *TableNameExpr {
	return &TableNameExpr{
		Name: &TableName{
			Schema: NewCIStr(tidbExpr.Name.Schema.O),
			Name:   NewCIStr(tidbExpr.Name.Name.O),
		},
	}
}

func convertOp(op opcode.Op) Op {
	switch op {
	case opcode.LogicAnd:
		return OpLogicAnd
	case opcode.LogicOr:
		return OpLogicOr
	case opcode.EQ:
		return OpEQ
	case opcode.NE:
		return OpNE
	case opcode.NullEQ:
		return OpNullEQ
	case opcode.LT:
		return OpLT
	case opcode.LE:
		return OpLE
	case opcode.GE:
		return OpGE
	case opcode.GT:
		return OpGT
	case opcode.Plus:
		return OpPlus
	case opcode.Minus:
		return OpMinus
	case opcode.Mul:
		return OpMul
	case opcode.Div:
		return OpDiv
	case opcode.IntDiv:
		return OpIntDiv
	case opcode.Mod:
		return OpMod
	case opcode.LeftShift:
		return OpLeftShift
	case opcode.RightShift:
		return OpRightShift
	case opcode.And:
		return OpAnd
	case opcode.Or:
		return OpOr
	case opcode.Xor:
		return OpXor
	case opcode.LogicXor:
		return OpLogicXor
	case opcode.Not, opcode.Not2:
		return OpNot
	case opcode.BitNeg:
		return OpBitNeg
	case opcode.In:
		return OpIn
	case opcode.Like:
		return OpLike
	case opcode.Case:
		return OpCase
	case opcode.Regexp:
		return OpRegexp
	case opcode.IsNull:
		return OpIsNull
	case opcode.IsTruth:
		return OpIsTruth
	case opcode.IsFalsity:
		return OpIsFalsity
	default:
		return OpEQ // default fallback
	}
}

// ======================== DML Statement Converters ========================

func convertSelectStmt(stmt *ast.SelectStmt) *SelectStmt {
	result := &SelectStmt{
		Distinct:         stmt.Distinct,
		Kind:             SelectStmtKind(stmt.Kind),
		IsInBraces:       stmt.IsInBraces,
		QueryBlockOffset: stmt.QueryBlockOffset,
	}

	if stmt.SelectStmtOpts != nil {
		result.SelectStmtOpts = &SelectStmtOpts{
			Distinct:        stmt.SelectStmtOpts.Distinct,
			SQLBigResult:    stmt.SelectStmtOpts.SQLBigResult,
			SQLBufferResult: stmt.SelectStmtOpts.SQLBufferResult,
			SQLCache:        stmt.SelectStmtOpts.SQLCache,
			SQLSmallResult:  stmt.SelectStmtOpts.SQLSmallResult,
			CalcFoundRows:   stmt.SelectStmtOpts.CalcFoundRows,
			StraightJoin:    stmt.SelectStmtOpts.StraightJoin,
			Priority:        int(stmt.SelectStmtOpts.Priority),
			ExplicitAll:     stmt.SelectStmtOpts.ExplicitAll,
		}
	}

	if stmt.From != nil {
		result.From = convertTableRefsClause(stmt.From)
	}

	if stmt.Where != nil {
		result.Where = ConvertTiDBExprToCustom(stmt.Where)
	}

	if stmt.Fields != nil {
		result.Fields = convertFieldList(stmt.Fields)
	}

	if stmt.GroupBy != nil {
		result.GroupBy = convertGroupByClause(stmt.GroupBy)
	}

	if stmt.Having != nil {
		result.Having = convertHavingClause(stmt.Having)
	}

	if stmt.OrderBy != nil {
		result.OrderBy = convertOrderByClause(stmt.OrderBy)
	}

	if stmt.Limit != nil {
		result.Limit = convertLimit(stmt.Limit)
	}

	if stmt.LockInfo != nil {
		result.LockInfo = &SelectLockInfo{
			LockType: SelectLockType(stmt.LockInfo.LockType),
			WaitSec:  stmt.LockInfo.WaitSec,
		}
		if stmt.LockInfo.Tables != nil {
			result.LockInfo.Tables = make([]*TableName, len(stmt.LockInfo.Tables))
			for i, t := range stmt.LockInfo.Tables {
				result.LockInfo.Tables[i] = ConvertTableName(t)
			}
		}
	}

	if stmt.With != nil {
		result.With = convertWithClause(stmt.With)
	}

	if stmt.AfterSetOperator != nil {
		tp := SetOprType(*stmt.AfterSetOperator)
		result.AfterSetOperator = &tp
	}

	if stmt.Lists != nil {
		result.Lists = make([]*RowExpr, len(stmt.Lists))
		for i, row := range stmt.Lists {
			result.Lists[i] = convertRowExpr(row)
		}
	}

	return result
}

func convertInsertStmt(stmt *ast.InsertStmt) *InsertStmt {
	result := &InsertStmt{
		IsReplace: stmt.IsReplace,
		IgnoreErr: stmt.IgnoreErr,
		Priority:  int(stmt.Priority),
	}

	if stmt.Table != nil {
		result.Table = convertTableRefsClause(stmt.Table)
	}

	if stmt.Columns != nil {
		result.Columns = make([]*ColumnName, len(stmt.Columns))
		for i, col := range stmt.Columns {
			result.Columns[i] = ConvertColumnName(col)
		}
	}

	if stmt.Lists != nil {
		result.Lists = make([][]ExprNode, len(stmt.Lists))
		for i, list := range stmt.Lists {
			result.Lists[i] = make([]ExprNode, len(list))
			for j, expr := range list {
				result.Lists[i][j] = ConvertTiDBExprToCustom(expr)
			}
		}
	}

	// Note: TiDB's Setlist is a bool flag indicating INSERT ... SET syntax
	// Our custom AST has Setlist as []*Assignment, but TiDB stores the actual
	// assignments differently. Skip this conversion for now.

	if stmt.OnDuplicate != nil {
		result.OnDuplicate = make([]*Assignment, len(stmt.OnDuplicate))
		for i, assign := range stmt.OnDuplicate {
			result.OnDuplicate[i] = convertAssignment(assign)
		}
	}

	if stmt.Select != nil {
		result.Select = convertResultSetNode(stmt.Select)
	}

	if stmt.PartitionNames != nil {
		result.PartitionNames = make([]CIStr, len(stmt.PartitionNames))
		for i, name := range stmt.PartitionNames {
			result.PartitionNames[i] = NewCIStr(name.O)
		}
	}

	return result
}

func convertUpdateStmt(stmt *ast.UpdateStmt) *UpdateStmt {
	result := &UpdateStmt{
		LowPriority:   stmt.Priority == mysql.LowPriority,
		IgnoreErr:     stmt.IgnoreErr,
		MultipleTable: stmt.MultipleTable,
	}

	if stmt.TableRefs != nil {
		result.TableRefs = convertTableRefsClause(stmt.TableRefs)
	}

	if stmt.List != nil {
		result.List = make([]*Assignment, len(stmt.List))
		for i, assign := range stmt.List {
			result.List[i] = convertAssignment(assign)
		}
	}

	if stmt.Where != nil {
		result.Where = ConvertTiDBExprToCustom(stmt.Where)
	}

	if stmt.Order != nil {
		result.Order = convertOrderByClause(stmt.Order)
	}

	if stmt.Limit != nil {
		result.Limit = convertLimit(stmt.Limit)
	}

	if stmt.With != nil {
		result.With = convertWithClause(stmt.With)
	}

	return result
}

func convertDeleteStmt(stmt *ast.DeleteStmt) *DeleteStmt {
	result := &DeleteStmt{
		LowPriority:  stmt.Priority == mysql.LowPriority,
		Quick:        stmt.Quick,
		IgnoreErr:    stmt.IgnoreErr,
		IsMultiTable: stmt.IsMultiTable,
		BeforeFrom:   stmt.BeforeFrom,
	}

	if stmt.TableRefs != nil {
		result.TableRefs = convertTableRefsClause(stmt.TableRefs)
	}

	if stmt.Tables != nil {
		result.Tables = &DeleteTableList{
			Tables: make([]*TableName, len(stmt.Tables.Tables)),
		}
		for i, t := range stmt.Tables.Tables {
			result.Tables.Tables[i] = ConvertTableName(t)
		}
	}

	if stmt.Where != nil {
		result.Where = ConvertTiDBExprToCustom(stmt.Where)
	}

	if stmt.Order != nil {
		result.Order = convertOrderByClause(stmt.Order)
	}

	if stmt.Limit != nil {
		result.Limit = convertLimit(stmt.Limit)
	}

	if stmt.With != nil {
		result.With = convertWithClause(stmt.With)
	}

	return result
}

func convertSetOprStmt(stmt *ast.SetOprStmt) *SetOprStmt {
	result := &SetOprStmt{}

	if stmt.SelectList != nil {
		result.SelectList = convertSetOprSelectList(stmt.SelectList)
	}

	if stmt.OrderBy != nil {
		result.OrderBy = convertOrderByClause(stmt.OrderBy)
	}

	if stmt.Limit != nil {
		result.Limit = convertLimit(stmt.Limit)
	}

	if stmt.With != nil {
		result.With = convertWithClause(stmt.With)
	}

	return result
}

func convertSetOprSelectList(list *ast.SetOprSelectList) *SetOprSelectList {
	result := &SetOprSelectList{}

	if list.With != nil {
		result.With = convertWithClause(list.With)
	}

	if list.AfterSetOperator != nil {
		tp := SetOprType(*list.AfterSetOperator)
		result.AfterSetOperator = &tp
	}

	if list.Selects != nil {
		result.Selects = make([]Node, len(list.Selects))
		for i, sel := range list.Selects {
			switch s := sel.(type) {
			case *ast.SelectStmt:
				result.Selects[i] = convertSelectStmt(s)
			case *ast.SetOprSelectList:
				result.Selects[i] = convertSetOprSelectList(s)
			}
		}
	}

	return result
}

// ======================== DDL Statement Converters ========================

func convertCreateTableStmt(stmt *ast.CreateTableStmt) *CreateTableStmt {
	result := &CreateTableStmt{
		IfNotExists:      stmt.IfNotExists,
		TemporaryKeyword: TemporaryKeyword(stmt.TemporaryKeyword),
		OnCommitDelete:   stmt.OnCommitDelete,
		OnDuplicate:      OnDuplicateKeyHandlingType(stmt.OnDuplicate),
	}

	if stmt.Table != nil {
		result.Table = ConvertTableName(stmt.Table)
	}

	if stmt.ReferTable != nil {
		result.ReferTable = ConvertTableName(stmt.ReferTable)
	}

	if stmt.Cols != nil {
		result.Cols = make([]*ColumnDef, len(stmt.Cols))
		for i, col := range stmt.Cols {
			result.Cols[i] = convertColumnDef(col)
		}
	}

	if stmt.Constraints != nil {
		result.Constraints = make([]*Constraint, len(stmt.Constraints))
		for i, cons := range stmt.Constraints {
			result.Constraints[i] = convertConstraint(cons)
		}
	}

	if stmt.Options != nil {
		result.Options = make([]*TableOption, len(stmt.Options))
		for i, opt := range stmt.Options {
			result.Options[i] = convertTableOption(opt)
		}
	}

	if stmt.Partition != nil {
		result.Partition = convertPartitionOptions(stmt.Partition)
	}

	if stmt.Select != nil {
		result.Select = convertResultSetNode(stmt.Select)
	}

	return result
}

func convertDropTableStmt(stmt *ast.DropTableStmt) *DropTableStmt {
	result := &DropTableStmt{
		IfExists:         stmt.IfExists,
		IsView:           stmt.IsView,
		TemporaryKeyword: TemporaryKeyword(stmt.TemporaryKeyword),
	}

	if stmt.Tables != nil {
		result.Tables = make([]*TableName, len(stmt.Tables))
		for i, t := range stmt.Tables {
			result.Tables[i] = ConvertTableName(t)
		}
	}

	return result
}

func convertAlterTableStmt(stmt *ast.AlterTableStmt) *AlterTableStmt {
	result := &AlterTableStmt{}

	if stmt.Table != nil {
		result.Table = ConvertTableName(stmt.Table)
	}

	if stmt.Specs != nil {
		result.Specs = make([]*AlterTableSpec, len(stmt.Specs))
		for i, spec := range stmt.Specs {
			result.Specs[i] = convertAlterTableSpec(spec)
		}
	}

	return result
}

func convertCreateDatabaseStmt(stmt *ast.CreateDatabaseStmt) *CreateDatabaseStmt {
	result := &CreateDatabaseStmt{
		IfNotExists: stmt.IfNotExists,
		Name:        stmt.Name.O,
	}

	if stmt.Options != nil {
		result.Options = make([]*DatabaseOption, len(stmt.Options))
		for i, opt := range stmt.Options {
			result.Options[i] = &DatabaseOption{
				Tp:    DatabaseOptionType(opt.Tp),
				Value: opt.Value,
			}
		}
	}

	return result
}

func convertDropDatabaseStmt(stmt *ast.DropDatabaseStmt) *DropDatabaseStmt {
	return &DropDatabaseStmt{
		IfExists: stmt.IfExists,
		Name:     stmt.Name.O,
	}
}

func convertCreateIndexStmt(stmt *ast.CreateIndexStmt) *CreateIndexStmt {
	result := &CreateIndexStmt{
		IndexName:   stmt.IndexName,
		KeyType:     IndexKeyType(stmt.KeyType),
		IfNotExists: stmt.IfNotExists,
	}

	if stmt.Table != nil {
		result.Table = ConvertTableName(stmt.Table)
	}

	if stmt.IndexPartSpecifications != nil {
		result.IndexPartSpecList = make([]*IndexPartSpecification, len(stmt.IndexPartSpecifications))
		for i, spec := range stmt.IndexPartSpecifications {
			result.IndexPartSpecList[i] = convertIndexPartSpecification(spec)
		}
	}

	if stmt.IndexOption != nil {
		result.IndexOption = convertIndexOption(stmt.IndexOption)
	}

	if stmt.LockAlg != nil {
		result.LockAlg = &IndexLockAndAlgorithm{
			LockTp:      LockType(stmt.LockAlg.LockTp),
			AlgorithmTp: AlgorithmType(stmt.LockAlg.AlgorithmTp),
		}
	}

	return result
}

func convertDropIndexStmt(stmt *ast.DropIndexStmt) *DropIndexStmt {
	result := &DropIndexStmt{
		IfExists:  stmt.IfExists,
		IndexName: stmt.IndexName,
	}

	if stmt.Table != nil {
		result.Table = ConvertTableName(stmt.Table)
	}

	if stmt.LockAlg != nil {
		result.LockAlg = &IndexLockAndAlgorithm{
			LockTp:      LockType(stmt.LockAlg.LockTp),
			AlgorithmTp: AlgorithmType(stmt.LockAlg.AlgorithmTp),
		}
	}

	return result
}

// ======================== Misc Statement Converters ========================

func convertShowStmt(stmt *ast.ShowStmt) *ShowStmt {
	result := &ShowStmt{
		Tp:                    ShowStmtType(stmt.Tp),
		DBName:                stmt.DBName,
		Full:                  stmt.Full,
		IfNotExists:           stmt.IfNotExists,
		Extended:              stmt.Extended,
		GlobalScope:           stmt.GlobalScope,
		CountWarningsOrErrors: stmt.CountWarningsOrErrors,
	}

	if stmt.Table != nil {
		result.Table = ConvertTableName(stmt.Table)
	}

	if stmt.Column != nil {
		result.Column = ConvertColumnName(stmt.Column)
	}

	result.IndexName = NewCIStr(stmt.IndexName.O)
	result.Partition = NewCIStr(stmt.Partition.O)

	if stmt.Pattern != nil {
		result.Pattern = convertPatternLikeOrIlikeExpr(stmt.Pattern)
	}

	if stmt.Where != nil {
		result.Where = ConvertTiDBExprToCustom(stmt.Where)
	}

	if stmt.Limit != nil {
		result.Limit = convertLimit(stmt.Limit)
	}

	return result
}

func convertSetStmt(stmt *ast.SetStmt) *SetStmt {
	result := &SetStmt{}

	if stmt.Variables != nil {
		result.Variables = make([]*VariableAssignment, len(stmt.Variables))
		for i, v := range stmt.Variables {
			result.Variables[i] = convertVariableAssignment(v)
		}
	}

	return result
}

func convertUseStmt(stmt *ast.UseStmt) *UseStmt {
	return &UseStmt{
		DBName: stmt.DBName,
	}
}

func convertExplainStmt(stmt *ast.ExplainStmt) *ExplainStmt {
	result := &ExplainStmt{
		Format:  convertExplainFormat(stmt.Format),
		Analyze: stmt.Analyze,
	}

	if stmt.Stmt != nil {
		result.Stmt = ConvertTiDBStmtToCustom(stmt.Stmt)
	}

	return result
}

func convertExplainFormat(format string) ExplainFormatType {
	switch format {
	case "row":
		return ExplainFormatROW
	case "json":
		return ExplainFormatJSON
	case "tree":
		return ExplainFormatTree
	case "traditional":
		return ExplainFormatTraditional
	case "brief":
		return ExplainFormatBrief
	case "dot":
		return ExplainFormatDOT
	case "tidb_json":
		return ExplainFormatTiDBJSON
	case "cost_trace":
		return ExplainFormatCostTrace
	case "plan_cache":
		return ExplainFormatPlanCache
	case "binary":
		return ExplainFormatBinary
	case "verbose":
		return ExplainFormatVerbose
	case "true_card_cost":
		return ExplainFormatTrueCardCost
	default:
		return ExplainFormatDefault
	}
}

func convertBeginStmt(stmt *ast.BeginStmt) *BeginStmt {
	result := &BeginStmt{
		Mode:                  stmt.Mode,
		ReadOnly:              stmt.ReadOnly,
		CausalConsistencyOnly: stmt.CausalConsistencyOnly,
	}

	if stmt.AsOf != nil {
		result.AsOf = &AsOfClause{
			TsExpr: ConvertTiDBExprToCustom(stmt.AsOf.TsExpr),
		}
	}

	return result
}

func convertCommitStmt(stmt *ast.CommitStmt) *CommitStmt {
	return &CommitStmt{
		CompletionType: CompletionType(stmt.CompletionType),
	}
}

func convertRollbackStmt(stmt *ast.RollbackStmt) *RollbackStmt {
	return &RollbackStmt{
		SavepointName:  stmt.SavepointName,
		CompletionType: CompletionType(stmt.CompletionType),
	}
}

// ======================== Helper Converters ========================

func ConvertTableName(t *ast.TableName) *TableName {
	result := &TableName{
		Schema:  NewCIStr(t.Schema.O),
		Name:    NewCIStr(t.Name.O),
		IsAlias: t.IsAlias,
	}

	if t.IndexHints != nil {
		result.IndexHints = make([]*IndexHint, len(t.IndexHints))
		for i, hint := range t.IndexHints {
			result.IndexHints[i] = convertIndexHint(hint)
		}
	}

	if t.PartitionNames != nil {
		result.PartitionNames = make([]CIStr, len(t.PartitionNames))
		for i, name := range t.PartitionNames {
			result.PartitionNames[i] = NewCIStr(name.O)
		}
	}

	return result
}

// ConvertColumnName converts a TiDB ColumnName to a custom parser ColumnName
func ConvertColumnName(col *ast.ColumnName) *ColumnName {
	return &ColumnName{
		Schema: NewCIStr(col.Schema.O),
		Table:  NewCIStr(col.Table.O),
		Name:   NewCIStr(col.Name.O),
	}
}

func convertTableRefsClause(refs *ast.TableRefsClause) *TableRefsClause {
	result := &TableRefsClause{}

	if refs.TableRefs != nil {
		result.TableRefs = convertJoin(refs.TableRefs)
	}

	return result
}

func convertJoin(join *ast.Join) *Join {
	result := &Join{
		Tp:             JoinType(join.Tp),
		NaturalJoin:    join.NaturalJoin,
		StraightJoin:   join.StraightJoin,
		ExplicitParens: join.ExplicitParens,
	}

	if join.Left != nil {
		result.Left = convertResultSetNode(join.Left)
	}

	if join.Right != nil {
		result.Right = convertResultSetNode(join.Right)
	}

	if join.On != nil {
		result.On = &OnCondition{
			Expr: ConvertTiDBExprToCustom(join.On.Expr),
		}
	}

	if join.Using != nil {
		result.Using = make([]*ColumnName, len(join.Using))
		for i, col := range join.Using {
			result.Using[i] = ConvertColumnName(col)
		}
	}

	return result
}

func convertResultSetNode(node ast.ResultSetNode) ResultSetNode {
	if node == nil {
		return nil
	}

	switch n := node.(type) {
	case *ast.TableName:
		return ConvertTableName(n)
	case *ast.TableSource:
		return convertTableSource(n)
	case *ast.Join:
		return convertJoin(n)
	case *ast.SelectStmt:
		return convertSelectStmt(n)
	case *ast.SetOprStmt:
		return convertSetOprStmt(n)
	case *ast.SubqueryExpr:
		return convertSubqueryExpr(n)
	default:
		return nil
	}
}

func convertTableSource(src *ast.TableSource) *TableSource {
	result := &TableSource{
		AsName: NewCIStr(src.AsName.O),
	}

	if src.Source != nil {
		result.Source = convertResultSetNode(src.Source)

		// Extract actual table name and schema from source.
		// This mirrors MySQL's Table_ref which stores both alias and actual table name.
		switch s := src.Source.(type) {
		case *ast.TableName:
			result.ActualTableName = NewCIStr(s.Name.O)
			result.DBName = NewCIStr(s.Schema.O)
		case *ast.SelectStmt, *ast.SetOprStmt:
			// Derived table (subquery in FROM clause)
			result.IsDerivedTable = true
			// Note: FieldTranslation will be built by FieldResolver.buildFieldTranslation()
			// during fix_fields phase, similar to MySQL's Table_ref::create_field_translation()
		}
	}

	return result
}

func convertFieldList(fields *ast.FieldList) *FieldList {
	result := &FieldList{}

	if fields.Fields != nil {
		result.Fields = make([]*SelectField, len(fields.Fields))
		for i, f := range fields.Fields {
			result.Fields[i] = convertSelectField(f)
		}
	}

	return result
}

func convertSelectField(f *ast.SelectField) *SelectField {
	result := &SelectField{
		Offset:    f.Offset,
		AsName:    NewCIStr(f.AsName.O),
		Auxiliary: f.Auxiliary,
	}

	if f.WildCard != nil {
		result.WildCard = &WildCardField{
			Table:  NewCIStr(f.WildCard.Table.O),
			Schema: NewCIStr(f.WildCard.Schema.O),
		}
	}

	if f.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(f.Expr)
	}

	return result
}

func convertGroupByClause(group *ast.GroupByClause) *GroupByClause {
	result := &GroupByClause{
		Rollup: group.Rollup,
	}

	if group.Items != nil {
		result.Items = make([]*ByItem, len(group.Items))
		for i, item := range group.Items {
			result.Items[i] = convertByItem(item)
		}
	}

	return result
}

func convertHavingClause(having *ast.HavingClause) *HavingClause {
	return &HavingClause{
		Expr: ConvertTiDBExprToCustom(having.Expr),
	}
}

func convertOrderByClause(order *ast.OrderByClause) *OrderByClause {
	result := &OrderByClause{
		ForUnion: order.ForUnion,
	}

	if order.Items != nil {
		result.Items = make([]*ByItem, len(order.Items))
		for i, item := range order.Items {
			result.Items[i] = convertByItem(item)
		}
	}

	return result
}

func convertByItem(item *ast.ByItem) *ByItem {
	return &ByItem{
		Expr:      ConvertTiDBExprToCustom(item.Expr),
		Desc:      item.Desc,
		NullOrder: item.NullOrder,
	}
}

func convertLimit(limit *ast.Limit) *Limit {
	result := &Limit{}

	if limit.Count != nil {
		result.Count = ConvertTiDBExprToCustom(limit.Count)
	}

	if limit.Offset != nil {
		result.Offset = ConvertTiDBExprToCustom(limit.Offset)
	}

	return result
}

func convertWithClause(with *ast.WithClause) *WithClause {
	result := &WithClause{
		IsRecursive: with.IsRecursive,
	}

	if with.CTEs != nil {
		result.CTEs = make([]*CommonTableExpression, len(with.CTEs))
		for i, cte := range with.CTEs {
			result.CTEs[i] = convertCommonTableExpression(cte)
		}
	}

	return result
}

func convertCommonTableExpression(cte *ast.CommonTableExpression) *CommonTableExpression {
	result := &CommonTableExpression{
		Name:        NewCIStr(cte.Name.O),
		IsRecursive: cte.IsRecursive,
	}

	if cte.Query != nil {
		result.Query = convertSubqueryExpr(cte.Query)
	}

	if cte.ColNameList != nil {
		result.ColNameList = make([]CIStr, len(cte.ColNameList))
		for i, name := range cte.ColNameList {
			result.ColNameList[i] = NewCIStr(name.O)
		}
	}

	return result
}

func convertAssignment(assign *ast.Assignment) *Assignment {
	result := &Assignment{}

	if assign.Column != nil {
		result.Column = ConvertColumnName(assign.Column)
	}

	if assign.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(assign.Expr)
	}

	return result
}

func convertIndexHint(hint *ast.IndexHint) *IndexHint {
	result := &IndexHint{
		HintType:  IndexHintType(hint.HintType),
		HintScope: IndexHintScope(hint.HintScope),
	}

	if hint.IndexNames != nil {
		result.IndexNames = make([]CIStr, len(hint.IndexNames))
		for i, name := range hint.IndexNames {
			result.IndexNames[i] = NewCIStr(name.O)
		}
	}

	return result
}

func convertColumnDef(col *ast.ColumnDef) *ColumnDef {
	result := &ColumnDef{}

	if col.Name != nil {
		result.Name = ConvertColumnName(col.Name)
	}

	if col.Tp != nil {
		result.Tp = &FieldType{
			Tp:      col.Tp.GetType(),
			Flen:    col.Tp.GetFlen(),
			Decimal: col.Tp.GetDecimal(),
			Charset: col.Tp.GetCharset(),
			Collate: col.Tp.GetCollate(),
		}
	}

	if col.Options != nil {
		result.Options = make([]*ColumnOption, len(col.Options))
		for i, opt := range col.Options {
			result.Options[i] = convertColumnOption(opt)
		}
	}

	return result
}

func convertColumnOption(opt *ast.ColumnOption) *ColumnOption {
	result := &ColumnOption{
		Tp:             ColumnOptionType(opt.Tp),
		Stored:         opt.Stored,
		StrValue:       opt.StrValue,
		Enforced:       opt.Enforced,
		ConstraintName: opt.ConstraintName,
	}

	if opt.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(opt.Expr)
	}

	if opt.Refer != nil {
		result.Refer = convertReferenceDef(opt.Refer)
	}

	return result
}

func convertReferenceDef(ref *ast.ReferenceDef) *ReferenceDef {
	result := &ReferenceDef{
		Match: MatchType(ref.Match),
	}

	if ref.Table != nil {
		result.Table = ConvertTableName(ref.Table)
	}

	if ref.IndexPartSpecifications != nil {
		result.IndexPartSpec = make([]*IndexPartSpecification, len(ref.IndexPartSpecifications))
		for i, spec := range ref.IndexPartSpecifications {
			result.IndexPartSpec[i] = convertIndexPartSpecification(spec)
		}
	}

	if ref.OnDelete != nil {
		result.OnDelete = &OnDeleteOpt{
			ReferOpt: ReferOptionType(ref.OnDelete.ReferOpt),
		}
	}

	if ref.OnUpdate != nil {
		result.OnUpdate = &OnUpdateOpt{
			ReferOpt: ReferOptionType(ref.OnUpdate.ReferOpt),
		}
	}

	return result
}

func convertIndexPartSpecification(spec *ast.IndexPartSpecification) *IndexPartSpecification {
	result := &IndexPartSpecification{
		Length: spec.Length,
		Desc:   spec.Desc,
	}

	if spec.Column != nil {
		result.Column = ConvertColumnName(spec.Column)
	}

	if spec.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(spec.Expr)
	}

	return result
}

func convertIndexOption(opt *ast.IndexOption) *IndexOption {
	return &IndexOption{
		KeyBlockSize: opt.KeyBlockSize,
		Tp:           IndexType(opt.Tp),
		Comment:      opt.Comment,
		ParserName:   NewCIStr(opt.ParserName.O),
		Visibility:   IndexVisibility(opt.Visibility),
	}
}

func convertConstraint(cons *ast.Constraint) *Constraint {
	result := &Constraint{
		IfNotExists:  cons.IfNotExists,
		Tp:           ConstraintType(cons.Tp),
		Name:         cons.Name,
		Enforced:     cons.Enforced,
		InColumn:     cons.InColumn,
		InColumnName: cons.InColumnName,
		IsEmptyIndex: cons.IsEmptyIndex,
	}

	if cons.Keys != nil {
		result.Keys = make([]*IndexPartSpecification, len(cons.Keys))
		for i, key := range cons.Keys {
			result.Keys[i] = convertIndexPartSpecification(key)
		}
	}

	if cons.Refer != nil {
		result.Refer = convertReferenceDef(cons.Refer)
	}

	if cons.Option != nil {
		result.Option = convertIndexOption(cons.Option)
	}

	if cons.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(cons.Expr)
	}

	return result
}

func convertTableOption(opt *ast.TableOption) *TableOption {
	return &TableOption{
		Tp:        TableOptionType(opt.Tp),
		Default:   opt.Default,
		StrValue:  opt.StrValue,
		UintValue: opt.UintValue,
		BoolValue: opt.BoolValue,
	}
}

func convertPartitionOptions(opts *ast.PartitionOptions) *PartitionOptions {
	result := &PartitionOptions{
		Tp:     PartitionType(opts.Tp),
		Num:    opts.Num,
		Linear: opts.Linear,
	}

	if opts.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(opts.Expr)
	}

	if opts.ColumnNames != nil {
		result.ColumnNames = make([]*ColumnName, len(opts.ColumnNames))
		for i, col := range opts.ColumnNames {
			result.ColumnNames[i] = ConvertColumnName(col)
		}
	}

	if opts.Definitions != nil {
		result.Definitions = make([]*PartitionDefinition, len(opts.Definitions))
		for i, def := range opts.Definitions {
			result.Definitions[i] = convertPartitionDefinition(def)
		}
	}

	if opts.Sub != nil {
		result.Sub = convertPartitionMethod(opts.Sub)
	}

	return result
}

// convertPartitionMethod converts TiDB PartitionMethod to our PartitionOptions
func convertPartitionMethod(method *ast.PartitionMethod) *PartitionOptions {
	result := &PartitionOptions{
		Tp:     PartitionType(method.Tp),
		Num:    method.Num,
		Linear: method.Linear,
	}

	if method.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(method.Expr)
	}

	if method.ColumnNames != nil {
		result.ColumnNames = make([]*ColumnName, len(method.ColumnNames))
		for i, col := range method.ColumnNames {
			result.ColumnNames[i] = ConvertColumnName(col)
		}
	}

	return result
}

func convertPartitionDefinition(def *ast.PartitionDefinition) *PartitionDefinition {
	result := &PartitionDefinition{
		Name: NewCIStr(def.Name.O),
	}

	// Comment is a method in TiDB's PartitionDefinition
	if comment, ok := def.Comment(); ok {
		result.Comment = comment
	}

	// TiDB uses Clause interface for partition definition clause
	// We need to type-assert to extract the actual values
	if def.Clause != nil {
		switch clause := def.Clause.(type) {
		case *ast.PartitionDefinitionClauseLessThan:
			if clause.Exprs != nil {
				result.LessThan = make([]ExprNode, len(clause.Exprs))
				for i, expr := range clause.Exprs {
					result.LessThan[i] = ConvertTiDBExprToCustom(expr)
				}
				// Check if it's MAXVALUE
				for _, expr := range clause.Exprs {
					if _, ok := expr.(*ast.MaxValueExpr); ok {
						result.MaxValue = true
						break
					}
				}
			}
		case *ast.PartitionDefinitionClauseIn:
			if clause.Values != nil {
				result.InValues = make([][]ExprNode, len(clause.Values))
				for i, vals := range clause.Values {
					result.InValues[i] = make([]ExprNode, len(vals))
					for j, v := range vals {
						result.InValues[i][j] = ConvertTiDBExprToCustom(v)
					}
				}
			}
		}
	}

	if def.Options != nil {
		result.Options = make([]*TableOption, len(def.Options))
		for i, opt := range def.Options {
			result.Options[i] = convertTableOption(opt)
		}
	}

	return result
}

func convertAlterTableSpec(spec *ast.AlterTableSpec) *AlterTableSpec {
	result := &AlterTableSpec{
		IfExists:        spec.IfExists,
		IfNotExists:     spec.IfNotExists,
		NoWriteToBinlog: spec.NoWriteToBinlog,
		OnAllPartitions: spec.OnAllPartitions,
		Tp:              AlterTableType(spec.Tp),
		Name:            spec.Name,
		IndexName:       NewCIStr(spec.IndexName.O),
		LockType:        LockType(spec.LockType),
		Algorithm:       AlgorithmType(spec.Algorithm),
		Visibility:      IndexVisibility(spec.Visibility),
	}

	if spec.Constraint != nil {
		result.Constraint = convertConstraint(spec.Constraint)
	}

	if spec.Options != nil {
		result.Options = make([]*TableOption, len(spec.Options))
		for i, opt := range spec.Options {
			result.Options[i] = convertTableOption(opt)
		}
	}

	if spec.NewTable != nil {
		result.NewTable = ConvertTableName(spec.NewTable)
	}

	if spec.NewColumns != nil {
		result.NewColumns = make([]*ColumnDef, len(spec.NewColumns))
		for i, col := range spec.NewColumns {
			result.NewColumns[i] = convertColumnDef(col)
		}
	}

	if spec.NewConstraints != nil {
		result.NewConstraints = make([]*Constraint, len(spec.NewConstraints))
		for i, cons := range spec.NewConstraints {
			result.NewConstraints[i] = convertConstraint(cons)
		}
	}

	if spec.OldColumnName != nil {
		result.OldColumnName = ConvertColumnName(spec.OldColumnName)
	}

	if spec.NewColumnName != nil {
		result.NewColumnName = ConvertColumnName(spec.NewColumnName)
	}

	if spec.Position != nil {
		result.Position = &ColumnPosition{
			Tp: ColumnPositionType(spec.Position.Tp),
		}
		if spec.Position.RelativeColumn != nil {
			result.Position.RelativeColumn = ConvertColumnName(spec.Position.RelativeColumn)
		}
	}

	if spec.Partition != nil {
		result.Partition = convertPartitionOptions(spec.Partition)
	}

	if spec.PartitionNames != nil {
		result.PartitionNames = make([]CIStr, len(spec.PartitionNames))
		for i, name := range spec.PartitionNames {
			result.PartitionNames[i] = NewCIStr(name.O)
		}
	}

	return result
}

func convertVariableAssignment(v *ast.VariableAssignment) *VariableAssignment {
	result := &VariableAssignment{
		Name:     v.Name,
		IsGlobal: v.IsGlobal,
		IsSystem: v.IsSystem,
	}

	if v.Value != nil {
		result.Value = ConvertTiDBExprToCustom(v.Value)
	}

	// ExtendValue is a ValueExpr which implements ExprNode
	if v.ExtendValue != nil {
		result.ExtendValue = ConvertTiDBExprToCustom(v.ExtendValue)
	}

	return result
}

// ConvertTiDBWindowFuncExpr converts TiDB WindowFuncExpr to custom WindowFuncExpr
func convertWindowFuncExpr(expr *ast.WindowFuncExpr) *WindowFuncExpr {
	result := &WindowFuncExpr{
		Name:       expr.Name,
		Distinct:   expr.Distinct,
		IgnoreNull: expr.IgnoreNull,
		FromLast:   expr.FromLast,
	}

	if expr.Args != nil {
		result.Args = make([]ExprNode, len(expr.Args))
		for i, arg := range expr.Args {
			result.Args[i] = ConvertTiDBExprToCustom(arg)
		}
	}

	result.Spec = convertWindowSpec(&expr.Spec)

	return result
}

func convertWindowSpec(spec *ast.WindowSpec) WindowSpec {
	result := WindowSpec{
		Name:      NewCIStr(spec.Name.O),
		Ref:       NewCIStr(spec.Ref.O),
		OnlyAlias: spec.OnlyAlias,
	}

	if spec.PartitionBy != nil {
		result.PartitionBy = &PartitionByClause{}
		if spec.PartitionBy.Items != nil {
			result.PartitionBy.Items = make([]*ByItem, len(spec.PartitionBy.Items))
			for i, item := range spec.PartitionBy.Items {
				result.PartitionBy.Items[i] = convertByItem(item)
			}
		}
	}

	if spec.OrderBy != nil {
		result.OrderBy = convertOrderByClause(spec.OrderBy)
	}

	if spec.Frame != nil {
		result.Frame = &FrameClause{
			Type: FrameType(spec.Frame.Type),
			Extent: FrameExtent{
				Start: convertFrameBound(&spec.Frame.Extent.Start),
				End:   convertFrameBound(&spec.Frame.Extent.End),
			},
		}
	}

	return result
}

func convertFrameBound(bound *ast.FrameBound) FrameBound {
	result := FrameBound{
		Type:      BoundType(bound.Type),
		UnBounded: bound.UnBounded,
		Unit:      TimeUnitType(bound.Unit),
	}

	if bound.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(bound.Expr)
	}

	return result
}

// ConvertTiDBFuncCastExpr converts TiDB FuncCastExpr to custom FuncCastExpr
func convertFuncCastExpr(expr *ast.FuncCastExpr) *FuncCastExpr {
	result := &FuncCastExpr{
		FunctionType:    CastFunctionType(expr.FunctionType),
		ExplicitCharSet: expr.ExplicitCharSet,
	}

	if expr.Expr != nil {
		result.Expr = ConvertTiDBExprToCustom(expr.Expr)
	}

	if expr.Tp != nil {
		result.Tp = &FieldType{
			Tp:      expr.Tp.GetType(),
			Flen:    expr.Tp.GetFlen(),
			Decimal: expr.Tp.GetDecimal(),
			Charset: expr.Tp.GetCharset(),
			Collate: expr.Tp.GetCollate(),
		}
	}

	return result
}
