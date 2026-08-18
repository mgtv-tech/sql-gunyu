// Package rules implements dialect-neutral SQL static rules over extracted facts.
package rules

import (
	"context"
	"fmt"
	"strings"

	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	coreresource "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/resource"
	coreresult "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/result"
	corerule "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/rule"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	"github.com/nicksnyder/go-i18n/v2/i18n"
)

// Requires identifies which SQL-domain inputs a rule needs.
type Requires uint8

const (
	// RequiresFacts marks a rule that only needs StatementFacts.
	RequiresFacts Requires = 1 << iota
)

// Rule is the SQL-domain static rule contract.
type Rule interface {
	Name() string
	Requires() Requires
	Analyze(ctx *AnalyzeContext) *RuleResult
}

// RuleResult contains issues emitted by one SQL-domain rule.
type RuleResult = corerule.RuleResult

// RuleConfig mirrors the MySQL optimizer's per-issue override model for SQL
// facts rules.
type RuleConfig struct {
	// SeverityOverrides overrides default severities by rule name or alias.
	// Supported keys include rule names like "select_star", grouped names like
	// "sql_style.select_star", and MySQL issue names like "SELECT_STAR".
	SeverityOverrides map[string]coreresult.Severity

	// PriorityOverrides is reserved for facts rules that emit suggestions later.
	PriorityOverrides map[string]int
}

// Config controls dialect-neutral SQL facts rules.
type Config struct {
	MaxSQLLength              int
	MaxWhereInItems           int
	MaxLimitCount             int64
	LargeOffsetWarnThreshold  int64
	LargeOffsetErrorThreshold int64
	MaxGroupByItemsNotice     int
	MaxGroupByItemsWarning    int
	MaxOrderByItemsNotice     int
	MaxOrderByItemsWarning    int
	MaxJoinTables             int
	MaxNestedSubqueryDepth    int
	MaxSubqueryCount          int
	ForbiddenFunctions        []string
	DisabledRules             map[string]bool
	RuleConfig                *RuleConfig
}

// AnalyzeContext carries inputs shared by SQL facts rules.
type AnalyzeContext struct {
	Context  context.Context
	Engine   string
	Input    string
	Language string
	Catalog  *sqli18n.Catalog
	Facts    *sqlfacts.StatementFacts
	Config   *Config
}

// DefaultConfig returns the default SQL static-rule thresholds.
func DefaultConfig() *Config {
	return &Config{
		MaxSQLLength:              2048,
		MaxWhereInItems:           20,
		MaxLimitCount:             10000,
		LargeOffsetWarnThreshold:  50000,
		LargeOffsetErrorThreshold: 500000,
		MaxGroupByItemsNotice:     3,
		MaxGroupByItemsWarning:    5,
		MaxOrderByItemsNotice:     3,
		MaxOrderByItemsWarning:    5,
		MaxJoinTables:             3,
		MaxNestedSubqueryDepth:    3,
		MaxSubqueryCount:          10,
	}
}

// DefaultRules returns the Phase 5 facts-based static rules.
func DefaultRules() []Rule {
	return []Rule{
		selectStarRule{},
		limitNoOrderByRule{},
		sqlLengthRule{},
		whereInTooManyRule{},
		whereInNoWhereRule{},
		whereNoWhereRule{},
		whereLikeFuzzyMatchRule{},
		whereLikeNoWildcardRule{},
		whereCompareNullRule{},
		whereOrDiffTableRule{},
		whereOpOnColumnRule{},
		whereIndexInvalidNotRule{},
		limitExceedRule{},
		limitNoUseOffsetRule{},
		limitOffsetExceedRule{},
		forbidFuncRule{},
		valueStringSpaceRule{},
		insertRequireColumnsRule{},
		lockUpdateRule{},
		updateDeleteNoWhereRule{},
		joinMaxTableRule{},
		joinNoConditionRule{},
		joinWhereColNoAliasRule{},
		joinFieldNoAliasRule{},
		joinFieldWildcardRule{},
		joinOnOpColRule{},
		groupByTooManyItemRule{},
		groupByOpOnItemRule{},
		groupByDiffTableRule{},
		groupByConstOrOrdinalRule{},
		groupByNoOrderByRule{},
		orderByTooManyItemRule{},
		orderByOpOnItemRule{},
		orderByConstItemRule{},
		orderByNotColumnRule{},
		subqueryToJoinRule{},
		scalarSubqueryRule{},
		maxNestedSubqueryRule{},
		maxSubqueryCountRule{},
	}
}

// AnalyzeFacts runs SQL-domain facts rules and returns all emitted issues.
func AnalyzeFacts(ctx *AnalyzeContext, rules ...Rule) []*coreresult.Issue {
	if ctx == nil {
		return nil
	}
	if len(rules) == 0 {
		rules = DefaultRules()
	}

	local := *ctx
	local.Config = normalizeConfig(ctx.Config)

	var issues []*coreresult.Issue
	for _, rule := range rules {
		if rule == nil || !local.ruleEnabled(rule.Name()) {
			continue
		}
		if local.Context != nil && local.Context.Err() != nil {
			return issues
		}
		result := rule.Analyze(&local)
		if result == nil {
			continue
		}
		issues = append(issues, result.Issues...)
	}
	return issues
}

func normalizeConfig(config *Config) *Config {
	if config == nil {
		return DefaultConfig()
	}
	normalized := *config
	if normalized.MaxGroupByItemsNotice == 0 {
		normalized.MaxGroupByItemsNotice = 3
	}
	if normalized.MaxGroupByItemsWarning == 0 {
		normalized.MaxGroupByItemsWarning = 5
	}
	if normalized.MaxOrderByItemsNotice == 0 {
		normalized.MaxOrderByItemsNotice = 3
	}
	if normalized.MaxOrderByItemsWarning == 0 {
		normalized.MaxOrderByItemsWarning = 5
	}
	if normalized.MaxJoinTables == 0 {
		normalized.MaxJoinTables = 3
	}
	if normalized.MaxNestedSubqueryDepth == 0 {
		normalized.MaxNestedSubqueryDepth = 3
	}
	if normalized.MaxSubqueryCount == 0 {
		normalized.MaxSubqueryCount = 10
	}
	return &normalized
}

func (ctx *AnalyzeContext) ruleEnabled(name string) bool {
	if ctx == nil || ctx.Config == nil || len(ctx.Config.DisabledRules) == 0 {
		return true
	}
	for _, key := range ruleKeys(name) {
		if ctx.Config.DisabledRules[key] {
			return false
		}
	}
	return true
}

func (ctx *AnalyzeContext) engine() string {
	if ctx == nil || ctx.Engine == "" {
		return "sql"
	}
	return ctx.Engine
}

func (ctx *AnalyzeContext) severity(ruleName string, defaultSeverity coreresult.Severity) coreresult.Severity {
	if ctx == nil || ctx.Config == nil || ctx.Config.RuleConfig == nil {
		return defaultSeverity
	}
	overrides := ctx.Config.RuleConfig.SeverityOverrides
	if len(overrides) == 0 {
		return defaultSeverity
	}
	for _, key := range ruleKeys(ruleName) {
		if severity, ok := overrides[key]; ok {
			return severity
		}
	}
	return defaultSeverity
}

