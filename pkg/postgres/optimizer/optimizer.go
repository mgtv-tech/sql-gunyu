// Package optimizer contains the PostgreSQL optimizer facade.
package optimizer

import (
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	coreaction "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/action"
	coreresource "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/resource"
	coreresult "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/result"
	corerule "git.imgo.tv/ft/sql-gunyu/pkg/internal/core/rule"
	sqlfacts "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/facts"
	sqlmeta "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/meta"
	sqlplan "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/plan"
	sqlrules "git.imgo.tv/ft/sql-gunyu/pkg/internal/domain/sql/rules"
)

// Optimizer is the PostgreSQL optimizer facade.
type Optimizer struct {
	config   *OptimizeConfig
	registry *corerule.Registry
	executor *corerule.Executor
}

// OptimizeConfig configures PostgreSQL optimization behavior.
type OptimizeConfig struct {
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
	OrderByMaxColumnLength    int64
	ForbiddenFunctions        []string
	LargeTableRows            int64
	LargeSortRows             int64
	IndexScanFilterRows       int64
	BitmapHeapScanRows        int64
	PartitionScanThreshold    int
	IndexPoorSelectivityRatio float64
	IndexPoorSelectivityRows  int64
	DisabledRules             map[string]bool
	RuleConfig                *RuleConfig
	RuleSelector              corerule.Selector
}

// RuleConfig customizes PostgreSQL facts-rule severity and future suggestion
// priority behavior.
type RuleConfig struct {
	// SeverityOverrides overrides default severities by rule name or alias.
	// Supported keys include "select_star", "sql_style.select_star", and
	// MySQL-compatible issue names such as "SELECT_STAR".
	SeverityOverrides map[string]Severity

	// PriorityOverrides is reserved for facts rules that emit suggestions later.
	PriorityOverrides map[string]int
}

// OptimizeResult is PostgreSQL's public result model for optimization reports.
type OptimizeResult = coreresult.OptimizeResult

// Issue is PostgreSQL's public issue model.
type Issue = coreresult.Issue

// Suggestion is PostgreSQL's public suggestion model.
type Suggestion = coreresult.Suggestion

// SugAction is PostgreSQL's public remediation action model.
type SugAction = coreaction.SugAction

// CostSnapshot is PostgreSQL's public current-cost model.
type CostSnapshot = coreresult.CostSnapshot

// CostComparison is PostgreSQL's public before/after cost model.
type CostComparison = coreresult.CostComparison

// Severity is PostgreSQL's public issue severity type.
type Severity = coreresult.Severity

const (
	SeverityInfo     = coreresult.SeverityInfo
	SeverityNotice   = coreresult.SeverityNotice
	SeverityWarning  = coreresult.SeverityWarning
	SeverityError    = coreresult.SeverityError
	SeverityCritical = coreresult.SeverityCritical
)

// IssueCategory is PostgreSQL's public issue category type.
type IssueCategory = coreresult.IssueCategory

const (
	IssueCategoryPerformance     = coreresult.IssueCategoryPerformance
	IssueCategoryReliability     = coreresult.IssueCategoryReliability
	IssueCategorySafety          = coreresult.IssueCategorySafety
	IssueCategoryMaintainability = coreresult.IssueCategoryMaintainability
	IssueCategoryCost            = coreresult.IssueCategoryCost
	IssueCategoryResource        = coreresult.IssueCategoryResource
)

// IssueSource is PostgreSQL's public issue source type.
type IssueSource = coreresult.IssueSource

const (
	IssueSourceStatic   = coreresult.IssueSourceStatic
	IssueSourcePlan     = coreresult.IssueSourcePlan
	IssueSourceMetadata = coreresult.IssueSourceMetadata
	IssueSourceRuntime  = coreresult.IssueSourceRuntime
)

// ActionKind is PostgreSQL's public remediation action kind type.
type ActionKind = coreaction.ActionKind

const (
	ActionSQLCommand    = coreaction.ActionSQLCommand
	ActionRedisCommand  = coreaction.ActionRedisCommand
	ActionMongoCommand  = coreaction.ActionMongoCommand
	ActionConfigChange  = coreaction.ActionConfigChange
	ActionRewrite       = coreaction.ActionRewrite
	ActionDocumentation = coreaction.ActionDocumentation
)

// ResourceKind is PostgreSQL's public resource kind type.
type ResourceKind = coreresource.ResourceKind

const (
	ResourceDatabase   = coreresource.ResourceDatabase
	ResourceSchema     = coreresource.ResourceSchema
	ResourceTable      = coreresource.ResourceTable
	ResourceCollection = coreresource.ResourceCollection
	ResourceKeyspace   = coreresource.ResourceKeyspace
	ResourceIndex      = coreresource.ResourceIndex
)

