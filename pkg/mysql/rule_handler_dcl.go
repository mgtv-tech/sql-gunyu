package mysql

import (
	"github.com/ikenchina/sql-GunYu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

func dclSelectWildcardHandler(ctx *RuleHandlerCtx) {
	switch selStmt := ctx.node.(type) {
	case *ast.SelectStmt:
		if selStmt.Fields == nil || selStmt.Fields.Fields == nil {
			return
		}

		for _, field := range selStmt.Fields.Fields {
			if field.WildCard != nil {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: ctx.GetCurrentRule(),
					Pos:  field.Offset,
					Msg:  locale.Localize(ctx.GetLanguage(), locale.SQLRuleSelectWildcardMessage, nil),
				})
			}
		}
	}
}
