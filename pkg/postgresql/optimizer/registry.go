package optimizer

import (
	"sort"
	"strconv"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	sqli18n "git.imgo.tv/ft/sql-gunyu/pkg/i18n"
	pgdb "git.imgo.tv/ft/sql-gunyu/pkg/postgresql/db"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/explain"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

// Requirement declares the evidence a PostgreSQL rule consumes.
type Requirement string

const (
	// RequiresAST is safe for offline static analysis.
	RequiresAST Requirement = "AST"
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
	Statement *parser.Statement
	Bound     *parser.BoundStatement
	Relations []*pgdb.Relation
	Plan      *explain.NativePlan
	Language  string
	Catalog   *sqli18n.Catalog
	// SpecialIndexes is uncached, request-local catalog proof for special DDL.
	SpecialIndexes *pgdb.SpecialIndexCapabilities
	// BuiltinOperatorsVisible proves pg_catalog is first in the captured effective
	// search path. It does not prove arbitrary overloaded function resolution.
	BuiltinOperatorsVisible bool
}

// Registry stores PostgreSQL rules in stable name order.
type Registry struct {
	rules []Rule
}

// NewRegistry constructs a registry without relying on registration order.
func NewRegistry(rules ...Rule) *Registry {
	copyOfRules := append([]Rule(nil), rules...)
	sort.SliceStable(copyOfRules, func(i, j int) bool { return copyOfRules[i].Name() < copyOfRules[j].Name() })
	return &Registry{rules: copyOfRules}
}

// RegistryConfig configures optional PostgreSQL default rules.
type RegistryConfig struct {
	ForbiddenFunctions []string
}

// NewDefaultRegistry returns the initial PostgreSQL static/dynamic rules.
func NewDefaultRegistry() *Registry {
	return NewDefaultRegistryWithConfig(RegistryConfig{})
}

// NewDefaultRegistryWithConfig returns the PostgreSQL rules with optional
// policy-driven checks enabled.
func NewDefaultRegistryWithConfig(config RegistryConfig) *Registry {
	rules := []Rule{
		forbiddenFunctionRule{names: configuredFunctionSet(config.ForbiddenFunctions)},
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
		orderByWideValueRule{minimumRows: 1000, minimumWidth: 256},
		joinColumnTypeMismatchRule{},
		predicateTypeMismatchRule{},
		whereColumnWithoutIndexRule{},
		compositeIndexLeadingColumnRule{},
		selectWithoutFilterRule{minimumRows: 1000},
		joinColumnWithoutIndexRule{minimumRows: 1000, minimumWork: 10000},
		jsonbGINCandidateRule{minimumRows: 1000},
		specialIndexRule{kind: parser.ConditionIndexExpression},
		specialIndexRule{kind: parser.ConditionPartialNull},
		specialIndexRule{kind: parser.ConditionTrgmPattern},
		collationMismatchRule{},
		partitionPruningIneffectiveRule{minimumPartitions: 8, minimumFraction: 0.8},
		poorIndexScanSelectivityRule{minimumTableRows: 10000, minimumOutputRows: 1000, minimumFraction: 0.3},
		largeWindowSortRule{minimumInputRows: 10000},
		hashJoinBuildSideLargeRule{minimumRows: 100000, minimumBytes: 64 << 20},
		NewInefficientIndexFilterRule(),
		NewLossyBitmapRecheckRule(),
		NewSortDiskSpillRule(),
		NewHashBatchSpillRule(),
		NewCardinalityMisestimateRule(),
		NewNestedLoopRepeatedScanRule(),
		NewSubplanHighLoopsRule(),
		selectStarRule{},
		dmlWithoutWhereRule{},
		dmlAffectedRowsExceedsRule{maximumRows: defaultDMLAffectedRowsMaximum},
		nullComparisonRule{},
		inListTooLargeRule{maximumItems: 100},
		inSubqueryWithoutWhereRule{},
		leadingWildcardLikeRule{},
		likeWithoutWildcardRule{},
		constantPredicateRule{},
		stringLiteralPaddingRule{},
		sqlTooLongRule{maximumBytes: 2048},
		groupByTooManyRule{infoThreshold: 3, warningThreshold: 5},
		orderByTooManyRule{infoThreshold: 3, warningThreshold: 5},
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
		subqueryCountExceedsRule{maximumCount: 10},
		subqueryDepthExceedsRule{maximumDepth: 3},
		scalarSubqueryPredicateRule{},
		notInSubqueryNullSemanticsRule{},
		tooManyRelationsRule{maximumRelations: 3},
		repeatedRelationRule{},
		multiRelationDMLRule{},
		notInListContainsNullRule{},
		insertValueCountMismatchRule{},
		insertTooManyRowsRule{maximumRows: 1000},
		onConflictUpdateRule{},
		mergeStatementRule{},
		setOperationDeduplicationRule{},
		predicateExpressionRule{},
		orDifferentRelationsRule{},
		duplicateRelationAliasRule{},
		redundantRelationAliasRule{},
		offsetPaginationRule{maximumOffset: 50000},
		limitWithoutOrderRule{},
		limitExceedsRule{maximumCount: 10000},
		largeOffsetRule{warningThreshold: 50000, criticalThreshold: 500000},
		rowLockingRule{},
		insertWithoutColumnsRule{},
		sequentialScanRule{minimumRows: 1000},
		explicitSortRule{minimumRows: 1000},
		highNestedLoopRule{minimumRows: 10000},
		largeAggregationRule{minimumInputRows: 10000},
		largeMaterializationRule{minimumRows: 10000},
		highCostSubplanRule{minimumCost: 1000},
		largeCTEScanRule{minimumRows: 1000},
	}
	rules = append(rules, QueryExpressionRules()...)
	rules = append(rules, QueryJoinRules()...)
	rules = append(rules, QueryGroupingRules()...)
	rules = append(rules, QueryAccessRules()...)
	rules = append(rules, QueryDMLRules()...)
	rules = append(rules, extraRuntimeWarningRules()...)
	rules = append(rules, catalogWarningRules()...)
	rules = append(rules, identifierWarningRules()...)
	return NewRegistry(rules...)
}

// Analyze runs rules whose required evidence is available, then deduplicates
// root causes and sorts stable semantic keys.
func (registry *Registry) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if registry == nil || ctx == nil {
		return nil
	}
	issues := make([]*analysis.Issue, 0)
	for _, rule := range registry.rules {
		if !requirementAvailable(rule.Requirements(), ctx) {
			continue
		}
		issues = append(issues, rule.Analyze(ctx)...)
	}
	sort.SliceStable(issues, func(i, j int) bool { return issueKey(issues[i]) < issueKey(issues[j]) })
	write := 0
	lastKey := ""
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		key := issueKey(issue)
		if write > 0 && key == lastKey {
			continue
		}
		issues[write] = issue
		write++
		lastKey = key
	}
	return issues[:write]
}

func requirementAvailable(requirement Requirement, ctx *AnalyzeContext) bool {
	switch requirement {
	case RequiresAST:
		return ctx.Statement != nil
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
	return sortableInt(start) + "\x00" + sortableInt(end) + "\x00" + issue.Rule + "\x00" + issue.Type + "\x00" + issue.Schema + "\x00" + issue.Table + "\x00" + issue.Column + "\x00" + issue.Clause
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