func (ctx *AnalyzeContext) localize(msg *i18n.Message, args map[string]any) string {
	if ctx == nil {
		return msg.Other
	}
	return sqli18n.LocalizeWithCatalog(ctx.Catalog, ctx.Language, msg, args)
}

type selectStarRule struct{}

func (selectStarRule) Name() string       { return "select_star" }
func (selectStarRule) Requires() Requires { return RequiresFacts }
func (r selectStarRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, star := range ctx.Facts.SelectStars {
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
			Resource: tableResourceForStar(ctx, star, ctx.Facts),
			Message:  ctx.localize(sqlRuleSelectStarMessage, nil),
		})
	}
	return result
}

type limitNoOrderByRule struct{}

func (limitNoOrderByRule) Name() string       { return "limit_no_order_by" }
func (limitNoOrderByRule) Requires() Requires { return RequiresFacts }
func (r limitNoOrderByRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Kind != sqlfacts.StmtSelect {
		return result
	}
	if ctx.Facts.Limit == nil || !ctx.Facts.Limit.HasLimit || len(ctx.Facts.OrderBy) > 0 {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryMaintainability,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(sqlRuleLimitNoOrderByMessage, nil),
		Evidence: map[string]any{
			"limit": ctx.Facts.Limit.Limit,
		},
	})
	return result
}

type sqlLengthRule struct{}

func (sqlLengthRule) Name() string       { return "sql_length" }
func (sqlLengthRule) Requires() Requires { return RequiresFacts }
func (r sqlLengthRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Config == nil || ctx.Config.MaxSQLLength <= 0 {
		return result
	}
	sqlLen := len(ctx.Input)
	if sqlLen <= ctx.Config.MaxSQLLength {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryMaintainability,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleLengthMessage, map[string]any{
			"Length":    sqlLen,
			"MaxLength": ctx.Config.MaxSQLLength,
		}),
		Evidence: map[string]any{
			"length":     sqlLen,
			"max_length": ctx.Config.MaxSQLLength,
		},
	})
	return result
}

type whereInTooManyRule struct{}

func (whereInTooManyRule) Name() string       { return "where_in_too_many" }
func (whereInTooManyRule) Requires() Requires { return RequiresFacts }
func (r whereInTooManyRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil || ctx.Config.MaxWhereInItems <= 0 {
		return result
	}
	for i, predicate := range ctx.Facts.InPredicates {
		if predicate.ValueCount <= ctx.Config.MaxWhereInItems {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
			Resource: tableResourceForColumn(ctx, predicate.Column, ctx.Facts),
			Message: ctx.localize(sqlRuleWhereInTooManyMessage, map[string]any{
				"ValueCount":    predicate.ValueCount,
				"MaxValueCount": ctx.Config.MaxWhereInItems,
			}),
			Evidence: map[string]any{
				"column":          columnName(predicate.Column),
				"value_count":     predicate.ValueCount,
				"max_value_count": ctx.Config.MaxWhereInItems,
				"negated":         predicate.Negated,
			},
		})
	}
	return result
}

type whereInNoWhereRule struct{}

func (whereInNoWhereRule) Name() string       { return "where_in_no_where" }
func (whereInNoWhereRule) Requires() Requires { return RequiresFacts }
func (r whereInNoWhereRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, predicate := range ctx.Facts.InPredicates {
		if !predicate.Subquery || predicate.SubqueryHasWhere {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
			Resource: tableResourceForColumn(ctx, predicate.Column, ctx.Facts),
			Message:  ctx.localize(sqlRuleWhereInNoWhereMessage, nil),
			Evidence: map[string]any{
				"column":  columnName(predicate.Column),
				"negated": predicate.Negated,
			},
		})
	}
	return result
}

type whereNoWhereRule struct{}

func (whereNoWhereRule) Name() string       { return "where_no_where" }
func (whereNoWhereRule) Requires() Requires { return RequiresFacts }
func (r whereNoWhereRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Kind != sqlfacts.StmtSelect || len(ctx.Facts.Tables) == 0 {
		return result
	}
	hasWhere := ctx.Facts.HasWhere
	if ctx.Facts.TopLevelWhereKnown {
		hasWhere = ctx.Facts.TopLevelHasWhere
	}
	if hasWhere {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(sqlRuleWhereNoWhereMessage, nil),
		Detail:   ctx.localize(sqlRuleWhereNoWhereDetail, nil),
		Evidence: map[string]any{
			"statement_kind": string(ctx.Facts.Kind),
		},
	})
	return result
}

type whereLikeFuzzyMatchRule struct{}

func (whereLikeFuzzyMatchRule) Name() string       { return "where_like_fuzzy_match" }
func (whereLikeFuzzyMatchRule) Requires() Requires { return RequiresFacts }
func (r whereLikeFuzzyMatchRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, predicate := range ctx.Facts.LikePredicates {
		if predicate.Negated || !predicate.LeadingWildcard {
			continue
		}
		result.Issues = append(result.Issues, whereColumnIssue(ctx, r.Name(), i, predicate.Column, coreresult.SeverityWarning, sqlRuleWhereLikeFuzzyMatchMessage, sqlRuleWhereLikeFuzzyMatchDetail, map[string]any{
			"column":           columnName(predicate.Column),
			"pattern":          predicate.Pattern,
			"case_insensitive": predicate.CaseInsensitive,
		}))
	}
	return result
}

type whereLikeNoWildcardRule struct{}

func (whereLikeNoWildcardRule) Name() string       { return "where_like_no_wildcard" }
func (whereLikeNoWildcardRule) Requires() Requires { return RequiresFacts }
func (r whereLikeNoWildcardRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, predicate := range ctx.Facts.LikePredicates {
		if predicate.Negated || predicate.HasWildcard {
			continue
		}
		result.Issues = append(result.Issues, whereColumnIssue(ctx, r.Name(), i, predicate.Column, coreresult.SeverityNotice, sqlRuleWhereLikeNoWildcardMessage, sqlRuleWhereLikeNoWildcardDetail, map[string]any{
			"column":           columnName(predicate.Column),
			"pattern":          predicate.Pattern,
			"case_insensitive": predicate.CaseInsensitive,
		}))
	}
	return result
}

type whereCompareNullRule struct{}

func (whereCompareNullRule) Name() string       { return "where_compare_null" }
func (whereCompareNullRule) Requires() Requires { return RequiresFacts }
func (r whereCompareNullRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, comparison := range ctx.Facts.NullComparisons {
		result.Issues = append(result.Issues, whereColumnIssue(ctx, r.Name(), i, comparison.Column, coreresult.SeverityWarning, sqlRuleWhereCompareNullMessage, sqlRuleWhereCompareNullDetail, map[string]any{
			"column":   columnName(comparison.Column),
			"operator": comparison.Operator,
		}))
	}
	return result
}

type whereOrDiffTableRule struct{}

