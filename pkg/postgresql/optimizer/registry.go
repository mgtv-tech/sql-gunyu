package optimizer

import (
	"sort"
	"strconv"

	"github.com/mgtv-tech/sql-gunyu/internal/analysisinput"
	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	sqli18n "github.com/mgtv-tech/sql-gunyu/pkg/i18n"
	pgdb "github.com/mgtv-tech/sql-gunyu/pkg/postgresql/db"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/explain"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

// Requirement declares the evidence a PostgreSQL rule consumes.
type Requirement string

const (
	// RequiresAST is safe for offline static analysis.
	RequiresAST Requirement = "AST"
	// RequiresMetadata consumes AST and collected catalog facts, without a plan.
	RequiresMetadata Requirement = "METADATA"
	// RequiresExplain consumes only PostgreSQL NativePlan facts.
	RequiresExplain Requirement = "EXPLAIN"
	// RequiresBoth consumes PostgreSQL AST and NativePlan evidence.
	RequiresBoth Requirement = "BOTH"
)

// Rule is the PostgreSQL-specific rule contract.
type Rule interface {
	Name() string
	SubRules() []string
	Requirements() Requirement
	Analyze(*AnalyzeContext) []*analysis.Issue
}

// AnalyzeContext contains PostgreSQL-owned syntax, binding, catalog, plan, and
// localization evidence. Rules declare the minimum evidence they consume.
type AnalyzeContext struct {
	// DefaultSchema is caller-declared static namespace context, never catalog proof.
	DefaultSchema string
	Statement     *parser.Statement
	Bound         *parser.BoundStatement
	Relations     []*pgdb.Relation
	Plan          *explain.NativePlan
	Language      string
	Catalog       *sqli18n.Catalog
	// DiagnosticPolicy is the request-frozen Agent policy. A zero value uses
	// the registry's immutable default snapshot.
	DiagnosticPolicy analysis.DiagnosticPolicy
	// SpecialIndexes is uncached, request-local catalog proof for special DDL.
	SpecialIndexes *pgdb.SpecialIndexCapabilities
	// BuiltinOperatorsVisible proves pg_catalog is first in the captured effective
	// search path. It does not prove arbitrary overloaded function resolution.
	BuiltinOperatorsVisible bool
}

// Registry stores PostgreSQL rules in stable name order.
type Registry struct {
	validationError  error
	rules            []Rule
	rulePolicy       RulePolicy
	diagnosticPolicy analysis.DiagnosticPolicy
}

// NewRegistry constructs a registry without relying on registration order.
func NewRegistry(rules ...Rule) *Registry {
	return newRegistry(DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy(), rules...)
}

// WithPolicies returns an independent registry with frozen policies and the
// same immutable rule implementations. Rule instances must be safe for use by
// concurrent requests, just as they must be when supplied to NewRegistry.
func (registry *Registry) WithPolicies(rules RulePolicy, diagnostics analysis.DiagnosticPolicy) *Registry {
	if registry == nil {
		return newRegistry(rules, diagnostics)
	}
	result := newRegistry(rules, diagnostics, registry.rules...)
	if registry.validationError != nil {
		result.validationError = registry.validationError
	}
	return result
}

func newRegistry(rulePolicy RulePolicy, diagnosticPolicy analysis.DiagnosticPolicy, rules ...Rule) *Registry {
	copyOfRules, err := normalizeRuleChecks(rules)
	sort.SliceStable(copyOfRules, func(i, j int) bool { return copyOfRules[i].Name() < copyOfRules[j].Name() })
	return &Registry{
		validationError:  err,
		rules:            copyOfRules,
		rulePolicy:       resolvedRulePolicy(rulePolicy).Clone(),
		diagnosticPolicy: resolvedDiagnosticPolicy(diagnosticPolicy).Clone(),
	}
}

// NewDefaultRegistry returns the initial PostgreSQL static/dynamic rules.
func NewDefaultRegistry() *Registry {
	return NewDefaultRegistryWithPolicies(DefaultRulePolicy(), analysis.DefaultDiagnosticPolicy())
}

// NewDefaultRegistryWithPolicies returns the PostgreSQL rules configured from
// immutable rule and diagnostic policy snapshots.
func NewDefaultRegistryWithPolicies(rulePolicy RulePolicy, diagnosticPolicy analysis.DiagnosticPolicy) *Registry {
	rulesPolicy := resolvedRulePolicy(rulePolicy)
	policy := resolvedDiagnosticPolicy(diagnosticPolicy)
	thresholds := policy.Thresholds
	rules := []Rule{
		forbiddenFunctionRule{names: configuredFunctionSet(rulesPolicy.ForbiddenFunctions)},
		groupByWithoutOrderRule{},
		unqualifiedWhereColumnRule{},
		unqualifiedProjectionColumnRule{},
		negativePredicateRule{},
		recursiveCTEWithoutGuardRule{},
		scalarSubqueryProjectionRule{},
		implicitCrossJoinRule{},
		subqueryToJoinCandidateRule{},
		cteMaterializedSingleRefRule{},
		identityColumnExplicitValueRule{},
		orderByWideValueRule{minimumRows: thresholds.LargeSortRows, minimumWidth: rulesPolicy.OrderByWideMinimumWidth},
		joinColumnTypeMismatchRule{},
		predicateTypeMismatchRule{},
		whereColumnWithoutIndexRule{},
		compositeIndexLeadingColumnRule{},
		selectWithoutFilterRule{minimumTableRows: thresholds.LargeTableRows, minimumScanRows: thresholds.LargeScanRows},
		selectWithoutWhereRule{},
		crossSchemaJoinRule{},
		joinColumnWithoutIndexRule{minimumRows: thresholds.LargeTableRows, minimumWork: thresholds.LargeScanRows},
		joinIndexCoverageRule{},
		jsonbGINCandidateRule{minimumRows: thresholds.LargeTableRows},
		specialIndexRule{kind: parser.ConditionIndexExpression},
		specialIndexRule{kind: parser.ConditionPartialNull},
		specialIndexRule{kind: parser.ConditionTrgmPattern},
		collationMismatchRule{},
		partitionPruningIneffectiveRule{minimumPartitions: rulesPolicy.PartitionPruningMinimumPartitions, minimumFraction: rulesPolicy.PartitionPruningMinimumFraction},
		poorIndexScanSelectivityRule{minimumTableRows: thresholds.LargeTableRows, minimumOutputRows: thresholds.LargeScanRows, minimumFraction: rulesPolicy.PoorIndexScanMinimumFraction},
		largeWindowSortRule{minimumInputRows: thresholds.LargeSortRows},
		hashJoinBuildSideLargeRule{minimumRows: thresholds.LargeScanRows, minimumBytes: rulesPolicy.HashJoinBuildMinimumBytes},
		NewInefficientIndexFilterRule(),
		NewLossyBitmapRecheckRule(),
		NewSortDiskSpillRule(),
		NewHashBatchSpillRule(),
		NewCardinalityMisestimateRule(),
		NewNestedLoopRepeatedScanRule(),
		NewSubplanHighLoopsRule(),
		selectStarRule{},
		dmlWithoutWhereRule{},
		dmlAffectedRowsExceedsRule{maximumRows: rulesPolicy.DMLAffectedRowsMaximum},
		nullComparisonRule{},
		inListTooLargeRule{maximumItems: rulesPolicy.InListMaximumItems},
		inSubqueryWithoutWhereRule{},
		leadingWildcardLikeRule{},
		likeWithoutWildcardRule{},
		constantPredicateRule{},
		stringLiteralPaddingRule{},
		sqlTooLongRule{maximumBytes: rulesPolicy.SQLMaximumBytes},
		groupByTooManyRule{noticeThreshold: rulesPolicy.GroupByNoticeThreshold, warningThreshold: rulesPolicy.GroupByWarningThreshold},
		orderByTooManyRule{noticeThreshold: rulesPolicy.OrderByNoticeThreshold, warningThreshold: rulesPolicy.OrderByWarningThreshold},
		groupByExpressionRule{},
		orderByExpressionRule{},
		orderByRandomRule{},
		groupByConstantOrOrdinalRule{},
		crossJoinRule{},
		unqualifiedJoinColumnRule{},
		groupByDifferentRelationsRule{},
		orderByConstantRule{},
		mixedOrderDirectionsRule{},
		subqueryLimitRule{},
		dmlSubqueryRule{},
		insertSelectRule{},
		selectDistinctRule{},
		distinctOnWithoutOrderRule{},
		distinctOnOrderMismatchRule{},
		invalidIndexRule{},
		replicaIdentityMissingRule{},
		sameColumnComparisonRule{},
		subqueryCountExceedsRule{maximumCount: rulesPolicy.SubqueryMaximumCount},
		subqueryDepthExceedsRule{maximumDepth: rulesPolicy.SubqueryMaximumDepth},
		scalarSubqueryPredicateRule{},
		notInSubqueryNullSemanticsRule{},
		tooManyRelationsRule{maximumRelations: rulesPolicy.MaximumRelations},
		repeatedRelationRule{},
		multiRelationDMLRule{},
		notInListContainsNullRule{},
		insertValueCountMismatchRule{},
		insertTooManyRowsRule{maximumRows: rulesPolicy.InsertMaximumRows},
		onConflictUpdateRule{},
		mergeStatementRule{},
		setOperationDeduplicationRule{},
		predicateExpressionRule{},
		orDifferentRelationsRule{},
		duplicateRelationAliasRule{},
		redundantRelationAliasRule{},
		offsetPaginationRule{maximumOffset: rulesPolicy.OffsetPaginationMaximum},
		limitWithoutOrderRule{},
		limitExceedsRule{maximumCount: rulesPolicy.LimitMaximumCount},
		largeOffsetRule{warningThreshold: rulesPolicy.LargeOffsetWarningThreshold, criticalThreshold: rulesPolicy.LargeOffsetCriticalThreshold},
		rowLockingRule{},
		insertWithoutColumnsRule{},
		sequentialScanRule{minimumRows: thresholds.LargeScanRows},
		explicitSortRule{minimumRows: thresholds.LargeSortRows},
		highNestedLoopRule{minimumRows: thresholds.LargeScanRows},
		largeAggregationRule{minimumInputRows: thresholds.LargeScanRows},
		largeMaterializationRule{minimumRows: thresholds.LargeScanRows},
		highCostSubplanRule{minimumCost: rulesPolicy.HighCostSubplanMinimumCost},
		largeCTEScanRule{minimumRows: thresholds.LargeScanRows},
	}
	rules = append(rules, QueryExpressionRules()...)
	rules = append(rules, QueryJoinRules()...)
	rules = append(rules, QueryGroupingRules()...)
	rules = append(rules, queryAccessRules(thresholds, rulesPolicy)...)
	rules = append(rules, queryDMLRules(thresholds, rulesPolicy)...)
	rules = append(rules, extraRuntimeWarningRules()...)
	rules = append(rules, catalogWarningRules(thresholds, rulesPolicy)...)
	rules = append(rules, identifierWarningRules(rulesPolicy)...)
	return newRegistry(rulesPolicy, policy, rules...)
}

// Analyze runs rules whose required evidence is available, then deduplicates
// root causes and sorts stable semantic keys.
func (registry *Registry) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if registry == nil || ctx == nil {
		return nil
	}
	resolved := *ctx
	if diagnosticPolicyUnset(resolved.DiagnosticPolicy) {
		resolved.DiagnosticPolicy = registry.diagnosticPolicy.Clone()
	} else {
		resolved.DiagnosticPolicy = resolvedDiagnosticPolicy(resolved.DiagnosticPolicy)
	}
	ctx = &resolved
	issues := make([]*analysis.Issue, 0)
	for _, rule := range registry.rules {
		if ruleDisabled(registry.rulePolicy.DisabledRules, rule.Name()) {
			continue
		}
		if !requirementAvailable(rule.Requirements(), ctx) {
			continue
		}
		for _, issue := range rule.Analyze(ctx) {
			if issue == nil || ruleDisabled(registry.rulePolicy.DisabledRules, issue.Rule) {
				continue
			}
			issues = append(issues, issue)
		}
	}
	return finalizeIssues(coordinateDiagnosticIssues(ctx, issues), registry.rulePolicy, resolved.DiagnosticPolicy.Severity)
}

