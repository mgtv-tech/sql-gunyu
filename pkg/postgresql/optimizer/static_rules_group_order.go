package optimizer

import (
	"sort"
	"strings"

	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"

	"github.com/mgtv-tech/sql-gunyu/pkg/analysis"
	"github.com/mgtv-tech/sql-gunyu/pkg/postgresql/parser"
)

type sqlTooLongRule struct{ maximumBytes int }

func (sqlTooLongRule) Name() string              { return "PG.SQL_TOO_LONG" }
func (sqlTooLongRule) SubRules() []string        { return []string{"PG.SQL_TOO_LONG.REVIEW_GENERATION"} }
func (sqlTooLongRule) Requirements() Requirement { return RequiresAST }
func (rule sqlTooLongRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	if rule.maximumBytes <= 0 || len(ctx.Statement.SQL) <= rule.maximumBytes {
		return nil
	}
	return []*analysis.Issue{describe(&analysis.Issue{
		Rule: "PG.SQL_TOO_LONG", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
		Type: "SQL_TOO_LONG", Severity: analysis.SeverityNotice, Clause: "STATEMENT",
		Location: analysisLocation(ctx.Statement.Location),
		Suggestions: []*analysis.Suggestion{localizedSuggestion(
			"PG.SQL_TOO_LONG.REVIEW_GENERATION", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
			sqlTooLongSummaryMessage, nil, sqlTooLongReasonMessage, nil,
		)},
	}, ctx.Catalog, ctx.Language, sqlTooLongDescriptionMessage, map[string]any{
		"Length": len(ctx.Statement.SQL), "Maximum": rule.maximumBytes,
	})}
}

type groupByTooManyRule struct {
	noticeThreshold  int
	warningThreshold int
}

func (groupByTooManyRule) Name() string              { return "PG.GROUP_BY_TOO_MANY" }
func (groupByTooManyRule) SubRules() []string        { return []string{"PG.GROUP_BY_TOO_MANY.REVIEW_KEYS"} }
func (groupByTooManyRule) Requirements() Requirement { return RequiresAST }
func (rule groupByTooManyRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return tooManyClauseIssues(ctx, "PG.GROUP_BY_TOO_MANY", "GROUP_BY_TOO_MANY", ctx.Statement.GroupByTerms,
		rule.noticeThreshold, rule.warningThreshold, groupByTooManyDescriptionMessage,
		"PG.GROUP_BY_TOO_MANY.REVIEW_KEYS", groupByTooManySummaryMessage, groupByTooManyReasonMessage)
}

type orderByTooManyRule struct {
	noticeThreshold  int
	warningThreshold int
}

func (orderByTooManyRule) Name() string              { return "PG.ORDER_BY_TOO_MANY" }
func (orderByTooManyRule) SubRules() []string        { return []string{"PG.ORDER_BY_TOO_MANY.REVIEW_KEYS"} }
func (orderByTooManyRule) Requirements() Requirement { return RequiresAST }
func (rule orderByTooManyRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return tooManyClauseIssues(ctx, "PG.ORDER_BY_TOO_MANY", "ORDER_BY_TOO_MANY", ctx.Statement.OrderByTerms,
		rule.noticeThreshold, rule.warningThreshold, orderByTooManyDescriptionMessage,
		"PG.ORDER_BY_TOO_MANY.REVIEW_KEYS", orderByTooManySummaryMessage, orderByTooManyReasonMessage)
}

func tooManyClauseIssues(
	ctx *AnalyzeContext,
	ruleName, issueType string,
	terms []parser.ClauseTerm,
	noticeThreshold, warningThreshold int,
	descriptionMessage *goi18n.Message,
	suggestionID string,
	summaryMessage, reasonMessage *goi18n.Message,
) []*analysis.Issue {
	if noticeThreshold <= 0 {
		return nil
	}
	byBlock := make(map[int][]parser.ClauseTerm)
	for _, term := range terms {
		byBlock[term.QueryBlockID] = append(byBlock[term.QueryBlockID], term)
	}
	blockIDs := make([]int, 0, len(byBlock))
	for blockID := range byBlock {
		blockIDs = append(blockIDs, blockID)
	}
	sort.Ints(blockIDs)
	issues := make([]*analysis.Issue, 0)
	for _, blockID := range blockIDs {
		blockTerms := byBlock[blockID]
		if len(blockTerms) < noticeThreshold {
			continue
		}
		severity := analysis.SeverityNotice
		threshold := noticeThreshold
		if warningThreshold > 0 && len(blockTerms) >= warningThreshold {
			severity = analysis.SeverityWarning
			threshold = warningThreshold
		}
		schema, table := relationForQueryBlock(ctx.Statement, blockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: ruleName, Source: analysis.IssueSourceAST, Category: "SORT_GROUP",
			Type: issueType, Severity: severity, Clause: blockTerms[0].Clause,
			Schema: schema, Table: table, Location: analysisLocation(blockTerms[0].Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				suggestionID, analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				summaryMessage, nil, reasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, descriptionMessage, map[string]any{
				"Count": len(blockTerms), "Threshold": threshold,
			}))
	}
	return issues
}

type groupByExpressionRule struct{}

