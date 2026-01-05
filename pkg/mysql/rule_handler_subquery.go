package mysql

import (
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/helper"
	"git.imgo.tv/ft/sql-gunyu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func sqlWhereNoSubQueryHandler(ctx *RuleHandlerCtx) {
	tableWhereVisitor := &helper.TableNameWhereVisitor{}
	ctx.node.Accept(tableWhereVisitor)

	for _, tableWhereInfo := range tableWhereVisitor.Tables {
		if tableWhereInfo.WhereExpr != nil {
			subqueryVisitor := &helper.SubqueryVisitor{}
			tableWhereInfo.WhereExpr.Accept(subqueryVisitor)

			for _, subquery := range subqueryVisitor.Subqueries {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: ctx.GetCurrentRule(),
					Pos:  subquery.OriginTextPosition(),
					Msg:  locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereNoSubQueryMessage, nil),
				})
			}
		}
	}
}

func sqlWhereNoScalarSubqueryHandler(ctx *RuleHandlerCtx) {
	tableWhereVisitor := &helper.TableNameWhereVisitor{}
	ctx.node.Accept(tableWhereVisitor)

	for _, tableWhereInfo := range tableWhereVisitor.Tables {
		if tableWhereInfo.WhereExpr != nil {
			subqueryVisitor := &helper.SubqueryVisitor{}
			tableWhereInfo.WhereExpr.Accept(subqueryVisitor)

			for _, subquery := range subqueryVisitor.Subqueries {
				selectStmt, ok := subquery.Query.(*ast.SelectStmt)
				if !ok {
					continue
				}
				// @TODO should check wildcard in selectStmt.Fields
				if selectStmt.Fields != nil && len(selectStmt.Fields.Fields) == 1 {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: ctx.GetCurrentRule(),
						Pos:  subquery.OriginTextPosition(),
						Msg:  locale.Localize(ctx.GetLanguage(), locale.SQLRuleWhereNoScalarSubqueryMessage, nil),
					})
				}
			}
		}
	}
}

func sqlMaxNestedSubqueryHandler(ctx *RuleHandlerCtx) {
	rule := ctx.GetCurrentRule()

	subqueryVisitor := &helper.SubQueryNestedNumberVisitor{}
	ctx.node.Accept(subqueryVisitor)

	if subqueryVisitor.NestedNumber > rule.GetParam(SQLRuleMaxNestedSubqueryParamMaxSubQuery).Value.(int) {
		ctx.AddResults(&SQLAuditRuleResult{
			Rule: rule,
			Pos:  ctx.node.OriginTextPosition(),
			Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleMaxNestedSubqueryMessage, map[string]interface{}{
				"Layer": subqueryVisitor.NestedNumber,
			}),
		})
	}
}

func sqlMaxSubqueryHandler(ctx *RuleHandlerCtx) {
	rule := ctx.GetCurrentRule()
	subqueryVisitor := &helper.SubqueryVisitor{}
	ctx.node.Accept(subqueryVisitor)

	if len(subqueryVisitor.Subqueries) > rule.GetParam(SQLRuleMaxSubqueryParamMaxSubQuery).Value.(int) {
		ctx.AddResults(&SQLAuditRuleResult{
			Rule: rule,
			Pos:  ctx.node.OriginTextPosition(),
			Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleMaxSubqueryMessage, map[string]interface{}{
				"SubqueryCount": len(subqueryVisitor.Subqueries),
			}),
		})
	}
}

func sqlSubqueryNotInNullHandler(ctx *RuleHandlerCtx) {
	subqueryVisitor := &helper.WhereVisitor{}
	ctx.node.Accept(subqueryVisitor)

	for _, where := range subqueryVisitor.Wheres {
		inExpr, ok := where.(*ast.PatternInExpr)
		if !ok || !inExpr.Not || inExpr.Sel == nil {
			continue
		}
		selectStmt := helper.ToSelectSubquery(inExpr.Sel)
		if selectStmt == nil {
			continue
		}

		if len(selectStmt.Fields.Fields) != 1 || selectStmt.From == nil ||
			selectStmt.From.TableRefs.Left == nil || selectStmt.From.TableRefs.Right != nil {
			continue
		}

		_, fromTable := helper.ResultSetNodeToTableName(selectStmt.From.TableRefs.Left)
		if fromTable == nil {
			continue
		}

		schemaName := ctx.GetSchemaName(fromTable)
		if schemaName == "" {
			continue
		}

		tableMeta, err := GetSchemaTableMeta(ctx.dbCtx, selectStmt.From.TableRefs.Left.(*ast.TableSource))
		if err != nil {
			continue
		}

		colField, ok := selectStmt.Fields.Fields[0].Expr.(*ast.ColumnNameExpr)
		if !ok || (colField.Name.Name.O == "*" && len(selectStmt.Fields.Fields) != 1) {
			continue
		}

		for _, col := range tableMeta.Columns {
			if colField.Name.Name.O == "*" || col.Name == colField.Name.Name.O {
				if col.IsNullable {
					ctx.AddResults(&SQLAuditRuleResult{
						Rule: ctx.GetCurrentRule(),
						Pos:  colField.OriginTextPosition(),
						Msg: locale.Localize(ctx.GetLanguage(), locale.SQLRuleSubqueryNotInNullMessage, map[string]interface{}{
							"Column": colField.Name.Name.O,
						}),
					})
				}
			}
		}
	}
}