func (whereOrDiffTableRule) Name() string       { return "where_or_diff_table" }
func (whereOrDiffTableRule) Requires() Requires { return RequiresFacts }
func (r whereOrDiffTableRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, predicate := range ctx.Facts.OrPredicates {
		if !tableSetsDiffer(predicate.LeftTables, predicate.RightTables) {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
			Resource: firstTableResource(ctx, ctx.Facts),
			Message:  ctx.localize(sqlRuleWhereOrDiffTableMessage, nil),
			Detail:   ctx.localize(sqlRuleWhereOrDiffTableDetail, nil),
			Evidence: map[string]any{
				"left_tables":  predicate.LeftTables,
				"right_tables": predicate.RightTables,
			},
		})
	}
	return result
}

type whereOpOnColumnRule struct{}

func (whereOpOnColumnRule) Name() string       { return "where_op_on_column" }
func (whereOpOnColumnRule) Requires() Requires { return RequiresFacts }
func (r whereOpOnColumnRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, op := range ctx.Facts.ColumnOps {
		result.Issues = append(result.Issues, whereColumnIssue(ctx, r.Name(), i, op.Column, coreresult.SeverityWarning, sqlRuleWhereOpOnColumnMessage, sqlRuleWhereOpOnColumnDetail, map[string]any{
			"column":    columnName(op.Column),
			"kind":      string(op.Kind),
			"operation": op.Operation,
		}))
	}
	return result
}

type whereIndexInvalidNotRule struct{}

func (whereIndexInvalidNotRule) Name() string       { return "where_index_invalid_not" }
func (whereIndexInvalidNotRule) Requires() Requires { return RequiresFacts }
func (r whereIndexInvalidNotRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, predicate := range ctx.Facts.NegativePredicates {
		result.Issues = append(result.Issues, whereColumnIssue(ctx, r.Name(), i, predicate.Column, coreresult.SeverityNotice, sqlRuleWhereIndexInvalidNotMessage, sqlRuleWhereIndexInvalidNotDetail, map[string]any{
			"column":   columnName(predicate.Column),
			"operator": predicate.Operator,
		}))
	}
	return result
}

type limitExceedRule struct{}

func (limitExceedRule) Name() string       { return "limit_exceed" }
func (limitExceedRule) Requires() Requires { return RequiresFacts }
func (r limitExceedRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Limit == nil || ctx.Config == nil || ctx.Config.MaxLimitCount <= 0 {
		return result
	}
	if !ctx.Facts.Limit.HasLimit || ctx.Facts.Limit.Limit <= ctx.Config.MaxLimitCount {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleLimitExceedMessage, map[string]any{
			"Limit":    ctx.Facts.Limit.Limit,
			"MaxLimit": ctx.Config.MaxLimitCount,
		}),
		Evidence: map[string]any{
			"limit":     ctx.Facts.Limit.Limit,
			"max_limit": ctx.Config.MaxLimitCount,
		},
	})
	return result
}

type limitNoUseOffsetRule struct{}

func (limitNoUseOffsetRule) Name() string       { return "limit_no_use_offset" }
func (limitNoUseOffsetRule) Requires() Requires { return RequiresFacts }
func (r limitNoUseOffsetRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Limit == nil {
		return result
	}
	if !ctx.Facts.Limit.HasOffset {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(sqlRuleLimitNoUseOffsetMessage, nil),
		Evidence: map[string]any{
			"offset": ctx.Facts.Limit.Offset,
		},
	})
	return result
}

type limitOffsetExceedRule struct{}

func (limitOffsetExceedRule) Name() string       { return "limit_offset_exceed" }
func (limitOffsetExceedRule) Requires() Requires { return RequiresFacts }
func (r limitOffsetExceedRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Limit == nil || ctx.Config == nil {
		return result
	}
	if !ctx.Facts.Limit.HasOffset {
		return result
	}

	offset := ctx.Facts.Limit.Offset
	threshold := int64(0)
	severity := coreresult.SeverityWarning
	if ctx.Config.LargeOffsetErrorThreshold > 0 && offset > ctx.Config.LargeOffsetErrorThreshold {
		threshold = ctx.Config.LargeOffsetErrorThreshold
		severity = coreresult.SeverityError
	} else if ctx.Config.LargeOffsetWarnThreshold > 0 && offset > ctx.Config.LargeOffsetWarnThreshold {
		threshold = ctx.Config.LargeOffsetWarnThreshold
	}
	if threshold == 0 {
		return result
	}

	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), severity),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleLimitOffsetExceedMessage, map[string]any{
			"Offset":    offset,
			"Threshold": threshold,
		}),
		Evidence: map[string]any{
			"offset":    offset,
			"threshold": threshold,
		},
	})
	return result
}

type forbidFuncRule struct{}

func (forbidFuncRule) Name() string       { return "forbid_func" }
func (forbidFuncRule) Requires() Requires { return RequiresFacts }
func (r forbidFuncRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil || len(ctx.Config.ForbiddenFunctions) == 0 {
		return result
	}
	forbidden := make(map[string]struct{}, len(ctx.Config.ForbiddenFunctions)*2)
	for _, fn := range ctx.Config.ForbiddenFunctions {
		fn = normalizeFunctionName(fn)
		if fn == "" {
			continue
		}
		forbidden[fn] = struct{}{}
		if dot := strings.LastIndex(fn, "."); dot >= 0 && dot+1 < len(fn) {
			forbidden[fn[dot+1:]] = struct{}{}
		}
	}
	if len(forbidden) == 0 {
		return result
	}

	for i, call := range ctx.Facts.FunctionCalls {
		name := normalizeFunctionName(call.QualifiedName())
		if _, ok := forbidden[name]; !ok {
			if _, ok := forbidden[normalizeFunctionName(call.Name)]; !ok {
				continue
			}
		}
		display := call.QualifiedName()
		if display == "" {
			display = call.Name
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategorySafety,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
			Resource: firstTableResource(ctx, ctx.Facts),
			Message: ctx.localize(sqlRuleForbiddenFuncMessage, map[string]any{
				"Function": display,
			}),
			Evidence: map[string]any{
				"function": display,
			},
		})
	}
	return result
}

type valueStringSpaceRule struct{}

func (valueStringSpaceRule) Name() string       { return "value_string_space" }
func (valueStringSpaceRule) Requires() Requires { return RequiresFacts }
func (r valueStringSpaceRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, literal := range ctx.Facts.StringLiterals {
		if literal.Value == "" || (!strings.HasPrefix(literal.Value, " ") && !strings.HasSuffix(literal.Value, " ")) {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryMaintainability,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
			Resource: firstTableResource(ctx, ctx.Facts),
			Message: ctx.localize(sqlRuleValueStringSpaceMessage, map[string]any{
				"Value": literal.Value,
			}),
			Evidence: map[string]any{
				"value": literal.Value,
			},
		})
	}
	return result
}

type updateDeleteNoWhereRule struct{}

type insertRequireColumnsRule struct{}