func finalizeIssues(issues []*analysis.Issue, rulePolicy RulePolicy, severityPolicy analysis.SeverityPolicy) []*analysis.Issue {
	filtered := issues[:0]
	for _, issue := range issues {
		if issue == nil || ruleDisabled(rulePolicy.DisabledRules, issue.Rule) {
			continue
		}
		copied := copyDiagnosticIssue(issue)
		// Advice IDs are selectable subrules. Disabling advice must not erase
		// the independently proven Issue or mutate a rule's shared result.
		advice := copied.Suggestions[:0]
		for _, suggestion := range copied.Suggestions {
			if !ruleDisabled(rulePolicy.DisabledRules, suggestion.ID) {
				advice = append(advice, suggestion)
			}
		}
		copied.Suggestions = advice
		filtered = append(filtered, copied)
	}
	issues = filtered
	sort.SliceStable(issues, func(i, j int) bool { return issueKey(issues[i]) < issueKey(issues[j]) })
	write := 0
	lastKey := ""
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		key := issueKey(issue)
		if write > 0 && key == lastKey {
			issues[write-1] = mergeDiagnosticIssue(issues[write-1], issue)
			continue
		}
		issues[write] = issue
		write++
		lastKey = key
	}
	issues = issues[:write]
	applyRulePriorityOverrides(issues, rulePolicy.PriorityOverrides)
	applyDiagnosticSeverityPolicy(issues, severityPolicy)
	return issues
}

