package mysql

import (
	"github.com/ikenchina/sql-GunYu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func ddlCreateTempTableHandler(ctx *RuleHandlerCtx) {
	rule := ctx.GetCurrentRule()

	createTableStmt, ok := ctx.node.(*ast.CreateTableStmt)
	if !ok {
		return
	}

	if createTableStmt.TemporaryKeyword != ast.TemporaryNone {
		ctx.AddResults(&SQLAuditRuleResult{
			Rule: rule,
			Pos:  createTableStmt.OriginTextPosition(),
			Msg:  locale.Localize(ctx.GetLanguage(), rule.Message, nil),
		})
	}
}