func (insertRequireColumnsRule) Name() string       { return "insert_require_columns" }
func (insertRequireColumnsRule) Requires() Requires { return RequiresFacts }
func (r insertRequireColumnsRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Kind != sqlfacts.StmtInsert || ctx.Facts.Insert == nil {
		return result
	}
	if ctx.Facts.Insert.HasTargetColumns || ctx.Facts.Insert.DefaultValues {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategorySafety,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: tableResource(ctx, ctx.Facts.Insert.Table),
		Message:  ctx.localize(sqlRuleInsertRequireColumnsMessage, nil),
		Detail:   ctx.localize(sqlRuleInsertRequireColumnsDetail, nil),
		Evidence: map[string]any{
			"statement_kind": string(ctx.Facts.Kind),
			"table":          ctx.Facts.Insert.Table.Name,
		},
	})
	return result
}

type lockUpdateRule struct{}

func (lockUpdateRule) Name() string       { return "lock_update" }
func (lockUpdateRule) Requires() Requires { return RequiresFacts }
func (r lockUpdateRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, lock := range ctx.Facts.Locks {
		if lock.Strength == sqlfacts.LockUnknown {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategorySafety,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
			Resource: lockResource(ctx, lock, ctx.Facts),
			Message:  ctx.localize(sqlRuleLockUpdateMessage, nil),
			Detail:   ctx.localize(sqlRuleLockUpdateDetail, nil),
			Evidence: map[string]any{
				"lock_strength": string(lock.Strength),
				"tables":        lock.Tables,
			},
		})
	}
	return result
}

func (updateDeleteNoWhereRule) Name() string       { return "update_delete_no_where" }
func (updateDeleteNoWhereRule) Requires() Requires { return RequiresFacts }
func (r updateDeleteNoWhereRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	if ctx.Facts.Kind != sqlfacts.StmtUpdate && ctx.Facts.Kind != sqlfacts.StmtDelete {
		return result
	}
	if ctx.Facts.HasWhere {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategorySafety,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(sqlRuleUpdateDeleteNoWhereMessage, nil),
		Evidence: map[string]any{
			"statement_kind": string(ctx.Facts.Kind),
		},
	})
	return result
}

type joinNoConditionRule struct{}

type joinMaxTableRule struct{}

func (joinMaxTableRule) Name() string       { return "join_max_table" }
func (joinMaxTableRule) Requires() Requires { return RequiresFacts }
func (r joinMaxTableRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil || len(ctx.Facts.Joins) == 0 {
		return result
	}
	if ctx.Config.MaxJoinTables <= 0 {
		return result
	}
	count := joinTableCount(ctx.Facts)
	if count <= ctx.Config.MaxJoinTables {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleJoinMaxTableMessage, map[string]any{
			"JoinTableCount":    count,
			"MaxJoinTableCount": ctx.Config.MaxJoinTables,
		}),
		Detail: ctx.localize(sqlRuleJoinMaxTableDetail, nil),
		Evidence: map[string]any{
			"join_table_count": count,
			"max_join_tables":  ctx.Config.MaxJoinTables,
		},
	})
	return result
}

func (joinNoConditionRule) Name() string       { return "join_no_condition" }
func (joinNoConditionRule) Requires() Requires { return RequiresFacts }
func (r joinNoConditionRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, join := range ctx.Facts.Joins {
		if join.HasCondition() {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
			Resource: joinResource(ctx, join),
			Message:  ctx.localize(sqlRuleJoinNoConditionMessage, nil),
			Evidence: map[string]any{
				"join_type":   string(join.Type),
				"left_table":  join.LeftTable,
				"right_table": join.RightTable,
			},
		})
	}
	return result
}

type joinWhereColNoAliasRule struct{}

func (joinWhereColNoAliasRule) Name() string       { return "join_where_col_no_alias" }
func (joinWhereColNoAliasRule) Requires() Requires { return RequiresFacts }
func (r joinWhereColNoAliasRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || !isMultiTableJoin(ctx.Facts) {
		return result
	}
	for i, col := range unqualifiedColumns(ctx.Facts.WhereCols) {
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryMaintainability,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
			Resource: firstTableResource(ctx, ctx.Facts),
			Message:  ctx.localize(sqlRuleJoinWhereColNoAliasMessage, nil),
			Detail:   ctx.localize(sqlRuleJoinWhereColNoAliasDetail, nil),
			Evidence: map[string]any{
				"clause": "WHERE",
				"column": col.Name,
			},
		})
	}
	return result
}

type joinFieldNoAliasRule struct{}

func (joinFieldNoAliasRule) Name() string       { return "join_field_no_alias" }
func (joinFieldNoAliasRule) Requires() Requires { return RequiresFacts }
func (r joinFieldNoAliasRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || !isMultiTableJoin(ctx.Facts) {
		return result
	}
	for i, col := range unqualifiedColumns(ctx.Facts.SelectCols) {
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryMaintainability,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
			Resource: firstTableResource(ctx, ctx.Facts),
			Message:  ctx.localize(sqlRuleJoinFieldNoAliasMessage, nil),
			Detail:   ctx.localize(sqlRuleJoinFieldNoAliasDetail, nil),
			Evidence: map[string]any{
				"clause": "SELECT_LIST",
				"column": col.Name,
			},
		})
	}
	return result
}

type joinFieldWildcardRule struct{}

func (joinFieldWildcardRule) Name() string       { return "join_field_wildcard" }
func (joinFieldWildcardRule) Requires() Requires { return RequiresFacts }
func (r joinFieldWildcardRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || !isMultiTableJoin(ctx.Facts) {
		return result
	}
	for i, star := range ctx.Facts.SelectStars {
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
			Resource: tableResourceForStar(ctx, star, ctx.Facts),
			Message:  ctx.localize(sqlRuleJoinFieldWildcardMessage, nil),
			Detail:   ctx.localize(sqlRuleJoinFieldWildcardDetail, nil),
			Evidence: map[string]any{
				"clause": "SELECT_LIST",
				"table":  star.Table,
			},
		})
	}
	return result
}

type joinOnOpColRule struct{}

func (joinOnOpColRule) Name() string       { return "join_on_op_col" }
func (joinOnOpColRule) Requires() Requires { return RequiresFacts }
func (r joinOnOpColRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, join := range ctx.Facts.Joins {
		if !join.HasOnOpCol {
			continue
		}
		result.Issues = append(result.Issues, &coreresult.Issue{
			ID:       issueID(ctx, r.Name(), i),
			Rule:     r.Name(),
			Source:   coreresult.IssueSourceStatic,
			Category: coreresult.IssueCategoryPerformance,
			Type:     r.Name(),
			Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
			Resource: joinResource(ctx, join),
			Message:  ctx.localize(sqlRuleJoinOnOpColMessage, nil),
			Detail:   ctx.localize(sqlRuleJoinOnOpColDetail, nil),
			Evidence: map[string]any{
				"join_type":   string(join.Type),
				"left_table":  join.LeftTable,
				"right_table": join.RightTable,
			},
		})
	}
	return result
}

type groupByTooManyItemRule struct{}

