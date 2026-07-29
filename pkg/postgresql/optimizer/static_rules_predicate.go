package optimizer

import (
	"strings"

	"git.imgo.tv/ft/sql-gunyu/pkg/analysis"
	"git.imgo.tv/ft/sql-gunyu/pkg/postgresql/parser"
)

type inListTooLargeRule struct{ maximumItems int }

func (inListTooLargeRule) Name() string              { return "PG.IN_LIST_TOO_LARGE" }
func (inListTooLargeRule) SubRules() []string        { return []string{"PG.IN_LIST_TOO_LARGE.REDUCE_ITEMS"} }
func (inListTooLargeRule) Requirements() Requirement { return RequiresAST }
func (rule inListTooLargeRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumItems <= 0 {
		return nil
	}
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionINList || condition.ValueCount <= rule.maximumItems {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.IN_LIST_TOO_LARGE", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "IN_LIST_TOO_LARGE", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, inListTooLargeDescriptionMessage, map[string]any{
				"Count": condition.ValueCount, "Maximum": rule.maximumItems,
			}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.IN_LIST_TOO_LARGE.REDUCE_ITEMS", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, inListTooLargeSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, inListTooLargeReasonMessage, nil),
			}},
		})
	}
	return issues
}

type inSubqueryWithoutWhereRule struct{}

func (inSubqueryWithoutWhereRule) Name() string { return "PG.IN_SUBQUERY_WITHOUT_WHERE" }
func (inSubqueryWithoutWhereRule) SubRules() []string {
	return []string{"PG.IN_SUBQUERY_WITHOUT_WHERE.REVIEW_SCOPE"}
}
func (inSubqueryWithoutWhereRule) Requirements() Requirement { return RequiresAST }
func (inSubqueryWithoutWhereRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionSubqueryWithoutWhere {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.IN_SUBQUERY_WITHOUT_WHERE", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "IN_SUBQUERY_WITHOUT_WHERE", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, inSubqueryWithoutWhereDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.IN_SUBQUERY_WITHOUT_WHERE.REVIEW_SCOPE", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, inSubqueryWithoutWhereSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, inSubqueryWithoutWhereReasonMessage, nil),
			}},
		})
	}
	return issues
}

type leadingWildcardLikeRule struct{}

func (leadingWildcardLikeRule) Name() string { return "PG.LEADING_WILDCARD_LIKE" }
func (leadingWildcardLikeRule) SubRules() []string {
	return []string{"PG.LEADING_WILDCARD_LIKE.REVIEW_SEARCH"}
}
func (leadingWildcardLikeRule) Requirements() Requirement { return RequiresAST }
func (leadingWildcardLikeRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionLikePattern ||
			(!strings.HasPrefix(condition.Pattern, "%") && !strings.HasPrefix(condition.Pattern, "_")) {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.LEADING_WILDCARD_LIKE", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "LEADING_WILDCARD_LIKE", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, leadingWildcardLikeDescriptionMessage, map[string]any{"Operator": condition.Operator}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.LEADING_WILDCARD_LIKE.REVIEW_SEARCH", Type: analysis.SuggestionIndex,
				Summary: localize(ctx.Catalog, ctx.Language, leadingWildcardLikeSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, leadingWildcardLikeReasonMessage, nil),
			}},
		})
	}
	return issues
}

type likeWithoutWildcardRule struct{}

func (likeWithoutWildcardRule) Name() string { return "PG.LIKE_WITHOUT_WILDCARD" }
func (likeWithoutWildcardRule) SubRules() []string {
	return []string{"PG.LIKE_WITHOUT_WILDCARD.REVIEW_EQUALITY"}
}
func (likeWithoutWildcardRule) Requirements() Requirement { return RequiresAST }
func (likeWithoutWildcardRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionLikePattern || strings.ContainsAny(condition.Pattern, "%_") {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.LIKE_WITHOUT_WILDCARD", Source: analysis.IssueSourceAST, Category: "SQL_STYLE",
			Type: "LIKE_WITHOUT_WILDCARD", Severity: analysis.SeverityWarning, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, likeWithoutWildcardDescriptionMessage, map[string]any{"Operator": condition.Operator}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.LIKE_WITHOUT_WILDCARD.REVIEW_EQUALITY", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, likeWithoutWildcardSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, likeWithoutWildcardReasonMessage, nil),
			}},
		})
	}
	return issues
}

type constantPredicateRule struct{}

func (constantPredicateRule) Name() string { return "PG.CONSTANT_PREDICATE" }
func (constantPredicateRule) SubRules() []string {
	return []string{"PG.CONSTANT_PREDICATE.REVIEW_INTENT"}
}
func (constantPredicateRule) Requirements() Requirement { return RequiresAST }
func (constantPredicateRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionConstantComparison || !condition.ConstantKnown {
			continue
		}
		severity := analysis.SeverityWarning
		if condition.QueryBlockID == 0 && (ctx.Statement.Kind == parser.StatementUpdate || ctx.Statement.Kind == parser.StatementDelete) {
			severity = analysis.SeverityCritical
		}
		truth := "FALSE"
		if condition.ConstantValue {
			truth = "TRUE"
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.CONSTANT_PREDICATE", Source: analysis.IssueSourceAST, Category: "CORRECTNESS",
			Type: "CONSTANT_PREDICATE", Severity: severity, Clause: condition.Clause,
			Schema: schema, Table: table, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, constantPredicateDescriptionMessage, map[string]any{"Truth": truth}),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.CONSTANT_PREDICATE.REVIEW_INTENT", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, constantPredicateSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, constantPredicateReasonMessage, nil),
			}},
		})
	}
	return issues
}

type stringLiteralPaddingRule struct{}

func (stringLiteralPaddingRule) Name() string { return "PG.STRING_LITERAL_PADDING" }
func (stringLiteralPaddingRule) SubRules() []string {
	return []string{"PG.STRING_LITERAL_PADDING.REVIEW_VALUE"}
}
func (stringLiteralPaddingRule) Requirements() Requirement { return RequiresAST }
func (stringLiteralPaddingRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, condition := range ctx.Statement.Conditions {
		if condition.Kind != parser.ConditionStringPadding {
			continue
		}
		schema, table := conditionRelation(ctx.Statement, condition)
		issues = append(issues, &analysis.Issue{
			Rule: "PG.STRING_LITERAL_PADDING", Source: analysis.IssueSourceAST, Category: "SQL_STYLE",
			Type: "STRING_LITERAL_PADDING", Severity: analysis.SeverityInfo, Clause: condition.Clause,
			Schema: schema, Table: table, Column: condition.Column.Column.Value, Location: analysisLocation(condition.Location),
			Description: localize(ctx.Catalog, ctx.Language, stringLiteralPaddingDescriptionMessage, nil),
			Suggestions: []*analysis.Suggestion{{
				ID: "PG.STRING_LITERAL_PADDING.REVIEW_VALUE", Type: analysis.SuggestionRewrite,
				Summary: localize(ctx.Catalog, ctx.Language, stringLiteralPaddingSummaryMessage, nil),
				Reason:  localize(ctx.Catalog, ctx.Language, stringLiteralPaddingReasonMessage, nil),
			}},
		})
	}
	return issues
}

func conditionRelation(statement *parser.Statement, condition parser.Condition) (string, string) {
	schema, table := condition.Column.Schema.Value, condition.Column.Relation.Value
	if table == "" {
		fallbackSchema, fallbackTable := relationForQueryBlock(statement, condition.QueryBlockID)
		if schema == "" {
			schema = fallbackSchema
		}
		table = fallbackTable
	}
	return schema, table
}
