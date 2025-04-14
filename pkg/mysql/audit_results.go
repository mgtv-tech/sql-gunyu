package mysql

type AuditRuleLevel int

const (
	AuditRuleLevelNormal = 0
	AuditRuleLevelNotice = 1
	AuditRuleLevelWarn   = 2
	AuditRuleLevelError  = 3
	AuditRuleLevelPanic  = 4
)

func (r *AuditRuleLevel) String() string {
	switch *r {
	case AuditRuleLevelNormal:
		return "normal"
	case AuditRuleLevelNotice:
		return "notice"
	case AuditRuleLevelWarn:
		return "warn"
	case AuditRuleLevelError:
		return "error"
	case AuditRuleLevelPanic:
		return "panic"
	}
	return "unknown"
}

type SQLAuditRuleResult struct {
	Rule   *AuditRuleItem         `json:"-"`
	Pos    int                    `json:"pos"`
	Msg    string                 `json:"msg"`
	Level  AuditRuleLevel         `json:"level"`
	Params map[string]interface{} `json:"-"`
}

func (r *SQLAuditRuleResult) GetLevel() AuditRuleLevel {
	return r.Level
}