func ruleDisabled(disabled map[string]bool, name string) bool {
	if disabled[name] {
		return true
	}
	for i := len(name); i > 0; i-- {
		if name[i-1] == '.' && disabled[name[:i-1]] {
			return true
		}
	}
	return false
}

func applyRulePriorityOverrides(issues []*analysis.Issue, overrides map[string]int) {
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		priority, ok := overrides[issue.Type]
		if !ok {
			priority, ok = overrides[issue.Rule]
		}
		if !ok {
			continue
		}
		for _, suggestion := range issue.Suggestions {
			if suggestion != nil {
				suggestion.Priority = priority
			}
		}
	}
}

func requirementAvailable(requirement Requirement, ctx *AnalyzeContext) bool {
	switch requirement {
	case RequiresAST:
		return ctx.Statement != nil
	case RequiresMetadata:
		return ctx.Statement != nil && ctx.Relations != nil
	case RequiresExplain:
		return ctx.Plan != nil && ctx.Plan.Root != nil
	case RequiresBoth:
		return ctx.Statement != nil && ctx.Plan != nil && ctx.Plan.Root != nil
	default:
		return false
	}
}

func issueKey(issue *analysis.Issue) string {
	if issue == nil {
		return ""
	}
	start, end := -1, -1
	if issue.Location != nil {
		start, end = issue.Location.StartOffset, issue.Location.EndOffset
	}
	key := sortableInt(start) + "\x00" + sortableInt(end) + "\x00" + issue.Rule + "\x00" + issue.Type + "\x00" + issue.Schema + "\x00" + issue.Table + "\x00" + issue.Column + "\x00" + issue.Clause
	if scope := analysisinput.IssueScopeIdentity(issue.Targets); scope != "" {
		key += "\x00" + scope
	}
	return key
}

func sortableInt(value int) string {
	return strconv.FormatInt(int64(value)+(1<<32), 16)
}

func walkPlan(root *explain.PlanNode, visit func(*explain.PlanNode)) {
	if root == nil {
		return
	}
	visit(root)
	for _, child := range root.Children {
		walkPlan(child, visit)
	}
}

func normalizedTable(node *explain.PlanNode) string {
	if node == nil {
		return ""
	}
	if node.Schema == "" {
		return node.Relation
	}
	return node.Schema + "." + node.Relation
}