func (groupByTooManyItemRule) Name() string       { return "groupby_too_many_item" }
func (groupByTooManyItemRule) Requires() Requires { return RequiresFacts }
func (r groupByTooManyItemRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil {
		return result
	}
	if ctx.Config.MaxGroupByItemsNotice <= 0 {
		return result
	}
	count := len(sortGroupItems(ctx.Facts.GroupByItems, ctx.Facts.GroupBy))
	if count < ctx.Config.MaxGroupByItemsNotice {
		return result
	}
	threshold := ctx.Config.MaxGroupByItemsNotice
	severity := coreresult.SeverityNotice
	if ctx.Config.MaxGroupByItemsWarning > 0 && count >= ctx.Config.MaxGroupByItemsWarning {
		threshold = ctx.Config.MaxGroupByItemsWarning
		severity = coreresult.SeverityWarning
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), severity),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleGroupByTooManyItemMessage, map[string]any{
			"Count": count,
		}),
		Detail: ctx.localize(sqlRuleGroupByTooManyItemDetail, map[string]any{
			"Threshold": threshold,
		}),
		Evidence: map[string]any{
			"count":     count,
			"threshold": threshold,
		},
	})
	return result
}

type groupByOpOnItemRule struct{}

func (groupByOpOnItemRule) Name() string       { return "groupby_op_on_item" }
func (groupByOpOnItemRule) Requires() Requires { return RequiresFacts }
func (r groupByOpOnItemRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, item := range ctx.Facts.GroupByItems {
		if !isFunctionOrOperatorItem(item) {
			continue
		}
		result.Issues = append(result.Issues, expressionItemIssue(ctx, r.Name(), i, "GROUP BY", item,
			coreresult.SeverityWarning, sqlRuleGroupByOpOnItemMessage, sqlRuleGroupByOpOnItemDetail))
	}
	return result
}

type groupByDiffTableRule struct{}

func (groupByDiffTableRule) Name() string       { return "groupby_diff_table" }
func (groupByDiffTableRule) Requires() Requires { return RequiresFacts }
func (r groupByDiffTableRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	tables := distinctSortGroupTables(ctx.Facts.GroupByItems, ctx.Facts.GroupBy)
	if len(tables) <= 1 {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(sqlRuleGroupByDiffTableMessage, nil),
		Detail:   ctx.localize(sqlRuleGroupByDiffTableDetail, nil),
		Evidence: map[string]any{
			"tables": tables,
		},
	})
	return result
}

type groupByConstOrOrdinalRule struct{}

func (groupByConstOrOrdinalRule) Name() string       { return "groupby_const_or_ordinal" }
func (groupByConstOrOrdinalRule) Requires() Requires { return RequiresFacts }
func (r groupByConstOrOrdinalRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, item := range ctx.Facts.GroupByItems {
		if item.Kind != sqlfacts.ExprConstant && item.Kind != sqlfacts.ExprOrdinal {
			continue
		}
		result.Issues = append(result.Issues, expressionItemIssue(ctx, r.Name(), i, "GROUP BY", item,
			coreresult.SeverityWarning, sqlRuleGroupByConstOrOrdinalMessage, sqlRuleGroupByConstOrOrdinalDetail))
	}
	return result
}

type groupByNoOrderByRule struct{}

func (groupByNoOrderByRule) Name() string       { return "groupby_no_order_by" }
func (groupByNoOrderByRule) Requires() Requires { return RequiresFacts }
func (r groupByNoOrderByRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Facts.Kind != sqlfacts.StmtSelect {
		return result
	}
	if len(sortGroupItems(ctx.Facts.GroupByItems, ctx.Facts.GroupBy)) == 0 || len(sortGroupItems(ctx.Facts.OrderByItems, ctx.Facts.OrderBy)) > 0 {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryMaintainability,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityNotice),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(sqlRuleGroupByNoOrderByMessage, nil),
		Detail:   ctx.localize(sqlRuleGroupByNoOrderByDetail, nil),
		Evidence: map[string]any{
			"group_by_count": len(sortGroupItems(ctx.Facts.GroupByItems, ctx.Facts.GroupBy)),
		},
	})
	return result
}

type orderByTooManyItemRule struct{}

func (orderByTooManyItemRule) Name() string       { return "orderby_too_many_item" }
func (orderByTooManyItemRule) Requires() Requires { return RequiresFacts }
func (r orderByTooManyItemRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil {
		return result
	}
	if ctx.Config.MaxOrderByItemsNotice <= 0 {
		return result
	}
	count := len(sortGroupItems(ctx.Facts.OrderByItems, ctx.Facts.OrderBy))
	if count < ctx.Config.MaxOrderByItemsNotice {
		return result
	}
	threshold := ctx.Config.MaxOrderByItemsNotice
	severity := coreresult.SeverityNotice
	if ctx.Config.MaxOrderByItemsWarning > 0 && count >= ctx.Config.MaxOrderByItemsWarning {
		threshold = ctx.Config.MaxOrderByItemsWarning
		severity = coreresult.SeverityWarning
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), severity),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleOrderByTooManyItemMessage, map[string]any{
			"Count": count,
		}),
		Detail: ctx.localize(sqlRuleOrderByTooManyItemDetail, map[string]any{
			"Threshold": threshold,
		}),
		Evidence: map[string]any{
			"count":     count,
			"threshold": threshold,
		},
	})
	return result
}

type orderByOpOnItemRule struct{}

func (orderByOpOnItemRule) Name() string       { return "orderby_op_on_item" }
func (orderByOpOnItemRule) Requires() Requires { return RequiresFacts }
func (r orderByOpOnItemRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, item := range ctx.Facts.OrderByItems {
		if !isFunctionOrOperatorItem(item) {
			continue
		}
		result.Issues = append(result.Issues, expressionItemIssue(ctx, r.Name(), i, "ORDER BY", item,
			coreresult.SeverityWarning, sqlRuleOrderByOpOnItemMessage, sqlRuleOrderByOpOnItemDetail))
	}
	return result
}

type orderByConstItemRule struct{}

func (orderByConstItemRule) Name() string       { return "orderby_const_item" }
func (orderByConstItemRule) Requires() Requires { return RequiresFacts }
func (r orderByConstItemRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, item := range ctx.Facts.OrderByItems {
		if item.Kind != sqlfacts.ExprConstant {
			continue
		}
		result.Issues = append(result.Issues, expressionItemIssue(ctx, r.Name(), i, "ORDER BY", item,
			coreresult.SeverityWarning, sqlRuleOrderByConstItemMessage, sqlRuleOrderByConstItemDetail))
	}
	return result
}

type orderByNotColumnRule struct{}

func (orderByNotColumnRule) Name() string       { return "orderby_not_column" }
func (orderByNotColumnRule) Requires() Requires { return RequiresFacts }
func (r orderByNotColumnRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, item := range ctx.Facts.OrderByItems {
		if item.Kind == sqlfacts.ExprColumn || item.Kind == sqlfacts.ExprConstant || isFunctionOrOperatorItem(item) {
			continue
		}
		result.Issues = append(result.Issues, expressionItemIssue(ctx, r.Name(), i, "ORDER BY", item,
			coreresult.SeverityNotice, sqlRuleOrderByNotColumnMessage, sqlRuleOrderByNotColumnDetail))
	}
	return result
}

