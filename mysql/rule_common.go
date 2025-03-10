package mysql

import (
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

type RuleHandler func(ctx *RuleHandlerCtx)

type AuditRuleItem struct {
	ID         string
	SQLType    RuleSQLType
	Desc       *i18n.Message
	Annotation *i18n.Message
	Message    *i18n.Message
	Category   *i18n.Message
	Level      AuditRuleLevel
	Handler    RuleHandler
	Params     map[string]*AuditRuleParam // param name -> AuditRuleParam
	RequiredDb bool
	Disabled   bool
}

func (r *AuditRuleItem) GetParam(name string) *AuditRuleParam {
	return r.Params[name]
}

func (r *AuditRuleItem) SetParam(name string, value interface{}) {
	var rt SQLRuleParamType = SQLRuleParamTypeBool
	switch value.(type) {
	case int:
		rt = SQLRuleParamTypeInt
	case string:
		rt = SQLRuleParamTypeString
	case bool:
		rt = SQLRuleParamTypeBool
	}

	r.Params[name] = &AuditRuleParam{
		Ptype: rt,
		Value: value,
	}
}

func (r *AuditRuleItem) RunHandler(ctx *RuleHandlerCtx) {
	rule := ctx.getAuditRuleById(r.ID)
	if rule != nil && rule.Handler != nil {
		rule.Handler(ctx)
	}
}

type RuleSQLType int

const (
	SQLRuleTypeSQL      = iota
	SQLRuleTypeDDL      = iota
	SQLRuleTypeDML      = iota
	SQLRuleTypeDQL      = iota
	SQLRuleTypeDCL      = iota
	SQLRuleTypeWhere    = iota
	SQLRuleTypeSubquery = iota
	SQLRuleTypeJoin     = iota
	SQLRuleTypeSelect   = iota
	SQLRuleTypeGroupby  = iota
	SQLRuleTypeOrderby  = iota
)

type SQLRuleParamType int

const (
	SQLRuleParamTypeInt    = iota
	SQLRuleParamTypeString = iota
	SQLRuleParamTypeBool   = iota
)

type AuditRuleParam struct {
	Ptype SQLRuleParamType
	Desc  *i18n.Message
	Value interface{}
}
