package mysql

import (
	"strings"

	"github.com/ikenchina/sql-GunYu/pkg/mysql/helper"
	"github.com/ikenchina/sql-GunYu/pkg/mysql/locale"
	"github.com/pingcap/tidb/pkg/parser/ast"
	mysql_type "github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/test_driver"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver"
)

func sqlLengthHandler(ctx *RuleHandlerCtx) {
	rule := ctx.GetCurrentRule()
	sqlLength := rule.Params[SQLRuleLengthParamMaxLength].Value.(int)

	if len(ctx.node.Text()) > sqlLength {
		ctx.AddResults(&SQLAuditRuleResult{
			Rule: rule,
			Pos:  ctx.node.OriginTextPosition(),
			Msg: locale.Localize(ctx.GetLanguage(), rule.Message,
				map[string]interface{}{"Length": len(ctx.node.Text()),
					"MaxLength": sqlLength}),
		})
	}
}

func sqlWhereInHandler(ctx *RuleHandlerCtx) {
	tooManyItemRule := ctx.getAuditRuleByID(SQLRuleWhereInTooManyItemID)
	subQueryNoWhereRule := ctx.getAuditRuleByID(SQLRuleWhereInSubqueryNoWhereID)

	if tooManyItemRule == nil && subQueryNoWhereRule == nil {
		return
	}

	var patterInMaxCount int
	if tooManyItemRule != nil {
		patterInMaxCount = tooManyItemRule.Params[SQLRuleWhereInTooManyItemParamMaxItem].Value.(int)
	}

	visitor := &helper.WhereInVisitor{}
	ctx.node.Accept(visitor)

	for _, patternIn := range visitor.PatternIn {
		if tooManyItemRule != nil && len(patternIn.List) > patterInMaxCount {
			ctx.AddResults(&SQLAuditRuleResult{
				Rule: tooManyItemRule,
				Pos:  patternIn.OriginTextPosition(),
				Msg: locale.Localize(ctx.GetLanguage(), tooManyItemRule.Message,
					map[string]interface{}{
						"ColumnCount":    len(patternIn.List),
						"MaxColumnCount": patterInMaxCount}),
			})
		}

		if subQueryNoWhereRule == nil {
			continue
		}

		if patternIn.Sel != nil {
			subQ, ok := patternIn.Sel.(*ast.SubqueryExpr)
			if !ok {
				return
			}
			inSel, ok := subQ.Query.(*ast.SelectStmt)
			if !ok || inSel == nil {
				return
			}
			if inSel.Where == nil {
				rule := ctx.getAuditRuleByID(SQLRuleWhereInSubqueryNoWhereID)
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: rule,
					Pos:  patternIn.Sel.OriginTextPosition(),
					Msg:  locale.Localize(ctx.GetLanguage(), rule.Message, nil),
				})
			}
		}
	}
}

func sqlLimitHandler(ctx *RuleHandlerCtx) {
	maxLimitRule := ctx.getAuditRuleByID(SQLLimitExceedMaxLimitID)
	if maxLimitRule == nil {
		return
	}

	visitor := &helper.LimitVisitor{}
	ctx.node.Accept(visitor)

	limitMaxValue := maxLimitRule.Params[SQLLimitExceedMaxLimitParamMaxLimit].Value.(int)

	for _, limit := range visitor.Limit {
		val, ok := limit.Count.(ast.ValueExpr)
		if !ok {
			continue
		}

		limitCount, ok := helper.ValueExprToUint64(val)
		if !ok {
			continue
		}
		if limitCount > uint64(limitMaxValue) {
			ctx.AddResults(&SQLAuditRuleResult{
				Rule:  maxLimitRule,
				Pos:   limit.OriginTextPosition(),
				Level: maxLimitRule.Level,
				Msg: locale.Localize(ctx.GetLanguage(), maxLimitRule.Message, map[string]interface{}{
					"LimitValue": limitCount, "MaxLimitValue": limitMaxValue}),
			})
		}
	}
}