type subqueryToJoinRule struct{}

func (subqueryToJoinRule) Name() string       { return "subquery_to_join" }
func (subqueryToJoinRule) Requires() Requires { return RequiresFacts }
func (r subqueryToJoinRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, subquery := range ctx.Facts.Subqueries {
		if subquery.Negated {
			continue
		}
		if subquery.Kind != sqlfacts.SubqueryIn && subquery.Kind != sqlfacts.SubqueryExists {
			continue
		}
		result.Issues = append(result.Issues, subqueryIssue(ctx, r.Name(), i, subquery, coreresult.SeverityNotice, sqlRuleSubqueryToJoinMessage, sqlRuleSubqueryToJoinDetail, map[string]any{
			"subquery_kind": string(subquery.Kind),
			"location":      string(subquery.Location),
			"depth":         subquery.Depth,
			"test_column":   columnName(subquery.TestColumn),
		}))
	}
	return result
}

type scalarSubqueryRule struct{}

func (scalarSubqueryRule) Name() string       { return "subquery_no_scalar_subquery" }
func (scalarSubqueryRule) Requires() Requires { return RequiresFacts }
func (r scalarSubqueryRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil {
		return result
	}
	for i, subquery := range ctx.Facts.Subqueries {
		if subquery.Kind != sqlfacts.SubqueryScalar {
			continue
		}
		location := string(subquery.Location)
		if location == "" {
			location = string(sqlfacts.SubqueryLocationOther)
		}
		result.Issues = append(result.Issues, subqueryIssue(ctx, r.Name(), i, subquery, coreresult.SeverityWarning, sqlRuleScalarSubqueryMessage, sqlRuleScalarSubqueryDetail, map[string]any{
			"subquery_kind": string(subquery.Kind),
			"location":      location,
			"depth":         subquery.Depth,
		}))
	}
	return result
}

type maxNestedSubqueryRule struct{}

func (maxNestedSubqueryRule) Name() string       { return "subquery_max_nested" }
func (maxNestedSubqueryRule) Requires() Requires { return RequiresFacts }
func (r maxNestedSubqueryRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil || ctx.Config.MaxNestedSubqueryDepth <= 0 {
		return result
	}
	depth := maxSubqueryDepth(ctx.Facts.Subqueries)
	if depth <= ctx.Config.MaxNestedSubqueryDepth {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryMaintainability,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleMaxNestedSubqueryMessage, map[string]any{
			"Depth":    depth,
			"MaxDepth": ctx.Config.MaxNestedSubqueryDepth,
		}),
		Detail: ctx.localize(sqlRuleMaxNestedSubqueryDetail, nil),
		Evidence: map[string]any{
			"depth":     depth,
			"max_depth": ctx.Config.MaxNestedSubqueryDepth,
		},
	})
	return result
}

type maxSubqueryCountRule struct{}

func (maxSubqueryCountRule) Name() string       { return "subquery_max_count" }
func (maxSubqueryCountRule) Requires() Requires { return RequiresFacts }
func (r maxSubqueryCountRule) Analyze(ctx *AnalyzeContext) *RuleResult {
	result := &RuleResult{Rule: r.Name()}
	if ctx == nil || ctx.Facts == nil || ctx.Config == nil || ctx.Config.MaxSubqueryCount <= 0 {
		return result
	}
	count := len(ctx.Facts.Subqueries)
	if count <= ctx.Config.MaxSubqueryCount {
		return result
	}
	result.Issues = append(result.Issues, &coreresult.Issue{
		ID:       issueID(ctx, r.Name(), 0),
		Rule:     r.Name(),
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryMaintainability,
		Type:     r.Name(),
		Severity: ctx.severity(r.Name(), coreresult.SeverityWarning),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message: ctx.localize(sqlRuleMaxSubqueryCountMessage, map[string]any{
			"Count":    count,
			"MaxCount": ctx.Config.MaxSubqueryCount,
		}),
		Detail: ctx.localize(sqlRuleMaxSubqueryCountDetail, nil),
		Evidence: map[string]any{
			"count":     count,
			"max_count": ctx.Config.MaxSubqueryCount,
		},
	})
	return result
}

func subqueryIssue(ctx *AnalyzeContext, ruleName string, index int, subquery sqlfacts.SubqueryFact, defaultSeverity coreresult.Severity, message *i18n.Message, detail *i18n.Message, evidence map[string]any) *coreresult.Issue {
	if evidence == nil {
		evidence = map[string]any{}
	}
	if evidence["test_column"] == "" && subquery.TestColumn.Name != "" {
		evidence["test_column"] = columnName(subquery.TestColumn)
	}
	if subquery.OutputColumn.Name != "" {
		evidence["output_column"] = columnName(subquery.OutputColumn)
	}
	return &coreresult.Issue{
		ID:       issueID(ctx, ruleName, index),
		Rule:     ruleName,
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     ruleName,
		Severity: ctx.severity(ruleName, defaultSeverity),
		Resource: firstTableResource(ctx, ctx.Facts),
		Message:  ctx.localize(message, evidence),
		Detail:   ctx.localize(detail, nil),
		Evidence: evidence,
	}
}

func maxSubqueryDepth(subqueries []sqlfacts.SubqueryFact) int {
	maxDepth := 0
	for _, subquery := range subqueries {
		if subquery.Depth > maxDepth {
			maxDepth = subquery.Depth
		}
	}
	return maxDepth
}

func isMultiTableJoin(facts *sqlfacts.StatementFacts) bool {
	return facts != nil && len(facts.Joins) > 0 && joinTableCount(facts) > 1
}