// ResourceRef is PostgreSQL's public resource reference type.
type ResourceRef = coreresource.ResourceRef

// RuleResult is PostgreSQL's public rule result model.
type RuleResult = corerule.RuleResult

// AnalyzeOption customizes rule selection for one optimizer call.
type AnalyzeOption func(*analyzeOptions)

type analyzeOptions struct {
	selector corerule.Selector
	catalog  *sqli18n.Catalog
	language string
}

// DefaultOptimizeConfig returns the default PostgreSQL optimizer config.
func DefaultOptimizeConfig() *OptimizeConfig {
	defaults := sqlrules.DefaultConfig()
	return &OptimizeConfig{
		MaxSQLLength:              defaults.MaxSQLLength,
		MaxWhereInItems:           defaults.MaxWhereInItems,
		MaxLimitCount:             defaults.MaxLimitCount,
		LargeOffsetWarnThreshold:  defaults.LargeOffsetWarnThreshold,
		LargeOffsetErrorThreshold: defaults.LargeOffsetErrorThreshold,
		MaxGroupByItemsNotice:     defaults.MaxGroupByItemsNotice,
		MaxGroupByItemsWarning:    defaults.MaxGroupByItemsWarning,
		MaxOrderByItemsNotice:     defaults.MaxOrderByItemsNotice,
		MaxOrderByItemsWarning:    defaults.MaxOrderByItemsWarning,
		MaxJoinTables:             defaults.MaxJoinTables,
		MaxNestedSubqueryDepth:    defaults.MaxNestedSubqueryDepth,
		MaxSubqueryCount:          defaults.MaxSubqueryCount,
		OrderByMaxColumnLength:    255,
		LargeTableRows:            10000,
		LargeSortRows:             10000,
		IndexScanFilterRows:       1000,
		BitmapHeapScanRows:        10000,
		PartitionScanThreshold:    8,
		IndexPoorSelectivityRatio: 0.2,
		IndexPoorSelectivityRows:  10000,
	}
}

// NewOptimizerWithConfig creates a PostgreSQL optimizer facade.
func NewOptimizerWithConfig(config *OptimizeConfig) *Optimizer {
	if config == nil {
		config = DefaultOptimizeConfig()
	}
	return &Optimizer{
		config:   config,
		registry: defaultRegistry(),
		executor: corerule.NewExecutor(),
	}
}

// AnalyzeFacts runs PostgreSQL static checks over dialect-neutral SQL facts.
func (o *Optimizer) AnalyzeFacts(input string, facts *sqlfacts.StatementFacts, opts ...AnalyzeOption) *OptimizeResult {
	report := &OptimizeResult{
		Engine: "postgresql",
		Input:  input,
		Meta: map[string]any{
			"phase": "sql_facts_static",
		},
	}
	if facts == nil {
		return report
	}
	report.Meta["statement_kind"] = string(facts.Kind)
	analyzeOpts := o.analyzeOptions(opts...)
	ctx := o.ruleContext(input, facts, nil, nil, analyzeOpts)
	selector := o.ruleSelector(corerule.Selector{
		Engines: []string{"postgresql", "sql", "*"},
		Phases:  []string{"static"},
	}, analyzeOpts)
	report.Issues = append(report.Issues, flattenRuleResults(o.executor.RunRegistry(ctx, o.registry, selector))...)
	report.Sort()
	return report
}

// Analyze runs PostgreSQL static facts checks plus Phase 9 dynamic rules.
func (o *Optimizer) Analyze(input string, facts *sqlfacts.StatementFacts, root *sqlplan.PlanNode, tables map[string]*sqlmeta.TableInfo, opts ...AnalyzeOption) *OptimizeResult {
	report := &OptimizeResult{
		Engine: "postgresql",
		Input:  input,
		Meta: map[string]any{
			"phase": "postgresql_dynamic_rules",
		},
	}
	if facts != nil {
		report.Meta["statement_kind"] = string(facts.Kind)
	}
	analyzeOpts := o.analyzeOptions(opts...)
	ctx := o.ruleContext(input, facts, root, tables, analyzeOpts)
	selector := o.ruleSelector(corerule.Selector{
		Engines: []string{"postgresql", "sql", "*"},
	}, analyzeOpts)
	report.Issues = append(report.Issues, flattenRuleResults(o.executor.RunRegistry(ctx, o.registry, selector))...)
	report.Meta["phase"] = "postgresql_dynamic_rules"
	report.Sort()
	return report
}