func sqlLimitOffsetHandler(ctx *RuleHandlerCtx) {
	visitor := &helper.LimitVisitor{}
	ctx.node.Accept(visitor)

	maxOffsetRule := ctx.getAuditRuleByID(SQLLimitOffsetExceedMaxOffsetID)
	noUseOffsetRule := ctx.getAuditRuleByID(SQLLimitNoUseOffsetID)

	if maxOffsetRule == nil && noUseOffsetRule == nil {
		return
	}

	var warnMaxValue, errorMaxValue int
	if maxOffsetRule != nil {
		warnMaxValue = maxOffsetRule.Params[SQLLimitOffsetExceedMaxOffsetParamMaxOffsetWarn].Value.(int)
		errorMaxValue = maxOffsetRule.Params[SQLLimitOffsetExceedMaxOffsetParamMaxOffsetError].Value.(int)
	}

	for _, limit := range visitor.Limit {
		offset, ok := limit.Offset.(ast.ValueExpr)
		if !ok {
			continue
		}
		offsetValue, ok := helper.ValueExprToUint64(offset)
		if !ok {
			continue
		}

		if noUseOffsetRule != nil {
			ctx.AddResults(&SQLAuditRuleResult{
				Rule:  noUseOffsetRule,
				Level: noUseOffsetRule.Level,
				Pos:   limit.OriginTextPosition(),
				Msg:   locale.Localize(ctx.GetLanguage(), noUseOffsetRule.Message, nil),
			})
		}

		if maxOffsetRule != nil {
			if offsetValue > uint64(errorMaxValue) {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule:  maxOffsetRule,
					Pos:   limit.OriginTextPosition(),
					Level: AuditRuleLevelError,
					Msg: locale.Localize(ctx.GetLanguage(), maxOffsetRule.Message, map[string]interface{}{
						"OffsetValue":    offsetValue,
						"MaxOffsetValue": errorMaxValue,
					}),
				})
			} else if offsetValue > uint64(warnMaxValue) {
				ctx.AddResults(&SQLAuditRuleResult{
					Rule:  maxOffsetRule,
					Pos:   limit.OriginTextPosition(),
					Level: AuditRuleLevelWarn,
					Msg: locale.Localize(ctx.GetLanguage(), maxOffsetRule.Message, map[string]interface{}{
						"OffsetValue":    offsetValue,
						"MaxOffsetValue": warnMaxValue,
					}),
				})
			}
		}
	}
}

func sqlForbidFuncHandler(ctx *RuleHandlerCtx) {
	rule := ctx.GetCurrentRule()
	visitor := &helper.FunctionVisitor{
		CheckFunction: func(node *ast.FuncCallExpr) (stop bool) {
			funcName := node.FnName.L
			fFunc := rule.GetParam(funcName)
			if fFunc != nil {
				msg := rule.Message
				if fFunc.Desc != nil {
					msg = fFunc.Desc
				}
				ctx.AddResults(&SQLAuditRuleResult{
					Rule: rule,
					Pos:  node.OriginTextPosition(),
					Msg:  locale.Localize(ctx.GetLanguage(), msg, map[string]interface{}{"Function": funcName}),
				})
			}
			return false
		},
	}
	ctx.node.Accept(visitor)

}

func sqlValueExprHandler(ctx *RuleHandlerCtx) {
	stringSpaceRule := ctx.getAuditRuleByID(SQLRuleValueExprStringSpaceID)
	if stringSpaceRule == nil {
		return
	}

	visitor := &helper.ValueExprVisitor{
		CheckFunc: func(node *test_driver.ValueExpr) (stop bool) {
			tp := node.GetType().GetType()
			if tp == mysql_type.TypeString || tp == mysql_type.TypeVarString {
				data := node.GetValue().(string)
				if strings.HasPrefix(data, " ") || strings.HasSuffix(data, " ") {
					params := map[string]interface{}{"Value": data}
					ctx.AddResults(&SQLAuditRuleResult{
						Rule:   stringSpaceRule,
						Pos:    node.OriginTextPosition(),
						Msg:    locale.Localize(ctx.GetLanguage(), stringSpaceRule.Message, params),
						Params: params,
					})
				}
			}
			return false
		},
	}
	ctx.node.Accept(visitor)
}