func joinTableCount(facts *sqlfacts.StatementFacts) int {
	if facts == nil {
		return 0
	}
	seen := make(map[string]bool, len(facts.Tables))
	count := 0
	for _, table := range facts.Tables {
		name := table.EffectiveName()
		if name == "" {
			name = table.Name
		}
		if name == "" {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		count++
	}
	if count > 0 {
		return count
	}
	for _, join := range facts.Joins {
		for _, name := range []string{join.LeftTable, join.RightTable} {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			count++
		}
	}
	return count
}

func unqualifiedColumns(columns []sqlfacts.ColumnRef) []sqlfacts.ColumnRef {
	seen := make(map[string]bool, len(columns))
	out := make([]sqlfacts.ColumnRef, 0, len(columns))
	for _, col := range columns {
		if col.Name == "" || col.Table != "" {
			continue
		}
		key := strings.ToLower(col.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, col)
	}
	return out
}

func sortGroupItems(items []sqlfacts.SortGroupItemFact, columns []sqlfacts.ColumnRef) []sqlfacts.SortGroupItemFact {
	if len(items) > 0 {
		return items
	}
	out := make([]sqlfacts.SortGroupItemFact, 0, len(columns))
	for _, col := range columns {
		out = append(out, sqlfacts.SortGroupItemFact{
			Kind:       sqlfacts.ExprColumn,
			Column:     col,
			Expression: columnName(col),
			Tables:     tableNamesForColumn(col),
		})
	}
	return out
}

func isFunctionOrOperatorItem(item sqlfacts.SortGroupItemFact) bool {
	return item.Kind == sqlfacts.ExprFunction || item.Kind == sqlfacts.ExprOperator || item.Kind == sqlfacts.ExprCast
}

func distinctSortGroupTables(items []sqlfacts.SortGroupItemFact, columns []sqlfacts.ColumnRef) []string {
	seen := map[string]bool{}
	var tables []string
	for _, item := range sortGroupItems(items, columns) {
		for _, table := range item.Tables {
			if table == "" || seen[table] {
				continue
			}
			seen[table] = true
			tables = append(tables, table)
		}
		if item.Column.Table != "" && !seen[item.Column.Table] {
			seen[item.Column.Table] = true
			tables = append(tables, item.Column.Table)
		}
	}
	return tables
}

func tableNamesForColumn(col sqlfacts.ColumnRef) []string {
	if col.Table == "" {
		return nil
	}
	return []string{col.Table}
}

func expressionItemIssue(ctx *AnalyzeContext, ruleName string, index int, clause string, item sqlfacts.SortGroupItemFact, defaultSeverity coreresult.Severity, message *i18n.Message, detail *i18n.Message) *coreresult.Issue {
	evidence := map[string]any{
		"clause":          clause,
		"expression_kind": string(item.Kind),
	}
	if item.Expression != "" {
		evidence["expression"] = item.Expression
	}
	if item.Column.Name != "" {
		evidence["column"] = columnName(item.Column)
	}
	if len(item.Tables) > 0 {
		evidence["tables"] = item.Tables
	}
	if item.Ordinal > 0 {
		evidence["ordinal"] = item.Ordinal
	}
	return &coreresult.Issue{
		ID:       issueID(ctx, ruleName, index),
		Rule:     ruleName,
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     ruleName,
		Severity: ctx.severity(ruleName, defaultSeverity),
		Resource: resourceForSortGroupItem(ctx, item, ctx.Facts),
		Message:  ctx.localize(message, nil),
		Detail:   ctx.localize(detail, nil),
		Evidence: evidence,
	}
}

func whereColumnIssue(ctx *AnalyzeContext, ruleName string, index int, column sqlfacts.ColumnRef, defaultSeverity coreresult.Severity, message *i18n.Message, detail *i18n.Message, evidence map[string]any) *coreresult.Issue {
	if evidence == nil {
		evidence = map[string]any{}
	}
	if _, ok := evidence["column"]; !ok && column.Name != "" {
		evidence["column"] = columnName(column)
	}
	return &coreresult.Issue{
		ID:       issueID(ctx, ruleName, index),
		Rule:     ruleName,
		Source:   coreresult.IssueSourceStatic,
		Category: coreresult.IssueCategoryPerformance,
		Type:     ruleName,
		Severity: ctx.severity(ruleName, defaultSeverity),
		Resource: tableResourceForColumn(ctx, column, ctx.Facts),
		Message:  ctx.localize(message, nil),
		Detail:   ctx.localize(detail, nil),
		Evidence: evidence,
	}
}

func tableSetsDiffer(left, right []string) bool {
	if len(left) == 0 || len(right) == 0 {
		return false
	}
	leftSet := make(map[string]bool, len(left))
	rightSet := make(map[string]bool, len(right))
	for _, table := range left {
		if table != "" {
			leftSet[strings.ToLower(table)] = true
		}
	}
	for _, table := range right {
		if table != "" {
			rightSet[strings.ToLower(table)] = true
		}
	}
	if len(leftSet) == 0 || len(rightSet) == 0 {
		return false
	}
	if len(leftSet) != len(rightSet) {
		return true
	}
	for table := range leftSet {
		if !rightSet[table] {
			return true
		}
	}
	return false
}

func issueID(ctx *AnalyzeContext, ruleName string, index int) string {
	id := fmt.Sprintf("%s.%s", ctx.engine(), ruleName)
	if index > 0 {
		id = fmt.Sprintf("%s.%d", id, index+1)
	}
	return id
}

func ruleKeys(name string) []string {
	keys := []string{name}
	if alias := mysqlIssueAlias(name); alias != "" {
		keys = append(keys, alias)
	}
	if group, sub := mysqlRuleAlias(name); group != "" {
		keys = append(keys, group, group+"."+sub)
		if sub != name {
			keys = append(keys, group+"."+name)
		}
	}
	return keys
}

func mysqlRuleAlias(name string) (string, string) {
	switch name {
	case "select_star", "limit_no_order_by", "sql_length", "where_in_too_many", "where_in_no_where", "limit_exceed", "limit_no_use_offset", "limit_offset_exceed", "forbid_func", "value_string_space":
		return "sql_style", name
	case "where_no_where":
		return "where_audit", "no_where"
	case "where_like_fuzzy_match":
		return "where_audit", "like_fuzzy_match"
	case "where_like_no_wildcard":
		return "where_audit", "like_no_wildcard"
	case "where_compare_null":
		return "where_audit", "compare_null"
	case "where_or_diff_table":
		return "where_audit", "or_diff_table"
	case "where_op_on_column":
		return "where_audit", "op_on_column"
	case "where_index_invalid_not":
		return "where_audit", "index_invalid_not"
	case "insert_require_columns", "lock_update", "update_delete_no_where":
		return "dml", name
	case "join_max_table":
		return "join_static", "max_table"
	case "join_no_condition":
		return "join_static", "no_condition"
	case "join_where_col_no_alias":
		return "join_static", "where_col_no_alias"
	case "join_field_no_alias":
		return "join_static", "field_no_alias"
	case "join_field_wildcard":
		return "join_static", "field_wildcard"
	case "join_on_op_col":
		return "join_static", "on_op_col"
	case "groupby_too_many_item", "groupby_op_on_item", "groupby_diff_table", "groupby_const_or_ordinal", "groupby_no_order_by",
		"orderby_too_many_item", "orderby_op_on_item", "orderby_const_item", "orderby_not_column":
		return "groupby_orderby", name
	case "subquery_to_join":
		return "subquery", "to_join"
	case "subquery_no_scalar_subquery":
		return "subquery", "no_scalar_subquery"
	case "subquery_max_nested":
		return "subquery", "max_nested"
	case "subquery_max_count":
		return "subquery", "max_count"
	default:
		return "", ""
	}
}

func mysqlIssueAlias(name string) string {
	switch name {
	case "select_star":
		return "SELECT_STAR"
	case "limit_no_order_by":
		return "LIMIT_NO_ORDER_BY"
	case "sql_length":
		return "SQL_TOO_LONG"
	case "where_in_too_many":
		return "WHERE_IN_TOO_MANY"
	case "where_in_no_where":
		return "WHERE_IN_NO_WHERE"
	case "where_no_where":
		return "WHERE_NO_WHERE"
	case "where_like_fuzzy_match":
		return "WHERE_LIKE_FUZZY_MATCH"
	case "where_like_no_wildcard":
		return "WHERE_LIKE_NO_WILDCARD"
	case "where_compare_null":
		return "WHERE_COMPARE_NULL"
	case "where_or_diff_table":
		return "WHERE_OR_DIFF_TABLE"
	case "where_op_on_column":
		return "WHERE_OP_ON_COLUMN"
	case "where_index_invalid_not":
		return "WHERE_INDEX_INVALID_NOT"
	case "limit_exceed":
		return "LIMIT_EXCEED"
	case "limit_no_use_offset":
		return "LIMIT_NO_USE_OFFSET"
	case "limit_offset_exceed":
		return "LIMIT_OFFSET_EXCEED"
	case "forbid_func":
		return "FORBIDDEN_FUNC"
	case "value_string_space":
		return "VALUE_STRING_SPACE"
	case "insert_require_columns":
		return "INSERT_REQUIRE_COLUMNS"
	case "lock_update":
		return "LOCK_UPDATE"
	case "update_delete_no_where":
		return "UPDATE_DELETE_NO_WHERE"
	case "join_max_table":
		return "JOIN_MAX_TABLE"
	case "join_no_condition":
		return "JOIN_NO_CONDITION"
	case "join_where_col_no_alias":
		return "JOIN_WHERE_COL_NO_ALIAS"
	case "join_field_no_alias":
		return "JOIN_FIELD_NO_ALIAS"
	case "join_field_wildcard":
		return "JOIN_FIELD_WILDCARD"
	case "join_on_op_col":
		return "JOIN_ON_OP_COL"
	case "groupby_too_many_item":
		return "GROUPBY_TOO_MANY_ITEMS"
	case "groupby_op_on_item":
		return "GROUPBY_OP_ON_ITEM"
	case "groupby_diff_table":
		return "GROUPBY_DIFF_TABLE"
	case "groupby_const_or_ordinal":
		return "GROUPBY_CONST_OR_ORDINAL"
	case "groupby_no_order_by":
		return "GROUPBY_NO_ORDER_BY"
	case "orderby_too_many_item":
		return "ORDERBY_TOO_MANY_ITEMS"
	case "orderby_op_on_item":
		return "ORDERBY_OP_ON_ITEM"
	case "orderby_const_item":
		return "ORDERBY_CONST_ITEM"
	case "orderby_not_column":
		return "ORDERBY_NOT_COLUMN"
	case "subquery_to_join":
		return "SUBQUERY_TO_JOIN"
	case "subquery_no_scalar_subquery":
		return "NO_SCALAR_SUBQUERY"
	case "subquery_max_nested":
		return "MAX_NESTED_SUBQUERY"
	case "subquery_max_count":
		return "MAX_SUBQUERY_COUNT"
	default:
		return ""
	}
}

func firstTableResource(ctx *AnalyzeContext, facts *sqlfacts.StatementFacts) *coreresource.ResourceRef {
	if facts == nil || len(facts.Tables) == 0 {
		return nil
	}
	return tableResource(ctx, facts.Tables[0])
}

func tableResourceForStar(ctx *AnalyzeContext, star sqlfacts.SelectStarRef, facts *sqlfacts.StatementFacts) *coreresource.ResourceRef {
	if facts == nil {
		return nil
	}
	if star.Table == "" {
		return firstTableResource(ctx, facts)
	}
	if table, ok := findTable(facts, star.Table); ok {
		return tableResource(ctx, table)
	}
	return &coreresource.ResourceRef{
		Engine: ctx.engine(),
		Kind:   coreresource.ResourceTable,
		Names:  []string{star.Table},
	}
}

func tableResourceForColumn(ctx *AnalyzeContext, column sqlfacts.ColumnRef, facts *sqlfacts.StatementFacts) *coreresource.ResourceRef {
	if facts == nil {
		return nil
	}
	if column.Table != "" {
		if table, ok := findTable(facts, column.Table); ok {
			return tableResource(ctx, table)
		}
		return &coreresource.ResourceRef{
			Engine: ctx.engine(),
			Kind:   coreresource.ResourceTable,
			Names:  []string{column.Table},
		}
	}
	return firstTableResource(ctx, facts)
}

func resourceForSortGroupItem(ctx *AnalyzeContext, item sqlfacts.SortGroupItemFact, facts *sqlfacts.StatementFacts) *coreresource.ResourceRef {
	if item.Column.Name != "" {
		return tableResourceForColumn(ctx, item.Column, facts)
	}
	if len(item.Tables) == 1 {
		if table, ok := findTable(facts, item.Tables[0]); ok {
			return tableResource(ctx, table)
		}
		return &coreresource.ResourceRef{
			Engine: ctx.engine(),
			Kind:   coreresource.ResourceTable,
			Names:  []string{item.Tables[0]},
		}
	}
	return firstTableResource(ctx, facts)
}

func tableResource(ctx *AnalyzeContext, table sqlfacts.TableRef) *coreresource.ResourceRef {
	names := make([]string, 0, 2)
	if table.Schema != "" {
		names = append(names, table.Schema)
	}
	if table.Name != "" {
		names = append(names, table.Name)
	} else if table.Alias != "" {
		names = append(names, table.Alias)
	}
	return &coreresource.ResourceRef{
		Engine: ctx.engine(),
		Kind:   coreresource.ResourceTable,
		Names:  names,
	}
}

func joinResource(ctx *AnalyzeContext, join sqlfacts.JoinFact) *coreresource.ResourceRef {
	names := make([]string, 0, 2)
	if join.LeftTable != "" {
		names = append(names, join.LeftTable)
	}
	if join.RightTable != "" {
		names = append(names, join.RightTable)
	}
	return &coreresource.ResourceRef{
		Engine: ctx.engine(),
		Kind:   coreresource.ResourceTable,
		Names:  names,
	}
}

func lockResource(ctx *AnalyzeContext, lock sqlfacts.LockFact, facts *sqlfacts.StatementFacts) *coreresource.ResourceRef {
	if len(lock.Tables) == 1 {
		if table, ok := findTable(facts, lock.Tables[0]); ok {
			return tableResource(ctx, table)
		}
		return &coreresource.ResourceRef{
			Engine: ctx.engine(),
			Kind:   coreresource.ResourceTable,
			Names:  []string{lock.Tables[0]},
		}
	}
	return firstTableResource(ctx, facts)
}

func findTable(facts *sqlfacts.StatementFacts, name string) (sqlfacts.TableRef, bool) {
	for _, table := range facts.Tables {
		if table.Name == name || table.Alias == name {
			return table, true
		}
	}
	return sqlfacts.TableRef{}, false
}

func columnName(column sqlfacts.ColumnRef) string {
	parts := make([]string, 0, 3)
	if column.Schema != "" {
		parts = append(parts, column.Schema)
	}
	if column.Table != "" {
		parts = append(parts, column.Table)
	}
	if column.Name != "" {
		parts = append(parts, column.Name)
	}
	return strings.Join(parts, ".")
}

func normalizeFunctionName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.Trim(name, `"`)
	if name == "" {
		return ""
	}
	parts := strings.Split(name, ".")
	for i, part := range parts {
		parts[i] = strings.ToLower(strings.Trim(part, `"`))
	}
	return strings.Join(parts, ".")
}
