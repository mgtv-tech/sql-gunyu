package mysql

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func sqlGroupByCheckHandler(ctx *RuleHandlerCtx) {
	rule := ctx.getAuditRuleByID(SQLRuleGroupbyCheckID)
	diffTableRule := ctx.getAuditRuleByID(SQLRuleGroupbyDiffTableID)
	groupByTooManyItemRule := ctx.getAuditRuleByID(SQLRuleGroupbyTooManyItemID)
	groupByOpOnItemRule := ctx.getAuditRuleByID(SQLRuleGroupbyOpOnItemID)
	groupByNoUseRule := ctx.getAuditRuleByID(SQLRuleGroupbyNoUseID)

	if rule == nil && groupByTooManyItemRule == nil && groupByOpOnItemRule == nil &&
		diffTableRule == nil && groupByNoUseRule == nil {
		return
	}

	if _, ok := ctx.node.(*ast.SelectStmt); !ok {
		return
	}

	visitor := &helper.SelectStmtVisitor{}
	ctx.node.Accept(visitor)

	for _, stmt := range visitor.SelectStmt {
		if stmt.GroupBy != nil {

			if groupByTooManyItemRule != nil {
				maxGroupByColumnCount := groupByTooManyItemRule.GetParam(SQLRuleGroupbyTooManyItemParamMaxColumn).Value.(int)
				if len(stmt.GroupBy.Items) > maxGroupByColumnCount {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: groupByTooManyItemRule,
						Pos:  stmt.GroupBy.OriginTextPosition(),
						Msg: locale.Localize(ctx.GetLanguage(), groupByTooManyItemRule.Message,
							map[string]interface{}{"ColumnCount": len(stmt.GroupBy.Items)}),
					})
				}
			}

			if groupByOpOnItemRule != nil {
				for _, item := range stmt.GroupBy.Items {
					if item.Expr != nil {
						switch x := item.Expr.(type) {
						case *ast.FuncCallExpr, *ast.BinaryOperationExpr, *ast.UnaryOperationExpr:
							ctx.AddResults(&SQLAuditRuleResult{
								Rule: groupByOpOnItemRule,
								Pos:  x.OriginTextPosition(),
								Msg:  locale.Localize(ctx.GetLanguage(), groupByOpOnItemRule.Message, nil),
							})
						}
					}
				}
			}

			if diffTableRule != nil {
				tableMap := make(map[string]struct{})
				for _, item := range stmt.GroupBy.Items {
					col, ok := item.Expr.(*ast.ColumnNameExpr)
					if !ok {
						continue
					}
					// @TODO ignore the case where the column in the GROUP BY clause does not have a table name.
					// select t1.id, t2.age from users as t1, employees as t2 group by t1.id, age;
					if col.Name.Table.O != "" {
						tableMap[col.Name.Table.O] = struct{}{}
					}
				}
				if len(tableMap) > 1 {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: diffTableRule,
						Pos:  stmt.GroupBy.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), diffTableRule.Message, nil),
					})
				}
			}

			if groupByNoUseRule != nil && len(ctx.res.Result) == 0 {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: groupByNoUseRule,
					Pos:  stmt.GroupBy.OriginTextPosition(),
					Msg:  locale.Localize(ctx.GetLanguage(), groupByNoUseRule.Message, nil),
				})
			}
		}
	}
}

func sqlOrderbyHandler(ctx *RuleHandlerCtx) {
	rule := ctx.getAuditRuleByID(SQLRuleOrderbyCheckID)
	tooManyItemRule := ctx.getAuditRuleByID(SQLRuleOrderbyTooManyItemID)
	opOnItemRule := ctx.getAuditRuleByID(SQLRuleOrderbyOpOnItemID)
	notColumnRule := ctx.getAuditRuleByID(SQLRuleOrderbyNotColumnID)
	ckColumnLengthRule := ctx.getAuditRuleByID(SQLRuleOrderbyCheckColumnLengthID)

	if rule == nil && tooManyItemRule == nil && opOnItemRule == nil && notColumnRule == nil && ckColumnLengthRule == nil {
		return
	}

	var orderbyMaxColumnLength int64
	if ckColumnLengthRule != nil {
		orderbyMaxColumnLength = ckColumnLengthRule.GetParam(SQLRuleOrderbyCheckColumnLengthParamMaxColumn).Value.(int64)
	}

	if _, ok := ctx.node.(*ast.SelectStmt); !ok {
		return
	}

	visitor := &helper.SelectStmtVisitor{}
	ctx.node.Accept(visitor)

	for _, stmt := range visitor.SelectStmt {
		if stmt.OrderBy == nil {
			continue
		}

		if tooManyItemRule != nil {
			maxOrderByColumnCount := tooManyItemRule.GetParam(SQLRuleOrderbyTooManyItemParamMaxColumn).Value.(int)
			if len(stmt.OrderBy.Items) > maxOrderByColumnCount {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: tooManyItemRule,
					Pos:  stmt.OrderBy.OriginTextPosition(),
					Msg: locale.Localize(ctx.GetLanguage(), tooManyItemRule.Message,
						map[string]interface{}{"ColumnCount": len(stmt.OrderBy.Items)}),
				})
			}
		}

		if ckColumnLengthRule != nil {
			tables := getSelectStmtTableSources(ctx, stmt)
			for _, item := range stmt.OrderBy.Items {
				if item.Expr != nil {
					switch x := item.Expr.(type) {
					case *ast.ColumnNameExpr:
						col := tables.GetColumn(x.Name)
						if col != nil {
							if col.CharacterMaximumLength > orderbyMaxColumnLength {
								ctx.AddResults(&SQLAuditRuleResult{
									Rule: ckColumnLengthRule,
									Pos:  x.OriginTextPosition(),
									Msg:  locale.Localize(ctx.GetLanguage(), ckColumnLengthRule.Message, nil),
								})
							}
						}
					}
				}
			}
		}

		if opOnItemRule != nil || notColumnRule != nil {
			for _, item := range stmt.OrderBy.Items {
				if item.Expr != nil {
					switch x := item.Expr.(type) {
					case *ast.FuncCallExpr, *ast.BinaryOperationExpr, *ast.UnaryOperationExpr:
						if opOnItemRule != nil {
							ctx.AddResults(&SQLAuditRuleResult{
								Rule: opOnItemRule,
								Pos:  x.OriginTextPosition(),
								Msg:  locale.Localize(ctx.GetLanguage(), opOnItemRule.Message, nil),
							})
						}
					case *ast.ColumnNameExpr:

					default:
						if notColumnRule != nil {
							ctx.AddResults(&SQLAuditRuleResult{
								Rule: notColumnRule,
								Pos:  x.OriginTextPosition(),
								Msg:  locale.Localize(ctx.GetLanguage(), notColumnRule.Message, nil),
							})
						}
					}
				}
			}
		}
	}
}