func (groupByExpressionRule) Name() string { return "PG.GROUP_BY_EXPRESSION" }
func (groupByExpressionRule) SubRules() []string {
	return []string{"PG.GROUP_BY_EXPRESSION.REVIEW_COST"}
}
func (groupByExpressionRule) Requirements() Requirement { return RequiresAST }
func (groupByExpressionRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	return expressionClauseIssues(ctx, "PG.GROUP_BY_EXPRESSION", "GROUP_BY_EXPRESSION", ctx.Statement.GroupByTerms,
		groupByExpressionDescriptionMessage, "PG.GROUP_BY_EXPRESSION.REVIEW_COST", groupByExpressionSummaryMessage, groupByExpressionReasonMessage)
}

type orderByExpressionRule struct{}

func (orderByExpressionRule) Name() string { return "PG.ORDER_BY_EXPRESSION" }
func (orderByExpressionRule) SubRules() []string {
	return []string{"PG.ORDER_BY_EXPRESSION.REVIEW_COST"}
}
func (orderByExpressionRule) Requirements() Requirement { return RequiresAST }
func (orderByExpressionRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	terms := make([]parser.ClauseTerm, 0, len(ctx.Statement.OrderByTerms))
	for _, term := range ctx.Statement.OrderByTerms {
		if term.Kind == parser.ClauseTermFunction && strings.EqualFold(term.Function, "random") {
			continue
		}
		terms = append(terms, term)
	}
	return expressionClauseIssues(ctx, "PG.ORDER_BY_EXPRESSION", "ORDER_BY_EXPRESSION", terms,
		orderByExpressionDescriptionMessage, "PG.ORDER_BY_EXPRESSION.REVIEW_COST", orderByExpressionSummaryMessage, orderByExpressionReasonMessage)
}

func expressionClauseIssues(
	ctx *AnalyzeContext,
	ruleName, issueType string,
	terms []parser.ClauseTerm,
	descriptionMessage *goi18n.Message,
	suggestionID string,
	summaryMessage, reasonMessage *goi18n.Message,
) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, term := range terms {
		if term.Kind != parser.ClauseTermFunction && term.Kind != parser.ClauseTermExpression {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, term.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: ruleName, Source: analysis.IssueSourceAST, Category: "SORT_GROUP",
			Type: issueType, Severity: analysis.SeverityWarning, Clause: term.Clause,
			Schema: schema, Table: table, Column: term.Column.Column.Value, Location: analysisLocation(term.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				suggestionID, analysis.SuggestionIndex, ctx.Catalog, ctx.Language,
				summaryMessage, nil, reasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, descriptionMessage, nil))
	}
	return issues
}

type orderByRandomRule struct{}

func (orderByRandomRule) Name() string              { return "PG.ORDER_BY_RANDOM" }
func (orderByRandomRule) SubRules() []string        { return []string{"PG.ORDER_BY_RANDOM.REVIEW_SAMPLING"} }
func (orderByRandomRule) Requirements() Requirement { return RequiresAST }
func (orderByRandomRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, term := range ctx.Statement.OrderByTerms {
		if term.Kind != parser.ClauseTermFunction || !strings.EqualFold(term.Function, "random") {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, term.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.ORDER_BY_RANDOM", Source: analysis.IssueSourceAST, Category: "PERFORMANCE",
			Type: "ORDER_BY_RANDOM", Severity: analysis.SeverityWarning, Clause: "ORDER_BY",
			Schema: schema, Table: table, Location: analysisLocation(term.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.ORDER_BY_RANDOM.REVIEW_SAMPLING", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				orderByRandomSummaryMessage, nil, orderByRandomReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, orderByRandomDescriptionMessage, nil))
	}
	return issues
}

type groupByConstantOrOrdinalRule struct{}

func (groupByConstantOrOrdinalRule) Name() string { return "PG.GROUP_BY_CONSTANT_OR_ORDINAL" }
func (groupByConstantOrOrdinalRule) SubRules() []string {
	return []string{"PG.GROUP_BY_CONSTANT_OR_ORDINAL.EXPLICIT_EXPRESSION"}
}
func (groupByConstantOrOrdinalRule) Requirements() Requirement { return RequiresAST }
func (groupByConstantOrOrdinalRule) Analyze(ctx *AnalyzeContext) []*analysis.Issue {
	issues := make([]*analysis.Issue, 0)
	for _, term := range ctx.Statement.GroupByTerms {
		if term.Kind != parser.ClauseTermConstant {
			continue
		}
		schema, table := relationForQueryBlock(ctx.Statement, term.QueryBlockID)
		issues = append(issues, describe(&analysis.Issue{
			Rule: "PG.GROUP_BY_CONSTANT_OR_ORDINAL", Source: analysis.IssueSourceAST, Category: "MAINTAINABILITY",
			Type: "GROUP_BY_CONSTANT_OR_ORDINAL", Severity: analysis.SeverityNotice, Clause: "GROUP_BY",
			Schema: schema, Table: table, Location: analysisLocation(term.Location),

			Suggestions: []*analysis.Suggestion{localizedSuggestion(
				"PG.GROUP_BY_CONSTANT_OR_ORDINAL.EXPLICIT_EXPRESSION", analysis.SuggestionRewrite, ctx.Catalog, ctx.Language,
				groupByConstantSummaryMessage, nil, groupByConstantReasonMessage, nil,
			)},
		},
			ctx.Catalog, ctx.Language, groupByConstantDescriptionMessage, nil))
	}
	return issues
}
