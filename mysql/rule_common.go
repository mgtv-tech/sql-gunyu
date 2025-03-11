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

func cloneI18nMessage(msg *i18n.Message) *i18n.Message {
	if msg == nil {
		return nil
	}
	return &i18n.Message{
		ID:          msg.ID,
		Hash:        msg.Hash,
		Description: msg.Description,
		LeftDelim:   msg.LeftDelim,
		RightDelim:  msg.RightDelim,
		Zero:        msg.Zero,
		One:         msg.One,
		Two:         msg.Two,
		Few:         msg.Few,
		Many:        msg.Many,
		Other:       msg.Other,
	}
}

func (r *AuditRuleItem) Clone() *AuditRuleItem {
	item := &AuditRuleItem{
		ID:         r.ID,
		SQLType:    r.SQLType,
		Desc:       cloneI18nMessage(r.Desc),
		Annotation: cloneI18nMessage(r.Annotation),
		Message:    cloneI18nMessage(r.Message),
		Category:   cloneI18nMessage(r.Category),
		Level:      r.Level,
		Handler:    r.Handler,
		RequiredDb: r.RequiredDb,
		Disabled:   r.Disabled,
	}
	for k, v := range r.Params {
		item.Params[k] = &AuditRuleParam{
			Ptype: v.Ptype,
			Desc:  cloneI18nMessage(v.Desc),
			Value: v.Value,
		}
	}
	return item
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
		ctx.setRule(rule)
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