// AnalyzeDynamic runs only PostgreSQL dynamic rules.
func (o *Optimizer) AnalyzeDynamic(input string, facts *sqlfacts.StatementFacts, root *sqlplan.PlanNode, tables map[string]*sqlmeta.TableInfo, opts ...AnalyzeOption) []*Issue {
	analyzeOpts := o.analyzeOptions(opts...)
	ctx := o.ruleContext(input, facts, root, tables, analyzeOpts)
	selector := o.ruleSelector(corerule.Selector{
		Engines: []string{"postgresql"},
		Phases:  []string{"plan", "metadata"},
	}, analyzeOpts)
	return flattenRuleResults(o.executor.RunRegistry(ctx, o.registry, selector))
}

// WithRuleSelector applies a request-scoped rule selector.
func WithRuleSelector(selector corerule.Selector) AnalyzeOption {
	return func(opts *analyzeOptions) {
		opts.selector = opts.selector.Merge(selector)
	}
}

// WithAnalyzeLocale applies a request-scoped locale catalog and language.
func WithAnalyzeLocale(catalog *sqli18n.Catalog, language string) AnalyzeOption {
	return func(opts *analyzeOptions) {
		opts.catalog = catalog
		opts.language = language
	}
}

func (o *Optimizer) ruleContext(input string, facts *sqlfacts.StatementFacts, root *sqlplan.PlanNode, tables map[string]*sqlmeta.TableInfo, opts *analyzeOptions) corerule.Context {
	config := DefaultOptimizeConfig()
	if o != nil && o.config != nil {
		config = o.config
	}
	capabilities := map[corerule.Capability]bool{}
	if facts != nil {
		capabilities[corerule.CapabilityFacts] = true
	}
	if root != nil {
		capabilities[corerule.CapabilityPlan] = true
		capabilities[corerule.CapabilityCost] = true
	}
	if len(tables) > 0 {
		capabilities[corerule.CapabilityMetadata] = true
	}
	return corerule.Context{
		Engine:       "postgresql",
		Input:        input,
		Language:     opts.language,
		Catalog:      opts.catalog,
		Capabilities: capabilities,
		Meta: map[string]any{
			"facts":            facts,
			"plan":             root,
			"tables":           tables,
			"postgres_config":  config,
			"sql_rules_config": o.sqlRulesConfig(),
		},
	}
}

func (o *Optimizer) ruleSelector(base corerule.Selector, opts *analyzeOptions) corerule.Selector {
	config := DefaultOptimizeConfig()
	if o != nil && o.config != nil {
		config = o.config
	}
	selector := base.Merge(config.RuleSelector)
	if len(config.DisabledRules) > 0 {
		for name, disabled := range config.DisabledRules {
			if disabled {
				selector.Exclude = append(selector.Exclude, name)
			}
		}
	}
	if opts == nil {
		opts = &analyzeOptions{}
	}
	return selector.Merge(opts.selector)
}

func (o *Optimizer) analyzeOptions(opts ...AnalyzeOption) *analyzeOptions {
	resolved := &analyzeOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(resolved)
		}
	}
	return resolved
}

func flattenRuleResults(results []*RuleResult) []*Issue {
	var issues []*Issue
	for _, result := range results {
		if result == nil {
			continue
		}
		for _, issue := range result.Issues {
			if issue == nil {
				continue
			}
			if issue.Rule == "" {
				issue.Rule = result.Rule
			}
			issues = append(issues, issue)
		}
	}
	return issues
}

func (o *Optimizer) sqlRulesConfig() *sqlrules.Config {
	config := DefaultOptimizeConfig()
	if o != nil && o.config != nil {
		config = o.config
	}

	return &sqlrules.Config{
		MaxSQLLength:              config.MaxSQLLength,
		MaxWhereInItems:           config.MaxWhereInItems,
		MaxLimitCount:             config.MaxLimitCount,
		LargeOffsetWarnThreshold:  config.LargeOffsetWarnThreshold,
		LargeOffsetErrorThreshold: config.LargeOffsetErrorThreshold,
		MaxGroupByItemsNotice:     config.MaxGroupByItemsNotice,
		MaxGroupByItemsWarning:    config.MaxGroupByItemsWarning,
		MaxOrderByItemsNotice:     config.MaxOrderByItemsNotice,
		MaxOrderByItemsWarning:    config.MaxOrderByItemsWarning,
		MaxJoinTables:             config.MaxJoinTables,
		MaxNestedSubqueryDepth:    config.MaxNestedSubqueryDepth,
		MaxSubqueryCount:          config.MaxSubqueryCount,
		ForbiddenFunctions:        config.ForbiddenFunctions,
		DisabledRules:             config.DisabledRules,
		RuleConfig:                sqlRuleConfig(config.RuleConfig),
	}
}

func sqlRuleConfig(config *RuleConfig) *sqlrules.RuleConfig {
	if config == nil {
		return nil
	}
	return &sqlrules.RuleConfig{
		SeverityOverrides: config.SeverityOverrides,
		PriorityOverrides: config.PriorityOverrides,
	}
}
